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
//   - [BindingStale] ("stale-measurements"): a measurement the command relies
//     on (the site's grid measurement or the load's own draw) is stale or
//     missing, so the command is held or lowered, to at most the lower of the
//     previous command and the load's floor.
//   - [BindingUnavailable] ("unavailable"): the load is unavailable (for
//     example, a charger with no vehicle plugged in), so it is off and is not
//     started, whatever its measurements say.
//   - [BindingNoSustainedSurplus] ("no-sustained-surplus"): every measurement
//     the command relies on is fresh, but surplus has not been sustained long
//     enough: for a start, at the floor (its recent mean with the hysteresis)
//     for the configured start time; for a rise, at the level plus the
//     hysteresis for the time a rise of its size needs. The previous command
//     is held, or raised only as far as the evidence reaches.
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
)

// Bindings returns the documented binding-constraint set.
func Bindings() []Binding {
	return []Binding{BindingStale, BindingUnavailable, BindingNoSustainedSurplus, BindingLatest, BindingHysteresis,
		BindingMaximum, BindingUnconfirmed, BindingHeadroom, BindingAwaitingLoadReading}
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
}

// Inputs are the measurements injected for one tick.
type Inputs struct {
	Site site.Inputs
	// LoadDraw is the load's own measured draw in watts.
	LoadDraw site.Reading
	// Available is whether the load can take power at all (for example, a
	// charger with a vehicle plugged in). An unavailable load is off.
	Available bool
	// AllowanceW is the grid draw the load's demand entitles it to at its
	// floor, which a start counts beside surplus; zero for surplus only.
	AllowanceW float64
}

// State is the decision step's memory between ticks. The zero value is the
// first tick's state: the load is off, there is no run of fresh site
// measurements and no surplus sample, and the load has never been commanded.
type State struct {
	Command Command
	Run     site.Run
	Window  site.Window
	Control continuous.State
}

// Decision is what one tick decided.
type Decision struct {
	Command Command
	Binding Binding
}

// Decide is the decision step. It first brings its memory up to date with
// the tick's measurements: the run of fresh site measurements, what the
// load's own draw shows about its last change, and the window of surplus
// samples. An unavailable load is off. Stale data then holds or lowers the
// command; on fresh data the continuous-load controller decides.
func Decide(cfg Config, in Inputs, prev State, now time.Time) (Decision, State) {
	ctl := cfg.Control
	ctl.FloorW, ctl.Site = cfg.Load.FloorW, cfg.Site
	drawFresh := cfg.Load.Draw.Fresh(in.LoadDraw, now)
	next := State{Command: prev.Command, Run: site.NextRun(cfg.Site, prev.Run, in.Site, now)}
	next.Control = prev.Control.Observe(ctl, prev.Command.W, in.LoadDraw, drawFresh, now)
	next.Window = site.NextWindow(cfg.Site, prev.Window, next.Run, in.Site, in.LoadDraw, cfg.Load.Draw,
		func(at time.Time) bool { return next.Control.MidChange(ctl, at) }, ctl.Keep(), now)

	var d Decision
	switch {
	case !in.Available:
		d = Decision{Command: Command{}, Binding: BindingUnavailable}
	case !cfg.Site.Fresh(in.Site, now) || !drawFresh:
		w := math.Min(prev.Command.W, cfg.Load.FloorW)
		if !(w > 0) { // off, a non-positive floor, or a non-numeric value
			w = 0
		}
		d = Decision{Command: Command{W: w}, Binding: BindingStale}
	default:
		cin := continuous.Inputs{AllowanceW: in.AllowanceW, Draw: in.LoadDraw, Window: next.Window}
		w, limit, c := continuous.Command(ctl, cin, prev.Command.W, next.Control)
		next.Control = c
		d = Decision{Command: Command{W: w}, Binding: bindingOf[limit]}
	}
	if d.Command != prev.Command {
		next.Control = next.Control.Changed(now)
	}
	next.Command = d.Command
	return d, next
}
