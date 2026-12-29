package loop_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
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

// runHeldDays runs each day on the loop restarted over the same state, so each
// may have its own room: under the import cap with 500 W of house load, or,
// with hardA set, under that hard limit of the site, where a day with less than
// the most room has a forced run of the heater holding 2300 W of it. The car
// starts knowing learnedW.
func runHeldDays(t *testing.T, hardA, learnedW float64, days []heldDay) heldRun {
	t.Helper()
	dir := knownAt(t, learnedW, 0)
	daily := "  demands:\n    - name: by evening\n      load: car\n      days: [mon, tue, wed, thu, fri, sat, sun]\n" +
		"      from: \"09:00\"\n      until: \"19:00\"\n      target_kwh: 8\n      deadline: \"18:00\"\n"
	var r heldRun
	var d *duo
	for i, day := range days {
		limitA, capW, demands, priority := hardA, 0.0, daily[len("  demands:\n"):], carFirst
		switch {
		case hardA == 0 && day.roomW > 0:
			capW = day.roomW + 500
		case hardA > 0 && day.roomW < math.Min(4600, hardA*230):
			demands += "  forced_runs:\n    - name: heat\n      load: heater\n      days: [mon, tue, wed, thu, fri, sat, sun]\n" +
				"      from: \"09:00\"\n      until: \"19:00\"\n      power_w: 2000\n"
			priority = "    - {load: heater, demand: heat}\n" + carFirst
		}
		at := time.Duration(i) * 24 * time.Hour
		d = newDuoSite(t, t0.Add(at), demands, priority, protect.Declared{}, dir,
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
		to(at + 5*time.Minute)
		r.starts = append(r.starts, d.latestStart(t, "car"))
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
// slows twice, first to 90 % and then to 72 % of its offer, both up to 3200 W,
// misses at most one deadline for each, the second on a day with less room: the
// next day is planned at what that run delivered.
func TestASecondSlowdownAtALowerRoomMissesOnlyOnce(t *testing.T) {
	t.Parallel()
	first, second := heldCar{0.9, 3200}, heldCar{0.72, 3200}
	r := runHeldDays(t, 0, 4600, []heldDay{{4500, first}, {4500, first}, {4200, first}, {3600, second}, {4200, second}})
	if !r.met[1] || !r.met[2] || !r.met[4] || r.misses() > 2 {
		t.Errorf("met %v, want at most the first and fourth days missed", r.met)
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a run delivers the remembered share
// again only within half the tolerance of that share, so of a share of 0.4,
// within 0.02. Only then is the remembered power kept; otherwise what the run
// delivered replaces it.
func TestTheSameShareIsJudgedAgainstTheRememberedShare(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		yield float64
		kept  bool
	}{
		{"just inside, below", 0.385, true},
		{"just inside, above", 0.415, true},
		{"just outside, below", 0.375, false},
		{"just outside, above", 0.425, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			f, err := state.Empty().With(loop.LearnedRateSection, map[string]deadline.Learner{
				"car": {Samples: []float64{4600, 4600, 4600}, HeldShare: 0.4, HeldCeilingW: 3000}})
			if err != nil {
				t.Fatal(err)
			}
			if err := state.Write(dir, f); err != nil {
				t.Fatal(err)
			}
			d := cappedDuo(t, dir, 0, 500)
			d.car.SetYield(c.yield)
			d.loop.Start()
			d.to(8 * time.Hour)
			d.loop.Stop()
			if f, err = state.Read(dir); err != nil {
				t.Fatal(err)
			}
			var rates map[string]deadline.Learner
			if ok, err := f.Get(loop.LearnedRateSection, &rates); !ok || err != nil {
				t.Fatalf("no learned rate section: %v %v", ok, err)
			}
			got := rates["car"]
			if math.Abs(got.HeldShare-c.yield) > 0.003 {
				t.Fatalf("the run is remembered at a share of %v, want %v: the case proves nothing", got.HeldShare, c.yield)
			}
			want := 3000.0
			if !c.kept {
				want = 4600 * c.yield
			}
			if math.Abs(got.HeldCeilingW-want) > 20 {
				t.Errorf("the remembered power is %v W, want %v W", got.HeldCeilingW, want)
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

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a load that takes all it is offered, up
// to its own fixed limit, and does not slow starts no earlier than with nothing
// remembered.
func TestALoadThatDoesNotSlowStartsNoEarlier(t *testing.T) {
	t.Parallel()
	for _, load := range []struct {
		name     string
		ownW     float64
		learnedW float64
	}{{"at its full rate", 0, 4600}, {"up to a fixed power", 3680, 3680}} {
		for _, name := range []string{"2700/4200", "2000/2700", "rising", "hard 2300/4600"} {
			seq := heldSequences[name]
			t.Run(load.name+", "+name, func(t *testing.T) {
				t.Parallel()
				r := runHeldDays(t, seq.hardA, load.learnedW, daysOf(heldCar{1, load.ownW}, seq.rooms...))
				if r.misses() != 0 {
					t.Errorf("met %v, want every day", r.met)
				}
				for i, got := range r.starts {
					if want := roomStart(i, load.learnedW, seq.rooms[i]); got.Before(want.Add(-time.Second)) {
						t.Errorf("day %d: the latest start is %v, want no earlier than %v", i+1, got, want)
					}
				}
			})
		}
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: what is remembered of a shortfall goes
// once a run shows otherwise: a load that speeds up, and one that tapered once,
// are planned from the room again.
func TestARememberedShortfallGoesOnceARunShowsOtherwise(t *testing.T) {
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
