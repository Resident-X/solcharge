package core_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/allocate"
	"github.com/Resident-X/solcharge/internal/core/coretest"
)

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a command is down by the
// underdraw headroom alone by the level the headroom sets, not by the limit the
// decision names. The load, capped at 3000 W of draw, slows to 2000 W, and the
// allocator's ceiling is applied on the same decision, which names it.
//   - Positive: its ceiling at the headroom level, the reserve share.
//   - Boundary: a watt over a step under the level.
//   - Near-miss: a whole step under the level.
func TestACommandAtTheHeadroomLevelIsDownByTheHeadroomWhateverIsNamed(t *testing.T) {
	const slowedW = 2000.0
	c := coretest.Cfg
	level := slowedW + c.Control.HeadroomW
	for _, tc := range []struct {
		name  string
		ceilW float64
		want  bool
	}{
		{"the reserve share", level, true},
		{"less than a step under", level - c.Control.StepW + 1, true},
		{"a step under", level - c.Control.StepW, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := coretest.NewLoop(t, c)
			l.SurplusW, l.CapW = 9000, 3000
			l.Run(5 * time.Minute)
			if l.D.Binding != core.BindingHeadroom || !l.St.ByHeadroom {
				t.Fatalf("premise: the load held to its draw plus the headroom: %+v", l.D)
			}
			before := l.D.Command.W()
			l.CapW = slowedW
			l.In.Alloc = core.Allocation{Set: true, Grant: allocate.Grant{CeilW: tc.ceilW}}
			for i := 0; l.D.Command.W() >= before; i++ {
				if i > 20 {
					t.Fatalf("premise: the command never followed the draw down: %+v", l.D)
				}
				l.Tick()
			}
			if tc.ceilW == level && l.D.Binding != core.BindingHeadroom {
				t.Fatalf("premise: a load drawing less than offered names its headroom on the tie: %+v", l.D)
			}
			if l.St.ByHeadroom != tc.want {
				t.Errorf("a command of %v W against a headroom level of %v W: by the headroom %v, want %v", l.D.Command.W(), level, l.St.ByHeadroom, tc.want)
			}
		})
	}
}
