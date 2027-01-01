package loop_test

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// heldCar is how the car takes what it is offered: the share of it, and the
// most it draws whatever it is offered (zero for no limit of its own).
type heldCar struct{ yield, ownW float64 }

// heldDay is one day of the car's 8 kWh demand due at 18:00: the room the
// site's limit leaves it (zero for no limit) and how it takes it.
type heldDay struct {
	roomW float64
	car   heldCar
}

// heldRun is what the days gave: each day's latest start as first shown, and
// whether its deadline was met.
type heldRun struct {
	starts []time.Time
	met    []bool
}

func (r heldRun) misses() (n int) {
	for _, m := range r.met {
		if !m {
			n++
		}
	}
	return n
}

// slowTicks lengthens the decision bound and the grid reading's freshness, so a
// virtual day takes a few hundred decisions.
func slowTicks(text string) string {
	return "tuning:\n  decision_bound: 4m\n  alert_time: 10m\n" + strings.Replace(text, "freshness: 50s", "freshness: 10m", 1)
}

// midDay acts on day i while it runs: to advances the day to an offset from t0,
// and midnight is the offset the day began at.
type midDay func(t *testing.T, i int, d *duo, midnight time.Duration, to func(time.Duration))

// runHeldDays runs each day on the loop restarted over the same state, so each
// may have its own room: under the import cap with 500 W of house load, or,
// with hardA set, under that hard limit of the site, where a day with less than
// the most room has a forced run of the heater holding 2300 W of it. The car
// starts knowing learnedW. Each day begins at midnight, early enough for the
// longest run, so a miss is never from starting the loop too late.
func runHeldDays(t *testing.T, hardA, learnedW float64, days []heldDay, during ...midDay) heldRun {
	t.Helper()
	return runHeldTargets(t, hardA, learnedW, days, nil, during...)
}

// runHeldTargets is runHeldDays with each day's target in kWh, 8 where kwh is
// nil.
func runHeldTargets(t *testing.T, hardA, learnedW float64, days []heldDay, kwh []float64, during ...midDay) heldRun {
	t.Helper()
	dir := knownAt(t, learnedW, 0)
	daily := "  demands:\n    - name: by evening\n      load: car\n      days: [mon, tue, wed, thu, fri, sat, sun]\n" +
		"      from: \"00:00\"\n      until: \"19:00\"\n      target_kwh: 8\n      deadline: \"18:00\"\n"
	var r heldRun
	var d *duo
	for i, day := range days {
		limitA, capW, demands, priority := hardA, 0.0, daily[len("  demands:\n"):], carFirst
		if kwh != nil {
			demands = strings.Replace(demands, "target_kwh: 8", fmt.Sprintf("target_kwh: %g", kwh[i]), 1)
		}
		switch {
		case hardA == 0 && day.roomW > 0:
			capW = day.roomW + 500
		case hardA > 0 && day.roomW < math.Min(4600, hardA*230):
			demands += "  forced_runs:\n    - name: heat\n      load: heater\n      days: [mon, tue, wed, thu, fri, sat, sun]\n" +
				"      from: \"00:00\"\n      until: \"19:00\"\n      power_w: 2000\n"
			priority = "    - {load: heater, demand: heat}\n" + carFirst
		}
		at := time.Duration(i) * 24 * time.Hour
		midnight := at - time.Duration(t0.Hour())*time.Hour
		d = newDuoSite(t, t0.Add(midnight), demands, priority, protect.Declared{}, dir,
			func(*device.Declaration) {}, slowTicks(limited(limitA, capW)))
		d.site.SetHouse(simsite.Constant(500))
		d.site.SetSolar(simsite.Constant(0))
		d.car.SetYield(day.car.yield)
		d.car.Cap(day.car.ownW)
		// The meter is read every 4 minutes until the demand's window has ended.
		to := func(offset time.Duration) {
			stop := d.site.Meter(4*time.Minute, func(site.Reading) { d.loop.Measured() })
			d.clock.Advance(offset - d.clock.Now().Sub(t0))
			stop()
		}
		d.loop.Start()
		to(midnight + 5*time.Minute)
		r.starts = append(r.starts, d.latestStart(t, "car"))
		for _, f := range during {
			f(t, i, d, midnight, to)
		}
		to(at + 8*time.Hour + 5*time.Minute)
		d.loop.Stop()
	}
	recs := d.records(t, "car")
	if len(recs) != len(days) {
		t.Fatalf("records %+v, want one for each of %d days", recs, len(days))
	}
	for _, rec := range recs {
		r.met = append(r.met, rec.Met)
	}
	return r
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD, REQ-LATEST-START-001.C3: a load that
// slows twice misses at most one deadline for each, whatever room the days
// after the second slowdown have: what it managed when late replaces what was
// remembered.
func TestASecondSlowdownMissesOnlyOnce(t *testing.T) {
	t.Parallel()
	high, higher := heldCar{0.9, 3200}, heldCar{0.72, 3200}
	low, lower := heldCar{0.9, 1600}, heldCar{0.698, 1600}
	for _, c := range []struct {
		name string
		days []heldDay
		may  []int // the days, from 0, that may be missed: one for each slowdown
	}{
		{"the slower run at a lower room", []heldDay{{4500, high}, {4500, high}, {4200, high}, {3600, higher}, {4200, higher}}, []int{0, 3}},
		{"the slower run near the remembered share", []heldDay{{2500, low}, {2500, low}, {2000, lower}, {4200, lower}}, []int{0, 2}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := runHeldDays(t, 0, 4600, c.days)
			for i, met := range r.met {
				if !met && !slices.Contains(c.may, i) {
					t.Errorf("met %v, want only days %v (from 0) missed", r.met, c.may)
				}
			}
		})
	}
}

// startAt is the latest start on day i for 8 kWh delivered at w.
func startAt(i int, w float64) time.Time {
	return atLatest(8000, w).Add(time.Duration(i) * 24 * time.Hour)
}

// roomStart is the latest start on day i with nothing remembered: at the
// learned rate, and no faster than the level the room leaves, in steps of
// 115 W.
func roomStart(i int, learnedW, roomW float64) time.Time {
	if roomW > 0 {
		learnedW = math.Min(learnedW, 115*math.Floor(roomW/115))
	}
	return startAt(i, learnedW)
}

func daysOf(car heldCar, rooms ...float64) []heldDay {
	var days []heldDay
	for _, r := range rooms {
		days = append(days, heldDay{r, car})
	}
	return days
}

// heldSequences are the rooms of the days, under the import cap and, "hard",
// under one hard limit of the site (hardA), where the room is what a forced run
// leaves. "unbound" has no limit.
var heldSequences = map[string]struct {
	hardA float64
	rooms []float64
}{
	"same":           {0, []float64{2700, 2700, 2700, 2700}},
	"1500/3000":      {0, []float64{1500, 3000, 1500, 3000, 1500}},
	"2700/4200":      {0, []float64{2700, 4200, 2700, 4200, 2700}},
	"2000/2700":      {0, []float64{2000, 2700, 2000, 2700, 2000}},
	"rising":         {0, []float64{2300, 2900, 3500, 4200}},
	"falling":        {0, []float64{4200, 3500, 2900, 2300}},
	"unbound":        {0, []float64{0, 0, 0}},
	"hard 2760/4600": {22, []float64{2760, 4600, 2760, 4600, 2760}},
	"hard 2300/4600": {20, []float64{2300, 4600, 2300, 4600, 2300}},
	"hard rising":    {22, []float64{2760, 2760, 4600, 4600}},
}

// REQ-LATEST-START-001.C3, DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a load that
// comes to deliver more slowly, by a share of what it is offered, to a fixed
// power or both, misses at most one deadline whatever room the import cap or
// the site's hard limit leaves on later days.
func TestASlowedLoadMissesAtMostOnceWhateverRoomLaterDaysHave(t *testing.T) {
	t.Parallel()
	for _, load := range []struct {
		name string
		car  heldCar
		over []string
	}{
		{"a share", heldCar{0.8, 0}, []string{"1500/3000", "2700/4200", "rising", "unbound", "hard 2300/4600"}},
		{"a fixed power", heldCar{1, 2000}, []string{"same", "1500/3000", "2700/4200", "2000/2700", "falling", "hard 2760/4600", "hard 2300/4600"}},
		{"a share up to a fixed power", heldCar{0.8, 3000}, []string{"2700/4200", "hard rising"}},
	} {
		for _, name := range load.over {
			seq := heldSequences[name]
			t.Run(load.name+", "+name, func(t *testing.T) {
				t.Parallel()
				r := runHeldDays(t, seq.hardA, 4600, daysOf(load.car, seq.rooms...))
				if r.misses() > 1 {
					t.Errorf("met %v, want at most one miss", r.met)
				}
			})
		}
	}
}

// REQ-LATEST-START-001.C3, DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a load that
// has never finished late starts exactly when it would with nothing remembered,
// whether it takes all it is offered, up to its own fixed limit, or a little
// less where the margin covers it.
func TestALoadNeverLateStartsAsWithNothingRemembered(t *testing.T) {
	t.Parallel()
	for _, load := range []struct {
		name     string
		yield    float64
		ownW     float64
		learnedW float64
		over     []string
	}{
		{"at its full rate", 1, 0, 4600, []string{"2700/4200", "2000/2700", "rising", "hard 2300/4600"}},
		{"up to a fixed power", 1, 3680, 3680, []string{"2700/4200", "2000/2700", "rising", "hard 2300/4600"}},
		{"at 93 % of its offer", 0.93, 0, 4600, []string{"2700/4200"}},
	} {
		for _, name := range load.over {
			seq := heldSequences[name]
			t.Run(load.name+", "+name, func(t *testing.T) {
				t.Parallel()
				r := runHeldDays(t, seq.hardA, load.learnedW, daysOf(heldCar{load.yield, load.ownW}, seq.rooms...))
				if r.misses() != 0 {
					t.Fatalf("met %v, want every day: the case proves nothing", r.met)
				}
				for i, got := range r.starts {
					if want := roomStart(i, load.learnedW, seq.rooms[i]); got.Sub(want).Abs() > time.Second {
						t.Errorf("day %d: the latest start is %v, want %v", i+1, got, want)
					}
				}
			})
		}
	}
}

// REQ-LATEST-START-001.C3, DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a load held to
// a fixed power finishes late once, and every later day is met: the next start
// is planned on what it managed, though that was nearly all it was offered.
func TestAFixedPowerNearTheRoomIsLateOnlyOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		ownW  float64
		rooms []float64
	}{
		{"2000 W", 2000, []float64{2185, 4200, 4200}},
		{"1600 W", 1600, []float64{1725, 1725, 4200, 4200}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := runHeldDays(t, 0, 4600, daysOf(heldCar{1, c.ownW}, c.rooms...))
			if r.met[0] || r.misses() != 1 {
				t.Errorf("met %v, want only the first day missed", r.met)
			}
		})
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a later run as large takes the place of
// what is remembered of a late finish once it shows the load can do more: a load that speeds up, and one that tapered once,
// are planned from the room again.
func TestARememberedLateFinishRisesOnceARunShowsMore(t *testing.T) {
	t.Parallel()
	full, slow := heldCar{1, 0}, heldCar{1, 2000}
	for _, c := range []struct {
		name  string
		days  []heldDay
		early float64 // the power day two is planned at
	}{
		{"a speed-up", []heldDay{{4200, slow}, {4200, full}, {4200, full}}, 2000},
		{"a one-off taper", []heldDay{{4200, heldCar{0.5, 0}}, {4200, full}, {4200, full}}, 2070},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := runHeldDays(t, 0, 4600, c.days)
			if got, want := r.starts[1], startAt(1, c.early); got.Sub(want).Abs() > 10*time.Minute {
				t.Errorf("day 2: the latest start is %v, want about %v", got, want)
			}
			if got, want := r.starts[2], roomStart(2, 4600, 4200); got.Sub(want).Abs() > time.Second {
				t.Errorf("day 3: the latest start is %v, want %v", got, want)
			}
		})
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a slowdown first seen on a run at the
// load's full power brings later starts forward too, whatever room they have.
func TestASlowdownSeenAtFullPowerCountsUnderALaterLimit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		car  heldCar
	}{{"a share", heldCar{0.6, 0}}, {"a fixed power", heldCar{1, 2000}}} {
		for _, limit := range []struct {
			name  string
			hardA float64
			rooms []float64
		}{
			{"", 0, []float64{0, 2700, 4200, 2000}},
			{", hard limit", 22, []float64{4600, 2760, 4600, 2760}},
		} {
			t.Run(c.name+limit.name, func(t *testing.T) {
				t.Parallel()
				r := runHeldDays(t, limit.hardA, 4600, daysOf(c.car, limit.rooms...))
				if r.misses() > 1 {
					t.Errorf("met %v, want at most one miss", r.met)
				}
			})
		}
	}
}

// REQ-LATEST-START-001.C3, DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a slowed load
// that partly recovers, seen on a day whose room is all it now takes, is still
// planned no faster than it has delivered since, so it misses only once.
func TestAPartlyRecoveredLoadMissesOnlyOnce(t *testing.T) {
	t.Parallel()
	partly := heldCar{1, 3450}
	for _, c := range []struct {
		name string
		slow heldCar
	}{{"a fixed power", heldCar{1, 1800}}, {"a share", heldCar{0.4, 0}}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := runHeldDays(t, 0, 4600, []heldDay{{4500, c.slow}, {3450, partly}, {4500, partly}, {4500, partly}})
			if r.misses() > 1 || !r.met[2] || !r.met[3] {
				t.Errorf("met %v, want at most one miss, none after the recovery", r.met)
			}
		})
	}
}

// halvesAfter has the car take all it is offered until it has run for after
// from the day's latest start, then half of it: on the days slows says, and on
// the others half or all of it as halved says.
func halvesAfter(after time.Duration, slows func(int) bool, halved bool) midDay {
	return func(t *testing.T, i int, d *duo, _ time.Duration, to func(time.Duration)) {
		if !slows(i) {
			if halved {
				d.car.SetYield(0.5)
			}
			return
		}
		d.car.SetYield(1)
		to(d.latestStart(t, "car").Add(after).Sub(t0))
		d.car.SetYield(0.5)
	}
}

// REQ-LATEST-START-001.C3, DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a load that
// slows partway through a run and stays slow is late on that day alone: the
// start is planned on what it managed at the end of the run, not on the run's
// average.
func TestALoadSlowingPartwayThroughARunIsLateOnlyOnce(t *testing.T) {
	t.Parallel()
	full := heldCar{1, 0}
	for _, c := range []struct {
		name  string
		roomW float64
		car   midDay
	}{
		{"75 minutes into day 1, under a cap", 4200, halvesAfter(75*time.Minute, func(i int) bool { return i == 0 }, true)},
		{"75 minutes into day 1, unlimited", 0, halvesAfter(75*time.Minute, func(i int) bool { return i == 0 }, true)},
		{"40 minutes into every run", 4200, halvesAfter(40*time.Minute, func(int) bool { return true }, false)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := runHeldDays(t, 0, 4600, daysOf(full, c.roomW, c.roomW, c.roomW), c.car)
			if r.met[0] || r.misses() != 1 {
				t.Errorf("met %v, want only the first day missed", r.met)
			}
		})
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a short run at full speed, delivering
// less than the demand, does not stand for it.
func TestAShortTopUpDoesNotRaiseARememberedLateFinish(t *testing.T) {
	t.Parallel()
	slows := halvesAfter(40*time.Minute, func(int) bool { return true }, false)
	topUp := func(t *testing.T, i int, d *duo, midnight time.Duration, to func(time.Duration)) {
		if i != 3 {
			return
		}
		d.car.SetYield(1)
		to(midnight + time.Hour)
		if err := d.loop.Request("car", request.Request{Kind: request.Forced, W: 4600, For: 20 * time.Minute}); err != nil {
			t.Fatal(err)
		}
		to(midnight + 2*time.Hour)
	}
	r := runHeldDays(t, 0, 4600, daysOf(heldCar{1, 0}, 4200, 4200, 4200, 4200, 4200, 4200), topUp, slows)
	if r.met[0] || r.misses() != 1 {
		t.Errorf("met %v, want only the first day missed", r.met)
	}
}

// REQ-LATEST-START-001.C3, DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a met day
// shows what the load does over the energy it delivered and no more: a larger
// demand is still planned on what the late finish managed, so it is met.
func TestAMetSmallerDayDoesNotUndoTheMemoryForALargerOne(t *testing.T) {
	t.Parallel()
	slows := func(t *testing.T, _ int, d *duo, _ time.Duration, to func(time.Duration)) {
		d.car.SetYield(1)
		to(d.latestStart(t, "car").Add(40 * time.Minute).Sub(t0))
		d.car.SetYield(0.45)
	}
	full := heldCar{1, 0}
	r := runHeldTargets(t, 0, 4600, daysOf(full, 4200, 4200, 4200, 4200), []float64{8, 8, 8, 12}, slows)
	if r.met[0] || r.misses() != 1 {
		t.Errorf("met %v, want only the first day missed", r.met)
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a load that tapers at the end of a run,
// late once because it was plugged in late, is planned early for one day of a
// same-sized demand: the next run delivers that much, and the days after are
// planned on what it managed.
func TestATaperingLoadLateForAnotherReasonStartsEarlyOnce(t *testing.T) {
	t.Parallel()
	day := 24 * time.Hour
	taper := func(t *testing.T, i int, d *duo, midnight time.Duration, to func(time.Duration)) {
		d.car.SetYield(1)
		from := d.latestStart(t, "car").Add(90 * time.Minute).Sub(t0)
		if i == 0 {
			// Unplugged until two hours before the deadline.
			d.car.Plug(false)
			to(midnight + 6*time.Hour)
			d.car.Plug(true)
			from = midnight + 7*time.Hour + 30*time.Minute
		}
		to(from)
		d.car.SetYield(0.4)
	}
	r := runHeldDays(t, 0, 4600, daysOf(heldCar{1, 0}, 4200, 4200, 4200), taper)
	if r.met[0] || r.misses() != 1 {
		t.Fatalf("met %v, want only the first day missed", r.met)
	}
	plain := roomStart(0, 4600, 4200)
	if early := plain.Add(day).Sub(r.starts[1]); early < time.Hour {
		t.Errorf("day 2: the latest start is only %v early", early)
	}
	if early := plain.Add(2 * day).Sub(r.starts[2]); early > 45*time.Minute {
		t.Errorf("day 3: the latest start is still %v early", early)
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a slowed load back at its learned rate is
// planned from the room again.
func TestAFullyRecoveredLoadIsPlannedFromTheRoom(t *testing.T) {
	t.Parallel()
	full := heldCar{1, 0}
	for _, c := range []struct {
		name string
		slow heldCar
	}{{"a fixed power", heldCar{1, 1800}}, {"a share", heldCar{0.4, 0}}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := runHeldDays(t, 0, 4600, []heldDay{{4500, c.slow}, {4500, full}, {4500, full}})
			if got, want := r.starts[2], roomStart(2, 4600, 4500); got.Sub(want).Abs() > time.Second {
				t.Errorf("day 3: the latest start is %v, want %v", got, want)
			}
		})
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: the accepted cost. A load that takes a
// steady share of its offer, after a day with less room, starts earlier than it
// needs, until a larger room shows its share again.
func TestASteadyShareLoadStartsEarlyOnceAfterASmallerRoom(t *testing.T) {
	t.Parallel()
	r := runHeldDays(t, 0, 4600, daysOf(heldCar{0.8, 0}, 1500, 4200, 4200))
	for i, w := range []float64{1200, 3312} {
		if got, want := r.starts[i+1], startAt(i+1, w); got.Sub(want).Abs() > 10*time.Minute {
			t.Errorf("day %d: the latest start is %v, want about %v", i+2, got, want)
		}
	}
	if !r.met[1] || !r.met[2] {
		t.Errorf("met %v, want the later days met", r.met)
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD, DEF-HOUSE-LOAD,
// DEF-STALE-MEASUREMENT: a battery reading fallen stale on a discharge leaves
// the house load it hides out of the mean, not counted without the battery. The
// house draws 1500 W, 1000 W of it from the battery; the 4500 W cap then leaves
// 2990 W.
func TestAStaleDischargingBatteryLeavesTheSampleOut(t *testing.T) {
	t.Parallel()
	d := batteryDuo(t, 1500, true)
	d.to(20 * time.Minute)
	d.loop.Stop()
	if got, want := d.latestStart(t, "car"), atLatest(8000, 2990); got.Sub(want).Abs() > time.Second {
		t.Errorf("the latest start is %v, want %v", got, want)
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a sunny day's run, measured only in its
// fast first part and then following surplus, is not taken to show what the
// load does over all it delivered: the next demand with no sun is still planned
// on the late finish, and met.
func TestASunnyRunDoesNotStandForEnergyItDidNotMeasure(t *testing.T) {
	t.Parallel()
	day := 24 * time.Hour
	for _, after := range []float64{2500, 3500} {
		t.Run(fmt.Sprintf("%g W of sun", after), func(t *testing.T) {
			t.Parallel()
			slows := func(t *testing.T, i int, d *duo, midnight time.Duration, to func(time.Duration)) {
				d.car.SetYield(1)
				if i == 1 {
					// Strong sun for half an hour, then less for the rest of the day.
					from := t0.Add(midnight + time.Hour)
					d.site.SetSolar(func(at time.Time) float64 {
						switch {
						case at.Before(from):
							return 0
						case at.Before(from.Add(30 * time.Minute)):
							return 8000
						}
						return after + 500
					})
					// The meter is read often enough for the surplus to count.
					stop := d.site.Meter(20*time.Second, func(site.Reading) { d.loop.Measured() })
					to(midnight + time.Hour + 40*time.Minute)
					d.car.SetYield(0.45)
					to(midnight + 8*time.Hour)
					stop()
					return
				} else {
					to(d.latestStart(t, "car").Add(40 * time.Minute).Sub(t0))
				}
				d.car.SetYield(0.45)
			}
			r := runHeldTargets(t, 0, 4600, daysOf(heldCar{1, 0}, 4200, 4200, 4200), []float64{8, 10, 8}, slows)
			if r.met[0] || r.misses() != 1 {
				t.Errorf("met %v, want only the first day missed; starts %v, a day is %v", r.met, r.starts, day)
			}
		})
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a car off after its cap for
// drawing less has ended starts at what fits beside a forced run under the hard
// limit, and is not asked for more than the gate would pass.
func TestALoadOffAfterACappedRunStartsAtWhatFits(t *testing.T) {
	t.Parallel()
	car := carBehaviour{yield: 1, capW: 2000, slowBy: 1, taperBy: 1}
	res := liveHome(t, home{hardA: 22, days: []homeDay{{car: car, kwh: 8, houseW: 500, forced: true, topUp: 45 * time.Minute}}})
	if got := res[0].slowest; got < 3*time.Hour {
		t.Errorf("the car drew for %v before its deadline, want at least 3h", got)
	}
}
