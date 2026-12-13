package core_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// charging is a load beside a battery its own controller runs, which takes
// up to 3 kW of the 2.5 kW the site would otherwise export, so the grid shows
// none, under the given threshold; soc is reported every tick where it is not
// negative.
func charging(t *testing.T, th site.Threshold, soc float64) *coretest.Loop {
	t.Helper()
	l := coretest.NewLoop(t, coretest.BatteryCfg(coretest.Cfg))
	l.Battery = coretest.Following(3000, 3000)
	l.SurplusW = 2500
	l.In.BatteryThreshold = th
	if soc >= 0 {
		l.SoC, l.SoCOn = soc, true
	}
	return l
}

// charged is [charging] with no threshold, run until the load takes the
// battery's charging: 2300 W, held there by the hysteresis.
func charged(t *testing.T) *coretest.Loop {
	t.Helper()
	l := charging(t, site.Threshold{}, -1)
	l.Run(4 * time.Minute)
	if l.D.Command.W != 2300 || l.D.Binding != core.BindingHysteresis {
		t.Fatalf("setup: %+v", l.D)
	}
	return l
}

// SOL-RUN-SITE-MEASUREMENT-LINK.C5, REQ-BATTERY-SURPLUS-001.C1,
// REQ-BATTERY-PRIORITY-001.C3: with the grid balanced and the battery
// charging, a load is offered the battery's charging as surplus where the
// standing policy sets no threshold, whether or not the state of charge is
// known, and where it sets one and the state of charge is known and at or
// above it; never while it is below a set threshold or unknown (missing,
// stale or out of range). An unknown state of charge never makes surplus
// stale.
func TestBatteryChargingOfferedAsThePolicyAllows(t *testing.T) {
	at80 := site.Threshold{Set: true, Percent: 80}
	for _, c := range []struct {
		name  string
		th    site.Threshold
		soc   float64 // negative: never reported
		stale bool    // reported once, long ago
		wantW float64
	}{
		{"no threshold, state of charge unknown", site.Threshold{}, -1, false, 2300},
		{"no threshold, state of charge low", site.Threshold{}, 5, false, 2300},
		{"at the threshold", at80, 80, false, 2300},
		{"just below the threshold", at80, 79.9, false, 0},
		{"threshold, state of charge unknown", at80, -1, false, 0},
		{"threshold, state of charge stale", at80, 95, true, 0},
		{"threshold, state of charge out of range", at80, 120, false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := charging(t, c.th, c.soc)
			if c.stale {
				l.SoCOn = false
				l.In.Site.SoC = coretest.R(c.soc, coretest.T0.Add(-3*time.Minute))
			}
			for range 48 { // 4 minutes
				l.Tick()
				if l.In.Site.Grid.Value != 0 {
					t.Fatalf("the grid is not balanced: %v W", l.In.Site.Grid.Value)
				}
			}
			if l.D.Command.W != c.wantW {
				t.Errorf("%+v, want %v W", l.D, c.wantW)
			}
			if l.SawBindings[core.BindingStale] {
				t.Error("the state of charge made surplus stale")
			}
		})
	}
}

// SOL-RUN-SITE-MEASUREMENT-LINK.C5, REQ-BATTERY-PRIORITY-001.C4: the
// threshold restrains surplus-drawn power only. With the battery below it, a
// load's guaranteed draw is run at once and kept, fed from the battery's
// charging (the grid shows no import), while nothing above it, and no load
// with no guaranteed draw, takes the charging; a guaranteed draw below the
// floor starts no surplus-drawn power on it either.
func TestGuaranteedDrawTakesBatteryChargingWhateverItsCharge(t *testing.T) {
	below := site.Threshold{Set: true, Percent: 80}
	for _, c := range []struct {
		name                 string
		allowanceW, surplusW float64
		wantW                float64
	}{
		{"guaranteed draw", 2000, 2500, 2000},
		{"no guaranteed draw", 0, 2500, 0},
		{"charging beyond the guaranteed draw", 2000, 4000, 2000},
		{"guaranteed draw below the floor", 1000, 2500, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := charging(t, below, 20)
			l.AllowanceW, l.SurplusW = c.allowanceW, c.surplusW
			if d := l.Tick(); d.Command.W != c.wantW {
				t.Fatalf("first decision %+v, want %v W at once", d, c.wantW)
			}
			for range 36 {
				if d := l.Tick(); d.Command.W != c.wantW || l.In.Site.Grid.Value > 0 {
					t.Fatalf("%+v with the grid at %v W, want %v W fed from the battery's charging", d, l.In.Site.Grid.Value, c.wantW)
				}
			}
		})
	}
}

// SOL-RUN-SITE-MEASUREMENT-LINK.C5, REQ-BATTERY-SURPLUS-001: the battery's
// charging counts as surplus only while the grid shows no import beyond
// entitlement. A battery that keeps charging while the grid imports for a
// load above its guaranteed draw is not counted: the load is cut as for the
// grid import alone. With the grid balanced it is counted, and so it is where
// the import is within the load's guaranteed draw, so the load rises on it.
func TestBatteryChargingCountsOnlyWithoutImportBeyondEntitlement(t *testing.T) {
	t.Run("import beyond entitlement", func(t *testing.T) {
		l := charged(t)
		l.Battery, l.SurplusW = coretest.Fixed(-1500), 3500 // the grid imports 300 W
		if d := l.Tick(); d.Command.W != 1900 || d.Binding != core.BindingImportCut || l.In.Site.Grid.Value != 300 {
			t.Fatalf("%+v on %v W of grid import, want the cut to 1900 W as for the grid import alone", d, l.In.Site.Grid.Value)
		}
	})
	t.Run("grid balanced", func(t *testing.T) {
		l := charged(t)
		l.Battery, l.SurplusW = coretest.Fixed(-1500), 3800
		for range 4 {
			if d := l.Tick(); d.Command.W < 2300 || d.Binding == core.BindingImportCut {
				t.Fatalf("%+v with the grid at %v W", d, l.In.Site.Grid.Value)
			}
		}
	})
	t.Run("import within the guaranteed draw", func(t *testing.T) {
		l := coretest.NewLoop(t, coretest.BatteryCfg(coretest.Cfg))
		l.AllowanceW, l.Battery, l.SurplusW = 2300, coretest.Fixed(-1500), 3500
		l.Run(30 * time.Second)
		if l.D.Command.W != 2300 || l.In.Site.Grid.Value != 300 {
			t.Fatalf("setup: %+v with the grid at %v W", l.D, l.In.Site.Grid.Value)
		}
		l.Until(2*time.Minute, "")
		if l.D.Command.W <= 2300 {
			t.Fatalf("%+v: want a rise on the battery's charging", l.D)
		}
	})
}

// SOL-RUN-SITE-MEASUREMENT-LINK.C5, REQ-BATTERY-SURPLUS-001.C2: while the
// battery discharges no load's surplus-drawn power is raised, whatever the
// grid exports, and surplus-drawn power is reduced as it would be for the
// same grid import; a battery at rest does not hold a rise back.
func TestBatteryDischargeReducesAndNeverRaises(t *testing.T) {
	t.Run("reduced as for the same grid import", func(t *testing.T) {
		l := charged(t)
		l.SurplusW = 1800 // the battery covers 500 W the load draws
		d := l.Tick()
		if l.In.Site.Grid.Value != 0 || l.In.Site.Battery.Value != 500 {
			t.Fatalf("setup: grid %v W, battery %v W", l.In.Site.Grid.Value, l.In.Site.Battery.Value)
		}
		g := coretest.NewLoop(t, coretest.Cfg)
		g.SurplusW = 2500
		g.Run(4 * time.Minute)
		g.SurplusW = 1800 // 500 W of grid import
		want := g.Tick()
		if want.Command.W != 1700 || d.Command != want.Command || d.Binding != want.Binding {
			t.Fatalf("on 500 W of discharge %+v, on 500 W of grid import %+v; want both cut to 1700 W", d, want)
		}
	})
	for _, c := range []struct {
		name     string
		batteryW float64
		rises    bool
	}{
		{"discharging", 200, false},
		{"barely discharging", 1, false},
		{"at rest", 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := charged(t)
			l.Battery, l.SurplusW = coretest.Fixed(c.batteryW), 3500 // the grid exports
			rose := false
			for range 24 {
				d := l.Tick()
				if d.Command.W < 2300 {
					t.Fatalf("%+v with the grid exporting %v W", d, -l.In.Site.Grid.Value)
				}
				rose = rose || d.Command.W > 2300
			}
			if rose != c.rises {
				t.Errorf("rose: %v with the battery at %v W and the grid exporting, want %v", rose, c.batteryW, c.rises)
			}
		})
	}
}

// SOL-RUN-SITE-MEASUREMENT-LINK.C5, REQ-BATTERY-SURPLUS-001.C3: while the
// battery's power measurement is stale surplus is treated as zero: the load
// is held at its floor from the moment its last reading reaches its freshness
// bound, and stopped after the stale grace, as on a stale grid reading. A
// reading just short of the bound still counts. A stale state of charge only
// makes it unknown: it never makes surplus stale.
func TestStaleBatteryMeansNoSurplus(t *testing.T) {
	t.Run("power", func(t *testing.T) {
		l := charged(t)
		l.BatteryOff = true
		last := l.In.Site.Battery.Received
		for l.Now.Add(5*time.Second).Sub(last) < 60*time.Second {
			if d := l.Tick(); d.Command.W != 2300 || d.Binding == core.BindingStale {
				t.Fatalf("%+v with the battery's reading %s old", d, l.Now.Sub(last))
			}
		}
		if d := l.Tick(); d.Command.W != coretest.Cfg.Load.FloorW || d.Binding != core.BindingStale {
			t.Fatalf("%+v with the battery's reading at its 60 s bound, want the floor naming %s", d, core.BindingStale)
		}
		l.Run(coretest.Cfg.StaleGrace)
		if l.D.Command.W != 0 {
			t.Fatalf("%+v after the stale grace, want the load stopped", l.D)
		}
	})
	t.Run("state of charge", func(t *testing.T) {
		l := charging(t, site.Threshold{Set: true, Percent: 50}, 90)
		l.Run(4 * time.Minute)
		if l.D.Command.W != 2300 {
			t.Fatalf("setup: %+v", l.D)
		}
		l.SoCOn = false
		l.Run(5 * time.Minute)
		if l.D.Command.W != 2300 || l.SawBindings[core.BindingStale] {
			t.Fatalf("%+v once the state of charge went stale; stale named: %v", l.D, l.SawBindings[core.BindingStale])
		}
	})
}

// SOL-RUN-SITE-MEASUREMENT-LINK.C5, DEC-IMPORT-CAPS-JUDGE-METERED-GRID-IMPORT:
// the site's import limit and the peak-import cap judge the grid's measured
// import alone. Grid import above one is reduced even while the battery
// charges more than it, and even while the battery's measurement is stale;
// battery discharge never counts towards either, so grid import below or at
// one with the battery discharging is not reduced.
func TestImportCapsJudgeTheGridAlone(t *testing.T) {
	for _, c := range []struct {
		name            string
		peak            bool
		batteryW, gridW float64
		staleBattery    bool
		reduced         bool
	}{
		{"above, battery charging", false, -1000, 3100, false, true},
		{"above, battery stale", false, -1000, 3100, true, true},
		{"below, battery discharging", false, 500, 2900, false, false},
		{"at, battery discharging", false, 500, 3000, false, false},
		{"peak cap, above, battery stale", true, -1000, 3100, true, true},
		{"peak cap, below, battery discharging", true, 500, 2900, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := coretest.BatteryCfg(coretest.Cfg)
			cfg.Control.CapTime, cfg.Control.CapInterval = 30*time.Second, 30*time.Second
			l := coretest.NewLoop(t, cfg)
			if c.peak {
				l.In.PeakCapW = 3000
			} else {
				l.Cfg.ImportLimitW = 3000
			}
			// A guaranteed draw the cut never goes below, so only the limit
			// can reduce it.
			l.AllowanceW, l.Battery = 2300, coretest.Fixed(c.batteryW)
			l.SurplusW = 2300 - c.batteryW // the grid balanced at the guaranteed draw
			l.Run(20 * time.Second)
			if c.staleBattery {
				l.BatteryOff = true
				l.Run(65 * time.Second)
				if l.D.Binding != core.BindingStale {
					t.Fatalf("setup: %+v, want the battery stale", l.D)
				}
			}
			l.SurplusW -= c.gridW
			if l.Tick(); l.D.Command.W != 2300 || l.In.Site.Grid.Value != c.gridW {
				t.Fatalf("setup: %+v with the grid at %v W", l.D, l.In.Site.Grid.Value)
			}
			l.Run(2 * time.Minute)
			if reduced := l.SawBindings[core.BindingImportCap]; reduced != c.reduced || !reduced && l.D.Command.W != 2300 {
				t.Errorf("%+v, reduced for the import cap: %v, want %v", l.D, reduced, c.reduced)
			}
		})
	}
}

// SOL-RUN-SITE-MEASUREMENT-LINK.C5: a site with no battery declared decides
// exactly as before: a battery reading it is handed changes no decision.
func TestUndeclaredBatteryChangesNothing(t *testing.T) {
	run := func(withReading bool) []core.Decision {
		l := coretest.NewLoop(t, coretest.Cfg)
		l.SurplusW = 2500
		var ds []core.Decision
		for i := range 96 {
			if i == 50 {
				l.SurplusW = 1800
			}
			if withReading {
				l.In.Site.Battery = coretest.R(-3000, l.Now.Add(5*time.Second))
				l.In.Site.SoC = coretest.R(10, l.Now.Add(5*time.Second))
				l.In.BatteryThreshold = site.Threshold{Set: true, Percent: 90}
			}
			ds = append(ds, l.Tick())
		}
		return ds
	}
	want, got := run(false), run(true)
	for i := range want {
		if got[i].Command != want[i].Command || got[i].Binding != want[i].Binding {
			t.Fatalf("decision %d: %+v with a battery reading, %+v without", i, got[i], want[i])
		}
	}
}

// SOL-RUN-SITE-MEASUREMENT-LINK.C5, DEC-IMPORT-CAPS-JUDGE-METERED-GRID-IMPORT:
// the headroom under the import limit and under the peak-import cap is the
// grid's alone: battery discharge does not narrow it, so a guaranteed draw
// starts up to the headroom the grid reading leaves, and no further.
func TestCapHeadroomJudgesTheGridAlone(t *testing.T) {
	for _, c := range []struct {
		name          string
		limitW, peakW float64
		awaited       bool // the grid reading awaits the battery's next
	}{
		{"import limit", 3000, 0, false},
		{"peak-import cap", 0, 3000, false},
		{"battery reading awaited", 3000, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := coretest.BatteryCfg(coretest.Cfg)
			cfg.ImportLimitW = c.limitW
			l := coretest.NewLoop(t, cfg)
			l.In.PeakCapW = c.peakW
			// 1500 W of grid import, and the battery covering 1000 W more.
			l.AllowanceW, l.Battery, l.SurplusW = 2000, coretest.Fixed(1000), -2500
			if c.awaited {
				l.BatteryOff, l.In.Site.Battery = true, coretest.R(1000, l.Now)
			}
			if d := l.Tick(); d.Command.W != 1500 || d.Binding != core.BindingImportCap {
				t.Fatalf("%+v with the grid at %v W, want the 1500 W headroom the grid leaves", d, l.In.Site.Grid.Value)
			}
		})
	}
}

// SOL-RUN-SITE-MEASUREMENT-LINK.C5, DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED:
// draw the battery covers is import for control. A load cut to its floor
// while the battery covers it is held there on the floor hold, whose import
// counts the discharge, so it is stopped once that reaches the configured
// amount, long before the time bound; a battery at rest beside a grid that
// shows the same import stops it as soon.
func TestFloorHoldCountsBatteryDischargeAsImport(t *testing.T) {
	cfg := coretest.BatteryCfg(coretest.Cfg)
	cfg.Control.FloorHoldImportWh = 20
	stops := func(battery func(float64) float64) time.Duration {
		l := coretest.NewLoop(t, cfg)
		l.Battery, l.SurplusW = coretest.Following(3000, 3000), 2500
		l.Run(4 * time.Minute)
		if l.D.Command.W != 2300 {
			t.Fatalf("setup: %+v", l.D)
		}
		l.Battery, l.SurplusW = battery, 400 // 1000 W short of the floor
		if d := l.Tick(); d.Command.W != cfg.Load.FloorW {
			t.Fatalf("%+v, want the cut to the floor", d)
		}
		return l.StopsAt(l.Now, cfg.Control.FloorHoldTime, "")
	}
	covered, imported := stops(coretest.Following(3000, 3000)), stops(coretest.Fixed(0))
	if covered != imported || covered > 2*time.Minute {
		t.Fatalf("stopped %s into the floor hold with the battery covering 1000 W, %s with the grid importing it; want both once 20 Wh is counted, well before the %s time bound",
			covered, imported, cfg.Control.FloorHoldTime)
	}
}

// SOL-RUN-SITE-MEASUREMENT-LINK.C5, REQ-BATTERY-SURPLUS-001.C2: the floor
// hold and the cut judge the same grid import, the grid reading plus the
// battery's discharge, never the clamp that holds starts and rises while the
// battery discharges. A load at its floor beside a battery discharging less
// than the grid exports is neither stopped nor raised; where the discharge
// exceeds the export, the load is reduced exactly as for that import from
// the grid with no battery.
func TestBatteryDischargeBelowTheExportKeepsTheFloor(t *testing.T) {
	floor := coretest.Cfg.Load.FloorW
	atFloor := func(cfg core.Config) *coretest.Loop {
		l := coretest.NewLoop(t, cfg)
		if cfg.Site.BatteryDeclared {
			l.Battery = coretest.Fixed(0)
		}
		l.SurplusW = 1600
		l.Run(4 * time.Minute)
		if l.D.Command.W != floor {
			t.Fatalf("setup: %+v, want the load at its floor", l.D)
		}
		return l
	}
	t.Run("discharge below the export", func(t *testing.T) {
		l := atFloor(coretest.BatteryCfg(coretest.Cfg))
		l.Battery, l.SurplusW = coretest.Fixed(300), 2500 // the grid exports 1400 W
		for l.Now.Sub(coretest.T0) < 4*time.Minute+2*coretest.Cfg.Control.FloorHoldTime {
			if d := l.Tick(); d.Command.W != floor || l.In.Site.Grid.Value != -1400 {
				t.Fatalf("%+v with the grid at %v W and the battery discharging 300 W, want the floor kept and not raised",
					d, l.In.Site.Grid.Value)
			}
		}
	})
	t.Run("discharge above the export", func(t *testing.T) {
		b := atFloor(coretest.BatteryCfg(coretest.Cfg))
		b.Battery, b.SurplusW = coretest.Fixed(300), 1200 // the grid exports 100 W: 200 W of import
		g := atFloor(coretest.Cfg)
		g.SurplusW = 1200 // 200 W of grid import
		stopped := false
		for i := range 2 * int(coretest.Cfg.Control.FloorHoldTime/(5*time.Second)) {
			got, want := b.Tick(), g.Tick()
			if i == 0 && (b.In.Site.Grid.Value != -100 || g.In.Site.Grid.Value != 200) {
				t.Fatalf("setup: grid %v W beside the battery, %v W without", b.In.Site.Grid.Value, g.In.Site.Grid.Value)
			}
			if got.Command != want.Command || got.Binding != want.Binding {
				t.Fatalf("at %s: %+v beside the battery, %+v on the same grid import", b.Now.Sub(coretest.T0), got, want)
			}
			stopped = stopped || got.Command.W == 0
		}
		if !stopped {
			t.Fatalf("%+v: want the load stopped as on the same grid import", b.D)
		}
	})
}

// SOL-RUN-SITE-MEASUREMENT-LINK.C5, REQ-BATTERY-SURPLUS-001.C1,
// REQ-NO-OVERSTATED-SURPLUS-001: where the battery's charging becomes offered
// (here the state of charge reaches the threshold), the evidence for a rise
// on it counts only site measurements taken since: no rise on the tick of
// crossing, and the first rise only once its surplus has been sustained the
// configured time since the crossing.
func TestOfferChangeRestartsTheEvidence(t *testing.T) {
	ctl := coretest.Cfg.Control
	need := func(riseW float64) time.Duration {
		d := time.Duration(riseW * float64(ctl.EvidencePerW))
		return min(max(d, ctl.EvidenceMin), max(ctl.EvidenceFull, ctl.EvidenceMin))
	}
	l := coretest.NewLoop(t, coretest.BatteryCfg(coretest.Cfg))
	// The battery charges 1000 W of the 3500 W the site would export.
	l.Battery, l.SurplusW = coretest.Following(1000, 0), 3500
	l.In.BatteryThreshold = site.Threshold{Set: true, Percent: 80}
	l.SoC, l.SoCOn = 79, true
	l.Run(4 * time.Minute)
	if l.D.Command.W != 2300 || l.In.Site.Battery.Value != -1000 {
		t.Fatalf("setup: %+v with the battery at %v W, want 2300 W on the grid's export alone", l.D, l.In.Site.Battery.Value)
	}
	l.SoC = 80
	crossed := l.Now.Add(5 * time.Second)
	if d := l.Tick(); d.Command.W != 2300 {
		t.Fatalf("%+v on the tick the threshold was crossed, want no rise on evidence from before it", d)
	}
	for l.Now.Sub(crossed) < 3*time.Minute {
		d := l.Tick()
		if d.Command.W > 2300 {
			if since := l.Now.Sub(crossed); since < need(d.Command.W-2300) {
				t.Fatalf("rose to %v W %s after the crossing, want at least %s of evidence since it", d.Command.W, since, need(d.Command.W-2300))
			}
			return
		}
	}
	t.Fatalf("%+v: want a rise on the battery's charging once offered", l.D)
}

// REQ-BATTERY-SURPLUS-001.C1, DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED: a
// battery's charging counts as surplus only while the grid's import is no
// more than the import the load's guaranteed draw entitles: the lower of its
// draw and its guaranteed draw, none without one. Each case re-ticks the
// same readings, and the verdict never flips.
func TestBatteryChargingNeverCountsAgainstGridImportBeyondEntitlement(t *testing.T) {
	t.Run("idle, no guaranteed draw, grid-charging battery beside grid import", func(t *testing.T) {
		l := coretest.NewLoop(t, coretest.BatteryCfg(coretest.Cfg))
		l.Battery, l.SurplusW = coretest.Fixed(-6000), 3500 // the grid imports 2500 W
		for range 720 {                                     // 60 minutes
			if d := l.Tick(); d.Command.W != 0 || l.In.Site.Grid.Value != 2500 {
				t.Fatalf("at %s: %+v with the grid importing %v W, want no start",
					l.Now.Sub(coretest.T0), d, l.In.Site.Grid.Value)
			}
		}
		if l.Changes != 0 {
			t.Fatalf("%d changes, want none", l.Changes)
		}
	})
	for _, c := range []struct {
		name              string
		chargeW, surplusW float64
		wantGridW         float64
	}{
		{"grid balanced", 3000, 2500, 0},
		{"grid exporting", 2000, 3000, -1000},
	} {
		t.Run("idle, no guaranteed draw, "+c.name, func(t *testing.T) {
			l := coretest.NewLoop(t, coretest.BatteryCfg(coretest.Cfg))
			l.Battery, l.SurplusW = coretest.Following(c.chargeW, 0), c.surplusW
			l.Tick()
			if l.In.Site.Grid.Value != c.wantGridW {
				t.Fatalf("setup: the grid at %v W, want %v W", l.In.Site.Grid.Value, c.wantGridW)
			}
			l.Until(4*time.Minute, "")
			if l.D.Command.W <= 0 {
				t.Fatalf("%+v: want a start on the battery's charging", l.D)
			}
			for range 24 {
				if d := l.Tick(); d.Command.W <= 0 {
					t.Fatalf("%+v: the start flipped on the same readings", d)
				}
			}
		})
	}
	// The load runs at its guaranteed draw of 2300 W while a battery charges
	// 6 kW whatever the site draws; the grid imports gridW.
	atGuarantee := func(t *testing.T, gridW float64) *coretest.Loop {
		t.Helper()
		l := coretest.NewLoop(t, coretest.BatteryCfg(coretest.Cfg))
		l.AllowanceW, l.Battery, l.SurplusW = 2300, coretest.Fixed(-6000), 2300+6000-gridW
		l.Run(30 * time.Second)
		if l.D.Command.W != 2300 || l.In.Site.Grid.Value != gridW {
			t.Fatalf("setup: %+v with the grid at %v W, want 2300 W with %v W", l.D, l.In.Site.Grid.Value, gridW)
		}
		return l
	}
	t.Run("at the guaranteed draw, grid import at the entitlement", func(t *testing.T) {
		l := atGuarantee(t, 2300)
		l.Until(2*time.Minute, "")
		if l.D.Command.W <= 2300 {
			t.Fatalf("%+v: want a rise on the battery's charging", l.D)
		}
	})
	t.Run("at the guaranteed draw, grid import one watt beyond the entitlement", func(t *testing.T) {
		l := atGuarantee(t, 2301)
		for range 60 { // 5 minutes
			if d := l.Tick(); d.Command.W != 2300 {
				t.Fatalf("%+v with the grid importing %v W, want the guaranteed draw held, not raised", d, l.In.Site.Grid.Value)
			}
		}
	})
	t.Run("below the guaranteed draw, grid import between the draw and it", func(t *testing.T) {
		l := coretest.NewLoop(t, coretest.BatteryCfg(coretest.Cfg))
		l.CapW = 1600 // the load draws 1600 W of its 2300 W command
		l.AllowanceW, l.Battery, l.SurplusW = 2300, coretest.Fixed(-6000), 1600+6000-2000
		l.Run(30 * time.Second)
		if l.D.Command.W != 2300 {
			t.Fatalf("setup: %+v, want the guaranteed draw", l.D)
		}
		for range 60 { // 5 minutes
			d := l.Tick()
			if l.In.Site.Grid.Value != 2000 {
				t.Fatalf("setup: the grid at %v W, want 2000 W", l.In.Site.Grid.Value)
			}
			if d.Command.W > 2300 {
				t.Fatalf("%+v: raised on charging beside 2000 W of import while the load draws 1600 W", d)
			}
		}
	})
	t.Run("above the guaranteed draw, grid import beyond the entitlement", func(t *testing.T) {
		l := charged(t)
		l.AllowanceW = 2000                                 // entitles 2000 W of import
		l.Battery, l.SurplusW = coretest.Fixed(-1500), 1700 // the grid imports 2100 W
		d := l.Tick()
		gridW := l.In.Site.Grid.Value
		if gridW <= 2000 {
			t.Fatalf("setup: the grid at %v W, want beyond the 2000 W entitled", gridW)
		}
		g := coretest.NewLoop(t, coretest.Cfg)
		g.SurplusW = 2500
		g.Run(4 * time.Minute)
		g.AllowanceW, g.SurplusW = 2000, 2300-gridW
		want := g.Tick()
		if d.Command.W >= 2300 || d.Command != want.Command || d.Binding != want.Binding {
			t.Fatalf("beside the battery %+v, on the same %v W of grid import alone %+v; want both cut alike", d, gridW, want)
		}
	})
}
