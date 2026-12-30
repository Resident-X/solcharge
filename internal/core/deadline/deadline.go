// Package deadline is the plan layer's model of a deadline demand: how long a
// load needs to reach its target (learned per load from its own runs, from a
// cautious default), the latest start that still reaches the target by the
// deadline, whether the demand is urgent, and the record of each occurrence's
// outcome with the cause of a miss (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD,
// DEC-MISSED-DEADLINE-STAYS-URGENT, DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST,
// DEC-LAYERED-PURE-DECISION-CORE). It is pure: the clock, the readings and the
// zone are passed in, nothing is read or written here, and every kind of load
// shares it. Its state is plain data that survives a restart.
package deadline

import (
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/Resident-X/solcharge/internal/core/plain"
)

// Forever is the time to target of a load that can deliver nothing: far
// enough away that a latest start from it is long past, and small enough
// that reckoning with it cannot overflow.
const Forever = 100 * 365 * 24 * time.Hour

// Config is what the deadline model is tuned by, for one load.
type Config struct {
	// Margin brings every latest start forward, so grid draw begins that much
	// before the latest moment that still reaches the target
	// (DEF-LATEST-START).
	Margin time.Duration
	// Runs is how many completed runs a load needs before its own rate is
	// used in place of the cautious default, and MinRun how long a run must
	// have lasted to count (REQ-TIME-TO-TARGET-001.C1).
	Runs   int
	MinRun time.Duration
	// Tolerance is the share below its rate a load's draw may fall and still
	// count as drawing at that rate.
	Tolerance float64
	// DefaultRateW is the cautious rate, in watts of energy delivered, a
	// load is predicted to need until its own is known.
	DefaultRateW float64
	// MaxRecords is how many ended occurrences' records are kept, the oldest
	// dropped first.
	MaxRecords int
}

// Learner is what is known of one load's rate towards its targets: the rate of
// each of its latest completed runs, and the run in progress. A run is a
// stretch of the load running. The rate is measured from one movement of the
// energy register to a later one, so a coarse or quiet meter does not read as a
// slow load, and what the register should have shown is the energy expected of
// what was sent to the load, at no more than its expected rate. Each span between
// movements is Full (offered the most and drawing as sent), Smaller (offered
// less, but at least the expected rate, and drawing as sent) or Low (offered the
// most and drawing below what was sent), and a run teaches from the first of
// those that lasted long enough
// (DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE). It is plain data and
// survives a restart (REQ-TIME-TO-TARGET-001.C3).
type Learner struct {
	// Samples is the delivered rate, in watts, of each of the latest
	// completed runs that counted, oldest first.
	Samples []float64 `json:"samples,omitempty"`
	// InRun is whether a run is in progress and RunFor the time it has counted
	// not held back and not discarded, which is Full, Smaller and Low time.
	InRun  bool          `json:"in_run,omitempty"`
	RunFor time.Duration `json:"run_for,omitempty"`
	// MovedWh and MovedFor are the energy and time of the run's pace: its spans
	// from one register movement to a later one that were not held back.
	// SampleWh and SampleFor are the same for the run's learned sample, which a
	// failed first look does not restart.
	MovedWh   float64       `json:"moved_wh,omitempty"`
	MovedFor  time.Duration `json:"moved_for,omitempty"`
	SampleWh  float64       `json:"sample_wh,omitempty"`
	SampleFor time.Duration `json:"sample_for,omitempty"`
	// Smaller and Low are what the run's time and sample hold of those kinds,
	// and the rest of the sample is Full: FullFor is the run's Full time and
	// FullUnsure the timing uncertainty of its Full spans.
	FullFor    time.Duration `json:"full_for,omitempty"`
	FullUnsure time.Duration `json:"full_unsure,omitempty"`
	Smaller    Tally         `json:"smaller,omitzero"`
	Low        Tally         `json:"low,omitzero"`
	// LastKind is the kind of the latest span measured for a sample, empty once
	// a span that was not interrupts it, and AnchorGap the time between the
	// register readings before the one that began the span in progress.
	LastKind  spanKind      `json:"last_kind,omitempty"`
	AnchorGap time.Duration `json:"anchor_gap,omitempty"`
	// OverWh and OverExpectedWh are the energy measured and expected over the
	// run's counted spans, those with the load held back included:
	// what an overdue register is judged against.
	OverWh         float64 `json:"over_wh,omitempty"`
	OverExpectedWh float64 `json:"over_expected_wh,omitempty"`
	// SpanFor and SpanWh are the time and expected energy since the register
	// last moved, or since the run's first reading. Anchored is whether that
	// span began at a movement, Discarded whether it can no longer be measured
	// and Below whether the load was held back in some of it.
	SpanFor   time.Duration `json:"span_for,omitempty"`
	SpanWh    float64       `json:"span_wh,omitempty"`
	Anchored  bool          `json:"anchored,omitempty"`
	Discarded bool          `json:"discarded,omitempty"`
	Below     bool          `json:"below,omitempty"`
	// SpanSmaller and SpanLow are whether the span in progress had time offered
	// less than the most, or drawn below what was sent at the most.
	SpanSmaller bool `json:"span_smaller,omitempty"`
	SpanLow     bool `json:"span_low,omitempty"`
	// Recent is the counted intervals a later reading's receipt may fall
	// inside, so the reading's age comes off what it is compared with.
	Recent []Interval `json:"recent,omitempty"`
	// UnmovedWh is SpanWh as of the receipt of the latest newly received
	// reading that showed the register unmoved: the only evidence that it is
	// overdue.
	UnmovedWh float64 `json:"unmoved_wh,omitempty"`
	// StepWh is the largest single increase of the register seen while
	// observing a run.
	StepWh float64 `json:"step_wh,omitempty"`
	// CountedWh, CountedExpectedWh and CountedAt are the latest span counted
	// whole, from one movement to the next, and when it was.
	CountedWh         float64   `json:"counted_wh,omitempty"`
	CountedExpectedWh float64   `json:"counted_expected_wh,omitempty"`
	CountedAt         time.Time `json:"counted_at,omitzero"`
	// LastAt is the last decision the learner was brought up to date at.
	// LastWh is the last fresh reading of the load's cumulative energy
	// register, valid when HaveWh, received at RegAt; RunRead is whether it
	// was taken during the run in progress.
	LastAt  time.Time `json:"last_at,omitzero"`
	LastWh  float64   `json:"last_wh,omitempty"`
	HaveWh  bool      `json:"have_wh,omitempty"`
	RegAt   time.Time `json:"reg_at,omitzero"`
	RunRead bool      `json:"run_read,omitempty"`
	// Held is the run's measurement of the energy it delivered against what it
	// was offered, and LastRun the latest run it measured. HeldShare and
	// HeldCeilingW are what is remembered of a late finish, the share of the
	// offer and the power delivered, zero for none. LaterRun is the measured
	// run since that delivered the most energy, and stands in their place for
	// a demand of no more than it. They move the latest start alone, never the
	// rate or the expected finish (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
	Held         HeldRun  `json:"held,omitzero"`
	LastRun      Measured `json:"last_run,omitzero"`
	HeldShare    float64  `json:"held_share,omitempty"`
	HeldCeilingW float64  `json:"held_ceiling_w,omitempty"`
	LaterRun     Measured `json:"later_run,omitzero"`
}

// Measured is what one run delivered: the share of what it was offered and the
// power, over the whole of it and, Low, the lower of that and its latest
// stretch long enough to measure; the mean power it was offered, the energy
// those figures cover, and when the run was last seen.
type Measured struct {
	Share    float64   `json:"share,omitempty"`
	W        float64   `json:"watts,omitempty"`
	LowShare float64   `json:"low_share,omitempty"`
	LowW     float64   `json:"low_watts,omitempty"`
	Wh       float64   `json:"wh,omitempty"`
	OfferW   float64   `json:"offer_watts,omitempty"`
	At       time.Time `json:"at,omitzero"`
}

// HeldRun is what a run has delivered while offered a level held by a site
// limit, or its most: SpanFor and SpanWh the time and offered energy so since
// the register last moved, and For, AllowedWh and DeliveredWh those of the
// spans wholly so.
type HeldRun struct {
	SpanFor     time.Duration `json:"span_for,omitempty"`
	SpanWh      float64       `json:"span_wh,omitempty"`
	For         time.Duration `json:"for,omitempty"`
	AllowedWh   float64       `json:"allowed_wh,omitempty"`
	DeliveredWh float64       `json:"delivered_wh,omitempty"`
	// Unsure is the timing uncertainty of those spans, and Open whether the
	// latest span measured was one, so that the next continues its stretch.
	Unsure time.Duration `json:"unsure,omitempty"`
	Open   bool          `json:"open,omitempty"`
	// Latest is the latest of those spans, no more than a stretch long enough
	// to measure needs, and StretchShare and StretchW what the latest such
	// stretch delivered. Late is whether this run has finished late, so that it
	// does not also raise what that left remembered.
	Latest       []OfferedSpan `json:"latest,omitempty"`
	StretchShare float64       `json:"stretch_share,omitempty"`
	StretchW     float64       `json:"stretch_w,omitempty"`
	Late         bool          `json:"late,omitempty"`
	// RunWh is all the run has delivered, the spans not measured included.
	RunWh float64 `json:"run_wh,omitempty"`
}

// OfferedSpan is the time, offered and delivered energy of measured spans; Unsure
// is the timing uncertainty an unbroken stretch beginning with the span would
// add, and Joined whether it continues the one before.
type OfferedSpan struct {
	For         time.Duration `json:"for,omitempty"`
	AllowedWh   float64       `json:"allowed_wh,omitempty"`
	DeliveredWh float64       `json:"delivered_wh,omitempty"`
	Unsure      time.Duration `json:"unsure,omitempty"`
	Joined      bool          `json:"joined,omitempty"`
}

// measurable is whether the time is long enough, and sure enough in its
// timing, to say what was delivered in it.
func measurable(cfg Config, took, unsure time.Duration, allowedWh float64) bool {
	return took > 0 && took >= cfg.MinRun && allowedWh > 0 &&
		float64(unsure) <= cfg.Tolerance*float64(took)*(1+1e-9)
}

// total is the spans taken together.
func total(spans []OfferedSpan) OfferedSpan {
	var t OfferedSpan
	for i, s := range spans {
		t.For += s.For
		t.AllowedWh += s.AllowedWh
		t.DeliveredWh += s.DeliveredWh
		if i == 0 || !s.Joined {
			t.Unsure += s.Unsure
		}
	}
	return t
}

// add takes a span offered for the whole of it.
func (h *HeldRun) add(cfg Config, s OfferedSpan) {
	s.Joined = h.Open
	if !s.Joined {
		h.Unsure += s.Unsure
	}
	h.For += s.For
	h.AllowedWh += s.AllowedWh
	h.DeliveredWh += s.DeliveredWh
	h.Latest = append(h.Latest[:len(h.Latest):len(h.Latest)], s)
	for len(h.Latest) > 1 {
		if t := total(h.Latest[1:]); !measurable(cfg, t.For, t.Unsure, t.AllowedWh) {
			break
		}
		h.Latest = h.Latest[1:]
	}
	if t := total(h.Latest); measurable(cfg, t.For, t.Unsure, t.AllowedWh) {
		h.StretchShare, h.StretchW = t.DeliveredWh/t.AllowedWh, t.DeliveredWh/t.For.Hours()
	}
}

// Tally is what a run has of one kind of span: the time counted of that kind,
// and the energy, time and timing uncertainty of its measured spans.
type Tally struct {
	RunFor time.Duration `json:"run_for,omitempty"`
	Wh     float64       `json:"wh,omitempty"`
	For    time.Duration `json:"for,omitempty"`
	Unsure time.Duration `json:"unsure,omitempty"`
}

// spanKind is the kind of a measured span that was not held back.
type spanKind string

const (
	spanFull    spanKind = "full"
	spanSmaller spanKind = "smaller"
	spanLow     spanKind = "low"
)

// Interval is one stretch between decisions of the span in progress: its end
// and length, the energy expected over it, and whether it spoils the span's
// measurement or had the load held back.
type Interval struct {
	End       time.Time     `json:"end"`
	For       time.Duration `json:"for"`
	Wh        float64       `json:"wh,omitempty"`
	Discarded bool          `json:"discarded,omitempty"`
	Below     bool          `json:"below,omitempty"`
	Smaller   bool          `json:"smaller,omitempty"`
	Low       bool          `json:"low,omitempty"`
}

// Register is the load's cumulative energy register as a decision finds it:
// its value in watt-hours, when it was received, whether it is a number still
// fresh (a reading at its freshness bound is not), and that bound.
type Register struct {
	Wh     float64
	At     time.Time
	Fresh  bool
	MaxAge time.Duration
}

// Rate is the rate, in watts of energy delivered, the load is predicted to
// need: the mean of its latest configured number of runs once it has
// completed that many, and until then the cautious default
// (REQ-TIME-TO-TARGET-001.C1, .C2). learned says which.
func (l Learner) Rate(cfg Config) (w float64, learned bool) {
	if cfg.Runs > 0 && len(l.Samples) >= cfg.Runs {
		s := l.Samples[len(l.Samples)-cfg.Runs:]
		sum := 0.0
		for _, x := range s {
			sum += x
		}
		return sum / float64(len(s)), true
	}
	return cfg.DefaultRateW, false
}

// pace is the rate the run in progress has delivered at between register
// movements, once it has counted the configured minimum run.
func (l Learner) pace(cfg Config) (float64, bool) {
	if !l.InRun || l.MovedFor <= 0 || l.RunFor < cfg.MinRun {
		return 0, false
	}
	return l.MovedWh / l.MovedFor.Hours(), true
}

// overdue is the most the run in progress can have delivered at, once the
// energy expected since the register last moved exceeds its step: the expected
// rate scaled by the energy measured plus one step over the energy expected over
// the same time, so it falls gradually and is never above the expected rate
// (REQ-LATEST-START-001.C4). A register that should have moved exactly its step
// is not overdue, and with no step seen none is.
func (l Learner) overdue(cfg Config) (float64, bool) {
	if !l.InRun || l.StepWh <= 0 || !(l.UnmovedWh > l.StepWh*(1+1e-9)) {
		return 0, false
	}
	r, _ := l.Rate(cfg)
	return r * math.Min(1, (l.OverWh+l.StepWh)/(l.OverExpectedWh+l.UnmovedWh)), true
}

// shown is the expected rate, or the measured pace of the run in progress
// where that is slower: the prediction with no account of an overdue register.
func (l Learner) shown(cfg Config) float64 {
	r, _ := l.Rate(cfg)
	if p, ok := l.pace(cfg); ok && p < r {
		r = p
	}
	return r
}

// Sent is what was sent to the load for the time since the last decision: W is
// the level its driver accepted, in watts as it was converted, and CmdW, MostW
// and StepW are the command of the decision that sent it, the most the load
// could then be commanded to and the step it was commanded in, all in watts
// reckoned as that command was. HeadroomOnly is whether the command came down
// from within a step of the most by the underdraw headroom alone, and IdleW the
// draw at or below which the load is not drawing.
type Sent struct {
	W, CmdW, MostW, StepW float64
	HeadroomOnly          bool
	IdleW                 float64
	// HeldW is the level a site limit held the load at, zero where none did:
	// an import cap or the site's hard limit, or the underdraw headroom after
	// one of them.
	HeldW float64
}

// Effective is the rate the next prediction uses: the load's rate, or slower
// where the register shows the run in progress is, so progress slower than
// predicted moves the latest start earlier (REQ-LATEST-START-001.C2, .C4).
func (l Learner) Effective(cfg Config) float64 {
	r := l.shown(cfg)
	if p, ok := l.overdue(cfg); ok && p < r {
		r = p
	}
	return r
}

// remembered is rate, or the rate of the latest completed run that counted
// where that is slower: what only the latest start, and the urgency judged from
// it, allow for. A slower run is believed at once there, a faster one only
// through [Learner.Rate] (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
func (l Learner) remembered(rate float64) float64 {
	if n := len(l.Samples); n > 0 {
		rate = math.Min(rate, l.Samples[n-1])
	}
	return rate
}

// Observe brings the learner up to date at now, on the load's cumulative
// energy register, its measured draw in watts (drawFresh false when stale), what
// was sent to it for the time since the last decision, and
// whether it ran. A gap longer than maxGap ends the run, so time the system was
// not deciding is never counted as the load's.
func (l *Learner) Observe(cfg Config, now time.Time, reg Register, drawW float64, sent Sent, drawFresh, ran bool, maxGap time.Duration) {
	var dt time.Duration
	gap := false
	if !l.LastAt.IsZero() {
		if d := now.Sub(l.LastAt); d > maxGap {
			gap = true
		} else if d > 0 {
			dt = d
		}
	}
	if gap || !(ran && drawFresh) {
		l.endRun(cfg)
	}
	if ran && drawFresh {
		wasRunning := l.InRun
		l.InRun = true
		if dt > 0 {
			l.count(cfg, now, dt, drawW, sent, wasRunning)
		}
	}
	l.register(cfg, now, reg)
	l.prune(now, reg.MaxAge)
	l.LastAt = now
}

// count takes the interval of dt ending at now. It accrues what the load was
// sent, never above its expected rate, unless it drew below that level: the
// configured tolerance is the measured draw's alone. A load offered its most is
// one commanded less than a step short of it, or brought down from there by the
// underdraw headroom alone; drawing below what was sent, it is Low, accrues
// nothing and is still a run's time, unless it is not drawing. Anything else
// drawing below the level spoils the span. The load was held back where it was
// sent nothing, or offered less than its most and below its expected rate; only
// other time counts towards a run. The step is allowed for against the most
// alone: allowed against the rate, each held run would teach a lower one. The
// command answers whether the system left a whole step unused, the level sent
// what the register could show. The interval a run starts in accrues nothing:
// no reading of the run is before it.
func (l *Learner) count(cfg Config, now time.Time, dt time.Duration, drawW float64, sent Sent, wasRunning bool) {
	expected, _ := l.Rate(cfg)
	level := math.Max(0, math.Min(sent.W, expected))
	most := sent.HeadroomOnly || sent.CmdW+sent.StepW > sent.MostW*(1+1e-9)
	held := sent.W <= 0 || !most && sent.CmdW < expected*(1-1e-9)
	below := drawW < level*(1-cfg.Tolerance)
	iv := Interval{End: now, For: dt}
	switch {
	case below && most && !held && drawW > sent.IdleW:
		iv.Low = true
		l.RunFor += dt
		l.Low.RunFor += dt
	case below:
		iv.Discarded = true
	case held:
		iv.Wh, iv.Below = level*dt.Hours(), true
	case most:
		iv.Wh = level * dt.Hours()
		l.RunFor += dt
		l.FullFor += dt
	default:
		iv.Wh, iv.Smaller = level*dt.Hours(), true
		l.RunFor += dt
		l.Smaller.RunFor += dt
	}
	if !wasRunning {
		return
	}
	// Offered the level a site limit held it at, or else its most: an interval
	// with neither, or with the load not drawing, leaves the span out.
	offerW := sent.HeldW
	if offerW <= 0 && most && sent.W > 0 {
		offerW = sent.MostW
	}
	if offerW > 0 && drawW > sent.IdleW {
		l.Held.SpanFor += dt
		l.Held.SpanWh += offerW * dt.Hours()
	}
	l.SpanFor += dt
	l.SpanWh += iv.Wh
	l.Discarded = l.Discarded || iv.Discarded
	l.Below = l.Below || iv.Below
	l.SpanSmaller = l.SpanSmaller || iv.Smaller
	l.SpanLow = l.SpanLow || iv.Low
	l.Recent = append(l.Recent[:len(l.Recent):len(l.Recent)], iv)
}

// since is what has been counted after at: the share of each interval that
// falls after it.
func (l Learner) since(at time.Time) Interval {
	var t Interval
	for _, iv := range l.Recent {
		after := min(iv.End.Sub(at), iv.For)
		if after <= 0 {
			continue
		}
		t.For += after
		t.Wh += iv.Wh * float64(after) / float64(iv.For)
		t.Discarded = t.Discarded || iv.Discarded
		t.Below = t.Below || iv.Below
		t.Smaller = t.Smaller || iv.Smaller
		t.Low = t.Low || iv.Low
	}
	return t
}

// prune drops the intervals no later reading can have been received inside:
// those before the latest reading taken, and those older than a fresh reading
// can be.
func (l *Learner) prune(now time.Time, maxAge time.Duration) {
	i := 0
	for ; i < len(l.Recent); i++ {
		end := l.Recent[i].End
		if end.After(l.RegAt) && (maxAge <= 0 || now.Sub(end) < maxAge) {
			break
		}
	}
	l.Recent = l.Recent[i:]
}

// register takes the decision's register reading. Only a fresh reading newly
// received says anything, and it speaks of the time up to its receipt, not up to
// the decision. Against an earlier reading of the same run, a movement closes
// the span since the one before and begins the next, and no movement is
// evidence the register is behind; the run's first reading is only what the
// later ones are compared with, since the register may have moved at any time
// before it. A span with Low time gives pace and a sample but accrues nothing to
// the overdue totals, having expected no energy over that time.
func (l *Learner) register(cfg Config, now time.Time, reg Register) {
	if !reg.Fresh || l.HaveWh && reg.At.Equal(l.RegAt) {
		return
	}
	tail := l.since(reg.At)
	var gap time.Duration
	if l.HaveWh {
		gap = reg.At.Sub(l.RegAt)
	}
	next := func(anchored bool) {
		l.SpanFor, l.SpanWh, l.Discarded, l.Below = tail.For, tail.Wh, tail.Discarded, tail.Below
		l.SpanSmaller, l.SpanLow = tail.Smaller, tail.Low
		l.Anchored, l.UnmovedWh, l.AnchorGap = anchored, 0, gap
	}
	// What the run delivered is the whole rise of the register, measured or not.
	if d := reg.Wh - l.LastWh; l.HaveWh && l.InRun && d > 0 {
		l.Held.RunWh += d
	}
	switch d := reg.Wh - l.LastWh; {
	case !l.HaveWh || !l.RunRead || d < 0: // a first reading, or a restarted register
		next(false)
		l.LastKind = ""
	case d > 0:
		l.StepWh = max(l.StepWh, d)
		took, expected := l.SpanFor-tail.For, l.SpanWh-tail.Wh
		// Offered for all of the span but what falls after the reading.
		offered := l.Anchored && took > 0 && l.Held.SpanFor >= l.SpanFor
		if offered {
			l.Held.add(cfg, OfferedSpan{For: took, DeliveredWh: d, Unsure: l.stretchDelay(cfg, true),
				AllowedWh: l.Held.SpanWh * float64(took) / float64(l.Held.SpanFor)})
		}
		l.Held.SpanFor, l.Held.SpanWh, l.Held.Open = 0, 0, offered
		measured := l.Anchored && !l.Discarded && took > 0 && (expected > 0 || l.SpanLow)
		if measured && !l.SpanLow {
			l.CountedWh, l.CountedExpectedWh, l.CountedAt = d, expected, now
			l.OverWh += d
			l.OverExpectedWh += expected
		}
		if measured && !l.Below {
			l.MovedWh += d
			l.MovedFor += took
			l.sample(cfg, d, took)
		} else {
			l.LastKind = ""
		}
		next(true)
	default:
		l.UnmovedWh = math.Max(0, l.SpanWh-tail.Wh)
	}
	l.LastWh, l.HaveWh, l.RegAt, l.RunRead = reg.Wh, true, reg.At, l.InRun
}

// sample adds a measured span to its kind. A span mixing kinds takes the one
// that can do least harm: any smaller offer in it makes it Smaller, which never
// lowers the rate, and otherwise any Low time makes it Low. Each unbroken
// stretch of a kind adds the reading delay before it to the kind's timing
// uncertainty: the gap between register readings, which for Full and Low is at
// most a quarter of the time one step takes at the expected rate.
func (l *Learner) sample(cfg Config, wh float64, took time.Duration) {
	kind := spanFull
	switch {
	case l.SpanSmaller:
		kind = spanSmaller
	case l.SpanLow:
		kind = spanLow
	}
	var delay time.Duration
	if kind != l.LastKind {
		delay = l.stretchDelay(cfg, kind != spanSmaller)
	}
	l.LastKind = kind
	l.SampleWh += wh
	l.SampleFor += took
	switch kind {
	case spanFull:
		l.FullUnsure += delay
	case spanSmaller:
		l.Smaller.Wh, l.Smaller.For, l.Smaller.Unsure = l.Smaller.Wh+wh, l.Smaller.For+took, l.Smaller.Unsure+delay
	case spanLow:
		l.Low.Wh, l.Low.For, l.Low.Unsure = l.Low.Wh+wh, l.Low.For+took, l.Low.Unsure+delay
	}
}

// stretchDelay is the timing uncertainty an unbroken stretch of measured spans
// adds: the gap between register readings before it, bounded to a quarter of
// the time one step takes at the expected rate where bounded.
func (l Learner) stretchDelay(cfg Config, bounded bool) time.Duration {
	delay := l.AnchorGap
	if expected, _ := l.Rate(cfg); bounded && l.StepWh > 0 && expected > 0 {
		delay = min(delay, timeAt(l.StepWh, expected, expected)/4)
	}
	return delay
}

// teaches is the rate the run in progress teaches, that of the first of its
// Full, Smaller and Low spans that lasted the minimum run and whose timing
// uncertainty is within the tolerance of the time measured. Smaller spans may
// only raise the rate, so where they come first and are slower than expected the
// run teaches nothing.
func (l Learner) teaches(cfg Config) (float64, bool) {
	full := Tally{RunFor: l.FullFor, Wh: l.SampleWh - l.Smaller.Wh - l.Low.Wh,
		For: l.SampleFor - l.Smaller.For - l.Low.For, Unsure: l.FullUnsure}
	for i, t := range []Tally{full, l.Smaller, l.Low} {
		if t.RunFor < cfg.MinRun || t.For <= 0 || t.Wh <= 0 ||
			float64(t.Unsure) > cfg.Tolerance*float64(t.For)*(1+1e-9) {
			continue
		}
		rate := t.Wh / t.For.Hours()
		if expected, _ := l.Rate(cfg); i == 1 && rate < expected*(1-1e-9) {
			return 0, false
		}
		return rate, true
	}
	return 0, false
}

// RestartTotals starts the run's measurement again, after a first look that
// did not show the load on track: its pace and overdue totals, and the sample
// it would teach. The low span before may only be the register's, so it neither
// slows the load afterwards nor is remembered however the run then ends, by
// downtime, silence or a stop (REQ-LATE-DEADLINE-001.C3,
// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD). The minimum run already counted stands.
func (l *Learner) RestartTotals() {
	l.MovedWh, l.MovedFor, l.OverWh, l.OverExpectedWh = 0, 0, 0, 0
	l.SampleWh, l.SampleFor, l.FullUnsure, l.LastKind = 0, 0, 0, ""
	l.Smaller = Tally{RunFor: l.Smaller.RunFor}
	l.Low = Tally{RunFor: l.Low.RunFor}
	l.Held = HeldRun{SpanFor: l.Held.SpanFor, SpanWh: l.Held.SpanWh, RunWh: l.Held.RunWh}
}

// endRun completes the run in progress, keeping the rate it teaches, if any.
// The learned step is kept.
func (l *Learner) endRun(cfg Config) {
	l.keepRun(cfg)
	if rate, ok := l.teaches(cfg); l.InRun && ok {
		l.Samples = append(l.Samples, rate)
		keep := max(cfg.Runs, 1)
		if len(l.Samples) > keep {
			l.Samples = append([]float64(nil), l.Samples[len(l.Samples)-keep:]...)
		}
	}
	l.Held = HeldRun{}
	l.RestartTotals()
	l.InRun, l.RunFor = false, 0
	l.FullFor, l.Smaller, l.Low = 0, Tally{}, Tally{}
	l.AnchorGap, l.SpanSmaller, l.SpanLow = 0, false, false
	l.SpanFor, l.SpanWh, l.UnmovedWh, l.Recent = 0, 0, 0, nil
	l.Anchored, l.Discarded, l.Below, l.RunRead = false, false, false, false
}

// measured is what the run in progress has delivered, where it has measured
// long and surely enough to say.
func (l *Learner) measured(cfg Config) (Measured, bool) {
	h := l.Held
	// A run too short, or too uncertain in its timing to teach, says nothing.
	if !measurable(cfg, h.For, h.Unsure, h.AllowedWh) {
		return Measured{}, false
	}
	// The figures cover the whole run's energy only where the measured spans
	// are nearly all of it, and otherwise theirs alone.
	covered := h.RunWh
	if h.DeliveredWh < (1-cfg.Tolerance)*h.RunWh {
		covered = h.DeliveredWh
	}
	m := Measured{Share: math.Min(h.DeliveredWh/h.AllowedWh, 1), W: h.DeliveredWh / h.For.Hours(), Wh: covered,
		OfferW: h.AllowedWh / h.For.Hours(), At: l.LastAt}
	m.LowShare, m.LowW = m.Share, m.W
	if h.StretchW > 0 {
		m.LowShare, m.LowW = math.Min(m.Share, h.StretchShare), math.Min(m.W, h.StretchW)
	}
	return m, true
}

// keepRun keeps the ending run's measurement. Where a late finish is
// remembered, a later run that delivered at least as much energy as any since
// it is kept beside it (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
func (l *Learner) keepRun(cfg Config) {
	m, ok := l.measured(cfg)
	if !ok {
		return
	}
	l.LastRun = m
	if l.HeldShare > 0 && !l.Held.Late && m.Wh >= l.LaterRun.Wh*(1-1e-9) {
		l.LaterRun = m
	}
}

// late remembers, for an occurrence begun at since whose deadline passed with
// its target short, what its latest measured run delivered: the run in
// progress so far, or else the last one seen after the occurrence began. With
// neither, what was remembered stays; a new late finish replaces both it and
// the later run (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
func (l *Learner) late(cfg Config, since time.Time) {
	m, ok := l.measured(cfg)
	if ok {
		l.Held.Late = true
	} else {
		m, ok = l.LastRun, l.LastRun.At.After(since)
	}
	if ok {
		l.HeldShare, l.HeldCeilingW, l.LaterRun = m.LowShare, m.LowW, Measured{}
	}
}

// TimeToTarget is how long the load is predicted to need to deliver
// remainingWh at the draw it can achieve within its hard limits and any
// import cap (REQ-TIME-TO-TARGET-001, REQ-LATEST-START-001.C3): the rate it
// is predicted to deliver at, never above the draw it can achieve.
func (l Learner) TimeToTarget(cfg Config, remainingWh, achievableW float64) time.Duration {
	return timeAt(remainingWh, l.Effective(cfg), achievableW)
}

// timeAt is the time to deliver remainingWh at rateW, never above achievableW.
func timeAt(remainingWh, rateW, achievableW float64) time.Duration {
	if remainingWh <= 0 {
		return 0
	}
	rate := math.Min(rateW, achievableW)
	if !(rate > 0) {
		return Forever
	}
	d := remainingWh / rate * float64(time.Hour)
	if d >= float64(Forever) {
		return Forever
	}
	return time.Duration(d)
}

// LatestStart is the latest moment the demand may start from, as the load's
// own controller reckons it: the deadline less the time to target, less the
// remaining declared minimum off time that can delay the start, and less the
// margin (DEF-LATEST-START, REQ-LATEST-START-001.C3).
func LatestStart(deadline time.Time, ttt, offLeft, margin time.Duration) time.Time {
	return deadline.Add(-ttt - max(offLeft, 0) - margin)
}

// Demand is one deadline demand's occurrence at a decision, as the standing
// demands and the one-off request say it.
type Demand struct {
	// Key identifies the demand within the load.
	Key string
	// Start is when the occurrence began (the window's start, or for a
	// one-off target when it was set); a new Start is a new occurrence.
	Start time.Time
	// Deadline is when the target is to be reached by.
	Deadline time.Time
	// TargetWh and DeliveredWh are the energy that reaches the target and the
	// energy delivered toward it in the occurrence.
	TargetWh, DeliveredWh float64
}

// Facts are what the load is at the decision.
type Facts struct {
	Now time.Time
	// AchievableW is the most the load can draw within its hard limits and any
	// import cap value; OffLeft the remaining declared minimum off time that
	// can delay a start.
	AchievableW float64
	OffLeft     time.Duration
	// StartW is the level a latest start assumes the load can be given in the
	// room the site's limits leave it, and MostW the most the load may be
	// commanded to; zero StartW for AchievableW. Lead, where set, is how much
	// earlier than that the start for a deadline is due, to leave time for
	// other loads' deadlines that do not fit beside it
	// (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD, REQ-LATEST-START-001.C3). The
	// verdict and the times shown read AchievableW alone.
	StartW, MostW float64
	Lead          func(deadline time.Time, run time.Duration) time.Duration
	// Leads, where set, gives a book's step each demand's Lead by its key.
	Leads func(key string) func(time.Time, time.Duration) time.Duration
	// TakenWh is the energy the occurrence being planned already has.
	TakenWh float64
	// DrawW is the load's measured draw, valid when DrawFresh.
	DrawW     float64
	DrawFresh bool
	// Binding is the binding constraint of the load's latest decision, the one
	// in force since the last step, and Words says a binding in plain words.
	Binding string
	Words   func(binding string) string
	// Zone is the site's zone, for the times in plain words.
	Zone *time.Location
	// MaxGap is the longest time one step is counted for.
	MaxGap time.Duration
	// Stopped is whether a stop the household requested holds the load off
	// at the decision, read from the requests in force, never inferred from
	// the decision's reason (DEC-STOPPED-OCCURRENCE-IS-NOT-A-MISS).
	Stopped bool
}

// Plan is what the model says of one occurrence at a decision.
type Plan struct {
	// Urgent is whether the demand is urgent: from its latest start until its
	// target is reached or it ends, deadline passed or not
	// (REQ-LATE-DEADLINE-001).
	Urgent bool
	// ByOverdue is whether it was made urgent only by an overdue register and
	// is not yet judged; LookedAt the movement that got its first look, zero
	// before one (REQ-LATE-DEADLINE-001.C3).
	ByOverdue bool
	LookedAt  time.Time
	// Dropped is whether this step dropped that urgency, and LookFailed whether
	// this step's first look did not show the load on track.
	Dropped, LookFailed bool
	// LatestStart is the latest start, moving only while the demand is not
	// yet urgent; UrgentAt is when it became urgent.
	LatestStart time.Time
	UrgentAt    time.Time
	// Deadline is the occurrence's deadline and Passed whether it has passed.
	Deadline time.Time
	Passed   bool
	// TimeToTarget is the predicted time to the target from now.
	TimeToTarget time.Duration
	// RunTime is how long the run the latest start leaves time for takes: at
	// the rate and the level that start assumes.
	RunTime time.Duration
}

// Occurrence is one deadline occurrence not yet ended, or ended and awaiting
// the end of its window.
type Occurrence struct {
	Start    time.Time `json:"start"`
	Deadline time.Time `json:"deadline"`
	TargetWh float64   `json:"target_wh"`
	// Urgent, UrgentAt and LatestStart are the occurrence's state.
	Urgent      bool      `json:"urgent,omitempty"`
	UrgentAt    time.Time `json:"urgent_at,omitzero"`
	LatestStart time.Time `json:"latest_start,omitzero"`
	// ByOverdue marks urgency raised only by an overdue register, and LookedAt
	// the movement that got its first look. Both are optional, so urgency saved
	// without the mark holds.
	ByOverdue bool      `json:"by_overdue,omitempty"`
	LookedAt  time.Time `json:"looked_at,omitzero"`
	// Judged is whether the deadline has been judged, Missed its verdict, and
	// ShortfallWh how far short the target was at the deadline.
	Judged      bool    `json:"judged,omitempty"`
	Missed      bool    `json:"missed,omitempty"`
	ShortfallWh float64 `json:"shortfall_wh,omitempty"`
	// Stopped is the verdict of a deadline judged while the household's stop
	// held the load, which is neither met nor missed; StoppedAt is when the
	// stop in force now first held it and StopShortfallWh the shortfall then,
	// kept because a stop lasting until the session ends has left the requests
	// by the decision in which the occurrence ends. Both are optional, so a
	// record kept before they existed still reads unchanged.
	Stopped         bool      `json:"stopped,omitempty"`
	StoppedAt       time.Time `json:"stopped_at,omitzero"`
	StopShortfallWh float64   `json:"stop_shortfall_wh,omitempty"`
	// Held is, by binding, how long the load was below the draw it needed
	// after the latest start.
	Held        map[string]time.Duration `json:"held,omitempty"`
	LastBinding string                   `json:"last_binding,omitempty"`
	// RemainingWh is what remained at the last step; LastAt the last step.
	RemainingWh float64   `json:"remaining_wh,omitempty"`
	LastAt      time.Time `json:"last_at,omitzero"`
	// Done is whether the target was reached and the record written; the
	// occurrence is dropped once its window ends.
	Done bool `json:"done,omitempty"`
	// MissDeclared is whether the occurrence's deadline has been declared
	// missed before it passed: once declared it stands until a known
	// prediction says the target will be met, so it outlives a pause in the
	// draw and a restart (DEC-DEADLINE-MISS-DECLARED-ONLY-WHEN-DETERMINED).
	// Optional, so a record kept before it existed still reads unchanged.
	MissDeclared bool `json:"miss_declared,omitempty"`
}

// Record is the outcome of one deadline occurrence that ended, in plain words
// and in figures (REQ-DEADLINE-OUTCOME-001).
type Record struct {
	// Name is the demand and Start the occurrence it is of.
	Name  string    `json:"name"`
	Start time.Time `json:"start"`
	// Deadline is when the target was to be reached by.
	Deadline time.Time `json:"deadline"`
	// Met is whether the target was reached by the deadline, a target reached
	// in the step the deadline fell in counting as reached by it.
	Met bool `json:"met"`
	// Stopped is whether the household's stop ended the occurrence early: it
	// is then neither met nor missed, StoppedAt says when the stop took hold,
	// ShortfallWh is the shortfall then and no Cause is named
	// (REQ-DEADLINE-OUTCOME-001.C1).
	Stopped   bool      `json:"stopped,omitempty"`
	StoppedAt time.Time `json:"stopped_at,omitzero"`
	// ReachedAt is when the target was reached, zero if it never was;
	// ShortfallWh how far short it fell at the deadline of a miss.
	ReachedAt   time.Time `json:"reached_at,omitzero"`
	ShortfallWh float64   `json:"shortfall_wh,omitempty"`
	// Cause is the binding constraint that held the load below the draw it
	// needed for the longest time after the latest start, for a miss, and
	// CauseWords the same in plain words.
	Cause      string `json:"cause,omitempty"`
	CauseWords string `json:"cause_words,omitempty"`
	// UrgentAt is when the demand became urgent, zero if it never did.
	UrgentAt time.Time `json:"urgent_at,omitzero"`
	// EndedAt is when the record closed and EndedBy what ended the occurrence,
	// in plain words.
	EndedAt time.Time `json:"ended_at"`
	EndedBy string    `json:"ended_by"`
	// Words is the whole outcome in plain words.
	Words string `json:"words"`
}

// Book is one load's deadline occurrences: those pending and the records of
// those that ended, newest last. It is plain data and survives a restart
// (REQ-DEADLINE-OUTCOME-001, DEC-STATE-IN-ONE-ATOMIC-FILE).
type Book struct {
	Pending map[string]*Occurrence `json:"pending,omitempty"`
	Records []Record               `json:"records,omitempty"`
}

// Step brings the book up to date at the decision, for the deadline demands
// the standing demands and the one-off request give now, and says each one's
// plan. A demand that is no longer given ends: its record closes. The load's
// learner l gives the predicted rate, and is told of a deadline missed.
func (b *Book) Step(cfg Config, l *Learner, f Facts, ds []Demand) map[string]Plan {
	if b.Pending == nil {
		b.Pending = map[string]*Occurrence{}
	}
	plans := map[string]Plan{}
	live := map[string]bool{}
	for _, d := range ds {
		live[d.Key] = true
	}
	for _, k := range b.keys() {
		if p := b.Pending[k]; !live[k] || !p.Start.Equal(startOf(ds, k)) {
			b.end(cfg, l, f, k, p, "its window or session ended, or the demand was withdrawn")
		}
	}
	for _, d := range ds {
		p := b.Pending[d.Key]
		if p == nil {
			p = &Occurrence{Start: d.Start, LastAt: f.Now}
			b.Pending[d.Key] = p
		}
		if p.Done {
			continue
		}
		p.Deadline, p.TargetWh = d.Deadline, d.TargetWh
		remaining := math.Max(d.TargetWh-d.DeliveredWh, 0)
		reached := d.DeliveredWh >= d.TargetWh
		b.hold(p, d, remaining, f)
		b.noteStop(p, f, remaining, reached)
		p.LastBinding, p.RemainingWh, p.LastAt = f.Binding, remaining, f.Now
		if !p.Judged && !f.Now.Before(p.Deadline) {
			// The deadline is judged at the first step at or after it, a target
			// reached in that same step counting as met.
			p.Judged = true
			switch {
			case reached:
			case f.Stopped:
				p.Stopped = true
			default:
				missed(cfg, l, f, p, remaining)
			}
		}
		if reached {
			b.close(cfg, f, d.Key, p, f.Now, "its target was reached")
			p.Done = true
			continue
		}
		f.TakenWh = d.DeliveredWh
		if f.Leads != nil {
			f.Lead = f.Leads(d.Key)
		}
		pl := PlanDemand(cfg, *l, f, p.Deadline, remaining, p.Standing(), nil).Plan
		if pl.Dropped {
			p.Held = nil // nothing before a dropped urgency counts against a miss
		}
		p.Urgent, p.UrgentAt, p.LatestStart = pl.Urgent, pl.UrgentAt, pl.LatestStart
		p.ByOverdue, p.LookedAt = pl.ByOverdue, pl.LookedAt
		plans[d.Key] = pl
	}
	return plans
}

// noteStop keeps what the household's stop means for the occurrence. The
// shortfall is taken once, at the first decision the stop is in force, and
// rounded to the unit the view uses. A stop withdrawn before the deadline
// leaves the ordinary judgement at the deadline; one withdrawn after a deadline
// judged as stopped, with the target still short, leaves a miss, since the load
// is then past its deadline and nothing holds it off.
func (b *Book) noteStop(p *Occurrence, f Facts, remaining float64, reached bool) {
	switch {
	case f.Stopped && p.StoppedAt.IsZero():
		p.StoppedAt, p.StopShortfallWh = f.Now, shortfallUnit(remaining)
	case !f.Stopped && !p.StoppedAt.IsZero():
		short := p.StopShortfallWh
		p.StoppedAt, p.StopShortfallWh = time.Time{}, 0
		if p.Stopped {
			// Not a stopped record any more: past its deadline the occurrence
			// is a miss, a target reached after it included, as for one never stopped.
			if !reached {
				short = remaining
			}
			p.Stopped, p.Missed, p.ShortfallWh = false, true, short
		}
	}
}

// shortfallUnit rounds a shortfall to the unit the home-automation view shows
// it in: one decimal of a kilowatt-hour.
func shortfallUnit(wh float64) float64 { return math.Round(wh/100) * 100 }

// Standing is what an occurrence already holds of its urgency: once urgent it
// stays so, with the latest start it became urgent at
// (DEC-MISSED-DEADLINE-STAYS-URGENT), unless only an overdue register raised
// it (REQ-LATE-DEADLINE-001.C3).
type Standing struct {
	Urgent      bool
	UrgentAt    time.Time
	LatestStart time.Time
	ByOverdue   bool
	LookedAt    time.Time
}

// Standing is the occurrence's urgency as the planning step takes it.
func (p *Occurrence) Standing() Standing {
	return Standing{Urgent: p.Urgent, UrgentAt: p.UrgentAt, LatestStart: p.LatestStart,
		ByOverdue: p.ByOverdue, LookedAt: p.LookedAt}
}

// Judged is a deadline demand's plan with the time its target is expected to
// be reached and whether that is by its deadline.
type Judged struct {
	Plan Plan
	// Expected is when the target is expected to be reached: the decision's
	// time and the time to target on from it, zero where the load can deliver
	// nothing.
	Expected time.Time
	// Met is whether the target is expected by the deadline: the expected
	// time is not after it. It follows expected completion alone.
	Met bool
}

// offerSlack is how far below a run's mean offer a room still counts as the
// one it measured: the rounding of levels and of the spans' times.
const offerSlack = 0.01

// PlanDemand is the one planning step of a deadline demand: from the energy
// still to deliver, the load's learned rate, the draw it can achieve and the
// declared minimum off time still to pass, its time to target, its latest start
// and whether it is urgent, which once it is it stays (REQ-LATEST-START-001,
// DEC-MISSED-DEADLINE-STAYS-URGENT). The one exception: urgency raised only by
// an overdue register is judged, before the deadline, on the first register
// movement counted whole after the raise, and drops if the latest start at the
// rate that movement shows is still ahead; if not, the next such movement
// decides on its own span, and there is no third look. Every such raise is
// judged afresh (REQ-LATE-DEADLINE-001.C3).
//
// The latest start, and the urgency judged from it, also allow for the latest
// counted run where that was slower; the time to target, the expected time and
// whether it is met do not (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD). It is pure: it reads the learner and the
// prior standing and writes nothing, so the decision step and a look at what
// would happen share it (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
//
// surplusW is the expected surplus, nil where unknown, which it is today. A
// deadline demand is judged at its achievable draw whatever the surplus, so it
// does not yet move the verdict; the input is the seam a forecast later
// supplies.
func PlanDemand(cfg Config, l Learner, f Facts, deadline time.Time, remainingWh float64, prior Standing, surplusW *float64) Judged {
	_ = surplusW
	room := f.AchievableW
	if f.StartW > 0 {
		room = f.StartW
	}
	// latestAt is the latest start at the rate given, and no faster than what
	// is remembered of a late finish: the share of the room and the power, or
	// those of a later run that delivered at least what is still to deliver, in
	// no more room than it was offered: in less, a load that slows after a time
	// would have taken less of the energy before it slowed.
	// The share is taken off the room, never off a rate the load has already
	// been learned to stay under.
	share, ceilingW := l.HeldShare, l.HeldCeilingW
	if remainingWh <= l.LaterRun.Wh*(1+1e-9) && room >= l.LaterRun.OfferW*(1-offerSlack) && f.TakenWh <= 0 {
		share, ceilingW = l.LaterRun.Share, l.LaterRun.W
	}
	runAt := func(rate float64) time.Duration {
		if share > 0 {
			rate = math.Min(rate, room*share)
		}
		if ceilingW > 0 {
			rate = math.Min(rate, ceilingW)
		}
		return timeAt(remainingWh, rate, room)
	}
	latestAt := func(rate float64) time.Time {
		run := runAt(rate)
		latest := LatestStart(deadline, run, f.OffLeft, cfg.Margin)
		if f.Lead != nil {
			latest = latest.Add(-f.Lead(deadline, run))
		}
		return latest
	}
	ttt := l.TimeToTarget(cfg, remainingWh, f.AchievableW)
	st := prior
	dropped, lookFailed := false, false
	if st.Urgent && st.ByOverdue && f.Now.Before(deadline) && l.CountedExpectedWh > 0 &&
		l.CountedAt.After(st.UrgentAt) && l.CountedAt.After(st.LookedAt) {
		r, _ := l.Rate(cfg)
		// No faster than the latest run, or the urgency the look drops would
		// be raised again at once.
		rate := l.remembered(math.Min(r, room) * math.Min(1, l.CountedWh/l.CountedExpectedWh))
		switch latest := latestAt(rate); {
		case f.Now.Before(latest):
			st, dropped = Standing{}, true
		case st.LookedAt.IsZero():
			st.LookedAt, lookFailed = l.CountedAt, true
		default:
			st.ByOverdue, st.LookedAt = false, time.Time{}
		}
	}
	if !st.Urgent {
		startFrom := func(rate float64) time.Time {
			return latestAt(l.remembered(rate))
		}
		st.LatestStart = startFrom(l.Effective(cfg))
		if !f.Now.Before(st.LatestStart) {
			st.Urgent, st.UrgentAt = true, f.Now
			// Only an overdue register's share of the raise is judged again:
			// what the remembered run raised stays.
			st.ByOverdue, st.LookedAt = f.Now.Before(startFrom(l.shown(cfg))), time.Time{}
		}
	}
	j := Judged{Plan: Plan{Urgent: st.Urgent, LatestStart: st.LatestStart, UrgentAt: st.UrgentAt, Deadline: deadline,
		ByOverdue: st.ByOverdue, LookedAt: st.LookedAt, Dropped: dropped, LookFailed: lookFailed,
		Passed: !f.Now.Before(deadline), TimeToTarget: ttt, RunTime: runAt(l.remembered(l.Effective(cfg)))}}
	if ttt < Forever {
		j.Expected = f.Now.Add(ttt)
		j.Met = !j.Expected.After(deadline)
	}
	return j
}

// Answer is what is determined of whether a deadline demand will meet its
// deadline (DEC-DEADLINE-MISS-DECLARED-ONLY-WHEN-DETERMINED).
type Answer int

const (
	// AnswerMet: the prediction in force, cautious or known, is not after the deadline.
	AnswerMet Answer = iota + 1
	// AnswerMissed: a known prediction is after the deadline, or the target
	// cannot be reached by it even at the most the load can draw.
	AnswerMissed
	// AnswerNotYetKnown: only the cautious default puts the finish after the
	// deadline and the full achievable draw would meet it.
	AnswerNotYetKnown
)

// Determined is the answer for one deadline demand and the time its target is
// expected, zero while the finish is not yet known or the load can deliver
// nothing.
type Determined struct {
	Answer   Answer
	Expected time.Time
	// Known is whether the prediction is known: the load has run the
	// configured number of times, or is drawing and making progress.
	Known bool
}

// Determine is the one three-way judgement of a deadline demand, read by the
// alert, the load's published expectation, today's plan and the previews
// (DEC-DEADLINE-MISS-DECLARED-ONLY-WHEN-DETERMINED). It is pure.
//
// The prediction is known once the learner has its configured number of runs,
// or while the load is drawing and making progress (achievedW, measured). The
// prediction in force is the measured rate when there is one, otherwise the
// learner's, never above achievableW. The deadline is missed when a known
// prediction is after it, or when full draw (achievableW) cannot reach the
// target by it (finishing at the deadline is not a miss); a miss declared
// earlier stands until a known prediction meets the deadline.
func Determine(cfg Config, l Learner, now, by time.Time, remainingWh, achievableW, achievedW float64, measured, declared bool) Determined {
	if remainingWh <= 0 {
		return Determined{Answer: AnswerMet, Expected: now, Known: true}
	}
	_, learned := l.Rate(cfg)
	known := learned || measured
	ttt := l.TimeToTarget(cfg, remainingWh, achievableW)
	if measured {
		ttt = TimeAtRate(remainingWh, achievedW, achievableW, ttt)
	}
	var expected time.Time
	if ttt < Forever {
		expected = now.Add(ttt)
	}
	after := expected.IsZero() || expected.After(by)
	full := Forever
	if achievableW > 0 {
		if d := remainingWh / achievableW * float64(time.Hour); d < float64(Forever) {
			full = time.Duration(d)
		}
	}
	unreachable := full >= Forever || now.Add(full).After(by)
	switch {
	case unreachable:
		return Determined{Answer: AnswerMissed, Expected: expected, Known: known}
	case known && after:
		return Determined{Answer: AnswerMissed, Expected: expected, Known: known}
	case known:
		return Determined{Answer: AnswerMet, Expected: expected, Known: known}
	case declared:
		// A miss declared earlier stands on a guess too: no time is shown
		// that would read as meeting the deadline beside it.
		if !after {
			expected = time.Time{}
		}
		return Determined{Answer: AnswerMissed, Expected: expected}
	case after:
		return Determined{Answer: AnswerNotYetKnown}
	}
	return Determined{Answer: AnswerMet, Expected: expected}
}

// JudgeAtMinimum judges a demand with a target and no deadline at the lowest
// power it is guaranteed, across its window: the time to the target at that
// power from now, and whether the target is expected by the window's end.
func JudgeAtMinimum(cfg Config, l Learner, now, windowEnd time.Time, remainingWh, minW float64) Judged {
	ttt := l.TimeToTarget(cfg, remainingWh, minW)
	j := Judged{Plan: Plan{Deadline: windowEnd, Passed: !now.Before(windowEnd), TimeToTarget: ttt}}
	if ttt < Forever {
		j.Expected = now.Add(ttt)
		j.Met = !j.Expected.After(windowEnd)
	}
	return j
}

func startOf(ds []Demand, key string) time.Time {
	for _, d := range ds {
		if d.Key == key {
			return d.Start
		}
	}
	return time.Time{}
}

func (b *Book) keys() []string {
	ks := make([]string, 0, len(b.Pending))
	for k := range b.Pending {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// hold adds the time since the last step to the binding that held the load
// below the draw it needed, once the demand is urgent.
func (b *Book) hold(p *Occurrence, d Demand, remaining float64, f Facts) {
	if !p.Urgent || p.LastAt.IsZero() || f.Binding == "" {
		return
	}
	dt := f.Now.Sub(p.LastAt)
	if dt <= 0 {
		return
	}
	if f.MaxGap > 0 && dt > f.MaxGap {
		dt = f.MaxGap
	}
	needed := f.AchievableW
	if left := p.Deadline.Sub(f.Now); left > 0 {
		needed = remaining / left.Hours()
	}
	if f.DrawFresh && f.DrawW >= needed {
		return
	}
	if p.Held == nil {
		p.Held = map[string]time.Duration{}
	}
	p.Held[f.Binding] += dt
}

// end closes the occurrence k that is no longer given: judged at its end where
// its deadline was not judged, and dropped. An occurrence already closed is
// only dropped.
func (b *Book) end(cfg Config, l *Learner, f Facts, k string, p *Occurrence, by string) {
	if !p.Done {
		if !p.Judged {
			p.Judged = true
			// A stop in force at the decision the occurrence ends in counts
			// though no earlier decision saw it: the stop itself can end a
			// one-off target, the shortfall then the one at its last step.
			if p.StoppedAt.IsZero() && f.Stopped {
				p.StoppedAt, p.StopShortfallWh = f.Now, shortfallUnit(p.RemainingWh)
			}
			if p.StoppedAt.IsZero() {
				missed(cfg, l, f, p, p.RemainingWh)
			} else {
				p.Stopped = true
			}
		}
		b.close(cfg, f, k, p, time.Time{}, by)
	}
	delete(b.Pending, k)
}

// missed judges the occurrence a miss with no stop in force. Only once its
// deadline has passed does the load remember what it managed: a car unplugged,
// or a demand withdrawn, before it says nothing of the load
// (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
func missed(cfg Config, l *Learner, f Facts, p *Occurrence, shortfallWh float64) {
	p.Missed, p.ShortfallWh = true, shortfallWh
	if !f.Now.Before(p.Deadline) {
		l.late(cfg, p.Start)
	}
}

// close writes the occurrence's record.
func (b *Book) close(cfg Config, f Facts, name string, p *Occurrence, reached time.Time, by string) {
	r := Record{Name: name, Start: p.Start, Deadline: p.Deadline, Met: !p.Missed && !p.Stopped, ReachedAt: reached,
		UrgentAt: p.UrgentAt, EndedAt: f.Now, EndedBy: by}
	if p.Stopped {
		r.Stopped, r.StoppedAt, r.ShortfallWh = true, p.StoppedAt, p.StopShortfallWh
		r.EndedBy = "the household's stop"
	}
	if p.Missed {
		r.ShortfallWh = p.ShortfallWh
		r.Cause = cause(p)
		if r.Cause != "" && f.Words != nil {
			r.CauseWords = f.Words(r.Cause)
		}
	}
	r.Words = words(r, p, f.Zone)
	b.Records = append(b.Records, r)
	n := cfg.MaxRecords
	if n < 1 {
		n = 20
	}
	if len(b.Records) > n {
		b.Records = append([]Record(nil), b.Records[len(b.Records)-n:]...)
	}
}

// cause is the binding that held the load below the draw it needed for the
// longest time after the latest start, the earliest in name order among equals;
// where none did, the binding of the latest decision.
func cause(p *Occurrence) string {
	best, bestFor := "", time.Duration(0)
	names := make([]string, 0, len(p.Held))
	for n := range p.Held {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if p.Held[n] > bestFor {
			best, bestFor = n, p.Held[n]
		}
	}
	if best == "" {
		return p.LastBinding
	}
	return best
}

// words is a deadline's outcome in short sentences of one fact each: the
// outcome first, then the figures, then what ended it and what held it back
// (OBL-USABILITY-001.C1).
func words(r Record, p *Occurrence, zone *time.Location) string {
	if zone == nil {
		zone = time.UTC
	}
	at := func(t time.Time) string { return t.In(zone).Format("15:04 on 2 Jan") }
	switch {
	case r.Stopped:
		return fmt.Sprintf("Stopped. The household stopped it at %s. The %s target was %s short then.", at(r.StoppedAt), plain.Energy(p.TargetWh), plain.Energy(r.ShortfallWh))
	case r.Met && !r.ReachedAt.IsZero():
		return fmt.Sprintf("Met. %s reached at %s. Its deadline was %s.", plain.Energy(p.TargetWh), at(r.ReachedAt), at(r.Deadline))
	case r.Met:
		return fmt.Sprintf("Met. The target was reached by its deadline, %s.", at(r.Deadline))
	}
	out := fmt.Sprintf("Missed. The %s target was %s short at its deadline, %s.", plain.Energy(p.TargetWh), plain.Energy(r.ShortfallWh), at(r.Deadline))
	if !r.ReachedAt.IsZero() {
		out += fmt.Sprintf(" It was reached later, at %s.", at(r.ReachedAt))
	} else {
		out += " " + plain.Sentence(r.EndedBy)
	}
	if r.CauseWords != "" {
		out += " What held it back longest: " + plain.Stop(r.CauseWords)
	}
	return out
}
