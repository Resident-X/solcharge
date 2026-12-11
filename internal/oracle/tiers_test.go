package oracle

import (
	"testing"
	"time"
)

func tierSite(t *testing.T) *site {
	s := newSite(t, ModeSolar)
	s.p.StepA, s.p.UpHysteresisA, s.p.EvidenceSPerA, s.p.EvidenceMin = 0.5, 0.5, 5, 10*time.Second
	s.p.ProvenWindow, s.p.AdjustInterval, s.p.MaxProfilesPerHour = 120*time.Second, 8*time.Second, 240
	s.gridEvery, s.meterEvery = 10*time.Second, 10*time.Second
	s.houseW = 400
	return s
}

// Tier 1 never trims without a charger reading taken after the last change
// (plus the settle allowance) that shows the car followed.
func TestTrimNeedsConfirmation(t *testing.T) {
	s := tierSite(t)
	s.pvW = 400 + 2500
	s.runUntil(10*time.Minute, func(r Result) bool { return r.Action.Kind == ActCharge && r.Action.Amps > 6 })
	s.run(2 * time.Minute)
	lim := s.last.Action.Amps
	s.pvW = 400 + 6000       // lots more surplus …
	s.meterEvery = time.Hour // … but no further charger readings
	r := s.run(3 * time.Minute)
	if r.Action.Amps > lim+1 { // at most the one step a reading already confirmed
		t.Fatalf("trimmed from %v to %v A without confirmation", lim, r.Action.Amps)
	}
}

// Beyond max_profiles_per_hour, trims under 1 A wait; 1 A ones and every
// decrease still happen.
func TestProfileSoftCap(t *testing.T) {
	s := tierSite(t)
	s.pvW = 400 + 2500
	s.runUntil(10*time.Minute, func(r Result) bool { return r.Action.Kind == ActCharge && r.Action.Amps > 6 })
	s.run(2 * time.Minute)
	lim := s.last.Action.Amps
	s.in.Charger.ProfilesLastHour = 300
	s.pvW += 0.5 * 230 // supports half an amp more
	if r := s.run(2 * time.Minute); r.Action.Amps != lim {
		t.Fatalf("0.5 A trim over the cap: %v → %v A", lim, r.Action.Amps)
	}
	s.pvW -= 3 * 230 // a deficit
	if r := s.run(10 * time.Second); r.Action.Amps >= lim {
		t.Fatalf("decrease suppressed by the cap: %v A", r.Action.Amps)
	}
}

// No jump without live charger readings (closed loop, §5.3.9).
func TestNoJumpWithoutMeterValues(t *testing.T) {
	s := tierSite(t)
	s.meterEvery = 24 * time.Hour // never
	c := &s.in.Charger
	c.Status, c.TxActive = StatusAvailable, false
	s.pvW = 400 + 7000
	s.run(3 * time.Minute)
	c.Status, c.TxActive = StatusPreparing, true
	_, r := s.runUntil(time.Minute, func(r Result) bool { return r.Action.Kind == ActCharge })
	if r.Action.Amps != 6 {
		t.Fatalf("first limit %v A without MeterValues, want the 6 A floor", r.Action.Amps)
	}
}

// B4 (§5.2): a 2 kW load cycling 40 s on / 60 s off. The first steps are
// followed back up; from the third similar step the load-off windows are
// not chased (the limit stays at pre-step − S), until the cycle stops.
func TestCyclingLoadRecognised(t *testing.T) {
	s := tierSite(t)
	s.p.LoadAware, s.p.LoadAwareCycleOnly, s.p.EvidenceSPerA, s.p.EvidenceMin = true, true, 2, 10*time.Second
	s.gridEvery, s.gridOffset = 10*time.Second, 5*time.Second
	s.pvW, s.houseW = 400+5000, 400
	s.runUntil(15*time.Minute, func(r Result) bool { return r.Action.Amps >= 19 })
	start := s.now
	highAfterCycle := 0.0
	for s.now.Sub(start) < 15*time.Minute {
		on := s.now.Sub(start)%(100*time.Second) < 40*time.Second
		s.houseW = 400
		if on {
			s.houseW = 2400
		}
		r := s.run(5 * time.Second)
		if s.now.Sub(start) > 6*time.Minute && !on {
			highAfterCycle = max(highAfterCycle, r.Action.Amps)
		}
	}
	if highAfterCycle > 13 {
		t.Fatalf("load-off windows still chased after the cycle was recognised: %v A", highAfterCycle)
	}
	s.houseW = 400 // the cycle stops
	if r := s.run(8 * time.Minute); r.Action.Amps < 19 {
		t.Fatalf("not back up after the cycle stopped: %v A", r.Action.Amps)
	}
}
