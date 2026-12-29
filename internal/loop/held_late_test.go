package loop_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// lateDuo is the car, delivering 80 % of the 1955 W an import cap leaves it,
// with the demand given, due at 18:00, seven hours from now.
func lateDuo(t *testing.T, start time.Time, demand, dir string) *duo {
	t.Helper()
	text := strings.Replace(fixture, "import_limit_w: 0", "import_limit_w: 2500", 1)
	d := newDuoSite(t, start, demand, carFirst, protect.Declared{}, dir, func(*device.Declaration) {}, text)
	d.site.SetHouse(simsite.Constant(500))
	d.site.SetSolar(simsite.Constant(0))
	d.car.SetYield(0.8)
	d.loop.Start()
	return d
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD, DEC-STATE-IN-ONE-ATOMIC-FILE: a load
// remembers what it managed once a deadline passes with its target short and no
// stop in force, and otherwise nothing. The car starts at 13:39 and is short at
// 18:00.
func TestOnlyALateFinishIsRemembered(t *testing.T) {
	t.Parallel()
	const at, after = 6 * time.Hour, 8 * time.Hour
	for _, c := range []struct {
		name       string
		demand     string
		run        func(t *testing.T, d *duo, dir string) *duo
		remembered bool
		judged     bool // whether there is a deadline, not met
	}{
		{"the run still going at the deadline", carEvening, func(_ *testing.T, d *duo, _ string) *duo {
			d.to(after)
			return d
		}, true, true},
		{"the run ended before the deadline", carEvening, func(_ *testing.T, d *duo, _ string) *duo {
			d.to(at)
			d.car.Satisfy(true)
			d.to(after)
			return d
		}, true, true},
		{"the window ending at the deadline", strings.Replace(carEvening, `until: "20:00"`, `until: "18:00"`, 1), func(_ *testing.T, d *duo, _ string) *duo {
			d.to(after)
			return d
		}, true, true},
		{"a restart across the deadline", carEvening, func(t *testing.T, d *duo, dir string) *duo {
			d.to(at)
			d.loop.Stop()
			again := lateDuo(t, t0.Add(after), carEvening, dir)
			again.to(after + time.Minute)
			return again
		}, true, true},
		{"stopped by the household", carEvening, func(t *testing.T, d *duo, _ string) *duo {
			d.to(at)
			if err := d.loop.Request("car", request.Request{Kind: request.Stop}); err != nil {
				t.Fatal(err)
			}
			d.to(after)
			return d
		}, false, true},
		{"a one-off target ended by unplugging before its deadline", strings.Replace(carEvening, "[mon]", "[tue]", 1), func(t *testing.T, d *duo, _ string) *duo {
			if err := d.loop.Request("car", request.Request{Kind: request.Goal, WantWh: 8000, By: t0.Add(7 * time.Hour)}); err != nil {
				t.Fatal(err)
			}
			d.to(at)
			d.car.Plug(false)
			d.to(after)
			return d
		}, false, true},
		{"no deadline", strings.Replace(carEvening, "      deadline: \"18:00\"\n", "      minimum_power_w: 1400\n", 1), func(_ *testing.T, d *duo, _ string) *duo {
			d.to(10 * time.Hour)
			return d
		}, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := knownAt(t, 4600, 0)
			d := c.run(t, lateDuo(t, t0, c.demand, dir), dir)
			d.loop.Stop()
			f, err := state.Read(dir)
			if err != nil {
				t.Fatal(err)
			}
			var rates map[string]deadline.Learner
			if ok, err := f.Get(loop.LearnedRateSection, &rates); !ok || err != nil {
				t.Fatalf("no learned rate section: %v %v", ok, err)
			}
			got := rates["car"]
			var books map[string]deadline.Book
			if _, err := f.Get(loop.DeadlinesSection, &books); err != nil {
				t.Fatal(err)
			}
			unmet := 0
			for _, r := range books["car"].Records {
				if !r.Met {
					unmet++
				}
			}
			for _, p := range books["car"].Pending {
				if !p.Done && (p.Missed || p.Stopped) {
					unmet++
				}
			}
			if c.judged && (unmet != 1 || got.LastRun.W == 0 && got.Held.For == 0) {
				t.Fatalf("book %+v, run %+v: want one deadline not met and a run measured, or the case proves nothing", books["car"], got)
			}
			wantShare, wantW := 0.0, 0.0
			if c.remembered {
				wantShare, wantW = 0.8, 0.8*1955
			}
			if math.Abs(got.HeldShare-wantShare) > 0.02 || math.Abs(got.HeldCeilingW-wantW) > 40 {
				t.Errorf("remembered share %v and power %v W, want %v and %v W", got.HeldShare, got.HeldCeilingW, wantShare, wantW)
			}
		})
	}
}
