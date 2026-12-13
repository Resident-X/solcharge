package core_test

import (
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
)

// protected is the test configuration with the given declared protections.
func protected(d protect.Declared) core.Config {
	c := coretest.Cfg
	c.Load.Protections = d
	return c
}

// startedAt is when the check first saw the load commanded on.
func startedAt(l *coretest.Loop) time.Time {
	for _, o := range l.C.Seen() {
		if o.Command.W > 0 {
			return o.Now
		}
	}
	l.T.Fatal("the load never started")
	return time.Time{}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1: a stop request takes effect in the
// next decision, naming the request, and holds the load off while it lasts:
// no hold of the system's own delays it. Without declared protections the
// floor hold's bound is not waited for either.
// REQ-REQUEST-PROMPTNESS-001.C1
func TestStopRequestActsAtTheNextDecision(t *testing.T) {
	l := coretest.Steady(t, coretest.Cfg)
	l.In.Request = core.Request{Kind: core.RequestStop}
	if d := l.Tick(); d.Command.W != 0 || d.Binding != core.BindingRequest {
		t.Fatalf("the decision after the stop request: %+v, want off naming %s", d, core.BindingRequest)
	}
	for range 24 {
		if d := l.Tick(); d.Command.W != 0 || d.Binding != core.BindingRequest {
			t.Fatalf("while the stop request lasts: %+v", d)
		}
	}
	if n := len(l.St.Protect.Stops); n != 1 {
		t.Errorf("stops counted: %d, want the one", n)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1: a declared minimum on time defers a
// stop request: the load is held at its floor, naming the device protection,
// and stopped at the first decision the protection allows, naming the request.
// A declared limit on stops defers a stop the same way, whatever prompts it:
// a stop request counts toward it, and the floor hold's stop that follows is
// held at the floor until the first stop leaves the window.
// REQ-REQUEST-PROMPTNESS-001.C1, REQ-PROTECTION-STATE-UNKNOWN-001.C3
func TestStopDeferredByDeclaredProtectionsTakesEffectWhenAllowed(t *testing.T) {
	t.Run("minimum on time", func(t *testing.T) {
		const minOn = 5 * time.Minute
		l := coretest.Steady(t, protected(protect.Declared{MinOn: minOn}))
		allowed := startedAt(l).Add(minOn)
		l.In.Request = core.Request{Kind: core.RequestStop}
		for l.Now.Add(5 * time.Second).Before(allowed) {
			if d := l.Tick(); d.Command.W != coretest.Cfg.Load.FloorW || d.Binding != core.BindingProtection {
				t.Fatalf("at +%s, %s before the minimum on time ends: %+v, want the floor naming %s",
					l.Now.Sub(coretest.T0), allowed.Sub(l.Now), d, core.BindingProtection)
			}
		}
		if d := l.Tick(); d.Command.W != 0 || d.Binding != core.BindingRequest {
			t.Fatalf("at the first decision the minimum on time allows (+%s): %+v, want off naming %s",
				l.Now.Sub(allowed), d, core.BindingRequest)
		}
	})
	t.Run("limit on stops", func(t *testing.T) {
		const period = 10 * time.Minute
		c := protected(protect.Declared{MaxStops: 1, StopPeriod: period})
		c.Control.FloorHoldTime = time.Minute
		l := coretest.NewLoop(t, c)
		l.SurplusW = 2200
		l.Run(3 * time.Minute)
		begun := l.St.Protect.Begun
		// The stops in the period before the core began are unknown: taken as
		// reaching the limit, so no stop until a period after it began.
		l.In.Request = core.Request{Kind: core.RequestStop}
		for l.Now.Add(5 * time.Second).Before(begun.Add(period)) {
			if d := l.Tick(); d.Command.W != coretest.Cfg.Load.FloorW || d.Binding != core.BindingProtection {
				t.Fatalf("at +%s: %+v, want the floor naming %s", l.Now.Sub(coretest.T0), d, core.BindingProtection)
			}
		}
		if d := l.Tick(); d.Command.W != 0 || d.Binding != core.BindingRequest {
			t.Fatalf("a period after the core began: %+v, want off naming %s", d, core.BindingRequest)
		}
		// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C2: the stop counts when it takes
		// effect, at the next decision, which sees the load stopped.
		if st := l.St.Protect.Stops; len(st) != 0 {
			t.Fatalf("stops counted at the command: %v, want none until the load is seen stopped", st)
		}
		l.In.Request = core.Request{}
		l.Tick()
		first := l.Now
		if st := l.St.Protect.Stops; len(st) != 1 || st[0] != first {
			t.Fatalf("stops %v, want the stop counted once, when the load is seen stopped at %s", st, first.Format(time.RFC3339))
		}
		l.Run(3 * time.Minute) // started again on the surplus
		if l.D.Command.W == 0 {
			t.Fatalf("not started again: %+v", l.D)
		}
		l.SurplusW = 500 // the floor hold's stop, a minute on, waits for the first stop to leave the window
		sawHeld := false
		for l.Now.Add(5 * time.Second).Before(first.Add(period)) {
			d := l.Tick()
			if d.Command.W == 0 {
				t.Fatalf("stopped at +%s after the first stop, inside the %s window", l.Now.Sub(first), period)
			}
			sawHeld = sawHeld || d.Binding == core.BindingProtection && d.Command.W == coretest.Cfg.Load.FloorW
		}
		if !sawHeld {
			t.Error("the floor hold's stop was never held by the limit on stops")
		}
		if d := l.Tick(); d.Command.W != 0 || d.Binding != core.BindingNoSustainedSurplus {
			t.Fatalf("once the first stop left the window: %+v, want off naming %s", d, core.BindingNoSustainedSurplus)
		}
		l.Tick() // the load is seen stopped
		if st := l.St.Protect.Stops; len(st) != 1 || st[0] != l.Now {
			t.Errorf("stops in the window: %v, want only the floor hold's, at %s", st, l.Now.Format(time.RFC3339))
		}
	})
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1: a forced run starts at once at its
// set power, on no surplus at all, without waiting for sustained surplus, and
// names the request; on ample surplus it holds its set power rather than
// rising above it. A load above the set power is brought down to it.
// REQ-REQUEST-PROMPTNESS-001.C2
func TestForcedRunStartsAtOnceAndHoldsItsSetPower(t *testing.T) {
	l := coretest.NewLoop(t, coretest.Cfg)
	l.SurplusW = -500 // importing already
	l.In.Request = core.Request{Kind: core.RequestForced, W: 3000}
	if d := l.Tick(); d.Command.W != 3000 || d.Binding != core.BindingRequest {
		t.Fatalf("the first decision of the forced run: %+v, want 3000 W naming %s", d, core.BindingRequest)
	}
	l.SurplusW = 9000
	for range 36 {
		if d := l.Tick(); d.Command.W != 3000 || d.Binding != core.BindingRequest {
			t.Fatalf("on ample surplus at +%s: %+v, want 3000 W held naming %s", l.Now.Sub(coretest.T0), d, core.BindingRequest)
		}
	}
	l.In.Request = core.Request{}
	l.Run(3 * time.Minute)
	if l.D.Command.W <= 3000 {
		t.Fatalf("after the forced run, on 9000 W of surplus: %+v", l.D)
	}
	l.In.Request = core.Request{Kind: core.RequestForced, W: 2000}
	if d := l.Tick(); d.Command.W != 2000 || d.Binding != core.BindingRequest {
		t.Fatalf("a forced run below the running level: %+v, want 2000 W naming %s", d, core.BindingRequest)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1: the system's own minimum off hold
// holds an automatic start from surplus alone after the core stopped the load
// on its own, naming a lack of sustained surplus; it gives way at once to a
// forced run and to a guaranteed draw.
// REQ-REQUEST-PROMPTNESS-001.C2
func TestMinimumOffHoldGivesWayToARequest(t *testing.T) {
	c := coretest.Cfg
	c.MinOffHold = 10 * time.Minute
	for _, way := range []string{"forced run", "guaranteed draw"} {
		t.Run(way, func(t *testing.T) {
			l := coretest.Steady(t, c)
			l.SurplusW = 500
			l.Until(time.Minute, "")   // cut to the floor
			l.Until(6*time.Minute, "") // stopped at the floor hold's bound
			if l.D.Command.W != 0 {
				t.Fatalf("setup: %+v", l.D)
			}
			stopped := l.Now
			l.SurplusW = 4000
			l.Run(coretest.Cfg.Control.StartTime + 30*time.Second) // the stop confirmed and the start time passed
			for l.Now.Sub(stopped) < 3*time.Minute {
				if d := l.Tick(); d.Command.W != 0 || d.Binding != core.BindingNoSustainedSurplus {
					t.Fatalf("at +%s after the automatic stop: %+v, want held off naming %s", l.Now.Sub(stopped), d,
						core.BindingNoSustainedSurplus)
				}
			}
			if way == "forced run" {
				l.In.Request = core.Request{Kind: core.RequestForced, W: 2000}
			} else {
				l.AllowanceW = 2000
			}
			if d := l.Tick(); d.Command.W < 2000 {
				t.Fatalf("the %s inside the minimum off hold: %+v, want it started at once", way, d)
			}
		})
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1: a forced run neither starts while
// the site's measurement is stale or missing, nor raises before the load's
// last change is confirmed, and its start is limited to the headroom under
// the lowest import cap in force; each is named.
// REQ-RAISE-UNDER-CAP-001.C1, REQ-REQUEST-PROMPTNESS-001.C2
func TestForcedRunWaitsForFreshDataConfirmationAndCapHeadroom(t *testing.T) {
	forced := core.Request{Kind: core.RequestForced, W: 5000}
	t.Run("stale", func(t *testing.T) {
		l := coretest.NewLoop(t, coretest.Cfg)
		l.GridOff = true
		l.In.Request = forced
		for range 12 {
			if d := l.Tick(); d.Command.W != 0 || d.Binding != core.BindingStale {
				t.Fatalf("no site measurement: %+v, want off naming %s", d, core.BindingStale)
			}
		}
	})
	t.Run("unconfirmed", func(t *testing.T) {
		l := coretest.Steady(t, coretest.Cfg)
		l.FollowLag = 20 * time.Second // the load keeps its old draw for 20 s after a change
		l.SurplusW = 1000
		l.Tick() // cut to the floor
		cut := l.Now
		l.In.Request = forced
		for d := l.Tick(); d.Command.W == coretest.Cfg.Load.FloorW; d = l.Tick() {
			if d.Binding != core.BindingUnconfirmed {
				t.Fatalf("at +%s after the cut: %+v, want the floor held naming %s", l.Now.Sub(cut), d, core.BindingUnconfirmed)
			}
		}
		if l.D.Command.W != 5000 || l.D.Binding != core.BindingRequest || l.Now.Sub(cut) <= 20*time.Second {
			t.Fatalf("at +%s after the cut: %+v, want 5000 W naming %s once the load is seen to follow the cut",
				l.Now.Sub(cut), l.D, core.BindingRequest)
		}
	})
	t.Run("cap headroom", func(t *testing.T) {
		l := coretest.NewLoop(t, coretest.Cfg)
		l.In.PeakCapW, l.SurplusW = 2500, -500 // 500 W of house import: 2000 W of headroom
		l.In.Request = forced
		d := l.Tick()
		if d.Command.W != 2000 || d.Binding != core.BindingImportCap {
			t.Fatalf("a forced run under a 2500 W cap with 500 W imported: %+v, want 2000 W naming %s", d, core.BindingImportCap)
		}
	})
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1: import above the site's import
// limit reduces the load to off inside its minimum on time, naming the import
// cap; import above the peak-import cap only reduces it to its floor there,
// naming the device protection. Stale data stops a load only once its
// minimum on time allows, and is named over the protection meanwhile.
// REQ-CAP-REDUCTION-001.C4
func TestImportLimitOverridesProtectionsAndThePeakCapDoesNot(t *testing.T) {
	c := protected(protect.Declared{MinOn: time.Hour})
	c.ImportLimitW = 4000
	for _, x := range []struct {
		name     string
		surplusW float64
		wantW    float64
		want     core.Binding
	}{
		{"above the peak cap only", -1000, coretest.Cfg.Load.FloorW, core.BindingProtection}, // grid 3000 W
		{"above the site's import limit", -3000, 0, core.BindingImportCap},                   // grid 5000 W
	} {
		t.Run(x.name, func(t *testing.T) {
			l := coretest.Steady(t, c)
			l.In.PeakCapW = 500
			l.SurplusW = x.surplusW
			if d := l.Tick(); d.Command.W != x.wantW || d.Binding != x.want {
				t.Fatalf("%+v, want %v W naming %s", d, x.wantW, x.want)
			}
		})
	}
	t.Run("stale grace", func(t *testing.T) {
		const minOn = 8 * time.Minute
		l := coretest.Steady(t, protected(protect.Declared{MinOn: minOn}))
		allowed := startedAt(l).Add(minOn)
		l.GridOff = true
		for l.Tick().Binding != core.BindingStale { // the grid reading goes stale a minute on
		}
		if grace := l.Now.Add(coretest.Cfg.StaleGrace); !grace.Before(allowed) {
			t.Fatalf("setup: the stale grace ends at +%s, not inside the minimum on time", grace.Sub(coretest.T0))
		}
		for l.Now.Add(5 * time.Second).Before(allowed) {
			if d := l.Tick(); d.Command.W != coretest.Cfg.Load.FloorW || d.Binding != core.BindingStale {
				t.Fatalf("at +%s on stale data: %+v, want the floor naming %s", l.Now.Sub(coretest.T0), d, core.BindingStale)
			}
		}
		if d := l.Tick(); d.Command.W != 0 || d.Binding != core.BindingStale {
			t.Fatalf("once the minimum on time allows: %+v, want off naming %s", d, core.BindingStale)
		}
	})
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1: on a tie the import limit is named
// over a device protection: a site import limit whose reduction lands exactly
// on the floor a declared minimum on time also holds names the import limit;
// the protection alone at the floor names the device protection.
// REQ-CAP-REDUCTION-001.C4
func TestImportLimitIsNamedOnATieWithAProtectionAtTheFloor(t *testing.T) {
	for _, x := range []struct {
		name   string
		limitW float64
		want   core.Binding
	}{
		{"import limit and protection both at the floor", 2400, core.BindingImportCap}, // grid 3000 W
		{"protection alone at the floor", 2600, core.BindingProtection},
	} {
		t.Run(x.name, func(t *testing.T) {
			c := protected(protect.Declared{MinOn: time.Hour})
			c.ImportLimitW = x.limitW
			l := coretest.Steady(t, c)
			l.In.PeakCapW = 500
			l.SurplusW = -1000
			if d := l.Tick(); d.Command.W != coretest.Cfg.Load.FloorW || d.Binding != x.want {
				t.Fatalf("%+v, want the floor naming %s", d, x.want)
			}
		})
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1: a declared minimum off time refuses
// a start, naming the device protection, until it has passed since the stop.
func TestMinimumOffTimeRefusesAStart(t *testing.T) {
	const minOff = 4 * time.Minute
	l := coretest.NewLoop(t, protected(protect.Declared{MinOff: minOff}))
	l.SurplusW = 2200
	l.Run(6 * time.Minute) // found stopped, so started only once the minimum off time from the core's start passed
	if l.D.Command.W == 0 {
		t.Fatalf("setup: %+v", l.D)
	}
	l.In.Request = core.Request{Kind: core.RequestStop}
	l.Tick()
	stopped := l.Now
	l.In.Request = core.Request{Kind: core.RequestForced, W: 2000}
	l.Run(coretest.Cfg.Control.ResponseTime) // the stop confirmed
	for l.Now.Add(5 * time.Second).Before(stopped.Add(minOff)) {
		if d := l.Tick(); d.Command.W != 0 || d.Binding != core.BindingProtection {
			t.Fatalf("at +%s after the stop: %+v, want off naming %s", l.Now.Sub(stopped), d, core.BindingProtection)
		}
	}
	if d := l.Tick(); d.Command.W != 2000 || d.Binding != core.BindingRequest {
		t.Fatalf("once the minimum off time has passed: %+v, want 2000 W naming %s", d, core.BindingRequest)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C2: after the core starts, a load that
// reports running is taken as having just started: taken over at no more than
// its floor, and stopped, here by the floor hold's bound, only once its
// minimum on time has passed since the core started. Restarting the core
// every three minutes never stops it.
// REQ-PROTECTION-STATE-UNKNOWN-001.C1
func TestRestartTakesARunningLoadAsJustStarted(t *testing.T) {
	const minOn = 10 * time.Minute
	c := protected(protect.Declared{MinOn: minOn})
	l := coretest.NewLoop(t, c)
	l.SurplusW, l.SelfW, l.In.RunState = 9000, 7000, protect.Running
	if d := l.Tick(); d.Command.W != coretest.Cfg.Load.FloorW {
		t.Fatalf("the first decision for a load found running: %+v, want its floor", d)
	}
	l.SelfW = 0
	l.SurplusW = 0
	for l.Now.Sub(coretest.T0) < minOn {
		if d := l.Tick(); d.Command.W == 0 {
			t.Fatalf("stopped at +%s, inside the minimum on time from the core's start", l.Now.Sub(coretest.T0))
		}
	}
	l.Until(time.Minute, "")
	if l.D.Command.W != 0 {
		t.Fatalf("not stopped once the minimum on time passed: %+v", l.D)
	}

	// Restarts: each a fresh core and a fresh check, the load found running.
	var st core.State
	now := coretest.T0
	for restart := range 10 {
		chk := safetycheck.New(t)
		st = core.State{}
		for k := range 36 {
			now = now.Add(5 * time.Second)
			in := coretest.Fresh(now)
			in.Site.Grid.Value, in.LoadDraw.Value, in.RunState = 500, coretest.Cfg.Load.FloorW, protect.Running
			d, next := chk.Decide(c, in, st, now)
			if d.Command.W == 0 {
				t.Fatalf("restart %d, tick %d: stopped %s after the core started, inside the minimum on time", restart, k, time.Duration(k+1)*5*time.Second)
			}
			st = next
		}
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C2: after the core starts, a load found
// stopped, by its report or by a fresh draw at most the tolerance, is taken as
// having just stopped: on ample surplus it starts only once its minimum off
// time has passed, naming the device protection meanwhile. Restarting the
// core every three minutes never starts it.
// REQ-PROTECTION-STATE-UNKNOWN-001.C2
func TestRestartTakesAStoppedLoadAsJustStopped(t *testing.T) {
	const minOff = 5 * time.Minute
	c := protected(protect.Declared{MinOff: minOff})
	for _, report := range []protect.Found{protect.Stopped, protect.Unknown} {
		l := coretest.NewLoop(t, c)
		l.SurplusW, l.In.RunState = 9000, report
		sawHeld := false
		for l.Now.Add(5 * time.Second).Before(coretest.T0.Add(5 * time.Second).Add(minOff)) {
			d := l.Tick()
			if d.Command.W != 0 {
				t.Fatalf("report %v: started at +%s, inside the minimum off time from the core's start", report, l.Now.Sub(coretest.T0))
			}
			sawHeld = sawHeld || d.Binding == core.BindingProtection
		}
		if !sawHeld {
			t.Errorf("report %v: the start was never named as held by the device protection", report)
		}
		if d := l.Tick(); d.Command.W == 0 {
			t.Fatalf("report %v: not started once the minimum off time passed: %+v", report, d)
		}
	}
	var st core.State
	now := coretest.T0
	for restart := range 10 {
		chk := safetycheck.New(t)
		st = core.State{}
		for range 36 {
			now = now.Add(5 * time.Second)
			in := coretest.Fresh(now)
			in.Site.Grid.Value, in.RunState = -9000, protect.Stopped
			d, next := chk.Decide(c, in, st, now)
			if d.Command.W != 0 {
				t.Fatalf("restart %d: started inside the minimum off time from the core's start", restart)
			}
			st = next
		}
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C2: a load found drawing above the
// tolerance on its own, with no report, is taken as running: where the core
// would leave it off, its minimum on time keeps it running at its floor,
// naming the device protection. Its run state is known, so the command is its
// floor, not one that leaves whether it runs unchanged.
// REQ-PROTECTION-STATE-UNKNOWN-001.C1
func TestRestartTakesALoadDrawingOnItsOwnAsJustStarted(t *testing.T) {
	l := coretest.NewLoop(t, protected(protect.Declared{MinOn: 10 * time.Minute}))
	l.SurplusW, l.SelfW = 0, 3000
	d := l.Tick()
	if d.Command != (core.Command{W: coretest.Cfg.Load.FloorW}) || d.Binding != core.BindingProtection {
		t.Fatalf("the first decision: %+v, want its floor, naming %s", d, core.BindingProtection)
	}
	if !l.St.Protect.Running || l.St.Protect.StartedAt != l.Now {
		t.Errorf("protection state %+v, want it running since the core started", l.St.Protect)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C2: a load found drawing above the
// tolerance on its own while the grid reading is missing is held at its floor
// for its minimum on time, and the independent check passes that command: the
// load found running by its draw is taken as drawing at least its floor, as
// one that reports running is, so the floor is no raise on missing data.
// REQ-PROTECTION-STATE-UNKNOWN-001.C1
func TestRestartHoldsALoadDrawingOnItsOwnAtItsFloorWithTheGridMissing(t *testing.T) {
	l := coretest.NewLoop(t, protected(protect.Declared{MinOn: 5 * time.Minute}))
	l.GridOff, l.SelfW = true, 3000
	if d := l.Tick(); d.Command != (core.Command{W: coretest.Cfg.Load.FloorW}) {
		t.Fatalf("the first decision: %+v, want its floor", d)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C2: a stop the core commands is counted
// no later than the load's next start, even when the load's meter is silent
// until the tick the core starts it again: the first reading showing it
// stopped and the start on the same tick count the stop once, so a second
// stop inside the period is held by the limit on stops.
// REQ-PROTECTION-STATE-UNKNOWN-001.C3
func TestStopSeenOnTheTickOfTheNextStartCounts(t *testing.T) {
	const period = 10 * time.Minute
	l := coretest.NewLoop(t, protected(protect.Declared{MaxStops: 1, StopPeriod: period}))
	l.SurplusW = 2200
	for l.Now.Before(coretest.T0.Add(period + time.Minute)) {
		l.Tick()
	}
	if l.D.Command.W != 2000 {
		t.Fatalf("setup: %+v, want running at 2000 W past the first period", l.D)
	}
	l.In.Request = core.Request{Kind: core.RequestStop}
	if d := l.Tick(); d.Command.W != 0 {
		t.Fatalf("the stop request: %+v, want off", d)
	}
	stopped := l.Now
	l.In.Request = core.Request{}
	l.MeterOff = true
	for l.Now.Before(stopped.Add(2 * time.Minute)) {
		if d := l.Tick(); d.Command.W != 0 {
			t.Fatalf("started at +%s while the meter is silent: %+v", l.Now.Sub(stopped), d)
		}
	}
	l.MeterOff = false
	if d := l.Tick(); d.Command.W == 0 {
		t.Fatalf("setup: not started on the first reading showing it stopped: %+v", d)
	}
	if st := l.St.Protect.Stops; len(st) != 1 {
		t.Fatalf("stops %v, want the stop counted once, by the start at %s", st, l.Now.Format(time.RFC3339))
	}
	l.In.Request = core.Request{Kind: core.RequestStop}
	if d := l.Tick(); d.Command.W != coretest.Cfg.Load.FloorW || d.Binding != core.BindingProtection {
		t.Fatalf("a second stop request inside the period: %+v, want the floor naming %s", d, core.BindingProtection)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C2: a load whose run state is not
// reported and whose draw is not measured is held to both its minimum on and
// off times: every decision leaves whether it runs unchanged, at no more than
// its floor, however often the core restarts, until its state is known. Once
// it reports running it is taken as having started when the core began.
// REQ-PROTECTION-STATE-UNKNOWN-001.C1, REQ-PROTECTION-STATE-UNKNOWN-001.C2
func TestUnknownRunStateIsHeldToBoth(t *testing.T) {
	c := protected(protect.Declared{MinOn: 10 * time.Minute, MinOff: 10 * time.Minute})
	keep := core.Command{W: coretest.Cfg.Load.FloorW, Keep: true}
	now := coretest.T0
	for restart := range 5 {
		chk := safetycheck.New(t)
		st := core.State{}
		for k := range 24 {
			now = now.Add(5 * time.Second)
			in := coretest.Fresh(now)
			in.LoadDraw = coretest.R(0, time.Time{}) // never measured
			in.Site.Grid.Value = []float64{-9000, 3000}[k%2]
			d, next := chk.Decide(c, in, st, now)
			if d.Command != keep || d.Binding != core.BindingStale {
				t.Fatalf("restart %d, tick %d: %+v, want whether it runs kept at its floor, naming %s", restart, k, d, core.BindingStale)
			}
			st = next
		}
	}
	chk := safetycheck.New(t)
	st := core.State{}
	in := coretest.Fresh(now)
	in.LoadDraw = coretest.R(0, time.Time{})
	d, st := chk.Decide(c, in, st, now)
	begun := now
	now = now.Add(5 * time.Second)
	in = coretest.Fresh(now)
	in.LoadDraw, in.RunState, in.Site.Grid.Value = coretest.R(coretest.Cfg.Load.FloorW, now), protect.Running, 3000
	d, st = chk.Decide(c, in, st, now)
	if d.Command.Keep || d.Command.W != coretest.Cfg.Load.FloorW || !st.Protect.Running || st.Protect.StartedAt != begun {
		t.Fatalf("once it reports running: %+v, state %+v; want it at its floor, running since %s", d, st.Protect, begun)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1: a load whose run state is unknown
// is held to both its minimum on and off times only while they forbid a
// change. A stop request, or the stop the stale-data rules decide, takes
// effect at the first decision its minimum on time allows, and the load
// stays off; import above the site's import limit stops it at once, against
// its protections.
// REQ-PROTECTION-STATE-UNKNOWN-001.C1, REQ-REQUEST-PROMPTNESS-001.C1, REQ-CAP-REDUCTION-001.C4
func TestUnknownRunStateStopsOnceAllowedOrForTheImportLimit(t *testing.T) {
	const minOn = time.Minute
	c := protected(protect.Declared{MinOn: minOn, MinOff: minOn})
	c.ImportLimitW = 5000
	keep := core.Command{W: coretest.Cfg.Load.FloorW, Keep: true}
	for _, x := range []struct {
		name  string
		req   core.RequestKind
		gridW float64
		held  time.Duration // how long it is kept as it is
	}{
		{"a stop request", core.RequestStop, -3000, minOn},
		{"the stale-data stop", core.RequestNone, -3000, minOn},
		{"import above the site's import limit", core.RequestNone, 8000, 0},
	} {
		chk := safetycheck.New(t)
		st := core.State{}
		stoppedAt := time.Time{}
		for now := coretest.T0; now.Before(coretest.T0.Add(minOn + time.Minute)); now = now.Add(5 * time.Second) {
			in := coretest.Fresh(now)
			in.LoadDraw = coretest.R(0, time.Time{}) // never measured
			in.Site.Grid.Value = x.gridW
			in.Request = core.Request{Kind: x.req}
			var d core.Decision
			d, st = chk.Decide(c, in, st, now)
			switch {
			case now.Sub(coretest.T0) < x.held:
				if d.Command != keep {
					t.Fatalf("%s at +%s, inside the minimum on time: %+v, want whether it runs kept at its floor", x.name, now.Sub(coretest.T0), d)
				}
			case d.Command != (core.Command{}):
				t.Fatalf("%s at +%s: %+v, want off", x.name, now.Sub(coretest.T0), d)
			case stoppedAt.IsZero():
				stoppedAt = now
			}
		}
		if want := coretest.T0.Add(x.held); stoppedAt != want {
			t.Errorf("%s: stopped at +%s, want at +%s", x.name, stoppedAt.Sub(coretest.T0), want.Sub(coretest.T0))
		}
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1, .C2: a load that becomes
// unavailable inside its minimum on time has left its running state by
// itself once no fresh draw shows it still running: it is then commanded off
// at once, naming unavailability, which the safety check passes, and that
// stop counts once toward its limit on stops: a stop request inside the
// period after it is held by the limit. While its fresh draw still reads as
// running, a command to off would stop it, so its minimum on time holds it
// at its floor.
// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING, REQ-PROTECTION-STATE-UNKNOWN-001.C3
func TestUnavailableLoadIsNotHeldAndItsStopCounts(t *testing.T) {
	const minOn, period = 5 * time.Minute, 15 * time.Minute
	l := coretest.Steady(t, protected(protect.Declared{MinOn: minOn, MaxStops: 1, StopPeriod: period}))
	if l.Now.Sub(startedAt(l)) >= minOn {
		t.Fatalf("setup: running %s, not inside the minimum on time", l.Now.Sub(startedAt(l)))
	}
	l.Available, l.MeterHeld = false, true // the load's reading still shows its draw
	if d := l.Tick(); d.Command.W != coretest.Cfg.Load.FloorW || d.Binding != core.BindingProtection {
		t.Fatalf("unavailable, its fresh draw still running: %+v, want the floor naming %s", d, core.BindingProtection)
	}
	if d := l.Tick(); d.Command != (core.Command{}) || d.Binding != core.BindingUnavailable {
		t.Fatalf("unavailable, its draw stopped: %+v, want off naming %s", d, core.BindingUnavailable)
	}
	left := l.Now
	if st := l.St.Protect.Stops; len(st) != 1 || st[0] != left {
		t.Fatalf("stops %v, want the stop counted once, at %s", st, left.Format(time.RFC3339))
	}
	l.Available = true
	for l.Now.Before(l.St.Protect.Begun.Add(period)) {
		l.Tick()
	}
	if st := l.St.Protect.Stops; len(st) != 1 {
		t.Fatalf("stops %v, want the one stop it made leaving its running state", st)
	}
	if l.D.Command.W == 0 || !l.Now.Before(left.Add(period)) {
		t.Fatalf("setup at +%s: %+v, want running again inside the period after it left", l.Now.Sub(coretest.T0), l.D)
	}
	l.In.Request = core.Request{Kind: core.RequestStop}
	if d := l.Tick(); d.Command.W != coretest.Cfg.Load.FloorW || d.Binding != core.BindingProtection {
		t.Fatalf("a stop request inside the period after it left: %+v, want the floor naming %s", d, core.BindingProtection)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C3: once the load is seen to apply its
// commands at a coarser resolution than configured, here whole 230 W steps
// for a configured 100 W, it is commanded only at whole steps of it, rounded
// down, at or below what the configured resolution would give, from then on,
// though it is observed only once.
// REQ-OBSERVED-ONLY-TIGHTENS-001.C1
func TestCoarserResolutionIsCommandedCoarsely(t *testing.T) {
	plain, coarse := coretest.NewLoop(t, coretest.Cfg), coretest.NewLoop(t, coretest.Cfg)
	plain.SurplusW, coarse.SurplusW = 4000, 4000
	coarse.In.Observed.StepW = 230
	for k := range 72 {
		p, d := plain.Tick(), coarse.Tick()
		coarse.In.Observed = core.Observed{}
		if w := d.Command.W; w > 0 && w != coretest.Cfg.Load.FloorW && math.Mod(w, 230) != 0 {
			t.Fatalf("tick %d: commanded %v W, not a whole number of 230 W steps", k, w)
		}
		if d.Command.W > p.Command.W {
			t.Fatalf("tick %d: commanded %v W, above the %v W the configured resolution gives", k, d.Command.W, p.Command.W)
		}
	}
	if coarse.D.Command.W != math.Floor(plain.D.Command.W/230)*230 {
		t.Errorf("settled at %v W where the configured resolution gives %v W", coarse.D.Command.W, plain.D.Command.W)
	}
	plain.SurplusW, coarse.SurplusW = 9000, 9000 // up to the 7400 W maximum, not a whole number of 230 W steps
	plain.Run(4 * time.Minute)
	coarse.Run(4 * time.Minute)
	if plain.D.Command.W != coretest.Cfg.Control.MaxW || coarse.D.Command.W != 7360 {
		t.Errorf("at the maximum: %v W, and %v W with the configured resolution; want 7360 W and %v W",
			coarse.D.Command.W, plain.D.Command.W, coretest.Cfg.Control.MaxW)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C3: an observed coarser resolution
// only ever lowers a command, a guaranteed draw's included: a forced run of
// 3500 W, rounded up at the configured 100 W step, is then brought down to
// whole 1000 W steps, so commanded 3000 W, never 4000 W; a minimum-power
// allowance of 1500 W is commanded at the 1400 W floor, never 2000 W.
// REQ-OBSERVED-ONLY-TIGHTENS-001.C1, SOL-CORE-CUTS-CAPS-HOLDS.C6
func TestCoarserResolutionNeverRaisesAGuaranteedDraw(t *testing.T) {
	l := coretest.Steady(t, coretest.Cfg)
	l.In.Observed.StepW = 1000
	l.In.Request = core.Request{Kind: core.RequestForced, W: 3500}
	l.SurplusW = 9000
	for k := range 24 {
		if d := l.Tick(); d.Command.W > 3500 {
			t.Fatalf("forced run, tick %d: %+v, above its 3500 W set power", k, d)
		}
	}
	if l.D.Command.W != 3000 || l.D.Binding != core.BindingRequest {
		t.Fatalf("forced run: %+v, want 3000 W naming %s", l.D, core.BindingRequest)
	}
	g := coretest.NewLoop(t, coretest.Cfg)
	g.In.Observed.StepW = 1000
	g.AllowanceW, g.SurplusW = 1500, 0
	for k := range 24 {
		if d := g.Tick(); d.Command.W > 1500 {
			t.Fatalf("minimum-power allowance, tick %d: %+v, above the 1500 W allowance", k, d)
		}
	}
	if g.D.Command.W != coretest.Cfg.Load.FloorW {
		t.Fatalf("minimum-power allowance: %+v, want the %v W floor", g.D, coretest.Cfg.Load.FloorW)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C3: an observed maximum above the
// configured one, a finer resolution, a faster response and a higher reading
// of the load's draw are each reported in the decision, with the observed and
// configured values, and none is applied: the commands are those given with
// no observation.
// REQ-OBSERVED-ONLY-TIGHTENS-001.C2
func TestLooserObservationsAreReportedNotApplied(t *testing.T) {
	plain, seen := coretest.NewLoop(t, coretest.Cfg), coretest.NewLoop(t, coretest.Cfg)
	plain.SurplusW, seen.SurplusW = 9000, 9000
	seen.In.Observed = core.Observed{MaxW: 11000, StepW: 50, ResponseTime: 2 * time.Second, DrawScale: 1.05}
	want := []core.Report{
		{What: core.ReportMaximum, Observed: 11000, Configured: coretest.Cfg.Control.MaxW},
		{What: core.ReportResolution, Observed: 50, Configured: coretest.Cfg.Control.StepW},
		{What: core.ReportResponse, Observed: 2, Configured: coretest.Cfg.Control.ResponseTime.Seconds()},
		{What: core.ReportDrawScale, Observed: 1.05, Configured: 1},
	}
	for k := range 72 {
		p, d := plain.Tick(), seen.Tick()
		if d.Command != p.Command || d.Binding != p.Binding {
			t.Fatalf("tick %d: %+v with the observations, %+v without: they were applied", k, d, p)
		}
		if !reflect.DeepEqual(d.Reports, want) {
			t.Fatalf("tick %d: reports %+v, want %+v", k, d.Reports, want)
		}
		if len(p.Reports) != 0 {
			t.Fatalf("tick %d: reports %+v with nothing observed", k, p.Reports)
		}
	}
	if seen.D.Command.W != coretest.Cfg.Control.MaxW {
		t.Errorf("settled at %v W, want the configured %v W maximum", seen.D.Command.W, coretest.Cfg.Control.MaxW)
	}
	tighter := coretest.NewLoop(t, coretest.Cfg)
	tighter.SurplusW = 9000
	tighter.In.Observed = core.Observed{MaxW: 5000, ResponseTime: 20 * time.Second, DrawScale: 0.95}
	if d := tighter.Tick(); len(d.Reports) != 0 {
		t.Errorf("tightening observations reported as looser: %+v", d.Reports)
	}
}

// alternativeLoop is a load running steadily at 2000 W whose device type
// declares an alternative reduction. While the decision names the
// alternative, the load's draw falls to the command after the alternative's
// own delay; until then a refusing load draws what it drew.
type alternativeLoop struct {
	*coretest.Loop
	refusing bool
	engaged  time.Time
}

func newAlternativeLoop(t *testing.T) *alternativeLoop {
	c := coretest.Cfg
	c.Load.Alternative = true
	return &alternativeLoop{Loop: coretest.Steady(t, c)}
}

func (a *alternativeLoop) tick() core.Decision {
	a.T.Helper()
	switch {
	case a.D.Binding == core.BindingAlternative && a.engaged.IsZero():
		a.engaged = a.Now
	case a.D.Binding != core.BindingAlternative:
		a.engaged = time.Time{}
	}
	if a.refusing && !a.engaged.IsZero() && a.Now.Sub(a.engaged) >= 5*time.Second {
		a.refusing, a.IgnoreW = false, 0
	}
	if a.refusing {
		a.IgnoreW = 2000
	}
	return a.Loop.Tick()
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C4: a stop the load refuses, by its
// report or by drawing on past its declared response time, is pursued by the
// declared alternative within the load's response time and one decision: the
// decision names the alternative, the load's measured draw falls, and the
// stop counts once. The alternative is released at the next decision that
// commands a higher draw and holds no later command below what the core
// decides; a new refusal engages it again. A load whose device type declares
// no alternative is never pursued by one.
// REQ-REFUSED-REDUCTION-001.C1, REQ-REFUSED-REDUCTION-001.C2, REQ-PROTECTION-STATE-UNKNOWN-001.C3
func TestRefusedStopIsPursuedByTheAlternativeAndReleased(t *testing.T) {
	for _, reported := range []bool{true, false} {
		a := newAlternativeLoop(t)
		for round := range 2 {
			a.In.Request = core.Request{Kind: core.RequestStop}
			a.refusing = true
			if d := a.tick(); d.Command.W != 0 || d.Binding != core.BindingRequest {
				t.Fatalf("reported %v, round %d: the stop: %+v", reported, round, d)
			}
			stopped := a.Now
			a.In.Refused = reported
			for a.D.Binding != core.BindingAlternative {
				if a.Now.Sub(stopped) > coretest.Cfg.Control.ResponseTime+5*time.Second {
					t.Fatalf("reported %v, round %d: no alternative %s after the refused stop: %+v", reported, round,
						a.Now.Sub(stopped), a.D)
				}
				a.tick()
			}
			engaged := a.Now
			a.In.Refused = false
			if a.D.Command.W != 0 {
				t.Fatalf("reported %v, round %d: engaged at %v W", reported, round, a.D.Command.W)
			}
			for a.In.LoadDraw.Value > coretest.Cfg.Control.ToleranceW {
				if a.Now.Sub(stopped) > time.Minute {
					t.Fatalf("reported %v, round %d: the load's draw did not fall: %+v", reported, round, a.In.LoadDraw)
				}
				if d := a.tick(); d.Binding != core.BindingAlternative || d.Command.W != 0 {
					t.Fatalf("reported %v, round %d: while engaged: %+v", reported, round, d)
				}
			}
			// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C2: the refused stop counts once,
			// when the alternative takes effect, not when it was commanded.
			if st := a.St.Protect.Stops; a.St.Protect.StoppedAt != stopped || len(st) != 1 || st[0] != engaged {
				t.Fatalf("reported %v, round %d: stops %v, last stopped at %s; want the refused stop counted once, at %s, when the alternative engaged",
					reported, round, st, a.St.Protect.StoppedAt.Format(time.RFC3339), engaged.Format(time.RFC3339))
			}
			a.In.Request = core.Request{}
			released := false
			for range 60 {
				d := a.tick()
				if d.Command.W > 0 {
					if d.Binding == core.BindingAlternative {
						t.Fatalf("reported %v, round %d: a higher draw still names the alternative: %+v", reported, round, d)
					}
					released = true
				}
			}
			if !released || a.D.Command.W != 2000 {
				t.Fatalf("reported %v, round %d: after the request ended: %+v, want back at 2000 W", reported, round, a.D)
			}
		}
	}
	l := coretest.Steady(t, coretest.Cfg) // no alternative declared
	l.In.Request, l.IgnoreW, l.In.Refused = core.Request{Kind: core.RequestStop}, 2000, true
	for range 12 {
		if d := l.Tick(); d.Binding == core.BindingAlternative {
			t.Fatalf("an alternative pursued for a load that declares none: %+v", d)
		}
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C4: a refused reduction, not only a
// refused stop, is pursued by the declared alternative: a load steady at
// 3800 W keeps drawing 3800 W after an import cut lowers its command; past
// its declared response time and within one decision more the decision names
// the alternative, and goes on naming it while engaged, until the core
// decides a higher draw, which releases it.
// REQ-REFUSED-REDUCTION-001.C1, REQ-REFUSED-REDUCTION-001.C2
func TestRefusedReductionIsPursuedByTheAlternativeAndReleased(t *testing.T) {
	c := coretest.Cfg
	c.Load.Alternative = true
	l := coretest.Steady(t, c)
	l.SurplusW = 3950
	l.Run(3 * time.Minute)
	if l.D.Command.W != 3800 {
		t.Fatalf("setup: %+v, want steady at 3800 W", l.D)
	}
	l.IgnoreW, l.SurplusW = 3800, 1500 // the load refuses what follows
	for l.D.Command.W >= 3800 {
		if l.Now.Sub(coretest.T0) > 10*time.Minute {
			t.Fatalf("no import cut: %+v", l.D)
		}
		l.Tick()
	}
	reduced, reducedW := l.Now, l.D.Command.W
	if !(reducedW > 0) {
		t.Fatalf("setup: the cut stopped the load: %+v", l.D)
	}
	for l.D.Binding != core.BindingAlternative {
		if l.Now.Sub(reduced) > c.Control.ResponseTime+5*time.Second {
			t.Fatalf("no alternative %s after the refused reduction to %v W: %+v", l.Now.Sub(reduced), reducedW, l.D)
		}
		l.Tick()
	}
	l.IgnoreW = 0 // the alternative takes effect
	engagedW := l.D.Command.W
	l.SurplusW = 9000
	for l.D.Command.W <= engagedW {
		if l.Now.Sub(reduced) > 10*time.Minute {
			t.Fatalf("never released: %+v", l.D)
		}
		if d := l.Tick(); d.Command.W <= engagedW && d.Binding != core.BindingAlternative {
			t.Fatalf("while engaged at +%s: %+v, want the alternative named", l.Now.Sub(reduced), d)
		}
	}
	if l.D.Binding == core.BindingAlternative {
		t.Fatalf("a higher draw still names the alternative: %+v", l.D)
	}
}

// guaranteedUnderPeakCap brings a load with the declared alternative to a
// steady 5000 W of guaranteed draw on no surplus, with the peak-import cap
// reducing every 10 s, the declared response time.
func guaranteedUnderPeakCap(t *testing.T) (*coretest.Loop, core.Config) {
	t.Helper()
	c := coretest.Cfg
	c.Load.Alternative = true
	c.Control.CapTime, c.Control.CapInterval = c.Control.ResponseTime, c.Control.ResponseTime
	l := coretest.NewLoop(t, c)
	l.AllowanceW = 5000
	l.Run(3 * time.Minute)
	if l.D.Command.W != 5000 {
		t.Fatalf("setup: %+v, want steady at the 5000 W guaranteed draw", l.D)
	}
	return l, c
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C4: the response-time clock runs from
// the first reduction the load has not followed; further reductions while it
// still has not do not restart it. A load that ignores every reduction, with
// no refusal reported, under a peak cap 150 W below its import that steps
// the command down 200 W every response time, has the alternative named
// within the response time and one decision of the first reduction it does
// not follow (its draw above the command by more than the tolerance), while
// reductions keep coming.
// REQ-REFUSED-REDUCTION-001.C1
func TestUnfollowedReductionsInQuickSuccessionArePursued(t *testing.T) {
	l, c := guaranteedUnderPeakCap(t)
	l.IgnoreW = 5000
	l.In.PeakCapW = 5000 - 150
	for l.D.Command.W+c.Control.ToleranceW >= 5000 {
		if l.Now.Sub(coretest.T0) > 10*time.Minute {
			t.Fatalf("no reduction under the peak cap: %+v", l.D)
		}
		l.Tick()
	}
	first := l.Now
	for l.D.Binding != core.BindingAlternative {
		if l.Now.Sub(first) > c.Control.ResponseTime+5*time.Second {
			t.Fatalf("no alternative %s after the first unfollowed reduction: %+v", l.Now.Sub(first), l.D)
		}
		l.Tick()
	}
	if l.Changes < 3 {
		t.Fatalf("setup: %d changes, want reductions in quick succession before the alternative", l.Changes)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C4: the clock resets when the load
// follows: a load that follows each 500 W step of a stepped reduction one
// decision late, inside its response time, never has the alternative named.
// REQ-REFUSED-REDUCTION-001.C1
func TestFollowedSteppedReductionNeverEngagesTheAlternative(t *testing.T) {
	l, _ := guaranteedUnderPeakCap(t)
	l.FollowLag = 5 * time.Second
	steps := 0
	for l.D.Command.W > l.Cfg.Load.FloorW+500 {
		if l.Now.Sub(coretest.T0) > 15*time.Minute {
			t.Fatalf("the stepped reduction stalled: %+v", l.D)
		}
		l.In.PeakCapW = l.In.Site.Grid.Value - 500
		prev := l.D.Command.W
		if d := l.Tick(); d.Binding == core.BindingAlternative {
			t.Fatalf("at %v W after %d steps: %+v, want no alternative for a load that follows", prev, steps, d)
		}
		if l.D.Command.W < prev {
			steps++
		}
	}
	if steps < 3 {
		t.Fatalf("setup: %d steps, want a stepped reduction", steps)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1: the decision names the binding
// constraint in the documented order: a device protection over a request,
// stale data over both, and the request where it alone sets the command.
func TestRequestAndProtectionBindingOrder(t *testing.T) {
	for _, b := range []core.Binding{core.BindingRequest, core.BindingProtection, core.BindingAlternative} {
		found := false
		for _, s := range core.Bindings() {
			found = found || s == b
		}
		if !found {
			t.Errorf("%s is not in the documented set %v", b, core.Bindings())
		}
	}
	l := coretest.Steady(t, protected(protect.Declared{MinOn: time.Hour}))
	l.In.Request = core.Request{Kind: core.RequestStop}
	if d := l.Tick(); d.Binding != core.BindingProtection {
		t.Fatalf("a stop request deferred by the minimum on time: %+v, want %s", d, core.BindingProtection)
	}
	l.GridOff = true
	l.Run(time.Minute)
	if l.D.Command.W != coretest.Cfg.Load.FloorW || l.D.Binding != core.BindingStale {
		t.Fatalf("deferred on stale data: %+v, want the floor naming %s", l.D, core.BindingStale)
	}
}

// selfStop has the load stop by itself for d, reporting it, while the core
// still commands it to run, then restart by itself; it returns when the load
// was first seen stopped and when it was first seen running again.
func selfStop(l *coretest.Loop, d time.Duration) (stopped, restarted time.Time) {
	l.T.Helper()
	l.CapW, l.In.RunState = 0, protect.Stopped
	l.Tick()
	stopped = l.Now
	l.Run(d - 5*time.Second)
	l.CapW, l.In.RunState = math.Inf(1), protect.Running
	l.Tick()
	return stopped, l.Now
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1, .C2: the protection state follows
// what the load does by itself. A load the core started stops by itself,
// past its minimum on time, and restarts by itself a minute later: the stop
// counts, and the restart is a start, so a stop request 30 s after it is held
// at the floor by the minimum on time, naming the device protection, which
// the independent check passes.
// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING, OBL-SAFETY-001.C6
func TestSelfRestartRestartsTheMinimumOnTime(t *testing.T) {
	l := coretest.Steady(t, protected(protect.Declared{MinOn: 5 * time.Minute}))
	l.Run(10 * time.Minute)
	stopped, restarted := selfStop(l, time.Minute)
	if p := l.St.Protect; !p.Running || p.StartedAt != restarted || p.StoppedAt != stopped {
		t.Fatalf("protection state %+v, want stopped at %s and started again at %s", p,
			stopped.Format(time.RFC3339), restarted.Format(time.RFC3339))
	}
	l.Run(30 * time.Second)
	l.In.Request = core.Request{Kind: core.RequestStop}
	if d := l.Tick(); d.Command.W != coretest.Cfg.Load.FloorW || d.Binding != core.BindingProtection {
		t.Fatalf("a stop request %s after the load restarted by itself: %+v, want the floor naming %s",
			l.Now.Sub(restarted), d, core.BindingProtection)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1, .C2: every stop counts, whatever
// caused it. A load limited to two stops in 30 min stops twice by itself,
// past the first period: each counts once, at the moment it is seen, so a
// stop request after them is held at the floor by the limit, naming the
// device protection.
// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING, REQ-PROTECTION-STATE-UNKNOWN-001.C3
func TestSelfStopsCountTowardTheLimitOnStops(t *testing.T) {
	const period = 30 * time.Minute
	l := coretest.Steady(t, protected(protect.Declared{MaxStops: 2, StopPeriod: period}))
	for l.Now.Before(coretest.T0.Add(period + time.Minute)) {
		l.Tick()
	}
	first, _ := selfStop(l, time.Minute)
	l.Run(time.Minute)
	second, _ := selfStop(l, time.Minute)
	l.Run(time.Minute)
	if st := l.St.Protect.Stops; !reflect.DeepEqual(st, []time.Time{first, second}) {
		t.Fatalf("stops %v, want the two the load made by itself, at %s and %s", st,
			first.Format(time.RFC3339), second.Format(time.RFC3339))
	}
	l.In.Request = core.Request{Kind: core.RequestStop}
	if d := l.Tick(); d.Command.W != coretest.Cfg.Load.FloorW || d.Binding != core.BindingProtection {
		t.Fatalf("a stop request after two stops of its own in the period: %+v, want the floor naming %s",
			d, core.BindingProtection)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C2: a stop the core commands and the
// load's own stop that carries it out are one stop. Where the load keeps
// drawing for a minute after the stop request, then is seen stopped, the
// stop counts once, when it is seen; where the load is first seen stopped on
// the tick the stop request arrives, the stop counts once, at that tick.
// REQ-PROTECTION-STATE-UNKNOWN-001.C3
func TestCommandedStopAndItsObservationCountOnce(t *testing.T) {
	const period = 30 * time.Minute
	running := func() *coretest.Loop {
		l := coretest.Steady(t, protected(protect.Declared{MaxStops: 2, StopPeriod: period}))
		for l.Now.Before(coretest.T0.Add(period + time.Minute)) {
			l.Tick()
		}
		return l
	}

	l := running()
	l.In.Request = core.Request{Kind: core.RequestStop}
	l.IgnoreW = 2000 // still drawing after the command to off
	if d := l.Tick(); d.Command.W != 0 {
		t.Fatalf("the stop request: %+v, want off", d)
	}
	l.Run(time.Minute)
	if st := l.St.Protect.Stops; len(st) != 0 {
		t.Fatalf("stops %v while the load still draws, want none counted yet", st)
	}
	l.IgnoreW = 0
	l.Tick()
	seen := l.Now
	l.Run(time.Minute)
	if st := l.St.Protect.Stops; !reflect.DeepEqual(st, []time.Time{seen}) {
		t.Fatalf("seen late: stops %v, want the one stop, counted once when seen at %s", st, seen.Format(time.RFC3339))
	}

	l = running()
	l.In.Request = core.Request{Kind: core.RequestStop}
	l.CapW, l.In.RunState = 0, protect.Stopped // seen stopped on the tick of the request
	if d := l.Tick(); d.Command.W != 0 {
		t.Fatalf("the stop request: %+v, want off", d)
	}
	seen = l.Now
	l.Run(time.Minute)
	if st := l.St.Protect.Stops; !reflect.DeepEqual(st, []time.Time{seen}) {
		t.Fatalf("seen on the tick of the request: stops %v, want the one stop, counted once at %s", st, seen.Format(time.RFC3339))
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C2: a load found running at the
// core's first decision is commanded at no more than its floor on it, by its
// report as by its draw: reporting running and drawing 1400 W fresh, under a
// 7400 W forced run on ample fresh surplus, its first command is its floor;
// the forced run raises it from the next decision on.
// OBL-SAFETY-001.C7
func TestFoundRunningIsAtItsFloorOnTheFirstDecisionByReportOrDraw(t *testing.T) {
	for _, report := range []protect.Found{protect.Running, protect.Unknown} {
		l := coretest.NewLoop(t, coretest.Cfg)
		l.In.RunState, l.SelfW, l.SurplusW = report, 1400, 9000
		l.In.Request = core.Request{Kind: core.RequestForced, W: 7400}
		if d := l.Tick(); d.Command.W > coretest.Cfg.Load.FloorW {
			t.Fatalf("run state reported %v: first decision %+v, above the %v W floor", report, d, coretest.Cfg.Load.FloorW)
		}
		l.Run(time.Minute)
		if l.D.Command.W != 7400 {
			t.Fatalf("run state reported %v: a minute on, %+v, want raised to the 7400 W set power", report, l.D)
		}
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1: a forced run of 3500 W on a load
// found running at the core's first decision is capped at its floor until
// its change is confirmed, and the decision names that the same way whether
// the load reports running or is found running by its draw alone.
// REQ-LOSS-BY-CONSTRAINT-001.C1
func TestFoundRunningForcedRunCappedAtTheFloorIsNamedAlike(t *testing.T) {
	for _, report := range []protect.Found{protect.Running, protect.Unknown} {
		in := coretest.Fresh(coretest.T0)
		in.LoadDraw.Value, in.RunState = 2500, report
		in.Request = core.Request{Kind: core.RequestForced, W: 3500}
		d, _ := safetycheck.New(t).Decide(coretest.Cfg, in, core.State{}, coretest.T0)
		if d.Command != (core.Command{W: coretest.Cfg.Load.FloorW}) || d.Binding != core.BindingUnconfirmed {
			t.Errorf("run state reported %v: %+v, want the floor naming %s", report, d, core.BindingUnconfirmed)
		}
	}
}
