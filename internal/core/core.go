// Package core is the decision step for a controlled load. It is
// pure: configuration, the inputs injected for one tick, the previous state
// and the current time go in; the command, its binding constraint and the
// next state come out. It performs no input or output and reads no clock, and
// it depends only on the layers below it: the continuous-load controller, the
// declared device protections and the site layer.
//
// It decides one tick at a time: a reading that arrives between ticks is used
// at the next tick, and no two acts interleave within one decision.
//
// # Phases and precedence
//
// For every load kind the decision step runs in named phases, in this fixed
// order: observe the inputs, propose a command, apply the protection gate,
// apply the hard limits, then record state and accounting
// (DEC-CORE-PER-KIND-CONTROLLER). Each load kind supplies a controller that
// proposes a command and the binding that set it; the rules that do not depend
// on the kind (the protection gate, lost and fault handling, retries, the
// import limit and accounting) run once, in shared code. Every rule that can
// set or override a command has exactly one entry in one ordered precedence
// table, in the order OBL-SAFETY-001.C15 requires, and the binding a decision
// names comes from that entry. A command states which kind of instruction it
// is and its level ([Level], [Hold], [NoCommand]).
//
// # Binding constraints
//
// Every decision names exactly one binding constraint, the one constraint
// that set its command (DEF-BINDING-CONSTRAINT). The set is documented here
// and grows as later work adds rules:
//
//   - [BindingLost] ("lost-link"): the load has not reported for the
//     configured loss bound, so it is lost: it is not commanded
//     ([Command.None]) and its own device fail-safe governs it. It is not cut
//     either, since it cannot be commanded. It is named on the first decision
//     after the loss too, where the resume at no more than the floor sets the
//     command, and on any later decision until the load is next commanded to
//     run, where that cap sets it.
//
//   - [BindingFault] ("fault"): the load reports a fault, so it is stopped. A
//     faulted load has left its running state by itself, so its declared
//     protections do not hold the stop, and the stop counts toward its
//     declared limit on stops. It is named too after the fault clears, where
//     the restart at no more than the floor sets the command.
//
//   - [BindingFailSafe] ("fail-safe-unconfirmed"): the load's device
//     fail-safe is not confirmed armed, so it is commanded at no more than its
//     floor, a forced run included (DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR).
//
//   - [BindingImportCap] ("import-cap"): an import cap, the site's import
//     limit or the standing policy's peak-import cap, set the command.
//     Measured import has stayed above the lowest cap in force for the
//     configured time, and the command is reduced by at least the excess it
//     shows, to off where that leaves less than the floor; or the headroom
//     between the latest measured import and that cap holds a start or rise
//     back, or holds a start off where it is below the floor.
//
//   - [BindingSiteHardLimit] ("site-hard-limit"): the site's hard limit holds
//     a forced run below its power or off, by the room the other loads leave
//     it or as the most the load may be given ([ForcedLimit]).
//
//   - [BindingImportCut] ("import-cut"): a fresh site measurement shows
//     import beyond the load's entitlement, and the command is cut, in
//     response to that measurement alone, to bring the balance it shows to
//     the export margin, or to the import the guaranteed draw entitles,
//     never below the larger of the floor and the guaranteed draw. It goes
//     ahead, and is named, while the load's own draw measurement is stale.
//
//   - [BindingStale] ("stale-measurements"): a measurement the command relies
//     on (the site's grid measurement or the load's own draw) is stale or
//     missing, so nothing is started or raised. While the load's own draw is
//     stale the command is held or lowered to at most the lower of the
//     previous command and the floor; while only the site's measurement is
//     stale, to at most the larger of the floor and the guaranteed draw
//     rounded up to the load's step, so guaranteed draw already running
//     continues. A load whose guaranteed
//     draw is below its floor, none included, is stopped once the data has
//     been stale for the configured grace. It is named too while a load
//     whose run state is unknown is held to its protections (Command.Keep),
//     since its draw is not measured.
//
//   - [BindingUnavailable] ("unavailable"): the load is unavailable (for
//     example, a charger with no vehicle plugged in), so it is off and is not
//     started, whatever its measurements say. It has left its running state
//     by itself, so its declared protections do not hold the command to off,
//     and that stop counts toward its declared limit on stops. While a fresh
//     draw above the tolerance shows it still running, a command to off is a
//     stop the protections gate like any other.
//
//   - [BindingNoSustainedSurplus] ("no-sustained-surplus"): surplus is not
//     sustained. Every measurement the command relies on is fresh, but
//     surplus has not been sustained long enough: for a start, at the floor
//     (its recent mean with the hysteresis) for the configured start time;
//     for a rise, at the level plus the hysteresis for the time a rise of its
//     size needs. The previous command is held, or raised only as far as the
//     evidence reaches. Or surplus, with the grid draw the guaranteed draw
//     entitles, no longer sustains the floor of a running load whose
//     guaranteed draw is below it: the load is held at its floor through the
//     spell, and stopped once the spell's unintended import reaches the
//     configured amount or the spell the configured time. Or the configured
//     minimum off hold, control tuning, holds an automatic start from surplus
//     alone after the core stopped the load on its own.
//
//   - [BindingCycling] ("cycling-house-load"): after the configured number of
//     similar import-prompted cuts at short intervals the house load is
//     treated as cycling, and the hold below the load's level before the step
//     holds a start or rise back, until the swing subsides.
//
//   - [BindingLatest] ("latest-measurement"): the newest site measurement,
//     less the configured export margin, supports no higher level.
//
//   - [BindingHysteresis] ("rise-hysteresis"): surplus would support a higher
//     level only without the configured hysteresis above it.
//
//   - [BindingMaximum] ("load-maximum"): the load is at its configured
//     maximum.
//
//   - [BindingUnconfirmed] ("unconfirmed-change"): the load's last change is
//     not yet confirmed by a measurement of its own draw taken more than its
//     declared response time after the change and within the configured
//     tolerance of its command; or the newest site measurement the decision
//     can use was taken mid-change. The command is held.
//
//   - [BindingAwaitingLoadReading] ("awaiting-load-reading"): waiting for the
//     load's meter. The grid meter and the load's meter report at different
//     moments, and the load can change its own draw in between, so a site
//     measurement counts towards a start or rise only once the load's own
//     draw has been measured after it. A newer site measurement is waiting
//     for that, and it could start or raise the load further. The command is
//     held, or raised only as far as the earlier measurements support, until
//     the load's next measurement, which ends the wait.
//
//   - [BindingHeadroom] ("underdraw-headroom"): the load has drawn less than
//     commanded, beyond the configured tolerance, for the configured time, so
//     its command is capped at the higher of its floor and its measured draw
//     plus the configured headroom. The cap never goes below the floor: a
//     load drawing less than its floor keeps its floor offer, since the only
//     lower level is off, and going off is for draw that surplus no longer
//     justifies, not for a load that takes too little.
//
//   - [BindingRequest] ("request"): a one-off request sets the command: a stop
//     request, which stops the load at the next decision, or a forced run,
//     which starts or raises the load to its set power at once, whatever the
//     surplus and without waiting on any hold of the system's own, and holds
//     it there rather than rising above it on surplus.
//
//   - [BindingScheduledRun] ("scheduled-run"): a scheduled forced run of the
//     standing policy sets the command: the load is started or raised to the
//     run's set power at once, whatever the surplus, and held there rather
//     than rising above it on surplus. It ends when its window ends or its
//     bound (a running time or an amount of energy) is reached, whichever
//     comes first, and the load then takes what its remaining standing
//     demands entitle, or is off. A one-off request outranks it.
//
//   - [BindingNoDemand] ("no-demand"): the load has standing demands and none
//     covers this time (its window has not begun or has ended, or the targets
//     of those in their windows are reached), so the load is off, within its
//     device protections, until a demand covers it again.
//
//   - [BindingProtection] ("device-protection"): a protection the load's
//     device type declares holds the command where the core would otherwise
//     change it: a stop inside the minimum on time, or beyond the limit on
//     stops within its period, is deferred with the load held at its floor;
//     a start inside the minimum off time is refused. Only import above the
//     site's import limit passes them, reducing the load to off where needed;
//     import above the peak-import cap reduces it only as they allow.
//
//   - [BindingAlternative] ("alternative-reduction"): the load refused, or did
//     not follow within its declared response time, a command that reduced
//     or stopped its draw, and the reduction is pursued by the alternative
//     means its device type declares. It stays engaged, holding the load to
//     the command, until the core decides a higher draw.
//
// A lost link is named over every other binding constraint, and a fault over
// all but the lost link, the alternative reduction included. Where several of
// the rules for import cuts, caps and holds give a decision's command, it
// names one, in this order: the resume after a lost link or the restart after
// a fault, a cap reduction, an import cut on a fresh site measurement, stale
// data, the unconfirmed fail-safe, the floor hold, the cycling hold, then the
// import cap limiting a start or rise. A device protection that holds the
// command is named over a request, and over every rule but a hard limit:
// stale data, or a reduction for the site's import limit. A request that sets
// the command is named over every rule but a hard limit or a safety hold:
// stale data, a reduction for the site's import limit, the unconfirmed
// fail-safe, the resume or restart at the floor, or an unconfirmed change that
// holds a forced run below its power. While the alternative reduction is
// engaged it is named whatever else binds, but a fault or the resume after a
// lost link.
//
// # Requests, protections and observations
//
// A request is one value, none, a stop or a forced run, so two requests never
// conflict inside the core. A forced run is a guaranteed draw at its set power
// (DEF-GUARANTEED-DRAW): it is started only on fresh measurements, raised only
// once the last change is confirmed, and limited to the headroom under the
// lowest import cap in force, as any guaranteed draw is. Holds of the system's
// own, such as the configured minimum off time after the core stopped a load
// on its own, hold only automatic starts from surplus alone; none delays a
// stop.
//
// One gate applies the declared protections to every stop and start the core
// decides, whatever prompts it. They are judged on the load's protection
// state, assumed the most restrictive where unknown: at the core's first
// decision a load found running, by its report or by drawing above the
// configured tolerance alike, is taken as just started and is taken over at
// its floor; a load found stopped is taken as just stopped; and a load
// whose run state is neither reported nor measured is taken as both. Such a
// load may run or not, so the gate takes a command to run as a start and one
// to be off as a stop: while its protections forbid the change, it is
// commanded no change to whether it runs ([Command.Keep]), at no more than its
// floor; a request, the stale-data rules and the site's import limit apply to
// it as to any load, and a stop takes effect once its protections allow it,
// or at once for the site's import limit. After the first decision the
// protection state follows the load's observed run state on every tick (its
// report, else its fresh draw above or below the tolerance; an unavailable
// load is stopped unless a fresh draw shows it still running): a load seen to
// stop by itself has stopped then, and is not held by its protections, and
// one seen to start by itself has started then. Every stop counts toward a
// declared limit on stops, once, when it takes effect: the load is seen
// stopped, or the alternative reduction engages; a stop the core commands
// and its observation are one stop. The stops in the part of its period
// before the core began are taken as reaching the limit.
//
// # Lost, unconfirmed, self-stopped and faulted loads
//
// A load is lost from the configured loss bound after its last report; one
// that has never reported is lost. While lost it is not commanded, it keeps
// its last known availability, so its session continues, and its other
// inputs are ignored. Its lost state ends at its next report, after which it
// resumes at no more than its floor. While it was lost its device fail-safe,
// not the core's command, commanded it, so where it is not seen running on
// its return the resume is a start its protections hold, judged from when it
// was seen stopped, or, where its run state is unknown, as having both just
// started and stopped then; and the resume is judged from when it is sent
// whether it has left its commanded state. Each decision carries the draw the load
// is counted at against the site's hard limit ([Decision.CountedW]): while
// lost, its last command until its declared fail-safe time has passed since
// the core last commanded it, and its declared fail-safe draw after that;
// while connected, the higher of the command in force and its latest
// plausible measured draw, fresh or not, so a load found running that the
// core has not commanded is counted at its measured draw.
//
// A load that reports itself satisfied is idle: it raises no alert and is not
// commanded to resume. A load has left its commanded state when a fresh
// measurement of its draw, taken more than its declared response time after a
// command at or above its floor, is at or below the configured tolerance,
// whatever run state it reports. Where it has, is not satisfied, and the core commands
// it at or above its floor, it is sent a resume ([Decision.Resume]), distinct
// from the routine refresh of its command, no more often than the configured
// retry interval and no more than the configured number of times. A load
// that has stopped by itself is not held running, so a resume is a start,
// proposed from off on the one path as any start is: the stale-data hold, the
// start rules and the protection gate judge it alike (one held back waits,
// uncounted until it is sent), and it counts as one. Until a resume is made
// the load keeps the command it stands under, never raised. Once the resumes are spent and a further interval
// shows it still not drawing, it is reported not responding. The count starts
// again with each session (the period since the load last became available),
// and, for a load declared always available, which has no sessions, once it
// is seen following a command again. The report clears once it is seen
// following a command again, reports itself satisfied, or its session ends.
//
// A run-time observation only tightens how the load is commanded: once the
// load is seen to apply its commands at a coarser resolution than
// configured, it is commanded only in whole steps of that resolution, rounded
// down. An observation that would loosen its commands (a higher maximum, a
// finer resolution, a faster response, or a higher reading of its draw) is
// reported in the decision ([Report]) and not applied.
package core

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Resident-X/solcharge/internal/core/allocate"
	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/onoff"
	"github.com/Resident-X/solcharge/internal/core/plain"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// Binding names the constraint that set a decision's command.
type Binding string

// The documented binding-constraint set.
const (
	BindingStale               Binding = "stale-measurements"
	BindingUnavailable         Binding = "unavailable"
	BindingNoSustainedSurplus  Binding = "no-sustained-surplus"
	BindingLatest              Binding = "latest-measurement"
	BindingHysteresis          Binding = "rise-hysteresis"
	BindingMaximum             Binding = "load-maximum"
	BindingUnconfirmed         Binding = "unconfirmed-change"
	BindingHeadroom            Binding = "underdraw-headroom"
	BindingAwaitingLoadReading Binding = "awaiting-load-reading"
	BindingImportCap           Binding = "import-cap"
	BindingImportCut           Binding = "import-cut"
	BindingCycling             Binding = "cycling-house-load"
	BindingRequest             Binding = "request"
	BindingScheduledRun        Binding = "scheduled-run"
	BindingNoDemand            Binding = "no-demand"
	BindingProtection          Binding = "device-protection"
	BindingAlternative         Binding = "alternative-reduction"
	BindingLost                Binding = "lost-link"
	BindingFault               Binding = "fault"
	BindingFailSafe            Binding = "fail-safe-unconfirmed"
	// The allocator's waiting reasons (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
	BindingGuaranteedDraw Binding = "guaranteed-draw-first"
	BindingHigherRank     Binding = "higher-ranked-demand"
	BindingSharedRank     Binding = "shared-rank"
	BindingGiveWay        Binding = "waiting-for-give-way"
	BindingOneChange      Binding = "one-change-per-step"
	// BindingBattery: the site battery is covering the site's draw and the
	// standing policy keeps the demand off it, so the load draws only surplus
	// (REQ-BATTERY-DRAW-001.C4).
	BindingBattery Binding = "battery-covering-draw"
	// BindingSiteHardLimit: the site's hard limit holds a forced run below its
	// power (REQ-LIMITED-FORCED-RUN-002.C1).
	BindingSiteHardLimit Binding = "site-hard-limit"
	// BindingUncommissioned: the load has no passing commissioning check, so
	// the load gate neither starts nor raises it.
	BindingUncommissioned Binding = "not-commissioned"
	// BindingSelfStopped: the load stopped by itself and its restart is not
	// due, or it is not restarted again.
	BindingSelfStopped Binding = "stopped-by-itself"
	// BindingIdle: the load reports it wants nothing.
	BindingIdle Binding = "idle"
)

// Bindings returns the documented binding-constraint set.
func Bindings() []Binding {
	return []Binding{BindingStale, BindingUnavailable, BindingNoSustainedSurplus, BindingLatest, BindingHysteresis,
		BindingMaximum, BindingUnconfirmed, BindingHeadroom, BindingAwaitingLoadReading, BindingImportCap,
		BindingImportCut, BindingCycling, BindingRequest, BindingScheduledRun, BindingNoDemand, BindingProtection, BindingAlternative, BindingLost,
		BindingFault, BindingFailSafe, BindingGuaranteedDraw, BindingHigherRank, BindingSharedRank, BindingGiveWay, BindingOneChange, BindingBattery,
		BindingSiteHardLimit, BindingUncommissioned,
		BindingSelfStopped, BindingIdle}
}

// instruction is which kind of instruction a [Command] is.
type instruction uint8

const (
	// instructLevel runs the load at a level; zero is off. It is the zero
	// value, so the zero Command is off.
	instructLevel instruction = iota
	// instructHold is given while the load's run state is unknown: whether it
	// runs is left unchanged, so a stopped load is not started and a running
	// one not stopped, and a running one draws no more than its level.
	instructHold
	// instructNone is given while the load is lost: no command is sent, and
	// its own device fail-safe governs it, as the predecessor sent no action.
	instructNone
	// instructOnOff runs the load at its on draw or turns it off: no level
	// between.
	instructOnOff
)

// Command is the instruction to a load: which kind of instruction it is and,
// where it has one, at what level. Its fields are not exported, so a
// combination that cannot be meant (a hold that is also no command, a level
// beside no command, an on/off command at a level between off and the on draw)
// cannot be built: make one with [Level], [Hold], [Levels.OnOff] or
// [NoCommand], and every one passes [Levels.Settle] on its way out
// (DEC-CORE-PER-KIND-CONTROLLER). The zero value is off. A level is never
// negative or non-numeric: it is zero then.
type Command struct {
	instr instruction
	w     float64
}

// level is w as a command's level: zero for none, below zero or non-numeric.
func level(w float64) float64 {
	if !(w > 0) {
		return 0
	}
	return w
}

// Level is the instruction to run at w watts; zero is off.
func Level(w float64) Command { return Command{instr: instructLevel, w: level(w)} }

// Hold is the instruction to leave whether the load runs unchanged, a running
// one drawing no more than w.
func Hold(w float64) Command { return Command{instr: instructHold, w: level(w)} }

// NoCommand is no instruction at all: nothing is sent to the load.
func NoCommand() Command { return Command{instr: instructNone} }

// W is the command's level in watts: zero for off, and for no command.
func (c Command) W() float64 { return c.w }

// Keep reports whether the command is a hold of the run state.
func (c Command) Keep() bool { return c.instr == instructHold }

// None reports whether it is no command.
func (c Command) None() bool { return c.instr == instructNone }

// IsOnOff reports whether it is an on/off instruction.
func (c Command) IsOnOff() bool { return c.instr == instructOnOff }

// Load is one continuous controlled load's part of the installation
// configuration.
type Load struct {
	// FloorW is the load's floor: the lowest non-zero power it may run at.
	FloorW float64
	// OnW is an on/off load's on draw, part of its kind's configuration and
	// never carried by a command; its floor is its on draw
	// ([Config.CheckKind]). Zero for a continuous load.
	OnW float64
	// Draw bounds the load's own draw measurement.
	Draw site.Bounds
	// Protections are the device protections its device type declares, with
	// any tightening the installation configuration gives them.
	Protections protect.Declared
	// Alternative is whether its device type declares an alternative means of
	// reducing its draw, pursued when the load refuses a reduction.
	Alternative bool
	// FailSafeTime is how long after the last command its device fail-safe
	// takes over once the system stops refreshing its control, and FailSafeW
	// the most it draws under that fail-safe.
	FailSafeTime time.Duration
	FailSafeW    float64
	// MaxSetBy is what sets the most the load may be commanded to.
	MaxSetBy MaxSource
	// OwnMaxW is the most the load could be commanded to were the site's hard
	// limit not there, what surplus it misses is counted up to where that
	// limit sets its maximum (REQ-MISSED-SURPLUS-001.C1). Zero for none.
	OwnMaxW float64
	// AlwaysAvailable declares a load that is always available, so it has no
	// sessions (DEF-SESSION).
	AlwaysAvailable bool
	// CapacityWh and Efficiency convert the energy delivered to a load into
	// the quantity a charge-level target is given in: the capacity the load
	// holds, in watt-hours, and the share of the delivered energy that reaches
	// it, unset counting as one (REQ-CHARGE-LEVEL-TARGET-001.C1).
	CapacityWh, Efficiency float64
}

// Conversion is the load's own conversion of delivered energy to a level.
func (l Load) Conversion() request.Conversion {
	return request.Conversion{CapacityWh: l.CapacityWh, Efficiency: l.Efficiency}
}

// Config is the installation configuration the decision step reads.
type Config struct {
	// Zone is the site's local time zone, which the words for when a
	// protection ends and a restart may happen are said in
	// (OBL-USABILITY-001.C1). Only words read it; no judgement does.
	Zone *time.Location
	Site site.Config
	Load Load
	// Kind is the load's kind, which picks its controller; the zero value is a
	// continuous load.
	Kind Kind
	// Control is the continuous-load controller's configuration, read where
	// Kind is continuous and zero for any other kind. Its floor is the
	// load's: Load.FloorW is the one place the floor is set.
	Control continuous.Config
	// OnOff is the on/off controller's configuration, read where Kind is
	// [KindOnOff]; each kind keeps its own, and the shared rules reach either
	// through [Config.MaxW], [Config.StepW], [Config.ResponseTime] and
	// [Config.ToleranceW] (DEC-CORE-PER-KIND-CONTROLLER).
	OnOff onoff.Config
	// CapTime is how long measured import must stay above the lowest cap in
	// force before the first reduction, and CapInterval the least time
	// between two reductions within a stretch above it: the shared cap rule's
	// timing, a site and tuning value, not any kind's.
	CapTime, CapInterval time.Duration
	// ImportLimitW is the site's import limit; zero for none.
	ImportLimitW float64
	// StaleGrace is how long data may stay stale before a load whose
	// guaranteed draw is below its floor is stopped.
	StaleGrace time.Duration
	// MinOffHold is control tuning: how long after the core stopped the load
	// on its own an automatic start from surplus alone waits. It holds no
	// guaranteed draw and no request.
	MinOffHold time.Duration
	// LossBound is how long after its last report a load is treated as lost.
	LossBound time.Duration
	// RetryInterval is the least time between two resumes of a load that has
	// left its commanded state, and RetryCount the most resumes it is sent.
	RetryInterval time.Duration
	RetryCount    int
	// SelfStopCount self-stops within SelfStopPeriod are a load that keeps
	// stopping by itself; ReportsSatisfied is whether the load's own report
	// tells a finished cycle from a trip, so it can be alerted on
	// (REQ-SELF-STOPPED-LOAD-001.C3).
	SelfStopCount    int
	SelfStopPeriod   time.Duration
	ReportsSatisfied bool
	// SessionAbsence is how long a load must be unavailable before its session
	// has ended; zero ends it at once (REQ-ONE-OFF-LIFETIME-001.C1, DEF-SESSION).
	SessionAbsence time.Duration
	// Deadline is what the deadline model is tuned by for this load
	// (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD); the decision step itself reads
	// none of it, the plan layer above does.
	Deadline deadline.Config
}

// RequestKind is what a one-off request asks.
type RequestKind int

// The one-off requests.
const (
	RequestNone RequestKind = iota
	// RequestStop stops the load.
	RequestStop
	// RequestForced runs the load at a set power whatever the surplus
	// (DEF-FORCED-RUN).
	RequestForced
)

// Request is the one-off request in force: one at a time, so two requests
// never conflict inside the core.
type Request struct {
	Kind RequestKind
	// W is a forced run's set power; below the floor it runs at the floor.
	W float64
	// Ends says in plain words what ends the request, which the decision's
	// reason states.
	Ends string
	// EndsAt is the instant the request lapses at, zero where it states none.
	EndsAt time.Time
}

// Observed are the load's characteristics observed at run time; a zero field
// was not observed.
type Observed struct {
	// StepW is the resolution the load applies its commands at, as seen when
	// it rejects or rounds a finer one.
	StepW float64
	// MaxW is the most the load was seen to draw or accept.
	MaxW float64
	// ResponseTime is how soon the load was seen to follow a change.
	ResponseTime time.Duration
	// DrawScale is the ratio of the load's true draw to its own reading of
	// it, as seen against the site's measurements; the configuration reads
	// its draw as it reports it (a ratio of one).
	DrawScale float64
}

// OtherLoad is what another controlled load's own controller says of its
// draw at a site measurement received at the given time: its commands in
// force and whether it was mid-change then.
type OtherLoad func(at time.Time) site.Commands

// Inputs are the measurements injected for one tick.
type Inputs struct {
	Site site.Inputs
	// Others are the other controlled loads at the site, each through its own
	// controller's view of its commands. A site measurement taken while any of
	// them was mid-change justifies no start or raise of this load
	// (REQ-NO-OVERSTATED-SURPLUS-001.C2); their draw is already in the site
	// reading, so surplus is offered net of it (REQ-UNCOMMANDED-DRAW-001).
	Others []OtherLoad
	// LoadDraw is the load's own measured draw in watts.
	LoadDraw site.Reading
	// Available is whether the load can take power at all (for example, a
	// charger with a vehicle plugged in). An unavailable load is off.
	Available bool
	// AllowanceW is the load's guaranteed draw (DEF-GUARANTEED-DRAW): the
	// draw its demand entitles it to whatever the surplus, which a start
	// counts beside surplus; zero for surplus only. At or above the floor,
	// the load is started and run at least at it.
	AllowanceW float64
	// PeakCapW is the standing policy's peak-import cap; zero for none.
	PeakCapW float64
	// BatteryThreshold is the standing policy's battery threshold, unset for
	// none (DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET). It is
	// read only where the site declares a battery.
	BatteryThreshold site.Threshold
	// Request is the one-off request in force, which sets the load's command
	// in place of its demand.
	Request Request
	// OneOff is the one-off target in force, the energy that reaches it, which
	// the session record states (REQ-SESSION-RECORD-001.C2); the standing
	// demands are resolved with it ([demand.ResolveWith]). Its zero value is
	// none.
	OneOff request.Target
	// Standing is what the load's standing demands say at the tick: the
	// scheduled forced run in force, if any, which has its own binding and
	// never rides as a one-off request, and whether none covers the time.
	// The guaranteed draw a demand entitles is AllowanceW, set from it. The
	// zero value is a load with no standing demands.
	Standing demand.Outcome
	// Uncommissioned says no commissioning pass covers the load, and UnderCheck
	// that a commissioning check claims it. The load gate holds such a load, not
	// the decision; a preview ([Config.ForcedRunNow]) and [Config.Bar] read
	// them.
	Uncommissioned, UnderCheck bool
	// RunState is the load's reported run state: whether it runs, or Unknown
	// when it does not report it.
	RunState protect.Found
	// Observed are the load's characteristics observed at run time.
	Observed Observed
	// Refused is whether the load reports that it refused the command in
	// force.
	Refused bool
	// Fault is whether the load reports a fault: it is stopped.
	Fault bool
	// LastReport is when the load last reported; zero for never, so a load
	// that has never reported is lost.
	LastReport time.Time
	// Satisfied is whether the load reports itself satisfied: it is idle.
	Satisfied bool
	// FailSafeConfirmed is whether the load's device fail-safe is confirmed
	// armed; until it is, the load is held at no more than its floor.
	FailSafeConfirmed bool
	// Link is when the load's current link was established, zero while it
	// has none or where its driver does not say.
	Link time.Time
	// SiteRoom is what the other loads leave of the site's hard limit, as the
	// load gate counts them; unset for no limit.
	SiteRoom Room
	// OthersGiveW is the surplus-drawn power the other loads would give up for
	// a forced run, which a preview of one counts as room
	// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME,
	// OBL-USABILITY-001.C3). The decision does not read it: it starts nothing
	// before a reading shows the room.
	OthersGiveW float64
	// OthersKeptW is the part of the minimum offers other satisfied loads keep
	// that they are not drawing. A forced run does not withdraw them, so it is
	// started or raised under an import cap only into what they leave
	// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
	OthersKeptW float64
	// Alloc is what the cross-load allocator lets the load do; unset, nothing
	// beyond the load's own controller limits it.
	Alloc Allocation
	// Shed is the other loads' part in the site reading's excess; unset, the
	// load takes all of it.
	Shed continuous.Share
}

// Allocation is the cross-load allocator's grant to one load, handed to the
// decision step as an input (DEC-LAYERED-PURE-DECISION-CORE). Set is false
// where the site has no other load to share with.
type Allocation struct {
	Set bool
	allocate.Grant
}

// Report is a run-time observation that would loosen how the load is
// commanded, which is reported and not applied: what was observed, the
// observed value and the configured value, in watts, seconds or, for the
// draw's scale, a ratio.
type Report struct {
	What                 string
	Observed, Configured float64
}

// The observations a Report names.
const (
	ReportMaximum    = "maximum"
	ReportResolution = "resolution"
	ReportResponse   = "response-time"
	ReportDrawScale  = "draw-scale"
)

// State is the decision step's memory between ticks. The zero value is the
// first tick's state: the load is off, there is no run of fresh site
// measurements and no surplus sample, and the load has never been commanded.
//
// Each tick carries the state forward whole: a field keeps its value unless
// the tick changes it on purpose, by a rule that names its reason, so a field
// added later persists without being listed. The fields a connected tick sets
// afresh, from its inputs or the clock, are Command (the decision's command),
// Run and Window (the site measurements to now), Control and Protect (each
// brought up to now by its own package's step), LimitCap (the import limit's
// stretch as this tick judged it), StepW (the observed resolution
// this tick applied), CommandedAt (now), Available (as reported now), LostSince and
// LostCountedW (cleared: the load has reported) and SentAt (now, whenever a
// command is sent as a change, a resume or the first after a lost stretch).
// A lost tick sets afresh only LostSince, LimitCap and PeakCap (the over-cap
// stretches, timed from the grid readings on every tick), Protect (where the stretch
// begins, with a stop of a running load pending), Restart (the resume at no
// more than the floor), Control (its usual excess forgotten) and
// LostCountedW (the draw it is counted at). A connected tick on which the
// load reports a link sets Link to it; a tick on a link established anew
// ([Relinked]) is a lost tick that also sets Link and clears Run and Window.
// Every other field is changed only where its rule fires.
type State struct {
	Command Command
	Run     site.Run
	Window  site.Window
	Control continuous.State
	// OnOff is the on/off controller's own state, written only by it; Control
	// is the continuous controller's and is left alone by an on/off load.
	OnOff onoff.State
	// StaleSince is the first tick of the current stretch on which the site's
	// or the load's measurement was stale; zero while both are fresh.
	StaleSince time.Time
	// Protect is the state the declared protections are judged on.
	Protect protect.State
	// LimitCap is the timing of reductions for the site's import limit alone,
	// which pass the declared protections.
	LimitCap continuous.CapStretch
	// PeakCap is the timing of reductions for the lowest import cap in force,
	// the shared cap rule's own stretch, whichever kind the load is.
	PeakCap continuous.CapStretch
	// Given is the reductions commanded that a site reading may not yet show:
	// when each was commanded, and what the load was drawing under its command
	// then ([Config.PendingW]).
	Given []Reduction
	// Missed is set from a reduction the load has not followed until a
	// measurement shows it down at the command then in force, within
	// MissedMarginW ([Config.NotFollowing]).
	Missed        bool
	MissedMarginW float64
	// AutoStoppedAt is when the core last stopped the load on its own, which
	// the configured minimum off hold runs from.
	AutoStoppedAt time.Time
	// StepW is the observed resolution this tick applied, coarser than the
	// configured; zero for none.
	StepW float64
	// ByHeadroom is set when the command in force is not below the level the
	// underdraw headroom sets for the load's draw, while that cap is in force:
	// nothing but the headroom holds it under the load's most
	// ([Config.byHeadroom]).
	ByHeadroom bool
	// ReducedAt is when the first reduction or stop of the load's draw that
	// it has not yet followed was commanded, zero when there is none;
	// Alternative is whether the
	// declared alternative reduction is engaged.
	ReducedAt   time.Time
	Alternative bool

	// LostSince is the first decision of the current lost stretch; zero while
	// the load is not lost. CommandedAt is the core's last decision that
	// commanded the load, which its fail-safe time runs from.
	LostSince, CommandedAt time.Time
	// LostCountedW is the draw the load was counted at on its last lost
	// decision, the bound its return decision is counted at as well.
	LostCountedW float64
	// Restart is set, to the binding that names it, from a lost stretch or a
	// fault until the load is next commanded to run: that command is at no
	// more than its floor. Empty for none.
	Restart Binding
	// CapClaim is what the load's claim of the site's room keeps from an
	// underdraw cap that has ended.
	CapClaim CapClaim
	// Available is the load's last known availability, kept while it is lost.
	// SessionStart is when it last became available, the start of its
	// current session.
	Available    bool
	SessionStart time.Time
	// AbsentSince is when the load was first seen unavailable in the current
	// stretch, zero while it is available: the session ends once it has been
	// unavailable for the configured absence.
	AbsentSince time.Time
	// SentAt is when the command in force was last sent as a change or a
	// resume, which the test for a load that has left its commanded state
	// runs from.
	SentAt time.Time
	// Retries are the resumes sent in the current count, the last at
	// RetriedAt; NotResponding is set once they have failed.
	Retries       int
	RetriedAt     time.Time
	NotResponding bool
	// SelfStopped is whether the load was stopped by itself at the last
	// decision, and SelfStops the times of its latest self-stops within the
	// configured period, at most the configured number of them
	// (REQ-SELF-STOPPED-LOAD-001.C3). They are kept in memory only.
	SelfStopped bool
	SelfStops   []time.Time
	// SelfStopPending is whether the latest of SelfStops was counted at the last
	// decision and has not yet stood for one decision, and StopSatisfied whether
	// the load's current stop was reported satisfied at some decision, so it is a
	// finished cycle and no self-stop to count (REQ-SELF-STOPPED-LOAD-001.C3).
	SelfStopPending bool
	StopSatisfied   bool
	// DrawW is the load's latest plausible measured draw, fresh or not, and
	// DrawSeen whether there has been one.
	DrawW    float64
	DrawSeen bool
	// Link is the latest link establishment the core has seen the load on;
	// zero before the first.
	Link time.Time
}

// restartPending reports whether the load restarts at no more than its floor,
// for whatever reason: the one test every rule that reads a restart uses.
func (s State) restartPending() bool { return s.Restart != "" }

// Conditions are the typed conditions of a load a decision reports, for
// drivers and home automation to read.
type Conditions struct {
	// Lost: the load has not reported for the loss bound.
	Lost bool
	// Fault: the load reports a fault.
	Fault bool
	// Idle: the load reports itself satisfied.
	Idle bool
	// NotResponding: the load left its commanded state and the resumes sent
	// to it have failed.
	NotResponding bool
	// KeepsStopping: the load stopped by itself the configured number of times
	// within the configured period, and its own report tells a finished cycle
	// from a trip (REQ-SELF-STOPPED-LOAD-001.C3).
	KeepsStopping bool
	// FailSafeUnconfirmed: the load's device fail-safe is not confirmed armed.
	FailSafeUnconfirmed bool
}

// Decision is what one tick decided.
type Decision struct {
	Command Command
	Binding Binding
	// Reports are the run-time observations that would loosen how the load is
	// commanded, reported and not applied.
	Reports []Report
	// Conditions are the load's typed conditions at this decision.
	Conditions Conditions
	// CountedW is the draw the load is counted at against the site's hard
	// limit.
	CountedW float64
	// Hold is the declared protection that holds the load, and when it ends,
	// where one does; nil where none does.
	Hold *ProtectionHold
	// Reason is the decision's binding constraint in plain words, with the
	// protection that holds the load and when it ends where one does.
	Reason string
	// Limit is the limit that holds a forced run below its power, and the level
	// it runs at; its zero value where none is said.
	Limit ForcedLimit
	// Resume is set when the command is sent as a resume of a load that has
	// left its commanded state, distinct from the routine refresh of the same
	// command.
	Resume bool
	// StoppedByItself is set while a load seen running that stopped by itself
	// awaits its restart; RestartAt is the earliest time that restart is due
	// where one is known (zero where it waits on surplus alone), and
	// RestartSpent whether the resumes it is allowed are used up
	// (REQ-SELF-STOPPED-LOAD-001.C3).
	StoppedByItself bool
	RestartAt       time.Time
	RestartSpent    bool
}

// Decide is the decision step. It first brings its memory up to date with
// the tick's measurements: the run of fresh site measurements, what the
// load's own draw shows about its last change, the window of surplus samples
// and whether the hold through a cycling house load has ended, and, at its
// first decision, the protection state it assumes, from the load's observed
// run state ([Config.observed]). Each path then only proposes a command: an
// unavailable load off; for an available one, on fresh data the
// continuous-load controller decides any start or rise, and on stale data the
// command is held or lowered, and stopped once the stale grace has passed
// where the guaranteed draw is below the floor; the cap reduction, the import
// cut and the floor hold then lower the command where they apply, and a
// request sets it. The declared protections then gate any stop or start the
// proposal makes, the reduction for import above the site's import limit
// applies last, over the gate, and the decision names one binding
// constraint, in the documented order (DEC-LAYERED-PURE-DECISION-CORE).
// A lost load is not commanded and its inputs are ignored; a faulted one is
// stopped; and a self-stopped one is resumed a bounded number of times, each
// resume a start proposed from off on the same path.
func Decide(cfg Config, in Inputs, prev State, now time.Time) (Decision, State) {
	return cfg.decide(in, prev, now, nil)
}

// Received writes the command the load gate passed for a decision back into
// the core's state as the command in force
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE). It is the state the decision
// step gives for the same configuration, inputs, previous state and time had
// it decided passed, which the gate never sets above the decided command: so
// the core never believes a command the load did not receive. A start the
// gate refused leaves the load off as far as the core is concerned, so it is
// never read as a load that failed to follow it, and a resume the gate held
// back is not counted as sent. With passed equal to the decided command it is
// the decision step's own next state.
func Received(cfg Config, in Inputs, prev State, now time.Time, passed Command) State {
	_, next := cfg.decide(in, prev, now, &passed)
	return next
}

// decide is the decision step, with passed, where it is set, the command the
// load gate passed for it in place of the decided one ([Received]).
func (cfg Config) decide(in Inputs, prev State, now time.Time, passed *Command) (Decision, State) {
	return cfg.decideWith(nil, in, prev, now, passed)
}

// decideWith is [Config.decide] on the controller k, the load kind's own where
// k is nil. The decision runs the phases in their fixed order
// (DEC-CORE-PER-KIND-CONTROLLER); a lost or relinking load ends it in the
// observe phase.
func (cfg Config) decideWith(k controller, in Inputs, prev State, now time.Time, passed *Command) (Decision, State) {
	t := &tick{cfg: cfg, k: k, in: in, prev: cfg.advanceStretches(in, prev, now), now: now, passed: passed}
	for _, p := range phases {
		t.step(p)
		if t.done {
			break
		}
	}
	d := t.d
	if d.Binding == BindingMaximum && cfg.siteSetsMax() {
		// Its maximum is the site's hard limit's, not its own
		// (REQ-LOSS-BY-CONSTRAINT-001.C1).
		d.Binding, d.Reason = BindingSiteHardLimit, reason(BindingSiteHardLimit, nil, cfg.Zone)
	}
	t.nameBar(&d)
	// A limited forced run keeps its own words, with what ends a one-off
	// request and no standing demand's sentence.
	if !d.Limit.Holds() {
		sayWhatGoverns(&d, in, now, cfg.Zone)
	} else if req, scheduled := effectiveRequest(in); !scheduled && req.Ends != "" {
		d.Reason += " It holds " + req.Ends + "."
	}
	cfg.stateWords(&d, t.next)
	if d.StoppedByItself {
		// Said over whatever else the reason names
		// (REQ-SELF-STOPPED-LOAD-001.C3).
		rest := d.Reason
		if d.Binding == BindingSelfStopped {
			rest = strings.TrimPrefix(rest, selfStoppedWords)
		}
		d.Reason = strings.TrimSpace(selfStopWords(d, cfg.Zone) + strings.TrimSpace(rest))
	}
	return d, t.next
}

// sayWhatGoverns adds to the decision's reason what governs the command beside
// its binding: a standing demand, a one-off request or the allocator's wait.
func sayWhatGoverns(d *Decision, in Inputs, now time.Time, zone *time.Location) {
	// Where a standing demand governs the command, its reason says what
	// governs and what ends it (REQ-DEMAND-WINDOWS-001.C2); every other
	// binding keeps its own reason.
	if in.Standing.Governed && in.Standing.Reason != "" && (d.Binding == BindingScheduledRun || d.Binding == BindingNoDemand) {
		d.Reason = in.Standing.Reason
	} else if (in.Standing.OneOff || in.Standing.Urgent) && in.Standing.Reason != "" && in.Standing.Entry != "" && d.Binding != BindingRequest {
		// A one-off target in force, and an urgent deadline demand, say what
		// ends them beside the binding.
		d.Reason += " " + in.Standing.Reason
	}
	stopNamed := in.Request.Kind == RequestStop && !d.Conditions.Lost && !d.Conditions.Fault &&
		!d.Command.Keep() && d.Command.W() == 0
	if stopNamed {
		// A stop holding the load off is named whatever else binds the
		// command: never as waiting on surplus, reached or faulted
		// (REQ-HA-LOAD-PROGRESS-001.C5, DEC-STOP-WITHOUT-END-HOLDS-UNTIL-WITHDRAWN).
		d.Reason = "Stopped at the household's request."
		if in.Request.Ends != "" {
			d.Reason += " " + plain.Sentence("it holds "+in.Request.Ends)
		}
	} else if in.Request.Kind == RequestStop && !d.Conditions.Lost && !d.Conditions.Fault &&
		d.Hold != nil && d.Command.W() > 0 &&
		(in.Request.EndsAt.IsZero() || in.Request.EndsAt.After(d.Hold.Ends)) {
		// A stop a device protection delays, the load still running: the
		// protection's own words, and when the stop takes effect. A stop that
		// lapses at or before the protection's end never takes effect, so it
		// shows the protection's words alone; one with no stated end is
		// shown pending, its session end being unknowable here
		// (REQ-HA-LOAD-PROGRESS-001.C5, DEC-STOP-WITHOUT-END-HOLDS-UNTIL-WITHDRAWN).
		d.Reason += pendingStopWords(*d.Hold, zone)
	} else if d.Binding == BindingRequest && in.Request.Ends != "" {
		d.Reason += " It holds " + in.Request.Ends + "."
	}
	// The allocator's waiting reasons name what holds the load back
	// (REQ-GUARANTEED-DRAW-FIRST-001.C3).
	if in.Alloc.Set && in.Alloc.Why != "" && allocBinding(d.Binding, in.Alloc.Wait) {
		d.Reason = plain.Sentence(in.Alloc.Why)
	}
}

// advanceStretches runs the start and end of the over-cap stretches once at
// the top of every decision, for the import limit and for the lowest cap in
// force, from the grid's own readings and freshness
// (DEC-IMPORT-CAPS-JUDGE-METERED-GRID-IMPORT), whatever state the load is in:
// a load that is lost, relinking, unavailable or faulted does not pause the
// timing, so the first reduction comes within the cap time of the first
// fresh reading above it (REQ-CAP-REDUCTION-001.C1). The reductions
// themselves are timed from the stretch where a command can be sent.
func (cfg Config) advanceStretches(in Inputs, prev State, now time.Time) State {
	gridFresh := cfg.Site.Grid.Fresh(in.Site.Grid, now)
	cin := continuous.Inputs{Grid: in.Site.Grid, GridFresh: gridFresh, CapW: cfg.ImportLimitW}
	prev.LimitCap = continuous.CapStretchStep(cin, prev.LimitCap)
	cin.CapW = lowestCap(cfg.ImportLimitW, in.PeakCapW)
	prev.PeakCap = continuous.CapStretchStep(cin, prev.PeakCap)
	return prev
}

// controlFor is the control configuration a tick works with: the configured
// one with the load's floor and site, and the observed step only where coarser
// than the configured (REQ-OBSERVED-ONLY-TIGHTENS-001.C1). The core keeps no
// memory of it: the inputs carry it at every decision, in watts at the voltage
// then in use (DEC-RUNTIME-RESOLUTION-FROM-WHAT-THE-DEVICE-REPORTS).
func (cfg Config) controlFor(prev State, observedStepW float64) continuous.Config {
	ctl := cfg.engine(prev)
	if cfg.Kind != KindContinuous {
		return ctl // one level: no resolution to observe
	}
	ctl.AppliedStepW = 0
	if observedStepW > ctl.StepW {
		ctl.AppliedStepW = observedStepW
	} // only ever lowers a command (continuous.Config.Applied)
	return ctl
}

// engine is the reduction engine's configuration for the shared rules, built
// where it is used and never stored: the continuous load's own configuration,
// or an on/off load's one-level configuration from its own, each with the
// load's floor, the site and the shared cap timing. An on/off load's
// [Config.Control] is never read, so it is never populated
// (DEC-CORE-PER-KIND-CONTROLLER).
func (cfg Config) engine(s State) continuous.Config {
	var c continuous.Config
	if cfg.Kind == KindOnOff {
		c = cfg.OnOff.Engine(s.OnOff)
		c.MaxW, c.StepW = cfg.Load.OnW, cfg.Load.OnW
	} else {
		c = cfg.Control
	}
	c.FloorW, c.Site = cfg.Load.FloorW, cfg.Site
	c.CapTime, c.CapInterval = cfg.CapTime, cfg.CapInterval
	return c
}

// MidChange reports whether a site measurement received at the given time was
// taken while the load was mid-change: by its controller's own rule over the
// load's command record, or before the load's last change, which the load's
// draw measured after it would be paired with
// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY).
func (cfg Config) MidChange(s State, at time.Time) bool {
	if cfg.Kind == KindOnOff {
		return s.OnOff.MidChange(cfg.OnOff, at) || s.OnOff.ChangedSince(at)
	}
	return s.Control.MidChange(cfg.Control, at) || s.Control.ChangedSince(at)
}

// OtherOf is the load's held state as another load's decision reads it: at a
// site measurement received at the given time, whether it was mid-change, by
// the one judgement the pooled surplus uses (Config.MidChange), so a reading
// taken before the load's last change counts as well as one inside its
// response time (REQ-NO-OVERSTATED-SURPLUS-001.C2,
// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY).
func (cfg Config) OtherOf(s State) OtherLoad {
	return func(at time.Time) site.Commands { return site.Commands{MidChange: cfg.MidChange(s, at)} }
}

// tick is one connected decision in progress: what [tick.observe] brought up
// to date and every later phase of the decision reads.
type tick struct {
	cfg                  Config
	k                    controller
	ctl                  continuous.Config
	in                   Inputs
	prev, next           State
	now                  time.Time
	passed               *Command
	reports              []Report
	siteFresh, drawFresh bool
	seen                 protect.Found
	lapsed               bool
	// cmdW is the command in force, read by every rule; standW the command
	// the load stands under, kept where it has left its commanded state.
	cmdW, standW                    float64
	foundRunning, left, resumed, on bool
	// selfStopped: the load was seen running under its command, stopped by
	// itself and does not report itself satisfied ([Config.selfStopped]), so
	// its restart is a start its declared protections hold and its counted
	// resume, never a repeat of the command it stopped under; entitled is
	// whether its proposal would start it, before that is held back
	// (REQ-SELF-STOPPED-LOAD-001.C1, .C2).
	selfStopped, entitled bool
	// passCmdW and passFound are the command in force and whether the load was
	// found running that the proposal phases judge from: the tick's own, or a
	// trial resume's.
	passCmdW  float64
	passFound bool
	// p is the proposal the phases make; d and done are set where the observe
	// phase ends the decision (a lost load) and by the record phase.
	p    pass
	d    Decision
	done bool
}

// pass is one run of the proposal phases: what it judges from, the state it
// writes to, and the decision as each phase leaves it.
type pass struct {
	cmdW      float64
	found, on bool
	next      State
	d         Decision
	stretch   continuous.CapStretch
	limitW    float64
	limited   bool
	// decided is the command after the hard limits, before the overrides that
	// settle it: the one the declared alternative's bookkeeping judges.
	decided Command
}

// step runs one phase of the decision.
func (t *tick) step(p phase) {
	switch p {
	case phaseObserve:
		t.observe()
	case phaseRecord:
		t.record()
	default:
		if p == phasePropose {
			t.planResume()
		}
		t.pass(p)
	}
}

// pass runs one of the phases that make a proposal.
func (t *tick) pass(p phase) {
	if run, ok := proposalPhases[p]; ok {
		run(t)
	}
}

// proposalPhases is what runs each of the phases that make a proposal; a test
// holds that every phase of the pipeline has one.
var proposalPhases = map[phase]func(*tick){
	phasePropose: (*tick).propose,
	phaseGate:    (*tick).gate,
	phaseLimits:  (*tick).limits,
}

// retarget is the command c's kind of instruction (hold or level) at the
// level w, under the limit ceilW.
func (t *tick) retarget(c Command, w, ceilW float64) Command {
	if c.Keep() {
		return holdAt(t.k, w, ceilW)
	}
	return commandAt(t.k, w, ceilW)
}

// noCeiling is the ceiling of a command no limit or protection applies to.
var noCeiling = math.Inf(1)

// issue is the one command check, applied once in shared code to every command
// a controller's command or hold gives, under the limit or protection ceilW
// that applied to it ([Levels.Settle], DEC-CORE-PER-KIND-CONTROLLER). The
// controller's command and hold are called only here.
func issue(k controller, c Command, ceilW float64) Command { return k.levels().Settle(c, ceilW) }

// commandAt is the kind's command to run at w, checked under ceilW.
func commandAt(k controller, w, ceilW float64) Command { return issue(k, k.levels().Command(w), ceilW) }

// holdAt is the kind's hold at w, checked under ceilW.
func holdAt(k controller, w, ceilW float64) Command { return issue(k, k.levels().Hold(w), ceilW) }

// changed reports whether the decision d changes what was sent: a change, the
// first command after a lost stretch, or a resume.
func (t *tick) changed(d Decision) bool { return d.Command != t.prev.Command || t.lapsed || t.resumed }

// observe is the observe phase: it brings the decision step's memory up to
// date with the tick's measurements ([Decide]). A lost load is not commanded
// and its inputs are ignored (REQ-LOST-LOAD-001), and a link established anew
// is fed to the loss rule as one lost decision: REQ-LINK-ESTABLISHMENT-001.C3,
// however brief the break and whether or not it was seen as lost, so the load
// resumes at no more than its floor on its return; REQ-LINK-ESTABLISHMENT-001.C4,
// the run of site measurements and the surplus samples from before the break
// are not used after it.
func (t *tick) observe() {
	cfg, in, prev, now := t.cfg, t.in, t.prev, t.now
	ctl := cfg.controlFor(prev, in.Observed.StepW)
	t.ctl = ctl
	if t.k == nil {
		t.k = cfg.controllerFor(ctl)
	}
	if Relinked(prev.Link, in.Link) {
		t.d, t.next = cfg.decideLost(t.k, in, prev, now)
		t.next.Link, t.next.Run, t.next.Window = in.Link, site.Run{}, site.Window{}
		t.done = true
		return
	}
	if cfg.lost(in, now) {
		t.d, t.next = cfg.decideLost(t.k, in, prev, now)
		t.done = true
		return
	}
	t.reports = cfg.reports(in.Observed)
	t.siteFresh = cfg.Site.Fresh(in.Site, now)
	t.drawFresh = cfg.Load.Draw.Fresh(in.LoadDraw, now)
	// The next state is the previous one carried forward: every field is kept
	// unless this tick changes it on purpose ([State]). The fields a connected
	// tick sets afresh are set here or where their rule runs below.
	t.next = prev
	next := &t.next
	next.Run = site.NextRun(cfg.Site, prev.Run, in.Site, now)
	next.StepW = ctl.AppliedStepW
	next.CommandedAt = now        // the core commands the load at this decision
	next.Available = in.Available // its availability as reported now
	if !in.Link.IsZero() {
		next.Link = in.Link // the link it reports on now
	}
	next.LostSince = time.Time{} // it has reported within the loss bound: no lost stretch
	next.LostCountedW = 0        // counted against the hard limit as connected, below
	// REQ-LOST-LOAD-001.C3, DEF-SESSION: a session is the period since the
	// load last became available; a load declared always available has none.
	if !cfg.Load.AlwaysAvailable {
		sess, _ := request.Session{Start: prev.SessionStart, AbsentSince: prev.AbsentSince}.Step(in.Available, cfg.SessionAbsence, now)
		if prev.SessionStart.IsZero() && !sess.Start.IsZero() { // a new session
			next.Retries, next.RetriedAt = 0, time.Time{}
		}
		next.SessionStart, next.AbsentSince = sess.Start, sess.AbsentSince
	}
	if v := in.LoadDraw; !v.Received.IsZero() && !v.Received.After(now) && v.Value >= cfg.Load.Draw.Min &&
		v.Value <= cfg.Load.Draw.Max {
		next.DrawW, next.DrawSeen = v.Value, true // the latest plausible draw, fresh or not
	}
	// REQ-PROTECTION-STATE-UNKNOWN-001: the protection state follows
	// the load's observed run state on every tick, assumed the most
	// restrictive where it is not known.
	t.seen = cfg.observed(in, t.drawFresh)
	// cmdW is the command in force, read by every rule below: the stale-data
	// hold, the start rules, the declared protections, the floor lift, the
	// reductions and the bookkeeping. DEC-DEVICES-OWN-THEIR-FAIL-SAFE: while
	// the load was lost (lapsed) its device fail-safe, not the core's command,
	// commanded it, so on its return a load not seen running is off as far as
	// the core is concerned, and the restart is a start judged like any other,
	// at no more than its floor ([State.Restart]). A load seen running on its
	// return is taken over at no more than its floor.
	t.lapsed = !prev.LostSince.IsZero()
	t.cmdW = prev.Command.W()
	if t.lapsed && t.seen != protect.Running {
		t.cmdW = 0
		// The declared alternative reduction was engaged on a command that
		// no longer holds, so it does not hold either.
		next.ReducedAt, next.Alternative = time.Time{}, false
	}
	t.k.observe(observeCtx{in: t.in, prev: t.prev, cmdW: t.cmdW, lapsed: t.lapsed, drawFresh: t.drawFresh, now: t.now,
		next: &t.next, advance: t.advanceWindow})
	switch {
	case t.siteFresh && t.drawFresh:
		next.StaleSince = time.Time{}
	case next.StaleSince.IsZero():
		next.StaleSince = now
	}
	t.protection()
}

// advanceWindow brings the site window up to the tick, counting a declared
// battery's charging as the standing policy offers it, beside the guaranteed
// draw that entitles import (DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED); the
// kind's controller says what it commanded and how far back the window must
// reach.
func (t *tick) advanceWindow(commanded func(time.Time) site.Commands, keep time.Duration) site.Window {
	cfg, in, now := t.cfg, t.in, t.now
	sin := in.Site
	own := commanded
	commanded = func(at time.Time) site.Commands {
		c := own(at)
		for _, o := range in.Others {
			// Marks the site reading only, never this load's own range.
			c.OthersMidChange = c.OthersMidChange || o(at).MidChange
		}
		return c
	}
	// An urgent deadline demand is offered the battery's charging even below
	// its threshold; no other demand ranked below it is
	// (DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST, REQ-BATTERY-PRIORITY-001.C1).
	sin.Offer = site.Offer{Charging: cfg.Site.Offered(in.BatteryThreshold, in.Site.SoC, now, in.Standing.Rank, in.Standing.Urgent), GuaranteedW: cfg.guaranteedDraw(in, now)}
	t.next.Window = site.NextWindow(cfg.Site, t.prev.Window, t.next.Run, sin, in.LoadDraw, cfg.Load.Draw, commanded, keep, now)
	return t.next.Window
}

// protection brings the protection state up to the tick's observation, and
// finds whether the load runs with no command to run of the core's holding
// at it.
func (t *tick) protection() {
	cfg, in, prev, now, next := t.cfg, t.in, t.prev, t.now, &t.next
	// foundRunning: found running with no command to run of the core's
	// holding at it, by its report or by its draw alike, so at no more than
	// its floor on that decision (OBL-SAFETY-001.C7); raises follow from the
	// next. It is found so at the first decision, or seen running on its
	// return from a lost stretch, where its device fail-safe, not the core,
	// commanded it: it has started, and a command to off is a stop the
	// protections hold (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING).
	found := t.seen
	commanded := prev.Protect.Begun.IsZero() && t.cmdW > 0 && !prev.Command.Keep()
	if commanded {
		found = protect.Running
	}
	next.Protect = cfg.advance(prev.Protect, found, t.seen, t.lapsed, in, t.drawFresh, now, commanded)
	// A load that had stopped by itself and runs again by itself, with no
	// command to run of the core's holding at it, is found so too, by one rule
	// with the first decision and the return: whatever the state of site and
	// draw data it is taken over at no more than its floor, which raises no
	// draw, and a command to off is a stop its protections hold
	// (REQ-SELF-STOPPED-LOAD-001.C1, DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING).
	startedByItself := cfg.selfStopped(prev.Protect, in) && next.Protect.Running
	if (prev.Protect.Begun.IsZero() || t.lapsed || startedByItself) && found == protect.Running && !(t.cmdW > 0) {
		t.foundRunning = true
		if in.RunState == protect.Running {
			t.cmdW = cfg.Load.FloorW // it reports running: taken over at its floor
		}
	}
	if prev.Command.Keep() && !next.Protect.Running {
		t.cmdW = 0 // left off: a load that runs is at no more than the kept level
	}
}

// planResume finds whether the load is resumed on this tick, and sets what the
// proposal phases judge from.
//
// The load runs by a command to run of the core's that still holds at it, or
// as found at the first decision. One sent before a lost stretch does not
// hold (cmdW), so to a load not seen running on its return the next command
// to run is a start the protections hold
// (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING).
//
// DEC-LAYERED-PURE-DECISION-CORE: a load that has left its commanded state by
// itself is not held running by the system, so its resume is a start like
// any other. Where a resume is due, the command in force the shared path sees
// is off, and the stale-data hold, the start rules, the protection gate and
// the reduction for the site's import limit judge the start it proposes; the
// resume is that start, where it is one at or above the floor and the load
// gate passed it. Otherwise the load keeps the command it stands under
// (standW), judged on the same path and never raised: a load stopped by
// itself under a standing command is not sent off and started again later.
func (t *tick) planResume() {
	cfg, in := t.cfg, t.in
	t.standW = t.cmdW
	t.left = cfg.left(t.ctl, in, t.prev, t.drawFresh)
	// A stop that was reported satisfied is a finished cycle: the load's return
	// to need is a start like any other, held by its protection at the load gate
	// and it is not itself counted as a self-stop; a later return to need can still
	// be a counted resume once the core's own gate allows the start
	// (REQ-SELF-STOPPED-LOAD-001.C1, .C3).
	if t.selfStopped = cfg.selfStopped(t.next.Protect, in) && !t.prev.StopSatisfied; t.selfStopped {
		// DEC-LAYERED-PURE-DECISION-CORE: it is not held running by the
		// system, whatever command it stopped under: its resume is a start
		// from off, and until that is due it stays off.
		t.left, t.standW, t.cmdW, t.foundRunning = true, 0, 0, false
	}
	t.passCmdW, t.passFound = t.standW, t.foundRunning
	if t.left && !in.Satisfied && t.next.Retries < cfg.RetryCount && cfg.spaced(t.next.RetriedAt, t.now) {
		t.passCmdW, t.passFound = 0, false
		for _, p := range pipeline {
			t.pass(p)
		}
		r := t.p.decided
		t.resumed = !r.Keep() && r.W() >= cfg.Load.FloorW &&
			(t.passed == nil || !t.passed.Keep() && t.passed.W() >= r.W())
		if t.resumed {
			t.cmdW = 0
		} else {
			t.passCmdW, t.passFound = t.standW, t.foundRunning
		}
	}
	t.on = t.foundRunning || t.cmdW > 0
}

// propose is the propose phase: a faulted or unavailable load off, an
// available one by its kind's controller ([decideAvailable]), on the one path
// every command of a connected load is proposed on, from the command in force
// (DEC-LAYERED-PURE-DECISION-CORE). It works on a copy of the state.
func (t *tick) propose() {
	p := &t.p
	*p = pass{cmdW: t.passCmdW, found: t.passFound, next: t.next}
	p.on = p.found || p.cmdW > 0
	switch {
	case t.in.Fault: // OBL-SAFETY-001.C13: stopped
		p.d = Decision{Command: commandAt(t.k, 0, noCeiling), Binding: bindingOfRule(ruleFault)}
	case !t.in.Available:
		p.d = Decision{Command: commandAt(t.k, 0, noCeiling), Binding: bindingOfRule(ruleUnavailable)}
	default:
		p.d = decideAvailable(t.cfg, t.ctl, t.k, t.in, p.cmdW, p.found, &p.next, t.siteFresh, t.drawFresh, t.now)
		t.leaveOffers()
	}
}

// leaveOffers holds a forced run's start or raise under an import cap to what
// other loads' minimum offers leave, as the load gate does
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
func (t *tick) leaveOffers() {
	p := &t.p
	capW := lowestCap(t.cfg.ImportLimitW, t.in.PeakCapW)
	req, _ := effectiveRequest(t.in)
	if req.Kind != RequestForced || !(capW > 0) || !(t.in.OthersKeptW > 0) || !(t.siteFresh && t.drawFresh) ||
		p.d.Command.Keep() || !(p.d.Command.W() > p.cmdW) {
		return
	}
	if fit := t.cfg.capFitW(t.ctl, t.in, capW, p.cmdW); fit+wattTolerance < p.d.Command.W() {
		p.d.Command, p.d.Binding = commandAt(t.k, fit, fit), bindingOfRule(ruleCapReduction)
	}
}

// gate is the protection-gate phase: the one gate (OBL-SAFETY-001.C6,
// REQ-PROTECTION-STATE-UNKNOWN-001) over any start or stop the proposal makes,
// held where the declared protections forbid it
// (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING), from a load that runs by a
// command of the core's that still holds at it, or as found at the first
// decision.
func (t *tick) gate() {
	p := &t.p
	proposedW := p.d.Command.W()
	if w, keep, held := t.cfg.gate(p.next.Protect, p.on, p.cmdW, proposedW, t.now); held {
		decl := t.cfg.Load.Protections
		var h ProtectionHold
		var ok bool
		if !p.on && proposedW > 0 {
			h, ok = decl.StartHold(p.next.Protect, t.now)
		} else {
			h, ok = decl.StopHold(p.next.Protect, t.now)
		}
		if ok {
			p.d.Hold = &h
		}
		p.d.Command, p.d.Binding = commandAt(t.k, w, w), bindingOfRule(ruleProtection)
		if keep {
			p.d.Command = holdAt(t.k, w, w)
		}
		if !(t.siteFresh && t.drawFresh) {
			p.d.Binding = bindingOfRule(ruleStale)
		}
	}
}

// limits is the hard-limits phase, applied last, over the gate: each entry of
// the table in this phase, in table order.
func (t *tick) limits() {
	for _, e := range precedence {
		if e.phase != phaseLimits {
			continue
		}
		if e.apply != nil {
			e.apply(t)
		}
	}
}

// reduceForLimit is the reduction for import above the site's import limit
// (REQ-CAP-REDUCTION-001.C4), which passes the gate. On a tie the table names
// it over the rules it lists (a request, a device protection); the command is
// unchanged.
func (t *tick) reduceForLimit() {
	p := &t.p
	p.limitW, p.limited, p.stretch = t.cfg.limitReduction(t.ctl, t.in, p.cmdW, p.found, &p.next, t.siteFresh, t.drawFresh, t.now)
	if p.limited {
		switch {
		case p.limitW < p.d.Command.W():
			p.d.Command, p.d.Binding = commandAt(t.k, p.limitW, p.limitW), bindingOfRule(ruleLimitReduction)
		case p.limitW == p.d.Command.W() && namedOverTie(ruleLimitReduction, p.d.Binding):
			p.d.Binding = bindingOfRule(ruleLimitReduction)
		}
	}
	p.decided = p.d.Command
}

// liftToFloor is the lift of a running load to its floor
// (DEC-RUNNING-LOAD-NEVER-BELOW-FLOOR): a load the core keeps running is
// commanded at no less than its floor as it stands at this decision, so a
// command held below a floor that has since risen (a floor declared in
// current, at a higher voltage) is lifted to it. It applies once, to the
// settled command, and never over the hard limit. It never starts a stopped
// load and never lifts one being stopped: only a command to run, to a load
// that runs, is lifted. The binding that held the command is unchanged: it
// still keeps the load from anything higher. The lift is made only on fresh
// measurements: while one the command relies on is stale (the same condition
// that names BindingStale), the stale path's hold or lowering stands, to at
// most the lower of the previous command and the floor (OBL-SAFETY-001), and
// its stale grace stops the load as before.
func (t *tick) liftToFloor() {
	p := &t.p
	if !(t.on && t.siteFresh && t.drawFresh && p.d.Command.W() > 0) {
		return
	}
	lifted := t.k.levels().Lift(p.d.Command.W())
	// Never above the command in force or the floor, whatever the kind's
	// settle gives (DEC-CORE-PER-KIND-CONTROLLER).
	lifted = math.Min(lifted, math.Max(p.d.Command.W(), t.cfg.Load.FloorW))
	if p.limited {
		lifted = math.Min(lifted, p.limitW)
	}
	if lifted > p.d.Command.W() {
		ceilW := noCeiling
		if p.limited {
			ceilW = p.limitW
		}
		p.d.Command = t.retarget(p.d.Command, lifted, ceilW)
	}
}

// clampToStanding keeps a standing command, never raised: a load that has left
// its commanded state and is not resumed stays under the command it stands
// under.
func (t *tick) clampToStanding() {
	p := &t.p
	if t.selfStopped && p.cmdW == 0 {
		t.entitled = !p.d.Command.Keep() && p.d.Command.W() >= t.cfg.Load.FloorW
	}
	if t.left && !t.resumed {
		p.d.Command = t.retarget(p.d.Command, math.Min(p.d.Command.W(), t.standW), noCeiling)
	}
}

// record is the record phase: the proposal becomes the decision, and it keeps
// the decision's bookkeeping: the protection state, the kind's record of the
// command, the restart and retries, and what the load is counted at, and sets
// the command in force.
func (t *tick) record() {
	cfg, ctl, in, prev, now, next := t.cfg, t.ctl, t.in, t.prev, t.now, &t.next
	p := &t.p
	*next = p.next
	next.LimitCap = p.stretch
	if in.Fault {
		next.Restart = BindingFault // OBL-SAFETY-001.C13: restarted at no more than its floor
	}
	d := p.d
	if in.Available {
		decidedW := p.decided.W()
		if t.passed != nil {
			decidedW = math.Min(decidedW, t.passed.W())
		}
		cfg.pursue(ctl, in, t.cmdW, decidedW, t.drawFresh, next, now)
		if next.Alternative && !in.Fault && d.Binding != BindingLost {
			d.Binding = bindingOfRule(ruleAlternative)
		}
	}
	if t.passed != nil {
		d.Command = *t.passed // what the load received
	}
	// What the load received is checked as every command is: one its kind
	// cannot give is lowered or off, never taken as in force.
	d.Command = t.k.levels().Settle(d.Command, noCeiling)
	d.Reports = t.reports
	d.Reason = reason(d.Binding, d.Hold, cfg.Zone)
	// A load whose run state is unknown may run: a command to off stops it.
	// A stop the core commands to a load that has stopped by itself is no
	// further stop.
	switch {
	case d.Command.Keep():
	case (t.on || !next.Protect.Known) && !(d.Command.W() > 0):
		if stops(next.Protect, t.on) {
			next.Protect = next.Protect.Stopped(now)
		}
		if in.Request.Kind != RequestStop && in.Available && !in.Fault {
			next.AutoStoppedAt = now
		}
	case !t.on && d.Command.W() > 0 && !next.Protect.Running:
		// A start is a command to run a load the record does not hold
		// running; a resume of one it holds running (it reports running at
		// no draw) is none (DEC-LAYERED-PURE-DECISION-CORE).
		next.Protect = next.Protect.Started(cfg.Load.Protections, now)
	}
	// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING: the one pending stop counts
	// once, when the load is judged stopped, through the same level-wise step
	// as at the start of the decision, so a stop commanded to a load already
	// seen stopped counts now ([Config.reconcile]); when it is next started
	// ([protect.State.Started]); or, only where it is the core's own commanded
	// stop, when the alternative reduction enforces it
	// ([protect.State.Enforced]); never while the load runs by the record.
	next.Protect = cfg.reconcile(next.Protect, t.seen, in, t.drawFresh, now)
	if next.Alternative {
		next.Protect = next.Protect.Enforced(cfg.Load.Protections, now)
	}
	t.k.record(recordCtx{d: d, cmdW: t.cmdW, lapsed: t.lapsed, changed: t.changed(d), prevKeep: t.prev.Command.Keep(),
		now: now, next: next})
	if t.changed(d) {
		next.SentAt = now
	}
	if d.Command.W() > 0 && !d.Command.Keep() {
		next.Restart = "" // the restart or resume at no more than the floor is made
	}
	cfg.retry(ctl, in, &d, next, t.left, t.resumed, t.drawFresh, t.entitledToRun(d.Command), now)
	cfg.countSelfStops(prev, next, t.selfStopped, cfg.stoppedAfterRunning(next.Protect, in), in, now)
	t.nameForcedLimit(&d)
	if t.selfStopped && !t.resumed {
		d.StoppedByItself = true
		d.RestartAt, d.RestartSpent = cfg.restartDue(next, now)
	}
	d.Conditions = Conditions{Fault: in.Fault, Idle: in.Satisfied, NotResponding: next.NotResponding,
		KeepsStopping:       cfg.keepsStopping(next.SelfStops, next.SelfStopPending),
		FailSafeUnconfirmed: !in.FailSafeConfirmed}
	// REQ-LOST-LOAD-001.C4: the higher of the command in force and the latest
	// plausible measured draw.
	// The command this decision sends counts too, so a start or a raise is
	// counted at its new level at once, and the previous command while the
	// load may still be at it. Counting is the one reading that stays on the
	// previous bound after a lost stretch: it is an upper bound on what the
	// load may draw, never a command to it, and a load whose run state is
	// unknown on its return may still draw what it was counted at while lost.
	bound := prev.Command.W()
	if t.lapsed {
		bound = prev.LostCountedW
	}
	d.CountedW = math.Max(bound, d.Command.W())
	if next.DrawSeen {
		d.CountedW = math.Max(d.CountedW, next.DrawW)
	}
	var given []Reduction
	given, next.Missed, next.MissedMarginW = cfg.following(in, prev, now)
	next.Given = cfg.given(ctl, given, in, t.cmdW, d.Command, t.drawFresh, now)
	next.Command = d.Command
	next.ByHeadroom = t.drawFresh && cfg.byHeadroom(prev, *next, in, d.Command.W())
	t.d = d
}

// entitledToRun is whether the load, commanded cmd, is entitled to run, which
// its retries are judged on.
func (t *tick) entitledToRun(cmd Command) bool {
	cfg, a := t.cfg, t.in.Alloc
	if !t.selfStopped {
		return !cmd.Keep() && cmd.W() >= cfg.Load.FloorW
	}
	// Judged from what its demand would start, not from the command sent
	// while its restart is held (REQ-SELF-STOPPED-LOAD-001.C2). A load not
	// restarted again takes no room from the others, so what its demand would
	// start is what it is entitled to, not what is left beside them
	// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
	return t.entitled || a.Set && t.next.Retries >= cfg.RetryCount && a.CeilW >= cfg.Load.FloorW
}

// lost reports whether the load is lost at now: it has never reported, or its
// last report is the configured loss bound old or older
// (REQ-LOST-LOAD-001.C1). A report stamped after now is not yet received.
func (cfg Config) lost(in Inputs, now time.Time) bool {
	r := in.LastReport
	return r.IsZero() || r.After(now) || now.Sub(r) >= cfg.LossBound
}

// decideLost is the decision for a lost load: it is not commanded, and its
// other inputs are ignored, so it keeps its last known availability and its
// session. It is counted by [Config.LostCount]. Once it reports again it resumes at no more than
// its floor ([State.Restart]).
func (cfg Config) decideLost(k controller, in Inputs, prev State, now time.Time) (Decision, State) {
	next := prev
	if next.LostSince.IsZero() {
		next.LostSince = now
		// REQ-PROTECTION-STATE-UNKNOWN-001.C3: its fail-safe may stop it, and
		// that stop counts, once, however its return shows it.
		next.Protect = next.Protect.Lost()
	}
	next.Restart = BindingLost
	// REQ-SELF-STOPPED-LOAD-001.C3: a self-stop counted before the loss has stood;
	// a satisfied report after the return does not withdraw it (a count is judged
	// from the one transition, never a flag latched across later events).
	next.SelfStopPending = false
	k.lost(&next)
	// REQ-LOST-LOAD-001.C2: the shared lost-load count ([Config.LostCount]); a
	// load never commanded is timed from when it was first seen lost.
	anchor, known := prev.CommandedAt, !prev.CommandedAt.IsZero()
	if !known {
		anchor = next.LostSince
	}
	counted := cfg.LostCount(prev.Command.W(), known, anchor, in.LoadDraw, now)
	next.LostCountedW = counted
	return Decision{Command: NoCommand(), Binding: BindingLost, CountedW: counted,
		Conditions: Conditions{Lost: true, NotResponding: prev.NotResponding}}, next
}

// left reports whether the load has left its commanded state
// (REQ-SELF-STOPPED-LOAD-001): a fresh measurement of its draw,
// taken more than its declared response time after the command in force was
// sent at or above its floor ([continuous.Config.Responded]), shows it not
// drawing, at or below the configured tolerance ([continuous.Config.Drawing]),
// whatever run state it reports. Only a command that still holds at the load can be left:
// one sent before a lost stretch does not, and the restart that ends it is
// judged from when it is sent ([State.SentAt]).
func (cfg Config) left(ctl continuous.Config, in Inputs, prev State, drawFresh bool) bool {
	return prev.LostSince.IsZero() && cfg.leftCommand(ctl, in, prev.Command, prev.SentAt, drawFresh)
}

// leftCommand is [Config.left] for the command in force cmd, sent at sentAt,
// still holding at the load: the one measured-draw rule both the decision
// step and [Config.Track] read.
func (cfg Config) leftCommand(ctl continuous.Config, in Inputs, cmd Command, sentAt time.Time, drawFresh bool) bool {
	return in.Available && !in.Fault && !cmd.Keep() && cmd.W() >= cfg.Load.FloorW && drawFresh &&
		!ctl.Drawing(in.LoadDraw.Value) && ctl.Responded(sentAt, in.LoadDraw.Received)
}

// selfStopped reports whether the load was seen running under the command it
// was last given, has stopped by itself, and does not report itself satisfied:
// a load told to start that never ran is no such load, and neither is one
// stopped by a command (REQ-SELF-STOPPED-LOAD-001.C1, .C2).
func (cfg Config) selfStopped(p protect.State, in Inputs) bool {
	return cfg.stoppedAfterRunning(p, in) && !in.Satisfied
}

// stoppedAfterRunning reports whether the load was seen running under its
// command and has stopped without a stop of the system's own, whether or not it
// reports itself satisfied: its protection against starts holds a start
// whatever its report says (REQ-SELF-STOPPED-LOAD-001.C1, .C2).
func (cfg Config) stoppedAfterRunning(p protect.State, in Inputs) bool {
	return p.SeenRunning && p.Known && !p.Running && !p.StopSent && in.Available && !in.Fault
}

// countSelfStops keeps the times the load has stopped by itself: one is
// counted when the load is first found stopped by itself, kept while it is
// within the configured period and no more than the configured number of the
// latest (REQ-SELF-STOPPED-LOAD-001.C3). A self-stop exactly the period old is
// outside it.
//
// A stop reported satisfied is a finished cycle, not a trip: it is not counted,
// whether the report comes with the stop or after it. A satisfied report may lag
// the stop by a decision, so a self-stop is counted when first found and
// withdrawn if the next decision reports the load satisfied; it counts toward
// the alert only once it has stood for that one decision ([Config.keepsStopping]).
func (cfg Config) countSelfStops(prev State, next *State, selfStopped, stopped bool, in Inputs, now time.Time) {
	next.SelfStopped = selfStopped
	next.StopSatisfied = stopped && (prev.StopSatisfied || in.Satisfied)
	var keep []time.Time
	for _, at := range prev.SelfStops {
		if now.Sub(at) < cfg.SelfStopPeriod {
			keep = append(keep, at)
		}
	}
	if prev.SelfStopPending && in.Satisfied && len(keep) > 0 {
		keep = keep[:len(keep)-1]
	}
	next.SelfStopPending = false
	if selfStopped && !prev.SelfStopped && !next.StopSatisfied {
		keep = append(keep, now)
		next.SelfStopPending = true
	}
	if n := cfg.SelfStopCount; n > 0 && len(keep) > n {
		keep = keep[len(keep)-n:]
	}
	next.SelfStops = keep
}

// keepsStopping reports whether the self-stops reach the configured number,
// for a load whose own report tells a finished cycle from a trip
// (REQ-SELF-STOPPED-LOAD-001.C3).
func (cfg Config) keepsStopping(stops []time.Time, pending bool) bool {
	n := len(stops)
	if pending {
		n-- // not yet stood for one decision
	}
	return cfg.ReportsSatisfied && cfg.SelfStopCount > 0 && n >= cfg.SelfStopCount
}

// restartDue is the earliest time the restart of a self-stopped load is due,
// the later of its protection's end and the retry spacing, zero where neither
// is later than now (it waits on surplus alone); and whether its resumes are
// spent, so it is not restarted again.
func (cfg Config) restartDue(s *State, now time.Time) (time.Time, bool) {
	if s.Retries >= cfg.RetryCount {
		return time.Time{}, true
	}
	var at time.Time
	if h, ok := cfg.Load.Protections.StartHold(s.Protect, now); ok {
		at = h.Ends
	}
	if !s.RetriedAt.IsZero() {
		if next := s.RetriedAt.Add(cfg.RetryInterval); next.After(at) {
			at = next
		}
	}
	if !at.After(now) {
		return time.Time{}, false
	}
	return at, false
}

// spaced reports whether a resume may be sent at now: none has been sent in
// the current count, or the configured interval has passed since the last.
func (cfg Config) spaced(retriedAt, now time.Time) bool {
	return retriedAt.IsZero() || now.Sub(retriedAt) >= cfg.RetryInterval
}

// retry keeps the record of a load that has left its commanded state
// (REQ-SELF-STOPPED-LOAD-001). The resume itself is the start
// the one path proposes for it ([Decide]); here it is marked and counted.
// Once the resumes are spent and an interval more has passed with the load
// still left and commanded at or above its floor, it is reported not
// responding. The report clears once it is seen following a command again,
// is satisfied, or its session ends; for a load with no sessions, following
// again also restarts the count.
func (cfg Config) retry(ctl continuous.Config, in Inputs, d *Decision, next *State, left, resumed, drawFresh, entitled bool,
	now time.Time) {
	following := drawFresh && ctl.Drawing(in.LoadDraw.Value)
	switch {
	case !in.Available, in.Satisfied:
		next.NotResponding = false
	case following:
		next.NotResponding = false
		if cfg.Load.AlwaysAvailable {
			next.Retries, next.RetriedAt = 0, time.Time{}
		}
	case resumed:
		d.Resume = true
		next.Retries++
		next.RetriedAt = now
	case left && entitled && next.Retries >= cfg.RetryCount && cfg.spaced(next.RetriedAt, now):
		next.NotResponding = true
	}
}

// observed is the load's run state as the tick shows it, by the one rule
// (DEC-LAYERED-PURE-DECISION-CORE): running when it reports running or a
// fresh measurement of its draw is above the configured tolerance; stopped
// only when neither holds and it reports stopped, a fresh measurement of its
// draw is below the tolerance, or it is unavailable; otherwise unknown.
func (cfg Config) observed(in Inputs, drawFresh bool) protect.Found {
	drawing := drawFresh && cfg.engine(State{}).Drawing(in.LoadDraw.Value)
	switch {
	case in.RunState == protect.Running || drawing:
		return protect.Running
	case in.RunState == protect.Stopped || drawFresh || !in.Available:
		return protect.Stopped
	}
	return protect.Unknown
}

// stops reports whether a command to off stops the load: it may run
// ([protect.State.MayRun]), and where its run state is known it runs by the
// core's command or as found at the first decision (on) and has not stopped
// by itself since.
func stops(p protect.State, on bool) bool {
	return p.MayRun() && (on || !p.Known)
}

// gate is the one protection gate (OBL-SAFETY-001.C6,
// REQ-PROTECTION-STATE-UNKNOWN-001): it applies the declared protections to the
// stop or start a proposed command of w makes, from a load that runs (on: by a
// command of the core's that still holds at it, or as found at the first
// decision), whatever path proposed it. Only the reduction for the site's import
// limit, applied after it ([Config.limitReduction]), overrides it. A command to
// run from off is a start, and one to off a stop where [stops] says so; a load
// whose run state is unknown is held to both, a refused start as a held stop is.
// It returns the command and whether the protections held it. A held stop leaves
// the load at no more than its floor; where the core has not commanded it, at
// its floor, with whether it runs left unchanged ([Command.Keep]) where that is
// unknown.
func (cfg Config) gate(p protect.State, on bool, cmdW, w float64, now time.Time) (float64, bool, bool) {
	decl := cfg.Load.Protections
	if !on && w > 0 && !decl.MayStart(p, now) {
		if !p.Known {
			// It may run: a command to off would be a stop the gate has not
			// judged, so whether it runs is left unchanged, at its floor.
			return cfg.Load.FloorW, true, true
		}
		return 0, false, true
	}
	if stops(p, on) && !(w > 0) && !decl.MayStop(p, now) {
		if !(cmdW > 0) {
			return cfg.Load.FloorW, !p.Known, true
		}
		return math.Min(cmdW, cfg.Load.FloorW), false, true
	}
	return w, false, false
}

// reports are the observations that would loosen how the load is commanded.
func (cfg Config) reports(o Observed) []Report {
	var out []Report
	if maxW := cfg.MaxW(); o.MaxW > maxW {
		out = append(out, Report{What: ReportMaximum, Observed: o.MaxW, Configured: maxW})
	}
	if stepW := cfg.StepW(); o.StepW > 0 && o.StepW < stepW {
		out = append(out, Report{What: ReportResolution, Observed: o.StepW, Configured: stepW})
	}
	if resp := cfg.ResponseTime(); o.ResponseTime > 0 && o.ResponseTime < resp {
		out = append(out, Report{What: ReportResponse, Observed: o.ResponseTime.Seconds(), Configured: resp.Seconds()})
	}
	if o.DrawScale > 1 {
		out = append(out, Report{What: ReportDrawScale, Observed: o.DrawScale, Configured: 1})
	}
	return out
}

// rule is what one of the rules for import cuts, caps and holds gives: the
// most it lets the load draw, and whether it applies at this tick.
type rule struct {
	on      bool
	w       float64
	binding Binding
}

// decideAvailable proposes the command for an available load whose command
// in force is cmdW. The load kind's controller gives the base command (the
// start or rise on fresh data, or the stale-data hold) and its own
// reductions; each rule of the precedence table that lowers it may only lower
// it, and a request sets it. The configured minimum off hold then holds an
// automatic start from surplus alone. It names the binding constraint of the
// first entry of the table that gives the command. It applies neither the
// protection gate nor the reduction for the site's import limit: the later
// phases apply both to every proposal. The kind writes its own state into
// next for the level the proposal settled on, so the import cut's record,
// which recognises a cycling house load, is kept only where the cut gives the
// command.
//
// A load found running at the core's first decision, which the core has not
// commanded, runs (foundRunning), whether found by its report, then taken
// over at its floor, cmdW, or by drawing above the tolerance on its own: on
// that decision it is commanded at no more than its floor, by the one rule,
// named as an unconfirmed change, and stopping it is a stop like any other.
func decideAvailable(cfg Config, ctl continuous.Config, k controller, in Inputs, cmdW float64, foundRunning bool, next *State,
	siteFresh, drawFresh bool, now time.Time) Decision {
	req, scheduled := effectiveRequest(in)
	allowanceW := cfg.guaranteedDraw(in, now)
	fresh := siteFresh && drawFresh
	kp := k.propose(proposeCtx{in: in, cmdW: cmdW, next: next, siteFresh: siteFresh, drawFresh: drawFresh, now: now})
	base := kp.base
	// REQ-CAP-REDUCTION-001.C1, DEC-CORE-PER-KIND-CONTROLLER: the reduction for
	// import above the lowest cap in force, the peak cap or the import limit, is
	// shared code from the data, on the stretch the core advances for it, never
	// only inside one kind's controller.
	capIn := cfg.inputsFor(in, next, siteFresh, drawFresh, lowestCap(cfg.ImportLimitW, in.PeakCapW), allowanceW, now)
	capW, capOn, capStretch := ctl.ReduceFor(capIn, cmdW, next.PeakCap, now)
	// OBL-SAFETY-001.C7: a load found running at the first decision, by its
	// report or by its draw alike, is commanded at no more than its floor on it:
	// one rule, one name. OBL-SAFETY-001.C7, OBL-SAFETY-001.C13: after a lost
	// stretch or a fault, the load next runs at no more than its floor;
	// DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR: a load whose fail-safe is not
	// confirmed armed runs at no more than its floor. Each is an entry of the
	// table that lowers.
	lc := lowerCtx{cfg: cfg, next: next, failSafeConfirmed: in.FailSafeConfirmed, found: foundRunning, fresh: fresh,
		capRule: rule{on: capOn, w: capW}, reductions: kp.reductions, cmdW: cmdW,
		noDemand: in.Standing.None() && req.Kind == RequestNone, drawFresh: drawFresh, allowanceW: allowanceW,
		guaranteedFn: k.requestLevel, now: now, alloc: in.Alloc, room: cfg.startRoomRule(ctl, in, cmdW, base.w, now)}
	var inForce []lowered
	w := base.w
	for _, e := range precedence {
		if e.lower == nil {
			continue
		}
		if r := e.lower(lc); r.on {
			inForce = append(inForce, lowered{e, r})
			w = math.Min(w, r.w)
		}
	}
	// REQ-REQUEST-PROMPTNESS-001: a request sets the command: a
	// stop at once, a forced run held at its level rather than risen above it:
	// its set power rounded up at the configured step, then down to a coarser
	// resolution observed (continuous.Config.GuaranteedLevel).
	reqRule := requestRule(k, req, scheduled, allowanceW)
	if reqRule.on {
		w = math.Min(w, reqRule.w)
	}
	if !(w > 0) { // off, or a non-numeric value
		w = 0
	}
	// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: at a resolution coarser than
	// configured, only whole steps of it, rounded down, and never below the
	// floor of a load that runs.
	// DEC-CORE-PER-KIND-CONTROLLER: the level the rules left is the ceiling of
	// the command the kind's resolution gives it, with the floor's allowance
	// only for a load that runs (it is lifted to its floor).
	ceilW := w
	if w > 0 && (foundRunning || cmdW > 0) {
		ceilW = math.Max(w, cfg.Load.FloorW)
	}
	w = k.levels().Quantize(w)
	d := Decision{Command: commandAt(k, w, ceilW), Binding: base.binding}
	// The first entry of the table that gives the command names it. Stale
	// data, a hard limit, and the safety holds at the floor are named over a
	// request: a forced run is held there too.
	binding, safety := bindingAndSafetyNamed(inForce, base, w, d.Binding)
	d.Binding = binding
	if slices.ContainsFunc(inForce, func(l lowered) bool { return l.e.rule == ruleAllocProtected }) {
		d.Binding, d.Hold = protectionNaming(cfg, next, d.Binding, d.Hold, now)
	}
	// DEC-HOLD-THROUGH-CYCLING-HOUSE-LOAD: a cut is recorded, and counted towards
	// recognising a cycling house load, only where it set the command; a cap
	// reduction, the stale-data hold or the floor hold that sets a lower one
	// leaves no cut behind.
	if kp.finish != nil {
		kp.finish(next, w)
	}
	next.PeakCap = capStretch
	if reqRule.on && reqRule.w == w && fresh && !safety {
		d.Binding = reqRule.binding
	}
	if cfg.batteryHeld(k, in, w, d.Binding, !safety && fresh, now) {
		d.Binding = bindingOfRule(ruleBatteryHold)
	}

	// The system's own minimum off hold holds only an automatic start from
	// surplus alone.
	if cfg.holdsMinOff(req, cmdW, w, allowanceW, next, now) {
		d.Command, d.Binding = commandAt(k, 0, noCeiling), bindingOfRule(ruleMinOffHold)
	}
	return d
}

// lowered is a table entry in force and the rule it lowered with.
type lowered struct {
	e entry
	r rule
}

// bindingAndSafetyNamed is the binding the first entry of the table that gives
// the command w names it by (the given binding when none does), and whether any
// entry giving it is a safety hold. An entry names it as its own binding,
// except that the load's own limit at the level the allocator's plain ceiling
// also gives keeps the controller's binding, so a load at its maximum says so
// (JRN-REVIEW-ENERGY-001.C1, DEF-BINDING-CONSTRAINT).
func bindingAndSafetyNamed(inForce []lowered, base rule, w float64, b Binding) (Binding, bool) {
	named, safety := false, false
	for _, l := range inForce {
		if l.r.w != w {
			continue
		}
		if !named {
			named = true
			b = l.e.binding
			if controllerNamedOver(base.binding, l.e.rule) && base.w == w {
				b = base.binding
			}
		}
		safety = safety || l.e.safety
	}
	return b, safety
}

// protectionNaming is the binding and hold an off load a device protection
// holds, with surplus that would start it, is named by: which protection and
// when it ends, as the one binding or beside stale data, which keeps
// precedence; a protection already over falls back to the allocator's grant
// (JRN-REVIEW-ENERGY-001.C1, OBL-SAFETY-001.C15).
func protectionNaming(cfg Config, next *State, b Binding, hold *ProtectionHold, now time.Time) (Binding, *ProtectionHold) {
	h, ok := cfg.Load.Protections.StartHold(next.Protect, now)
	switch {
	case ok && (b == BindingProtection || b == BindingStale):
		return b, &h
	case !ok && b == BindingProtection:
		return bindingOfRule(ruleAllocated), hold
	}
	return b, hold
}

// batteryHeld reports whether the command is held below what its demand
// entitles because the battery covers the site's draw
// (REQ-BATTERY-DRAW-001.C4): that says so, in place of the surplus limit that
// names the same hold. safeFresh is false when a safety hold names the command
// or the data is not fresh.
func (cfg Config) batteryHeld(k controller, in Inputs, w float64, binding Binding, safeFresh bool, now time.Time) bool {
	return cfg.batteryHolds(in, now) && safeFresh && surplusBound(binding) &&
		w < math.Min(k.requestLevel(in.AllowanceW), cfg.CeilingW())
}

// requestRule is the rule an effective request sets: on for any request,
// bound as a request or as the standing policy's scheduled run, and for a
// forced run at the level the kind guarantees it.
func requestRule(k controller, req Request, scheduled bool, allowanceW float64) rule {
	r := rule{on: req.Kind != RequestNone, binding: bindingOfRule(ruleRequest)}
	if scheduled {
		r.binding = bindingOfRule(ruleScheduledRun)
	}
	if req.Kind == RequestForced {
		r.w = k.requestLevel(allowanceW)
	}
	return r
}

// holdsMinOff reports whether the system's own minimum off hold holds an
// automatic start from surplus alone: a start to w from off, with no request
// and no allowance reaching the floor, within the hold of the last automatic
// stop.
func (cfg Config) holdsMinOff(req Request, cmdW, w, allowanceW float64, next *State, now time.Time) bool {
	return !(cmdW > 0) && w > 0 && req.Kind == RequestNone && !(allowanceW >= cfg.Load.FloorW) &&
		!next.AutoStoppedAt.IsZero() && now.Sub(next.AutoStoppedAt) < cfg.MinOffHold
}

// guaranteedDraw is the load's guaranteed draw on the tick's inputs
// (DEF-GUARANTEED-DRAW): a forced run's set power, none under a stop request,
// and otherwise what its demand entitles, except that a demand the standing
// policy keeps off the battery entitles none while the battery discharges
// (REQ-BATTERY-DRAW-001.C1): a forced run and an urgent demand are not kept off
// it (.C3), and a battery whose measurement is stale does not discharge, so the
// entitlement stays (.C6).
func (cfg Config) guaranteedDraw(in Inputs, now time.Time) float64 {
	req, _ := effectiveRequest(in)
	switch req.Kind {
	case RequestForced: // DEF-GUARANTEED-DRAW: a forced run's set power
		return math.Max(req.W, cfg.Load.FloorW)
	case RequestStop:
		return 0
	}
	if cfg.batteryHolds(in, now) {
		return 0
	}
	return in.AllowanceW
}

// batteryHolds reports whether the load's demand is kept off a discharging
// battery on the tick: it entitles grid draw, the policy keeps it off the
// battery, it is not urgent, and the battery discharges
// (DEF-BATTERY-DISCHARGING). A forced run, one-off or scheduled, is never held.
func (cfg Config) batteryHolds(in Inputs, now time.Time) bool {
	if req, _ := effectiveRequest(in); req.Kind != RequestNone {
		return false
	}
	return in.Standing.KeptOffBattery && !in.Standing.Urgent && in.AllowanceW > 0 && cfg.Site.Discharging(in.Site, now)
}

// effectiveRequest is the instruction that sets the load's command in place
// of its demand: a one-off request, or failing one the standing policy's
// scheduled forced run, which is run as a forced run but is its own input and
// binding, so it can never collide with a request. A request outranks it
// (OBL-SAFETY-001.C15, REQ-REQUEST-PROMPTNESS-001.C1).
func effectiveRequest(in Inputs) (req Request, scheduled bool) {
	if in.Request.Kind == RequestNone && in.Standing.RunW > 0 {
		return Request{Kind: RequestForced, W: in.Standing.RunW}, true
	}
	req = in.Request
	if req.Kind == RequestForced && (math.IsNaN(req.W) || math.IsInf(req.W, 0) || req.W < 0) {
		req.W = 0 // never commanded: a forced run of no usable power runs at the floor
	}
	return req, false
}

// limitReduction is the reduction for import above the site's import limit
// alone (REQ-CAP-REDUCTION-001.C4), timed by its own stretch, for every load
// on every path: the most it lets the load draw, whether it applies, and the
// stretch. It reduces from the command in force, cmdW; a load that may run
// though the core has not commanded it (found running, or its run state
// unknown) from the floor it is held at, so to off.
func (cfg Config) limitReduction(ctl continuous.Config, in Inputs, cmdW float64, foundRunning bool, next *State,
	siteFresh, drawFresh bool, now time.Time) (float64, bool, continuous.CapStretch) {
	limitIn := cfg.inputsFor(in, next, siteFresh, drawFresh, cfg.ImportLimitW, 0, now)
	limitIn.ImportLimit = true
	mayDrawW := cmdW
	if !(cmdW > 0) && (foundRunning || !next.Protect.Known) {
		mayDrawW = cfg.Load.FloorW
	}
	// REQ-CAP-REDUCTION-001.C1: a load returning from a lost stretch, or from
	// a fault, runs at no more than its floor ([State.Restart]), so the
	// command that held before it does not hold, and the reduction for a
	// stretch that has already lasted the cap time cuts from the floor, at
	// once, rather than from that command.
	if next.restartPending() && mayDrawW > cfg.Load.FloorW {
		mayDrawW = cfg.Load.FloorW
	}
	return ctl.ReduceFor(limitIn, mayDrawW, next.LimitCap, now)
}

// pursue is the bookkeeping of the declared alternative reduction, from the
// command in force cmdW and the final command w
// (REQ-REFUSED-REDUCTION-001): a reduction the load refuses, or
// does not follow within its declared response time, is pursued by the
// declared alternative, which holds the load to the command until the core
// decides a higher draw. The response-time clock, ReducedAt, runs from the
// first reduction the load has not followed: a further reduction while it
// still has not does not restart it. It resets only when the load follows
// (its fresh draw is at or below the command in force plus the tolerance) or
// the core raises it. The test runs on every tick, a reducing one included,
// against the command in force before this tick's change.
func (cfg Config) pursue(ctl continuous.Config, in Inputs, cmdW, w float64, drawFresh bool, next *State, now time.Time) {
	if w > cmdW {
		next.ReducedAt, next.Alternative = time.Time{}, false
		return
	}
	if cfg.Load.Alternative && !next.ReducedAt.IsZero() && !next.Alternative {
		notFollowing := drawFresh && ctl.Responded(next.ReducedAt, in.LoadDraw.Received) &&
			ctl.Band(in.LoadDraw.Value, cmdW) > 0
		next.Alternative = in.Refused || notFollowing
	}
	if drawFresh && ctl.Band(in.LoadDraw.Value, cmdW) <= 0 {
		next.ReducedAt = time.Time{}
	}
	if w < cmdW && next.ReducedAt.IsZero() {
		next.ReducedAt = now
	}
}

// lowestCap is the lowest import cap in force, of the site's import limit and
// the peak-import cap; zero when neither is.
func lowestCap(caps ...float64) float64 {
	low := 0.0
	for _, c := range caps {
		if c > 0 && (low == 0 || c < low) {
			low = c
		}
	}
	return low
}

// siteSetsMax is whether the site's hard limit holds the load's maximum below
// its own.
func (cfg Config) siteSetsMax() bool {
	return cfg.Load.MaxSetBy == MaxBySiteLimit && cfg.Load.OwnMaxW > cfg.CeilingW()
}

// allocBinding reports whether b is one of the allocator's waiting reasons.
func allocBinding(b Binding, w allocate.Wait) bool {
	switch b {
	case BindingGuaranteedDraw:
		return w == allocate.WaitGuaranteed
	case BindingHigherRank:
		return w == allocate.WaitPriority
	case BindingSharedRank:
		return w == allocate.WaitShared
	case BindingGiveWay:
		return w == allocate.WaitGiveWay
	case BindingAwaitingLoadReading:
		return w == allocate.WaitAwaiting
	case BindingSiteHardLimit:
		return w == allocate.WaitRoom
	case BindingImportCap:
		return w == allocate.WaitCapRoom
	}
	return false
}

// Lost reports whether the load is lost at now (REQ-LOST-LOAD-001.C1).
func (cfg Config) Lost(in Inputs, now time.Time) bool { return cfg.lost(in, now) }

// AchievableW is the most the load can draw: its ceiling within its hard
// limits, and no more than the value of the lowest import cap in force, with no
// forecast of the house load (the deadline's margin absorbs that)
// (DEF-LATEST-START, REQ-LATEST-START-001.C3).
func (cfg Config) AchievableW(in Inputs) float64 {
	w := cfg.CeilingW()
	if c := lowestCap(cfg.ImportLimitW, in.PeakCapW); c > 0 {
		w = math.Min(w, c)
	}
	return w
}

// OffLeft is the declared minimum off time still to pass before the load may
// be started: zero where it runs, has never been seen stopped, or the time has
// passed (REQ-LATEST-START-001.C3). The system's own start wait is control
// tuning, not a protection, and is not counted
// (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING).
func (cfg Config) OffLeft(prev State, now time.Time) time.Duration {
	if !prev.Protect.Known || prev.Protect.Running {
		return 0
	}
	if h, ok := cfg.Load.Protections.StartHold(prev.Protect, now); ok {
		return max(h.Ends.Sub(now), 0)
	}
	return 0
}

// GuaranteedLevelW is the level the load's guaranteed draw (DEF-GUARANTEED-DRAW)
// runs it at on the inputs: the level its kind gives a forced run of it, never
// above the most it may be commanded to, and none where the guaranteed draw is
// below its floor. It is what the allocator feeds from surplus first.
func (cfg Config) GuaranteedLevelW(in Inputs, prev State, now time.Time) float64 {
	g := cfg.guaranteedDraw(in, now)
	if !(g >= cfg.Load.FloorW) || !(g > 0) {
		return 0
	}
	ctl := cfg.controlFor(prev, in.Observed.StepW)
	w := math.Min(cfg.controllerFor(ctl).requestLevel(g), cfg.CeilingW())
	// REQ-SURPLUS-PASSES-ON-001.C2: no more is reserved for a forced run than
	// the site's hard limit leaves it room to take.
	if r := cfg.roomRule(ctl, in, now); r.on {
		w = math.Min(w, r.w)
	}
	return w
}

// StartNeedW is the surplus the load's own start rule needs before it starts
// from off, beyond its guaranteed draw: what the allocator reserves it ahead of
// lower-ranked loads (OBL-OBJECTIVE-001.C5). Zero or less means the guaranteed
// draw alone covers it.
func (cfg Config) StartNeedW(in Inputs, prev State, now time.Time) float64 {
	g := cfg.guaranteedDraw(in, now)
	if cfg.Kind == KindOnOff {
		return cfg.OnOff.StartNeedW(prev.OnOff, g)
	}
	return cfg.controlFor(prev, in.Observed.StepW).StartNeedW(g)
}

// ReserveW is the most a running load is reserved in the surplus shares while
// its command is capped for drawing less than it was offered, given its fresh
// measured draw: the surplus it leaves passes on to the next-ranked demand
// (REQ-UNCOMMANDED-DRAW-001.C2, REQ-SURPLUS-PASSES-ON-001.C2). Zero means no
// bound: the cap is not in force, or the load is not a continuous one. It
// bounds the share only, never the load's ceiling or its count against a hard
// limit. The step is the one the load was observed applying, as the command
// path rounds with, so the reservation and the cap agree
// (REQ-UNDERDRAW-HEADROOM-001.C1).
func (cfg Config) ReserveW(prev State, observedStepW, drawW float64) float64 {
	if cfg.Kind != KindContinuous || !prev.Control.Capped || !(prev.Command.W() > 0) {
		return 0
	}
	return cfg.controlFor(prev, observedStepW).CapW(drawW)
}

// byHeadroom reports whether cmdW, the command the load received, is down by
// the underdraw headroom alone: the cap is in force, and cmdW is less than a
// whole step under the level it sets for the load's draw. It is judged on the
// level, not on which limit the decision names, since the allocator's reserve
// share gives the same level and is named on the tie; any limit that takes the
// command a step or more under it is another limit's lowering
// (DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE). The cap in force is the
// one this decision saw, or the one the allocator reserved by.
func (cfg Config) byHeadroom(prev, next State, in Inputs, cmdW float64) bool {
	if cfg.Kind != KindContinuous || !(prev.Control.Capped || next.Control.Capped) || !(cmdW > 0) {
		return false
	}
	ctl := cfg.controlFor(prev, in.Observed.StepW)
	step := math.Max(ctl.StepW, ctl.AppliedStepW)
	return cmdW > ctl.CapW(math.Max(in.LoadDraw.Value, 0))-step*(1-1e-9)
}

// HeldWords says, in plain words, which protection keeps the load as it is on
// this tick, from stopping where it is commanded to run and from starting where
// it is off, and until when; empty where none does. It is judged on the tick's
// own state, never a previous decision's, so a hold on its first tick, or on
// the first tick after a restart, is already seen, and so is one no decision
// has yet run into (OBL-SAFETY-001.C6, REQ-GIVE-WAY-001.C2).
func (cfg Config) HeldWords(prev State, now time.Time) string {
	decl := cfg.Load.Protections
	var h ProtectionHold
	var ok bool
	switch {
	case prev.Command.W() > 0:
		h, ok = decl.StopHold(prev.Protect, now)
	case !prev.Protect.Running:
		h, ok = decl.StartHold(prev.Protect, now)
	}
	if !ok {
		return ""
	}
	return HoldWords(h, cfg.Zone)
}

// HoldWords says in plain words which declared protection holds the load and
// when it ends, for a demand that waits on it.
func HoldWords(h ProtectionHold, zone *time.Location) string {
	what := holdNames[h.What]
	if what == "" {
		what = "a protection of the device"
	}
	return fmt.Sprintf("is held by %s until %s", what, holdEnd(h.Ends, zone))
}

// HeldForOneChange is the decision d with its raise or start held back for the
// one change a step allows (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME):
// the command is the one in force, or off for a load never commanded, and the
// binding says which load changes this step.
func HeldForOneChange(cfg Config, d Decision, prev State, by string) Decision {
	d.Command = prev.Command
	if prev.Command.None() {
		d.Command = cfg.Levels().Command(0)
	}
	d.Binding = BindingOneChange
	d.Limit = ForcedLimit{}
	d.Reason = "Another load, " + by + ", is started or raised first. This one waits its turn."
	d.Resume = false
	return d
}

// surplusBound reports whether the binding is a limit of the surplus itself,
// or the cut of import the battery's discharge counts as, the only kinds a
// battery hold is named in place of.
func surplusBound(b Binding) bool {
	return b == BindingNoSustainedSurplus || b == BindingLatest || b == BindingHysteresis || b == BindingImportCut
}
