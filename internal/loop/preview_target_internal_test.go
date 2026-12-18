package loop

import (
	"testing"

	"github.com/Resident-X/solcharge/internal/core/demand"
)

// OBL-USABILITY-001.C3: a previewed target that no one-off target is served
// for is answered as changing nothing, never as a target of zero. The case is
// not reachable from the exported API (an admitted target is always served),
// so it is pinned here at the step that finds the one-off target.
func TestAPreviewedTargetWithNoOneOffServedChangesNothing(t *testing.T) {
	var p RequestPreview
	if _, ok := oneOffServed(&p, []demand.Served{{Key: "standing", TargetWh: 5000}}); ok || !p.NoChange || p.TargetWh != 0 {
		t.Errorf("no one-off served gave %+v, want it to change nothing with no target", p)
	}
	p = RequestPreview{}
	s, ok := oneOffServed(&p, []demand.Served{{Key: "standing"}, {Key: "one-off", OneOff: true, TargetWh: 3000}})
	if !ok || p.NoChange || s.TargetWh != 3000 {
		t.Errorf("a served one-off gave %+v %+v, want its target and a change", s, p)
	}
}
