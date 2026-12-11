package oracle

import (
	"testing"
	"time"
)

// §5.2 start delay at plug-in: the surplus timer runs whether or not a car
// is plugged in, so a car plugged in after surplus has been sufficient for
// ≥ start_delay starts at once; otherwise it waits the remainder.
func TestStartDelayAcrossPlugIn(t *testing.T) {
	for _, tc := range []struct {
		name       string
		surplusFor time.Duration // before plug-in
		wantWait   time.Duration
	}{
		{"sustained for 3 min", 3 * time.Minute, 0}, // the live case: starts on the first tick
		{"exactly start_delay", 120 * time.Second, 0},
		{"only 30 s", 30 * time.Second, 90 * time.Second},
		{"none", 0, 120 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSite(t, ModeSolar)
			s.houseW = 400
			c := &s.in.Charger
			c.Status, c.TxActive = StatusAvailable, false // unplugged
			s.pvW = 400                                   // no surplus
			s.run(5 * time.Minute)
			s.pvW = 3400 // 3 kW of surplus from now on
			if tc.surplusFor > 0 {
				s.run(tc.surplusFor)
			}
			c.Status, c.TxActive = StatusPreparing, true // plug in
			waited, _ := s.runUntil(5*time.Minute, func(r Result) bool { return r.Action.Kind == ActCharge })
			waited -= 5 * time.Second // the first tick after plug-in
			if tc.surplusFor >= 3*time.Minute && waited != 0 {
				t.Fatalf("sustained surplus: started %s after plug-in, want the first tick", waited)
			}
			// The timer starts once the 30 s smoothing window supports the
			// minimum (≈15 s after the surplus appears), so up to 20 s more.
			if d := waited - tc.wantWait; d < 0 || d > 20*time.Second {
				t.Fatalf("started %s after plug-in, want %s", waited, tc.wantWait)
			}
		})
	}
}

// §5.2a deadband: the down-step fires on real import (above grid_budget_w
// at the current limit), not on the export margin; then it steps far
// enough to restore the margin.
func TestDownStepDeadband(t *testing.T) {
	s := newSite(t, ModeSolar)
	s.houseW, s.pvW = 400, 400+10*230+200 // 10 A plus 200 W to spare
	s.runUntil(10*time.Minute, func(r Result) bool { return r.Action.Kind == ActCharge && r.Action.Amps == 10 })
	s.run(2 * time.Minute)
	// Export of only 40 W at 10 A: inside the margin, no import → hold.
	s.pvW = 400 + 10*230 + 40
	for i := 0; i < 24; i++ {
		if r := s.run(5 * time.Second); r.Action.Amps != 10 {
			t.Fatalf("stepped to %v A while still exporting 40 W", r.Action.Amps)
		}
	}
	// 300 W of import at 10 A: down at once, to floor((10 A·V − 300 − 100) / V) = 8 A.
	s.pvW = 400 + 10*230 - 300
	r := s.run(5 * time.Second)
	if r.Action.Amps != 8 {
		t.Fatalf("on import: %v A, want 8 A at once", r.Action.Amps)
	}
}

// Live 2026-12-08: limit 13 A, the car's own maximum drops to 11 A. The
// grid meter sees the extra export before the charger reading does; no
// tier may step up on that (it went to 14 A until car_limited latched).
// The limit never exceeds 13 A, parks at 11 + 2 A, and resumes after.
func TestCarCappedMidSessionNoStepUp(t *testing.T) {
	s := newSite(t, ModeSolar)
	s.p.StepA, s.p.UpHysteresisA, s.p.EvidenceSPerA, s.p.EvidenceMin = 0.5, 0.5, 5, 10*time.Second
	s.p.ProvenWindow, s.p.AdjustInterval = 120*time.Second, 8*time.Second
	s.gridEvery, s.meterEvery, s.meterOffset = 10*time.Second, 10*time.Second, 5*time.Second
	s.houseW, s.pvW = 400, 400+3250 // supports 13 A with margin and hysteresis
	s.runUntil(15*time.Minute, func(r Result) bool { return r.Action.Kind == ActCharge && r.Action.Amps == 13 })
	s.run(2 * time.Minute)
	if s.last.Action.Amps != 13 {
		t.Fatalf("setup: %v A", s.last.Action.Amps)
	}
	s.carMaxA = 11
	parked := false
	for i := 0; i < 36; i++ { // 3 min
		r := s.run(5 * time.Second)
		if r.Action.Amps > 13 {
			t.Fatalf("stepped up to %v A while the car was capped at 11 A", r.Action.Amps)
		}
		parked = parked || (r.CarLimited && r.Action.Amps == 13)
	}
	if !parked {
		t.Fatalf("not parked at 13 A (car_limited %v, %v A)", s.last.CarLimited, s.last.Action.Amps)
	}
	s.carMaxA = 32 // cap lifted
	r := s.run(3 * time.Minute)
	if r.CarLimited || r.Action.Amps < 13 || r.Action.Amps > 13.5 {
		t.Fatalf("after the cap lifted: car_limited %v, %v A", r.CarLimited, r.Action.Amps)
	}
}
