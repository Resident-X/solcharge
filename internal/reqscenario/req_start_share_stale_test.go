package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// pinnedFirst is two continuous loads on a site limit clear of both, the first
// held at its maximum by a standing demand whose minimum power is that
// maximum, so the surplus left for the second is the surplus less the maximum.
func pinnedFirst(t *testing.T) (rs.Setup, rs.Params, rs.Params) {
	t.Helper()
	probe := rs.New(t, passOnSetup)
	p, q := probe.Params(), probe.Second().Params()
	return rs.Setup{SecondLoad: true, SiteHardLimitA: "60", StandingDemands: []rs.Window{allowanceAllDay(p.MaxW, 0)}}, p, q
}

// secondStartedAt is when the second load was first commanded above off,
// counted from the rig's epoch, and whether it ever was.
func secondStartedAt(r *rs.Rig) (time.Duration, bool) {
	for _, c := range r.Second().Changes() {
		if c.W > 0 {
			return c.At.Sub(r.Epoch()), true
		}
	}
	return 0, false
}

// REQ-START-SUSTAINED-001.C1: beside a running higher-ranked load, the second
// load is judged on the surplus left after it. Steady surplus one watt short of
// the second's floor with the export margin and the hysteresis starts nothing,
// however long it lasts (near-miss); exactly that starts it (boundary).
func TestSecondLoadBesideARunningFirstStartsOnItsFloorWithMarginAndHysteresis(t *testing.T) {
	setup, p, q := pinnedFirst(t)
	edge := q.FloorW + q.ExportMarginW + q.HysteresisW
	for _, c := range []struct {
		name  string
		delta float64
		start bool
	}{
		{"near-miss: one watt short", -1, false},
		{"boundary: exactly the floor with margin and hysteresis", 0, true},
		{"positive: a step over", q.StepW, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := rs.New(t, setup)
			r.SetSurplus(p.MaxW + edge + c.delta)
			r.Run(15 * time.Minute)
			if r.LevelW() != p.MaxW {
				t.Fatalf("the first is at %v W, want it held at its maximum %v W", r.LevelW(), p.MaxW)
			}
			at, ok := secondStartedAt(r)
			if ok != c.start {
				t.Errorf("on a surplus %v W beyond the first's maximum (the floor with margin and hysteresis %v W%+.0f) the second started=%v at %v (%q), want %v", edge+c.delta, edge, c.delta, ok, at, r.Second().Reason(), c.start)
			}
		})
	}
}

// REQ-START-SUSTAINED-001.C1: the second load is not started when the surplus
// left after the higher-ranked load fell below its floor at any time within the
// start time. A dip of one measurement restarts the start time: the start comes
// exactly a start time after the dip (positive), a dip one watt under what a
// measurement must show restarts it (boundary), a measurement that still shows
// it is no dip (near-miss), and a dip at the measurement the start was due
// postpones it by the same rule (boundary).
func TestSecondLoadIsNotStartedOnADipProneSurplusLeftAfterTheFirst(t *testing.T) {
	setup, p, q := pinnedFirst(t)
	// A measurement shows enough for a start when it covers the floor with the
	// export margin; the hysteresis is asked of the recent mean, which a single
	// dip from a surplus well above it does not bring down.
	holds := q.FloorW + q.ExportMarginW
	high := p.MaxW + 3*(holds+q.HysteresisW)
	// run plays the surplus high, one measurement at dip, high again.
	run := func(t *testing.T, at time.Duration, dip float64) (time.Duration, bool) {
		t.Helper()
		r := rs.New(t, setup)
		r.SetSurplus(high)
		r.Run(at)
		r.SetSurplus(p.MaxW + dip)
		r.Run(every)
		r.SetSurplus(high)
		r.Run(15 * time.Minute)
		return secondStartedAt(r)
	}
	// undisturbed is when the second starts with no dip at all.
	r := rs.New(t, setup)
	r.SetSurplus(high)
	r.Run(15 * time.Minute)
	base, ok := secondStartedAt(r)
	if !ok {
		t.Fatalf("the second never started on a steady surplus of %v W", high-p.MaxW)
	}
	at := base - 3*every // the dip measurement comes at at+every, inside the start time
	dipAfter := func(at time.Duration) time.Duration { return at + 2*every + q.StartTime }
	t.Run("positive", func(t *testing.T) {
		if got, ok := run(t, at, 0); !ok || got != dipAfter(at) {
			t.Errorf("a dip to nothing at %v: started at %v (%v), want exactly %v, a start time after the measurement that ended it", at+every, got, ok, dipAfter(at))
		}
	})
	t.Run("boundary: one watt under a measurement that covers the floor", func(t *testing.T) {
		if got, ok := run(t, at, holds-1); !ok || got != dipAfter(at) {
			t.Errorf("a dip one watt under %v W: started at %v (%v), want exactly %v", holds, got, ok, dipAfter(at))
		}
	})
	t.Run("near-miss: a measurement exactly covering the floor is no dip", func(t *testing.T) {
		if got, ok := run(t, at, holds); !ok || got != base {
			t.Errorf("a measurement at %v W: started at %v (%v), want it undisturbed at %v", holds, got, ok, base)
		}
	})
	t.Run("boundary: a dip at the measurement the start was due", func(t *testing.T) {
		late := base - every // the dip measurement comes at base
		if got, ok := run(t, late, 0); !ok || got != dipAfter(late) {
			t.Errorf("a dip at the measurement %v the start was due: started at %v (%v), want exactly %v", base, got, ok, dipAfter(late))
		}
	})
}
