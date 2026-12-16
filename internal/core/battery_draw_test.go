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
