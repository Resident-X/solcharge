package loop_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// learned writes a state directory in which the car is known to deliver its
// full 4600 W.
func learned(t *testing.T, share float64) string {
	t.Helper()
	dir := t.TempDir()
	f, err := state.Empty().With(loop.LearnedRateSection, map[string]deadline.Learner{"car": {Samples: []float64{4600, 4600, 4600}, HeldShare: share}})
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
// only 80 % of what the room allowed is remembered by that share, and the next
// latest start under the cap allows for it: 8 kWh at 80 % of 1955 W is due at
// 12:38:05, an hour and a minute earlier, and is met by a car that slow. With
// room for the load's full power the share moves nothing.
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
		{"near-miss: room for full power", 6000, 5*time.Hour + 39*time.Second, false},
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
