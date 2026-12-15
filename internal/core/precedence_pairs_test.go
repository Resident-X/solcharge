package core

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
)

// stale is the cfg and state of a load commanded at cmdW whose data went
// stale at since.
func staleDecide(cfg Config, k controller, cmdW, allowanceW float64, siteFresh, drawFresh bool, since time.Time, propose float64) Decision {
	in := freshAt(t0, 0, cmdW)
	in.AllowanceW = allowanceW
	next := State{StaleSince: since}
	k2 := k
	if k2 == nil {
		k2 = stubController{p: kindProposal{base: rule{on: true, w: propose, binding: BindingLatest}}}
	}
	return decideAvailable(cfg, cfg.controlFor(State{}, 0), k2, in, cmdW, false, &next, siteFresh, drawFresh, t0)
}

// OBL-SAFETY-001.C1, OBL-SAFETY-001.C12, DEC-CORE-PER-KIND-CONTROLLER: the
// stale-data hold is shared code applied from the data, whatever the kind
// proposes: nothing starts or rises, a stale own draw holds at the floor, a
// stale site alone at the guaranteed level, and a load whose guaranteed draw
// is below its floor stops after the stale grace.
func TestStaleHoldIsSharedWhateverTheControllerProposes(t *testing.T) {
	cfg := testCfg()
	grace := cfg.StaleGrace
	cases := []struct {
		name                 string
		cmdW, allowW         float64
		siteFresh, drawFresh bool
		staleFor             time.Duration
		want                 float64
	}{
		{"a start proposal on stale data stays off", 0, 5000, false, true, 0, 0},
		{"stale own draw holds at the floor", 4000, 5000, true, false, 0, 1400},
		{"stale site alone holds at the guaranteed level", 4000, 2500, false, true, 0, 2500},
		{"the guaranteed level never raises the command in force", 2000, 5000, false, true, 0, 2000},
		{"below the floor, before the grace, near-miss: not yet stopped", 4000, 1000, true, false, grace - time.Nanosecond, 1400},
		{"below the floor, at the grace, boundary: stopped", 4000, 1000, true, false, grace, 0},
		{"below the floor, past the grace, positive: stopped", 4000, 1000, false, true, grace + time.Minute, 0},
		{"at the floor, past the grace, boundary: not stopped", 4000, 1400, true, false, grace + time.Minute, 1400},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := staleDecide(cfg, nil, c.cmdW, c.allowW, c.siteFresh, c.drawFresh, t0.Add(-c.staleFor), 7000)
			if d.Command.W() != c.want || d.Binding != BindingStale {
				t.Errorf("decided %v by %q, want %v W by %q", d.Command, d.Binding, c.want, BindingStale)
			}
		})
	}
}

// DEC-CORE-PER-KIND-CONTROLLER: the one command check's ceiling is the level
// the rules left, so a kind whose resolution rounds up cannot raise a command
// above it: a proposal below the floor is not a start at the floor, and a
// running load's lift never goes above its floor or the command in force.
func TestTheCommandCheckCeilingIsTheLevelTheRulesLeft(t *testing.T) {
	cfg := testCfg()
	stub := func(w float64) stubController {
		return stubController{p: kindProposal{base: rule{on: true, w: w, binding: BindingLatest}}}
	}
	d := decideAvailable(cfg, cfg.controlFor(State{}, 0), stub(1200), freshAt(t0, 0, 0), 0, false, &State{}, true, true, t0)
	if d.Command.W() > 1200 {
		t.Errorf("a stopped load proposed 1200 W under its floor was started at %v", d.Command)
	}
	d = decideAvailable(cfg, cfg.controlFor(State{}, 0), stub(1200), freshAt(t0, 0, 3000), 3000, false, &State{}, true, true, t0)
	if d.Command.W() > cfg.Load.FloorW {
		t.Errorf("a running load proposed 1200 W was raised to %v, past its floor", d.Command)
	}
	d = decideAvailable(cfg, cfg.controlFor(State{}, 0), stub(2500), freshAt(t0, 0, 3000), 3000, false, &State{}, true, true, t0)
	if d.Command.W() > 2500 {
		t.Errorf("a proposal of 2500 W was raised by the kind's resolution to %v", d.Command)
	}
	// A stop request over a running load is never rounded up to a run.
	in := freshAt(t0, 0, 3000)
	in.Request = Request{Kind: RequestStop}
	d = decideAvailable(cfg, cfg.controlFor(State{}, 0), stub(3000), in, 3000, false, &State{}, true, true, t0)
	if d.Command.W() != 0 {
		t.Errorf("a stop request decided %v", d.Command)
	}
}

// DEC-CORE-PER-KIND-CONTROLLER, DEC-RUNNING-LOAD-NEVER-BELOW-FLOOR: a kind's
// settle that gives more than the floor lifts a running load no higher than
// its floor or the command in force.
func TestFloorLiftNeverPassesTheFloorWhateverTheKindSettles(t *testing.T) {
	cfg := testCfg()
	lift := func(cmdW float64) float64 {
		tk := &tick{cfg: cfg, k: stubController{liftW: 5000}, on: true, siteFresh: true, drawFresh: true}
		tk.p.d.Command = Level(cmdW)
		tk.liftToFloor()
		return tk.p.d.Command.W()
	}
	if got := lift(1000); got != 1400 {
		t.Errorf("a running load at 1000 W lifted to %v, want its floor 1400", got)
	}
	if got := lift(2000); got != 2000 {
		t.Errorf("a running load at 2000 W lifted to %v, want it left", got)
	}
}

// pairRun runs the stub through the first tick of a load commanded at 3000 W
// under a 10 minute minimum on time and returns what is needed for the next.
func pairRun(t *testing.T, s stubController) (Config, State) {
	t.Helper()
	cfg := testCfg()
	cfg.ImportLimitW = 0
	cfg.Load.Protections = protect.Declared{MinOn: 10 * time.Minute}
	in := freshAt(t0, 1000, 3000)
	in.RunState = protect.Running
	st := State{Command: Level(3000), SentAt: t0}
	_, st = cfg.decideWith(stubController{p: kindProposal{base: rule{on: true, w: 3000}}}, in, st, t0, nil)
	return cfg, st
}

// OBL-SAFETY-001.C15, DEC-CORE-PER-KIND-CONTROLLER: precedence is phase first,
// then table position. The adjacent pairs, at the decision boundary: a stop
// that a rule of the propose phase gives (the peak-cap reduction, the import
// cut, the stale grace stop) is held at the floor by the minimum on time, a
// device protection of the later gate phase; a one-off request sets the
// command over the system's own minimum off hold; a fault wins over a
// protection through the run-state judgement of a faulted load (it is judged
// stopped), not through its place in the table, as lost_test.go's fault test
// shows; the hard limit over a protection hold is
// TestStubKindGoesThroughTheSharedGateAndHardLimit.
func TestPrecedencePairsAtTheDecisionBoundary(t *testing.T) {
	now := t0.Add(5 * time.Second)
	reduce := func(id ruleID) stubController {
		return stubController{p: kindProposal{base: rule{on: true, w: 3000, binding: BindingLatest},
			reductions: []reduction{{id, rule{on: true, w: 0}}}}}
	}
	for _, c := range []struct {
		name string
		s    stubController
	}{
		{"the import cut is held by the minimum on time", reduce(ruleImportCut)},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg, st := pairRun(t, c.s)
			in := freshAt(now, 1000, 3000)
			in.RunState = protect.Running
			d, _ := cfg.decideWith(c.s, in, st, now, nil)
			if d.Command.W() != cfg.Load.FloorW || d.Binding != BindingProtection {
				t.Errorf("decided %v by %q, want the floor by the protection", d.Command, d.Binding)
			}
		})
	}
	t.Run("the peak-cap reduction, from the data, is held by the minimum on time", func(t *testing.T) {
		s := stubController{p: kindProposal{base: rule{on: true, w: 3000, binding: BindingLatest}}}
		cfg, st := pairRun(t, s)
		var d Decision
		for at := 5 * time.Second; at <= 35*time.Second; at += 5 * time.Second {
			in := freshAt(t0.Add(at), 8000, 3000)
			in.RunState = protect.Running
			in.PeakCapW = 4000
			d, st = cfg.decideWith(s, in, st, t0.Add(at), nil)
		}
		if d.Command.W() != cfg.Load.FloorW || d.Binding != BindingProtection {
			t.Errorf("decided %v by %q, want the floor by the protection", d.Command, d.Binding)
		}
	})
	t.Run("the stale grace stop is held by the minimum on time", func(t *testing.T) {
		s := stubController{p: kindProposal{base: rule{on: true, w: 3000, binding: BindingLatest}}}
		// The load's command after the grace, with and without the protection;
		// stale data keeps its own name over a protection's.
		last := func(protected bool) Decision {
			cfg, st := pairRun(t, s)
			if !protected {
				cfg.Load.Protections = protect.Declared{}
			}
			var d Decision
			for at := 5 * time.Second; at <= 4*time.Minute; at += 5 * time.Second {
				n := t0.Add(at)
				in := freshAt(n, 1000, 3000)
				in.Site.Grid.Received, in.Site.PV.Received = t0, t0 // the site went quiet
				in.AllowanceW = 1000                                // below the floor
				in.RunState = protect.Running
				d, st = cfg.decideWith(s, in, st, n, nil)
			}
			return d
		}
		if d := last(false); d.Command.W() != 0 || d.Binding != BindingStale {
			t.Fatalf("with no protection the grace decided %v by %q, want off", d.Command, d.Binding)
		}
		if d := last(true); !(d.Command.W() > 0) || d.Command.W() > 1400 || d.Binding != BindingStale {
			t.Errorf("within the minimum on time the grace decided %v by %q, want a hold at no more than the floor", d.Command, d.Binding)
		}
	})
	t.Run("a one-off request starts over the minimum off hold; none does not", func(t *testing.T) {
		cfg := testCfg()
		cfg.MinOffHold = 10 * time.Minute
		s := stubController{p: kindProposal{base: rule{on: true, w: 3000, binding: BindingLatest}}}
		next := State{AutoStoppedAt: t0}
		d := decideAvailable(cfg, cfg.controlFor(State{}, 0), s, freshAt(now, 0, 0), 0, false, &next, true, true, now)
		if d.Command.W() != 0 || d.Binding != BindingNoSustainedSurplus {
			t.Errorf("no request decided %v by %q, want off by the minimum off hold", d.Command, d.Binding)
		}
		in := freshAt(now, 0, 0)
		in.Request = Request{Kind: RequestForced, W: 2200}
		next = State{AutoStoppedAt: t0}
		d = decideAvailable(cfg, cfg.controlFor(State{}, 0), s, in, 0, false, &next, true, true, now)
		if d.Command.W() != 2200 || d.Binding != BindingRequest {
			t.Errorf("a forced run decided %v by %q, want 2200 W by the request", d.Command, d.Binding)
		}
	})
}
