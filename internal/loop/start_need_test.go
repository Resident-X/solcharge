package loop_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/allocate"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// The heater (2000 W on draw) is ranked above the car; both take surplus only.
// The export margin is the default 100 W, so the heater's start needs 2100 W of
// surplus, and the car (floor 1380 W, hysteresis 92 W) runs on 1900 W at 1610 W.
const (
	heaterNeedW = 2100
	// exportMarginW is the fixture's export margin: a ceiling the allocator
	// grants leaves it going to the grid (REQ-RAISE-BOUND-001.C1).
	exportMarginW = 100
	heaterFirst   = "    - {load: heater, demand: water}\n    - {load: car, demand: sun}\n"
)

// stepSurplus is house-free solar at before until the step at 10 minutes, then at after.
func stepSurplus(s *simsite.Site, before, after float64) {
	s.SetHouse(simsite.Constant(0))
	s.SetSolar(func(at time.Time) float64 {
		if at.Before(t0.Add(10 * time.Minute)) {
			return before
		}
		return after
	})
}

func newHeaterAboveCar(t *testing.T, before, after float64) *duo {
	t.Helper()
	d := newDuo(t, t0, daytime("water", "heater")+daytime("sun", "car"), heaterFirst)
	stepSurplus(d.site, before, after)
	d.loop.Start()
	t.Cleanup(d.loop.Stop)
	return d
}

// carCeil is the ceiling the allocation gave the car at its latest decision.
func carCeil(d *duo) float64 {
	ds := d.rec["car"].decisions()
	return ds[len(ds)-1].in.Alloc.Grant.CeilW
}

// stepsOf is whether got is want rounded down to the car's 115 W resolution.
func stepsOf(got, want float64) bool { return got <= want && got > want-115 }

// carLowered is whether any command passed to the car was below the one before.
func carLowered(d *duo, after time.Time) bool {
	for _, x := range d.rec["car"].decisions() {
		if x.sent && x.at.After(after) && x.cmd.W() < x.prev.Command.W() {
			return true
		}
	}
	return false
}

// OBL-OBJECTIVE-001.C5, REQ-SURPLUS-PASSES-ON-001.C2, REQ-GIVE-WAY-001.C2: the
// car draws the surplus below the heater's start need while the surplus
// (3700 W) covers both floors and the need. The car is reserved nothing above
// what the heater's start needs, so after the give-way time it is lowered to
// the surplus less the need, and the heater starts once the surplus has
// sustained the need; not before the give-way time, which a transient waits
// out.
func TestLowerRankedCarGivesWaySoAnOffHeaterStartsOnItsStartNeed(t *testing.T) {
	d := newHeaterAboveCar(t, 1900, 3700)
	if car, heater := d.to(9 * time.Minute); !atLevel(car, 1610) || heater != 0 {
		t.Fatalf("before the step: car %v W, heater %v W, want the car alone at 1610", car, heater)
	}
	d.to(10*time.Minute + 30*time.Second)
	if carLowered(d, t0.Add(10*time.Minute)) {
		t.Errorf("the car was lowered within 30 s of the surplus appearing, before the give-way time")
	}
	d.to(12*time.Minute + 30*time.Second)
	if got := carCeil(d); !stepsOf(got, 3700-heaterNeedW) {
		t.Errorf("the car's ceiling is %v W after the give-way time, want the surplus less the heater's start need, %v", got, 3700-heaterNeedW)
	}
	car, heater := d.to(20 * time.Minute)
	if heater != 2000 || car > 3700-heaterNeedW || car < 1380 {
		t.Errorf("after the give-way time: car %v W, heater %v W, want the heater on and the car lowered to at most %v", car, heater, 3700-heaterNeedW)
	}
}

// OBL-OBJECTIVE-001.C5: near-miss: with the surplus one watt short of the
// heater's start need, the heater is not started and the car is not lowered on
// its account; the surplus all goes to the car.
func TestSurplusOneWattShortOfTheStartNeedLowersNothingAndStartsNothing(t *testing.T) {
	d := newHeaterAboveCar(t, 1900, heaterNeedW-1)
	car, heater := d.to(25 * time.Minute)
	if heater != 0 || carLowered(d, t0.Add(10*time.Minute)) || car < 1610 {
		t.Errorf("car %v W, heater %v W, car lowered %v: want the heater off and the car kept", car, heater, carLowered(d, t0.Add(10*time.Minute)))
	}
	if got := carCeil(d); !stepsOf(got, heaterNeedW-1-exportMarginW) {
		t.Errorf("the car's ceiling is %v W, want the whole surplus less the export margin, %v, passed on", got, heaterNeedW-1-exportMarginW)
	}
}

// OBL-OBJECTIVE-001.C5, OBL-OBJECTIVE-001.C3: boundary: surplus exactly at the
// start need starts the heater, and the car, which the need leaves nothing
// for, is lowered off.
func TestSurplusExactlyAtTheStartNeedStartsTheHeater(t *testing.T) {
	d := newHeaterAboveCar(t, 1900, heaterNeedW)
	car, heater := d.to(25 * time.Minute)
	if heater != 2000 || car != 0 {
		t.Errorf("car %v W, heater %v W, want the heater on and the car lowered off", car, heater)
	}
}

// OBL-OBJECTIVE-001.C5: a heater that runs is reserved only its floor: with it
// on, the car's ceiling is the surplus less 2000 W, not less its start need.
func TestRunningHeaterIsReservedOnlyItsFloor(t *testing.T) {
	d := newHeaterAboveCar(t, 3700, 3700)
	car, heater := d.to(12 * time.Minute)
	if heater != 2000 || car < 1380 {
		t.Fatalf("car %v W, heater %v W, want both running", car, heater)
	}
	if got := carCeil(d); !stepsOf(got, 3700-2000-exportMarginW) {
		t.Errorf("the car's ceiling is %v W with the heater running, want %v", got, 3700-2000-exportMarginW)
	}
}

// OBL-OBJECTIVE-001.C5: the same holds for a continuous load that is off: a van
// ranked above the car, whose window opens while the car draws, needs its
// floor, hysteresis and the export margin (1572 W) before it starts; with
// 3110 W of surplus the car is lowered for it, and the van starts.
func TestLowerRankedCarGivesWayToAnOffContinuousLoadOnItsStartNeed(t *testing.T) {
	van := "    - name: van-sun\n      load: van\n      days: [mon]\n      from: \"11:10\"\n      until: \"17:00\"\n"
	p := newPair(t, van+daytime("sun", "car"), "", "    - {load: van, demand: van-sun}\n    - {load: car, demand: sun}\n")
	p.site.SetHouse(simsite.Constant(0))
	p.site.SetSolar(func(at time.Time) float64 {
		if at.Before(t0.Add(10 * time.Minute)) {
			return 1900
		}
		return 3110
	})
	p.loop.Start()
	t.Cleanup(p.loop.Stop)
	stop := p.site.Meter(5*time.Second, func(site.Reading) { p.loop.Measured() })
	p.clock.Advance(14 * time.Minute)
	// The car is lowered by what the van's start needs, to above its floor, not
	// stopped: the van's need is judged, never just its floor.
	if car := p.car.Report().Draw.Value; car < 1380 || car >= 1610 {
		t.Errorf("14 minutes in, the car draws %v W, want it lowered to between its floor and 1610 W", car)
	}
	p.clock.Advance(11 * time.Minute)
	stop()
	if car, van := p.car.Report().Draw.Value, p.van.Report().Draw.Value; van < 1380 || car+van > 3110 {
		t.Errorf("car %v W, van %v W, want the van started on its need and the pair within the surplus", car, van)
	}
	if p.firstOn("van").Before(t0.Add(10 * time.Minute)) {
		t.Errorf("the van started at %v, before its window opened", p.firstOn("van"))
	}
}

// holdsHeaterOff runs the car under a heater ranked above it that cannot start
// for 19 minutes of 3700 W of surplus, and checks that the car is never
// reserved against for it: every ceiling it is given, from the first decision,
// keeps the whole surplus; it is never lowered; and nothing waits on a give-way.
func holdsHeaterOff(t *testing.T, d *duo) {
	t.Helper()
	d.site.SetHouse(simsite.Constant(0))
	d.site.SetSolar(simsite.Constant(3700))
	d.loop.Start()
	t.Cleanup(d.loop.Stop)
	d.to(19 * time.Minute)
	seen := 0
	for _, x := range d.rec["car"].decisions() {
		if !x.in.Alloc.Set || x.in.Alloc.Grant.CeilW == 0 {
			continue
		}
		seen++
		if g := x.in.Alloc.Grant; g.CeilW < 3700-exportMarginW-115 || g.Wait == allocate.WaitGiveWay {
			t.Fatalf("at %v the car's ceiling is %v W (%v), want the whole 3700 W less the export margin: nothing is reserved for a heater that cannot start", x.at.Sub(t0), g.CeilW, g.Wait)
		}
	}
	if seen == 0 || carLowered(d, t0) {
		t.Errorf("car decisions with a ceiling: %d, lowered: %v, want some and none lowered", seen, carLowered(d, t0))
	}
	if d.firstOn("heater").After(time.Time{}) {
		t.Errorf("the heater started at %v while held", d.firstOn("heater").Sub(t0))
	}
}

// REQ-GIVE-WAY-001.C2, OBL-SAFETY-001, OBL-OBJECTIVE-001.C5: a higher-ranked off
// heater held by its declared minimum off time reserves nothing, on the first
// tick of the hold and of a fresh loop, and on every tick after.
func TestHeaterHeldByMinimumOffTimeReservesNothingFromTheFirstTick(t *testing.T) {
	holdsHeaterOff(t, newDuoOff(t, t0, daytime("water", "heater")+daytime("sun", "car"), heaterFirst, 20*time.Minute))
}

// REQ-GIVE-WAY-001.C2, OBL-SAFETY-001: a faulted higher-ranked heater cannot
// start, so it reserves nothing either.
func TestFaultedHeaterReservesNothing(t *testing.T) {
	d := newDuo(t, t0, daytime("water", "heater")+daytime("sun", "car"), heaterFirst)
	d.heater.Fault(true)
	holdsHeaterOff(t, d)
}

// REQ-SURPLUS-PASSES-ON-001.C2, REQ-GIVE-WAY-001.C1, REQ-GIVE-WAY-001.C2: with
// the car plugged in and the heater held off by its minimum off time, the car
// keeps the surplus; when the hold ends the heater, now a higher-ranked starter
// with a reservation, starts about one give-way interval later, not before,
// and the car is lowered only after the hold has ended.
func TestCarKeepsDrawingWhileTheHeaterIsHeldAndTheHeaterWaitsOutTheGiveWay(t *testing.T) {
	const hold = 20 * time.Minute
	d := newDuoOff(t, t0, daytime("water", "heater")+daytime("sun", "car"), heaterFirst, hold)
	d.site.SetHouse(simsite.Constant(0))
	d.site.SetSolar(simsite.Constant(3700))
	d.loop.Start()
	t.Cleanup(d.loop.Stop)
	if car, heater := d.to(hold - time.Minute); car < 1380 || heater != 0 {
		t.Fatalf("while held: car %v W, heater %v W, want the car drawing and the heater off", car, heater)
	}
	if carLowered(d, t0) {
		t.Errorf("the car was lowered while the heater was held")
	}
	d.to(hold + 30*time.Second)
	if on := d.firstOn("heater"); !on.IsZero() {
		t.Errorf("the heater started at %v, before the give-way time after the hold ended", on.Sub(t0))
	}
	if carLowered(d, t0) {
		t.Errorf("the car was lowered within 30 s of the hold ending, before the give-way time")
	}
	car, heater := d.to(hold + 10*time.Minute)
	on := d.firstOn("heater")
	if heater != 2000 || on.IsZero() || on.Before(t0.Add(hold)) || on.After(t0.Add(hold+5*time.Minute)) {
		t.Errorf("after the hold: heater %v W first on at %v, want it on within a few minutes of %v", heater, on.Sub(t0), hold)
	}
	if car > 3700-heaterNeedW || !carLowered(d, t0.Add(hold)) {
		t.Errorf("after the hold: car %v W, want it lowered for the heater, and only after the hold", car)
	}
}

// REQ-GIVE-WAY-001.C1, OBL-SAFETY-001: a running heater inside its declared
// minimum on time cannot be stopped, so a reduction does not wait on it: the
// car, ranked above it, is lowered to what the surplus leaves, and the heater
// stays on.
func TestRunningHeaterInsideMinimumOnTimeIsNotWaitedOnByAReduction(t *testing.T) {
	d := newDuoProtected(t, t0, daytime("sun", "car")+daytime("water", "heater"),
		"    - {load: car, demand: sun}\n    - {load: heater, demand: water}\n", protect.Declared{MinOn: 40 * time.Minute})
	d.site.SetHouse(simsite.Constant(0))
	d.site.SetSolar(func(at time.Time) float64 {
		switch {
		case at.Before(t0.Add(6 * time.Minute)):
			// 7000 W: the start need includes margin and hysteresis once the pool no
			// longer double counts the load's own draw, so the car and the heater
			// both start on this.
			return 7000
		case at.Before(t0.Add(20 * time.Minute)):
			return 3550
		}
		return 2500
	})
	d.loop.Start()
	t.Cleanup(d.loop.Stop)
	if car, heater := d.to(19 * time.Minute); heater != 2000 || car < 1380 {
		t.Fatalf("before the drop: car %v W, heater %v W, want both drawing", car, heater)
	}
	car, heater := d.to(30 * time.Minute)
	if heater != 2000 {
		t.Errorf("the heater draws %v W inside its minimum on time, want it kept on", heater)
	}
	if car != 0 {
		t.Errorf("the car draws %v W after the surplus fell to 2500 W, want it stopped: the heater cannot be, and the surplus leaves the car less than its floor", car)
	}
}
