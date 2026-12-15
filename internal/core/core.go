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
	"math"
	"time"

	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/protect"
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
	BindingProtection          Binding = "device-protection"
	BindingAlternative         Binding = "alternative-reduction"
	BindingLost                Binding = "lost-link"
	BindingFault               Binding = "fault"
	BindingFailSafe            Binding = "fail-safe-unconfirmed"
)

// Bindings returns the documented binding-constraint set.
func Bindings() []Binding {
	return []Binding{BindingStale, BindingUnavailable, BindingNoSustainedSurplus, BindingLatest, BindingHysteresis,
		BindingMaximum, BindingUnconfirmed, BindingHeadroom, BindingAwaitingLoadReading, BindingImportCap,
		BindingImportCut, BindingCycling, BindingRequest, BindingProtection, BindingAlternative, BindingLost,
		BindingFault, BindingFailSafe}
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
)

// Command is the instruction to a load: which kind of instruction it is and,
// where it has one, at what level. Its fields are not exported, so a
// combination that cannot be meant (a hold that is also no command, a level
// beside no command) cannot be built: make one with [Level], [Hold] or
// [NoCommand] (DEC-CORE-PER-KIND-CONTROLLER). The zero value is off.
type Command struct {
	instr instruction
	w     float64
}

// Level is the instruction to run at w watts; zero is off.
func Level(w float64) Command { return Command{instr: instructLevel, w: w} }

// Hold is the instruction to leave whether the load runs unchanged, a running
// one drawing no more than w.
func Hold(w float64) Command { return Command{instr: instructHold, w: w} }

// NoCommand is no instruction at all: nothing is sent to the load.
func NoCommand() Command { return Command{instr: instructNone} }

// W is the command's level in watts: zero for off, and for no command.
func (c Command) W() float64 { return c.w }

// Keep reports whether the command is a hold of the run state.
func (c Command) Keep() bool { return c.instr == instructHold }

// None reports whether it is no command.
func (c Command) None() bool { return c.instr == instructNone }

// withW is the same kind of instruction at another level.
func (c Command) withW(w float64) Command { return Command{instr: c.instr, w: w} }

// Load is one continuous controlled load's part of the installation
// configuration.
type Load struct {
	// FloorW is the load's floor: the lowest non-zero power it may run at.
	FloorW float64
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
	// AlwaysAvailable declares a load that is always available, so it has no
	// sessions (DEF-SESSION).
	AlwaysAvailable bool
}

// Config is the installation configuration the decision step reads.
type Config struct {
	Site site.Config
	Load Load
	// Control is the continuous-load controller's configuration. Its floor is
	// the load's: Load.FloorW is the one place the floor is set.
	Control continuous.Config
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

// Inputs are the measurements injected for one tick.
type Inputs struct {
	Site site.Inputs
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
// stretch as this tick judged it), StepW (the coarsest resolution seen so
// far), CommandedAt (now), Available (as reported now), LostSince and
// LostCountedW (cleared: the load has reported) and SentAt (now, whenever a
// command is sent as a change, a resume or the first after a lost stretch).
// A lost tick sets afresh only LostSince, LimitCap and Control's Cap (the over-cap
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
	// StaleSince is the first tick of the current stretch on which the site's
	// or the load's measurement was stale; zero while both are fresh.
	StaleSince time.Time
	// Protect is the state the declared protections are judged on.
	Protect protect.State
	// LimitCap is the timing of reductions for the site's import limit alone,
	// which pass the declared protections.
	LimitCap continuous.CapStretch
	// AutoStoppedAt is when the core last stopped the load on its own, which
	// the configured minimum off hold runs from.
	AutoStoppedAt time.Time
	// StepW is the coarsest resolution the load has been seen to apply its
	// commands at; zero for none coarser than configured.
	StepW float64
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
	// Available is the load's last known availability, kept while it is lost;
	// SessionStart is when it last became available, the start of its
	// current session.
	Available    bool
	SessionStart time.Time
	// SentAt is when the command in force was last sent as a change or a
	// resume, which the test for a load that has left its commanded state
	// runs from.
	SentAt time.Time
	// Retries are the resumes sent in the current count, the last at
	// RetriedAt; NotResponding is set once they have failed.
	Retries       int
	RetriedAt     time.Time
	NotResponding bool
	// DrawW is the load's latest plausible measured draw, fresh or not, and
	// DrawSeen whether there has been one.
	DrawW    float64
	DrawSeen bool
	// Link is the latest link establishment the core has seen the load on;
	// zero before the first.
	Link time.Time
}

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
	// Resume is set when the command is sent as a resume of a load that has
	// left its commanded state, distinct from the routine refresh of the same
	// command.
	Resume bool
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

// passedWithin is the decided command lowered to the level the load gate
// passed, in the gate's kind of instruction (hold or level).
func passedWithin(decided, passed Command) Command {
	w := math.Min(decided.W(), passed.W())
	if passed.Keep() {
		return Hold(w)
	}
	return Level(w)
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
	prev = cfg.advanceStretches(in, prev, now)
	if Relinked(prev.Link, in.Link) {
		// REQ-LINK-ESTABLISHMENT-001.C3: a link established anew, however
		// brief the break and whether or not it was seen as lost, is fed to
		// the loss rule as one lost decision, so the load resumes at no more
		// than its floor on its return. REQ-LINK-ESTABLISHMENT-001.C4: the
		// run of site measurements and the surplus samples from before the
		// break are not used after it.
		d, next := cfg.decideLost(prev, now)
		next.Link, next.Run, next.Window = in.Link, site.Run{}, site.Window{}
		return d, next
	}
	if cfg.lost(in, now) {
		return cfg.decideLost(prev, now) // REQ-LOST-LOAD-001
	}
	t := cfg.observe(in, prev, now)
	d := t.propose(passed)
	return t.record(d)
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
	prev.Control.Cap = continuous.CapStretchStep(cin, prev.Control.Cap)
	return prev
}

// tick is one connected decision in progress: what [Config.observe] brought
// up to date and every later phase of the decision reads.
type tick struct {
	cfg                  Config
	ctl                  continuous.Config
	in                   Inputs
	prev, next           State
	now                  time.Time
	reports              []Report
	siteFresh, drawFresh bool
	seen                 protect.Found
	lapsed               bool
	// cmdW is the command in force, read by every rule; standW the command
	// the load stands under, kept where it has left its commanded state.
	cmdW, standW                    float64
	foundRunning, left, resumed, on bool
}

// observe brings the decision step's memory up to date with the tick's
// measurements ([Decide]).
func (cfg Config) observe(in Inputs, prev State, now time.Time) *tick {
	t := &tick{cfg: cfg, in: in, prev: prev, now: now}
	ctl := cfg.Control
	ctl.FloorW, ctl.Site = cfg.Load.FloorW, cfg.Site
	t.reports = cfg.reports(in.Observed)
	stepW := prev.StepW
	if o := in.Observed.StepW; o > ctl.StepW && o > stepW {
		stepW = o // REQ-OBSERVED-ONLY-TIGHTENS-001.C1: kept thereafter
	}
	ctl.AppliedStepW = stepW // only ever lowers a command (continuous.Config.Applied)
	t.ctl = ctl
	t.siteFresh = cfg.Site.Fresh(in.Site, now)
	t.drawFresh = cfg.Load.Draw.Fresh(in.LoadDraw, now)
	// The next state is the previous one carried forward: every field is kept
	// unless this tick changes it on purpose ([State]). The fields a connected
	// tick sets afresh are set here or where their rule runs below.
	next := prev
	next.Run = site.NextRun(cfg.Site, prev.Run, in.Site, now)
	next.StepW = stepW
	next.CommandedAt = now        // the core commands the load at this decision
	next.Available = in.Available // its availability as reported now
	if !in.Link.IsZero() {
		next.Link = in.Link // the link it reports on now
	}
	next.LostSince = time.Time{} // it has reported within the loss bound: no lost stretch
	next.LostCountedW = 0        // counted against the hard limit as connected, below
	// REQ-LOST-LOAD-001.C3, DEF-SESSION: a session is the period since the
	// load last became available; a load declared always available has none.
	if in.Available && !cfg.Load.AlwaysAvailable && (!prev.Available || prev.SessionStart.IsZero()) {
		next.SessionStart, next.Retries, next.RetriedAt = now, 0, time.Time{}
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
	// REQ-IMPORT-CUT-001.C3: a command to run of the core's
	// holds at the load: not on the tick its link returns (the device's
	// fail-safe commanded it while lost) and not under a kept command. Only
	// under one can its draw set its usual excess over its command, and then
	// only a measurement showing it drawing at least that command less the
	// tolerance does, judged by [continuous.State.Observe] from the
	// measurement alone, never from a run state or a floor
	// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY).
	holds := t.cmdW > 0 && !t.lapsed && !prev.Command.Keep()
	next.Control = prev.Control.Observe(ctl, t.cmdW, in.LoadDraw, t.drawFresh, holds, now)
	// DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED: the window counts a declared
	// battery's charging as the standing policy offers it, beside the
	// guaranteed draw that entitles import.
	sin := in.Site
	sin.Offer = site.Offer{Charging: cfg.Site.Offered(in.BatteryThreshold, in.Site.SoC, now), GuaranteedW: cfg.guaranteedDraw(in)}
	next.Window = site.NextWindow(cfg.Site, prev.Window, next.Run, sin, in.LoadDraw, cfg.Load.Draw,
		func(at time.Time) site.Commands { return next.Control.Commanded(ctl, at) }, ctl.Keep(), now)
	next.Control = next.Control.Settle(ctl, next.Window, now)
	switch {
	case t.siteFresh && t.drawFresh:
		next.StaleSince = time.Time{}
	case next.StaleSince.IsZero():
		next.StaleSince = now
	}
	t.next = next
	t.protection()
	return t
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
	if prev.Protect.Begun.IsZero() && t.cmdW > 0 && !prev.Command.Keep() {
		found = protect.Running
	}
	next.Protect = cfg.advance(prev.Protect, found, t.seen, t.lapsed, in, t.drawFresh, now)
	if (prev.Protect.Begun.IsZero() || t.lapsed) && found == protect.Running && !(t.cmdW > 0) {
		t.foundRunning = true
		if in.RunState == protect.Running {
			t.cmdW = cfg.Load.FloorW // it reports running: taken over at its floor
		}
	}
	if prev.Command.Keep() && !next.Protect.Running {
		t.cmdW = 0 // left off: a load that runs is at no more than the kept level
	}
}

// propose is every path's proposal for the tick, with passed, where it is
// set, the command the load gate passed for it ([Received]).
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
func (t *tick) propose(passed *Command) Decision {
	cfg, ctl, in, now, next := t.cfg, t.ctl, t.in, t.now, &t.next
	t.standW = t.cmdW
	t.left = cfg.left(ctl, in, t.prev, t.drawFresh)
	var d Decision
	var stretch continuous.CapStretch
	if t.left && !in.Satisfied && next.Retries < cfg.RetryCount && cfg.spaced(next.RetriedAt, now) {
		r, c, rs := cfg.propose(ctl, in, 0, false, *next, t.siteFresh, t.drawFresh, now)
		t.resumed = !r.Command.Keep() && r.Command.W() >= cfg.Load.FloorW &&
			(passed == nil || !passed.Keep() && passed.W() >= r.Command.W())
		if t.resumed {
			d, next.Control, stretch, t.cmdW = r, c, rs, 0
		}
	}
	if !t.resumed {
		d, next.Control, stretch = cfg.propose(ctl, in, t.standW, t.foundRunning, *next, t.siteFresh, t.drawFresh, now)
	}
	if passed != nil {
		d.Command = passedWithin(d.Command, *passed)
	}
	next.LimitCap = stretch
	if in.Fault {
		next.Restart = BindingFault // OBL-SAFETY-001.C13: restarted at no more than its floor
	}
	t.on = t.foundRunning || t.cmdW > 0
	if in.Available {
		cfg.pursue(ctl, in, t.cmdW, d.Command.W(), t.drawFresh, next, now)
		if next.Alternative && !in.Fault && d.Binding != BindingLost {
			d.Binding = BindingAlternative
		}
	}
	// DEC-RUNNING-LOAD-NEVER-BELOW-FLOOR: a load the core keeps running is
	// commanded at no less than its floor as it stands at this decision, so a
	// command held below a floor that has since risen (a floor declared in
	// current, at a higher voltage) is lifted to it. It applies once, to the
	// settled command, after the declared alternative's bookkeeping, which takes
	// no lift for a raise. It never starts a stopped load and never lifts one
	// being stopped: only a command to run, to a load that runs, is lifted. The
	// binding that held the command is unchanged: it still keeps the load from
	// anything higher. The lift is made only on fresh measurements: while one
	// the command relies on is stale (the same condition that names
	// BindingStale), the stale path's hold or lowering stands, to at most the
	// lower of the previous command and the floor (OBL-SAFETY-001), and its
	// stale grace stops the load as before.
	if t.on && t.siteFresh && t.drawFresh && d.Command.W() > 0 && d.Command.W() < cfg.Load.FloorW {
		d.Command = d.Command.withW(cfg.Load.FloorW)
	}
	if t.left && !t.resumed {
		d.Command = d.Command.withW(math.Min(d.Command.W(), t.standW)) // a standing command is kept, never raised
	}
	if passed != nil {
		d.Command = *passed // what the load received
	}
	d.Reports = t.reports
	return d
}

// record keeps the decision's bookkeeping: the protection state, the
// controller's record of the command, the restart and retries, and what the
// load is counted at, and sets the command in force.
func (t *tick) record(d Decision) (Decision, State) {
	cfg, ctl, in, prev, now, next := t.cfg, t.ctl, t.in, t.prev, t.now, &t.next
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
	if !(d.Command.W() > 0) {
		next.Control = next.Control.Stopped()
	}
	// A change, the first command after a lost stretch, or a resume (a start
	// from off): the command in force before it is cmdW. A return after a
	// lost link and a change from a kept command are each from no command to
	// run of the core's, so [continuous.State.Changed] forgets the load's
	// usual excess on them as on every other start
	// (REQ-IMPORT-CUT-001.C3). Either has a command record
	// already, so fromW changes only the forgetting.
	if d.Command != prev.Command || t.lapsed || t.resumed {
		fromW := t.cmdW
		if t.lapsed || prev.Command.Keep() {
			fromW = 0
		}
		next.Control = next.Control.Changed(ctl, now, fromW, d.Command.W())
		next.SentAt = now
	}
	if d.Command.W() > 0 && !d.Command.Keep() {
		next.Restart = "" // the restart or resume at no more than the floor is made
	}
	cfg.retry(ctl, in, &d, next, t.left, t.resumed, t.drawFresh, now)
	d.Conditions = Conditions{Fault: in.Fault, Idle: in.Satisfied, NotResponding: next.NotResponding,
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
	next.Command = d.Command
	return d, *next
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
// session. It is counted at its last command until its declared fail-safe
// time has passed since the core last commanded it, and at its declared
// fail-safe draw after that. Once it reports again it resumes at no more than
// its floor ([State.Restart]). Its usual excess over its command is
// forgotten here, since a lost link is no change of command and
// [continuous.State.Changed] does not see it.
func (cfg Config) decideLost(prev State, now time.Time) (Decision, State) {
	next := prev
	if next.LostSince.IsZero() {
		next.LostSince = now
		// REQ-PROTECTION-STATE-UNKNOWN-001.C3: its fail-safe may stop it, and
		// that stop counts, once, however its return shows it.
		next.Protect = next.Protect.Lost()
	}
	next.Restart = BindingLost
	// REQ-IMPORT-CUT-001.C3: its usual excess over its command
	// is not known again until it is measured outside any change.
	next.Control = next.Control.LinkLost()
	counted := prev.Command.W()
	if !(now.Sub(prev.CommandedAt) < cfg.Load.FailSafeTime) {
		counted = cfg.Load.FailSafeW
	}
	next.LostCountedW = counted
	return Decision{Command: NoCommand(), Binding: BindingLost, CountedW: counted,
		Conditions: Conditions{Lost: true, NotResponding: prev.NotResponding}}, next
}

// propose is the one path every command of a connected load is proposed on, from
// the command in force cmdW (DEC-LAYERED-PURE-DECISION-CORE), in the decision
// step's phases (DEC-CORE-PER-KIND-CONTROLLER): [Config.proposeCommand], then the
// one protection gate ([Config.gatePhase], OBL-SAFETY-001.C6,
// REQ-PROTECTION-STATE-UNKNOWN-001) judging any start or stop it makes, from a
// load that runs by a command of the core's that still holds at it (cmdW
// above zero) or as found at the first decision, then the hard limits
// ([Config.limitsPhase]), the reduction for import above the site's import
// limit, applied last, over the gate, to off where needed
// (REQ-CAP-REDUCTION-001.C4). It returns the proposal, the controller's state
// and the limit's stretch, and changes nothing else.
func (cfg Config) propose(ctl continuous.Config, in Inputs, cmdW float64, foundRunning bool, next State,
	siteFresh, drawFresh bool, now time.Time) (Decision, continuous.State, continuous.CapStretch) {
	on := foundRunning || cmdW > 0
	d, c := cfg.proposeCommand(ctl, in, cmdW, foundRunning, &next, siteFresh, drawFresh, now)
	d = cfg.gatePhase(d, next, on, cmdW, siteFresh, drawFresh, now)
	d, stretch := cfg.limitsPhase(d, ctl, in, cmdW, foundRunning, next, siteFresh, drawFresh, now)
	return d, c, stretch
}

// proposeCommand is the propose phase: a faulted or unavailable load off, an
// available one by its kind's controller ([decideAvailable]).
func (cfg Config) proposeCommand(ctl continuous.Config, in Inputs, cmdW float64, foundRunning bool, next *State,
	siteFresh, drawFresh bool, now time.Time) (Decision, continuous.State) {
	switch {
	case in.Fault: // OBL-SAFETY-001.C13: stopped
		return Decision{Command: Level(0), Binding: bindingOfRule(ruleFault)}, next.Control
	case !in.Available:
		return Decision{Command: Level(0), Binding: bindingOfRule(ruleUnavailable)}, next.Control
	}
	return decideAvailable(cfg, cfg.controllerFor(ctl), in, cmdW, foundRunning, next, siteFresh, drawFresh, now)
}

// gatePhase is the protection-gate phase: a stop or start the proposal makes
// is held where the declared protections forbid it
// (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING).
func (cfg Config) gatePhase(d Decision, next State, on bool, cmdW float64, siteFresh, drawFresh bool,
	now time.Time) Decision {
	if w, keep, held := cfg.gate(next.Protect, on, cmdW, d.Command.W(), now); held {
		d.Command, d.Binding = Level(w), bindingOfRule(ruleProtection)
		if keep {
			d.Command = Hold(w)
		}
		if !(siteFresh && drawFresh) {
			d.Binding = bindingOfRule(ruleStale)
		}
	}
	return d
}

// limitsPhase is the hard-limits phase: the reduction for import above the
// site's import limit, which passes the gate. On a tie the table names it
// over the rules it lists (a request, a device protection); the command is
// unchanged.
func (cfg Config) limitsPhase(d Decision, ctl continuous.Config, in Inputs, cmdW float64, foundRunning bool,
	next State, siteFresh, drawFresh bool, now time.Time) (Decision, continuous.CapStretch) {
	limitW, limited, stretch := cfg.limitReduction(ctl, in, cmdW, foundRunning, next, siteFresh, drawFresh, now)
	if limited {
		switch {
		case limitW < d.Command.W():
			d.Command, d.Binding = Level(limitW), bindingOfRule(ruleLimitReduction)
		case limitW == d.Command.W() && namedOverTie(ruleLimitReduction, d.Binding):
			d.Binding = bindingOfRule(ruleLimitReduction)
		}
	}
	return d, stretch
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
func (cfg Config) retry(ctl continuous.Config, in Inputs, d *Decision, next *State, left, resumed, drawFresh bool,
	now time.Time) {
	following := drawFresh && ctl.Drawing(in.LoadDraw.Value)
	entitled := !d.Command.Keep() && d.Command.W() >= cfg.Load.FloorW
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
	drawing := drawFresh && cfg.Control.Drawing(in.LoadDraw.Value)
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
	c := cfg.Control
	if o.MaxW > c.MaxW {
		out = append(out, Report{What: ReportMaximum, Observed: o.MaxW, Configured: c.MaxW})
	}
	if o.StepW > 0 && o.StepW < c.StepW {
		out = append(out, Report{What: ReportResolution, Observed: o.StepW, Configured: c.StepW})
	}
	if o.ResponseTime > 0 && o.ResponseTime < c.ResponseTime {
		out = append(out, Report{What: ReportResponse, Observed: o.ResponseTime.Seconds(), Configured: c.ResponseTime.Seconds()})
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
// protection gate nor the reduction for the site's import limit: [Decide]
// applies both to every proposal. The import cut's record, which recognises a
// cycling house load, is kept only where the cut gives the command.
//
// A load found running at the core's first decision, which the core has not
// commanded, runs (foundRunning), whether found by its report, then taken
// over at its floor, cmdW, or by drawing above the tolerance on its own: on
// that decision it is commanded at no more than its floor, by the one rule,
// named as an unconfirmed change, and stopping it is a stop like any other.
func decideAvailable(cfg Config, k controller, in Inputs, cmdW float64, foundRunning bool, next *State,
	siteFresh, drawFresh bool, now time.Time) (Decision, continuous.State) {
	req := in.Request
	allowanceW := cfg.guaranteedDraw(in)
	fresh := siteFresh && drawFresh
	kp := k.propose(in, cmdW, next, siteFresh, drawFresh, now)
	c := kp.state
	base := kp.base
	staleRule := rule{on: !fresh, w: base.w}
	// OBL-SAFETY-001.C7: a load found running at the first decision, by its
	// report or by its draw alike, is commanded at no more than its floor on it:
	// one rule, one name. OBL-SAFETY-001.C7, OBL-SAFETY-001.C13: after a lost
	// stretch or a fault, the load next runs at no more than its floor;
	// DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR: a load whose fail-safe is not
	// confirmed armed runs at no more than its floor.
	lowering := map[ruleID]rule{
		ruleRestartLost:  {on: next.Restart == BindingLost, w: cfg.Load.FloorW},
		ruleRestartFault: {on: next.Restart == BindingFault, w: cfg.Load.FloorW},
		ruleCapReduction: kp.capReduction,
		ruleImportCut:    kp.importCut,
		ruleStale:        staleRule,
		ruleFailSafe:     {on: !in.FailSafeConfirmed, w: cfg.Load.FloorW},
		ruleFound:        {on: foundRunning, w: cfg.Load.FloorW},
		ruleFloorHold:    kp.floorHold,
	}
	w := base.w
	for _, e := range precedence {
		if r := lowering[e.rule]; e.lowers && r.on {
			w = math.Min(w, r.w)
		}
	}
	// REQ-REQUEST-PROMPTNESS-001: a request sets the command: a
	// stop at once, a forced run held at its level rather than risen above it:
	// its set power rounded up at the configured step, then down to a coarser
	// resolution observed (continuous.Config.GuaranteedLevel).
	reqRule := rule{on: req.Kind != RequestNone, binding: bindingOfRule(ruleRequest)}
	if req.Kind == RequestForced {
		reqRule.w = k.requestLevel(allowanceW)
	}
	if reqRule.on {
		w = math.Min(w, reqRule.w)
	}
	if !(w > 0) { // off, or a non-numeric value
		w = 0
	}
	// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: at a resolution coarser than
	// configured, only whole steps of it, rounded down, and never below the
	// floor of a load that runs.
	w = k.quantize(w)
	d := Decision{Command: Level(w), Binding: base.binding}
	// The first entry of the table that gives the command names it. Stale
	// data, a hard limit, and the safety holds at the floor are named over a
	// request: a forced run is held there too.
	named, safety := false, false
	for _, e := range precedence {
		r := lowering[e.rule]
		if !e.lowers || !r.on || r.w != w {
			continue
		}
		if !named {
			d.Binding, named = e.binding, true
		}
		safety = safety || e.safety
	}
	// DEC-HOLD-THROUGH-CYCLING-HOUSE-LOAD: a cut is recorded, and counted towards
	// recognising a cycling house load, only where it set the command; a cap
	// reduction, the stale-data hold or the floor hold that sets a lower one
	// leaves no cut behind.
	if kp.importCut.on && kp.importCut.w == w {
		c = kp.cutState
	}
	if reqRule.on && reqRule.w == w && fresh && !safety {
		d.Binding = reqRule.binding
	}

	// The system's own minimum off hold holds only an automatic start from
	// surplus alone.
	if !(cmdW > 0) && w > 0 && req.Kind == RequestNone && !(allowanceW >= cfg.Load.FloorW) &&
		!next.AutoStoppedAt.IsZero() && now.Sub(next.AutoStoppedAt) < cfg.MinOffHold {
		d.Command, d.Binding = Level(0), bindingOfRule(ruleMinOffHold)
	}
	return d, c
}

// guaranteedDraw is the load's guaranteed draw on the tick's inputs
// (DEF-GUARANTEED-DRAW): a forced run's set power, none under a stop request,
// and otherwise what its demand entitles.
func (cfg Config) guaranteedDraw(in Inputs) float64 {
	switch in.Request.Kind {
	case RequestForced: // DEF-GUARANTEED-DRAW: a forced run's set power
		return math.Max(in.Request.W, cfg.Load.FloorW)
	case RequestStop:
		return 0
	}
	return in.AllowanceW
}

// limitReduction is the reduction for import above the site's import limit
// alone (REQ-CAP-REDUCTION-001.C4), timed by its own stretch, for every load
// on every path: the most it lets the load draw, whether it applies, and the
// stretch. It reduces from the command in force, cmdW; a load that may run
// though the core has not commanded it (found running, or its run state
// unknown) from the floor it is held at, so to off.
func (cfg Config) limitReduction(ctl continuous.Config, in Inputs, cmdW float64, foundRunning bool, next State,
	siteFresh, drawFresh bool, now time.Time) (float64, bool, continuous.CapStretch) {
	// DEC-IMPORT-CAPS-JUDGE-METERED-GRID-IMPORT: the grid's own freshness.
	limitIn := continuous.Inputs{Draw: in.LoadDraw, DrawFresh: drawFresh, Grid: in.Site.Grid,
		GridFresh: cfg.Site.Grid.Fresh(in.Site.Grid, now), SurplusStale: !siteFresh, CapW: cfg.ImportLimitW, Window: next.Window}
	mayDrawW := cmdW
	if !(cmdW > 0) && (foundRunning || !next.Protect.Known) {
		mayDrawW = cfg.Load.FloorW
	}
	// REQ-CAP-REDUCTION-001.C1: a load returning from a lost stretch, or from
	// a fault, runs at no more than its floor ([State.Restart]), so the
	// command that held before it does not hold, and the reduction for a
	// stretch that has already lasted the cap time cuts from the floor, at
	// once, rather than from that command.
	if next.Restart != "" && mayDrawW > cfg.Load.FloorW {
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

// staleHold is the command while a measurement the command relies on is
// stale: nothing is started or raised; with the load's own draw stale it is
// at most the floor, and with only the site's measurement stale at most the
// larger of the floor and the guaranteed draw rounded up to the load's step
// (continuous.Config.GuaranteedLevel), so guaranteed draw already running
// continues. A load whose guaranteed draw is below its floor is
// stopped once the data has been stale for the configured grace.
func staleHold(cfg Config, ctl continuous.Config, in continuous.Inputs, cmdW float64, drawFresh bool, staleSince, now time.Time) float64 {
	if !(cmdW > 0) {
		return 0
	}
	most := cfg.Load.FloorW
	if drawFresh {
		most = ctl.GuaranteedLevel(in.AllowanceW)
	}
	if !(in.AllowanceW >= cfg.Load.FloorW) && now.Sub(staleSince) >= cfg.StaleGrace {
		return 0
	}
	return math.Min(cmdW, most)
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
