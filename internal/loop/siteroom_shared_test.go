package loop_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// limited is the fixture's site under the hard limit in amps and the import
// cap in watts given, each zero for the fixture's own.
func limited(limitA, capW float64) string {
	text := fixture
	if limitA > 0 {
		text = strings.Replace(text, "hard_limit_a: 40", "hard_limit_a: "+strconv.FormatFloat(limitA, 'f', 4, 64), 1)
	}
	return strings.Replace(text, "import_limit_w: 0", "import_limit_w: "+strconv.FormatFloat(capW, 'f', -1, 64), 1)
}

// DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST,
// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: an urgent demand beside a
// forced run runs at the highest level that fits under the hard limit, and is
// off one control step below its floor.
func TestAnUrgentLoadBesideAForcedRunRunsAtWhatFits(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		limitW float64
		car    float64
	}{
		{"positive: room above its floor", 4600 + 2300, 2300},
		{"near-miss: a step below its floor", 4600 + 1380 - 115, 0},
		{"boundary: exactly its floor", 4600 + 1380, 1380},
	} {
		t.Run(c.name, func(t *testing.T) {
			urgent := daytime("car due", "car") + "      target_kwh: 40\n      deadline: \"12:00\"\n"
			p := limitedPairWith(t, c.limitW, urgent, "  forced_runs:\n"+forcedRun("van", "11:00"),
				"    - {load: car, demand: car due}\n    - {load: van, demand: run van}\n")
			p.site.SetSolar(simsite.Constant(0))
			car, van := p.within(t, 15*time.Minute, c.limitW)
			p.loop.Stop()
			if car != c.car || van != 4600 {
				t.Errorf("the urgent car draws %v W and the run %v W, want %v and 4600", car, van, c.car)
			}
		})
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a higher-ranked demand
// whose window ends before the give-way time lowers nothing.
func TestAWantShorterThanTheGiveWayTimeLowersNothing(t *testing.T) {
	t.Parallel()
	const limit = 4600 + 2300
	brief := strings.Replace(window("car solar", "car", "11:10"), `"17:00"`, `"11:11"`, 1)
	p := limitedPairWith(t, limit, brief+daytime("van solar", "van"), "", twoSolar)
	p.within(t, 9*time.Minute, limit)
	for range 40 {
		if _, van := p.within(t, 15*time.Second, limit); van != 4600 {
			t.Fatalf("at %v the van draws %v W, want it left at 4600", p.clock.Now(), van)
		}
	}
	p.loop.Stop()
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: with no surplus to speak
// of, a lower-ranked minimum-power demand takes its room from a higher-ranked
// surplus-drawn load, which keeps its level until the give-way time.
func TestAMinimumPowerDemandTakesRoomFromASurplusLoad(t *testing.T) {
	t.Parallel()
	const limit = 4600
	min := window("van min", "van", "11:10") + "      minimum_power_w: 2300\n"
	p := limitedPairWith(t, limit, daytime("car solar", "car")+min, "",
		"    - {load: car, demand: car solar}\n    - {load: van, demand: van min}\n")
	p.within(t, 9*time.Minute, limit)
	if car, _ := p.within(t, 110*time.Second, limit); car != 4600 {
		t.Errorf("short of the give-way time the car draws %v W, want 4600", car)
	}
	car, van := p.within(t, 10*time.Minute, limit)
	p.loop.Stop()
	if car != 2300 || van != 2300 {
		t.Errorf("the loads settled at %v W and %v W, want 2300 and 2300", car, van)
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a rise in house load that
// leaves import within the cap changes neither load.
func TestAHouseLoadRiseWithinTheImportCapChangesNeitherLoad(t *testing.T) {
	t.Parallel()
	both := daytime("car min", "car") + "      minimum_power_w: 2300\n" + daytime("van min", "van") + "      minimum_power_w: 2300\n"
	text := limited(0, 6000)
	p := newPairOn(t, text+van, both, "", "    - {load: car, demand: car min}\n    - {load: van, demand: van min}\n")
	rise := t0.Add(10 * time.Minute)
	p.site.SetHouse(func(at time.Time) float64 {
		if at.Before(rise) {
			return 500
		}
		return 1300
	})
	p.site.SetSolar(simsite.Constant(0))
	p.loop.Start()
	for i := range 80 {
		car, vanW := p.within(t, 15*time.Second, 9200)
		if i > 8 && (car != 2300 || vanW != 2300) {
			t.Fatalf("at %v the loads draw %v W and %v W, want 2300 each", p.clock.Now(), car, vanW)
		}
	}
	p.loop.Stop()
}

// cappedBeside is the car ranked first and the heater, both on deadlines they
// are urgent for, under the limits given, the car drawing no more than 2000 W.
func cappedBeside(t *testing.T, text string) *duo {
	t.Helper()
	demands := strings.Replace(strings.Replace(evening, "target_kwh: 8", "target_kwh: 60", 1), "  demands:\n", "", 1) +
		strings.Replace(strings.Replace(heaterBy1530, "target_kwh: 4", "target_kwh: 20", 1), `"15:30"`, `"18:00"`, 1)
	d := newDuoSite(t, t0, demands, "    - {load: car, demand: by evening}\n    - {load: heater, demand: water}\n",
		protect.Declared{}, t.TempDir(), func(*device.Declaration) {}, text)
	d.site.SetHouse(simsite.Constant(0))
	d.site.SetSolar(simsite.Constant(0))
	d.car.Cap(2000)
	d.loop.Start()
	return d
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a higher-ranked guaranteed
// draw that draws less than offered leaves the rest, which the load beside
// keeps however long the draw is unchanged. A rise of the tolerance (1.5 A,
// 345 W) keeps it so; a load drawing all it is offered again has its full
// claim back and the other gives way after the give-way time. It holds under the
// hard limit and, between guaranteed draws, under an import cap.
func TestAnUnderdrawingGuaranteedDrawLeavesTheRestUntilItShowsMore(t *testing.T) {
	t.Parallel()
	for _, lim := range []struct {
		name string
		text string
	}{{"hard limit", limited(22, 0)}, {"import cap", limited(0, 5060)}} {
		for _, c := range []struct {
			name   string
			capW   float64
			heater float64
		}{
			{"near-miss: a rise of the tolerance", 2000 + 345, 2000},
			{"positive: it draws all it is offered again", 0, 0},
		} {
			t.Run(lim.name+", "+c.name, func(t *testing.T) {
				d := cappedBeside(t, lim.text)
				for _, at := range []time.Duration{10 * time.Minute, 20 * time.Minute, 30 * time.Minute} {
					if car, heater := d.to(at); car != 2000 || heater != 2000 {
						t.Fatalf("at %v the loads draw %v W and %v W, want 2000 each", at, car, heater)
					}
				}
				d.car.Cap(c.capW)
				_, heater := d.to(45 * time.Minute)
				d.loop.Stop()
				if heater != c.heater {
					t.Errorf("with the car capped at %v W (0 for none) the heater draws %v W, want %v", c.capW, heater, c.heater)
				}
			})
		}
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a holder whose minimum on
// time has not passed keeps its floor until it has, however long the
// higher-ranked demand has waited, and then gives way.
func TestAHolderKeepsItsFloorForItsMinimumOnTime(t *testing.T) {
	t.Parallel()
	due := strings.Replace(strings.Replace(evening, "target_kwh: 8", "target_kwh: 60", 1), `"09:00"`, `"11:05"`, 1)
	water := strings.Replace(strings.Replace(heaterBy1530, "target_kwh: 4", "target_kwh: 20", 1), "  demands:\n", "", 1)
	d := newDuoSite(t, t0, strings.Replace(due, "  demands:\n", "", 1)+water,
		"    - {load: car, demand: by evening}\n    - {load: heater, demand: water}\n",
		protect.Declared{MinOn: 20 * time.Minute}, t.TempDir(), func(*device.Declaration) {}, limited(22, 0))
	d.site.SetHouse(simsite.Constant(0))
	d.site.SetSolar(simsite.Constant(0))
	d.loop.Start()
	if car, heater := d.to(18 * time.Minute); heater != 2000 || car <= 0 || car > 5060-2000 {
		t.Errorf("inside the minimum on time the loads draw %v W and %v W, want the heater kept and the car beside it", car, heater)
	}
	car, heater := d.to(26 * time.Minute)
	d.loop.Stop()
	if heater != 0 || car != 4600 {
		t.Errorf("after the minimum on time the loads draw %v W and %v W, want 4600 and 0", car, heater)
	}
}
