package core_test

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// running is a check and a state for a load the core commanded at w at t0,
// which it followed.
func running(t *testing.T, w float64) (*safetycheck.Check, core.State) {
	c := safetycheck.New(t)
	c.StartFrom(core.Level(w), coretest.T0)
	return c, core.State{Command: core.Level(w), SentAt: coretest.T0}
}

// drawing is fresh inputs at now with the load drawing w.
func drawing(now time.Time, w float64) core.Inputs {
	in := coretest.Fresh(now)
	in.LoadDraw = coretest.R(w, now)
	return in
}

// REQ-LOST-LOAD-001.C1: a load is lost no later than the
// configured bound after its last report. While lost it is not commanded,
// whatever its other inputs say, import included, so it is not cut; it names
// the lost link and carries the lost condition; it is counted at its last
// command until its declared fail-safe time has passed since the core last
// commanded it, and at its fail-safe draw after that; and it keeps its last
// known availability and its session. While connected it is counted at the
// higher of its command and its latest plausible measured draw, fresh or not.
// A lost load is not cut: the import that cut it while connected cuts it no
// further once it is lost.
// OBL-SAFETY-001: a lost load is not cut, and no
// command raises it; the safety check judges every decision.
// Its next report ends the lost state, and it resumes at no more than its
// floor, with its session unchanged.
// REQ-LOST-LOAD-001.C1, REQ-LOST-LOAD-001.C3, REQ-LOST-LOAD-001.C4
func TestLostLoadDetectedWithinBoundAndCounted(t *testing.T) {
	cfg := coretest.Cfg
	cfg.LossBound = 30 * time.Second
	cfg.Load.FailSafeTime, cfg.Load.FailSafeW = time.Minute, 1500
	c, st := running(t, 3000)
	var d core.Decision

	d, st = c.Decide(cfg, drawing(coretest.At(5*time.Second), 3000), st, coretest.At(5*time.Second))
	session := st.SessionStart
	if d.CountedW != 3000 || d.Conditions.Lost || session.IsZero() {
		t.Fatalf("connected at its command: %+v, session %s", d, session)
	}
	d, st = c.Decide(cfg, drawing(coretest.At(10*time.Second), 3600), st, coretest.At(10*time.Second))
	if d.CountedW != 3600 {
		t.Errorf("drawing 3600 W above its command: counted at %v W, want its measured draw", d.CountedW)
	}
	in := drawing(coretest.At(45*time.Second), 0)
	in.LoadDraw = coretest.R(3600, coretest.At(10*time.Second)) // stale, but the latest plausible draw
	d, st = c.Decide(cfg, in, st, coretest.At(45*time.Second))
	if d.CountedW < 3600 || d.Command.None() {
		t.Errorf("latest plausible draw stale: %+v, want it counted at 3600 W", d)
	}

	// The load last reports at 45 s. It is connected until the bound has
	// passed, and lost from then, however much import the site shows.
	last := coretest.At(45 * time.Second)
	lastW := st.Command.W()
	for k := 1; k <= 12; k++ {
		now := last.Add(time.Duration(k) * 5 * time.Second)
		in := drawing(now, 3000)
		in.LastReport = last
		in.Site.Grid = coretest.R(5000, now) // import beyond any entitlement
		lost := now.Sub(last) >= cfg.LossBound
		in.Available = !lost // ignored while lost
		prevSession := st.SessionStart
		d, st = c.Decide(cfg, in, st, now)
		if d.Command.None() != lost || d.Conditions.Lost != lost {
			t.Fatalf("%s after the last report: %+v, lost %v", now.Sub(last), d, lost)
		}
		if !lost {
			lastW = d.Command.W() // cut for the import
			continue
		}
		// The core last commanded the load 25 s after the last report.
		// Inside the window it is counted at the higher of its last command and
		// the draw it measures (3000 W here), never below what it draws.
		wantW := math.Max(lastW, 3000)
		if now.Sub(last.Add(25*time.Second)) >= cfg.Load.FailSafeTime {
			wantW = cfg.Load.FailSafeW
		}
		if d.Binding != core.BindingLost || d.CountedW != wantW || !st.Available || st.SessionStart != prevSession {
			t.Fatalf("lost %s after the last report: %+v, available %v, session %s; want named %s, counted at %v W, available, session %s",
				now.Sub(last), d, st.Available, st.SessionStart, core.BindingLost, wantW, prevSession)
		}
	}
	if st.LostSince != last.Add(30*time.Second) {
		t.Errorf("lost since %s, want the bound after the last report", st.LostSince)
	}

	// It reports again: the lost state ends, and it resumes at no more than its
	// floor, in its same session, a start its guaranteed draw entitles at once
	// (DEC-DEVICES-OWN-THEIR-FAIL-SAFE).
	now := last.Add(65 * time.Second)
	in = drawing(now, 0)
	in.Site.Grid = coretest.R(-9000, now)
	in.AllowanceW = cfg.Load.FloorW
	d, st = c.Decide(cfg, in, st, now)
	if d.Command.None() || d.Conditions.Lost || d.Command.W() > cfg.Load.FloorW || d.Binding != core.BindingLost ||
		!st.LostSince.IsZero() || st.SessionStart != session {
		t.Errorf("first decision after the loss: %+v, lost since %s, session %s; want at no more than the %v W floor naming %s, session %s",
			d, st.LostSince, st.SessionStart, cfg.Load.FloorW, core.BindingLost, session)
	}
}

// REQ-LOST-LOAD-001.C1: a load that has never reported is
// lost, so the zero value of the last report is the safe one.
// REQ-LOST-LOAD-001.C1
func TestNeverReportedLoadIsLost(t *testing.T) {
	in := coretest.Fresh(coretest.T0)
	in.LastReport = time.Time{}
	d, st := safetycheck.New(t).Decide(coretest.Cfg, in, core.State{}, coretest.T0)
	if !d.Command.None() || d.Binding != core.BindingLost || !d.Conditions.Lost || st.Command != core.Level(0) {
		t.Errorf("never reported: %+v, state command %+v", d, st.Command)
	}
}

// DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR: until the load's fail-safe is
// confirmed armed it is commanded at no more than its floor, a forced run
// included, and the decision reports the unconfirmed fail-safe; where that
// hold sets the command it is named, at its place in the documented order,
// below stale data. Once confirmed, the forced run goes to its set power.
func TestUnconfirmedFailSafeHoldsAtFloor(t *testing.T) {
	floor := coretest.Cfg.Load.FloorW
	forced := func(in core.Inputs) core.Inputs {
		in.Request = core.Request{Kind: core.RequestForced, W: 7000}
		in.FailSafeConfirmed = false
		return in
	}
	c := safetycheck.New(t)
	d, _ := c.Decide(coretest.Cfg, forced(coretest.Fresh(coretest.T0)), core.State{}, coretest.T0)
	if d.Command.W() != floor || d.Binding != core.BindingFailSafe || !d.Conditions.FailSafeUnconfirmed {
		t.Errorf("forced run from off: %+v, want the %v W floor naming %s", d, floor, core.BindingFailSafe)
	}

	c, st := running(t, 5000)
	d, _ = c.Decide(coretest.Cfg, forced(drawing(coretest.At(15*time.Second), 5000)), st, coretest.At(15*time.Second))
	if d.Command.W() != floor || d.Binding != core.BindingFailSafe {
		t.Errorf("forced run at 5000 W: %+v, want the floor naming %s", d, core.BindingFailSafe)
	}

	c, st = running(t, 3000)
	in := drawing(coretest.At(15*time.Second), 3000)
	in.Site.Grid = coretest.R(-9000, coretest.At(15*time.Second))
	in.FailSafeConfirmed = false
	if d, _ = c.Decide(coretest.Cfg, in, st, coretest.At(15*time.Second)); d.Command.W() != floor || d.Binding != core.BindingFailSafe {
		t.Errorf("on ample surplus: %+v, want the floor naming %s", d, core.BindingFailSafe)
	}

	// Stale data, a hard limit, is named ahead of the fail-safe hold when both
	// give the floor.
	c, st = running(t, 3000)
	in = drawing(coretest.At(15*time.Second), 3000)
	in.LoadDraw.Received = coretest.T0.Add(-time.Minute)
	in.FailSafeConfirmed = false
	if d, _ = c.Decide(coretest.Cfg, in, st, coretest.At(15*time.Second)); d.Command.W() != floor || d.Binding != core.BindingStale ||
		!d.Conditions.FailSafeUnconfirmed {
		t.Errorf("stale and unconfirmed: %+v, want the floor naming %s", d, core.BindingStale)
	}

	// Confirmed: the forced run goes on to its set power once its change is.
	c = safetycheck.New(t)
	st = core.State{}
	for k := 0; k <= 6; k++ {
		now := coretest.At(time.Duration(k) * 5 * time.Second)
		in := forced(drawing(now, st.Command.W()))
		in.FailSafeConfirmed = k > 0
		d, st = c.Decide(coretest.Cfg, in, st, now)
	}
	if d.Command.W() != 7000 || d.Binding != core.BindingRequest || d.Conditions.FailSafeUnconfirmed {
		t.Errorf("confirmed: %+v, want the forced run's 7000 W naming %s", d, core.BindingRequest)
	}
}

// retrying is a load with a guaranteed draw at its floor, so the core commands
// it at its floor whatever the surplus, configured to be resumed twice a
// minute apart.
func retrying() core.Config {
	cfg := coretest.Cfg
	cfg.RetryInterval, cfg.RetryCount = time.Minute, 2
	return cfg
}

func entitled(now time.Time, w float64) core.Inputs {
	in := drawing(now, w)
	in.AllowanceW = coretest.Cfg.Load.FloorW
	in.Site.Grid = coretest.R(0, now) // no surplus: the guaranteed draw alone entitles it
	return in
}

// REQ-SELF-STOPPED-LOAD-001: a load that leaves its commanded
// state (a fresh draw at or below the tolerance more than its response time
// after a command at or above its floor, whatever run state it reports) without
// reporting itself satisfied, while the core still commands it at or above
// its floor, is sent a resume distinct from the routine refresh of its
// command, no more often than the configured interval and no more than the
// configured number of times; it is reported not responding once they fail.
// The report clears once it is seen following again; the count does not
// start again within the session, and does when a new session starts.
// REQ-SELF-STOPPED-LOAD-001.C2
func TestSelfStoppedLoadRetriedBoundedThenNotResponding(t *testing.T) {
	cfg := retrying()
	floor := cfg.Load.FloorW
	c, st := running(t, floor)
	var resumes []time.Duration
	var d core.Decision
	tick := func(k int, w float64, f func(*core.Inputs)) core.Decision {
		now := coretest.At(time.Duration(k) * 5 * time.Second)
		in := entitled(now, w)
		in.RunState = protect.Running // it reports running throughout
		if f != nil {
			f(&in)
		}
		d, st = c.Decide(cfg, in, st, now)
		if d.Resume {
			resumes = append(resumes, now.Sub(coretest.T0))
		}
		return d
	}
	tick(1, floor, nil)
	for k := 2; k <= 27; k++ { // stops drawing at 10 s, the response time after the command
		tick(k, 0, nil)
		if d.Command.W() != floor || d.Command.None() {
			t.Fatalf("at %s: %+v, want the floor refreshed", coretest.At(time.Duration(k)*5*time.Second).Sub(coretest.T0), d)
		}
		if notResp := k >= 27; d.Conditions.NotResponding != notResp {
			t.Fatalf("at %s: not responding %v, want %v (resumes %v)", time.Duration(k)*5*time.Second, d.Conditions.NotResponding, notResp, resumes)
		}
	}
	if want := []time.Duration{15 * time.Second, 75 * time.Second}; len(resumes) != 2 || resumes[0] != want[0] || resumes[1] != want[1] {
		t.Fatalf("resumes at %v, want %v", resumes, want)
	}
	if st.Retries != 2 {
		t.Errorf("retries %d, want 2", st.Retries)
	}
	// Seen following again: the report clears; the count does not restart
	// within the session, so a new self-stop is reported, not resumed.
	if tick(28, floor, nil); d.Conditions.NotResponding {
		t.Errorf("following again: %+v", d)
	}
	for k := 29; k <= 31; k++ {
		tick(k, 0, nil)
	}
	if len(resumes) != 2 || !d.Conditions.NotResponding {
		t.Errorf("a second self-stop in the session: resumes %v, %+v; want no more and reported", resumes, d)
	}
	// The session ends, clearing the report; a new one starts the count again.
	if tick(32, 0, func(in *core.Inputs) { in.Available = false }); d.Conditions.NotResponding {
		t.Errorf("session ended: %+v", d)
	}
	tick(33, floor, nil)
	start := st.SessionStart
	for k := 34; k <= 38; k++ {
		tick(k, 0, nil)
	}
	if start != coretest.At(33*5*time.Second) || st.Retries != 1 || len(resumes) != 3 {
		t.Errorf("new session from %s: retries %d, resumes %v; want the count started again", start.Sub(coretest.T0), st.Retries, resumes)
	}
}

// REQ-SELF-STOPPED-LOAD-001: a first start the load never
// follows is resumed too. A resume is a start: one the declared protections
// hold back waits and is not counted until it is sent, and once sent it
// counts as a start, its minimum on time running from it.
// REQ-SELF-STOPPED-LOAD-001.C2
func TestResumeIsAGatedStart(t *testing.T) {
	cfg := retrying()
	floor := cfg.Load.FloorW
	c := safetycheck.New(t)
	var st core.State
	var d core.Decision
	// A resume is a start, so it rests, as any start does, on a draw taken
	// more than its response time after the last change: the tick after.
	for k := 0; k <= 3; k++ { // started at once, and never drawing
		now := coretest.At(time.Duration(k) * 5 * time.Second)
		d, st = c.Decide(cfg, entitled(now, 0), st, now)
	}
	if d.Command.W() != floor || !d.Resume || st.Retries != 1 {
		t.Errorf("a first start never followed: %+v, retries %d; want resumed its response time after", d, st.Retries)
	}

	cfg.Load.Protections = protect.Declared{MinOff: 30 * time.Second, MinOn: time.Minute}
	c, st = running(t, floor)
	var resumedAt time.Time
	for k := 1; k <= 12; k++ {
		now := coretest.At(time.Duration(k) * 5 * time.Second)
		w := 0.0
		if k <= 2 || !resumedAt.IsZero() {
			w = floor // it stops by itself at 15 s, and follows the resume
		}
		d, st = c.Decide(cfg, entitled(now, w), st, now)
		switch {
		case d.Resume && resumedAt.IsZero():
			resumedAt = now
			if st.Protect.StartedAt != now || !st.Protect.Running || st.Retries != 1 {
				t.Errorf("a resume is not recorded as a start: %+v, retries %d", st.Protect, st.Retries)
			}
		case d.Resume:
			t.Fatalf("resumed at %s and again at %s", resumedAt.Sub(coretest.T0), now.Sub(coretest.T0))
		case resumedAt.IsZero() && st.Retries != 0:
			t.Fatalf("at %s: a resume held back was counted (%d)", now.Sub(coretest.T0), st.Retries)
		}
	}
	// It has left its commanded state from 15 s, when it was seen to stop, so
	// its minimum off time holds the resume until 45 s.
	if resumedAt != coretest.At(45*time.Second) {
		t.Errorf("resumed at %s, want 45s, once its minimum off time allowed", resumedAt.Sub(coretest.T0))
	}
	// The resume started it: its minimum on time holds a stop from then. (A
	// load that ignored the resume would be judged stopped by itself once its
	// response time had passed, so a command to off would be no stop:
	// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE.)
	in := entitled(coretest.At(65*time.Second), floor)
	in.Request = core.Request{Kind: core.RequestStop}
	if d, _ = c.Decide(cfg, in, st, coretest.At(65*time.Second)); d.Command.W() != floor || d.Binding != core.BindingProtection {
		t.Errorf("a stop 20 s after the resume: %+v, want held at the floor naming %s", d, core.BindingProtection)
	}
}

// REQ-SELF-STOPPED-LOAD-001: a load that reports itself
// satisfied is idle: it is not resumed and raises no alert, however long it
// draws nothing; and a load that has no sessions starts its count again once
// it is seen following a command again.
// REQ-SELF-STOPPED-LOAD-001.C1, REQ-SELF-STOPPED-LOAD-001.C2
func TestSatisfiedLoadIsIdleAndSessionlessCountRestarts(t *testing.T) {
	cfg := retrying()
	floor := cfg.Load.FloorW
	c, st := running(t, floor)
	var d core.Decision
	for k := 1; k <= 40; k++ {
		now := coretest.At(time.Duration(k) * 5 * time.Second)
		in := entitled(now, 0)
		in.Satisfied = true
		d, st = c.Decide(cfg, in, st, now)
		if d.Resume || d.Conditions.NotResponding || !d.Conditions.Idle {
			t.Fatalf("satisfied at %s: %+v", now.Sub(coretest.T0), d)
		}
	}

	cfg.Load.AlwaysAvailable = true
	cfg.RetryCount = 1
	c, st = running(t, floor)
	resumes := 0
	for k := 1; k <= 40; k++ {
		now := coretest.At(time.Duration(k) * 5 * time.Second)
		w := 0.0
		if k == 20 { // seen following once
			w = floor
		}
		d, st = c.Decide(cfg, entitled(now, w), st, now)
		if d.Resume {
			resumes++
		}
	}
	if resumes != 2 || !st.SessionStart.IsZero() {
		t.Errorf("a load with no sessions: %d resumes, session %s; want the count started again once it followed", resumes, st.SessionStart)
	}
}

// OBL-SAFETY-001.C13: a load that reports a fault is
// stopped in the next decision, inside its minimum on time and beyond its
// limit on stops alike, which would otherwise hold the stop; the stop counts
// once toward that limit; the fault is reported and named while it lasts,
// over the lost link only outranked; once it clears the load restarts at no
// more than its floor.
// OBL-SAFETY-001.C13
func TestFaultStopsDespiteProtectionsAndRestartsAtFloor(t *testing.T) {
	cfg := coretest.Cfg
	cfg.Load.Protections = protect.Declared{MinOn: 10 * time.Minute, MaxStops: 1, StopPeriod: time.Hour}
	forced := func(now time.Time, w float64) core.Inputs {
		in := drawing(now, w)
		in.Request = core.Request{Kind: core.RequestForced, W: 7000}
		return in
	}
	// Without a fault, a stop request at the first decision is held at the
	// floor by the protections.
	c, st := running(t, 5000)
	in := drawing(coretest.At(5*time.Second), 5000)
	in.Request = core.Request{Kind: core.RequestStop}
	if d, _ := c.Decide(cfg, in, st, coretest.At(5*time.Second)); d.Command.W() != cfg.Load.FloorW || d.Binding != core.BindingProtection {
		t.Fatalf("stop request held by its protections: %+v", d)
	}

	c, st = running(t, 5000)
	var d core.Decision
	for k := 1; k <= 3; k++ {
		now := coretest.At(time.Duration(k) * 5 * time.Second)
		in := forced(now, 5000) // still drawing
		in.Fault = true
		d, st = c.Decide(cfg, in, st, now)
		if d.Command.W() != 0 || d.Command.Keep() || d.Binding != core.BindingFault || !d.Conditions.Fault {
			t.Fatalf("faulted, tick %d: %+v, want off naming %s", k, d, core.BindingFault)
		}
	}
	if len(st.Protect.Stops) != 1 || st.Protect.Stops[0] != coretest.At(5*time.Second) {
		t.Errorf("stops counted %v, want the one at 5s", st.Protect.Stops)
	}
	// The fault clears: the forced run restarts at no more than the floor, once
	// the stop is seen followed.
	var started bool
	for k := 4; k <= 12 && !started; k++ {
		now := coretest.At(time.Duration(k) * 5 * time.Second)
		d, st = c.Decide(cfg, forced(now, st.Command.W()), st, now)
		if d.Conditions.Fault {
			t.Fatalf("fault cleared: %+v", d)
		}
		if d.Command.W() > 0 {
			started = true
			if d.Command.W() > cfg.Load.FloorW || d.Binding != core.BindingFault {
				t.Errorf("restart after the fault: %+v, want at no more than the %v W floor naming %s", d, cfg.Load.FloorW, core.BindingFault)
			}
		}
	}
	if !started {
		t.Fatalf("not restarted after the fault: %+v", d)
	}

	// A lost link outranks a fault: a lost load is not commanded.
	c, st = running(t, 5000)
	in = forced(coretest.At(5*time.Second), 5000)
	in.Fault, in.LastReport = true, time.Time{}
	if d, _ = c.Decide(cfg, in, st, coretest.At(5*time.Second)); !d.Command.None() || d.Binding != core.BindingLost {
		t.Errorf("lost and faulted: %+v, want nothing sent naming %s", d, core.BindingLost)
	}
}

// DEC-RUNNING-LOAD-NEVER-BELOW-FLOOR:
// a running load on fresh measurements whose floor rises under a held command
// (1400 W to 1500 W, as a floor declared in current does at a higher voltage)
// is lifted to the new floor, and no higher, whatever held it: an unconfirmed
// change on ample surplus, or an unconfirmed fail-safe. On a stale draw the
// lift is not made: the stale path holds or lowers the command, to at most the
// lower of the previous command and the floor (OBL-SAFETY-001), naming
// stale measurements. The safety check judges every decision, so the lift is
// no raise on that data.
func TestHeldCommandLiftedToARisenFloor(t *testing.T) {
	high := coretest.Cfg
	high.Load.FloorW = 1500
	for name, tc := range map[string]struct {
		spoil func(*core.Inputs)
		want  float64
		stale bool
	}{
		"change unconfirmed":    {func(in *core.Inputs) { in.LoadDraw.Received = coretest.T0 }, 1500, false},
		"draw stale":            {func(in *core.Inputs) { in.LoadDraw.Received = coretest.T0.Add(-time.Minute) }, 1400, true},
		"fail-safe unconfirmed": {func(in *core.Inputs) { in.FailSafeConfirmed = false; in.LoadDraw.Received = coretest.T0 }, 1500, false},
		// OBL-SAFETY-001.C1: a stale site measurement alone
		// stops the lift as a stale draw does.
		"site stale": {func(in *core.Inputs) {
			in.LoadDraw.Received = coretest.T0
			in.Site.Grid.Received = coretest.T0.Add(-time.Minute)
		}, 1400, true},
	} {
		c, st := running(t, 1400)
		now := coretest.At(5 * time.Second)
		in := drawing(now, 1400)
		in.Site.Grid = coretest.R(-9000, now) // ample surplus: only the hold keeps it down
		tc.spoil(&in)
		d, _ := c.Decide(high, in, st, now)
		if d.Command != (core.Level(tc.want)) {
			t.Errorf("%s: floor risen to 1500 W under a held 1400 W: %+v, want exactly %v W", name, d, tc.want)
		}
		if tc.stale && d.Binding != core.BindingStale {
			t.Errorf("%s: %+v, want the stale hold naming %s", name, d, core.BindingStale)
		}
	}
}

// DEC-RUNNING-LOAD-NEVER-BELOW-FLOOR:
// the lift never starts a load: a load commanded off stays off as its floor
// rises, on surplus too short to start it and on stale data alike; and a
// running load that is stopped, by a request or a fault, is stopped, not
// lifted.
func TestRisingFloorNeverStartsOrHoldsUpALoad(t *testing.T) {
	high := coretest.Cfg
	high.Load.FloorW = 1500
	c := safetycheck.New(t)
	var st core.State
	for k, cf := range []core.Config{coretest.Cfg, high, high} {
		now := coretest.At(time.Duration(k) * 5 * time.Second)
		in := coretest.Fresh(now)
		in.Site.Grid = coretest.R(200, now) // importing: nothing to start on
		if k == 2 {
			in.LoadDraw.Received = now.Add(-time.Minute)
		}
		var d core.Decision
		d, st = c.Decide(cf, in, st, now)
		if d.Command != core.Level(0) {
			t.Fatalf("stopped load, floor %v W, tick %d: %+v, want it left off", cf.Load.FloorW, k, d)
		}
	}
	for name, stop := range map[string]func(*core.Inputs){
		"stop request": func(in *core.Inputs) { in.Request = core.Request{Kind: core.RequestStop} },
		"fault":        func(in *core.Inputs) { in.Fault = true },
	} {
		c, st := running(t, 1400)
		now := coretest.At(5 * time.Second)
		in := drawing(now, 1400)
		in.LoadDraw.Received = coretest.T0 // its last change unconfirmed
		stop(&in)
		if d, _ := c.Decide(high, in, st, now); d.Command.W() != 0 {
			t.Errorf("%s under a risen floor: %+v, want it stopped", name, d)
		}
	}
}

// REQ-LOST-LOAD-001.C4: a decision that starts or raises a
// load counts it at no less than the command it sends, not only at the command
// before it: a forced run from off, then a raise from the floor.
// REQ-LOST-LOAD-001.C4
func TestCountedAtTheCommandItSends(t *testing.T) {
	forced := func(in core.Inputs) core.Inputs {
		in.Request = core.Request{Kind: core.RequestForced, W: 7000}
		return in
	}
	d, _ := safetycheck.New(t).Decide(coretest.Cfg, forced(coretest.Fresh(coretest.T0)), core.State{}, coretest.T0)
	if d.Command.W() != 7000 || d.CountedW != 7000 {
		t.Errorf("forced run from off: %+v, want counted at the 7000 W it starts at", d)
	}
	c, st := running(t, coretest.Cfg.Load.FloorW)
	now := coretest.At(5 * time.Second)
	d, _ = c.Decide(coretest.Cfg, forced(drawing(now, coretest.Cfg.Load.FloorW)), st, now)
	if !(d.Command.W() > coretest.Cfg.Load.FloorW) || d.CountedW != d.Command.W() {
		t.Errorf("raise from the floor: %+v, want raised and counted at the command it sends", d)
	}
}

// lostAndBack runs a load the core commanded at 3000 W, seen drawing it at
// 5 s, through a lost stretch (last report at 5 s, a 30 s loss bound) until it
// reports again at 60 s with ret's inputs, and returns the check, that
// decision and the state after it.
func lostAndBack(t *testing.T, cfg core.Config, st0 func(*core.State), ret func(now time.Time) core.Inputs) (
	*safetycheck.Check, core.Decision, core.State) {
	t.Helper()
	cfg.LossBound = 30 * time.Second
	c, st := running(t, 3000)
	if st0 != nil {
		st0(&st)
	}
	var d core.Decision
	last := coretest.At(5 * time.Second)
	d, st = c.Decide(cfg, drawing(last, 3000), st, last)
	for k := 8; k <= 11; k++ {
		now := coretest.At(time.Duration(k) * 5 * time.Second)
		in := drawing(now, 0)
		in.LastReport = last
		if d, st = c.Decide(cfg, in, st, now); !d.Command.None() {
			t.Fatalf("lost at %s: %+v", now.Sub(coretest.T0), d)
		}
	}
	now := coretest.At(time.Minute)
	d, st = c.Decide(cfg, ret(now), st, now)
	return c, d, st
}

// stoppedOnReturn is the load reporting again, stopped by its fail-safe, on
// ample surplus, with a guaranteed draw that entitles a start at once.
func stoppedOnReturn(now time.Time) core.Inputs {
	in := drawing(now, 0)
	in.RunState = protect.Stopped
	in.Site.Grid = coretest.R(-9000, now)
	in.AllowanceW = coretest.Cfg.Load.FloorW
	return in
}

// DEC-DEVICES-OWN-THEIR-FAIL-SAFE:
// the command sent before a lost stretch no longer holds at a load not seen
// running on its return, so every rule reads it as off: a restart on stale or
// missing data is no hold of a running load but a start, and is not made,
// naming stale measurements; on fresh data the start rules apply, so a load
// with neither sustained surplus nor a guaranteed draw stays off. A load whose
// run state is unknown on its return, with no protection to keep it as it is,
// is not started on stale data either. The safety check judges every decision.
// REQ-PROTECTION-STATE-UNKNOWN-001.C1
func TestReturnNotSeenRunningIsJudgedAsAnyStart(t *testing.T) {
	for name, tc := range map[string]struct {
		ret  func(now time.Time) core.Inputs
		want core.Binding
	}{
		"seen stopped, site stale": {func(now time.Time) core.Inputs {
			in := stoppedOnReturn(now)
			in.Site.Grid.Received = now.Add(-2 * time.Minute)
			return in
		}, core.BindingStale},
		"seen stopped, draw stale": {func(now time.Time) core.Inputs {
			in := stoppedOnReturn(now)
			in.LoadDraw.Received = now.Add(-time.Minute)
			return in
		}, core.BindingStale},
		"unknown, site stale": {func(now time.Time) core.Inputs {
			in := stoppedOnReturn(now)
			in.RunState, in.LoadDraw = protect.Unknown, site.Reading{}
			in.Site.Grid.Received = now.Add(-2 * time.Minute)
			return in
		}, core.BindingStale},
		"seen stopped, importing, nothing guaranteed": {func(now time.Time) core.Inputs {
			in := stoppedOnReturn(now)
			in.AllowanceW, in.Site.Grid = 0, coretest.R(2000, now)
			return in
		}, core.BindingNoSustainedSurplus},
	} {
		_, d, st := lostAndBack(t, coretest.Cfg, nil, tc.ret)
		if d.Command != core.Level(0) || d.Binding != tc.want {
			t.Errorf("%s: %+v, want off naming %s", name, d, tc.want)
		}
		if st.Protect.Running {
			t.Errorf("%s: protection %+v, want no start recorded", name, st.Protect)
		}
	}
}

// DEC-DEVICES-OWN-THEIR-FAIL-SAFE: a
// load seen stopped on its return, on surplus alone, starts once the surplus
// has been sustained as any start needs, and then at no more than its floor,
// naming the lost link; a load seen running on its return is taken over at
// its floor at once.
// OBL-SAFETY-001.C7
func TestReturnStartsOnSustainedSurplusAtTheFloor(t *testing.T) {
	surplus := func(now time.Time) core.Inputs {
		in := stoppedOnReturn(now)
		in.AllowanceW = 0
		return in
	}
	back := coretest.At(time.Minute)
	c, d, st := lostAndBack(t, coretest.Cfg, nil, surplus)
	if d.Command != core.Level(0) {
		t.Fatalf("return seen stopped on surplus not yet sustained: %+v, want off", d)
	}
	var startedAt time.Time
	for k := 13; k <= 13+12*3 && startedAt.IsZero(); k++ {
		now := coretest.At(time.Duration(k) * 5 * time.Second)
		if d, st = c.Decide(coretest.Cfg, surplus(now), st, now); d.Command.W() > 0 {
			startedAt = now
		}
	}
	if startedAt.IsZero() || startedAt.Sub(back) < coretest.Cfg.Control.StartTime {
		t.Fatalf("started at %s after the return, want no sooner than the %s start time", startedAt.Sub(back), coretest.Cfg.Control.StartTime)
	}
	if d.Command != (core.Level(coretest.Cfg.Load.FloorW)) || d.Binding != core.BindingLost {
		t.Errorf("start after the return on sustained surplus: %+v, want the %v W floor naming %s",
			d, coretest.Cfg.Load.FloorW, core.BindingLost)
	}

	_, d, _ = lostAndBack(t, coretest.Cfg, nil, func(now time.Time) core.Inputs {
		in := drawing(now, 3000)
		in.Site.Grid = coretest.R(-9000, now)
		return in
	})
	if d.Command != (core.Level(coretest.Cfg.Load.FloorW)) || d.Binding != core.BindingLost {
		t.Errorf("return seen running: %+v, want the %v W floor at once naming %s", d, coretest.Cfg.Load.FloorW, core.BindingLost)
	}
}

// REQ-SELF-STOPPED-LOAD-001: the restart that ends a lost stretch
// is no resume: whether the load has left its commanded state is judged from
// when the restart is sent, so no resume is spent on it, and the first resume
// comes its response time after it.
// REQ-SELF-STOPPED-LOAD-001.C2
func TestRestartAfterLossIsNoResume(t *testing.T) {
	cfg := retrying()
	c, d, st := lostAndBack(t, cfg, nil, func(now time.Time) core.Inputs { return entitled(now, 0) })
	if d.Command.W() != cfg.Load.FloorW || d.Resume || st.Retries != 0 {
		t.Fatalf("restart after the loss: %+v, retries %d; want the floor, no resume", d, st.Retries)
	}
	var resumedAt time.Time
	for k := 13; k <= 16 && resumedAt.IsZero(); k++ {
		now := coretest.At(time.Duration(k) * 5 * time.Second)
		if d, st = c.Decide(cfg, entitled(now, 0), st, now); d.Resume {
			resumedAt = now
		}
	}
	// A resume is a start: it rests on the first draw taken more than the
	// response time after the restart (ticks 5 s apart).
	if want := coretest.At(time.Minute).Add(cfg.Control.ResponseTime + 5*time.Second); resumedAt != want || st.Retries != 1 {
		t.Errorf("first resume at %s, retries %d; want at %s, the first tick past the response time after the restart",
			resumedAt.Sub(coretest.T0), st.Retries, want.Sub(coretest.T0))
	}
}

// OBL-SAFETY-001.C7, DEF-BINDING-CONSTRAINT: the lost link is named over the
// declared alternative reduction: a load with the alternative engaged before
// its loss resumes at no more than its floor naming the lost link.
func TestLostLinkNamedOverTheAlternative(t *testing.T) {
	cfg := coretest.Cfg
	cfg.Load.Alternative = true
	_, d, _ := lostAndBack(t, cfg, func(st *core.State) { st.Alternative = true }, func(now time.Time) core.Inputs {
		in := drawing(now, 3000)
		in.Site.Grid = coretest.R(-9000, now)
		return in
	})
	if d.Command.W() != cfg.Load.FloorW || d.Binding != core.BindingLost {
		t.Errorf("return with the alternative engaged: %+v, want the %v W floor naming %s", d, cfg.Load.FloorW, core.BindingLost)
	}
}

// DEC-DEVICES-OWN-THEIR-FAIL-SAFE: while lost the load's fail-safe,
// not the core's command, commands it, so the resume after a lost stretch to
// a load seen stopped on its return is a start its declared minimum off time
// holds, from when it was seen stopped: held off naming the protection until
// then, and at its floor naming the lost link once it allows. The safety check
// judges every decision.
// OBL-SAFETY-001.C6, OBL-SAFETY-001.C7, REQ-PROTECTION-STATE-UNKNOWN-001.C2
func TestRestartAfterLossSeenStoppedIsAGatedStart(t *testing.T) {
	cfg := coretest.Cfg
	cfg.Load.Protections = protect.Declared{MinOff: 5 * time.Minute}
	back := coretest.At(time.Minute)
	c, d, st := lostAndBack(t, cfg, nil, stoppedOnReturn)
	restarted := false
	for k := 13; k <= 13+12*7 && !restarted; k++ {
		now := coretest.At(time.Duration(k-1) * 5 * time.Second)
		if k > 13 {
			d, st = c.Decide(cfg, stoppedOnReturn(now), st, now)
		}
		if now.Sub(back) < 5*time.Minute {
			// The restart on the return is refused by the protection; later
			// proposals to start are held by it alike.
			if d.Command.W() != 0 || k == 13 && d.Binding != core.BindingProtection {
				t.Fatalf("%s after the return: %+v, want held off, naming %s on the return", now.Sub(back), d, core.BindingProtection)
			}
			continue
		}
		if d.Command.W() != cfg.Load.FloorW || d.Binding != core.BindingLost {
			t.Errorf("minimum off time passed: %+v, want the %v W floor naming %s", d, cfg.Load.FloorW, core.BindingLost)
		}
		restarted = true
	}
	if !restarted {
		t.Errorf("not restarted after the minimum off time: %+v", d)
	}
}

// OBL-SAFETY-001.C7: a load seen running on its return
// resumes at its floor at once, with no start recorded: it never stopped.
// OBL-SAFETY-001.C7
func TestRestartAfterLossSeenRunningIsNoStart(t *testing.T) {
	cfg := coretest.Cfg
	cfg.Load.Protections = protect.Declared{MinOff: 5 * time.Minute}
	_, d, st := lostAndBack(t, cfg, nil, func(now time.Time) core.Inputs {
		in := drawing(now, 3000)
		in.Site.Grid = coretest.R(-9000, now)
		return in
	})
	if d.Command.W() != cfg.Load.FloorW || st.Protect.StartedAt != coretest.At(5*time.Second) || !st.Protect.Running {
		t.Errorf("return seen running: %+v, protection %+v; want the %v W floor at once, started at 5s",
			d, st.Protect, cfg.Load.FloorW)
	}
}

// REQ-PROTECTION-STATE-UNKNOWN-001: a load whose run state is unknown on
// its return is taken as having both just started and just stopped, so while
// its minimum off time forbids a start it is left as it is, at its floor
// ([core.Command.Keep()]), never commanded off by a stop its protections have
// not judged.
// REQ-PROTECTION-STATE-UNKNOWN-001.C1
func TestRestartAfterLossUnknownKeepsAtFloor(t *testing.T) {
	cfg := coretest.Cfg
	cfg.Load.Protections = protect.Declared{MinOn: 5 * time.Minute, MinOff: 5 * time.Minute}
	_, d, st := lostAndBack(t, cfg, nil, func(now time.Time) core.Inputs {
		in := coretest.Fresh(now)
		in.LoadDraw = site.Reading{} // neither reported nor measured
		return in
	})
	if d.Command != (core.Hold(cfg.Load.FloorW)) || st.Protect.Known {
		t.Errorf("return, run state unknown: %+v, protection %+v; want kept at the %v W floor, unknown",
			d, st.Protect, cfg.Load.FloorW)
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2, OBL-SAFETY-001.C6, DEC-DEVICES-OWN-THEIR-FAIL-SAFE:
// a command to run that the load was never seen running under still holds
// (only a loss ends it), so a load reporting stopped under a standing floor
// command, with a minimum off time declared, keeps that command: it is not
// refused, sent off and started again later.
func TestStandingCommandKeptUnderASelfStop(t *testing.T) {
	cfg := coretest.Cfg
	cfg.Load.Protections = protect.Declared{MinOff: 5 * time.Minute}
	c, st := running(t, cfg.Load.FloorW)
	for k := 1; k <= 24; k++ {
		now := coretest.At(time.Duration(k) * 5 * time.Second)
		in := entitled(now, 0)
		in.RunState = protect.Stopped
		var d core.Decision
		if d, st = c.Decide(cfg, in, st, now); d.Command != (core.Level(cfg.Load.FloorW)) {
			t.Fatalf("at %s, stopped by itself: %+v, want the standing %v W command kept", now.Sub(coretest.T0), d, cfg.Load.FloorW)
		}
	}
}

// REQ-LOST-LOAD-001: a load lost with a fail-safe draw
// above its pre-loss command is counted on its return, run state unknown, at
// that draw, not at the command that no longer holds.
func TestReturnCountedAtTheLostBound(t *testing.T) {
	cfg := coretest.Cfg
	cfg.Load.FailSafeTime, cfg.Load.FailSafeW = time.Second, 7000
	_, d, _ := lostAndBack(t, cfg, nil, func(now time.Time) core.Inputs {
		in := coretest.Fresh(now)
		in.LoadDraw = site.Reading{}
		return in
	})
	if d.CountedW != 7000 {
		t.Errorf("return, run state unknown: counted %v W, want the 7000 W it was counted at while lost", d.CountedW)
	}
}

// DEC-DEVICES-OWN-THEIR-FAIL-SAFE: the declared alternative reduction
// engaged before a loss does not hold on a return seen stopped: the minimum
// off time that holds the restart is named, and the alternative is released.
func TestReturnDropsThePreLossAlternative(t *testing.T) {
	cfg := coretest.Cfg
	cfg.Load.Alternative = true
	cfg.Load.Protections = protect.Declared{MinOff: 5 * time.Minute}
	_, d, st := lostAndBack(t, cfg, func(st *core.State) { st.Alternative = true }, stoppedOnReturn)
	if d.Command.W() != 0 || d.Binding != core.BindingProtection || st.Alternative {
		t.Errorf("return seen stopped: %+v, alternative %v; want held off naming %s, not engaged", d, st.Alternative, core.BindingProtection)
	}
}

// DEC-LAYERED-PURE-DECISION-CORE:
// a load that has left its commanded state by itself is not held running, so
// its resume is a start judged on the one path, from off: with the site's
// measurement stale it is not resumed, whether a guaranteed draw or surplus
// alone entitled it, and it is left off; once
// the site's measurement is fresh again, a load its guaranteed draw entitles
// is resumed, counted once. It is left off meanwhile, never repeated the
// command it stopped under (REQ-SELF-STOPPED-LOAD-001.C1).
func TestSelfStoppedLoadNotResumedOnStaleSiteData(t *testing.T) {
	for _, guaranteed := range []bool{true, false} {
		cfg := retrying()
		c, st := running(t, 3000)
		var d core.Decision
		tick := func(k int, w float64, stale bool) {
			now := coretest.At(time.Duration(k) * 5 * time.Second)
			in := drawing(now, w)
			if guaranteed {
				in = entitled(now, w)
			}
			if stale {
				in.Site.Grid.Received = now.Add(-90 * time.Second)
				in.Site.PV.Received = now.Add(-90 * time.Second)
			}
			d, st = c.Decide(cfg, in, st, now)
		}
		tick(1, 3000, false)
		for k := 2; k <= 6; k++ { // stops drawing at 10 s, the site's measurement stale
			if tick(k, 0, true); d.Resume || st.Retries != 0 || d.Command.W() != 0 {
				t.Fatalf("guaranteed %v, at %s, stopped by itself, site stale: %+v, retries %d; want no resume and no command to run: its restart is a start, never a repeat of the command it stopped under",
					guaranteed, coretest.At(time.Duration(k)*5*time.Second).Sub(coretest.T0), d, st.Retries)
			}
		}
		if !guaranteed {
			continue
		}
		resumes := 0
		for k := 7; k <= 10; k++ {
			if tick(k, 0, false); d.Resume {
				resumes++
			}
		}
		if resumes != 1 || st.Retries != 1 {
			t.Errorf("site fresh again: %d resumes, retries %d; want one", resumes, st.Retries)
		}
	}
}

// REQ-IMPORT-CUT-001.C3: a reading received during the loss
// does not set the usual excess on the tick the link returns, so the cap
// does not apply until the load is measured outside any change again.
func TestLostLinkReturnTickDoesNotRelearnTheUsualExcess(t *testing.T) {
	chk, st := running(t, 3000)
	now := coretest.T0
	for range 6 {
		now = now.Add(5 * time.Second)
		_, st = chk.Decide(coretest.Cfg, drawing(now, 3000), st, now)
	}
	lostAt := now.Add(5 * time.Second)
	in := drawing(lostAt, 3000)
	in.LastReport = lostAt.Add(-coretest.Cfg.LossBound)
	if _, st = chk.Decide(coretest.Cfg, in, st, lostAt); st.LostSince.IsZero() {
		t.Fatalf("setup: link not lost")
	}
	back := lostAt.Add(10 * time.Second)
	in = drawing(back, 3100)
	in.LoadDraw = coretest.R(3100, back.Add(-3*time.Second)) // received during the loss
	in.LastReport = back
	_, st = chk.Decide(coretest.Cfg, in, st, back)
	if st.Control.ExcessKnown || st.Control.ExcessW != 0 {
		t.Errorf("return tick: excess %v W known %v; want it not known", st.Control.ExcessW, st.Control.ExcessKnown)
	}
}

// REQ-IMPORT-CUT-001.C3: a running load measured outside any
// change has a known usual excess over its command; once its link is lost
// that excess is forgotten, so no cap on a measurement taken before a
// change's response time passed rests on it until the load is measured
// outside any change again.
// REQ-IMPORT-CUT-001.C3
func TestLostLinkForgetsTheUsualExcess(t *testing.T) {
	chk, st := running(t, 2000)
	now := coretest.T0
	for range 6 {
		now = now.Add(5 * time.Second)
		_, st = chk.Decide(coretest.Cfg, drawing(now, 2100), st, now)
	}
	if !st.Control.ExcessKnown || st.Control.ExcessW != 100 {
		t.Fatalf("setup: excess %v W, known %v; want 100 W known", st.Control.ExcessW, st.Control.ExcessKnown)
	}
	in := drawing(now.Add(5*time.Second), 2100)
	in.LastReport = now.Add(5*time.Second - coretest.Cfg.LossBound)
	d, st := chk.Decide(coretest.Cfg, in, st, now.Add(5*time.Second))
	if d.Binding != core.BindingLost || st.Control.ExcessKnown || st.Control.ExcessW != 0 {
		t.Fatalf("lost: %+v, excess %v W known %v; want the lost link naming %s and the excess forgotten",
			d, st.Control.ExcessW, st.Control.ExcessKnown, core.BindingLost)
	}
}

// afterStart drives a load just started at 3100 W from start: at +5 s it
// draws 3300 W, and a site measurement at +10.8 s, past the start's 10 s
// response time, shows 1000 W of import. It returns the decision on that
// site measurement. allowW is the guaranteed draw at +5 s and at +10.8 s.
func afterStart(t *testing.T, c core.Config, chk *safetycheck.Check, st core.State, start time.Time,
	allowW [2]float64) core.Decision {
	t.Helper()
	plus5 := start.Add(5 * time.Second)
	in := drawing(plus5, 3300)
	in.Site.Grid, in.AllowanceW = coretest.R(0, plus5), allowW[0]
	d, st := chk.Decide(c, in, st, plus5)
	if d.Command.W() != 3100 {
		t.Fatalf("setup, 5 s after the start: %+v, want 3100 W held", d)
	}
	siteAt := start.Add(10800 * time.Millisecond)
	in = drawing(siteAt, 3300)
	in.LoadDraw = coretest.R(3300, plus5)
	in.Site.Grid, in.AllowanceW = coretest.R(1000, siteAt), allowW[1]
	d, _ = chk.Decide(c, in, st, siteAt)
	return d
}

// REQ-IMPORT-CUT-001.C3: a resume is a start, so the usual
// excess learned before the load stopped by itself is forgotten on it, and
// no reading taken while it was stopped sets it. A load running at a 3100 W
// command and drawing 3300 W has a 200 W excess known; it stops by itself
// and is resumed to 3100 W; after the resume tick the excess is not known.
// It draws 3300 W at +5 s, and a site measurement at +10.8 s shows 1000 W of
// import: the load is counted at the 3300 W it draws and cut to the 2200 W
// margin level, not capped at its 3100 W command and cut to 2000 W.
// REQ-IMPORT-CUT-001.C3
func TestResumeForgetsTheUsualExcess(t *testing.T) {
	c := retrying()
	chk, st := running(t, 3100)
	now := coretest.T0
	var d core.Decision
	for range 6 {
		now = now.Add(5 * time.Second)
		in := drawing(now, 3300)
		in.Site.Grid = coretest.R(0, now)
		d, st = chk.Decide(c, in, st, now)
	}
	if d.Command.W() != 3100 || !st.Control.ExcessKnown || st.Control.ExcessW != 200 {
		t.Fatalf("setup: %+v, excess %v W known %v; want 3100 W held with 200 W known",
			d, st.Control.ExcessW, st.Control.ExcessKnown)
	}
	now = now.Add(5 * time.Second)
	in := drawing(now, 0) // stopped by itself
	in.Site.Grid, in.AllowanceW = coretest.R(0, now), 3100
	if d, st = chk.Decide(c, in, st, now); !d.Resume || d.Command.W() != 3100 {
		t.Fatalf("setup, stopped by itself: %+v, want resumed to 3100 W", d)
	}
	if st.Control.ExcessKnown || st.Control.ExcessW != 0 {
		t.Fatalf("after the resume tick: excess %v W known %v; want it not known",
			st.Control.ExcessW, st.Control.ExcessKnown)
	}
	if d := afterStart(t, c, chk, st, now, [2]float64{0, 0}); d.Command.W() != 2200 || d.Binding != core.BindingImportCut {
		t.Errorf("the site measurement 10.8 s after the resume showing 1000 W of import: %+v, want 2200 W naming %s",
			d, core.BindingImportCut)
	}
}

// REQ-IMPORT-CUT-001.C3: a start from a kept command is a
// start, so no reading taken under the kept command sets the usual excess
// and the start forgets any excess known before it. A load whose run state is
// unknown is kept at its floor. Every way into a kept command already leaves
// the excess not known, so the test sets a 200 W excess known on the kept
// command, standing for one any earlier path could leave, and the start must
// forget it. The load then reports stopped with no draw and its guaranteed
// draw starts it at 3100 W from the kept command. It draws 3300 W at +5 s,
// and a site measurement at +10.8 s shows 1000 W of import: the load is
// counted at the 3300 W it draws and cut to the 2200 W margin level, not
// capped at its 3100 W command and cut to 2000 W.
// REQ-IMPORT-CUT-001.C3
func TestStartFromAKeptCommandForgetsTheUsualExcess(t *testing.T) {
	c := coretest.Cfg
	c.Load.Protections = protect.Declared{MinOn: time.Minute, MinOff: 10 * time.Second}
	chk := safetycheck.New(t)
	st := core.State{}
	now := coretest.T0
	var d core.Decision
	for range 4 {
		now = now.Add(5 * time.Second)
		in := coretest.Fresh(now)
		in.LoadDraw = coretest.R(0, time.Time{}) // neither reported nor measured
		in.Site.Grid, in.AllowanceW = coretest.R(0, now), 3100
		d, st = chk.Decide(c, in, st, now)
	}
	if d.Command != (core.Hold(coretest.Cfg.Load.FloorW)) {
		t.Fatalf("setup, run state unknown: %+v, want kept at the %v W floor", d, coretest.Cfg.Load.FloorW)
	}
	st.Control.ExcessW, st.Control.ExcessKnown = 200, true
	now = now.Add(5 * time.Second)
	in := drawing(now, 0)
	in.RunState = protect.Stopped
	in.Site.Grid, in.AllowanceW = coretest.R(0, now), 3100
	if d, st = chk.Decide(c, in, st, now); d.Command != (core.Level(3100)) {
		t.Fatalf("setup, reported stopped under the kept command: %+v, want started at 3100 W", d)
	}
	if st.Control.ExcessKnown || st.Control.ExcessW != 0 {
		t.Fatalf("after the start: excess %v W known %v; want it not known", st.Control.ExcessW, st.Control.ExcessKnown)
	}
	if d := afterStart(t, c, chk, st, now, [2]float64{3100, 2000}); d.Command.W() != 2200 || d.Binding != core.BindingImportCut {
		t.Errorf("the site measurement 10.8 s after the start showing 1000 W of import: %+v, want 2200 W naming %s",
			d, core.BindingImportCut)
	}
}

// REQ-IMPORT-CUT-001.C3: a fresh reading of no draw is a stop
// whatever run state is reported, and forgets the usual excess; a load that
// stops by itself and restarts by itself learns it afresh. A load running at
// a 3000 W command and drawing 3200 W has a 200 W excess known; it stops
// drawing while reporting running, and the excess is forgotten on the first
// reading of 0 W. It restarts by itself, drawing 3200 W at its command with
// no change in the last response time: the reading shows it following its
// command and teaches the 200 W excess afresh.
// REQ-IMPORT-CUT-001.C3
func TestReadingOfNoDrawForgetsTheUsualExcessAndARestartLearnsItAfresh(t *testing.T) {
	chk, st := running(t, 3100)
	now := coretest.T0.Add(5 * time.Second)
	tick := func(in core.Inputs) core.Decision {
		t.Helper()
		var d core.Decision
		d, st = chk.Decide(coretest.Cfg, in, st, now)
		return d
	}
	in := drawing(now, 3200) // cut to 3000 W, so the core holds a record of its command
	in.Site.Grid, in.RunState = coretest.R(100, now), protect.Running
	if d := tick(in); d.Command.W() != 3000 {
		t.Fatalf("setup, the first cut: %+v, want 3000 W", d)
	}
	for range 6 {
		now = now.Add(5 * time.Second)
		in := drawing(now, 3200)
		in.Site.Grid, in.RunState = coretest.R(0, now), protect.Running
		tick(in)
	}
	if !st.Control.ExcessKnown || st.Control.ExcessW != 200 {
		t.Fatalf("setup: excess %v W known %v; want 200 W known", st.Control.ExcessW, st.Control.ExcessKnown)
	}
	for i := range 3 {
		now = now.Add(5 * time.Second)
		in := drawing(now, 0) // stopped drawing, still reporting running
		in.Site.Grid, in.RunState = coretest.R(0, now), protect.Running
		if d := tick(in); d.Command.W() != 3000 {
			t.Fatalf("setup, stopped drawing tick %d: %+v, want 3000 W kept", i+1, d)
		}
		if st.Control.ExcessKnown || st.Control.ExcessW != 0 {
			t.Fatalf("reporting running at 0 W, tick %d: excess %v W known %v; want it forgotten",
				i+1, st.Control.ExcessW, st.Control.ExcessKnown)
		}
	}
	now = now.Add(5 * time.Second)
	in = drawing(now, 3200) // restarted by itself, at its command, outside any change
	in.Site.Grid, in.RunState = coretest.R(0, now), protect.Running
	tick(in)
	if !st.Control.ExcessKnown || st.Control.ExcessW != 200 {
		t.Errorf("restarted by itself and drawing 3200 W at 3000 W: excess %v W known %v; want 200 W learned afresh",
			st.Control.ExcessW, st.Control.ExcessKnown)
	}
}

// REQ-IMPORT-CUT-001.C3: on the tick its link returns the load
// is not following a command of the core's (its device's fail-safe commanded
// it while lost), so no reading then sets the usual excess, and a site
// measurement first seen on that tick has no cap on the load's earlier
// reading. With a long draw freshness limit, a load cut from 3000 W to 1800 W
// still reads 3000 W 5 s after the cut, then its link is lost for a minute.
// On its return a site measurement shows 500 W of import, and the load's
// next reading, 1800 W, comes after it. The reading from before the loss
// counts as it is, 3000 W: had the return tick's reading set an excess of
// nothing, it would be capped at the 1800 W command.
// REQ-IMPORT-CUT-001.C3
func TestLostLinkReturnTickSetsNoCap(t *testing.T) {
	c := coretest.Cfg
	c.Load.Draw.MaxAge = 5 * time.Minute
	chk, st := running(t, 3100)
	now := coretest.T0
	tick := func(in core.Inputs) core.Decision {
		t.Helper()
		var d core.Decision
		d, st = chk.Decide(c, in, st, now)
		return d
	}
	for i := range 7 {
		now = now.Add(5 * time.Second)
		in := drawing(now, 3000)
		in.Site.Grid = coretest.R(0, now)
		if i == 0 {
			in.LoadDraw, in.Site.Grid = coretest.R(3200, now), coretest.R(100, now) // cut to 3000 W: the core holds a record
		}
		if d := tick(in); d.Command.W() != 3000 {
			t.Fatalf("setup at %s: %+v, want 3000 W", now.Sub(coretest.T0), d)
		}
	}
	now = now.Add(5 * time.Second)
	cutAt := now
	in := drawing(now, 3000)
	in.Site.Grid, in.AllowanceW = coretest.R(1100, now), c.Load.FloorW
	if d := tick(in); d.Command.W() != 1800 || d.Binding != core.BindingImportCut {
		t.Fatalf("setup, the cut: %+v, want 1800 W naming %s", d, core.BindingImportCut)
	}
	now = cutAt.Add(5 * time.Second)
	in = drawing(now, 3000) // still its old draw, inside the cut's response time
	in.Site.Grid, in.AllowanceW = coretest.R(1100, cutAt), c.Load.FloorW
	if d := tick(in); d.Command.W() != 1800 {
		t.Fatalf("setup, 5 s after the cut: %+v, want 1800 W held", d)
	}
	now = cutAt.Add(10 * time.Second)
	in = drawing(now, 3000)
	in.LastReport = now.Add(-c.LossBound)
	if tick(in); st.LostSince.IsZero() {
		t.Fatalf("setup: link not lost")
	}
	now = cutAt.Add(70 * time.Second)
	siteAt := now.Add(-2 * time.Second)
	in = drawing(now, 1800)
	in.LoadDraw = coretest.R(1800, now.Add(-time.Second))
	in.Site.Grid, in.AllowanceW = coretest.R(500, siteAt), c.Load.FloorW
	tick(in)
	if x, ok := st.Window.At(siteAt); !ok || x.Draw.HighW != 3000 {
		t.Errorf("the site measurement first seen on the return tick: %+v, ok %v; want the load counted at 3000 W, uncapped",
			x, ok)
	}
}

// REQ-IMPORT-CUT-001.C3: whether a measurement teaches the usual
// excess is judged from the measurement alone, never from a floor or a run
// state. A load at a 1900 W command with a 200 W excess known stops drawing
// while its floor rises to 1950 W, above its command. On fresh and on stale
// site data, and whatever run state it reports, its fresh 0 W reading is a
// stop and forgets the excess, and it is not relearned from a reading below
// the command less the tolerance.
// REQ-IMPORT-CUT-001.C3
func TestStoppedBelowTheFloorForgetsTheUsualExcess(t *testing.T) {
	c := coretest.Cfg
	c.Load.FloorW = 1950
	for _, siteFresh := range []bool{true, false} {
		for _, rs := range []protect.Found{protect.Running, protect.Stopped, protect.Unknown} {
			chk, st := running(t, 1900)
			st.Control.ExcessW, st.Control.ExcessKnown = 200, true
			now := coretest.T0.Add(15 * time.Second)
			in := drawing(now, 0)
			in.RunState = rs
			if !siteFresh {
				stale := now.Add(-2 * time.Minute)
				in.Site.Grid, in.Site.PV = coretest.R(-3000, stale), coretest.R(4000, stale)
			}
			_, st = chk.Decide(c, in, st, now)
			if st.Control.ExcessKnown || st.Control.ExcessW != 0 {
				t.Errorf("site fresh %v, run state %v: excess %v W known %v; want it forgotten",
					siteFresh, rs, st.Control.ExcessW, st.Control.ExcessKnown)
			}
		}
	}
}

// REQ-IMPORT-CUT-001.C3: a load at a 3000 W command, above its
// floor, with no excess known, reports stopped and reads a fresh 0 W, its
// resumes spent so the command stands. The reading is not at least the
// command less the tolerance, so it does not teach the excess: it stays not
// known rather than becoming a known excess of nothing.
// REQ-IMPORT-CUT-001.C3
func TestReportedStoppedAtNoDrawDoesNotLearnTheUsualExcess(t *testing.T) {
	c := coretest.Cfg
	c.RetryCount = 0
	chk, st := running(t, 3000)
	now := coretest.T0
	for i := range 3 {
		now = now.Add(15 * time.Second)
		in := drawing(now, 0)
		in.RunState = protect.Stopped
		var d core.Decision
		d, st = chk.Decide(c, in, st, now)
		if d.Command.W() != 3000 {
			t.Fatalf("setup, tick %d: %+v, want the 3000 W command standing", i+1, d)
		}
		if st.Control.ExcessKnown {
			t.Fatalf("reported stopped at 0 W, tick %d: excess %v W known; want not known", i+1, st.Control.ExcessW)
		}
	}
}

// REQ-IMPORT-CUT-001.C3: a load cut to 3000 W, with no excess
// known, that then draws a steady 2600 W, under its command by more than the
// 300 W tolerance, never
// shows itself following the command, so no reading of it sets the usual
// excess and the cap on a pre-change reading stays off.
// REQ-IMPORT-CUT-001.C3
func TestSteadilyUnderTheCommandNeverSetsTheUsualExcess(t *testing.T) {
	chk, st := running(t, 3100)
	now := coretest.T0.Add(5 * time.Second)
	in := drawing(now, 3200) // cut to 3000 W, so the core holds a record of its command
	in.Site.Grid, in.RunState = coretest.R(100, now), protect.Running
	d, st := chk.Decide(coretest.Cfg, in, st, now)
	if d.Command.W() != 3000 {
		t.Fatalf("setup, the cut: %+v, want 3000 W", d)
	}
	// The setup tick's 3200 W reading against the 3100 W command taught an
	// excess; start with none known, as for a load never seen following.
	st.Control.ExcessW, st.Control.ExcessKnown = 0, false
	for range 6 {
		now = now.Add(5 * time.Second)
		in := drawing(now, 2600)
		in.Site.Grid, in.RunState = coretest.R(0, now), protect.Running
		d, st = chk.Decide(coretest.Cfg, in, st, now)
		if d.Command.W() != 3000 {
			t.Fatalf("setup at %s: %+v, want 3000 W", now.Sub(coretest.T0), d)
		}
		if st.Control.ExcessKnown {
			t.Fatalf("drawing 2600 W under a 3000 W command at %s: excess %v W known; want not known",
				now.Sub(coretest.T0), st.Control.ExcessW)
		}
		if cm := st.Control.Commanded(coretest.Cfg.Control, now); !cm.Settled.IsZero() {
			t.Fatalf("drawing 2600 W under a 3000 W command at %s: cap %v W from %s; want no cap",
				now.Sub(coretest.T0), cm.CapW, cm.Settled.Sub(coretest.T0))
		}
	}
}

// OBL-SAFETY-001.C7, OBL-SAFETY-001.C2, DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING:
// a load the core left off, lost, and seen running on its return, started by
// its own fail-safe, has no command of the core's holding at it: the core
// takes it over at exactly its floor at once, on a stale grid measurement, a
// stale or missing draw, and fresh data alike, and the safety check, judging
// from its own inputs, passes that takeover. Three more ticks on the same
// evidence keep it there on stale data and never take it below its floor.
func TestTakeoverOnReturnPassesTheCheck(t *testing.T) {
	cfg := coretest.Cfg
	cfg.LossBound = 30 * time.Second
	for name, spoil := range map[string]func(*core.Inputs, time.Time){
		"grid stale":   func(in *core.Inputs, now time.Time) { in.Site.Grid.Received = now.Add(-2 * time.Minute) },
		"draw stale":   func(in *core.Inputs, now time.Time) { in.LoadDraw.Received = now.Add(-time.Minute) },
		"draw missing": func(in *core.Inputs, _ time.Time) { in.LoadDraw = site.Reading{} },
		"fresh":        nil,
	} {
		c := safetycheck.New(t)
		in := drawing(coretest.T0, 0)
		in.RunState, in.Site.Grid = protect.Stopped, coretest.R(500, coretest.T0) // no surplus: left off
		d, st := c.Decide(cfg, in, core.State{}, coretest.T0)
		if d.Command != core.Level(0) {
			t.Fatalf("%s, setup: %+v, want off", name, d)
		}
		for k := 1; k <= 8; k++ { // its last report, at t0, ages past the loss bound
			now := coretest.At(time.Duration(k) * 5 * time.Second)
			lost := drawing(now, 0)
			lost.LastReport = coretest.T0
			d, st = c.Decide(cfg, lost, st, now)
		}
		if !d.Command.None() {
			t.Fatalf("%s, setup: not lost: %+v", name, d)
		}
		for i := range 4 {
			now := coretest.At(45*time.Second + time.Duration(i)*5*time.Second)
			back := drawing(now, 2000)
			back.RunState, back.Site.Grid = protect.Running, coretest.R(-200, now)
			if spoil != nil {
				spoil(&back, now)
			}
			d, st = c.Decide(cfg, back, st, now)
			switch {
			case i == 0 && d.Command != (core.Level(cfg.Load.FloorW)):
				t.Errorf("%s, on its return: %+v, want exactly the %v W floor", name, d, cfg.Load.FloorW)
			case i > 0 && spoil != nil && d.Command != (core.Level(cfg.Load.FloorW)):
				t.Errorf("%s, tick %d on the same evidence: %+v, want still the floor", name, i, d)
			case d.Command.W() < cfg.Load.FloorW:
				t.Errorf("%s, tick %d: %+v, below the floor", name, i, d)
			}
		}
	}
}

// OBL-SAFETY-001.C7, OBL-SAFETY-001.C2, DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING:
// a load the core ran above its floor, then lost, and seen running on its
// return on stale data has no command of the core's holding at it any more:
// the core takes it over at exactly its floor, and the safety check, which
// judges from the floor and not from the lost command, passes that takeover.
func TestTakeoverOnReturnFromAboveTheFloorPassesTheCheck(t *testing.T) {
	cfg := coretest.Cfg
	cfg.LossBound = 30 * time.Second
	for name, spoil := range map[string]func(*core.Inputs, time.Time){
		"grid stale": func(in *core.Inputs, now time.Time) { in.Site.Grid.Received = now.Add(-2 * time.Minute) },
		"draw stale": func(in *core.Inputs, now time.Time) { in.LoadDraw.Received = now.Add(-time.Minute) },
	} {
		c, st := running(t, 3000)
		in := drawing(coretest.At(5*time.Second), 3000)
		in.RunState = protect.Running
		d, st := c.Decide(cfg, in, st, coretest.At(5*time.Second))
		if d.Command.W() <= cfg.Load.FloorW {
			t.Fatalf("%s, setup: %+v, want above the %v W floor", name, d, cfg.Load.FloorW)
		}
		for k := 2; k <= 9; k++ { // its last report, at 5 s, ages past the loss bound
			now := coretest.At(time.Duration(k) * 5 * time.Second)
			lost := drawing(now, 3000)
			lost.LastReport = coretest.At(5 * time.Second)
			d, st = c.Decide(cfg, lost, st, now)
		}
		if !d.Command.None() {
			t.Fatalf("%s, setup: not lost: %+v", name, d)
		}
		for i := range 4 {
			now := coretest.At(50*time.Second + time.Duration(i)*5*time.Second)
			back := drawing(now, 3000)
			back.RunState = protect.Running
			spoil(&back, now)
			d, st = c.Decide(cfg, back, st, now)
			if d.Command != (core.Level(cfg.Load.FloorW)) {
				t.Errorf("%s, tick %d on its return: %+v, want exactly the %v W floor", name, i, d, cfg.Load.FloorW)
			}
		}
	}
}

// REQ-SELF-STOPPED-LOAD-001.C1: a load that has left its commanded state while
// reporting itself satisfied is idle: it is not sent a resume, not shown not
// responding, and its command is held, at one step before the response time
// of the command, exactly at it, and one step after it (the load has left only
// when the fresh draw is taken strictly more than the response time after the
// command). The same readings from a load not reporting itself satisfied are
// the near-miss: left one step after the response time, it is sent a resume.
func TestSatisfiedLoadThatHasLeftIsNotResumed(t *testing.T) {
	cfg := retrying()
	floor := cfg.Load.FloorW
	resp := cfg.ResponseTime()
	for _, c := range []struct {
		name      string
		after     time.Duration // the fresh draw's age past the command, against the response time
		satisfied bool
		resumed   bool
	}{
		{"positive: satisfied a step after the response time", resp + time.Second, true, false},
		{"boundary: satisfied exactly at the response time", resp, true, false},
		{"boundary: satisfied a step before the response time", resp - time.Second, true, false},
		{"near-miss: not satisfied a step after the response time", resp + time.Second, false, true},
		{"boundary: not satisfied exactly at the response time", resp, false, false},
		{"boundary: not satisfied a step before the response time", resp - time.Second, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			ch, st := running(t, floor)
			now := coretest.T0.Add(c.after)
			in := entitled(now, 0)
			in.Satisfied = c.satisfied
			d, next := ch.Decide(cfg, in, st, now)
			if c.satisfied && (next.Retries != 0 || !next.RetriedAt.IsZero() || next.SentAt != st.SentAt ||
				next.Command != st.Command) {
				t.Errorf("a satisfied load was counted a resume or its command resent: retries %d, sent %s, command %v", next.Retries, next.SentAt.Sub(coretest.T0), next.Command)
			}
			if d.Resume != c.resumed {
				t.Errorf("resume %v, want %v: %+v", d.Resume, c.resumed, d)
			}
			if !c.resumed && d.Conditions.NotResponding {
				t.Errorf("shown not responding: %+v", d)
			}
			if c.satisfied && (!d.Conditions.Idle || d.Command.W() != floor) {
				t.Errorf("a satisfied load's command is not held at its floor %v W, idle: %+v", floor, d)
			}
		})
	}
}

// selfStoppedRig is a core whose load, with a declared minimum off time of five
// minutes, is seen running for a minute and then stops by itself at stopAt,
// reporting stopped at no draw, with a guaranteed draw entitling it. step gives
// the decision at k seconds after the first tick.
type selfStoppedRig struct {
	t      *testing.T
	cfg    core.Config
	chk    *safetycheck.Check
	st     core.State
	d      core.Decision
	stopAt time.Duration
}

func newSelfStopped(t *testing.T, retries int) *selfStoppedRig {
	cfg := retrying()
	cfg.RetryCount = retries
	cfg.Load.Protections = protect.Declared{MinOff: 5 * time.Minute}
	c, st := running(t, cfg.Load.FloorW)
	r := &selfStoppedRig{t: t, cfg: cfg, chk: c, st: st, stopAt: time.Minute}
	for k := 5 * time.Second; k < r.stopAt; k += 5 * time.Second {
		r.step(k, true)
	}
	return r
}

// step decides at d after the start with the load running or stopped.
func (r *selfStoppedRig) step(d time.Duration, runs bool) core.Decision {
	now := coretest.At(d)
	w := 0.0
	if runs {
		w = r.cfg.Load.FloorW
	}
	in := entitled(now, w)
	in.RunState = protect.Stopped
	if runs {
		in.RunState = protect.Running
	}
	r.d, r.st = r.chk.Decide(r.cfg, in, r.st, now)
	return r.d
}

// REQ-SELF-STOPPED-LOAD-001.C1, OBL-SAFETY-001.C6: a load seen running that
// stops by itself and does not report itself satisfied is not commanded to run
// until its minimum off time has passed since it stopped; one decision before,
// it is off, naming the protection and when it ends; at the minimum off time
// the one command to run is its counted resume, and the alert follows a retry
// interval after it.
func TestSelfStoppedLoadRestartsAtItsMinimumOffAsItsCountedResume(t *testing.T) {
	r := newSelfStopped(t, 1)
	floor := r.cfg.Load.FloorW
	end := r.stopAt + 5*time.Second + 5*time.Minute // the stop is first seen at the next tick
	for k := r.stopAt + 5*time.Second; k < end; k += 5 * time.Second {
		d := r.step(k, false)
		// Its change to off is confirmed within the response time; after it the
		// protection that holds the start is named.
		named := k-r.stopAt > 30*time.Second
		if d.Command.W() != 0 || d.Resume || named && (d.Binding != core.BindingProtection || d.Hold == nil || d.Hold.What != protect.HoldMinOff) {
			t.Fatalf("at %v, %v after it stopped: %+v, want off, held by the minimum off time", k, k-r.stopAt, d)
		}
	}
	if d := r.step(end, false); d.Command.W() != floor || !d.Resume {
		t.Fatalf("at the minimum off time: %+v, want the one resume at the floor", d)
	}
	if r.st.Retries != 1 {
		t.Errorf("retries %d, want the resume counted once", r.st.Retries)
	}
	for k := end + 5*time.Second; k < end+r.cfg.RetryInterval; k += 5 * time.Second {
		if d := r.step(k, false); d.Conditions.NotResponding {
			t.Fatalf("at %v, before a retry interval after the resume: alerted", k-end)
		}
	}
	if d := r.step(end+r.cfg.RetryInterval, false); !d.Conditions.NotResponding {
		t.Errorf("a retry interval after the resume: %+v, want not responding", d)
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2: with its resumes spent a self-stopped load is
// never repeated the command it stopped under, as an uncounted start, once its
// minimum off time has passed: it stays off, and is alerted while its demand
// entitles it.
func TestSelfStoppedLoadWithItsResumesSpentIsNotRestartedUncounted(t *testing.T) {
	r := newSelfStopped(t, 1)
	r.st.Retries, r.st.RetriedAt = 1, coretest.At(0)
	for k := r.stopAt + 5*time.Second; k < r.stopAt+20*time.Minute; k += 5 * time.Second {
		d := r.step(k, false)
		if d.Command.W() != 0 || d.Resume {
			t.Fatalf("at %v after it stopped: %+v, want it left off, no restart", k-r.stopAt, d)
		}
	}
	if !r.d.Conditions.NotResponding {
		t.Errorf("%+v, want not responding for a load its demand entitles and that stays off", r.d)
	}
}

// REQ-SELF-STOPPED-LOAD-001.C1, .C2: a load that reports itself satisfied as it
// stops is left idle, not resumed and not held off by its protection: it keeps
// the command it stands under.
func TestSatisfiedLoadIsNotHeldOffByItsMinimumOff(t *testing.T) {
	r := newSelfStopped(t, 1)
	floor := r.cfg.Load.FloorW
	for k := r.stopAt + 5*time.Second; k < r.stopAt+10*time.Minute; k += 5 * time.Second {
		now := coretest.At(k)
		in := entitled(now, 0)
		in.RunState, in.Satisfied = protect.Stopped, true
		r.d, r.st = r.chk.Decide(r.cfg, in, r.st, now)
		if r.d.Command.W() != floor || r.d.Resume || !r.d.Conditions.Idle {
			t.Fatalf("at %v: %+v, want the standing command kept, idle, no resume", k-r.stopAt, r.d)
		}
	}
}
