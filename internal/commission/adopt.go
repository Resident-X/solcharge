package commission

import (
	"fmt"
	"reflect"
	"strconv"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
)

// adoptable are the keys of a load's entry a proposal can change.
var adoptable = map[string]bool{"response_time": true, "resolution_a": true, "resolution_w": true,
	"step_a": true, "floor_a": true, "floor_w": true, "on_draw_w": true}

// Edits are the changes of the proposal as edits of its load's entry, or why
// the proposal cannot be adopted: it changes nothing, a value that is not one a
// check proposes, a class that is not known, or a limit that it would loosen.
// A limit only tightens: a step or floor is raised, never lowered
// (DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH,
// DEC-DEVICE-TYPE-FIXES-ONLY-WHAT-EVERY-DEVICE-SHARES).
func (p Proposal) Edits() ([]config.Edit, string) {
	if len(p.Changes) == 0 {
		return nil, "the proposal changes nothing"
	}
	seen := map[string]bool{}
	var out []config.Edit
	for _, c := range p.Changes {
		switch {
		case !adoptable[c.Path]:
			return nil, fmt.Sprintf("the proposal changes %s, which no check proposes a change to", c.Path)
		case seen[c.Path]:
			return nil, fmt.Sprintf("the proposal changes %s more than once", c.Path)
		case c.Class != ClassCharacteristic && c.Class != ClassTightens:
			return nil, fmt.Sprintf("the proposal's change to %s is of an unknown class %q", c.Path, c.Class)
		case c.Class == ClassTightens:
			cur, errC := strconv.ParseFloat(c.Current, 64)
			prop, errP := strconv.ParseFloat(c.Proposed, 64)
			if errC != nil || errP != nil || prop < cur {
				return nil, fmt.Sprintf("the proposal would loosen %s, from %s to %s, and a limit or protection is only ever tightened", c.Path, c.Current, c.Proposed)
			}
		}
		seen[c.Path] = true
		out = append(out, config.Edit{Key: c.Path, Value: c.Proposed})
	}
	return out, ""
}

// Applied says why an entry does not hold the values the proposal proposes,
// or "" where it holds each.
func (p Proposal) Applied(e Entry) string {
	for _, c := range p.Changes {
		var ok bool
		switch c.Path {
		case "response_time":
			d, err := time.ParseDuration(c.Proposed)
			ok = err == nil && time.Duration(e.ResponseTime) == d
		default:
			x, err := strconv.ParseFloat(c.Proposed, 64)
			got := map[string]float64{"resolution_a": e.Resolution, "resolution_w": e.Resolution, "step_a": e.StepA,
				"floor_a": e.Floor, "floor_w": e.Floor, "on_draw_w": e.Floor}[c.Path]
			ok = err == nil && got == x
		}
		if !ok {
			return fmt.Sprintf("the written entry does not hold %s as %s", c.Path, c.Proposed)
		}
	}
	return ""
}

// OnlyEntryChanged says why the loads of now are not those of was with only the
// named load's entry changed, or "" where they are.
func OnlyEntryChanged(was, now *config.Installation, name string) string {
	a, b := was.Loads(), now.Loads()
	if len(a) != len(b) {
		return "the written configuration describes another set of loads"
	}
	for i := range a {
		if a[i].Name != b[i].Name {
			return "the written configuration describes another set of loads"
		}
		if a[i].Name != name && !reflect.DeepEqual(EntryOf(a[i]), EntryOf(b[i])) {
			return fmt.Sprintf("the written configuration changed the entry of load %s, which the proposal does not", a[i].Name)
		}
	}
	return ""
}
