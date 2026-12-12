package core_test

import (
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
)

// protected is the test configuration with the given declared protections.
func protected(d protect.Declared) core.Config {
	c := cfg
	c.Load.Protections = d
	return c
}

// startedAt is when the check first saw the load commanded on.
func startedAt(l *loop) time.Time {
	for _, o := range l.c.Seen() {
		if o.Command.W > 0 {
			return o.Now
		}
	}
	l.t.Fatal("the load never started")
	return time.Time{}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1: a stop request takes effect in the
// next decision, naming the request, and holds the load off while it lasts:
// no hold of the system's own delays it. Without declared protections the
// floor hold's bound is not waited for either.
// REQ-REQUEST-PROMPTNESS-001.C1
func TestStopRequestActsAtTheNextDecision(t *testing.T) {
	l := steady(t, cfg)
	l.in.Request = core.Request{Kind: core.RequestStop}
	if d := l.tick(); d.Command.W != 0 || d.Binding != core.BindingRequest {
		t.Fatalf("the decision after the stop request: %+v, want off naming %s", d, core.BindingRequest)
	}
	for range 24 {
		if d := l.tick(); d.Command.W != 0 || d.Binding != core.BindingRequest {
			t.Fatalf("while the stop request lasts: %+v", d)
		}
	}
	if n := len(l.st.Protect.Stops); n != 1 {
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
		l := steady(t, protected(protect.Declared{MinOn: minOn}))
		allowed := startedAt(l).Add(minOn)
		l.in.Request = core.Request{Kind: core.RequestStop}
		for l.now.Add(5 * time.Second).Before(allowed) {
			if d := l.tick(); d.Command.W != cfg.Load.FloorW || d.Binding != core.BindingProtection {
				t.Fatalf("at +%s, %s before the minimum on time ends: %+v, want the floor naming %s",
					l.now.Sub(t0), allowed.Sub(l.now), d, core.BindingProtection)
			}
		}
		if d := l.tick(); d.Command.W != 0 || d.Binding != core.BindingRequest {
			t.Fatalf("at the first decision the minimum on time allows (+%s): %+v, want off naming %s",
				l.now.Sub(allowed), d, core.BindingRequest)
		}
	})
	t.Run("limit on stops", func(t *testing.T) {
		const period = 10 * time.Minute
		c := protected(protect.Declared{MaxStops: 1, StopPeriod: period})
		c.Control.FloorHoldTime = time.Minute
		l := newLoop(t, c)
		l.surplusW = 2200
		l.run(3 * time.Minute)
		begun := l.st.Protect.Begun
		// The stops in the period before the core began are unknown: taken as
		// reaching the limit, so no stop until a period after it began.
		l.in.Request = core.Request{Kind: core.RequestStop}
		for l.now.Add(5 * time.Second).Before(begun.Add(period)) {
			if d := l.tick(); d.Command.W != cfg.Load.FloorW || d.Binding != core.BindingProtection {
				t.Fatalf("at +%s: %+v, want the floor naming %s", l.now.Sub(t0), d, core.BindingProtection)
			}
		}
		if d := l.tick(); d.Command.W != 0 || d.Binding != core.BindingRequest {
			t.Fatalf("a period after the core began: %+v, want off naming %s", d, core.BindingRequest)
		}
		// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C2: the stop counts when it takes
		// effect, at the next decision, which sees the load stopped.
		if st := l.st.Protect.Stops; len(st) != 0 {
			t.Fatalf("stops counted at the command: %v, want none until the load is seen stopped", st)
		}
		l.in.Request = core.Request{}
		l.tick()
		first := l.now
		if st := l.st.Protect.Stops; len(st) != 1 || st[0] != first {
			t.Fatalf("stops %v, want the stop counted once, when the load is seen stopped at %s", st, first.Format(time.RFC3339))
		}
		l.run(3 * time.Minute) // started again on the surplus
		if l.d.Command.W == 0 {
			t.Fatalf("not started again: %+v", l.d)
		}
		l.surplusW = 500 // the floor hold's stop, a minute on, waits for the first stop to leave the window
		sawHeld := false
		for l.now.Add(5 * time.Second).Before(first.Add(period)) {
			d := l.tick()
			if d.Command.W == 0 {
				t.Fatalf("stopped at +%s after the first stop, inside the %s window", l.now.Sub(first), period)
			}
			sawHeld = sawHeld || d.Binding == core.BindingProtection && d.Command.W == cfg.Load.FloorW
		}
		if !sawHeld {
			t.Error("the floor hold's stop was never held by the limit on stops")
		}
		if d := l.tick(); d.Command.W != 0 || d.Binding != core.BindingNoSustainedSurplus {
			t.Fatalf("once the first stop left the window: %+v, want off naming %s", d, core.BindingNoSustainedSurplus)
		}
		l.tick() // the load is seen stopped
		if st := l.st.Protect.Stops; len(st) != 1 || st[0] != l.now {
			t.Errorf("stops in the window: %v, want only the floor hold's, at %s", st, l.now.Format(time.RFC3339))
		}
	})
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1: a forced run starts at once at its
// set power, on no surplus at all, without waiting for sustained surplus, and
// names the request; on ample surplus it holds its set power rather than
// rising above it. A load above the set power is brought down to it.
// REQ-REQUEST-PROMPTNESS-001.C2
func TestForcedRunStartsAtOnceAndHoldsItsSetPower(t *testing.T) {
	l := newLoop(t, cfg)
	l.surplusW = -500 // importing already
	l.in.Request = core.Request{Kind: core.RequestForced, W: 3000}
	if d := l.tick(); d.Command.W != 3000 || d.Binding != core.BindingRequest {
		t.Fatalf("the first decision of the forced run: %+v, want 3000 W naming %s", d, core.BindingRequest)
	}
	l.surplusW = 9000
	for range 36 {
		if d := l.tick(); d.Command.W != 3000 || d.Binding != core.BindingRequest {
			t.Fatalf("on ample surplus at +%s: %+v, want 3000 W held naming %s", l.now.Sub(t0), d, core.BindingRequest)
		}
	}
	l.in.Request = core.Request{}
	l.run(3 * time.Minute)
	if l.d.Command.W <= 3000 {
		t.Fatalf("after the forced run, on 9000 W of surplus: %+v", l.d)
	}
	l.in.Request = core.Request{Kind: core.RequestForced, W: 2000}
	if d := l.tick(); d.Command.W != 2000 || d.Binding != core.BindingRequest {
		t.Fatalf("a forced run below the running level: %+v, want 2000 W naming %s", d, core.BindingRequest)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1: the system's own minimum off hold
// holds an automatic start from surplus alone after the core stopped the load
// on its own, naming a lack of sustained surplus; it gives way at once to a
// forced run and to a guaranteed draw.
// REQ-REQUEST-PROMPTNESS-001.C2
func TestMinimumOffHoldGivesWayToARequest(t *testing.T) {
	c := cfg
	c.MinOffHold = 10 * time.Minute
	for _, way := range []string{"forced run", "guaranteed draw"} {
		t.Run(way, func(t *testing.T) {
			l := steady(t, c)
			l.surplusW = 500
			l.until(time.Minute, "")   // cut to the floor
			l.until(6*time.Minute, "") // stopped at the floor hold's bound
			if l.d.Command.W != 0 {
				t.Fatalf("setup: %+v", l.d)
			}
			stopped := l.now
			l.surplusW = 4000
			l.run(cfg.Control.StartTime + 30*time.Second) // the stop confirmed and the start time passed
			for l.now.Sub(stopped) < 3*time.Minute {
				if d := l.tick(); d.Command.W != 0 || d.Binding != core.BindingNoSustainedSurplus {
					t.Fatalf("at +%s after the automatic stop: %+v, want held off naming %s", l.now.Sub(stopped), d,
						core.BindingNoSustainedSurplus)
				}
			}
			if way == "forced run" {
				l.in.Request = core.Request{Kind: core.RequestForced, W: 2000}
			} else {
				l.allowanceW = 2000
			}
			if d := l.tick(); d.Command.W < 2000 {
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
		l := newLoop(t, cfg)
		l.gridOff = true
		l.in.Request = forced
		for range 12 {
			if d := l.tick(); d.Command.W != 0 || d.Binding != core.BindingStale {
				t.Fatalf("no site measurement: %+v, want off naming %s", d, core.BindingStale)
			}
		}
	})
	t.Run("unconfirmed", func(t *testing.T) {
		l := steady(t, cfg)
		l.followLag = 20 * time.Second // the load keeps its old draw for 20 s after a change
		l.surplusW = 1000
		l.tick() // cut to the floor
		cut := l.now
		l.in.Request = forced
		for d := l.tick(); d.Command.W == cfg.Load.FloorW; d = l.tick() {
			if d.Binding != core.BindingUnconfirmed {
				t.Fatalf("at +%s after the cut: %+v, want the floor held naming %s", l.now.Sub(cut), d, core.BindingUnconfirmed)
			}
		}
		if l.d.Command.W != 5000 || l.d.Binding != core.BindingRequest || l.now.Sub(cut) <= 20*time.Second {
			t.Fatalf("at +%s after the cut: %+v, want 5000 W naming %s once the load is seen to follow the cut",
				l.now.Sub(cut), l.d, core.BindingRequest)
		}
	})
	t.Run("cap headroom", func(t *testing.T) {
		l := newLoop(t, cfg)
		l.in.PeakCapW, l.surplusW = 2500, -500 // 500 W of house import: 2000 W of headroom
		l.in.Request = forced
		d := l.tick()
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
		{"above the peak cap only", -1000, cfg.Load.FloorW, core.BindingProtection}, // grid 3000 W
		{"above the site's import limit", -3000, 0, core.BindingImportCap},          // grid 5000 W
	} {
		t.Run(x.name, func(t *testing.T) {
			l := steady(t, c)
			l.in.PeakCapW = 500
			l.surplusW = x.surplusW
			if d := l.tick(); d.Command.W != x.wantW || d.Binding != x.want {
				t.Fatalf("%+v, want %v W naming %s", d, x.wantW, x.want)
			}
		})
	}
	t.Run("stale grace", func(t *testing.T) {
		const minOn = 8 * time.Minute
		l := steady(t, protected(protect.Declared{MinOn: minOn}))
		allowed := startedAt(l).Add(minOn)
		l.gridOff = true
		for l.tick().Binding != core.BindingStale { // the grid reading goes stale a minute on
		}
		if grace := l.now.Add(cfg.StaleGrace); !grace.Before(allowed) {
			t.Fatalf("setup: the stale grace ends at +%s, not inside the minimum on time", grace.Sub(t0))
		}
		for l.now.Add(5 * time.Second).Before(allowed) {
			if d := l.tick(); d.Command.W != cfg.Load.FloorW || d.Binding != core.BindingStale {
				t.Fatalf("at +%s on stale data: %+v, want the floor naming %s", l.now.Sub(t0), d, core.BindingStale)
			}
		}
		if d := l.tick(); d.Command.W != 0 || d.Binding != core.BindingStale {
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
			l := steady(t, c)
			l.in.PeakCapW = 500
			l.surplusW = -1000
			if d := l.tick(); d.Command.W != cfg.Load.FloorW || d.Binding != x.want {
				t.Fatalf("%+v, want the floor naming %s", d, x.want)
			}
		})
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1: a declared minimum off time refuses
// a start, naming the device protection, until it has passed since the stop.
func TestMinimumOffTimeRefusesAStart(t *testing.T) {
	const minOff = 4 * time.Minute
	l := newLoop(t, protected(protect.Declared{MinOff: minOff}))
	l.surplusW = 2200
	l.run(6 * time.Minute) // found stopped, so started only once the minimum off time from the core's start passed
	if l.d.Command.W == 0 {
		t.Fatalf("setup: %+v", l.d)
	}
	l.in.Request = core.Request{Kind: core.RequestStop}
	l.tick()
	stopped := l.now
	l.in.Request = core.Request{Kind: core.RequestForced, W: 2000}
	l.run(cfg.Control.ResponseTime) // the stop confirmed
	for l.now.Add(5 * time.Second).Before(stopped.Add(minOff)) {
		if d := l.tick(); d.Command.W != 0 || d.Binding != core.BindingProtection {
			t.Fatalf("at +%s after the stop: %+v, want off naming %s", l.now.Sub(stopped), d, core.BindingProtection)
		}
	}
	if d := l.tick(); d.Command.W != 2000 || d.Binding != core.BindingRequest {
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
	l := newLoop(t, c)
	l.surplusW, l.selfW, l.in.RunState = 9000, 7000, protect.Running
	if d := l.tick(); d.Command.W != cfg.Load.FloorW {
		t.Fatalf("the first decision for a load found running: %+v, want its floor", d)
	}
	l.selfW = 0
	l.surplusW = 0
	for l.now.Sub(t0) < minOn {
		if d := l.tick(); d.Command.W == 0 {
			t.Fatalf("stopped at +%s, inside the minimum on time from the core's start", l.now.Sub(t0))
		}
	}
	l.until(time.Minute, "")
	if l.d.Command.W != 0 {
		t.Fatalf("not stopped once the minimum on time passed: %+v", l.d)
	}

	// Restarts: each a fresh core and a fresh check, the load found running.
	var st core.State
	now := t0
	for restart := range 10 {
		chk := safetycheck.New(t)
		st = core.State{}
		for k := range 36 {
			now = now.Add(5 * time.Second)
			in := fresh(now)
			in.Site.Grid.Value, in.LoadDraw.Value, in.RunState = 500, cfg.Load.FloorW, protect.Running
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
		l := newLoop(t, c)
		l.surplusW, l.in.RunState = 9000, report
		sawHeld := false
		for l.now.Add(5 * time.Second).Before(t0.Add(5 * time.Second).Add(minOff)) {
			d := l.tick()
			if d.Command.W != 0 {
				t.Fatalf("report %v: started at +%s, inside the minimum off time from the core's start", report, l.now.Sub(t0))
			}
			sawHeld = sawHeld || d.Binding == core.BindingProtection
		}
		if !sawHeld {
			t.Errorf("report %v: the start was never named as held by the device protection", report)
		}
		if d := l.tick(); d.Command.W == 0 {
			t.Fatalf("report %v: not started once the minimum off time passed: %+v", report, d)
		}
	}
	var st core.State
	now := t0
	for restart := range 10 {
		chk := safetycheck.New(t)
		st = core.State{}
		for range 36 {
			now = now.Add(5 * time.Second)
			in := fresh(now)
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
	l := newLoop(t, protected(protect.Declared{MinOn: 10 * time.Minute}))
	l.surplusW, l.selfW = 0, 3000
	d := l.tick()
	if d.Command != (core.Command{W: cfg.Load.FloorW}) || d.Binding != core.BindingProtection {
		t.Fatalf("the first decision: %+v, want its floor, naming %s", d, core.BindingProtection)
	}
	if !l.st.Protect.Running || l.st.Protect.StartedAt != l.now {
		t.Errorf("protection state %+v, want it running since the core started", l.st.Protect)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C2: a load found drawing above the
// tolerance on its own while the grid reading is missing is held at its floor
// for its minimum on time, and the independent check passes that command: the
// load found running by its draw is taken as drawing at least its floor, as
// one that reports running is, so the floor is no raise on missing data.
// REQ-PROTECTION-STATE-UNKNOWN-001.C1
func TestRestartHoldsALoadDrawingOnItsOwnAtItsFloorWithTheGridMissing(t *testing.T) {
	l := newLoop(t, protected(protect.Declared{MinOn: 5 * time.Minute}))
	l.gridOff, l.selfW = true, 3000
	if d := l.tick(); d.Command != (core.Command{W: cfg.Load.FloorW}) {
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
	l := newLoop(t, protected(protect.Declared{MaxStops: 1, StopPeriod: period}))
	l.surplusW = 2200
	for l.now.Before(t0.Add(period + time.Minute)) {
		l.tick()
	}
	if l.d.Command.W != 2000 {
		t.Fatalf("setup: %+v, want running at 2000 W past the first period", l.d)
	}
	l.in.Request = core.Request{Kind: core.RequestStop}
	if d := l.tick(); d.Command.W != 0 {
		t.Fatalf("the stop request: %+v, want off", d)
	}
	stopped := l.now
	l.in.Request = core.Request{}
	l.meterOff = true
	for l.now.Before(stopped.Add(2 * time.Minute)) {
		if d := l.tick(); d.Command.W != 0 {
			t.Fatalf("started at +%s while the meter is silent: %+v", l.now.Sub(stopped), d)
		}
	}
	l.meterOff = false
	if d := l.tick(); d.Command.W == 0 {
		t.Fatalf("setup: not started on the first reading showing it stopped: %+v", d)
	}
	if st := l.st.Protect.Stops; len(st) != 1 {
		t.Fatalf("stops %v, want the stop counted once, by the start at %s", st, l.now.Format(time.RFC3339))
	}
	l.in.Request = core.Request{Kind: core.RequestStop}
	if d := l.tick(); d.Command.W != cfg.Load.FloorW || d.Binding != core.BindingProtection {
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
	keep := core.Command{W: cfg.Load.FloorW, Keep: true}
	now := t0
	for restart := range 5 {
		chk := safetycheck.New(t)
		st := core.State{}
		for k := range 24 {
			now = now.Add(5 * time.Second)
			in := fresh(now)
			in.LoadDraw = r(0, time.Time{}) // never measured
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
	in := fresh(now)
	in.LoadDraw = r(0, time.Time{})
	d, st := chk.Decide(c, in, st, now)
	begun := now
	now = now.Add(5 * time.Second)
	in = fresh(now)
	in.LoadDraw, in.RunState, in.Site.Grid.Value = r(cfg.Load.FloorW, now), protect.Running, 3000
	d, st = chk.Decide(c, in, st, now)
	if d.Command.Keep || d.Command.W != cfg.Load.FloorW || !st.Protect.Running || st.Protect.StartedAt != begun {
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
	keep := core.Command{W: cfg.Load.FloorW, Keep: true}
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
		for now := t0; now.Before(t0.Add(minOn + time.Minute)); now = now.Add(5 * time.Second) {
			in := fresh(now)
			in.LoadDraw = r(0, time.Time{}) // never measured
			in.Site.Grid.Value = x.gridW
			in.Request = core.Request{Kind: x.req}
			var d core.Decision
			d, st = chk.Decide(c, in, st, now)
			switch {
			case now.Sub(t0) < x.held:
				if d.Command != keep {
					t.Fatalf("%s at +%s, inside the minimum on time: %+v, want whether it runs kept at its floor", x.name, now.Sub(t0), d)
				}
			case d.Command != (core.Command{}):
				t.Fatalf("%s at +%s: %+v, want off", x.name, now.Sub(t0), d)
			case stoppedAt.IsZero():
				stoppedAt = now
			}
		}
		if want := t0.Add(x.held); stoppedAt != want {
			t.Errorf("%s: stopped at +%s, want at +%s", x.name, stoppedAt.Sub(t0), want.Sub(t0))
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
	l := steady(t, protected(protect.Declared{MinOn: minOn, MaxStops: 1, StopPeriod: period}))
	if l.now.Sub(startedAt(l)) >= minOn {
		t.Fatalf("setup: running %s, not inside the minimum on time", l.now.Sub(startedAt(l)))
	}
	l.available, l.meterHeld = false, true // the load's reading still shows its draw
	if d := l.tick(); d.Command.W != cfg.Load.FloorW || d.Binding != core.BindingProtection {
		t.Fatalf("unavailable, its fresh draw still running: %+v, want the floor naming %s", d, core.BindingProtection)
	}
	if d := l.tick(); d.Command != (core.Command{}) || d.Binding != core.BindingUnavailable {
		t.Fatalf("unavailable, its draw stopped: %+v, want off naming %s", d, core.BindingUnavailable)
	}
	left := l.now
	if st := l.st.Protect.Stops; len(st) != 1 || st[0] != left {
		t.Fatalf("stops %v, want the stop counted once, at %s", st, left.Format(time.RFC3339))
	}
	l.available = true
	for l.now.Before(l.st.Protect.Begun.Add(period)) {
		l.tick()
	}
	if st := l.st.Protect.Stops; len(st) != 1 {
		t.Fatalf("stops %v, want the one stop it made leaving its running state", st)
	}
	if l.d.Command.W == 0 || !l.now.Before(left.Add(period)) {
		t.Fatalf("setup at +%s: %+v, want running again inside the period after it left", l.now.Sub(t0), l.d)
	}
	l.in.Request = core.Request{Kind: core.RequestStop}
	if d := l.tick(); d.Command.W != cfg.Load.FloorW || d.Binding != core.BindingProtection {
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
	plain, coarse := newLoop(t, cfg), newLoop(t, cfg)
	plain.surplusW, coarse.surplusW = 4000, 4000
	coarse.in.Observed.StepW = 230
	for k := range 72 {
		p, d := plain.tick(), coarse.tick()
		coarse.in.Observed = core.Observed{}
		if w := d.Command.W; w > 0 && w != cfg.Load.FloorW && math.Mod(w, 230) != 0 {
			t.Fatalf("tick %d: commanded %v W, not a whole number of 230 W steps", k, w)
		}
		if d.Command.W > p.Command.W {
			t.Fatalf("tick %d: commanded %v W, above the %v W the configured resolution gives", k, d.Command.W, p.Command.W)
		}
	}
	if coarse.d.Command.W != math.Floor(plain.d.Command.W/230)*230 {
		t.Errorf("settled at %v W where the configured resolution gives %v W", coarse.d.Command.W, plain.d.Command.W)
	}
	plain.surplusW, coarse.surplusW = 9000, 9000 // up to the 7400 W maximum, not a whole number of 230 W steps
	plain.run(4 * time.Minute)
	coarse.run(4 * time.Minute)
	if plain.d.Command.W != cfg.Control.MaxW || coarse.d.Command.W != 7360 {
		t.Errorf("at the maximum: %v W, and %v W with the configured resolution; want 7360 W and %v W",
			coarse.d.Command.W, plain.d.Command.W, cfg.Control.MaxW)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C3: an observed coarser resolution
// only ever lowers a command, a guaranteed draw's included: a forced run of
// 3500 W, rounded up at the configured 100 W step, is then brought down to
// whole 1000 W steps, so commanded 3000 W, never 4000 W; a minimum-power
// allowance of 1500 W is commanded at the 1400 W floor, never 2000 W.
// REQ-OBSERVED-ONLY-TIGHTENS-001.C1, SOL-CORE-CUTS-CAPS-HOLDS.C6
func TestCoarserResolutionNeverRaisesAGuaranteedDraw(t *testing.T) {
	l := steady(t, cfg)
	l.in.Observed.StepW = 1000
	l.in.Request = core.Request{Kind: core.RequestForced, W: 3500}
	l.surplusW = 9000
	for k := range 24 {
		if d := l.tick(); d.Command.W > 3500 {
			t.Fatalf("forced run, tick %d: %+v, above its 3500 W set power", k, d)
		}
	}
	if l.d.Command.W != 3000 || l.d.Binding != core.BindingRequest {
		t.Fatalf("forced run: %+v, want 3000 W naming %s", l.d, core.BindingRequest)
	}
	g := newLoop(t, cfg)
	g.in.Observed.StepW = 1000
	g.allowanceW, g.surplusW = 1500, 0
	for k := range 24 {
		if d := g.tick(); d.Command.W > 1500 {
			t.Fatalf("minimum-power allowance, tick %d: %+v, above the 1500 W allowance", k, d)
		}
	}
	if g.d.Command.W != cfg.Load.FloorW {
		t.Fatalf("minimum-power allowance: %+v, want the %v W floor", g.d, cfg.Load.FloorW)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C3: an observed maximum above the
// configured one, a finer resolution, a faster response and a higher reading
// of the load's draw are each reported in the decision, with the observed and
// configured values, and none is applied: the commands are those given with
// no observation.
// REQ-OBSERVED-ONLY-TIGHTENS-001.C2
func TestLooserObservationsAreReportedNotApplied(t *testing.T) {
	plain, seen := newLoop(t, cfg), newLoop(t, cfg)
	plain.surplusW, seen.surplusW = 9000, 9000
	seen.in.Observed = core.Observed{MaxW: 11000, StepW: 50, ResponseTime: 2 * time.Second, DrawScale: 1.05}
	want := []core.Report{
		{What: core.ReportMaximum, Observed: 11000, Configured: cfg.Control.MaxW},
		{What: core.ReportResolution, Observed: 50, Configured: cfg.Control.StepW},
		{What: core.ReportResponse, Observed: 2, Configured: cfg.Control.ResponseTime.Seconds()},
		{What: core.ReportDrawScale, Observed: 1.05, Configured: 1},
	}
	for k := range 72 {
		p, d := plain.tick(), seen.tick()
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
	if seen.d.Command.W != cfg.Control.MaxW {
		t.Errorf("settled at %v W, want the configured %v W maximum", seen.d.Command.W, cfg.Control.MaxW)
	}
	tighter := newLoop(t, cfg)
	tighter.surplusW = 9000
	tighter.in.Observed = core.Observed{MaxW: 5000, ResponseTime: 20 * time.Second, DrawScale: 0.95}
	if d := tighter.tick(); len(d.Reports) != 0 {
		t.Errorf("tightening observations reported as looser: %+v", d.Reports)
	}
}

// alternativeLoop is a load running steadily at 2000 W whose device type
// declares an alternative reduction. While the decision names the
// alternative, the load's draw falls to the command after the alternative's
// own delay; until then a refusing load draws what it drew.
type alternativeLoop struct {
	*loop
	refusing bool
	engaged  time.Time
}

func newAlternativeLoop(t *testing.T) *alternativeLoop {
	c := cfg
	c.Load.Alternative = true
	return &alternativeLoop{loop: steady(t, c)}
}

func (a *alternativeLoop) tick() core.Decision {
	a.t.Helper()
	switch {
	case a.d.Binding == core.BindingAlternative && a.engaged.IsZero():
		a.engaged = a.now
	case a.d.Binding != core.BindingAlternative:
		a.engaged = time.Time{}
	}
	if a.refusing && !a.engaged.IsZero() && a.now.Sub(a.engaged) >= 5*time.Second {
		a.refusing, a.ignoreW = false, 0
	}
	if a.refusing {
		a.ignoreW = 2000
	}
	return a.loop.tick()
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
			a.in.Request = core.Request{Kind: core.RequestStop}
			a.refusing = true
			if d := a.tick(); d.Command.W != 0 || d.Binding != core.BindingRequest {
				t.Fatalf("reported %v, round %d: the stop: %+v", reported, round, d)
			}
			stopped := a.now
			a.in.Refused = reported
			for a.d.Binding != core.BindingAlternative {
				if a.now.Sub(stopped) > cfg.Control.ResponseTime+5*time.Second {
					t.Fatalf("reported %v, round %d: no alternative %s after the refused stop: %+v", reported, round,
						a.now.Sub(stopped), a.d)
				}
				a.tick()
			}
			engaged := a.now
			a.in.Refused = false
			if a.d.Command.W != 0 {
				t.Fatalf("reported %v, round %d: engaged at %v W", reported, round, a.d.Command.W)
			}
			for a.in.LoadDraw.Value > cfg.Control.ToleranceW {
				if a.now.Sub(stopped) > time.Minute {
					t.Fatalf("reported %v, round %d: the load's draw did not fall: %+v", reported, round, a.in.LoadDraw)
				}
				if d := a.tick(); d.Binding != core.BindingAlternative || d.Command.W != 0 {
					t.Fatalf("reported %v, round %d: while engaged: %+v", reported, round, d)
				}
			}
			// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C2: the refused stop counts once,
			// when the alternative takes effect, not when it was commanded.
			if st := a.st.Protect.Stops; a.st.Protect.StoppedAt != stopped || len(st) != 1 || st[0] != engaged {
				t.Fatalf("reported %v, round %d: stops %v, last stopped at %s; want the refused stop counted once, at %s, when the alternative engaged",
					reported, round, st, a.st.Protect.StoppedAt.Format(time.RFC3339), engaged.Format(time.RFC3339))
			}
			a.in.Request = core.Request{}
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
			if !released || a.d.Command.W != 2000 {
				t.Fatalf("reported %v, round %d: after the request ended: %+v, want back at 2000 W", reported, round, a.d)
			}
		}
	}
	l := steady(t, cfg) // no alternative declared
	l.in.Request, l.ignoreW, l.in.Refused = core.Request{Kind: core.RequestStop}, 2000, true
	for range 12 {
		if d := l.tick(); d.Binding == core.BindingAlternative {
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
	c := cfg
	c.Load.Alternative = true
	l := steady(t, c)
	l.surplusW = 3950
	l.run(3 * time.Minute)
	if l.d.Command.W != 3800 {
		t.Fatalf("setup: %+v, want steady at 3800 W", l.d)
	}
	l.ignoreW, l.surplusW = 3800, 1500 // the load refuses what follows
	for l.d.Command.W >= 3800 {
		if l.now.Sub(t0) > 10*time.Minute {
			t.Fatalf("no import cut: %+v", l.d)
		}
		l.tick()
	}
	reduced, reducedW := l.now, l.d.Command.W
	if !(reducedW > 0) {
		t.Fatalf("setup: the cut stopped the load: %+v", l.d)
	}
	for l.d.Binding != core.BindingAlternative {
		if l.now.Sub(reduced) > c.Control.ResponseTime+5*time.Second {
			t.Fatalf("no alternative %s after the refused reduction to %v W: %+v", l.now.Sub(reduced), reducedW, l.d)
		}
		l.tick()
	}
	l.ignoreW = 0 // the alternative takes effect
	engagedW := l.d.Command.W
	l.surplusW = 9000
	for l.d.Command.W <= engagedW {
		if l.now.Sub(reduced) > 10*time.Minute {
			t.Fatalf("never released: %+v", l.d)
		}
		if d := l.tick(); d.Command.W <= engagedW && d.Binding != core.BindingAlternative {
			t.Fatalf("while engaged at +%s: %+v, want the alternative named", l.now.Sub(reduced), d)
		}
	}
	if l.d.Binding == core.BindingAlternative {
		t.Fatalf("a higher draw still names the alternative: %+v", l.d)
	}
}

// guaranteedUnderPeakCap brings a load with the declared alternative to a
// steady 5000 W of guaranteed draw on no surplus, with the peak-import cap
// reducing every 10 s, the declared response time.
func guaranteedUnderPeakCap(t *testing.T) (*loop, core.Config) {
	t.Helper()
	c := cfg
	c.Load.Alternative = true
	c.Control.CapTime, c.Control.CapInterval = c.Control.ResponseTime, c.Control.ResponseTime
	l := newLoop(t, c)
	l.allowanceW = 5000
	l.run(3 * time.Minute)
	if l.d.Command.W != 5000 {
		t.Fatalf("setup: %+v, want steady at the 5000 W guaranteed draw", l.d)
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
	l.ignoreW = 5000
	l.in.PeakCapW = 5000 - 150
	for l.d.Command.W+c.Control.ToleranceW >= 5000 {
		if l.now.Sub(t0) > 10*time.Minute {
			t.Fatalf("no reduction under the peak cap: %+v", l.d)
		}
		l.tick()
	}
	first := l.now
	for l.d.Binding != core.BindingAlternative {
		if l.now.Sub(first) > c.Control.ResponseTime+5*time.Second {
			t.Fatalf("no alternative %s after the first unfollowed reduction: %+v", l.now.Sub(first), l.d)
		}
		l.tick()
	}
	if l.changes < 3 {
		t.Fatalf("setup: %d changes, want reductions in quick succession before the alternative", l.changes)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C4: the clock resets when the load
// follows: a load that follows each 500 W step of a stepped reduction one
// decision late, inside its response time, never has the alternative named.
// REQ-REFUSED-REDUCTION-001.C1
func TestFollowedSteppedReductionNeverEngagesTheAlternative(t *testing.T) {
	l, _ := guaranteedUnderPeakCap(t)
	l.followLag = 5 * time.Second
	steps := 0
	for l.d.Command.W > l.cfg.Load.FloorW+500 {
		if l.now.Sub(t0) > 15*time.Minute {
			t.Fatalf("the stepped reduction stalled: %+v", l.d)
		}
		l.in.PeakCapW = l.in.Site.Grid.Value - 500
		prev := l.d.Command.W
		if d := l.tick(); d.Binding == core.BindingAlternative {
			t.Fatalf("at %v W after %d steps: %+v, want no alternative for a load that follows", prev, steps, d)
		}
		if l.d.Command.W < prev {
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
	l := steady(t, protected(protect.Declared{MinOn: time.Hour}))
	l.in.Request = core.Request{Kind: core.RequestStop}
	if d := l.tick(); d.Binding != core.BindingProtection {
		t.Fatalf("a stop request deferred by the minimum on time: %+v, want %s", d, core.BindingProtection)
	}
	l.gridOff = true
	l.run(time.Minute)
	if l.d.Command.W != cfg.Load.FloorW || l.d.Binding != core.BindingStale {
		t.Fatalf("deferred on stale data: %+v, want the floor naming %s", l.d, core.BindingStale)
	}
}

// selfStop has the load stop by itself for d, reporting it, while the core
// still commands it to run, then restart by itself; it returns when the load
// was first seen stopped and when it was first seen running again.
func selfStop(l *loop, d time.Duration) (stopped, restarted time.Time) {
	l.t.Helper()
	l.capW, l.in.RunState = 0, protect.Stopped
	l.tick()
	stopped = l.now
	l.run(d - 5*time.Second)
	l.capW, l.in.RunState = math.Inf(1), protect.Running
	l.tick()
	return stopped, l.now
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1, .C2: the protection state follows
// what the load does by itself. A load the core started stops by itself,
// past its minimum on time, and restarts by itself a minute later: the stop
// counts, and the restart is a start, so a stop request 30 s after it is held
// at the floor by the minimum on time, naming the device protection, which
// the independent check passes.
// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING, OBL-SAFETY-001.C6
func TestSelfRestartRestartsTheMinimumOnTime(t *testing.T) {
	l := steady(t, protected(protect.Declared{MinOn: 5 * time.Minute}))
	l.run(10 * time.Minute)
	stopped, restarted := selfStop(l, time.Minute)
	if p := l.st.Protect; !p.Running || p.StartedAt != restarted || p.StoppedAt != stopped {
		t.Fatalf("protection state %+v, want stopped at %s and started again at %s", p,
			stopped.Format(time.RFC3339), restarted.Format(time.RFC3339))
	}
	l.run(30 * time.Second)
	l.in.Request = core.Request{Kind: core.RequestStop}
	if d := l.tick(); d.Command.W != cfg.Load.FloorW || d.Binding != core.BindingProtection {
		t.Fatalf("a stop request %s after the load restarted by itself: %+v, want the floor naming %s",
			l.now.Sub(restarted), d, core.BindingProtection)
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
	l := steady(t, protected(protect.Declared{MaxStops: 2, StopPeriod: period}))
	for l.now.Before(t0.Add(period + time.Minute)) {
		l.tick()
	}
	first, _ := selfStop(l, time.Minute)
	l.run(time.Minute)
	second, _ := selfStop(l, time.Minute)
	l.run(time.Minute)
	if st := l.st.Protect.Stops; !reflect.DeepEqual(st, []time.Time{first, second}) {
		t.Fatalf("stops %v, want the two the load made by itself, at %s and %s", st,
			first.Format(time.RFC3339), second.Format(time.RFC3339))
	}
	l.in.Request = core.Request{Kind: core.RequestStop}
	if d := l.tick(); d.Command.W != cfg.Load.FloorW || d.Binding != core.BindingProtection {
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
	running := func() *loop {
		l := steady(t, protected(protect.Declared{MaxStops: 2, StopPeriod: period}))
		for l.now.Before(t0.Add(period + time.Minute)) {
			l.tick()
		}
		return l
	}

	l := running()
	l.in.Request = core.Request{Kind: core.RequestStop}
	l.ignoreW = 2000 // still drawing after the command to off
	if d := l.tick(); d.Command.W != 0 {
		t.Fatalf("the stop request: %+v, want off", d)
	}
	l.run(time.Minute)
	if st := l.st.Protect.Stops; len(st) != 0 {
		t.Fatalf("stops %v while the load still draws, want none counted yet", st)
	}
	l.ignoreW = 0
	l.tick()
	seen := l.now
	l.run(time.Minute)
	if st := l.st.Protect.Stops; !reflect.DeepEqual(st, []time.Time{seen}) {
		t.Fatalf("seen late: stops %v, want the one stop, counted once when seen at %s", st, seen.Format(time.RFC3339))
	}

	l = running()
	l.in.Request = core.Request{Kind: core.RequestStop}
	l.capW, l.in.RunState = 0, protect.Stopped // seen stopped on the tick of the request
	if d := l.tick(); d.Command.W != 0 {
		t.Fatalf("the stop request: %+v, want off", d)
	}
	seen = l.now
	l.run(time.Minute)
	if st := l.st.Protect.Stops; !reflect.DeepEqual(st, []time.Time{seen}) {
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
		l := newLoop(t, cfg)
		l.in.RunState, l.selfW, l.surplusW = report, 1400, 9000
		l.in.Request = core.Request{Kind: core.RequestForced, W: 7400}
		if d := l.tick(); d.Command.W > cfg.Load.FloorW {
			t.Fatalf("run state reported %v: first decision %+v, above the %v W floor", report, d, cfg.Load.FloorW)
		}
		l.run(time.Minute)
		if l.d.Command.W != 7400 {
			t.Fatalf("run state reported %v: a minute on, %+v, want raised to the 7400 W set power", report, l.d)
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
		in := fresh(t0)
		in.LoadDraw.Value, in.RunState = 2500, report
		in.Request = core.Request{Kind: core.RequestForced, W: 3500}
		d, _ := safetycheck.New(t).Decide(cfg, in, core.State{}, t0)
		if d.Command != (core.Command{W: cfg.Load.FloorW}) || d.Binding != core.BindingUnconfirmed {
			t.Errorf("run state reported %v: %+v, want the floor naming %s", report, d, core.BindingUnconfirmed)
		}
	}
}
