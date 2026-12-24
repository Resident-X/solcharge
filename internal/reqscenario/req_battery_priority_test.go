package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// The battery keeps its place in the standing policy's priority list, above
// the load's demands, and with it the power it is charging from while its
// state of charge is below the threshold on its entry, and below it while that
// state of charge is unknown (REQ-BATTERY-PRIORITY-001). The battery here is run
// by its own controller: it charges from what the site would otherwise export,
// up to batteryChargeW, so a load that draws more leaves it less.

const (
	// batteryThresholdPct is the threshold the scenarios give the battery's
	// entry; every comparison reads it back from the rig's parameters.
	batteryThresholdPct = 80
	batteryChargeW      = 3000.0
	// socStep is one step of state of charge, in percent, the reading's
	// precision in the scenarios.
	socStep = 0.1
	// siteSurplusW is the surplus the site would have with the load off.
	siteSurplusW = 5000.0
)

// rankedBelowBattery is a rig whose battery has its own entry above the
// load's demand, with the threshold, a battery charging at batteryChargeW at
// most and the state of charge soc, run for d on surplusW of surplus. A demand
// ranked below the battery is the load's only standing demand, w.
func rankedBelowBattery(t *testing.T, w rs.Window, soc, surplusW float64, d time.Duration) *rs.Rig {
	t.Helper()
	r := rs.New(t, rs.Setup{Battery: true, BatteryThresholdPct: batteryThresholdPct, StandingDemands: []rs.Window{w}})
	r.BatteryYields(batteryChargeW, 0)
	r.SetSoC(soc)
	r.SetSurplus(surplusW)
	r.Run(d)
	return r
}

// heldLevelW is the most a load ranked below a battery that keeps its charging
// may take of the site's surplus: what the battery leaves, to within one step.
func heldLevelW(p rs.Params) float64 { return siteSurplusW - batteryChargeW + p.StepW }

// REQ-BATTERY-PRIORITY-001.C1: below its threshold the battery is not raided: a
// demand ranked below it is not raised into the power the battery is charging
// from. At a state of charge one step below the threshold the load takes what the
// battery leaves (positive and boundary) and at the threshold it takes the
// charging too (near-miss); an urgent deadline demand is offered the charging at
// that state of charge, where the same demand one tick before urgency is not.
func TestABatteryBelowItsThresholdIsNotRaided(t *testing.T) {
	t.Parallel()
	p := rs.New(t, rs.Setup{Battery: true, BatteryThresholdPct: batteryThresholdPct, StandingDemands: []rs.Window{surplusOnly()}}).Params()
	below := p.BatteryThresholdPct - socStep
	t.Run("positive one step below the threshold", func(t *testing.T) {
		r := rankedBelowBattery(t, surplusOnly(), below, siteSurplusW, 15*time.Minute)
		if lvl := r.LevelW(); lvl < p.FloorW || lvl > heldLevelW(p) {
			t.Errorf("a demand ranked below a battery at %v%% (threshold %v%%) was commanded %v W, want it running and no more than the %v W the battery leaves", below, p.BatteryThresholdPct, lvl, heldLevelW(p))
		}
	})
	t.Run("near-miss at the threshold", func(t *testing.T) {
		r := rankedBelowBattery(t, surplusOnly(), p.BatteryThresholdPct, siteSurplusW, 15*time.Minute)
		if lvl := r.LevelW(); lvl <= heldLevelW(p) {
			t.Errorf("a demand ranked below a battery at its threshold %v%% was commanded %v W, want more than %v W, the battery's charging included", p.BatteryThresholdPct, lvl, heldLevelW(p))
		}
	})
	t.Run("urgent deadline demand", func(t *testing.T) {
		urgent := keptOffDeadline()
		urgent.KeptOffBattery = false
		// the latest start, from a control run on a site without a battery whose
		// surplus is what the battery leaves
		ctl := urgent
		cr := rs.New(t, rs.Setup{Zone: "UTC", Start: keptOffWindowStart, MeterEvery: keptOffTick, StandingDemands: []rs.Window{ctl}})
		cr.SetSurplus(siteSurplusW - batteryChargeW)
		var latest time.Duration
		for latest == 0 && keptOffWindowStart.Add(cr.Elapsed()).Before(keptOffDeadlineAt) {
			cr.Run(keptOffTick)
			if cr.LevelW() > heldLevelW(p) {
				latest = cr.Elapsed()
			}
		}
		if latest == 0 {
			t.Fatal("the control run never became urgent before its deadline")
		}
		r := rs.New(t, rs.Setup{Battery: true, BatteryThresholdPct: batteryThresholdPct, Zone: "UTC", Start: keptOffWindowStart, MeterEvery: keptOffTick, StandingDemands: []rs.Window{urgent}})
		r.BatteryYields(batteryChargeW, 0)
		r.SetSoC(below)
		r.SetSurplus(siteSurplusW)
		r.Run(latest - keptOffTick)
		if lvl := r.LevelW(); lvl > heldLevelW(p) {
			t.Errorf("a deadline demand one tick before urgency at %v%% was commanded %v W, want no more than %v W, the battery's charging not offered", below, lvl, heldLevelW(p))
		}
		r.Run(keptOffTick)
		if lvl := r.LevelW(); lvl <= heldLevelW(p) {
			t.Errorf("an urgent deadline demand at %v%% was commanded %v W, want more than %v W, the battery's charging offered", below, lvl, heldLevelW(p))
		}
	})
}

// REQ-BATTERY-PRIORITY-001.C2: at or above its threshold the battery's charging
// is free for loads. The load ranked below it takes the charging at the
// threshold (boundary) and above it (positive), and does not one step of state
// of charge below it (near-miss).
func TestAboveItsThresholdTheBatterysChargingIsOfferedToLoads(t *testing.T) {
	p := rs.New(t, rs.Setup{Battery: true, BatteryThresholdPct: batteryThresholdPct, StandingDemands: []rs.Window{surplusOnly()}}).Params()
	for _, c := range []struct {
		name  string
		soc   float64
		takes bool
	}{
		{"positive above the threshold", p.BatteryThresholdPct + 10, true},
		{"boundary at the threshold", p.BatteryThresholdPct, true},
		{"near-miss one step below the threshold", p.BatteryThresholdPct - socStep, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rankedBelowBattery(t, surplusOnly(), c.soc, siteSurplusW, 15*time.Minute)
			if took := r.LevelW() > heldLevelW(p); took != c.takes {
				t.Errorf("a demand ranked below a battery at %v%% (threshold %v%%) was commanded %v W, took the battery's charging=%v, want %v (held level %v W)", c.soc, p.BatteryThresholdPct, r.LevelW(), took, c.takes, heldLevelW(p))
			}
		})
	}
}

// REQ-BATTERY-PRIORITY-001.C3: an unknown state of charge leaves the battery
// its surplus: it is treated as below the threshold, so a load is not raised
// into the battery's charging. With the reading above the threshold a load
// settled below the charging rises into it when more surplus comes (positive).
// When only that reading goes silent, a rise that lands one meter interval
// inside the reading's freshness bound still takes the charging (near-miss) and
// one that lands at the bound, where a reading as old as the bound is stale,
// does not (boundary), nor one after it. A reading above the highest plausible
// state of charge counts as unknown and one at that highest value does not.
func TestAnUnknownStateOfChargeIsBelowTheThreshold(t *testing.T) {
	t.Parallel()
	p := rs.New(t, rs.Setup{Battery: true, BatteryThresholdPct: batteryThresholdPct, StandingDemands: []rs.Window{surplusOnly()}}).Params()
	// settled is a load that has taken what the battery leaves with the state of
	// charge above the threshold, before more surplus comes.
	settled := func(t *testing.T) *rs.Rig {
		return rankedBelowBattery(t, surplusOnly(), p.BatteryThresholdPct+10, siteSurplusW-batteryChargeW, 10*time.Minute)
	}
	// stepAfter silences the state of charge, lets it age by age, brings the
	// extra surplus and runs for d.
	stepAfter := func(t *testing.T, age, d time.Duration) *rs.Rig {
		r := settled(t)
		r.SilenceSoC(true)
		r.Run(age)
		r.SetSurplus(siteSurplusW)
		r.Run(d)
		return r
	}
	// delay is how long after the extra surplus comes a rise lands with the
	// reading fresh, in meter intervals; the load stays held when none does.
	var delay time.Duration
	r0 := settled(t)
	r0.SetSurplus(siteSurplusW)
	for delay < 10*time.Minute && r0.LevelW() <= heldLevelW(p) {
		r0.Run(every)
		delay += every
	}
	t.Run("positive the reading above the threshold", func(t *testing.T) {
		if r0.LevelW() <= heldLevelW(p) {
			t.Fatalf("with the state of charge above the threshold the load was commanded %v W after the extra surplus, want more than %v W", r0.LevelW(), heldLevelW(p))
		}
	})
	if delay >= p.SoCFreshness {
		t.Fatalf("setup: a rise lands %v after the extra surplus, want it inside the %v freshness bound so a reading can age through it", delay, p.SoCFreshness)
	}
	after := delay + 3*time.Minute
	t.Run("near-miss a rise landing one interval inside the freshness bound", func(t *testing.T) {
		age := p.SoCFreshness - delay - every
		if r := stepAfter(t, age, delay); r.LevelW() <= heldLevelW(p) {
			t.Errorf("a rise landing when the state of charge was %v old, inside its freshness bound %v, left the load at %v W, want the charging taken", p.SoCFreshness-every, p.SoCFreshness, r.LevelW())
		}
	})
	t.Run("boundary a rise landing at the freshness bound", func(t *testing.T) {
		age := p.SoCFreshness - delay
		if r := stepAfter(t, age, after); r.LevelW() > heldLevelW(p) {
			t.Errorf("a rise landing when the state of charge was as old as its freshness bound %v left the load at %v W, want no more than %v W, the battery's charging kept", p.SoCFreshness, r.LevelW(), heldLevelW(p))
		}
	})
	t.Run("positive after the freshness bound", func(t *testing.T) {
		if r := stepAfter(t, p.SoCFreshness+time.Minute, after); r.LevelW() > heldLevelW(p) {
			t.Errorf("with the state of charge long past its freshness bound the load was commanded %v W, want no more than %v W", r.LevelW(), heldLevelW(p))
		}
	})
	t.Run("positive out of range", func(t *testing.T) {
		r := rankedBelowBattery(t, surplusOnly(), p.SoCMaxPct+socStep, siteSurplusW, 15*time.Minute)
		if r.LevelW() > heldLevelW(p) {
			t.Errorf("a state of charge of %v%%, above the plausible %v%%, left the load at %v W, want no more than %v W", p.SoCMaxPct+socStep, p.SoCMaxPct, r.LevelW(), heldLevelW(p))
		}
	})
	t.Run("positive a state of charge never reported", func(t *testing.T) {
		// the same rig as rankedBelowBattery without SetSoC: no reading ever arrives
		r := rs.New(t, rs.Setup{Battery: true, BatteryThresholdPct: batteryThresholdPct, StandingDemands: []rs.Window{surplusOnly()}})
		r.BatteryYields(batteryChargeW, 0)
		r.SetSurplus(siteSurplusW)
		r.Run(15 * time.Minute)
		if lvl := r.LevelW(); lvl > heldLevelW(p) {
			t.Errorf("a state of charge never reported left the load at %v W, want no more than %v W, the battery's charging kept", lvl, heldLevelW(p))
		}
		// the control: the same site with the state of charge reported at the threshold
		c := rankedBelowBattery(t, surplusOnly(), p.BatteryThresholdPct, siteSurplusW, 15*time.Minute)
		if lvl := c.LevelW(); lvl <= heldLevelW(p) {
			t.Errorf("control: a state of charge reported at the threshold %v%% left the load at %v W, want more than %v W", p.BatteryThresholdPct, lvl, heldLevelW(p))
		}
	})
	t.Run("boundary the highest plausible", func(t *testing.T) {
		r := rankedBelowBattery(t, surplusOnly(), p.SoCMaxPct, siteSurplusW, 15*time.Minute)
		if r.LevelW() <= heldLevelW(p) {
			t.Errorf("a state of charge of %v%%, the highest plausible, left the load at %v W, want more than %v W", p.SoCMaxPct, r.LevelW(), heldLevelW(p))
		}
	})
}

// REQ-BATTERY-PRIORITY-001.C4: a guaranteed draw is fed from the battery's
// charging like any surplus, at any state of charge. A load with a minimum-power
// allowance ranked below the battery, below its threshold, runs at its floor
// with the grid import within one allocation step of zero while a surplus-only
// load beside it is held to its share, none (positive); the same load with the
// battery not charging shows its draw as grid import (near-miss); and at the
// threshold and above it the load still runs with no import (boundary).
func TestAGuaranteedDrawIsFedFromTheBatterysCharging(t *testing.T) {
	p := rs.New(t, rs.Setup{Battery: true, BatteryThresholdPct: batteryThresholdPct, StandingDemands: []rs.Window{surplusOnly()}}).Params()
	// the surplus the battery's charging and the load's floor together take, and
	// no more: a second load takes none of it while the battery keeps its share
	surplus := batteryChargeW + p.FloorW - 1
	allowance := allowanceAllDay(p.FloorW, 0)
	run := func(t *testing.T, soc, chargeW, surplusW float64) *rs.Rig {
		r := rs.New(t, rs.Setup{Battery: true, BatteryThresholdPct: batteryThresholdPct, SecondLoad: true,
			StandingDemands: []rs.Window{allowance}, SecondDemands: []rs.Window{surplusOnly()}})
		r.BatteryYields(chargeW, 0)
		r.SetSoC(soc)
		r.SetSurplus(surplusW)
		r.Run(15 * time.Minute)
		return r
	}
	t.Run("positive below the threshold", func(t *testing.T) {
		r := run(t, p.BatteryThresholdPct-socStep, batteryChargeW, surplus)
		if lvl := r.LevelW(); lvl < p.FloorW || lvl > p.FloorW+p.StepW {
			t.Errorf("a load with an allowance ranked below a charging battery below its threshold was commanded %v W, want its floor %v W", lvl, p.FloorW)
		}
		if imp := r.Accounts().SiteImportW; imp > p.StepW {
			t.Errorf("the grid import was %v W, want within one step %v W of zero: the floor fed from the battery's charging", imp, p.StepW)
		}
		if lvl := r.Second().LevelW(); lvl != 0 {
			t.Errorf("the surplus-only load beside it was commanded %v W, want it held to its share, none", lvl)
		}
	})
	t.Run("near-miss the battery not charging", func(t *testing.T) {
		r := run(t, p.BatteryThresholdPct-socStep, 0, p.FloorW/2)
		if lvl := r.LevelW(); lvl < p.FloorW {
			t.Fatalf("setup: the load was commanded %v W, want its floor %v W", lvl, p.FloorW)
		}
		if imp := r.Accounts().SiteImportW; imp <= p.StepW {
			t.Errorf("the grid import was %v W with the battery not charging, want the load's draw above surplus shown as import beyond %v W", imp, p.StepW)
		}
	})
	for _, c := range []struct {
		name string
		soc  float64
	}{{"boundary at the threshold", p.BatteryThresholdPct}, {"boundary above the threshold", p.BatteryThresholdPct + 10}} {
		t.Run(c.name, func(t *testing.T) {
			r := run(t, c.soc, batteryChargeW, surplus)
			if lvl := r.LevelW(); lvl < p.FloorW {
				t.Errorf("at %v%% the load with an allowance was commanded %v W, want at least its floor %v W", c.soc, lvl, p.FloorW)
			}
			if imp := r.Accounts().SiteImportW; imp > p.StepW {
				t.Errorf("at %v%% the grid import was %v W, want within one step %v W of zero", c.soc, imp, p.StepW)
			}
		})
	}
}
