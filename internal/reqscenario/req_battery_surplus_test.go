package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// The site battery is watched and never commanded: a scenario sets what it
// does (it charges from what the site would otherwise export, constantly, or
// discharges) and judges only what the load's command does. No battery
// threshold is configured, so the battery makes no claim on surplus and its
// charging is offered to loads at once.

var withBattery = rs.Setup{Battery: true}

// REQ-BATTERY-SURPLUS-001.C1: with the grid connection balanced and the
// battery charging, loads are offered the battery's charging power as
// surplus. A battery taking all the site's solar, which leaves the grid
// balanced, lets the load start (positive) and rise as that power allows; the
// same site with the load started on the power that just carries its floor
// starts it at the floor (boundary), and a watt less does not (near-miss).
func TestBatteryChargingIsOfferedAsSurplus(t *testing.T) {
	p := rs.New(t, withBattery).Params()
	run := func(surplus float64) *rs.Rig {
		r := rs.New(t, withBattery)
		r.BatteryYields(2*p.MaxW, 0) // takes whatever the loads leave
		r.SetSurplus(surplus)
		r.Run(6 * time.Minute)
		return r
	}
	t.Run("positive", func(t *testing.T) {
		if r := run(3000); r.LevelW() <= p.FloorW {
			t.Errorf("a battery charging at 3000 W with the grid balanced left the load at %v W, want it started and above its floor %v W", r.LevelW(), p.FloorW)
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		if r := run(carryW(p) - 1); maxLevel(r) != 0 {
			t.Errorf("a battery charging at a watt less than carries the floor started the load at %v W", maxLevel(r))
		}
	})
	t.Run("boundary", func(t *testing.T) {
		if r := run(carryW(p)); r.LevelW() != p.FloorW {
			t.Errorf("a battery charging at exactly what carries the floor left the load at %v W, want %v W", r.LevelW(), p.FloorW)
		}
	})
}

// REQ-BATTERY-SURPLUS-001.C2: while the battery discharges, no load's
// surplus-drawn power is raised, and surplus-drawn power is reduced as it
// would be for the same grid import. A load settled on surplus is not raised
// when more solar comes while the battery discharges, a watt or hundreds
// (positive and boundary), and is when the battery is idle or charging
// (near-miss); a load is cut by a discharge as it is by the same power of
// grid import, one watt included (positive and boundary).
func TestBatteryDischargeNeverRaisesAndReducesAsImportWould(t *testing.T) {
	settle := func(t *testing.T) (*rs.Rig, float64) {
		r := rs.New(t, withBattery)
		r.SetSurplus(3000)
		r.Run(5 * time.Minute)
		return r, r.LevelW()
	}
	for _, c := range []struct {
		name     string
		batteryW float64
		raisesTo bool
	}{
		{"positive discharging", 300, false},
		{"boundary one watt of discharge", 1, false},
		{"near-miss not discharging", 0, true},
		{"near-miss charging", -300, true},
	} {
		t.Run("no raise/"+c.name, func(t *testing.T) {
			r, level := settle(t)
			r.SetBattery(c.batteryW)
			r.SetSurplus(6000)
			r.Run(5 * time.Minute)
			if raised := r.LevelW() > level; raised != c.raisesTo {
				t.Errorf("with the battery at %v W (negative: charging) and more solar the load went from %v W to %v W, raised=%v, want %v", c.batteryW, level, r.LevelW(), raised, c.raisesTo)
			}
		})
	}
	for _, c := range []struct {
		name     string
		batteryW float64
		cut      bool
	}{
		{"positive", 300, true},
		{"boundary one watt", 1, true},
		{"near-miss not discharging", 0, false},
	} {
		t.Run("cut/"+c.name, func(t *testing.T) {
			r, level := settle(t)
			// the house's draw beside the load is covered by the battery: the grid
			// shows none of it, the same power as import on a site without one
			r.SetBattery(c.batteryW)
			r.SetSurplus(level - c.batteryW)
			from := r.Elapsed()
			r.Run(3 * time.Minute)
			_, cut := firstChange(r, from, func(w float64) bool { return w < level })
			if cut != c.cut {
				t.Errorf("a battery discharging %v W cut=%v, want %v", c.batteryW, cut, c.cut)
			}
			if c.cut {
				// reduced as the same grid import is, on a site without a battery
				ref := rs.New(t, rs.Setup{})
				ref.SetSurplus(3000)
				ref.Run(5 * time.Minute)
				ref.SetSurplus(level - c.batteryW)
				ref.Run(3 * time.Minute)
				if !sameCommands(r, ref) {
					t.Errorf("a discharge of %v W was reduced as %v, the same grid import is as %v", c.batteryW, r.Changes(), ref.Changes())
				}
			}
		})
	}
}

// REQ-BATTERY-SURPLUS-001.C3: while the battery's measurement is stale,
// surplus is treated as zero. With the battery's reading never arriving the
// load is not started on ample surplus (positive); with it arriving it is
// (near-miss); a gap in the reading inside the freshness bound leaves the start
// where it was, and one reaching it breaks the run of surplus and delays it
// (boundary). A load running when the reading stops is held at its floor once
// the bound has passed and not raised.
func TestAStaleBatteryMeasurementMakesSurplusZero(t *testing.T) {
	p := rs.New(t, withBattery).Params()
	startWith := func(silence time.Duration) *rs.Rig {
		r := rs.New(t, withBattery)
		r.SetSurplus(3000)
		r.Run(every)
		if silence > 0 {
			r.SilenceBattery(true)
			r.Run(silence)
			r.SilenceBattery(false)
		}
		r.Run(6 * time.Minute)
		return r
	}
	t.Run("positive", func(t *testing.T) {
		r := rs.New(t, withBattery)
		r.SilenceBattery(true)
		r.SetSurplus(3000)
		r.Run(6 * time.Minute)
		if maxLevel(r) != 0 {
			t.Errorf("the load was started at %v W with no fresh battery measurement", maxLevel(r))
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		if r := startWith(0); r.LevelW() == 0 {
			t.Errorf("the load was not started with a fresh battery measurement")
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// a gap that leaves the reading's age under the bound, and one that
		// brings it to the bound, which is stale
		inside, at := startWith(p.GapBound-every), startWith(p.GapBound)
		in, _ := startedAt(inside)
		out, _ := startedAt(at)
		if in != every+p.StartTime {
			t.Errorf("a gap in the battery's reading inside the freshness bound started the load at %v, want %v: where it started with no gap", in, every+p.StartTime)
		}
		if out <= in {
			t.Errorf("a gap that brought the battery's reading to the freshness bound %v started the load at %v, want it later than %v", p.SiteFreshness, out, in)
		}
	})
	t.Run("running load", func(t *testing.T) {
		r := rs.New(t, withBattery)
		r.SetSurplus(3000)
		r.Run(5 * time.Minute)
		level, from := r.LevelW(), r.Elapsed()
		r.SilenceBattery(true)
		r.SetSurplus(6000)
		r.Run(2 * p.SiteFreshness)
		at, ok := firstChange(r, from, func(w float64) bool { return w <= p.FloorW })
		if !ok || at-from > p.SiteFreshness+every || maxLevel(r) > level {
			t.Errorf("with the battery's reading stopped the load went to the floor at %v (%v) and reached %v W, want the floor within %v of the last reading and no higher than %v W", at-from, ok, maxLevel(r), p.SiteFreshness, level)
		}
	})
}

// REQ-BATTERY-SURPLUS-001.C4: with a battery that keeps charging at the same
// rate when loads draw more, no load is held, beyond the configured floor-hold
// import and time bounds, at a level that keeps the grid connection importing
// beyond entitlement. A battery taking all the solar at a constant rate leaves
// each watt the load draws as import: the load is stopped by the import bound
// (positive); a battery that yields, as most do, leaves it none and the load
// runs on (near-miss); a constant rate that leaves exactly the floor to the
// load runs it on, and a watt more of it stops the load, by the time bound
// (boundary).
func TestABatteryThatDoesNotYieldCausesNoImportBeyondTheBounds(t *testing.T) {
	p := rs.New(t, withBattery).Params()
	const solar = 3000.0
	run := func(t *testing.T, battery func(r *rs.Rig), d time.Duration) *rs.Rig {
		r := rs.New(t, withBattery)
		battery(r)
		r.SetSurplus(solar)
		r.Run(d)
		return r
	}
	t.Run("positive", func(t *testing.T) {
		r := run(t, func(r *rs.Rig) { r.SetBattery(-solar) }, 10*time.Minute)
		start, ok := startedAt(r)
		off, stopped := firstChange(r, start, isOff)
		bound := time.Duration(p.FloorHoldImportWh * 3600 / p.FloorW * float64(time.Second))
		if !ok || !stopped || off-start > bound+5*every {
			t.Errorf("a load started at %v (%v) importing every watt it drew was stopped at %v (%v), want within the import bound's %v at its floor and a few measurements", start, ok, off, stopped, bound)
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		r := run(t, func(r *rs.Rig) { r.BatteryYields(solar, 0) }, 15*time.Minute)
		if r.LevelW() == 0 || maxLevel(r) == 0 {
			t.Errorf("a load beside a battery that yields was at %v W, want it running", r.LevelW())
		}
		if _, stopped := firstChange(r, 0, isOff); stopped {
			t.Errorf("a load beside a battery that yields was stopped")
		}
	})
	t.Run("boundary", func(t *testing.T) {
		leavesFloor := solar - p.FloorW // the battery's rate that leaves the load exactly its floor
		r := run(t, func(r *rs.Rig) { r.SetBattery(-leavesFloor) }, p.FloorHoldTime+4*time.Minute)
		if _, stopped := firstChange(r, 0, isOff); stopped || r.LevelW() == 0 {
			t.Errorf("a constant battery that leaves the load its floor stopped it (level %v W)", r.LevelW())
		}
		r = run(t, func(r *rs.Rig) { r.SetBattery(-(leavesFloor + 1)) }, p.FloorHoldTime+4*time.Minute)
		start, _ := startedAt(r)
		off, stopped := firstChange(r, start, isOff)
		if !stopped || off-start > p.FloorHoldTime+2*time.Minute {
			t.Errorf("a constant battery that leaves the load a watt under its floor stopped it at %v (%v), want within the time bound %v of its start at %v, allowing the spell its minute or so to begin", off, stopped, p.FloorHoldTime, start)
		}
	})
}

// OBL-SAFETY-001.C1, DEF-STALE-MEASUREMENT: a running load is not raised while
// the battery's power reading is as old as its own configured freshness bound,
// a reading exactly at its bound being stale; the same surplus raises it when
// the reading is one measurement inside the bound. The surplus rises and the
// battery's reading then goes quiet for the given number of meter intervals,
// the grid's measurements arriving throughout; the state of charge, which
// surplus does not depend on, is not part of it.
//   - Positive: a reading silent for longer than the bound leaves the load
//     unraised until a fresh reading has come and the surplus has persisted again.
//   - Near-miss: a reading silent to one measurement inside the bound leaves the
//     load running and the surplus raises it at the first measurement after.
//   - Boundary: a reading silent until it is exactly as old as the bound is
//     stale at that decision, which no raise follows, the load going to its
//     floor, where one measurement less raised it.
func TestARunningLoadIsNotRaisedWhileTheBatteryReadingIsAsOldAsItsBound(t *testing.T) {
	p := rs.New(t, withBattery).Params()
	if p.BatteryFreshness%every != 0 || p.BatteryFreshness < 3*every {
		t.Fatalf("the battery's freshness bound %v leaves no measurement inside it at %v", p.BatteryFreshness, every)
	}
	// quiet runs a load settled on surplus, raises the surplus by more than the
	// hysteresis (evidence for it is the least the configuration asks), silences
	// the battery's reading for k meter intervals and lets the load run on.
	quiet := func(t *testing.T, k int) (r *rs.Rig, x time.Duration, level float64) {
		t.Helper()
		r = rs.New(t, withBattery)
		r.SetSurplus(3000)
		r.Run(5 * time.Minute)
		x, level = r.Elapsed(), r.LevelW()
		if level < p.FloorW {
			t.Fatalf("the load is at %v W before the surplus rises, want it running", level)
		}
		r.SetSurplus(3000 + 5*p.StepW + p.HysteresisW)
		r.SilenceBattery(true)
		r.Run(time.Duration(k) * every)
		r.SilenceBattery(false)
		r.Run(150 * time.Second)
		return r, x, level
	}
	firstRaise := func(r *rs.Rig, x time.Duration, level float64) (time.Duration, bool) {
		return firstChange(r, x, func(w float64) bool { return w > level })
	}
	inside, atBound := int(p.BatteryFreshness/every)-1, int(p.BatteryFreshness/every)
	t.Run("near-miss: a reading one measurement inside the bound at its resumption raises the load", func(t *testing.T) {
		r, x, level := quiet(t, inside)
		at, ok := firstRaise(r, x, level)
		if !ok || at-x > time.Duration(inside+1)*every+every {
			t.Errorf("raised at %v after the surplus rose (seen %v), want within a measurement or two of the reading's return at %v", at-x, ok, time.Duration(inside)*every)
		}
		if decidedStale(r) {
			t.Errorf("the decision was set by stale measurements with the reading never older than %v", time.Duration(inside)*every)
		}
		if at, cut := firstChange(r, x, func(w float64) bool { return w < level }); cut {
			t.Errorf("the load was lowered to below %v W at %v with the battery's reading inside its bound", level, at-x)
		}
	})
	t.Run("boundary: a reading exactly as old as the bound is stale and no raise follows it", func(t *testing.T) {
		r, x, level := quiet(t, atBound)
		stale, ok := firstStaleAfter(r, r.Epoch().Add(x))
		if want := r.Epoch().Add(x + p.BatteryFreshness); !ok || !stale.Equal(want) {
			t.Errorf("first decided stale at %v (seen %v), want exactly when the reading is as old as its bound, %v", stale.Sub(r.Epoch()), ok, want.Sub(r.Epoch()))
		}
		at, raised := firstRaise(r, x, level)
		if raised && at-x <= p.BatteryFreshness+every {
			t.Errorf("raised at %v after the surplus rose, want none while the reading is as old as its bound %v nor at the measurement after", at-x, p.BatteryFreshness)
		}
		if got, ok := firstChange(r, x, func(w float64) bool { return w <= p.FloorW }); !ok || got-x > p.BatteryFreshness+every {
			t.Errorf("the load went to its floor at %v (seen %v), want it there at the bound %v", got-x, ok, p.BatteryFreshness)
		}
	})
	t.Run("positive: a reading older than the bound is not raised on either", func(t *testing.T) {
		r, x, level := quiet(t, atBound+2)
		if at, raised := firstRaise(r, x, level); raised && at-x <= time.Duration(atBound+2)*every+every {
			t.Errorf("raised at %v after the surplus rose, want none while the reading is older than its bound", at-x)
		}
		if _, ok := firstStaleAfter(r, r.Epoch().Add(x)); !ok {
			t.Errorf("no decision was set by stale measurements with the battery's reading older than its bound")
		}
	})
}
