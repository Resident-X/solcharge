package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// One reading's excess is shared between the loads, never taken twice
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME): the household sees the
// lowest priority give way first, and only as much as is needed.

// sharedSurplusPair is two loads drawing surplus alone, the higher-ranked first at its
// most and the second above its floor.
func sharedSurplusPair(t *testing.T, setup rs.Setup) (r *rs.Rig, p rs.Params, l1, l2 float64) {
	t.Helper()
	r = rs.New(t, setup)
	p = r.Params()
	r.SetSurplus(p.MaxW + p.FloorW + 1500)
	r.Run(10 * time.Minute)
	l1, l2 = r.LevelW(), r.Second().LevelW()
	if l1 != p.MaxW || l2 < p.FloorW+2*p.StepW {
		t.Fatalf("the loads are at %v W and %v W, want the first at its most and the second above its floor", l1, l2)
	}
	return r, p, l1, l2
}

// REQ-IMPORT-CUT-001.C3, REQ-CAP-REDUCTION-001.C3: an import cut is taken from
// the lowest rank's power above its floor, and the next rank gives only what
// that cannot.
func TestAnImportCutIsTakenOnceLowestRankFirst(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// beyond is the import, beyond the second load's spare less the
		// export margin, which the cut must take with the import.
		beyond      func(p rs.Params, spare float64) float64
		firstGives  bool
		secondFloor bool
	}{
		{"positive: well within the lowest load's spare", func(p rs.Params, spare float64) float64 { return p.StepW - spare }, false, false},
		{"near-miss: exactly the lowest load's spare", func(rs.Params, float64) float64 { return 0 }, false, true},
		{"boundary: one step more", func(p rs.Params, _ float64) float64 { return p.StepW }, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, p, l1, l2 := sharedSurplusPair(t, twoLoads(rs.Setup{}))
			spare := l2 - p.FloorW - p.ExportMarginW
			r.SetSurplus(l1 + l2 - (spare + c.beyond(p, spare)))
			a, b, ok := firstCut(r, l1, l2, time.Minute)
			if !ok || b >= l2 {
				t.Fatalf("levels %v W and %v W (were %v W and %v W), want the lower-ranked load cut", a, b, l1, l2)
			}
			if gave := a < l1; gave != c.firstGives {
				t.Errorf("the higher-ranked load is at %v W (was %v W), lowered %v, want %v", a, l1, gave, c.firstGives)
			}
			if atFloor := b == p.FloorW; atFloor != c.secondFloor {
				t.Errorf("the lower-ranked load is at %v W, floor %v W, at its floor %v, want %v", b, p.FloorW, atFloor, c.secondFloor)
			}
			// Deciding again on the same reading takes nothing more.
			r.Run(every - time.Second)
			if r.LevelW() != a || r.Second().LevelW() != b {
				t.Errorf("levels %v W and %v W on unchanged readings, want %v W and %v W still", r.LevelW(), r.Second().LevelW(), a, b)
			}
		})
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: members of one rank give
// way together, by their weights.
func TestMembersOfOneRankGiveWayTogether(t *testing.T) {
	t.Parallel()
	setup := twoLoads(rs.Setup{ShareGroup: true, StandingDemands: []rs.Window{allowanceAllDay(0, 0)}, SecondDemands: []rs.Window{allowanceAllDay(0, 0)}})
	r := rs.New(t, setup)
	p := r.Params()
	r.SetSurplus(2*p.FloorW + 3000)
	r.Run(10 * time.Minute)
	l1, l2 := r.LevelW(), r.Second().LevelW()
	if l1 != l2 || l1 < p.FloorW+2*p.StepW {
		t.Fatalf("the loads are at %v W and %v W, want equal shares above their floors", l1, l2)
	}
	r.SetSurplus(l1 + l2 - 4*p.StepW)
	a, b, ok := firstCut(r, l1, l2, time.Minute)
	if !ok || a >= l1 || b >= l2 || a-b > p.StepW || b-a > p.StepW {
		t.Errorf("levels %v W and %v W (were %v W each), want both lowered alike", a, b, l1)
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a load that has not followed
// its cut by its response time counts for nothing, and the next gives way on
// the next reading. A load asked for nothing keeps its turn: it is cut then,
// without first waiting out an interval.
func TestTheNextRankGivesWayForALoadThatDoesNotFollow(t *testing.T) {
	t.Parallel()
	r, l1, l2 := guaranteedPair(t, false)
	p := r.Params()
	r.Second().Ignore(l2)
	from := r.Elapsed()
	overCap(r, l1, l2, p.StepW)
	r.Run(3 * time.Minute)
	second, ok2 := reducedFrom(r.Second().Changes(), r.Epoch(), from, l2)
	first, ok1 := reducedFrom(r.Changes(), r.Epoch(), from, l1)
	if !ok2 || !ok1 || first <= second || first-second > p.ResponseTime+every+decisionEvery {
		t.Errorf("the lower-ranked load was asked at %v (%v), the higher at %v (%v), want the higher only after it, within %v", second, ok2, first, ok1, p.ResponseTime+every+decisionEvery)
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME,
// REQ-FLOOR-HOLD-BOUND-001.C1: one import does not stop two loads held at their
// floors; where one stop would not cover it, both stop.
func TestOneImportDoesNotStopTwoLoadsAtTheirFloors(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		short func(p rs.Params) float64
		both  bool
	}{
		{"positive: short by half a floor", func(p rs.Params) float64 { return p.FloorW / 2 }, false},
		{"near-miss: the most one stop covers", func(p rs.Params) float64 { return p.FloorW - p.ExportMarginW }, false},
		{"boundary: short by more than one floor", func(p rs.Params) float64 { return p.FloorW + 200 }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := rs.New(t, twoLoads(rs.Setup{}))
			p := r.Params()
			r.SetSurplus(p.MaxW + p.FloorW + 400)
			r.Run(10 * time.Minute)
			r.SetSurplus(2*p.FloorW + 100)
			r.Run(2 * time.Minute)
			if r.LevelW() < p.FloorW || r.Second().LevelW() < p.FloorW {
				t.Fatalf("the loads are at %v W and %v W, want both running", r.LevelW(), r.Second().LevelW())
			}
			r.SetSurplus(2*p.FloorW - c.short(p))
			r.Run(20 * time.Minute)
			first, second := r.LevelW(), r.Second().LevelW()
			if second != 0 || (first == 0) != c.both {
				t.Errorf("levels %v W and %v W, want the lower-ranked off and the higher off %v", first, second, c.both)
			}
		})
	}
}
