package loop_test

import (
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// learned writes a state directory in which the car is known to deliver its
// full 4600 W.
func learned(t *testing.T, share float64) string {
	t.Helper()
	return knownAt(t, 4600, share)
}

// knownAt is learned with the car known to deliver rateW.
func knownAt(t *testing.T, rateW, share float64) string {
	t.Helper()
	dir := t.TempDir()
	f, err := state.Empty().With(loop.LearnedRateSection, map[string]deadline.Learner{"car": {Samples: []float64{rateW, rateW, rateW}, HeldShare: share}})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Write(dir, f); err != nil {
		t.Fatal(err)
	}
	return dir
}

// cappedDuo is the car and an idle heater under the import cap given, the
// car's 8 kWh demand due at 18:00, no solar and a steady house load.
func cappedDuo(t *testing.T, dir string, capW, houseW float64) *duo {
	t.Helper()
	text := strings.Replace(fixture, "import_limit_w: 0", "import_limit_w: "+strconv.FormatFloat(capW, 'f', -1, 64), 1)
	d := newDuoSite(t, t0, evening[len("  demands:\n"):], "    - {load: car, demand: by evening}\n", protect.Declared{}, dir,
		func(*device.Declaration) {}, text)
	d.site.SetHouse(simsite.Constant(houseW))
	d.site.SetSolar(simsite.Constant(0))
	return d
}

// REQ-LATEST-START-001.C3, DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a load that
// has learned its full rate starts for a deadline at the rate the room under
// the import cap leaves it, the cap less the mean house load rounded down to a
// level it can be given: 2500 W less 500 W is 1955 W, 4 h 5 m 32 s of 8 kWh,
// due at 13:39:28 with the 15 minute margin. With room for its full power it
// starts when it would with no cap, at 16:00:39. Each meets the deadline.
func TestTheLatestStartAllowsForTheRoomUnderAnImportCap(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		capW  float64
		start time.Duration
	}{
		{"positive: room between the floor and full power", 2500, 2*time.Hour + 39*time.Minute + 28*time.Second},
		{"near-miss: room for full power", 6000, 5*time.Hour + 39*time.Second},
		{"near-miss: no cap", 0, 5*time.Hour + 39*time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := cappedDuo(t, learned(t, 0), c.capW, 500)
			d.loop.Start()
			if car, _ := d.to(c.start - time.Minute); car != 0 {
				t.Errorf("a minute before the latest start the car draws %v W, want none", car)
			}
			if car, _ := d.to(c.start + time.Minute); car <= 0 {
				t.Errorf("a minute after the latest start the car draws nothing")
			}
			d.to(7*time.Hour + time.Minute)
			d.loop.Stop()
			if recs := d.records(t, "car"); len(recs) != 1 || !recs[0].Met {
				t.Errorf("records %+v, want one, met", recs)
			}
		})
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a run an import cap holds that delivers
// only 80 % of what the room allowed, and so finishes late, is remembered by
// that share, and the next
// latest start under the cap allows for it: 8 kWh at 80 % of 1955 W is due at
// 12:38:05, an hour and a minute earlier, and is met by a car that slow. With
// room for the load's full power the share counts too: 80 % of 4600 W.
func TestASlowRunHeldByTheCapBringsTheNextStartForward(t *testing.T) {
	t.Parallel()
	slow := func(dir string, capW float64) *duo {
		d := cappedDuo(t, dir, capW, 500)
		d.car.SetYield(0.8)
		d.loop.Start()
		return d
	}
	first := learned(t, 0)
	d := slow(first, 2500)
	d.to(8 * time.Hour)
	d.loop.Stop()
	if recs := d.records(t, "car"); len(recs) != 1 || recs[0].Met {
		t.Fatalf("records %+v, want the first deadline missed by the slow car", recs)
	}
	f, err := state.Read(first)
	if err != nil {
		t.Fatal(err)
	}
	var rates map[string]deadline.Learner
	if ok, err := f.Get(loop.LearnedRateSection, &rates); !ok || err != nil {
		t.Fatalf("no learned rate section: %v %v", ok, err)
	}
	share := rates["car"].HeldShare
	if share < 0.77 || share > 0.83 {
		t.Fatalf("the held run is remembered at a share of %v, want 0.8", share)
	}
	for _, c := range []struct {
		name  string
		capW  float64
		start time.Duration
		met   bool
	}{
		{"positive: held by the cap", 2500, time.Hour + 38*time.Minute + 5*time.Second, true},
		{"room for full power", 6000, 4*time.Hour + 34*time.Minute + 34*time.Second, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := learned(t, 0.8)
			d := slow(dir, c.capW)
			if car, _ := d.to(c.start - 2*time.Minute); car != 0 {
				t.Errorf("two minutes before the latest start the car draws %v W, want none", car)
			}
			if car, _ := d.to(c.start + 2*time.Minute); car <= 0 {
				t.Errorf("two minutes after the latest start the car draws nothing")
			}
			d.to(8 * time.Hour)
			d.loop.Stop()
			if recs := d.records(t, "car"); c.met && (len(recs) != 1 || !recs[0].Met) {
				t.Errorf("records %+v, want one, met", recs)
			}
		})
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD, DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST:
// two deadlines whose loads do not fit under the import cap together are both
// met: the start of one leaves time for the other's run. The car needs 8 kWh
// and the heater 4 kWh (2 h at 2000 W) by 18:00, and the cap leaves room for
// only one of them at a time.
func TestTwoDeadlinesThatDoNotFitTogetherAreBothMet(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		capW float64
		limA string
	}{
		{"under the import cap", 5100, "40"},
		{"under the hard limit", 0, "22"},
	} {
		t.Run(c.name, func(t *testing.T) {
			text := strings.Replace(fixture, "import_limit_w: 0", "import_limit_w: "+strconv.FormatFloat(c.capW, 'f', -1, 64), 1)
			text = strings.Replace(text, "hard_limit_a: 40", "hard_limit_a: "+c.limA, 1)
			heaterBy1800 := strings.Replace(heaterBy1530, `"15:30"`, `"18:00"`, 1)
			d := newDuoSite(t, t0, heaterBy1800+evening[len("  demands:\n"):], priorityHeaterFirst, protect.Declared{}, learned(t, 0),
				func(*device.Declaration) {}, text)
			d.site.SetHouse(simsite.Constant(500))
			d.site.SetSolar(simsite.Constant(0))
			d.loop.Start()
			d.to(8 * time.Hour)
			d.loop.Stop()
			for _, name := range []string{"car", "heater"} {
				if recs := d.records(t, name); len(recs) != 1 || !recs[0].Met {
					t.Errorf("%s: records %+v, want one, met", name, recs)
				}
			}
		})
	}
}

// latestStart is the latest start the named load's latest decision shows.
func (d *duo) latestStart(t *testing.T, name string) time.Time {
	t.Helper()
	for _, l := range d.latest.Loads {
		if l.Name == name {
			return l.Progress.LatestStart
		}
	}
	t.Fatalf("no view of %s", name)
	return time.Time{}
}

// siteDuo is the duo on the site under the limits given (zero for none) with
// the policy's demands (and forced runs or cap) and priority, no solar and a
// steady house load, the car knowing its full rate.
func siteDuo(t *testing.T, limitA, capW, houseW float64, demands, priority, dir string) *duo {
	t.Helper()
	d := newDuoSite(t, t0, demands, priority, protect.Declared{}, dir, func(*device.Declaration) {}, limited(limitA, capW))
	d.site.SetHouse(simsite.Constant(houseW))
	d.site.SetSolar(simsite.Constant(0))
	return d
}

// atLatest is the latest start of wh due at 18:00 on the first day at w watts with the 15
// minute margin.
func atLatest(wh, w float64) time.Time {
	return t0.Add(7*time.Hour - 15*time.Minute - time.Duration(wh/w*float64(time.Hour)))
}

const carFirst = "    - {load: car, demand: by evening}\n"

var carEvening = evening[len("  demands:\n"):]

// REQ-LATEST-START-001.C3, DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: the room a
// latest start assumes is the lower of the site's import limit and the policy's
// peak-import cap, less the mean house load and the forced runs on other loads,
// rounded down to a level the load can be given.
func TestTheRoomALatestStartAssumes(t *testing.T) {
	t.Parallel()
	peaks := map[string]float64{"the policy's cap alone": 2500, "both, the policy's lower": 2500, "both, the import limit lower": 6000}
	heaterRun := "  forced_runs:\n    - name: warm\n      load: heater\n      days: [mon]\n      from: \"11:00\"\n      until: \"17:00\"\n      power_w: 2000\n"
	for _, c := range []struct {
		name    string
		capW    float64
		demands string
		atW     float64
	}{
		{"the import limit alone", 2500, carEvening, 1955},
		{"the policy's cap alone", 0, carEvening, 1955},
		{"both, the policy's lower", 6000, carEvening, 1955},
		{"both, the import limit lower", 2500, carEvening, 1955},
		{"boundary: room exactly full power", 5100, carEvening, 4600},
		{"near-miss: a watt less than full power", 5099, carEvening, 4485},
		{"a forced run on the other load is taken off", 4500, carEvening + heaterRun, 1955},
		{"near-miss: the same with no forced run", 4500, carEvening, 3910},
		{"boundary: room exactly the floor", 1880, carEvening, 1380},
		{"room below the floor, planned at the floor", 1500, carEvening, 1380},
		{"house load above the cap, planned at the floor", 400, carEvening, 1380},
	} {
		t.Run(c.name, func(t *testing.T) {
			priority := carFirst
			if strings.Contains(c.demands, "forced_runs") {
				priority += "    - {load: heater, demand: warm}\n"
			}
			d := siteDuo(t, 0, c.capW, 500, c.demands, priority, learned(t, 0))
			d.site.SetPeakCap(peaks[c.name])
			d.loop.Start()
			d.to(5 * time.Minute)
			got := d.latestStart(t, "car")
			d.loop.Stop()
			if want := atLatest(8000, c.atW); got.Sub(want).Abs() > time.Second {
				t.Errorf("the latest start is %v, want %v (8 kWh at %v W)", got, want, c.atW)
			}
		})
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a target that only just fits at the room
// left, its latest start at the first decision, is met.
func TestATargetExactlyReachableAtTheRoomLeftIsMet(t *testing.T) {
	t.Parallel()
	demands := strings.Replace(carEvening, "target_kwh: 8", "target_kwh: 13.19", 1)
	d := siteDuo(t, 0, 2500, 500, demands, carFirst, learned(t, 0))
	d.loop.Start()
	if car, _ := d.to(3 * time.Minute); car != 1955 {
		t.Errorf("the car draws %v W at once, want 1955", car)
	}
	d.to(7*time.Hour + time.Minute)
	if recs := d.records(t, "car"); len(recs) != 1 || !recs[0].Met {
		t.Errorf("records %+v, want one, met", recs)
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: one brief rise in house load does not
// make the demand urgent: the mean over the recent time is what counts.
func TestABriefRiseInHouseLoadDoesNotMakeTheDemandUrgent(t *testing.T) {
	t.Parallel()
	d := siteDuo(t, 0, 2500, 500, carEvening, carFirst, learned(t, 0))
	rise := t0.Add(2 * time.Hour) // the latest start is at 2 h 39 m
	d.site.SetHouse(func(at time.Time) float64 {
		if !at.Before(rise) && at.Before(rise.Add(time.Minute)) {
			return 2400
		}
		return 500
	})
	d.loop.Start()
	if car, _ := d.to(2*time.Hour + 10*time.Minute); car != 0 {
		t.Errorf("after a minute's rise the car draws %v W, want none", car)
	}
	if got := d.latestStart(t, "car"); !got.After(t0.Add(2*time.Hour + 10*time.Minute)) {
		t.Errorf("the latest start is %v, want it still ahead", got)
	}
	d.loop.Stop()
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD, DEC-STATE-IN-ONE-ATOMIC-FILE: after a
// restart within the recent time the latest start is as before it; after a
// longer one it follows the house load read since.
func TestTheLatestStartResumesAfterARestartWithinTheRecentTime(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		after time.Duration
		same  bool
	}{
		{"positive: restarted within the recent time", 62 * time.Minute, true},
		{"near-miss: restarted after it", 100 * time.Minute, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := learned(t, 0)
			d := siteDuo(t, 0, 2500, 500, carEvening, carFirst, dir)
			d.loop.Start()
			d.to(time.Hour)
			before := d.latestStart(t, "car")
			d.loop.Stop()
			again := newDuoSite(t, t0.Add(c.after), carEvening, carFirst, protect.Declared{}, dir, func(*device.Declaration) {}, limited(0, 2500))
			again.site.SetHouse(simsite.Constant(1000))
			again.site.SetSolar(simsite.Constant(0))
			again.loop.Start()
			again.to(c.after + 30*time.Second)
			after := again.latestStart(t, "car")
			again.loop.Stop()
			if same := after.Sub(before).Abs() <= time.Second; same != c.same {
				t.Errorf("the latest start was %v and is %v, want the same %v", before, after, c.same)
			}
		})
	}
}

// startsAgree fails unless today's plan and a preview of the policy as it
// stands give the named load the latest start want.
func startsAgree(t *testing.T, d *duo, name string, want time.Time, demands, priority, limits string) {
	t.Helper()
	reg, err := device.NewRegistry(append(device.Compiled().All(), heater())...)
	if err != nil {
		t.Fatal(err)
	}
	inst, rep := config.Parse([]byte(limits+heaterLoad+"standing_policy:\n  demands:\n"+demands+"  priority:\n"+priority), reg)
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	for what, rows := range map[string][]loop.TodayDemand{"today's plan": d.latest.Today, "a preview": d.loop.PreviewPolicy(inst.Policy())} {
		found := false
		for _, r := range rows {
			if r.Load == name && !r.Deadline.IsZero() {
				found = true
				if r.GridFrom.Sub(want).Abs() > time.Second {
					t.Errorf("%s: %s starts the grid at %v, the decision at %v", name, what, r.GridFrom, want)
				}
			}
		}
		if !found {
			t.Errorf("%s: %s shows no deadline", name, what)
		}
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: today's plan and a preview give the
// same latest start as the decision.
func TestThePlanAndAPreviewGiveTheDecisionsLatestStart(t *testing.T) {
	t.Parallel()
	d := siteDuo(t, 0, 3000, 500, carEvening, carFirst, learned(t, 0))
	d.loop.Start()
	d.to(10 * time.Minute)
	startsAgree(t, d, "car", d.latestStart(t, "car"), carEvening, carFirst, limited(0, 3000))
	d.loop.Stop()
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a load whose surplus demand ranks above
// its deadline demand is planned at the deadline demand's own rank, by today's
// plan and a preview as by the decision: the load begins to draw from the grid
// when both said it would, leaving the higher-ranked heater's run its time.
func TestThePlanAndAPreviewRankADeadlineAsTheDecisionDoes(t *testing.T) {
	t.Parallel()
	demands := window("spare", "car", "09:00") + strings.Replace(carEvening, `"18:00"`, `"17:00"`, 1) + heaterDue("4", "18:00")
	priority := "    - {load: car, demand: spare}\n    - {load: heater, demand: water}\n    - {load: car, demand: by evening}\n"
	d := siteDuo(t, 0, 3000, 500, demands, priority, learned(t, 0))
	d.loop.Start()
	d.to(10 * time.Minute)
	var want time.Time
	for _, r := range d.latest.Today {
		if r.Load == "car" && !r.Deadline.IsZero() {
			want = r.GridFrom
		}
	}
	startsAgree(t, d, "car", want, demands, priority, limited(0, 3000))
	d.to(3 * time.Hour)
	d.loop.Stop()
	if got := d.firstOn("car"); got.Sub(want).Abs() > time.Minute {
		t.Errorf("the car first draws at %v, today's plan and the preview said %v", got, want)
	}
}

// heaterDue is the heater's demand of kwh due at the time given, in a window
// until 20:00.
func heaterDue(kwh, at string) string {
	return strings.Replace(strings.Replace(strings.Replace(heaterBy1530, "target_kwh: 4", "target_kwh: "+kwh, 1), `"15:30"`, `"`+at+`"`, 1), "  demands:\n", "", 1)
}

func bothMet(t *testing.T, d *duo) {
	t.Helper()
	for _, name := range []string{"car", "heater"} {
		if recs := d.records(t, name); len(recs) != 1 || !recs[0].Met {
			t.Errorf("%s: records %+v, want one, met", name, recs)
		}
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: the time left for another load's run is
// the run at the level that load can be given: the car ranked first and due
// first gets 2415 W or so of the room, not what the cap alone would give it, so
// the heater starts early enough for both.
func TestTheLeadIsTheOtherRunAtTheRoomItGets(t *testing.T) {
	t.Parallel()
	demands := strings.Replace(carEvening, `"18:00"`, `"17:00"`, 1) + heaterDue("4", "18:00")
	priority := carFirst + "    - {load: heater, demand: water}\n"
	for _, c := range []struct {
		name        string
		capW, house float64
	}{{"a small cap", 3000, 500}, {"a large house load", 6000, 3500}} {
		t.Run(c.name, func(t *testing.T) {
			d := siteDuo(t, 0, c.capW, c.house, demands, priority, learned(t, 0))
			d.loop.Start()
			d.to(8 * time.Hour)
			bothMet(t, d)
		})
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: where both loads fit together neither
// starts earlier than with no limit; where they are only just reachable one
// after the other both are met.
func TestDeadlinesThatFitTogetherStartNoEarlier(t *testing.T) {
	t.Parallel()
	demands := carEvening + heaterDue("4", "18:00")
	starts := func(limitA, capW float64) (car, heater time.Time) {
		d := siteDuo(t, limitA, capW, 500, demands, priorityHeaterFirst, learned(t, 0))
		d.loop.Start()
		d.to(5 * time.Minute)
		car, heater = d.latestStart(t, "car"), d.latestStart(t, "heater")
		d.loop.Stop()
		return car, heater
	}
	car, heat := starts(0, 0)
	for name, lim := range map[string][2]float64{"the import cap": {0, 4600 + 2000 + 500}, "the hard limit": {31, 0}} {
		if c, h := starts(lim[0], lim[1]); !c.Equal(car) || !h.Equal(heat) {
			t.Errorf("both fitting under %s the latest starts are %v and %v, want %v and %v", name, c, h, car, heat)
		}
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: two deadlines only just reachable one
// after the other under a site limit are both met.
func TestDeadlinesOnlyJustReachableOneAfterTheOtherAreBothMet(t *testing.T) {
	t.Parallel()
	// 7 h from 11:00, less the margin and the heater's 2 h, is 4 h 45 m of
	// the car's run at the room left.
	for _, c := range []struct {
		name         string
		limitA, capW float64
		carKWh       string
	}{
		{"under the import cap", 0, 3000, "11.45"},
		{"under the hard limit", 11, 0, "12.0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			demands := strings.Replace(carEvening, "target_kwh: 8", "target_kwh: "+c.carKWh, 1) + heaterDue("4", "18:00")
			d := siteDuo(t, c.limitA, c.capW, 500, demands, priorityHeaterFirst, learned(t, 0))
			d.loop.Start()
			d.to(8 * time.Hour)
			bothMet(t, d)
		})
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD,
// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: the lower-ranked load, due
// later, already holds the room when the higher-ranked demand reaches its
// latest start: both are met.
func TestALaterLoadHoldingTheRoomAndTheEarlierOneAreBothMet(t *testing.T) {
	t.Parallel()
	demands := carEvening + heaterDue("8", "19:00")
	priority := carFirst + "    - {load: heater, demand: water}\n"
	for _, c := range []struct {
		name         string
		limitA, capW float64
	}{{"under the import cap", 0, 3000}, {"under the hard limit", 11, 0}} {
		t.Run(c.name, func(t *testing.T) {
			d := siteDuo(t, c.limitA, c.capW, 500, demands, priority, learned(t, 0))
			d.loop.Start()
			d.to(time.Hour)
			start := d.latestStart(t, "car")
			if _, heat := d.to(start.Add(-time.Minute).Sub(t0)); heat != 2000 {
				t.Fatalf("before the car's latest start the heater draws %v W, want it holding the room", heat)
			}
			d.to(9 * time.Hour)
			bothMet(t, d)
		})
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD, REQ-LATEST-START-001.C3: a remembered
// share counts whatever room the start has, a forced run on another load
// leaving it or not: beside a 2000 W run under 20 A the car has 2300 W (the run
// counted at the heater's 10 A), and at a share of 0.8 starts for 8 kWh as at
// 1840 W; with room for its full 4600 W, as at 3680 W.
func TestAHeldShareCountsWhereAForcedRunHoldsTheRoom(t *testing.T) {
	t.Parallel()
	run := "  forced_runs:\n    - name: heat\n      load: heater\n      days: [mon]\n      from: \"09:00\"\n      until: \"19:00\"\n      power_w: 2000\n"
	priority := "    - {load: heater, demand: heat}\n" + carFirst
	for _, c := range []struct {
		name           string
		limitA         float64
		demands, order string
		atW            float64
	}{
		{"positive: the run leaves less than the car's most", 20, carEvening + run, priority, 2300 * 0.8},
		{"boundary: the run leaves exactly its most", 30, carEvening + run, priority, 4600 * 0.8},
		{"a step less than its most", 6785.0 / 230, carEvening + run, priority, 4485 * 0.8},
		{"no run", 20, carEvening, carFirst, 4600 * 0.8},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := siteDuo(t, c.limitA, 0, 500, c.demands, c.order, learned(t, 0.8))
			d.loop.Start()
			d.to(time.Minute)
			d.loop.Stop()
			want := atLatest(8000, c.atW)
			if got := d.latestStart(t, "car"); got.Sub(want).Abs() > time.Second {
				t.Errorf("the latest start is %v, want %v", got, want)
			}
		})
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD, REQ-LATEST-START-001.C3: a load held by
// a site limit that comes to deliver more slowly misses at most once: what it
// managed when late brings every later start forward. One that does not slow
// starts no earlier on the days after. A forced run on another load holding the
// room under the hard limit counts as a site limit holding the load.
func TestASlowedLoadMissesAtMostOneDeadline(t *testing.T) {
	if testing.Short() {
		// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: slow, several virtual days.
		t.Skip("slow: six cases of three virtual days; runs in the daily full run and on demand")
	}
	t.Parallel()
	demands := strings.Replace(carEvening, "days: [mon]", "days: [mon, tue, wed]", 1)
	forced := demands + "  forced_runs:\n    - name: heat\n      load: heater\n      days: [mon, tue, wed]\n      from: \"09:00\"\n      until: \"19:00\"\n      power_w: 2000\n"
	for _, c := range []struct {
		name         string
		limitA, capW float64
		house, atW   float64
		yield        float64
		firstDayMiss bool
		share        float64
		exact        bool
		forced       bool
	}{
		{"import cap with house load", 0, 2500, 500, 1955, 0.8, true, 0.8, false, false},
		{"import cap without house load", 0, 2000, 0, 1955, 0.8, true, 0.8, false, false},
		{"hard limit", 11, 0, 500, 2530, 0.8, true, 0.8, false, false},
		{"boundary: only just reachable after the slowdown", 0, 2500, 500, 1955, 0.61, true, 0.61, false, false},
		{"near-miss: it does not slow", 0, 2500, 500, 1955, 1, false, 1, true, false},
		{"hard limit beside a forced run", 20, 0, 500, 2300, 0.8, true, 0.8, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			policy, priority := demands, carFirst
			if c.forced {
				policy, priority = forced, "    - {load: heater, demand: heat}\n"+carFirst
			}
			d := siteDuo(t, c.limitA, c.capW, c.house, policy, priority, learned(t, 0))
			d.car.SetYield(c.yield)
			// Days at a time, the meter read every 30 s, inside its 50 s
			// freshness.
			to := func(offset time.Duration) {
				stop := d.site.Meter(30*time.Second, func(site.Reading) { d.loop.Measured() })
				d.clock.Advance(offset - d.clock.Now().Sub(t0))
				stop()
			}
			d.loop.Start()
			// 10:00 local on Tuesday and Wednesday, the demand's window open.
			for _, at := range []time.Duration{23 * time.Hour, 47 * time.Hour} {
				to(at)
				want := atLatest(8000, c.atW*c.share).Add(at + time.Hour)
				// A share is read from a whole run, so to a few minutes.
				slack := 20 * time.Minute
				if c.exact {
					slack = time.Second
				}
				if got := d.latestStart(t, "car"); got.Sub(want).Abs() > slack {
					t.Errorf("at %v the latest start is %v, want about %v", at, got, want)
				}
			}
			to(56 * time.Hour)
			recs := d.records(t, "car")
			if len(recs) != 3 || recs[0].Met == c.firstDayMiss || !recs[1].Met || !recs[2].Met {
				t.Errorf("records %+v, want three, the first missed %v, the later met", recs, c.firstDayMiss)
			}
		})
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD, REQ-LATEST-START-001.C3: the share a
// held run delivered is of the energy the room allowed, so a load already
// learned to deliver less than it is commanded is not discounted twice. The
// car is learned at 3680 W and the 4700 W cap leaves it 4140 W, above that and
// below its most. One that draws no more than its own 3680 W, and never slows,
// starts on the second day as on the first. One that delivers 75 % of whatever
// it is commanded delivers 3105 W in that room, and the second day is planned
// at that, not at 75 % of its learned rate.
func TestALoadThatAlwaysDeliversLessIsNotDiscountedTwice(t *testing.T) {
	t.Parallel()
	demands := strings.Replace(carEvening, "days: [mon]", "days: [mon, tue]", 1)
	for _, c := range []struct {
		name       string
		ownW       float64
		yield      float64
		share, atW float64
	}{
		{"its own draw limit", 3680, 1, 0, 3680},
		{"its own losses", 0, 0.75, 0.75, 3105},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := knownAt(t, 3680, 0)
			d := siteDuo(t, 0, 4700, 500, demands, carFirst, dir)
			d.car.Cap(c.ownW)
			d.car.SetYield(c.yield)
			d.loop.Start()
			// The meter is read every 30 s, inside its 50 s freshness, to
			// 10:00 local on Tuesday, the demand's window open.
			stop := d.site.Meter(30*time.Second, func(site.Reading) { d.loop.Measured() })
			d.clock.Advance(23*time.Hour - d.clock.Now().Sub(t0))
			stop()
			got := d.latestStart(t, "car")
			d.loop.Stop()
			f, err := state.Read(dir)
			if err != nil {
				t.Fatal(err)
			}
			var rates map[string]deadline.Learner
			if ok, err := f.Get(loop.LearnedRateSection, &rates); !ok || err != nil {
				t.Fatalf("no learned rate section: %v %v", ok, err)
			}
			if share := rates["car"].HeldShare; math.Abs(share-c.share) > 0.02 {
				t.Fatalf("the held run is remembered at a share of %v, want about %v: the case proves nothing", share, c.share)
			}
			// A share is read from a whole run, so to a few minutes.
			if want := atLatest(8000, c.atW).Add(24 * time.Hour); got.Sub(want).Abs() > 5*time.Minute {
				t.Errorf("on the second day the latest start is %v, want about %v", got, want)
			}
		})
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: the share moves the start only where
// the room times it is below the learned rate. Learned at 3680 W with 4140 W
// of room, a share of eight ninths allows exactly that.
func TestAHeldShareMovesTheStartOnlyBelowTheLearnedRate(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		share, atW float64
	}{
		{"boundary: room times share is the learned rate", 3680.0 / 4140, 3680},
		{"near-miss: just above it", 0.9, 3680},
		{"positive: below it", 0.85, 4140 * 0.85},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := siteDuo(t, 0, 4700, 500, carEvening, carFirst, knownAt(t, 3680, c.share))
			d.loop.Start()
			d.to(time.Minute)
			d.loop.Stop()
			want := atLatest(8000, c.atW)
			if got := d.latestStart(t, "car"); got.Sub(want).Abs() > time.Second {
				t.Errorf("the latest start is %v, want %v", got, want)
			}
		})
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a preview of a reordered policy gives
// the latest start the decision gives once that policy is in force, at the
// ranks the previewed policy sets.
func TestAPreviewOfAReorderedPolicyRanksUnderIt(t *testing.T) {
	t.Parallel()
	demands := strings.Replace(carEvening, `"18:00"`, `"17:00"`, 1) + heaterDue("4", "18:00")
	first := "    - {load: car, demand: by evening}\n    - {load: heater, demand: water}\n"
	reordered := "    - {load: heater, demand: water}\n    - {load: car, demand: by evening}\n"
	start := func(priority string) (*duo, time.Time) {
		d := siteDuo(t, 0, 3000, 500, demands, priority, learned(t, 0))
		d.loop.Start()
		d.to(10 * time.Minute)
		return d, d.latestStart(t, "car")
	}
	other, want := start(reordered)
	other.loop.Stop()
	d, was := start(first)
	defer d.loop.Stop()
	if was.Equal(want) {
		t.Fatalf("both orders start the car at %v: the case cannot tell them apart", was)
	}
	reg, err := device.NewRegistry(append(device.Compiled().All(), heater())...)
	if err != nil {
		t.Fatal(err)
	}
	inst, rep := config.Parse([]byte(limited(0, 3000)+heaterLoad+"standing_policy:\n  demands:\n"+demands+"  priority:\n"+reordered), reg)
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	for _, r := range d.loop.PreviewPolicy(inst.Policy()) {
		if r.Load == "car" && !r.Deadline.IsZero() {
			if r.GridFrom.Sub(want).Abs() > time.Second {
				t.Errorf("the preview starts the grid at %v, the decision under that order at %v", r.GridFrom, want)
			}
			return
		}
	}
	t.Error("the preview shows no deadline for the car")
}

// DEF-HOUSE-LOAD, DEF-STALE-MEASUREMENT: a stale battery reading is no part of
// the mean house load. The battery discharges 1000 W, then idles; where its
// reading fell silent on the discharge the mean is still the 500 W house load,
// and the start is planned at the room that leaves under the 4500 W cap.
func TestAStaleBatteryReadingDoesNotShiftTheHouseLoad(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		silent bool
	}{
		{"positive: the reading is stale", true},
		{"near-miss: the reading is fresh", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := batteryDuo(t, 500, c.silent)
			d.site.SetBattery(simsite.Constant(0))
			// Past the recent time the mean is taken over.
			d.to(time.Hour)
			d.loop.Stop()
			want := atLatest(8000, 3910)
			if got := d.latestStart(t, "car"); got.Sub(want).Abs() > time.Second {
				t.Errorf("the latest start is %v, want %v", got, want)
			}
		})
	}
}

// batteryDuo is the car under a 4500 W cap with a battery discharging 1000 W,
// run for ten minutes; where silent, the battery's reading then falls silent.
func batteryDuo(t *testing.T, houseW float64, silent bool) *duo {
	t.Helper()
	text := strings.Replace(limited(0, 4500), "ocpp:\n", batteryBlock+"ocpp:\n", 1)
	d := newDuoSite(t, t0, carEvening+"      from_battery: false\n", carFirst, protect.Declared{}, learned(t, 0), func(*device.Declaration) {}, text)
	d.site.SetHouse(simsite.Constant(houseW))
	d.site.SetSolar(simsite.Constant(0))
	d.site.SetBattery(simsite.Constant(1000))
	if silent {
		d.site.SetMeterFaults([]simsite.MeterFault{{Kind: simsite.FaultSilent, From: t0.Add(10 * time.Minute), To: t0.Add(2 * time.Hour), Target: simsite.TargetBattery}})
	}
	d.loop.Start()
	d.to(10 * time.Minute)
	return d
}
