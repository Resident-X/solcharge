package oracle

import (
	"fmt"
	"math"
	"time"
)

// Step is the decision engine: a pure function of (params, settings, inputs,
// previous state, now) → (result, next state). Call it every few seconds and
// whenever an input changes.
func Step(p Params, s Settings, in Inputs, st State, now time.Time) (Result, State) {
	st.Samples = append([]sample(nil), st.Samples...) // never alias the caller's slice
	st.PV = append([]sample(nil), st.PV...)
	t := &tick{p: p, s: s, in: sanitizeInputs(in), st: st, now: now, limitBefore: st.LimitA,
		holdBefore: st.Hold, modeBefore: st.PrevMode, calibBefore: st.CalibHeld}
	t.observe()
	t.decide()
	if t.r.Hold == HoldNone {
		t.r.Hold = HoldOther
	}
	t.st.Hold = t.r.Hold
	t.account()
	if t.r.Action.Kind == ActCharge {
		t.r.LimitA = t.r.Action.Amps
	}
	t.st.Relay = t.st.Relay.prune(now, p.Location)
	t.r.PausesLastHour, t.r.PausesToday = t.st.Relay.counts(now, p.Location)
	t.r.CarLimited = t.st.CarLimited
	t.r.CarMaxSeenA = t.st.Session.CarMaxSeenA
	return t.r, t.st
}

// tick carries one evaluation.
type tick struct {
	p   Params
	s   Settings
	in  Inputs
	st  State
	now time.Time
	r   Result

	fresh      bool
	volt       float64
	meterFresh bool    // charger MeterValues younger than 3× interval
	measA      float64 // measured EV current (valid if meterFresh)
	availW     float64 // window-mean available_w incl. margin and budget (valid if fresh)
	upA        float64 // level the window mean supports, with hysteresis
	downA      float64 // level the latest sample supports (with the export margin)
	overBudget bool    // latest sample: grid above grid_budget_w at the current limit (down-step trigger)
	belowMin   bool    // window mean cannot sustain the floor
	floor      float64
	effMax     float64

	ceilingNote string
	gone        bool // charger has reported no car for UnplugConfirm

	backoffNote time.Duration // post-drop backoff applied this tick (time since the drop)

	limitBefore float64 // the limit in force while this tick's inputs were measured (ledger)
	holdBefore  Hold    // … and the hold of the decision that set it
	modeBefore  Mode    // … and the effective mode then
	calibBefore bool

	upHold     Hold // why a surplus decision did not go higher (attribution)
	capBlocked bool // the cycling-load cap held back a level with enough evidence

	jumped  bool          // this tick's increase was more than 1 A (or a fast/boost jump)
	provenD time.Duration // how long the surplus behind it had lasted
}

// observe computes the derived inputs, timers, session and effective mode.
func (t *tick) observe() {
	p, s, c, now, st := t.p, t.s, t.in.Charger, t.now, &t.st

	t.fresh = gridFresh(p, t.in.Solar, now)
	t.volt = DefaultVoltage
	if v := t.in.Solar.VoltageV; v >= 180 && v <= 270 {
		t.volt = v
	}
	if c.MeterInterval > 0 {
		t.p.MeterInterval = c.MeterInterval // the interval the charger accepted
		p = t.p
	}
	t.meterFresh = c.Connected && !c.MeterAt.IsZero() && now.Sub(c.MeterAt) < 3*p.MeterInterval
	if t.meterFresh {
		t.measA = c.CurrentA
		if t.measA <= 0 {
			t.measA = math.Max(0, c.PowerW) / t.volt
		}
	}
	ev := evPowerW(t.p, c, st.LimitA, t.volt, now)
	t.r.SolarFresh, t.r.VoltageV, t.r.EVPowerW = t.fresh, t.volt, ev

	// Session accounting (§5.5).
	// The car is gone only after the charger has said so for UnplugConfirm:
	// chargers may report Available between a RemoteStop and an automatic
	// new transaction, and that must not end the session (§5.5).
	if definitelyUnplugged(c) {
		if st.AvailableSince.IsZero() {
			st.AvailableSince = now
		}
	} else if c.Connected {
		st.AvailableSince = time.Time{}
	}
	t.gone = !st.AvailableSince.IsZero() && now.Sub(st.AvailableSince) >= UnplugConfirm
	t.r.Unplugged = t.gone
	st.Session, t.r.Finished = updateSession(p, st.Session, c, ev, t.in.Solar.GridW, t.fresh, t.gone, now)
	if st.Session.Active && t.meterFresh && t.measA > st.Session.CarMaxSeenA {
		st.Session.CarMaxSeenA = t.measA
	}
	t.r.Session = sessionStatus(p, st.Session)

	// Effective mode: boost > schedule rule > base (§5.1).
	rule, window := ActiveWindow(s.Schedule, now, p.Location)
	mode, source := s.Mode, SourceBase
	budget := s.GridBudgetW
	if rule != nil {
		cp := *rule
		t.r.ActiveRule = &cp
		mode, source = rule.Mode, SourceSchedule
		if rule.GridBudgetW != nil {
			budget = *rule.GridBudgetW
		}
	}
	t.trackRuleProgress(rule, window)
	boostAmps := 0.0
	if b := s.Boost; b != nil {
		done := math.Max(0, t.r.Session.KWh-b.StartKWh)
		switch {
		case t.gone:
			t.r.BoostEnded = "unplugged"
		case !b.Until.IsZero() && !now.Before(b.Until):
			t.r.BoostEnded = "time"
		case b.KWhTarget > 0 && done >= b.KWhTarget:
			t.r.BoostEnded = "energy"
		default:
			t.r.Boost = BoostStatus{Active: true, Until: b.Until, KWhTarget: b.KWhTarget, KWhDone: done}
			mode, source, boostAmps = ModeFast, SourceBoost, b.Amps
		}
	}

	// Limits (§5.2b, §5.3.1). Fast is a fixed rate: boost amps, else a fast
	// rule's max_current, else fast_current. The solar modes are capped by
	// max_current and a rule's max_current. The hard maximum caps everything.
	switch {
	case source == SourceBoost:
		t.effMax = s.FastCurrent
		if boostAmps > 0 {
			t.effMax = boostAmps
		}
	case mode == ModeFast:
		t.effMax = s.FastCurrent
		if rule != nil && rule.MaxCurrent != nil {
			t.effMax = *rule.MaxCurrent
		}
	default:
		t.effMax = s.MaxCurrent
		if rule != nil && rule.MaxCurrent != nil {
			t.effMax = math.Min(t.effMax, *rule.MaxCurrent)
		}
	}
	if !(t.effMax >= MinSafeCurrent) { // also catches NaN / unset
		t.effMax = MinSafeCurrent
	}
	t.effMax = math.Min(t.effMax, p.HardMaxCurrent)
	t.floor = math.Min(math.Max(s.MinCurrent, MinSafeCurrent), t.effMax)
	t.r.EffectiveMode, t.r.ModeSource = mode, source
	t.r.EffectiveMax, t.r.MinCurrent, t.r.GridBudgetW = t.effMax, t.floor, budget
	if t.r.Boost.Active {
		t.r.Boost.Amps = t.effMax
	}

	// Mode changes (incl. boost start/end) bypass dwell (§5.2).
	if mode != st.PrevMode || source != st.PrevSource {
		st.StartedAt, st.PausedAt = time.Time{}, time.Time{}
	}
	st.PrevMode, st.PrevSource = mode, source

	t.trackCarLimit()
	t.smooth(ev, budget)
}

// smooth feeds the exogenous site_net_w = grid_w - ev_power_w into the window
// and derives the up/down targets (§5.2, §5.2a).
func (t *tick) smooth(ev, budget float64) {
	p, st, now, sol := t.p, &t.st, t.now, t.in.Solar
	if !t.fresh {
		st.Samples, st.Proven = nil, nil // stale data invalidates the proven window
		st.AboveSince, st.BelowSince = time.Time{}, time.Time{}
		if st.StaleSince.IsZero() {
			st.StaleSince = now
		}
		return
	}
	st.StaleSince = time.Time{}
	t.trackPV()
	if sol.GridAt.After(st.LastGridAt) || len(st.Samples) == 0 {
		carW, bridged := t.carPowerForControl(ev)
		if hi, ok := t.headroomTaken(carW, budget); ok {
			carW, bridged = hi, true
		}
		smp := sample{At: sol.GridAt, W: sol.GridW - carW, Bridged: bridged}
		st.Samples = append(st.Samples, smp)
		st.LastGridAt = sol.GridAt
		if p.ProvenWindow > 0 {
			if !t.meterFresh && t.in.Charger.Status == StatusCharging {
				smp.Bridged = true // car power estimated, not measured: not proof
			}
			st.Proven = append(append([]sample(nil), st.Proven...), smp)
			cut := now.Add(-p.ProvenWindow - p.StaleAfter)
			i := 0
			for i < len(st.Proven)-1 && st.Proven[i].At.Before(cut) {
				i++
			}
			st.Proven = st.Proven[i:]
		}
	}
	st.Samples = prune(st.Samples, now.Add(-p.SmoothWindow))
	netMean := mean(st.Samples)
	netLatest := st.Samples[len(st.Samples)-1].W
	t.r.SurplusW = -netMean
	t.availW = -netMean - p.ExportMarginW + budget
	// Down-step trigger: the real boundary, not the margin. The car could
	// draw latestRaw with the grid exactly at the budget; below the current
	// limit's draw the site imports (above the budget) → step down at once,
	// far enough to bring the grid back to the margin target (downA). Inside
	// the deadband (export margin + up hysteresis) nothing moves.
	latestRaw := -netLatest + budget
	latestW := latestRaw - p.ExportMarginW
	t.downA = floorStep(latestW/t.volt, p.StepA)
	// A charger that applies decimals rounded up lets the car draw more than
	// the limit: compare with what it actually draws when that is higher.
	drawA := st.LimitA
	if t.meterFresh && t.measA > drawA {
		drawA = t.measA
	}
	t.overBudget = latestRaw < drawA*t.volt
	// Up needs the mean (with hysteresis) and the latest sample to agree, so a
	// cut made on the latest sample is not undone by the lagging mean.
	startA := math.Min(floorStep(t.availW/t.volt-t.p.hyst(), p.StepA), t.downA)
	// Ramping up uses measured samples only: a sample that bridged a limit
	// change with the *expected* car power may hold or cut, never raise.
	t.upA = -1
	if !st.Samples[len(st.Samples)-1].Bridged {
		if m, ok := meanMeasured(st.Samples); ok {
			t.upA = math.Min(floorStep((-m-p.ExportMarginW+budget)/t.volt-t.p.hyst(), p.StepA), t.downA)
		}
	}
	t.classifyPending()
	t.belowMin = floorStep(t.availW/t.volt, p.StepA) < t.floor
	if startA >= t.floor {
		if st.AboveSince.IsZero() {
			st.AboveSince = now
		}
	} else {
		st.AboveSince = time.Time{}
	}
	if t.belowMin {
		if st.BelowSince.IsZero() {
			st.BelowSince, st.FloorImpWh = now, 0
		}
	} else {
		st.BelowSince, st.FloorImpWh = time.Time{}, 0
	}
}

// carPowerForControl is the car's power to subtract from the grid sample:
// after a limit change and until a charger sample taken after the change
// plus the apply allowance arrives (at most 2× meter interval + allowance),
// the expected power (§5.2a). bridged reports that the expected value was used.
func (t *tick) carPowerForControl(ev float64) (w float64, bridged bool) {
	st, c := &t.st, t.in.Charger
	settled := st.LastChange.Add(t.p.allowance())
	if st.LastChange.IsZero() || c.MeterAt.After(settled) || t.now.Sub(settled) >= 2*t.p.MeterInterval {
		return ev, false
	}
	a := st.LimitA
	if st.CarLimited && t.in.Charger.Status == StatusCharging {
		a = math.Min(a, math.Max(st.Session.CarMaxSeenA, t.measA))
	}
	w = a * t.volt
	if st.LastChangeDown {
		// After a reduction the car may not have followed yet: a grid sample
		// taken in between still carries the old draw. Using the expected
		// (lower) power would double-count the cut and overshoot (found
		// 2026-12-08: 20 → 12 → 6 A with a 2 s charger response).
		w = math.Max(w, ev)
	}
	return w, true
}

// headroomTaken: a car-limited car (limit parked above its draw, §5.2a) may
// take the parked headroom at any moment (its own limit lifted, found live
// 2026-12-08: 17 A parked over a 15 A car). A grid sample newer than the
// last charger reading then carries the higher draw, and site_net with the
// old reading looks like a house load of the same size: the cut overshot by
// the headroom (17 → 14.5 → 16 A). When such a sample would cut, the car is
// taken to draw the full limit instead: the cut goes to what the surplus
// supports, the sample is estimated (it may hold or cut, never raise), and a
// fresh reading is requested; if it was a house load after all, the next
// tick with that reading cuts the rest (exposure ≤ the 2 A headroom for one
// reading round trip).
func (t *tick) headroomTaken(carW, budget float64) (float64, bool) {
	st, c, sol := &t.st, t.in.Charger, t.in.Solar
	if !st.CarLimited || !t.meterFresh || c.Status != StatusCharging || !c.MeterAt.Before(sol.GridAt) || st.LimitA <= t.measA+t.p.StepA {
		return 0, false
	}
	hi := st.LimitA * t.volt
	if hi <= carW || -(sol.GridW-carW)+budget >= st.LimitA*t.volt {
		return 0, false // no cut on the reading we have: nothing to correct
	}
	t.r.WantMeter = true
	return hi, true
}

// trackRuleProgress accumulates the energy delivered inside one window of the
// active rule; another rule, no rule, or the next window starts over.
func (t *tick) trackRuleProgress(rule *Rule, window time.Time) {
	rp := &t.st.RuleProgress
	kwh, sess := t.r.Session.KWh, t.st.Session.Start
	if rule == nil {
		*rp = RuleProgress{}
		return
	}
	if rule.ID != rp.ID || !window.Equal(rp.Start) {
		*rp = RuleProgress{ID: rule.ID, Start: window, Session: sess, LastKWh: kwh}
	} else if t.st.Session.Active {
		switch {
		case !sess.Equal(rp.Session):
			rp.KWh += kwh // a new plug-in inside the window
		case kwh > rp.LastKWh:
			rp.KWh += kwh - rp.LastKWh
		}
		rp.Session, rp.LastKWh = sess, kwh
	}
	t.r.RuleKWh = rp.KWh
}

// trackCarLimit maintains the car-limited flag (§5.2a).
func (t *tick) trackCarLimit() {
	st, c := &t.st, t.in.Charger
	// "Charging" with < 1 A drawn is the car resting, like SuspendedEV.
	resting := t.meterFresh && t.measA < resumeDrawA
	if !st.Charging || st.LimitA <= 0 || !c.Connected || c.Status != StatusCharging || resting {
		st.CarLimited, st.CarLimSince = false, time.Time{}
		return
	}
	if !t.meterFresh || !c.MeterAt.After(st.LastChange.Add(t.p.allowance())) {
		return // no sample since the last change took effect: keep the flag
	}
	if t.measA >= st.LimitA-CarLimitedMarginA {
		st.CarLimited, st.CarLimSince = false, time.Time{}
		return
	}
	if st.CarLimSince.IsZero() {
		st.CarLimSince = t.now
	}
	since := st.CarLimSince
	if applied := st.LastChange.Add(t.p.allowance()); applied.After(since) {
		since = applied
	}
	if t.now.Sub(since) >= CarLimitedAfter {
		st.CarLimited = true
	}
}

// decide applies the safety rules and the mode behaviour in precedence order.
func (t *tick) decide() {
	c := t.in.Charger
	// Initialise on the first connected tick with a known status, plugged or
	// not: otherwise the first plug-in after a daemon start was taken for a
	// transaction adopted at start (paused: min_off; floor-first).
	t.initFromCharger()
	switch {
	case !c.Connected:
		// §5.3.3: no commands; the charger's dead-man/failsafe governs. The
		// real limit is unknown, so restart from the floor on reconnect.
		t.st.LimitA = 0
		t.st.IdleSince, t.st.WatchSince = time.Time{}, time.Time{}
		t.r.Action = Action{Kind: ActNone}
		t.r.Phase, t.r.Reason = PhaseChargerOffline, "Charger offline: its failsafe limit applies"
		return
	case c.Status == StatusFaulted:
		// §5.3.4: stop sending limits; restart from the floor afterwards.
		t.reset(false)
		t.r.Action = Action{Kind: ActStop} // hard stop (DESIGN §4 amendment)
		t.r.Phase = PhaseFault
		t.r.Reason = "Charger fault"
		if c.ErrorCode != "" && c.ErrorCode != "NoError" {
			t.r.Reason += ": " + c.ErrorCode
		}
		t.r.Alert = t.r.Reason
		return
	case !c.Plugged():
		t.reset(t.gone)
		t.r.Phase, t.r.Reason = PhaseUnplugged, "No car plugged in"
		// Pre-record what a new transaction should start with.
		if phase, reason := t.targetHit(); phase != "" {
			t.finish(phase, reason) // same session: a reached target stays reached
			t.r.Phase, t.r.Reason = PhaseUnplugged, "No car plugged in"
			return
		}
		switch t.r.EffectiveMode {
		case ModeOff:
			t.r.Action = Action{Kind: ActStop}
		case ModeSolar:
			t.r.Action = Action{Kind: ActPause}
		default:
			t.r.Action = Action{Kind: ActCharge, Amps: t.floor}
		}
		return
	}

	if c.Connection != t.st.Connection {
		// A reconnect, even one too quick to be seen as offline: the real
		// limit is unknown, restart from the floor (§5.3.3).
		if t.st.Connection != 0 {
			t.st.LimitA = 0
			t.st.Proven = nil // no history across a reconnect
			t.st.FloorFirst = t.st.Charging
		}
		t.st.Connection = c.Connection
	}
	mode := t.r.EffectiveMode
	if phase, reason := t.targetHit(); phase != "" {
		t.st.CalibHeld = false
		t.finish(phase, reason)
		return
	}
	if t.in.CalibrateA > 0 {
		t.calibrate()
		return
	}
	if t.st.CalibHeld {
		// Back from a calibration: the limit restarts at the floor (§12).
		t.st.CalibHeld = false
		t.st.LimitA = 0
	}
	switch mode {
	case ModeOff:
		t.stop(PhaseOff, "Off"+t.sourceNote())
		t.r.Hold = HoldOff
	case ModeFast:
		t.r.Hold = HoldFast
		// Fixed rate; works without solar data (§5.2b).
		t.charge(t.effMax, true, false)
		label := "Fast"
		if t.r.ModeSource == SourceBoost {
			label = "Boost"
		}
		t.set(PhaseCharging, fmt.Sprintf("%s%s → %s", label, t.sourceNote(), amps(t.st.LimitA)))
	default:
		t.surplus(mode == ModeSolar)
	}
	t.watch()
}

// calibrate holds the limit a bring-up calibration asks for (§12), capped at
// the hard maximum. Safety rules above it in decide() still win.
func (t *tick) calibrate() {
	st, now := &t.st, t.now
	a := math.Max(MinSafeCurrent, math.Min(t.in.CalibrateA, t.p.HardMaxCurrent))
	if !st.Charging {
		st.Charging, st.EverStarted, st.StartedAt = true, true, now
	}
	if a != st.LimitA {
		st.LastChange = now
	}
	st.LimitA, st.CalibHeld = a, true
	st.IdleSince, st.WatchSince = time.Time{}, time.Time{}
	st.CarLimited, st.CarLimSince = false, time.Time{}
	t.r.Action = Action{Kind: ActCharge, Amps: a}
	t.set(PhaseCalibrating, "Calibrating at "+amps(a))
}

// surplus implements §5.2 for solar (pausable) and min_solar.
func (t *tick) surplus(pausable bool) {
	p, st, now := t.p, &t.st, t.now
	if pausable && p.PauseMethod == PauseNone && st.Charging {
		pausable = false // §5.2: with pause_method none, solar acts like min_solar once started
	}
	if !t.fresh {
		t.r.Hold = HoldStale
		stale := now.Sub(st.StaleSince)
		switch {
		case !pausable:
			t.charge(t.floor, false, true)
			t.set(PhaseHoldingMin, fmt.Sprintf("No fresh solar data: holding %s", amps(t.floor)))
		case st.Charging && stale < p.StaleGrace:
			t.charge(t.floor, false, true)
			t.set(PhaseHoldingMin, fmt.Sprintf("Solar data stale: holding %s, pausing in %s", amps(t.floor), dur(p.StaleGrace-stale)))
		default:
			// Safety rule §5.3.2: not subject to dwell or the relay budget.
			t.pause(PhasePausedStaleData, "Paused: no fresh solar data", st.Charging)
		}
		return
	}
	needW := t.floor * t.volt
	if !pausable {
		t.charge(t.target(), true, true)
		t.r.Hold = t.chargingHold()
		if t.belowMin {
			t.r.Hold = HoldMinSolar
			t.set(PhaseHoldingMin, fmt.Sprintf("Solar: %s spare, below %s → holding %s", kw(t.availW), kw(needW), amps(t.floor)))
		} else {
			t.set(PhaseCharging, t.solarReason())
		}
		return
	}
	if !st.Charging {
		if st.AboveSince.IsZero() {
			phase := PhaseWaitingSolar
			if st.EverStarted {
				phase = PhasePausedLowSolar
			}
			t.pause(phase, fmt.Sprintf("Waiting for solar: %s spare, need %s", kw(t.availW), kw(needW)), false)
			t.r.Hold = HoldBelowFloor
			return
		}
		above := now.Sub(st.AboveSince)
		offFor := now.Sub(st.PausedAt)
		switch {
		case above < p.StartDelay:
			t.pause(PhaseStarting, fmt.Sprintf("Starting: %s spare, charging in %s", kw(t.availW), dur(p.StartDelay-above)), false)
			t.r.Hold = HoldStartDelay
		case !st.PausedAt.IsZero() && offFor < p.MinOff:
			t.pause(PhaseStarting, fmt.Sprintf("Starting: %s spare, minimum off time ends in %s", kw(t.availW), dur(p.MinOff-offFor)), false)
			t.r.Hold = HoldMinOff
		default:
			t.charge(t.target(), true, true)
			t.r.Hold = HoldStart
			t.set(PhaseCharging, t.solarReason())
		}
		return
	}
	if !t.belowMin {
		t.charge(t.target(), true, true)
		t.r.Hold = t.chargingHold()
		t.set(PhaseCharging, t.solarReason())
		return
	}
	below := now.Sub(st.BelowSince)
	onFor := now.Sub(st.StartedAt)
	dwellOK := st.StartedAt.IsZero() || onFor >= p.MinOn
	// Energy stop (§5.2): car-caused import accumulated while holding the
	// floor in this dull spell; stop_delay stays the time limit.
	if dt := now.Sub(st.Ledger.LastAt); dt > 0 && dt <= maxIntegrateDt && st.LimitA <= t.floor+1e-9 {
		st.FloorImpWh += math.Min(t.r.EVPowerW, math.Max(0, t.in.Solar.GridW)) * dt.Hours()
	}
	spent := p.StopImportWh > 0 && st.FloorImpWh >= p.StopImportWh
	if (below >= p.StopDelay || spent) && dwellOK {
		if hour, day := t.st.Relay.counts(now, p.Location); hour < p.MaxPausesPerHour && day < p.MaxPausesPerDay {
			t.pause(PhasePausedLowSolar, fmt.Sprintf("Paused: surplus below %s for %s", kw(needW), dur(below)), true)
			t.r.Hold = HoldBelowFloor
			return
		}
		t.charge(t.floor, false, true)
		t.r.Hold = HoldRelay
		t.set(PhaseHoldingMin, fmt.Sprintf("Low solar: %s spare → holding %s, pause budget spent (%d/h, %d/day)",
			kw(t.availW), amps(t.floor), p.MaxPausesPerHour, p.MaxPausesPerDay))
		return
	}
	wait := p.StopDelay - below
	if !dwellOK && p.MinOn-onFor > wait {
		wait = p.MinOn - onFor
	}
	t.charge(t.floor, false, true)
	t.r.Hold = HoldStopDelay
	if below >= p.StopDelay || spent {
		t.r.Hold = HoldMinOn
	}
	t.set(PhaseHoldingMin, fmt.Sprintf("Low solar: %s spare → holding %s, pausing in %s", kw(t.availW), amps(t.floor), dur(wait)))
}

// target is the surplus level to aim for from the current limit: a deficit
// acts on the latest sample, a surplus on the window mean (§5.2a).
func (t *tick) target() float64 {
	cur := t.st.LimitA
	switch {
	case t.downA < cur && t.overBudget:
		return t.downA
	case t.upA > cur:
		return t.upA
	}
	return cur
}

// charge offers current, applying clamps, ramp limits, car-limited tracking
// (surplus modes only) and the import ceiling.
func (t *tick) charge(desired float64, allowUp, surplus bool) {
	p, st, now := t.p, &t.st, t.now
	desired = math.Max(t.floor, math.Min(t.effMax, desired))
	// Ramp only inside a transaction: while the charger is (re)starting one,
	// hold the floor so it begins there, not at a limit ramped in the gap.
	allowUp = allowUp && t.in.Charger.TxActive
	cur := st.LimitA
	var next float64
	t.upHold = HoldGap
	switch {
	case !st.Charging || cur < t.floor:
		t.upHold = HoldStart
		// Start (or restart) at the floor, never at a remembered value
		// (§5.3.6) — or straight at the proven level / fixed rate when there
		// is history for it (not after a restart or reconnect).
		next = t.floor
		if allowUp && !st.FloorFirst && t.meterFresh {
			var j float64
			var d time.Duration
			switch {
			case surplus && p.EvidenceSPerA > 0:
				j, d = t.evidenceLevel(t.floor)
				j = math.Min(j, t.effMax)
			case !surplus:
				j = t.jumpTarget(desired, false)
			}
			if j > next {
				next, t.jumped, t.provenD = j, true, d
			}
		}
		if !st.Charging {
			if st.EverStarted {
				st.WatchSince = now // a resume: arm the watchdog
			}
			st.Charging, st.EverStarted, st.StartedAt = true, true, now
		}
	case desired < cur:
		next = desired // ramp down immediately
		t.upHold = HoldCut
		if surplus && t.overBudget && cur-next >= 2 {
			// Real import: back off before re-rising (§5.2).
			t.noteLoadStep(cur, now)
			st.PrevDrop, st.DropAt, st.DropToA = st.DropAt, now, next
			st.Armed = !p.DropBackoffRepeat || (!st.PrevDrop.IsZero() && now.Sub(st.PrevDrop) < p.DropBackoffWindow)
		}
	case surplus && p.EvidenceSPerA > 0:
		// Evidence-proportional up rule (§5.2): on each fresh grid sample,
		// once the car is confirmed to follow, step as far as the duration
		// of the support allows.
		next = cur
		t.upHold = HoldConfirm
		switch {
		case !allowUp || cur <= 0:
		case !st.LastGridAt.After(st.TrimGridAt) && upWait(t.holdBefore):
			t.upHold = t.holdBefore // already decided on this grid sample
		case t.trimReady():
			next = t.evidenceUp(cur)
		}
	case desired > cur && allowUp && now.Sub(st.LastChange) >= p.AdjustInterval && (!surplus || t.carFollowed()):
		// Jump to what is proven, creep beyond it (§5.2).
		next = math.Min(desired, floorStep(cur+p.RampUpA, p.StepA))
		if next < desired {
			t.upHold = HoldEvidence
		}
		if !st.FloorFirst && !surplus {
			if j := t.jumpTarget(desired, false); j > next {
				next, t.jumped = j, true
			}
		}
		st.FloorFirst = false
	default:
		next = cur
	}
	if h := p.CarMaxHintA; surplus && h > 0 && st.Session.CarMaxSeenA <= h+CarLimitedMarginA {
		// §12 calibrated car maximum: no point offering far above it (only lowers).
		capA := math.Ceil(h/p.StepA-1e-9)*p.StepA + CarHeadroomA
		if c := math.Min(next, math.Max(t.floor, math.Max(math.Min(cur, t.effMax), math.Min(t.effMax, capA)))); c < next || next >= capA {
			next, t.upHold = c, HoldCarLimited
		}
	}
	if surplus && st.CarLimited {
		// Keep headroom small: ceil(measured) + 2 A, clamped to [floor, max].
		capA := math.Ceil(t.measA/p.StepA-1e-9)*p.StepA + CarHeadroomA
		next = math.Min(next, math.Max(t.floor, math.Min(t.effMax, capA)))
		t.upHold = HoldCarLimited
	}
	if c := t.ceiling(next, cur); c != next {
		next, t.upHold = c, HoldCeiling
	}
	if next != cur {
		st.LastChange, st.LastChangeDown = now, next < cur
	}
	st.LimitA = next
	t.r.Action = Action{Kind: ActCharge, Amps: next}
}

// jumpTarget is the fixed rate fast/boost may jump to (import is intended
// there); 0 = no jump. Never without live charger readings (§5.3.9).
func (t *tick) jumpTarget(desired float64, surplus bool) float64 {
	if surplus || t.p.ProvenWindow <= 0 || !t.meterFresh {
		return 0
	}
	return desired
}

// trimReady gates a tier-1 trim: one decision per fresh grid sample, the
// minimum change interval since the last change, a charger sample taken
// after it (plus the settle allowance) showing the car followed, and a
// measured (not bridged) latest grid sample.
func (t *tick) trimReady() bool {
	st, p := &t.st, t.p
	if !st.LastGridAt.After(st.TrimGridAt) || t.now.Sub(st.LastChange) < p.AdjustInterval || !t.carFollowed() {
		return false
	}
	if n := len(st.Samples); n == 0 || st.Samples[n-1].Bridged {
		return false
	}
	st.TrimGridAt = st.LastGridAt
	return true
}

// evidenceUp is the evidence-proportional up rule (§5.2) for one confirmed
// fresh grid sample: the largest level the evidence allows (see
// evidenceLevel), subject to the max/hard limits and the profile-rate cap.
func (t *tick) evidenceUp(cur float64) float64 {
	p, st := t.p, &t.st
	next, d := t.evidenceLevel(cur)
	next = math.Max(cur, math.Min(next, t.effMax))
	t.upHold = t.whyNotHigher(next)
	if p.MaxProfilesPerHour > 0 && t.in.Charger.ProfilesLastHour >= p.MaxProfilesPerHour && next-cur < 1 && next > cur {
		next, t.upHold = cur, HoldProfileCap // soft cap: small increases wait
	}
	if next > cur {
		st.FloorFirst = false
		if next-cur > 1 {
			t.jumped, t.provenD = true, d
		}
	}
	return next
}

// evidenceLevel is the highest level L above base whose support has lasted
// long enough: L is supported while the measured available power
// (−site_net − margin + budget, independent of the car) has continuously
// been ≥ (L + up hysteresis) × V, and an increase of Δ = L − base needs
// clamp(Δ × EvidenceSPerA, EvidenceMin, ProvenWindow) of it. Estimated
// (bridged) samples count as missing; a gap longer than 2× the grid meter
// cadence ends the run. Never above what the latest sample supports.
func (t *tick) evidenceLevel(base float64) (float64, time.Duration) {
	p, now := t.p, t.now
	var ss []sample
	for _, s := range t.st.Proven {
		if !s.Bridged {
			ss = append(ss, s)
		}
	}
	if len(ss) == 0 {
		return base, 0
	}
	var gaps []time.Duration
	for i := 1; i < len(ss); i++ {
		gaps = append(gaps, ss[i].At.Sub(ss[i-1].At))
	}
	maxGap := min(2*max(medianDur(gaps), 5*time.Second), p.StaleAfter)
	last := len(ss) - 1
	if now.Sub(ss[last].At) > maxGap {
		return base, 0
	}
	budget := t.r.GridBudgetW
	level := func(w float64) float64 {
		return math.Min(floorStep(w/t.volt-p.hyst(), p.StepA), math.Min(t.effMax, t.downA))
	}
	// runs[i]: the level supported continuously from ss[i] to now, and for how long.
	type run struct {
		lvl float64
		dur time.Duration
	}
	var runs []run
	minW := math.Inf(1)
	for i := last; i >= 0; i-- {
		if i < last && ss[i+1].At.Sub(ss[i].At) > maxGap {
			break
		}
		minW = math.Min(minW, -ss[i].W-p.ExportMarginW+budget)
		runs = append(runs, run{level(minW), now.Sub(ss[i].At)})
	}
	best, bestD := base, time.Duration(0)
	for _, r := range runs { // lvl non-increasing, dur increasing
		if r.lvl <= best {
			continue
		}
		// The longest support for r.lvl is the deepest run still at ≥ r.lvl.
		d := r.dur
		for _, q := range runs {
			if q.lvl >= r.lvl && q.dur > d {
				d = q.dur
			}
		}
		need := t.evidenceNeed(base, r.lvl)
		if cap, quick := t.loadCap(); cap > 0 {
			if r.lvl > cap {
				if d >= need {
					t.capBlocked = true // the evidence was there; the cycling-load rule held it
				}
				continue
			}
			if quick {
				need = p.EvidenceMin // the load went away: step back up at once
			}
		}
		if d >= need {
			best, bestD = r.lvl, d
		}
	}
	return best, bestD
}

// whyNotHigher is the hold of an up decision that reached next: the
// steady-state gap when the latest sample supports no more (export margin,
// step quantisation), the up hysteresis when it does only without it, the
// cycling-load rule when it held back a level with enough evidence, else
// the evidence rule.
func (t *tick) whyNotHigher(next float64) Hold {
	if next >= t.effMax {
		return HoldMax
	}
	if math.Min(t.downA, t.effMax) <= next {
		return HoldGap
	}
	n := len(t.st.Samples)
	if n == 0 {
		return HoldEvidence
	}
	latestW := -t.st.Samples[n-1].W - t.p.ExportMarginW + t.r.GridBudgetW
	if floorStep(latestW/t.volt-t.p.hyst(), t.p.StepA) <= next {
		return HoldHyst
	}
	if t.capBlocked {
		return HoldCycle
	}
	return HoldEvidence
}

// upWait reports holds that an up decision leaves until the next grid sample.
func upWait(h Hold) bool {
	switch h {
	case HoldGap, HoldHyst, HoldEvidence, HoldCycle, HoldProfileCap, HoldConfirm, HoldMax:
		return true
	}
	return false
}

// chargingHold is the hold of a charging decision in a solar mode.
func (t *tick) chargingHold() Hold {
	switch {
	case t.st.LimitA <= t.floor+1e-9 && t.overBudget:
		return HoldFloorDip
	case t.upHold == HoldCarLimited || t.upHold == HoldCeiling || t.upHold == HoldCut || t.upHold == HoldStart:
		return t.upHold
	case t.st.LimitA >= t.effMax-1e-9:
		return HoldMax
	case t.upHold == HoldNone:
		return HoldGap
	}
	return t.upHold
}

// latestAvail is the latest measured available power (−site_net − margin +
// budget) and the one before it, with their sample times.
func (t *tick) latestAvail() (now, before sample, ok bool) {
	var v []sample
	for i := len(t.st.Proven) - 1; i >= 0 && len(v) < 2; i-- {
		if s := t.st.Proven[i]; !s.Bridged {
			v = append(v, sample{At: s.At, W: -s.W - t.p.ExportMarginW + t.r.GridBudgetW})
		}
	}
	if len(v) < 2 {
		return sample{}, sample{}, false
	}
	return v[0], v[1], true
}

// noteLoadStep records the signature of an import-triggered drop (B3):
// the step size, the level before it, and whether it repeats a recent step
// of similar size (a cycling load).
func (t *tick) noteLoadStep(curA float64, now time.Time) {
	st, p := &t.st, t.p
	if !p.LoadAware {
		return
	}
	a, pre, ok := t.latestAvail()
	if !ok {
		return
	}
	step := loadStep{At: a.At, PreAt: pre.At, S: math.Max(0, pre.W-a.W), PreA: curA, PreW: pre.W, At0: now}
	if len(st.PV) == 0 || !p.LoadAwarePV {
		st.Steps[2]++
		t.registerLoad(step) // no PV feed (or not used): every step counts as a load
		return
	}
	if !st.Pending.At.IsZero() {
		st.Steps[2]++
		t.registerLoad(st.Pending) // the previous one never got its PV reading
	}
	st.Pending = step
	t.classifyPending()
}

// pvWait: how long a drop waits for the PV reading that classifies it.
const pvWait = 20 * time.Second

// classifyPending tells a pending drop's cause from PV (§5.2): available
// power = PV − house, so a drop of S with PV unchanged is a house load and
// one with PV down by ≈ S is a cloud. The house share is S + ΔPV; at least
// half of S makes it a load. Without PV readings near both samples within
// pvWait the drop counts as a load (the rule as before).
func (t *tick) classifyPending() {
	st := &t.st
	ps := st.Pending
	if ps.At.IsZero() {
		return
	}
	pvPre, ok1 := t.pvNear(ps.PreAt)
	pvAt, ok2 := t.pvNear(ps.At)
	switch {
	case ok1 && ok2:
		st.Pending = loadStep{}
		if ps.S+(pvAt-pvPre) >= 0.5*ps.S {
			st.Steps[0]++
			t.registerLoad(ps)
		} else {
			st.Steps[1]++ // a cloud: not a load step, not part of a cycle
		}
	case t.now.Sub(ps.At0) > pvWait:
		st.Pending = loadStep{}
		st.Steps[2]++
		t.registerLoad(ps)
	}
}

// trackPV keeps the recent PV readings (pruned like Proven).
func (t *tick) trackPV() {
	st, sol := &t.st, t.in.Solar
	if sol.PVAt.IsZero() || t.now.Sub(sol.PVAt) >= t.p.StaleAfter {
		return
	}
	if n := len(st.PV); n > 0 && !sol.PVAt.After(st.PV[n-1].At) {
		return
	}
	st.PV = append(st.PV, sample{At: sol.PVAt, W: sol.PVW})
	keep := max(t.p.ProvenWindow, cycleWindow) + t.p.StaleAfter
	i := 0
	for i < len(st.PV)-1 && st.PV[i].At.Before(t.now.Add(-keep)) {
		i++
	}
	st.PV = st.PV[i:]
}

// pvNear is the PV reading taken within pvSkew of at (the nearest).
func (t *tick) pvNear(at time.Time) (float64, bool) {
	best, bestD := 0.0, time.Duration(math.MaxInt64)
	for _, s := range t.st.PV {
		d := s.At.Sub(at)
		if d < 0 {
			d = -d
		}
		if d < bestD {
			best, bestD = s.W, d
		}
	}
	return best, bestD <= pvSkew
}

// pvSkew: a PV reading this close to a grid sample describes the same
// moment (the logger sends both together; the simulator every 6 s).
const pvSkew = 7 * time.Second

// registerLoad feeds one drop classified as a house load to the cycle
// detector (B4).
func (t *tick) registerLoad(ls loadStep) {
	st := &t.st
	s, now, curA, pre := ls.S, ls.At, ls.PreA, ls.PreW
	similar := st.DropS > 0 && math.Abs(s-st.DropS) <= 0.35*math.Max(s, st.DropS)
	repeat := !st.LoadAt.IsZero() && now.Sub(st.LoadAt) < cycleWindow
	st.PrevLoadAt, st.LoadAt = st.LoadAt, now
	if similar && repeat {
		st.SimilarN++
	} else {
		st.SimilarN = 0
	}
	// A cycle is a third similar step (two repeats): clouds rarely repeat a
	// step of the same size twice running; thermostats and pumps do.
	st.Cycling = st.SimilarN >= cycleRepeats
	st.PrevDropS = st.DropS
	if !(st.Cycling && st.EpisodeOn) {
		st.DropPreA, st.DropPreW = curA, pre // keep the original pre-step level through a cycle
	}
	st.DropS, st.EpisodeOn = s, true
}

// swing is max − min over the last d of the house load (site_net + PV)
// when every measured sample has a PV reading — a cycling load swings it,
// clouds do not — else of the measured available power.
func (t *tick) swing(d time.Duration) float64 {
	from := t.now.Add(-d)
	var avail, house []float64
	withPV := len(t.st.PV) > 0 && t.p.LoadAwarePV
	for _, s := range t.st.Proven {
		if s.Bridged || s.At.Before(from) {
			continue
		}
		avail = append(avail, -s.W)
		if pv, ok := t.pvNear(s.At); ok {
			house = append(house, s.W+pv)
		} else {
			withPV = false
		}
	}
	vs := avail
	if withPV {
		vs = house
	}
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, v := range vs {
		lo, hi = math.Min(lo, v), math.Max(hi, v)
	}
	if hi < lo {
		return 0
	}
	return hi - lo
}

// cycleWindow: a second step of similar size within this marks a cycling load.
const cycleWindow = 10 * time.Minute

// cycleRepeats similar repeats mark a cycling load (B4).
var cycleRepeats = 2

// loadCap is the B3 re-rise cap: while an episode is on, levels above
// pre-step − S wait, unless the available power has recovered by ≈ S (the
// load went away: quick, back to the pre-step level) and the load is not
// cycling. 0 = no cap.
func (t *tick) loadCap() (capA float64, quick bool) {
	st, p := &t.st, t.p
	if !p.LoadAware || !st.EpisodeOn {
		return 0, false
	}
	since := t.now.Sub(st.LoadAt)
	if st.Cycling {
		// The cycle goes on while the house load (with PV; else the available
		// power) still swings by ≈ S over the last two periods (held below
		// it, there are no new drops).
		period := max(st.LoadAt.Sub(st.PrevLoadAt), 30*time.Second)
		if since > 2*period && t.swing(2*period) < 0.5*st.DropS {
			st.EpisodeOn, st.Cycling, st.SimilarN = false, false, 0 // the cycle stopped
			return 0, false
		}
	} else if since > cycleWindow {
		st.EpisodeOn = false // surplus wandered off: back to the evidence rule
		return 0, false
	}
	if p.LoadAwareCycleOnly && !st.Cycling {
		return 0, false // a single step: the evidence rule re-rises as usual
	}
	a, _, ok := t.latestAvail()
	capA = math.Max(t.floor, st.DropPreA-st.DropS/t.volt)
	if ok && !st.Cycling && a.W >= st.DropPreW-0.25*st.DropS {
		st.EpisodeOn = false // recovered: the load went away
		return st.DropPreA, true
	}
	t.backoffNote = since
	return capA, false
}

// evidenceNeed is how long the surplus must have supported level lvl to
// step there from base: clamp(Δ × EvidenceSPerA, EvidenceMin, ProvenWindow),
// raised by the post-drop backoff for levels above the one dropped to.
func (t *tick) evidenceNeed(base, lvl float64) time.Duration {
	p, st := t.p, &t.st
	sPerA := p.EvidenceSPerA
	floor := p.EvidenceMin
	if w := p.DropBackoffWindow; w > 0 && st.Armed && !st.DropAt.IsZero() && lvl > st.DropToA {
		if since := t.now.Sub(st.DropAt); since < w {
			if p.DropBackoffMult > 1 {
				left := 1 - float64(since)/float64(w) // decays to ×1 over the window
				sPerA *= 1 + (p.DropBackoffMult-1)*left
			}
			floor = max(floor, p.DropBackoff)
			t.backoffNote = since
		}
	}
	need := time.Duration((lvl - base) * sPerA * float64(time.Second))
	return min(max(need, floor), max(p.ProvenWindow, floor))
}

func medianDur(d []time.Duration) time.Duration {
	if len(d) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), d...)
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
	return s[len(s)/2]
}

// carFollowed gates surplus ramp-up: a fresh charger sample taken after the
// last change plus the apply allowance must show the car drawing within
// CarLimitedMarginA of the limit. Without such a sample there is no ramp-up
// at all (closed loop only; the grid meter alone cannot tell whether the
// car took the last step).
func (t *tick) carFollowed() bool {
	st, c := &t.st, t.in.Charger
	if !t.meterFresh || !c.MeterAt.After(st.LastChange.Add(t.p.allowance())) {
		return false
	}
	// The charger reading must be at least as recent as the grid sample the
	// decision uses: a car that just drew less shows on the grid meter
	// first, and site_net with the older (higher) car reading looks like
	// spare power (found live 2026-12-08: 13 → 14 A with the car capped at
	// 11 A, until car_limited latched).
	if c.MeterAt.Before(st.LastGridAt) {
		t.r.WantMeter = true
		return false
	}
	return t.measA >= st.LimitA-CarLimitedMarginA
}

// ceiling applies §5.3.5: sustained import above import_ceiling_w steps the
// limit down; otherwise ramp-up is capped to the remaining headroom.
func (t *tick) ceiling(next, cur float64) float64 {
	p, st := t.p, &t.st
	ceil := p.ImportCeilingW
	if ceil <= 0 {
		return next
	}
	hold := math.Max(cur, t.floor)
	if !t.fresh {
		// §5.2b: the ceiling cannot act without grid data.
		st.OverCeilingSince = time.Time{}
		return next
	}
	grid := t.in.Solar.GridW
	if grid > ceil {
		if st.OverCeilingSince.IsZero() {
			st.OverCeilingSince = t.now
		}
		if t.now.Sub(st.OverCeilingSince) < CeilingHold {
			return math.Min(next, hold)
		}
		excessA := math.Ceil((grid-ceil)/t.volt/p.StepA) * p.StepA
		st.OverCeilingSince = t.now // give the meter a fresh window before the next step
		t.ceilingNote = fmt.Sprintf(" (import %s over ceiling %s)", kw(grid), kw(ceil))
		return math.Min(next, math.Max(t.floor, cur-excessA))
	}
	st.OverCeilingSince = time.Time{}
	if next > cur {
		capA := math.Max(t.floor, cur+floorStep((ceil-grid)/t.volt, p.StepA))
		if capA < next {
			t.ceilingNote = fmt.Sprintf(" (capped by import ceiling %s)", kw(ceil))
			next = capA
		}
	}
	return next
}

// pause stops offering current. automatic marks a solar-driven pause, which
// starts the min_off dwell. Every stop of an active charge is counted.
func (t *tick) pause(phase Phase, reason string, automatic bool) {
	st := &t.st
	if st.Charging {
		st.Relay = st.Relay.record(t.now, t.p.Location)
		if automatic {
			st.PausedAt = t.now
		}
	}
	if st.LimitA != 0 {
		st.LastChange = t.now
	}
	st.Charging, st.LimitA, st.FloorFirst = false, 0, false
	st.IdleSince, st.WatchSince = time.Time{}, time.Time{}
	st.CarLimited, st.CarLimSince = false, time.Time{}
	t.r.Action = Action{Kind: ActPause}
	t.set(phase, reason)
}

// targetHit reports a reached session or schedule-rule target (not under boost).
func (t *tick) targetHit() (Phase, string) {
	if t.r.ModeSource == SourceBoost || !t.st.Session.Active {
		return "", ""
	}
	if t.s.SessionTargetKWh > 0 && t.r.Session.KWh >= t.s.SessionTargetKWh {
		return PhaseTargetReached, fmt.Sprintf("Session target %.1f kWh reached", t.s.SessionTargetKWh)
	}
	if r := t.r.ActiveRule; t.r.ModeSource == SourceSchedule && r.TargetKWh != nil && t.r.RuleKWh >= *r.TargetKWh {
		return PhaseTargetReached, fmt.Sprintf("Schedule target reached: %.1f kWh in this window%s", *r.TargetKWh, t.sourceNote())
	}
	return "", ""
}

// finish ends charging for a reached target: a 0 A pause that keeps the
// transaction open with pause_method zero_limit, else a hard Stop.
func (t *tick) finish(phase Phase, reason string) {
	if t.p.PauseMethod == PauseZeroLimit {
		t.pause(phase, reason, false)
		return
	}
	t.stop(phase, reason)
}

// initFromCharger runs once, on the first tick with a connected charger
// whose status is known (DESIGN §5.3.6). A transaction that is drawing
// current is adopted as "charging since now": the limit restarts at the
// floor and the normal stop logic (stop delay, min_on, relay budget)
// decides about pausing, so a crash loop cannot cycle the contactor. One
// held at 0 A is adopted as paused (min_off applies).
func (t *tick) initFromCharger() {
	st, c := &t.st, t.in.Charger
	if st.Initialized || !c.Connected || c.Status == StatusUnknown || c.Status == "" {
		return
	}
	st.Initialized = true
	if !c.TxActive || c.TxSeenStart {
		return // nothing inherited: a transaction we saw start is a normal start
	}
	st.FloorFirst = true // a transaction across a daemon start: its first limit is the floor (§5.3.6)
	switch c.Status {
	case StatusCharging, StatusSuspendedEV:
		st.Charging, st.EverStarted, st.StartedAt, st.LastChange = true, true, t.now, t.now
		st.LimitA = 0 // charge() starts at the floor
		st.FloorFirst = true
	case StatusSuspendedEVSE:
		st.EverStarted, st.PausedAt = true, t.now
	}
}

// stop is a hard stop (mode off, target reached): like pause, but the charger
// ends the transaction whatever pause_method is.
func (t *tick) stop(phase Phase, reason string) {
	t.pause(phase, reason, false)
	t.r.Action = Action{Kind: ActStop}
}

// reset forgets the charging run (unplug, fault); it counts as a stop.
func (t *tick) reset(unplugged bool) {
	st := &t.st
	if st.Charging {
		st.Relay = st.Relay.record(t.now, t.p.Location)
	}
	st.Charging, st.LimitA, st.EverStarted, st.FloorFirst = false, 0, false, false
	st.StartedAt, st.PausedAt, st.IdleSince, st.OverCeilingSince = time.Time{}, time.Time{}, time.Time{}, time.Time{}
	st.WatchSince, st.CarLimited, st.CarLimSince = time.Time{}, false, time.Time{}
	if unplugged {
		st.WakeTried = false
	}
}

func (t *tick) set(phase Phase, reason string) {
	t.r.Phase, t.r.Reason = phase, reason+t.ceilingNote
}

// watch runs the resume watchdog (§5.2a) and the car_idle phase (§5.4).
func (t *tick) watch() {
	st := &t.st
	if t.r.Action.Kind != ActCharge {
		st.IdleSince, st.WatchSince = time.Time{}, time.Time{}
		return
	}
	if !st.WatchSince.IsZero() {
		drawing := t.in.Charger.Status == StatusCharging
		if t.meterFresh {
			drawing = t.measA >= resumeDrawA
		}
		switch {
		case drawing:
			st.WatchSince = time.Time{}
		case t.now.Sub(st.WatchSince) >= ResumeWatchdog:
			t.r.Phase = PhaseCarNotResuming
			t.r.Reason = fmt.Sprintf("Car has not resumed charging %s after a pause", dur(t.now.Sub(st.WatchSince)))
			t.r.Alert = "Car not resuming after a pause"
			if !st.WakeTried {
				st.WakeTried, t.r.Wake = true, true
				t.r.Reason += "; trying to wake it"
			} else {
				t.r.Reason += "; wake attempt already made"
			}
			return
		default:
			return // watchdog pending: not "idle" yet
		}
	}
	if t.r.EVPowerW >= idleBelowW {
		st.IdleSince = time.Time{}
		return
	}
	if st.IdleSince.IsZero() {
		st.IdleSince = t.now
	}
	if t.now.Sub(st.IdleSince) > CarIdleAfter {
		t.r.Phase = PhaseCarIdle
		t.r.Reason = fmt.Sprintf("Car not drawing for %s at %s (likely full)", dur(t.now.Sub(st.IdleSince)), amps(st.LimitA))
	}
}

func (t *tick) solarReason() string {
	r := fmt.Sprintf("Solar%s: %s spare → %s", t.sourceNote(), kw(t.availW), amps(t.st.LimitA))
	if t.jumped && t.provenD > 0 {
		r = fmt.Sprintf("Solar%s: %s spare for %s → %s", t.sourceNote(), kw(t.availW), dur(t.provenD), amps(t.st.LimitA))
	} else if t.backoffNote > 0 && !t.st.CarLimited && t.upA > t.st.LimitA {
		r = fmt.Sprintf("Solar%s: %s spare, holding %s: load dropped %s ago", t.sourceNote(), kw(t.availW), amps(t.st.LimitA), dur(t.backoffNote))
	}
	if t.st.CarLimited {
		r += fmt.Sprintf(" (car drawing %s)", amps(math.Round(t.measA*10)/10))
	}
	return r
}

func (t *tick) sourceNote() string {
	if t.r.ModeSource == SourceSchedule && t.r.ActiveRule != nil {
		name := t.r.ActiveRule.Name
		if name == "" {
			name = t.r.ActiveRule.ID
		}
		return " (schedule: " + name + ")"
	}
	return ""
}

func gridFresh(p Params, s SolarInput, now time.Time) bool {
	if s.GridAt.IsZero() {
		return false
	}
	age := now.Sub(s.GridAt)
	return age < p.StaleAfter && age > -5*time.Second
}

// evPowerW is the EV draw: measured if fresh (3× meter interval), else
// offered × voltage while Charging, else 0 (§3.2).
func evPowerW(p Params, c ChargerState, limitA, volt float64, now time.Time) float64 {
	if !c.MeterAt.IsZero() && now.Sub(c.MeterAt) < 3*p.MeterInterval {
		scale := p.MeterScale
		if !(scale >= 0.9 && scale <= 1.1) { // §12: only within ±10 %
			scale = 1
		}
		return math.Max(0, c.PowerW) * scale
	}
	if c.Connected && c.Status == StatusCharging {
		off := c.OfferedA
		if off <= 0 {
			off = limitA
		}
		v := c.VoltageV
		if v < 180 || v > 270 {
			v = volt
		}
		return off * v
	}
	return 0
}

func prune(ss []sample, cutoff time.Time) []sample {
	i := 0
	for i < len(ss)-1 && ss[i].At.Before(cutoff) {
		i++
	}
	return ss[i:]
}

// meanMeasured is the mean of the samples that did not bridge a limit change.
func meanMeasured(ss []sample) (float64, bool) {
	var sum float64
	n := 0
	for _, s := range ss {
		if !s.Bridged {
			sum += s.W
			n++
		}
	}
	if n == 0 {
		return 0, false
	}
	return sum / float64(n), true
}

func mean(ss []sample) float64 {
	if len(ss) == 0 {
		return 0
	}
	var sum float64
	for _, s := range ss {
		sum += s.W
	}
	return sum / float64(len(ss))
}

func floorStep(x, step float64) float64 {
	if step <= 0 {
		step = 1
	}
	return math.Floor(x/step+1e-9) * step
}

func kw(w float64) string { return fmt.Sprintf("%.1f kW", w/1000) }

func amps(a float64) string {
	if a == math.Trunc(a) {
		return fmt.Sprintf("%.0f A", a)
	}
	return fmt.Sprintf("%.1f A", a)
}

func dur(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Second)
	m, s := int(d/time.Minute), int((d%time.Minute)/time.Second)
	switch {
	case m == 0:
		return fmt.Sprintf("%ds", s)
	case s == 0:
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dm%02ds", m, s)
}
