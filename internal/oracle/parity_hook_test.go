package oracle

import (
	"fmt"
	"math"
	"slices"
	"strings"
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
	var recorded *parity.Recorded
	if o, ok := stream.(ownRecorded); ok {
		recorded = o.recorded() // a replay that compares the artefact's own command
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
		Schedule:       parityRules(s.Schedule),
		Zone:           zoneOf(p),
		ScheduleMode:   r.ModeSource == SourceSchedule,
		SessionWh:      r.Session.KWh * 1000,
		// The predecessor applies the target only to an active session and
		// never under a boost (targetHit).
		SessionTargetKWh: sessionTargetApplied(s, st, r),
		Oracle:           parity.OracleCommand{Kind: r.Action.Kind.String(), Amps: r.Action.Amps},
		Recorded:         recorded,
		Energy:           predecessorEnergy(next),
		Hold:             string(r.Hold),
		SpansChange:      evidenceSpansChange(p, st, next, r, capA, now),
		Measured:         measuredRunMetNeed(p, st, next, r, capA, now),
		Fixed:            predecessorFixed(p),
	})
	if msg := evidenceDisagreement(t.Name(), pt, p, st, r, capA, now); msg != "" {
		t.Error(msg)
	}
	return r, next
}

// sessionTargetApplied is the session target the predecessor judged at the
// step: its setting, where a session was active and no boost governed.
func sessionTargetApplied(s Settings, st State, r Result) float64 {
	if r.ModeSource == SourceBoost || !st.Session.Active {
		return 0
	}
	return s.SessionTargetKWh
}

// predecessorEnergy is the predecessor's cumulative energy accounting after a
// decision: all the energy its load drew, the part from solar and the
// load-caused import, which its lag, floor and intended classes make up
// between them. The classes themselves are not compared.
func predecessorEnergy(next State) *parity.Energy {
	l := next.Ledger.Total
	imp := l.LagWh + l.FloorWh + l.IntendedWh
	return &parity.Energy{EnergyWh: l.SolarWh + imp, SolarWh: l.SolarWh, ImportWh: imp, MaxInterval: maxIntegrateDt}
}

// parityShare is the predecessor's solar-share function routed through the
// parity harness: every call in the predecessor's tests comes here. It
// returns exactly what solarShareW returns.
func parityShare(t testing.TB, evW, gridW float64, gridFresh bool) float64 {
	t.Helper()
	got := solarShareW(evW, gridW, gridFresh)
	parity.Default.ObserveShare(t, parity.Share{EVW: evW, GridW: gridW, GridFresh: gridFresh, SolarW: got})
	return got
}

// parityUpdateSession is the predecessor's session update routed through the
// parity harness: every call in the predecessor's tests comes here. It
// returns exactly what updateSession returns, and gives the harness what it
// was fed and the session it gave, or the record of the session it ended.
// stream names the sequence of calls the session belongs to. A charger that is
// not connected, or whose status is not known, keeps its session open.
func parityUpdateSession(t testing.TB, stream any, p Params, acc SessionAcc, c ChargerState, evW, gridW float64, gridFresh, gone bool, now time.Time) (SessionAcc, *SessionRecord) {
	t.Helper()
	next, fin := updateSession(p, acc, c, evW, gridW, gridFresh, gone, now)
	st := sessionStatus(p, next)
	if fin != nil {
		st = SessionStatus{Active: true, KWh: fin.KWh, SolarKWh: fin.SolarKWh, Cost: fin.Cost}
	}
	parity.Default.ObserveSession(t, stream, parity.SessionTick{
		Now: now, Connected: c.Connected, Known: c.Status != StatusUnknown, Plugged: c.Plugged(),
		EVW: evW, GridW: gridW, GridFresh: gridFresh,
		TariffImport: p.TariffImport, TariffFeedIn: p.TariffFeedIn, MaxInterval: maxIntegrateDt,
		Active: st.Active, EnergyWh: st.KWh * 1000, SolarWh: st.SolarKWh * 1000, Cost: st.Cost,
	})
	return next, fin
}

// predecessorFixed are the predecessor's fixed values and rules the parity
// shim maps across, taken from the predecessor's own code at every step. A
// value its code writes only as a literal is named here once, citing the line
// it comes from; TestProvenance pins those lines, so the values cannot drift.
func predecessorFixed(p Params) parity.Fixed {
	return parity.Fixed{
		CarLimitedMarginA: CarLimitedMarginA,
		CarLimitedAfter:   CarLimitedAfter,
		CarHeadroomA:      CarHeadroomA,
		ResumeWatchdog:    ResumeWatchdog,
		UnplugConfirm:     UnplugConfirm,
		Wakes:             predecessorWakes,
		CeilingHold:       CeilingHold,
		// The predecessor marks a cycling load once cycleRepeats similar
		// drops have followed the first (engine.go:983): the drop after
		// cycleRepeats repeats.
		CycleCuts:       cycleRepeats + 1,
		CycleWindow:     cycleWindow,
		CycleTolerance:  predecessorCycleTolerance,
		CycleSwingShare: predecessorCycleSwingShare,
		// It keeps the samples it measures the swing over back to its proven
		// window and grid freshness bound before now (engine.go:211,
		// "now.Add(-p.ProvenWindow - p.StaleAfter)").
		SwingSpan:           p.ProvenWindow + p.StaleAfter,
		FloorStep:           floorStep,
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

// ownRecorded is a stream that compares the predecessor's command at each
// step with a command the released artefact recorded for it
// (DEC-SYNTHETIC-DAY-COMMANDS-COMPARED-IN-PARITY-HARNESS).
type ownRecorded interface{ recorded() *parity.Recorded }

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
// and describes the disagreement, naming the test and the step ("" when they
// agree).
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
func evidenceDisagreement(test string, pt *tick, p Params, st State, r Result, capA float64, now time.Time) string {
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
	return fmt.Sprintf("parity: %s, decision step at %s: the shim's run walk recovers evidence level %g A supported for %s, the predecessor's own evidence rule computes %g A supported for %s (above %g A)",
		test, now.Format(time.RFC3339Nano), gotL, gotD, wantL, wantD, base)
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

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: where the predecessor's gap floor
// alone decides whether a sparse run of measured site samples breaks, the
// hook's run walk agrees with the predecessor's own evidence level. The
// samples arrive every 4 s, so the median gap is under the floor and the
// predecessor allows twice its 5 s floor: a 9 s gap is bridged (a walk floor
// of 4 s or less would break it) and a 12 s gap ends the run (a walk floor of
// 6 s or more would bridge it).
func TestEvidenceWalkGapFloorAgrees(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, sydney)
	at := func(s int) time.Time { return now.Add(time.Duration(s) * time.Second) }
	for _, c := range []struct {
		name    string
		before  []int // samples before the gap, seconds from now
		bridged bool  // the predecessor bridges the gap
	}{
		{"9 s gap bridged", []int{-37, -33, -29, -25}, true},
		{"12 s gap ends the run", []int{-40, -36, -32, -28}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := testParams()
			p.UpHysteresisA, p.EvidenceSPerA, p.EvidenceMin, p.ProvenWindow = 0.5, 5, 10*time.Second, 2*time.Minute
			s := DefaultSettings(32)
			s.Mode = ModeSolar
			in := Inputs{
				Charger: ChargerState{Connected: true, Status: StatusCharging, TxActive: true, TxID: 1, TxStart: at(-3600),
					VoltageV: 230, CurrentA: 6, PowerW: 6 * 230, MeterAt: now},
				Solar: SolarInput{GridAt: now, GridW: -2100 + 6*230, VoltageV: 230},
			}
			// 2100 W of site export supports 8 A over the 6 A offered, which
			// needs the 10 s evidence minimum: both sides of the gap span it.
			var ss []sample
			for _, sec := range append(slices.Clone(c.before), -16, -12, -8, -4, 0) {
				ss = append(ss, sample{At: at(sec), W: -2100})
			}
			st := State{Charging: true, LimitA: 6, LastGridAt: now, Samples: ss, Proven: ss}

			wantL, wantD := predecessorTick(p, s, in, st, now).evidenceLevel(st.LimitA)
			from := at(-16)
			if c.bridged {
				from = at(c.before[0])
			}
			if wantL != 8 || wantD != now.Sub(from) {
				t.Fatalf("seed: the predecessor's evidence level is %g A for %s, want 8 A for %s", wantL, wantD, now.Sub(from))
			}
			pt := predecessorTick(p, s, in, st, now)
			if msg := evidenceDisagreement(t.Name(), pt, p, st, pt.r, min(pt.r.EffectiveMax, pt.downA), now); msg != "" {
				t.Error(msg)
			}
		})
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: the evidence-agreement check fires
// when the walk and the predecessor disagree. The walk is capped at the
// effective maximum while the predecessor's down-step level is lower, so the
// walk recovers 8 A where the predecessor's own rule stops at 6 A; the report
// names the test, the decision step and both levels.
func TestEvidenceDisagreementReported(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, sydney)
	at := func(s int) time.Time { return now.Add(time.Duration(s) * time.Second) }
	p := testParams()
	p.UpHysteresisA, p.EvidenceSPerA, p.EvidenceMin, p.ProvenWindow = 0.5, 5, 10*time.Second, 2*time.Minute
	s := DefaultSettings(32)
	s.Mode = ModeSolar
	in := Inputs{
		Charger: ChargerState{Connected: true, Status: StatusCharging, TxActive: true, TxID: 1, TxStart: at(-3600),
			VoltageV: 230, CurrentA: 6, PowerW: 6 * 230, MeterAt: now},
		Solar: SolarInput{GridAt: now, GridW: -2100 + 6*230, VoltageV: 230},
	}
	var ss []sample
	for _, sec := range []int{-16, -12, -8, -4} {
		ss = append(ss, sample{At: at(sec), W: -2100})
	}
	st := State{Charging: true, LimitA: 6, LastGridAt: at(-4), Samples: ss, Proven: ss}

	pt := predecessorTick(p, s, in, st, now)
	pt.downA = 6 // the latest sample supports less than the run: the predecessor caps there
	msg := evidenceDisagreement("TestSomeDay", pt, p, st, pt.r, pt.r.EffectiveMax, now)
	if msg == "" {
		t.Fatal("a walk at 8 A against the predecessor's 6 A was not reported")
	}
	for _, want := range []string{"TestSomeDay", now.Format(time.RFC3339Nano), "evidence level 8 A", "computes 6 A"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the report %q does not name %q", msg, want)
		}
	}
}

// parityRules are the predecessor's schedule rules as the parity harness
// reads them.
func parityRules(rules []Rule) []parity.Rule {
	out := make([]parity.Rule, len(rules))
	for i, r := range rules {
		out[i] = parity.Rule{ID: r.ID, Enabled: r.Enabled, Days: r.Days, Start: r.Start, End: r.End, Mode: string(r.Mode),
			MaxA: r.MaxCurrent, GridBudgetW: r.GridBudgetW, TargetKWh: r.TargetKWh}
	}
	return out
}

// parityActiveRule is the predecessor's active-rule lookup routed through the
// parity harness: every call in the predecessor's tests comes here. It returns
// exactly what ActiveRule returns, and gives the harness the rules and instant
// it was asked and the rule it gave.
func parityActiveRule(t testing.TB, rules []Rule, now time.Time, loc *time.Location) *Rule {
	t.Helper()
	got := ActiveRule(rules, now, loc)
	idx := -1
	for i := range rules {
		if got == &rules[i] {
			idx = i
		}
	}
	parity.Default.ObserveRules(t, parityRules(rules), now, loc, idx)
	return got
}

// parityValidateRules is the predecessor's schedule validation routed through
// the parity harness: every call in the predecessor's tests comes here. It
// returns exactly what ValidateRules returns, and gives the harness the rules,
// the hard maximum and whether they were refused.
func parityValidateRules(t testing.TB, rules []Rule, hardMax float64) ([]Rule, error) {
	t.Helper()
	out, err := ValidateRules(rules, hardMax)
	parity.Default.ObserveValidation(t, parityRules(rules), hardMax, err != nil)
	return out, err
}

// zoneOf is the zone the predecessor reckons its schedule in.
func zoneOf(p Params) *time.Location {
	if p.Location == nil {
		return time.UTC
	}
	return p.Location
}
