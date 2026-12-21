package loop

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/calendar"
	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/demand"
)

// JRN-SET-POLICY-001.C6: an energy-bounded scheduled forced run whose time to
// the energy cannot be estimated (the load's rate is nothing) is not given a
// guessed stop time: the plan marks it unknown. Near-miss: the same run with a
// rate to go by has an expected stop, and one with an unbounded window has none.
func TestAnEnergyBoundedForcedRunWithNoRateHasNoGuessedStop(t *testing.T) {
	zone := time.UTC
	now := time.Date(2026, 12, 21, 11, 0, 0, 0, zone)
	run := demand.Entry{Name: "free", Kind: demand.KindRun, PowerW: 2000, Bound: demand.BoundEnergy, EnergyWh: 2000,
		Schedule: calendar.Weekly{Days: []time.Weekday{now.Weekday()}, Window: calendar.Window{Start: calendar.Clock{Hour: 10}, End: calendar.Clock{Hour: 16}}}}
	read := func(rateW float64, e demand.Entry) TodayDemand {
		f := todayFacts{zone: zone, now: now, cfg: core.Config{Deadline: deadline.Config{DefaultRateW: rateW}}}
		return todayOf("car", []demand.Entry{e}, f)[0]
	}
	if d := read(0, run); !d.StopUnknown || !d.StopExpected.IsZero() || d.BoundMet {
		t.Errorf("a run with no rate to go by is %+v, want an unknown stop and no guessed time", d)
	}
	// 2 kWh at the rate of 1 kW is 2 h from now, which is before the window's end.
	if d := read(1000, run); d.StopUnknown || !d.StopExpected.Equal(now.Add(2*time.Hour)) {
		t.Errorf("a run at 1 kW is %+v, want it expected to stop at %s", d, now.Add(2*time.Hour))
	}
	// The rate is never above the run's set power: 4 kW learned, 2 kW set.
	if d := read(4000, run); !d.StopExpected.Equal(now.Add(time.Hour)) {
		t.Errorf("a run set at 2 kW on a 4 kW rate is %+v, want it expected to stop at %s", d, now.Add(time.Hour))
	}
	unbounded := run
	unbounded.Bound = demand.BoundWindow
	if d := read(0, unbounded); d.StopUnknown || !d.StopExpected.IsZero() || d.BoundMet {
		t.Errorf("an unbounded run is %+v, want no stop expected and none unknown", d)
	}
}
