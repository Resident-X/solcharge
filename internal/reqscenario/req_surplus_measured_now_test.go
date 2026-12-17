package reqscenario_test

import (
	"math"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// supportedLevel is the level a surplus of at least w + export margin +
// hysteresis supports for a load commanded in steps.
func supportedLevel(p rs.Params, level int) float64 { return float64(level) * p.StepW }

// OBL-OBJECTIVE-001.C3: a surplus step up that persists for the full evidence
// period is taken up whole, in one change, to the highest level it supports (a
// level is supported when the surplus covers it plus the export margin plus
// the hysteresis, DEC-CONTINUOUS-RAISE-ON-PROPORTIONAL-EVIDENCE): a surplus
// clear of that sum settles at the level (positive), one watt short of the
// sum settles one step lower (near-miss), and exactly the sum settles at the
// level (boundary).
func TestPersistingSurplusIsTakenUpWhole(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	target := supportedLevel(p, int(math.Floor(3450/p.StepW)))
	need := target + p.ExportMarginW + p.HysteresisW
	for _, c := range []struct {
		name    string
		surplus float64
		want    float64
	}{
		{"positive", need + p.StepW/2, target},
		{"near-miss one watt short", need - 1, target - p.StepW},
		{"boundary exactly the sum", need, target},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := settled(t, rs.Setup{}, 3000)
			base := r.LevelW()
			if base > c.want-p.StepW {
				t.Fatalf("the load starts at %v W, want it at least a step under %v W", base, c.want)
			}
			from := r.Elapsed()
			r.SetSurplus(c.surplus)
			// The step is held for its full evidence period, and the one change
			// is taken within it.
			r.Run(p.RiseEvidence(c.want-base) + 2*time.Minute)
			if got := r.LevelW(); got != c.want {
				t.Errorf("a step to %v W of surplus settles at %v W, want %v W", c.surplus, got, c.want)
			}
			n := 0
			for _, ch := range r.Changes() {
				if ch.At.Sub(r.Epoch()) >= from {
					n++
				}
			}
			if n != 1 {
				t.Errorf("the step up was taken in %d changes, want 1", n)
			}
		})
	}
}

// cut is one import-prompted cut a scenario makes: its size in watts and how
// long after the first change of the cut before it it is made (zero for as
// soon as the load is back at its level).
type cut struct {
	after time.Duration
	sizeW float64
}

// cycles puts the rig through the given import-prompted cuts, each a fall in
// house load of the cut's size and each followed by a fall back to the
// surplus it was at; it returns the level before the first cut and the time
// of each cut, read from the first change the load received for it. Each cut
// is checked against the load's received commands: it drops the load by its
// size, and comes the spacing asked for after the one before, or within the
// configured interval where none is asked for. The last fall is restored but
// not run past its first measurement, so the caller observes the return.
func cycles(t *testing.T, r *rs.Rig, cuts []cut) (pre float64, at []time.Duration) {
	t.Helper()
	p := r.Params()
	pre = r.LevelW()
	surplus := pre + p.ExportMarginW + p.HysteresisW
	var lag time.Duration
	for i, c := range cuts {
		if i > 0 && c.after > 0 {
			if wait := at[i-1] + c.after - lag - r.Elapsed(); wait > 0 {
				r.Run(wait)
			}
		}
		setAt, seen := r.Elapsed(), len(r.Changes())
		r.SetSurplus(surplus - c.sizeW)
		for n := 0; len(r.Changes()) == seen; n++ {
			if n > 12 {
				t.Fatalf("cut %d: no change within %v of house load taking %v W", i+1, 12*every, c.sizeW)
			}
			r.Run(every)
		}
		cutAt := r.Changes()[seen].At.Sub(r.Epoch())
		if i == 0 {
			lag = cutAt - setAt
		}
		at = append(at, cutAt)
		r.Run(40 * time.Second)
		if got := pre - r.LevelW(); got != c.sizeW {
			t.Fatalf("cut %d: the load is at %v W after house load took %v W, want it %v W under the %v W it was at", i+1, r.LevelW(), c.sizeW, c.sizeW, pre)
		}
		if i > 0 {
			gap := at[i] - at[i-1]
			if c.after > 0 && gap != c.after {
				t.Fatalf("cut %d comes %v after the one before, want %v", i+1, gap, c.after)
			}
			if c.after == 0 && gap >= p.CycleInterval {
				t.Fatalf("cut %d comes %v after the one before, want it within the configured %v", i+1, gap, p.CycleInterval)
			}
		}
		r.SetSurplus(surplus)
		if i < len(cuts)-1 {
			for n := 0; r.LevelW() != pre; n++ {
				if n > 30 {
					t.Fatalf("after cut %d the load is at %v W, want it back at %v W", i+1, r.LevelW(), pre)
				}
				r.Run(every)
			}
		}
	}
	return pre, at
}

// equalCuts is n cuts of one size.
func equalCuts(n int, sizeW float64) []cut {
	cs := make([]cut, n)
	for i := range cs {
		cs[i].sizeW = sizeW
	}
	return cs
}

// OBL-OBJECTIVE-001.C3: no headroom is held for house load that has not
// occurred. After a single import-prompted cut, a fall in house load is
// followed back up to the full level under the normal rise rule (positive);
// the same after one fewer similar cuts than recognise a cycling house load
// (near-miss); and at exactly that count the load is held below the level
// before the step during the off phase, the one sanctioned exception
// (boundary, DEC-HOLD-THROUGH-CYCLING-HOUSE-LOAD).
func TestNoHeadroomHeldForHouseLoadThatHasNotOccurred(t *testing.T) {
	// A cut of whole steps, so the size the load is cut by is the size the
	// house load took.
	cutW := 7 * rs.New(t, rs.Setup{}).Params().StepW
	for _, c := range []struct {
		name string
		cuts func(p rs.Params) int
		held bool
	}{
		{"positive one cut", func(p rs.Params) int { return 1 }, false},
		{"near-miss one fewer than the cycling count", func(p rs.Params) int { return p.CycleCuts - 1 }, false},
		{"boundary the cycling count", func(p rs.Params) int { return p.CycleCuts }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := settled(t, rs.Setup{}, 4000)
			p := r.Params()
			n := c.cuts(p)
			if n < 1 || p.CycleCuts < 2 {
				t.Fatalf("configured cycling count %d, want at least 2", p.CycleCuts)
			}
			pre, _ := cycles(t, r, equalCuts(n, cutW))
			r.Run(p.RiseEvidence(cutW) + 60*time.Second)
			if got := r.LevelW(); c.held {
				if got >= pre {
					t.Errorf("after %d similar cuts the load is back at %v W, want it held below the %v W it had before the step", n, got, pre)
				}
			} else if got != pre {
				t.Errorf("after %d cut(s) the load is at %v W, want it back at the full %v W with no headroom held", n, got, pre)
			}
		})
	}
}

// cyclingRig is a rig whose load is settled at its highest level, so that
// cuts of every size the scenarios make leave it above its floor.
func cyclingRig(t *testing.T) *rs.Rig {
	t.Helper()
	r := settled(t, rs.Setup{}, 5000)
	if p := r.Params(); r.LevelW() != p.MaxW {
		t.Fatalf("the load settled at %v W, want its highest, %v W", r.LevelW(), p.MaxW)
	}
	return r
}

// recognised runs the cuts and reports whether the load is held below the
// level before the first of them in the off phase after the last, or back at
// that level with no headroom held.
func recognised(t *testing.T, cuts []cut) bool {
	t.Helper()
	r := cyclingRig(t)
	p := r.Params()
	pre, _ := cycles(t, r, cuts)
	r.Run(p.RiseEvidence(cuts[len(cuts)-1].sizeW) + 60*time.Second)
	switch got := r.LevelW(); {
	case got >= pre:
		if got != pre {
			t.Fatalf("the load is at %v W, above the %v W it was at before the cuts", got, pre)
		}
		return false
	default:
		return true
	}
}

// OBL-OBJECTIVE-001.C3: the configured count of similar import-prompted cuts
// is recognised as cycling only where each is spaced inside the configured
// interval of the one before (DEC-HOLD-THROUGH-CYCLING-HOUSE-LOAD): cuts well
// inside it, and one control step inside it, are recognised and the load is
// held below the level before the step (positive, boundary under); cuts
// spaced exactly the interval apart are not, the interval being strict
// (boundary at), and nor are cuts one control step beyond it (near-miss): the
// load returns to its full level with no headroom held.
func TestCyclingIsRecognisedOnlyInsideTheConfiguredInterval(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	if p.CycleCuts < 2 || p.CycleInterval%every != 0 {
		t.Fatalf("configured cycling count %d and interval %v, want a count of at least 2 and an interval of whole meter intervals", p.CycleCuts, p.CycleInterval)
	}
	for _, c := range []struct {
		name  string
		after time.Duration
		held  bool
	}{
		{"positive well inside the interval", p.CycleInterval / 2, true},
		{"boundary one control step inside the interval", p.CycleInterval - every, true},
		{"boundary exactly the interval", p.CycleInterval, false},
		{"near-miss one control step beyond the interval", p.CycleInterval + every, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			cs := equalCuts(p.CycleCuts, 7*p.StepW)
			for i := 1; i < len(cs); i++ {
				cs[i].after = c.after
			}
			if got := recognised(t, cs); got != c.held {
				t.Errorf("%d similar cuts %v apart: held below the level before the step %v, want %v", len(cs), c.after, got, c.held)
			}
		})
	}
}

// similarPair is two cut sizes in whole steps, the smaller differing from the
// larger by exactly the configured tolerance share of the larger as the rule
// counts it, and the largest the highest level can take with the floor left.
func similarPair(t *testing.T, p rs.Params) (small, large int) {
	t.Helper()
	most := int((p.MaxW - p.FloorW) / p.StepW)
	for l := 2; l <= most; l++ {
		for s := 1; s < l; s++ {
			sw, lw := float64(s)*p.StepW, float64(l)*p.StepW
			if lw-sw == p.CycleTolerance*lw {
				return s, l
			}
		}
	}
	t.Fatalf("no two cut sizes of at most %d steps of %v W differ by exactly the configured tolerance %v of the larger", most, p.StepW, p.CycleTolerance)
	return 0, 0
}

// OBL-OBJECTIVE-001.C3: the configured count of import-prompted cuts spaced
// inside the interval is recognised as cycling only where the cuts' sizes
// are within the configured tolerance share of the larger of each two
// (DEC-HOLD-THROUGH-CYCLING-HOUSE-LOAD): equal sizes, and sizes one control
// step inside the tolerance, are recognised (positive, boundary under); sizes
// differing by exactly the tolerance are too, the tolerance being inclusive
// (boundary at); sizes one control step beyond it are not (near-miss), and
// the load returns to its full level with no headroom held.
func TestCyclingIsRecognisedOnlyWithinTheConfiguredSizeTolerance(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	small, large := similarPair(t, p)
	if p.CycleCuts < 2 || small < 2 {
		t.Fatalf("configured cycling count %d and a smallest cut of %d steps, want a count of at least 2 and room for a smaller cut", p.CycleCuts, small)
	}
	for _, c := range []struct {
		name  string
		steps int
		held  bool
	}{
		{"positive equal sizes", large, true},
		{"boundary one control step inside the tolerance", small + 1, true},
		{"boundary exactly the tolerance", small, true},
		{"near-miss one control step beyond the tolerance", small - 1, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			// Large and a differing size alternate, so every two cuts that
			// follow one another differ as the case says.
			cs := make([]cut, p.CycleCuts)
			for i := range cs {
				cs[i].sizeW = float64(large) * p.StepW
				if i%2 == 1 {
					cs[i].sizeW = float64(c.steps) * p.StepW
				}
			}
			if got := recognised(t, cs); got != c.held {
				t.Errorf("cuts of %v W within the %v of the larger: held below the level before the step %v, want %v", cs[1].sizeW, p.CycleTolerance, got, c.held)
			}
		})
	}
}

// OBL-OBJECTIVE-001.C3: a hold through a cycling house load ends, and the
// load returns to its full level, once the swing of surplus over the
// configured window since the last cut is below the configured share of the
// held cut's size, and does not end while the swing continues
// (DEC-HOLD-THROUGH-CYCLING-HOUSE-LOAD): no swing, and a swing one control
// step below the share, end it (positive, boundary under); a swing of
// exactly the share keeps it, the share being strict (boundary at), and so
// does one that keeps cycling past it (near-miss). The house load swings
// upward from the surplus that supports the full level, so the held load
// draws no import and no further cut is made.
func TestCyclingHoldEndsOnlyWhenTheSwingHasSubsided(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	// The held cut's size is a whole number of steps whose share of it is a
	// whole number of steps too, so a swing exactly at the share and one a
	// step either side of it can be made.
	var cutSteps int
	for k := int((p.MaxW - p.FloorW) / p.StepW); k >= 2; k-- {
		if share := p.CycleSwingShare * float64(k); share == float64(int(share)) && share >= 2 {
			cutSteps = k
			break
		}
	}
	if cutSteps == 0 {
		t.Fatalf("no cut size in whole steps has the configured share %v as a whole number of steps", p.CycleSwingShare)
	}
	cutW := float64(cutSteps) * p.StepW
	share := p.CycleSwingShare * cutW
	for _, c := range []struct {
		name   string
		swingW float64
		ends   bool
	}{
		{"positive no swing", 0, true},
		{"boundary one control step below the share", share - p.StepW, true},
		{"boundary exactly the share", share, false},
		{"near-miss the swing continues beyond the share", 2 * share, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := cyclingRig(t)
			pre, at := cycles(t, r, equalCuts(p.CycleCuts, cutW))
			full := pre + p.ExportMarginW + p.HysteresisW
			// The house load falls back and then swings by the case's swing
			// for as long as the window and the rise take, from the surplus
			// the full level needs.
			from := r.Elapsed()
			for r.Elapsed()-from < p.CycleWindow+p.RiseEvidence(cutW)+3*time.Minute {
				if r.Elapsed()-at[len(at)-1] < p.CycleWindow && r.LevelW() >= pre {
					t.Fatalf("at %v, within the window of the last cut at %v, the load is back at %v W, want the hold in force", r.Elapsed(), at[len(at)-1], r.LevelW())
				}
				r.SetSurplus(full)
				r.Run(every)
				r.SetSurplus(full + c.swingW)
				r.Run(every)
			}
			got := r.LevelW()
			switch {
			case c.ends && got != pre:
				t.Errorf("a swing of %v W against a share of %v W: the load is at %v W, want the hold ended and the load back at %v W", c.swingW, share, got, pre)
			case !c.ends && got >= pre:
				t.Errorf("a swing of %v W against a share of %v W: the load is at %v W, want the hold in force below %v W", c.swingW, share, got, pre)
			}
			if !c.ends && got != pre-cutW {
				t.Errorf("held at %v W, want the level after the cut, %v W", got, pre-cutW)
			}
		})
	}
}

// raisedAfter is the time of the first change that took the load above the
// level it was at when the call began, counted from the rig's epoch, and
// whether there was one.
func raisedAfter(r *rs.Rig, since time.Duration) (time.Duration, bool) {
	for _, x := range raises(r) {
		if at := x.At.Sub(r.Epoch()); at > since {
			return at, true
		}
	}
	return 0, false
}

// OBL-OBJECTIVE-001.C3: a hold through a cycling house load whose swing has
// subsided does not end before the configured cycle window has passed
// (DEC-HOLD-THROUGH-CYCLING-HOUSE-LOAD). The window is counted over the
// site measurements taken once the last cut's change had taken effect and the
// house load had stopped swinging, so the load returns to its full level the
// window after the first of them: within the window of the last cut the hold
// is in force (positive), one control step before the window has passed over
// the settled measurements it is still (near-miss), and exactly when it has
// passed the load is back at its full level (boundary). The same cases hold
// the configured window to the control step, as the load's received commands
// show.
func TestCyclingHoldDoesNotEndBeforeTheCycleWindowHasPassed(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	if p.CycleWindow%every != 0 {
		t.Fatalf("configured cycle window %v, want whole meter intervals", p.CycleWindow)
	}
	for _, c := range []struct {
		name string
		// at is when the load is read, counted from the first settled
		// measurement of the subsided swing; held whether it is below its
		// level before the step.
		at     func(first time.Duration) time.Duration
		held   bool
		within bool // the reading is within the window of the last cut
	}{
		{"positive within the window of the last cut", func(first time.Duration) time.Duration { return first }, true, true},
		{"near-miss one control step before the window has passed", func(first time.Duration) time.Duration { return first + p.CycleWindow - every }, true, false},
		{"boundary exactly when the window has passed", func(first time.Duration) time.Duration { return first + p.CycleWindow }, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := cyclingRig(t)
			pre, last := cycles(t, r, equalCuts(p.CycleCuts, 7*p.StepW))
			// The house load is back at the surplus that supports the full
			// level, and stays there: no swing. The first measurement of it
			// is the one after the fall back was set.
			restored := r.Elapsed()
			if restored%every != 0 {
				t.Fatalf("the surplus was restored at %v, want a meter interval", restored)
			}
			first := restored + every
			at := c.at(first)
			if c.within && at-last[len(last)-1] >= p.CycleWindow {
				t.Fatalf("read at %v, want it within the window of the last cut at %v", at, last[len(last)-1])
			}
			r.Run(at - restored)
			got := r.LevelW()
			if c.held && got >= pre {
				t.Errorf("read at %v: the load is at %v W, want the hold in force below %v W", at, got, pre)
			}
			if !c.held && got != pre {
				t.Errorf("read at %v, the window after the settled measurement at %v: the load is at %v W, want it back at %v W", at, first, got, pre)
			}
		})
	}
}

// drop is one cut the load received: when its first change came, counted
// from the rig's epoch, and by how many watts it lowered the level.
type drop struct {
	at    time.Duration
	sizeW float64
}

// dropsSince are the changes since the given time that lowered the level.
func dropsSince(r *rs.Rig, since time.Duration) []drop {
	var out []drop
	cs := r.Changes()
	for i := 1; i < len(cs); i++ {
		if at := cs[i].At.Sub(r.Epoch()); cs[i].W < cs[i-1].W && at >= since {
			out = append(out, drop{at, cs[i-1].W - cs[i].W})
		}
	}
	return out
}

// otherCause is a reason, other than import, for the load to be cut: it
// arms the rig, applies the cut and lifts it, and disarms at the end.
type otherCause struct {
	name                     string
	arm, apply, lift, disarm func(r *rs.Rig, pre, cutW float64)
}

var otherCauses = []otherCause{
	{
		name:   "a one-off request",
		arm:    func(r *rs.Rig, pre, cutW float64) {},
		apply:  func(r *rs.Rig, pre, cutW float64) { r.RequestForced(pre - cutW) },
		lift:   func(r *rs.Rig, pre, cutW float64) { r.ClearRequest() },
		disarm: func(r *rs.Rig, pre, cutW float64) {},
	},
	{
		// A forced run draws a guaranteed amount, so import above the peak
		// cap is the cap's to cut, not an import cut.
		name: "the peak-import cap",
		arm: func(r *rs.Rig, pre, cutW float64) {
			r.PeakCap(pre + 1400)
			r.RequestForced(pre)
			r.Run(time.Minute)
		},
		apply:  func(r *rs.Rig, pre, cutW float64) { r.SetSurplus(pre - (pre + 1400 + cutW)) },
		lift:   func(r *rs.Rig, pre, cutW float64) { r.SetSurplus(pre - (pre + 1400 - 2*cutW)) },
		disarm: func(r *rs.Rig, pre, cutW float64) { r.PeakCap(0); r.ClearRequest() },
	},
}

// causedCuts cuts the load n times for the given cause, each of cutW and each
// gap after the one before, and leaves the rig disarmed with the house load at
// the surplus the full level needs. It returns the time before it began.
func causedCuts(t *testing.T, r *rs.Rig, c otherCause, n int, cutW float64, gap time.Duration) {
	t.Helper()
	p := r.Params()
	pre := r.LevelW()
	surplus := pre + p.ExportMarginW + p.HysteresisW
	c.arm(r, pre, cutW)
	var lead, prev time.Duration
	for i := 0; i < n; i++ {
		if i > 0 {
			if wait := prev + gap - lead - r.Elapsed(); wait >= 0 {
				r.Run(wait)
			} else {
				t.Fatalf("cut %d is due %v before the load is back at its level", i+1, -wait)
			}
		}
		setAt, seen := r.Elapsed(), len(r.Changes())
		c.apply(r, pre, cutW)
		for k := 0; len(r.Changes()) == seen; k++ {
			if k > 120 {
				t.Fatalf("cut %d for %s: no change within %v", i+1, c.name, time.Duration(k)*every/4)
			}
			r.Run(every / 4)
		}
		prev = r.Changes()[seen].At.Sub(r.Epoch())
		if i == 0 {
			lead = prev - setAt
		}
		r.Run(40 * time.Second)
		c.lift(r, pre, cutW)
		for k := 0; r.LevelW() != pre; k++ {
			if k > 60 {
				t.Fatalf("after cut %d the load is at %v W, want it back at %v W", i+1, r.LevelW(), pre)
			}
			r.Run(every)
		}
	}
	// The house load is back at the surplus the full level needs, and has
	// been measured so, before the cause goes.
	r.SetSurplus(surplus)
	r.Run(40 * time.Second)
	c.disarm(r, pre, cutW)
}

// OBL-OBJECTIVE-001.C3: only import-prompted cuts count towards recognising a
// cycling house load (DEC-HOLD-THROUGH-CYCLING-HOUSE-LOAD). The configured
// count of import-prompted cuts of one size and spacing leaves the load held
// below the level before the step (positive); the same count of cuts of the
// same size and spacing made for a one-off request, or for the peak-import
// cap, is not recognised, and the load returns to its full level with no
// headroom held (near-miss). Each caused cut's size and spacing are read from
// the load's received commands and must be the positive run's.
func TestOnlyImportPromptedCutsCountAsCycling(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	cutW := 7 * p.StepW
	// Well inside the configured interval, and long enough for the load to
	// be back at its level between the cuts of every cause.
	gap := 3 * time.Minute
	if p.CycleCuts < 2 || gap >= p.CycleInterval || gap%every != 0 {
		t.Fatalf("configured cycling count %d and interval %v, want a count of at least 2 and an interval over %v", p.CycleCuts, p.CycleInterval, gap)
	}
	r := cyclingRig(t)
	pre, since := r.LevelW(), r.Elapsed()
	cs := equalCuts(p.CycleCuts, cutW)
	for i := 1; i < len(cs); i++ {
		cs[i].after = gap
	}
	cycles(t, r, cs)
	r.Run(p.RiseEvidence(cutW) + 60*time.Second)
	positive := dropsSince(r, since)
	if got := r.LevelW(); got >= pre {
		t.Fatalf("after %d import-prompted cuts the load is at %v W, want it held below the %v W before the step", p.CycleCuts, got, pre)
	}
	if len(positive) != p.CycleCuts {
		t.Fatalf("the import-prompted run made %d cuts, want %d", len(positive), p.CycleCuts)
	}
	for _, c := range otherCauses {
		t.Run(c.name, func(t *testing.T) {
			r := cyclingRig(t)
			since := r.Elapsed()
			causedCuts(t, r, c, p.CycleCuts, cutW, gap)
			r.Run(p.RiseEvidence(cutW) + 60*time.Second)
			got := dropsSince(r, since)
			if len(got) != len(positive) {
				t.Fatalf("%s made %d cuts, want the import-prompted run's %d", c.name, len(got), len(positive))
			}
			for i := range got {
				if got[i].sizeW != positive[i].sizeW {
					t.Fatalf("cut %d for %s is %v W, want the import-prompted run's %v W", i+1, c.name, got[i].sizeW, positive[i].sizeW)
				}
				if i > 0 && got[i].at-got[i-1].at != positive[i].at-positive[i-1].at {
					t.Fatalf("cut %d for %s comes %v after the one before, want the import-prompted run's %v", i+1, c.name, got[i].at-got[i-1].at, positive[i].at-positive[i-1].at)
				}
			}
			if lvl := r.LevelW(); lvl != pre {
				t.Errorf("after %d cuts for %s the load is at %v W, want it back at the full %v W with no headroom held", len(got), c.name, lvl, pre)
			}
		})
	}
}
