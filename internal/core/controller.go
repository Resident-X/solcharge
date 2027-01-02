package core

import (
	"time"

	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// Kind is which kind of load a configuration describes, and so which
// controller decides for it (DEC-CORE-PER-KIND-CONTROLLER). The zero value is
// a continuous load.
type Kind uint8

// The load kinds.
const (
	KindContinuous Kind = iota
	KindOnOff
)

// reduction is a rule of the precedence table that lowers a proposal, as its
// kind's controller gives it for this tick: the most it lets the load draw and
// whether it applies.
type reduction struct {
	id   ruleID
	rule rule
}

// kindProposal is what a load kind's controller proposes for an available
// load: a base command with the binding that set it, and the reductions of
// its own that may lower it, each a rule of the precedence table.
type kindProposal struct {
	base       rule
	reductions []reduction
	// finish writes the kind's own state for the proposal, given the level the
	// decision settled on (a record kept only where it gave the command, for
	// example DEC-HOLD-THROUGH-CYCLING-HOUSE-LOAD). Nil for none.
	finish func(next *State, w float64)
}

// proposeCtx is what a controller proposes on: the tick's inputs, the command
// in force, the state as the proposal sees it, and the freshness.
type proposeCtx struct {
	in                   Inputs
	cmdW                 float64
	next                 *State
	siteFresh, drawFresh bool
	now                  time.Time
}

// observeCtx is the part of the tick a controller observes on: what it reads,
// the kind's own state it writes, and the one shared step it may ask for.
type observeCtx struct {
	in        Inputs
	prev      State
	cmdW      float64
	lapsed    bool
	drawFresh bool
	now       time.Time
	next      *State
	advance   func(commanded func(time.Time) site.Commands, keep time.Duration) site.Window
}

// recordCtx is the part of the tick a controller records on: the decision, the
// command in force before it, and the kind's own state it writes.
type recordCtx struct {
	d        Decision
	cmdW     float64
	lapsed   bool
	changed  bool
	prevKeep bool
	now      time.Time
	next     *State
}

// controller is what a load kind supplies (DEC-CORE-PER-KIND-CONTROLLER): it
// proposes a command and the binding that set it, builds its kind's
// instructions, and keeps its own state in step with the tick. It is the only
// builder of the commands the decision step gives. The rules that do not
// depend on the kind (the protection gate, lost and fault handling, retries,
// the import limit and accounting) run once in shared code and are not here.
type controller interface {
	// levels is what the kind can be commanded at. Every command the
	// controller's command or hold gives is checked against it, once, in
	// shared code ([issue]); a result that fails the check is lowered, or off,
	// and is a defect caught by test.
	levels() Levels
	// limits are the limits the kind's controller reports, each of which has a
	// binding in the precedence table.
	limits() []limitKey
	// observe brings the kind's own state up to the tick, and has the shared
	// code advance the site window (observeCtx.advance).
	observe(c observeCtx)
	// propose is the kind's proposal for an available load.
	propose(c proposeCtx) kindProposal
	// record keeps the kind's state for the command decided.
	record(c recordCtx)
	// lost keeps it for a lost link.
	lost(next *State)
	// requestLevel is the level a forced run at guaranteed draw g is held at.
	// The instruction at a level, the lift of a running load to its floor and
	// the resolution a level is rounded at are the kind's level set's
	// ([Levels]), built in one place for the core and the gate.
	requestLevel(g float64) float64
}

// controllers is the one registry of the load kinds that have a controller:
// a kind is supported by adding its constructor here.
var controllers = map[Kind]func(cfg Config, ctl continuous.Config) controller{
	KindContinuous: func(cfg Config, ctl continuous.Config) controller { return continuousController{cfg: cfg, ctl: ctl} },
	KindOnOff:      func(cfg Config, _ continuous.Config) controller { return onOffController{cfg: cfg} },
}

// controllerFor is the controller of the load's kind. A configuration whose
// kind has no controller, or that cannot be commanded under it, gives the
// refusing controller, which stops the load and names a fault: never a
// silently continuous load, and never a command the kind cannot give
// (OBL-SAFETY-001: every uncertain path falls to off).
func (cfg Config) controllerFor(ctl continuous.Config) controller {
	if cfg.CheckKind() != nil {
		return refusingController{}
	}
	if mk, ok := controllers[cfg.Kind]; ok {
		return mk(cfg, ctl)
	}
	return refusingController{}
}

// refusingController is the controller of a configuration no controller can
// serve: it proposes off, and every command it gives is off.
type refusingController struct{}

func (refusingController) levels() Levels     { return Levels{} }
func (refusingController) limits() []limitKey { return nil }
func (refusingController) observe(c observeCtx) {
	c.advance(func(time.Time) site.Commands { return site.Commands{} }, 0)
}
func (refusingController) propose(proposeCtx) kindProposal {
	return kindProposal{base: rule{on: true, w: 0, binding: BindingFault}}
}
func (refusingController) record(recordCtx)             {}
func (refusingController) lost(*State)                  {}
func (refusingController) requestLevel(float64) float64 { return 0 }

// inputsFor is the inputs every cap, reduction and cut judges
// (DEC-IMPORT-CAPS-JUDGE-METERED-GRID-IMPORT: the grid's own measurement,
// fresh or not whatever a declared battery's is), at the import cap capW.
func (cfg Config) inputsFor(in Inputs, next *State, siteFresh, drawFresh bool, capW, allowanceW float64,
	now time.Time) continuous.Inputs {
	return continuous.Inputs{AllowanceW: allowanceW, Draw: in.LoadDraw, DrawFresh: drawFresh,
		Satisfied: in.Satisfied, Grid: in.Site.Grid,
		GridFresh: cfg.Site.Grid.Fresh(in.Site.Grid, now), SurplusStale: !siteFresh, CapW: capW, Window: next.Window, Shed: in.Shed}
}

// continuousController is the controller of a continuous load
// (DEF-CONTROL-SHAPE).
type continuousController struct {
	cfg Config
	ctl continuous.Config
}

func (k continuousController) levels() Levels {
	l := k.cfg.Levels()
	l.AppliedStepW = k.ctl.AppliedStepW // the coarser resolution this tick has seen
	return l
}

func (continuousController) limits() (keys []limitKey) {
	for _, l := range continuous.Limits() {
		keys = append(keys, continuousLimit(l))
	}
	return keys
}

func (k continuousController) observe(c observeCtx) {
	// REQ-IMPORT-CUT-001.C3: a command to run of the core's
	// holds at the load: not on the tick its link returns (the device's
	// fail-safe commanded it while lost) and not under a kept command. Only
	// under one can its draw set its usual excess over its command, and then
	// only a measurement showing it drawing at least that command less the
	// tolerance does, judged by [continuous.State.Observe] from the
	// measurement alone, never from a run state or a floor
	// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY).
	holds := c.cmdW > 0 && !c.lapsed && !c.prev.Command.Keep()
	c.next.Control = c.prev.Control.Observe(k.ctl, c.cmdW, c.in.LoadDraw, c.drawFresh, holds, c.now)
	c.next.CapClaim = c.prev.CapClaim.observe(k.ctl.ToleranceW, *c.next, c.in, c.drawFresh)
	w := c.advance(func(at time.Time) site.Commands { return c.next.Control.Commanded(k.ctl, at) }, k.ctl.Keep())
	c.next.Control = c.next.Control.Settle(k.ctl, w, c.now)
}

func (k continuousController) propose(c proposeCtx) kindProposal {
	cfg, ctl := k.cfg, k.ctl
	cs := c.next.Control
	cin := cfg.inputsFor(c.in, c.next, c.siteFresh, c.drawFresh, lowestCap(cfg.ImportLimitW, c.in.PeakCapW),
		cfg.guaranteedDraw(c.in, c.now), c.now)
	var p kindProposal
	if c.siteFresh && c.drawFresh {
		var w float64
		var limit continuous.Limit
		w, limit, cs = continuous.Command(ctl, cin, c.cmdW, cs)
		p.base = rule{on: true, w: w, binding: limitBinding(continuousLimit(limit))}
	} else {
		// The shared stale rule lowers this to the stale hold.
		p.base = rule{on: true, w: c.cmdW, binding: bindingOfRule(ruleStale)}
	}
	holdW, holdOn, cs := ctl.FloorHold(cin, c.cmdW, cs, c.now)
	cutW, cutOn, cutState := ctl.Cut(cin, c.cmdW, cs, c.now)
	p.reductions = []reduction{
		{ruleImportCut, rule{on: cutOn, w: cutW}},
		{ruleFloorHold, rule{on: holdOn, w: holdW}},
	}
	p.finish = func(next *State, w float64) {
		next.Control = cs
		if cutOn && cutW == w {
			next.Control = cutState
		}
	}
	return p
}

func (k continuousController) record(c recordCtx) {
	if !(c.d.Command.W() > 0) {
		c.next.Control = c.next.Control.Stopped()
	}
	if c.changed {
		// A return after a lost link and a change from a kept command are each
		// from no command to run of the core's, so [continuous.State.Changed]
		// forgets the load's usual excess on them as on every other start
		// (REQ-IMPORT-CUT-001.C3).
		fromW := c.cmdW
		if c.lapsed || c.prevKeep {
			fromW = 0
		}
		c.next.Control = c.next.Control.Changed(k.ctl, c.now, fromW, c.d.Command.W())
	}
}

// lost forgets the usual excess over its command: a lost link is no change of
// command and [continuous.State.Changed] does not see it
// (REQ-IMPORT-CUT-001.C3).
func (continuousController) lost(next *State) { next.Control = next.Control.LinkLost() }

func (k continuousController) requestLevel(g float64) float64 { return k.ctl.GuaranteedLevel(g) }
