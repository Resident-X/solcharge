package core_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
)

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1, .C2: a load found at the core's
// first decision drawing 2500 W fresh is running, though it reports stopped:
// it has just started, so a stop request then is held at its floor by its
// 5 min minimum on time, naming the device protection.
// DEC-LAYERED-PURE-DECISION-CORE, REQ-PROTECTION-STATE-UNKNOWN-001.C1
func TestFirstDecisionReportedStoppedButDrawingIsRunning(t *testing.T) {
	in := coretest.Fresh(coretest.T0)
	in.RunState, in.LoadDraw.Value = protect.Stopped, 2500
	in.Request = core.Request{Kind: core.RequestStop}
	d, st := safetycheck.New(t).Decide(protected(protect.Declared{MinOn: 5 * time.Minute}), in, core.State{}, coretest.T0)
	if d.Command != (core.Command{W: coretest.Cfg.Load.FloorW}) || d.Binding != core.BindingProtection || st.Protect.StartedAt != coretest.T0 {
		t.Fatalf("%+v, started at %s; want the floor naming %s, started at the first decision", d,
			st.Protect.StartedAt.Format(time.RFC3339), core.BindingProtection)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1, .C2: one tick on which a running
// load reports stopped while its meter still reads 2000 W is no stop of its
// own: a stop request on that tick, two minutes after it started, is held at
// its floor by its 5 min minimum on time, naming the device protection.
// DEC-LAYERED-PURE-DECISION-CORE, DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING
func TestReportedStopWhileDrawingIsNoStopOfItsOwn(t *testing.T) {
	l := coretest.Steady(t, protected(protect.Declared{MinOn: 5 * time.Minute}))
	for l.Now.Add(5 * time.Second).Before(startedAt(l).Add(2 * time.Minute)) {
		l.Tick()
	}
	l.In.RunState = protect.Stopped
	l.In.Request = core.Request{Kind: core.RequestStop}
	if d := l.Tick(); d.Command.W != coretest.Cfg.Load.FloorW || d.Binding != core.BindingProtection || l.In.LoadDraw.Value != 2000 {
		t.Fatalf("a stop request with the load reporting stopped at %v W: %+v, want the floor naming %s",
			l.In.LoadDraw.Value, d, core.BindingProtection)
	}
	if p := l.St.Protect; !p.Running || len(p.Stops) != 0 {
		t.Fatalf("protection state %+v, want it running, no stop counted", p)
	}
}

// unavailableDrawing is the steady load with a 3000 W import limit and a
// 30 min minimum on time, then unavailable while its fresh draw still reads
// 2000 W, at the grid import given; it returns that tick's decision.
func unavailableDrawing(t *testing.T, gridW float64) core.Decision {
	c := protected(protect.Declared{MinOn: 30 * time.Minute})
	c.ImportLimitW = 3000
	l := coretest.Steady(t, c)
	l.Available, l.MeterOff, l.SurplusW = false, true, -gridW // an unavailable load draws nothing in the loop's grid
	l.In.LoadDraw = coretest.R(2000, l.Now.Add(5*time.Second))
	return l.Tick()
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1: a load that becomes unavailable
// while its fresh draw still reads 2000 W, with 6000 W imported over a
// 3000 W import limit, inside its 30 min minimum on time, is reduced to off
// at once, naming the import cap, not held at its floor.
// REQ-CAP-REDUCTION-001.C4
func TestUnavailableStillDrawingIsReducedForTheImportLimit(t *testing.T) {
	if d := unavailableDrawing(t, 6000); d.Command != (core.Command{}) || d.Binding != core.BindingImportCap {
		t.Fatalf("%+v, want off naming %s", d, core.BindingImportCap)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C2: a load commanded to run before the
// core began, with nothing observed at its first decision, that is next seen
// stopped has stopped by itself: the stop counts once, then, and it is no
// longer running.
// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING, REQ-PROTECTION-STATE-UNKNOWN-001.C3
func TestStopSeenAfterAnUnobservedFirstDecisionCounts(t *testing.T) {
	c := protected(protect.Declared{MaxStops: 3, StopPeriod: time.Minute})
	chk := safetycheck.New(t)
	chk.StartFrom(core.Command{W: 2000}, coretest.T0.Add(-time.Minute))
	in := coretest.Fresh(coretest.T0)
	in.LoadDraw = coretest.R(0, time.Time{}) // never measured
	_, st := chk.Decide(c, in, core.State{Command: core.Command{W: 2000}}, coretest.T0)
	now := coretest.T0.Add(5 * time.Second)
	in = coretest.Fresh(now)
	in.RunState = protect.Stopped
	_, st = chk.Decide(c, in, st, now)
	if p := st.Protect; p.Running || !reflect.DeepEqual(p.Stops, []time.Time{now}) {
		t.Fatalf("protection state %+v, want it stopped by itself, the stop counted once at %s", p, now.Format(time.RFC3339))
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1, .C2: on every path a decision
// takes, the declared protections hold a stop the import limit did not cause,
// and import above the site's import limit reduces the load to off over them.
// Each path runs a load inside its 30 min minimum on time with a 3000 W import
// limit, under a stop of the path's own with 2500 W imported (held: at the
// floor), then with 6000 W imported (off).
// DEC-LAYERED-PURE-DECISION-CORE, REQ-CAP-REDUCTION-001.C4
func TestEveryPathIsGatedAndReducedForTheImportLimit(t *testing.T) {
	c := protected(protect.Declared{MinOn: 30 * time.Minute})
	c.ImportLimitW = 3000
	first := func(t *testing.T, gridW float64, edit func(*core.Inputs)) core.Decision {
		in := coretest.Fresh(coretest.T0)
		in.Site.Grid.Value = gridW
		edit(&in)
		d, _ := safetycheck.New(t).Decide(c, in, core.State{}, coretest.T0)
		return d
	}
	steadyAt := func(t *testing.T, gridW float64, edit func(*coretest.Loop)) core.Decision {
		l := coretest.Steady(t, c)
		edit(l)
		l.SurplusW = 2000 - gridW // the load draws 2000 W
		return l.Tick()
	}
	for _, x := range []struct {
		name           string
		decide         func(t *testing.T, gridW float64) core.Decision
		held, overBind core.Binding
	}{
		{"unavailable, still drawing", unavailableDrawing, core.BindingProtection, core.BindingImportCap},
		{"run state unknown", func(t *testing.T, gridW float64) core.Decision {
			return first(t, gridW, func(in *core.Inputs) { in.LoadDraw = coretest.R(0, time.Time{}) })
		}, core.BindingStale, core.BindingImportCap},
		{"found running, stop request", func(t *testing.T, gridW float64) core.Decision {
			return first(t, gridW, func(in *core.Inputs) {
				in.LoadDraw.Value, in.Request = 2500, core.Request{Kind: core.RequestStop}
			})
		}, core.BindingProtection, core.BindingImportCap},
		{"stop request", func(t *testing.T, gridW float64) core.Decision {
			return steadyAt(t, gridW, func(l *coretest.Loop) { l.In.Request = core.Request{Kind: core.RequestStop} })
		}, core.BindingProtection, core.BindingImportCap},
		{"forced run cut by the peak cap", func(t *testing.T, gridW float64) core.Decision {
			return steadyAt(t, gridW, func(l *coretest.Loop) {
				l.In.Request, l.In.PeakCapW = core.Request{Kind: core.RequestForced, W: 2000}, 500
			})
		}, core.BindingProtection, core.BindingImportCap},
		{"alternative engaged", func(t *testing.T, gridW float64) core.Decision {
			ac := c
			ac.Load.Alternative = true
			a := &alternativeLoop{Loop: coretest.Steady(t, ac)}
			a.In.Request, a.refusing = core.Request{Kind: core.RequestStop}, true
			for a.tick(); a.D.Binding != core.BindingAlternative; a.tick() {
				if a.Now.Sub(coretest.T0) > 10*time.Minute {
					t.Fatalf("setup: the alternative never engaged: %+v", a.D)
				}
			}
			a.SurplusW = a.Drawing() - gridW
			return a.tick()
		}, core.BindingAlternative, core.BindingAlternative},
	} {
		t.Run(x.name, func(t *testing.T) {
			if d := x.decide(t, 2500); d.Command.W != coretest.Cfg.Load.FloorW || d.Binding != x.held {
				t.Errorf("under the import limit: %+v, want held at the floor naming %s", d, x.held)
			}
			if d := x.decide(t, 6000); d.Command != (core.Command{}) || d.Binding != x.overBind {
				t.Errorf("6000 W imported: %+v, want off naming %s", d, x.overBind)
			}
		})
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1, .C2: a load commanded to run before
// the core began that is unavailable at its first decision, with no fresh
// draw showing it running, has left its running state by itself: it is
// commanded off at once, naming unavailability, not held by its 30 min
// minimum on time, and that stop counts once.
// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING, DEC-LAYERED-PURE-DECISION-CORE
func TestUnavailableLoadCommandedBeforeTheCoreBeganIsNotHeld(t *testing.T) {
	chk := safetycheck.New(t)
	chk.StartFrom(core.Command{W: 2000}, coretest.T0.Add(-time.Minute))
	in := coretest.Fresh(coretest.T0)
	in.Available = false
	d, st := chk.Decide(protected(protect.Declared{MinOn: 30 * time.Minute}), in, core.State{Command: core.Command{W: 2000}}, coretest.T0)
	if d.Command != (core.Command{}) || d.Binding != core.BindingUnavailable || !reflect.DeepEqual(st.Protect.Stops, []time.Time{coretest.T0}) {
		t.Fatalf("%+v, stops %v; want off naming %s, the stop counted once", d, st.Protect.Stops, core.BindingUnavailable)
	}
}
