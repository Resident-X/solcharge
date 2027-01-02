package core

import (
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/Resident-X/solcharge/internal/core/allocate"
	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/onoff"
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

// phases are the phases in the order the decision step runs them
// ([tick.step] runs each).
var phases = []phase{phaseObserve, phasePropose, phaseGate, phaseLimits, phaseRecord}

// pipeline is the phases that make a proposal: the part of the step that may
// be run on a trial command, and not kept, to judge a resume.
var pipeline = phases[phasePropose : phaseLimits+1]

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
	ruleFloorLift
	ruleStandClamp
	ruleScheduledRun
	ruleNoDemand
	ruleAllocated
	ruleAllocProtected
	ruleAllocAwaiting
	ruleAllocGuaranteed
	ruleAllocHigher
	ruleAllocShared
	ruleAllocGiveWay
	ruleOneChange
	ruleBatteryHold
	ruleUncommissioned
	ruleSelfStopped
	ruleIdle
	ruleForcedRoom
	ruleAllocRoom
	ruleAllocCapRoom
	// ruleEnd is one past the last rule: each rule before it has an entry.
	ruleEnd
)

// limitKey names one limit of one kind's controller, by the kind's own number.
type limitKey struct {
	kind Kind
	n    int
}

// continuousLimit is the key of a limit of the continuous controller.
func continuousLimit(l continuous.Limit) limitKey { return limitKey{KindContinuous, int(l)} }

// lowerCtx is what a rule that lowers a proposal reads to say whether it
// applies and to what.
type lowerCtx struct {
	cfg  Config
	next *State
	// failSafeConfirmed is whether the load's device fail-safe is confirmed
	// armed; found whether it was found running at the first decision; fresh
	// whether the measurements the command relies on are.
	failSafeConfirmed, found, fresh bool
	// capRule is the peak-import reduction, computed in shared code from the
	// data for every kind (DEC-CORE-PER-KIND-CONTROLLER).
	capRule    rule
	reductions []reduction
	// What the stale-data hold reads: the command in force, whether the
	// load's own draw is fresh, the guaranteed draw, the level a forced run of
	// it is held at, and when the data went stale.
	cmdW         float64
	alloc        Allocation
	room         rule
	noDemand     bool
	drawFresh    bool
	allowanceW   float64
	guaranteedFn func(float64) float64
	now          time.Time
}

// reduction is the controller's reduction for rule id: none that applies when
// it gave none.
func (c lowerCtx) reduction(id ruleID) rule {
	for _, r := range c.reductions {
		if r.id == id {
			return r.rule
		}
	}
	return rule{}
}

// fromController is a rule the kind's controller gives.
func fromController(id ruleID) func(lowerCtx) rule {
	return func(c lowerCtx) rule { return c.reduction(id) }
}

// staleRule is the command while a measurement the command relies on is stale,
// for every kind (OBL-SAFETY-001.C1, OBL-SAFETY-001.C12): nothing is started or
// raised; with the load's own draw stale it is at most the floor, and with
// only the site's measurement stale at most the larger of the floor and the
// guaranteed draw's level (the kind's own, from its controller), so guaranteed
// draw already running continues. A load whose guaranteed draw is below its
// floor is stopped once the data has been stale for the configured grace.
func staleRule(c lowerCtx) rule {
	if c.fresh {
		return rule{}
	}
	if !(c.cmdW > 0) {
		return rule{on: true, w: 0}
	}
	most := c.cfg.Load.FloorW
	if c.drawFresh {
		most = c.guaranteedFn(c.allowanceW)
	}
	if !(c.allowanceW >= c.cfg.Load.FloorW) && c.now.Sub(c.next.StaleSince) >= c.cfg.StaleGrace {
		return rule{on: true, w: 0}
	}
	return rule{on: true, w: math.Min(c.cmdW, most)}
}

// restartHold holds the load at its floor on the restart whose reason is b.
func restartHold(b Binding) func(lowerCtx) rule {
	return func(c lowerCtx) rule {
		return rule{on: c.next.restartPending() && c.next.Restart == b, w: c.cfg.Load.FloorW}
	}
}

// allocCeiling is the allocator's ceiling on the load, in force while the
// allocator names this wait as what holds the load back.
func allocCeiling(w allocate.Wait) func(lowerCtx) rule {
	return func(c lowerCtx) rule {
		// A ceiling at the load's most holds nothing back, so it is not
		// named.
		return rule{on: c.alloc.Set && c.alloc.Wait == w && c.alloc.CeilW < c.cfg.CeilingW()-wattTolerance, w: c.alloc.CeilW}
	}
}

// claimKind is what a rule is to what a load claims of the room under the
// site's limits ([Config.ClaimW],
// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
type claimKind int

const (
	// claimBounds: a bound on the load's own level, which its claim is under.
	claimBounds claimKind = iota + 1
	// claimWaits: a wait that ends by itself, which lowers no claim.
	claimWaits
	// claimShared: what other loads or a site limit leave it, worked out from
	// the claims and never part of one.
	claimShared
)

// entry is one rule's place in the precedence table. An entry with no
// binding overrides a command without naming a constraint.
type entry struct {
	// claim says what the rule is to a load's claim of the site's room.
	claim   claimKind
	rule    ruleID
	binding Binding
	phase   phase
	// lower, where set, marks a rule of the propose phase that can only lower
	// the proposal and says what it lets the load draw and whether it applies:
	// the command is the lowest of the proposal and every such rule in force,
	// and the binding is the first of them, in table order, that gives it.
	// safety marks those that are safety holds, which a request is named under.
	lower  func(lowerCtx) rule
	safety bool
	// apply, for an entry of the hard-limits phase, is what applies it: the
	// phase runs each such entry's own, so no switch over a rule keeps the table
	// and the phase in step.
	apply func(*tick)
	// limit, for a controller entry, is the limit of the kind's controller
	// whose binding this entry names.
	limit limitKey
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
var precedence []entry

// The table is built at start, not in a package-level initialiser: its
// entries name the methods that apply them, which read the table.
func init() {
	precedence = []entry{
		// Loss and fault handling, shared by every kind.
		{claim: claimBounds, rule: ruleLost, binding: BindingLost, phase: phaseObserve},
		{claim: claimBounds, rule: ruleFault, binding: BindingFault, phase: phasePropose},
		{claim: claimBounds, rule: ruleAlternative, binding: BindingAlternative, phase: phaseRecord},
		// The load gate neither starts nor raises a load with no passing
		// commissioning check; the bar keeps it from taking room.
		{claim: claimBounds, rule: ruleUncommissioned, binding: BindingUncommissioned, phase: phaseRecord},
		// The other bars no rule above names ([tick.nameBar]).
		{claim: claimBounds, rule: ruleSelfStopped, binding: BindingSelfStopped, phase: phaseRecord},
		{claim: claimBounds, rule: ruleIdle, binding: BindingIdle, phase: phaseRecord},
		// Hard limits, then the overrides that settle the command under them: a
		// running load lifted to its floor, a standing command kept, neither ever
		// over the limit.
		{claim: claimShared, rule: ruleLimitReduction, binding: BindingImportCap, phase: phaseLimits, overTie: []ruleID{ruleRequest, ruleProtection},
			apply: (*tick).reduceForLimit},
		{claim: claimBounds, rule: ruleFloorLift, phase: phaseLimits, apply: (*tick).liftToFloor},
		{claim: claimBounds, rule: ruleStandClamp, phase: phaseLimits, apply: (*tick).clampToStanding},
		{claim: claimBounds, rule: ruleUnavailable, binding: BindingUnavailable, phase: phasePropose},
		// Safety holds and reductions that only lower the proposal.
		{claim: claimWaits, rule: ruleRestartLost, binding: BindingLost, phase: phasePropose, lower: restartHold(BindingLost), safety: true},
		{claim: claimWaits, rule: ruleRestartFault, binding: BindingFault, phase: phasePropose, lower: restartHold(BindingFault), safety: true},
		{claim: claimShared, rule: ruleCapReduction, binding: BindingImportCap, phase: phasePropose, lower: func(c lowerCtx) rule { return c.capRule }},
		{claim: claimShared, rule: ruleImportCut, binding: BindingImportCut, phase: phasePropose, lower: fromController(ruleImportCut)},
		{claim: claimWaits, rule: ruleStale, binding: BindingStale, phase: phasePropose,
			lower: staleRule},
		{claim: claimBounds, rule: ruleFailSafe, binding: BindingFailSafe, phase: phasePropose, safety: true,
			lower: func(c lowerCtx) rule { return rule{on: !c.failSafeConfirmed, w: c.cfg.Load.FloorW} }},
		{claim: claimBounds, rule: ruleFound, binding: BindingUnconfirmed, phase: phasePropose,
			lower: func(c lowerCtx) rule { return rule{on: c.found, w: c.cfg.Load.FloorW} }},
		{claim: claimWaits, rule: ruleFloorHold, binding: BindingNoSustainedSurplus, phase: phasePropose, lower: fromController(ruleFloorHold)},
		// No standing demand covers the time: off, within the protections below.
		{claim: claimBounds, rule: ruleNoDemand, binding: BindingNoDemand, phase: phasePropose,
			lower: func(c lowerCtx) rule { return rule{on: c.noDemand, w: 0} }},
		// A forced run held to the highest step the site's hard limit leaves room
		// for (DEC-LIMITED-FORCED-RUN-RUNS-AT-WHAT-FITS).
		{claim: claimShared, rule: ruleForcedRoom, binding: BindingSiteHardLimit, phase: phasePropose,
			lower: func(c lowerCtx) rule { return c.room }},
		// The cross-load allocator's ceiling, named by what holds the load back
		// (DEC-GUARANTEED-DRAW-TAKES-SURPLUS-FIRST).
		{claim: claimWaits, rule: ruleAllocAwaiting, binding: BindingAwaitingLoadReading, phase: phasePropose, lower: allocCeiling(allocate.WaitAwaiting)},
		{claim: claimShared, rule: ruleAllocGuaranteed, binding: BindingGuaranteedDraw, phase: phasePropose, lower: allocCeiling(allocate.WaitGuaranteed)},
		{claim: claimShared, rule: ruleAllocHigher, binding: BindingHigherRank, phase: phasePropose, lower: allocCeiling(allocate.WaitPriority)},
		{claim: claimShared, rule: ruleAllocShared, binding: BindingSharedRank, phase: phasePropose, lower: allocCeiling(allocate.WaitShared)},
		{claim: claimWaits, rule: ruleAllocGiveWay, binding: BindingGiveWay, phase: phasePropose, lower: allocCeiling(allocate.WaitGiveWay)},
		{claim: claimShared, rule: ruleAllocRoom, binding: BindingSiteHardLimit, phase: phasePropose, lower: allocCeiling(allocate.WaitRoom)},
		{claim: claimShared, rule: ruleAllocCapRoom, binding: BindingImportCap, phase: phasePropose, lower: allocCeiling(allocate.WaitCapRoom)},
		// An off load a device protection holds, with surplus that would start
		// it: the ceiling is the allocator's as ever, and the protection is named
		// (JRN-REVIEW-ENERGY-001.C1).
		{claim: claimShared, rule: ruleAllocProtected, binding: BindingProtection, phase: phasePropose, lower: allocCeiling(allocate.WaitProtection)},
		{claim: claimShared, rule: ruleAllocated, binding: BindingLatest, phase: phasePropose, lower: allocCeiling(allocate.WaitNone)},
		// A raise or start the loop holds back for the one change a step allows
		// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
		{claim: claimWaits, rule: ruleOneChange, binding: BindingOneChange, phase: phaseRecord},
		// A demand the standing policy keeps off a discharging battery draws
		// only surplus: its guaranteed draw is withheld at its source
		// ([Config.guaranteedDraw]), and this names it where that is what holds
		// the load back (REQ-BATTERY-DRAW-001.C4).
		{claim: claimShared, rule: ruleBatteryHold, binding: BindingBattery, phase: phaseRecord},
		// Device protections, then one-off requests, then the standing policy's
		// scheduled forced runs (a request outranks a scheduled run).
		{claim: claimBounds, rule: ruleProtection, binding: BindingProtection, phase: phaseGate},
		{claim: claimBounds, rule: ruleRequest, binding: BindingRequest, phase: phasePropose},
		{claim: claimBounds, rule: ruleScheduledRun, binding: BindingScheduledRun, phase: phasePropose},
		// Control tuning of the system's own, then the objective: the continuous
		// controller's limits.
		{claim: claimWaits, rule: ruleMinOffHold, binding: BindingNoSustainedSurplus, phase: phasePropose},
		{claim: claimWaits, rule: ruleController, binding: BindingNoSustainedSurplus, phase: phasePropose, limit: continuousLimit(continuous.NotSustained)},
		{claim: claimWaits, rule: ruleController, binding: BindingLatest, phase: phasePropose, limit: continuousLimit(continuous.Latest)},
		{claim: claimWaits, rule: ruleController, binding: BindingHysteresis, phase: phasePropose, limit: continuousLimit(continuous.Hysteresis)},
		{claim: claimBounds, rule: ruleController, binding: BindingMaximum, phase: phasePropose, limit: continuousLimit(continuous.Maximum), overTie: []ruleID{ruleAllocated}},
		{claim: claimBounds, rule: ruleController, binding: BindingUnconfirmed, phase: phasePropose, limit: continuousLimit(continuous.Unconfirmed)},
		{claim: claimBounds, rule: ruleController, binding: BindingHeadroom, phase: phasePropose, limit: continuousLimit(continuous.Headroom)},
		{claim: claimWaits, rule: ruleController, binding: BindingAwaitingLoadReading, phase: phasePropose, limit: continuousLimit(continuous.Awaiting)},
		{claim: claimBounds, rule: ruleController, binding: BindingCycling, phase: phasePropose, limit: continuousLimit(continuous.Cycling)},
		{claim: claimShared, rule: ruleController, binding: BindingImportCap, phase: phasePropose, limit: continuousLimit(continuous.ImportCap)},
		// The on/off controller's limits.
		{claim: claimWaits, rule: ruleController, binding: BindingNoSustainedSurplus, phase: phasePropose, limit: onOffLimit(onoff.NotSustained)},
		{claim: claimWaits, rule: ruleController, binding: BindingLatest, phase: phasePropose, limit: onOffLimit(onoff.Latest)},
		{claim: claimBounds, rule: ruleController, binding: BindingUnconfirmed, phase: phasePropose, limit: onOffLimit(onoff.Unconfirmed)},
		{claim: claimWaits, rule: ruleController, binding: BindingAwaitingLoadReading, phase: phasePropose, limit: onOffLimit(onoff.Awaiting)},
		{claim: claimShared, rule: ruleController, binding: BindingImportCap, phase: phasePropose, limit: onOffLimit(onoff.ImportCap)},
		{claim: claimBounds, rule: ruleController, binding: BindingMaximum, phase: phasePropose, limit: onOffLimit(onoff.Running), overTie: []ruleID{ruleAllocated}},
	}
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
func limitBinding(l limitKey) Binding {
	for _, e := range precedence {
		if e.rule == ruleController && e.limit == l {
			return e.binding
		}
	}
	panic(fmt.Sprintf("core: controller limit %d of kind %d has no binding", l.n, l.kind))
}

// controllerNamedOver reports whether the binding b the kind's controller gave
// the base command is named over rule id, the first that lowers to the same
// command, by the controller's entry in the table: a load at its own maximum
// is named so over the allocator's plain ceiling at that same level.
func controllerNamedOver(b Binding, id ruleID) bool {
	for _, e := range precedence {
		if e.rule == ruleController && e.binding == b && slices.Contains(e.overTie, id) {
			return true
		}
	}
	return false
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
