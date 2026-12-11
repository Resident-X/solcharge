package oracle

import (
	"strings"
	"testing"
	"time"
)

// checkRamp fails if any up-step exceeds ramp_up_a or comes sooner than
// adjust_interval after the previous change.
type rampChecker struct {
	t      *testing.T
	p      Params
	lastA  float64
	lastAt time.Time
}

func (c *rampChecker) see(now time.Time, r Result) {
	c.t.Helper()
	a := r.LimitA
	if a > c.lastA && c.lastA > 0 {
		if a-c.lastA > c.p.RampUpA {
			c.t.Fatalf("%s: ramp %v → %v exceeds %v", now.Format("15:04:05"), c.lastA, a, c.p.RampUpA)
		}
		if now.Sub(c.lastAt) < c.p.AdjustInterval {
			c.t.Fatalf("%s: ramp after %s < adjust_interval", now.Format("15:04:05"), now.Sub(c.lastAt))
		}
	}
	if a != c.lastA {
		c.lastA, c.lastAt = a, now
	}
}

func TestRestartStartsAtFloorAndRamps(t *testing.T) {
	for _, mode := range []Mode{ModeFast, ModeMinSolar} {
		t.Run(string(mode), func(t *testing.T) {
			s := newSite(t, mode)
			s.pvW, s.houseW = 9000, 200 // plenty of surplus
			r := s.step()               // zero State == fresh daemon start
			if r.Action.Kind != ActCharge || r.Action.Amps != 6 {
				t.Fatalf("first action %+v, want charge 6 A", r.Action)
			}
			rc := &rampChecker{t: t, p: s.p, lastA: 6, lastAt: s.now}
			for range 60 {
				s.now = s.now.Add(5 * time.Second)
				rc.see(s.now, s.step())
			}
			if s.last.LimitA != 32 {
				t.Fatalf("did not reach 32 A, at %v", s.last.LimitA)
			}
		})
	}
}

func TestSolarStartDelayRampAndReason(t *testing.T) {
	s := newSite(t, ModeSolar)
	s.pvW, s.houseW = 4000, 500 // spare 3.5 kW - 100 W margin → 14 A
	r := s.step()
	if r.Phase != PhaseStarting || r.Action.Kind != ActPause {
		t.Fatalf("t0: %s %+v", r.Phase, r.Action)
	}
	took, r := s.runUntil(10*time.Minute, func(r Result) bool { return r.Action.Kind == ActCharge })
	if took != 120*time.Second {
		t.Fatalf("started after %s, want start_delay 120s", took)
	}
	if r.LimitA != 6 || r.Phase != PhaseCharging {
		t.Fatalf("start: %v A phase %s", r.LimitA, r.Phase)
	}
	rc := &rampChecker{t: t, p: s.p, lastA: 6, lastAt: s.now}
	for range 40 {
		s.now = s.now.Add(5 * time.Second)
		rc.see(s.now, s.step())
	}
	if s.last.LimitA != 14 {
		t.Fatalf("settled at %v A, want 14", s.last.LimitA)
	}
	if s.last.Reason != "Solar: 3.4 kW spare → 14 A" {
		t.Fatalf("reason %q", s.last.Reason)
	}
	if s.last.SurplusW != 3500 {
		t.Fatalf("surplus_w %v, want ev-grid = 3500", s.last.SurplusW)
	}
}

func TestStartDelayNeedsContinuousSurplus(t *testing.T) {
	s := newSite(t, ModeSolar)
	s.p.SmoothWindow = 0
	s.pvW, s.houseW = 4000, 500
	s.step()
	s.run(100 * time.Second)
	s.pvW = 0 // one dip resets the timer
	s.run(5 * time.Second)
	s.pvW = 4000
	took, _ := s.runUntil(10*time.Minute, func(r Result) bool { return r.Action.Kind == ActCharge })
	if took < 120*time.Second {
		t.Fatalf("started %s after the dip, want >= 120s", took)
	}
}

// chargingAt brings a solar site to a steady charge at the given surplus.
func chargingAt(t *testing.T, mode Mode, pv, house float64) *site {
	t.Helper()
	s := newSite(t, mode)
	s.pvW, s.houseW = pv, house
	s.step()
	s.run(5 * time.Minute)
	if s.last.Action.Kind != ActCharge {
		t.Fatalf("setup: not charging: %s %q", s.last.Phase, s.last.Reason)
	}
	return s
}

func TestRampDownIsImmediate(t *testing.T) {
	s := chargingAt(t, ModeSolar, 4000, 500)
	if s.last.LimitA != 14 {
		t.Fatalf("setup at %v", s.last.LimitA)
	}
	s.pvW = 2500 // spare 2.0 kW → 8 A
	s.now = s.now.Add(5 * time.Second)
	if r := s.step(); r.LimitA >= 14 {
		t.Fatalf("no immediate ramp-down: %v", r.LimitA)
	}
	prev := s.last.LimitA
	for range 7 {
		s.now = s.now.Add(5 * time.Second)
		r := s.step()
		if r.LimitA > prev {
			t.Fatalf("limit rose during ramp-down: %v → %v", prev, r.LimitA)
		}
		prev = r.LimitA
	}
	if prev != 8 {
		t.Fatalf("settled at %v, want 8", prev)
	}
}

func TestStopDelayHoldsMinThenPauses(t *testing.T) {
	s := chargingAt(t, ModeSolar, 4000, 500)
	s.run(5 * time.Minute) // past min_on
	s.pvW = 1000           // spare 0.5 kW < 1.4 kW
	took, r := s.runUntil(10*time.Minute, func(r Result) bool {
		if r.Action.Kind == ActCharge && r.LimitA > 6 && r.Phase == PhaseHoldingMin {
			t.Fatalf("holding above min: %v", r.LimitA)
		}
		return r.Action.Kind == ActPause
	})
	// Smoothing (30 s window) delays the drop below minimum by a few samples.
	if took < 300*time.Second || took > 330*time.Second {
		t.Fatalf("paused after %s, want ~stop_delay 300s", took)
	}
	if r.Phase != PhasePausedLowSolar || !strings.HasPrefix(r.Reason, "Paused: surplus below 1.4 kW") {
		t.Fatalf("phase %s reason %q", r.Phase, r.Reason)
	}
}

func TestMinOnDwell(t *testing.T) {
	s := newSite(t, ModeSolar)
	s.p.StopDelay = 30 * time.Second
	s.pvW, s.houseW = 4000, 500
	s.step()
	s.runUntil(5*time.Minute, func(r Result) bool { return r.Action.Kind == ActCharge })
	started := s.now
	s.pvW = 0
	s.runUntil(10*time.Minute, func(r Result) bool { return r.Action.Kind == ActPause })
	if on := s.now.Sub(started); on < 300*time.Second {
		t.Fatalf("paused %s after start, min_on is 300s", on)
	}
}

func TestMinOffDwellAndModeChangeBypass(t *testing.T) {
	s := chargingAt(t, ModeSolar, 4000, 500)
	s.run(5 * time.Minute)
	s.pvW = 0
	s.runUntil(10*time.Minute, func(r Result) bool { return r.Action.Kind == ActPause })
	pausedAt := s.now
	s.pvW = 4000
	took, _ := s.runUntil(10*time.Minute, func(r Result) bool { return r.Action.Kind == ActCharge })
	if s.now.Sub(pausedAt) < 300*time.Second {
		t.Fatalf("restarted %s after pause, min_off is 300s (took %s)", s.now.Sub(pausedAt), took)
	}

	// Same again, but a mode change bypasses min_off.
	s.run(5 * time.Minute)
	s.pvW = 0
	s.runUntil(10*time.Minute, func(r Result) bool { return r.Action.Kind == ActPause })
	s.pvW = 4000
	s.run(160 * time.Second) // start_delay satisfied, min_off not
	if s.last.Action.Kind != ActPause || !strings.Contains(s.last.Reason, "minimum off time") {
		t.Fatalf("expected min_off wait, got %s %q", s.last.Phase, s.last.Reason)
	}
	s.s.Mode = ModeMinSolar
	s.run(5 * time.Second)
	s.s.Mode = ModeSolar
	if r := s.run(5 * time.Second); r.Action.Kind != ActCharge {
		t.Fatalf("mode change did not bypass min_off: %s %q", r.Phase, r.Reason)
	}
}

func TestStaleDataSolar(t *testing.T) {
	s := chargingAt(t, ModeSolar, 4000, 500)
	s.frozen = true
	lastFresh := s.now
	prev := s.last.LimitA
	var stalePhaseAt time.Time
	for range 80 {
		s.now = s.now.Add(5 * time.Second)
		r := s.step()
		if r.LimitA > prev && r.Action.Kind == ActCharge {
			t.Fatalf("ramped up on stale data: %v → %v", prev, r.LimitA)
		}
		if r.Action.Kind == ActCharge {
			prev = r.LimitA
		}
		age := s.now.Sub(lastFresh)
		switch {
		case age < 60*time.Second:
			if !r.SolarFresh {
				t.Fatalf("stale too early at %s", age)
			}
		case age < 180*time.Second:
			if r.SolarFresh || r.Phase != PhaseHoldingMin || r.LimitA != 6 {
				t.Fatalf("at %s: fresh=%v %s %v A, want holding 6 A", age, r.SolarFresh, r.Phase, r.LimitA)
			}
		default:
			if r.Phase != PhasePausedStaleData || r.Action.Kind != ActPause {
				t.Fatalf("at %s: %s %+v, want paused_stale_data", age, r.Phase, r.Action)
			}
			if stalePhaseAt.IsZero() {
				stalePhaseAt = s.now
			}
		}
	}
	if s.last.SurplusW != 0 {
		t.Fatalf("surplus_w %v on stale data", s.last.SurplusW)
	}
	// Data returns: the restart obeys start_delay (and min_off).
	s.frozen = false
	if r := s.run(5 * time.Second); r.Action.Kind != ActPause || r.Phase != PhaseStarting {
		t.Fatalf("instant restart after stale: %s", r.Phase)
	}
}

func TestStaleDataMinSolarNeverRampsUp(t *testing.T) {
	s := chargingAt(t, ModeMinSolar, 6000, 500) // would like 23 A
	s.frozen = true
	s.run(55 * time.Second)
	at := s.last.LimitA
	for range 200 {
		s.now = s.now.Add(5 * time.Second)
		r := s.step()
		if r.Action.Kind != ActCharge || r.LimitA > at {
			t.Fatalf("min_solar stale: %+v (was %v)", r.Action, at)
		}
	}
	if s.last.LimitA != 6 || s.last.Phase != PhaseHoldingMin {
		t.Fatalf("min_solar stale: %v A %s", s.last.LimitA, s.last.Phase)
	}
}

func TestStaleDataFast(t *testing.T) {
	s := newSite(t, ModeFast)
	s.frozen = true
	s.in.Solar.GridAt = time.Time{} // never had data
	s.step()
	s.run(5 * time.Minute)
	if s.last.LimitA != 32 {
		t.Fatalf("fast should ignore stale data without a ceiling, at %v", s.last.LimitA)
	}
	// §5.2b: the import ceiling cannot act without grid data; fast still runs.
	s = newSite(t, ModeFast)
	s.p.ImportCeilingW = 9000
	s.frozen = true
	s.in.Solar.GridAt = time.Time{}
	s.step()
	s.run(5 * time.Minute)
	if s.last.LimitA != 32 {
		t.Fatalf("fast+ceiling without data: %v", s.last.LimitA)
	}
}

func TestChargerOfflineAndReconnect(t *testing.T) {
	s := chargingAt(t, ModeSolar, 4000, 500)
	s.in.Charger.Connected = false
	r := s.run(5 * time.Second)
	if r.Action.Kind != ActNone || r.Phase != PhaseChargerOffline || r.Finished != nil {
		t.Fatalf("offline: %+v %s finished=%v", r.Action, r.Phase, r.Finished)
	}
	s.run(time.Minute)
	if s.last.Action.Kind != ActNone {
		t.Fatal("command sent while offline")
	}
	s.in.Charger.Connected = true
	if r := s.run(5 * time.Second); r.Action.Kind != ActCharge || r.LimitA != 6 {
		t.Fatalf("reconnect: %+v, want resume at the floor", r.Action)
	}
}

func TestFault(t *testing.T) {
	s := chargingAt(t, ModeFast, 0, 500)
	s.in.Charger.Status, s.in.Charger.ErrorCode = StatusFaulted, "GroundFailure"
	r := s.run(5 * time.Second)
	if r.Action.Kind != ActStop || r.Phase != PhaseFault || r.Reason != "Charger fault: GroundFailure" || r.Alert == "" {
		t.Fatalf("fault: %+v %s %q", r.Action, r.Phase, r.Reason)
	}
	s.in.Charger.Status, s.in.Charger.ErrorCode = StatusCharging, ""
	if r := s.run(5 * time.Second); r.LimitA != 6 {
		t.Fatalf("after fault: %v A, want the floor", r.LimitA)
	}
}

func TestUnplugged(t *testing.T) {
	cases := []struct {
		mode Mode
		want Action
	}{
		{ModeOff, Action{Kind: ActStop}},
		{ModeSolar, Action{Kind: ActPause}},
		{ModeMinSolar, Action{Kind: ActCharge, Amps: 6}},
		{ModeFast, Action{Kind: ActCharge, Amps: 6}},
	}
	for _, c := range cases {
		s := newSite(t, c.mode)
		s.in.Charger.Status, s.in.Charger.TxActive = StatusAvailable, false
		r := s.step()
		if r.Phase != PhaseUnplugged || r.Action != c.want {
			t.Errorf("%s: %s %+v want %+v", c.mode, r.Phase, r.Action, c.want)
		}
	}
	// Unplug cancels boost and ends the session.
	s := chargingAt(t, ModeFast, 0, 500)
	s.s.Boost = &Boost{Until: s.now.Add(time.Hour)}
	s.in.Charger.Status, s.in.Charger.TxActive = StatusAvailable, false
	// Available for less than UnplugConfirm is not yet "gone".
	r := s.run(25 * time.Second)
	if r.BoostEnded != "" || !r.Session.Active || r.Unplugged {
		t.Fatalf("brief Available: boostEnded=%q session=%v", r.BoostEnded, r.Session.Active)
	}
	ended, finished := false, false
	for range 3 {
		r = s.run(5 * time.Second)
		ended = ended || r.BoostEnded == "unplugged"
		finished = finished || r.Finished != nil
	}
	if !ended || !finished || !r.Unplugged || r.Session.Active {
		t.Fatalf("unplug: boostEnded=%v finished=%v unplugged=%v", ended, finished, r.Unplugged)
	}
}

func TestEffectiveMax(t *testing.T) {
	cases := []struct {
		name    string
		mode    Mode // rule mode (rule always active)
		hard    float64
		maxSet  float64
		fastSet float64
		rule    *float64
		boost   *Boost
		want    float64
	}{
		{"solar: max_current caps", ModeMinSolar, 32, 16, 32, nil, nil, 16},
		{"solar: rule caps", ModeMinSolar, 32, 32, 32, ptr(10.0), nil, 10},
		{"solar: hard caps", ModeMinSolar, 20, 32, 32, nil, nil, 20},
		{"fast: fast_current is the rate", ModeFast, 32, 10, 16, nil, nil, 16},
		{"fast: rule max_current is the rate", ModeFast, 32, 10, 16, ptr(25.0), nil, 25},
		{"fast: hard caps the rule", ModeFast, 20, 32, 32, ptr(25.0), nil, 20},
		{"boost: fast_current", ModeOff, 32, 10, 20, ptr(8.0), &Boost{KWhTarget: 50}, 20},
		{"boost: own amps", ModeOff, 32, 10, 20, nil, &Boost{KWhTarget: 50, Amps: 12}, 12},
		{"boost: amps capped by hard", ModeOff, 16, 32, 32, nil, &Boost{KWhTarget: 50, Amps: 32}, 16},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newSite(t, ModeSolar)
			s.pvW = 20000 // plenty of surplus for the solar modes
			s.p.HardMaxCurrent = c.hard
			s.s.MaxCurrent, s.s.FastCurrent, s.s.Boost = c.maxSet, c.fastSet, c.boost
			s.s.Schedule = []Rule{{ID: "r", Enabled: true, Days: []string{"mon"}, Start: "00:00", End: "00:00", Mode: c.mode, MaxCurrent: c.rule}}
			s.step()
			s.run(10 * time.Minute)
			if s.last.LimitA != c.want || s.last.EffectiveMax != c.want {
				t.Fatalf("limit %v effMax %v want %v (%s)", s.last.LimitA, s.last.EffectiveMax, c.want, s.last.Reason)
			}
		})
	}
	// Lowering fast_current drops the limit on the next tick.
	s := chargingAt(t, ModeFast, 0, 500)
	s.s.FastCurrent = 10
	if r := s.run(5 * time.Second); r.LimitA != 10 {
		t.Fatalf("fast_current lowered: %v", r.LimitA)
	}
}

func TestPrecedence(t *testing.T) {
	rule := Rule{ID: "r", Name: "Cheap", Enabled: true, Days: []string{"mon"}, Start: "11:00", End: "13:00", Mode: ModeMinSolar}
	s := newSite(t, ModeOff)
	r := s.step()
	if r.EffectiveMode != ModeOff || r.ModeSource != SourceBase || r.Reason != "Off" {
		t.Fatalf("base: %s %s %q", r.EffectiveMode, r.ModeSource, r.Reason)
	}
	s.s.Schedule = []Rule{rule}
	r = s.step()
	if r.EffectiveMode != ModeMinSolar || r.ModeSource != SourceSchedule || r.ActiveRule == nil || r.ActiveRule.ID != "r" {
		t.Fatalf("schedule: %s %s %v", r.EffectiveMode, r.ModeSource, r.ActiveRule)
	}
	s.s.Boost = &Boost{Until: s.now.Add(time.Hour)}
	r = s.step()
	if r.EffectiveMode != ModeFast || r.ModeSource != SourceBoost || !r.Boost.Active {
		t.Fatalf("boost: %s %s %+v", r.EffectiveMode, r.ModeSource, r.Boost)
	}
	// Rule budget overrides the setting while active.
	s.s.Boost = nil
	s.s.GridBudgetW = 500
	s.s.Schedule[0].GridBudgetW = ptr(1500.0)
	if r := s.step(); r.GridBudgetW != 1500 {
		t.Fatalf("budget %v", r.GridBudgetW)
	}
	s.s.Schedule = nil
	if r := s.step(); r.GridBudgetW != 500 {
		t.Fatalf("budget %v", r.GridBudgetW)
	}
}

func TestBoostExpiry(t *testing.T) {
	s := newSite(t, ModeSolar)
	s.s.Boost = &Boost{Until: s.now.Add(10 * time.Minute)}
	s.step()
	r := s.run(9*time.Minute + 55*time.Second)
	if !r.Boost.Active || r.EffectiveMode != ModeFast || r.BoostEnded != "" {
		t.Fatalf("before expiry: %+v", r.Boost)
	}
	r = s.run(5 * time.Second)
	if r.BoostEnded != "time" || r.EffectiveMode != ModeSolar || r.ModeSource != SourceBase {
		t.Fatalf("at expiry: ended=%q mode=%s", r.BoostEnded, r.EffectiveMode)
	}

	// Energy: 2 kWh after a boost started at 1 kWh into the session.
	s = newSite(t, ModeOff)
	s.in.Charger.TxStartWh, s.in.Charger.MeterWh = 10000, 11000
	s.s.Boost = &Boost{KWhTarget: 2, StartKWh: 1}
	r = s.step()
	if !r.Boost.Active || r.Boost.KWhDone != 0 {
		t.Fatalf("energy boost start: %+v", r.Boost)
	}
	s.in.Charger.MeterWh = 12999
	if r := s.run(5 * time.Second); !r.Boost.Active {
		t.Fatal("ended early")
	}
	s.in.Charger.MeterWh = 13000
	if r := s.run(5 * time.Second); r.BoostEnded != "energy" || r.Action.Kind != ActStop { // base mode off
		t.Fatalf("energy expiry: %q %+v", r.BoostEnded, r.Action)
	}
}

func TestBoostSurvivesRestartAndIgnoresTarget(t *testing.T) {
	s := newSite(t, ModeOff)
	s.s.SessionTargetKWh = 1
	s.in.Charger.MeterWh = 5000 // already past the target
	s.s.Boost = &Boost{Until: s.now.Add(time.Hour)}
	r := s.step() // zero engine state, persisted boost
	if r.Action.Kind != ActCharge || r.LimitA != 6 || r.ModeSource != SourceBoost {
		t.Fatalf("restart with boost: %+v %s", r.Action, r.ModeSource)
	}
}

func TestSessionTarget(t *testing.T) {
	s := chargingAt(t, ModeFast, 0, 500)
	s.s.SessionTargetKWh = 2
	s.in.Charger.MeterWh = 1999
	if r := s.run(5 * time.Second); r.Action.Kind != ActCharge {
		t.Fatal("paused before target")
	}
	s.in.Charger.MeterWh = 2000
	r := s.run(5 * time.Second)
	if r.Phase != PhaseTargetReached || r.Action.Kind != ActPause { // zero_limit: 0 A, tx stays open
		t.Fatalf("target: %s %+v", r.Phase, r.Action)
	}
	// Stays paused until unplug.
	if r := s.run(10 * time.Minute); r.Phase != PhaseTargetReached {
		t.Fatalf("target latch: %s", r.Phase)
	}
}

func TestImportCeiling(t *testing.T) {
	s := newSite(t, ModeFast)
	s.p.ImportCeilingW = 7000
	s.houseW = 3000
	s.step()
	s.run(10 * time.Minute)
	// House 3 kW + EV must stay ≤ 7 kW → EV ≤ 17 A (3910 W).
	if s.last.LimitA != 17 {
		t.Fatalf("ceiling headroom: %v A", s.last.LimitA)
	}
	s.houseW = 5000         // grid now 8.9 kW
	s.run(30 * time.Second) // over the ceiling for 25 s
	if s.last.LimitA != 17 {
		t.Fatalf("stepped down before 30 s: %v", s.last.LimitA)
	}
	r := s.run(5 * time.Second)
	if r.LimitA != 8 || !strings.Contains(r.Reason, "ceiling") {
		t.Fatalf("ceiling step-down: %v A %q", r.LimitA, r.Reason)
	}
	// House alone over the ceiling: hold the floor (never below it).
	s.houseW = 9000
	s.run(5 * time.Minute)
	if s.last.LimitA != 6 {
		t.Fatalf("ceiling floor: %v", s.last.LimitA)
	}
}

func TestGridBudget(t *testing.T) {
	s := chargingAt(t, ModeMinSolar, 2000, 500) // spare 1.5 kW → 6 A
	s.s.GridBudgetW = 1000                      // +1 kW import allowed → 10 A
	s.run(3 * time.Minute)
	if s.last.LimitA != 10 {
		t.Fatalf("budget: %v", s.last.LimitA)
	}
}

func TestMinSolarBelowMinimumHolds(t *testing.T) {
	s := chargingAt(t, ModeMinSolar, 500, 500)
	if s.last.LimitA != 6 || s.last.Phase != PhaseHoldingMin {
		t.Fatalf("%v %s", s.last.LimitA, s.last.Phase)
	}
	s.run(30 * time.Minute)
	if s.last.Action.Kind != ActCharge {
		t.Fatal("min_solar paused")
	}
}

func TestPauseMethodNone(t *testing.T) {
	s := newSite(t, ModeSolar)
	s.p.PauseMethod = PauseNone
	s.pvW, s.houseW = 4000, 500
	s.step()
	s.run(10 * time.Minute)
	s.pvW = 0
	s.run(20 * time.Minute)
	if s.last.Action.Kind != ActCharge || s.last.LimitA != 6 {
		t.Fatalf("pause_method none paused on low solar: %s", s.last.Phase)
	}
	s.frozen = true
	s.run(20 * time.Minute)
	if s.last.Action.Kind != ActCharge || s.last.LimitA != 6 {
		t.Fatalf("pause_method none paused on stale data: %s", s.last.Phase)
	}
}

func TestCarIdle(t *testing.T) {
	s := newSite(t, ModeFast)
	s.carMaxA = 0 // full battery: offered but not drawing
	s.step()
	s.run(5 * time.Minute)
	if s.last.Phase == PhaseCarIdle {
		t.Fatal("idle too early")
	}
	r := s.run(10 * time.Second)
	if r.Phase != PhaseCarIdle || r.Action.Kind != ActCharge {
		t.Fatalf("car idle: %s %+v", r.Phase, r.Action)
	}
}

func TestStepDoesNotAliasSamples(t *testing.T) {
	s := chargingAt(t, ModeSolar, 4000, 500)
	before := append([]sample(nil), s.st.Samples...)
	st := s.st
	parityStep(t, s, s.p, s.s, s.in, st, s.now.Add(5*time.Second))
	for i := range before {
		if st.Samples[i] != before[i] {
			t.Fatal("Step mutated the caller's state")
		}
	}
}

func TestVoltageFallback(t *testing.T) {
	s := newSite(t, ModeMinSolar)
	s.in.Solar.VoltageV = 0
	if r := s.step(); r.VoltageV != 230 {
		t.Fatalf("voltage %v", r.VoltageV)
	}
	s.in.Solar.VoltageV = 245
	if r := s.step(); r.VoltageV != 245 {
		t.Fatalf("voltage %v", r.VoltageV)
	}
}

func TestOffStopsEvenWithPauseMethodNone(t *testing.T) {
	s := chargingAt(t, ModeFast, 0, 500)
	s.p.PauseMethod = PauseNone
	s.s.Mode = ModeOff
	if r := s.run(5 * time.Second); r.Action.Kind != ActStop || r.Phase != PhaseOff {
		t.Fatalf("off: %+v %s", r.Action, r.Phase)
	}
}

func TestChargerMeterIntervalUsed(t *testing.T) {
	s := newSite(t, ModeFast)
	s.in.Charger.MeterInterval = 30 * time.Second
	s.in.Charger.Status, s.in.Charger.PowerW, s.in.Charger.MeterAt = StatusCharging, 1000, s.now.Add(-60*time.Second)
	r, _ := parityStep(t, s, s.p, s.s, s.in, s.st, s.now)
	if r.EVPowerW != 1000 {
		t.Fatalf("60 s old sample with a 30 s interval should be fresh: %v", r.EVPowerW)
	}
}

func TestEVPowerEstimate(t *testing.T) {
	p := testParams()
	now := time.Now()
	c := ChargerState{Connected: true, Status: StatusCharging, PowerW: 3000, MeterAt: now.Add(-20 * time.Second), VoltageV: 240}
	if got := evPowerW(p, c, 10, 230, now); got != 3000 {
		t.Fatalf("fresh meter: %v", got)
	}
	c.MeterAt = now.Add(-31 * time.Second)
	if got := evPowerW(p, c, 10, 230, now); got != 2400 {
		t.Fatalf("estimate limit×V: %v", got)
	}
	c.OfferedA = 12
	if got := evPowerW(p, c, 10, 230, now); got != 2880 {
		t.Fatalf("estimate offered×V: %v", got)
	}
	c.Status = StatusSuspendedEV
	if got := evPowerW(p, c, 10, 230, now); got != 0 {
		t.Fatalf("not charging: %v", got)
	}
}

func TestNoRampWithoutTransaction(t *testing.T) {
	s := newSite(t, ModeFast)
	s.in.Charger.TxActive, s.in.Charger.Status = false, StatusFinishing // e.g. after Stop, RemoteStart pending
	s.step()
	s.run(3 * time.Minute)
	if s.last.LimitA != 6 {
		t.Fatalf("ramped to %v without a transaction", s.last.LimitA)
	}
	s.in.Charger.TxActive, s.in.Charger.TxID = true, 2
	s.run(3 * time.Minute)
	if s.last.LimitA <= 6 {
		t.Fatal("no ramp once the transaction started")
	}
}

func TestTargetReachedSurvivesTransactionEnd(t *testing.T) {
	s := chargingAt(t, ModeFast, 0, 500)
	s.p.PauseMethod = PauseRemoteStop // target → hard Stop
	s.s.SessionTargetKWh = 2
	s.in.Charger.TxStartWh, s.in.Charger.MeterWh = 0, 2000
	if r := s.run(5 * time.Second); r.Action.Kind != ActStop {
		t.Fatalf("target: %+v", r.Action)
	}
	// The Stop ends the transaction; the charger reports Available for 10 s
	// and then starts a new transaction on its own.
	s.in.Charger.TxActive, s.in.Charger.Status, s.in.Charger.MeterWh = false, StatusAvailable, 0
	if r := s.run(10 * time.Second); r.Action.Kind != ActStop || !r.Session.Active {
		t.Fatalf("brief Available: %+v session %v", r.Action, r.Session.Active)
	}
	s.in.Charger.TxActive, s.in.Charger.TxID, s.in.Charger.Status = true, 2, StatusCharging
	s.in.Charger.TxStartWh, s.in.Charger.MeterWh = 2000, 2000
	r := s.run(5 * time.Second)
	if r.Phase != PhaseTargetReached || r.Action.Kind != ActStop || r.Session.KWh < 2 {
		t.Fatalf("auto-restarted transaction: %s %+v %.2f kWh", r.Phase, r.Action, r.Session.KWh)
	}
	s.in.Charger.TxActive, s.in.Charger.Status = false, StatusFinishing
	r = s.run(10 * time.Minute)
	if r.Phase != PhaseTargetReached || r.Action.Kind != ActStop || r.Session.KWh < 2 {
		t.Fatalf("after tx end: %s %+v %.2f kWh", r.Phase, r.Action, r.Session.KWh)
	}
}

func TestRestartAdoptsChargingTransaction(t *testing.T) {
	// Daemon restart in solar mode, transaction charging, little sun: hold
	// the floor and let the stop logic decide; no immediate (uncounted) pause.
	s := newSite(t, ModeSolar)
	s.pvW, s.houseW = 500, 500
	s.in.Charger.Status = StatusCharging
	r := s.step() // zero State
	if r.Action.Kind != ActCharge || r.LimitA != 6 {
		t.Fatalf("first tick after restart: %+v", r.Action)
	}
	took, r := s.runUntil(20*time.Minute, func(r Result) bool { return r.Action.Kind == ActPause })
	if took < s.p.StopDelay || r.PausesLastHour != 1 {
		t.Fatalf("paused after %s, counted %d", took, r.PausesLastHour)
	}
	// Held at 0 A (SuspendedEVSE) before the restart: stay paused.
	s = newSite(t, ModeSolar)
	s.pvW, s.houseW = 500, 500
	s.in.Charger.Status = StatusSuspendedEVSE
	if r := s.step(); r.Action.Kind != ActPause {
		t.Fatalf("restart while paused: %+v", r.Action)
	}
}

func TestReconnectRestartsAtFloor(t *testing.T) {
	s := chargingAt(t, ModeFast, 0, 500)
	s.in.Charger.Connection = 1
	s.run(5 * time.Minute)
	if s.last.LimitA != 32 {
		t.Fatalf("setup %v", s.last.LimitA)
	}
	s.in.Charger.Connection = 2 // reconnected between two ticks, never seen offline
	if r := s.run(5 * time.Second); r.LimitA != 6 {
		t.Fatalf("after a quick reconnect: %v A, want the floor", r.LimitA)
	}
}
