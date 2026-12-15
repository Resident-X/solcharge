package load_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
)

// coreInputs are the core's inputs for the load's report on a grid reading
// two seconds before the load's, with a forced run at forcedW so the core
// wants to start or raise it whatever the surplus.
func coreInputs(r load.Report, gridW float64, forcedW float64) core.Inputs {
	in := r.Inputs(site.Reading{Value: gridW, Received: r.Draw.Received.Add(-2 * time.Second)}, 0)
	in.Request = core.Request{Kind: core.RequestForced, W: forcedW}
	return in
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: the gate judges limits, headroom
// and device protection by the core's own rules, so on a shared table of
// cases the gate passes exactly what the core decides and refuses a step
// more, naming the same constraint. The independent safety check judges what
// the gate passed, the command the load receives.
func TestGateAgreesWithCore(t *testing.T) {
	for _, c := range []struct {
		name, typ      string
		gridW, forcedW float64
		coreW          float64
		binding        core.Binding
		reason         load.Reason
	}{
		{"hard limit", "ocpp-charger", -8000, 10000, maxW, core.BindingRequest, load.ReasonHardLimit},
		// 5000 W limit, 2000 W import, the load off and counted at no draw:
		// 3000 W of headroom, 2990 W in whole steps.
		{"import headroom", "ocpp-charger", 2000, maxW, 2990, core.BindingImportCap, load.ReasonHeadroom},
		{"minimum off time", "protected-charger", -8000, 3000, 0, core.BindingProtection, load.ReasonProtection},
	} {
		t.Run(c.name, func(t *testing.T) {
			// A draw reading of the load's whose plausible range starts at no
			// draw, so the core and the gate both count the load off at no
			// draw.
			in := installationOf(t, strings.NewReplacer("TYPE", c.typ, "SITE_A", "40", "LIMIT_W", "5000",
				"min_w: -40", "min_w: 0").Replace(fixture))
			r := report(0, t0)
			cfg := in.CoreConfig(0, r.Voltage, t0)
			cin := coreInputs(r, c.gridW, c.forcedW)
			check := safetycheck.New(t)
			check.Gated()
			d, _ := check.Decide(cfg, cin, core.State{}, t0)
			if d.Command.W() != c.coreW || d.Binding != c.binding {
				t.Fatalf("the core decides %v W (%s), want %v W (%s)", d.Command.W(), d.Binding, c.coreW, c.binding)
			}
			s := measured{Grid: cin.Site.Grid}
			m := loadtest.New(r)
			p := passOne(t, gate(t, in, m), m, control, load.FromCore(d.Command), s, covered, t0)
			want(t, p, c.coreW, "")
			check.Passed(cfg, cin, t0, p.Command().Core(cfg.Levels()), false)

			more := c.coreW + stepW
			if c.coreW == 0 {
				more = c.forcedW
			}
			m = loadtest.New(r)
			want(t, passOne(t, gate(t, in, m), m, control, level(more), s, covered, t0), 0, c.reason)
		})
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: the command the gate passed is
// written back into the core's state as the command in force, so a start the
// gate refused is not read on the next decision as a load that failed to
// follow it; without the write-back the core would resume the load it
// believes stopped by itself.
func TestRefusedStartNotReadAsUnresponsive(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000")
	for _, writeBack := range []bool{true, false} {
		r := report(0, t0)
		cfg := in.CoreConfig(0, r.Voltage, t0)
		cin := coreInputs(r, -4000, 3000)
		check := safetycheck.New(t)
		check.Gated()
		d, next := check.Decide(cfg, cin, core.State{}, t0)
		if !(d.Command.W() >= floorW) {
			t.Fatalf("the core decides %v W, want a start", d.Command.W())
		}
		m := loadtest.New(r)
		f := gate(t, in, m)
		p := passOne(t, f, m, control, load.FromCore(d.Command), measured{Grid: cin.Site.Grid}, nil, t0)
		want(t, p, 0, load.ReasonNoPass)
		if !writeBack {
			// The core's own next state, as if the load had received the start.
			if next.Command != d.Command {
				t.Fatalf("the core's own next state commands %v W", next.Command.W())
			}
			// The control: on the next decision the core reads the load as
			// stopped by itself and resumes it.
			later := t0.Add(15 * time.Second)
			cin2 := coreInputs(report(0, later), -4000, 3000)
			c2 := safetycheck.New(t)
			c2.StartFrom(d.Command, t0)
			dd, _ := c2.Decide(cfg, cin2, next, later)
			if !dd.Resume {
				t.Fatal("the control case does not resume: the test cannot tell a written-back state from the core's own")
			}
			continue
		}
		check.Passed(cfg, cin, t0, p.Command().Core(cfg.Levels()), false)
		state := core.Received(cfg, cin, core.State{}, t0, p.Command().Core(cfg.Levels()))
		if state.Command != p.Command().Core(cfg.Levels()) {
			t.Fatalf("the core's command in force is %+v, not the %+v the load received", state.Command, p.Command().Core(cfg.Levels()))
		}
		later := t0.Add(15 * time.Second)
		cin2 := coreInputs(report(0, later), -4000, 3000)
		d2, _ := check.Decide(cfg, cin2, state, later)
		if d2.Resume || d2.Conditions.NotResponding {
			t.Errorf("a start the gate refused is read as a load that failed to follow it: resume %v, not responding %v",
				d2.Resume, d2.Conditions.NotResponding)
		}
		check.Dropped()
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: written back with the command
// the core decided, the state is the core's own next state.
func TestWriteBackOfDecidedCommandIsCoreState(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000")
	r := report(0, t0)
	cfg := in.CoreConfig(0, r.Voltage, t0)
	cin := coreInputs(r, -4000, 3000)
	check := safetycheck.New(t)
	d, next := check.Decide(cfg, cin, core.State{}, t0)
	got := core.Received(cfg, cin, core.State{}, t0, d.Command)
	if got.Command != next.Command || got.SentAt != next.SentAt || got.Protect.StartedAt != next.Protect.StartedAt {
		t.Errorf("written back with the decided command the state differs from the core's own:\n%+v\n%+v", got, next)
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: device-protection history is
// kept with the gate, so a stop by one path counts against a start by
// another: a commissioning-check stop holds a control-mode restart for the
// minimum off time.
func TestStopByOnePathHoldsStartByAnother(t *testing.T) {
	now := t0
	m := loadtest.Following(func() time.Time { return now }, t0.Add(-time.Hour))
	m.Set(func(r *load.Report) { r.Voltage = site.Reading{Value: 230, Received: t0} })
	f := gate(t, installation(t, "protected-charger", "40", "5000"), m)
	at := func(d time.Duration) time.Time {
		now = t0.Add(d)
		m.Set(func(r *load.Report) { r.Voltage.Received = now })
		return now
	}
	step := func(by caller, w float64, passes load.Passes, d time.Duration) load.Passed {
		n := at(d)
		return passOne(t, f, m, by, level(w), grid(-4000, n), passes, n)
	}
	// Seen stopped at the gate's first pass; by the minimum off time it may
	// start, and the commissioning check starts it, then stops it.
	want(t, step(commissioning, 0, nil, 0), 0, "")
	want(t, step(commissioning, 2300, nil, 6*time.Minute), 2300, "")
	want(t, step(commissioning, 0, nil, 17*time.Minute), 0, "")
	// The control mode's start, with a pass, waits out the minimum off time
	// from that stop.
	want(t, step(control, 2300, covered, 19*time.Minute), 0, load.ReasonProtection)
	want(t, step(control, 2300, covered, 21*time.Minute), 0, load.ReasonProtection)
	want(t, step(control, 2300, covered, 22*time.Minute), 2300, "")
}

// REQ-PROTECTION-STATE-UNKNOWN-001: a gate that starts afresh, as after a
// restart, assumes what it does not know the most restrictive way, from the
// core's own protection rules: a load whose run state is unknown has just
// started and just stopped, so it is not started inside its minimum off
// time, and is left as it is rather than sent off.
func TestRestartedGateAssumesUnknownState(t *testing.T) {
	r := report(0, t0)
	r.Draw = site.Reading{} // no draw reading, and no run state reported
	r.RunState = 0
	m := loadtest.New(r)
	f := gate(t, installation(t, "protected-charger", "40", "5000"), m)
	p := passOne(t, f, m, commissioning, level(2300), grid(-4000, t0), nil, t0)
	if p.Command().Kind != load.Keep || p.Command().W > floorW || p.Reason() == "" {
		t.Errorf("a start of a load of unknown state passed as %+v (%q), want it left as it is at no more than its floor",
			p.Command(), p.Reason())
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE, DEC-CORE-PER-KIND-CONTROLLER: a
// command crosses between the core and the load interface with its kind of
// instruction kept, so an on/off command is never read as a level on the way
// to the gate and back.
func TestCoreCommandKeepsItsInstructionAcrossTheInterface(t *testing.T) {
	onOff := core.Levels{Kind: core.KindOnOff, OnW: 2300}
	for _, c := range []struct {
		name string
		core core.Command
		kind load.Kind
		w    float64
	}{
		{"a level", core.Level(1800), load.Level, 1800},
		{"off as a level", core.Level(0), load.Level, 0},
		{"a hold", core.Hold(1400), load.Keep, 1400},
		{"no command", core.NoCommand(), load.None, 0},
		{"on at its draw", onOff.OnOff(true), load.OnOff, 2300},
		{"off as on/off", onOff.OnOff(false), load.OnOff, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := load.FromCore(c.core)
			if got.Kind != c.kind || got.W != c.w {
				t.Errorf("the load interface reads %v at %v W, want kind %v at %v W", got.Kind, got.W, c.kind, c.w)
			}
			if back := got.Core(onOff); back != c.core {
				t.Errorf("the command comes back as %+v, want %+v", back, c.core)
			}
		})
	}
}
