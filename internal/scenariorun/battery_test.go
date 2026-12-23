package scenariorun_test

import (
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/scenario"
	"github.com/Resident-X/solcharge/internal/scenariorun"
)

const batteryTol = 1e-6 // watt-hours

// batteryClasses are the generated classes whose site has a battery of any
// kind.
func batteryClasses() []scenario.Class {
	var out []scenario.Class
	for _, c := range scenario.Classes() {
		if c.Battery != scenario.NoBattery {
			out = append(out, c)
		}
	}
	return out
}

// cleanReading is a reading the ledger can rely on: stamped by its source,
// not late and plausible, so the ledger is bound to count it.
func cleanReading(r site.Reading) bool {
	return r.SourceAvailable && r.Received.Sub(r.SourceTime) <= 0 && math.Abs(r.Value) < 20000
}

// playBattery plays a battery scenario's window and judges the ledger at each
// decision interval, returning the day's result, the battery-covered energy
// the loads were charged with, and how many intervals were held to the
// independent bound below.
func playBattery(t *testing.T, id string, from, to time.Duration) (scenariorun.Result, float64, int) {
	t.Helper()
	sc, err := scenario.Generate(id)
	if err != nil {
		t.Fatal(err)
	}
	if sc.BatteryKind == scenario.NoBattery {
		t.Fatalf("%s: not a battery scenario", id)
	}
	var covered float64
	var bounded int
	var pg, pb site.Reading // the previous delivery's grid and battery readings
	r, err := scenariorun.RunWindowObserved(sc, from, to, nil, func(before, after core.Ledger, grid, battery site.Reading) {
		defer func() { pg, pb = grid, battery }()
		// Both deliveries clean, so the ledger was bound to count their readings.
		clean := cleanReading(pg) && cleanReading(pb) && cleanReading(grid) && cleanReading(battery)
		// The battery's discharge and the grid's import across the interval, from
		// the meter's readings and not the ledger's own derivation: the least the
		// battery supplied and the most the grid did, over either end of it.
		bMin := math.Max(0, math.Min(pb.Value, battery.Value))
		iMax := math.Max(0, math.Max(pg.Value, grid.Value))
		for n, a := range after.Loads {
			b := before.Loads[n]
			dSolar := a.Total.SolarWh - b.Total.SolarWh
			dImport := (a.Total.IntendedWh + a.Total.UnintendedWh) - (b.Total.IntendedWh + b.Total.UnintendedWh)
			dEnergy := a.Total.Sum() - b.Total.Sum()
			dBattery := a.BatteryImportWh.Total - b.BatteryImportWh.Total
			covered += dBattery
			// REQ-BATTERY-ACCOUNTING-001.C1: the solar counted never exceeds the
			// draw less the part of the import the battery's discharge supplied,
			// and the battery's part is inside the import, never inside solar.
			if dSolar < -batteryTol || dBattery < -batteryTol {
				t.Fatalf("%s %s at %s: solar %+.6f Wh or battery cover %+.6f Wh went down", id, n, after.At, dSolar, dBattery)
			}
			if dSolar+dBattery > dEnergy+batteryTol {
				t.Fatalf("%s %s at %s: solar %.6f Wh and battery cover %.6f Wh exceed the draw %.6f Wh", id, n, after.At, dSolar, dBattery, dEnergy)
			}
			if dBattery > dImport+batteryTol {
				t.Fatalf("%s %s at %s: battery cover %.6f Wh exceeds the import %.6f Wh it is a part of", id, n, after.At, dBattery, dImport)
			}
			// The checks above hold of any split the ledger makes, so they cannot
			// see a battery that stopped counting as import. This bound can: of
			// the import a load was charged, the battery supplied at least its
			// least share of the site's supply over the interval.
			if clean && bMin > 0 && dImport > batteryTol {
				bounded++
				if floor := dImport * bMin / (iMax + bMin); dBattery < floor-batteryTol {
					t.Fatalf("%s %s at %s: battery cover %.6f Wh is under the %.6f Wh its %.0f W discharge supplied of the %.6f Wh import (grid at most %.0f W)",
						id, n, after.At, dBattery, floor, bMin, dImport, iMax)
				}
			}
		}
	})
	if err != nil {
		t.Fatalf("%s: %v", id, err)
	}
	return r, covered, bounded
}

// batteryReportedPerLoad checks the ledger a battery scenario left: each
// load's battery cover is reported for today and in total, the loads' figures
// sum to the site's, and attributed import matches the site's.
func batteryReportedPerLoad(t *testing.T, id string, l core.Ledger) {
	t.Helper()
	var today, total, imp float64
	for n, ld := range l.Loads {
		b := ld.BatteryImportWh
		if b.Today < -batteryTol || b.Today > b.Total+batteryTol {
			t.Errorf("%s %s: battery cover today %.6f Wh is not within its total %.6f Wh", id, n, b.Today, b.Total)
		}
		if b.Total > ld.Total.IntendedWh+ld.Total.UnintendedWh+batteryTol {
			t.Errorf("%s %s: battery cover %.6f Wh exceeds its import %.6f Wh", id, n, b.Total, ld.Total.IntendedWh+ld.Total.UnintendedWh)
		}
		today += b.Today
		total += b.Total
		imp += ld.Total.IntendedWh + ld.Total.UnintendedWh
	}
	if math.Abs(total-l.Site.BatteryImportWh.Total) > batteryTol || math.Abs(today-l.Site.BatteryImportWh.Today) > batteryTol {
		t.Errorf("%s: the loads' battery cover %.6f/%.6f Wh (total/today) is not the site's %.6f/%.6f Wh", id, total, today,
			l.Site.BatteryImportWh.Total, l.Site.BatteryImportWh.Today)
	}
	if math.Abs(imp-(l.Site.Total.IntendedWh+l.Site.Total.UnintendedWh)) > batteryTol {
		t.Errorf("%s: the loads' attributed import %.6f Wh is not the site's %.6f Wh", id, imp, l.Site.Total.IntendedWh+l.Site.Total.UnintendedWh)
	}
}

// REQ-BATTERY-ACCOUNTING-001.C1, .C2, DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED:
// over a morning window of battery scenarios the solar counted never includes
// battery cover at any decision interval, and the cover is reported per load.
// The battery covers some import in at least one of them, so the checks are
// not idle.
func TestBatteryCoverIsNeverSolarAndReportedPerLoad(t *testing.T) {
	var covered float64
	var bounded int
	for _, c := range batteryClasses()[:2] {
		for seed := 1; seed <= 1; seed++ {
			id := c.Name + "/" + strconv.Itoa(seed)
			r, cov, n := playBattery(t, id, 9*time.Hour, 11*time.Hour)
			batteryReportedPerLoad(t, id, r.Ledger)
			covered += cov
			bounded += n
		}
	}
	if covered <= 0 {
		t.Error("the battery covered none of the loads' import in any scenario played")
	}
	if bounded == 0 {
		t.Error("no interval was held to the independent discharge bound")
	}
}

// REQ-BATTERY-ACCOUNTING-001.C2: a site without a battery reports no battery
// cover for any load.
func TestNoBatteryNoCover(t *testing.T) {
	r := play(t, "clear-summer/1")
	if sc, _ := scenario.Generate("clear-summer/1"); sc.BatteryDischargeW != 0 {
		t.Fatal("the control scenario has a battery")
	}
	if r.Ledger.Site.BatteryImportWh.Total != 0 {
		t.Errorf("the site reports %.6f Wh of battery cover with no battery", r.Ledger.Site.BatteryImportWh.Total)
	}
}

// REQ-BATTERY-ACCOUNTING-001.C1, .C2: the whole-day set, every battery class
// at several seeds. It is slow, so it runs in the daily full run and on
// demand, not in the fast suite.
func TestBatteryCoverEveryClassWholeDay(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: every battery class at several seeds, a whole day each in virtual time; runs in the daily full run and on demand")
	}
	t.Parallel()
	var covered float64
	var bounded int
	for _, c := range batteryClasses() {
		for seed := 1; seed <= 3; seed++ {
			id := c.Name + "/" + strconv.Itoa(seed)
			r, cov, n := playBattery(t, id, 0, scenariorun.Day)
			batteryReportedPerLoad(t, id, r.Ledger)
			covered += cov
			bounded += n
		}
	}
	if covered <= 0 {
		t.Error("the battery covered none of the loads' import in any whole-day scenario")
	}
	if bounded == 0 {
		t.Error("no interval was held to the independent discharge bound")
	}
}
