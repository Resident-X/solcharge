package core_test

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/coretest"
)

// REQ-FLOOR-HOLD-BOUND-001.C2,
// DEC-SATISFIED-LOAD-HOLDS-MINIMUM-OFFER-AND-PASSES-SPARE-DOWN: an offer a
// satisfied load is not drawing is no spell. At the tolerance the offer is kept
// past the time bound; once the load draws above it, the time bound runs from
// that moment.
func TestASatisfiedLoadsOfferIsBoundedOnlyOnceItDraws(t *testing.T) {
	cfg := coretest.Cfg
	cfg.Control.FloorHoldImportWh = 0 // the time bound alone
	hold, floor := cfg.Control.FloorHoldTime, cfg.Load.FloorW
	l := coretest.NewLoop(t, cfg)
	l.SurplusW = 2200
	l.Run(3 * time.Minute)
	l.In.Satisfied, l.IgnoreW, l.SurplusW = true, cfg.Control.ToleranceW, 0
	l.Run(2 * hold)
	if got := l.D.Command.W(); got != floor {
		t.Fatalf("drawing at the tolerance: %+v, want the offer kept at the floor %v W past %s", l.D, floor, hold)
	}
	l.IgnoreW = cfg.Control.ToleranceW + 1
	if after := l.StopsAt(l.Now, 2*hold, ""); after < hold || after > hold+10*time.Second {
		t.Errorf("drawing above the tolerance: stopped %s after it drew, want after %s", after, hold)
	}
}

// REQ-FLOOR-HOLD-BOUND-001.C1, .C2,
// DEC-SATISFIED-LOAD-HOLDS-MINIMUM-OFFER-AND-PASSES-SPARE-DOWN: a satisfied
// load drawing in bursts reaches a bound on what its bursts add up to; a pause
// adds nothing, stops nothing and forgets nothing, and only surplus that
// sustains the floor again gives it the bound afresh.
func TestASatisfiedLoadsBurstsAddUpToTheHoldsBounds(t *testing.T) {
	const tick, burst, pause = 5 * time.Second, 12, 6 // ticks of each
	for _, bound := range []struct {
		name string
		wh   float64
		hold time.Duration
	}{
		{"time", 0, 10 * time.Minute},
		{"import", 100, time.Hour},
	} {
		t.Run(bound.name, func(t *testing.T) {
			cfg := coretest.Cfg
			cfg.Control.FloorHoldImportWh, cfg.Control.FloorHoldTime = bound.wh, bound.hold
			// The drawing ticks the bound holds, at the floor with no surplus.
			ticks := int(bound.hold / tick)
			if bound.wh > 0 {
				ticks = int(math.Ceil(bound.wh * 3600 / cfg.Load.FloorW / tick.Seconds()))
			}
			// run starts a spell, then draws drawn ticks in bursts between
			// pauses, and reports the drawing tick that stopped the load.
			run := func(t *testing.T, drawn int, sunAfter int) (stoppedAt int) {
				l := coretest.NewLoop(t, cfg)
				l.SurplusW = 2200
				l.Run(3 * time.Minute)
				l.In.Satisfied, l.SurplusW = true, 0
				for i := 0; l.St.Control.SpellSince.IsZero(); i++ {
					if i == 60 {
						t.Fatalf("no spell: %+v", l.D)
					}
					l.Tick()
				}
				for n := 1; n <= drawn; n++ {
					l.IgnoreW = 0
					if l.Tick().Command.W() == 0 {
						return n
					}
					if n%burst != 0 {
						continue
					}
					l.IgnoreW = cfg.Control.ToleranceW
					if n == sunAfter {
						l.SurplusW = 2200
						l.Run(3 * time.Minute)
						l.SurplusW = 0
					}
					for range pause {
						if d := l.Tick(); d.Command.W() != cfg.Load.FloorW {
							t.Fatalf("not held at the floor while drawing nothing, after %d drawing ticks: %+v", n, d)
						}
					}
				}
				return 0
			}
			// The ticks the spell's start and the meters' pairing may differ by.
			const slack = 3
			if at := run(t, 2*ticks, 0); at < ticks-slack || at > ticks+slack {
				t.Errorf("positive, boundary: stopped at drawing tick %d, want %d", at, ticks)
			}
			if at := run(t, ticks-slack-1, 0); at != 0 {
				t.Errorf("near-miss: stopped at drawing tick %d, short of the %d the bound holds", at, ticks)
			}
			if at := run(t, ticks+burst, 4*burst); at != 0 {
				t.Errorf("surplus back after %d ticks: stopped at tick %d, want the bound afresh", 4*burst, at)
			}
		})
	}
}
