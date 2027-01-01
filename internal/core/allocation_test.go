package core_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/allocate"
	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
)

func grant(ceilW float64, w allocate.Wait, why string) core.Allocation {
	return core.Allocation{Set: true, Grant: allocate.Grant{CeilW: ceilW, Wait: w, Why: why}}
}

// REQ-GUARANTEED-DRAW-FIRST-001.C3, REQ-SURPLUS-PASSES-ON-001.C2: a raise goes
// no higher than the allocator's ceiling, and a demand waiting on it names what
// holds the surplus, in the reason and the binding constraint.
func TestAllocatorCeilingHoldsARaiseAndNamesWhatHoldsTheSurplus(t *testing.T) {
	cases := []struct {
		name    string
		wait    allocate.Wait
		binding core.Binding
	}{
		{"guaranteed draw", allocate.WaitGuaranteed, core.BindingGuaranteedDraw},
		{"higher rank", allocate.WaitPriority, core.BindingHigherRank},
		{"shared rank", allocate.WaitShared, core.BindingSharedRank},
		{"give way", allocate.WaitGiveWay, core.BindingGiveWay},
		{"awaiting", allocate.WaitAwaiting, core.BindingAwaitingLoadReading},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := coretest.Steady(t, coretest.Cfg)
			l.In.Alloc = grant(2000, c.wait, "surplus serves the water")
			l.SurplusW = 6000 // the surplus alone would raise the load
			l.Run(3 * time.Minute)
			if l.D.Command.W() != 2000 || l.D.Binding != c.binding || !strings.Contains(l.D.Reason, "Surplus serves the water.") {
				t.Errorf("held at the ceiling: %+v, want 2000 W naming %s and what holds the surplus", l.D, c.binding)
			}
		})
	}
	// Near-miss and boundary: a ceiling one step above the command lets it rise
	// exactly to it; with no allocator the same surplus raises it further.
	l := coretest.Steady(t, coretest.Cfg)
	l.In.Alloc = grant(2100, allocate.WaitPriority, "surplus serves the car")
	l.SurplusW = 6000
	l.Run(3 * time.Minute)
	if l.D.Command.W() != 2100 {
		t.Errorf("a ceiling of 2100 W gave %+v", l.D)
	}
	free := coretest.Steady(t, coretest.Cfg)
	free.SurplusW = 6000
	free.Run(3 * time.Minute)
	if free.D.Command.W() <= 2100 {
		t.Errorf("with no ceiling the load stays at %+v", free.D)
	}
}

// REQ-GIVE-WAY-001.C1: a load is lowered to the ceiling the allocator gives it
// to make room for a higher-ranked demand, but never stopped against a device
// protection: it is held, and the reason names the protection.
func TestGivingWayRespectsDeviceProtections(t *testing.T) {
	cfg := coretest.Cfg
	cfg.Load.Protections = protect.Declared{MinOn: 20 * time.Minute}
	l := coretest.Steady(t, cfg)
	l.In.Alloc = grant(0, allocate.WaitNone, "")
	l.Tick()
	if l.D.Command.W() == 0 || l.D.Binding != core.BindingProtection || l.D.Hold == nil ||
		!strings.Contains(l.D.Reason, "minimum on time") {
		t.Fatalf("asked to give way inside its minimum on time: %+v, want it held naming that protection", l.D)
	}
	// Boundary: once the protection allows the stop, it stops.
	l.Run(20 * time.Minute)
	if l.D.Command.W() != 0 {
		t.Errorf("after the minimum on time: %+v, want it stopped", l.D)
	}
	// Without a protection, the same ceiling stops it at once.
	free := coretest.Steady(t, coretest.Cfg)
	free.In.Alloc = grant(0, allocate.WaitNone, "")
	free.Tick()
	if free.D.Command.W() != 0 {
		t.Errorf("with no protection: %+v, want it stopped", free.D)
	}
}

// REQ-CAP-REDUCTION-001.C3, DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME:
// an import cut takes only what the other loads are not giving up; the site's
// import limit reduces a load asked for the whole excess.
func TestImportCutTakesOnlyWhatOthersDoNotGive(t *testing.T) {
	l := coretest.Steady(t, coretest.Cfg)
	// 500 W of import at 2000 W, all of it and the margin already being given.
	l.In.Shed = continuous.Share{Set: true, GivenW: 500 + coretest.Cfg.Control.ExportMarginW,
		Self: continuous.Peer{LevelW: 2000, SpareW: 600, FloorW: 1400}}
	l.SurplusW = 1500
	l.Tick()
	if l.D.Command.W() != 2000 || l.D.Binding == core.BindingImportCut {
		t.Errorf("the excess is covered elsewhere: %+v, want it left as it is", l.D)
	}
	l.In.Shed.GivenW = 0
	l.Tick()
	if l.D.Command.W() >= 2000 || l.D.Binding != core.BindingImportCut {
		t.Errorf("nothing else gives it: %+v, want it cut", l.D)
	}
	// The site's import limit reduces it whoever is next.
	cfg := coretest.Cfg
	cfg.ImportLimitW, cfg.CapTime, cfg.CapInterval = 3000, 0, 0
	lim := coretest.Steady(t, cfg)
	lim.In.Alloc = grant(7400, allocate.WaitNone, "")
	lim.SurplusW = -3000
	lim.Tick()
	if lim.D.Command.W() >= 2000 || lim.D.Binding != core.BindingImportCap {
		t.Errorf("import over the site's limit: %+v, want it reduced naming the import cap", lim.D)
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a raise held back for the one
// change a step allows keeps the command in force, and says which load changes.
func TestRaiseHeldForTheOneChangeAStepKeepsTheCommandInForce(t *testing.T) {
	l := coretest.Steady(t, coretest.Cfg)
	l.SurplusW = 6000
	l.Run(3 * time.Minute)
	prev := l.St
	if prev.Command.W() <= 2000 {
		t.Fatalf("setup: %+v", l.D)
	}
	d := core.HeldForOneChange(coretest.Cfg, l.D, prev, "car")
	if d.Command != prev.Command || d.Binding != core.BindingOneChange || !strings.Contains(d.Reason, "Another load, car, is started or raised first. This one waits its turn.") {
		t.Errorf("held: %+v, want the command in force naming the one change of car", d)
	}
	// A load never commanded is held off.
	if d := core.HeldForOneChange(coretest.Cfg, l.D, core.State{}, "car"); d.Command.W() != 0 || d.Command.None() {
		t.Errorf("held before ever being commanded: %+v, want off", d)
	}
}

// JRN-REVIEW-ENERGY-001.C1: a real allocator wait reason, taken through the
// decision, reads as a capitalised sentence in the load's final reason.
func TestAllocatorWaitReasonsReadAsSentencesInTheDecision(t *testing.T) {
	cfg := allocate.Config{GiveWay: 30 * time.Second}
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	run := func(pool allocate.Pool, at time.Time, st allocate.State, i int, loads ...allocate.Load) (allocate.Grant, allocate.State) {
		r, next := allocate.Allocate(cfg, st, at, pool, loads)
		return r.Grants[i], next
	}
	ev := func(name string, rank int) allocate.Load {
		return allocate.Load{Name: name, Rank: rank, FloorW: 1400, MaxW: 7000, StepW: 100, TakesSpare: true}
	}
	hi, hi2, lo := ev("hi", 1), ev("hi2", 1), ev("lo", 2)
	hi.CmdW, hi.DrawW, hi2.CmdW, hi2.DrawW = 3000, 3000, 3000, 3000
	water := allocate.Load{Name: "water", Rank: 2, FloorW: 2000, MaxW: 2000, StepW: 2000, GuaranteedW: 2000}
	car := ev("car", 1)
	ok := allocate.Pool{OK: true}
	at := func(w float64) allocate.Pool { p := ok; p.W = w; return p }

	// the give-way wait: the load held above its ceiling, at its first decision
	// (the time not yet lasted) and exactly at the give-way time.
	gh, gl := ev("hi", 1), ev("lo", 2)
	gl.CmdW, gl.DrawW = 1400, 1400
	first, st := run(at(2000), t0, allocate.State{}, 0, gh, gl)
	due, _ := run(at(2000), t0.Add(cfg.GiveWay), st, 0, gh, gl)

	// a measurement wait: an unpaired pool.
	unpaired := ok
	unpaired.Unpaired, unpaired.OK = true, false
	meas, _ := run(unpaired, t0, allocate.State{}, 0, gh, gl)

	car1, van, boat := ev("car", 1), ev("van", 1), ev("boat", 1)
	car1.Weight, van.Weight, boat.Weight = 3, 1, 1
	car1.CmdW, car1.DrawW = 3000, 3000
	van.StartNeedW, boat.StartNeedW = 1500, 1500
	shared1, _ := run(at(3500), t0, allocate.State{}, 1, car1, van)
	boat.CmdW, boat.DrawW, boat.Weight, van.StartNeedW = 3000, 3000, 3, 3000
	shared2, _ := run(at(6500), t0, allocate.State{}, 1, car1, van, boat)
	prio1, _ := run(at(6000), t0, allocate.State{}, 1, hi, lo)
	prio2, _ := run(at(6000), t0, allocate.State{}, 2, hi, hi2, lo)
	guar, _ := run(at(3399), t0, allocate.State{}, 0, car, water)

	cases := []struct {
		name string
		g    allocate.Grant
		want string
	}{
		{"shared rank with one other load", shared1, "Surplus is in use by car, which shares its rank."},
		{"shared rank with two other loads", shared2, "Surplus is in use by car, boat, which share its rank."},
		{"one higher-ranked demand", prio1, "Surplus serves the higher-ranked demand of hi."},
		{"two higher-ranked demands", prio2, "Surplus serves the higher-ranked demands of hi, hi2."},
		{"guaranteed draw", guar, "Surplus serves the guaranteed draw of water."},
		{"give-way time not yet lasted", first, "Waiting for lo to give way once the surplus has lasted 30 seconds."},
		{"give-way time reached", due, "Waiting for lo to give way."},
		{"measurement wait", meas, "Waiting for every load's own measurement first."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.g.Why == "" {
				t.Fatalf("the allocator gave no reason: %+v", c.g)
			}
			l := coretest.Steady(t, coretest.Cfg)
			g := c.g
			g.CeilW = 2000
			l.In.Alloc = core.Allocation{Set: true, Grant: g}
			l.SurplusW = 6000
			l.Run(3 * time.Minute)
			if !strings.Contains(l.D.Reason, c.want) {
				t.Errorf("reason %q, want it to contain %q", l.D.Reason, c.want)
			}
		})
	}
}
