package core

import (
	"fmt"

	"github.com/Resident-X/solcharge/internal/core/continuous"
)

// The decision step runs in named phases, in this fixed order, for every load
// kind (DEC-CORE-PER-KIND-CONTROLLER, DEC-LAYERED-PURE-DECISION-CORE).
type phase int

const (
	// phaseObserve brings the step's memory up to date with the tick's inputs.
	phaseObserve phase = iota
	// phasePropose is the load kind's controller proposing a command, with
	// the kind-independent rules that lower or set it.
	phasePropose
	// phaseGate is the one protection gate over any stop or start proposed.
	phaseGate
	// phaseLimits is the hard limits, applied last, over the gate.
	phaseLimits
	// phaseRecord is the state and accounting the decision leaves behind.
	phaseRecord
)

var phaseNames = [...]string{"observe", "propose", "protection-gate", "hard-limits", "record"}

// String names the phase.
func (p phase) String() string { return phaseNames[p] }

// phases are the phases in the order the decision step runs them.
var phases = []phase{phaseObserve, phasePropose, phaseGate, phaseLimits, phaseRecord}

// ruleID names one rule that can set or override a command.
type ruleID int

// The rules, each with one entry in [precedence].
const (
	ruleLost ruleID = iota + 1
	ruleFault
	ruleAlternative
	ruleLimitReduction
	ruleUnavailable
	ruleRestartLost
	ruleRestartFault
	ruleCapReduction
	ruleImportCut
	ruleStale
	ruleFailSafe
	ruleFound
	ruleFloorHold
	ruleProtection
	ruleRequest
	ruleMinOffHold
	ruleController
)

// entry is one rule's place in the precedence table.
type entry struct {
	rule    ruleID
	binding Binding
	phase   phase
	// lowers marks a rule of the propose phase that can only lower the
	// proposal: the command is the lowest of the proposal and every such
	// rule in force, and the binding is the first of them, in table order,
	// that gives it. safety marks those that are safety holds, which a request
	// is named under.
	lowers, safety bool
	// limit, for a controller entry, is the limit of the kind's controller
	// whose binding this entry names.
	limit continuous.Limit
	// overTie lists the rules this one is named over on an equal command,
	// where it would otherwise be named under them.
	overTie []ruleID
}

// precedence is the one ordered table of every rule that can set or override
// a command, highest precedence first, in the order OBL-SAFETY-001.C15
// requires: hard limits, device protections, standing policy, one-off
// requests, the objective. Every binding a decision names comes from an entry
// here, and no rule overrides a command outside it. Entries of the same
// phase apply in table order.
var precedence = []entry{
	// Loss and fault handling, shared by every kind.
	{rule: ruleLost, binding: BindingLost, phase: phaseObserve},
	{rule: ruleFault, binding: BindingFault, phase: phasePropose},
	{rule: ruleAlternative, binding: BindingAlternative, phase: phaseRecord},
	// Hard limits.
	{rule: ruleLimitReduction, binding: BindingImportCap, phase: phaseLimits, overTie: []ruleID{ruleRequest, ruleProtection}},
	{rule: ruleUnavailable, binding: BindingUnavailable, phase: phasePropose},
	// Safety holds and reductions that only lower the proposal.
	{rule: ruleRestartLost, binding: BindingLost, phase: phasePropose, lowers: true, safety: true},
	{rule: ruleRestartFault, binding: BindingFault, phase: phasePropose, lowers: true, safety: true},
	{rule: ruleCapReduction, binding: BindingImportCap, phase: phasePropose, lowers: true},
	{rule: ruleImportCut, binding: BindingImportCut, phase: phasePropose, lowers: true},
	{rule: ruleStale, binding: BindingStale, phase: phasePropose, lowers: true},
	{rule: ruleFailSafe, binding: BindingFailSafe, phase: phasePropose, lowers: true, safety: true},
	{rule: ruleFound, binding: BindingUnconfirmed, phase: phasePropose, lowers: true},
	{rule: ruleFloorHold, binding: BindingNoSustainedSurplus, phase: phasePropose, lowers: true},
	// Device protections, then one-off requests.
	{rule: ruleProtection, binding: BindingProtection, phase: phaseGate},
	{rule: ruleRequest, binding: BindingRequest, phase: phasePropose},
	// Control tuning of the system's own, then the objective: the continuous
	// controller's limits.
	{rule: ruleMinOffHold, binding: BindingNoSustainedSurplus, phase: phasePropose},
	{rule: ruleController, binding: BindingNoSustainedSurplus, phase: phasePropose, limit: continuous.NotSustained},
	{rule: ruleController, binding: BindingLatest, phase: phasePropose, limit: continuous.Latest},
	{rule: ruleController, binding: BindingHysteresis, phase: phasePropose, limit: continuous.Hysteresis},
	{rule: ruleController, binding: BindingMaximum, phase: phasePropose, limit: continuous.Maximum},
	{rule: ruleController, binding: BindingUnconfirmed, phase: phasePropose, limit: continuous.Unconfirmed},
	{rule: ruleController, binding: BindingHeadroom, phase: phasePropose, limit: continuous.Headroom},
	{rule: ruleController, binding: BindingAwaitingLoadReading, phase: phasePropose, limit: continuous.Awaiting},
	{rule: ruleController, binding: BindingCycling, phase: phasePropose, limit: continuous.Cycling},
	{rule: ruleController, binding: BindingImportCap, phase: phasePropose, limit: continuous.ImportCap},
}

// entryOf is the table's entry for a rule that has exactly one.
func entryOf(id ruleID) entry {
	for _, e := range precedence {
		if e.rule == id {
			return e
		}
	}
	panic(fmt.Sprintf("core: rule %d has no precedence entry", id))
}

// bindingOfRule is the binding the table gives a rule.
func bindingOfRule(id ruleID) Binding { return entryOf(id).binding }

// limitBinding is the binding the table gives a limit the kind's controller
// reports. A limit with no entry is a defect caught by test
// (TestEveryControllerLimitHasABinding), never a silently unnamed binding.
func limitBinding(l continuous.Limit) Binding {
	for _, e := range precedence {
		if e.rule == ruleController && e.limit == l {
			return e.binding
		}
	}
	panic(fmt.Sprintf("core: controller limit %d has no binding", l))
}

// namedOverTie reports whether rule id is named over the binding b on an equal
// command, by its entry in the table.
func namedOverTie(id ruleID, b Binding) bool {
	for _, over := range entryOf(id).overTie {
		if bindingOfRule(over) == b {
			return true
		}
	}
	return false
}
