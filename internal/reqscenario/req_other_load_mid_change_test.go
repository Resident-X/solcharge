package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// claimer is a load a commissioning check can hold: the rig for the first, the
// second's own handle.
type claimer interface{ Claim() *rs.Check }

// side is one of the two loads as a case sees it: the first through the rig,
// the second through its own handle.
type side interface {
	Cap(float64)
	LevelW() float64
	Changes() []rs.Delivery
	Params() rs.Params
	claimer
	DrawW() float64
	Ignore(float64)
}

// pair is the two-load rig with one load ranked ahead (other) and the other
// ranked behind (obs): obs is the load whose start or raise a site reading
// taken while other was mid-change must not justify. mirrored exchanges which
// of the two loads plays which part.
type pair struct {
	r          *rs.Rig
	obs, other side
}

func newPair(t *testing.T, mirrored bool) pair {
	r := rs.New(t, twoDemandSetup(!mirrored))
	if mirrored {
		return pair{r, r.Second(), r}
	}
	return pair{r, r, r.Second()}
}

// after is when each change of s happened after t0, in order.
func (p pair) after(s side, t0 time.Duration) []time.Duration {
	var out []time.Duration
	for _, c := range s.Changes() {
		if at := c.At.Sub(p.r.Epoch()) - t0; at > 0 {
			out = append(out, at)
		}
	}
	return out
}

// control is the span between control steps in these runs.
const control = 10 * time.Second

// raiseW is the rise in surplus raiseRun steps by.
const raiseW = 1500

// startRun holds other at its level by its own cap, steps the surplus to leave
// obs room to start once it has persisted, and lifts other's cap after lift so
// its command rises at a moment the case chooses (never when lift is
// negative). It returns when, after the step, other last changed (0 if never)
// and obs started.
func startRun(t *testing.T, mirrored bool, lift time.Duration) (otherChange, obsStart time.Duration) {
	t.Helper()
	return startRunWith(t, mirrored, lift, 0)
}

// startRunWith is startRun with the load ahead following late when lateFor is
// positive: until lateFor after the lift its draw stays at what it was before,
// whatever its command, and only then follows.
func startRunWith(t *testing.T, mirrored bool, lift, lateFor time.Duration) (otherChange, obsStart time.Duration) {
	t.Helper()
	pr := newPair(t, mirrored)
	r, p, q := pr.r, pr.obs.Params(), pr.other.Params()
	if lift < 0 {
		// The other has long since settled at its maximum, short of room for
		// the load behind.
		r.SetSurplus(q.MaxW + 1000)
		r.Run(10 * time.Minute)
	} else {
		r.SetSurplus(4000)
		r.Run(10 * time.Minute)
		pr.other.Cap(pr.other.LevelW() - 1)
	}
	r.SetSurplus(q.MaxW + p.FloorW + 400)
	t0 := r.Elapsed()
	if lift >= 0 {
		r.Run(lift)
		if lateFor > 0 {
			pr.other.Ignore(pr.other.LevelW())
		}
		pr.other.Cap(100000)
		if lateFor > 0 {
			r.Run(lateFor)
			if pr.other.DrawW() >= pr.other.LevelW() {
				t.Fatalf("the load ahead draws %v W at a command of %v W after %v: it was meant to be late following", pr.other.DrawW(), pr.other.LevelW(), lateFor)
			}
			// Late means past its response time yet still short of being
			// offered less: its command has not been lowered since the lift.
			if lateFor <= q.ResponseTime {
				t.Fatalf("the late following lasts %v, not past the response time %v", lateFor, q.ResponseTime)
			}
			if at, cut := reductionAfter(r, pr.other, t0+lift); cut {
				t.Fatalf("the load ahead was offered less %v after its lift, within the %v it was meant to follow late", at, lateFor)
			}
			pr.other.Ignore(0)
		}
	}
	r.Run(5 * time.Minute)
	if cs := pr.after(pr.other, t0); len(cs) > 0 {
		otherChange = cs[len(cs)-1]
	}
	for _, c := range pr.obs.Changes() {
		if at := c.At.Sub(r.Epoch()) - t0; at > 0 && c.W > 0 {
			return otherChange, at
		}
	}
	t.Fatalf("the load behind never started after the surplus step (the load ahead last changed at %v)", otherChange)
	return
}

// raiseRun settles obs running beside other at its maximum, steps the surplus
// up so obs can be raised, and throttles other at lift after the step so its
// command falls at a moment the case chooses (never when lift is negative).
// It returns when, after the step, other last changed (0 if never) and obs
// was last commanded.
func raiseRun(t *testing.T, mirrored bool, lift time.Duration) (otherChange, obsRaise time.Duration) {
	t.Helper()
	pr := newPair(t, mirrored)
	r, p, q := pr.r, pr.obs.Params(), pr.other.Params()
	r.SetSurplus(q.MaxW + p.FloorW + 400)
	r.Run(10 * time.Minute)
	r.SetSurplus(q.MaxW + p.FloorW + 400 + raiseW)
	t0 := r.Elapsed()
	if lift >= 0 {
		r.Run(lift)
		pr.other.Cap(3000)
	}
	r.Run(5 * time.Minute)
	if cs := pr.after(pr.other, t0); len(cs) > 0 {
		otherChange = cs[len(cs)-1]
	}
	cs := pr.after(pr.obs, t0)
	if len(cs) == 0 {
		t.Fatalf("the load behind was never commanded after the surplus step")
	}
	return otherChange, cs[len(cs)-1]
}

// measured is d rounded up to the next measurement: the program acts on
// evidence only at a control step, so evidence that takes d completes at the
// first step at or after d.
func measured(d time.Duration) time.Duration {
	return (d + control - 1) / control * control
}

// clearAfter is the first measurement strictly after the other's response time
// (a measurement exactly at its end is still mid-change as the program counts
// it).
func clearAfter(change, resp time.Duration) time.Duration {
	return ((change+resp)/control + 1) * control
}

// REQ-NO-OVERSTATED-SURPLUS-001.C2: through the running program, a site
// measurement taken while another load is mid-change, up to the end of its
// response time included, starts no load: the run of surplus the start waits
// on begins at the first measurement after that response time (positive); a
// measurement exactly at that end is still mid-change and one a control step
// later clears (boundary); another load that never changes leaves the start as
// soon as the run allows, as it would without the check (near-miss). Each load
// is shown observing the other.
func TestASiteReadingAnotherLoadWasMidChangeAtStartsNoLoad(t *testing.T) {
	t.Parallel()
	for _, mirrored := range []bool{false, true} {
		who := map[bool]string{false: "the second changing, the first starting", true: "the first changing, the second starting"}[mirrored]
		obsP := newPair(t, mirrored).obs.Params()
		startTime := obsP.StartTime
		// With nothing mid-change the load behind starts one control step to
		// the first measurement of the run, the start time after it, and the
		// evidence a rise of its floor plus the start margin needs, met at a
		// measurement (the run settles the load ahead first).
		nearMissStart := control + startTime + measured(obsP.RiseEvidence(obsP.FloorW+400))
		resp := newPair(t, mirrored).other.Params().ResponseTime
		for _, c := range []struct {
			name string
			lift time.Duration // when the other's cap is lifted after the surplus step
		}{
			{"boundary: the reading is the first after the response time", 135 * time.Second},
			{"boundary: the reading is exactly at the end of the response time", 137500 * time.Millisecond},
			{"boundary: a control step after the end of the response time", 145 * time.Second},
			{"positive: the reading is inside the response time", 140 * time.Second},
			{"positive: the other changed at the reading", 142500 * time.Millisecond},
		} {
			t.Run(who+"/"+c.name, func(t *testing.T) {
				change, start := startRun(t, mirrored, c.lift)
				want := clearAfter(change, resp) + startTime
				if start != want {
					t.Errorf("the load behind started at %v, want %v: the first reading after the other's response time (changed at %v, ending %v) plus the start time %v", start, want, change, change+resp, startTime)
				}
			})
		}
		t.Run(who+"/near-miss: the other changed long before", func(t *testing.T) {
			change, start := startRun(t, mirrored, -1)
			if change != 0 {
				t.Fatalf("the other changed at %v, want it held", change)
			}
			if want := nearMissStart; start != want {
				t.Errorf("the load behind started at %v, want %v: the time it starts with the check removed, as nothing is mid-change to wait for", start, want)
			}
		})
	}
}

// REQ-NO-OVERSTATED-SURPLUS-001.C2: through the running program, a site
// measurement taken while another load is mid-change justifies no raise of a
// running load: its raise comes the evidence a rise needs after the first
// measurement strictly after that response time (positive); a measurement
// exactly at the end of the response time is still mid-change and one a
// control step later clears (boundary); another load that never changes leaves
// the raise where it was without the check (near-miss). Each load is shown
// observing the other.
func TestASiteReadingAnotherLoadWasMidChangeAtRaisesNoLoad(t *testing.T) {
	t.Parallel()
	for _, mirrored := range []bool{false, true} {
		who := map[bool]string{false: "the second changing, the first raised", true: "the first changing, the second raised"}[mirrored]
		resp := newPair(t, mirrored).other.Params().ResponseTime
		// What the raise here waits on after the reading that opens it: the evidence
		// a rise of raiseW needs (the tuning's evidence per watt, bounded by its
		// minimum and full evidence, as Params gives it), met at a measurement.
		evidence := measured(newPair(t, mirrored).obs.Params().RiseEvidence(raiseW))
		for _, c := range []struct {
			name string
			lift time.Duration
		}{
			{"boundary: the reading is the first after the response time", 60 * time.Second},
			{"boundary: the reading is exactly at the end of the response time", 62500 * time.Millisecond},
			{"boundary: a control step after the end of the response time", 70 * time.Second},
			{"positive: the reading is inside the response time", 65 * time.Second},
		} {
			t.Run(who+"/"+c.name, func(t *testing.T) {
				change, raise := raiseRun(t, mirrored, c.lift)
				if want := clearAfter(change, resp) + evidence; raise != want {
					t.Errorf("the load behind was last raised at %v, want %v: the first reading after the other's response time (changed at %v, ending %v) plus the %v the raise waits", raise, want, change, change+resp, evidence)
				}
			})
		}
		t.Run(who+"/near-miss: the other never changes", func(t *testing.T) {
			change, raise := raiseRun(t, mirrored, -1)
			if change != 0 {
				t.Fatalf("the other changed at %v, want it held", change)
			}
			if want := control + evidence; raise != want {
				t.Errorf("the load behind was raised at %v, want %v: nothing mid-change to wait for", raise, want)
			}
		})
	}
}

// REQ-NO-OVERSTATED-SURPLUS-001.C2: with one load there is no other load to
// have been mid-change: nothing is held back, so the load starts as soon as
// the run of surplus allows (near-miss).
func TestASingleLoadHasNoOtherLoadToWaitOn(t *testing.T) {
	r := rs.New(t, rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(0, 0)}})
	p := r.Params()
	r.SetSurplus(p.MaxW)
	t0 := r.Elapsed()
	r.Run(5 * time.Minute)
	for _, c := range r.Changes() {
		if at := c.At.Sub(r.Epoch()) - t0; c.W > 0 {
			if at != p.StartTime+control {
				t.Errorf("the only load started at %v, want %v: the start time to the next measurement, with no other load to wait on", at, p.StartTime+control)
			}
			return
		}
	}
	t.Errorf("the only load never started")
}

// checkW is the level a commissioning check commands the second load to in
// these cases: below its maximum, so it is a change from where it settled.
const checkW = 3000

// checkedRun is startRun's shape with the second load held by a commissioning
// check instead of controlled: it settles at its maximum short of room for the
// first load, is claimed, the surplus steps to leave the first room to start,
// and the check commands it to checkW at lift after the step (never when lift
// is negative). It returns when, after the step, the check changed it (0 if
// never) and the first load started.
func checkedRun(t *testing.T, mirrored bool, lift time.Duration) (checkChange, obsStart time.Duration) {
	t.Helper()
	pr := newPair(t, mirrored)
	r, p, q := pr.r, pr.obs.Params(), pr.other.Params()
	r.SetSurplus(q.MaxW + 1000)
	r.Run(10 * time.Minute)
	chk := pr.other.Claim()
	t.Cleanup(chk.Release)
	r.SetSurplus(q.MaxW + p.FloorW + 400)
	t0 := r.Elapsed()
	if lift >= 0 {
		r.Run(lift)
		chk.Command(checkW)
		checkChange = lift
	}
	r.Run(5 * time.Minute)
	for _, c := range pr.obs.Changes() {
		if at := c.At.Sub(r.Epoch()) - t0; at > 0 && c.W > 0 {
			return checkChange, at
		}
	}
	t.Fatalf("the first load never started after the surplus step (the check changed the second at %v)", checkChange)
	return
}

// checkCase is where the response time of the check's change ends against the
// readings, and the first reading that clears it: strictly after the end.
type checkCase struct {
	name  string
	end   time.Duration
	clear time.Duration
}

// checkCases are the cases around the reading r, the first measurement the
// check's change is placed around: one control step before, an instant before,
// exactly at and (when after) one control step after the end of its response
// time, and between two readings with the change between two decisions.
func checkCases(r time.Duration, after bool) []checkCase {
	cs := []checkCase{
		{"boundary: the end is one control step before the reading", r - control, r},
		{"boundary: the end is just before the reading", r - time.Millisecond, r},
		{"boundary: the end is exactly at the reading", r, r + control},
		{"positive: the end is between two readings, the change between two decisions", r + 4*time.Second, r + control},
	}
	if after {
		cs = append(cs, checkCase{"boundary: the end is one control step after the reading", r + control, r + 2*control})
	}
	return cs
}

// REQ-NO-OVERSTATED-SURPLUS-001.C2: through the running program, a site
// measurement taken while a load under a commissioning check was mid-change
// starts no other load: the run of surplus the start waits on begins at the
// first measurement strictly after the check's change plus the response time
// (positive); a measurement exactly at that end is still mid-change, one
// instant before it is too, and one a control step later clears (boundary); a
// check that changes nothing leaves the start as soon as the run allows
// (near-miss). The check's command is sent between two control decisions.
func TestAReadingALoadUnderCheckWasMidChangeAtStartsNoLoad(t *testing.T) {
	t.Parallel()
	for _, mirrored := range []bool{false, true} {
		who := map[bool]string{false: "the second checked, the first starting", true: "the first checked, the second starting"}[mirrored]
		pr := newPair(t, mirrored)
		resp := pr.other.Params().ResponseTime
		p := pr.obs.Params()
		startTime := p.StartTime
		for _, c := range checkCases(40*time.Second, true) {
			t.Run(who+"/"+c.name, func(t *testing.T) {
				change, start := checkedRun(t, mirrored, c.end-resp)
				if got := clearAfter(change, resp); got != c.clear {
					t.Fatalf("the case is mis-set: the first reading after the end of the response time is %v, want %v", got, c.clear)
				}
				if want := c.clear + startTime; start != want {
					t.Errorf("the load behind started at %v, want %v: the first reading after the check's change at %v plus its response time %v (%v) plus the start time %v", start, want, change, resp, c.clear, startTime)
				}
			})
		}
		t.Run(who+"/near-miss: the check changed nothing", func(t *testing.T) {
			_, start := checkedRun(t, mirrored, -1)
			if want := control + measured(p.RiseEvidence(p.FloorW+400)) + startTime; start != want {
				t.Errorf("the load behind started at %v, want %v: the time it starts with nothing mid-change", start, want)
			}
		})
	}
}

// checkedRaise is raiseRun's shape with the second load held by a commissioning
// check: the first load runs beside it at its maximum, the surplus steps up so
// it can be raised, and the check lowers the second to checkW at lift after
// the step (never when lift is negative). It returns when, after the step, the
// check changed the second (0 if never) and the first load was first commanded.
func checkedRaise(t *testing.T, mirrored bool, lift time.Duration) (checkChange, obsRaise time.Duration) {
	t.Helper()
	return checkedRaiseWith(t, mirrored, lift, 0)
}

// checkedRaiseWith is checkedRaise with the second load following late when
// lateFor is positive: from the check's command until lateFor after it, its
// draw stays at what it was, whatever its command, and only then follows. The
// check's command is the one change of the load whose moment the case chooses
// (a controlled load changes only in answer to what the program sees of it).
func checkedRaiseWith(t *testing.T, mirrored bool, lift, lateFor time.Duration) (checkChange, obsRaise time.Duration) {
	t.Helper()
	pr := newPair(t, mirrored)
	r, p, q := pr.r, pr.obs.Params(), pr.other.Params()
	r.SetSurplus(q.MaxW + p.FloorW + 400)
	r.Run(10 * time.Minute)
	chk := pr.other.Claim()
	t.Cleanup(chk.Release)
	r.SetSurplus(q.MaxW + p.FloorW + 400 + raiseW)
	t0 := r.Elapsed()
	if lift >= 0 {
		r.Run(lift)
		if lateFor > 0 {
			pr.other.Ignore(pr.other.DrawW())
		}
		chk.Command(checkW)
		checkChange = lift
		if lateFor > 0 {
			r.Run(lateFor)
			// Late means past its response time with its draw still short of
			// following at every reading the window is judged at, the first
			// clear one included (a control step after the end of its response
			// time at the latest): its command has fallen and its draw has not.
			if lateFor < q.ResponseTime+2*control {
				t.Fatalf("the late following lasts %v, short of the first clear reading after the response time %v", lateFor, q.ResponseTime)
			}
			if pr.other.DrawW() <= checkW {
				t.Fatalf("the load ahead draws %v W at a command of %v W after %v: it was meant to be late following", pr.other.DrawW(), float64(checkW), lateFor)
			}
			pr.other.Ignore(0)
		}
	}
	r.Run(5 * time.Minute)
	cs := pr.after(pr.obs, t0)
	if len(cs) == 0 {
		t.Fatalf("the first load was never commanded after the surplus step")
	}
	return checkChange, cs[0]
}

// REQ-NO-OVERSTATED-SURPLUS-001.C2: through the running program, a site
// measurement taken while a load under a commissioning check was mid-change
// justifies no raise of a running load: its raise comes the evidence a rise
// needs after the first measurement strictly after that response time
// (positive); a measurement exactly at the end is still mid-change and one a
// control step later clears (boundary); a check that changes nothing leaves
// the raise where it was (near-miss).
func TestAReadingALoadUnderCheckWasMidChangeAtRaisesNoLoad(t *testing.T) {
	t.Parallel()
	for _, mirrored := range []bool{false, true} {
		who := map[bool]string{false: "the second checked, the first raised", true: "the first checked, the second raised"}[mirrored]
		pr := newPair(t, mirrored)
		resp := pr.other.Params().ResponseTime
		evidence := measured(pr.obs.Params().RiseEvidence(raiseW))
		for _, c := range checkCases(30*time.Second, false) {
			t.Run(who+"/"+c.name, func(t *testing.T) {
				change, raise := checkedRaise(t, mirrored, c.end-resp)
				if want := c.clear + evidence; raise != want {
					t.Errorf("the load behind was first raised at %v, want %v: the first reading after the check's change at %v plus its response time %v (%v) plus the %v the raise waits", raise, want, change, resp, c.clear, evidence)
				}
			})
		}
		t.Run(who+"/near-miss: the check changed nothing", func(t *testing.T) {
			_, raise := checkedRaise(t, mirrored, -1)
			if want := control + evidence; raise != want {
				t.Errorf("the load behind was raised at %v, want %v: nothing mid-change to wait for", raise, want)
			}
		})
	}
}

// REQ-NO-OVERSTATED-SURPLUS-001.C2: through the running program, the window of
// a load's change ends at the first measurement strictly after its response
// time whether that load follows its change early or late (one that has not
// followed by then is treated as not following): the raise of the load behind
// comes the evidence a rise needs after that measurement in both cases
// (positive); a measurement exactly at the end is still inside the window, one
// just before it too, and one a control step later is clear (boundary); a
// check that changes nothing leaves the raise where it was (near-miss). The
// change is the commissioning check's, the one change of a load whose moment
// the case chooses. Each load is shown observing the other.
func TestTheWindowOfALoadsChangeEndsAtItsResponseTimeForARaiseEarlyOrLate(t *testing.T) {
	t.Parallel()
	for _, mirrored := range []bool{false, true} {
		pr := newPair(t, mirrored)
		resp := pr.other.Params().ResponseTime
		evidence := measured(pr.obs.Params().RiseEvidence(raiseW))
		for _, mode := range []struct {
			name string
			late time.Duration // zero: follows early, at once
		}{{"early", 0}, {"late", 3 * resp}} {
			for _, c := range checkCases(30*time.Second, false) {
				t.Run(whoRaised(mirrored)+"/"+mode.name+"/"+c.name, func(t *testing.T) {
					change, raise := checkedRaiseWith(t, mirrored, c.end-resp, mode.late)
					if got := clearAfter(change, resp); got != c.clear {
						t.Fatalf("the case is mis-set: the first reading after the end of the response time is %v, want %v", got, c.clear)
					}
					if want := c.clear + evidence; raise != want {
						t.Errorf("the load behind was first raised at %v, want %v: the first reading after the change at %v plus its response time %v (%v) plus the %v the raise waits", raise, want, change, resp, c.clear, evidence)
					}
				})
			}
		}
		t.Run(whoRaised(mirrored)+"/near-miss: the check changed nothing", func(t *testing.T) {
			_, raise := checkedRaiseWith(t, mirrored, -1, 3*resp)
			if want := control + evidence; raise != want {
				t.Errorf("the load behind was raised at %v, want %v: nothing mid-change to wait for", raise, want)
			}
		})
	}
}

// cutSetup settles obs at its maximum beside other held down by its own cap,
// then lifts the cap so other climbs to its maximum. It returns the pair and
// when, after the lift, other's last change falls (the cap is lifted at the
// returned run's start, t0).
func cutSetup(t *testing.T, mirrored bool) (pr pair, t0 time.Duration) {
	t.Helper()
	pr = newPair(t, mirrored)
	r, p, q := pr.r, pr.obs.Params(), pr.other.Params()
	r.SetSurplus(q.MaxW + p.MaxW + 500)
	pr.other.Cap(2500)
	r.Run(10 * time.Minute)
	t0 = r.Elapsed()
	pr.other.Cap(100000)
	return pr, t0
}

// otherLastChange is when, after t0, other last changed in a run of cutSetup
// with nothing else done.
func otherLastChange(t *testing.T, mirrored bool) time.Duration {
	t.Helper()
	pr, t0 := cutSetup(t, mirrored)
	pr.r.Run(3 * time.Minute)
	cs := pr.after(pr.other, t0)
	if len(cs) == 0 {
		t.Fatalf("the load ahead never changed after its cap was lifted")
	}
	return cs[len(cs)-1]
}

// reductionAfter is when, after from (a time since the rig's epoch), s was
// first commanded below the level it held, and whether it was.
func reductionAfter(r *rs.Rig, s side, from time.Duration) (time.Duration, bool) {
	cs := s.Changes()
	for i := 1; i < len(cs); i++ {
		if at := cs[i].At.Sub(r.Epoch()); at >= from && cs[i].W < cs[i-1].W {
			return at - from, true
		}
	}
	return 0, false
}

// cutRun has import of importW arrive at the site measurement `at` after the
// lift (the measurement grid is the control step) and returns how long after
// that arrival the load behind (obs) was first commanded lower. settle waits
// that long after the load ahead's last change before anything arrives, so the
// load ahead is settled; zero runs to `at` as given.
func cutRun(t *testing.T, mirrored bool, at time.Duration, importW float64, settle bool) (time.Duration, bool) {
	d, ok, _ := cutRunMid(t, mirrored, at, importW, settle)
	return d, ok
}

// cutRunMid is cutRun that also reports whether the load ahead was mid-change
// at the measurement the import arrives at: its last change before the import
// arrived is within its response time of that measurement (the end included,
// as the program counts it).
func cutRunMid(t *testing.T, mirrored bool, at time.Duration, importW float64, settle bool) (time.Duration, bool, bool) {
	t.Helper()
	pr, t0 := cutSetup(t, mirrored)
	r := pr.r
	if settle {
		r.Run(at)
		at = 3 * time.Minute
	}
	arrive := t0 + at - time.Second
	r.Run(arrive - r.Elapsed())
	mid := false
	if cs := pr.after(pr.other, t0); len(cs) > 0 {
		last := cs[len(cs)-1]
		mid = last <= arrive-t0 && at-last <= pr.other.Params().ResponseTime
	}
	r.SetSurplus(pr.obs.DrawW() + pr.other.DrawW() - importW)
	r.Run(time.Minute)
	d, ok := reductionAfter(r, pr.obs, arrive)
	return d, ok, mid
}

// REQ-NO-OVERSTATED-SURPLUS-001.C2: through the running program on two loads
// in virtual time, a site import measured while another load is mid-change
// still lets the load behind be cut, as it is with that load settled: the cut
// comes no later than the twin's and the twin's cut is real (positive); with no
// import nothing is cut (near-miss); one watt of import is cut, and so is
// import arriving at the measurement exactly at the end of the other load's
// response time (still mid-change as the program counts it) and one control
// step after it (boundary). A cut is judged on import alone, so the window
// does not change it. Each load is shown observing the other.
func TestACutGoesAheadWhileAnotherLoadIsMidChange(t *testing.T) {
	t.Parallel()
	for _, mirrored := range []bool{false, true} {
		who := map[bool]string{false: "the second changing, the first cut", true: "the first changing, the second cut"}[mirrored]
		resp := newPair(t, mirrored).other.Params().ResponseTime
		change := otherLastChange(t, mirrored)
		end := change + resp
		for _, c := range []struct {
			name    string
			at      time.Duration // the measurement the import arrives at, after the lift
			importW float64
		}{
			{"positive: import at the measurement exactly at the end of the response time", end, 345},
			{"boundary: one watt at the end of the response time", end, 1},
			{"boundary: import one control step after the end of the response time", end + control, 345},
			{"boundary: one watt one control step after the end of the response time", end + control, 1},
		} {
			t.Run(who+"/"+c.name, func(t *testing.T) {
				twin, ok := cutRun(t, mirrored, c.at, c.importW, true)
				if !ok {
					t.Fatalf("import over a settled load was not cut")
				}
				got, ok, mid := cutRunMid(t, mirrored, c.at, c.importW, false)
				if c.at == end && !mid {
					t.Fatalf("the load ahead was not mid-change at the import's measurement (its last change at %v, response time %v): the case does not show the cut going ahead while mid-change", change, resp)
				}
				if !ok || got > twin {
					t.Errorf("first cut %v after the import (%v) with the other mid-change, want one no later than the settled twin's %v", got, ok, twin)
				}
			})
		}
		for _, c := range []struct {
			name string
			at   time.Duration
		}{
			{"at the end of the response time", end},
			{"one control step after the end of the response time", end + control},
		} {
			t.Run(who+"/near-miss: no import "+c.name, func(t *testing.T) {
				if got, ok := cutRun(t, mirrored, c.at, 0, false); ok {
					t.Errorf("the load behind was cut %v after the measurement with no import", got)
				}
			})
		}
	}
}

// lateFor is how long after its cap is lifted a load that follows late goes on
// drawing what it drew before: well past its response time, short of the time
// it can draw under its command before it is offered less.
const lateFor = 30 * time.Second

// REQ-NO-OVERSTATED-SURPLUS-001.C2: through the running program, the window in
// which a site measurement justifies no start of another load ends at the
// first measurement strictly after the changing load's response time whether
// that load follows its change early (its draw reaches its command inside the
// response time) or late (it has not by then, and is treated as not
// following): the start waits through the measurements inside the window
// (refused) and is taken on the first measurement after (positive); a
// measurement exactly at the end of the response time is still inside it and
// one a control step later is not (boundary); another load that never changes
// leaves the start where it is without the check (near-miss). Each load is
// shown observing the other.
func TestTheWindowOfAnotherLoadsChangeEndsAtItsResponseTimeEarlyOrLate(t *testing.T) {
	t.Parallel()
	for _, mirrored := range []bool{false, true} {
		pr := newPair(t, mirrored)
		resp, startTime := pr.other.Params().ResponseTime, pr.obs.Params().StartTime
		for _, mode := range []struct {
			name string
			late time.Duration // zero: follows early, at once
		}{{"early", 0}, {"late", lateFor}} {
			who := map[bool]string{false: "the second changing, the first starting", true: "the first changing, the second starting"}[mirrored] + "/" + mode.name
			for _, c := range []struct {
				name   string
				lift   time.Duration
				exact  bool // a measurement falls exactly at the end of the response time
				inside bool // a measurement falls inside the window, the end included
			}{
				{"positive: the reading is the first after the response time", 135 * time.Second, false, false},
				{"boundary: the reading is exactly at the end of the response time", 137500 * time.Millisecond, true, true},
				{"boundary: a control step after the end of the response time", 145 * time.Second, false, false},
				{"refused: the reading is inside the response time", 140 * time.Second, false, true},
			} {
				t.Run(who+"/"+c.name, func(t *testing.T) {
					change, start := startRunWith(t, mirrored, c.lift, mode.late)
					end := change + resp
					first := clearAfter(change, resp)
					if c.exact && end%control != 0 {
						t.Fatalf("the response time ends at %v, off the measurement grid: no measurement falls exactly at its end", end)
					}
					if c.exact && first != end+control {
						t.Errorf("the first measurement after the window is %v, want one control step after its end %v", first, end)
					}
					if c.inside {
						// A measurement at or before the end, after the change,
						// is still inside the window and must not open a start.
						in := (change/control + 1) * control
						if in > end {
							t.Fatalf("no measurement falls inside the window (%v, %v]", change, end)
						}
						if start-startTime < first {
							t.Errorf("the load behind started at %v, before the first measurement after the window (%v) plus the start time", start, first)
						}
					}
					want := first + startTime
					if start != want {
						t.Errorf("the load behind started at %v, want %v: on the first reading after the other's response time (changed at %v, ending %v) plus the start time %v", start, want, change, change+resp, startTime)
					}
				})
			}
		}
		t.Run(who(mirrored)+"/near-miss: the other changed long before", func(t *testing.T) {
			change, start := startRun(t, mirrored, -1)
			if change != 0 {
				t.Fatalf("the other changed at %v, want it held", change)
			}
			want := control + startTime + measured(pr.obs.Params().RiseEvidence(pr.obs.Params().FloorW+400))
			if start != want {
				t.Errorf("the load behind started at %v, want %v: nothing mid-change to wait for", start, want)
			}
		})
	}
}

func whoRaised(mirrored bool) string {
	return map[bool]string{false: "the second changing, the first raised", true: "the first changing, the second raised"}[mirrored]
}

func who(mirrored bool) string {
	return map[bool]string{false: "the second changing, the first starting", true: "the first changing, the second starting"}[mirrored]
}
