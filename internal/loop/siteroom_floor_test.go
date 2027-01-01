package loop_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME, REQ-SURPLUS-PASSES-ON-001.C2:
// a holder entitled under the hard limit to less than its floor, though to more
// than nothing, keeps its level for the give-way time and then stops, and the
// higher-ranked load takes the room, whether that load's demand begins second
// or its forced run ends.
func TestAHolderEntitledToLessThanItsFloorStops(t *testing.T) {
	t.Parallel()
	second := window("car solar", "car", "11:10") + daytime("van solar", "van")
	ran := daytime("car solar", "car") + daytime("van solar", "van")
	run := "  forced_runs:\n" + strings.Replace(strings.Replace(forcedRun("car", "09:00"), `"17:00"`, `"11:10"`, 1), "power_w: 4600", "power_w: 3450", 1)
	prio := "    - {load: car, demand: run car}\n" + twoSolar
	for _, c := range []struct {
		name                  string
		demands, forced, prio string
		limitW, before        float64
	}{
		{"a demand starting second, one step below the floor", second, "", twoSolar, 4600 + 1380 - 115, 4600},
		{"a demand starting second, well below the floor", second, "", twoSolar, 4830, 4600},
		{"a forced run ending, one step below the floor", ran, run, prio, 4600 + 1380 - 115, 2415},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := limitedPairWith(t, c.limitW, c.demands, c.forced, c.prio)
			p.within(t, 9*time.Minute, c.limitW)
			if _, vanW := p.within(t, 90*time.Second, c.limitW); vanW < 1380 || vanW > c.before {
				t.Errorf("short of the give-way time the van draws %v W, want it still running", vanW)
			}
			car, vanW := p.within(t, 20*time.Minute, c.limitW)
			p.loop.Stop()
			if car != 4600 || vanW != 0 {
				t.Errorf("the loads settled at %v W and %v W, want 4600 and 0", car, vanW)
			}
		})
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: an on/off holder entitled
// to less than its on draw stops once it has waited the give-way time and its
// minimum on time has passed, no sooner.
func TestAnOnOffHolderEntitledToLessThanItsDrawStopsAfterItsMinimumOnTime(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		minOn  time.Duration
		keptAt time.Duration
	}{
		{"the give-way time", 0, 11 * time.Minute},
		{"a minimum on time", 20 * time.Minute, 18 * time.Minute},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			car := strings.Replace(window("car solar", "car", "11:10"), "  demands:\n", "", 1)
			water := strings.Replace(daytime("water", "heater"), "  demands:\n", "", 1)
			d := newDuoSite(t, t0, car+water, "    - {load: car, demand: car solar}\n    - {load: heater, demand: water}\n",
				protect.Declared{MinOn: c.minOn}, t.TempDir(), func(*device.Declaration) {}, limited((4600+1000)/230.0, 0))
			d.site.SetHouse(simsite.Constant(500))
			d.site.SetSolar(simsite.Constant(12000))
			d.loop.Start()
			if _, heater := d.to(c.keptAt); heater != 2000 {
				t.Errorf("at %v the heater draws %v W, want it still on", c.keptAt, heater)
			}
			car2, heater := d.to(35 * time.Minute)
			d.loop.Stop()
			if car2 != 4600 || heater != 0 {
				t.Errorf("the loads settled at %v W and %v W, want 4600 and 0", car2, heater)
			}
		})
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a running member of a share
// group is not stopped for a member that is off, where the limit holds one of
// their floors and not both.
func TestARunningGroupMemberIsNotStoppedForAnOffMember(t *testing.T) {
	t.Parallel()
	const limit = 1380 + 1150
	p := limitedPairWith(t, limit, window("car solar", "car", "11:10")+daytime("van solar", "van"), "",
		"    - group:\n        - {load: car, demand: car solar}\n        - {load: van, demand: van solar}\n")
	p.within(t, 9*time.Minute, limit)
	car, vanW := p.within(t, 20*time.Minute, limit)
	p.loop.Stop()
	if car != 0 || vanW < 1380 {
		t.Errorf("the loads settled at %v W and %v W, want the van kept running and the car off", car, vanW)
	}
}
