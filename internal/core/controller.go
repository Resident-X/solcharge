package core

import (
	"time"

	"github.com/Resident-X/solcharge/internal/core/continuous"
)

// kindProposal is what a load kind's controller proposes for an available
// load: a base command with the binding that set it, and the reductions of
// its own that may lower it, each with whether it applies.
type kindProposal struct {
	base                               rule
	capReduction, importCut, floorHold rule
	// state is the controller's state after the proposal and the reductions
	// but the cut; cutState is it with the cut's record, kept only where the
	// cut gives the command (DEC-HOLD-THROUGH-CYCLING-HOUSE-LOAD).
	state, cutState continuous.State
}

// controller is what a load kind supplies (DEC-CORE-PER-KIND-CONTROLLER): it
// proposes a command and the binding that set it. The rules that do not
// depend on the kind (the protection gate, lost and fault handling, retries,
// the import limit and accounting) run once in shared code and are not here.
type controller interface {
	// propose is the kind's proposal for an available load whose command in
	// force is cmdW, on the tick's freshness.
	propose(in Inputs, cmdW float64, next *State, siteFresh, drawFresh bool, now time.Time) kindProposal
	// requestLevel is the level a forced run at guaranteed draw g is held at.
	requestLevel(g float64) float64
	// quantize applies the resolution the load is commanded at to a level.
	quantize(w float64) float64
}

// controllerFor is the controller of the load's kind. The continuous
// controller is the first member.
func (cfg Config) controllerFor(ctl continuous.Config) controller {
	return continuousController{cfg: cfg, ctl: ctl}
}

// continuousController is the controller of a continuous load
// (DEF-CONTROL-SHAPE).
type continuousController struct {
	cfg Config
	ctl continuous.Config
}

func (k continuousController) propose(in Inputs, cmdW float64, next *State, siteFresh, drawFresh bool,
	now time.Time) kindProposal {
	cfg, ctl := k.cfg, k.ctl
	c := next.Control
	allowanceW := cfg.guaranteedDraw(in)
	// DEC-IMPORT-CAPS-JUDGE-METERED-GRID-IMPORT: the caps judge the grid's
	// own measurement, fresh or not whatever a declared battery's is.
	gridFresh := cfg.Site.Grid.Fresh(in.Site.Grid, now)
	cin := continuous.Inputs{AllowanceW: allowanceW, Draw: in.LoadDraw,
		DrawFresh: drawFresh, Grid: in.Site.Grid, GridFresh: gridFresh, SurplusStale: !siteFresh,
		CapW: lowestCap(cfg.ImportLimitW, in.PeakCapW), Window: next.Window}
	var p kindProposal
	if siteFresh && drawFresh {
		w, limit, cs := continuous.Command(ctl, cin, cmdW, c)
		c, p.base = cs, rule{on: true, w: w, binding: limitBinding(limit)}
	} else {
		p.base = rule{on: true, w: staleHold(cfg, ctl, cin, cmdW, drawFresh, next.StaleSince, now),
			binding: bindingOfRule(ruleStale)}
	}
	p.capReduction.w, p.capReduction.on, c = ctl.CapReduce(cin, cmdW, c, now)
	p.floorHold.w, p.floorHold.on, c = ctl.FloorHold(cin, cmdW, c, now)
	p.importCut.w, p.importCut.on, p.cutState = ctl.Cut(cin, cmdW, c, now)
	p.state = c
	return p
}

func (k continuousController) requestLevel(g float64) float64 { return k.ctl.GuaranteedLevel(g) }

func (k continuousController) quantize(w float64) float64 { return k.ctl.Applied(w) }
