// Package core is the decision step for one continuous controlled load. It is
// pure: configuration, the inputs injected for one tick, the previous state
// and the current time go in; the command, its binding constraint and the
// next state come out. It performs no input or output and reads no clock, and
// it depends only on the site layer below it.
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
//   - [BindingNoSustainedSurplus] ("no-sustained-surplus"): every measurement
//     the command relies on is fresh but no rule has found surplus sustained
//     enough to act on, so the previous command is held.
package core

import (
	"math"
	"time"

	"github.com/Resident-X/solcharge/internal/core/site"
)

// Binding names the constraint that set a decision's command.
type Binding string

// The documented binding-constraint set.
const (
	BindingStale              Binding = "stale-measurements"
	BindingNoSustainedSurplus Binding = "no-sustained-surplus"
)

// Bindings returns the documented binding-constraint set.
func Bindings() []Binding {
	return []Binding{BindingStale, BindingNoSustainedSurplus}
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
}

// Inputs are the measurements injected for one tick.
type Inputs struct {
	Site site.Inputs
	// LoadDraw is the load's own measured draw in watts.
	LoadDraw site.Reading
}

// State is the decision step's memory between ticks. The zero value is the
// first tick's state: the load is off and there is no run of fresh site
// measurements.
type State struct {
	Command Command
	Run     site.Run
}

// Decision is what one tick decided.
type Decision struct {
	Command Command
	Binding Binding
}

// Decide is the decision step.
func Decide(cfg Config, in Inputs, prev State, now time.Time) (Decision, State) {
	next := State{Command: prev.Command, Run: site.NextRun(cfg.Site, prev.Run, in.Site, now)}
	if !cfg.Site.Fresh(in.Site, now) || !cfg.Load.Draw.Fresh(in.LoadDraw, now) {
		w := math.Min(prev.Command.W, cfg.Load.FloorW)
		if !(w > 0) { // off, a non-positive floor, or a non-numeric value
			w = 0
		}
		next.Command = Command{W: w}
		return Decision{Command: next.Command, Binding: BindingStale}, next
	}
	return Decision{Command: prev.Command, Binding: BindingNoSustainedSurplus}, next
}
