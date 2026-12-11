package oracle

import (
	"strings"
	"testing"
	"time"
)

// §5.2a tests: car-limited tracking, sensor timing, relay budget, watchdog.

func TestCarLimitedTracksCar(t *testing.T) {
	s := newSite(t, ModeSolar)
	s.pvW, s.houseW = 7500, 500 // 7 kW spare → 30 A wanted
	s.carMaxA = 16
	s.step()
	maxA := 0.0
	for range 120 { // 10 min
		s.now = s.now.Add(5 * time.Second)
		r := s.step()
		maxA = max(maxA, r.LimitA)
	}
	r := s.last
	if r.LimitA != 18 || !r.CarLimited || r.CarMaxSeenA != 16 {
		t.Fatalf("car capped at 16 A: limit %v car_limited %v max_seen %v", r.LimitA, r.CarLimited, r.CarMaxSeenA)
	}
	if maxA > 18 {
		t.Fatalf("limit wandered to %v A above a 16 A car", maxA)
	}
	if !strings.Contains(r.Reason, "car drawing 16 A") {
		t.Fatalf("reason %q", r.Reason)
	}
	// The car lifts its cap: follow it back up.
	s.carMaxA = 32
	s.run(5 * time.Minute)
	// 6.9 kW / 230 V = 30.0 A; the 0.3 A up-hysteresis leaves 29 A.
	if s.last.LimitA != 29 || s.last.CarLimited {
		t.Fatalf("after cap lifted: %v A car_limited %v", s.last.LimitA, s.last.CarLimited)
	}
}

func TestCarLimitedFastStaysAtMax(t *testing.T) {
	s := newSite(t, ModeFast)
	s.carMaxA = 16
	s.step()
	s.run(10 * time.Minute)
	if s.last.LimitA != 32 || !s.last.CarLimited {
		t.Fatalf("fast with 16 A car: %v A car_limited %v", s.last.LimitA, s.last.CarLimited)
	}
}

func TestKettleSpikeNoPause(t *testing.T) {
	s := chargingAt(t, ModeSolar, 4000, 500)
	s.p.StopDelay = 600 * time.Second
	s.run(5 * time.Minute)
	if s.last.LimitA != 14 {
		t.Fatalf("setup %v", s.last.LimitA)
	}
	s.houseW = 2500 // kettle: 2 kW for 3 min
	if r := s.run(5 * time.Second); r.LimitA != 6 {
		t.Fatalf("deficit should act on the latest sample: %v A", r.LimitA)
	}
	for range 35 {
		s.now = s.now.Add(5 * time.Second)
		if r := s.step(); r.Action.Kind != ActCharge {
			t.Fatalf("paused during a 3 min kettle: %s", r.Phase)
		}
	}
	s.houseW = 500
	took, _ := s.runUntil(5*time.Minute, func(r Result) bool { return r.LimitA == 14 })
	if took > 3*time.Minute {
		t.Fatalf("recovery took %s", took)
	}
}

func TestNoOscillationWithSkewedSensors(t *testing.T) {
	cases := []struct {
		name                   string
		gridEvery, meterEvery  time.Duration
		gridOffset, meterOffst time.Duration
		meterInterval          time.Duration
	}{
		{"grid 10s, meter 10s offset 5s", 10 * time.Second, 10 * time.Second, 0, 5 * time.Second, 10 * time.Second},
		{"grid 10s, meter 30s offset 5s", 10 * time.Second, 30 * time.Second, 0, 5 * time.Second, 30 * time.Second},
		{"grid 10s offset 5s, meter 30s", 10 * time.Second, 30 * time.Second, 5 * time.Second, 0, 30 * time.Second},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newSite(t, ModeSolar)
			s.gridEvery, s.gridOffset, s.meterEvery, s.meterOffset = c.gridEvery, c.gridOffset, c.meterEvery, c.meterOffst
			s.p.MeterInterval = c.meterInterval
			s.pvW, s.houseW = 4000, 500
			s.step()
			s.run(10 * time.Minute)
			settled := s.last.LimitA
			changes, prev := 0, settled
			for range 240 { // 20 min
				s.now = s.now.Add(5 * time.Second)
				r := s.step()
				if r.LimitA != prev {
					changes++
				}
				prev = r.LimitA
			}
			if settled != 14 || changes != 0 {
				t.Fatalf("settled %v A, %d changes in 20 min of steady sun", settled, changes)
			}
		})
	}
}

// cycle drives a solar site through charge → low solar → pause n times.
func budgetSite(t *testing.T, perHour, perDay int) *site {
	s := newSite(t, ModeSolar)
	s.p.StartDelay, s.p.StopDelay, s.p.MinOn, s.p.MinOff = 10*time.Second, 10*time.Second, 0, 0
	s.p.MaxPausesPerHour, s.p.MaxPausesPerDay = perHour, perDay
	s.houseW = 500
	s.step()
	return s
}

func (s *site) cloudCycle() Result {
	s.t.Helper()
	s.pvW = 4000
	s.runUntil(5*time.Minute, func(r Result) bool { return r.Action.Kind == ActCharge })
	s.run(time.Minute)
	s.pvW = 0
	s.run(2 * time.Minute)
	return s.last
}

func TestRelayBudgetPerHour(t *testing.T) {
	s := budgetSite(t, 2, 20)
	for i := range 2 {
		if r := s.cloudCycle(); r.Action.Kind != ActPause {
			t.Fatalf("cycle %d: not paused: %s", i, r.Phase)
		}
	}
	r := s.cloudCycle()
	if r.Action.Kind != ActCharge || r.Phase != PhaseHoldingMin || !strings.Contains(r.Reason, "pause budget spent") {
		t.Fatalf("budget spent: %+v %s %q", r.Action, r.Phase, r.Reason)
	}
	if r.PausesLastHour != 2 || r.PausesToday != 2 || s.st.Relay.Total != 2 {
		t.Fatalf("counters: hour %d day %d total %d", r.PausesLastHour, r.PausesToday, s.st.Relay.Total)
	}
	// Once the hour window frees up, pausing is allowed again.
	s.runUntil(time.Hour, func(r Result) bool { return r.Action.Kind == ActPause })
	if s.last.Phase != PhasePausedLowSolar {
		t.Fatalf("after window: %s", s.last.Phase)
	}
}

func TestRelayBudgetPerDayAndUserStopsCounted(t *testing.T) {
	s := budgetSite(t, 100, 3)
	s.cloudCycle()
	// A user stop (mode off) is not limited but counts.
	s.pvW = 4000
	s.runUntil(5*time.Minute, func(r Result) bool { return r.Action.Kind == ActCharge })
	s.s.Mode = ModeOff
	s.run(5 * time.Second)
	s.s.Mode = ModeSolar
	s.cloudCycle()
	if s.last.PausesToday != 3 {
		t.Fatalf("pauses today %d, want 3", s.last.PausesToday)
	}
	if r := s.cloudCycle(); r.Phase != PhaseHoldingMin {
		t.Fatalf("day budget spent but %s", r.Phase)
	}
	// Stale data still pauses: safety beats the budget.
	s.frozen = true
	s.run(4 * time.Minute)
	if s.last.Phase != PhasePausedStaleData {
		t.Fatalf("stale with spent budget: %s", s.last.Phase)
	}
	// Next local day resets the day count.
	if _, d := s.st.Relay.counts(time.Date(2026, 12, 8, 0, 0, 1, 0, sydney), sydney); d != 0 {
		t.Fatalf("day count on the next day: %d", d)
	}
}

func TestResumeWatchdogFiresOnce(t *testing.T) {
	s := budgetSite(t, 10, 20)
	s.cloudCycle() // charged, then paused on low solar
	s.carMaxA = 0  // the car fell asleep while paused
	s.pvW = 4000
	s.runUntil(5*time.Minute, func(r Result) bool { return r.Action.Kind == ActCharge })
	resumed := s.now
	wakes := 0
	var fired time.Time
	for range 360 { // 30 min
		s.now = s.now.Add(5 * time.Second)
		r := s.step()
		if r.Wake {
			wakes++
			fired = s.now
		}
		if s.now.Sub(resumed) >= ResumeWatchdog && (r.Phase != PhaseCarNotResuming || r.Alert == "") {
			t.Fatalf("at %s: phase %s alert %q", s.now.Sub(resumed), r.Phase, r.Alert)
		}
	}
	if wakes != 1 || fired.Sub(resumed) != ResumeWatchdog {
		t.Fatalf("wakes %d at %s", wakes, fired.Sub(resumed))
	}
	// The car wakes up: the phase clears.
	s.carMaxA = 32
	if r := s.run(10 * time.Second); r.Phase == PhaseCarNotResuming || r.Alert != "" {
		t.Fatalf("after waking: %s %q", r.Phase, r.Alert)
	}
}

func TestWatchdogNotArmedOnFirstStart(t *testing.T) {
	s := newSite(t, ModeFast)
	s.carMaxA = 0
	s.step()
	s.run(10 * time.Minute)
	if s.last.Phase != PhaseCarIdle || s.last.Wake {
		t.Fatalf("first start, car not drawing: %s wake=%v", s.last.Phase, s.last.Wake)
	}
}

func TestExpectedCarPowerAfterChange(t *testing.T) {
	p := testParams()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, sydney)
	change := now.Add(-15 * time.Second)
	tk := &tick{p: p, now: now, volt: 230,
		st: State{LimitA: 10, LastChange: change},
		in: Inputs{Charger: ChargerState{MeterAt: change.Add(-3 * time.Second)}}}
	if got, b := tk.carPowerForControl(1380); got != 2300 || !b {
		t.Fatalf("before a sample after the change: %v bridged=%v, want expected 10 A × 230", got, b)
	}
	// A sample after the change but inside the apply allowance still bridges.
	tk.in.Charger.MeterAt = change.Add(5 * time.Second)
	if got, b := tk.carPowerForControl(1380); got != 2300 || !b {
		t.Fatalf("sample inside the apply allowance: %v bridged=%v", got, b)
	}
	tk.in.Charger.MeterAt = change.Add(ApplyAllowance + time.Second)
	if got, b := tk.carPowerForControl(1380); got != 1380 || b {
		t.Fatalf("after a settled sample: %v bridged=%v, want measured", got, b)
	}
	tk.in.Charger.MeterAt = now.Add(-60 * time.Second)
	tk.st.LastChange = now.Add(-(ApplyAllowance + 2*p.MeterInterval)) // bridge expired
	if got, b := tk.carPowerForControl(1380); got != 1380 || b {
		t.Fatalf("expected value used too long: %v", got)
	}
}
