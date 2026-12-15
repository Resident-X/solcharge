package core_test

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// REQ-IMPORT-CUT-001: a site measurement showing import beyond the
// load's entitlement is cut on, at the tick it first arrives, without waiting
// for another, to the level that brings the balance it shows to the export
// margin and no further: the highest whole step whose draw leaves at least
// the margin exported. A cut never takes the running load below its floor:
// the import that remains there is the floor hold's. The load is not cut
// again for the same import, and the decision names the import cut.
// REQ-IMPORT-CUT-001.C2, REQ-IMPORT-CUT-001.C3
func TestImportCutOnTheFirstMeasurementShowingIt(t *testing.T) {
	margin, step := coretest.Cfg.Control.ExportMarginW, coretest.Cfg.Control.StepW
	for _, c := range []struct{ surplusW, wantW float64 }{
		{1850, 1700}, // 150 W of import at 2000 W: 1700 W leaves 150 W exported, 1800 W only 50 W
		{1500, 1400},
		{1000, coretest.Cfg.Load.FloorW}, // 900 W is below the floor: the floor, importing 400 W
		{-3000, coretest.Cfg.Load.FloorW},
	} {
		t.Run(fmt.Sprintf("%v W", c.surplusW), func(t *testing.T) {
			l := coretest.Steady(t, coretest.Cfg)
			l.SurplusW = c.surplusW
			d := l.Tick()
			if d.Command.W() != c.wantW || d.Binding != core.BindingImportCut {
				t.Fatalf("at the first measurement showing import: %+v, want %v W naming %s", d, c.wantW, core.BindingImportCut)
			}
			if left := c.surplusW - d.Command.W(); d.Command.W() > coretest.Cfg.Load.FloorW && (left < margin || left >= margin+step) {
				t.Errorf("the cut leaves %v W exported, want the %v W margin to within one %v W step", left, margin, step)
			}
			cut := l.Now
			for l.Now.Sub(cut) < 2*time.Minute {
				if d := l.Tick(); d.Command.W() != c.wantW || d.Binding == core.BindingImportCut {
					t.Fatalf("at +%s after the cut: %+v, want %v W held, not cut again", l.Now.Sub(cut), d, c.wantW)
				}
			}
		})
	}
}

// REQ-IMPORT-CUT-001: export smaller than the margin, a balance of
// zero included, cuts nothing; nor does import within the load's
// entitlement: a load running at its guaranteed draw imports what surplus
// does not cover of it. Above its guaranteed draw, import is cut, but only
// down to it: the balance goes to the margin, or to the import the
// guaranteed draw entitles.
// REQ-IMPORT-CUT-001.C1, REQ-IMPORT-CUT-001.C3
func TestNoCutOnExportInsideTheMarginOrEntitledImport(t *testing.T) {
	for _, surplusW := range []float64{2000, 2050, 2099} {
		l := coretest.Steady(t, coretest.Cfg)
		l.SurplusW = surplusW
		for range 24 {
			if d := l.Tick(); d.Command.W() != 2000 || d.Binding == core.BindingImportCut {
				t.Fatalf("surplus %v W at 2000 W: %+v, want no cut", surplusW, d)
			}
		}
	}
	t.Run("at its guaranteed draw", func(t *testing.T) {
		l := coretest.NewLoop(t, coretest.Cfg)
		l.AllowanceW, l.SurplusW = 3000, 1000 // 2000 W of import, all entitled
		l.Run(2 * time.Minute)
		if l.D.Command.W() != 3000 || l.SawBindings[core.BindingImportCut] {
			t.Fatalf("%+v after 2 min; cut: %v", l.D, l.SawBindings[core.BindingImportCut])
		}
	})
	t.Run("above its guaranteed draw", func(t *testing.T) {
		l := coretest.NewLoop(t, coretest.Cfg)
		l.AllowanceW, l.SurplusW = 2000, 3200
		l.Run(3 * time.Minute)
		if l.D.Command.W() != 3000 {
			t.Fatalf("setup: %+v", l.D)
		}
		l.SurplusW = 2500 // 500 W of import beyond the entitlement at 3000 W
		if d := l.Tick(); d.Command.W() != 2400 || d.Binding != core.BindingImportCut {
			t.Fatalf("500 W of import above the guaranteed draw: %+v, want 2400 W naming %s", d, core.BindingImportCut)
		}
		l.Run(time.Minute)
		l.SurplusW = 1000 // the guaranteed draw entitles 1000 W of import
		if d := l.Tick(); d.Command.W() != 2000 || d.Binding != core.BindingImportCut {
			t.Fatalf("surplus 1000 W: %+v, want the 2000 W guaranteed draw naming %s", d, core.BindingImportCut)
		}
		for range 24 {
			if d := l.Tick(); d.Command.W() != 2000 {
				t.Fatalf("at the guaranteed draw, importing 1000 W: %+v", d)
			}
		}
	})
}

// REQ-IMPORT-CUT-001: the cut goes ahead while the load's own draw
// measurement is stale, counting the load at its command, and is named ahead
// of the stale data when both give the command; with no import, the stale
// data is named.
// REQ-NO-OVERSTATED-SURPLUS-001.C3: the reduction prompted by import
// goes ahead, through the safety check, while the load's draw is stale.
// REQ-NO-OVERSTATED-SURPLUS-001.C3
func TestCutGoesAheadOnAStaleLoadMeasurement(t *testing.T) {
	for _, c := range []struct {
		name     string
		surplusW float64
		want     core.Binding
	}{
		{"import", 500, core.BindingImportCut},
		{"no import", 4500, core.BindingStale},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := coretest.NewLoop(t, coretest.Cfg)
			l.SurplusW = 4500
			l.Run(4 * time.Minute)
			if l.D.Command.W() != 4300 {
				t.Fatalf("setup: %+v", l.D)
			}
			l.MeterOff = true // its last reading goes stale 30 s on
			l.Run(25 * time.Second)
			l.SurplusW = c.surplusW
			if d := l.Tick(); d.Command.W() != coretest.Cfg.Load.FloorW || d.Binding != c.want {
				t.Fatalf("the draw stale: %+v, want the floor naming %s", d, c.want)
			}
		})
	}
}

// cycleCfg recognises a cycling house load at the third similar cut.
func cycleCfg() core.Config {
	c := coretest.Cfg
	c.Control.CycleCuts, c.Control.CycleInterval, c.Control.CycleTolerance = 3, 10*time.Minute, 0.35
	c.Control.CycleWindow, c.Control.CycleSwingShare = 3*time.Minute, 0.5
	return c
}

// DEC-HOLD-THROUGH-CYCLING-HOUSE-LOAD: a 2000 W house load cycling 40 s on and 60 s
// off cuts the load from 4000 W at each on phase. The first two cuts hold no
// headroom: the load rises back to 4000 W in the off phase. The third, within
// the cycle interval of the one before and of similar size, marks the house
// load as cycling, whether solar generation stayed put (a thermostat) or fell
// with surplus (clouds); from then the load is held below its level before
// the step, by the step, through the off phases, naming the cycling house
// load. Once the cycle stops the hold lasts until surplus has swung by less
// than half the step over the 3 min window, then the load rises again.
func TestCyclingHouseLoadHeldThroughItsOffPhases(t *testing.T) {
	for _, cloud := range []bool{false, true} {
		t.Run(fmt.Sprintf("solar dips with it: %v", cloud), func(t *testing.T) {
			c := cycleCfg()
			l := coretest.NewLoop(t, c)
			l.SurplusW = 4200
			l.Run(4 * time.Minute)
			if l.D.Command.W() != 4000 {
				t.Fatalf("setup: %+v", l.D)
			}
			start := l.Now
			var cuts []time.Time
			highOff := map[int]float64{} // the highest command in each off phase
			for l.Now.Sub(start) < 10*time.Minute {
				on := l.Now.Sub(start)%(100*time.Second) < 40*time.Second
				l.SurplusW = 4200
				l.In.Site.PV = coretest.R(6000, l.Now)
				if on {
					l.SurplusW = 2200
					if cloud {
						l.In.Site.PV = coretest.R(4000, l.Now)
					}
				}
				d := l.Tick()
				if d.Binding == core.BindingImportCut {
					cuts = append(cuts, l.Now)
				}
				if !on {
					n := int(l.Now.Sub(start) / (100 * time.Second))
					highOff[n] = math.Max(highOff[n], d.Command.W())
				}
			}
			if len(cuts) != 3 {
				t.Fatalf("%d import cuts, want 3: the cycling hold should stop them after the third", len(cuts))
			}
			for n := range 2 {
				if highOff[n] != 4000 {
					t.Errorf("off phase %d, before the cycle was recognised: at most %v W, want a rise back to 4000 W", n, highOff[n])
				}
			}
			for n := 3; n < 6; n++ {
				if highOff[n] > 2100 {
					t.Errorf("off phase %d, the cycle recognised: %v W, want at most the 2100 W hold", n, highOff[n])
				}
			}
			if !l.SawBindings[core.BindingCycling] {
				t.Error("the cycling hold was never named")
			}
			l.SurplusW, l.In.Site.PV = 4200, coretest.R(6000, l.Now) // the cycle stops
			stopped := l.Now
			for l.D.Command.W() <= 2100 && l.Now.Sub(stopped) < 10*time.Minute {
				l.Tick()
				if l.D.Command.W() > 2100 && l.Now.Sub(cuts[2]) < c.Control.CycleWindow {
					t.Fatalf("rose %s after the last cut, before the cycle window", l.Now.Sub(cuts[2]))
				}
			}
			if l.D.Command.W() <= 2100 {
				t.Fatalf("still held 10 min after the cycle stopped: %+v", l.D)
			}
			if since := l.Now.Sub(stopped); since < c.Control.CycleWindow-time.Minute {
				t.Errorf("released %s after the cycle stopped, while the window still held its swing", since)
			}
		})
	}
}

// DEC-HOLD-THROUGH-CYCLING-HOUSE-LOAD: cuts of dissimilar size, or too far apart,
// never mark a cycle: the load rises back after each.
func TestDissimilarOrDistantCutsHoldNoHeadroom(t *testing.T) {
	for _, c := range []struct {
		name   string
		dips   []float64
		period time.Duration
	}{
		{"dissimilar", []float64{2200, 3300, 2200, 3300}, 100 * time.Second},
		{"too far apart", []float64{2200, 2200, 2200, 2200}, 11 * time.Minute},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := coretest.NewLoop(t, cycleCfg())
			l.SurplusW = 4200
			l.Run(4 * time.Minute)
			for _, dip := range c.dips {
				l.SurplusW = dip
				l.Run(40 * time.Second)
				l.SurplusW = 4200
				l.Run(c.period - 40*time.Second)
				if l.D.Command.W() != 4000 || l.SawBindings[core.BindingCycling] {
					t.Fatalf("after a dip to %v W: %+v, want back at 4000 W with no cycling hold", dip, l.D)
				}
			}
		})
	}
}

// DEF-BINDING-CONSTRAINT, DEC-HOLD-THROUGH-CYCLING-HOUSE-LOAD: where the floor hold and the cycling hold
// give the same command, the floor hold is named.
func TestFloorHoldNamedAheadOfTheCyclingHold(t *testing.T) {
	c := cycleCfg()
	l := coretest.NewLoop(t, c)
	l.SurplusW = 3600
	l.Run(4 * time.Minute)
	if l.D.Command.W() != 3400 {
		t.Fatalf("setup: %+v", l.D)
	}
	start := l.Now
	for l.Now.Sub(start) < 5*time.Minute { // 2000 W on, 40 s in every 100 s
		l.SurplusW = 3600
		if l.Now.Sub(start)%(100*time.Second) < 40*time.Second {
			l.SurplusW = 1600
		}
		l.Tick()
	}
	if !l.SawBindings[core.BindingCycling] {
		t.Fatal("setup: the cycle was not recognised")
	}
	l.SurplusW = 600 // the floor is no longer sustained, and the cycle still holds
	l.Run(time.Minute)
	if l.D.Command.W() != c.Load.FloorW || l.D.Binding != core.BindingNoSustainedSurplus {
		t.Fatalf("%+v, want the floor naming %s", l.D, core.BindingNoSustainedSurplus)
	}
}

// REQ-RAISE-UNDER-CAP-001: a guaranteed draw at or above the floor is
// started at once whatever the surplus, but never by more than the headroom
// under the lowest import cap in force: a 5000 W guaranteed draw with 1000 W
// of surplus under a 3000 W import limit starts at 4000 W and is held there,
// the import at the cap, naming the import cap. A peak-import cap below the
// import limit is the one in force. Below the floor the headroom holds the
// start off.
// REQ-RAISE-UNDER-CAP-001.C1, REQ-RAISE-UNDER-CAP-001.C2
func TestGuaranteedDrawStartedWithinTheCapHeadroom(t *testing.T) {
	for _, c := range []struct {
		name         string
		limitW, capW float64
		surplusW     float64
		wantW        float64
	}{
		{"under the import limit", 3000, 0, 1000, 4000},
		{"under a lower peak-import cap", 5000, 3000, 1000, 4000},
		{"the import limit lower than the peak-import cap", 3000, 5000, 1000, 4000},
		{"headroom below the floor", 1000, 0, -500, 0},
		{"no cap", 0, 0, 1000, 5000},
	} {
		t.Run(c.name, func(t *testing.T) {
			cc := coretest.Cfg
			cc.ImportLimitW = c.limitW
			l := coretest.NewLoop(t, cc)
			l.In.PeakCapW = c.capW
			lowest := c.limitW
			if c.capW > 0 && (lowest == 0 || c.capW < lowest) {
				lowest = c.capW
			}
			l.C.AddRule(func(o safetycheck.Observation) string {
				if o.Raise() && lowest > 0 && o.Command.W()-o.Prev.W() > lowest-o.In.Site.Grid.Value {
					return fmt.Sprintf("raised by %v W with %v W of import under a %v W cap", o.Command.W()-o.Prev.W(),
						o.In.Site.Grid.Value, lowest)
				}
				return ""
			})
			l.AllowanceW, l.SurplusW = 5000, c.surplusW
			for range 36 {
				d := l.Tick()
				if d.Command.W() != c.wantW {
					t.Fatalf("at +%s: %+v, want %v W", l.Now.Sub(coretest.T0), d, c.wantW)
				}
				if lowest > 0 && d.Binding != core.BindingImportCap && (c.wantW == 0 || d.Binding != core.BindingUnconfirmed) {
					t.Fatalf("at +%s: %+v, want the import cap named once the start is confirmed", l.Now.Sub(coretest.T0), d)
				}
				if lowest > 0 && l.In.Site.Grid.Value > lowest {
					t.Fatalf("at +%s: import %v W above the %v W cap", l.Now.Sub(coretest.T0), l.In.Site.Grid.Value, lowest)
				}
			}
		})
	}
}

// REQ-RAISE-UNDER-CAP-001, OBL-SAFETY-001.C12: while the site's import measurement is
// stale nothing is started, guaranteed draw included; guaranteed draw
// already running at or above the floor continues at its level while the
// load's own draw measurement is fresh, and is held at the floor once that is
// stale too, never stopped.
// REQ-RAISE-UNDER-CAP-001.C3, OBL-SAFETY-001.C12
func TestGuaranteedDrawOnStaleSiteData(t *testing.T) {
	never := coretest.NewLoop(t, coretest.Cfg)
	never.AllowanceW, never.GridOff = 5000, true
	for range 60 {
		if d := never.Tick(); d.Command.W() != 0 || d.Binding != core.BindingStale {
			t.Fatalf("at +%s with no site measurement: %+v, want off naming %s", never.Now.Sub(coretest.T0), d, core.BindingStale)
		}
	}
	l := coretest.NewLoop(t, coretest.Cfg)
	l.AllowanceW, l.SurplusW = 3000, 500
	l.Run(time.Minute)
	if l.D.Command.W() != 3000 {
		t.Fatalf("setup: %+v", l.D)
	}
	l.GridOff = true // stale 60 s on
	l.Run(time.Minute)
	for range 120 { // 10 min, well past the grace
		if d := l.Tick(); d.Command.W() != 3000 || d.Binding != core.BindingStale {
			t.Fatalf("at +%s, the site stale: %+v, want 3000 W continuing, naming %s", l.Now.Sub(coretest.T0), d, core.BindingStale)
		}
	}
	l.MeterOff = true
	l.Run(30 * time.Second)
	for range 120 {
		if d := l.Tick(); d.Command.W() != coretest.Cfg.Load.FloorW || d.Binding != core.BindingStale {
			t.Fatalf("at +%s, both stale: %+v, want the floor naming %s", l.Now.Sub(coretest.T0), d, core.BindingStale)
		}
	}
}

// overCap runs a load whose 2000 W guaranteed draw entitles its import under
// a 4000 W import limit, at 3000 W on 3200 W of surplus, then raises house
// load so that import at 2000 W exceeds the limit by excessW, and returns the
// loop and the tick at which the first measurement above the limit arrived:
// the one that cuts the load to its guaranteed draw.
func overCap(t *testing.T, c core.Config, excessW float64) (*coretest.Loop, time.Time) {
	t.Helper()
	c.ImportLimitW = 4000
	l := coretest.NewLoop(t, c)
	l.AllowanceW, l.SurplusW = 2000, 3200
	l.Run(3 * time.Minute)
	if l.D.Command.W() != 3000 {
		t.Fatalf("setup: %+v", l.D)
	}
	l.SurplusW = 2000 - (4000 + excessW) // at 2000 W the import is 4000 W plus the excess
	l.Tick()                             // cut to the guaranteed draw: 2000 W
	if l.D.Command.W() != 2000 || l.In.Site.Grid.Value <= c.ImportLimitW {
		t.Fatalf("setup: %+v importing %v W", l.D, l.In.Site.Grid.Value)
	}
	return l, l.Now
}

// REQ-CAP-REDUCTION-001: import above the import limit is reduced no
// later than the configured time after the first measurement showing it,
// and not before, by at least the excess that measurement shows, rounded up
// to whole steps, to off where that leaves less than the floor; the decision
// names the import cap.
// REQ-CAP-REDUCTION-001.C1, REQ-CAP-REDUCTION-001.C2
func TestImportAboveACapReducedWithinTheTime(t *testing.T) {
	c := coretest.Cfg
	c.Control.CapTime, c.Control.CapInterval = 30*time.Second, 30*time.Second
	for _, x := range []struct{ excessW, wantW float64 }{
		{250, 1700},
		{500, 1500},
		{700, 0}, // 1300 W is below the floor
	} {
		t.Run(fmt.Sprintf("%v W over", x.excessW), func(t *testing.T) {
			l, over := overCap(t, c, x.excessW)
			for l.Now.Add(5*time.Second).Sub(over) < c.Control.CapTime {
				if d := l.Tick(); d.Command.W() != 2000 {
					t.Fatalf("at +%s over the cap: %+v, want no reduction before the configured time", l.Now.Sub(over), d)
				}
			}
			if d := l.Tick(); d.Command.W() != x.wantW || d.Binding != core.BindingImportCap {
				t.Fatalf("at the configured time: %+v, want %v W naming %s", d, x.wantW, core.BindingImportCap)
			}
		})
	}
}

// REQ-CAP-REDUCTION-001: reductions repeat until import is under the
// cap: a further one waits the configured interval after the last, and the
// configured time starts again when import falls back under the cap. Here a
// house load rises by 300 W more right after the first reduction, so the
// second comes at the later of the time from that measurement and the
// interval from the first reduction.
// REQ-CAP-REDUCTION-001.C2
func TestCapReductionsRepeatUntilUnderTheCap(t *testing.T) {
	c := coretest.Cfg
	c.Control.CapTime, c.Control.CapInterval = 30*time.Second, 60*time.Second
	l, over := overCap(t, c, 250)
	l.Run(c.Control.CapTime)
	first := l.Now
	if l.Changes == 0 {
		t.Fatal("setup: no change")
	}
	if l.D.Command.W() != 1700 || first.Sub(over) != c.Control.CapTime {
		t.Fatalf("setup: %+v at +%s", l.D, first.Sub(over))
	}
	l.SurplusW -= 300 // at 1700 W, 300 W over again
	took := l.Until(5*time.Minute, "")
	if took != c.Control.CapInterval || l.D.Command.W() != 1400 || l.D.Binding != core.BindingImportCap {
		t.Fatalf("second reduction %s after the first: %+v, want 1400 W at the %s interval", took, l.D, c.Control.CapInterval)
	}
	l.Run(5 * time.Minute)
	if l.D.Command.W() != 1400 || l.In.Site.Grid.Value > 4000 {
		t.Fatalf("after the reductions: %+v importing %v W", l.D, l.In.Site.Grid.Value)
	}
}

// REQ-IMPORT-CUT-001, REQ-CAP-REDUCTION-001: a cap reduction is named ahead of an
// import cut that gives the same command, and a cap reduction lower than the
// cut is named as what set it.
func TestCapReductionNamedAheadOfTheCut(t *testing.T) {
	c := coretest.Cfg
	c.ImportLimitW, c.Control.CapTime = 3000, 0 // reduced at the first measurement above the cap
	for _, x := range []struct {
		surplusW, wantW float64
	}{
		{-1000, 2000}, // 5000 W of import at 4000 W: the cut and the 2000 W reduction both give the guaranteed draw
		{-2500, 0},    // 6500 W: the reduction goes to off, below the cut's 2000 W
	} {
		l := coretest.NewLoop(t, c)
		l.AllowanceW, l.SurplusW = 2000, 4200
		l.Run(4 * time.Minute)
		if l.D.Command.W() != 4000 {
			t.Fatalf("setup: %+v", l.D)
		}
		l.SurplusW = x.surplusW
		if d := l.Tick(); d.Command.W() != x.wantW || d.Binding != core.BindingImportCap {
			t.Errorf("surplus %v W: %+v, want %v W naming %s", x.surplusW, d, x.wantW, core.BindingImportCap)
		}
	}
}

// floorCfg bounds a floor hold by 3 min and 9.5 Wh of unintended import.
func floorCfg() core.Config {
	c := coretest.Cfg
	c.Control.FloorHoldTime, c.Control.FloorHoldImportWh = 3*time.Minute, 9.5
	return c
}

// spell drops surplus from 2200 W to surplusW under a load steady at
// 2000 W with guaranteed draw allowanceW, and ticks until the floor hold
// begins: the first tick at the floor naming a lack of sustained surplus.
// It returns the loop and that tick's time.
func spell(t *testing.T, c core.Config, allowanceW, surplusW float64) (*coretest.Loop, time.Time) {
	t.Helper()
	l := coretest.NewLoop(t, c)
	l.AllowanceW, l.SurplusW = allowanceW, 2200
	l.Run(3 * time.Minute)
	if l.D.Command.W() != 2000 {
		t.Fatalf("setup: %+v", l.D)
	}
	l.SurplusW = surplusW
	for range 24 {
		if d := l.Tick(); d.Binding == core.BindingNoSustainedSurplus {
			if d.Command.W() != c.Load.FloorW {
				t.Fatalf("the floor hold began at %+v", d)
			}
			return l, l.Now
		}
	}
	t.Fatalf("no floor hold within 2 min: %+v", l.D)
	return nil, time.Time{}
}

// REQ-FLOOR-HOLD-BOUND-001: with 1000 W of surplus a surplus-only load at
// its 1400 W floor imports 400 W, all of it unintended: 9.5 Wh in 18 ticks
// of 5 s, accrued from the tick after the hold began, so it is stopped 90 s
// in, inside the 3 min. With 1300 W of surplus it imports 100 W, 9.5 Wh only
// after 6 min, so the 3 min stops it. A load whose guaranteed draw of 800 W
// is below its floor is held and stopped the same way, its unintended import
// being what surplus and the guaranteed draw do not cover: at 500 W of
// surplus, 600 W of its 900 W of import, 12 ticks.
// REQ-FLOOR-HOLD-BOUND-001.C1, REQ-FLOOR-HOLD-BOUND-001.C2, OBL-SAFETY-001.C12
func TestFloorHoldEndsOnImportOrTime(t *testing.T) {
	for _, c := range []struct {
		name                 string
		allowanceW, surplusW float64
		want                 time.Duration
	}{
		{"the import bound", 0, 1000, 90 * time.Second},
		{"the time bound", 0, 1300, 3 * time.Minute},
		{"a guaranteed draw below the floor", 800, 500, 60 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			l, began := spell(t, floorCfg(), c.allowanceW, c.surplusW)
			if took := l.StopsAt(began, 5*time.Minute, core.BindingNoSustainedSurplus); took != c.want {
				t.Fatalf("stopped %s into the hold, want %s", took, c.want)
			}
		})
	}
}

// REQ-FLOOR-HOLD-BOUND-001: a spell that ends before either bound leaves
// the load running: after 80 s of 400 W of import, 8.9 Wh, surplus returns,
// and the load is never stopped.
// REQ-FLOOR-HOLD-BOUND-001.C3
func TestShortDipLeavesTheLoadRunning(t *testing.T) {
	l, began := spell(t, floorCfg(), 0, 1000)
	l.SurplusW = 2200
	for l.Now.Sub(began) < 80*time.Second {
		l.SurplusW = 1000
		l.Tick()
	}
	l.SurplusW = 2200
	for range 120 {
		if d := l.Tick(); d.Command.W() == 0 {
			t.Fatalf("stopped at +%s after the dip ended: %+v", l.Now.Sub(began), d)
		}
	}
	if l.D.Command.W() != 2000 {
		t.Fatalf("10 min after the dip: %+v, want the load back at 2000 W", l.D)
	}
}

// REQ-FLOOR-HOLD-BOUND-001: a stretch of stale site data neither ends nor
// restarts the spell. Its time runs on through the stretch: with the import
// bound out of reach the load is stopped 3 min after the hold began, during
// the stretch, naming the floor hold, before the stale grace would; until
// then the stale data, ahead of the floor hold, is named. Its
// import does not accrue over the stretch: with 400 W of import, the 18
// ticks of it the bound needs come 13 ticks later, the 12 stale ones and the
// first fresh one after them.
// DEC-FLOOR-HOLD-ENDS-ON-IMPORT-OR-TIME
func TestStaleStretchNeitherEndsNorRestartsTheSpell(t *testing.T) {
	stale := func(l *coretest.Loop, d time.Duration) {
		l.GridOff = true
		l.In.Site.Grid.Replayed = true // stale at once
		l.Run(d)
		l.GridOff = false
	}
	t.Run("time", func(t *testing.T) {
		c := floorCfg()
		c.Control.FloorHoldImportWh = 0
		l, began := spell(t, c, 0, 1000)
		l.Run(2 * time.Minute)
		l.GridOff, l.In.Site.Grid.Replayed = true, true // the stale data and the floor hold both hold the floor: stale is named
		if took := l.StopsAt(began, 5*time.Minute, core.BindingStale); took != 3*time.Minute {
			t.Fatalf("stopped %s into the hold, want 3 min", took)
		}
	})
	t.Run("import", func(t *testing.T) {
		c := floorCfg()
		c.Control.FloorHoldTime = time.Hour
		l, began := spell(t, c, 0, 1000)
		l.Run(30 * time.Second)
		stale(l, time.Minute)
		if took := l.StopsAt(began, 5*time.Minute, ""); took != 90*time.Second+65*time.Second {
			t.Fatalf("stopped %s into the hold, want 155 s", took)
		}
	})
}

// OBL-SAFETY-001.C12: on stale site data, or a stale measurement of
// the load's own draw, a load whose demand entitles less than its floor,
// none included, is held at most at its floor, naming stale data, and stopped
// once the data has been stale for the configured grace; a fresh measurement
// before then leaves it running.
// OBL-SAFETY-001.C12, REQ-RAISE-UNDER-CAP-001.C3
func TestStaleDataStopsALoadWithoutEntitlementAfterTheGrace(t *testing.T) {
	for _, c := range []struct {
		name       string
		allowanceW float64
		siteStale  bool
	}{
		{"site stale, surplus only", 0, true},
		{"draw stale, surplus only", 0, false},
		{"site stale, guaranteed draw below the floor", 800, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			stop := func(l *coretest.Loop, on bool) {
				if c.siteStale {
					l.GridOff, l.In.Site.Grid.Replayed = on, on
				} else {
					l.MeterOff, l.In.LoadDraw.Replayed = on, on
				}
			}
			l := coretest.NewLoop(t, coretest.Cfg)
			l.AllowanceW, l.SurplusW = c.allowanceW, 2200
			l.Run(3 * time.Minute)
			stop(l, true)
			from := l.Now.Add(5 * time.Second)
			for {
				if l.Now.Sub(from) > 10*time.Minute {
					t.Fatalf("not stopped 10 min after the data went stale: %+v", l.D)
				}
				d := l.Tick()
				if d.Binding != core.BindingStale {
					t.Fatalf("at +%s stale: %+v, want %s named", l.Now.Sub(from), d, core.BindingStale)
				}
				if d.Command.W() == 0 {
					break
				}
				if d.Command.W() != coretest.Cfg.Load.FloorW {
					t.Fatalf("at +%s stale: %+v, want the floor", l.Now.Sub(from), d)
				}
			}
			if took := l.Now.Sub(from); took != coretest.Cfg.StaleGrace {
				t.Fatalf("stopped %s after the data went stale, want the %s grace", took, coretest.Cfg.StaleGrace)
			}

			l = coretest.NewLoop(t, coretest.Cfg)
			l.AllowanceW, l.SurplusW = c.allowanceW, 2200
			l.Run(3 * time.Minute)
			stop(l, true)
			l.Run(coretest.Cfg.StaleGrace - 5*time.Second)
			stop(l, false)
			l.In.Site.Grid.Replayed, l.In.LoadDraw.Replayed = false, false
			l.Run(10 * time.Minute)
			if l.D.Command.W() < coretest.Cfg.Load.FloorW {
				t.Fatalf("fresh again before the grace, then 10 min: %+v", l.D)
			}
		})
	}
}

// REQ-IMPORT-CUT-001: a house load that steps up while a rise takes
// effect is cut on the first site measurement that shows it, mid-change, to
// no lower than the margin level the measurement implies with the load at
// either its old draw or its new command, whichever the grid saw; never
// below the margin level of what the site really exports; and to that level
// on the first site measurement taken after the response time of the last
// change. That holds whether the load follows the rise at once or keeps its
// old draw through the response time.
// REQ-IMPORT-CUT-001.C2, REQ-IMPORT-CUT-001.C3
func TestHouseStepDuringARiseIsCutWithoutOvershoot(t *testing.T) {
	margin, step, resp := coretest.Cfg.Control.ExportMarginW, coretest.Cfg.Control.StepW, coretest.Cfg.Control.ResponseTime
	level := func(w float64) float64 { return math.Max(coretest.Cfg.Load.FloorW, math.Floor(w/step)*step) }
	const houseSurplusW = 1800 // what the site exports with the load off, after the step
	trueLevel := level(houseSurplusW - margin)
	for _, lag := range []time.Duration{0, 7 * time.Second} {
		t.Run(fmt.Sprintf("load follows after %s", lag), func(t *testing.T) {
			l := coretest.Steady(t, coretest.Cfg)
			l.FollowLag = lag
			l.SurplusW = 3700
			l.Until(2*time.Minute, "")
			oldW, newW, raised := l.OldW, l.D.Command.W(), l.Now
			if newW <= oldW {
				t.Fatalf("setup: %+v, want a rise from %v W", l.D, oldW)
			}
			l.SurplusW = houseSurplusW
			d := l.Tick()
			if l.Now.Sub(raised) > resp {
				t.Fatalf("setup: the site measurement at +%s is not mid-change", l.Now.Sub(raised))
			}
			gridW := l.In.Site.Grid.Value
			floorW := math.Max(level(oldW-gridW-margin), level(newW-gridW-margin))
			if d.Binding != core.BindingImportCut || d.Command.W() < floorW {
				t.Fatalf("mid-change: %+v, want an import cut to no lower than %v W, the higher margin level", d, floorW)
			}
			reached := false
			for l.Now.Sub(raised) < 2*time.Minute {
				afterResp := l.Now.Add(5 * time.Second).After(l.LastChange.Add(resp))
				d := l.Tick()
				if d.Command.W() < trueLevel {
					t.Fatalf("at +%s: %+v, below the %v W margin level", l.Now.Sub(raised), d, trueLevel)
				}
				if afterResp && d.Command.W() != trueLevel {
					t.Fatalf("at +%s, the first site measurement after the response time: %+v, want %v W", l.Now.Sub(raised), d, trueLevel)
				}
				reached = reached || afterResp
			}
			if !reached {
				t.Fatalf("no site measurement after the response time of the last change")
			}
		})
	}
}

// REQ-IMPORT-CUT-001: a load that steadily draws less than its
// command, beyond the tolerance, measured either side of each site
// measurement with no change in progress, is counted at what it draws. When
// a house load brings import, the first site measurement that shows it cuts
// the load once, to the margin level of its measured draw, and the import is
// gone; no further cut follows, so no cycling house load is recognised.
// REQ-IMPORT-CUT-001.C2, REQ-IMPORT-CUT-001.C3
func TestSteadyUnderdrawIsCutOnceToTheMarginLevel(t *testing.T) {
	c := cycleCfg()
	margin, step := c.Control.ExportMarginW, c.Control.StepW
	l := coretest.NewLoop(t, c)
	l.SurplusW, l.CapW = 4500, 3000 // the load never draws more than 3000 W
	l.Run(5 * time.Minute)
	cmdW, drawW := l.D.Command.W(), l.Drawing()
	if !(cmdW-drawW > c.Control.ToleranceW) || l.Now.Sub(l.LastChange) <= c.Control.ResponseTime {
		t.Fatalf("setup: %+v drawing %v W, want a steady draw below the command beyond the %v W tolerance",
			l.D, drawW, c.Control.ToleranceW)
	}
	const houseSurplusW = 2500 // a house load brings 500 W of import at 3000 W
	l.SurplusW = houseSurplusW
	wantW := math.Floor((houseSurplusW-margin)/step) * step
	if d := l.Tick(); d.Command.W() != wantW || d.Binding != core.BindingImportCut {
		t.Fatalf("at the first measurement showing import: %+v, want a cut to the %v W margin level naming %s",
			d, wantW, core.BindingImportCut)
	}
	cut, n := l.Now, l.Changes
	for l.Now.Sub(cut) < 3*time.Minute {
		d := l.Tick()
		if d.Binding == core.BindingImportCut || d.Binding == core.BindingCycling || l.Changes != n {
			t.Fatalf("at +%s after the cut: %+v, want %v W held, no further cut and no cycling", l.Now.Sub(cut), d, wantW)
		}
		if gridW := l.In.Site.Grid.Value; gridW > -margin {
			t.Fatalf("at +%s after the cut: the site imports %v W, want the %v W margin exported", l.Now.Sub(cut), gridW, margin)
		}
	}
}

// REQ-IMPORT-CUT-001: the same steady underdraw with the load's
// meter reading 2 s before each grid reading, every 5 s: each site
// measurement is first seen awaiting the load's next reading, counted at its
// command, so the cut it prompts at first sight stops short of the margin
// level. The load's next reading is taken after that cut and at its command,
// so it may show only the cut: a load draws at most its command. It never
// narrows the count the cut was made on, so a cut never goes below the export
// margin, and the cut may take two steps: the import left after the first is
// counted afresh by the first site measurement after its response time, which
// cuts once more, to the margin level of the measured draw. No command is ever
// below that level, no import is left once the second cut takes effect, no
// further cut follows, and this single house step marks no cycling house load.
// REQ-IMPORT-CUT-001.C2, REQ-IMPORT-CUT-001.C3
func TestSteadyUnderdrawReadBeforeTheGridIsCutWithoutOvershoot(t *testing.T) {
	c := cycleCfg()
	margin, step, resp := c.Control.ExportMarginW, c.Control.StepW, c.Control.ResponseTime
	l := coretest.NewLoop(t, c)
	l.MeterLag = 2 * time.Second
	l.SurplusW, l.CapW = 4500, 3000 // the load never draws more than 3000 W
	l.Run(5 * time.Minute)
	cmdW, drawW := l.D.Command.W(), l.Drawing()
	if !(cmdW-drawW > c.Control.ToleranceW) || l.Now.Sub(l.LastChange) <= c.Control.ResponseTime {
		t.Fatalf("setup: %+v drawing %v W, want a steady draw below the command beyond the %v W tolerance",
			l.D, drawW, c.Control.ToleranceW)
	}
	const houseSurplusW = 2500 // a house load brings 500 W of import at 3000 W
	l.SurplusW = houseSurplusW
	wantW := math.Floor((houseSurplusW-margin)/step) * step
	d := l.Tick()
	if d.Binding != core.BindingImportCut || d.Command.W() >= cmdW || d.Command.W() < wantW {
		t.Fatalf("at the first measurement showing import: %+v, want a cut from %v W to no lower than the %v W margin level naming %s",
			d, cmdW, wantW, core.BindingImportCut)
	}
	first := l.Now
	for d.Command.W() != wantW {
		if !l.Now.After(first.Add(resp)) {
			if d = l.Tick(); d.Command.W() < wantW || d.Binding == core.BindingCycling {
				t.Fatalf("at +%s after the first cut: %+v, want no lower than the %v W margin level and no cycling",
					l.Now.Sub(first), d, wantW)
			}
			continue
		}
		t.Fatalf("at +%s, the first site measurement after the first cut's response time: %+v, want the cut completed to the %v W margin level naming %s",
			l.Now.Sub(first), d, wantW, core.BindingImportCut)
	}
	if !l.Now.After(first.Add(resp)) || d.Binding != core.BindingImportCut {
		t.Fatalf("at +%s after the first cut: %+v, want the cut to the %v W margin level made by the first site measurement after its %s response time, naming %s",
			l.Now.Sub(first), d, wantW, resp, core.BindingImportCut)
	}
	cut, n := l.Now, l.Changes
	for l.Now.Sub(cut) < 3*time.Minute {
		d := l.Tick()
		if d.Binding == core.BindingImportCut || d.Binding == core.BindingCycling || l.Changes != n {
			t.Fatalf("at +%s after the cut: %+v, want %v W held, no further cut and no cycling", l.Now.Sub(cut), d, wantW)
		}
		if gridW := l.In.Site.Grid.Value; gridW > -margin {
			t.Fatalf("at +%s after the cut: the site imports %v W, want the %v W margin exported", l.Now.Sub(cut), gridW, margin)
		}
	}
}

// REQ-FLOOR-HOLD-BOUND-001: the floor hold counts the import of every
// fresh site measurement, whether or not it is still evidence for a start or
// rise. With the grid meter reporting every 20 s, longer than the 12 s gap a
// run of evidence survives but well inside the 60 s freshness bound, the
// 400 W of import the hold leaves accrues on every tick, so the load is
// stopped at the 9.5 Wh bound, 90 s into the hold, as with a meter that
// reports every tick. REQ-IMPORT-CUT-001: the site window holds the
// load's draw for such a site measurement too.
// REQ-FLOOR-HOLD-BOUND-001.C1
func TestFloorHoldAccruesOnSiteMeasurementsPastTheGapBound(t *testing.T) {
	l, began := spell(t, floorCfg(), 0, 1000)
	l.GridEvery = 20 * time.Second
	if took := l.StopsAt(began, 5*time.Minute, ""); took != 90*time.Second {
		t.Fatalf("stopped %s into the hold, want 90 s: the import of every fresh site measurement accrues", took)
	}
}

// REQ-CAP-REDUCTION-001: the configured interval spaces reductions
// within one stretch above a cap only. With an interval of 2 min and a time
// of 30 s, the first reduction brings import back under the cap; 20 s later
// house load rises and import exceeds the cap again. That new stretch's
// first reduction comes the configured 30 s after its first measurement, not
// the interval after the last reduction.
// REQ-CAP-REDUCTION-001.C1
func TestCapTimeStartsAgainForANewStretch(t *testing.T) {
	c := coretest.Cfg
	c.Control.CapTime, c.Control.CapInterval = 30*time.Second, 2*time.Minute
	l, over := overCap(t, c, 250)
	l.Run(c.Control.CapTime)
	l.Run(20 * time.Second) // under the cap
	if l.D.Command.W() != 1700 || l.In.Site.Grid.Value >= 4000 {
		t.Fatalf("setup: %+v importing %v W at +%s", l.D, l.In.Site.Grid.Value, l.Now.Sub(over))
	}
	l.SurplusW -= 300                                  // at 1700 W, 250 W over again
	took := l.Until(5*time.Minute, "") - 5*time.Second // from the next tick's measurement, the first over the cap
	if took > c.Control.CapTime || l.D.Command.W() != 1400 || l.D.Binding != core.BindingImportCap {
		t.Fatalf("the new stretch's first reduction %s after it began: %+v, want 1400 W within %s naming %s",
			took, l.D, c.Control.CapTime, core.BindingImportCap)
	}
}

// DEC-HOLD-THROUGH-CYCLING-HOUSE-LOAD: a cut is recorded, and counted towards
// recognising a cycling house load, only where it sets the command. Where a
// cap reduction to off, or the stale-data hold at the floor, sets a lower
// command than the cut gives, no cut is left behind to count.
func TestCutThatDidNotSetTheCommandIsNotCounted(t *testing.T) {
	t.Run("a cap reduction sets a lower command", func(t *testing.T) {
		c := cycleCfg()
		c.ImportLimitW, c.Control.CapTime = 3000, 0
		l := coretest.NewLoop(t, c)
		l.AllowanceW, l.SurplusW = 2000, 4200
		l.Run(4 * time.Minute)
		if l.D.Command.W() != 4000 {
			t.Fatalf("setup: %+v", l.D)
		}
		l.SurplusW = -2500 // the cut gives 2000 W, the cap reduction off
		if d := l.Tick(); d.Command.W() != 0 || d.Binding != core.BindingImportCap {
			t.Fatalf("setup: %+v", d)
		}
		if s := l.St.Control; s.Similar != 0 || !s.CutAt.IsZero() || !s.CutFor.IsZero() {
			t.Fatalf("a cut overridden by the cap reduction was counted: %d similar, the last at %s for %s",
				s.Similar, s.CutAt, s.CutFor)
		}
	})
	t.Run("the stale-data hold sets a lower command", func(t *testing.T) {
		l := coretest.NewLoop(t, cycleCfg())
		l.SurplusW = 4200
		l.Run(4 * time.Minute)
		if l.D.Command.W() != 4000 {
			t.Fatalf("setup: %+v", l.D)
		}
		l.MeterOff = true // its last reading goes stale 30 s on
		l.Run(25 * time.Second)
		l.SurplusW = 3000 // 1000 W of import at 4000 W: the cut gives 2900 W, the stale hold the floor
		if d := l.Tick(); d.Command.W() != coretest.Cfg.Load.FloorW || d.Binding != core.BindingStale {
			t.Fatalf("setup: %+v", d)
		}
		if s := l.St.Control; s.Similar != 0 || !s.CutAt.IsZero() || !s.CutFor.IsZero() {
			t.Fatalf("a cut overridden by the stale hold was counted: %d similar, the last at %s for %s",
				s.Similar, s.CutAt, s.CutFor)
		}
	})
}

// ampsCfg is cfg for a load commanded in half-amp steps at 230 V: 115 W
// steps and a 1380 W (6 A) floor.
func ampsCfg() core.Config {
	c := coretest.Cfg
	c.Load.FloorW = 1380
	c.Control.StepW, c.Control.MaxW = 115, 7360
	return c
}

// REQ-IMPORT-CUT-001.C2: the recorded case, rebuilt. A load
// running at 19.5 A (4485 W) is cut to 14.5 A (3335 W) on import at T. Its
// own meter, read 5 s later, still shows 4485 W; the next site measurement,
// 10.8 s after the cut and past its 10 s response time, shows 1000 W of
// import with the load following the cut. The core cuts on that site
// measurement, to the 2185 W margin level of the load at its 3335 W command,
// rather than counting it at the 4485 W it read before the cut and waiting
// for its next reading. Read again on the next tick, with the load's next
// reading taken after the second cut, that site measurement keeps the
// capped count, and no further cut follows.
// REQ-IMPORT-CUT-001.C3: the earlier cut goes to the export
// margin and no further. A load that steadily draws 200 W above its command
// is counted at that excess, 3535 W, and cut to the 2415 W margin level of
// that draw, not deeper; a larger import cuts a running load to its floor,
// or to the level its guaranteed draw holds, never below.
// REQ-IMPORT-CUT-001
// REQ-IMPORT-CUT-001.C2, REQ-IMPORT-CUT-001.C3
func TestCutOnTheFirstSiteMeasurementAfterTheResponseTime(t *testing.T) {
	c := ampsCfg()
	sec := func(base time.Time, s float64) time.Time { return base.Add(time.Duration(s * float64(time.Second))) }
	for _, x := range []struct {
		name                      string
		excessW, surplusW, allowW float64
		wantW                     float64
	}{
		{"the recorded case", 0, 2335, 0, 2185},
		{"a load drawing 200 W above its command", 200, 2535, 0, 2415},
		{"to the floor, never below", 0, 335, 0, 1380},
		{"to the guaranteed draw's level, never below", 0, 335, 2000, 2070},
	} {
		t.Run(x.name, func(t *testing.T) {
			chk, st := running(t, 4485)
			in := coretest.Fresh(coretest.T0)
			tick := func(now time.Time) core.Decision {
				t.Helper()
				in.LastReport = now
				var d core.Decision
				d, st = chk.Decide(c, in, st, now)
				return d
			}
			now := coretest.T0
			for range 12 { // steady at 4485 W, 4700 W of surplus: no rise, no cut
				now = now.Add(5 * time.Second)
				in.Site.Grid, in.LoadDraw = coretest.R(4485+x.excessW-4700, now), coretest.R(4485+x.excessW, now)
				if d := tick(now); d.Command.W() != 4485 {
					t.Fatalf("setup at %s: %+v, want 4485 W held", now.Sub(coretest.T0), d)
				}
			}
			cutAt := now.Add(5 * time.Second)
			in.Site.Grid, in.LoadDraw = coretest.R(4485+x.excessW-3500, cutAt), coretest.R(4485+x.excessW, cutAt)
			if d := tick(cutAt); d.Command.W() != 3335 || d.Binding != core.BindingImportCut {
				t.Fatalf("setup, the first cut: %+v, want 3335 W naming %s", d, core.BindingImportCut)
			}
			in.LoadDraw = coretest.R(4485+x.excessW, sec(cutAt, 5)) // still its old draw
			if d := tick(sec(cutAt, 5)); d.Command.W() != 3335 {
				t.Fatalf("setup, 5 s after the cut: %+v, want 3335 W held", d)
			}
			siteAt := sec(cutAt, 10.8)
			in.Site.Grid, in.AllowanceW = coretest.R(3335+x.excessW-x.surplusW, siteAt), x.allowW
			d := tick(siteAt)
			if d.Command.W() != x.wantW || d.Binding != core.BindingImportCut {
				t.Fatalf("at the site measurement 10.8 s after the cut showing %v W of import: %+v, want %v W naming %s",
					in.Site.Grid.Value, d, x.wantW, core.BindingImportCut)
			}
			in.LoadDraw = coretest.R(3335+x.excessW, sec(cutAt, 15))
			if d := tick(sec(cutAt, 15)); d.Command.W() != x.wantW {
				t.Fatalf("on the next tick, the same site measurement read again: %+v, want %v W held", d, x.wantW)
			}
			if s, ok := st.Window.At(siteAt); !ok || s.Draw.HighW != 3335+x.excessW {
				t.Fatalf("the site measurement read again: %+v, ok %v; want the load counted at %v W", s, ok, 3335+x.excessW)
			}
		})
	}
}

// REQ-IMPORT-CUT-001.C2: two cuts in quick succession. A load
// running at 18 A (4140 W) is cut to 16 A (3680 W) on import at T; its own
// meter, read 5 s later during that cut, still shows 4140 W, and a site
// measurement taken with it shows more import, so it is cut again, to 15 A
// (3450 W). The next site measurement, 10.8 s after the first cut and so
// past its 10 s response time but inside the second's, shows 500 W of
// import. The reading taken during the first cut counts at no more than the
// highest command in force over the response time before the site
// measurement, 3680 W (with no usual excess), not at the 4140 W it showed,
// so the core cuts to the 2990 W margin level of the load at 3680 W rather
// than holding 3450 W on a count of 4140 W.
// REQ-IMPORT-CUT-001.C2
func TestCutCapsAReadingFromAnEarlierCutWhoseResponseTimeHasPassed(t *testing.T) {
	c := ampsCfg()
	sec := func(base time.Time, s float64) time.Time { return base.Add(time.Duration(s * float64(time.Second))) }
	chk, st := running(t, 4140)
	in := coretest.Fresh(coretest.T0)
	tick := func(now time.Time) core.Decision {
		t.Helper()
		in.LastReport = now
		var d core.Decision
		d, st = chk.Decide(c, in, st, now)
		return d
	}
	now := coretest.T0
	for range 12 { // steady at 4140 W, 4355 W of surplus: no rise, no cut
		now = now.Add(5 * time.Second)
		in.Site.Grid, in.LoadDraw = coretest.R(4140-4355, now), coretest.R(4140, now)
		if d := tick(now); d.Command.W() != 4140 {
			t.Fatalf("setup at %s: %+v, want 4140 W held", now.Sub(coretest.T0), d)
		}
	}
	cutAt := now.Add(5 * time.Second)
	in.Site.Grid, in.LoadDraw = coretest.R(4140-3850, cutAt), coretest.R(4140, cutAt)
	if d := tick(cutAt); d.Command.W() != 3680 || d.Binding != core.BindingImportCut {
		t.Fatalf("setup, the first cut: %+v, want 3680 W naming %s", d, core.BindingImportCut)
	}
	second := sec(cutAt, 5)
	in.Site.Grid, in.LoadDraw = coretest.R(4140-3600, second), coretest.R(4140, second) // still its old draw
	if d := tick(second); d.Command.W() != 3450 || d.Binding != core.BindingImportCut {
		t.Fatalf("setup, the second cut 5 s after the first: %+v, want 3450 W naming %s", d, core.BindingImportCut)
	}
	siteAt := sec(cutAt, 10.8)
	in.Site.Grid = coretest.R(500, siteAt)
	d := tick(siteAt)
	if s, ok := st.Window.At(siteAt); !ok || s.Draw.HighW != 3680 {
		t.Fatalf("the site measurement 10.8 s after the first cut: %+v, ok %v; want the load counted at 3680 W", s, ok)
	}
	if d.Command.W() != 2990 || d.Binding != core.BindingImportCut {
		t.Fatalf("at the site measurement 10.8 s after the first cut showing 500 W of import: %+v, want 2990 W naming %s",
			d, core.BindingImportCut)
	}
}

// REQ-NO-OVERSTATED-SURPLUS-001.C3, REQ-IMPORT-CUT-001.C2: an import-prompted
// cut goes ahead, at the tick the import first shows, whatever state the
// load's own draw reading is in: not a number, implausible in either
// direction, replayed, missing, received exactly the freshness bound ago (the
// bound is stale at that age) and one nanosecond inside it (fresh). Where the
// draw is uncertain the cut takes the load to its floor and is named the
// import cut; where it is fresh the cut goes to the level that leaves the
// margin exported. The near-miss, a balance showing no import, makes no cut
// whatever the state of the draw.
func TestImportCutGoesAheadOnAnUncertainOrStaleLoadDraw(t *testing.T) {
	bound := coretest.Cfg.Load.Draw.MaxAge
	floor := coretest.Cfg.Load.FloorW
	for _, c := range []struct {
		name  string
		draw  func(now time.Time) site.Reading // the load's draw reading at now
		fresh bool                             // whether the reading is fresh
	}{
		{"not a number", func(now time.Time) site.Reading { return coretest.R(math.NaN(), now) }, false},
		{"infinite", func(now time.Time) site.Reading { return coretest.R(math.Inf(1), now) }, false},
		{"implausibly high", func(now time.Time) site.Reading { return coretest.R(20000, now) }, false},
		{"implausibly low", func(now time.Time) site.Reading { return coretest.R(-100, now) }, false},
		{"replayed", func(now time.Time) site.Reading {
			r := coretest.R(4300, now)
			r.Replayed = true
			return r
		}, false},
		{"missing", func(time.Time) site.Reading { return site.Reading{} }, false},
		{"received exactly the freshness bound ago", func(now time.Time) site.Reading { return coretest.R(4300, now.Add(-bound)) }, false},
		{"received a nanosecond inside the bound", func(now time.Time) site.Reading { return coretest.R(4300, now.Add(-bound+time.Nanosecond)) }, true},
		{"received a nanosecond past the bound", func(now time.Time) site.Reading { return coretest.R(4300, now.Add(-bound-time.Nanosecond)) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			decide := func(surplusW float64) core.Decision {
				l := coretest.NewLoop(t, coretest.Cfg)
				l.SurplusW = 4500
				l.Run(4 * time.Minute)
				if l.D.Command.W() != 4300 {
					t.Fatalf("setup: %+v", l.D)
				}
				// The load's meter is silent from here; the grid meter shows
				// the balance for surplusW at the load's command.
				now := l.Now.Add(5 * time.Second)
				in := l.In
				in.Site.Grid = coretest.R(4300-surplusW, now)
				in.LoadDraw = c.draw(now)
				in.LastReport = now
				d, _ := l.C.Decide(l.Cfg, in, l.St, now)
				return d
			}
			// 900 W of import at 4300 W: the cut to the margin is below the
			// floor, so every state of the draw gives the floor, named the cut.
			if d := decide(500); d.Binding != core.BindingImportCut || d.Command.W() != floor {
				t.Errorf("with import: %+v, want the floor named %s", d, core.BindingImportCut)
			}
			// 1300 W of import: a fresh draw cuts to 2900 W, leaving the
			// margin; a draw that is not fresh never holds it higher than that.
			d := decide(3000)
			if c.fresh && (d.Binding != core.BindingImportCut || d.Command.W() != 2900) {
				t.Errorf("with 1300 W of import and a fresh draw: %+v, want 2900 W named %s", d, core.BindingImportCut)
			}
			if !c.fresh && d.Command.W() > 2900 {
				t.Errorf("with 1300 W of import and a draw not fresh: %+v, want the cut to go ahead, at most 2900 W", d)
			}
			// No import (200 W exported): no cut.
			// A fresh draw leaves the command held at 4300 W; a draw that is
			// not fresh may be met by other safety rules, never by this cut.
			if d := decide(4500); d.Binding == core.BindingImportCut || c.fresh && d.Command.W() != 4300 {
				t.Errorf("with no import: %+v, want no cut, and a fresh draw's command held at 4300 W", d)
			}
		})
	}
}
