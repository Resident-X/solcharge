package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// The spells here are ones in which surplus does not sustain the floor and
// the demand entitles no grid draw (a surplus-only demand): the load is held
// at its floor and the import it causes is unintended. The stale-data grace of
// a load without entitlement is not a floor-hold clause and is not judged.

// floorHoldSetup is the base setup the floor-hold scenarios build on: the
// continuous load, or, where the on/off kind's scenarios swap it
// ([TestOnOffFloorHoldBounds]), an on/off load, which every one of them
// holds for (REQ-FLOOR-HOLD-BOUND-001 for the discrete shape).
var floorHoldSetup = rs.Setup{}

// atFloor is a rig whose load has started at its floor on the surplus that
// just carries it, and the parameters.
func atFloor(t *testing.T) (*rs.Rig, rs.Params) {
	t.Helper()
	return atFloorWith(t, floorHoldSetup)
}

// atFloorWith is atFloor for a load with the given setup.
func atFloorWith(t *testing.T, setup rs.Setup) (*rs.Rig, rs.Params) {
	t.Helper()
	setup.OnOff = floorHoldSetup.OnOff
	r := rs.New(t, setup)
	p := r.Params()
	r.SetSurplus(carryW(p))
	r.Run(5 * time.Minute)
	if r.LevelW() != p.FloorW {
		t.Fatalf("the load is at %v W, want its floor %v W", r.LevelW(), p.FloorW)
	}
	return r, p
}

// carryW is the surplus that just carries the load at its floor.
func carryW(p rs.Params) float64 { return p.FloorW + p.ExportMarginW + p.HysteresisW }

// importRateForBound is the import, in watts, at which the floor hold's import
// bound is reached after d.
func importRateForBound(p rs.Params, d time.Duration) float64 {
	return p.FloorHoldImportWh * float64(time.Hour) / float64(d)
}

// stoppedAfter is how long after from the load was stopped, and whether it was.
func stoppedAfter(r *rs.Rig, from time.Duration) (time.Duration, bool) {
	at, ok := firstChange(r, from, isOff)
	return at - from, ok
}

// spell runs a spell of import watts at the floor for d, from the moment the
// surplus drops, and returns the time of the drop.
func spell(r *rs.Rig, p rs.Params, importW float64, d time.Duration) time.Duration {
	from := r.Elapsed()
	r.SetSurplus(p.FloorW - importW)
	r.Run(d)
	return from
}

// REQ-FLOOR-HOLD-BOUND-001.C1: the load is stopped, within its device
// protections, once the unintended import of the spell reaches the configured
// amount. Import fast enough to reach it well inside the time bound stops the
// load, and not before the import has accrued (positive); import that reaches
// only part of it by the time bound does not stop it for import (near-miss), nor
// does import within a forced run's entitlement, whatever its size; the import
// that reaches the amount exactly stops the load one tick before the import a
// watt short of it (boundary).
func TestTheImportBoundStopsTheLoad(t *testing.T) {
	t.Run("positive", func(t *testing.T) {
		r, p := atFloor(t)
		rate := importRateForBound(p, time.Minute)
		from := spell(r, p, rate, 5*time.Minute)
		after, ok := stoppedAfter(r, from)
		if !ok || after < time.Minute || after > time.Minute+every+decisionEvery+every {
			t.Errorf("import of %v W was stopped %v (%v) after it began, want once %v Wh had accrued, a minute, and soon after", rate, after, ok, p.FloorHoldImportWh)
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		r, p := atFloor(t)
		rate := importRateForBound(p, 2*p.FloorHoldTime) // half the amount by the time bound
		from := spell(r, p, rate, p.FloorHoldTime-3*every)
		if after, ok := stoppedAfter(r, from); ok {
			t.Errorf("import of %v W, short of %v Wh in the time bound, stopped the load after %v", rate, p.FloorHoldImportWh, after)
		}
	})
	t.Run("near-miss entitled import", func(t *testing.T) {
		r := rs.New(t, floorHoldSetup)
		p := r.Params()
		r.RequestForced(p.FloorW) // its set power is a guaranteed draw
		r.SetSurplus(p.FloorW - importRateForBound(p, time.Minute))
		r.Run(p.FloorHoldTime + time.Minute)
		if r.LevelW() != p.FloorW {
			t.Errorf("a forced run at the floor is at %v W after importing past the bound, want %v W: the import is entitled", r.LevelW(), p.FloorW)
		}
	})
	t.Run("boundary", func(t *testing.T) {
		stopAt := func(importW float64) time.Duration {
			r, p := atFloor(t)
			after, ok := stoppedAfter(r, spell(r, p, importW, 5*time.Minute))
			if !ok {
				t.Fatalf("import of %v W was never stopped", importW)
			}
			return after
		}
		p := rs.New(t, floorHoldSetup).Params()
		rate := importRateForBound(p, 100*time.Second) // whole ticks: exactly the amount at 100 s
		exact, short := stopAt(rate), stopAt(rate-1)
		if !(exact < short) {
			t.Errorf("import reaching exactly %v Wh stopped the load after %v and import a watt short of it after %v, want the first sooner: reaching the amount counts", p.FloorHoldImportWh, exact, short)
		}
		if exact < 100*time.Second {
			t.Errorf("import of %v W was stopped after %v, before %v Wh had accrued", rate, exact, p.FloorHoldImportWh)
		}
	})
}

// REQ-FLOOR-HOLD-BOUND-001.C2: the load is stopped, within its device
// protections, once the spell reaches the configured time, whatever the
// import. Import too small to reach the amount in the time (a few watts, and one
// watt) stops the load once the time has passed (positive), and not before
// (near-miss: the spell a few intervals short of it); the stop comes no sooner
// than the time after the spell began and soon after it (boundary).
func TestTheTimeBoundStopsTheLoad(t *testing.T) {
	for _, c := range []struct {
		name string
		rate float64
	}{{"positive", 50}, {"positive one watt", 1}} {
		t.Run(c.name, func(t *testing.T) {
			r, p := atFloor(t)
			from := spell(r, p, c.rate, p.FloorHoldTime+time.Minute)
			after, ok := stoppedAfter(r, from)
			// the spell begins at the first site measurement of the import
			if !ok || after < p.FloorHoldTime || after > p.FloorHoldTime+2*every+decisionEvery {
				t.Errorf("a spell of %v W was stopped %v (%v) after it began, want the configured %v and soon after", c.rate, after, ok, p.FloorHoldTime)
			}
		})
	}
	t.Run("near-miss", func(t *testing.T) {
		r, p := atFloor(t)
		from := spell(r, p, 50, p.FloorHoldTime-3*every)
		if after, ok := stoppedAfter(r, from); ok {
			t.Errorf("a spell shorter than the configured %v by %v stopped the load after %v", p.FloorHoldTime, 3*every, after)
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// Virtual time is exact: the drop falls on a site measurement, which
		// begins the spell, and the time bound is reached when the spell has
		// lasted the configured time (reaching it counts,
		// DEC-FLOOR-HOLD-ENDS-ON-IMPORT-OR-TIME). The stop is observed two
		// measurement intervals later: the decision that takes it, then the
		// load's confirmed change.
		r, p := atFloor(t)
		from := spell(r, p, 50, p.FloorHoldTime+time.Minute)
		if from%every != 0 {
			t.Fatalf("the drop at %v is not on a site measurement", from)
		}
		want := from + p.FloorHoldTime + 2*every
		if at, ok := firstChange(r, from, isOff); !ok || at != want {
			t.Errorf("a spell was stopped at %v (%v), want exactly %v: the spell began at %v and the configured %v counts when reached", at, ok, want, from, p.FloorHoldTime)
		}
	})
}

// REQ-FLOOR-HOLD-BOUND-001.C1, .C2: a bound reached inside the load's minimum
// on time holds the load at its floor until the protection allows the stop,
// and stops it as soon as it does.
func TestAFloorHoldBoundInsideTheMinimumOnTimeStopsWhenItEnds(t *testing.T) {
	setup := rs.Setup{Protections: map[string]string{"min_on": "20m"}}
	for _, c := range []struct {
		name string
		rate func(p rs.Params) float64
	}{
		{"import bound", func(p rs.Params) float64 { return importRateForBound(p, time.Minute) }},
		{"time bound", func(p rs.Params) float64 { return 50 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, p := atFloorWith(t, setup)
			started, _ := startedAt(r)
			if p.FloorHoldTime+time.Minute >= p.MinOn-r.Elapsed()+started {
				t.Skipf("the time bound %v does not fall inside the minimum on time %v", p.FloorHoldTime, p.MinOn)
			}
			r.SetSurplus(p.FloorW - c.rate(p))
			r.Run(started + p.MinOn + time.Minute - r.Elapsed())
			at, ok := firstChange(r, started, isOff)
			if !ok || at < started+p.MinOn || at > started+p.MinOn+every+decisionEvery {
				t.Errorf("stopped at %v (%v), want no sooner than %v and within one decision tick after: the minimum on time from the start at %v", at, ok, started+p.MinOn, started)
			}
			if r.Elapsed() < started+p.MinOn {
				t.Fatalf("ran short of the minimum on time")
			}
		})
	}
}

// REQ-FLOOR-HOLD-BOUND-001.C3: a spell that ends before reaching either bound
// leaves the load running. Surplus that comes back to carry the load before
// the time bound, with the import small, leaves it running well past where
// the bound would have been (positive); the same when the import bound was
// nearly reached (near-miss: import a watt a second short); and a spell that
// ends a tick short of the time bound leaves it running (boundary), while one
// that ends exactly at it has stopped the load.
func TestASpellThatEndsShortOfTheBoundsLeavesTheLoadRunning(t *testing.T) {
	ends := func(importW float64, after time.Duration) (*rs.Rig, rs.Params, time.Duration) {
		r, p := atFloor(t)
		from := spell(r, p, importW, after)
		r.SetSurplus(carryW(p)) // surplus carries the floor again
		r.Run(p.FloorHoldTime + 2*time.Minute)
		return r, p, from
	}
	t.Run("positive", func(t *testing.T) {
		r, p, from := ends(50, 5*time.Minute)
		if _, ok := stoppedAfter(r, from); ok || r.LevelW() != p.FloorW {
			t.Errorf("a spell that ended at five minutes left the load at %v W (stopped: %v), want it running at %v W", r.LevelW(), ok, p.FloorW)
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		p := rs.New(t, floorHoldSetup).Params()
		rate := importRateForBound(p, time.Minute)
		r, _, from := ends(rate, time.Minute-3*every)
		if _, ok := stoppedAfter(r, from); ok || r.LevelW() != p.FloorW {
			t.Errorf("a spell that ended with the import bound a few measurements away left the load at %v W (stopped: %v), want it running at %v W", r.LevelW(), ok, p.FloorW)
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// the spell begins at the drop (a site measurement) and ends exactly at
		// the bound, or one decision tick short of it
		p := rs.New(t, floorHoldSetup).Params()
		r, _, from := ends(50, p.FloorHoldTime-decisionEvery)
		if _, ok := stoppedAfter(r, from); ok || r.LevelW() != p.FloorW {
			t.Errorf("a spell that ended a tick short of the time bound left the load at %v W (stopped: %v), want it running", r.LevelW(), ok)
		}
		r, _, from = ends(50, p.FloorHoldTime)
		if _, ok := stoppedAfter(r, from); !ok {
			t.Errorf("a spell that ended exactly at the time bound did not stop the load: reaching the bound counts")
		}
	})
}

// REQ-FLOOR-HOLD-BOUND-001.C3: for a continuously controlled and an on/off
// load alike, a spell that ends at the measurement where its import would just
// reach the configured amount leaves the load running, and one that lasts one
// measurement longer stops it.
func TestASpellEndingAsItsImportWouldReachTheAmountLeavesTheLoadRunning(t *testing.T) {
	t.Parallel()
	const atAmount = 100 * time.Second // whole measurements: the rate reaches the amount exactly then
	for _, kind := range []struct {
		name  string
		onOff bool
	}{{"continuous", false}, {"on/off", true}} {
		t.Run(kind.name, func(t *testing.T) {
			ends := func(t *testing.T, length time.Duration) (bool, float64) {
				r := rs.New(t, rs.Setup{OnOff: kind.onOff})
				p := r.Params()
				r.SetSurplus(carryW(p))
				r.Run(5 * time.Minute)
				if r.LevelW() != p.FloorW {
					t.Fatalf("the load is at %v W, want its floor %v W", r.LevelW(), p.FloorW)
				}
				from := spell(r, p, importRateForBound(p, atAmount), length)
				r.SetSurplus(carryW(p))
				r.Run(p.FloorHoldTime + time.Minute)
				_, stopped := stoppedAfter(r, from)
				return stopped, r.LevelW()
			}
			if stopped, w := ends(t, atAmount); stopped || w == 0 {
				t.Errorf("a spell ending where its import would just reach the amount stopped the load (%v) or left it at %v W, want it running", stopped, w)
			}
			if stopped, _ := ends(t, atAmount+every); !stopped {
				t.Errorf("a spell one measurement longer left the load running, want it stopped")
			}
		})
	}
}
