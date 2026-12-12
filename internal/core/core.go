// Package core is the decision step for one continuous controlled load. It is
// pure: configuration, the inputs injected for one tick, the previous state
// and the current time go in; the command, its binding constraint and the
// next state come out. It performs no input or output and reads no clock, and
// it depends only on the layers below it: the continuous-load controller, the
// declared device protections and the site layer.
//
// It decides one tick at a time: a reading that arrives between ticks is used
// at the next tick, and no two acts interleave within one decision.
//
// # Binding constraints
//
// Every decision names exactly one binding constraint, the one constraint
// that set its command (DEF-BINDING-CONSTRAINT). The set is documented here
// and grows as later work adds rules:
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
//     and that stop counts toward its declared limit on stops.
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
//     not yet confirmed by a measurement of its own draw taken at least its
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
// Where several of the rules for import cuts, caps and holds give a
// decision's command, it names one, in this order: a cap reduction, an import
// cut on a fresh site measurement, stale data, the floor hold, the cycling
// hold, then the import cap limiting a start or rise. A device protection
// that holds the command is named over a request, and over every rule but a
// hard limit: stale data, or a reduction for the site's import limit. A
// request that sets the command is named over every rule but a hard limit:
// stale data, a reduction for the site's import limit, or an unconfirmed
// change that holds a forced run below its power. While the alternative
// reduction is engaged it is named whatever else binds.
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
// configured tolerance, is taken as just started and run at no more than its
// floor until it is next raised (one that reports running is taken over at
// its floor; one only drawing on its own stays off where nothing starts it,
// which is a stop); a load found stopped is taken as just stopped; and a load
// whose run state is neither reported nor measured is taken as both. Such a
// load may run or not, so the gate takes a command to run as a start and one
// to be off as a stop: while its protections forbid the change, it is
// commanded no change to whether it runs ([Command.Keep]), at no more than its
// floor; a request, the stale-data rules and the site's import limit apply to
// it as to any load, and a stop takes effect once its protections allow it,
// or at once for the site's import limit. Every stop counts toward a declared
// limit on stops, once, when it takes effect: the load is seen stopped, by its
// report, its measured draw or leaving its running state by itself, or the
// alternative reduction engages. The stops in the part of its period before
// the core began are taken as reaching the limit.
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
)

// Bindings returns the documented binding-constraint set.
func Bindings() []Binding {
	return []Binding{BindingStale, BindingUnavailable, BindingNoSustainedSurplus, BindingLatest, BindingHysteresis,
		BindingMaximum, BindingUnconfirmed, BindingHeadroom, BindingAwaitingLoadReading, BindingImportCap,
		BindingImportCut, BindingCycling, BindingRequest, BindingProtection, BindingAlternative}
}

// bindingOf names each limit of the controller as a binding constraint.
var bindingOf = map[continuous.Limit]Binding{
	continuous.NotSustained: BindingNoSustainedSurplus,
	continuous.Latest:       BindingLatest,
	continuous.Hysteresis:   BindingHysteresis,
	continuous.Maximum:      BindingMaximum,
	continuous.Unconfirmed:  BindingUnconfirmed,
	continuous.Headroom:     BindingHeadroom,
	continuous.Awaiting:     BindingAwaitingLoadReading,
	continuous.Cycling:      BindingCycling,
	continuous.ImportCap:    BindingImportCap,
}

// Command is the power the load is told to draw. Zero is off.
type Command struct {
	W float64
	// Keep is set while the load's run state is unknown: whether it runs is
	// left unchanged, so a stopped load is not started and a running one not
	// stopped, and a running one draws no more than W.
	Keep bool
}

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
	// Fault is whether the load reports a fault. The core's stop for a fault
	// comes with lost and self-stopped loads; the safety check reads it.
	Fault bool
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
	// ReducedAt is when the command in force was set by reducing or stopping
	// the load's draw, zero when it was not; Alternative is whether the
	// declared alternative reduction is engaged.
	ReducedAt   time.Time
	Alternative bool
}

// Decision is what one tick decided.
type Decision struct {
	Command Command
	Binding Binding
	// Reports are the run-time observations that would loosen how the load is
	// commanded, reported and not applied.
	Reports []Report
}

// Decide is the decision step. It first brings its memory up to date with
// the tick's measurements: the run of fresh site measurements, what the
// load's own draw shows about its last change, the window of surplus samples
// and whether the hold through a cycling house load has ended, and, at its
// first decision, the protection state it assumes. An unavailable load is
// off. On fresh data the continuous-load controller decides any start or
// rise; on stale data the command is held or lowered, and stopped once the
// stale grace has passed where the guaranteed draw is below the floor. The
// cap reduction, the import cut and the floor hold then lower the command
// where they apply, a request sets it, the declared protections gate any stop
// or start, and the decision names one binding constraint, in the documented
// order.
func Decide(cfg Config, in Inputs, prev State, now time.Time) (Decision, State) {
	ctl := cfg.Control
	ctl.FloorW, ctl.Site = cfg.Load.FloorW, cfg.Site
	reports := cfg.reports(in.Observed)
	stepW := prev.StepW
	if o := in.Observed.StepW; o > ctl.StepW && o > stepW {
		stepW = o // REQ-OBSERVED-ONLY-TIGHTENS-001.C1: kept thereafter
	}
	ctl.StepW = math.Max(ctl.StepW, stepW)
	siteFresh := cfg.Site.Fresh(in.Site, now)
	drawFresh := cfg.Load.Draw.Fresh(in.LoadDraw, now)
	next := State{Command: prev.Command, Run: site.NextRun(cfg.Site, prev.Run, in.Site, now), StaleSince: prev.StaleSince,
		LimitCap: prev.LimitCap, AutoStoppedAt: prev.AutoStoppedAt, StepW: stepW, ReducedAt: prev.ReducedAt,
		Alternative: prev.Alternative}
	next.Control = prev.Control.Observe(ctl, prev.Command.W, in.LoadDraw, drawFresh, now)
	next.Window = site.NextWindow(cfg.Site, prev.Window, next.Run, in.Site, in.LoadDraw, cfg.Load.Draw,
		func(at time.Time) site.Commands { return next.Control.Commanded(ctl, at) }, ctl.Keep(), now)
	next.Control = next.Control.Settle(ctl, next.Window, now)
	switch {
	case siteFresh && drawFresh:
		next.StaleSince = time.Time{}
	case next.StaleSince.IsZero():
		next.StaleSince = now
	}

	// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C2: the protection state, assumed
	// the most restrictive where it is not known.
	seen := cfg.found(in, drawFresh)
	found := seen
	cmdW := prev.Command.W
	foundRunning := false // found running at the first decision, not yet commanded
	if prev.Protect.Begun.IsZero() {
		if cmdW > 0 && !prev.Command.Keep {
			found = protect.Running
		}
		next.Protect = protect.Begin(now, found)
		switch {
		case found != protect.Running || cmdW > 0:
		case in.RunState == protect.Running:
			cmdW = cfg.Load.FloorW // it reports running: taken over at its floor
		default:
			foundRunning = true // drawing on its own, not commanded
		}
	} else {
		next.Protect = prev.Protect.Learn(found)
	}
	if prev.Command.Keep && !next.Protect.Running {
		cmdW = 0 // left off: a load that runs is at no more than the kept level
	}
	running := cmdW > 0 || foundRunning

	var d Decision
	switch {
	case !in.Available:
		// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING: the load has left its
		// running state by itself; its protections do not hold the command.
		d = Decision{Command: Command{}, Binding: BindingUnavailable}
	default:
		d, next.Control = decideAvailable(cfg, ctl, in, cmdW, foundRunning, &next, siteFresh, drawFresh, now)
	}
	d.Reports = reports
	// A load whose run state is unknown may run: a command to off stops it.
	switch {
	case d.Command.Keep:
	case (running || !next.Protect.Known) && !(d.Command.W > 0):
		next.Protect = next.Protect.Stopped(now)
		if in.Request.Kind != RequestStop && in.Available {
			next.AutoStoppedAt = now
		}
	case !running && d.Command.W > 0:
		next.Protect = next.Protect.Started(cfg.Load.Protections, now)
	}
	// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C2: a stop counts once, when it
	// takes effect: the load is seen stopped (by its report, by its measured
	// draw, or by leaving its running state by itself), the alternative
	// reduction engages, or the load is next started ([protect.State.Started]).
	if !in.Available || seen == protect.Stopped || next.Alternative {
		next.Protect = next.Protect.TookEffect(cfg.Load.Protections, now)
	}
	if !(d.Command.W > 0) {
		next.Control = next.Control.Stopped()
	}
	if d.Command != prev.Command {
		next.Control = next.Control.Changed(ctl, now, prev.Command.W, d.Command.W)
	}
	next.Command = d.Command
	return d, next
}

// found is what the tick shows of whether the load runs: running by its
// report or by drawing above the configured tolerance, stopped by its report
// or by a fresh measurement of its draw, else unknown.
func (cfg Config) found(in Inputs, drawFresh bool) protect.Found {
	switch {
	case in.RunState == protect.Running || drawFresh && in.LoadDraw.Value > cfg.Control.ToleranceW:
		return protect.Running
	case in.RunState == protect.Stopped || drawFresh:
		return protect.Stopped
	}
	return protect.Unknown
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

// decideAvailable decides for an available load whose command in force is
// cmdW. The base command is the controller's start or rise on fresh data, or
// the stale-data hold; each rule in force may only lower it, and a request
// sets it. The configured minimum off hold then holds an automatic start from
// surplus alone, the declared protections gate any stop or start, and the
// alternative reduction is engaged or released. The decision names the
// binding constraint in the documented order. The import cut's record, which
// recognises a cycling house load, is kept only where the cut gives the
// command.
//
// A load found running at the core's first decision by its report is taken
// over at its floor, cmdW. One found drawing above the tolerance on its own,
// which the core has not commanded, runs too (foundRunning): it is started at
// no more than its floor, and stopping it is a stop like any other.
func decideAvailable(cfg Config, ctl continuous.Config, in Inputs, cmdW float64, foundRunning bool, next *State,
	siteFresh, drawFresh bool, now time.Time) (Decision, continuous.State) {
	c := next.Control
	req := in.Request
	allowanceW := in.AllowanceW
	switch req.Kind {
	case RequestForced: // DEF-GUARANTEED-DRAW: a forced run's set power
		allowanceW = math.Max(req.W, cfg.Load.FloorW)
	case RequestStop:
		allowanceW = 0
	}
	cin := continuous.Inputs{AllowanceW: allowanceW, Draw: in.LoadDraw,
		DrawFresh: drawFresh, Grid: in.Site.Grid, GridFresh: siteFresh, CapW: lowestCap(cfg.ImportLimitW, in.PeakCapW),
		Window: next.Window}
	fresh := siteFresh && drawFresh
	var base rule
	if fresh {
		w, limit, cs := continuous.Command(ctl, cin, cmdW, c)
		c, base = cs, rule{on: true, w: w, binding: bindingOf[limit]}
	} else {
		base = rule{on: true, w: staleHold(cfg, ctl, cin, cmdW, drawFresh, next.StaleSince, now), binding: BindingStale}
	}
	var capRule, cutRule, holdRule, limitRule rule
	var cut continuous.State
	capRule.w, capRule.on, c = ctl.CapReduce(cin, cmdW, c, now)
	limitIn := cin
	limitIn.CapW = cfg.ImportLimitW
	// REQ-CAP-REDUCTION-001.C4: the site's import limit reduces a load that
	// may run though the core has not commanded it (found running, or its run
	// state unknown) from the floor it is held at, so to off.
	mayDrawW := cmdW
	if !(cmdW > 0) && (foundRunning || !next.Protect.Known) {
		mayDrawW = cfg.Load.FloorW
	}
	limitRule.w, limitRule.on, next.LimitCap = ctl.ReduceFor(limitIn, mayDrawW, next.LimitCap, now)
	holdRule.w, holdRule.on, c = ctl.FloorHold(cin, cmdW, c, now)
	cutRule.w, cutRule.on, cut = ctl.Cut(cin, cmdW, c, now)
	capRule.binding, cutRule.binding, holdRule.binding = BindingImportCap, BindingImportCut, BindingNoSustainedSurplus
	staleRule := rule{on: !fresh, w: base.w, binding: BindingStale}
	ordered := []rule{capRule, cutRule, staleRule, holdRule}
	w := base.w
	for _, r := range ordered {
		if r.on {
			w = math.Min(w, r.w)
		}
	}
	// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1: a request sets the command: a
	// stop at once, a forced run held at its level rather than risen above it.
	// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: at a resolution coarser than
	// configured, only whole steps of it, rounded down, and never below the
	// floor of a load that runs.
	snap := func(w float64) float64 {
		if st := ctl.StepW; w > 0 && st > cfg.Control.StepW {
			return math.Max(cfg.Load.FloorW, math.Floor(w/st+1e-9)*st)
		}
		return w
	}
	reqRule := rule{on: req.Kind != RequestNone, binding: BindingRequest}
	if req.Kind == RequestForced {
		reqRule.w = snap(ctl.GuaranteedLevel(allowanceW))
	}
	if reqRule.on {
		w = math.Min(w, reqRule.w)
	}
	if !(w > 0) { // off, or a non-numeric value
		w = 0
	}
	w = snap(w)
	if foundRunning { // SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C2: no more than its floor until next raised
		w = math.Min(w, cfg.Load.FloorW)
	}
	d := Decision{Command: Command{W: w}, Binding: base.binding}
	for _, r := range ordered {
		if r.on && r.w == w {
			d.Binding = r.binding
			break
		}
	}
	// SOL-CORE-CUTS-CAPS-HOLDS.C1: a cut is recorded, and counted towards
	// recognising a cycling house load, only where it set the command; a cap
	// reduction, the stale-data hold or the floor hold that sets a lower one
	// leaves no cut behind.
	if cutRule.on && cutRule.w == w {
		c = cut
	}
	// A hard limit is named over a request or a protection: stale data, or a
	// reduction for the site's import limit that gives the command.
	hard := !fresh || limitRule.on && limitRule.w == w
	if reqRule.on && reqRule.w == w && !hard {
		d.Binding = BindingRequest
	}

	// The system's own minimum off hold holds only an automatic start from
	// surplus alone.
	if !(cmdW > 0) && w > 0 && req.Kind == RequestNone && !(allowanceW >= cfg.Load.FloorW) &&
		!next.AutoStoppedAt.IsZero() && now.Sub(next.AutoStoppedAt) < cfg.MinOffHold {
		w, d.Command.W, d.Binding = 0, 0, BindingNoSustainedSurplus
	}

	// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C1, .C2, REQ-CAP-REDUCTION-001.C4:
	// one gate for every stop and start the core decides, whatever prompts
	// it, which only a reduction to off for the site's import limit passes.
	// A load whose run state is unknown may run or not, so it is held to
	// both: a command to run is a start, and one to be off a stop.
	decl := cfg.Load.Protections
	known := next.Protect.Known
	running := cmdW > 0 || foundRunning
	protected := false
	if !running && w > 0 && !decl.MayStart(next.Protect, now) {
		w, protected = 0, true
	}
	if (running || !known) && !(w > 0) && !(limitRule.on && !(limitRule.w > 0)) && !decl.MayStop(next.Protect, now) {
		// Held at its floor meanwhile. A load the core has not commanded is
		// left running at no more than its floor where it is found running,
		// and where its run state is unknown, whether it runs is left
		// unchanged ([Command.Keep]).
		w, protected = math.Min(cmdW, cfg.Load.FloorW), true
		if !(cmdW > 0) {
			w, d.Command.Keep = cfg.Load.FloorW, !known
		}
	}
	if protected {
		d.Command.W, d.Binding = w, BindingProtection
		if !fresh {
			d.Binding = BindingStale
		}
	}

	// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C4: a reduction the load refuses, or
	// does not follow within its declared response time, is pursued by the
	// declared alternative, which holds the load to the command until the core
	// decides a higher draw.
	switch {
	case w > cmdW:
		next.ReducedAt, next.Alternative = time.Time{}, false
	case w < cmdW:
		next.ReducedAt = now
	case cfg.Load.Alternative && !next.ReducedAt.IsZero() && !next.Alternative:
		notFollowing := drawFresh && in.LoadDraw.Received.After(next.ReducedAt.Add(ctl.ResponseTime)) &&
			in.LoadDraw.Value > w+ctl.ToleranceW
		next.Alternative = in.Refused || notFollowing
	}
	if next.Alternative {
		d.Binding = BindingAlternative
	}
	return d, c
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
