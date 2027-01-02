package reqscenario_test

import (
	"fmt"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// REQ-LATE-DEADLINE-001.C1: a demand urgent at once takes surplus first, as its
// guaranteed draw (DEF-GUARANTEED-DRAW), whatever the value of the site's
// import limit, which bounds the import and not the draw.
//   - Positive: under an import limit below the load's floor, the urgent lower
//     load takes the surplus and the higher surplus-only load is left what it
//     does not use.
//   - Near-miss: the same lower demand not yet urgent leaves the surplus to the
//     higher load.
//   - Boundary: a limit one watt below the floor, and at the floor.
func TestAnUrgentDemandTakesSurplusFirstUnderAnyImportLimit(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, limitW float64, targetKWh float64) (higherW, lowerW float64) {
		t.Helper()
		w := allowanceAllDay(0, targetKWh)
		w.Deadline = "13:30"
		r := rs.New(t, rs.Setup{SecondLoad: true, Load: rs.LoadModel{EnergyMeter: true},
			SiteHardLimitA: "60", ImportLimitW: fmt.Sprint(limitW),
			StandingDemands: []rs.Window{allowanceAllDay(0, 0)}, SecondDemands: []rs.Window{w}})
		r.SetSurplus(3000)
		r.Run(10 * time.Minute)
		return r.LevelW(), r.Second().LevelW()
	}
	floor := rs.New(t, rs.Setup{}).Params().FloorW
	for _, tc := range []struct {
		name  string
		limit float64
	}{{"positive: a limit well below the floor", 1000}, {"boundary: one watt below the floor", floor - 1}, {"boundary: at the floor", floor}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			higher, lower := run(t, tc.limit, 100)
			if higher != 0 || lower < 3000 {
				t.Errorf("import limit %v W: higher at %v W, urgent lower at %v W; want the urgent load to take the 3000 W of surplus", tc.limit, higher, lower)
			}
		})
	}
	t.Run("near-miss: not yet urgent, the surplus follows priority", func(t *testing.T) {
		t.Parallel()
		higher, lower := run(t, 1000, 0.5)
		if higher < floor || lower >= floor {
			t.Errorf("higher at %v W, lower not urgent at %v W; want the higher load to have the surplus", higher, lower)
		}
	})
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: where guaranteed draws have
// to be lowered for import over a cap, an urgent demand's is lowered last,
// whatever its rank.
//   - Positive: the lower-ranked demand urgent: the higher-ranked gives way.
//   - Near-miss: the same demand not urgent: rank decides, the lower gives way.
func TestAnUrgentDemandGivesWayLastUnderACap(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		urgent bool
	}{{"positive: urgent lower rank keeps its draw", true}, {"near-miss: not urgent, the lower rank gives way", false}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := allowanceAllDay(forcedW, 0)
			if c.urgent {
				// A target it cannot reach by the deadline: urgent at once.
				w = allowanceAllDay(0, 100)
				w.Deadline = "13:30"
			}
			r := rs.New(t, rs.Setup{SecondLoad: true, Load: rs.LoadModel{EnergyMeter: true}, SiteHardLimitA: "60",
				StandingDemands: []rs.Window{allowanceAllDay(forcedW, 0)}, SecondDemands: []rs.Window{w}})
			p := r.Params()
			r.PeakCap(capW)
			// Neither load has surplus above its guaranteed draw, so what is
			// lowered is guaranteed draw.
			total := 2*forcedW + 200
			if c.urgent {
				total = p.MaxW + forcedW + 200
			}
			r.SetSurplus(total)
			r.Run(8 * time.Minute)
			first, second := r.LevelW(), r.Second().LevelW()
			if first < p.FloorW+p.StepW || second < p.FloorW+p.StepW {
				t.Fatalf("the loads are at %v W and %v W, want both above their floors", first, second)
			}
			// Import over the cap by one step.
			r.SetSurplus(first + second - (capW + p.StepW))
			a, b, ok := firstCut(r, first, second, 3*time.Minute)
			if !ok {
				t.Fatalf("the import over the cap was never reduced: %v W and %v W", a, b)
			}
			if higherGave := a < first && b == second; higherGave != c.urgent {
				t.Errorf("levels %v W and %v W (were %v W and %v W), want the higher rank to give way: %v", a, b, first, second, c.urgent)
			}
		})
	}
}
