package oracle

import (
	"testing"
	"time"
)

// §5.2b: at night there is no grid/PV data at all. Everything that does not
// need solar keeps working; solar pauses, min_solar holds the minimum.

func nightSite(t *testing.T, mode Mode) *site {
	t.Helper()
	s := newSite(t, mode)
	s.now = time.Date(2026, 12, 7, 1, 0, 0, 0, sydney) // Monday 01:00
	s.t0 = s.now
	s.in.Charger.TxStart = s.now
	s.frozen = true
	s.in.Solar = SolarInput{} // never received anything
	s.advance = true
	return s
}

func TestNightFastUsesFastCurrent(t *testing.T) {
	s := nightSite(t, ModeFast)
	s.s.FastCurrent = 16
	s.step()
	s.run(5 * time.Minute)
	if s.last.LimitA != 16 || s.last.Phase != PhaseCharging || s.last.SolarFresh {
		t.Fatalf("%v A %s fresh=%v", s.last.LimitA, s.last.Phase, s.last.SolarFresh)
	}
}

func TestNightBoost(t *testing.T) {
	s := nightSite(t, ModeSolar)
	s.s.Boost = &Boost{Until: s.now.Add(2 * time.Hour), Amps: 20}
	s.step()
	s.run(5 * time.Minute)
	if s.last.LimitA != 20 || s.last.ModeSource != SourceBoost || s.last.Boost.Amps != 20 {
		t.Fatalf("%v A %s", s.last.LimitA, s.last.ModeSource)
	}
}

func TestNightSessionTarget(t *testing.T) {
	s := nightSite(t, ModeFast)
	s.s.SessionTargetKWh = 1
	s.step()
	took, r := s.runUntil(time.Hour, func(r Result) bool { return r.Phase == PhaseTargetReached })
	if r.Action.Kind != ActPause || took > 20*time.Minute {
		t.Fatalf("target after %s: %+v", took, r.Action)
	}
}

func TestNightScheduleRuleWithTarget(t *testing.T) {
	s := nightSite(t, ModeOff)
	s.s.Schedule = []Rule{{ID: "night", Name: "Night", Enabled: true, Days: []string{"mon"}, Start: "00:00", End: "06:00",
		Mode: ModeFast, MaxCurrent: ptr(16.0), TargetKWh: ptr(2.0)}}
	s.step()
	s.run(5 * time.Minute)
	if s.last.LimitA != 16 || s.last.ModeSource != SourceSchedule {
		t.Fatalf("rule rate: %v A %s", s.last.LimitA, s.last.ModeSource)
	}
	// 16 A × 230 V = 3.68 kW → 2 kWh in ~33 min (plus the ramp).
	took, r := s.runUntil(2*time.Hour, func(r Result) bool { return r.Phase == PhaseTargetReached })
	if took > 40*time.Minute || r.Action.Kind != ActPause || r.RuleKWh < 2 {
		t.Fatalf("rule target after %s: %+v kwh %v", took, r.Action, r.RuleKWh)
	}
	// Stays stopped for the rest of the window, then the base mode (off) applies.
	s.runUntil(6*time.Hour, func(r Result) bool { return r.ActiveRule == nil })
	if s.last.Phase != PhaseOff || s.last.RuleKWh != 0 {
		t.Fatalf("after window: %s kwh %v", s.last.Phase, s.last.RuleKWh)
	}
}

func TestNightSolarAndMinSolar(t *testing.T) {
	s := nightSite(t, ModeSolar)
	s.step()
	s.run(10 * time.Minute)
	if s.last.Phase != PhasePausedStaleData || s.last.Action.Kind != ActPause {
		t.Fatalf("solar at night: %s", s.last.Phase)
	}
	s = nightSite(t, ModeMinSolar)
	s.step()
	s.run(10 * time.Minute)
	if s.last.Phase != PhaseHoldingMin || s.last.LimitA != 6 {
		t.Fatalf("min_solar at night: %s %v", s.last.Phase, s.last.LimitA)
	}
}

func TestDailyRuleTargetResetsEachWindow(t *testing.T) {
	// A 24 h rule on every day: back-to-back windows, never inactive.
	s := nightSite(t, ModeOff)
	all := []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}
	s.s.Schedule = []Rule{{ID: "daily", Enabled: true, Days: all, Start: "02:00", End: "02:00", Mode: ModeFast, MaxCurrent: ptr(16.0), TargetKWh: ptr(2.0)}}
	s.step()
	s.runUntil(2*time.Hour, func(r Result) bool { return r.Phase == PhaseTargetReached })
	// Still Monday's window (Sun 02:00 → Mon 02:00) until 02:00.
	s.runUntil(2*time.Hour, func(r Result) bool { return r.Action.Kind == ActCharge })
	if h := s.now.In(sydney).Hour(); h != 2 {
		t.Fatalf("charging resumed at %s, want the next window at 02:00", s.now.In(sydney))
	}
	if s.last.RuleKWh > 0.1 {
		t.Fatalf("window not reset: %v kWh", s.last.RuleKWh)
	}
	s.runUntil(2*time.Hour, func(r Result) bool { return r.Phase == PhaseTargetReached })
}
