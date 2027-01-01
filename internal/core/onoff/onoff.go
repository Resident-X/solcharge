// Package onoff is the controller of an on/off load: one that is either off or
// on at a roughly known draw (DEF-CONTROL-SHAPE). It starts only on surplus
// that has sustained its expected on draw for the configured time, never
// chases a transient a continuous load would absorb, and holds an unentitled
// load only for the bounds the floor hold sets (DEC-CONTINUOUS-LOADS-ABSORB-TRANSIENTS,
// DEC-FLOOR-HOLD-ENDS-ON-IMPORT-OR-TIME).
//
// The expected on draw judges a start. It is the declared one until the load
// has run, and after that the one learned from its own runs, in either
// direction (DEC-LEARNED-ON-DRAW-JUDGES-START-BOTH-WAYS): the learned draw is
// used for the start judgement only, and every command level and the limit
// accounting use the higher of the declared and the learned draw, which the
// caller fixes in the configuration it gives ([Config.OnW]).
//
// The package is pure: configuration, the inputs of one tick and the previous
// state go in; it reads no clock and performs no input or output. It reads the
// site window and the sample judgements of the continuous controller's
// package, which hold the pairing of site and load measurements every kind
// shares, and keeps its own configuration and state.
package onoff

import (
	"math"
	"time"

	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// Config is the on/off controller's configuration, in watts.
type Config struct {
	// Site is the site layer's configuration.
	Site site.Config
	// OnW is the load's on draw as commands and accounting count it: the
	// higher of the declared and the learned draw. DeclaredW is the one the
	// device type declares, as the installation states it; it judges a start
	// until the load has run.
	OnW, DeclaredW float64
	// HardLimitW is the installation's hard maximum for the load, in watts, from
	// the configuration file (DEF-HARD-LIMIT). Nothing learned raises it, and a
	// learned draw above it is never applied. Zero for none given, where the
	// declared draw is the limit.
	HardLimitW float64
	// LearnedW is the learned on draw the caller knows of beside the state's,
	// zero for none: the start judgement reads the state's, and this one
	// where the state has none yet.
	LearnedW float64
	// StartTime is how long surplus must have sustained the expected on draw
	// before the load starts.
	StartTime time.Duration
	// ExportMarginW is the surplus left unused.
	ExportMarginW float64
	// ToleranceW is how far from zero a draw reads as no draw, and ResponseTime
	// how long after a change the load's draw may take to follow it.
	ToleranceW   float64
	ResponseTime time.Duration
	// LearnRuns is how many runs must agree before the draw is learned, zero
	// for never; LearnTolerance is how far apart they may be, as a share of
	// their mean.
	LearnRuns      int
	LearnTolerance float64
	// FloorHoldImportWh and FloorHoldTime bound a spell at the on draw that
	// surplus with the entitled grid draw does not sustain.
	FloorHoldImportWh float64
	FloorHoldTime     time.Duration
}

// Admits reports whether w is a learned on draw that may be applied: a finite
// positive number within the configured hard limit (DEF-HARD-LIMIT; where none
// is given the declared on draw is the bound, never none). A learned draw above it is never
// applied, so the start judgement, the commands and the persisted record
// agree on one set of levels (DEC-LEARNED-ON-DRAW-JUDGES-START-BOTH-WAYS).
// This is the one rule: the expected draw, the restore, the learning and the
// core's configuration all use it.
func (c Config) Admits(w float64) bool {
	if !(w > 0) || math.IsInf(w, 0) {
		return false
	}
	return w <= c.limitW()
}

// limitW is the bound on the load's draw: the configured hard limit, else the
// declared on draw, else the on draw (the same fallback as the core's maximum).
func (c Config) limitW() float64 {
	switch {
	case c.HardLimitW > 0:
		return c.HardLimitW
	case c.DeclaredW > 0:
		return c.DeclaredW
	}
	return c.OnW
}

// Expected is the on draw a start is judged against: the state's learned
// draw, else the one the configuration knows of, else the declared one. A
// learned draw the hard limit does not admit is passed over.
func (c Config) Expected(s State) float64 {
	switch {
	case c.Admits(s.Learned):
		return s.Learned
	case c.Admits(c.LearnedW):
		return c.LearnedW
	case c.DeclaredW > 0:
		return c.DeclaredW
	}
	return c.OnW
}

// Engine is the pairing and sustained-evidence judgement the controller reads
// on, configured for the expected on draw: a level set of one level, with no
// rise, hysteresis, under-draw cap or cycling hold.
func (c Config) Engine(s State) continuous.Config {
	w := c.Expected(s)
	return continuous.Config{Site: c.Site, FloorW: w, MaxW: w, StepW: 1, ResponseTime: c.ResponseTime,
		ExportMarginW: c.ExportMarginW, StartTime: c.StartTime, ToleranceW: c.ToleranceW,
		FloorHoldImportWh: c.FloorHoldImportWh, FloorHoldTime: c.FloorHoldTime}
}

// StartNeedW is the surplus an on/off load that is off needs, beyond the
// guaranteed draw allowanceW, before it starts: the on draw its start is
// judged against, with the export margin, less the allowance
// (OBL-OBJECTIVE-001.C5, DEC-LEARNED-ON-DRAW-JUDGES-START-BOTH-WAYS).
func (c Config) StartNeedW(s State, allowanceW float64) float64 {
	return c.Engine(s).StartNeedW(allowanceW)
}

// Limit names what set a decision of the controller. The decision step
// documents each as a binding constraint.
type Limit int

// The controller's limits.
const (
	// NotSustained: surplus has not sustained the expected on draw for the
	// start time.
	NotSustained Limit = iota + 1
	// Latest: the newest site measurement, less the export margin, does not
	// cover the expected on draw.
	Latest
	// Unconfirmed: the load's last change is not yet confirmed by a measurement
	// of its own draw, or the newest site measurement was taken mid-change.
	Unconfirmed
	// Awaiting: a site measurement newer than the evidence waits for the
	// load's next measurement and holds the start.
	Awaiting
	// ImportCap: the headroom under the lowest import cap holds the start.
	ImportCap
	// Running: the load runs at its on draw, the one level it has.
	Running
	limitEnd
)

// Limits are every limit the controller can report.
func Limits() []Limit {
	out := make([]Limit, 0, limitEnd-1)
	for l := NotSustained; l < limitEnd; l++ {
		out = append(out, l)
	}
	return out
}

// Inputs are what the controller decides on for one tick, for an available
// load.
type Inputs struct {
	// AllowanceW is the load's guaranteed draw (DEF-GUARANTEED-DRAW).
	AllowanceW float64
	// Draw is the load's own measured draw, and DrawFresh whether it is fresh.
	Draw      site.Reading
	DrawFresh bool
	// Grid is the site's grid measurement, and GridFresh whether it is fresh.
	Grid      site.Reading
	GridFresh bool
	// SurplusStale is set while a measurement surplus rests on other than the
	// grid's is stale.
	SurplusStale bool
	// CapW is the lowest import cap in force; zero for none.
	CapW float64
	// Window is the site window, this tick's measurements included.
	Window site.Window
	// Shed is the other loads' part in the reading's excess
	// (continuous.Share).
	Shed continuous.Share
}

func (i Inputs) engine() continuous.Inputs {
	return continuous.Inputs{AllowanceW: i.AllowanceW, Draw: i.Draw, DrawFresh: i.DrawFresh, Grid: i.Grid,
		GridFresh: i.GridFresh, Shed: i.Shed, SurplusStale: i.SurplusStale, CapW: i.CapW, Window: i.Window}
}

// State is the controller's memory between ticks. The zero value is a load
// that has never been commanded and has never run.
type State struct {
	// Ctl is the memory of the pairing judgement: the record of the load's
	// commands, the start judged last and the floor-hold spell.
	Ctl continuous.State
	// Learned is the learned on draw, zero until the configured number of
	// runs have agreed; Runs are the draws of the latest completed runs,
	// oldest first, never more than the configured number.
	Learned float64
	Runs    []float64
	// The open run: whether the load is in one, when it began, the sum and
	// count of its settled draw measurements and the receive time of the
	// latest one counted.
	Open      bool
	RunSince  time.Time
	RunSumW   float64
	RunN      int
	RunLastAt time.Time
}

// Saved is what the state file keeps of the learned draw, beside the other
// sections (DEC-STATE-IN-ONE-ATOMIC-FILE): the learned draw and the runs it
// is judged from, so counting goes on after a restart.
type Saved struct {
	Learned float64   `json:"learned_w"`
	Runs    []float64 `json:"runs_w,omitempty"`
}

// Save is the part of the state that survives a restart.
func (s State) Save() Saved {
	return Saved{Learned: s.Learned, Runs: append([]float64(nil), s.Runs...)}
}

// Restore is the zero state with what was saved. A saved draw that is not a
// positive number, or is above the configured hard limit, is no learned draw,
// so the next save heals the record.
func Restore(v Saved, cfg Config) State {
	var s State
	if cfg.Admits(v.Learned) {
		s.Learned = v.Learned
	}
	for _, r := range v.Runs {
		if r > 0 && !math.IsInf(r, 0) {
			s.Runs = append(s.Runs, r)
		}
	}
	if n := cfg.LearnRuns; n >= 0 && len(s.Runs) > n {
		s.Runs = s.Runs[len(s.Runs)-n:]
	}
	return s
}

// Observe brings the memory up to the tick: the pairing judgement's
// (continuous.State.Observe, with holds as for any kind) and the open run.
func (s State) Observe(cfg Config, cmdW float64, draw site.Reading, fresh, holds bool, now time.Time) State {
	eng := cfg.Engine(s)
	s.Ctl = s.Ctl.Observe(eng, cmdW, draw, fresh, holds, now)
	return s.run(cfg, cmdW, draw, fresh, now)
}

// run keeps the open run. A run is the load running under a command to run,
// from the first tick it is seen to; its draw is the mean of its fresh
// measurements taken after the response time of the start had passed and
// showing it drawing, each counted once. A run ends, and counts, when the
// command is off; a run with no such measurement is no run.
func (s State) run(cfg Config, cmdW float64, draw site.Reading, fresh bool, now time.Time) State {
	if !(cmdW > 0) {
		if s.Open {
			s = s.finish(cfg)
		}
		return s
	}
	if !s.Open {
		s.Open, s.RunSince, s.RunSumW, s.RunN, s.RunLastAt = true, now, 0, 0, time.Time{}
	}
	if fresh && draw.Received.After(s.RunSince.Add(cfg.ResponseTime)) && draw.Received.After(s.RunLastAt) &&
		draw.Value > cfg.ToleranceW {
		s.RunSumW += draw.Value
		s.RunN++
		s.RunLastAt = draw.Received
	}
	return s
}

// finish ends the open run: its draw, if it has one, joins the latest runs,
// and once the configured number of them agree within the tolerance the mean
// of them is the learned draw (REQ-DISCRETE-ON-DRAW-001.C2).
func (s State) finish(cfg Config) State {
	if s.RunN > 0 && cfg.LearnRuns > 0 {
		runs := append(append([]float64(nil), s.Runs...), s.RunSumW/float64(s.RunN))
		if len(runs) > cfg.LearnRuns {
			runs = runs[len(runs)-cfg.LearnRuns:]
		}
		s.Runs = runs
		if len(runs) == cfg.LearnRuns {
			lo, hi, sum := runs[0], runs[0], 0.0
			for _, r := range runs {
				lo, hi, sum = math.Min(lo, r), math.Max(hi, r), sum+r
			}
			mean := sum / float64(len(runs))
			if hi-lo <= cfg.LearnTolerance*mean && cfg.Admits(mean) {
				s.Learned = mean
			}
		}
	}
	s.Open, s.RunSince, s.RunSumW, s.RunN, s.RunLastAt = false, time.Time{}, 0, 0, time.Time{}
	return s
}

// Commanded is the record of the load's commands the site window pairs
// against (continuous.State.Commanded).
func (s State) Commanded(cfg Config, at time.Time) site.Commands {
	return s.Ctl.Commanded(cfg.Engine(s), at)
}

// Keep is how far back the site window must reach.
func (c Config) Keep() time.Duration { return c.Engine(State{}).Keep() }

// Settle ends the pairing judgement's memory of what the window has absorbed.
func (s State) Settle(cfg Config, w site.Window, now time.Time) State {
	s.Ctl = s.Ctl.Settle(cfg.Engine(s), w, now)
	return s
}

// MidChange reports whether a site measurement taken at is mid-change.
func (s State) MidChange(cfg Config, at time.Time) bool { return s.Ctl.MidChange(cfg.Engine(s), at) }

// ChangedSince reports whether the command last changed at or after the given
// time.
func (s State) ChangedSince(at time.Time) bool { return s.Ctl.ChangedSince(at) }

// Changed records the command changing from fromW to toW at now.
func (s State) Changed(cfg Config, now time.Time, fromW, toW float64) State {
	s.Ctl = s.Ctl.Changed(cfg.Engine(s), now, fromW, toW)
	return s
}

// Stopped records the load stopped: its floor-hold spell is over.
func (s State) Stopped() State {
	s.Ctl = s.Ctl.Stopped()
	return s
}

// LinkLost records a lost link: the open run is dropped, for a load not seen
// is no run it can be judged on.
func (s State) LinkLost() State {
	s.Ctl = s.Ctl.LinkLost()
	s.Open, s.RunSince, s.RunSumW, s.RunN, s.RunLastAt = false, time.Time{}, 0, 0, time.Time{}
	return s
}

// Start decides for an available load whether it is on: a load off starts
// only on surplus that has sustained the expected on draw for the start time,
// judged on the window's evidence as for any kind (continuous.Command, for a
// level set of one level), or on a guaranteed draw that covers it; a load
// that runs stays on, its one level. It returns whether it is on, the limit
// that set it and the state.
func (s State) Start(cfg Config, in Inputs, cmdW float64) (on bool, why Limit, next State) {
	if cmdW > 0 {
		return true, Running, s
	}
	w, lim, ctl := continuous.Command(cfg.Engine(s), in.engine(), cmdW, s.Ctl)
	s.Ctl = ctl
	if w > 0 {
		return true, Running, s
	}
	return false, limitOf(lim), s
}

func limitOf(l continuous.Limit) Limit {
	switch l {
	case continuous.Latest, continuous.Hysteresis:
		return Latest
	case continuous.Unconfirmed:
		return Unconfirmed
	case continuous.Awaiting:
		return Awaiting
	case continuous.ImportCap:
		return ImportCap
	}
	return NotSustained
}

// FloorHold bounds a spell at the on draw that surplus with the entitled grid
// draw does not sustain: the load is held on through the spell, and stopped
// once the spell's unintended import reaches the configured amount or the
// spell the configured time (continuous.Config.FloorHold,
// REQ-FLOOR-HOLD-BOUND-001). It returns the level it lets the load draw, its
// on draw cmdW while it holds and zero when it stops, and whether it is in
// force.
func (s State) FloorHold(cfg Config, in Inputs, cmdW float64, now time.Time) (float64, bool, State) {
	w, on, ctl := cfg.Engine(s).FloorHold(in.engine(), cmdW, s.Ctl, now)
	s.Ctl = ctl
	if on && w > 0 {
		w = cmdW
	}
	return w, on, s
}
