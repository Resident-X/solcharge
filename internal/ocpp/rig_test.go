package ocpp_test

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/ocpp"
	"github.com/Resident-X/solcharge/internal/simcp"
	"github.com/Resident-X/solcharge/internal/simsite"
)

const (
	example = "../../examples/ocpp-charger.yaml"
	volts   = 230.0
	floorA  = 6.0
)

var t0 = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

// logBuf is a log the central system and the loop write to.
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// rig is one charger load of the shipped example, driven by the central
// system over a real loopback WebSocket, on a virtual clock, with the one
// simulated site as its site source.
type rig struct {
	t     *testing.T
	clk   *simsite.Virtual
	site  *simsite.Site
	inst  *config.Installation
	c     *ocpp.Central
	d     *ocpp.Driver
	url   string
	paths load.Paths
	log   *logBuf
	cp    *simcp.ChargePoint
	// offIn and offOut are the driver's frames before cp's link, which
	// settle discounts.
	offIn, offOut int
}

// use makes cp the charge point the rig settles against, from now on.
func (r *rig) use(cp *simcp.ChargePoint) {
	r.settle()
	in, out, _, _ := r.d.Traffic()
	r.cp, r.offIn, r.offOut = cp, in, out
}

// newRig is the rig on the shipped example with each old string replaced by
// the new one that follows it.
func newRig(t *testing.T, edits ...string) *rig {
	t.Helper()
	return newRigOn(t, device.Compiled(), edits...)
}

// newRigOn is [newRig] with the device types reg declares.
func newRigOn(t *testing.T, reg *device.Registry, edits ...string) *rig {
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
	inst, rep := config.Parse([]byte(f), reg)
	if len(rep) > 0 {
		t.Fatalf("the configuration is refused:\n%s", rep.Error())
	}
	r := &rig{t: t, clk: simsite.NewVirtual(t0), inst: inst, log: &logBuf{}}
	r.site = simsite.New(r.clk)
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(9000))
	r.c = ocpp.New(inst, r.clk, r.log)
	srv := httptest.NewServer(r.c)
	t.Cleanup(func() {
		r.c.Close()
		srv.Close()
	})
	r.url = "ws" + strings.TrimPrefix(srv.URL, "http") + "/ocpp"
	r.paths, err = load.New(inst, r.clk, r.site, r.c.Drivers())
	if err != nil {
		t.Fatal(err)
	}
	r.d = r.c.Drivers()["charger"].(*ocpp.Driver)
	r.cp = r.newCP("wallbox", "")
	return r
}

// newCP is a simulated charge point with a vehicle plugged in, connecting as
// id with password, its draw counted by the site's meter; each edit changes
// its options.
func (r *rig) newCP(id, password string, edits ...func(*simcp.Options)) *simcp.ChargePoint {
	o := simcp.Options{URL: r.url, ID: id, Password: password, Clock: r.clk, Vendor: "Acme",
		Model: "Wallbox 7", Serial: "S-1"}
	for _, e := range edits {
		e(&o)
	}
	cp := simcp.New(o)
	cp.Plug(true)
	r.site.Register(cp)
	r.t.Cleanup(cp.Close)
	return cp
}

// connect connects cp and waits for its link to settle.
func (r *rig) connect(cp *simcp.ChargePoint) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := cp.Connect(ctx); err != nil {
		r.t.Fatalf("connect: %v", err)
	}
	r.settle()
}

// resync counts every frame so far as handled, for a link that dropped with
// frames in flight.
func (r *rig) resync() {
	in, out, _, _ := r.d.Traffic()
	sent, recv := r.cp.Frames()
	r.offIn, r.offOut = in-sent, out-recv
}

// settle waits, in real time, until every frame each end sent has been
// handled by the other and the driver has nothing under way.
func (r *rig) settle() {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	stable := 0
	for time.Now().Before(deadline) {
		in, out, busy, queued := r.d.Traffic()
		sent, recv := r.cp.Frames()
		if in-r.offIn == sent && recv == out-r.offOut && busy == 0 && !queued {
			stable++
			if stable >= 3 {
				return
			}
		} else {
			stable = 0
		}
		time.Sleep(time.Millisecond)
	}
	in, out, busy, queued := r.d.Traffic()
	sent, recv := r.cp.Frames()
	r.t.Fatalf("the link never settled: driver in %d out %d busy %d queued %v; charge point sent %d received %d",
		in, out, busy, queued, sent, recv)
}

// advance moves the virtual clock on by d in steps of step, settling after
// each.
func (r *rig) advance(d, step time.Duration) {
	r.t.Helper()
	for done := time.Duration(0); done < d; done += step {
		r.clk.Advance(step)
		r.settle()
	}
}

// pass passes one command issued under binding through the control mode's
// gate, on a fresh site reading, with a commissioning pass, and waits for it
// to be sent.
func (r *rig) pass(cmd load.Command, binding core.Binding) load.Passed {
	r.t.Helper()
	r.site.Measure()
	ps := r.paths.Control.Pass([]load.Issued{{Load: "charger", Command: cmd, Binding: binding}},
		r.paths.Control.Snapshot(), load.Passes{"charger": true})
	r.settle()
	return ps[0]
}

// amps is a level command at a amps.
func amps(a float64) load.Command { return load.Command{Kind: load.Level, W: a * volts} }

// limits are the limits, in amps, of every command profile the charge point
// was sent from call k on.
func limits(t *testing.T, cp *simcp.ChargePoint, k int) []float64 {
	t.Helper()
	var out []float64
	for _, c := range cp.Calls()[k:] {
		if c.Action != "SetChargingProfile" || !strings.Contains(string(c.Payload), `"chargingProfileId":2`) {
			continue
		}
		out = append(out, firstLimit(t, c))
	}
	return out
}

// running is the rig with the charger established, confirmed and drawing a
// amps, as the gate holds it running.
func (r *rig) running(a float64) {
	r.t.Helper()
	r.connect(r.cp)
	r.advance(10*time.Second, 5*time.Second)
	if p := r.pass(amps(a), core.BindingLatest); p.Command().W != a*volts {
		r.t.Fatalf("the gate passed %+v (%s), want %v A", p.Command(), p.Reason(), a)
	}
	r.advance(10*time.Second, 5*time.Second)
	if got := r.cp.DrawW(time.Time{}); got != a*volts {
		r.t.Fatalf("the charge point draws %v W, want %v", got, a*volts)
	}
	r.pass(amps(a), core.BindingLatest) // the gate sees it running
}

// newLoop is a control loop over the rig's loads, logging to the rig's log,
// with a commissioning pass, recording each decision's binding, deciding on
// each reading of the site's meter, every 5 s.
func (r *rig) newLoop() (*loop.Loop, *decisions) {
	ds := &decisions{}
	l := loop.New(loop.Options{Clock: r.clk, Loads: r.paths.Control, Log: r.log, Passes: load.Passes{"charger": true},
		Steps: func(string) loop.Step { return ds }})
	r.t.Cleanup(r.site.Meter(5*time.Second, func(site.Reading) { l.Measured() }))
	return l, ds
}

// decisions is the decision core as a decision step, keeping each decision.
type decisions struct {
	loop.Core
	mu  sync.Mutex
	all []core.Decision
}

func (d *decisions) Decide(cfg core.Config, in core.Inputs, prev core.State, now time.Time) (core.Decision, core.State) {
	dec, next := d.Core.Decide(cfg, in, prev, now)
	d.mu.Lock()
	d.all = append(d.all, dec)
	d.mu.Unlock()
	return dec, next
}

func (d *decisions) last() core.Decision {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.all) == 0 {
		return core.Decision{}
	}
	return d.all[len(d.all)-1]
}

// eventually waits, in real time, for cond.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}
