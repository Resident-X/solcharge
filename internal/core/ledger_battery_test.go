package core_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	. "github.com/Resident-X/solcharge/internal/core/coretest"
)

// REQ-BATTERY-ACCOUNTING-001.C2: each load's battery-covered import is
// reported with its classes, shared in proportion to its attributed import, so
// the loads' figures sum to the site's, and it is a part of the import, never
// of the solar class.
func TestLedgerReportsBatteryCoverPerLoad(t *testing.T) {
	car := leg{name: "car", drawW: 1000, rank: 0, forcedW: 1000}
	hw := leg{name: "hw", drawW: 2000, rank: 1}
	// Grid 2500 W and battery 1500 W: all 3000 W drawn is import, and the battery
	// supplied 1500 of the 4000 W the site imported, so each load's import is
	// 37.5 % battery.
	l := run(core.Ledger{}, t1, 10*time.Second, 2500, 1500, false, car, hw)
	var sum float64
	for _, n := range []string{"car", "hw"} {
		ld := l.Loads[n]
		tot := ld.Total
		imp := tot.IntendedWh + tot.UnintendedWh
		near(t, n+" battery cover", ld.BatteryImportWh.Total, imp*0.375)
		near(t, n+" battery cover today", ld.BatteryImportWh.Today, imp*0.375)
		sum += ld.BatteryImportWh.Total
		// REQ-BATTERY-ACCOUNTING-001.C1: the cover is inside the import, so the
		// solar class never holds it.
		if tot.SolarWh+ld.BatteryImportWh.Total > tot.Sum()+tol {
			t.Errorf("%s: solar %.4f Wh and battery cover %.4f Wh exceed its %.4f Wh", n, tot.SolarWh, ld.BatteryImportWh.Total, tot.Sum())
		}
	}
	near(t, "loads' battery cover", sum, l.Site.BatteryImportWh.Total)
	near(t, "site battery cover", l.Site.BatteryImportWh.Total, wh(3000*0.375))
	if l.Loads["car"].BatteryImportWh.Total == 0 || l.Loads["hw"].BatteryImportWh.Total == 0 {
		t.Error("a load with attributed import got no share of the battery cover")
	}
}

// REQ-BATTERY-ACCOUNTING-001.C1: solar that covers another part of a draw is
// still solar, and a battery that charges or is idle covers nothing.
func TestLedgerBatteryCoverLeavesSolarAndIgnoresCharging(t *testing.T) {
	car := leg{name: "car", drawW: 3000, rank: 0}
	l := run(core.Ledger{}, t1, 10*time.Second, 500, 1500, false, car)
	classesIs(t, "car", l.Loads["car"].Total, 1000, 0, 2000)
	near(t, "car battery cover", l.Loads["car"].BatteryImportWh.Total, wh(1500))

	l = run(core.Ledger{}, t1, 10*time.Second, 500, -2000, false, car)
	near(t, "cover while charging", l.Loads["car"].BatteryImportWh.Total, 0)
	near(t, "site cover while charging", l.Site.BatteryImportWh.Total, 0)
}

// REQ-INTENDED-IMPORT-001.C4, REQ-BATTERY-ACCOUNTING-001.C2: a load whose own
// draw is stale is import whole and is not drawn against the battery's cover.
func TestLedgerStaleDrawGetsNoBatteryCover(t *testing.T) {
	car := leg{name: "car", drawW: 1000, rank: 0}
	hw := leg{name: "hw", drawW: 9999, lastDrawW: 2000, rank: 1, staleDraw: true}
	l := run(core.Ledger{}, t1, 10*time.Second, 500, 1500, false, car, hw)
	near(t, "stale load cover", l.Loads["hw"].BatteryImportWh.Total, 0)
	near(t, "stale load energy", l.Loads["hw"].Total.Sum(), wh(2000))
	near(t, "fresh load cover", l.Loads["car"].BatteryImportWh.Total, l.Site.BatteryImportWh.Total)
}

// REQ-BATTERY-ACCOUNTING-001.C2, REQ-LOCAL-TIME-001: a load's battery cover
// for today starts again at local midnight, is split across it like the
// classes, and the total keeps the whole.
func TestLedgerBatteryCoverRollsOverAtMidnight(t *testing.T) {
	car := leg{name: "car", drawW: 3000, rank: 0}
	before := At(12*time.Hour - 15*time.Second) // the tests' day starts at noon

	l := run(core.Ledger{}, before, 10*time.Second, 500, 1500, false, car)
	across := before.Add(20 * time.Second) // 15 s before midnight to 5 s after
	l = run(l, across, 20*time.Second, 500, 1500, false, car)
	got := l.Loads["car"].BatteryImportWh
	// Intervals of 10 s and 20 s at 1500 W; today holds the last 5 s.
	near(t, "total cover", got.Total, 1500*30.0/3600)
	near(t, "today's cover", got.Today, 1500*5.0/3600)
	near(t, "site today's cover", l.Site.BatteryImportWh.Today, got.Today)
}
