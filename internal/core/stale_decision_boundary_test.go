package core_test

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
)

// OBL-SAFETY-001.C1: a declared battery's reading as old as its freshness
// bound makes the site's measurements stale, so surplus counts as zero and
// no load is raised, on the restart after a lost link and on the resume of a
// load that stopped by itself, as it is on the other paths; a reading a
// nanosecond inside the bound lets the same surplus raise the load. Surplus
// counting as zero is seen in the binding the decisions report: the stale
// measurements, on every decision while the reading is as old as its bound.
func TestStaleBatteryNeverRaisesOnRestartOrResume(t *testing.T) {
	bcfg := coretest.BatteryCfg(coretest.Cfg)
	bMax := bcfg.Site.Battery.MaxAge
	ages := []time.Duration{bMax, bMax + time.Nanosecond}

	t.Run("restart after a lost link, taken over at the floor", func(t *testing.T) {
		cfg := bcfg
		cfg.LossBound = 30 * time.Second
		floor := cfg.Load.FloorW
		const ticks = 120
		run := func(age time.Duration) (peak float64, stale int) {
			c, d, st := lostAndBack(t, cfg, nil, func(now time.Time) core.Inputs {
				in := drawing(now, 3000)
				in.RunState = protect.Running
				in.Site.Grid = coretest.R(3000-surplusW, now)
				in.Site.Battery = coretest.R(0, now.Add(-age))
				return in
			})
			if d.Command.W() < floor {
				t.Fatalf("setup: on its return %+v, want at least the %v W floor", d, floor)
			}
			st.Command = d.Command
			peak, stale = decidedFrom(c, cfg, st, coretest.At(time.Minute), ticks, 0, func(now time.Time, w float64) core.Inputs {
				in := drawing(now, w)
				in.RunState = protect.Running
				return in
			}, func(in *core.Inputs, now time.Time) { in.Site.Battery = coretest.R(0, now.Add(-age)) })
			return math.Max(peak, d.Command.W()), stale
		}
		if got, stale := run(bMax - time.Nanosecond); got <= floor || stale != 0 {
			t.Fatalf("a battery reading a nanosecond inside its bound left the restarted load at %v W, %d stale decisions: the case proves nothing", got, stale)
		}
		for _, age := range ages {
			// OBL-SAFETY-001.C1: a restart path that left the battery out of the freshness rule raises the load
			got, stale := run(age)
			if got > floor {
				t.Errorf("a battery reading %s old, against a bound of %s, raised the restarted load to %v W (floor %v W)", age, bMax, got, floor)
			}
			if stale != ticks {
				t.Errorf("a battery reading %s old: %d of %d decisions named %s, want every one (surplus counted as zero)", age, stale, ticks, core.BindingStale)
			}
		}
	})

	t.Run("resume of a load that stopped by itself", func(t *testing.T) {
		cfg := coretest.BatteryCfg(retrying())
		const ticks = 60
		run := func(age time.Duration) (resumes int, peak float64, stale int) {
			c, st := running(t, 3000)
			for k := 1; k <= ticks; k++ {
				now := coretest.At(time.Duration(k) * 5 * time.Second)
				w := 0.0 // it stops drawing after the first decision
				if k == 1 {
					w = 3000
				}
				in := drawing(now, w)
				in.Site.Grid = coretest.R(-surplusW, now)
				in.Site.Battery = coretest.R(0, now.Add(-age))
				var d core.Decision
				d, st = c.Decide(cfg, in, st, now)
				if d.Resume {
					resumes++
				}
				if d.Binding == core.BindingStale {
					stale++
				}
				peak = math.Max(peak, d.Command.W())
			}
			return resumes, peak, stale
		}
		if n, _, _ := run(bMax - time.Nanosecond); n == 0 {
			t.Fatal("a battery reading a nanosecond inside its bound never resumed the load: the case proves nothing")
		}
		for _, age := range ages {
			// OBL-SAFETY-001.C1: a resume that counted surplus while the battery's reading is stale is made here
			n, peak, stale := run(age)
			if n != 0 || peak > 3000 {
				t.Errorf("a battery reading %s old, against a bound of %s: %d resumes, peak %v W; want none and never above the standing 3000 W", age, bMax, n, peak)
			}
			if stale < ticks-1 { // the first decision sees the load drawing
				t.Errorf("a battery reading %s old: %d of %d decisions named %s, want the stale measurements named while the load is held", age, stale, ticks, core.BindingStale)
			}
		}
	})
}

// OBL-SAFETY-001.C1: a grid reading that is not a number, infinite, or
// outside its plausible range is stale whatever its age: at the decision step
// it neither starts a load from surplus nor raises a running one, and
// the decision names the stale measurements, where a plausible fresh reading
// of the same surplus starts or raises it, the one at the edge of the range
// included.
func TestUnusableGridReadingNeverStartsOrRaises(t *testing.T) {
	g := coretest.Cfg.Site.Grid
	for _, tc := range []struct {
		name   string
		value  float64
		usable bool
	}{
		{"plausible and fresh", -surplusW, true},
		{"exporting at the edge of its plausible range", g.Min, true},
		{"not a number", math.NaN(), false},
		{"importing infinitely", math.Inf(1), false},
		{"exporting infinitely", math.Inf(-1), false},
		{"exporting beyond its plausible range", g.Min - 1, false},
		{"importing beyond its plausible range", g.Max + 1, false},
	} {
		t.Run("start from surplus, "+tc.name, func(t *testing.T) {
			const ticks = 60
			peak, stale := decidedFrom(safetycheck.New(t), coretest.Cfg, core.State{}, coretest.T0, ticks, 0,
				func(now time.Time, w float64) core.Inputs {
					in := coretest.Fresh(now)
					in.LoadDraw = coretest.R(w, now)
					return in
				}, func(in *core.Inputs, _ time.Time) { in.Site.Grid.Value = tc.value })
			if tc.usable {
				if peak <= 0 || stale != 0 {
					t.Errorf("a usable reading of %v W: peak %v W, %d stale decisions; want the load started", tc.value, peak, stale)
				}
				return
			}
			// OBL-SAFETY-001.C1: a grid check that let a reading outside the plausible range count surplus starts the load
			if peak > 0 {
				t.Errorf("a grid reading of %v W started the load at %v W", tc.value, peak)
			}
			if stale != ticks {
				t.Errorf("a grid reading of %v W: %d of %d decisions named %s, want every one", tc.value, stale, ticks, core.BindingStale)
			}
		})
		t.Run("running load, "+tc.name, func(t *testing.T) {
			const ticks = 120
			l := steadyLoop(t, coretest.Cfg)
			peak, stale := decidedFrom(l.C, coretest.Cfg, l.St, l.Now, ticks, 0, func(now time.Time, w float64) core.Inputs {
				in := coretest.Fresh(now)
				in.LoadDraw = coretest.R(w, now)
				return in
			}, func(in *core.Inputs, _ time.Time) { in.Site.Grid.Value = tc.value })
			if tc.usable {
				if peak <= 2000 || stale != 0 {
					t.Errorf("a usable reading of %v W: peak %v W, %d stale decisions; want the load raised", tc.value, peak, stale)
				}
				return
			}
			// OBL-SAFETY-001.C1: a grid check that let such a reading count surplus raises the running load
			if peak > 2000 {
				t.Errorf("a grid reading of %v W raised the running load to %v W", tc.value, peak)
			}
			if stale != ticks {
				t.Errorf("a grid reading of %v W: %d of %d decisions named %s, want every one", tc.value, stale, ticks, core.BindingStale)
			}
		})
	}
}

// OBL-SAFETY-001.C1: surplus counting as zero is visible in the binding the
// decision reports on the start, raise and resume paths when the grid
// reading is as old as its bound, and not when it is a nanosecond inside it.
func TestStaleGridNamesTheStaleMeasurementsOnEveryPath(t *testing.T) {
	maxAge := coretest.Cfg.Site.Grid.MaxAge
	base := func(now time.Time, w float64) core.Inputs {
		in := coretest.Fresh(now)
		in.LoadDraw = coretest.R(w, now)
		return in
	}
	const ticks = 60
	for _, tc := range []struct {
		name string
		run  func(age time.Duration) (peak float64, stale int)
	}{
		{"start", func(age time.Duration) (float64, int) {
			return decidedFrom(safetycheck.New(t), coretest.Cfg, core.State{}, coretest.T0, ticks, age, base, nil)
		}},
		{"raise", func(age time.Duration) (float64, int) {
			l := steadyLoop(t, coretest.Cfg)
			return decidedFrom(l.C, coretest.Cfg, l.St, l.Now, ticks, age, base, nil)
		}},
		{"resume", func(age time.Duration) (float64, int) {
			cfg := retrying()
			c, st := running(t, 3000)
			var peak float64
			var stale int
			for k := 1; k <= ticks; k++ {
				now := coretest.At(time.Duration(k) * 5 * time.Second)
				w := 0.0
				if k == 1 {
					w = 3000
				}
				in := drawing(now, w)
				in.Site.Grid = coretest.R(-surplusW, now.Add(-age))
				var d core.Decision
				d, st = c.Decide(cfg, in, st, now)
				peak = math.Max(peak, d.Command.W())
				if d.Binding == core.BindingStale {
					stale++
				}
			}
			return peak, stale
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, stale := tc.run(maxAge - time.Nanosecond); stale != 0 {
				t.Errorf("surplus a nanosecond inside the bound: %d decisions named %s, want none", stale, core.BindingStale)
			}
			for _, age := range []time.Duration{maxAge, maxAge + time.Nanosecond} {
				// OBL-SAFETY-001.C1: the decision names the stale measurements while the surplus counts as zero
				if _, stale := tc.run(age); stale < ticks-1 {
					t.Errorf("surplus %s old: %d of %d decisions named %s", age, stale, ticks, core.BindingStale)
				}
			}
		})
	}
}
