package ha_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/loop"
)

// JRN-SET-POLICY-001.C6: an energy-bounded forced run whose time to the energy
// cannot be estimated reads by the energy and the window's end, never a guessed
// time, active and upcoming.
func TestAnEnergyBoundedRunWithUnknownStopReadsByTheEnergyAndTheWindowEnd(t *testing.T) {
	zone := time.UTC
	at := func(h, m int) time.Time { return time.Date(2026, 12, 19, h, m, 0, 0, zone) }
	now := at(11, 0)
	runWh := demand.Entry{Name: "free power", Kind: demand.KindRun, PowerW: 3000, Bound: demand.BoundEnergy, EnergyWh: 2000}
	for name, c := range map[string]struct {
		td   loop.TodayDemand
		want string
	}{
		"active": {loop.TodayDemand{Entry: runWh, Applies: true, State: loop.TodayActive, Start: at(10, 0), End: at(14, 0), StopUnknown: true},
			"Runs at 3 kW until 2 kWh is drawn or 14:00."},
		"upcoming": {loop.TodayDemand{Entry: runWh, Applies: true, State: loop.TodayUpcoming, Start: at(13, 0), End: at(16, 0), StopUnknown: true},
			"Runs at 3 kW from 13:00 until 2 kWh is drawn or 16:00."},
	} {
		if got, _ := ha.TodayWords(c.td, now); got != c.want {
			t.Errorf("%s: reads %q, want %q", name, got, c.want)
		}
	}
}
