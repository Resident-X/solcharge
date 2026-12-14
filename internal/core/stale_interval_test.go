package core_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	. "github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// JRN-REVIEW-ENERGY-001.C3: an interval is booked by the measurements of the
// decision that closes it, the one that integrates it: an interval whose
// closing decision sees a stale site measurement is import whole, whatever
// the opening decision saw; one whose closing decision sees fresh
// measurements is solar, whatever stale reading the opening decision had. This
// holds for the grid and for a declared battery at exactly its bound, and a
// battery a nanosecond inside its bound leaves the energy solar. Booking by
// the opening decision's readings instead fails the cases.
func TestLedgerIntervalIsBookedByTheClosingDecisionsMeasurements(t *testing.T) {
	bcfg := BatteryCfg(Cfg)
	bMax := bcfg.Site.Battery.MaxAge
	gMax := Cfg.Site.Grid.MaxAge
	exporting := func(now time.Time) site.Inputs { return site.Inputs{Grid: R(-5000, now), Battery: R(0, now)} }
	opening, closing := At(0), At(10*time.Second)
	for _, tc := range []struct {
		name  string
		cfg   core.Config
		at    time.Time // the decision whose readings are spoiled
		edit  func(in *site.Inputs, now time.Time)
		solar bool
	}{
		{"grid fresh at the opening, stale at the closing", Cfg, closing, func(in *site.Inputs, now time.Time) { in.Grid = R(-5000, now.Add(-gMax)) }, false},
		{"grid stale at the opening, fresh at the closing", Cfg, opening, func(in *site.Inputs, now time.Time) { in.Grid = R(-5000, now.Add(-gMax)) }, true},
		{"battery fresh at the opening, stale at its bound at the closing", bcfg, closing, func(in *site.Inputs, now time.Time) { in.Battery = R(0, now.Add(-bMax)) }, false},
		{"battery stale at its bound at the opening, fresh at the closing", bcfg, opening, func(in *site.Inputs, now time.Time) { in.Battery = R(0, now.Add(-bMax)) }, true},
		{"battery fresh at the opening, a nanosecond inside its bound at the closing", bcfg, closing, func(in *site.Inputs, now time.Time) { in.Battery = R(0, now.Add(-bMax+time.Nanosecond)) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// JRN-REVIEW-ENERGY-001.C3:
			got := pairSite(tc.cfg, 0, func(now time.Time) site.Inputs {
				in := exporting(now)
				if now.Equal(tc.at) {
					tc.edit(&in, now)
				}
				return in
			})
			if tc.solar {
				near(t, "solar", got.Total.SolarWh, wh(2000))
				near(t, "import", got.Total.IntendedWh+got.Total.UnintendedWh, 0)
				return
			}
			near(t, "solar", got.Total.SolarWh, 0)
			near(t, "unintended import", got.Total.UnintendedWh, wh(2000))
		})
	}
}

// JRN-REVIEW-ENERGY-001.C3, JRN-UNATTENDED-DAY-001.C2: energy drawn while a
// declared battery's reading is stale at exactly its bound is import and
// never solar, with a guaranteed draw in force too: the guaranteed part of the
// draw is intended and the rest unintended, and none of it is solar; with the
// reading a nanosecond inside the bound the export covers the whole draw as
// solar and nothing is import.
func TestLedgerStaleBatteryWithAGuaranteedDraw(t *testing.T) {
	bcfg := BatteryCfg(Cfg)
	bMax := bcfg.Site.Battery.MaxAge
	const guaranteedW = 1500.0
	run := func(age time.Duration) core.Totals {
		return pairSite(bcfg, guaranteedW, func(now time.Time) site.Inputs {
			in := site.Inputs{Grid: R(-5000, now), Battery: R(0, now)}
			if now.Equal(At(10 * time.Second)) {
				in.Battery = R(0, now.Add(-age))
			}
			return in
		})
	}
	// JRN-REVIEW-ENERGY-001.C3: the stale battery turns the whole draw into import
	for _, age := range []time.Duration{bMax, bMax + time.Nanosecond} {
		got := run(age).Total
		near(t, "solar", got.SolarWh, 0)
		near(t, "intended import", got.IntendedWh, wh(guaranteedW))
		near(t, "unintended import", got.UnintendedWh, wh(2000-guaranteedW))
	}
	got := run(bMax - time.Nanosecond).Total
	near(t, "solar", got.SolarWh, wh(2000))
	near(t, "import", got.IntendedWh+got.UnintendedWh, 0)
}

// REQ-UNOBSERVED-ENERGY-001.C3: an interval is a gap, and reported with its
// start and end for a device with no cumulative reading, exactly when the
// load was not observed for longer than the bound on an interval: a stretch
// a nanosecond inside the bound, or exactly the bound, is integrated and
// reports nothing; a nanosecond past it is reported from the last decision
// that observed the load to the first that observed it again, and a load
// observed throughout reports nothing.
func TestGapIsReportedExactlyWhenTheStretchExceedsTheBound(t *testing.T) {
	const bound = time.Minute // what account passes to the ledger
	seen := 10 * time.Second
	for _, tc := range []struct {
		name string
		gap  time.Duration
		want bool
	}{
		{"a nanosecond inside the bound", bound - time.Nanosecond, false},
		{"exactly the bound", bound, false},
		{"a nanosecond past the bound", bound + time.Nanosecond, true},
		{"an hour", time.Hour, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var l core.Ledger
			l = account(l, gapTick{at: 0, drawW: 1000, noMeter: true, max: 5})
			l = account(l, gapTick{at: seen, drawW: 1000, noMeter: true})
			l = account(l, gapTick{at: seen + tc.gap, drawW: 1000, noMeter: true})
			back := seen + tc.gap + 10*time.Second
			l = account(l, gapTick{at: back, drawW: 1000, noMeter: true})
			// REQ-UNOBSERVED-ENERGY-001.C3: a gap detected at > rather than >= the bound, or never, fails
			if !tc.want {
				if len(l.Unaccounted) != 0 {
					t.Errorf("a stretch of %s reported %+v, want nothing", tc.gap, l.Unaccounted)
				}
				return
			}
			want := core.Interval{Load: "car", Start: At(seen), End: At(back), Reason: core.ReasonNoReading}
			if len(l.Unaccounted) != 1 || !sameInterval(l.Unaccounted[0], want) {
				t.Errorf("a stretch of %s: unaccounted = %+v, want exactly %+v", tc.gap, l.Unaccounted, want)
			}
		})
	}
}

// REQ-UNOBSERVED-ENERGY-001.C3: a device with no cumulative reading that is
// observed on every decision reports no gap, however long the day.
func TestMeterlessLoadObservedThroughoutReportsNoGap(t *testing.T) {
	var l core.Ledger
	for i := 0; i < 200; i++ {
		l = account(l, gapTick{at: time.Duration(i) * 10 * time.Second, drawW: 1000, noMeter: true, max: 5})
	}
	if len(l.Unaccounted) != 0 {
		t.Errorf("a load observed throughout reported %+v, want nothing", l.Unaccounted)
	}
}
