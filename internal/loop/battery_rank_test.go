package loop_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/simsite"
)

// batterySite is the fixture's site with a battery declared beside the grid.
var batterySite = strings.Replace(fixture, "ocpp:\n", `  battery:
    power:
      topic: meter/battery
      unit: W
      freshness: 50s
      plausible: {min_w: -10000, max_w: 10000}
    state_of_charge:
      topic: meter/battery_soc
      unit: percent
      freshness: 5m
      plausible: {min_pct: 0, max_pct: 100}
ocpp:
`, 1)

// ranked is the battery's entry in the priority list, below its 80 % threshold
// (its state of charge is unknown on the simulated site, which is below).
const threshold = "          threshold:\n            - state_of_charge: 80\n"
const groupThreshold = "            threshold:\n              - state_of_charge: 80\n"

// newBatteryPair is the car and the van with the battery, which charges from
// what the site would export, up to 3 kW.
func newBatteryPair(t *testing.T, demands, forced, priority string) *pair {
	t.Helper()
	p := newPairOn(t, batterySite+van, demands, forced, priority)
	p.site.SetBatteryFollowing(3000, 3000)
	return p
}

// SOL-MULTI-LOAD-BATTERY-RANK.C1, REQ-BATTERY-PRIORITY-001.C5: sharing a rank,
// the battery below its threshold keeps its weighted share of the rank's spare
// surplus: the load takes no more than its share, where with no threshold on
// the battery's entry (it claims nothing) the same load takes the battery's
// charging too.
func TestBatterySharingARankKeepsItsWeightedShare(t *testing.T) {
	demands := daytime("car solar", "car")
	run := func(thresholdLine string) float64 {
		p := newBatteryPair(t, demands, "",
			"    - group:\n        - {load: car, demand: car solar, weight: 1}\n        - battery:\n            weight: 1\n"+thresholdLine)
		p.site.SetHouse(simsite.Constant(500))
		p.site.SetSolar(simsite.Constant(8500)) // 8000 W of spare surplus, 3000 W of it charging the battery
		p.run(30 * time.Minute)
		return p.car.Report().Draw.Value
	}
	const share, step = 4000, 230 // half of the spare surplus, one step of the load
	if w := run(groupThreshold); w < 1380 || w > share+step {
		t.Errorf("with the battery below its threshold the car draws %v W, want it running and no more than its %v W share", w, share)
	}
	if w := run(""); w <= share+step {
		t.Errorf("with no threshold on the battery's entry the car draws %v W, want more than the share, the battery's charging included", w)
	}
}

// SOL-MULTI-LOAD-BATTERY-RANK.C1, REQ-BATTERY-PRIORITY-001.C1: a demand ranked
// below the battery is not raised into the power the battery is charging from
// while it is below its threshold, and one ranked above it is.
func TestBatteryBelowItsThresholdIsNotRaided(t *testing.T) {
	demands := daytime("car solar", "car")
	run := func(priority string) float64 {
		p := newBatteryPair(t, demands, "", priority)
		p.site.SetHouse(simsite.Constant(500))
		p.site.SetSolar(simsite.Constant(5500)) // 5000 W of surplus, 3000 W of it charging the battery
		p.run(30 * time.Minute)
		return p.car.Report().Draw.Value
	}
	below := run("    - battery:\n" + threshold + "    - {load: car, demand: car solar}\n")
	above := run("    - {load: car, demand: car solar}\n    - battery:\n" + threshold)
	if below > 2000+230 {
		t.Errorf("ranked below the battery the car draws %v W, want no more than the 2000 W the battery leaves", below)
	}
	if above <= 2000+230 {
		t.Errorf("ranked above the battery the car draws %v W, want the battery's charging as well", above)
	}
}

// SOL-MULTI-LOAD-BATTERY-RANK.C2, REQ-BATTERY-DRAW-001.C1, REQ-BATTERY-DRAW-001.C3:
// while the battery discharges, a demand kept off it draws only surplus,
// of which there is none, so its load is not started; the same demand that may
// draw from the battery is, and a scheduled forced run is whatever the
// setting.
func TestKeptOffDemandIsNotStartedWhileTheBatteryDischarges(t *testing.T) {
	min := func(fromBattery string) string {
		return daytime("car min", "car") + "      minimum_power_w: 1380\n      from_battery: " + fromBattery + "\n"
	}
	run := func(demands, forced string) *pair {
		prio := "    - {load: car, demand: car min}\n"
		if forced != "" {
			prio += "    - {load: van, demand: free power}\n"
		}
		p := newPairOn(t, batterySite+van, demands, forced, prio)
		p.site.SetHouse(simsite.Constant(600))
		p.site.SetBattery(simsite.Constant(600)) // covering the house load
		p.run(15 * time.Minute)
		return p
	}
	if p := run(min("false"), ""); !p.firstOn("car").IsZero() {
		t.Errorf("a demand kept off the battery was started at %s while it discharged", p.firstOn("car"))
	}
	if p := run(min("true"), ""); p.firstOn("car").IsZero() {
		t.Error("a demand that may draw from the battery was never started")
	}
	forced := "  forced_runs:\n    - name: free power\n      load: van\n      days: [mon]\n      from: \"09:00\"\n      until: \"17:00\"\n      power_w: 3000\n"
	if p := run(min("false"), forced); p.firstOn("van").IsZero() {
		t.Error("a scheduled forced run was held off by the discharging battery")
	}
}

// shareRun runs the car sharing a rank with the battery (weights carW and
// batW, the battery's threshold at 80 %, its state of charge soc where
// positive) over 8000 W of spare surplus, 3000 W of it charging the battery,
// and gives what the car draws.
func shareRun(t *testing.T, carW, batW int, soc float64) float64 {
	t.Helper()
	p := newBatteryPair(t, daytime("car solar", "car"), "",
		"    - group:\n        - {load: car, demand: car solar, weight: "+itoa(carW)+"}\n        - battery:\n            weight: "+itoa(batW)+"\n"+groupThreshold)
	if soc > 0 {
		p.site.SetSoC(soc)
	}
	p.site.SetHouse(simsite.Constant(500))
	p.site.SetSolar(simsite.Constant(8500))
	p.run(30 * time.Minute)
	return p.car.Report().Draw.Value
}

func itoa(n int) string { return strconv.Itoa(n) }

// SOL-MULTI-LOAD-BATTERY-RANK.C1, REQ-BATTERY-PRIORITY-001.C5: sharing a rank
// below its threshold the battery keeps the share its weight gives it, not an
// equal one: a battery of weight 2 against the load's 1 leaves the load a
// third of the spare surplus, and a load of weight 2 against the battery's 1
// two thirds, so the unequal weights change what the load takes.
func TestBatterySharingARankHonoursUnequalWeights(t *testing.T) {
	const spare, step = 8000, 230
	heavyBattery := shareRun(t, 1, 2, 0) // the load's share: a third
	equal := shareRun(t, 1, 1, 0)        // half
	heavyLoad := shareRun(t, 2, 1, 0)    // two thirds
	if heavyBattery < 1380 || heavyBattery > spare/3+step {
		t.Errorf("battery of weight 2: the car draws %v W, want it running and no more than its third, %v W", heavyBattery, spare/3)
	}
	if equal > spare/2+step {
		t.Errorf("equal weights: the car draws %v W, want no more than half, %v W", equal, spare/2)
	}
	if heavyLoad > spare*2/3+step {
		t.Errorf("load of weight 2: the car draws %v W, want no more than two thirds, %v W", heavyLoad, spare*2/3)
	}
	if !(heavyBattery < equal && equal < heavyLoad) {
		t.Errorf("the car draws %v, %v and %v W for the battery's weight 2, equal and the load's weight 2, want it rising with its weight", heavyBattery, equal, heavyLoad)
	}
}

// SOL-MULTI-LOAD-BATTERY-RANK.C1, REQ-BATTERY-PRIORITY-001.C3, .C5: on the
// sharing path the battery keeps its share while its state of charge is below
// the threshold or unknown, and claims nothing from exactly the threshold.
func TestBatterySharingARankStopsClaimingAtItsThreshold(t *testing.T) {
	const share, step = 4000, 230
	for _, c := range []struct {
		name string
		soc  float64 // zero: never reported
		keep bool    // the battery keeps its share
	}{
		{"just below the threshold", 79.9, true},
		{"state of charge unknown", 0, true},
		{"exactly at the threshold", 80, false},
		{"above the threshold", 90, false},
	} {
		w := shareRun(t, 1, 1, c.soc)
		if c.keep && w > share+step {
			t.Errorf("%s: the car draws %v W, want no more than its %v W share", c.name, w, share)
		}
		if !c.keep && w <= share+step {
			t.Errorf("%s: the car draws %v W, want more than its share, the battery claiming nothing", c.name, w)
		}
	}
}

// SOL-MULTI-LOAD-BATTERY-RANK.C1, REQ-BATTERY-SURPLUS-001.C1, OBL-SAFETY-001:
// a battery whose power reading goes silent is not counted as charging, and
// the site's measurements are not fresh without it, so a load is not raised
// into a charging that cannot be seen: the car is started while the reading
// arrives and not while it is silent.
func TestStaleBatteryPowerReadingStartsNoLoad(t *testing.T) {
	run := func(faults []simsite.MeterFault) *pair {
		p := newBatteryPair(t, daytime("car solar", "car"), "", "    - {load: car, demand: car solar}\n    - battery:\n"+threshold)
		p.site.SetHouse(simsite.Constant(500))
		p.site.SetSolar(simsite.Constant(5500))
		p.site.SetMeterFaults(faults)
		p.run(15 * time.Minute)
		return p
	}
	if p := run(nil); p.firstOn("car").IsZero() {
		t.Fatal("setup: with the battery's reading fresh the car was never started")
	}
	silent := []simsite.MeterFault{{Kind: simsite.FaultSilent, From: t0.Add(-time.Hour), To: t0.Add(time.Hour), Target: simsite.TargetBattery}}
	if p := run(silent); !p.firstOn("car").IsZero() {
		t.Errorf("the car was started at %s while the battery's power reading was silent", p.firstOn("car"))
	}
}
