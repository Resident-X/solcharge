package reqscenario_test

import (
	"fmt"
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

// startShareSetup is two continuous loads holding one rank together, each with a
// surplus-only standing demand.
func startShareSetup() rs.Setup {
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
	probe := rs.New(t, startShareSetup())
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
			r := rs.New(t, startShareSetup())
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

// REQ-START-SUSTAINED-001.C3, REQ-DEMANDS-ON-ONE-LOAD-001.C2: a member of a
// share group starts alongside the one already running when the surplus covers
// both floors with the export margin and the hysteresis, counted once. The first
// member is started on one floor's worth; then the surplus is set one watt short
// of both (near-miss: the second stays off and the first is not disturbed),
// exactly both (boundary: the second starts) and a step over (positive).
func TestShareGroupMemberStartsBesideARunningMemberOnBothFloorsWithMarginAndHysteresis(t *testing.T) {
	probe := rs.New(t, startShareSetup())
	p := probe.Params()
	one := p.FloorW + p.ExportMarginW + p.HysteresisW
	both := 2*p.FloorW + p.ExportMarginW + p.HysteresisW
	for _, c := range []struct {
		name      string
		surplus   float64
		secondRun bool
	}{
		{"near-miss: one watt under both floors with margin and hysteresis", both - 1, false},
		{"boundary: exactly both floors with margin and hysteresis", both, true},
		{"positive: a step over", both + p.StepW, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := rs.New(t, startShareSetup())
			r.SetSurplus(one)
			r.Run(20 * time.Minute)
			if r.LevelW() < p.FloorW || r.Second().LevelW() != 0 {
				t.Fatalf("on %v W the first is at %v W and the second at %v W, want only the first running", one, r.LevelW(), r.Second().LevelW())
			}
			r.SetSurplus(c.surplus)
			r.Run(30 * time.Minute)
			if got := r.Second().LevelW(); (got >= p.FloorW) != c.secondRun || (!c.secondRun && got != 0) {
				t.Errorf("beside the running first, on %v W the second is at %v W (%q), want it running=%v", c.surplus, got, r.Second().Reason(), c.secondRun)
			}
			if r.LevelW() < p.FloorW {
				t.Errorf("on %v W the running first fell to %v W (%q), want it kept at its floor or above", c.surplus, r.LevelW(), r.Reason())
			}
		})
	}
}

// REQ-START-SUSTAINED-001.C3, DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS:
// loads holding one rank start in order, so a first member that cannot start
// holds a cheaper second member off even when the surplus covers the second.
// The second is an on/off load whose on draw is below the first's floor. On
// the second's start need alone (near-miss) neither runs; on the first's need
// (boundary) the first alone runs. (Both starting is covered by
// TestShareGroupStartsBothOnBothFloorsWithMarginAndHysteresisAndOneOneWattShort
// and the allocator test of the same ordering.)
func TestShareGroupMemberThatCannotStartHoldsALaterCheaperMemberOff(t *testing.T) {
	setup := func() rs.Setup {
		s := startShareSetup()
		s.SecondOnOff, s.SecondOnDrawW = true, "1000"
		return s
	}
	probe := rs.New(t, setup())
	p, q := probe.Params(), probe.Second().Params()
	margins := p.ExportMarginW + p.HysteresisW
	firstNeed, secondNeed := p.FloorW+margins, 1000+q.ExportMarginW+q.HysteresisW
	if secondNeed >= firstNeed {
		t.Fatalf("the second's need %v W is not below the first's %v W: the case needs the cheaper second", secondNeed, firstNeed)
	}
	for _, c := range []struct {
		name            string
		surplus         float64
		first, secondOn bool
	}{
		{"near-miss: only the cheaper second's start need", secondNeed, false, false},
		{"near-miss: one watt under the first's start need", firstNeed - 1, false, false},
		{"boundary: exactly the first's start need", firstNeed, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := rs.New(t, setup())
			r.SetSurplus(c.surplus)
			r.Run(30 * time.Minute)
			if got := r.LevelW() >= p.FloorW; got != c.first || (!c.first && r.LevelW() != 0) {
				t.Errorf("on %v W the first is at %v W (%q), want it running=%v", c.surplus, r.LevelW(), r.Reason(), c.first)
			}
			if got := r.Second().LevelW() > 0; got != c.secondOn {
				t.Errorf("on %v W the second is at %v W (%q), want it running=%v", c.surplus, r.Second().LevelW(), r.Second().Reason(), c.secondOn)
			}
		})
	}
}

// REQ-START-SUSTAINED-001.C3: with the surplus alternating, over two hours,
// between what covers one floor but not both and what covers none, the same
// load runs each time and the other is never started: loads holding one rank
// are not stopped and started in turn.
func TestShareGroupDoesNotRotateOnASurplusAlternatingAroundOneFloor(t *testing.T) {
	t.Parallel()
	probe := rs.New(t, startShareSetup())
	p := probe.Params()
	for _, dwell := range []time.Duration{3 * time.Minute, 7 * time.Minute} {
		r := rs.New(t, startShareSetup())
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

// windowAt is a standing demand on every day from from to until.
func windowAt(w float64, from, until string) rs.Window {
	return rs.Window{Days: allDaysList, From: from, Until: until, PowerW: w}
}

// settledLevel is the level a load with the given standing demands and no
// solar settles at.
func settledLevel(t *testing.T, ws ...rs.Window) float64 {
	t.Helper()
	r := rs.New(t, rs.Setup{StandingDemands: ws})
	r.SetSurplus(0)
	r.Run(20 * time.Minute)
	return r.LevelW()
}

// REQ-DEMANDS-ON-ONE-LOAD-001.C1: with several demands active and no solar the
// load draws what the largest single allowance permits and no more, whatever
// the order of the demands: different allowances (positive), a demand outside
// its window leaving the remaining one's (near-miss), equal allowances not
// adding (boundary).
func TestSeveralDemandsOnOneLoadNeverImportMoreThanTheLargestAllowance(t *testing.T) {
	probe := rs.New(t, rs.Setup{})
	step := probe.Params().StepW
	const small, large = 1500.0, 2500.0
	onlySmall, onlyLarge := settledLevel(t, allowanceAllDay(small, 0)), settledLevel(t, allowanceAllDay(large, 0))
	if onlySmall >= onlyLarge {
		t.Fatalf("the allowances %v W and %v W give levels %v W and %v W, want the larger above", small, large, onlySmall, onlyLarge)
	}
	equal := settledLevel(t, allowanceAllDay(2000, 0))
	for _, c := range []struct {
		name         string
		ws           []rs.Window
		atLeast, max float64
	}{
		{"positive: both active, the larger listed second", []rs.Window{allowanceAllDay(small, 0), allowanceAllDay(large, 0)}, onlySmall, onlyLarge},
		{"positive: both active, the larger listed first", []rs.Window{allowanceAllDay(large, 0), allowanceAllDay(small, 0)}, onlySmall, onlyLarge},
		{"near-miss: the larger one outside its window", []rs.Window{allowanceAllDay(small, 0), windowAt(large, "20:00", "22:00")}, onlySmall, onlySmall},
		{"boundary: equal allowances do not add", []rs.Window{allowanceAllDay(2000, 0), allowanceAllDay(2000, 0)}, equal, equal},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := settledLevel(t, c.ws...); got < c.atLeast || got > c.max {
				t.Errorf("with the demands %v and no solar the load is at %v W, want between %v W and %v W (a step is %v W)", c.ws, got, c.atLeast, c.max, step)
			}
		})
	}
}

// REQ-DEMANDS-ON-ONE-LOAD-001.C2: when the first demand reaches its target the
// load carries on at the next unmet demand's allowance. The load's counted
// energy is read decision by decision; targets are set 1 Wh under, exactly at
// and 1 Wh over a value the counted energy takes at a decision. The load holds
// the first demand's allowance at every decision whose counted energy is under
// the target (near-miss) and carries on at the next demand's from the first
// decision whose counted energy is at or over it (boundary: exactly at it
// switches, which a strict comparison would miss by a decision), and stays
// there (positive).
func TestWhenOneDemandReachesItsTargetTheLoadCarriesOnAtTheNextDemandsAllowance(t *testing.T) {
	type step struct{ wh, level float64 }
	trace := func(targetWh float64) []step {
		r := rs.New(t, rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(2500, targetWh/1000), allowanceAllDay(1500, 0)}, Load: rs.LoadModel{EnergyMeter: true}})
		r.SetSurplus(0)
		var out []step
		for r.Elapsed() < 20*time.Minute {
			r.Run(2500 * time.Millisecond)
			if wh, level := countedWh(r), r.LevelW(); level != 0 || wh != 0 {
				out = append(out, step{wh, level})
			}
		}
		return out
	}
	first, next := settledLevel(t, allowanceAllDay(2500, 0)), settledLevel(t, allowanceAllDay(1500, 0))
	probe := trace(90000) // a target never reached: the energy the load counts decision by decision
	const at = 20
	if len(probe) < at+3 || probe[at].wh-probe[at-1].wh < 1 || probe[at].wh-probe[at-1].wh > 100 {
		t.Fatalf("the probe has %d decisions, %v Wh counted at %d and %v at %d: want steps of a few Wh to place targets between", len(probe), probe[at-1].wh, at-1, probe[at].wh, at)
	}
	for _, c := range []struct {
		name     string
		targetWh float64
		switchAt int // the first decision whose counted energy is at or over the target
	}{
		{"boundary: exactly the energy counted at a decision", probe[at].wh, at},
		{"near-miss: 1 Wh over the energy counted at a decision", probe[at].wh + 1, firstAtOrOver(probe[at].wh+1, func(i int) float64 { return probe[i].wh }, len(probe))},
		{"positive: 1 Wh under the energy counted at a decision", probe[at].wh - 1, firstAtOrOver(probe[at].wh-1, func(i int) float64 { return probe[i].wh }, len(probe))},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := trace(c.targetWh)
			if len(got) <= c.switchAt+2 {
				t.Fatalf("only %d decisions, want past %d", len(got), c.switchAt)
			}
			for i, st := range got[:c.switchAt] {
				if st.level != first {
					t.Errorf("decision %d: %v Wh counted, under the target %v Wh, the load is at %v W, want the first demand's %v W", i, st.wh, c.targetWh, st.level, first)
				}
			}
			for i, st := range got[c.switchAt:] {
				if st.level != next {
					t.Errorf("decision %d: %v Wh counted, at or over the target %v Wh, the load is at %v W, want the next demand's %v W", c.switchAt+i, st.wh, c.targetWh, st.level, next)
				}
			}
			if c.switchAt > 0 && got[c.switchAt-1].wh >= c.targetWh || got[c.switchAt].wh < c.targetWh {
				t.Errorf("the switch is at a decision with %v Wh counted after %v Wh, want the first at or over the target %v Wh", got[c.switchAt].wh, got[max(c.switchAt-1, 0)].wh, c.targetWh)
			}
		})
	}
}

// firstAtOrOver is the first index below n whose value is at or over target.
func firstAtOrOver(target float64, value func(int) float64, n int) int {
	for i := 0; i < n; i++ {
		if value(i) >= target {
			return i
		}
	}
	return n
}

// REQ-NO-OVERSTATED-SURPLUS-001.C4: no raise rests on a surplus figure that a
// change in a load's own draw, between its measurement and the site
// measurement, could have overstated. A load measured slowly has its draw cut
// partway, or taper down in steps, just after one of its readings: the site
// measurements that follow are paired with a reading still showing the higher
// draw, which counted as surplus would justify a raise. The load is never
// commanded above the level it held (positive); a reading taken after the
// change shows it, and the surplus still held steady asks for no raise either
// way (boundary: the change at the instant of the reading); with no change the
// raise a higher surplus supports goes ahead (near-miss).
func TestNoRaiseRestsOnSurplusAPartialReductionOrTaperOfTheLoadsOwnDrawOverstated(t *testing.T) {
	const w = 3000
	slow := rs.LoadModel{MeterEvery: 2 * every, MeterOffset: every / 2}
	afterReading := func(r *rs.Rig, after time.Duration) {
		for r.Elapsed()%slow.MeterEvery != slow.MeterOffset {
			r.Run(time.Second)
		}
		r.Run(after)
	}
	held := func(t *testing.T, after time.Duration, taper bool) {
		t.Helper()
		r := settled(t, rs.Setup{Load: slow}, w)
		level := r.LevelW()
		afterReading(r, after)
		if taper {
			for _, share := range []float64{0.9, 0.8, 0.7, 0.6} {
				r.Cap(level * share)
				r.Run(every)
			}
		} else {
			r.Cap(level / 2)
		}
		for i := 0; i < 60; i++ {
			r.Run(every)
			if r.LevelW() > level {
				t.Fatalf("after a %v change at %v the load is commanded %v W above the %v W it held, on a surplus of %v W that its own change overstated", map[bool]string{false: "partial reduction", true: "taper"}[taper], after, r.LevelW(), level, w)
			}
		}
	}
	for _, taper := range []bool{false, true} {
		t.Run(map[bool]string{false: "positive: partial reduction", true: "positive: taper"}[taper], func(t *testing.T) {
			held(t, time.Second, taper)
			held(t, every, taper)
		})
		t.Run(map[bool]string{false: "boundary: partial reduction at the reading", true: "boundary: taper at the reading"}[taper], func(t *testing.T) {
			held(t, 0, taper)
		})
	}
	t.Run("near-miss: no change, the raise goes ahead", func(t *testing.T) {
		r := settled(t, rs.Setup{Load: slow}, w)
		level := r.LevelW()
		r.SetSurplus(w + 2000)
		r.Run(10 * time.Minute)
		if r.LevelW() <= level {
			t.Errorf("level %v W after the surplus rose by 2000 W with no change of the load's draw, want a raise above %v W", r.LevelW(), level)
		}
	})
}

// REQ-NO-OVERSTATED-SURPLUS-001.C4: with a second, higher-ranked load whose own
// meter has gone silent and which then draws almost nothing (it stopped by
// itself), the first load, which cannot start on the surplus, is not started on
// the surplus the silent reading of the second would have overstated: the
// reading still shows the second's draw and counting it as surplus would
// justify a start. Near-miss: with the second's meter reading, the surplus
// that really covers the first's start starts it.
func TestASecondLoadsOwnStopWithAStaleReadingDoesNotStartTheFirst(t *testing.T) {
	setup := rs.Setup{OnOff: true, SecondLoad: true, SecondFirst: true, SiteHardLimitA: "60",
		StandingDemands: []rs.Window{allowanceAllDay(0, 0)}, SecondDemands: []rs.Window{allowanceAllDay(0, 0)}}
	probe := rs.New(t, setup)
	p, q := probe.Params(), probe.Second().Params()
	short := p.FloorW + p.ExportMarginW - q.StepW // under what the first needs to start
	t.Run("positive: the reading stale", func(t *testing.T) {
		r := rs.New(t, setup)
		r.SetSurplus(short)
		r.Run(10 * time.Minute)
		if r.Second().LevelW() < q.FloorW {
			t.Fatalf("the second is at %v W, want it running on %v W", r.Second().LevelW(), short)
		}
		r.Second().SilenceMeter()
		r.Second().Cap(1)
		for i := 0; i < 90; i++ {
			r.Run(every)
			if r.LevelW() != 0 {
				t.Fatalf("at %v the first is commanded %v W on a surplus of %v W, short of the %v W it needs: the second's stale draw was counted", r.Elapsed(), r.LevelW(), short, p.FloorW+p.ExportMarginW)
			}
		}
	})
	t.Run("near-miss: a surplus that covers the first's start does start it", func(t *testing.T) {
		r := rs.New(t, setup)
		enough := q.MaxW + p.FloorW + p.ExportMarginW
		r.SetSurplus(enough)
		r.Run(15 * time.Minute)
		if r.LevelW() == 0 {
			t.Errorf("the first is off on a surplus of %v W that covers its start beside the second at its maximum", enough)
		}
	})
}

// silenceAt silences the site meter at the instant it has just delivered and
// returns that instant.
func silenceAt(r *rs.Rig) time.Time {
	r.SiteSilent(true)
	return r.Epoch().Add(r.Elapsed())
}

// OBL-OBJECTIVE-001.C7, OBL-SAFETY-001.C12: draw a demand's grid allowance
// entitles a load to continues while site measurements are stale. With the
// site silent past the freshness bound a load at its allowance stays at it,
// never zero and never above it; draw it took beyond the allowance from
// surplus drops to the allowance; and the drop comes at the first decision
// that sees the last reading at the bound's age, not one decision earlier
// (at the bound a reading is stale).
func TestAnAllowanceLoadKeepsItsAllowanceWhileSiteReadingsAreStale(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	allowanceLevel := func(w float64) float64 { return settledLevel(t, allowanceAllDay(w, 0)) }
	for _, c := range []struct {
		name      string
		allowance float64
		surplus   float64
		drops     bool
	}{
		{"positive: at its allowance", 2500, 0, false},
		{"positive: surplus-drawn excess drops to the allowance", 1500, 4000, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			want := allowanceLevel(c.allowance)
			r := rs.New(t, rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(c.allowance, 0)}})
			r.SetSurplus(c.surplus)
			r.Run(10 * time.Minute)
			before := r.LevelW()
			if c.drops && before <= want || !c.drops && before != want {
				t.Fatalf("before the silence the load is at %v W, want it at %v W", before, map[bool]string{true: "above its allowance " + fmt.Sprint(want), false: fmt.Sprint(want)}[c.drops])
			}
			last := silenceAt(r)
			stale, ok := time.Time{}, false
			for r.Elapsed() < 20*time.Minute {
				r.Run(2500 * time.Millisecond)
				if lvl := r.LevelW(); lvl == 0 || lvl > before || lvl < want {
					t.Fatalf("at %v the load is at %v W with the site silent, want between its allowance %v W and the %v W it had", r.Elapsed(), lvl, want, before)
				}
			}
			stale, ok = firstStaleAfter(r, last)
			if !ok {
				t.Fatalf("no decision was set by stale measurements")
			}
			// Boundary: the first stale decision is the one that sees the last reading at the freshness bound.
			if got := stale.Sub(last); got != p.SiteFreshness {
				t.Errorf("the first decision set by stale measurements is %v after the last reading, want exactly the freshness bound %v", got, p.SiteFreshness)
			}
			// Near-miss: the decision one tick before it is not stale and holds what the load had.
			if got := levelAt(r, stale.Add(-2500*time.Millisecond).Sub(r.Epoch())); got != before {
				t.Errorf("one decision before the bound the load is at %v W, want the %v W it had", got, before)
			}
			if got := r.LevelW(); got != want {
				t.Errorf("long after the bound the load is at %v W, want its allowance %v W", got, want)
			}
		})
	}
}

// OBL-OBJECTIVE-001.C7: a forced run keeps its draw, within the load's
// maximum and the on/off load's minimum on time, while the site is silent past
// the freshness bound; it is the same one decision either side of the bound.
func TestAForcedRunKeepsItsDrawWhileSiteReadingsAreStale(t *testing.T) {
	for _, c := range []struct {
		name   string
		setup  rs.Setup
		forced float64
	}{
		{"continuous load", rs.Setup{}, 3000},
		{"on/off load", rs.Setup{OnOff: true}, 2000},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, c.setup)
			p := r.Params()
			r.SetSurplus(0)
			r.RequestForced(c.forced)
			r.Run(10 * time.Minute)
			want := r.LevelW()
			if want <= 0 || want > p.MaxW {
				t.Fatalf("the forced run is at %v W, want a level within the maximum %v W", want, p.MaxW)
			}
			last := silenceAt(r)
			for r.Elapsed() < 20*time.Minute {
				r.Run(2500 * time.Millisecond)
				if lvl := r.LevelW(); lvl != want {
					t.Fatalf("at %v the forced run is at %v W with the site silent, want it kept at %v W", r.Elapsed(), lvl, want)
				}
			}
			stale, ok := firstStaleAfter(r, last)
			if !ok || stale.Sub(last) != p.SiteFreshness {
				t.Errorf("the first stale decision is at %v (%v) after the last reading, want the freshness bound %v", stale.Sub(last), ok, p.SiteFreshness)
			}
		})
	}
}

// OBL-OBJECTIVE-001.C7: a forced run of an on/off load that the site goes
// silent on inside its minimum on time keeps its draw through the stale bound
// and through the end of the minimum on time: at the decision before the
// minimum on time ends (near-miss), at it (boundary) and at the one after
// (positive) it is still drawing.
func TestAForcedOnOffRunSilentInsideItsMinimumOnTimeIsNotStoppedAtItsEnd(t *testing.T) {
	const tick = 2500 * time.Millisecond
	r := rs.New(t, rs.Setup{OnOff: true, Protections: map[string]string{"min_on": "20m"}})
	p := r.Params()
	if p.MinOn != 20*time.Minute {
		t.Fatalf("minimum on time %v, want the 20m placed in the protections", p.MinOn)
	}
	r.SetSurplus(0)
	r.RequestForced(2000)
	r.Run(5 * time.Minute)
	started, ok := startedAt(r)
	if !ok {
		t.Fatalf("the forced run never started")
	}
	want := r.LevelW()
	last := silenceAt(r)
	r.Run(started + p.MinOn + 10*time.Minute - r.Elapsed())
	stale, ok := firstStaleAfter(r, last)
	if !ok || stale.Sub(r.Epoch()) >= started+p.MinOn {
		t.Fatalf("the first stale decision is at %v (%v), want it inside the minimum on time ending at %v", stale.Sub(r.Epoch()), ok, started+p.MinOn)
	}
	for _, c := range []struct {
		name string
		at   time.Duration
	}{
		{"near-miss: the decision before the minimum on time ends", started + p.MinOn - tick},
		{"boundary: the decision the minimum on time ends", started + p.MinOn},
		{"positive: the decision after", started + p.MinOn + tick},
	} {
		if got := levelAt(r, c.at); got != want {
			t.Errorf("%s: the forced run is at %v W at %v, want it kept at %v W", c.name, got, c.at, want)
		}
	}
	if off, ok := offAt(r, last.Sub(r.Epoch())); ok {
		t.Errorf("the forced run was stopped at %v with the site silent", off)
	}
}

// OBL-OBJECTIVE-001.C7: in a start that never saw a site reading (the system
// restarts with the site silent), a load on an allowance, and a forced run, are
// never taken off and never raised: each is commanded exactly its floor from
// the first decision after the restart, for as long as the site stays silent
// (positive), and neither is stuck there: once a site reading arrives the
// allowance level, or the forced draw, is reached again (near-miss).
func TestALoadInAStartThatNeverSawASiteReadingIsHeldAtItsFloorNotOff(t *testing.T) {
	const tick = 2500 * time.Millisecond
	cases := []struct {
		name      string
		allowance float64
		forced    float64
	}{
		{"allowance of 1500 W", 1500, 0},
		{"allowance of 2500 W", 2500, 0},
		{"forced run", 0, 3000},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var want float64
			if c.forced > 0 {
				f := rs.New(t, rs.Setup{})
				f.SetSurplus(0)
				f.RequestForced(c.forced)
				f.Run(10 * time.Minute)
				want = f.LevelW()
			} else {
				want = settledLevel(t, allowanceAllDay(c.allowance, 0))
			}
			r := rs.New(t, rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(c.allowance, 0)}})
			p := r.Params()
			r.SetSurplus(4000)
			r.Run(10 * time.Minute)
			r.SiteSilent(true)
			r.Run(2 * p.SiteFreshness)
			r.Restart()
			if c.forced > 0 {
				r.RequestForced(c.forced)
			}
			if want <= p.FloorW {
				t.Fatalf("the level to come back to, %v W, is not above the floor %v W: the case shows nothing", want, p.FloorW)
			}
			restarted := r.Elapsed()
			for r.Elapsed() < restarted+20*time.Minute {
				r.Run(tick)
				if lvl := r.LevelW(); lvl != p.FloorW {
					t.Fatalf("at %v after the restart the load is at %v W with no site reading ever seen, want exactly its floor %v W", r.Elapsed()-restarted, lvl, p.FloorW)
				}
			}
			r.SiteSilent(false)
			r.Run(15 * time.Minute)
			if lvl := r.LevelW(); lvl < want {
				t.Errorf("with a site reading again the load is at %v W, want it back at %v W", lvl, want)
			}
		})
	}
}

// silences is the two ways measurements go stale: the site meter sends nothing,
// or the load's own meter does. Each returns the instant the last reading
// arrived, and restores the meter.
var silences = []struct {
	name    string
	silence func(r *rs.Rig) time.Time
	restore func(r *rs.Rig)
	bound   func(p rs.Params) time.Duration
}{
	{"site silent", silenceAt, func(r *rs.Rig) { r.SiteSilent(false) }, func(p rs.Params) time.Duration { return p.SiteFreshness }},
	{"load meter silent", func(r *rs.Rig) time.Time {
		at := r.Epoch().Add(r.Elapsed())
		r.SilenceLoadMeter()
		return at
	}, func(r *rs.Rig) { r.RestoreLoadMeter() }, func(p rs.Params) time.Duration { return p.LoadFreshness }},
}

// staleRig is a load on a standing demand of the given allowance, run on
// plenty of surplus until it is drawing it, with the given protections.
func staleRig(t *testing.T, allowance float64, prot map[string]string) *rs.Rig {
	t.Helper()
	r := rs.New(t, rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(allowance, 0)}, Protections: prot})
	r.SetSurplus(4000)
	r.Run(10 * time.Minute)
	if r.LevelW() <= r.Params().FloorW {
		t.Fatalf("the load is at %v W, want it running above its floor %v W on surplus", r.LevelW(), r.Params().FloorW)
	}
	return r
}

// offAt is when the load was first commanded off after from, counted from the
// rig's epoch, and whether it was.
func offAt(r *rs.Rig, from time.Duration) (time.Duration, bool) {
	return firstChange(r, from, func(w float64) bool { return w == 0 })
}

// OBL-SAFETY-001.C12: when a load's draw is no longer justified, it falls to
// what its demand's grid allowance still entitles, and if that is below its
// floor it goes off once the configured grace has passed. With the site silent,
// and separately the load's meter, a surplus-only demand shows the
// stale-measurements reason, falls to its floor and is stopped exactly the
// grace after the first stale decision (positive), still running one decision
// before (near-miss) and not stopped when a fresh reading returns one decision
// before the grace has passed (boundary); a demand whose allowance is at or
// above the floor is never stopped. (An allowance below the floor is refused by
// the configuration, so no such demand exists to stop.)
func TestAnUnjustifiedDrawFallsToItsAllowanceAndOffAfterTheStaleGrace(t *testing.T) {
	t.Parallel()
	const tick = 2500 * time.Millisecond
	for _, s := range silences {
		t.Run(s.name+": a surplus-only demand is stopped exactly at the grace", func(t *testing.T) {
			r := staleRig(t, 0, nil)
			p := r.Params()
			last := s.silence(r)
			r.Run(30 * time.Minute)
			stale, ok := firstStaleAfter(r, last)
			if !ok || stale.Sub(last) != s.bound(p) {
				t.Fatalf("the first decision set by stale measurements is %v after the last reading (%v), want the freshness bound %v", stale.Sub(last), ok, s.bound(p))
			}
			off, ok := offAt(r, last.Sub(r.Epoch()))
			if !ok {
				t.Fatalf("the load was never stopped")
			}
			if got, want := off, stale.Sub(r.Epoch())+p.StaleGrace; got != want {
				t.Errorf("stopped at %v, want exactly the grace %v after the first stale decision, %v", got, p.StaleGrace, want)
			}
			if got := levelAt(r, off-tick); got != p.FloorW {
				t.Errorf("one decision before the stop the load is at %v W, want it still running at its floor %v W", got, p.FloorW)
			}
			if d := decisionAt(r, off); d.Binding != "stale-measurements" || d.Reason == "" {
				t.Errorf("the stop decision shows %q (%q), want the stale-measurements reason", d.Binding, d.Reason)
			}
		})
		// A reading that returns on a decision: the meters deliver on every
		// decision tick here, so a reading restored one tick ahead lands on the
		// decision chosen, the given number of ticks before the grace decision.
		for _, c := range []struct {
			name    string
			ahead   int
			stopped bool
		}{
			{"a fresh reading one decision before the grace keeps it running", 1, false},
			{"a fresh reading at the grace decision", 0, false},
			{"a fresh reading one decision after the grace comes too late", -1, true},
		} {
			t.Run(s.name+": "+c.name, func(t *testing.T) {
				r := rs.New(t, rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(0, 0)}, MeterEvery: tick})
				r.SetSurplus(4000)
				r.Run(10 * time.Minute)
				p := r.Params()
				last := s.silence(r)
				stale, ok := firstStaleAfter(r, last)
				for !ok {
					if r.Elapsed() > last.Sub(r.Epoch())+time.Hour {
						t.Fatalf("no decision was set by stale measurements")
					}
					r.Run(tick)
					stale, ok = firstStaleAfter(r, last)
				}
				graceAt := stale.Sub(r.Epoch()) + p.StaleGrace
				lands := graceAt - time.Duration(c.ahead)*tick
				r.Run(lands - tick - r.Elapsed())
				s.restore(r)
				r.Run(tick)
				if got := r.Elapsed(); got != lands {
					t.Fatalf("the reading landed at %v, want the decision at %v", got, lands)
				}
				r.Run(15 * time.Minute)
				off, was := offAt(r, last.Sub(r.Epoch()))
				// A load meter's reading is taken in before that instant's decision, so
				// one landing at the grace decision spares the load; a site reading
				// is delivered after it, so the decision has already stopped the load.
				// The two boundaries are therefore asymmetric by the rig's delivery
				// order: the site-silent one is "a reading at the grace is too late",
				// the load-meter-silent one "in time". The expectations are pinned as
				// the rig delivers; neither is a statement that the criterion differs
				// between the two sources.
				if c.ahead == 0 && s.name == "site silent" {
					c.stopped = true
				}
				if c.stopped {
					if !was || off != graceAt {
						t.Errorf("stopped at %v (%v), want stopped at the grace %v, before the reading came", off, was, graceAt)
					}
					return
				}
				if was {
					t.Errorf("stopped at %v although a fresh reading landed at %v, the grace being at %v", off, lands, graceAt)
				}
				if d := decisionAt(r, lands+tick); d.Binding == "stale-measurements" {
					t.Errorf("the decision after the reading landed is still set by stale measurements")
				}
			})
		}
		for _, a := range []float64{rs.New(t, rs.Setup{}).Params().FloorW, 1500} {
			t.Run(fmt.Sprintf("%s: an allowance of %v W is never stopped", s.name, a), func(t *testing.T) {
				r := staleRig(t, a, nil)
				p := r.Params()
				last := s.silence(r)
				r.Run(30 * time.Minute)
				if off, ok := offAt(r, last.Sub(r.Epoch())); ok {
					t.Errorf("stopped at %v on an allowance of %v W at or above the floor %v W", off, a, p.FloorW)
				}
				if _, ok := firstStaleAfter(r, last); !ok {
					t.Errorf("no decision showed the stale-measurements reason")
				}
			})
		}
	}
}

// decisionAt is the decision taken at the given time from the rig's epoch.
func decisionAt(r *rs.Rig, at time.Duration) rs.Decided {
	for _, d := range r.Decisions() {
		if d.At.Sub(r.Epoch()) == at {
			return d
		}
	}
	return rs.Decided{}
}

// OBL-SAFETY-001.C12: the stop after the stale grace waits out the load's
// minimum on time, never inside a device protection: with the site silent and
// the grace over before the minimum on time has passed, the load is stopped
// at the end of the minimum on time and not before (positive); one decision
// earlier it still runs (near-miss); with no such protection it is stopped at
// the grace (boundary, the case above).
func TestTheStopAfterTheStaleGraceWaitsOutTheMinimumOnTime(t *testing.T) {
	const tick = 2500 * time.Millisecond
	for _, s := range silences {
		t.Run(s.name, func(t *testing.T) {
			r := rs.New(t, rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(0, 0)}, Protections: map[string]string{"min_on": "20m"}})
			p := r.Params()
			if p.MinOn != 20*time.Minute {
				t.Fatalf("minimum on time %v, want the 20m placed in the protections", p.MinOn)
			}
			r.SetSurplus(4000)
			r.Run(5 * time.Minute)
			started, ok := startedAt(r)
			if !ok {
				t.Fatalf("the load never started")
			}
			last := s.silence(r)
			r.Run(40 * time.Minute)
			off, ok := offAt(r, last.Sub(r.Epoch()))
			if !ok {
				t.Fatalf("the load was never stopped")
			}
			graceEnd := last.Sub(r.Epoch()) + s.bound(p) + p.StaleGrace
			if graceEnd >= started+p.MinOn {
				t.Fatalf("the grace ends at %v, not before the minimum on time ends at %v, so the case shows nothing", graceEnd, started+p.MinOn)
			}
			if want := started + p.MinOn; off != want {
				t.Errorf("stopped at %v, want at the end of the minimum on time %v (the grace ended at %v)", off, want, graceEnd)
			}
			if got := levelAt(r, started+p.MinOn-tick); got == 0 {
				t.Errorf("the load was already off one decision before the minimum on time ended")
			}
			if got := levelAt(r, graceEnd+tick); got == 0 {
				t.Errorf("the load was off just after the grace, inside its minimum on time")
			}
		})
	}
}

// REQ-LINK-ESTABLISHMENT-001.C4: sustained-surplus evidence about the load from
// before an interruption is not used after it. With surplus sustained to short
// of the start time, a re-establishment of the link with no loss of reports
// starts nothing until surplus has been sustained over site measurements taken
// since (positive), however close to the start the interruption came, down to
// the decision before the start was due (boundary); with no interruption the
// load starts on time (near-miss), and an interruption just after the start
// leaves it started.
func TestSustainedSurplusFromBeforeALinkRenewalIsNotUsedAfterIt(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	const surplus = 3000
	start := func(renewAt time.Duration) (time.Duration, bool) {
		r := rs.New(t, rs.Setup{})
		r.SetSurplus(surplus)
		if renewAt >= 0 {
			r.Run(renewAt)
			r.RenewLink()
			r.ArmFailSafe()
		}
		r.Run(15 * time.Minute)
		return startedAt(r)
	}
	base, ok := start(-1)
	if !ok {
		t.Fatalf("the load never started on a steady surplus of %v W", surplus)
	}
	for _, c := range []struct {
		name    string
		renewAt time.Duration
		delayed bool
	}{
		{"positive: two ticks before the start was due", base - 2*every, true},
		{"positive: one tick before the start was due", base - every, true},
		{"boundary: the decision before the start was due", base - 2500*time.Millisecond, true},
		{"near-miss: at the decision the start was taken", base, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := start(c.renewAt)
			if !ok {
				t.Fatalf("the load never started")
			}
			if !c.delayed {
				if got != base {
					t.Errorf("started at %v after an interruption once the start was taken, want it on time at %v", got, base)
				}
				return
			}
			// The first site measurement after the renewal begins the evidence.
			first := (c.renewAt/every + 1) * every
			if got < first+p.StartTime || got > first+p.StartTime+2*every {
				t.Errorf("renewed at %v the load started at %v, want a start time %v after the first measurement since, %v, and no later than a measurement or two after", c.renewAt, got, p.StartTime, first)
			}
		})
	}
	t.Run("an interruption just after the start leaves it started", func(t *testing.T) {
		r := rs.New(t, rs.Setup{})
		r.SetSurplus(surplus)
		r.Run(base + every)
		if r.LevelW() == 0 {
			t.Fatalf("the load is not started at %v, just after the start at %v", r.Elapsed(), base)
		}
		was := r.LevelW()
		renewed := r.Elapsed()
		r.RenewLink()
		r.ArmFailSafe()
		r.Run(15 * time.Minute)
		// The load stays started: whatever the link's loss does to the command,
		// it is not made to wait out a start time again, so it is back at its
		// level well before one start time has passed.
		if got := levelAt(r, renewed+p.StartTime/2); got != was {
			t.Errorf("half a start time after the interruption the load is at %v W, want the %v W it had: it was started", got, was)
		}
		if got := levelAt(r, renewed+2*decisionEvery); got == 0 {
			t.Errorf("the load is still off %v after an interruption just after its start", 2*decisionEvery)
		}
	})
	t.Run("near-miss: no interruption starts on time", func(t *testing.T) {
		first := every // the first site measurement
		if base < first+p.StartTime || base > first+p.StartTime+2*every {
			t.Errorf("started at %v, want a start time %v after the first measurement at %v", base, p.StartTime, first)
		}
	})
}

// REQ-LINK-ESTABLISHMENT-001.C4, OBL-SAFETY-001.C7: a fail-safe confirmation
// from before a re-establishment is not used to raise after it. With the link
// established again and the fail-safe confirmed only for the link before, the
// load is commanded to its floor and held there for as long as the confirmation
// is awaited, however high the surplus; it is raised again only once the
// fail-safe is confirmed for the new link (boundary: not at or before the decision
// the confirmation is given at; the first after it is no longer held), and an immediate confirmation raises it at once
// (near-miss).
func TestAFailSafeConfirmationFromBeforeALinkRenewalIsNotUsedToRaiseAfterIt(t *testing.T) {
	const surplus = 4000
	settle := func() (*rs.Rig, float64) {
		r := rs.New(t, rs.Setup{})
		r.SetSurplus(surplus)
		r.Run(10 * time.Minute)
		return r, r.LevelW()
	}
	p := rs.New(t, rs.Setup{}).Params()
	t.Run("positive: no new confirmation, the load stays at its floor", func(t *testing.T) {
		r, before := settle()
		if before <= p.FloorW {
			t.Fatalf("the load settled at %v W, want it above its floor %v W", before, p.FloorW)
		}
		r.RenewLink()
		for r.Elapsed() < 25*time.Minute {
			r.Run(2500 * time.Millisecond)
			if lvl := r.LevelW(); lvl > p.FloorW {
				t.Fatalf("at %v the load is at %v W with the fail-safe unconfirmed for the new link, want it held at its floor %v W", r.Elapsed(), lvl, p.FloorW)
			}
		}
		if r.Binding() != "fail-safe-unconfirmed" {
			t.Errorf("binding %q, want fail-safe-unconfirmed", r.Binding())
		}
	})
	t.Run("boundary: raised again only once the fail-safe is confirmed for the new link", func(t *testing.T) {
		r, before := settle()
		r.RenewLink()
		r.Run(30 * time.Second)
		if lvl := r.LevelW(); lvl > p.FloorW {
			t.Fatalf("the load is at %v W before the confirmation, want its floor %v W", lvl, p.FloorW)
		}
		r.ArmFailSafe()
		confirmed := r.Elapsed()
		r.Run(10 * time.Minute)
		at, ok := firstChange(r, confirmed, func(w float64) bool { return w > p.FloorW })
		if !ok || r.LevelW() != before {
			t.Errorf("after the confirmation the load is at %v W (raised: %v), want it back at the %v W it held", r.LevelW(), ok, before)
		}
		if !ok || at <= confirmed {
			t.Errorf("raised at %v (raised: %v), want it after the confirmation at %v", at, ok, confirmed)
		}
		if got := levelAt(r, confirmed); got != p.FloorW {
			t.Errorf("at the decision the confirmation was given the load is at %v W, want its floor %v W", got, p.FloorW)
		}
		if d := decisionAt(r, confirmed); d.Binding != "fail-safe-unconfirmed" {
			t.Errorf("the decision at the confirmation shows %q, want fail-safe-unconfirmed: the confirmation counts from the decision after", d.Binding)
		}
		if d := decisionAt(r, confirmed+2500*time.Millisecond); d.Binding == "fail-safe-unconfirmed" || d.Binding == "" {
			t.Errorf("the first decision after the confirmation shows %q, want it no longer held for the fail-safe", d.Binding)
		}
	})
	t.Run("near-miss: an immediate confirmation raises it again", func(t *testing.T) {
		r, before := settle()
		r.RenewLink()
		r.ArmFailSafe()
		r.Run(10 * time.Minute)
		if r.LevelW() != before {
			t.Errorf("the load is at %v W, want the %v W it held once the new link's fail-safe was confirmed", r.LevelW(), before)
		}
	})
}

// REQ-DEMANDS-ON-ONE-LOAD-001.C2: when one demand reaches its target the load
// carries on for its next unmet demand at that demand's rank. The first load's
// first demand ranks above the second load's and its next demand below it, so
// once the first target is reached the second load takes the surplus before
// the first load's next demand does: the first carries on at that demand's
// allowance and only with what the second leaves. Decision by decision, the
// second is held for the first's demand while the counted energy is under the
// target and no longer from the first decision at or over it, with the target
// 1 Wh under (positive), exactly at (boundary) and 1 Wh over (near-miss) the
// energy counted at a decision. With the next demand ranked above the
// second's instead, the second stays held after the target (near-miss).
func TestTheNextDemandOfALoadTakesOverAtItsOwnRankWhenTheFirstReachesItsTarget(t *testing.T) {
	t.Parallel()
	const surplus = 5000
	type decision struct {
		wh     float64
		held   bool
		second float64
	}
	run := func(targetWh float64, between bool) (*rs.Rig, []decision) {
		r := rs.New(t, rs.Setup{SecondLoad: true, SiteHardLimitA: "60", SecondBetween: between,
			StandingDemands: []rs.Window{allowanceAllDay(0, targetWh/1000), allowanceAllDay(1500, 0)}, SecondDemands: []rs.Window{allowanceAllDay(0, 0)},
			Load: rs.LoadModel{EnergyMeter: true}})
		r.SetSurplus(surplus)
		var out []decision
		for r.Elapsed() < 20*time.Minute {
			r.Run(decisionEvery)
			if r.LevelW() != 0 || countedWh(r) != 0 {
				out = append(out, decision{countedWh(r), heldForFirst(r), r.Second().LevelW()})
			}
		}
		return r, out
	}
	probeRig, probe := run(90000, true) // a target never reached: the energy counted decision by decision
	p, q := probeRig.Params(), probeRig.Second().Params()
	allowance := settledLevel(t, allowanceAllDay(1500, 0))
	const at = 12
	if len(probe) < at+3 || probe[at].wh-probe[at-1].wh < 1 || probe[at].wh-probe[at-1].wh > 100 {
		t.Fatalf("the probe has %d decisions, %v Wh counted at %d and %v at %d: want steps of a few Wh to place targets between", len(probe), probe[at-1].wh, at-1, probe[at].wh, at)
	}
	for _, c := range []struct {
		name     string
		targetWh float64
	}{
		{"boundary: exactly the energy counted at a decision", probe[at].wh},
		{"near-miss: 1 Wh over the energy counted at a decision", probe[at].wh + 1},
		{"positive: 1 Wh under the energy counted at a decision", probe[at].wh - 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, got := run(c.targetWh, true)
			switchAt := firstAtOrOver(c.targetWh, func(i int) float64 { return probe[i].wh }, len(probe))
			if switchAt == 0 || switchAt >= len(got) {
				t.Fatalf("the switch is at decision %d of %d", switchAt, len(got))
			}
			for i, d := range got {
				if d.second != 0 {
					break
				}
				if want := i < switchAt; d.held != want {
					t.Errorf("decision %d: %v Wh counted of the target %v Wh, the second held for the first's demand = %v, want %v", i, d.wh, c.targetWh, d.held, want)
				}
			}
			a, b := r.LevelW(), r.Second().LevelW()
			if b < q.FloorW || a < allowance || a+b > surplus {
				t.Errorf("long after the target the first is at %v W and the second at %v W, want the second running and the first at no less than its next demand's allowance %v W", a, b, allowance)
			}
			if lim := surplus - a - p.ExportMarginW - p.HysteresisW - p.StepW; b < lim {
				t.Errorf("the second is at %v W, want it to take what the first leaves, at least %v W: the first is at %v W", b, lim, a)
			}
		})
	}
	t.Run("near-miss: the next demand ranked above the second's keeps the second held", func(t *testing.T) {
		r, got := run(probe[at].wh, false)
		for i, d := range got {
			if d.second != 0 || !d.held {
				t.Fatalf("decision %d: %v Wh counted, the second is at %v W held=%v (%q), want it held for the first's next demand, ranked above it", i, d.wh, d.second, d.held, r.Second().Reason())
			}
		}
		if r.LevelW() != p.MaxW {
			t.Errorf("the first is at %v W, want it at its maximum %v W taking the surplus", r.LevelW(), p.MaxW)
		}
	})
}

// REQ-LINK-ESTABLISHMENT-001.C4, OBL-SAFETY-001.C7: confirmation that a change
// was made, from before a re-establishment, is not used to raise after it. A
// running load is raised and a further raise waits on that change's
// confirmation by the load's own meter. With no interruption the further raise
// goes ahead once confirmed and the surplus has lasted (near-miss). With the
// link established again while the confirmation is awaited, at the decision
// before it would have counted, or at it (boundary), the load is held at its
// floor with the fail-safe unconfirmed until the fail-safe is confirmed for
// the new link, and is raised again only on a reading of the load taken after
// the command that put it there, so later than it would have been (positive).
func TestAChangeConfirmationFromBeforeALinkRenewalIsNotUsedToRaiseAfterIt(t *testing.T) {
	const meterEvery, lag = 20 * time.Second, 5 * time.Second
	model := rs.LoadModel{FollowLag: lag, MeterEvery: meterEvery, MeterOffset: 3 * time.Second}
	probe := rs.New(t, rs.Setup{Load: model})
	params := probe.Params()
	floor, response, phase := params.FloorW, params.ResponseTime, probe.LoadMeterPhase()
	// readingAfter is the first reading of the load's meter that the program
	// counts as taken once a change at cmd has had its response time: strictly
	// later than cmd plus the response time.
	readingAfter := func(cmd time.Duration) time.Duration {
		x := cmd + response - phase
		if x < 0 {
			return phase
		}
		return phase + (x/meterEvery+1)*meterEvery
	}
	// raisedAt is when the load is raised again, for a change confirmed by the
	// reading at evidence: a rise is judged on the load's readings, so it goes
	// ahead at the first reading after the evidence that is at or past the
	// configured time the surplus must have been sustained for a rise of that
	// size (a decision after it, at most).
	raisedAt := func(evidence time.Duration, riseW float64) time.Duration {
		x := evidence + max(params.RiseEvidence(riseW), time.Nanosecond) - phase
		return phase + (x+meterEvery-1)/meterEvery*meterEvery
	}
	// run settles a load at its floor-side level, steps the surplus so the first
	// raise is commanded 20 s later, then raises it again at 25 s, with the
	// link renewed (and its fail-safe confirmed at once) the given time after
	// the first step, where renewAt is not negative.
	run := func(renewAt time.Duration) (r *rs.Rig, t0, first, confirmed, raised, renewedAt time.Duration, riseW float64) {
		r = rs.New(t, rs.Setup{Load: model})
		r.SetSurplus(1900)
		r.Run(10 * time.Minute)
		t0 = r.Elapsed()
		start := r.LevelW()
		r.SetSurplus(3000)
		for r.Elapsed() < t0+5*time.Minute {
			if renewAt >= 0 && r.Elapsed() == t0+renewAt {
				r.RenewLink()
				r.ArmFailSafe()
				renewedAt = r.Elapsed()
			}
			r.Run(decisionEvery)
			if r.Elapsed() == t0+25*time.Second {
				r.SetSurplus(6000)
			}
		}
		var ok bool
		if first, ok = firstChange(r, t0, func(w float64) bool { return w > start }); !ok {
			t.Fatalf("the load was never raised from %v W", start)
		}
		firstLevel := levelAt(r, first)
		for _, d := range r.Decisions() {
			if at := d.At.Sub(r.Epoch()); confirmed == 0 && at > first && d.Binding != "unconfirmed-change" && d.Binding != "lost-link" && d.Binding != "fail-safe-unconfirmed" {
				confirmed = at
			}
		}
		if raised, ok = firstChange(r, first+decisionEvery, func(w float64) bool { return w > firstLevel }); !ok {
			t.Fatalf("the load was not raised again from %v W", firstLevel)
		}
		riseW = levelAt(r, raised) - levelAt(r, raised-time.Nanosecond)
		return
	}
	_, t0, first, confirmed, baseRaised, _, baseRiseW := run(-1)
	if confirmed <= first || baseRaised <= confirmed {
		t.Fatalf("with no interruption the first raise is at %v, its confirmation counted at %v and the further raise at %v, want them in that order", first, confirmed, baseRaised)
	}
	t.Run("near-miss: no interruption, the further raise goes ahead once confirmed", func(t *testing.T) {
		if want := raisedAt(readingAfter(first), baseRiseW); baseRaised < want-decisionEvery || baseRaised > want+decisionEvery {
			t.Errorf("the further raise came at %v, want it within a decision of %v: the first reading of the load after the first raise's response time (%v) and the configured sustained-surplus time", baseRaised, want, readingAfter(first))
		}
	})
	// awaiting is a decision part way between the first raise and the decision
	// its confirmation counted at, from the surplus step.
	awaiting := (first + (confirmed-first)/2 - t0) / decisionEvery * decisionEvery
	if awaiting <= first-t0 || awaiting >= confirmed-t0-decisionEvery {
		t.Fatalf("no decision between the first raise at %v and the decision before its confirmation at %v", first, confirmed)
	}
	for _, c := range []struct {
		name string
		at   time.Duration // the renewal, from the first raise's surplus step
	}{
		{"positive: renewed while the confirmation is awaited", awaiting},
		{"boundary: renewed at the decision before the confirmation would have counted", confirmed - t0 - decisionEvery},
		{"boundary: renewed at the decision the confirmation counted", confirmed - t0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, _, _, _, raised, renewed, riseW := run(c.at)
			if renewed == 0 {
				t.Fatalf("the link was not renewed")
			}
			// The first reading of the load that shows the command it was given
			// after the link was renewed.
			cmd, ok := firstChange(r, renewed, func(w float64) bool { return w == floor })
			if !ok {
				t.Fatalf("the load was never held at its floor %v W after the renewal at %v", floor, renewed)
			}
			evidence := readingAfter(cmd)
			if want := raisedAt(evidence, riseW); raised < want-decisionEvery || raised > want+decisionEvery {
				t.Errorf("renewed at %v the load was raised again at %v, want it within a decision of %v: the first reading of the load after its command at %v (%v) and the configured sustained-surplus time", renewed, raised, want, cmd, evidence)
			}
			for at := renewed + decisionEvery; at < raised; at += decisionEvery {
				if lvl := levelAt(r, at); lvl > floor {
					t.Fatalf("at %v the load is at %v W, before any reading since the renewal, want it held at its floor %v W", at, lvl, floor)
				}
			}
		})
	}
	t.Run("positive: the fail-safe still confirmed only for the old link holds the load at its floor", func(t *testing.T) {
		r := rs.New(t, rs.Setup{Load: model})
		r.SetSurplus(1900)
		r.Run(10 * time.Minute)
		r.SetSurplus(3000)
		r.Run(awaiting)
		r.RenewLink()
		renewed := r.Elapsed()
		r.SetSurplus(6000)
		r.Run(3 * time.Minute)
		if lvl := r.LevelW(); lvl > floor || r.Binding() != "fail-safe-unconfirmed" {
			t.Fatalf("with the fail-safe unconfirmed for the new link the load is at %v W (%q), want its floor %v W held as fail-safe-unconfirmed", lvl, r.Binding(), floor)
		}
		r.ArmFailSafe()
		armed := r.Elapsed()
		r.Run(5 * time.Minute)
		at, ok := firstChange(r, renewed, func(w float64) bool { return w > floor })
		if !ok || at <= armed {
			t.Errorf("raised at %v (raised: %v), want it only after the fail-safe was confirmed at %v", at, ok, armed)
		}
	})
}

// OBL-SAFETY-001.C12: when surplus that justified a draw is withdrawn, the load
// falls to the draw its demand's grid allowance still entitles, and no lower
// while the allowance is at or above its floor. A load drawing well above a
// 2500 W allowance on plenty of surplus, with the surplus then withdrawn, falls
// to the level the allowance entitles and is never commanded off (positive);
// with the surplus left one watt short of what carries the next step above
// that level, it falls to the allowance level (near-miss), and with exactly
// that it stays one step above (boundary). A surplus-only demand's withdrawn
// surplus is bounded by import and time, proven under
// REQ-FLOOR-HOLD-BOUND-001, which the stale-data grace of this criterion does
// not govern (DEC-FLOOR-HOLD-ENDS-ON-IMPORT-OR-TIME).
func TestWithdrawnSurplusLeavesALoadAtTheDrawItsAllowanceEntitles(t *testing.T) {
	probe := rs.New(t, rs.Setup{}).Params()
	allowance := settledLevel(t, allowanceAllDay(2500, 0))
	// A step above the allowance level is carried by that level and the export margin.
	edge := allowance + probe.StepW + probe.ExportMarginW
	for _, c := range []struct {
		name    string
		surplus float64
		want    float64
	}{
		{"positive: the surplus withdrawn", 0, allowance},
		{"near-miss: one watt short of carrying the next step", edge - 1, allowance},
		{"boundary: exactly what carries the next step", edge, allowance + probe.StepW},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(2500, 0)}})
			r.SetSurplus(4600)
			r.Run(10 * time.Minute)
			if before := r.LevelW(); before <= allowance+probe.StepW {
				t.Fatalf("the load is at %v W on plenty of surplus, want it well above its allowance level %v W", before, allowance)
			}
			r.SetSurplus(c.surplus)
			for r.Elapsed() < 30*time.Minute {
				r.Run(decisionEvery)
				if lvl := r.LevelW(); lvl == 0 || lvl < allowance {
					t.Fatalf("at %v the load is at %v W, want it never below the allowance's %v W", r.Elapsed(), lvl, allowance)
				}
			}
			if got := r.LevelW(); got != c.want {
				t.Errorf("with %v W of surplus the load settles at %v W (%q), want %v W", c.surplus, got, r.Binding(), c.want)
			}
		})
	}
}
