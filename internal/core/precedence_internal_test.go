package core

import (
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
)

var t0 = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

// kindLimits are every kind's limit numbers, taken from each kind's own
// controller, the registry the table is checked against.
func kindLimits() map[Kind][]limitKey {
	limits := map[Kind][]limitKey{}
	for kind, cfg := range supportedKinds() {
		limits[kind] = cfg.controllerFor(cfg.Control).limits()
	}
	return limits
}

// supportedKinds is the one registry of the kinds controllerFor supports, each
// with a test configuration: a new kind is added here and every test that
// ranges over the kinds covers it.
func supportedKinds() map[Kind]Config {
	cfg := testCfg()
	cfg.Kind = KindContinuous
	return map[Kind]Config{KindContinuous: cfg}
}

// testCfg is a continuous-shaped configuration with a 1400 W floor and a
// 5000 W import limit, for the controllers these tests stand in for.
func testCfg() Config {
	return Config{
		Site: site.Config{Grid: site.Bounds{MaxAge: 60 * time.Second, Min: -30000, Max: 30000}, MaxGap: 12 * time.Second,
			Smooth: 30 * time.Second},
		Load: Load{FloorW: 1400, Draw: site.Bounds{MaxAge: 30 * time.Second, Min: -50, Max: 10800}},
		Control: continuous.Config{MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ToleranceW: 300,
			CapTime: 30 * time.Second, CapInterval: 30 * time.Second},
		ImportLimitW: 5000, StaleGrace: 2 * time.Minute, LossBound: time.Minute,
	}
}

// freshAt is a tick's inputs with every measurement received at now, for an
// available load drawing loadW.
func freshAt(now time.Time, gridW, loadW float64) Inputs {
	r := func(w float64) site.Reading { return site.Reading{Value: w, Received: now} }
	return Inputs{Site: site.Inputs{Grid: r(gridW), PV: r(4000)}, LoadDraw: r(loadW), Available: true,
		LastReport: now, FailSafeConfirmed: true}
}

// DEC-CORE-PER-KIND-CONTROLLER: every binding the core can report has an
// entry in the one precedence table, and every entry that names a binding
// names a documented one, so a binding added without its entry (or the
// reverse) fails here.
func TestEveryBindingHasAPrecedenceEntry(t *testing.T) {
	documented := Bindings()
	for _, b := range documented {
		if !slices.ContainsFunc(precedence, func(e entry) bool { return e.binding == b }) {
			t.Errorf("binding %q has no entry in the precedence table", b)
		}
	}
	for _, e := range precedence {
		if e.binding != "" && !slices.Contains(documented, e.binding) {
			t.Errorf("table entry %d names %q, which is not a documented binding", e.rule, e.binding)
		}
	}
}

// DEC-CORE-PER-KIND-CONTROLLER: no rule overrides a command outside the
// table, so every rule has an entry, and one that overrides without naming a
// constraint sits in the hard-limits phase where the limit caps it.
func TestEveryRuleHasAnEntryAndUnnamedOverridesAreLimitsPhase(t *testing.T) {
	for id := ruleLost; id < ruleEnd; id++ {
		if !slices.ContainsFunc(precedence, func(e entry) bool { return e.rule == id }) {
			t.Errorf("rule %d has no entry in the precedence table", id)
		}
	}
	for _, e := range precedence {
		if e.binding == "" && e.phase != phaseLimits {
			t.Errorf("rule %d overrides a command without a binding outside the hard-limits phase", e.rule)
		}
	}
}

// DEC-CORE-PER-KIND-CONTROLLER: a limit a controller reports has a binding,
// never a silently unnamed one. Every limit of every kind has exactly one
// entry, every controller entry belongs to a limit of a kind, and one with no
// entry is refused loudly.
func TestEveryControllerLimitHasABinding(t *testing.T) {
	kindLimits := kindLimits()
	for kind, keys := range kindLimits {
		for _, key := range keys {
			if b := limitBinding(key); b == "" || !slices.Contains(Bindings(), b) {
				t.Errorf("kind %d limit %d has binding %q", kind, key.n, b)
			}
			n := 0
			for _, e := range precedence {
				if e.rule == ruleController && e.limit == key {
					n++
				}
			}
			if n != 1 {
				t.Errorf("kind %d limit %d has %d table entries, want exactly one", kind, key.n, n)
			}
		}
	}
	for _, e := range precedence {
		if e.rule == ruleController && !slices.Contains(kindLimits[e.limit.kind], e.limit) {
			t.Errorf("controller entry %q names limit %d of kind %d, which that kind does not report", e.binding, e.limit.n, e.limit.kind)
		}
	}
	defer func() {
		if recover() == nil {
			t.Errorf("a limit with no binding was named instead of refused")
		}
	}()
	limitBinding(limitKey{KindContinuous, len(kindLimits[KindContinuous]) + 1})
}

// OBL-SAFETY-001.C15, DEC-CORE-PER-KIND-CONTROLLER: the table lists the rules
// of one binding together, and the rules that lower a proposal apply in the
// order it gives. Which rule wins between phases is the phase's, and is shown
// at the decision boundary by TestPrecedencePairsAtTheDecisionBoundary.
func TestPrecedenceTableShape(t *testing.T) {
	for _, e := range precedence {
		if e.rule != ruleController && slices.ContainsFunc(precedence, func(o entry) bool {
			return o.rule == e.rule && o.binding != e.binding
		}) {
			t.Errorf("rule %d has entries naming different bindings", e.rule)
		}
	}
	var lowering []ruleID
	for _, e := range precedence {
		if e.lower != nil {
			lowering = append(lowering, e.rule)
		}
	}
	want := []ruleID{ruleRestartLost, ruleRestartFault, ruleCapReduction, ruleImportCut, ruleStale, ruleFailSafe, ruleFound, ruleFloorHold, ruleNoDemand}
	if !slices.Equal(lowering, want) {
		t.Errorf("the rules that lower a proposal apply in order %v, want %v", lowering, want)
	}
}

// OBL-SAFETY-001.C13, DEC-CORE-PER-KIND-CONTROLLER: every reason a load
// restarts at no more than its floor has an entry that holds the proposal
// there, so a restart the hard limit honours is honoured by the proposal too.
func TestEveryRestartReasonHoldsTheProposalAtTheFloor(t *testing.T) {
	cfg := testCfg()
	var reasons []Binding
	lostIn := freshAt(t0, 0, 0)
	lostIn.LastReport = time.Time{}
	_, st := cfg.decideWith(nil, lostIn, State{}, t0, nil)
	reasons = append(reasons, st.Restart)
	faultIn := freshAt(t0, 0, 0)
	faultIn.Fault = true
	_, st = cfg.decideWith(nil, faultIn, State{}, t0, nil)
	reasons = append(reasons, st.Restart)
	for _, reason := range reasons {
		if !(State{Restart: reason}).restartPending() {
			t.Errorf("restart %q is not pending", reason)
		}
		holds := slices.ContainsFunc(precedence, func(e entry) bool {
			if e.lower == nil || e.binding != reason {
				return false
			}
			r := e.lower(lowerCtx{cfg: cfg, next: &State{Restart: reason}})
			return r.on && r.w == cfg.Load.FloorW
		})
		if !holds {
			t.Errorf("no rule holds a load that restarts for %q at its floor", reason)
		}
	}
}

// DEC-CORE-PER-KIND-CONTROLLER: every rule the continuous controller reduces
// by is an entry of the table that lowers a proposal, and one that is not is
// refused loudly rather than ignored.
func TestEveryControllerReductionIsALoweringEntry(t *testing.T) {
	cfg := testCfg()
	cfg.Control.FloorW = cfg.Load.FloorW
	k := continuousController{cfg: cfg, ctl: cfg.Control}
	next := State{}
	kp := k.propose(proposeCtx{in: freshAt(t0, -3000, 0), next: &next, siteFresh: true, drawFresh: true, now: t0})
	if len(kp.reductions) == 0 {
		t.Fatalf("the continuous controller gives no reductions")
	}
	for _, r := range kp.reductions {
		if entryOf(r.id).lower == nil {
			t.Errorf("the continuous controller reduces by rule %d, which does not lower a proposal", r.id)
		}
	}
	defer func() {
		if recover() == nil {
			t.Errorf("a reduction by a rule that does not lower was ignored")
		}
	}()
	s := stubController{p: kindProposal{base: rule{on: true, w: 3000}, reductions: []reduction{{ruleProtection, rule{on: true, w: 0}}}}}
	decideAvailable(cfg, cfg.controlFor(0, 0), s, freshAt(t0, -3000, 0), 0, false, &State{}, true, true, t0)
}

// DEC-CORE-PER-KIND-CONTROLLER: the peak-import reduction is shared code from
// the data, so a controller that reports it is refused rather than kept as a
// second copy of the rule inside one kind.
func TestAControllerThatReportsThePeakCapReductionIsRefused(t *testing.T) {
	cfg := testCfg()
	s := stubController{p: kindProposal{base: rule{on: true, w: 3000}, reductions: []reduction{{ruleCapReduction, rule{on: true, w: 0}}}}}
	defer func() {
		if recover() == nil {
			t.Errorf("a controller's own peak-cap reduction was accepted")
		}
	}()
	decideAvailable(cfg, cfg.controlFor(0, 0), s, freshAt(t0, -3000, 0), 0, false, &State{}, true, true, t0)
}

// stubController is a second kind of controller: it proposes what it is told,
// to show the shared rules, the shared gate and the shared hard limit apply to
// any controller.
type stubController struct {
	p      kindProposal
	asKind Kind
	// wrong makes it give a level whatever its kind, to show a command its
	// kind does not give is refused.
	wrong bool
	// onW is the on draw of the stub as an on/off kind; 2000 W where zero.
	onW float64
	// liftW is the level it lifts a command to run to, as the floor does.
	liftW float64
	// roundUpW, where set, makes quantize round a level up to a multiple of it,
	// as a kind whose resolution gives more than it was asked for would.
	roundUpW float64
}

func (s stubController) levels() Levels { return Levels{Kind: s.asKind, OnW: s.onDraw()} }

// onDraw is the stub's on draw, 2000 W unless set.
func (s stubController) onDraw() float64 {
	if s.onW > 0 {
		return s.onW
	}
	return 2000
}

func (s stubController) limits() []limitKey { return nil }
func (stubController) observe(c observeCtx) {
	c.advance(func(time.Time) site.Commands { return site.Commands{} }, 0)
}
func (s stubController) propose(proposeCtx) kindProposal { return s.p }
func (s stubController) command(w float64) Command {
	if s.asKind == KindOnOff && !s.wrong {
		return s.levels().OnOff(w > 0)
	}
	return Level(w)
}
func (stubController) hold(w float64) Command         { return Hold(w) }
func (s stubController) settle(w float64) float64     { return max(w, s.liftW) }
func (stubController) record(recordCtx)               {}
func (stubController) lost(*State)                    {}
func (stubController) requestLevel(g float64) float64 { return g }
func (s stubController) quantize(w float64) float64 {
	if s.roundUpW > 0 {
		return math.Ceil(w/s.roundUpW) * s.roundUpW
	}
	return w
}

// DEC-CORE-PER-KIND-CONTROLLER: the controller only proposes. The rules that
// do not depend on the kind (fail-safe, restart, stale data, requests) lower
// or set its proposal and the binding comes from the table, whichever
// controller proposed it; its own reductions are named by the table too, and
// its state is written for the level the proposal settled on.
func TestSharedRulesApplyToAnyController(t *testing.T) {
	const floor = 1400
	cfg := testCfg()
	cfg.ImportLimitW = 0
	cfg.Load.FloorW = floor
	cut := continuous.State{CutW: 123}
	proposal := kindProposal{
		base: rule{on: true, w: 5000, binding: BindingLatest},
		finish: func(next *State, w float64) {
			next.Control = continuous.State{}
			if w == 2000 {
				next.Control = cut
			}
		},
	}
	fresh := Inputs{FailSafeConfirmed: true, Available: true}
	cases := []struct {
		name      string
		mod       func(*Inputs, *State, *kindProposal, *bool)
		cmdW      float64
		wantW     float64
		want      Binding
		wantState continuous.State
	}{
		{"the controller's own proposal and binding stand", func(*Inputs, *State, *kindProposal, *bool) {}, 0, 5000, BindingLatest, continuous.State{}},
		{"an unconfirmed fail-safe holds any kind at its floor", func(in *Inputs, _ *State, _ *kindProposal, _ *bool) { in.FailSafeConfirmed = false }, 0, floor, BindingFailSafe, continuous.State{}},
		{"the restart after a lost link holds any kind at its floor", func(_ *Inputs, n *State, _ *kindProposal, _ *bool) { n.Restart = BindingLost }, 0, floor, BindingLost, continuous.State{}},
		{"the restart after a fault holds any kind at its floor", func(_ *Inputs, n *State, _ *kindProposal, _ *bool) { n.Restart = BindingFault }, 0, floor, BindingFault, continuous.State{}},
		{"stale data holds a start proposal at off and names itself", func(_ *Inputs, _ *State, _ *kindProposal, fresh *bool) { *fresh = false }, 0, 0, BindingStale, continuous.State{}},
		{"a stop request sets any kind off", func(in *Inputs, _ *State, _ *kindProposal, _ *bool) { in.Request = Request{Kind: RequestStop} }, 3000, 0, BindingRequest, continuous.State{}},
		{"a forced run is held at the level the controller gives it", func(in *Inputs, _ *State, _ *kindProposal, _ *bool) {
			in.Request = Request{Kind: RequestForced, W: 2200}
		}, 0, 2200, BindingRequest, continuous.State{}},
		{"the kind's own cut is named and its record kept where it sets the command", func(_ *Inputs, _ *State, p *kindProposal, _ *bool) {
			p.reductions = []reduction{{ruleImportCut, rule{on: true, w: 2000}}}
		}, 3000, 2000, BindingImportCut, cut},
		{"a lower floor hold leaves no cut record", func(_ *Inputs, _ *State, p *kindProposal, _ *bool) {
			p.reductions = []reduction{{ruleImportCut, rule{on: true, w: 2000}}, {ruleFloorHold, rule{on: true, w: floor}}}
		}, 3000, floor, BindingNoSustainedSurplus, continuous.State{}},
		{"a controller that reports no cap reduction is still lowered by the peak cap", func(in *Inputs, n *State, _ *kindProposal, _ *bool) {
			in.PeakCapW, in.Site.Grid = 4000, site.Reading{Value: 5000, Received: t0}
			n.Control.Cap = continuous.CapStretch{OverSince: t0.Add(-time.Minute)}
		}, 3000, 2000, BindingImportCap, continuous.State{CutW: 123, Cap: continuous.CapStretch{OverSince: t0.Add(-time.Minute), CutAt: t0}}},
		{"the peak cap, from the data, is named before the kind's cut at the same level", func(in *Inputs, n *State, p *kindProposal, _ *bool) {
			in.PeakCapW, in.Site.Grid = 4000, site.Reading{Value: 5000, Received: t0}
			n.Control.Cap = continuous.CapStretch{OverSince: t0.Add(-time.Minute)}
			p.reductions = []reduction{{ruleImportCut, rule{on: true, w: 2000}}}
		}, 3000, 2000, BindingImportCap, continuous.State{CutW: 123, Cap: continuous.CapStretch{OverSince: t0.Add(-time.Minute), CutAt: t0}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in, next, p, fresh := fresh, State{}, proposal, true
			c.mod(&in, &next, &p, &fresh)
			d := decideAvailable(cfg, cfg.controlFor(0, 0), stubController{p: p}, in, c.cmdW, false, &next, fresh, fresh, t0)
			if d.Command != Level(c.wantW) || d.Binding != c.want {
				t.Errorf("decided %v by %q, want %v W by %q", d.Command, d.Binding, c.wantW, c.want)
			}
			if !reflect.DeepEqual(next.Control, c.wantState) {
				t.Errorf("controller state %+v, want %+v", next.Control, c.wantState)
			}
		})
	}
}

// OBL-SAFETY-001.C6, DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING: the one
// protection gate and the one hard limit are shared by every kind: a second
// kind's controller proposing a stop is held at the floor by a declared
// minimum on time, and the import limit, applied over the gate, reduces it
// once the grid has been over it for the cap time.
func TestStubKindGoesThroughTheSharedGateAndHardLimit(t *testing.T) {
	cfg := testCfg()
	cfg.Load.Protections = protect.Declared{MinOn: 10 * time.Minute}
	s := stubController{p: kindProposal{base: rule{on: true, w: 0, binding: BindingLatest}}}
	// The load runs at 3000 W by a command of the core's: the proposal to stop
	// it is held at the floor by the gate.
	st := State{Command: Level(3000), SentAt: t0}
	in := freshAt(t0, 1000, 3000)
	in.RunState = protect.Running
	_, st = cfg.decideWith(stubController{p: kindProposal{base: rule{on: true, w: 3000}}}, in, st, t0, nil)
	now := t0.Add(5 * time.Second)
	d, st := cfg.decideWith(s, freshAt(now, 1000, 3000), st, now, nil)
	if d.Command != Level(1400) || d.Binding != BindingProtection {
		t.Fatalf("a stop within the minimum on time decided %v by %q, want the floor by the protection", d.Command, d.Binding)
	}
	// The grid imports over the limit for the cap time: the limit reduces what
	// the gate held, and names itself.
	for at := 10 * time.Second; at <= 60*time.Second; at += 5 * time.Second {
		now = t0.Add(at)
		in := freshAt(now, 8000, 3000)
		d, st = cfg.decideWith(s, in, st, now, nil)
		if d.Command.W() < 1400 && d.Binding == BindingImportCap {
			return
		}
	}
	t.Fatalf("the hard limit never reduced the gate's hold: last decided %v by %q", d.Command, d.Binding)
}

// DEC-CORE-PER-KIND-CONTROLLER: a command the load's kind does not give is
// never sent: a level from the controller of an on/off load is refused and the
// load is off.
func TestACommandOfTheWrongKindIsRefusedToOff(t *testing.T) {
	cfg := testCfg()
	cfg.ImportLimitW = 0
	good := stubController{asKind: KindOnOff, p: kindProposal{base: rule{on: true, w: 2000, binding: BindingLatest}}}
	d, _ := cfg.decideWith(good, freshAt(t0, -3000, 0), State{}, t0, nil)
	if d.Command != good.levels().OnOff(true) {
		t.Fatalf("the on/off controller's command decided %v, want on at its draw", d.Command)
	}
	bad := good
	bad.wrong = true
	d, st := cfg.decideWith(bad, freshAt(t0, -3000, 0), State{}, t0, nil)
	if d.Command.W() != 0 || d.Command.None() {
		t.Fatalf("a level to an on/off load decided %v, want it off", d.Command)
	}
	if st.Command != d.Command {
		t.Errorf("the state holds %v, not the decision's %v", st.Command, d.Command)
	}
}

// OBL-SAFETY-001.C15, DEC-RUNNING-LOAD-NEVER-BELOW-FLOOR: the hard limit caps
// every override that settles a command under it: a lift to the floor never
// takes a command above the limit's level, and one under it is lifted.
func TestFloorLiftIsCappedByTheHardLimit(t *testing.T) {
	cfg := testCfg()
	lifts := func(limited bool, limitW float64) float64 {
		tk := &tick{cfg: cfg, k: continuousController{cfg: cfg, ctl: cfg.Control}, on: true, siteFresh: true, drawFresh: true}
		tk.p.d.Command = Level(1000)
		tk.p.limited, tk.p.limitW = limited, limitW
		tk.liftToFloor()
		return tk.p.d.Command.W()
	}
	if got := lifts(false, 0); got != 1400 {
		t.Errorf("a running load under its floor with no limit lifts to %v, want 1400", got)
	}
	if got := lifts(true, 2000); got != 1400 {
		t.Errorf("under a limit above the floor it lifts to %v, want 1400", got)
	}
	if got := lifts(true, 1200); got != 1200 && got != 1000 {
		t.Errorf("under a limit below the floor it lifts to %v, want no more than 1200", got)
	}
}

// DEC-CORE-PER-KIND-CONTROLLER, OBL-SAFETY-001.C15, DEC-RUNNING-LOAD-NEVER-BELOW-FLOOR:
// the phases run in their fixed order, the hard limit last over every other
// rule. A running load proposed under its floor is lifted to it, and once the
// grid has imported over the limit for the cap time the limit takes it off
// whatever lift is pending, naming itself; it is never lifted over the limit.
func TestHardLimitComesAfterTheFloorLift(t *testing.T) {
	cfg := testCfg()
	s := stubController{liftW: 1400, p: kindProposal{base: rule{on: true, w: 1000, binding: BindingLatest}}}
	st := State{Command: Level(1000), SentAt: t0}
	var lifted, limited bool
	for at := time.Duration(0); at <= 90*time.Second; at += 5 * time.Second {
		now := t0.Add(at)
		in := freshAt(now, 9000, 1000)
		in.RunState = protect.Running
		var d Decision
		d, st = cfg.decideWith(s, in, st, now, nil)
		switch {
		case d.Binding == BindingImportCap:
			limited = true
			if d.Command.W() != 0 {
				t.Fatalf("at %s the hard limit left %v, want the load off", at, d.Command)
			}
		case d.Command == Level(1400) && d.Binding == BindingLatest:
			lifted = true // the proposal's 1000 W, lifted to the floor, still named for the proposal
		}
	}
	if !lifted || !limited {
		t.Errorf("lifted %v, limited %v: want the floor lift on fresh data and the limit over it", lifted, limited)
	}
}

// DEC-CORE-PER-KIND-CONTROLLER, DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: the
// command the core holds in force for a command the load received is the
// command the one check gives, the same the load gate passes: an on/off kind's
// command in force is never a level between off and its on draw.
func TestOnOffCommandInForceIsTheCheckedReceivedCommand(t *testing.T) {
	cfg := testCfg()
	cfg.ImportLimitW = 0
	s := stubController{asKind: KindOnOff, p: kindProposal{base: rule{on: true, w: 2000, binding: BindingLatest}}}
	lv := s.levels()
	for _, got := range []Command{lv.OnOff(true), lv.OnOff(false), Hold(2300), Hold(0), Hold(1380), {instr: instructOnOff, w: 1380}} {
		passed := got
		_, st := cfg.decideWith(s, freshAt(t0, -3000, 0), State{}, t0, &passed)
		want := lv.Settle(got, noCeiling)
		if st.Command != want || lv.Settle(st.Command, noCeiling) != st.Command {
			t.Errorf("received %+v: in force %+v, the check gives %+v", got, st.Command, want)
		}
	}
}
