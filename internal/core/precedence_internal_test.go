package core

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/continuous"
)

// DEC-CORE-PER-KIND-CONTROLLER: every binding the core can report has an
// entry in the one precedence table, and every entry names a documented
// binding, so a binding added without its entry (or the reverse) fails here.
func TestEveryBindingHasAPrecedenceEntry(t *testing.T) {
	documented := Bindings()
	for _, b := range documented {
		if !slices.ContainsFunc(precedence, func(e entry) bool { return e.binding == b }) {
			t.Errorf("binding %q has no entry in the precedence table", b)
		}
	}
	for _, e := range precedence {
		if !slices.Contains(documented, e.binding) {
			t.Errorf("table entry %d names %q, which is not a documented binding", e.rule, e.binding)
		}
	}
}

// DEC-CORE-PER-KIND-CONTROLLER: a limit a controller reports has a binding,
// never a silently unnamed one: every limit of the continuous controller
// resolves through the table, and one with no entry is refused loudly.
func TestEveryControllerLimitHasABinding(t *testing.T) {
	limits := continuous.Limits()
	for i, l := range limits {
		if int(l) != i+1 {
			t.Fatalf("Limits() is not the contiguous set of limits: %v", limits)
		}
		if b := limitBinding(l); b == "" || !slices.Contains(Bindings(), b) {
			t.Errorf("limit %d has binding %q", l, b)
		}
		n := 0
		for _, e := range precedence {
			if e.rule == ruleController && e.limit == l {
				n++
			}
		}
		if n != 1 {
			t.Errorf("limit %d has %d table entries, want exactly one", l, n)
		}
	}
	defer func() {
		if recover() == nil {
			t.Errorf("a limit with no binding was named instead of refused")
		}
	}()
	limitBinding(continuous.Limit(len(limits) + 1))
}

// OBL-SAFETY-001.C15: the table orders the rules hard limits first, then
// device protections, standing policy, one-off requests and the objective;
// each rule has exactly one entry per binding it can name, and the phases run
// in their fixed order.
func TestPrecedenceTableOrderAndPhases(t *testing.T) {
	at := func(id ruleID) int {
		return slices.IndexFunc(precedence, func(e entry) bool { return e.rule == id })
	}
	order := []ruleID{ruleLimitReduction, ruleRestartLost, ruleStale, ruleProtection, ruleRequest, ruleMinOffHold, ruleController}
	for i := 1; i < len(order); i++ {
		if at(order[i-1]) >= at(order[i]) {
			t.Errorf("rule %d does not precede rule %d in the table", order[i-1], order[i])
		}
	}
	if want := []phase{phaseObserve, phasePropose, phaseGate, phaseLimits, phaseRecord}; !slices.Equal(phases, want) {
		t.Errorf("phases %v run out of order", phases)
	}
	seen := map[phase]bool{}
	for _, e := range precedence {
		seen[e.phase] = true
		if e.rule != ruleController && slices.ContainsFunc(precedence, func(o entry) bool {
			return o.rule == e.rule && o.binding != e.binding
		}) {
			t.Errorf("rule %d has entries naming different bindings", e.rule)
		}
	}
	for _, p := range phases {
		if !seen[p] {
			t.Errorf("phase %s has no rule in the table", p)
		}
	}
	var lowering []ruleID
	for _, e := range precedence {
		if e.lowers {
			lowering = append(lowering, e.rule)
		}
	}
	want := []ruleID{ruleRestartLost, ruleRestartFault, ruleCapReduction, ruleImportCut, ruleStale, ruleFailSafe, ruleFound, ruleFloorHold}
	if !slices.Equal(lowering, want) {
		t.Errorf("the rules that lower a proposal apply in order %v, want %v", lowering, want)
	}
}

// stubController is a second kind of controller: it proposes what it is told,
// to show the shared rules and the table's naming apply to any controller.
type stubController struct {
	p kindProposal
}

func (s stubController) propose(Inputs, float64, *State, bool, bool, time.Time) kindProposal {
	return s.p
}
func (s stubController) requestLevel(g float64) float64 { return g }
func (s stubController) quantize(w float64) float64     { return w }

// DEC-CORE-PER-KIND-CONTROLLER: the controller only proposes. The rules that
// do not depend on the kind (fail-safe, restart, stale data, requests) lower
// or set its proposal and the binding comes from the table, whichever
// controller proposed it; its own reductions are named by the table too.
func TestSharedRulesApplyToAnyController(t *testing.T) {
	const floor = 1400
	cfg := Config{Load: Load{FloorW: floor}}
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cutState := continuous.State{CutW: 123}
	proposal := kindProposal{
		base:     rule{on: true, w: 5000, binding: BindingLatest},
		state:    continuous.State{},
		cutState: cutState,
	}
	fresh := Inputs{FailSafeConfirmed: true, Available: true}
	cases := []struct {
		name      string
		mod       func(*Inputs, *State, *kindProposal, *bool)
		cmdW      float64
		wantW     float64
		want      Binding
		wantState continuous.State
	}{
		{"the controller's own proposal and binding stand", func(*Inputs, *State, *kindProposal, *bool) {}, 0, 5000, BindingLatest, continuous.State{}},
		{"an unconfirmed fail-safe holds any kind at its floor", func(in *Inputs, _ *State, _ *kindProposal, _ *bool) { in.FailSafeConfirmed = false }, 0, floor, BindingFailSafe, continuous.State{}},
		{"the restart after a lost link holds any kind at its floor", func(_ *Inputs, n *State, _ *kindProposal, _ *bool) { n.Restart = BindingLost }, 0, floor, BindingLost, continuous.State{}},
		{"the restart after a fault holds any kind at its floor", func(_ *Inputs, n *State, _ *kindProposal, _ *bool) { n.Restart = BindingFault }, 0, floor, BindingFault, continuous.State{}},
		{"stale data names itself over the controller's binding", func(_ *Inputs, _ *State, _ *kindProposal, fresh *bool) { *fresh = false }, 0, 5000, BindingStale, continuous.State{}},
		{"a stop request sets any kind off", func(in *Inputs, _ *State, _ *kindProposal, _ *bool) { in.Request = Request{Kind: RequestStop} }, 3000, 0, BindingRequest, continuous.State{}},
		{"a forced run is held at the level the controller gives it", func(in *Inputs, _ *State, _ *kindProposal, _ *bool) {
			in.Request = Request{Kind: RequestForced, W: 2200}
		}, 0, 2200, BindingRequest, continuous.State{}},
		{"the kind's own cut is named and its record kept where it sets the command", func(_ *Inputs, _ *State, p *kindProposal, _ *bool) { p.importCut = rule{on: true, w: 2000} }, 3000, 2000, BindingImportCut, cutState},
		{"a lower floor hold leaves no cut record", func(_ *Inputs, _ *State, p *kindProposal, _ *bool) {
			p.importCut = rule{on: true, w: 2000}
			p.floorHold = rule{on: true, w: floor}
		}, 3000, floor, BindingNoSustainedSurplus, continuous.State{}},
		{"the kind's cap reduction is named before its cut at the same level", func(_ *Inputs, _ *State, p *kindProposal, _ *bool) {
			p.capReduction = rule{on: true, w: 2000}
			p.importCut = rule{on: true, w: 2000}
		}, 3000, 2000, BindingImportCap, cutState},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in, next, p, fresh := fresh, State{}, proposal, true
			c.mod(&in, &next, &p, &fresh)
			d, st := decideAvailable(cfg, stubController{p}, in, c.cmdW, false, &next, fresh, fresh, now)
			if d.Command != Level(c.wantW) || d.Binding != c.want {
				t.Errorf("decided %v by %q, want %v W by %q", d.Command, d.Binding, c.wantW, c.want)
			}
			if !reflect.DeepEqual(st, c.wantState) {
				t.Errorf("controller state %+v, want %+v", st, c.wantState)
			}
		})
	}
}

// DEC-CORE-PER-KIND-CONTROLLER: the one hard limit is applied last, over the
// gate, and the table names it over a request and a device protection on an
// equal command but not over the safety holds.
func TestHardLimitIsNamedOverTheRulesTheTableListsOnATie(t *testing.T) {
	for _, over := range []Binding{BindingRequest, BindingProtection} {
		if !namedOverTie(ruleLimitReduction, over) {
			t.Errorf("the import limit is not named over %q on a tie", over)
		}
	}
	for _, under := range []Binding{BindingStale, BindingLost, BindingFailSafe, BindingUnconfirmed, BindingLatest} {
		if namedOverTie(ruleLimitReduction, under) {
			t.Errorf("the import limit is named over %q on a tie", under)
		}
	}
}
