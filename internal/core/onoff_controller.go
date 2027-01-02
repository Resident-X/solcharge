package core

import (
	"time"

	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/onoff"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// onOffLimit is the key of a limit of the on/off controller.
func onOffLimit(l onoff.Limit) limitKey { return limitKey{KindOnOff, int(l)} }

// onOffController is the controller of an on/off load (DEF-CONTROL-SHAPE): it
// supplies its own pieces through the seam and shares every rule that does not
// depend on the kind (DEC-CORE-PER-KIND-CONTROLLER). It starts only on
// sustained surplus, has no import cut (it never chases a transient a
// continuous load absorbs, DEC-CONTINUOUS-LOADS-ABSORB-TRANSIENTS), and holds
// an unentitled load only for the floor hold's bounds
// (DEC-FLOOR-HOLD-ENDS-ON-IMPORT-OR-TIME). It writes only the on/off state.
type onOffController struct{ cfg Config }

func (k onOffController) levels() Levels { return k.cfg.Levels() }

func (onOffController) limits() (keys []limitKey) {
	for _, l := range onoff.Limits() {
		keys = append(keys, onOffLimit(l))
	}
	return keys
}

func (k onOffController) observe(c observeCtx) {
	// The same holds as any kind: a command to run of the core's at the load,
	// not on the tick its link returns and not under a kept command.
	holds := c.cmdW > 0 && !c.lapsed && !c.prev.Command.Keep()
	oc := k.cfg.OnOff
	c.next.OnOff = c.prev.OnOff.Observe(oc, c.cmdW, c.in.LoadDraw, c.drawFresh, holds, c.now)
	w := c.advance(func(at time.Time) site.Commands { return c.next.OnOff.Commanded(oc, at) }, oc.Keep())
	c.next.OnOff = c.next.OnOff.Settle(oc, w, c.now)
}

func onOffInputs(in continuous.Inputs) onoff.Inputs {
	return onoff.Inputs{AllowanceW: in.AllowanceW, Draw: in.Draw, DrawFresh: in.DrawFresh, Grid: in.Grid,
		GridFresh: in.GridFresh, SurplusStale: in.SurplusStale, CapW: in.CapW, Window: in.Window,
		Shed: in.Shed}
}

func (k onOffController) propose(c proposeCtx) kindProposal {
	cfg, oc := k.cfg, k.cfg.OnOff
	os := c.next.OnOff
	oin := onOffInputs(cfg.inputsFor(c.in, c.next, c.siteFresh, c.drawFresh, lowestCap(cfg.ImportLimitW, c.in.PeakCapW),
		cfg.guaranteedDraw(c.in, c.now), c.now))
	var p kindProposal
	if c.siteFresh && c.drawFresh {
		on, why, s := os.Start(oc, oin, c.cmdW)
		os = s
		w := 0.0
		if on {
			w = cfg.Load.OnW
		}
		p.base = rule{on: true, w: w, binding: limitBinding(onOffLimit(why))}
	} else {
		// The shared stale rule lowers this to the stale hold.
		p.base = rule{on: true, w: c.cmdW, binding: bindingOfRule(ruleStale)}
	}
	holdW, holdOn, os := os.FloorHold(oc, oin, c.cmdW, c.now)
	p.reductions = []reduction{{ruleFloorHold, rule{on: holdOn, w: holdW}}}
	p.finish = func(next *State, _ float64) { next.OnOff = os }
	return p
}

func (k onOffController) record(c recordCtx) {
	oc := k.cfg.OnOff
	if !(c.d.Command.W() > 0) {
		c.next.OnOff = c.next.OnOff.Stopped()
	}
	fromW := c.cmdW
	if c.lapsed || c.prevKeep {
		fromW = 0
	}
	// A change of instruction at the same level (the first command to a load
	// never commanded, off to off) is no change of what the load draws.
	if toW := c.d.Command.W(); c.changed && fromW != toW {
		c.next.OnOff = c.next.OnOff.Changed(oc, c.now, fromW, toW)
	}
}

func (onOffController) lost(next *State) { next.OnOff = next.OnOff.LinkLost() }

// requestLevel is the one level an on/off load runs at, whatever the
// guaranteed draw.
func (k onOffController) requestLevel(float64) float64 { return k.cfg.Load.OnW }

// WithLearned is the configuration of an on/off load that has learned an on
// draw of w watts (REQ-DISCRETE-ON-DRAW-001.C2). The learned draw judges a
// start, in either direction; every command level and the limit accounting use
// the higher of the declared and the learned draw, so a draw above the
// declared one raises the load's on draw, which is its floor and its one
// level, and one below it changes none
// (DEC-LEARNED-ON-DRAW-JUDGES-START-BOTH-WAYS). It is the one place the
// decision core and the load gate, each given the configuration so, judge one
// set of levels. A load of another kind, or no learned draw, is unchanged.
func (cfg Config) WithLearned(w float64) Config {
	if cfg.Kind != KindOnOff || !cfg.OnOff.Admits(w) {
		return cfg // not positive, or above the configured hard limit (DEF-HARD-LIMIT)
	}
	cfg.OnOff.LearnedW = w
	if w > cfg.OnOff.DeclaredW && w > cfg.Load.OnW {
		cfg.Load.OnW, cfg.Load.FloorW, cfg.OnOff.OnW = w, w, w
	}
	return cfg
}
