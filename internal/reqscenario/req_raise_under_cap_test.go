package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// A guaranteed draw is driven through a forced run: it is the only guaranteed
// draw that reaches the decision boundary today (see helpers_reductions_test.go).

// room is the most a load may be commanded at under the cap with the house
// importing house watts beside it, in whole steps of the load's resolution.
func room(p rs.Params, house float64) float64 { return float64(int((capW-house)/p.StepW)) * p.StepW }

// houseFor is the house import at which the headroom under the cap is
// exactly n steps of the load's resolution.
func houseFor(p rs.Params, n int) float64 { return capW - float64(n)*p.StepW }

// REQ-RAISE-UNDER-CAP-001.C1: a raise of guaranteed draw, which a forced run's
// set power is, is limited to the headroom under the cap, for the import
// limit and the peak-import cap alike. A forced run asking for more than the
// headroom leaves is raised to it, no further (positive); one asking for less
// is raised whole (near-miss); and the headroom exactly a whole number of
// steps is used whole, one watt less of it a step less (boundary).
func TestRaiseOfGuaranteedDrawIsLimitedToTheHeadroom(t *testing.T) {
	const asked = 4400.0
	p := rs.New(t, rs.Setup{}).Params()
	for _, k := range capKinds {
		raise := func(t *testing.T, house, ask float64) *rs.Rig {
			r := forcedUnder(t, k, rs.Setup{})
			r.SetSurplus(-house) // the house imports beside the load
			r.Run(time.Minute)
			r.RequestForced(ask)
			r.Run(3 * time.Minute)
			return r
		}
		check := func(t *testing.T, r *rs.Rig, house, want float64) {
			t.Helper()
			if got := r.LevelW(); got != want {
				t.Errorf("a forced run raised with the house importing %v W under a cap of %v W is at %v W, want %v W", house, capW, got, want)
			}
			if m := maxLevel(r); m+house > capW {
				t.Errorf("commanded at %v W beside %v W of house import: beyond the cap of %v W", m, house, capW)
			}
		}
		t.Run(k.name+"/positive", func(t *testing.T) {
			house := 500.0
			check(t, raise(t, house, asked), house, room(p, house))
		})
		t.Run(k.name+"/near-miss", func(t *testing.T) {
			house, ask := 500.0, forcedW+p.StepW
			check(t, raise(t, house, ask), house, ask)
		})
		t.Run(k.name+"/boundary", func(t *testing.T) {
			house := houseFor(p, 21)
			check(t, raise(t, house, asked), house, 21*p.StepW)
			check(t, raise(t, house+1, asked), house+1, 20*p.StepW)
		})
	}
}

// REQ-RAISE-UNDER-CAP-001.C1: a raise of surplus-drawn power is limited to the
// headroom under the cap, which the surplus is part of: with ample surplus a
// load rises past the figure of the cap, as surplus is not import (positive);
// on a surplus that only just carries the floor it rises no higher than the
// floor (near-miss); and on surplus beyond what it can draw it rises to its
// maximum and no further (boundary).
func TestRaiseOfSurplusDrawnPowerIsLimitedToTheHeadroom(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	for _, k := range capKinds {
		run := func(surplus float64) *rs.Rig {
			r := rs.New(t, k.setup(rs.Setup{}))
			k.arm(r)
			r.SetSurplus(surplus)
			r.Run(10 * time.Minute)
			return r
		}
		t.Run(k.name+"/positive", func(t *testing.T) {
			r := run(2 * capW)
			if r.LevelW() <= capW {
				t.Errorf("on %v W of surplus the load is at %v W, want it above the cap's figure %v W: surplus is not import", 2*capW, r.LevelW(), capW)
			}
		})
		t.Run(k.name+"/near-miss", func(t *testing.T) {
			r := run(p.FloorW + p.ExportMarginW + p.HysteresisW)
			if r.LevelW() != p.FloorW {
				t.Errorf("on a surplus that just carries the floor the load is at %v W, want the floor %v W", r.LevelW(), p.FloorW)
			}
		})
		t.Run(k.name+"/boundary", func(t *testing.T) {
			r := run(capW + p.MaxW)
			if r.LevelW() != p.MaxW {
				t.Errorf("on surplus beyond what the load can draw it is at %v W, want its maximum %v W", r.LevelW(), p.MaxW)
			}
		})
	}
}

// REQ-RAISE-UNDER-CAP-001.C2: a load is not started while the remaining
// headroom is below its floor. With the house importing so that the headroom
// is under the floor, a forced run is not started (positive); with room for the
// floor and more it starts at the floor (near-miss), the headroom exactly the
// floor starting it and one watt less not (boundary).
func TestNoStartWhileHeadroomIsBelowTheFloor(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	for _, k := range capKinds {
		attempt := func(house float64) *rs.Rig {
			r := rs.New(t, k.setup(rs.Setup{}))
			k.arm(r)
			r.SetSurplus(-house)
			r.Run(time.Minute)
			r.RequestForced(forcedW)
			r.Run(3 * time.Minute)
			return r
		}
		t.Run(k.name+"/positive", func(t *testing.T) {
			if r := attempt(capW - p.FloorW + p.StepW); maxLevel(r) != 0 {
				t.Errorf("started at %v W with the headroom a step under the floor %v W", maxLevel(r), p.FloorW)
			}
		})
		t.Run(k.name+"/near-miss", func(t *testing.T) {
			house := capW - p.FloorW - 2*p.StepW
			if r := attempt(house); r.LevelW() != p.FloorW+2*p.StepW {
				t.Errorf("with room for the floor and two steps the load is at %v W, want %v W", r.LevelW(), p.FloorW+2*p.StepW)
			}
		})
		t.Run(k.name+"/boundary", func(t *testing.T) {
			house := capW - p.FloorW
			if r := attempt(house); r.LevelW() != p.FloorW {
				t.Errorf("with the headroom exactly the floor the load is at %v W, want %v W", r.LevelW(), p.FloorW)
			}
			if r := attempt(house + 1); maxLevel(r) != 0 {
				t.Errorf("started at %v W with the headroom a watt under the floor", maxLevel(r))
			}
		})
	}
}

// REQ-RAISE-UNDER-CAP-001.C3: while the site's import measurement is stale
// nothing is started or raised, guaranteed draw included, and guaranteed draw
// already running continues. Under a cap, with the site meter silent past the
// freshness bound, a forced run is neither started (positive) nor raised
// (positive); the same on a fresh measurement is (near-miss); one decision
// either side of the bound pins whether the bound itself is stale (boundary);
// a forced run running when the meter falls silent carries on (positive).
func TestNothingStartsOrRisesWhileImportIsUnknown(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	for _, k := range capKinds {
		// asks is a rig whose load runs a forced run at the floor (or none)
		// and, with the last site measurement age old, is asked for forcedW.
		asks := func(running bool, age time.Duration) *rs.Rig {
			r := rs.New(t, k.setup(rs.Setup{}))
			k.arm(r)
			if running {
				r.RequestForced(p.FloorW)
			}
			r.Run(time.Minute)
			r.SiteSilent(true)
			r.Run(age)
			r.RequestForced(forcedW)
			r.Run(decisionEvery)
			return r
		}
		stale, fresh := p.SiteFreshness+every, p.SiteFreshness-2*decisionEvery
		t.Run(k.name+"/positive start", func(t *testing.T) {
			if r := asks(false, stale); maxLevel(r) != 0 {
				t.Errorf("started at %v W on a site measurement %v old", maxLevel(r), stale)
			}
		})
		t.Run(k.name+"/positive raise", func(t *testing.T) {
			r := asks(true, stale)
			if r.LevelW() != p.FloorW {
				t.Errorf("at %v W after a raise asked for on a site measurement %v old, want it held at %v W", r.LevelW(), stale, p.FloorW)
			}
		})
		t.Run(k.name+"/near-miss", func(t *testing.T) {
			if r := asks(false, fresh); r.LevelW() != forcedW {
				t.Errorf("a forced run is at %v W on a measurement %v old, inside the bound, want %v W", r.LevelW(), fresh, forcedW)
			}
			if r := asks(true, fresh); r.LevelW() != forcedW {
				t.Errorf("a raise is at %v W on a measurement %v old, inside the bound, want %v W", r.LevelW(), fresh, forcedW)
			}
		})
		t.Run(k.name+"/boundary", func(t *testing.T) {
			// A request is decided one decision after it is made: made a
			// decision short of the bound it is judged on a reading exactly as
			// old as the bound, which is stale.
			if r := asks(false, p.SiteFreshness-decisionEvery); maxLevel(r) != 0 {
				t.Errorf("started at %v W on a reading exactly as old as the bound %v", maxLevel(r), p.SiteFreshness)
			}
			if r := asks(true, p.SiteFreshness-decisionEvery); r.LevelW() != p.FloorW {
				t.Errorf("raised to %v W on a reading exactly as old as the bound %v", r.LevelW(), p.SiteFreshness)
			}
		})
		t.Run(k.name+"/running continues", func(t *testing.T) {
			r := forcedUnder(t, k, rs.Setup{})
			r.SiteSilent(true)
			r.Run(p.SiteFreshness + every)
			if r.LevelW() != forcedW || r.DrawW() != forcedW {
				t.Errorf("a forced run running when the site meter fell silent is at %v W drawing %v W after %v, want it to carry on at %v W", r.LevelW(), r.DrawW(), p.SiteFreshness+every, forcedW)
			}
		})
	}
}
