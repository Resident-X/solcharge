package allocate_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/allocate"
)

// A forced run asks for 2300 W beside loads drawing spare sun, under a hard
// limit (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME,
// REQ-LIMITED-FORCED-RUN-001.C1).

const runW = 2300.0

func forcedLoad() allocate.Load {
	l := roomLoad("run", 1, 0)
	l.Forced, l.ForcedW, l.ClaimW, l.TakesSpare = true, runW, runW, false
	return l
}

func forcedAt(limitW float64, st allocate.State, loads ...allocate.Load) (allocate.Result, allocate.State) {
	pool := allocate.Pool{W: 20000, OK: true, Room: allocate.Room{HardA: limitW/230 + 1e-9}}
	return allocate.Allocate(allocate.Config{GiveWay: roomGiveWay}, st, time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC), pool, loads)
}

// A load that has not followed is counted at what it draws, and the next in
// order is turned down in its place: never a guaranteed draw, and the words
// name both.
// (REQ-LIMITED-FORCED-RUN-001.C1)
func TestAForcedRunTurnsDownTheNextInPlaceOfAnIgnorer(t *testing.T) {
	low, mid := roomLoad("low", 3, 2300), roomLoad("mid", 2, 2300)
	const limit = 2300 + 2300 + 1380
	t.Run("positive: a follower gives the room itself", func(t *testing.T) {
		res, _ := forcedAt(limit, allocate.State{}, forcedLoad(), mid, low)
		if res.Grants[2].CeilW != 1380 || res.Grants[1].CeilW != 2300 {
			t.Errorf("ceilings %v W and %v W, want the lowest turned down to its floor", res.Grants[1].CeilW, res.Grants[2].CeilW)
		}
	})
	t.Run("boundary: an ignorer is not counted on", func(t *testing.T) {
		low := low
		low.CmdW, low.NotFollowing = 1380, true
		res, _ := forcedAt(limit, allocate.State{}, forcedLoad(), mid, low)
		if res.Grants[1].CeilW != 1380 || res.Grants[2].CeilW != 1380 {
			t.Errorf("ceilings %v W and %v W, want the next turned down and the ignorer not raised", res.Grants[1].CeilW, res.Grants[2].CeilW)
		}
		if why := res.Grants[2].Why; !strings.Contains(why, "was asked to turn down and has not") {
			t.Errorf("the ignorer says %q", why)
		}
	})
	t.Run("near-miss: the next holds a guaranteed draw, and is untouched", func(t *testing.T) {
		low, mid := low, mid
		low.NotFollowing = true
		mid.GuaranteedW, mid.TakesSpare = 2300, false
		res, _ := forcedAt(limit-1, allocate.State{}, forcedLoad(), mid, low)
		if res.Grants[1].CeilW != 2300 {
			t.Errorf("the guaranteed load is at %v W, want it untouched", res.Grants[1].CeilW)
		}
		why := res.Grants[0].Why + res.Grants[0].Holder
		for _, want := range []string{"low was asked to turn down and has not.", "Power promised to mid is holding it."} {
			if !strings.Contains(why, want) {
				t.Errorf("the run says %q, want %q", why, want)
			}
		}
	})
}

// Members of one rank are turned down together, by their weights.
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME)
func TestAForcedRunTurnsDownOneRankTogetherByWeight(t *testing.T) {
	member := func(name string, weight, cmdW float64) allocate.Load {
		l := roomLoad(name, 2, cmdW)
		l.Weight = weight
		return l
	}
	for _, c := range []struct {
		name         string
		limitW       float64
		wa, wb, from float64
		wantA, wantB float64
	}{
		{"positive: alike, 1:1", runW + 4600, 1, 1, 3450, 2300, 2300},
		{"positive: 3:1", runW + 5520, 3, 1, 4600, 4140, 1380},
		{"near-miss: exact fit, nothing taken", runW + 6900, 1, 1, 3450, 3450, 3450},
		// Both step down, and the step's spare goes back in raise order.
		{"boundary: one watt short", runW + 6899, 1, 1, 3450, 3450, 3335},
	} {
		t.Run(c.name, func(t *testing.T) {
			res, _ := forcedAt(c.limitW, allocate.State{}, forcedLoad(), member("a", c.wa, c.from), member("b", c.wb, c.from))
			if a, b := res.Grants[1].CeilW, res.Grants[2].CeilW; a != c.wantA || b != c.wantB {
				t.Errorf("ceilings %v W and %v W, want %v W and %v W", a, b, c.wantA, c.wantB)
			}
		})
	}
}

// A load says turned down or off only where the run turned it down or off,
// and goes on saying so while it is held there.
// (REQ-LOSS-BY-CONSTRAINT-001.C1)
func TestOnlyALoadTheRunTurnedDownSaysSo(t *testing.T) {
	const limit = runW + 1840
	run := forcedLoad()
	run.CmdW, run.DrawW, run.CountA = runW, runW, runW/230
	t.Run("positive: turned down, and still saying so", func(t *testing.T) {
		res, st := forcedAt(limit, allocate.State{}, forcedLoad(), roomLoad("other", 2, 4600))
		if why := res.Grants[1].Why; why != "turned down to make room for run's forced run" {
			t.Errorf("it says %q", why)
		}
		res, _ = forcedAt(limit, st, run, roomLoad("other", 2, 1840))
		if why := res.Grants[1].Why; why != "turned down to make room for run's forced run" {
			t.Errorf("once at that level it says %q", why)
		}
	})
	t.Run("near-miss: one that starts beside a running run was never turned down", func(t *testing.T) {
		res, _ := forcedAt(limit, allocate.State{}, run, roomLoad("other", 2, 0))
		if why := res.Grants[1].Why; res.Grants[1].CeilW != 1840 || why != "held lower because of run's forced run" {
			t.Errorf("ceiling %v W, it says %q", res.Grants[1].CeilW, why)
		}
	})
	t.Run("boundary: one commanded and drawing nothing is named, as its command holds the room", func(t *testing.T) {
		idle := roomLoad("idle", 2, 1840)
		idle.DrawW, idle.Protected, idle.HeldBy = 0, true, "is held by its minimum on time"
		res, _ := forcedAt(2300, allocate.State{}, forcedLoad(), idle)
		if said := res.Grants[0].Holder; said != "idle is held by its minimum on time. It can start after that." {
			t.Errorf("the run says %q", said)
		}
	})
}

// A load that has not followed is held and told of the run only where what is
// free beside the run does not cover its claim; on or commanded off, with room
// enough it is left its own ceiling and reason.
// (REQ-LOSS-BY-CONSTRAINT-001.C1,
// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME)
func TestAnIgnorerIsToldOfARunOnlyWhereTheRunNeedsTheRoom(t *testing.T) {
	run := forcedLoad()
	run.CmdW, run.DrawW, run.CountA = runW, runW, runW/230
	for _, c := range []struct {
		name          string
		limitW, cmdW  float64
		claimW, drawW float64
		byRun         bool
	}{
		{"positive: ample room", 13800, 1380, 4600, 1380, false},
		{"positive: ample room, commanded off", 13800, 0, 4600, 0, false},
		{"boundary: the claim just fits", runW + 4600, 1380, 4600, 1380, false},
		{"near-miss: one step short", runW + 4485, 1380, 4600, 1380, true},
		{"commanded off with no room", runW + 100, 0, 4600, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			low := roomLoad("low", 3, c.cmdW)
			low.NotFollowing, low.ClaimW, low.DrawW, low.CountA = true, c.claimW, c.drawW, c.drawW/230
			alone, _ := forcedAt(c.limitW, allocate.State{}, low)
			res, _ := forcedAt(c.limitW, allocate.State{}, run, low)
			g := res.Grants[1]
			if said := strings.Contains(g.Why, "run's forced run"); said != c.byRun {
				t.Errorf("it says %q, want the run named %v", g.Why, c.byRun)
			}
			if !c.byRun && g.CeilW != alone.Grants[0].CeilW {
				t.Errorf("ceiling %v W beside the run, %v W without it", g.CeilW, alone.Grants[0].CeilW)
			}
		})
	}
}

// Only a load the run has lowered is said to be being turned down for it: one
// drawing above its command by its own choice is not.
// (REQ-LIMITED-FORCED-RUN-002.C1)
func TestOnlyALoadTheRunLoweredIsBeingTurnedDown(t *testing.T) {
	run := forcedLoad()
	run.CmdW, run.DrawW, run.CountA = 1380, 1380, 6
	own := roomLoad("own", 2, 1380)
	own.DrawW, own.CountA = 2300, 10
	res, _ := forcedAt(runW+1380+500, allocate.State{}, run, own)
	if said := res.Grants[0].Why + res.Grants[0].Holder; strings.Contains(said, "own is being turned down") {
		t.Errorf("the run says %q of a load it never lowered", said)
	}
}

// A load whose command holds the room is named whether or not it draws, with
// what ends the wait, and a satisfied load keeps its offer
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME,
// DEC-SATISFIED-LOAD-HOLDS-MINIMUM-OFFER-AND-PASSES-SPARE-DOWN).
func TestAForcedRunNamesAHolderThatDrawsNothing(t *testing.T) {
	car := roomLoad("car", 2, 1380)
	car.DrawW, car.CountA, car.Satisfied = 0, 1380.0/230, true
	run := forcedLoad()
	run.FloorW = 1380
	res, _ := forcedAt(runW, allocate.State{}, run, car)
	want := "car is not taking power and is still offered some so it can resume. It can start when car is stopped or unplugged."
	if res.Grants[1].CeilW != 1380 || res.Grants[0].Holder != want {
		t.Errorf("car at %v W, the run says %q", res.Grants[1].CeilW, res.Grants[0].Holder)
	}
	off := car
	off.CmdW, off.CountA = 0, 0
	if res, _ := forcedAt(runW, allocate.State{}, run, off); res.Grants[0].Holder != "" {
		t.Errorf("with nothing offered the run says %q", res.Grants[0].Holder)
	}
	promised := car
	promised.Satisfied, promised.GuaranteedW = false, 1380
	if res, _ := forcedAt(runW, allocate.State{}, run, promised); !strings.Contains(res.Grants[0].Holder, "Power promised to car is holding it.") {
		t.Errorf("with a promised draw the run says %q", res.Grants[0].Holder)
	}
}
