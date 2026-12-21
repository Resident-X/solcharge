package reqscenario_test

import (
	"math"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

const (
	levelStart, levelGoal = 20.0, 80.0
	levelCapWh            = 6000.0 // so the target is 3600 Wh
	levelTargetWh         = (levelGoal - levelStart) / 100 * levelCapWh
)

// levelRig is a rig whose load reports progress in the unit and has run on
// surplus for a minute, with a one-off charge-level target made.
func levelRig(t *testing.T, unit string, prep func(r *rs.Rig)) *rs.Rig {
	t.Helper()
	r := rs.New(t, rs.Setup{ProgressUnit: unit, Load: rs.LoadModel{EnergyMeter: true}})
	r.SetSurplus(3000)
	r.Run(time.Minute)
	if prep != nil {
		prep(r)
	}
	if err := r.RequestLevel(levelStart, levelGoal, levelCapWh); err != nil {
		t.Fatal(err)
	}
	r.Run(20 * time.Minute)
	return r
}

// runsOn is whether the load is commanded to draw after a few more decisions.
func runsOn(r *rs.Rig) bool {
	r.Run(time.Minute)
	return r.LevelW() > 0
}

// REQ-CHARGE-LEVEL-TARGET-001.C2: a one-off target stated as a charge level is
// judged on the estimate from delivered energy while the load reports no level,
// and on the level it reports once it does. Boundary: a reported level one
// step short of the target does not end it and one exactly at it does, though
// the estimate is far from it either way.
func TestAReportedChargeLevelReplacesTheEstimateForALevelTarget(t *testing.T) {
	t.Run("no level reported: the estimate judges, and ends the target once the energy is delivered", func(t *testing.T) {
		r := levelRig(t, "percent", nil)
		if !runsOn(r) {
			t.Fatal("the load stopped before the estimate reached the target")
		}
		if got := r.Progress().DeliveredWh; got >= levelTargetWh {
			t.Fatalf("delivered %v Wh, want short of the target %v Wh", got, levelTargetWh)
		}
		for i := 0; i < 36 && runsOn(r); i++ {
			r.Run(5 * time.Minute)
		}
		if runsOn(r) {
			t.Errorf("the load still runs after %v with %v Wh delivered of %v Wh", r.Elapsed(), r.Progress().DeliveredWh, levelTargetWh)
		}
	})
	t.Run("one step short of the goal does not end it, and shows the level's progress", func(t *testing.T) {
		r := levelRig(t, "percent", nil)
		r.ReportProgress(levelGoal - 1)
		if !runsOn(r) {
			t.Fatal("the target ended at a reported level one step short of it")
		}
		want := (levelGoal - 1 - levelStart) / (levelGoal - levelStart) * levelTargetWh
		if got := r.Progress().DeliveredWh; math.Abs(got-want) > 1e-6 {
			t.Errorf("progress shows %v Wh delivered, want %v Wh from the reported level", got, want)
		}
	})
	t.Run("exactly at the goal ends it, though the estimate would not yet have", func(t *testing.T) {
		r := levelRig(t, "percent", nil)
		if r.Progress().DeliveredWh >= levelTargetWh {
			t.Fatal("the estimate already reached the target")
		}
		r.ReportProgress(levelGoal)
		if runsOn(r) {
			t.Error("the target did not end at the reported goal level")
		}
	})
	t.Run("a progress in another unit keeps the estimate", func(t *testing.T) {
		r := levelRig(t, "kWh", nil)
		r.ReportProgress(levelGoal)
		if !runsOn(r) {
			t.Error("a progress in kWh ended a percent target")
		}
	})
	t.Run("a stale reading falls back to the estimate", func(t *testing.T) {
		r := levelRig(t, "percent", func(r *rs.Rig) {
			r.ReportProgress(levelGoal)
			r.StaleProgress()
			r.Run(time.Minute)
		})
		if !runsOn(r) {
			t.Error("a stale reported level ended the target")
		}
	})
}

// REQ-CHARGE-LEVEL-TARGET-001.C2, OBL-SAFETY-001: a reported level gone stale
// is no level, in either direction: one above the estimate (which would end the
// target early) and one below it (which would lengthen it) each leave the
// load's commands identical to a run in which the load reports no progress at
// all.
func TestAStaleReportedLevelNeverMovesALoadsDrawFromTheEstimate(t *testing.T) {
	commands := func(r *rs.Rig) []float64 {
		var ws []float64
		for _, d := range r.Delivered() {
			ws = append(ws, d.W)
		}
		return ws
	}
	base := commands(levelRig(t, "percent", func(r *rs.Rig) { r.Run(time.Minute) }))
	if len(base) == 0 {
		t.Fatal("the run without progress gave no commands")
	}
	for _, c := range []struct {
		name  string
		level float64
	}{{"above the estimate, and past the goal", levelGoal + 15}, {"below the estimate, and at the start", levelStart}} {
		t.Run(c.name, func(t *testing.T) {
			got := commands(levelRig(t, "percent", func(r *rs.Rig) {
				r.ReportProgress(c.level)
				r.StaleProgress()
				r.Run(time.Minute)
			}))
			if len(got) != len(base) {
				t.Fatalf("a stale level %v gave %d commands, want the %d of a run without progress", c.level, len(got), len(base))
			}
			for i := range got {
				if got[i] != base[i] {
					t.Fatalf("command %d is %v W with a stale level %v, want %v W as without progress", i, got[i], c.level, base[i])
				}
			}
		})
	}
}
