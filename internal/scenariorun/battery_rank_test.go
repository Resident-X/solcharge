package scenariorun_test

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/scenario"
	"github.com/Resident-X/solcharge/internal/scenariorun"
)

// SOL-MULTI-LOAD-BATTERY-RANK.C4, REQ-BATTERY-PRIORITY-001.C5: on the
// benchmark's battery scenario with the battery sharing the load's rank below
// its threshold, over the hours of sun, the load takes no more of the rank's
// spare surplus than its weighted (equal) share, where the same day with the
// battery out of the priority list lets it take the battery's charging too, so
// the share it keeps the battery is real.
func TestBenchmarkBatterySharingARankKeepsItsShare(t *testing.T) {
	const id = "battery-shared-rank/1"
	from, to := 10*time.Hour, 14*time.Hour
	share := func(id string, policy scenario.BatteryPolicy) (loadW, spareW float64) {
		sc, err := scenario.Generate(id)
		if err != nil {
			t.Fatal(err)
		}
		sc.BatteryPolicy = policy
		for _, k := range playScenario(t, sc, from, to) {
			if k.cmdW <= 0 {
				continue
			}
			// the spare surplus the rank shares: what the load takes, what the
			// battery takes and what is exported
			spare := k.cmdW + math.Max(-k.batteryW, 0) + math.Max(-k.gridW, 0)
			loadW += k.cmdW
			spareW += spare
		}
		return loadW, spareW
	}
	l, s := share(id, scenario.SharedRank)
	if s == 0 {
		t.Fatal("the load never ran on the shared-rank day")
	}
	if frac := l / s; frac > 0.5+0.03 {
		t.Errorf("sharing a rank with the battery the load took %.3f of the spare surplus, want no more than its half share", frac)
	}
	l2, s2 := share(id, scenario.NoBatteryPolicy)
	if frac := l2 / s2; frac <= 0.5+0.03 {
		t.Errorf("with the battery out of the priority list the load took only %.3f of the spare surplus: the day does not show the share kept", frac)
	}
}

// SOL-MULTI-LOAD-BATTERY-RANK.C4, REQ-BATTERY-DRAW-001.C1: on the
// benchmark's kept-off scenario, once the battery has discharged for longer
// than a floor hold lasts, the load whose minimum-power demand is kept off it
// draws nothing, where the same day with no such policy runs it at its floor
// on the grid, so the hold is real.
func TestBenchmarkKeptOffDemandDrawsOnlySurplusWhileTheBatteryDischarges(t *testing.T) {
	slow(t)
	const id = "battery-kept-off/1"
	settle := 15 * time.Minute // longer than a floor hold (the tuning record's floor_hold_time) lasts
	run := func(policy scenario.BatteryPolicy) (discharging, drawing int) {
		sc, err := scenario.Generate(id)
		if err != nil {
			t.Fatal(err)
		}
		sc.BatteryPolicy = policy
		ticks := playScenario(t, sc, 0, 24*time.Hour)
		var since time.Time
		for _, k := range ticks {
			if k.batteryAge > 0 || k.batteryW <= 100 {
				since = time.Time{}
				continue
			}
			if since.IsZero() {
				since = k.at
			}
			if k.at.Sub(since) >= settle {
				discharging++
				if k.cmdW > 0 {
					drawing++
				}
			}
		}
		return discharging, drawing
	}
	d, w := run(scenario.KeptOff)
	if d == 0 {
		t.Fatal("the battery never discharged for long enough on the kept-off day")
	}
	if w != 0 {
		t.Errorf("the kept-off load drew in %d of %d settled deliveries while the battery discharged", w, d)
	}
	d2, w2 := run(scenario.NoBatteryPolicy)
	if d2 == 0 || w2 == 0 {
		t.Errorf("without the policy the minimum-power load drew in %d of %d settled discharging deliveries: the day does not show the hold", w2, d2)
	}
}

// playScenario plays the window of the given scenario as it is, one tick per
// meter delivery.
func playScenario(t *testing.T, sc scenario.Scenario, from, to time.Duration) []tick {
	t.Helper()
	var out []tick
	_, err := scenariorun.RunWindowCommanded(sc, from, to, nil, func(o scenariorun.Observation) { out = append(out, tickOf(o)) })
	if err != nil {
		t.Fatalf("%s: %v", sc.ID(), err)
	}
	if len(out) == 0 {
		t.Fatalf("%s: no meter delivery", sc.ID())
	}
	return out
}
