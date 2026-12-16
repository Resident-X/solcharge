package core_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// keptOff is a load whose demand entitles 2000 W of grid draw and which the
// standing policy keeps off the battery (or not, by off), beside a battery
// the given power into the site (positive while it discharges), with the
// discharging threshold at 100 W.
func keptOff(t *testing.T, batteryW float64, off bool) *coretest.Loop {
	t.Helper()
	cfg := coretest.BatteryCfg(coretest.Cfg)
	cfg.Site.DischargingW = 100
	l := coretest.NewLoop(t, cfg)
	l.Battery = coretest.Fixed(batteryW)
	l.AllowanceW = 2000
	l.In.Standing.KeptOffBattery = off
	return l
}

// SOL-MULTI-LOAD-BATTERY-RANK.C2, REQ-BATTERY-DRAW-001.C1, REQ-BATTERY-DRAW-001.C2:
// while the battery discharges, a demand kept off it draws no more than surplus
// sustains whatever its grid allowance, and once it no longer discharges it
// draws its entitlement; the reading exactly at the configured discharging
// threshold is not discharging.
func TestKeptOffDemandDrawsOnlySurplusWhileTheBatteryDischarges(t *testing.T) {
	for _, c := range []struct {
		name     string
		batteryW float64
		off      bool
		wantW    float64
	}{
		{"discharging well above the threshold", 500, true, 0},
		{"just above the threshold", 101, true, 0},
		{"exactly at the threshold", 100, true, 2000},
		{"just below the threshold", 99, true, 2000},
		{"idle", 0, true, 2000},
		{"charging", -800, true, 2000},
		{"discharging but the demand may draw from the battery", 500, false, 2000},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := keptOff(t, c.batteryW, c.off)
			if d := l.Tick(); d.Command.W() != c.wantW {
				t.Fatalf("%+v, want %v W at once", d, c.wantW)
			}
		})
	}
}

// SOL-MULTI-LOAD-BATTERY-RANK.C2, REQ-BATTERY-DRAW-001.C3: a forced run, one-off or
// scheduled, and an urgent deadline demand draw their guaranteed draw while
// the battery discharges, whatever the demand's battery setting.
func TestForcedRunAndUrgentDemandMayDrawFromTheBattery(t *testing.T) {
	t.Run("one-off forced run", func(t *testing.T) {
		l := keptOff(t, 500, true)
		l.In.Request = core.Request{Kind: core.RequestForced, W: 2000}
		if d := l.Tick(); d.Command.W() != 2000 {
			t.Errorf("%+v, want the forced run at 2000 W", d)
		}
	})
	t.Run("scheduled forced run", func(t *testing.T) {
		l := keptOff(t, 500, true)
		l.AllowanceW = 0
		l.In.Standing.RunW = 2000
		if d := l.Tick(); d.Command.W() != 2000 {
			t.Errorf("%+v, want the scheduled run at 2000 W", d)
		}
	})
	t.Run("urgent deadline demand", func(t *testing.T) {
		l := keptOff(t, 500, true)
		l.In.Standing.Urgent = true
		if d := l.Tick(); d.Command.W() != 2000 {
			t.Errorf("%+v, want the urgent demand at 2000 W", d)
		}
	})
	t.Run("near miss: the same demand not urgent is held", func(t *testing.T) {
		l := keptOff(t, 500, true)
		if d := l.Tick(); d.Command.W() != 0 {
			t.Errorf("%+v, want it held off", d)
		}
	})
}

// SOL-MULTI-LOAD-BATTERY-RANK.C2, REQ-BATTERY-DRAW-001.C6: while the battery's
// measurement is stale a demand kept off it keeps its grid entitlement, the
// measurement being stale from its freshness bound (60 s), exactly at it
// included. A load already running on its entitlement keeps running through
// stale data, where a fresh discharge reading would have held it off.
func TestStaleBatteryMeasurementKeepsEntitlement(t *testing.T) {
	for _, c := range []struct {
		name  string
		age   time.Duration
		wantW float64
		held  bool
	}{
		{"just inside the freshness bound", 59 * time.Second, 0, true},
		{"exactly at the freshness bound", 60 * time.Second, 2000, false},
		{"beyond it", 90 * time.Second, 2000, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := keptOff(t, 0, true)
			l.Run(30 * time.Second) // runs on its entitlement while the battery idles
			if l.D.Command.W() != 2000 {
				t.Fatalf("setup: %+v", l.D)
			}
			l.Battery, l.BatteryOff = nil, true
			l.In.Site.Battery = coretest.R(500, l.Now.Add(5*time.Second-c.age))
			d := l.Tick()
			if c.held && (d.Command.W() >= 2000 || d.Binding != core.BindingBattery) {
				t.Errorf("battery reading %s old: %+v, want it held back for the battery", c.age, d)
			}
			if !c.held && d.Command.W() != c.wantW {
				t.Errorf("battery reading %s old: %+v, want %v W", c.age, d, c.wantW)
			}
		})
	}
}

// REQ-BATTERY-DRAW-001.C4: while a load is held back because the battery covers
// the site's draw its reason names the battery in plain words, and no longer
// once the battery stops discharging at the threshold or its measurement goes
// stale.
func TestHeldBackLoadNamesTheBattery(t *testing.T) {
	t.Run("discharging", func(t *testing.T) {
		l := keptOff(t, 101, true)
		d := l.Tick()
		if d.Binding != core.BindingBattery || !strings.Contains(strings.ToLower(d.Reason), "battery") {
			t.Errorf("%+v, want %s naming the battery", d, core.BindingBattery)
		}
		for _, bad := range []string{"Binding", "DEC-", "REQ-", "battery-covering"} {
			if strings.Contains(d.Reason, bad) {
				t.Errorf("reason %q carries %q, an identifier of the code or graph", d.Reason, bad)
			}
		}
	})
	t.Run("exactly at the threshold", func(t *testing.T) {
		if d := keptOff(t, 100, true).Tick(); d.Binding == core.BindingBattery {
			t.Errorf("%+v names the battery at the threshold", d)
		}
	})
	t.Run("may draw from the battery", func(t *testing.T) {
		if d := keptOff(t, 500, false).Tick(); d.Binding == core.BindingBattery {
			t.Errorf("%+v names the battery for a demand not kept off it", d)
		}
	})
	t.Run("stale measurement", func(t *testing.T) {
		l := keptOff(t, 0, true)
		l.Battery, l.BatteryOff = nil, true
		l.In.Site.Battery = coretest.R(500, l.Now.Add(5*time.Second-60*time.Second))
		if d := l.Tick(); d.Binding == core.BindingBattery {
			t.Errorf("%+v names the battery on a stale measurement", d)
		}
	})
}

// SOL-MULTI-LOAD-BATTERY-RANK.C1, REQ-BATTERY-PRIORITY-001.C1,
// REQ-BATTERY-PRIORITY-001.C2: the battery holds its own place in the priority
// list. Below its threshold, no surplus-drawn power of a demand ranked below it,
// or listed nowhere, is raised into the power it charges from, while
// a demand ranked above it is offered that power; at or above its threshold
// the charging is free for every demand. A battery with no threshold claims
// nothing.
func TestBatteryHoldsItsPlaceInThePriorityList(t *testing.T) {
	const below, at, above = 79.9, 80, 90
	for _, c := range []struct {
		name  string
		th    site.Threshold
		rank  int
		soc   float64
		wantW float64
	}{
		{"ranked above the battery, below its threshold", site.Threshold{Set: true, Percent: 80, Rank: 2}, 1, below, 2300},
		{"sharing the battery's rank, just below its threshold (the allocator bounds it to its share)", site.Threshold{Set: true, Percent: 80, Rank: 2}, 2, below, 2300},
		{"ranked below the battery, just below its threshold", site.Threshold{Set: true, Percent: 80, Rank: 2}, 3, below, 0},
		{"listed nowhere, just below its threshold", site.Threshold{Set: true, Percent: 80, Rank: 2}, 0, below, 0},
		{"ranked below the battery, exactly at its threshold", site.Threshold{Set: true, Percent: 80, Rank: 2}, 3, at, 2300},
		{"ranked below the battery, above its threshold", site.Threshold{Set: true, Percent: 80, Rank: 2}, 3, above, 2300},
		{"the battery has no threshold", site.Threshold{Rank: 2}, 3, below, 2300},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := charging(t, c.th, c.soc)
			l.In.Standing.Rank = c.rank
			for range 48 {
				l.Tick()
			}
			if l.D.Command.W() != c.wantW {
				t.Errorf("%+v, want %v W", l.D, c.wantW)
			}
		})
	}
}

// REQ-BATTERY-PRIORITY-001.C3, SOL-MULTI-LOAD-BATTERY-RANK.C1: a state of
// charge that is stale or missing is unknown and counts as below the
// threshold, so a demand ranked below the battery is not raised into its
// charging; the reading is stale from its freshness bound (2 minutes in the
// fixture), exactly at it included, and fresh just inside it. A reading
// received after the tick is not fresh either.
func TestUnknownStateOfChargeCountsAsBelowAtTheDecisionBoundary(t *testing.T) {
	th := site.Threshold{Set: true, Percent: 80, Rank: 2}
	for _, c := range []struct {
		name  string
		soc   float64
		age   time.Duration // how long before the tick the reading was received; negative: after
		never bool
		wantW float64
	}{
		{"fresh at the threshold, just inside the bound", 80, 2*time.Minute - time.Second, false, 2300},
		{"fresh above the threshold, just inside the bound", 90, 2*time.Minute - time.Second, false, 2300},
		{"above the threshold, exactly at the bound", 90, 2 * time.Minute, false, 0},
		{"above the threshold, just past the bound", 90, 2*time.Minute + time.Second, false, 0},
		{"above the threshold, long stale", 95, 30 * time.Minute, false, 0},
		{"zero value, long stale", 0, 30 * time.Minute, false, 0},
		{"above the threshold, received after the tick", 90, -time.Second, false, 0},
		{"never reported", 0, 0, true, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := charging(t, th, -1)
			l.In.Standing.Rank = 3
			for range 48 {
				if !c.never {
					// the reading the tick will see, received c.age before it
					l.In.Site.SoC = coretest.R(c.soc, l.Now.Add(5*time.Second-c.age))
				}
				l.Tick()
			}
			if l.D.Command.W() != c.wantW {
				t.Errorf("%+v, want %v W", l.D, c.wantW)
			}
		})
	}
}

// REQ-BATTERY-PRIORITY-001.C4, SOL-MULTI-LOAD-BATTERY-RANK.C1: a demand ranked
// below a battery that is below its threshold and charging is still commanded
// at its guaranteed draw, fed from the battery's charging with no import, and
// raised no further into the charging; a guaranteed draw that exceeds the
// charging is commanded in full, the grid making up the rest.
func TestGuaranteedDrawBelowTheBatteryIsStillFed(t *testing.T) {
	th := site.Threshold{Set: true, Percent: 80, Rank: 2}
	for _, c := range []struct {
		name                 string
		allowanceW, surplusW float64
		wantW                float64
	}{
		{"guaranteed draw within the charging", 2000, 2500, 2000},
		{"guaranteed draw at the charging", 3000, 2500, 3000},
		{"guaranteed draw above the charging", 3500, 2500, 3500},
		{"no guaranteed draw", 0, 2500, 0},
		{"charging beyond the guaranteed draw", 2000, 4000, 2000},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := charging(t, th, 20)
			l.In.Standing.Rank = 3
			l.AllowanceW, l.SurplusW = c.allowanceW, c.surplusW
			for range 48 {
				l.Tick()
			}
			if l.D.Command.W() != c.wantW {
				t.Errorf("%+v, want %v W", l.D, c.wantW)
			}
		})
	}
}

// REQ-BATTERY-PRIORITY-001.C1, DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST,
// DEC-BATTERY-THRESHOLD-ON-LIST-ENTRY: an urgent deadline demand ranked below a
// battery that is below its threshold is still offered the battery's charging;
// the same demand one tick before it is urgent, a non-urgent demand, and an
// urgent one with the state of charge exactly at the threshold make no
// difference to a battery that claims nothing then.
func TestUrgentDemandBelowTheBatteryIsOfferedItsCharging(t *testing.T) {
	th := site.Threshold{Set: true, Percent: 80, Rank: 2}
	run := func(soc float64, urgentFrom, urgentUntil int) float64 {
		l := charging(t, th, soc)
		l.In.Standing.Rank = 3
		for i := range 48 {
			l.In.Standing.Urgent = i >= urgentFrom && i < urgentUntil
			l.Tick()
		}
		return l.D.Command.W()
	}
	if w := run(79.9, 0, 48); w != 2300 {
		t.Errorf("urgent below a battery under its threshold: %v W, want the charging offered, 2300 W", w)
	}
	if w := run(79.9, 100, 100); w != 0 {
		t.Errorf("not urgent below a battery under its threshold: %v W, want it held off the charging", w)
	}
	if w := run(79.9, 47, 48); w != 0 {
		t.Errorf("urgent only on the last tick: %v W, want it not yet raised into the charging", w)
	}
	if w := run(80, 0, 48); w != 2300 {
		t.Errorf("urgent with the state of charge at the threshold: %v W, want 2300 W as without it", w)
	}
	if w := run(80, 100, 100); w != 2300 {
		t.Errorf("not urgent with the state of charge at the threshold: %v W, want 2300 W", w)
	}
	// the tick the target is reached the demand is no longer urgent
	l := charging(t, th, 79.9)
	l.In.Standing.Rank = 3
	l.In.Standing.Urgent = true
	l.Run(4 * time.Minute)
	l.In.Standing.Urgent = false
	d := l.Tick()
	if d.Command.W() > 2300 {
		t.Errorf("%+v on the tick urgency ends, want no more than before", d)
	}
}

// SOL-MULTI-LOAD-BATTERY-RANK.C2, REQ-BATTERY-DRAW-001.C3: a deadline demand kept
// off a discharging battery draws only surplus until its latest start, drawing
// its guaranteed draw from that step, and stays urgent, still drawing, once
// its deadline has passed unmet; the urgency is the deadline model's, in
// virtual time at the decision boundary.
func TestDeadlineDemandKeptOffBatteryIsUrgentFromItsLatestStart(t *testing.T) {
	cfg := coretest.BatteryCfg(dcfg())
	cfg.Site.DischargingW = 100
	e := by16(dTargetWh)
	e.BatterySet, e.FromBattery = true, false
	if !e.KeptOffBattery() {
		t.Fatal("setup: the deadline demand is not kept off the battery")
	}
	p := &dplan{plan: newPlanWith(t, cfg, 0, func(l *coretest.Loop) {
		l.Battery = coretest.Fixed(500)
	}, e), yield: 0} // delivers nothing, so the target is never reached
	for p.next().Before(coretest.At(dLatestStart)) {
		if d := p.tick(); d.Command.W() != 0 || p.out.Urgent {
			t.Fatalf("at %v, before the latest start: %+v, %+v, want held, only surplus", p.l.Now.Sub(coretest.T0), d, p.out)
		}
	}
	d := p.tick()
	if got := p.l.Now.Sub(coretest.T0); got != dLatestStart {
		t.Fatalf("setup: the step is at %v", got)
	}
	if !p.out.Urgent || d.Command.W() < p.cfg.AchievableW(p.l.In) {
		t.Fatalf("at the latest start: %+v, %+v, want urgent at the most the load can draw", p.out, d)
	}
	p.run(2*time.Hour + 30*time.Minute) // past the 16:00 deadline, unmet
	if got := p.l.Now.Sub(coretest.T0); got <= 4*time.Hour {
		t.Fatalf("setup: the step is at %v, want past the deadline", got)
	}
	if d := p.tick(); !p.out.Urgent || d.Command.W() < p.cfg.AchievableW(p.l.In) {
		t.Errorf("after the deadline: %+v, %+v, want still urgent and drawing", p.out, d)
	}
}
