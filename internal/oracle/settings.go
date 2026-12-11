package oracle

import "math"

// Bounds for user settings (DESIGN §6).
const (
	MinSafeCurrent      = 6.0  // IEC 61851 floor
	AbsMaxCurrent       = 32.0 // charger rating; config hard_max_current may be lower
	MaxGridBudgetW      = 5000.0
	MaxSessionTargetKWh = 100.0
)

// DefaultSettings is used when nothing is persisted: mode off (§8).
func DefaultSettings(hardMax float64) Settings {
	return Settings{Mode: ModeOff, MinCurrent: MinSafeCurrent, MaxCurrent: hardMax, FastCurrent: hardMax}
}

// Sanitize forces settings into the safe envelope for hardMax. It is applied
// to everything loaded from disk, so a hand-edited or stale file (e.g. after
// lowering hard_max_current) can never exceed the config limits.
func (s Settings) Sanitize(hardMax float64) Settings {
	if !s.Mode.Valid() {
		s.Mode = ModeOff
	}
	s.MaxCurrent = clampNum(s.MaxCurrent, MinSafeCurrent, hardMax, hardMax)
	s.MinCurrent = clampNum(s.MinCurrent, MinSafeCurrent, s.MaxCurrent, MinSafeCurrent)
	if s.FastCurrent == 0 {
		s.FastCurrent = hardMax // files written before fast_current existed
	}
	s.FastCurrent = clampNum(s.FastCurrent, MinSafeCurrent, hardMax, hardMax)
	s.GridBudgetW = clampNum(s.GridBudgetW, 0, MaxGridBudgetW, 0)
	s.SessionTargetKWh = clampNum(s.SessionTargetKWh, 0, MaxSessionTargetKWh, 0)
	if rules, err := ValidateRules(s.Schedule, hardMax); err == nil {
		s.Schedule = rules
	} else {
		s.Schedule = nil
	}
	if s.Boost != nil && s.Boost.Until.IsZero() && s.Boost.KWhTarget <= 0 {
		s.Boost = nil
	}
	if s.Boost != nil && s.Boost.Amps != 0 {
		s.Boost.Amps = clampNum(s.Boost.Amps, MinSafeCurrent, hardMax, 0)
	}
	return s
}

// clampNum clamps v into [lo, hi]; NaN/Inf become def.
func clampNum(v, lo, hi, def float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return def
	}
	return math.Max(lo, math.Min(hi, v))
}
