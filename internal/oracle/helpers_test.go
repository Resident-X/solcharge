package oracle

import (
	"testing"
	"time"
)

var sydney = mustLoc("Australia/Sydney")

func mustLoc(name string) *time.Location {
	l, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return l
}

func testParams() Params {
	return Params{
		Location:         sydney,
		HardMaxCurrent:   32,
		StepA:            1,
		PauseMethod:      PauseZeroLimit,
		StaleAfter:       60 * time.Second,
		MeterInterval:    10 * time.Second,
		ExportMarginW:    100,
		SmoothWindow:     30 * time.Second,
		AdjustInterval:   15 * time.Second,
		RampUpA:          2,
		StartDelay:       120 * time.Second,
		StopDelay:        300 * time.Second,
		MinOn:            300 * time.Second,
		MinOff:           300 * time.Second,
		StaleGrace:       120 * time.Second,
		TariffImport:     0.2508,
		TariffFeedIn:     0.005,
		MaxPausesPerHour: 4,
		MaxPausesPerDay:  20,
	}
}

// site is a tiny closed-loop model: the car draws what was offered on the
// previous tick (up to carMaxA), grid = house + ev - pv. The grid meter and
// the charger meter sample every gridEvery / meterEvery (0 = every tick),
// shifted by their offsets, so their timing can be skewed.
type site struct {
	t       *testing.T
	p       Params
	s       Settings
	st      State
	now     time.Time
	t0      time.Time
	in      Inputs
	pvW     float64
	houseW  float64
	carMaxA float64
	frozen  bool          // stop delivering grid samples (stale data)
	advance bool          // advance the charger's energy register with the car's draw
	lag     time.Duration // the charger applies a new limit this late
	history []struct {
		at time.Time
		a  Action
	}
	last  Result
	ticks int

	gridEvery, gridOffset   time.Duration
	meterEvery, meterOffset time.Duration
}

func newSite(t *testing.T, mode Mode) *site {
	t.Helper()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, sydney) // a Monday
	s := DefaultSettings(32)
	s.Mode = mode
	return &site{
		t: t, p: testParams(), s: s, now: now, t0: now, carMaxA: 32,
		in: Inputs{
			Charger: ChargerState{Connected: true, Status: StatusPreparing, TxActive: true, TxID: 1, TxStart: now, VoltageV: 230},
			Solar:   SolarInput{GridAt: now, VoltageV: 230},
		},
	}
}

func due(now, t0 time.Time, every, offset time.Duration) bool {
	if every == 0 {
		return true
	}
	return (now.Sub(t0)-offset)%every == 0
}

// step runs one engine tick at the current time with model-derived inputs.
func (s *site) step() Result {
	s.t.Helper()
	ev := 0.0
	act := s.last.Action
	for _, h := range s.history { // the action in force lag ago
		if !h.at.After(s.now.Add(-s.lag)) {
			act = h.a
		}
	}
	if s.lag == 0 {
		act = s.last.Action
	}
	if act.Kind == ActCharge && s.in.Charger.Connected {
		ev = min(act.Amps, s.carMaxA) * 230
	}
	c := &s.in.Charger
	if c.Connected && c.TxActive {
		switch {
		case c.Status == StatusFaulted:
		case ev > 0:
			c.Status = StatusCharging
		case c.Status == StatusCharging && s.last.Action.Kind == ActPause:
			c.Status = StatusSuspendedEVSE
		case c.Status == StatusCharging:
			c.Status = StatusSuspendedEV
		}
		if s.advance {
			c.MeterWh += ev * 5 / 3600
		}
		if due(s.now, s.t0, s.meterEvery, s.meterOffset) {
			c.PowerW, c.CurrentA, c.MeterAt = ev, ev/230, s.now
		}
	}
	if !s.frozen && due(s.now, s.t0, s.gridEvery, s.gridOffset) {
		s.in.Solar.GridW = s.houseW + ev - s.pvW
		s.in.Solar.GridAt = s.now
		s.in.Solar.PVW, s.in.Solar.PVAt = s.pvW, s.now
	}
	r, st := parityStep(s.t, s, s.p, s.s, s.in, s.st, s.now)
	s.st, s.last = st, r
	if s.lag > 0 {
		s.history = append(s.history, struct {
			at time.Time
			a  Action
		}{s.now, r.Action})
	}
	s.ticks++
	return r
}

// run advances 5 s and ticks, for d, and returns the last result.
func (s *site) run(d time.Duration) Result {
	s.t.Helper()
	r := s.last
	for i := 0; i < int(d/(5*time.Second)); i++ {
		s.now = s.now.Add(5 * time.Second)
		r = s.step()
	}
	return r
}

// runUntil advances 5 s and ticks until cond holds or limit elapses; returns
// the elapsed time.
func (s *site) runUntil(limit time.Duration, cond func(Result) bool) (time.Duration, Result) {
	s.t.Helper()
	start := s.now
	for s.now.Sub(start) < limit {
		s.now = s.now.Add(5 * time.Second)
		r := s.step()
		if cond(r) {
			return s.now.Sub(start), r
		}
	}
	s.t.Fatalf("condition not met within %s (last phase %s, reason %q)", limit, s.last.Phase, s.last.Reason)
	return 0, Result{}
}

func ptr[T any](v T) *T { return &v }
