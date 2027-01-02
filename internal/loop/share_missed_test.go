package loop

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
)

// sheds records the share each load is told, and lowers its command.
type sheds struct{ told *core.Inputs }

func (s sheds) Decide(_ core.Config, in core.Inputs, prev core.State, _ time.Time) (core.Decision, core.State) {
	*s.told = in
	return core.Decision{Command: core.Level(prev.Command.W() - 500)}, prev
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a load that has not
// followed is counted on for nothing by the next: not its spare, and not what
// it is asked again in the same decision.
func TestALoadThatHasNotFollowedIsCountedOnForNothing(t *testing.T) {
	now := coretest.At(time.Minute)
	for _, missed := range []bool{false, true} {
		var told [2]core.Inputs
		names := []string{"first", "second"}
		l := &Loop{steps: map[string]Step{}, lastD: map[string]core.Decision{}}
		ps := make([]pending, 2)
		for i, name := range names {
			in := coretest.Fresh(now)
			in.LoadDraw.Value = 3000
			ps[i] = pending{name: name, cfg: coretest.Cfg, in: in,
				prev: core.State{Command: core.Level(3000), Missed: missed && i == 0, MissedMarginW: 50}}
			if missed && i == 0 {
				ps[i].prev.Command = core.Level(2000)
			}
			l.steps[name] = sheds{told: &told[i]}
		}
		l.decideShared(ps, []int{0, 1}, now)
		s := told[1].Shed
		if given := s.GivenW > 0; given == missed {
			t.Errorf("missed %v: the next is told %v W is being given", missed, s.GivenW)
		}
		l.decideShared(ps, []int{1, 0}, now)
		if others := len(told[1].Shed.Others); (others == 1) == missed {
			t.Errorf("missed %v: the next is told of %d other loads to turn down", missed, others)
		}
	}
}

func (sheds) Dropped() {}

func (sheds) Passed(core.Config, core.Inputs, time.Time, core.Command, bool) {}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: what gives way before a
// load is every other load's power above its floor, and the floor of a
// lower-ranked load that may be stopped; never an equal's or a higher-ranked
// load's floor, and nothing of a load that has not followed.
func TestWhatGivesWayBeforeALoad(t *testing.T) {
	now := coretest.At(time.Minute)
	floorW := coretest.Cfg.Load.FloorW
	const drawW = 3000.0
	for _, c := range []struct {
		name          string
		equal, missed bool
		held          bool
		// wantLow and wantHigh are what gives way before the first-given
		// load (the lower-ranked) and before the other.
		wantLow, wantHigh float64
	}{
		{name: "two ranks: the higher's spare goes before the lower, all of the lower before the higher", wantLow: drawW - floorW, wantHigh: drawW},
		{name: "one rank: only spare", equal: true, wantLow: drawW - floorW, wantHigh: drawW - floorW},
		{name: "the lower has not followed", missed: true, wantLow: drawW - floorW},
		{name: "the lower may not be stopped", held: true, wantLow: drawW - floorW, wantHigh: drawW - floorW},
	} {
		var told [2]core.Inputs
		l := &Loop{steps: map[string]Step{}, lastD: map[string]core.Decision{}}
		ps := make([]pending, 2)
		for i, name := range []string{"low", "high"} {
			in := coretest.Fresh(now)
			in.LoadDraw.Value = drawW
			if !c.equal {
				in.Alloc.Rank = 2 - i
			}
			ps[i] = pending{name: name, cfg: coretest.Cfg, in: in, prev: core.State{Command: core.Level(drawW)}}
			l.steps[name] = sheds{told: &told[i]}
		}
		if c.missed {
			ps[0].prev = core.State{Command: core.Level(2000), Missed: true, MissedMarginW: 50}
		}
		if c.held {
			l.lastD["low"] = core.Decision{Hold: &core.ProtectionHold{What: protect.HoldMinOn, Ends: now.Add(time.Minute)}}
		}
		l.decideShared(ps, []int{0, 1}, now)
		if low, high := told[0].Shed.YieldW, told[1].Shed.YieldW; low != c.wantLow || high != c.wantHigh {
			t.Errorf("%s: %v W before the lower and %v W before the higher, want %v and %v", c.name, low, high, c.wantLow, c.wantHigh)
		}
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME,
// REQ-CAP-REDUCTION-001.C3: a load decided after one holding guaranteed draw
// is still told of that draw, so it gives its surplus inside its interval
// between reductions.
func TestADecidedLoadsGuaranteedDrawIsStillTold(t *testing.T) {
	now := coretest.At(time.Minute)
	var told [2]core.Inputs
	l := &Loop{steps: map[string]Step{}, lastD: map[string]core.Decision{}}
	ps := make([]pending, 2)
	for i, name := range []string{"guaranteed", "surplus"} {
		in := coretest.Fresh(now)
		in.LoadDraw.Value = 3000
		if i == 0 {
			in.AllowanceW = 3000
		}
		ps[i] = pending{name: name, cfg: coretest.Cfg, in: in, prev: core.State{Command: core.Level(3000)}}
		l.steps[name] = sheds{told: &told[i]}
	}
	l.decideShared(ps, []int{0, 1}, now)
	others := told[1].Shed.Others
	if len(others) != 1 || others[0].LevelW-others[0].SpareW-others[0].FloorW <= 0 {
		t.Errorf("the load decided next is told %+v, want the guaranteed draw of the first", others)
	}
}
