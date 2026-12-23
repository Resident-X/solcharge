package reqscenario_test

import (
	"strings"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// JRN-OVERRIDE-001.C1: a forced run for an amount of energy (DEF-FORCED-RUN)
// holds the load at the requested power while any of the amount is left, 100 Wh
// or 1 Wh, and with exactly the amount delivered the load is back on its
// demands. Delivered is what the energy record holds since the run was asked
// for, as of the previous decision.
func TestAForcedRunEndsAtItsEnergyAmount(t *testing.T) {
	const (
		// runW is a whole command step, so it is commanded exactly.
		runW = 2990.0
		// judged is the decision after the request that each case judges.
		judged = 24
		held   = "A one-off request sets the load"
	)
	// asked is a rig settled on its demands at the surplus, then asked for a
	// forced run of wh, beside the level it was on and the energy accounted
	// when it was asked.
	asked := func(t *testing.T, surplusW, wh float64) (r *rs.Rig, beforeW, baseWh float64) {
		t.Helper()
		r = rs.New(t, rs.Setup{Persist: true, Load: rs.LoadModel{EnergyMeter: true}})
		r.SetSurplus(surplusW)
		r.Run(5 * time.Minute)
		beforeW, baseWh = r.LevelW(), r.EnergyWh()
		if err := r.AskForcedEnergy(runW, wh); err != nil {
			t.Fatal(err)
		}
		return r, beforeW, baseWh
	}
	holds := func(t *testing.T, r *rs.Rig, decision int) {
		t.Helper()
		if r.LevelW() != runW || r.DrawW() != runW || !strings.Contains(r.Reason(), held) {
			t.Fatalf("decision %d: commanded %v W, drawing %v W, %q; want the run's %v W and %q", decision, r.LevelW(), r.DrawW(), r.Reason(), runW, held)
		}
	}
	// step takes exactly one decision.
	step := func(t *testing.T, r *rs.Rig) {
		t.Helper()
		n := len(r.Decisions())
		r.Run(decisionEvery)
		if got := len(r.Decisions()) - n; got != 1 {
			t.Fatalf("%d decisions in %v, want one", got, decisionEvery)
		}
	}
	for _, surplus := range []struct {
		name string
		w    float64
	}{
		{"ample surplus", 6000},
		{"no surplus", 0},
	} {
		// What is delivered by the decision before the judged one, from a
		// run whose amount is never reached: the amount the cases judge
		// against.
		r, _, base := asked(t, surplus.w, 1e6)
		for i := 1; i < judged; i++ {
			step(t, r)
		}
		deliveredWh := r.EnergyWh() - base

		for _, c := range []struct {
			name   string
			leftWh float64
			ended  bool
		}{
			{"positive", 100, false},
			{"near-miss", 1, false},
			{"boundary", 0, true},
		} {
			t.Run(c.name+"/"+surplus.name, func(t *testing.T) {
				r, beforeW, base := asked(t, surplus.w, deliveredWh+c.leftWh)
				holds(t, r, 0)
				for i := 1; i < judged; i++ {
					step(t, r)
					holds(t, r, i)
				}
				if got := r.EnergyWh() - base; got != deliveredWh {
					t.Fatalf("delivered %v Wh before the judged decision, want %v Wh", got, deliveredWh)
				}
				step(t, r)
				if !c.ended {
					holds(t, r, judged)
					return
				}
				if strings.Contains(r.Reason(), held) {
					t.Errorf("reason %q still says the request holds the load", r.Reason())
				}
				if surplus.w > 0 {
					if beforeW == runW || beforeW == 0 {
						t.Fatalf("the demands' level %v W cannot be told from the run's %v W or off", beforeW, runW)
					}
					if r.LevelW() != beforeW {
						t.Errorf("commanded %v W, want the demands' level %v W", r.LevelW(), beforeW)
					}
					return
				}
				floor := r.Params().FloorW
				if r.LevelW() > floor {
					t.Errorf("commanded %v W with no surplus, want at most the floor %v W", r.LevelW(), floor)
				}
				from := r.Elapsed()
				r.Run(3 * time.Minute)
				if r.LevelW() != 0 || maxLevelSince(r, from) > floor {
					t.Errorf("commanded %v W (highest %v W) 3 minutes after the end with no surplus, want off", r.LevelW(), maxLevelSince(r, from))
				}
			})
		}
	}
}
