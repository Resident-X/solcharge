package reqscenario_test

import (
	"strings"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// waitsToStop is whether a reason is the floor hold's.
func waitsToStop(reason string) bool {
	return strings.Contains(reason, "waits at its lowest level before it is stopped")
}

// givingWay is a car, ranked first, drawing carW beside a second load drawing
// otherW, settled on surplus that carries both. The car is offered headroom
// above what it draws, which the surplus allows for.
func givingWay(t *testing.T, carW, otherW float64) (*rs.Rig, rs.Params) {
	t.Helper()
	r := rs.New(t, twoLoads(rs.Setup{}))
	p := r.Params()
	r.Cap(carW)
	r.Second().Cap(otherW)
	r.SetSurplus(14000)
	r.Run(20 * time.Minute)
	r.SetSurplus(carW + 440 + otherW + p.ExportMarginW + p.HysteresisW)
	r.Run(30 * time.Minute)
	s := r.Sample().Loads
	if s[0].DrawW != carW || s[1].DrawW < otherW-p.StepW || s[1].DrawW > otherW+p.StepW {
		t.Fatalf("setup: draws %v and %v W, want %v and %v W", s[0].DrawW, s[1].DrawW, carW, otherW)
	}
	return r, p
}

// heard runs the rig for d, a second at a time, and reports whether each load
// was ever told it waits to be stopped, and whether it was ever off.
func heard(r *rs.Rig, d time.Duration) (first, second, firstOff, secondOff bool) {
	for end := r.Elapsed() + d; r.Elapsed() < end; {
		r.Run(time.Second)
		first = first || waitsToStop(r.Reason())
		second = second || waitsToStop(r.Second().Reason())
		firstOff = firstOff || r.LevelW() == 0
		secondOff = secondOff || r.Second().LevelW() == 0
	}
	return first, second, firstOff, secondOff
}

// REQ-FLOOR-HOLD-BOUND-001.C3, REQ-LOSS-BY-CONSTRAINT-001.C1,
// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: surplus sustains a load's
// floor where what a lower-ranked load gives up before it does. The car is
// never held or stopped, and the other load is only turned down.
func TestALoadIsNotHeldWhileALowerRankedLoadGivesWayToIt(t *testing.T) {
	t.Parallel()
	r, _ := givingWay(t, 1630, 4255)
	r.SetSurplus(3885)
	first, second, firstOff, secondOff := heard(r, 15*time.Minute)
	if first || second || firstOff || secondOff {
		t.Errorf("held %v and %v, off %v and %v; want neither held nor stopped (%v and %v W)", first, second, firstOff, secondOff, r.LevelW(), r.Second().LevelW())
	}
	if r.LevelW() < 1630 {
		t.Errorf("the car is at %v W, want it left at what it draws", r.LevelW())
	}
}

// REQ-FLOOR-HOLD-BOUND-001.C2,
// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: the near-miss. A
// lower-ranked load that does not follow gives up nothing, so the car is held
// at its floor and stopped by the hold.
func TestALoadIsHeldWhereTheLowerRankedLoadDoesNotFollow(t *testing.T) {
	t.Parallel()
	r, p := givingWay(t, 1630, 4255)
	r.Second().Ignore(4255)
	r.SetSurplus(3885)
	first, _, firstOff, _ := heard(r, p.FloorHoldTime+5*time.Minute)
	if !first || !firstOff {
		t.Errorf("held %v, stopped %v; want the car held and then stopped (%v W, %q)", first, firstOff, r.LevelW(), r.Reason())
	}
}

// REQ-FLOOR-HOLD-BOUND-001.C2, .C3: the boundary. With both loads at their
// floors, surplus that exactly carries one floor carries the first-ranked
// load: only the other is held and stopped. One watt short it carries neither.
func TestTheLowerRankedFloorCountsExactlyAsFarAsItCovers(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		short float64
		held  bool
	}{{"boundary: exactly covered", 0, false}, {"boundary: one watt short", 1, true}} {
		t.Run(c.name, func(t *testing.T) {
			p := rs.New(t, twoLoads(rs.Setup{})).Params()
			r, _ := givingWay(t, p.FloorW, p.FloorW)
			r.SetSurplus(p.FloorW + p.ExportMarginW - c.short)
			first, second, firstOff, secondOff := heard(r, p.FloorHoldTime+5*time.Minute)
			if !second || !secondOff {
				t.Errorf("the lower-ranked load: held %v, stopped %v; want both", second, secondOff)
			}
			if first != c.held {
				t.Errorf("the first-ranked load held %v, want %v", first, c.held)
			}
			if !c.held && firstOff {
				t.Error("the first-ranked load was stopped")
			}
		})
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: neither of two loads of one
// rank goes before the other, so an equal's floor carries nothing: short of
// both floors, both are held.
func TestAnEqualsFloorDoesNotCarryALoad(t *testing.T) {
	t.Parallel()
	r := rs.New(t, shareSetup(1, 1))
	p := r.Params()
	r.SetSurplus(2*p.FloorW + p.ExportMarginW + 2*p.HysteresisW)
	r.Run(30 * time.Minute)
	if r.LevelW() < p.FloorW || r.Second().LevelW() < p.FloorW {
		t.Fatalf("setup: levels %v and %v W, want both running", r.LevelW(), r.Second().LevelW())
	}
	r.SetSurplus(2*p.FloorW - 400)
	first, second, _, _ := heard(r, p.FloorHoldTime+5*time.Minute)
	if !first || !second {
		t.Errorf("held %v and %v, want both", first, second)
	}
}
