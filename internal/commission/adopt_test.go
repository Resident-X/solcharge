package commission_test

import (
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/commission"
)

// REQ-COMMISSIONING-ADOPT-001.C1, DEC-DEVICE-TYPE-FIXES-ONLY-WHAT-EVERY-DEVICE-SHARES:
// a limit is adopted only when it tightens: at the current value it passes
// (boundary), just under it is refused naming the loosening; a key no check
// proposes and an unknown class are refused.
func TestProposalEditsOnlyTightenALimit(t *testing.T) {
	tight := func(cur, prop string) commission.Proposal {
		return commission.Proposal{Changes: []commission.Change{{Path: "floor_a", Current: cur, Proposed: prop, Class: commission.ClassTightens}}}
	}
	for _, c := range []struct {
		p   commission.Proposal
		why string
	}{
		{tight("6", "7"), ""},
		{tight("6", "6"), ""},
		{tight("6", "5.99"), "loosen"},
		{tight("6", "x"), "loosen"},
		{commission.Proposal{}, "changes nothing"},
		{commission.Proposal{Changes: []commission.Change{{Path: "hard_limit_a", Class: commission.ClassCharacteristic}}}, "hard_limit_a"},
		{commission.Proposal{Changes: []commission.Change{{Path: "floor_a", Class: "other"}}}, "unknown class"},
		{commission.Proposal{Changes: []commission.Change{{Path: "floor_a", Class: commission.ClassCharacteristic}, {Path: "floor_a", Class: commission.ClassCharacteristic}}}, "more than once"},
	} {
		_, why := c.p.Edits()
		if (c.why == "") != (why == "") || !strings.Contains(why, c.why) {
			t.Errorf("%+v: %q, want %q", c.p, why, c.why)
		}
	}
}
