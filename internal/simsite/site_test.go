package simsite_test

import (
	"math"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/simsite"
)

var t0 = time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

// device is a simulated device drawing a set power.
type device struct{ w float64 }

func (d *device) DrawW(time.Time) float64 { return d.w }

// DEC-ONE-SIMULATED-SITE: the site meter's grid reading is house load plus
// each simulated device's draw, less solar generation and the site battery's
// discharge, a charging battery adding to import, and follows each input; it
// shows both import and surplus.
func TestGridFollowsEveryInput(t *testing.T) {
	c := simsite.NewVirtual(t0)
	s := simsite.New(c)
	if s.GridW() != 0 {
		t.Fatalf("an empty site reads %v W", s.GridW())
	}
	s.SetHouse(simsite.Constant(800))
	check := func(want float64, what string) {
		t.Helper()
		if got := s.GridW(); got != want {
			t.Errorf("%s: grid %v W, want %v W", what, got, want)
		}
		if r := s.Reading(); r.Value != want || !r.Received.Equal(c.Now()) {
			t.Errorf("%s: reading %+v, want %v W received now", what, r, want)
		}
	}
	check(800, "house load imports")
	s.SetSolar(simsite.Constant(3000))
	check(-2200, "solar shows surplus")
	car, heater := &device{w: 1500}, &device{w: 2000}
	s.Register(car)
	s.Register(heater)
	check(1300, "two devices' draw imports")
	car.w = 0
	check(-200, "a device that stops")
	s.SetBattery(simsite.Constant(500))
	check(-700, "a discharging battery")
	s.SetBattery(simsite.Constant(-1000))
	check(800, "a charging battery adds to import")
}

// DEC-ONE-SIMULATED-SITE: inputs scripted over time are read at the virtual
// clock's time, the meter reports on the clock's ordered timers, and a
// scripted day runs identically twice.
func TestScriptedDayRunsIdenticallyTwice(t *testing.T) {
	day := func() []site.Reading {
		c := simsite.NewVirtual(t0)
		s := simsite.New(c)
		s.SetHouse(func(at time.Time) float64 { return 400 + 300*math.Sin(float64(at.Sub(t0)/time.Minute)/17) })
		s.SetSolar(func(at time.Time) float64 {
			h := at.Sub(t0).Hours()
			return math.Max(0, 5000*math.Sin((h-6)/12*math.Pi))
		})
		var got []site.Reading
		stop := s.Meter(10*time.Second, func(r site.Reading) { got = append(got, r) })
		c.Advance(24 * time.Hour)
		stop()
		c.Advance(time.Hour)
		return got
	}
	a, b := day(), day()
	if len(a) != 8640 {
		t.Fatalf("%d readings in a day at 10 s, want 8640", len(a))
	}
	if !slices.Equal(a, b) {
		t.Error("a scripted day gives different readings the second time")
	}
	var imp, sur bool
	for i, r := range a {
		if want := t0.Add(time.Duration(i+1) * 10 * time.Second); !r.Received.Equal(want) {
			t.Fatalf("reading %d received %s, want %s", i, r.Received, want)
		}
		imp, sur = imp || r.Value > 0, sur || r.Value < 0
	}
	if !imp || !sur {
		t.Errorf("the scripted day shows import %v and surplus %v; want both", imp, sur)
	}
}

// DEC-ONE-SIMULATED-SITE: the virtual clock runs its timers in order of when
// they fall due, in the order set where they fall due together, and a timer
// stopped never runs; a stretch skipped runs nothing until the clock next
// advances, when what fell due runs late.
func TestVirtualClockOrdersTimers(t *testing.T) {
	c := simsite.NewVirtual(t0)
	var order []string
	at := func(name string) func() {
		return func() { order = append(order, name+"@"+c.Now().Sub(t0).String()) }
	}
	c.AfterFunc(3*time.Second, at("c"))
	c.AfterFunc(time.Second, at("a"))
	c.AfterFunc(time.Second, at("b"))
	c.AfterFunc(2*time.Second, at("x")).Stop()
	c.AfterFunc(time.Second, func() { c.AfterFunc(time.Second, at("d")) })
	c.Advance(5 * time.Second)
	if want := []string{"a@1s", "b@1s", "d@2s", "c@3s"}; !slices.Equal(order, want) {
		t.Errorf("timers ran %v, want %v", order, want)
	}
	order = nil
	c.AfterFunc(time.Second, at("late"))
	c.Skip(10 * time.Second)
	if len(order) != 0 {
		t.Error("a timer ran while the clock skipped")
	}
	c.Advance(0)
	if want := []string{"late@15s"}; !slices.Equal(order, want) {
		t.Errorf("after the skip timers ran %v, want %v", order, want)
	}
}

// DEC-ONE-SIMULATED-SITE: the household state is set from outside, and the
// site runs unchanged on the real clock.
func TestHouseholdStateAndRealClock(t *testing.T) {
	s := simsite.New(clock.Real{})
	if _, ok := s.State("vehicle-connected"); ok {
		t.Error("a household state is set before anything sets it")
	}
	s.SetState("vehicle-connected", 1)
	s.SetState("vehicle-charge", 0.42)
	if v, ok := s.State("vehicle-charge"); !ok || v != 0.42 {
		t.Errorf("the vehicle's charge reads %v, %v", v, ok)
	}
	s.SetHouse(simsite.Constant(600))
	s.SetSolar(simsite.Constant(1000))
	var mu sync.Mutex
	var got []site.Reading
	done := make(chan struct{})
	stop := s.Meter(5*time.Millisecond, func(r site.Reading) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, r)
		if len(got) == 3 {
			close(done)
		}
	})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the meter on the real clock delivered fewer than 3 readings in 2 s")
	}
	stop()
	mu.Lock()
	defer mu.Unlock()
	for _, r := range got[:3] {
		if r.Value != -400 || r.Received.IsZero() || time.Since(r.Received) > time.Minute {
			t.Errorf("a real-clock reading %+v, want -400 W received just now", r)
		}
	}
}

// REQ-SCENARIO-GENERATOR-001.C2, DEC-ONE-SIMULATED-SITE: the one simulated
// site delivers each measurement fault in its schedule and clean readings
// outside it: a silent meter delivers nothing and its last reading ages, a
// missing reading has no value and an unavailable source, a repeated one is
// the previous reading with its own source time, an implausible one lies far
// outside any range, and a late one arrives after the time it was taken
// carrying the site's value as of then.
func TestMeterDeliversEachScheduledFault(t *testing.T) {
	minute := time.Minute
	for _, k := range []simsite.FaultKind{simsite.FaultSilent, simsite.FaultMissing, simsite.FaultRepeated,
		simsite.FaultImplausible, simsite.FaultLate} {
		c := simsite.NewVirtual(t0)
		s := simsite.New(c)
		// the house load rises 1000 W each minute, so a late or repeated value shows
		s.SetHouse(func(at time.Time) float64 { return 1000 * float64(at.Sub(t0)/minute) })
		// the meter delivers each minute; the fault covers the delivery at minute 2
		s.SetMeterFaults([]simsite.MeterFault{{Kind: k, From: t0.Add(2 * minute), To: t0.Add(3 * minute), Lag: 30 * time.Second}})
		var got []site.Reading
		stop := s.Meter(minute, func(r site.Reading) { got = append(got, r) })
		c.Advance(4 * minute)
		stop()
		clean := func(r site.Reading, want float64) {
			t.Helper()
			if r.Value != want || !r.SourceAvailable || !r.SourceTime.Equal(r.Received) {
				t.Errorf("kind %d: reading %+v, want a clean %v W", k, r, want)
			}
		}
		if k == simsite.FaultSilent {
			if len(got) != 3 {
				t.Fatalf("a meter silent for one delivery of four gave %d readings, want 3", len(got))
			}
			clean(got[0], 1000)
			clean(got[1], 3000)
			clean(got[2], 4000)
			continue
		}
		if len(got) != 4 {
			t.Fatalf("kind %d: %d readings, want 4", k, len(got))
		}
		clean(got[0], 1000)
		clean(got[2], 3000)
		clean(got[3], 4000)
		r := got[1]
		at := t0.Add(2 * minute)
		switch k {
		case simsite.FaultMissing:
			if r.SourceAvailable || !math.IsNaN(r.Value) || !r.Received.Equal(at) {
				t.Errorf("missing: %+v", r)
			}
		case simsite.FaultRepeated:
			if r.Value != 1000 || !r.SourceTime.Equal(t0.Add(minute)) || !r.Received.Equal(at) {
				t.Errorf("repeated: %+v, want the minute-1 reading received at minute 2", r)
			}
		case simsite.FaultImplausible:
			if r.Value != simsite.ImplausibleW || !r.Received.Equal(at) {
				t.Errorf("implausible: %+v", r)
			}
		case simsite.FaultLate:
			if r.Value != 1000 || !r.SourceTime.Equal(at.Add(-30*time.Second)) || !r.Received.Equal(at) {
				t.Errorf("late: %+v, want the value as of 30 s before, received now", r)
			}
		}
	}
}

// REQ-SCENARIO-GENERATOR-001.C2: a silent meter leaves the latest reading to
// age, and a repeated reading before any reading delivers nothing.
func TestSilentMeterLeavesLastReadingToAge(t *testing.T) {
	c := simsite.NewVirtual(t0)
	s := simsite.New(c)
	s.SetHouse(simsite.Constant(500))
	s.Measure()
	s.SetMeterFaults([]simsite.MeterFault{{Kind: simsite.FaultSilent, From: t0, To: t0.Add(time.Hour)}})
	c.Advance(10 * time.Minute)
	if z := s.Measure(); z != (site.Reading{}) {
		t.Errorf("a silent meter gave %+v", z)
	}
	if g := s.Grid(); !g.Received.Equal(t0) || g.Value != 500 {
		t.Errorf("the latest reading is %+v, want the one from before the silence", g)
	}
	s2 := simsite.New(simsite.NewVirtual(t0))
	s2.SetMeterFaults([]simsite.MeterFault{{Kind: simsite.FaultRepeated, From: t0, To: t0.Add(time.Hour)}})
	if z := s2.Measure(); z != (site.Reading{}) {
		t.Errorf("a repeat with nothing to repeat gave %+v", z)
	}
}

// REQ-BATTERY-SURPLUS-001.C3: a fault aimed at the battery's reading alone
// leaves the grid reading delivered fresh, and the battery's reading is the
// one that ages; a fault with no target touches both.
func TestBatteryOnlyFaultLeavesTheGridFresh(t *testing.T) {
	c := simsite.NewVirtual(t0)
	s := simsite.New(c)
	s.SetHouse(simsite.Constant(500))
	s.SetBattery(simsite.Constant(-200))
	s.Measure()
	s.SetMeterFaults([]simsite.MeterFault{{Kind: simsite.FaultSilent, From: t0, To: t0.Add(time.Hour), Target: simsite.TargetBattery}})
	c.Advance(10 * time.Minute)
	r := s.Measure()
	if !r.SourceAvailable || !r.Received.Equal(c.Now()) || r.Value != 700 {
		t.Errorf("the grid reading was %+v, want it delivered now", r)
	}
	if b := s.Battery(); !b.Received.Equal(t0) {
		t.Errorf("the battery's reading was received %s, want the one from before the silence at %s", b.Received, t0)
	}
	s.SetMeterFaults([]simsite.MeterFault{{Kind: simsite.FaultMissing, From: t0, To: t0.Add(time.Hour), Target: simsite.TargetBattery}})
	if r := s.Measure(); !r.SourceAvailable {
		t.Errorf("a missing battery reading made the grid's missing: %+v", r)
	}
	if b := s.Battery(); b.SourceAvailable {
		t.Errorf("the battery's reading %+v, want it missing", b)
	}
}
