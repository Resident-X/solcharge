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

// shareSetup is two continuous loads holding one rank together, each with a
// surplus-only standing demand.
func shareSetup() rs.Setup {
	return rs.Setup{SecondLoad: true, SiteHardLimitA: "60", ShareGroup: true,
		StandingDemands: []rs.Window{allowanceAllDay(0, 0)}, SecondDemands: []rs.Window{allowanceAllDay(0, 0)}}
}

// ever reports how many loads were commanded above off at any time, and
// whether any load was commanded off after it started.
func ever(r *rs.Rig) (started int, stoppedAfter bool) {
	for _, ds := range [][]rs.Delivery{r.Changes(), r.Second().Changes()} {
		if len(ds) > 0 && ds[0].W > 0 {
			started++
		}
		for _, d := range ds[min(1, len(ds)):] {
			if d.W == 0 {
				stoppedAfter = true
			}
		}
	}
	return
}

// REQ-START-SUSTAINED-001.C3: two loads holding one rank start together when
// the surplus covers both floors with the export margin and the hysteresis,
// counted once for the group (boundary), and when it is one watt short only one
// starts and the other stays off (near-miss); a step over starts both
// (positive). At no surplus is a load that started stopped and started again.
func TestShareGroupStartsBothOnBothFloorsWithMarginAndHysteresisAndOneOneWattShort(t *testing.T) {
	probe := rs.New(t, shareSetup())
	p := probe.Params()
	both := 2*p.FloorW + p.ExportMarginW + p.HysteresisW
	for _, c := range []struct {
		name    string
		surplus float64
		started int
	}{
		{"near-miss: one watt under both floors with margin and hysteresis", both - 1, 1},
		{"boundary: exactly both floors with margin and hysteresis", both, 2},
		{"positive: a step over", both + p.StepW, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := rs.New(t, shareSetup())
			r.SetSurplus(c.surplus)
			r.Run(60 * time.Minute)
			started, stopped := ever(r)
			if started != c.started {
				t.Errorf("on %v W %d loads started (first %v W, second %v W), want %d", c.surplus, started, r.LevelW(), r.Second().LevelW(), c.started)
			}
			if stopped {
				t.Errorf("a load that started was stopped on a steady %v W", c.surplus)
			}
			if c.started == 2 && (r.LevelW() < p.FloorW || r.Second().LevelW() < p.FloorW) {
				t.Errorf("the loads run at %v W and %v W, want each at least its floor %v W", r.LevelW(), r.Second().LevelW(), p.FloorW)
			}
		})
	}
}

// REQ-START-SUSTAINED-001.C3: with the surplus alternating, over two hours,
// between what covers one floor but not both and what covers none, the same
// load runs each time and the other is never started: loads holding one rank
// are not stopped and started in turn.
func TestShareGroupDoesNotRotateOnASurplusAlternatingAroundOneFloor(t *testing.T) {
	probe := rs.New(t, shareSetup())
	p := probe.Params()
	for _, dwell := range []time.Duration{3 * time.Minute, 7 * time.Minute} {
		r := rs.New(t, shareSetup())
		for k := 0; k < 2*60/(int(dwell/time.Minute)); k++ {
			if k%2 == 0 {
				r.SetSurplus(p.FloorW + p.ExportMarginW + p.HysteresisW + p.StepW)
			} else {
				r.SetSurplus(p.FloorW / 2)
			}
			r.Run(dwell)
		}
		first, second := len(r.Changes()), len(r.Second().Changes())
		if first > 0 && second > 0 {
			t.Errorf("dwell %v: both loads were started (%d changes of the first, %d of the second): they were rotated", dwell, first, second)
		}
		if first+second == 0 {
			t.Errorf("dwell %v: no load was ever started on a surplus that covers one floor", dwell)
		}
	}
}

// onOffFirst is an on/off first load and a continuous second beside it.
func onOffFirst() rs.Setup { return rs.Setup{OnOff: true, SecondLoad: true, SiteHardLimitA: "60"} }

// continuousFirst is a continuous first load and an on/off second whose on
// draw (1000 W) is below the first's floor.
func continuousFirst() rs.Setup {
	return rs.Setup{SecondLoad: true, SecondOnOff: true, SecondOnDrawW: "1000", SiteHardLimitA: "60"}
}

// REQ-SURPLUS-PASSES-ON-001.C1: a lower-ranked load fills in when the higher-
// ranked one cannot start. With an on/off higher-ranked load that cannot start
// on the surplus, the second continuous load runs once the surplus covers its
// floor with the export margin and the hysteresis: one watt under runs
// nothing (near-miss), exactly that runs it (boundary), above runs it
// (positive).
func TestLowerRankedContinuousLoadRunsWhenTheHigherRankedOnOffLoadCannotStart(t *testing.T) {
	probe := rs.New(t, onOffFirst())
	p, q := probe.Params(), probe.Second().Params()
	edge := q.FloorW + q.ExportMarginW + q.HysteresisW
	if edge+q.StepW >= p.FloorW+p.ExportMarginW {
		t.Fatalf("the first would start on %v W, the cases need it unable to", edge+q.StepW)
	}
	for _, c := range []struct {
		name    string
		surplus float64
		runs    bool
	}{
		{"near-miss: one watt under the floor with margin and hysteresis", edge - 1, false},
		{"boundary: exactly the floor with margin and hysteresis", edge, true},
		{"positive: a step over", edge + q.StepW, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := rs.New(t, onOffFirst())
			r.SetSurplus(c.surplus)
			r.Run(15 * time.Minute)
			if r.LevelW() != 0 {
				t.Errorf("the first, which cannot start on %v W, is at %v W", c.surplus, r.LevelW())
			}
			if got := r.Second().LevelW(); (got >= q.FloorW) != c.runs || (!c.runs && got != 0) {
				t.Errorf("on %v W the second is at %v W (%q), want it running=%v", c.surplus, got, r.Second().Reason(), c.runs)
			}
		})
	}
}

// REQ-SURPLUS-PASSES-ON-001.C1: the same with a continuous higher-ranked load
// whose floor exceeds the surplus: the second, an on/off load whose on draw is
// below that floor, runs once the surplus covers its on draw with the export
// margin, and never before.
func TestLowerRankedOnOffLoadRunsWhenTheHigherRankedContinuousLoadsFloorExceedsTheSurplus(t *testing.T) {
	probe := rs.New(t, continuousFirst())
	p, q := probe.Params(), probe.Second().Params()
	edge := q.FloorW + q.ExportMarginW
	if p.FloorW <= edge+100 {
		t.Fatalf("the first's floor %v W does not exceed the surplus %v W the cases use", p.FloorW, edge+100)
	}
	for _, c := range []struct {
		name    string
		surplus float64
		runs    bool
	}{
		{"near-miss: one watt under the on draw with margin", edge - 1, false},
		{"boundary: exactly the on draw with margin", edge, true},
		{"positive: above it, under the first's floor", edge + 100, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := rs.New(t, continuousFirst())
			r.SetSurplus(c.surplus)
			r.Run(15 * time.Minute)
			if r.LevelW() != 0 {
				t.Errorf("the first, whose floor %v W exceeds %v W, is at %v W", p.FloorW, c.surplus, r.LevelW())
			}
			if got := r.Second().LevelW(); (got > 0) != c.runs {
				t.Errorf("on %v W the second is at %v W (%q), want it running=%v", c.surplus, got, r.Second().Reason(), c.runs)
			}
		})
	}
}
