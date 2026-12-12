// Package core is the decision step for one continuous controlled load. It is
// pure: configuration, the inputs injected for one tick, the previous state
// and the current time go in; the command, its binding constraint and the
// next state come out. It performs no input or output and reads no clock, and
// it depends only on the layers below it: the continuous-load controller and
// the site layer.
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
//   - [BindingImportCut] ("import-cut"): a fresh site measurement shows
//     import beyond the load's entitlement, and the command is cut, in
//     response to that measurement alone, to bring the balance it shows to
//     the export margin, or to the import the guaranteed draw entitles,
//     never below the larger of the floor and the guaranteed draw. It goes
//     ahead, and is named, while the load's own draw measurement is stale.
//   - [BindingStale] ("stale-measurements"): a measurement the command relies
//     on (the site's grid measurement or the load's own draw) is stale or
//     missing, so nothing is started or raised. While the load's own draw is
//     stale the command is held or lowered to at most the lower of the
//     previous command and the floor; while only the site's measurement is
//     stale, to at most the larger of the floor and the guaranteed draw
//     rounded up to the load's step, so guaranteed draw already running
//     continues. A load whose guaranteed
//     draw is below its floor, none included, is stopped once the data has
//     been stale for the configured grace.
//   - [BindingUnavailable] ("unavailable"): the load is unavailable (for
//     example, a charger with no vehicle plugged in), so it is off and is not
//     started, whatever its measurements say.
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
//     configured amount or the spell the configured time.
//   - [BindingCycling] ("cycling-house-load"): after the configured number of
//     similar import-prompted cuts at short intervals the house load is
//     treated as cycling, and the hold below the load's level before the step
//     holds a start or rise back, until the swing subsides.
//   - [BindingLatest] ("latest-measurement"): the newest site measurement,
//     less the configured export margin, supports no higher level.
//   - [BindingHysteresis] ("rise-hysteresis"): surplus would support a higher
//     level only without the configured hysteresis above it.
//   - [BindingMaximum] ("load-maximum"): the load is at its configured
//     maximum.
//   - [BindingUnconfirmed] ("unconfirmed-change"): the load's last change is
//     not yet confirmed by a measurement of its own draw taken at least its
//     declared response time after the change and within the configured
//     tolerance of its command; or the newest site measurement the decision
//     can use was taken mid-change. The command is held.
//   - [BindingAwaitingLoadReading] ("awaiting-load-reading"): waiting for the
//     load's meter. The grid meter and the load's meter report at different
//     moments, and the load can change its own draw in between, so a site
//     measurement counts towards a start or rise only once the load's own
//     draw has been measured after it. A newer site measurement is waiting
//     for that, and it could start or raise the load further. The command is
//     held, or raised only as far as the earlier measurements support, until
//     the load's next measurement, which ends the wait.
//   - [BindingHeadroom] ("underdraw-headroom"): the load has drawn less than
//     commanded, beyond the configured tolerance, for the configured time, so
//     its command is capped at the higher of its floor and its measured draw
//     plus the configured headroom. The cap never goes below the floor: a
//     load drawing less than its floor keeps its floor offer, since the only
//     lower level is off, and going off is for draw that surplus no longer
//     justifies, not for a load that takes too little.
//
// Where several of the rules for import cuts, caps and holds give a
// decision's command, it names one, in this order: a cap reduction, an import
// cut on a fresh site measurement, stale data, the floor hold, the cycling
// hold, then the import cap limiting a start or rise.
package core

import (
	"math"
	"time"

	"github.com/Resident-X/solcharge/internal/core/continuous"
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
)

// Bindings returns the documented binding-constraint set.
func Bindings() []Binding {
	return []Binding{BindingStale, BindingUnavailable, BindingNoSustainedSurplus, BindingLatest, BindingHysteresis,
		BindingMaximum, BindingUnconfirmed, BindingHeadroom, BindingAwaitingLoadReading, BindingImportCap,
		BindingImportCut, BindingCycling}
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
}

// Load is one continuous controlled load's part of the installation
// configuration.
type Load struct {
	// FloorW is the load's floor: the lowest non-zero power it may run at.
	FloorW float64
	// Draw bounds the load's own draw measurement.
	Draw site.Bounds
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
}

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
}

// Decision is what one tick decided.
type Decision struct {
	Command Command
	Binding Binding
}

// Decide is the decision step. It first brings its memory up to date with
// the tick's measurements: the run of fresh site measurements, what the
// load's own draw shows about its last change, the window of surplus samples
// and whether the hold through a cycling house load has ended. An unavailable
// load is off. On fresh data the continuous-load controller decides any start
// or rise; on stale data the command is held or lowered, and stopped once the
// stale grace has passed where the guaranteed draw is below the floor. The
// cap reduction, the import cut and the floor hold then lower the command
// where they apply, and the decision names one binding constraint, in the
// documented order.
func Decide(cfg Config, in Inputs, prev State, now time.Time) (Decision, State) {
	ctl := cfg.Control
	ctl.FloorW, ctl.Site = cfg.Load.FloorW, cfg.Site
	siteFresh := cfg.Site.Fresh(in.Site, now)
	drawFresh := cfg.Load.Draw.Fresh(in.LoadDraw, now)
	next := State{Command: prev.Command, Run: site.NextRun(cfg.Site, prev.Run, in.Site, now), StaleSince: prev.StaleSince}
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

	var d Decision
	if !in.Available {
		d = Decision{Command: Command{}, Binding: BindingUnavailable}
	} else {
		d, next.Control = decideAvailable(cfg, ctl, in, prev.Command.W, next, siteFresh, drawFresh, now)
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

// rule is what one of the rules for import cuts, caps and holds gives: the
// most it lets the load draw, and whether it applies at this tick.
type rule struct {
	on      bool
	w       float64
	binding Binding
}

// decideAvailable decides for an available load whose command in force is
// cmdW. The base command is the controller's start or rise on fresh data, or
// the stale-data hold; each rule in force may only lower it. The decision
// names the first rule, in the documented order, that gives its command, and
// otherwise what set the base. The import cut's record, which recognises a
// cycling house load, is kept only where the cut gives the command.
func decideAvailable(cfg Config, ctl continuous.Config, in Inputs, cmdW float64, next State, siteFresh, drawFresh bool,
	now time.Time) (Decision, continuous.State) {
	c := next.Control
	cin := continuous.Inputs{AllowanceW: in.AllowanceW, Draw: in.LoadDraw, DrawFresh: drawFresh,
		Grid: in.Site.Grid, GridFresh: siteFresh, CapW: lowestCap(cfg.ImportLimitW, in.PeakCapW), Window: next.Window}
	fresh := siteFresh && drawFresh
	var base rule
	if fresh {
		w, limit, cs := continuous.Command(ctl, cin, cmdW, c)
		c, base = cs, rule{on: true, w: w, binding: bindingOf[limit]}
	} else {
		base = rule{on: true, w: staleHold(cfg, ctl, in, cmdW, drawFresh, next.StaleSince, now), binding: BindingStale}
	}
	var capRule, cutRule, holdRule rule
	var cut continuous.State
	capRule.w, capRule.on, c = ctl.CapReduce(cin, cmdW, c, now)
	holdRule.w, holdRule.on, c = ctl.FloorHold(cin, cmdW, c, now)
	cutRule.w, cutRule.on, cut = ctl.Cut(cin, cmdW, c, now)
	capRule.binding, cutRule.binding, holdRule.binding = BindingImportCap, BindingImportCut, BindingNoSustainedSurplus
	ordered := []rule{capRule, cutRule, {on: !fresh, w: base.w, binding: BindingStale}, holdRule}
	w := base.w
	for _, r := range ordered {
		if r.on {
			w = math.Min(w, r.w)
		}
	}
	if !(w > 0) { // off, or a non-numeric value
		w = 0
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
	return d, c
}

// staleHold is the command while a measurement the command relies on is
// stale: nothing is started or raised; with the load's own draw stale it is
// at most the floor, and with only the site's measurement stale at most the
// larger of the floor and the guaranteed draw rounded up to the load's step
// (continuous.Config.GuaranteedLevel), so guaranteed draw already running
// continues. A load whose guaranteed draw is below its floor is
// stopped once the data has been stale for the configured grace.
func staleHold(cfg Config, ctl continuous.Config, in Inputs, cmdW float64, drawFresh bool, staleSince, now time.Time) float64 {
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
