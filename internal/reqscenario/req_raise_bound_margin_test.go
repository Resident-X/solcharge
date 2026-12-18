package reqscenario_test

import (
	"fmt"
	"math"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// stepsDown is w rounded down to a whole number of steps.
func stepsDown(w, step float64) float64 { return math.Floor(w/step+1e-9) * step }

// REQ-RAISE-BOUND-001.C1, OBL-OBJECTIVE-001.C3: a load started beside a
// higher-ranked load at its maximum settles at the surplus beyond that maximum
// less the export margin, counted once: exactly at the margin's edge
// (boundary), and one step under it when the surplus is one step less
// (near-miss) or one step over it when the surplus is one step more
// (boundary the other way), each granted as asked.
func TestALoadStartedBesideAHigherRankedLoadSettlesAtTheExportMargin(t *testing.T) {
	for _, off := range []int{-1, 0, 1} {
		t.Run(fmt.Sprintf("surplus %+d steps from the margin's edge", off), func(t *testing.T) {
			t.Parallel()
			r := rs.New(t, passOnSetup)
			p, q := r.Params(), r.Second().Params()
			surplus := p.MaxW + p.ExportMarginW + 14*q.StepW + float64(off)*q.StepW
			r.SetSurplus(surplus)
			r.Run(15 * time.Minute)
			want := stepsDown(surplus-p.MaxW-p.ExportMarginW, q.StepW)
			if r.LevelW() != p.MaxW || r.Second().LevelW() != want {
				t.Errorf("with %v W the first is at %v W and the second at %v W (%q), want %v W and %v W", surplus, r.LevelW(), r.Second().LevelW(), r.Second().Reason(), p.MaxW, want)
			}
		})
	}
}

// REQ-RAISE-BOUND-001.C1, OBL-OBJECTIVE-001.C3: loads of one rank share the
// surplus less the export margin, counted once for the pair: with no weights
// each settles at half of it, rounded down to a step, and at the surplus one
// step either way of the margin's edge the level follows it.
func TestLoadsOfOneRankShareTheSurplusLessTheExportMarginOnce(t *testing.T) {
	for _, off := range []int{-1, 0, 1} {
		t.Run(fmt.Sprintf("surplus %+d steps from the margin's edge", off), func(t *testing.T) {
			t.Parallel()
			r := rs.New(t, shareSetup(0, 0))
			p := r.Params()
			surplus := p.ExportMarginW + 2*20*p.StepW + float64(off)*p.StepW
			r.SetSurplus(surplus)
			r.Run(20 * time.Minute)
			want := stepsDown((surplus-p.ExportMarginW)/2, p.StepW)
			if a, b := r.LevelW(), r.Second().LevelW(); a != want || b != want {
				t.Errorf("with %v W the levels are %v W and %v W, want each %v W", surplus, a, b, want)
			}
		})
	}
}

// edgeCase is a surplus placed relative to the edge of a level the margin
// supports: a step under it and a watt under it (near-misses), at it
// (boundary) and a step over it, in units of the stepped quantity.
type edgeCase struct {
	name string
	// steps of the stepped quantity and watts added to the edge
	steps int
	watts float64
}

var edgeCases = []edgeCase{{"a step under the edge", -1, 0}, {"a watt under the edge", 0, -1}, {"at the edge", 0, 0}, {"a step over the edge", 1, 0}}

// REQ-RAISE-BOUND-001.C1, OBL-OBJECTIVE-001.C3: a load ranked below a battery
// that is charging and below its threshold is raised to no more than the
// surplus less the battery's charging less the export margin, counted once. It
// settles at the highest level the surplus supports with the margin and the
// hysteresis, which is under that bound by the hysteresis plus the round-down
// to a step; at the edge of
// the level the surplus supports (boundary), a step or a watt under it
// (near-misses) and a step over it, the level follows the surplus.
func TestALoadBelowABatterySettlesAtTheExportMarginOnce(t *testing.T) {
	for _, c := range edgeCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := rs.New(t, rs.Setup{Battery: true, BatteryThresholdPct: batteryThresholdPct, StandingDemands: []rs.Window{surplusOnly()}}).Params()
			edgeLevel := p.FloorW + 3*p.StepW
			remainder := edgeLevel + p.ExportMarginW + p.HysteresisW + float64(c.steps)*p.StepW + c.watts
			r := rankedBelowBattery(t, surplusOnly(), p.BatteryThresholdPct-socStep, batteryChargeW+remainder, 15*time.Minute)
			bound := remainder - p.ExportMarginW
			want := math.Max(p.FloorW, p.FloorW+stepsDown(remainder-p.ExportMarginW-p.HysteresisW-p.FloorW, p.StepW))
			if lvl := r.LevelW(); lvl != want || lvl > bound {
				t.Errorf("with %v W left after a battery charging %v W the load is at %v W (%q), want %v W and no more than %v W", remainder, batteryChargeW, lvl, r.Reason(), want, bound)
			}
		})
	}
}

// REQ-RAISE-BOUND-001.C1, OBL-OBJECTIVE-001.C3: a load that holds a rank beside
// a battery below its threshold is held to its weighted share of the surplus
// less one export margin: a weight of one against the battery's three leaves
// it a quarter, rounded down to a step. At the edge of a level (boundary), a
// step or a watt under it (near-misses) and a step over it the level follows;
// the margin counted twice would put it a step lower. A running member's share
// carries no margin-plus-hysteresis reserve, which applies only to members
// that are off and starting, so the expected level has no hysteresis term. That
// the battery is a member only below its threshold is
// REQ-BATTERY-PRIORITY-001's: C1 (not raided below it) and C2 (offered to
// loads at and above it), proven in req_battery_priority_test.go.
func TestALoadBesideABatterySettlesAtItsShareLessTheExportMarginOnce(t *testing.T) {
	const batteryWeight = 3.0
	for _, c := range edgeCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := rs.Setup{Battery: true, BatteryThresholdPct: batteryThresholdPct, BatteryShareWeight: batteryWeight, StandingDemands: []rs.Window{surplusOnly()}}
			r := rs.New(t, s)
			p := r.Params()
			edgeLevel := p.FloorW + 3*p.StepW
			surplus := p.ExportMarginW + (1+batteryWeight)*(edgeLevel+float64(c.steps)*p.StepW) + c.watts
			// ten times the usual charging, so the battery can absorb its whole
			// share and the share is what limits the load
			r.BatteryYields(10*batteryChargeW, 0)
			r.SetSoC(p.BatteryThresholdPct - socStep)
			r.SetSurplus(surplus)
			r.Run(20 * time.Minute)
			share := (surplus - p.ExportMarginW) / (1 + batteryWeight)
			want := p.FloorW + stepsDown(share-p.FloorW, p.StepW)
			if r.LevelW() != want {
				t.Errorf("with %v W of surplus beside a battery of weight %v the load is at %v W (%q), want %v W", surplus, batteryWeight, r.LevelW(), r.Reason(), want)
			}
		})
	}
}

// REQ-RAISE-BOUND-001.C1, OBL-OBJECTIVE-001.C3: a load's guaranteed draw is
// claimed first and the margin bounds only what is left: a surplus-only load
// ranked above a load with a minimum-power allowance settles at the highest level the
// surplus less that allowance supports with the export margin and the
// hysteresis, counted once. At the edge of a level (boundary), a step or a watt under it
// (near-misses) and a step over it the level follows the surplus.
func TestALoadBesideAGuaranteedDrawSettlesAtTheRemainderLessTheExportMargin(t *testing.T) {
	for _, c := range edgeCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			// the allowance is a whole number of steps above the floor, the level
			// the load with it runs at, so the guaranteed draw is what it draws
			p := rs.New(t, passOnSetup).Params()
			guaranteed := p.FloorW + 15*p.StepW
			s := rs.Setup{SecondLoad: true, SiteHardLimitA: "60", SecondFirst: true,
				StandingDemands: []rs.Window{allowanceAllDay(guaranteed, 0)}, SecondDemands: []rs.Window{surplusOnly()}}
			r := rs.New(t, s)
			q := r.Second().Params()
			edgeLevel := q.FloorW + 3*q.StepW
			surplus := guaranteed + p.ExportMarginW + edgeLevel + float64(c.steps)*q.StepW + c.watts
			r.SetSurplus(surplus)
			r.Run(20 * time.Minute)
			remainder := surplus - guaranteed - p.ExportMarginW
			want := math.Max(q.FloorW, q.FloorW+stepsDown(remainder-p.HysteresisW-q.FloorW, q.StepW))
			if r.Second().LevelW() != want || r.LevelW() < guaranteed {
				t.Errorf("with %v W the surplus-only load is at %v W (%q) and the load with the allowance at %v W, want %v W and at least %v W", surplus, r.Second().LevelW(), r.Second().Reason(), r.LevelW(), want, guaranteed)
			}
		})
	}
}

// REQ-RAISE-BOUND-001.C1, OBL-OBJECTIVE-001.C3: of two readings the newest is
// the one judged. The surplus is held high for a stretch that varies from run
// to run, so that in some runs a raise is warranted at the high level when a
// single lower reading arrives: that reading raises no load past what it
// supports with the export margin (the commanded total is no more than it was
// or the lower reading less the margin), and a load held on it settles at the
// level it supports: at its edge (boundary), a step or a watt under it
// (near-misses) and a step over it.
func TestTheNewestLowerReadingIsTheOneJudgedForARaise(t *testing.T) {
	for _, c := range edgeCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			for held := 1; held <= 45; held++ {
				r := rs.New(t, passOnSetup)
				p, q := r.Params(), r.Second().Params()
				total := func() float64 { return r.LevelW() + r.Second().LevelW() }
				edgeLevel := p.FloorW + 3*p.StepW
				low := edgeLevel + p.ExportMarginW + float64(c.steps)*q.StepW + c.watts
				high := low + 20*q.StepW
				r.SetSurplus(high)
				r.Run(time.Duration(held) * every)
				before := total()
				r.SetSurplus(low)
				r.Run(every)
				if after, bound := total(), low-p.ExportMarginW; after > before && after > bound {
					t.Fatalf("after %d readings of %v W the loads were raised from %v W to %v W on a newest reading of %v W, above the %v W it supports", held, high, before, after, low, bound)
				}
				// The loads settle between the level the margin and the hysteresis
				// allow on the low reading and the level the margin alone allows,
				// and no higher than they were: a raise warranted only at the
				// high reading does not happen, and a load already raised is cut
				// to what the low reading supports with the margin
				// (REQ-RAISE-BOUND-001.C1). The clamp to the newest reading is
				// not separable here from the sustained-surplus check, which
				// demands the margin plus the hysteresis on the same readings.
				r.Run(20 * time.Minute)
				want := math.Max(p.FloorW, p.FloorW+stepsDown(low-p.ExportMarginW-p.HysteresisW-p.FloorW, q.StepW))
				most := math.Max(want, math.Min(before, p.FloorW+stepsDown(low-p.ExportMarginW-p.FloorW, q.StepW)))
				if got := total(); got < want || got > most {
					t.Fatalf("after %d readings of %v W, held on %v W the loads settle at %v W and %v W (%q), want a total from %v W to %v W", held, high, low, r.LevelW(), r.Second().LevelW(), r.Reason(), want, most)
				}
			}
		})
	}
}
