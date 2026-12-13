package oracle

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/parity"
)

// parityStep is the predecessor's decision step routed through the parity
// harness: every decision-step call in the predecessor's tests comes here.
// It returns exactly what Step returns, and gives the harness the inputs Step
// was fed and the command it gave. stream names the sequence of ticks the call
// belongs to: the simulated site, or the state a test threads by hand. A
// stream that names its own harness (the recorded-day replay's) is observed
// by it; every other by parity.Default.
func parityStep(t testing.TB, stream any, p Params, s Settings, in Inputs, st State, now time.Time) (Result, State) {
	t.Helper()
	h := parity.Default
	if o, ok := stream.(ownHarness); ok {
		h = o.harness()
	}
	prevA := 0.0
	if st.Charging {
		prevA = st.LimitA
	}
	r, next := Step(p, s, in, st, now)
	pt := predecessorTick(p, s, in, st, now)
	// The walk caps each level as the predecessor's evidenceLevel does, at
	// the lower of its effective maximum and its down-rule limit
	// (engine.go:761, "math.Min(t.effMax, t.downA)"), downA read from the
	// predecessor's own observation of this step.
	capA := min(r.EffectiveMax, pt.downA)
	calibA := 0.0
	if in.CalibrateA > 0 { // as the predecessor clamps it
		calibA = math.Max(MinSafeCurrent, math.Min(in.CalibrateA, p.HardMaxCurrent))
	}
	meterInterval := p.MeterInterval
	if in.Charger.MeterInterval > 0 { // the interval the charger accepted, as Step uses it
		meterInterval = in.Charger.MeterInterval
	}
	h.Observe(t, stream, parity.Tick{
		Now:            now,
		GridW:          in.Solar.GridW,
		GridAt:         in.Solar.GridAt,
		PVW:            in.Solar.PVW,
		PVAt:           in.Solar.PVAt,
		VoltageV:       in.Solar.VoltageV,
		Connected:      in.Charger.Connected,
		Plugged:        in.Charger.Plugged(),
		Connection:     in.Charger.Connection,
		PrevConnection: st.Connection,
		ChargerW:       in.Charger.PowerW,
		MeterAt:        in.Charger.MeterAt,
		StaleAfter:     p.StaleAfter,
		MeterInterval:  meterInterval,
		FloorA:         r.MinCurrent,
		MaxA:           r.EffectiveMax,
		StepA:          p.StepA,
		ExportMarginW:  p.ExportMarginW,
		SmoothWindow:   p.SmoothWindow,
		StartDelay:     p.StartDelay,
		HysteresisA:    p.hyst(),
		EvidenceSPerA:  p.EvidenceSPerA,
		EvidenceMin:    p.EvidenceMin,
		ProvenWindow:   p.ProvenWindow,
		AdjustInterval: p.AdjustInterval,
		RampUpA:        p.RampUpA,
		ApplyAllowance: p.allowance(),
		Mode:           string(r.EffectiveMode),
		StopDelay:      p.StopDelay,
		StopImportWh:   p.StopImportWh,
		StaleGrace:     p.StaleGrace,
		ImportCeilingW: p.ImportCeilingW,
		LoadAware:      p.LoadAware,
		Charging:       st.Charging,
		Status:         string(in.Charger.Status),
		CalibrationA:   calibA,
		PauseMethod:    string(p.PauseMethod),
		MinOff:         p.MinOff,
		PrevA:          prevA,
		PrevChange:     st.LastChange,
		Oracle:         parity.OracleCommand{Kind: r.Action.Kind.String(), Amps: r.Action.Amps},
		Hold:           string(r.Hold),
		SpansChange:    evidenceSpansChange(p, st, next, r, capA, now),
		Measured:       measuredRunMetNeed(p, st, next, r, capA, now),
		Fixed:          predecessorFixed(),
	})
	if msg := evidenceDisagreement(pt, p, st, r, capA, now); msg != "" {
		t.Errorf("parity: %s, decision step at %s: %s", t.Name(), now.Format(time.RFC3339Nano), msg)
	}
	return r, next
}

// predecessorFixed are the predecessor's fixed values the parity shim maps
// across, taken from the predecessor's own code at every step. A value its
// code writes only as a literal is named here once, citing the line it comes
// from; TestProvenance pins those lines, so the values cannot drift.
func predecessorFixed() parity.Fixed {
	return parity.Fixed{
		CarLimitedMarginA: CarLimitedMarginA,
		CarLimitedAfter:   CarLimitedAfter,
		CarHeadroomA:      CarHeadroomA,
		ResumeWatchdog:    ResumeWatchdog,
		Wakes:             predecessorWakes,
		CeilingHold:       CeilingHold,
		// The predecessor marks a cycling load once cycleRepeats similar
		// drops have followed the first (engine.go:983): the drop after
		// cycleRepeats repeats.
		CycleCuts:           cycleRepeats + 1,
		CycleWindow:         cycleWindow,
		CycleTolerance:      predecessorCycleTolerance,
		CycleSwingShare:     predecessorCycleSwingShare,
		MeterFreshIntervals: predecessorMeterFreshIntervals,
		MaxGridW:            maxPlausibleGW,
		MinDrawW:            negTolerance,
		MaxDrawW:            maxPlausibleEVW,
		MinV:                minPlausibleV,
		MaxV:                maxPlausibleV,
		DefaultV:            DefaultVoltage,
	}
}

// Values the predecessor writes only as literals, named once here.
const (
	// predecessorWakes: it wakes a load that stopped drawing once per
	// plug-in, the single WakeTried flag (engine.go:1273-1274).
	predecessorWakes = 1
	// predecessorCycleTolerance: a drop within this share of the one before
	// is similar (engine.go:973, "0.35*math.Max(s, st.DropS)").
	predecessorCycleTolerance = 0.35
	// predecessorCycleSwingShare: the cycle has stopped once the swing falls
	// below this share of the step (engine.go:1044, "0.5*st.DropS").
	predecessorCycleSwingShare = 0.5
	// predecessorMeterFreshIntervals: the charger's measured power is fresh
	// while younger than this many of its metering intervals (engine.go:85,
	// "now.Sub(c.MeterAt) < 3*p.MeterInterval").
	predecessorMeterFreshIntervals = 3
	// predecessorGapFloor: a run of measured site samples ends at a gap
	// longer than twice their median gap, never less than twice this, nor
	// longer than the grid freshness bound (engine.go:754,
	// "min(2*max(medianDur(gaps), 5*time.Second), p.StaleAfter)").
	predecessorGapFloor = 5 * time.Second
)

// ownHarness is a stream observed by a harness of its own.
type ownHarness interface{ harness() *parity.Harness }

// evidenceSpansChange reports whether the predecessor's run of surplus
// evidence at this decision starts before its own latest change. The run is
// read from its state after the step, as its evidence rule reads it: its
// measured site samples (those it set aside as bridged do not count, and do
// not break the run), back from the newest, unbroken by a gap longer than the
// one it allows, over which the surplus supported a level above the current
// it offered before the decision; the change is the latest it made before
// the decision. No run, or no change, spans nothing.
func evidenceSpansChange(p Params, st, next State, r Result, capA float64, now time.Time) bool {
	if st.LastChange.IsZero() {
		return false
	}
	start, _ := evidenceRun(p, st.LimitA, 0, next.Proven, r, capA, now)
	return !start.IsZero() && start.Before(st.LastChange)
}

// measuredRunMetNeed judges the predecessor's run of measured surplus: it did
// not rise (not charging, no higher limit, or no run), fell short, or met its
// need. The run alone, from its first to its latest measured site sample (no time counted on
// to the decision), already lasted as long as its evidence rule needs for the
// level it rose to: clamp(Δ × EvidenceSPerA, EvidenceMin, ProvenWindow) above
// the current it offered. A rise with no such run counts as short. The
// post-drop backoff is not applied.
func measuredRunMetNeed(p Params, st, next State, r Result, capA float64, now time.Time) parity.MeasuredRun {
	target := next.LimitA
	if !next.Charging || target <= st.LimitA {
		return parity.RunDidNotRise
	}
	start, lastAt := evidenceRun(p, st.LimitA, target, next.Proven, r, capA, now)
	if start.IsZero() {
		return parity.RunFellShort
	}
	need := time.Duration((target - st.LimitA) * p.EvidenceSPerA * float64(time.Second))
	need = min(max(need, p.EvidenceMin), max(p.ProvenWindow, p.EvidenceMin))
	if lastAt.Sub(start) >= need {
		return parity.RunMetNeed
	}
	return parity.RunFellShort
}

// evidenceRun is the receive time of the oldest sample of the predecessor's
// run of measured surplus supporting a level above base, as its evidenceLevel
// finds the run, and the time of its latest measured sample; the start is
// zero where there is no run. With target above zero the run is the one
// supporting that level, not merely one above base.
func evidenceRun(p Params, base, target float64, proven []sample, r Result, capA float64, now time.Time) (start, lastAt time.Time) {
	runs, lastAt := evidenceRuns(p, proven, r, capA, now)
	if len(runs) == 0 {
		return time.Time{}, time.Time{}
	}
	for _, run := range runs {
		if run.level <= base || run.level < target {
			break
		}
		start = run.from
	}
	return start, lastAt
}

// supported is the level the predecessor's measured surplus supported
// continuously from the sample received at from to its newest sample.
type supported struct {
	level float64
	from  time.Time
}

// evidenceRuns walks the predecessor's measured site samples back from the
// newest, as its evidenceLevel walks them: the samples it set aside as
// bridged do not count and do not break the run; a gap longer than its gap
// rule allows ends the run, and a newest sample older than that leaves none.
// It returns, newest first, the level supported continuously from each sample
// reached to the newest, capped at capA (the cap the predecessor's
// evidenceLevel applies), and the newest sample's time.
func evidenceRuns(p Params, proven []sample, r Result, capA float64, now time.Time) (runs []supported, lastAt time.Time) {
	var ss []sample
	for _, s := range proven {
		if !s.Bridged {
			ss = append(ss, s)
		}
	}
	if len(ss) == 0 {
		return nil, time.Time{}
	}
	var gaps []time.Duration
	for i := 1; i < len(ss); i++ {
		gaps = append(gaps, ss[i].At.Sub(ss[i-1].At))
	}
	maxGap := min(2*max(medianDur(gaps), predecessorGapFloor), p.StaleAfter)
	last := len(ss) - 1
	if now.Sub(ss[last].At) > maxGap {
		return nil, time.Time{}
	}
	level := func(w float64) float64 {
		return math.Min(floorStep(w/r.VoltageV-p.hyst(), p.StepA), capA)
	}
	minW := math.Inf(1)
	for i := last; i >= 0; i-- {
		if i < last && ss[i+1].At.Sub(ss[i].At) > maxGap {
			break
		}
		minW = math.Min(minW, -ss[i].W-p.ExportMarginW+r.GridBudgetW)
		runs = append(runs, supported{level(minW), ss[i].At})
	}
	return runs, ss[last].At
}

// evidenceDisagreement compares, at one decision step, the evidence level the
// shim's run walk recovers with the one the predecessor's own code computes,
// and describes the disagreement ("" when they agree).
//
// What is compared: the level evidenceLevel(base) returns and how long its
// support had lasted, against the same pair taken from the walk's runs, for
// the base the shim reads runs above (the current the predecessor offered
// before the decision). Both are taken after the evidence need and the
// cycling-load cap, because evidenceLevel exposes its level only after it has
// applied them. The walk's runs are put through the predecessor's own
// evidenceNeed and loadCap, called on an independent copy of the same tick in
// the order evidenceLevel calls them, so a disagreement can come only from the
// runs the walk recovers: which samples count, where its gap rule ends a run,
// whether the newest sample is fresh enough, and the level each run supports.
// Both read the samples the predecessor's evidence rule reads at this step,
// its state once it has observed the step's inputs.
func evidenceDisagreement(pt *tick, p Params, st State, r Result, capA float64, now time.Time) string {
	base := st.LimitA
	wt := *pt // loadCap updates the state it reads: each side gets its own
	wantL, wantD := pt.evidenceLevel(base)

	runs, _ := evidenceRuns(p, wt.st.Proven, r, capA, now)
	gotL, gotD := base, time.Duration(0)
	for _, run := range runs {
		if run.level <= gotL {
			continue
		}
		from := run.from // the deepest sample from which the level is still supported
		for _, q := range runs {
			if q.level >= run.level && q.from.Before(from) {
				from = q.from
			}
		}
		d := now.Sub(from)
		need := wt.evidenceNeed(base, run.level)
		if c, quick := wt.loadCap(); c > 0 {
			if run.level > c {
				continue
			}
			if quick {
				need = wt.p.EvidenceMin
			}
		}
		if d >= need {
			gotL, gotD = run.level, d
		}
	}
	if gotL == wantL && gotD == wantD {
		return ""
	}
	return fmt.Sprintf("the shim's run walk recovers evidence level %g A supported for %s, the predecessor's own evidence rule computes %g A supported for %s (above %g A)",
		gotL, gotD, wantL, wantD, base)
}

// predecessorTick is the predecessor's own evaluation of a decision step, as
// Step begins it, once it has observed the step's inputs: its derived inputs,
// limits and evidence samples. It works on copies of the state's samples, as
// Step does, so the caller's state is never changed.
func predecessorTick(p Params, s Settings, in Inputs, st State, now time.Time) *tick {
	st.Samples = append([]sample(nil), st.Samples...)
	st.PV = append([]sample(nil), st.PV...)
	st.Proven = append([]sample(nil), st.Proven...)
	t := &tick{p: p, s: s, in: sanitizeInputs(in), st: st, now: now, limitBefore: st.LimitA,
		holdBefore: st.Hold, modeBefore: st.PrevMode, calibBefore: st.CalibHeld}
	t.observe()
	return t
}
