package core_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/allocate"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
)

func grant(ceilW float64, w allocate.Wait, why string, reduce bool) core.Allocation {
	return core.Allocation{Set: true, Grant: allocate.Grant{CeilW: ceilW, Wait: w, Why: why, Reduce: reduce}}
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
			l.In.Alloc = grant(2000, c.wait, "surplus serves the water", true)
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
	l.In.Alloc = grant(2100, allocate.WaitPriority, "surplus serves the car", true)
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
	l.In.Alloc = grant(0, allocate.WaitNone, "", true)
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
	free.In.Alloc = grant(0, allocate.WaitNone, "", true)
	free.Tick()
	if free.D.Command.W() != 0 {
		t.Errorf("with no protection: %+v, want it stopped", free.D)
	}
}

// REQ-CAP-REDUCTION-001.C3: an import cut waits for the load the allocator
// says is next to be reduced; the site's import limit never waits.
func TestImportCutWaitsForItsTurnButTheImportLimitNeverDoes(t *testing.T) {
	l := coretest.Steady(t, coretest.Cfg)
	l.In.Alloc = grant(7400, allocate.WaitNone, "", false)
	l.SurplusW = 1500 // 500 W of import at 2000 W: the load would be cut
	l.Tick()
	if l.D.Command.W() != 2000 || l.D.Binding == core.BindingImportCut {
		t.Errorf("not next to be reduced: %+v, want it left as it is", l.D)
	}
	l.In.Alloc = grant(7400, allocate.WaitNone, "", true)
	l.Tick()
	if l.D.Command.W() >= 2000 || l.D.Binding != core.BindingImportCut {
		t.Errorf("next to be reduced: %+v, want it cut", l.D)
	}
	// The site's import limit reduces it whoever is next.
	cfg := coretest.Cfg
	cfg.ImportLimitW, cfg.CapTime, cfg.CapInterval = 3000, 0, 0
	lim := coretest.Steady(t, cfg)
	lim.In.Alloc = grant(7400, allocate.WaitNone, "", false)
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
	if d.Command != prev.Command || d.Binding != core.BindingOneChange || !strings.Contains(d.Reason, "Another load, car, is started or raised first this step.") {
		t.Errorf("held: %+v, want the command in force naming the one change of car", d)
	}
	// A load never commanded is held off.
	if d := core.HeldForOneChange(coretest.Cfg, l.D, core.State{}, "car"); d.Command.W() != 0 || d.Command.None() {
		t.Errorf("held before ever being commanded: %+v, want off", d)
	}
}
