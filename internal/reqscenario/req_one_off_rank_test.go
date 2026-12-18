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
