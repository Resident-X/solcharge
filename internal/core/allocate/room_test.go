package allocate_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/allocate"
)

const roomGiveWay = 3 * time.Minute

// roomLoad is a surplus load of 1380 W to 4600 W in 115 W steps at 230 V,
// commanded and drawing cmdW, claiming its maximum.
func roomLoad(name string, rank int, cmdW float64) allocate.Load {
	return allocate.Load{Name: name, Rank: rank, TakesSpare: true, FloorW: 1380, MaxW: 4600, StepW: 115,
		CmdW: cmdW, DrawW: cmdW, ClaimW: 4600, AmpsPerW: 1.0 / 230, CountA: cmdW / 230}
}

// roomPlay is the ceilings the allocator gives the loads under a hard limit of
// limitW watts, with surplus surplusW, at each of the times after the first.
func roomPlay(limitW, surplusW float64, loads []allocate.Load, after ...time.Duration) [][]float64 {
	cfg := allocate.Config{GiveWay: roomGiveWay}
	pool := allocate.Pool{W: surplusW, OK: true, Room: allocate.Room{HardA: limitW/230 + 1e-9}}
	t0 := time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC)
	st := allocate.State{}
	var out [][]float64
	for _, d := range after {
		res, next := allocate.Allocate(cfg, st, t0.Add(d), pool, loads)
		st = next
		ceil := make([]float64, len(loads))
		for i, g := range res.Grants {
			ceil[i] = g.CeilW
		}
		out = append(out, ceil)
	}
	return out
}

func want(t *testing.T, got []float64, w ...float64) {
	t.Helper()
	for i := range w {
		if got[i] != w[i] {
			t.Errorf("ceilings %v, want %v", got, w)
			return
		}
	}
}

// DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS,
// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: the members of a share
// group split the room under the hard limit by their weights, as they split
// surplus, until surplus or room runs out.
func TestAShareGroupSplitsTheRoomByWeight(t *testing.T) {
	a, b := roomLoad("a", 1, 0), roomLoad("b", 1, 0)
	a.Group, b.Group, a.Weight = "g", "g", 2
	want(t, roomPlay(6900, 20000, []allocate.Load{a, b}, 0)[0], 4600, 2300)
	b.Weight = 2
	want(t, roomPlay(6900, 20000, []allocate.Load{a, b}, 0)[0], 3450, 3450)
}

// DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS: an off member whose
// floor fits the room only once the running member gives way waits for it, and
// the running one gives way to its share after the give-way time.
func TestAnOffGroupMemberStartsOnceTheRunningOneGivesWayTheRoom(t *testing.T) {
	a, b := roomLoad("a", 1, 4600), roomLoad("b", 1, 0)
	a.Group, b.Group = "g", "g"
	got := roomPlay(5520, 20000, []allocate.Load{a, b}, 0, roomGiveWay-time.Second, roomGiveWay)
	want(t, got[0], 4600, 0)
	want(t, got[1], 4600, 0)
	if got[2][0] != 2760 {
		t.Errorf("after the give-way time the running member has %v W, want its share of 2760 W", got[2][0])
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a lower-ranked minimum
// power or surplus holder gives way the room to a higher claim after the
// give-way time and not before; a forced run asks first and is not lowered for
// a higher rank; a load its protection forbids a stop keeps its floor.
func TestRoomIsGivenUpAfterTheGiveWayTime(t *testing.T) {
	urgent := roomLoad("urgent", 1, 0)
	urgent.GuaranteedW, urgent.Urgent = 4600, true
	holder := roomLoad("holder", 2, 2300)
	holder.GuaranteedW, holder.TakesSpare, holder.ClaimW = 2300, false, 2300

	t.Run("an urgent demand takes room from minimum power with no surplus", func(t *testing.T) {
		got := roomPlay(4600, 0, []allocate.Load{urgent, holder}, 0, roomGiveWay-time.Second, roomGiveWay)
		want(t, got[0], 2300, 2300) // the urgent load runs at what fits beside it
		want(t, got[1], 2300, 2300)
		if got[2][1] != 0 {
			t.Errorf("at the give-way time the holder has %v W, want it stopped: nothing is left beside the urgent load", got[2][1])
		}
	})
	t.Run("a holder its protection forbids a stop keeps its floor", func(t *testing.T) {
		h := holder
		h.Protected = true
		got := roomPlay(4600, 0, []allocate.Load{urgent, h}, 0, roomGiveWay)
		if got[1][1] != 1380 {
			t.Errorf("the protected holder has %v W, want its floor of 1380 W", got[1][1])
		}
	})
	t.Run("a forced run is not lowered for a higher rank", func(t *testing.T) {
		run := holder
		run.Forced, run.GuaranteedW, run.ClaimW, run.CmdW, run.DrawW, run.CountA = true, 4600, 4600, 4600, 4600, 20
		got := roomPlay(4600, 0, []allocate.Load{urgent, run}, 0, roomGiveWay, 4*roomGiveWay)
		want(t, got[2], 0, 4600)
	})
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a higher-ranked guaranteed
// draw claiming only its capped level leaves the rest: the load beside keeps
// it, however long, and gives way only once the claim rises.
func TestACappedClaimLeavesTheRestOfTheRoom(t *testing.T) {
	high := roomLoad("high", 1, 2300)
	high.GuaranteedW, high.TakesSpare, high.ClaimW = 4600, false, 2300
	low := roomLoad("low", 2, 2300)
	got := roomPlay(4600, 20000, []allocate.Load{high, low}, 0, 3*roomGiveWay, 6*roomGiveWay)
	want(t, got[2], 4600, 2300)
	if got[2][1] != 2300 {
		t.Errorf("the load beside a capped claim has %v W, want the 2300 W it leaves", got[2][1])
	}
	high.ClaimW = 4600
	rose := roomPlay(4600, 20000, []allocate.Load{high, low}, 0, roomGiveWay)
	if rose[0][1] != 2300 || rose[1][1] != 0 {
		t.Errorf("after the claim rises the lower load has %v W then %v W, want 2300 W then 0 W", rose[0][1], rose[1][1])
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a higher-ranked surplus
// demand takes from a holder on minimum power only what the holder draws above
// that minimum.
func TestASurplusDemandTakesOnlyTheSurplusDrawnPartOfAMinimumPowerHolder(t *testing.T) {
	high := roomLoad("high", 1, 0)
	holder := roomLoad("holder", 2, 4600)
	holder.GuaranteedW = 1380
	got := roomPlay(5750, 20000, []allocate.Load{high, holder}, 0, roomGiveWay)
	if got[1][1] != 1380 {
		t.Errorf("after the give-way time the holder has %v W, want its minimum power of 1380 W", got[1][1])
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: under an import cap an
// urgent demand takes the room a minimum power holds, after the give-way time
// and not before.
func TestRoomUnderAnImportCapIsGivenUpToAnUrgentDemand(t *testing.T) {
	urgent := roomLoad("urgent", 1, 0)
	urgent.GuaranteedW, urgent.Urgent = 4600, true
	holder := roomLoad("holder", 2, 2300)
	holder.GuaranteedW, holder.TakesSpare, holder.ClaimW = 2300, false, 2300
	loads := []allocate.Load{urgent, holder}
	cfg := allocate.Config{GiveWay: roomGiveWay}
	pool := allocate.Pool{OK: true, Room: allocate.Room{Capped: true, CapW: 4600}}
	t0 := time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC)
	st := allocate.State{}
	for _, c := range []struct {
		after  time.Duration
		holder float64
	}{{0, 2300}, {roomGiveWay - time.Second, 2300}, {roomGiveWay, 0}} {
		var res allocate.Result
		res, st = allocate.Allocate(cfg, st, t0.Add(c.after), pool, loads)
		if got := res.Grants[1].CeilW; got != c.holder {
			t.Errorf("%v after the urgent demand asks, the holder has %v W, want %v W", c.after, got, c.holder)
		}
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: under the hard limit a load
// claims no more than the import cap entitles it to: an urgent demand or a
// forced run the cap cuts to half its power leaves the other half of the hard
// limit's room to a surplus load, which has none with no cap.
func TestAClaimUnderTheHardLimitIsNoMoreThanTheImportCapEntitles(t *testing.T) {
	for _, forced := range []bool{false, true} {
		for _, c := range []struct {
			name   string
			capW   float64
			capped bool
			beside float64
		}{
			{"positive: the cap cuts the claim", 2300, true, 2300},
			{"boundary: the cap at the claim", 4600, true, 0},
			{"near-miss: no cap", 0, false, 0},
		} {
			held := roomLoad("held", 1, 0)
			held.GuaranteedW, held.TakesSpare, held.Urgent, held.Forced = 4600, false, !forced, forced
			beside := roomLoad("beside", 2, 0)
			pool := allocate.Pool{W: 20000, OK: true, Room: allocate.Room{HardA: 20 + 1e-9, Capped: c.capped, CapW: c.capW}}
			res, _ := allocate.Allocate(allocate.Config{GiveWay: roomGiveWay}, allocate.State{}, time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC), pool, []allocate.Load{held, beside})
			if got := res.Grants[1].CeilW; got != c.beside {
				t.Errorf("forced %v, %s: the load beside has %v W, want %v W", forced, c.name, got, c.beside)
			}
		}
	}
}

// REQ-GIVE-WAY-001.C2, DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a
// decision whose measurements do not pair, in the middle of the wait, keeps
// the give-way time of a load held only for room, under either limit: the
// holder gives way at the time it would have.
func TestAnUnpairedDecisionKeepsTheWaitForRoom(t *testing.T) {
	for _, c := range []struct {
		name string
		room allocate.Room
	}{
		{"hard limit", allocate.Room{HardA: 20 + 1e-9}},
		{"import cap", allocate.Room{Capped: true, CapW: 4600}},
	} {
		t.Run(c.name, func(t *testing.T) {
			urgent := roomLoad("urgent", 1, 0)
			urgent.GuaranteedW, urgent.Urgent = 4600, true
			holder := roomLoad("holder", 2, 2300)
			holder.GuaranteedW, holder.TakesSpare, holder.ClaimW = 2300, false, 2300
			loads := []allocate.Load{urgent, holder}
			cfg := allocate.Config{GiveWay: roomGiveWay}
			paired := allocate.Pool{OK: true, Room: c.room}
			unpaired := allocate.Pool{Unpaired: true, Room: c.room}
			t0 := time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC)
			_, st := allocate.Allocate(cfg, allocate.State{}, t0, paired, loads)
			_, st = allocate.Allocate(cfg, st, t0.Add(roomGiveWay/2), unpaired, loads)
			res, _ := allocate.Allocate(cfg, st, t0.Add(roomGiveWay), paired, loads)
			if got := res.Grants[1].CeilW; got != 0 {
				t.Errorf("at the give-way time the holder has %v W, want it lowered", got)
			}
		})
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: the floor a protection
// keeps a load at is counted against the hard limit once. The load's own share
// includes it and the load beside has all the rest, however the protected load
// claims the room: by surplus, or satisfied and held at its floor.
func TestAProtectedLoadsFloorIsCountedOnce(t *testing.T) {
	protected := roomLoad("protected", 1, 1380)
	protected.Protected = true
	satisfied := protected
	satisfied.Satisfied, satisfied.TakesSpare, satisfied.ClaimW = true, false, 1380
	other := roomLoad("other", 2, 0)
	for _, c := range []struct {
		name   string
		limitW float64
		loads  []allocate.Load
		want   []float64
	}{
		{"boundary: room exactly the second load's floor", 4600 + 1380, []allocate.Load{protected, other}, []float64{4600, 1380}},
		{"near-miss: one watt short of the second load's floor", 4600 + 1380 - 1, []allocate.Load{protected, other}, []float64{4600, 0}},
		{"alone: room exactly a level", 4255, []allocate.Load{protected}, []float64{4255}},
		{"alone: one watt short of that level", 4254, []allocate.Load{protected}, []float64{4140}},
		{"satisfied, held at its floor", 1380 + 1380, []allocate.Load{satisfied, other}, []float64{1380, 1380}},
		{"satisfied: one watt short of the second load's floor", 1380 + 1380 - 1, []allocate.Load{satisfied, other}, []float64{1380, 0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			want(t, roomPlay(c.limitW, 20000, c.loads, 0)[0], c.want...)
		})
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a protected load's floor
// stays reserved where nothing grants it to the load: a higher-ranked demand
// takes only what is beside it, also where the import cap cuts the protected
// load's guaranteed draw to nothing.
func TestAProtectedLoadsFloorStaysReserved(t *testing.T) {
	high := roomLoad("high", 1, 0)
	low := roomLoad("low", 2, 1380)
	low.Protected = true
	want(t, roomPlay(4600, 20000, []allocate.Load{high, low}, 0)[0], 3220, 1380)

	// Also while it is counted at nothing, as between its draws.
	low.DrawW, low.CountA = 0, 0
	want(t, roomPlay(4600, 20000, []allocate.Load{high, low}, 0)[0], 3220, 1380)

	low.GuaranteedW, low.TakesSpare, low.ClaimW = 2300, false, 2300
	pool := allocate.Pool{W: 20000, OK: true, Room: allocate.Room{HardA: 20 + 1e-9, Capped: true}}
	res, _ := allocate.Allocate(allocate.Config{GiveWay: roomGiveWay}, allocate.State{}, time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC), pool, []allocate.Load{high, low})
	if got := res.Grants[0].CeilW; got != 3220 {
		t.Errorf("beside a protected load the cap gives nothing, the surplus load has %v W, want 3220 W", got)
	}
}
