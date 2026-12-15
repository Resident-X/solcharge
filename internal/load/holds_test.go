package load_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// REQ-RAISE-UNDER-CAP-001.C2: a load still moving toward an earlier command
// counts, for the headroom, at no more than it can draw: a load cut to its
// floor and still drawing its earlier 3000 W is counted at its floor.
func TestGateCountsMovingLoadAtItsCommand(t *testing.T) {
	m := loadtest.New(report(3000, t0))
	f := gate(t, installation(t, "ocpp-charger", "40", "5000"), m)
	want(t, passOne(t, f, m, control, level(floorW), grid(-3000, t0), covered, t0), floorW, "")
	at := t0.Add(2 * time.Second)
	m.Set(func(r *load.Report) { *r = report(3000, at) })
	// 5000 W limit, 4500 W import: counted at 1380 W the load may draw 1880 W
	// in all; counted at the 3000 W it still draws it could draw 3500 W.
	want(t, passOne(t, f, m, control, level(2300), grid(4500, at), covered, at), floorW, load.ReasonHeadroom)
	m.Set(func(r *load.Report) { *r = report(3000, at) })
	want(t, passOne(t, f, m, control, level(1840), grid(4500, at), covered, at), 1840, "")
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: the gate is built only from a
// configuration the validate command accepts, so a refused configuration
// commands no load.
func TestRefusedConfigurationBuildsNoGate(t *testing.T) {
	in, rep := config.Parse([]byte(`site: {hard_limit_a: 40}`), device.Compiled())
	if len(rep) == 0 {
		t.Fatal("the broken file was accepted")
	}
	m := loadtest.New(report(0, t0))
	f, err := load.New(in, simsite.NewVirtual(t0), &meter{}, map[string]load.Driver{"car": m})
	if err == nil || f.Control != nil || f.Commissioning != nil {
		t.Fatalf("a refused configuration built a load interface (%v)", err)
	}
	if len(m.Sent()) != 0 {
		t.Error("a load was commanded from a refused configuration")
	}
	// An accepted one with a driver missing, or one for a load it does not
	// describe, builds none either.
	ok := installation(t, "ocpp-charger", "40", "5000")
	if _, err := load.New(ok, simsite.NewVirtual(t0), &meter{}, map[string]load.Driver{}); err == nil {
		t.Error("a load with no driver was accepted")
	}
	if _, err := load.New(ok, simsite.NewVirtual(t0), &meter{}, map[string]load.Driver{"car": m, "boat": m}); err == nil {
		t.Error("a driver for a load the configuration does not describe was accepted")
	}
}

// REQ-LINK-ESTABLISHMENT-001.C2, REQ-RAISE-UNDER-CAP-001.C3,
// DEF-STALE-MEASUREMENT: a load whose fail-safe is not confirmed armed for its
// current link gets no more than its floor; while the site's import reading
// is stale nothing is started or raised and the command in force passes, so
// guaranteed draw already running continues; while the load's own draw
// reading is stale it gets no more than its floor. Each hold acts on a raise
// or start the core requests.
func TestGateHoldsUncertainLoadsBack(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000")
	staleGrid := grid(-3000, t0.Add(-60*time.Second))

	t.Run("fail-safe not confirmed for the current link", func(t *testing.T) {
		r := report(0, t0)
		r.FailSafeArmed = r.Link.Add(-time.Hour) // armed on an earlier link only
		m := loadtest.New(r)
		f := gate(t, in, m)
		want(t, passOne(t, f, m, control, level(3000), grid(-4000, t0), covered, t0), floorW, load.ReasonFailSafe)
	})
	t.Run("site reading stale: no start", func(t *testing.T) {
		m := loadtest.New(report(0, t0))
		f := gate(t, in, m)
		want(t, passOne(t, f, m, control, level(floorW), staleGrid, covered, t0), 0, load.ReasonSiteStale)
	})
	t.Run("site reading stale: no raise, running draw continues", func(t *testing.T) {
		m := loadtest.New(report(3000, t0))
		f := gate(t, in, m)
		want(t, passOne(t, f, m, control, level(3000), grid(-1000, t0), covered, t0), 3000, "")
		at := t0.Add(5 * time.Second)
		m.Set(func(r *load.Report) { *r = report(3000, at) })
		want(t, passOne(t, f, m, control, level(3450), staleGrid, covered, at), 3000, load.ReasonSiteStale)
		m.Set(func(r *load.Report) { *r = report(3000, at) })
		want(t, passOne(t, f, m, control, level(3000), staleGrid, covered, at), 3000, "")
	})
	t.Run("own draw reading stale", func(t *testing.T) {
		m := loadtest.New(report(0, t0.Add(-30*time.Second)))
		f := gate(t, in, m)
		want(t, passOne(t, f, m, control, level(3000), grid(-4000, t0), covered, t0), floorW, load.ReasonDrawStale)
	})
}

// DEF-STALE-MEASUREMENT: freshness is judged by the core's own rule, which
// never reads a source's clock: a source whose clock is hours out gets the
// same verdict as one whose clock is right, fresh or stale.
func TestGateIgnoresSourceClocks(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000")
	for _, age := range []time.Duration{0, 60 * time.Second} {
		var got []load.Passed
		for _, skew := range []time.Duration{0, -3 * time.Hour, 5 * time.Hour} {
			r := report(0, t0.Add(-age/2))
			r.Draw.SourceTime = r.Draw.Received.Add(skew)
			g := grid(-4000, t0.Add(-age))
			g.Grid.SourceTime = g.Grid.Received.Add(skew)
			m := loadtest.New(r)
			got = append(got, passOne(t, gate(t, in, m), m, control, level(3000), g, covered, t0))
		}
		for _, p := range got[1:] {
			if p.Command() != got[0].Command() || p.Reason() != got[0].Reason() {
				t.Errorf("readings %s old: a skewed source clock gives %v (%q), a right one %v (%q)", age,
					p.Command(), p.Reason(), got[0].Command(), got[0].Reason())
			}
		}
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: for the control mode the gate
// neither starts nor raises a load with no covering commissioning pass; the
// commissioning check, which runs before a pass exists, is exempt from that
// hold only and still meets every other rule of the gate.
func TestCommissioningPassCoversControlOnly(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000")
	run := func(by caller, w float64, passes load.Passes) load.Passed {
		m := loadtest.New(report(0, t0))
		return passOne(t, gate(t, in, m), m, by, level(w), grid(-4000, t0), passes, t0)
	}
	want(t, run(control, 2300, nil), 0, load.ReasonNoPass)
	want(t, run(control, 2300, load.Passes{"car": false}), 0, load.ReasonNoPass)
	want(t, run(control, 2300, covered), 2300, "")
	want(t, run(commissioning, 2300, nil), 2300, "")
	want(t, run(commissioning, maxW+stepW, nil), 0, load.ReasonHardLimit)
}

// DEC-LOAD-INTERFACE-SERVES-EVERY-LOAD-KIND,
// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: each driver is bound to the one
// load interface of its installation and accepts only a command that
// interface's gate passed: a command made any other way, or passed by a
// second interface's gate, is refused, and a second interface over a bound
// driver is never built.
func TestDriverAcceptsOnlyItsOwnGatesCommands(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000")
	m := loadtest.New(report(0, t0))
	if err := m.Send(load.Passed{}); err == nil {
		t.Error("an in-memory load accepted a command the gate did not pass")
	}
	f := gate(t, in, m)
	if err := m.Send(load.Passed{}); err == nil {
		t.Error("a bound in-memory load accepted a command the gate did not pass")
	}
	if len(m.Sent()) != 0 {
		t.Error("a command the gate did not pass reached the load")
	}
	if _, err := load.New(in, simsite.NewVirtual(t0), &meter{}, map[string]load.Driver{"car": m}); err == nil {
		t.Error("a second load interface was built over a driver already bound")
	}
	// Another interface, over its own driver, passes a command; the first
	// interface's driver refuses it.
	other := loadtest.New(report(0, t0))
	of := gate(t, in, other)
	ps := passAt(t, of, of.Commissioning, []load.Issued{{Load: "car", Command: level(floorW)}}, grid(-4000, t0), nil, t0)
	if err := m.Send(ps[0]); err == nil {
		t.Error("a driver accepted a command another interface's gate passed")
	}
	if len(m.Sent()) != 0 {
		t.Error("another interface's command reached the load")
	}
	want(t, passOne(t, f, m, commissioning, level(floorW), grid(-4000, t0), nil, t0), floorW, "")
}

// DEC-LOAD-INTERFACE-SERVES-EVERY-LOAD-KIND: the interface carries a command
// for every load kind, and the core's commands map onto it both ways.
func TestCommandKinds(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000")
	for _, c := range []struct {
		cmd  load.Command
		want float64
	}{
		{load.Command{Kind: load.Level, W: 2300}, 2300},
		{load.Command{Kind: load.OnOff, W: onW}, onW},
		{load.Command{Kind: load.OnOff}, 0},
		{load.Command{Kind: load.Keep, W: floorW}, floorW},
		{load.Command{Kind: load.None}, 0},
	} {
		m := loadtest.New(report(0, t0))
		f := gate(t, in, m)
		if c.cmd.Kind == load.OnOff {
			load.ShapeAs(f, onOffShape(floorW))
		}
		p := passOne(t, f, m, control, c.cmd, grid(-4000, t0), covered, t0)
		if p.Command().Kind != c.cmd.Kind || p.Command().W != c.want {
			t.Errorf("issued %+v: passed %+v", c.cmd, p.Command())
		}
		if c.cmd.Kind != load.OnOff {
			if back := load.FromCore(c.cmd.Core(core.Levels{})); back != c.cmd {
				t.Errorf("%+v does not map onto the core's command and back: %+v", c.cmd, back)
			}
		}
	}
}

// steppingClock reads each of its times in turn, then the last for ever.
type steppingClock struct {
	mu    sync.Mutex
	times []time.Time
}

func (c *steppingClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.times[0]
	if len(c.times) > 1 {
		c.times = c.times[1:]
	}
	return t
}

func (*steppingClock) AfterFunc(time.Duration, func()) clock.Timer { panic("the gate sets no timer") }

// OBL-SAFETY-001.C4, DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: a command is
// handed to its load only while its decision is within the bound, judged
// immediately before each send: time spent passing and sending earlier loads'
// commands counts, so a load whose send falls past the deadline receives
// nothing and its command in force is unchanged.
func TestLateSendIsHeldBack(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000").WithLoadAs(0, "van")
	car, vm := loadtest.New(report(0, t0)), loadtest.New(report(0, t0))
	dl := t0.Add(5 * time.Second)
	// The clock reads t0 for the snapshot, the pass's judgement, the car's
	// send and its driver's check of the deadline; the van's send is judged
	// just past the deadline, the snapshot's time plus the 5 s decision bound.
	clk := &steppingClock{times: []time.Time{t0, t0, t0, t0, dl.Add(time.Millisecond)}}
	src := &meter{}
	src.set(grid(-8000, t0))
	f, err := load.New(in, clk, src, map[string]load.Driver{"car": car, "van": vm})
	if err != nil {
		t.Fatal(err)
	}
	ps := f.Control.Pass([]load.Issued{{Load: "car", Command: level(floorW)}, {Load: "van", Command: level(floorW)}},
		f.Control.Snapshot(), covered)
	want(t, ps[0], floorW, "")
	if ps[1].Command() != (load.Command{Kind: load.Level}) || ps[1].Reason() != load.ReasonLate {
		t.Errorf("a send past the deadline passed %+v (%q), want the command in force, off (%q)", ps[1].Command(), ps[1].Reason(),
			load.ReasonLate)
	}
	if len(car.Sent()) != 1 || len(vm.Sent()) != 0 {
		t.Errorf("sent %v to the car and %v to the van, want only the car's", car.Sent(), vm.Sent())
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: a kept command above the level
// a running load runs at is lowered to that level with its own reason, not a
// device protection's.
func TestKeepLoweredToRunningLevel(t *testing.T) {
	m := loadtest.New(report(2300, t0))
	f := gate(t, installation(t, "ocpp-charger", "40", "5000"), m)
	want(t, passOne(t, f, m, control, level(2300), grid(-4000, t0), covered, t0), 2300, "")
	p := passOne(t, f, m, control, load.Command{Kind: load.Keep, W: 3000}, grid(-4000, t0), covered, t0)
	if p.Command() != (load.Command{Kind: load.Keep, W: 2300}) || p.Reason() != load.ReasonKept {
		t.Errorf("passed %+v (%q), want kept at 2300 W (%q)", p.Command(), p.Reason(), load.ReasonKept)
	}
}

// REQ-BATTERY-SURPLUS-001.C3: where the
// site declares a battery, the gate judges the site's freshness as the core
// does: nothing is started while the battery's power reading is stale,
// whatever the grid's, and a fresh one lets the start pass.
func TestGateHoldsBackOnAStaleBattery(t *testing.T) {
	in := installationOf(t, strings.NewReplacer("TYPE", "ocpp-charger", "SITE_A", "40", "LIMIT_W", "5000",
		"ocpp:\n", `  battery:
    power:
      topic: meter/battery
      unit: W
      freshness: 50s
      plausible: {min_w: -10000, max_w: 10000}
ocpp:
`).Replace(fixture))
	for _, c := range []struct {
		name    string
		battery site.Reading
		passed  float64
		reason  load.Reason
	}{
		{"battery fresh", site.Reading{Value: -2000, Received: t0}, floorW, ""},
		{"battery at its bound", site.Reading{Value: -2000, Received: t0.Add(-50 * time.Second)}, 0, load.ReasonSiteStale},
		{"battery missing", site.Reading{}, 0, load.ReasonSiteStale},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := loadtest.New(report(0, t0))
			f := gate(t, in, m)
			s := grid(-3000, t0)
			s.Battery = c.battery
			want(t, passOne(t, f, m, control, level(floorW), s, covered, t0), c.passed, c.reason)
		})
	}
}
