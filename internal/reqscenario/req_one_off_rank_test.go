package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// oneOffRankSetup is two continuous chargers: the first carries a surplus-only
// standing demand all day; the second is governed by the standing policy but
// has no active standing demand (its only window is on a day the rig's days
// never reach), so a request is its only demand.
func oneOffRankSetup() rs.Setup {
	idle := rs.Window{Days: []string{"tue"}, From: "00:00", Until: "00:00"}
	return rs.Setup{SecondLoad: true, SiteHardLimitA: "60",
		StandingDemands: []rs.Window{allowanceAllDay(0, 0)}, SecondDemands: []rs.Window{idle}}
}

// oneOffRankRig settles the first load at its maximum on surplus that leaves
// the second room beyond its floor, sustained past every start time, and
// returns the rig with the surplus in force.
func oneOffRankRig(t *testing.T) (r *rs.Rig, p, q rs.Params, surplusW float64) {
	t.Helper()
	r = rs.New(t, oneOffRankSetup())
	p, q = r.Params(), r.Second().Params()
	surplusW = p.MaxW + q.FloorW + 2*q.StepW
	r.SetSurplus(surplusW)
	r.Run(giveWayTime(p, q) + p.StartTime + q.StartTime + 10*time.Minute)
	return r, p, q, surplusW
}

// OBL-OBJECTIVE-001.C5, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: with surplus that
// cannot serve both loads, the first load carrying a standing demand and the
// second none, a one-off target entered for the second is served below the
// first's standing demand: the second takes only what the first leaves and the
// first is not lowered (positive).
func TestAOneOffTargetOnTheSecondLoadIsServedBelowTheFirstsStandingDemand(t *testing.T) {
	r, p, q, surplusW := oneOffRankRig(t)
	if got := r.Second().LevelW(); got != 0 {
		t.Fatalf("the second is at %v W before any request, want off", got)
	}
	firstBefore := r.LevelW()
	if firstBefore < p.MaxW-p.StepW {
		t.Fatalf("the first is at %v W before the request, want it served near its maximum %v W", firstBefore, p.MaxW)
	}
	at := r.Elapsed()
	if err := r.Second().RequestTarget(100000, time.Time{}); err != nil {
		t.Fatal(err)
	}
	r.Run(q.StartTime + giveWayTime(p, q) + 5*time.Minute)
	if got := r.Second().LevelW(); got < q.FloorW {
		t.Errorf("the second is at %v W with the request in force, want it taking the surplus the first leaves (at least its floor %v W)", got, q.FloorW)
	}
	if got, most := r.Second().LevelW(), surplusW-r.LevelW(); got > most {
		t.Errorf("the second is at %v W, want at most the %v W the first leaves", got, most)
	}
	for _, c := range r.Changes() {
		if c.At.Sub(r.Epoch()) > at && c.W < firstBefore {
			t.Errorf("the first was lowered to %v W at %v after the request, want it kept at %v W", c.W, c.At.Sub(r.Epoch())-at, firstBefore)
		}
	}
}

// OBL-OBJECTIVE-001.C5: before the request is in force the second load draws
// nothing on its account, the same surplus and time without a request leave it
// off (near-miss).
func TestTheSecondLoadDrawsNothingBeforeItsOneOffRequestIsInForce(t *testing.T) {
	r, p, q, _ := oneOffRankRig(t)
	r.Run(q.StartTime + giveWayTime(p, q) + 5*time.Minute)
	if got := r.Second().LevelW(); got != 0 {
		t.Errorf("the second is at %v W with no request, want off", got)
	}
	if len(r.Second().Changes()) != 0 {
		t.Errorf("the second was commanded %v with no request, want nothing", r.Second().Changes())
	}
}

// OBL-OBJECTIVE-001.C5, REQ-START-SUSTAINED-001.C2: surplus left over by the
// first load has already been sustained when the request is made, so at the
// first decision after the request comes into force the second starts taking
// it, and the first is not lowered on its account (boundary).
func TestTheSecondLoadStartsAtTheDecisionItsOneOffRequestComesIntoForce(t *testing.T) {
	r, _, q, _ := oneOffRankRig(t)
	firstBefore := r.LevelW()
	r.Run(every)
	if got := r.Second().LevelW(); got != 0 {
		t.Fatalf("the second is at %v W at the decision before the request, want off", got)
	}
	if err := r.Second().RequestTarget(100000, time.Time{}); err != nil {
		t.Fatal(err)
	}
	r.Run(every)
	if got := r.Second().LevelW(); got < q.FloorW {
		t.Errorf("the second is at %v W one decision after the request, want it started at its floor %v W or above", got, q.FloorW)
	}
	if got := r.LevelW(); got < firstBefore {
		t.Errorf("the first is at %v W one decision after the request, want it not lowered below %v W", got, firstBefore)
	}
	// OBL-OBJECTIVE-001.C5: the first load is not lowered on the second's account at any decision after the request comes into force.
	for i := 0; i < 20; i++ {
		r.Run(every)
		if got := r.LevelW(); got < firstBefore {
			t.Fatalf("the first is at %v W %d decisions after the request, want it not lowered below %v W", got, i+2, firstBefore)
		}
	}
}

// OBL-OBJECTIVE-001.C5, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION,
// DEC-PRIORITY-ATTACHES-TO-DEMANDS: a one-off target entered for the first load
// replaces its standing target for the session and leaves its rank above the
// second load's demand unchanged. The first's standing target is small and is
// reached early in the day; with the one-off target the first stays served and
// the second stays held for it, without it the first goes off at its target and
// the second is served (control).
func TestAOneOffTargetOnTheFirstLoadReplacesItsTargetAndKeepsItsRank(t *testing.T) {
	// day runs the same sustained surplus, with the first's one-off target
	// made at the start when oneOff, and says what each load is commanded at
	// the end.
	day := func(t *testing.T, oneOff bool) (first, second float64) {
		r := rs.New(t, rs.Setup{SecondLoad: true, SiteHardLimitA: "60",
			StandingDemands: []rs.Window{allowanceAllDay(0, 0.3)}, SecondDemands: []rs.Window{allowanceAllDay(0, 0)}, Load: rs.LoadModel{EnergyMeter: true}})
		p, q := r.Params(), r.Second().Params()
		r.SetSurplus(p.MaxW - 3*p.StepW)
		r.Run(giveWayTime(p, q) + p.StartTime + q.StartTime + time.Minute)
		if oneOff {
			if err := r.RequestTarget(100000, time.Time{}); err != nil {
				t.Fatal(err)
			}
		}
		r.Run(90 * time.Minute)
		return r.LevelW(), r.Second().LevelW()
	}
	p := rs.New(t, oneOffRankSetup()).Params()
	t.Run("positive: the one-off target replaces the standing target and the first keeps its rank", func(t *testing.T) {
		t.Parallel()
		first, second := day(t, true)
		if first < p.FloorW {
			t.Errorf("the first is at %v W with a one-off target far above its standing one, want it still served", first)
		}
		if second != 0 {
			t.Errorf("the second is at %v W, want it held below the first", second)
		}
	})
	t.Run("near-miss: without the request the first's standing target is reached and the second is served", func(t *testing.T) {
		t.Parallel()
		first, second := day(t, false)
		if first != 0 || second < p.FloorW {
			t.Errorf("the loads are at %v W (first) and %v W (second), want the first off at its target and the second served", first, second)
		}
	})
}

// OBL-OBJECTIVE-001.C5: a request does not take surplus the first load's
// standing demand leaves unusable: with less left than the second's floor the
// second stays off with the request in force and the first is not lowered
// (near-miss on the surplus the second can take).
func TestAOneOffTargetTakesNothingWhenTheFirstLeavesLessThanTheSecondsFloor(t *testing.T) {
	r := rs.New(t, oneOffRankSetup())
	p, q := r.Params(), r.Second().Params()
	r.SetSurplus(p.MaxW + q.FloorW - 2*q.StepW)
	r.Run(giveWayTime(p, q) + p.StartTime + q.StartTime + 10*time.Minute)
	firstBefore := r.LevelW()
	if err := r.Second().RequestTarget(100000, time.Time{}); err != nil {
		t.Fatal(err)
	}
	r.Run(q.StartTime + giveWayTime(p, q) + 5*time.Minute)
	if got := r.Second().LevelW(); got != 0 {
		t.Errorf("the second is at %v W with %v W left under its floor %v W, want off", got, q.FloorW-2*q.StepW, q.FloorW)
	}
	if got := r.LevelW(); got < firstBefore {
		t.Errorf("the first is at %v W, want it not lowered below %v W", got, firstBefore)
	}
}

// secondStandingSetup is two continuous chargers: the second carries a
// surplus-only standing demand all day; the first is governed by the standing
// policy but has no active standing demand (its only window is on a day the
// rig's days never reach), so a request is its only demand. It is the mirror of
// oneOffRankSetup, the one-off on the higher-ranked load.
func secondStandingSetup() rs.Setup {
	idle := rs.Window{Days: []string{"tue"}, From: "00:00", Until: "00:00"}
	return rs.Setup{SecondLoad: true, SiteHardLimitA: "60",
		StandingDemands: []rs.Window{idle}, SecondDemands: []rs.Window{allowanceAllDay(0, 0)}}
}

// secondStandingRig settles the second load at its maximum on surplus that
// leaves the first room beyond its floor, sustained past every start time, and
// returns the rig with the surplus in force.
func secondStandingRig(t *testing.T, leftW func(p, q rs.Params) float64) (r *rs.Rig, p, q rs.Params) {
	t.Helper()
	r = rs.New(t, secondStandingSetup())
	p, q = r.Params(), r.Second().Params()
	r.SetSurplus(q.MaxW + leftW(p, q))
	r.Run(giveWayTime(p, q) + p.StartTime + q.StartTime + 10*time.Minute)
	return r, p, q
}

// REQ-ONE-OFF-LIFETIME-001.C4, OBL-OBJECTIVE-001.C5: with the second load holding
// an active standing demand and the first, the higher-ranked load, a one-off
// target and no standing demand in force, the standing demand is served first:
// the first takes only what the second leaves and the second is not lowered
// (positive).
func TestAOneOffTargetOnTheFirstLoadIsServedBelowTheSecondsStandingDemand(t *testing.T) {
	r, p, q := secondStandingRig(t, func(p, q rs.Params) float64 { return p.FloorW + 2*p.StepW })
	if got := r.LevelW(); got != 0 {
		t.Fatalf("the first is at %v W before any request, want off", got)
	}
	secondBefore := r.Second().LevelW()
	if secondBefore < q.MaxW-q.StepW {
		t.Fatalf("the second is at %v W before the request, want it served near its maximum %v W", secondBefore, q.MaxW)
	}
	at := r.Elapsed()
	if err := r.RequestTarget(100000, time.Time{}); err != nil {
		t.Fatal(err)
	}
	r.Run(p.StartTime + giveWayTime(p, q) + 5*time.Minute)
	if got := r.LevelW(); got < p.FloorW {
		t.Errorf("the first is at %v W with the request in force, want it taking the surplus the second leaves (at least its floor %v W)", got, p.FloorW)
	}
	if got, most := r.LevelW(), q.MaxW+p.FloorW+2*p.StepW-r.Second().LevelW(); got > most {
		t.Errorf("the first is at %v W, want at most the %v W the second leaves", got, most)
	}
	for _, c := range r.Second().Changes() {
		if c.At.Sub(r.Epoch()) > at && c.W < secondBefore {
			t.Errorf("the second was lowered to %v W at %v after the request, want it kept at %v W", c.W, c.At.Sub(r.Epoch())-at, secondBefore)
		}
	}
}

// REQ-ONE-OFF-LIFETIME-001.C4: before the request is in force the first load
// draws nothing on its account: the same surplus and time without a request
// leave it off (near-miss), and with less left than its floor it stays off with
// the request in force and the second is not lowered (near-miss on the surplus
// it can take).
func TestAOneOffTargetOnTheFirstLoadTakesNothingBeforeItsRequestOrUnderItsFloor(t *testing.T) {
	t.Run("near-miss: no request leaves the first off", func(t *testing.T) {
		r, p, q := secondStandingRig(t, func(p, q rs.Params) float64 { return p.FloorW + 2*p.StepW })
		r.Run(p.StartTime + giveWayTime(p, q) + 5*time.Minute)
		if got := r.LevelW(); got != 0 {
			t.Errorf("the first is at %v W with no request, want off", got)
		}
		if len(r.Changes()) != 0 {
			t.Errorf("the first was commanded %v with no request, want nothing", r.Changes())
		}
	})
	t.Run("near-miss: a request with less left than the floor takes nothing", func(t *testing.T) {
		r, p, q := secondStandingRig(t, func(p, q rs.Params) float64 { return p.FloorW - 2*p.StepW })
		secondBefore := r.Second().LevelW()
		if err := r.RequestTarget(100000, time.Time{}); err != nil {
			t.Fatal(err)
		}
		r.Run(p.StartTime + giveWayTime(p, q) + 5*time.Minute)
		if got := r.LevelW(); got != 0 {
			t.Errorf("the first is at %v W with %v W left under its floor %v W, want off", got, p.FloorW-2*p.StepW, p.FloorW)
		}
		if got := r.Second().LevelW(); got < secondBefore {
			t.Errorf("the second is at %v W, want it not lowered below %v W", got, secondBefore)
		}
	})
	t.Run("boundary: the first starts at the decision its request comes into force, the second not lowered", func(t *testing.T) {
		r, p, _ := secondStandingRig(t, func(p, q rs.Params) float64 { return p.FloorW + 2*p.StepW })
		secondBefore := r.Second().LevelW()
		r.Run(every)
		if got := r.LevelW(); got != 0 {
			t.Fatalf("the first is at %v W at the decision before the request, want off", got)
		}
		if err := r.RequestTarget(100000, time.Time{}); err != nil {
			t.Fatal(err)
		}
		r.Run(every)
		if got := r.LevelW(); got < p.FloorW {
			t.Errorf("the first is at %v W one decision after the request, want it started at its floor %v W or above", got, p.FloorW)
		}
		for i := 0; i < 20; i++ {
			r.Run(every)
			if got := r.Second().LevelW(); got < secondBefore {
				t.Fatalf("the second is at %v W %d decisions after the request, want it not lowered below %v W", got, i+2, secondBefore)
			}
		}
	})
}

// oneOffDeadlineRig is a rig whose load meters its energy, drawing what it is
// commanded to the limit of its hard limit, with a cautious rate below the limit
// (so the load really draws faster than its latest start assumes), and the
// deadline margin given. No surplus is offered, so the grid is the only source.
func oneOffDeadlineRig(t *testing.T, margin time.Duration) *rs.Rig {
	t.Helper()
	return rs.New(t, rs.Setup{CautiousRateW: "4000", Tuning: map[string]string{"deadline_margin": margin.String()},
		Load: rs.LoadModel{EnergyMeter: true}})
}

// REQ-ONE-OFF-LIFETIME-001.C4, OBL-OBJECTIVE-001.C4, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION:
// a one-off target with a deadline, at zero surplus, is first commanded above off
// at the first decision at or after the latest start its progress reports, which
// allows for the configured deadline margin, and reaches its target by the
// deadline; the same one-off with no deadline is never commanded above off at
// zero surplus.
//   - Positive: the load is first commanded above off at the first decision at or
//     after the reported latest start and the target is met by the deadline.
//   - Near-miss: the same one-off without a deadline is never commanded above off.
//   - Boundary: a latest start exactly on a decision draws at that decision and
//     not the one before; one half a step after a decision draws at the next
//     decision and one half a step before at that decision.
func TestAOneOffTargetWithADeadlineDrawsFromTheGridFromItsLatestStartAndOneWithoutNeverDoes(t *testing.T) {
	t.Parallel()
	const targetWh = 8000.0 // two hours at the cautious rate
	margin := rs.New(t, rs.Setup{}).Params().DeadlineMargin
	epoch := rs.New(t, rs.Setup{}).Epoch()
	deadline := epoch.Add(3 * time.Hour)
	probe := oneOffDeadlineRig(t, margin)
	probe.Run(time.Minute)
	step := decisionStep(t, probe)
	// drawFrom runs the one-off asked for at the first decision after a minute and
	// says when the load was first commanded above off, the latest start the
	// progress reported before it and the outcome at the end.
	drawFrom := func(t *testing.T, margin time.Duration, by time.Time) (first, latest time.Time, o []rs.Outcome, r *rs.Rig) {
		t.Helper()
		r = oneOffDeadlineRig(t, margin)
		r.Run(time.Minute)
		if err := r.RequestTarget(targetWh, by); err != nil {
			t.Fatal(err)
		}
		runTo(r, step, epoch.Add(3*time.Hour+10*step))
		for _, p := range r.Progresses() {
			if p.HasTarget && !p.LatestStart.IsZero() {
				latest = p.LatestStart
				break
			}
		}
		if c, ok := firstRaiseFrom(r, epoch); ok {
			first = c.At
		}
		return first, latest, r.Outcomes(), r
	}
	for _, c := range []struct {
		name   string
		margin time.Duration // moves the latest start from the exact decision
	}{
		{"boundary: a latest start exactly on a decision draws at it", margin},
		{"boundary: a latest start half a step after a decision draws at the next", margin - step/2},
		{"boundary: a latest start half a step before a decision draws at that decision", margin + step/2},
	} {
		t.Run(c.name, func(t *testing.T) {
			first, latest, outs, r := drawFrom(t, c.margin, deadline)
			want := deadline.Add(-c.margin - 2*time.Hour)
			if !sameTime(latest, want) {
				t.Fatalf("the progress reports a latest start of %v, want the deadline less the margin %v and the time at the predicted rate, %v", latest.Sub(epoch), c.margin, want.Sub(epoch))
			}
			if wantFirst := decisionAtOrAfter(epoch, step, latest); first.IsZero() || !first.Equal(wantFirst) {
				t.Errorf("first commanded above off at %v, want the first decision at or after the latest start %v, %v", first.Sub(epoch), latest.Sub(epoch), wantFirst.Sub(epoch))
			}
			for _, d := range r.Changes() {
				if d.W > 0 && d.At.Before(latest) {
					t.Errorf("commanded %v W at %v, before the latest start %v", d.W, d.At.Sub(epoch), latest.Sub(epoch))
				}
			}
			if len(outs) != 1 || !outs[0].Met || outs[0].ReachedAt.After(deadline) {
				t.Errorf("outcomes %+v, want the target met by the deadline %v", outs, deadline.Sub(epoch))
			}
		})
	}
	t.Run("near-miss: the same one-off with no deadline is never commanded above off at zero surplus", func(t *testing.T) {
		first, _, _, r := drawFrom(t, margin, time.Time{})
		if !first.IsZero() || maxLevel(r) != 0 {
			t.Errorf("commanded above off at %v (up to %v W), want never at zero surplus", first.Sub(epoch), maxLevel(r))
		}
	})
}
