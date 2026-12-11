package oracle

import (
	"math"
	"testing"
	"time"
)

// Regression tests for the independent safety review (ported from its repro).

// No charger MeterValues at all, status Charging, 600 W export: the limit
// must not ramp on the grid meter alone.
func TestReviewNoRampWithoutChargerMeter(t *testing.T) {
	p := testParams()
	s := DefaultSettings(32)
	s.Mode = ModeMinSolar
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, sydney)
	var st State
	var r Result
	gridAt := now
	for i := 0; i < 240; i++ { // 20 min
		if i%2 == 0 {
			gridAt = now
		}
		in := Inputs{
			Charger: ChargerState{Connected: true, Status: StatusCharging, TxActive: true, TxID: 1, TxStart: now},
			Solar:   SolarInput{GridW: -600, GridAt: gridAt, VoltageV: 230},
		}
		r, st = parityStep(t, &st, p, s, in, st, now)
		if r.LimitA > 6 {
			t.Fatalf("at %s: ramped to %v A without charger meter data", time.Duration(i)*5*time.Second, r.LimitA)
		}
		now = now.Add(5 * time.Second)
	}
}

// Implausible charger power must count as "no data", never move the limit
// up, and the 5 kW import must bring it down.
func TestReviewBadChargerPower(t *testing.T) {
	run := func(mode Mode, power, current float64) float64 {
		p := testParams()
		s := DefaultSettings(32)
		s.Mode = mode
		now := time.Date(2026, 12, 7, 12, 0, 0, 0, sydney)
		st := State{Charging: true, EverStarted: true, LimitA: 20, LastChange: now.Add(-time.Minute), PrevMode: mode, PrevSource: SourceBase}
		var r Result
		for i := 0; i < 360; i++ { // 30 min, grid importing 5 kW throughout
			in := Inputs{
				Charger: ChargerState{Connected: true, Status: StatusCharging, TxActive: true, TxID: 1, TxStart: now,
					PowerW: power, CurrentA: current, VoltageV: 230, MeterAt: now},
				Solar: SolarInput{GridW: 5000, GridAt: now, VoltageV: 230},
			}
			r, st = parityStep(t, &st, p, s, in, st, now)
			if r.LimitA > 20 {
				t.Fatalf("%s power %v: limit rose to %v", mode, power, r.LimitA)
			}
			now = now.Add(5 * time.Second)
		}
		return r.LimitA
	}
	for _, m := range []Mode{ModeSolar, ModeMinSolar} {
		for _, c := range []struct{ power, current float64 }{
			{4600, 20}, {math.NaN(), 20}, {math.Inf(1), 20}, {65535, 20}, {4600, math.NaN()}, {4600, 65535}, {-5000, 20},
		} {
			want := 6.0
			if m == ModeSolar {
				want = 0 // paused after the stop delay
			}
			if got := run(m, c.power, c.current); got != want {
				t.Errorf("%s power %v current %v under 5 kW import: limit %v, want %v", m, c.power, c.current, got, want)
			}
		}
	}
}

func TestReviewBadSolarInput(t *testing.T) {
	for _, g := range []float64{math.NaN(), math.Inf(-1), -1e6} {
		s := newSite(t, ModeMinSolar)
		s.pvW, s.houseW = 6000, 500
		s.step()
		s.run(5 * time.Minute)
		s.frozen = true
		s.in.Solar.GridW, s.in.Solar.GridAt = g, s.now
		for range 60 {
			s.now = s.now.Add(5 * time.Second)
			s.in.Solar.GridAt = s.now // keeps "arriving", but is garbage
			r := s.step()
			if r.SolarFresh {
				t.Fatalf("grid %v counted as fresh", g)
			}
		}
		if s.last.LimitA != 6 || s.last.Phase != PhaseHoldingMin {
			t.Fatalf("grid %v: %v A %s", g, s.last.LimitA, s.last.Phase)
		}
	}
}

func TestReviewResultFinite(t *testing.T) {
	s := newSite(t, ModeSolar)
	s.in.Charger.PowerW, s.in.Charger.MeterWh, s.in.Charger.VoltageV = math.NaN(), math.Inf(1), math.NaN()
	s.in.Solar.PVW, s.in.Solar.VoltageV = math.NaN(), math.Inf(1)
	r, _ := parityStep(t, s, s.p, s.s, s.in, s.st, s.now)
	for name, v := range map[string]float64{"ev": r.EVPowerW, "surplus": r.SurplusW, "volt": r.VoltageV, "kwh": r.Session.KWh, "limit": r.LimitA} {
		if !finite(v) {
			t.Errorf("%s = %v", name, v)
		}
	}
}

// A limit applied up to 10 s late must not be mistaken for a car-limited car,
// and the ramp must still complete.
func TestReviewSlowApplyNotCarLimited(t *testing.T) {
	s := newSite(t, ModeSolar)
	s.lag = 10 * time.Second
	s.pvW, s.houseW = 6000, 500 // 5.4 kW → 23 A
	s.step()
	for range 180 {
		s.now = s.now.Add(5 * time.Second)
		if r := s.step(); r.CarLimited {
			t.Fatalf("flagged car-limited while the charger was only slow (limit %v)", r.LimitA)
		}
	}
	if s.last.LimitA != 23 {
		t.Fatalf("ramp with a slow charger ended at %v A, want 23", s.last.LimitA)
	}
}

// "Charging" with ~0 A drawn is a resting car: not car-limited, and car_idle applies.
func TestReviewChargingAtZeroDraw(t *testing.T) {
	s := newSite(t, ModeFast)
	s.carMaxA = 0
	s.step()
	for range 80 {
		s.now = s.now.Add(5 * time.Second)
		s.in.Charger.Status = StatusCharging // the charger keeps saying Charging
		r := s.step()
		if r.CarLimited {
			t.Fatal("resting car flagged car-limited")
		}
	}
	if s.last.Phase != PhaseCarIdle {
		t.Fatalf("phase %s, want car_idle", s.last.Phase)
	}
}
