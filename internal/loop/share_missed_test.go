package loop

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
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
