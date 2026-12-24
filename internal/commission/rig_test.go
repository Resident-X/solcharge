package commission_test

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/ocpp"
	"github.com/Resident-X/solcharge/internal/simcp"
	"github.com/Resident-X/solcharge/internal/simsite"
)

const example = "../../examples/ocpp-charger.yaml"

var t0 = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// rig is one charger load of the shipped example, driven by the central system
// over a real loopback WebSocket on a virtual clock, with the one simulated
// site as its site source: the simulated charge point is set to behave as
// declared or to a deviation, and the check runs against it in virtual time.
type rig struct {
	t     *testing.T
	clk   *simsite.Virtual
	site  *simsite.Site
	inst  *config.Installation
	c     *ocpp.Central
	paths load.Paths
	cp    *simcp.ChargePoint
	stop  func()
}

// newRig is the rig on the shipped example with each old string replaced by
// the new one that follows it, and its charge point connected.
func newRig(t *testing.T, edits ...string) *rig {
	t.Helper()
	return newRigWithSerial(t, "S-1", edits...)
}

// newRigWithSerial is newRig with the simulated charge point reporting the
// given serial number, so a different physical device can answer the check.
func newRigWithSerial(t *testing.T, serial string, edits ...string) *rig {
	t.Helper()
	return newRigWrapping(t, serial, nil, edits...)
}

// newRigWrapping is newRigWithSerial with the load's driver passed through
// wrap, where given, before the load interface binds it.
func newRigWrapping(t *testing.T, serial string, wrap func(load.Driver) load.Driver, edits ...string) *rig {
	t.Helper()
	return newRigConnecting(t, serial, wrap, nil, edits...)
}

// newRigConnecting is newRigWrapping with before, where given, run on the
// charge point just before it connects.
func newRigConnecting(t *testing.T, serial string, wrap func(load.Driver) load.Driver, before func(*simcp.ChargePoint), edits ...string) *rig {
	t.Helper()
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	f := string(b)
	for i := 0; i+1 < len(edits); i += 2 {
		if !strings.Contains(f, edits[i]) {
			t.Fatalf("the example has no %q", edits[i])
		}
		f = strings.Replace(f, edits[i], edits[i+1], 1)
	}
	inst, rep := config.Parse([]byte(f), device.Compiled())
	if len(rep) > 0 {
		t.Fatalf("the configuration is refused:\n%s", rep.Error())
	}
	r := &rig{t: t, clk: simsite.NewVirtual(t0), inst: inst}
	r.site = simsite.New(r.clk)
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(9000))
	r.c = ocpp.New(inst, r.clk, &logBuf{})
	srv := httptest.NewServer(r.c)
	t.Cleanup(func() {
		r.c.Close()
		srv.Close()
	})
	ds := r.c.Drivers()
	if wrap != nil {
		for n, d := range ds {
			ds[n] = wrap(d)
		}
	}
	r.paths, err = load.New(inst, r.clk, r.site, ds)
	if err != nil {
		t.Fatal(err)
	}
	l := inst.Loads()[0]
	r.cp = simcp.New(simcp.Options{URL: "ws" + strings.TrimPrefix(srv.URL, "http") + "/ocpp", ID: l.ChargePointID, Clock: r.clk,
		Vendor: "Acme", Model: "Wallbox 7", Serial: serial, MaxA: l.Declaration.Max, MinA: l.Declaration.Min})
	r.cp.Plug(true)
	r.site.Register(r.cp)
	t.Cleanup(r.cp.Close)
	r.site.Measure()
	r.stop = r.site.Meter(5*time.Second, func(site.Reading) {})
	t.Cleanup(func() { r.stop() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if before != nil {
		before(r.cp)
	}
	if err := r.cp.Connect(ctx); err != nil {
		t.Fatalf("connect: %v", err)
	}
	// The frames the connection set going are handled before any test moves
	// the clock, so what the run measures does not depend on how late they are
	// exchanged.
	r.settle()
	return r
}

// sleep moves the virtual clock on by d, a second at a time, letting the
// frames each second sets going settle before the next.
func (r *rig) sleep(d time.Duration) {
	for done := time.Duration(0); done < d; done += time.Second {
		r.clk.Advance(time.Second)
		r.settle()
	}
}

// settle waits, in real time, until every frame each end sent has been
// handled by the other and the driver has nothing busy or queued, on three
// polls running; it fails the test if that does not hold within 5 s.
func (r *rig) settle() {
	r.t.Helper()
	d := r.c.Drivers()["charger"].(*ocpp.Driver)
	deadline := time.Now().Add(5 * time.Second)
	for stable := 0; time.Now().Before(deadline); {
		time.Sleep(50 * time.Microsecond)
		in, out, busy, queued := d.Traffic()
		sent, recv := r.cp.Frames()
		if in == sent && recv == out && busy == 0 && !queued {
			if stable++; stable >= 3 {
				return
			}
		} else {
			stable = 0
		}
	}
	in, out, busy, queued := d.Traffic()
	sent, recv := r.cp.Frames()
	r.t.Fatalf("the link never settled: driver in %d out %d busy %d queued %v; charge point sent %d received %d",
		in, out, busy, queued, sent, recv)
}

// check runs the commissioning check on the rig's load, on the injected virtual
// clock, with each wait moving it on.
func (r *rig) check(ctx context.Context, sleep func(time.Duration)) commission.Record {
	r.t.Helper()
	if sleep == nil {
		sleep = r.sleep
	}
	return commission.Run(ctx, commission.Env{Path: r.paths.Commissioning, Load: "charger", Sleep: sleep})
}

// checkNotify runs the check as [rig.check] does, giving each waiting line to
// notify.
func (r *rig) checkNotify(ctx context.Context, sleep func(time.Duration), notify func(string)) commission.Record {
	r.t.Helper()
	if sleep == nil {
		sleep = r.sleep
	}
	return commission.Run(ctx, commission.Env{Path: r.paths.Commissioning, Load: "charger", Sleep: sleep, Notify: notify})
}
