package allocate_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/allocate"
)

var t0 = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

const giveWay = 30 * time.Second

// ev is a continuous load of 1400 W to 7000 W in 100 W steps at the given rank.
func ev(name string, rank int) allocate.Load {
	return allocate.Load{Name: name, Rank: rank, FloorW: 1400, MaxW: 7000, StepW: 100, TakesSpare: true}
}

// hw is an on/off load whose one level, its floor, is 2000 W.
func hw(name string, rank int) allocate.Load {
	return allocate.Load{Name: name, Rank: rank, FloorW: 2000, MaxW: 2000, StepW: 2000, TakesSpare: true}
}

func alloc(poolW float64, loads ...allocate.Load) allocate.Result {
	r, _ := allocate.Allocate(allocate.Config{GiveWay: giveWay}, allocate.State{}, t0, allocate.Pool{W: poolW, OK: true}, loads)
	return r
}

func ceil(t *testing.T, r allocate.Result, i int, want float64) {
	t.Helper()
	if got := r.Grants[i].CeilW; math.Abs(got-want) > 1e-6 {
		t.Errorf("load %d may draw %v W, want %v W", i, got, want)
	}
}

// REQ-GUARANTEED-DRAW-FIRST-001.C1: a forced run is
// fed from the sun before any surplus-only demand, whatever the priorities.
func TestForcedRunTakesSurplusBeforeAHigherRankedSurplusOnlyDemand(t *testing.T) {
	// the surplus-only demand ranks first, the forced run second.
	first := ev("car", 1)
	forced := hw("water", 2)
	forced.GuaranteedW, forced.TakesSpare = 2000, false
	r := alloc(3000, first, forced)
	ceil(t, r, 1, 2000)
	ceil(t, r, 0, 0) // 1000 W is left, below the car's floor
	// Positive: with the forced run's draw covered, 4000 W leaves the car 2000 W.
	r = alloc(4000, first, forced)
	ceil(t, r, 0, 2000)
	// Near-miss and boundary: the car's floor is covered only when the surplus
	// left after the forced run reaches it.
	r = alloc(3399, first, forced)
	ceil(t, r, 0, 0)
	r = alloc(3400, first, forced)
	ceil(t, r, 0, 1400)
	// REQ-GUARANTEED-DRAW-FIRST-001.C3: the waiting demand names that draw.
	if g := alloc(3399, first, forced).Grants[0]; g.Wait != allocate.WaitGuaranteed || !strings.Contains(g.Why, "water") {
		t.Errorf("the waiting demand says %v %q, want it to name the water's guaranteed draw", g.Wait, g.Why)
	}
}

// REQ-SURPLUS-PASSES-ON-001.C1: surplus below a
// higher-ranked demand's floor but covering a lower one's goes to the lower:
// positive below the higher floor, near-miss just above it, boundary at it.
func TestSmallerLoadFillsInBelowTheHigherFloor(t *testing.T) {
	car, heater := ev("car", 1), hw("water", 2)
	car.FloorW = 2500
	r := alloc(1999, car, heater) // below both floors: nothing runs
	ceil(t, r, 0, 0)
	ceil(t, r, 1, 0)
	r = alloc(2400, car, heater) // below the car's floor, over the heater's: the heater runs
	ceil(t, r, 0, 0)
	ceil(t, r, 1, 2000)
	r = alloc(2499, car, heater) // just below the car's floor
	ceil(t, r, 0, 0)
	ceil(t, r, 1, 2000)
	r = alloc(2500, car, heater) // exactly at the car's floor: the higher rank takes it
	ceil(t, r, 0, 2500)
	ceil(t, r, 1, 0)
	car.MaxW = 2500
	r = alloc(4500, car, heater) // the car at its maximum leaves the heater its level
	ceil(t, r, 0, 2500)
	ceil(t, r, 1, 2000)
}

// REQ-SURPLUS-PASSES-ON-001.C2: what a higher-ranked demand cannot take passes
// on: its target reached or idle, at its maximum, held by a protection.
func TestSurplusAHigherDemandCannotTakePassesOn(t *testing.T) {
	car, heater := ev("car", 1), hw("water", 2)
	car.TakesSpare = false // target reached, idle
	r := alloc(5000, car, heater)
	ceil(t, r, 1, 2000)
	// At its maximum: the load takes its maximum and the rest is left.
	car.TakesSpare, car.MaxW = true, 3000
	r = alloc(5000, car, heater)
	ceil(t, r, 0, 3000)
	ceil(t, r, 1, 2000)
	r = alloc(4999, car, heater) // just under the maximum plus the heater's level
	ceil(t, r, 0, 3000)
	ceil(t, r, 1, 0)
	// Held off by a protection: it cannot start, so its share passes on.
	car.MaxW, car.HeldBy = 7000, "is held by its minimum off time"
	r = alloc(5000, car, heater)
	ceil(t, r, 0, 0)
	ceil(t, r, 1, 2000)
}

// REQ-NO-OVERSTATED-SURPLUS-001.C1, REQ-UNCOMMANDED-DRAW-001.C2: a load that
// cannot take surplus but draws is counted at its measured draw, never its
// command, and shrinks what the others share.
func TestLoadDrawingOnItsOwnShrinksThePoolByItsMeasuredDraw(t *testing.T) {
	car, heater := ev("car", 1), hw("water", 2)
	car.TakesSpare, car.CmdW = false, 2000
	for _, c := range []struct{ drawW, wantW float64 }{{1200, 2000}, {2800, 2000}} {
		car.DrawW = c.drawW
		r := alloc(4800, car, heater)
		// 4800 less the measured draw leaves 3600 or 2000 W: the heater fits both.
		ceil(t, r, 1, c.wantW)
	}
	car.DrawW = 2800
	ceil(t, alloc(4799, car, heater), 1, 0) // 4799 - 2800 = 1999 W: just under the heater's level
	car.DrawW = 1200
	ceil(t, alloc(3200, car, heater), 1, 2000) // the pool minus the measured 1200 W is exactly 2000 W
	ceil(t, alloc(3199, car, heater), 1, 0)
}

// REQ-NO-OVERSTATED-SURPLUS-001.C4: a pool whose site reading has not been
// paired with every load's measurement starts and raises nothing, and no load
// gives way on it.
func TestUnpairedPoolHoldsEveryLoadAtItsCommand(t *testing.T) {
	car, heater := ev("car", 1), hw("water", 2)
	car.CmdW, car.DrawW = 3000, 3000
	r, _ := allocate.Allocate(allocate.Config{GiveWay: giveWay}, allocate.State{}, t0, allocate.Pool{W: 9000}, []allocate.Load{car, heater})
	ceil(t, r, 0, 3000)
	ceil(t, r, 1, 0)
	if r.Grants[1].Wait != allocate.WaitAwaiting {
		t.Errorf("the load waits for %v, want the awaited measurement", r.Grants[1].Wait)
	}
}

// REQ-GUARANTEED-DRAW-FIRST-001.C4: loads holding
// one rank split spare surplus equally, or by weight, within the load's step;
// a share a member cannot use goes to the others.
func TestShareGroupSplitsSpareSurplusByWeight(t *testing.T) {
	a, b := ev("a", 1), ev("b", 1)
	r := alloc(4000, a, b) // positive: covers both floors, equal split
	ceil(t, r, 0, 2000)
	ceil(t, r, 1, 2000)
	a.Weight, b.Weight = 3, 1
	r = alloc(4000, a, b)
	ceil(t, r, 0, 4000) // b's 1000 W share is below its floor: it does not start, and a takes it
	ceil(t, r, 1, 0)
	r = alloc(5600, a, b) // both floors covered: split three to one
	ceil(t, r, 0, 4200)
	ceil(t, r, 1, 1400)
	// Boundary: exactly both floors, equal weights.
	a.Weight, b.Weight = 0, 0
	r = alloc(2800, a, b)
	ceil(t, r, 0, 1400)
	ceil(t, r, 1, 1400)
	// A share one member cannot use goes to the other: a is at its maximum.
	a.MaxW = 2000
	r = alloc(6000, a, b)
	ceil(t, r, 0, 2000)
	ceil(t, r, 1, 4000)
	// Weights never change guaranteed draw.
	a.MaxW, a.GuaranteedW, a.Weight, b.Weight = 7000, 1500, 1, 9
	r = alloc(1500, a, b)
	ceil(t, r, 0, 1500)
}

// REQ-START-SUSTAINED-001.C3: a load starts only
// where the surplus sustains its floor alongside those running, and neither is
// stopped and started in turn: near-miss covering one floor and less than the
// other's, boundary exactly both floors.
func TestSharingARankDoesNotRotateLoads(t *testing.T) {
	a, b := ev("a", 1), ev("b", 1)
	a.CmdW, a.DrawW = 1400, 1400
	// One floor plus less than the other's: the running load keeps it and the
	// idle one does not start.
	r := alloc(2799, a, b)
	ceil(t, r, 0, 2799-2799%100)
	ceil(t, r, 1, 0)
	// Exactly both floors: it starts alongside.
	r = alloc(2800, a, b)
	ceil(t, r, 0, 1400)
	ceil(t, r, 1, 1400)
	// The same near-miss with the roles swapped does not rotate them.
	a.CmdW, a.DrawW, b.CmdW, b.DrawW = 0, 0, 1400, 1400
	r = alloc(2799, a, b)
	ceil(t, r, 0, 0)
	ceil(t, r, 1, 2700)
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a start or raise goes ahead
// one load a step, guaranteed draws first and then by rank.
func TestRaiseOrderIsGuaranteedDrawThenRank(t *testing.T) {
	a, b, c := ev("a", 1), ev("b", 2), ev("c", 3)
	c.GuaranteedW = 1500
	r := alloc(0, a, b, c)
	want := []int{2, 0, 1}
	for i, w := range want {
		if r.RaiseOrder[i] != w {
			t.Fatalf("raise order %v, want %v", r.RaiseOrder, want)
		}
	}
	c.CmdW = 1500 // its guaranteed draw is reached: it ranks as the rest do
	if r = alloc(0, a, b, c); r.RaiseOrder[0] != 0 {
		t.Errorf("raise order %v, want rank order once guaranteed draws are reached", r.RaiseOrder)
	}
}

// REQ-GIVE-WAY-001.C2: surplus that has not persisted for the configured time
// makes no load give way: positive just over the time, near-miss just under,
// boundary exactly at it; a dip in between starts it again.
func TestGiveWayNeedsTheSurplusToPersist(t *testing.T) {
	hi, lo := ev("hi", 1), ev("lo", 2)
	lo.CmdW, lo.DrawW = 1400, 1400
	cfg := allocate.Config{GiveWay: giveWay}
	var st allocate.State
	step := func(at time.Time, poolW float64) allocate.Result {
		var r allocate.Result
		r, st = allocate.Allocate(cfg, st, at, allocate.Pool{W: poolW, OK: true}, []allocate.Load{hi, lo})
		return r
	}
	// Until it persists the lower load absorbs the rise (it may take the whole 2000 W
	// spare, not be frozen at its 1400 W): DEC-CONTINUOUS-LOADS-ABSORB-TRANSIENTS.
	r := step(t0, 2000) // the higher demand now has its floor covered by the lower load's surplus
	ceil(t, r, 1, 2000)
	if r.Grants[0].Wait != allocate.WaitGiveWay || !strings.Contains(r.Grants[0].Why, "lo") {
		t.Errorf("the higher demand says %v %q, want it to name the load that gives way", r.Grants[0].Wait, r.Grants[0].Why)
	}
	ceil(t, step(t0.Add(giveWay-time.Second), 2000), 1, 2000) // near-miss: just under the time
	ceil(t, step(t0.Add(giveWay), 2000), 1, 0)                // boundary: exactly the time
	// A dip below the higher floor ends the pending give-way: the timer starts again.
	step(t0.Add(giveWay+time.Second), 1000)
	ceil(t, step(t0.Add(giveWay+2*time.Second), 2000), 1, 2000)
	ceil(t, step(t0.Add(2*giveWay+2*time.Second), 2000), 1, 0)
}

// REQ-GIVE-WAY-001.C1: a lower-ranked load a protection holds is still named
// as what the higher-ranked demand waits for, and the demand waits.
func TestHigherDemandNamesTheProtectionThatHoldsTheLowerLoad(t *testing.T) {
	hi, lo := ev("hi", 1), hw("water", 2)
	lo.CmdW, lo.DrawW, lo.HeldBy = 2000, 2000, "is held by its minimum on time, which has to pass before it is stopped, until 12:10:00 UTC on 1 Jun"
	cfg := allocate.Config{GiveWay: 0}
	r, _ := allocate.Allocate(cfg, allocate.State{}, t0, allocate.Pool{W: 2000, OK: true}, []allocate.Load{hi, lo})
	if g := r.Grants[0]; g.Wait != allocate.WaitGiveWay || !strings.Contains(g.Why, "minimum on time") {
		t.Errorf("the waiting demand says %v %q, want the minimum on time named", g.Wait, g.Why)
	}
}

// REQ-GIVE-WAY-001: a load above its ceiling gives
// way only for a higher-ranked demand that wants more; otherwise its own
// control judges it.
func TestNoGiveWayWhenNothingAboveWantsTheSurplus(t *testing.T) {
	hi, lo := ev("hi", 1), ev("lo", 2)
	hi.TakesSpare = false
	lo.CmdW, lo.DrawW = 3000, 3000
	r := alloc(1500, hi, lo)
	ceil(t, r, 1, 3000)
}

// REQ-CAP-REDUCTION-001.C3: surplus-drawn power is
// reduced before guaranteed draw, and within each the lowest-ranked demand's
// load first. The lowest-ranked load is not the largest.
func TestReductionsFollowRank(t *testing.T) {
	reduce := func(r allocate.Result) []bool {
		var out []bool
		for _, g := range r.Grants {
			out = append(out, g.Reduce)
		}
		return out
	}
	big, mid, small := ev("big", 1), ev("mid", 2), ev("small", 3)
	big.CmdW, mid.CmdW, small.CmdW = 6000, 3000, 1800
	// Surplus-drawn power above floors: the lowest rank, not the largest, first.
	got := reduce(alloc(0, big, mid, small))
	if got[0] || got[1] || !got[2] {
		t.Errorf("reducible now %v, want only the lowest-ranked load", got)
	}
	// Once it is at its floor with nothing above, the next rank above is next.
	small.CmdW = 1400
	small.GuaranteedW = 1400 // its guaranteed draw is all it draws
	got = reduce(alloc(0, big, mid, small))
	if got[0] || !got[1] || got[2] {
		t.Errorf("reducible now %v, want the middle load: guaranteed draw is reduced last", got)
	}
	// Surplus-drawn and guaranteed draw both exist: surplus-drawn goes first
	// even in a higher-ranked load.
	mid.CmdW, mid.GuaranteedW = 1400, 1400
	big.CmdW = 3000
	got = reduce(alloc(0, big, mid, small))
	if !got[0] || got[1] || got[2] {
		t.Errorf("reducible now %v, want the surplus-drawn load before any guaranteed draw", got)
	}
}

// REQ-ENTITLEMENT-OWN-LOAD-001.C1: while one load draws on its grid allowance,
// a surplus-only load is offered no part of it, used or not.
func TestAllowanceIsNotBorrowedBySurplusOnlyLoad(t *testing.T) {
	owner, other := ev("owner", 2), ev("other", 1)
	owner.GuaranteedW = 1500
	owner.CmdW, owner.DrawW = 1500, 1500
	r := alloc(0, other, owner) // no surplus at all: the allowance is import
	ceil(t, r, 0, 0)
	ceil(t, r, 1, 1500)
	// Unused: the owner has not started; the allowance is still not offered.
	owner.CmdW, owner.DrawW = 0, 0
	r = alloc(1399, other, owner)
	ceil(t, r, 0, 0)
	// With 1500 W of surplus, the owner's guaranteed draw takes it first, even
	// at the lower rank.
	r = alloc(1500, other, owner)
	ceil(t, r, 0, 0)
	ceil(t, r, 1, 1500)
}

// REQ-CAP-REDUCTION-001.C2, REQ-CAP-REDUCTION-001.C3,
// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a reduction waits only for a
// load that can be lowered now. Whichever tier the lowest-ranked load's draw
// falls in (surplus-drawn above its floor, surplus-drawn at its floor,
// guaranteed draw), a load that cannot be reduced is not the one waited for, and
// the next reducible rank above reduces; the decision is the same on every
// repeat of the same loads.
func TestReductionNeverWaitsForALoadThatCannotBeReduced(t *testing.T) {
	reduce := func(loads ...allocate.Load) []bool {
		r1 := alloc(0, loads...)
		r2 := alloc(0, loads...)
		var out []bool
		for i, g := range r1.Grants {
			if g.Reduce != r2.Grants[i].Reduce {
				t.Errorf("a repeat on the same loads changes load %d's reduction", i)
			}
			out = append(out, g.Reduce)
		}
		return out
	}
	for _, c := range []struct {
		name string
		tier func(*allocate.Load)
	}{
		{"surplus-drawn above its floor", func(l *allocate.Load) { l.CmdW = 3000 }},
		{"surplus-drawn at its floor", func(l *allocate.Load) { l.CmdW = 1400 }},
		{"guaranteed draw", func(l *allocate.Load) { l.CmdW, l.GuaranteedW = 1400, 1400 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			high, low := ev("high", 1), ev("low", 2)
			c.tier(&high)
			c.tier(&low)
			if got := reduce(high, low); got[0] || !got[1] {
				t.Errorf("both reducible: %v, want only the lowest-ranked load", got)
			}
			low.CannotReduce = true // lost, unavailable or faulted, at its last command
			if got := reduce(high, low); !got[0] {
				t.Errorf("the lowest-ranked load cannot be reduced: %v, want the higher rank to reduce", got)
			}
		})
	}
	// Nothing that draws can be reduced: nobody waits.
	high, low := ev("high", 1), ev("low", 2)
	high.CmdW, low.CmdW = 3000, 3000
	high.CannotReduce, low.CannotReduce = true, true
	if got := reduce(high, low); !got[0] || !got[1] {
		t.Errorf("no load can be reduced: %v, want none waited for", got)
	}
}

// REQ-CAP-REDUCTION-001.C3: near-miss and boundary of a protection hold. The
// lowest-ranked load held at its floor cannot be lowered, so the rank above
// reduces; one watt above its floor it can be, and it is the one waited for.
func TestReductionWaitsForAHeldLoadOnlyAboveItsFloor(t *testing.T) {
	high, low := ev("high", 1), ev("low", 2)
	high.CmdW = 3000
	low.HeldBy = "is held by a protection"
	low.CmdW = low.FloorW
	if r := alloc(0, high, low); !r.Grants[0].Reduce || r.Grants[1].Reduce {
		t.Errorf("held at its floor: reduce %v %v, want the higher rank", r.Grants[0].Reduce, r.Grants[1].Reduce)
	}
	low.CmdW = low.FloorW + 1
	if r := alloc(0, high, low); r.Grants[0].Reduce || !r.Grants[1].Reduce {
		t.Errorf("held one watt above its floor: reduce %v %v, want the lowest rank", r.Grants[0].Reduce, r.Grants[1].Reduce)
	}
}

// REQ-GIVE-WAY-001.C1: a load that cannot be lowered now (lost, unavailable or
// faulted) cannot give way, so no demand is told to wait for it; the same
// load, reducible, is named.
func TestNoDemandWaitsForALoadThatCannotGiveWay(t *testing.T) {
	for _, cannot := range []bool{false, true} {
		hi, lo := ev("hi", 1), hw("water", 2)
		lo.CmdW, lo.DrawW, lo.CannotReduce = 2000, 2000, cannot
		r, _ := allocate.Allocate(allocate.Config{GiveWay: 0}, allocate.State{}, t0, allocate.Pool{W: 2000, OK: true}, []allocate.Load{hi, lo})
		g := r.Grants[0]
		named := g.Wait == allocate.WaitGiveWay && strings.Contains(g.Why, "water")
		if named == cannot {
			t.Errorf("cannot give way %v: the demand says %v %q", cannot, g.Wait, g.Why)
		}
	}
}

// DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST: an urgent demand takes surplus ahead
// of every non-urgent demand on either load, a higher-ranked one included, and
// among urgent demands by rank; the raise goes to it first. Near-miss: the
// same demands with none urgent are served by rank alone.
func TestUrgentDemandsTakeSurplusAheadOfEveryNonUrgentDemand(t *testing.T) {
	car, water := ev("car", 1), hw("water", 2)
	car.GuaranteedW = 0
	water.GuaranteedW, water.TakesSpare = 2000, false // urgent: its guaranteed draw is its ceiling
	water.Urgent = true
	// 3000 W of surplus: the urgent water takes its 2000 W first; the higher-ranked
	// car is left 1000 W, below its floor.
	r := alloc(3000, car, water)
	ceil(t, r, 1, 2000)
	ceil(t, r, 0, 0)
	if got := r.RaiseOrder; len(got) != 2 || got[0] != 1 {
		t.Errorf("the raise order %v, want the urgent demand's load first", got)
	}
	// Near-miss: not urgent, and not guaranteed, the car's rank wins the same surplus.
	water.Urgent, water.GuaranteedW, water.TakesSpare = false, 0, true
	r = alloc(3000, car, water)
	ceil(t, r, 0, 3000)
	ceil(t, r, 1, 0)
	// Among urgent demands, rank decides: both guaranteed their ceiling, the
	// surplus covers only the higher-ranked one's.
	car.Urgent, car.GuaranteedW, car.TakesSpare = true, 3000, false
	water.Urgent, water.GuaranteedW, water.TakesSpare = true, 2000, false
	r = alloc(3500, water, car) // listed with water first, ranked second
	if r.Grants[1].CeilW != 3000 || r.Grants[0].CeilW != 2000 {
		t.Errorf("grants %+v", r.Grants)
	}
	if got := r.RaiseOrder; got[0] != 1 {
		t.Errorf("raise order %v, want the higher-ranked urgent demand first", got)
	}
	among := r
	// A higher-ranked guaranteed draw that is not urgent (a minimum-power
	// allowance) is fed from the surplus after an urgent one that ranks below it.
	minimum, urgentWater := ev("car", 1), hw("water", 2)
	minimum.GuaranteedW, minimum.TakesSpare = 3000, false
	urgentWater.GuaranteedW, urgentWater.TakesSpare, urgentWater.Urgent = 2000, false, true
	r = alloc(2500, minimum, urgentWater)
	if r.Grants[1].CeilW != 2000 || r.Grants[0].CeilW != 3000 {
		t.Errorf("grants %+v", r.Grants)
	}
	if got := r.RaiseOrder; got[0] != 1 {
		t.Errorf("raise order %v, want the urgent demand's load first", got)
	}
	// Without urgency the higher rank claims it first, and the water waits.
	urgentWater.Urgent = false
	r = alloc(2500, minimum, urgentWater)
	if r.Grants[0].CeilW != 3000 || firstRaised(r, 1) {
		t.Errorf("not urgent: grants %+v, raise order %v, want the higher rank first", r.Grants, r.RaiseOrder)
	}
	// The grant keeps the demand's own rank, for the ledger's attribution.
	if among.Grants[1].Rank != 1 || among.Grants[0].Rank != 2 {
		t.Errorf("ranks in the grants %d, %d, want the demands' own, 2 and 1", among.Grants[0].Rank, among.Grants[1].Rank)
	}
}

// firstRaised is whether the second load is first in the raise order.
func firstRaised(r allocate.Result, i int) bool { return r.RaiseOrder[0] == i }

// settled is the allocation once the surplus has persisted for the give-way time.
func settled(poolW float64, loads ...allocate.Load) allocate.Result {
	_, st := allocate.Allocate(allocate.Config{GiveWay: giveWay}, allocate.State{}, t0, allocate.Pool{W: poolW, OK: true}, loads)
	r, _ := allocate.Allocate(allocate.Config{GiveWay: giveWay}, st, t0.Add(giveWay), allocate.Pool{W: poolW, OK: true}, loads)
	return r
}

// starter is an off load of rank 1 whose own start rule needs 2100 W (floor 2000
// W, a 100 W export margin), with a lower-ranked ev running at 3000 W.
func starter(rank int) allocate.Load {
	l := hw("water", rank)
	l.StartNeedW = 2100
	return l
}

func runningEv(rank int) allocate.Load {
	l := ev("car", rank)
	l.CmdW, l.DrawW = 3000, 3000
	return l
}

// OBL-OBJECTIVE-001.C5, REQ-SURPLUS-PASSES-ON-001.C2: a lone off load is reserved
// the surplus its start rule needs, all or none. Positive: at the need the car
// below is left the rest; near-miss: one watt short reserves nothing; boundary:
// the need itself is reserved.
func TestOffLoadIsReservedItsStartNeedWholeOrNothing(t *testing.T) {
	ceil(t, settled(3700, starter(1), runningEv(2)), 1, 1600)
	ceil(t, settled(2100, starter(1), runningEv(2)), 1, 0)    // the car is left nothing: the need takes it all
	ceil(t, settled(2099, starter(1), runningEv(2)), 1, 3000) // nothing reserved: the car is not lowered
}

// REQ-SURPLUS-PASSES-ON-001.C2, REQ-START-SUSTAINED-001.C3: only a rank of one is
// reserved a start need; members of a group start on their own start need, the
// first on its floor with the export margin, each further one off adding its
// floor, the margin counted once. Boundary: at both floors and the margin both
// start; near-miss: one watt short starts only the first and the rest passes on
// to the lower rank; at the first's need alone only it starts.
func TestShareGroupStartsMembersOnTheirStartNeedStackedInOrder(t *testing.T) {
	a, b := starter(1), starter(1)
	a.Name, b.Name = "a", "b"
	a.Group, b.Group, a.Weight, b.Weight = "g", "g", 1, 1
	r := settled(4100, a, b, runningEv(2)) // 2*floor and the margin once: both start
	ceil(t, r, 0, 2000)
	ceil(t, r, 1, 2000)
	ceil(t, r, 2, 0)
	r = settled(4099, a, b, runningEv(2)) // 1 W short: only the first starts, the rest passes on
	ceil(t, r, 0, 2000)
	ceil(t, r, 1, 0)
	ceil(t, r, 2, 2000)
	r = settled(2100, a, b, runningEv(2)) // exactly the first's need: it alone starts
	ceil(t, r, 0, 2000)
	ceil(t, r, 1, 0)
	r = settled(2099, a, b, runningEv(2)) // short of it: neither starts, nothing is reserved
	ceil(t, r, 0, 0)
	ceil(t, r, 1, 0)
	ceil(t, r, 2, 3000)
	// A group with one member held by a protection is a rank of one: counted after the filter.
	b.HeldBy = "minimum off time"
	ceil(t, settled(3700, a, b, runningEv(2)), 2, 1600)
	ceil(t, settled(2099, a, b, runningEv(2)), 2, 3000)
}

// REQ-START-SUSTAINED-001.C3: a load starts "alongside those already running":
// in a group with one member running and one off, the off member starts on its
// own start need beside the running member's floor. Near-miss: one watt short
// of the floor and need together leaves it off and the running member alone;
// boundary: exactly that starts it; positive: a step over starts it.
func TestShareGroupMemberStartsBesideARunningMemberOnItsStartNeed(t *testing.T) {
	run, off := hw("a", 1), starter(1)
	run.CmdW, run.DrawW = 2000, 2000
	run.Group, off.Group, run.Weight, off.Weight = "g", "g", 1, 1
	off.Name = "b"
	r := settled(4099, run, off) // 1 W short of the running floor plus the start need
	ceil(t, r, 0, 2000)
	ceil(t, r, 1, 0)
	r = settled(4100, run, off) // exactly
	ceil(t, r, 0, 2000)
	ceil(t, r, 1, 2000)
	r = settled(4200, run, off) // a step over
	ceil(t, r, 0, 2000)
	ceil(t, r, 1, 2000)
}

// REQ-START-SUSTAINED-001.C3, DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS:
// members of a group start in order, so an earlier member that cannot start
// holds every later one off, even a later one that is cheaper and would fit.
// Near-miss: a surplus covering only the cheaper second member starts neither;
// boundary: exactly the first's need starts the first alone; positive: both
// needs stacked start both.
func TestShareGroupMemberThatCannotStartHoldsLaterCheaperMembersOff(t *testing.T) {
	a, b := starter(1), starter(1) // floor 2000 W, need 2100 W
	b.Name, b.FloorW, b.MaxW, b.StepW, b.StartNeedW = "b", 1000, 1000, 1000, 1100
	a.Group, b.Group, a.Weight, b.Weight = "g", "g", 1, 1
	r := settled(1500, a, b) // covers b's need alone, not a's: a first, so b waits
	ceil(t, r, 0, 0)
	ceil(t, r, 1, 0)
	r = settled(2100, a, b) // exactly a's need: a alone
	ceil(t, r, 0, 2000)
	ceil(t, r, 1, 0)
	r = settled(3100, a, b) // both floors with the margin once
	ceil(t, r, 0, 2000)
	ceil(t, r, 1, 1000)
}

// REQ-GIVE-WAY-001.C2, OBL-SAFETY-001: a load a protection holds off reserves
// nothing, even with a give-way time of zero: the lower command is never
// lowered for it.
func TestProtectionHeldLoadReservesNothingWithNoGiveWayTime(t *testing.T) {
	h := starter(1)
	h.HeldBy = "minimum off time"
	r, _ := allocate.Allocate(allocate.Config{}, allocate.State{}, t0, allocate.Pool{W: 3700, OK: true}, []allocate.Load{h, runningEv(2)})
	ceil(t, r, 1, 3700) // not lowered below its command
	// Unheld, the same surplus lowers it at once.
	r, _ = allocate.Allocate(allocate.Config{}, allocate.State{}, t0, allocate.Pool{W: 3700, OK: true}, []allocate.Load{starter(1), runningEv(2)})
	ceil(t, r, 1, 1600)
}

// OBL-SAFETY-001, REQ-GIVE-WAY-001.C2: with the surplus unknown (pool not OK)
// nothing is reserved for an off load and the car's ceiling stays its command.
func TestUnavailablePoolReservesNothingForAnOffLoad(t *testing.T) {
	cfg := allocate.Config{GiveWay: giveWay}
	loads := []allocate.Load{starter(1), runningEv(2)}
	_, st := allocate.Allocate(cfg, allocate.State{}, t0, allocate.Pool{W: 3700, OK: false}, loads)
	r, _ := allocate.Allocate(cfg, st, t0.Add(giveWay), allocate.Pool{W: 3700, OK: false}, loads)
	ceil(t, r, 1, 3000)
}

// OBL-SAFETY-001, REQ-GIVE-WAY-001.C2: an off load that cannot take surplus and
// cannot be reduced (unavailable, lost link) reserves nothing, so the surplus
// passes to the load below.
func TestUnavailableOffLoadReservesNothing(t *testing.T) {
	h := starter(1)
	h.TakesSpare, h.CannotReduce = false, true
	r := settled(3700, h, runningEv(2))
	if got := r.Grants[1].CeilW; got < 3700-1e-6 {
		t.Errorf("the car may draw %v W, want the whole 3700 W passed on", got)
	}
}

// REQ-UNCOMMANDED-DRAW-001.C2, REQ-SURPLUS-PASSES-ON-001.C2: a running load
// with a reserve bound is reserved no more than it, the rest of the surplus
// passing to the next rank; the bound never takes it under its floor or its
// guaranteed draw, and an unbounded load keeps the room up to its maximum.
func TestARunningLoadsReserveBoundsItsShareOfSurplus(t *testing.T) {
	first := ev("car", 1)
	first.CmdW, first.DrawW = 5000, 2000
	second := ev("heater", 2)
	// The bound comes with the load's command already capped to it, as the
	// control loop gives it.
	// Unbounded: the car keeps the whole 5000 W pool and the heater is held.
	r := alloc(5000, first, second)
	ceil(t, r, 0, 5000)
	ceil(t, r, 1, 0)
	// Bounded to 2100 W: the car is reserved that, the heater is offered the rest.
	first.ReserveW, first.CmdW = 2100, 2100
	r = alloc(5000, first, second)
	ceil(t, r, 0, 2100)
	ceil(t, r, 1, 2900)
	// Boundary: the rest only just under the heater's floor leaves it held.
	r = alloc(3499, first, second)
	ceil(t, r, 1, 0)
	r = alloc(3500, first, second)
	ceil(t, r, 1, 1400)
	// A bound under the floor keeps the floor.
	first.ReserveW, first.CmdW = 1000, 1400
	r = alloc(5000, first, second)
	ceil(t, r, 0, 1400)
	// A guaranteed draw above the bound is kept.
	first.ReserveW, first.GuaranteedW, first.CmdW = 1500, 2000, 2000
	r = alloc(5000, first, second)
	ceil(t, r, 0, 2000)
	// The bound is for a running load only: an off load keeps its room.
	off := ev("car", 1)
	off.ReserveW = 1500
	r = alloc(5000, off, second)
	ceil(t, r, 0, 5000)
}

// DEC-CONTINUOUS-LOADS-ABSORB-TRANSIENTS, REQ-GIVE-WAY-001.C2: while a higher-ranked
// demand waits and the rise has not persisted, the lower-ranked continuous load
// takes the rise and is not held for the higher-ranked demand.
func TestLowerRankedLoadAbsorbsARiseThatHasNotPersisted(t *testing.T) {
	hi, lo := ev("hi", 1), ev("lo", 2)
	lo.CmdW, lo.DrawW = 1400, 1400
	cfg := allocate.Config{GiveWay: giveWay}
	pool := allocate.Pool{W: 3000, OK: true}
	loads := []allocate.Load{hi, lo}
	r, st := allocate.Allocate(cfg, allocate.State{}, t0, pool, loads)
	ceil(t, r, 1, 3000) // positive: it rises above its 1400 W
	if g := r.Grants[1]; strings.Contains(g.Why, "hi") || g.Wait == allocate.WaitPriority {
		t.Errorf("the absorbing load says %v %q, want it not held for the higher-ranked demand", g.Wait, g.Why)
	}
	if g := r.Grants[0]; g.Wait != allocate.WaitGiveWay || !strings.Contains(g.Why, "once the surplus has lasted") {
		t.Errorf("the waiting demand says %v %q, want its give-way wait kept", g.Wait, g.Why)
	}
	// Invariant 1: never above the surplus spare for it, whatever the rise.
	for _, w := range []float64{1500, 2000, 2500, 3000, 6000, 9000} {
		r, _ = allocate.Allocate(cfg, allocate.State{}, t0, allocate.Pool{W: w, OK: true}, loads)
		if got := r.Grants[1].CeilW; got > w+1e-6 {
			t.Errorf("pool %v W: absorbing load may draw %v W, above the spare surplus", w, got)
		}
	}
	// A higher-ranked load that already draws is house load to the absorber: no import.
	run := hi
	run.CmdW, run.DrawW = 2000, 2000
	r, _ = allocate.Allocate(cfg, allocate.State{}, t0, allocate.Pool{W: 3400, OK: true}, []allocate.Load{run, lo})
	if got := r.Grants[1].CeilW; got > 3400-2000+1e-6 {
		t.Errorf("absorbing load may draw %v W with 2000 W of it already drawn above", got)
	}
	// Boundary and near-miss at the give-way time; the clock is not reset by absorbing.
	r, _ = allocate.Allocate(cfg, st, t0.Add(giveWay-time.Second), pool, loads)
	ceil(t, r, 1, 3000)
	r, _ = allocate.Allocate(cfg, st, t0.Add(giveWay), pool, loads)
	if got := r.Grants[1].CeilW; got >= 1400 {
		t.Errorf("at the give-way time the load may draw %v W, want it lowered below its 1400 W", got)
	}
}

// DEC-CONTINUOUS-LOADS-ABSORB-TRANSIENTS:
// Invariant 3: on unchanged readings the absorbing load's grant does not flip.
func TestAbsorbingLoadIsAFixedPointOnUnchangedReadings(t *testing.T) {
	hi, lo := ev("hi", 1), ev("lo", 2)
	lo.CmdW, lo.DrawW = 1400, 1400
	cfg := allocate.Config{GiveWay: giveWay}
	var st allocate.State
	var first float64
	for k := 0; k < 5; k++ {
		var r allocate.Result
		r, st = allocate.Allocate(cfg, st, t0.Add(time.Duration(k)*time.Second), allocate.Pool{W: 3000, OK: true}, []allocate.Load{hi, lo})
		if k == 0 {
			first = r.Grants[1].CeilW
		} else if r.Grants[1].CeilW != first {
			t.Fatalf("decision %d: ceiling %v W, was %v W on the same readings", k, r.Grants[1].CeilW, first)
		}
	}
}

// DEC-CONTINUOUS-LOADS-ABSORB-TRANSIENTS:
// Invariant 4: a load that cannot be lowered, or no higher-ranked demand to wait
// for, is as before.
func TestAbsorbingDoesNotChangeALoadWithNothingWaitingOrThatCannotReduce(t *testing.T) {
	cfg := allocate.Config{GiveWay: giveWay}
	hi, lo := ev("hi", 1), ev("lo", 2)
	lo.CmdW, lo.DrawW = 3000, 3000
	hi.TakesSpare = false // no unmet demand: nothing waits
	r, _ := allocate.Allocate(cfg, allocate.State{}, t0, allocate.Pool{W: 3000, OK: true}, []allocate.Load{hi, lo})
	ceil(t, r, 1, 3000)
	hi.TakesSpare = true
	lo.CmdW, lo.DrawW, lo.CannotReduce = 1400, 1400, true
	r, _ = allocate.Allocate(cfg, allocate.State{}, t0, allocate.Pool{W: 3000, OK: true}, []allocate.Load{hi, lo})
	if r.Grants[1].Wait == allocate.WaitGiveWay {
		t.Errorf("a load that cannot be lowered is waited for: %q", r.Grants[1].Why)
	}
}

// DEC-CONTINUOUS-LOADS-ABSORB-TRANSIENTS: with several lower-ranked loads behind one
// waiting off load, what they may draw together never exceeds the spare surplus.
func TestLowerRankedAbsorbersTogetherNeverExceedTheSpareSurplus(t *testing.T) {
	cfg := allocate.Config{GiveWay: giveWay}
	for _, group := range []bool{false, true} {
		hi, a, b := ev("hi", 1), ev("a", 2), ev("b", 3)
		if group {
			a.Group, b.Group, a.Weight, b.Weight = "g", "g", 1, 1
			b.Rank = 2
		}
		a.CmdW, a.DrawW, b.CmdW, b.DrawW = 1400, 1400, 1400, 1400
		for _, w := range []float64{2800, 3000, 4000, 5600, 6000, 9000, 14000} {
			r, _ := allocate.Allocate(cfg, allocate.State{}, t0, allocate.Pool{W: w, OK: true}, []allocate.Load{hi, a, b})
			sum := r.Grants[1].CeilW + r.Grants[2].CeilW
			if sum > w+1e-6 {
				t.Errorf("group %v pool %v W: absorbers may draw %v W together, above the spare surplus", group, w, sum)
			}
			// Positive: a rise above what they draw is taken up, not held back.
			if held := a.CmdW + b.CmdW; w > held && sum <= held {
				t.Errorf("group %v pool %v W: absorbers may draw %v W together, want the rise above their %v W taken up", group, w, sum, held)
			}
		}
	}
}

// DEC-CONTINUOUS-LOADS-ABSORB-TRANSIENTS:
// A higher-ranked load that runs takes a rise itself: with its draw stale or
// unmeasured (command above zero, draw zero) the lower load keeps its level and
// takes nothing twice.
func TestAHigherRankedRunningLoadWithAnUnmeasuredDrawLetsTheLowerKeepItsLevel(t *testing.T) {
	hi, lo := ev("hi", 1), ev("lo", 2)
	hi.CmdW, hi.DrawW = 2000, 0
	lo.CmdW, lo.DrawW = 1400, 1400
	r, _ := allocate.Allocate(allocate.Config{GiveWay: giveWay}, allocate.State{}, t0, allocate.Pool{W: 6000, OK: true}, []allocate.Load{hi, lo})
	ceil(t, r, 1, 1400)
}

// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY, REQ-GIVE-WAY-001.C2: a
// give-way is never judged from a pool whose site measurement was taken while a
// load was mid-change, pending or given way; with a clean pool it lowers the
// load to what the surplus leaves, never to nothing while the surplus covers the
// higher-ranked need and the floor.
func TestAGiveWayIsNotJudgedFromAMidChangePool(t *testing.T) {
	hi, lo := ev("hi", 1), ev("lo", 2)
	hi.MaxW = 1400
	lo.CmdW, lo.DrawW = 2800, 2800
	cfg := allocate.Config{GiveWay: giveWay}
	for _, at := range []time.Duration{0, giveWay} {
		st := allocate.State{Since: map[string]time.Time{"lo": t0}}
		mid, _ := allocate.Allocate(cfg, st, t0.Add(at), allocate.Pool{W: 3100, OK: true, MidChange: true}, []allocate.Load{hi, lo})
		ceil(t, mid, 1, 2800) // near-miss: mid-change keeps the level
		clean, _ := allocate.Allocate(cfg, st, t0.Add(at), allocate.Pool{W: 3100, OK: true}, []allocate.Load{hi, lo})
		if at == giveWay {
			if g := clean.Grants[1].CeilW; g < lo.FloorW || g >= 2800 {
				t.Errorf("clean pool: the load may draw %v W, want it lowered to what the surplus leaves, above its floor", g)
			}
		}
	}
}

// DEC-SATISFIED-LOAD-HOLDS-MINIMUM-OFFER-AND-PASSES-SPARE-DOWN: a satisfied
// continuous load that is offered power is granted its floor, never more, at
// whatever rank, and its floor is not counted against the spare it passes
// down; a higher-ranked load that wants to rise never takes it below the floor.
func TestSatisfiedLoadIsGrantedItsFloorAndPassesItsSpareDown(t *testing.T) {
	car := ev("car", 2)
	car.CmdW, car.Satisfied, car.TakesSpare = 5000, true, false
	van := ev("van", 1)
	van.CmdW, van.DrawW = 3000, 3000
	// Positive: the higher-ranked van takes the whole pool, which the car's
	// floor does not reduce, and the car is granted its floor and no give-way wait.
	r := alloc(7000, van, car)
	ceil(t, r, 0, 7000)
	ceil(t, r, 1, 1400)
	if r.Grants[1].Wait != allocate.WaitNone {
		t.Errorf("the satisfied car waits for %v, want it held at its floor with no wait", r.Grants[1].Wait)
	}
	// Even after the give-way time a higher-ranked load that wants more
	// never lowers the satisfied one below its floor (positive), where a load
	// that is not satisfied gives way and is withdrawn (near-miss).
	since := allocate.State{Since: map[string]time.Time{"car": t0.Add(-time.Hour)}}
	pool := allocate.Pool{W: 7000, OK: true}
	late, _ := allocate.Allocate(allocate.Config{GiveWay: giveWay}, since, t0, pool, []allocate.Load{van, car})
	ceil(t, late, 1, 1400)
	notSat := car
	notSat.Satisfied, notSat.TakesSpare = false, true
	gone, _ := allocate.Allocate(allocate.Config{GiveWay: giveWay}, since, t0, pool, []allocate.Load{van, notSat})
	ceil(t, gone, 1, 0)
	// A load that is not running (no command in force) is not held at a floor
	// it was never offered.
	off := car
	off.CmdW = 0
	if g := alloc(7000, van, off).Grants[1].CeilW; g != 0 {
		t.Errorf("a satisfied load with no offer is granted %v W, want none", g)
	}
}

// REQ-GUARANTEED-DRAW-FIRST-001.C4, REQ-START-SUSTAINED-001.C3: a running
// member of a share group above its weighted share lowers toward it, after the
// configured give-way time, for a group-mate that is off and whose start the
// share covers; the off member names it. Near-miss: a share that rounds one
// step short of the floor starts nothing and lowers nothing. Boundary: the
// exact share lowers.
func TestRunningMemberLowersForAnOffGroupMateAfterGiveWay(t *testing.T) {
	car, van := ev("car", 1), ev("van", 1)
	car.Weight, van.Weight = 3, 1
	car.CmdW, car.DrawW = 7000, 7000
	cfg := allocate.Config{GiveWay: giveWay}
	var st allocate.State
	step := func(at time.Time, poolW float64) allocate.Result {
		var r allocate.Result
		r, st = allocate.Allocate(cfg, st, at, allocate.Pool{W: poolW, OK: true}, []allocate.Load{car, van})
		return r
	}
	// 8400 W: the van's quarter is 2100 W, over its floor. Until the surplus
	// has lasted the car is not held to its share.
	r := step(t0, 8400)
	if r.Grants[0].CeilW < 7000 {
		t.Errorf("the car is lowered at once to %v W", r.Grants[0].CeilW)
	}
	r = step(t0.Add(giveWay-time.Second), 8400)
	if r.Grants[0].CeilW < 7000 {
		t.Errorf("the car is lowered just under the time to %v W", r.Grants[0].CeilW)
	}
	r = step(t0.Add(giveWay), 8400)
	ceil(t, r, 0, 6300)
	ceil(t, r, 1, 2100)
	if g := r.Grants[1]; g.Wait != allocate.WaitGiveWay || !strings.Contains(g.Why, "car") {
		t.Errorf("the van says %v %q, want it to name the car", g.Wait, g.Why)
	}
	// Boundary: the van's quarter exactly its floor (1400 W of 5600 W).
	st = allocate.State{}
	step(t0, 5600)
	ceil(t, step(t0.Add(giveWay), 5600), 0, 4200)
	// Near-miss: 5599 W leaves the van 1399.75 W, rounded to 1300 W, under its
	// floor: it does not start and the car is held at its command.
	st = allocate.State{}
	step(t0, 5599)
	r = step(t0.Add(giveWay), 5599)
	ceil(t, r, 1, 0)
	if r.Grants[0].CeilW < 7000 {
		t.Errorf("the car is lowered to %v W for a start that cannot be made", r.Grants[0].CeilW)
	}
	// Fixed point: car at its share and the van running, nothing flips.
	car.CmdW, car.DrawW, van.CmdW, van.DrawW = 6300, 6300, 2100, 2100
	st = allocate.State{}
	for k := 0; k < 4; k++ {
		r = step(t0.Add(time.Duration(k)*giveWay), 8400)
		ceil(t, r, 0, 6300)
		ceil(t, r, 1, 2100)
	}
}

// REQ-GUARANTEED-DRAW-FIRST-001.C4, REQ-START-SUSTAINED-001.C3: a group-mate
// that is off starts only on the need its own start rule asks (its floor with
// the margin and hysteresis), so the running member is held to what leaves that
// need, not to the van's smaller weighted share: positive above the need,
// near-miss one watt under, boundary exactly at it.
func TestRunningMemberLeavesAnOffGroupMatesStartNeed(t *testing.T) {
	car, van := ev("car", 1), ev("van", 1)
	car.Weight, van.Weight = 3, 1
	van.StartNeedW = 1600
	car.CmdW, car.DrawW = 4200, 4200
	cfg := allocate.Config{GiveWay: giveWay}
	at := func(poolW float64) allocate.Result {
		_, st := allocate.Allocate(cfg, allocate.State{}, t0, allocate.Pool{W: poolW, OK: true}, []allocate.Load{car, van})
		r, _ := allocate.Allocate(cfg, st, t0.Add(giveWay), allocate.Pool{W: poolW, OK: true}, []allocate.Load{car, van})
		return r
	}
	r := at(5600) // the van's quarter is 1400 W, its need 1600 W: the car keeps 4000 W
	ceil(t, r, 0, 4000)
	ceil(t, r, 1, 1400)
	if g := r.Grants[1]; g.Wait != allocate.WaitGiveWay || !strings.Contains(g.Why, "car") {
		t.Errorf("the van says %v %q, want it to name the car", g.Wait, g.Why)
	}
	car.Weight, van.Weight = 1, 1 // equal weights, so the weights alone never hold the van off
	car.CmdW, car.DrawW = 1700, 1700
	r = at(3000) // boundary: the car's floor and the van's need
	ceil(t, r, 0, 1400)
	ceil(t, r, 1, 1500)
	car.CmdW, car.DrawW = 4000, 4000
	r = at(2999) // near-miss: the van cannot start, the car is not lowered for it
	ceil(t, r, 1, 0)
	if r.Grants[0].CeilW < 4000 {
		t.Errorf("the car is lowered to %v W for a start that cannot be made", r.Grants[0].CeilW)
	}
	// Once the van runs there is no reserve: the weights apply and nothing flips.
	car.Weight, van.Weight = 3, 1
	car.CmdW, car.DrawW, van.CmdW, van.DrawW = 4200, 4200, 1400, 1400
	r = at(5600)
	ceil(t, r, 0, 4200)
	ceil(t, r, 1, 1400)
}

// REQ-START-SUSTAINED-001.C3, DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS:
// weights apply to a start. A member whose start need is covered still waits
// when its weighted share would not reach its floor. The car weighs 3 and runs
// at 3000 W, the van weighs 1 and needs 1500 W to start (floor 1400 W): the
// van's quarter reaches its floor only at 5600 W. Near-miss: 3500 W and 5599 W
// leave it off and the car's command untouched; boundary: 5600 W starts it;
// positive: 8000 W gives it its quarter.
func TestWeightsGateAStartThatItsNeedAloneWouldAllow(t *testing.T) {
	car, van := ev("car", 1), ev("van", 1)
	car.Weight, van.Weight = 3, 1
	van.StartNeedW = 1500
	car.CmdW, car.DrawW = 3000, 3000
	for _, c := range []struct{ poolW, van float64 }{{3500, 0}, {5599, 0}, {5600, 1400}, {8000, 2000}} {
		r := alloc(c.poolW, car, van)
		ceil(t, r, 1, c.van)
		if r.Grants[0].CeilW < car.CmdW {
			t.Errorf("pool %v W: the car is lowered to %v W for a van that is not granted", c.poolW, r.Grants[0].CeilW)
		}
	}
	if g := alloc(3500, car, van).Grants[1]; g.Wait != allocate.WaitShared {
		t.Errorf("the van held off by its weight says %v, want it waiting on the shared rank", g.Wait)
	}
}

// at runs two ticks, the first starting the give-way clock, and returns the
// second, taken after d, on the given pool.
func at(d time.Duration, pool allocate.Pool, loads ...allocate.Load) allocate.Result {
	cfg := allocate.Config{GiveWay: giveWay}
	_, st := allocate.Allocate(cfg, allocate.State{}, t0, pool, loads)
	r, _ := allocate.Allocate(cfg, st, t0.Add(d), pool, loads)
	return r
}

// mates is a running member and an off group-mate whose start need is 1500 W.
func mates() (allocate.Load, allocate.Load) {
	car, van := ev("car", 1), ev("van", 1)
	van.StartNeedW = 1500
	car.CmdW, car.DrawW = 3000, 3000
	return car, van
}

// REQ-GIVE-WAY-001.C2, REQ-GUARANTEED-DRAW-FIRST-001.C4: the group-mate give-way
// is not judged from a mid-change pool: each load is held at its command at any
// time. Positive: a clean pool lowers the car at the give-way time; near-miss:
// a second short of it, no lowering; boundary: at it.
func TestGroupMateGiveWayHoldsEveryLoadOnAMidChangePool(t *testing.T) {
	car, van := mates()
	mid := allocate.Pool{W: 3000, OK: true, MidChange: true}
	clean := allocate.Pool{W: 3000, OK: true}
	for _, d := range []time.Duration{0, giveWay - time.Second, giveWay, 2 * giveWay} {
		r := at(d, mid, car, van)
		ceil(t, r, 0, 3000)
		if r.Grants[0].Wait != allocate.WaitAwaiting {
			t.Errorf("after %v on a mid-change pool the car says %v", d, r.Grants[0].Wait)
		}
		if r.Grants[1].CeilW > 0 && r.Grants[0].CeilW < car.CmdW {
			t.Errorf("after %v the car is lowered for the van", d)
		}
	}
	if r := at(giveWay-time.Second, clean, car, van); r.Grants[0].CeilW < 3000 {
		t.Errorf("just under the time the car is lowered to %v W", r.Grants[0].CeilW)
	}
	ceil(t, at(giveWay, clean, car, van), 0, 1500)
}

// REQ-GIVE-WAY-001.C2, OBL-SAFETY-001: an off group-mate a protection holds is
// not a member of the share, so nothing lowers for it, at any time. Positive:
// the same mate without the hold lowers the car at the give-way time.
func TestRunningMemberIsNotLoweredForAnOffMateHeldByAProtection(t *testing.T) {
	car, van := mates()
	pool := allocate.Pool{W: 3000, OK: true}
	ceil(t, at(giveWay, pool, car, van), 0, 1500)
	van.HeldBy = "minimum off time"
	for _, d := range []time.Duration{0, giveWay - time.Second, giveWay, 10 * giveWay} {
		r := at(d, pool, car, van)
		ceil(t, r, 0, 3000)
		ceil(t, r, 1, 0)
	}
}

// REQ-GIVE-WAY-001.C1: a running member that cannot be lowered is never
// lowered for an off mate and never waited for: the mate waits, and what it says
// does not claim the surplus is being given. Positive: the same member that can
// be lowered is waited for after the give-way time.
func TestOffMateWaitsForARunningMemberThatCannotReduce(t *testing.T) {
	car, van := mates()
	pool := allocate.Pool{W: 3000, OK: true}
	if g := at(giveWay, pool, car, van).Grants[1]; g.Wait != allocate.WaitGiveWay {
		t.Fatalf("a reducible car: the van says %v %q, want a give-way", g.Wait, g.Why)
	}
	car.CannotReduce = true
	for _, d := range []time.Duration{0, giveWay - time.Second, giveWay, 10 * giveWay} {
		r := at(d, pool, car, van)
		if r.Grants[0].Wait == allocate.WaitGiveWay {
			t.Errorf("after %v the car that cannot reduce is waited for: %+v", d, r.Grants[0])
		}
		g := r.Grants[1]
		if g.Wait == allocate.WaitGiveWay || strings.Contains(g.Why, "shared") || strings.Contains(g.Why, "give way") {
			t.Errorf("after %v the van says %v %q, which claims the car gives way or shares", d, g.Wait, g.Why)
		}
		if !strings.Contains(g.Why, "car") {
			t.Errorf("after %v the van says %q, want it to name the car", d, g.Why)
		}
	}
}

// REQ-START-SUSTAINED-001.C3, REQ-GUARANTEED-DRAW-FIRST-001.C4: three members
// of a group start in order on their start needs beside the one running, the
// margin counted once: the second needs 2900 W (two floors and the margin), the
// third 4300 W. At 3000 W only the second starts (1500 W each); at 4400 W all
// three are granted 1400 W. Near-miss: 2899 W and 4299 W start no further
// member and lower nothing for it; boundary: 2900 W and 4300 W start it.
func TestThreeGroupMembersStartInOrderAndSettle(t *testing.T) {
	a, b, c := ev("a", 1), ev("b", 1), ev("c", 1)
	b.StartNeedW, c.StartNeedW = 1500, 1500
	a.CmdW, a.DrawW = 3000, 3000
	for _, w := range []struct{ pool, a, b, c float64 }{
		{2899, 3000, 0, 0}, {2900, 1400, 1400, 0}, {3000, 1500, 1500, 0},
		{4299, 1500, 1500, 0}, {4300, 1400, 1400, 1400}, {4400, 1400, 1400, 1400},
	} {
		r := settled(w.pool, a, b, c)
		if w.pool == 4299 { // the third stays off; the first two settle at their split
			ceil(t, r, 2, 0)
			continue
		}
		ceil(t, r, 0, w.a)
		ceil(t, r, 1, w.b)
		ceil(t, r, 2, w.c)
	}
	// With b held by its protection the rank is a and c: c starts in b's place.
	b.HeldBy = "minimum off time"
	r := settled(3000, a, b, c)
	ceil(t, r, 1, 0)
	ceil(t, r, 2, 1500)
}

// REQ-GUARANTEED-DRAW-FIRST-001.C4: a battery that runs as a group member
// (floor 500 W, to 3000 W) lowers for an off mate after the give-way time, to
// the mate's start need: at 3000 W each gets 1500 W. Near-miss: a second short
// of the time, nothing lowers; 2999 W leaves the mate off and the battery whole.
func TestRunningBatteryMemberLowersForAnOffMate(t *testing.T) {
	_, van := mates()
	bat := allocate.Load{Name: "bat", Rank: 1, FloorW: 500, MaxW: 3000, StepW: 100, TakesSpare: true, CmdW: 3000, DrawW: 3000}
	pool := allocate.Pool{W: 3000, OK: true}
	if r := at(giveWay-time.Second, pool, bat, van); r.Grants[0].CeilW < 3000 {
		t.Errorf("just under the time the battery is lowered to %v W", r.Grants[0].CeilW)
	}
	r := at(giveWay, pool, bat, van)
	ceil(t, r, 0, 1500)
	ceil(t, r, 1, 1500)
	r = at(giveWay, allocate.Pool{W: 1999, OK: true}, bat, van)
	ceil(t, r, 1, 0)
	if r.Grants[0].CeilW < 1999 {
		t.Errorf("the battery is lowered to %v W for a start that cannot be made", r.Grants[0].CeilW)
	}
}

func withMargin(marginW, poolW float64, loads ...allocate.Load) allocate.Result {
	r, _ := allocate.Allocate(allocate.Config{GiveWay: giveWay, ExportMarginW: marginW}, allocate.State{}, t0, allocate.Pool{W: poolW, OK: true}, loads)
	return r
}

func running(l allocate.Load, w float64) allocate.Load {
	l.CmdW, l.DrawW = w, w
	return l
}

// REQ-RAISE-BOUND-001.C1, OBL-OBJECTIVE-001.C3: what is passed on beyond a
// higher-ranked load at its maximum is granted less the export margin, a step
// of surplus either way of the margin's edge moving the ceiling by a step.
func TestPassedOnCeilingKeepsTheExportMargin(t *testing.T) {
	hi, lo := running(ev("car", 1), 7000), running(ev("van", 2), 1400)
	for _, c := range []struct{ pool, want float64 }{
		{7000 + 100 + 1500 - 100, 1400}, // one step under the margin's edge
		{7000 + 100 + 1500, 1500},       // the edge: 1500 W beyond the car once the margin is left
		{7000 + 100 + 1500 + 100, 1600}, // one step over
		{7000 + 100 + 1500 + 99, 1500},  // under the next step
	} {
		ceil(t, withMargin(100, c.pool, hi, lo), 1, c.want)
	}
	// No margin: the ceiling is the whole surplus beyond the car.
	ceil(t, withMargin(0, 8500, hi, lo), 1, 1500)
}

// REQ-RAISE-BOUND-001.C1, OBL-OBJECTIVE-001.C3: the margin is counted once for
// the loads of one rank, not once each: two running loads of equal rank share
// the surplus less one margin.
func TestSharedRankCeilingsKeepTheExportMarginOnce(t *testing.T) {
	a, b := running(ev("car", 1), 2000), running(ev("van", 1), 2000)
	for _, c := range []struct{ pool, want float64 }{
		{6000 - 200, 2800}, {6000, 2900}, {6000 + 200, 3000}, {6000 + 99, 2900},
	} {
		r := withMargin(100, c.pool, a, b)
		ceil(t, r, 0, c.want)
		ceil(t, r, 1, c.want)
	}
}

// REQ-RAISE-BOUND-001.C1, REQ-START-SUSTAINED-001.C3: a sole load off starts on
// a need that holds the margin already, which is not counted again: one watt
// under the need reserves nothing, at it the load starts on the surplus less
// the margin, rounded down to its step.
func TestStartCeilingHoldsTheMarginOnceWithTheStartNeed(t *testing.T) {
	hi, lo := running(ev("car", 1), 7000), ev("van", 2)
	lo.StartNeedW = 1400 + 100 + 50
	need := 7000 + lo.StartNeedW
	ceil(t, withMargin(100, need-1, hi, lo), 1, 0)
	ceil(t, withMargin(100, need, hi, lo), 1, 1400)
	ceil(t, withMargin(100, need+100, hi, lo), 1, 1500)
	ceil(t, withMargin(100, need+49, hi, lo), 1, 1400)
}

// REQ-RAISE-BOUND-001.C1: a running load is never granted under its floor for
// the margin: the surplus left less the margin falls short of it and it keeps
// the floor.
func TestMarginNeverTakesARunningLoadBelowItsFloor(t *testing.T) {
	hi, lo := running(ev("car", 1), 7000), running(ev("van", 2), 1400)
	ceil(t, withMargin(100, 7000+1400+30, hi, lo), 1, 1400)
}

// guaranteedCar is a running load whose guaranteed draw is 3000 W.
func guaranteedCar() allocate.Load {
	l := running(ev("car", 1), 3000)
	l.GuaranteedW = 3000
	return l
}

// REQ-RAISE-BOUND-001.C1, OBL-OBJECTIVE-001.C3, REQ-GUARANTEED-DRAW-FIRST-001:
// the guaranteed draw is claimed from the whole surplus and the margin is cut
// once from the spare left: 7500 W with 3000 W guaranteed gives 7400 W. A
// spare one step under, at and one step over the margin moves the ceiling by a
// step; a spare short of the margin leaves the guaranteed draw, never under it.
func TestGuaranteedDrawIsClaimedBeforeTheExportMarginIsCut(t *testing.T) {
	car := guaranteedCar()
	ceil(t, withMargin(100, 7500, car), 0, 7000) // capped at its maximum
	car.MaxW = 20000
	for _, c := range []struct{ pool, want float64 }{
		{7500, 7400},
		{3000 + 100 - 100, 3000}, // spare one step under the margin
		{3000 + 100, 3000},       // spare at the margin: nothing to give
		{3000 + 100 + 100, 3100}, // one step over
		{3000 + 100 + 99, 3000},  // under the next step
		{3000 + 50, 3000},        // spare short of the margin
	} {
		ceil(t, withMargin(100, c.pool, car), 0, c.want)
	}
	// Margin zero: the whole spare.
	ceil(t, withMargin(0, 7500, car), 0, 7500)
}

// REQ-RAISE-BOUND-001.C1, OBL-OBJECTIVE-001.C3, REQ-GUARANTEED-DRAW-FIRST-001:
// a guaranteed-draw load beside a higher-ranked one: the guaranteed draw comes
// out of the raw surplus, the higher-ranked load takes the spare up to its
// maximum, and what passes on is cut by the margin once.
func TestGuaranteedDrawBesideAHigherRankedLoadKeepsTheMarginOnce(t *testing.T) {
	hi := running(ev("hi", 1), 7000)
	g := guaranteedCar()
	g.Rank, g.Name = 2, "g"
	g.MaxW = 20000
	base := float64(7000 + 3000 + 100) // the car at its maximum, the guaranteed draw, the margin
	for _, c := range []struct{ pool, want float64 }{
		{base - 100, 3000}, {base, 3000}, {base + 100, 3100}, {base + 99, 3000},
	} {
		ceil(t, withMargin(100, c.pool, hi, g), 1, c.want)
	}
}

// REQ-RAISE-BOUND-001.C1, OBL-OBJECTIVE-001.C3: a battery member above a load is
// cut by the margin once: the load below gets the surplus beyond the battery's
// maximum less the margin, one step either side of the edge moving it a step.
func TestBatteryMemberAboveALoadKeepsTheMarginOnce(t *testing.T) {
	bat := allocate.Load{Name: "bat", Rank: 1, FloorW: 500, MaxW: 3000, StepW: 100, TakesSpare: true, CmdW: 3000, DrawW: 3000}
	van := running(ev("van", 2), 1400)
	for _, c := range []struct{ pool, want float64 }{
		{3000 + 100 + 1500 - 100, 1400}, {3000 + 100 + 1500, 1500}, {3000 + 100 + 1500 + 100, 1600}, {3000 + 100 + 1500 + 99, 1500},
	} {
		ceil(t, withMargin(100, c.pool, bat, van), 1, c.want)
	}
}

// REQ-RAISE-BOUND-001.C1, OBL-OBJECTIVE-001.C3: a sole running load is granted
// the surplus less the margin, and a sole starting load on its need is granted
// the same; each moves a step with the surplus one step either side of the edge.
func TestSoleLoadCeilingStepsAtTheExportMarginEdge(t *testing.T) {
	run := running(ev("car", 1), 2000)
	for _, c := range []struct{ pool, want float64 }{
		{3000 + 100 - 100, 2900}, {3000 + 100, 3000}, {3000 + 100 + 100, 3100}, {3000 + 100 + 99, 3000},
	} {
		ceil(t, withMargin(100, c.pool, run), 0, c.want)
	}
	start := ev("van", 1)
	start.StartNeedW = 1400 + 100
	for _, c := range []struct{ pool, want float64 }{
		{1500 - 1, 0}, {1500, 1400}, {1500 + 100, 1500}, {1500 + 99, 1400},
	} {
		ceil(t, withMargin(100, c.pool, start), 0, c.want)
	}
}

// REQ-RAISE-BOUND-001.C1, REQ-GUARANTEED-DRAW-FIRST-001: a running sole load
// given all the surplus less the margin is not reported as held by a guaranteed
// draw; one that a guaranteed draw really holds still is.
func TestWaitIsNotAGuaranteedDrawWhenTheMarginAloneLimitsTheCeiling(t *testing.T) {
	first, forced := running(ev("first", 1), 2000), hw("water", 2)
	forced.GuaranteedW, forced.TakesSpare = 2000, false
	// Running, given the surplus left by the water's draw less the margin: no wait.
	for _, pool := range []float64{2000 + 1400, 2000 + 1400 + 100, 6000} {
		if g := withMargin(100, pool, first, forced).Grants[0]; g.Wait != allocate.WaitNone || g.Why != "" {
			t.Errorf("at %v W the load limited by the surplus less the margin says %v %q, want no wait", pool, g.Wait, g.Why)
		}
	}
	// One watt under what holds it at its floor, the water's draw really holds it.
	if g := withMargin(100, 2000+1400-1, first, forced).Grants[0]; g.Wait != allocate.WaitGuaranteed {
		t.Errorf("the running load the water's draw leaves short of its floor says %v, want the guaranteed draw", g.Wait)
	}
	// The same load off is held by the water's draw: it is named, margin or not.
	off := ev("first", 1)
	for _, m := range []float64{0, 100} {
		if g := withMargin(m, 3399, off, forced).Grants[0]; g.Wait != allocate.WaitGuaranteed || !strings.Contains(g.Why, "water") {
			t.Errorf("margin %v: the demand held by the water's guaranteed draw says %v %q", m, g.Wait, g.Why)
		}
	}
}

// REQ-RAISE-BOUND-001.C1, OBL-OBJECTIVE-001.C3, REQ-GUARANTEED-DRAW-FIRST-001:
// two running loads of one rank, one with a guaranteed draw: the guaranteed
// draw is claimed from the whole surplus and the margin is cut once for the
// rank, not once per member. 6100 W less 1000 W guaranteed and 100 W margin
// leaves 5000 W, 2500 W each; a step either side of the edge moves both.
func TestGuaranteedDrawInASharedRankKeepsTheExportMarginOnce(t *testing.T) {
	a, b := running(ev("car", 1), 2000), running(ev("van", 1), 2000)
	a.GuaranteedW = 1000
	for _, c := range []struct{ pool, share float64 }{
		{6100 - 200, 2400}, {6100 - 1, 2400}, {6100, 2500}, {6100 + 99, 2500}, {6100 + 200, 2600},
	} {
		r := withMargin(100, c.pool, a, b)
		ceil(t, r, 0, 1000+c.share) // its guaranteed draw on top of its share
		ceil(t, r, 1, c.share)
	}
}

// REQ-RAISE-BOUND-001.C1, OBL-OBJECTIVE-001.C3, REQ-START-SUSTAINED-001.C3: an
// off member of a rank starts judged against the whole surplus, its need
// holding the margin, and the rank's share is cut by the margin once. At 2900 W
// (both floors and the need's margin) it starts; one watt short it stays off;
// the shares then step with the surplus a step either side of the margin edge.
func TestGroupMemberStartingKeepsTheExportMarginOnce(t *testing.T) {
	run, off := running(ev("car", 1), 1400), ev("van", 1)
	off.StartNeedW = 1400 + 100
	run.Group, off.Group, run.Weight, off.Weight = "g", "g", 1, 1
	r := withMargin(100, 2899, run, off)
	ceil(t, r, 1, 0)
	for _, c := range []struct{ pool, want float64 }{
		{2900, 1400}, {3000, 1400}, {3099, 1400}, {3100, 1500}, {3299, 1500}, {3300, 1600},
	} {
		r := withMargin(100, c.pool, run, off)
		ceil(t, r, 0, c.want)
		ceil(t, r, 1, c.want)
	}
}

// giveWayAcrossUnpaired runs the decisions of a lower-ranked running car and a
// higher-ranked off water load: each decision is the given offset from t0 with
// the given pool, and the car's ceiling at the last one is returned.
func giveWayAcrossUnpaired(steps []struct {
	at   time.Duration
	pool allocate.Pool
}) allocate.Result {
	cfg := allocate.Config{GiveWay: giveWay}
	loads := []allocate.Load{starter(1), runningEv(2)}
	var st allocate.State
	var r allocate.Result
	for _, s := range steps {
		r, st = allocate.Allocate(cfg, st, t0.Add(s.at), s.pool, loads)
	}
	return r
}

type gwStep = struct {
	at   time.Duration
	pool allocate.Pool
}

// REQ-GIVE-WAY-001.C2, DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY:
// a decision with a fresh but unpaired site reading judges nothing and neither
// advances nor resets the give-way time. Boundary: the car gives way at exactly
// the give-way time and not one decision (10 s) before, whatever unpaired
// decisions lie between.
func TestGiveWayTimeSurvivesUnpairedDecisions(t *testing.T) {
	paired := allocate.Pool{W: 3700, OK: true}
	unpaired := allocate.Pool{W: 3700, Unpaired: true}
	s := 10 * time.Second
	before := giveWayAcrossUnpaired([]gwStep{{0, paired}, {s, unpaired}, {2 * s, paired}})
	if before.Grants[1].CeilW != 3700 {
		t.Errorf("one decision before the give-way time the car may draw %v W, want it taking the transient rise, 3700", before.Grants[1].CeilW)
	}
	at := giveWayAcrossUnpaired([]gwStep{{0, paired}, {s, unpaired}, {2 * s, paired}, {3 * s, paired}})
	if at.Grants[1].CeilW != 1600 || at.Grants[0].Wait != allocate.WaitGiveWay {
		t.Errorf("at the give-way time the car may draw %v W (%v), want 1600 W giving way", at.Grants[1].CeilW, at.Grants[0].Wait)
	}
	// Unpaired decisions on both sides of the boundary change nothing.
	atTwice := giveWayAcrossUnpaired([]gwStep{{0, unpaired}, {s, paired}, {2 * s, unpaired}, {3 * s, unpaired}, {4 * s, paired}})
	if atTwice.Grants[1].CeilW != 1600 {
		t.Errorf("the clock begun at the first paired decision has not matured by the give-way time after it: the car may draw %v W, want 1600", atTwice.Grants[1].CeilW)
	}
	// The unpaired decision at the give-way time itself judges nothing.
	held := giveWayAcrossUnpaired([]gwStep{{0, paired}, {s, paired}, {3 * s, unpaired}})
	if held.Grants[1].CeilW != 3000 {
		t.Errorf("an unpaired decision at the give-way time lowered the car to %v W, want it held at its command 3000", held.Grants[1].CeilW)
	}
}

// REQ-GIVE-WAY-001.C2: near-miss. Surplus that dips below the waiting demand's
// need between paired decisions restarts the time, unpaired decisions or not.
func TestGiveWayTimeRestartsOnADipAcrossUnpairedDecisions(t *testing.T) {
	paired := allocate.Pool{W: 3700, OK: true}
	unpaired := allocate.Pool{W: 3700, Unpaired: true}
	dip := allocate.Pool{W: 2000, OK: true}
	s := 10 * time.Second
	g := giveWayAcrossUnpaired([]gwStep{{0, paired}, {s, unpaired}, {2 * s, dip}, {3 * s, paired}})
	if g.Grants[1].CeilW != 3700 {
		t.Errorf("after a dip the car may draw %v W at what would have been the give-way time, want 3700, not lowered", g.Grants[1].CeilW)
	}
}

// OBL-SAFETY-001.C1, REQ-SUSTAINED-SURPLUS-001.C1: a stale site reading (not
// merely unpaired) still breaks the run, so the time starts again.
func TestGiveWayTimeRestartsOnAStaleDecision(t *testing.T) {
	paired := allocate.Pool{W: 3700, OK: true}
	stale := allocate.Pool{W: 3700}
	s := 10 * time.Second
	g := giveWayAcrossUnpaired([]gwStep{{0, paired}, {s, stale}, {2 * s, paired}, {3 * s, paired}})
	if g.Grants[1].CeilW != 3700 {
		t.Errorf("after a stale decision the car may draw %v W at the original give-way time, want 3700, not lowered", g.Grants[1].CeilW)
	}
}

// REQ-GIVE-WAY-001.C2, DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY:
// near-miss. A dip shown only by a decision with no paired measurement, paired
// decisions either side at steady surplus, restarts the give-way time: the car
// is not lowered at the original time.
func TestGiveWayTimeRestartsOnADipSeenOnlyOnAnUnpairedDecision(t *testing.T) {
	paired := allocate.Pool{W: 3700, OK: true}
	dip := allocate.Pool{W: 2000, Unpaired: true}
	s := 10 * time.Second
	g := giveWayAcrossUnpaired([]gwStep{{0, paired}, {s, dip}, {2 * s, paired}, {3 * s, paired}})
	if g.Grants[1].CeilW != 3700 {
		t.Errorf("after a dip on an unpaired decision the car may draw %v W at the original give-way time, want 3700, not lowered", g.Grants[1].CeilW)
	}
}

// REQ-GIVE-WAY-001.C2: boundary. An unpaired decision whose surplus is exactly
// the waiting demand's floor (its start need, 2100 W) is not a dip and leaves the
// give-way time as it was, so the car is lowered at the original time; one watt
// below the floor is a dip and restarts it.
func TestGiveWayTimeAtTheFloorOnAnUnpairedDecision(t *testing.T) {
	paired := allocate.Pool{W: 3700, OK: true}
	s := 10 * time.Second
	for _, c := range []struct {
		name string
		w    float64
		want float64
	}{
		{"at the floor", 2100, 1600},
		{"one watt below the floor", 2099, 3700},
	} {
		g := giveWayAcrossUnpaired([]gwStep{{0, paired}, {s, allocate.Pool{W: c.w, Unpaired: true}}, {2 * s, paired}, {3 * s, paired}})
		if g.Grants[1].CeilW != c.want {
			t.Errorf("%s: at the original give-way time the car may draw %v W, want %v", c.name, g.Grants[1].CeilW, c.want)
		}
	}
}

// REQ-GIVE-WAY-001.C2: boundary. The time counts from the first paired decision
// after the dip: the car is held one decision before the give-way time after it
// and lowered at exactly that time.
func TestGiveWayTimeAfterAnUnpairedDipCountsFromTheNextPairedDecision(t *testing.T) {
	paired := allocate.Pool{W: 3700, OK: true}
	dip := allocate.Pool{W: 2000, Unpaired: true}
	steady := allocate.Pool{W: 3700, Unpaired: true}
	s := 10 * time.Second
	run := func(n time.Duration) allocate.Result {
		return giveWayAcrossUnpaired([]gwStep{{0, paired}, {s, dip}, {2 * s, steady}, {3 * s, paired}, {(3 + n) * s, paired}})
	}
	if g := run(2); g.Grants[1].CeilW != 3700 {
		t.Errorf("one decision before the give-way time after the dip the car may draw %v W, want 3700", g.Grants[1].CeilW)
	}
	if g := run(3); g.Grants[1].CeilW != 1600 {
		t.Errorf("at the give-way time after the dip the car may draw %v W, want 1600 giving way", g.Grants[1].CeilW)
	}
}

// REQ-GIVE-WAY-001.C2: an unpaired decision only clears the time, never starts
// it: unpaired decisions before the first paired one do not count towards it.
func TestAnUnpairedDecisionNeverStartsTheGiveWayTime(t *testing.T) {
	steady := allocate.Pool{W: 3700, Unpaired: true}
	s := 10 * time.Second
	g := giveWayAcrossUnpaired([]gwStep{{0, steady}, {s, steady}, {2 * s, steady}, {3 * s, steady}, {4 * s, allocate.Pool{W: 3700, OK: true}}})
	if g.Grants[1].CeilW != 3700 {
		t.Errorf("a paired decision after unpaired ones alone lowered the car to %v W, want 3700: the time starts at the paired decision", g.Grants[1].CeilW)
	}
}

// JRN-REVIEW-ENERGY-001.C1, DEF-BINDING-CONSTRAINT: an off load a protection
// holds is marked when the surplus left would otherwise start it, and the
// grants are what they are without the mark: its own start need, which holds
// the export margin, is judged on the raw surplus (boundary and near-miss); a
// load with no start rule of its own is judged on its floor with the margin
// out of the surplus; one whose guaranteed draw covers its floor is marked at
// any surplus. Allocated ceilings are the same marked or not.
func TestHeldOffLoadIsMarkedOnlyWhereTheSurplusWouldStartIt(t *testing.T) {
	cfg := allocate.Config{GiveWay: giveWay, ExportMarginW: 100}
	run := func(poolW float64, held allocate.Load) allocate.Result {
		held.HeldBy = "is held by its minimum off time"
		r, _ := allocate.Allocate(cfg, allocate.State{}, t0, allocate.Pool{W: poolW, OK: true}, []allocate.Load{held, ev("lo", 2)})
		return r
	}
	water := hw("water", 1)
	water.StartNeedW = 2100
	for _, c := range []struct {
		name  string
		poolW float64
		load  allocate.Load
		want  allocate.Wait
	}{
		{"start need met exactly", 2100, water, allocate.WaitProtection},
		{"one watt under the start need", 2099, water, allocate.WaitNone},
		{"floor met with the margin", 2100, hw("water", 1), allocate.WaitProtection},
		{"one watt under the floor with the margin", 2099, hw("water", 1), allocate.WaitNone},
		{"guaranteed draw covers the floor", 0, func() allocate.Load { l := hw("water", 1); l.GuaranteedW = 2000; return l }(), allocate.WaitProtection},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := run(c.poolW, c.load)
			if got := r.Grants[0].Wait; got != c.want {
				t.Errorf("held load marked %v, want %v", got, c.want)
			}
			// The mark changes no ceiling: the held load keeps what it was
			// guaranteed and its share passes on.
			if got := r.Grants[0].CeilW; got != c.load.GuaranteedW {
				t.Errorf("held load may draw %v W, want its guaranteed %v W", got, c.load.GuaranteedW)
			}
		})
	}
	// Not held (or the hold ended), the same load is never marked.
	water.HeldBy = ""
	r, _ := allocate.Allocate(cfg, allocate.State{}, t0, allocate.Pool{W: 3000, OK: true}, []allocate.Load{water, ev("lo", 2)})
	if r.Grants[0].Wait == allocate.WaitProtection {
		t.Errorf("a load no protection holds is marked as held: %+v", r.Grants[0])
	}
}

// JRN-REVIEW-ENERGY-001.C1: the shared-rank reason's verb agrees with the
// number of other loads in the rank: one other shares, two or more share.
func TestSharedRankReasonAgreesInNumber(t *testing.T) {
	car, van, boat := ev("car", 1), ev("van", 1), ev("boat", 1)
	car.Weight, van.Weight, boat.Weight = 3, 1, 1
	car.CmdW, car.DrawW = 3000, 3000
	van.StartNeedW, boat.StartNeedW = 1500, 1500
	one := alloc(3500, car, van).Grants[1]
	if one.Wait != allocate.WaitShared || one.Why != "surplus is in use by car, which shares its rank" {
		t.Errorf("one other load: %v %q, want it to say the car shares its rank", one.Wait, one.Why)
	}
	boat.CmdW, boat.DrawW = 3000, 3000
	boat.Weight, van.StartNeedW = 3, 3000
	two := alloc(6500, car, van, boat).Grants[1]
	if two.Wait != allocate.WaitShared || two.Why != "surplus is in use by car, boat, which share its rank" {
		t.Errorf("two other loads: %v %q, want car and boat to share its rank", two.Wait, two.Why)
	}
}

// JRN-REVIEW-ENERGY-001.C1: a load held for one higher-ranked demand or one
// guaranteed draw reads it in the singular, for several in the plural.
func TestHigherRankAndGuaranteedReasonsAgreeInNumber(t *testing.T) {
	hi, hi2, lo := ev("hi", 1), ev("hi2", 1), ev("lo", 2)
	hi.CmdW, hi.DrawW, hi2.CmdW, hi2.DrawW = 3000, 3000, 3000, 3000
	cases := []struct {
		name string
		got  allocate.Grant
		wait allocate.Wait
		why  string
	}{
		{"one higher-ranked demand", alloc(6000, hi, lo).Grants[1], allocate.WaitPriority, "surplus serves the higher-ranked demand of hi"},
		{"two higher-ranked demands", alloc(6000, hi, hi2, lo).Grants[2], allocate.WaitPriority, "surplus serves the higher-ranked demands of hi, hi2"},
	}
	car, water, pump := ev("car", 1), hw("water", 2), hw("pump", 3)
	water.GuaranteedW, water.TakesSpare, pump.GuaranteedW, pump.TakesSpare = 2000, false, 2000, false
	cases = append(cases, struct {
		name string
		got  allocate.Grant
		wait allocate.Wait
		why  string
	}{"one guaranteed draw", alloc(3399, car, water).Grants[0], allocate.WaitGuaranteed, "surplus serves the guaranteed draw of water"})
	cases = append(cases, struct {
		name string
		got  allocate.Grant
		wait allocate.Wait
		why  string
	}{"two guaranteed draws", alloc(3399, car, water, pump).Grants[0], allocate.WaitGuaranteed, "surplus serves the guaranteed draws of water, pump"})
	for _, c := range cases {
		if c.got.Wait != c.wait || c.got.Why != c.why {
			t.Errorf("%s: %v %q, want %v %q", c.name, c.got.Wait, c.got.Why, c.wait, c.why)
		}
	}
}

// JRN-REVIEW-ENERGY-001.C1, OBL-USABILITY-001.C1: the give-way reason names
// the configured time in plain words while the surplus has not lasted it
// (positive), just under it (near-miss) and drops the time exactly at it
// (boundary), never a Go duration.
func TestGiveWayReasonNamesItsTimeUntilExactlyThatTime(t *testing.T) {
	hi, lo := ev("hi", 1), ev("lo", 2)
	lo.CmdW, lo.DrawW = 1400, 1400
	cfg := allocate.Config{GiveWay: giveWay}
	var st allocate.State
	step := func(at time.Time) allocate.Grant {
		var r allocate.Result
		r, st = allocate.Allocate(cfg, st, at, allocate.Pool{W: 2000, OK: true}, []allocate.Load{hi, lo})
		return r.Grants[0]
	}
	const waiting = "waiting for lo to give way once the surplus has lasted 30 seconds"
	for _, at := range []time.Duration{0, giveWay - time.Second} {
		if g := step(t0.Add(at)); g.Wait != allocate.WaitGiveWay || g.Why != waiting {
			t.Errorf("at %v: %v %q, want %q", at, g.Wait, g.Why, waiting)
		}
	}
	if g := step(t0.Add(giveWay)); g.Wait != allocate.WaitGiveWay || g.Why != "waiting for lo to give way" {
		t.Errorf("at the give-way time: %v %q, want the wait without a time", g.Wait, g.Why)
	}
	// A protection that holds the load at its floor is named once the time has passed.
	lo.CmdW, lo.DrawW, lo.HeldBy = 2000, 2000, "is held by its minimum on time"
	st = allocate.State{}
	step(t0)
	if g := step(t0.Add(giveWay)); g.Why != "waiting for lo to give way. lo is held by its minimum on time" {
		t.Errorf("held load past the time: %q", g.Why)
	}
}
