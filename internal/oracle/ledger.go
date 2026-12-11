package oracle

import (
	"math"
	"time"
)

// Import ledger (DESIGN §5.5): cumulative car-caused grid import by cause,
// solar into the car and solar missed, today (local day) and lifetime, plus
// lag import events. Attribution matches session accounting: the car is
// blamed first for any import, up to its draw (car-caused import =
// min(EV power, grid import)); without fresh grid data all EV energy counts
// as grid import (never solar).

// EnergyCounters are the cumulative figures (Wh).
type EnergyCounters struct {
	SolarWh    float64 `json:"solar_wh"`    // solar energy into the car
	MissedWh   float64 `json:"missed_wh"`   // exported while the car could have taken more
	LagWh      float64 `json:"lag_wh"`      // import above the floor in the solar modes (reaction lag)
	FloorWh    float64 `json:"floor_wh"`    // import while holding min_current (stop delay, min_solar, no data)
	IntendedWh float64 `json:"intended_wh"` // fast, boost, fast schedule rules, calibration, grid_budget_w
	LagEvents  int     `json:"lag_events"`
}

// LagEvent is one contiguous stretch of lag import.
type LagEvent struct {
	At        time.Time `json:"at"`
	Wh        float64   `json:"wh"`
	PeakW     float64   `json:"peak_w"`
	DurationS int64     `json:"duration_s"`
}

// MaxRecentLagEvents bounds Ledger.Recent.
const MaxRecentLagEvents = 20

// lagEventMinW: lag import below this is noise, not an event.
const lagEventMinW = 50.0

// LagEventMinWh: a lag event smaller than this is not listed or counted
// (its energy still counts in LagWh). One 12 s meter sample of 300 W is 1 Wh.
const LagEventMinWh = 1.0

// Ledger is persisted with the state.
type Ledger struct {
	Day    string         `json:"day"` // local date of Today
	Today  EnergyCounters `json:"today"`
	Total  EnergyCounters `json:"total"`
	Since  time.Time      `json:"since"`
	Worst  *LagEvent      `json:"worst,omitempty"`
	Recent []LagEvent     `json:"recent,omitempty"` // newest first
	Open   *LagEvent      `json:"open,omitempty"`   // event in progress
	LastAt time.Time      `json:"last_at"`
}

// account integrates one tick into the ledger.
func (t *tick) account() {
	l := &t.st.Ledger
	now, p := t.now, t.p
	if l.Since.IsZero() {
		l.Since = now
	}
	day := now.In(loc(p.Location)).Format("2006-01-02")
	if l.Day != day {
		l.Day, l.Today = day, EnergyCounters{}
	}
	dt := now.Sub(l.LastAt)
	l.LastAt = now
	if dt <= 0 || dt > maxIntegrateDt {
		return // first tick, a restart or a long gap: nothing to integrate
	}
	h := dt.Hours()
	ev := math.Max(0, t.r.EVPowerW)
	grid := t.in.Solar.GridW

	// Car-caused import: the car is blamed first, up to its draw.
	carImp := ev
	if t.fresh {
		carImp = math.Min(ev, math.Max(0, grid))
	}
	solar := ev - carImp
	intended := 0.0
	if t.fresh && t.r.GridBudgetW > 0 {
		intended = math.Min(carImp, t.r.GridBudgetW) // the user allowed this much
	}
	rest := carImp - intended
	lag, floor := 0.0, 0.0
	switch {
	case t.r.EffectiveMode == ModeFast || t.r.Phase == PhaseCalibrating || t.modeBefore == ModeFast || t.calibBefore:
		// Fast/boost/calibration now or in force while this was measured
		// (the first tick after a switch back judges import made under the
		// fast limit): intended, never lag.
		intended += rest
	case !t.fresh || t.limitBefore <= t.floor+0.01:
		// The import happened under the limit in force before this tick's
		// decision: at the floor it is the floor hold, above it reaction lag.
		floor = rest
	default:
		lag = rest
	}
	missed := 0.0
	if t.fresh && grid < 0 && t.st.Session.Active && t.r.EffectiveMode != ModeFast && t.r.EffectiveMode != ModeOff &&
		!t.st.CarLimited && t.r.Phase != PhaseTargetReached && t.r.Phase != PhaseCarIdle {
		headroom := math.Max(0, t.effMax-t.limitBefore) * t.volt
		missed = math.Min(-grid, headroom)
	}
	t.r.Energy = TickEnergy{Hold: t.holdBefore, SolarWh: solar * h, MissedWh: missed * h, LagWh: lag * h, FloorWh: floor * h, IntendedWh: intended * h}
	for _, c := range []*EnergyCounters{&l.Today, &l.Total} {
		c.SolarWh += solar * h
		c.MissedWh += missed * h
		c.LagWh += lag * h
		c.FloorWh += floor * h
		c.IntendedWh += intended * h
	}

	// Lag events.
	switch {
	case lag > lagEventMinW:
		if l.Open == nil {
			l.Open = &LagEvent{At: now.Add(-dt)}
		}
		l.Open.Wh += lag * h
		l.Open.PeakW = math.Max(l.Open.PeakW, lag)
	case l.Open != nil:
		e := *l.Open
		e.DurationS = int64(now.Sub(e.At).Round(time.Second) / time.Second)
		l.Open = nil
		if e.Wh < LagEventMinWh {
			break // too small to list (its energy is in LagWh)
		}
		t.r.Energy.LagEvent = &e
		l.Today.LagEvents++
		l.Total.LagEvents++
		l.Recent = append([]LagEvent{e}, l.Recent...)
		if len(l.Recent) > MaxRecentLagEvents {
			l.Recent = l.Recent[:MaxRecentLagEvents]
		}
		if l.Worst == nil || e.Wh > l.Worst.Wh {
			w := e
			l.Worst = &w
		}
	}
}

func loc(l *time.Location) *time.Location {
	if l == nil {
		return time.UTC
	}
	return l
}
