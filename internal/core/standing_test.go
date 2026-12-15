package core_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/protect"
)

func scheduledRun(w float64) demand.Outcome {
	return demand.Outcome{Governed: true, Entry: "free power", Kind: demand.KindRun, RunW: w,
		Reason: "free power: scheduled forced run at 3000 W until the window ends at 14:00"}
}

// REQ-DEMAND-WINDOWS-001.C2, DEF-FORCED-RUN: a scheduled forced run
// starts at once at its set power on no surplus at all, holds it on ample
// surplus, and names its own binding, not the request's.
func TestScheduledRunStartsAtOnceHoldsItsPowerAndNamesItself(t *testing.T) {
	l := coretest.NewLoop(t, coretest.Cfg)
	l.SurplusW = -500
	l.In.Standing = scheduledRun(3000)
	if d := l.Tick(); d.Command.W() != 3000 || d.Binding != core.BindingScheduledRun {
		t.Fatalf("the first decision of the run: %+v, want 3000 W naming %s", d, core.BindingScheduledRun)
	}
	l.SurplusW = 9000
	for range 36 {
		if d := l.Tick(); d.Command.W() != 3000 || d.Binding != core.BindingScheduledRun || d.Reason == "" {
			t.Fatalf("on ample surplus: %+v, want 3000 W held naming %s with its reason", d, core.BindingScheduledRun)
		}
	}
	if d := l.D; !strings.Contains(d.Reason, "until the window ends at 14:00") || strings.Contains(string(d.Binding), "request") {
		t.Errorf("the decision's reason: %q, binding %s", d.Reason, d.Binding)
	}
}

// OBL-SAFETY-001.C15, REQ-REQUEST-PROMPTNESS-001.C1: a one-off stop beats a
// scheduled forced run, and a one-off forced run sets the power where both
// hold; the run is a separate input, so neither collides with the other.
func TestOneOffRequestOutranksAScheduledRun(t *testing.T) {
	l := coretest.NewLoop(t, coretest.Cfg)
	l.SurplusW = 9000
	l.In.Standing = scheduledRun(3000)
	l.In.Request = core.Request{Kind: core.RequestStop}
	if d := l.Tick(); d.Command.W() != 0 || d.Binding != core.BindingRequest {
		t.Fatalf("a stop over a scheduled run: %+v", d)
	}
	l.In.Request = core.Request{Kind: core.RequestForced, W: 2000}
	if d := l.Tick(); d.Command.W() != 2000 || d.Binding != core.BindingRequest {
		t.Fatalf("a one-off forced run over a scheduled one: %+v", d)
	}
}

// REQ-DEMAND-WINDOWS-001.C2, DEC-DEMAND-ALLOWANCE-MINIMUM-POWER: when the run's justification is withdrawn
// (its window or bound ended) the load takes what its remaining entitlement
// allows, here the minimum power, and then, with nothing left, is off.
func TestWithdrawnRunFallsToTheRemainingEntitlementThenOff(t *testing.T) {
	l := coretest.NewLoop(t, coretest.Cfg)
	l.SurplusW = 0
	l.In.Standing = scheduledRun(3000)
	l.Run(30 * time.Second)
	// The run ends; a minimum-power demand of the floor remains.
	l.In.Standing = demand.Outcome{Governed: true, Entry: "base", AllowanceW: coretest.Cfg.Load.FloorW}
	l.AllowanceW = coretest.Cfg.Load.FloorW
	l.Run(time.Minute)
	if got := l.D.Command.W(); got != coretest.Cfg.Load.FloorW || l.D.Binding == core.BindingScheduledRun {
		t.Fatalf("after the run: %+v, want the floor held on the remaining entitlement", l.D)
	}
	// Nothing remains: the load is off, naming that no demand covers it.
	l.In.Standing = demand.Outcome{Governed: true, Reason: "no standing demand covers this time, so the load is off"}
	l.AllowanceW = 0
	d := l.Tick()
	if d.Command.W() != 0 || d.Binding != core.BindingNoDemand || !strings.Contains(d.Reason, "so the load is off") {
		t.Fatalf("with no demand covering the time: %+v, want off naming %s", d, core.BindingNoDemand)
	}
}

// REQ-DEMAND-WINDOWS-001.C1, DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET:
// a load with no standing demands runs on surplus as before, and one with
// demands none of which covers the time is off on the same surplus; a window
// that ends does not stop a load inside its device protection's minimum on
// time, which holds it at its floor.
func TestNoDemandStopsOnlyWhereTheLoadIsGoverned(t *testing.T) {
	l := coretest.Steady(t, coretest.Cfg)
	if l.D.Binding == core.BindingNoDemand || l.D.Binding == core.BindingScheduledRun {
		t.Fatalf("a load with no standing demands: %+v", l.D)
	}
	l.In.Standing = demand.Outcome{Governed: true, Reason: "no standing demand covers this time, so the load is off"}
	if d := l.Tick(); d.Command.W() != 0 || d.Binding != core.BindingNoDemand {
		t.Fatalf("governed with no demand covering the time, on the same surplus: %+v", d)
	}

	p := coretest.Steady(t, protected(protect.Declared{MinOn: time.Hour}))
	p.In.Standing = demand.Outcome{Governed: true, Reason: "no standing demand covers this time, so the load is off"}
	d := p.Tick()
	if d.Command.W() != coretest.Cfg.Load.FloorW || d.Binding != core.BindingProtection {
		t.Fatalf("the window ended inside the minimum on time: %+v, want the floor held naming %s", d, core.BindingProtection)
	}
}
