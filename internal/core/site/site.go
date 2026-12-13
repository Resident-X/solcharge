// Package site is the bottom layer of the decision core. It judges whether
// each measurement is fresh, tracks the unbroken run of fresh site
// measurements that sustained surplus rests on, and keeps a bounded window of
// surplus samples, each a site measurement net of the controlled load's own
// measured draw, paired so that measurements taken at different moments never
// overstate surplus. Each sample holds the load's draw when the site
// measurement was taken once, as the range every rule reads it from. The
// window holds that range for every fresh site measurement, whatever the run;
// the run decides only which samples count as evidence for a start or rise
// (see [Window.Evidence]). The window answers how long surplus has been
// sustained at a level.
//
// It depends on nothing above it, performs no input or output and reads no
// clock: the current time is always passed in, and it is the same clock that
// stamped each reading's receive time.
package site

import (
	"math"
	"time"
)

// Reading is the latest value received from one measurement source.
type Reading struct {
	Value float64
	// Received is when the reading reached the system, by the clock the
	// decision step is given. Zero means no reading has been received.
	Received time.Time
	// SourceTime is the time the source stamped on the reading. Freshness
	// never reads it, so a source whose clock is wrong is judged exactly like
	// one whose clock is right.
	SourceTime time.Time
	// Replayed is set when the source or the transport marks the reading as
	// buffered, retained or replayed. Such a reading is never fresh.
	Replayed bool
	// SourceAvailable is what the source reports about itself. It never makes
	// a reading fresh: a source that says it is available but sends nothing
	// goes stale like any other.
	SourceAvailable bool
}

// Bounds are one source's freshness bound and plausible range, from the
// installation configuration.
type Bounds struct {
	MaxAge   time.Duration // a reading this old or older is stale
	Min, Max float64       // a value outside [Min, Max] is stale
}

// Fresh reports whether r is a fresh measurement at now. A reading is stale
// when it is missing, replayed, non-numeric, outside the plausible range, or
// received MaxAge or more before now. A reading received after now has not
// been received as of this tick and is not fresh either. Staleness ends at the
// first reading that passes every test.
func (b Bounds) Fresh(r Reading, now time.Time) bool {
	if r.Received.IsZero() || r.Replayed {
		return false
	}
	if math.IsNaN(r.Value) || math.IsInf(r.Value, 0) || r.Value < b.Min || r.Value > b.Max {
		return false
	}
	age := now.Sub(r.Received)
	return age >= 0 && age < b.MaxAge
}

// Config is the site layer's part of the installation configuration.
type Config struct {
	// Grid bounds the site's grid measurement, which every site requires.
	Grid Bounds
	// MaxGap is the longest gap between consecutive fresh site measurements
	// that a run of sustained surplus survives. A run never survives a gap
	// of Grid.MaxAge or longer, whatever MaxGap says: at that age the last
	// measurement is stale.
	MaxGap time.Duration
	// Smooth is the span of the recent mean of surplus: each sample's mean
	// covers the samples received no more than Smooth before it.
	Smooth time.Duration
}

// Inputs are the site measurements injected for one tick.
type Inputs struct {
	// Grid is grid power in watts, positive for import and negative for export.
	Grid Reading
	// PV is solar generation in watts. It is optional: surplus and site
	// freshness never depend on it, so a stale or absent PV reading changes
	// nothing.
	PV Reading
}

// Fresh reports whether the site's required measurements are fresh at now,
// judged for the site as a whole.
func (c Config) Fresh(in Inputs, now time.Time) bool {
	return c.Grid.Fresh(in.Grid, now)
}

// Run is the unbroken run of fresh site measurements that sustained surplus
// rests on. The zero value is no run.
type Run struct {
	// Start is the receive time of the run's first fresh site measurement;
	// zero while there is no run.
	Start time.Time
	// Last is the receive time of the latest fresh site measurement seen, kept
	// after a run ends so the same measurement never starts a new one.
	Last time.Time
}

// Active reports whether a run is in progress.
func (r Run) Active() bool { return !r.Start.IsZero() }

// Duration is how long the run's fresh measurements span; zero with no run.
func (r Run) Duration() time.Duration {
	if !r.Active() {
		return 0
	}
	return r.Last.Sub(r.Start)
}

// NextRun advances the run by one tick. Stale site measurements end the run,
// so surplus seen before they went stale never counts after fresh ones return.
// A gap between consecutive fresh site measurements longer than the gap bound
// also ends it: as soon as the gap since the last one exceeds the bound, and a
// new run starts at the next fresh measurement. See gapBreaks for the bound.
func NextRun(cfg Config, prev Run, in Inputs, now time.Time) Run {
	if !cfg.Fresh(in, now) {
		return Run{Last: prev.Last}
	}
	latest := in.Grid.Received
	if !latest.After(prev.Last) { // no new fresh measurement this tick
		if prev.Active() && cfg.gapBreaks(now.Sub(prev.Last)) {
			return Run{Last: prev.Last}
		}
		return prev
	}
	if prev.Active() && !cfg.gapBreaks(latest.Sub(prev.Last)) {
		return Run{Start: prev.Start, Last: latest}
	}
	return Run{Start: latest, Last: latest}
}

// gapBreaks reports whether a gap since the run's last fresh measurement ends
// the run. MaxGap is inclusive: a gap of exactly MaxGap is survived. The
// grid's freshness bound keeps Fresh's own boundary: a gap of Grid.MaxAge or
// more is a window in which the last measurement went stale, even when no
// tick saw it stale, so it ends the run whatever MaxGap says.
func (c Config) gapBreaks(gap time.Duration) bool {
	return gap > c.MaxGap || gap >= c.Grid.MaxAge
}

// Sample is one surplus value: a fresh site measurement net of the load's own
// draw, paired as [NextWindow] pairs them.
type Sample struct {
	// At is the receive time of the site measurement, and GridW its grid
	// reading.
	At    time.Time
	GridW float64
	// W is the surplus in watts: the load's draw at the low end of Draw less
	// the grid reading, positive when the site would export with the load
	// off.
	W float64
	// Mean is the recent mean of surplus as of this sample: the mean of this
	// sample and the window's samples before it received no more than
	// Config.Smooth before it, back to the newest mid-change sample, which
	// ends a stretch of evidence and so ends the mean too. A mid-change
	// sample's own mean is its value; nothing reads it.
	Mean float64
	// MidChange marks a sample taken while a commanded change of the load was
	// in progress: before the load showed its response, or the end of its
	// declared response time if that came first. Such a sample
	// justifies holding or reducing draw and never raising it: it ends any
	// stretch the sustained query measures, and the mean leaves it out.
	MidChange bool
	// Draw is the load's draw when the site measurement was taken, held once
	// as a range: every rule reads the load's draw at a site measurement from
	// it alone (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY).
	Draw Range
}

// Range is the load's draw at a site measurement: the lowest and the highest
// it can have drawn at that moment. The lowest comes from its measurements
// alone. The highest is the higher of its measurements just before and after
// the site measurement, except that a measurement taken before the response
// time of a change of the load's had passed counts, for a site measurement
// taken once it has passed, at no more than the commands then in force plus
// the load's usual excess over its command (see Commands.Settled); where no
// fresh measurement follows it, or it was taken mid-change, it is also no
// less than every command in force over the declared response time before
// it. A measurement after it that follows a
// reduction made after it counts as following it only where it is below the
// reduced command by more than the tolerance: a load draws at most its
// command, so a reduction can only have pulled down a load that was above
// the reduced command. Measurements either side outside any
// change are taken as they are, so a load that steadily draws less than its
// command is counted at what it draws. A start, a rise, the headroom under an
// import cap and a reduction for a cap take the lowest (as surplus, a
// sample's W), and the end of a floor-hold spell the lower of the two ends;
// a cut, the start of a floor-hold spell and the import the load causes
// during one take the highest. So a
// start, a rise or a spell's end never rests on surplus larger than it was,
// a cut never goes below the export margin, a floor hold never begins on
// surplus counted smaller than it can have been, and ends no later than its
// bound. While a site measurement still waits for the load's next
// reading (see Awaiting) the ends can cross, the lowest being the uncapped
// reading and the highest the capped one, so no reader may take their width
// or midpoint; each end is read alone.
type Range struct {
	LowW, HighW float64
}

// Commands is what the load's own commands say about its draw at a site
// measurement, as its controller's record of them gives it: whether the site
// measurement was taken mid-change, and HighW, the highest command in force
// over the declared response time before it. Where no fresh measurement of
// the load's draw follows the site measurement, or it was taken mid-change,
// the load may still be drawing any command it has not yet finished
// following, so the range's high end is no less than HighW there. Elsewhere,
// with the load measured either side outside any change, HighW bounds
// nothing: the measurements are taken as they are. A command never bounds
// the low end. A command that stopped being in force more than the response
// time before the site measurement does not count towards HighW.
//
// Later is the record's commands given at or after the site measurement,
// oldest first, and ToleranceW how far below its command a load may draw and
// still count as following it. A load draws at most its command, so a
// reduction made after the site measurement (a later command below HighW)
// can only have pulled down a load that was above the reduced command: a
// measurement of the load's draw taken after such a reduction counts as
// following the site measurement only where it is below the reduced command
// by more than ToleranceW (see FollowedBy). A raise after the site
// measurement needs no such guard: a measurement after it can only count
// the load higher, the safe side for a cut.
//
// Settled, where it is set, is the latest end of a change's response time
// that had passed when the site measurement was taken: the change given
// before it need not be the last, as a second cut can still be taking
// effect. CapW is then the highest command in force raised by the
// load's usual excess over its command, as much as it drew above its command
// at its latest measurement outside any change. By Settled the load has had
// its response time to follow the change, so a measurement of its draw taken
// no later than Settled (while the change took effect, or before it was
// made) counts at the high end at no more than CapW: a reading of the draw
// it had before a cut never hides import from a cut, while a load that
// steadily draws above its command is still counted at that excess. Settled
// is zero where the excess is not known (the load has not been measured
// outside any change since it was last started or its link was lost) or the
// site measurement was taken within the response time of every change
// before it: measurements then count as they are. The cap bounds only the high end.
type Commands struct {
	MidChange  bool
	HighW      float64
	Later      []Command
	ToleranceW float64
	Settled    time.Time
	CapW       float64
}

// highOf is a measurement drawW of the load's draw taken at the given time,
// just before the site measurement, as the high end of the range counts it:
// at no more than CapW where it was taken no later than Settled, and as it
// is otherwise.
func (c Commands) highOf(taken time.Time, drawW float64) float64 {
	if c.Settled.IsZero() || taken.After(c.Settled) {
		return drawW
	}
	return math.Min(drawW, c.CapW)
}

// Band places a draw of w against a tolerance of tolW around target: -1
// below the band, 0 within it, edges included, so at the target, and +1
// above it. A draw that is no number is below every band. It is the one test
// of the tolerance boundary: every rule that asks whether a load follows,
// falls short of or exceeds its command, or draws at all, reads it
// (REQ-CHANGE-CONFIRMATION-001.C1, OBL-SAFETY-001.C2).
func Band(w, target, tolW float64) int {
	switch {
	case !(w >= target-tolW):
		return -1
	case w > target+tolW:
		return 1
	}
	return 0
}

// Command is one command in the load's command record: W, given at At.
type Command struct {
	At time.Time
	W  float64
}

// FollowedBy reports whether a measurement drawW of the load's draw, taken at
// the given time at or after the site measurement, narrows the high end of
// its range as a measurement after it: true unless a reduction made after
// the site measurement, at or before that time, leaves the measurement no
// more than ToleranceW below the reduced command. Where it is false, the
// high end keeps the commands, as if no measurement followed.
func (c Commands) FollowedBy(taken time.Time, drawW float64) bool {
	for _, e := range c.Later {
		if e.At.After(taken) {
			break
		}
		if e.W < c.HighW && Band(drawW, e.W, c.ToleranceW) >= 0 {
			return false
		}
	}
	return true
}

// Awaiting is a fresh site measurement, with a fresh measurement of the
// load's draw just before it, whose load draw has not yet been measured after
// it, so it is no evidence yet. While it waits the ends of its range can
// cross (the low end the uncapped reading, the high end the capped one), so
// no reader takes their width or midpoint. Once paired it shows the grid reading net of
// the load's draw counted at the lower of its measurements either side. Its
// Sample is the most it can show: the load's draw counted at its measurement
// just before, the low end of its range while it waits. That is the bound it
// puts on a start or rise while it waits: counting the load lower would
// refuse every start or rise near the threshold whenever the load's meter
// reports just before the site's
// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY). Its range's
// high end is the greater of that measurement, capped where it was taken
// before a change's response time passed (Commands.Settled), and the
// commands, which stand in for the measurement missing after it. Its
// Mean is taken over the samples and the awaiting measurements before it.
// Commands is what the load's commands said about it when it was first seen,
// which a later change cannot alter: a command given after a site
// measurement was not in force when it was taken. Only whether it is
// mid-change and the commands given after it are read again when it is
// paired, so a cut made on it never lifts its cap. BeforeAt is when the
// measurement just before it, BeforeW, was taken.
type Awaiting struct {
	Sample
	BeforeW  float64
	BeforeAt time.Time
	Commands Commands
}

// Window is the bounded window of surplus samples since the site's
// measurement was last stale, oldest first, with the site measurements that
// await the load's next measurement after them. It holds the load's draw for
// every fresh site measurement, whatever the run: estimating what the load
// drew at a site measurement never depends on the run. Which of its samples
// count as evidence for a start or rise is the run's, and EvidenceSince marks
// it ([Window.Evidence]). The zero value is empty.
type Window struct {
	// Samples are the site measurements paired with the load's draw; those
	// of the current run are the evidence a start or rise rests on.
	Samples []Sample
	// Awaiting are the site measurements newer than every sample, oldest
	// first, that wait for a measurement of the load's own draw taken after
	// them before they become samples.
	Awaiting []Awaiting
	// Draw is the newest fresh measurement of the load's draw seen at an
	// earlier tick, the draw just before a site measurement that arrives
	// after it; zero once a tick sees the draw stale.
	Draw Reading
	// EvidenceSince is the receive time of the oldest site measurement that
	// counts as evidence for a start or rise: the current run's start, or,
	// with no run in progress, a time later than every site measurement the
	// window holds, so none does. Entries received before it are kept for
	// estimation only. Zero: every entry counts.
	EvidenceSince time.Time
}

// Evidence is the window as evidence for a start or rise, for the swing of a
// cycling house load, and for the floor hold's start and end: its samples and
// awaiting site measurements of the current unbroken run of fresh site
// measurements only, so surplus seen
// before stale data or a gap the run does not survive never counts after it.
// Every rule that estimates the load's draw at a site measurement reads the
// whole window instead ([Window.At]).
func (w Window) Evidence() Window {
	if w.EvidenceSince.IsZero() {
		return w
	}
	e := Window{Draw: w.Draw, EvidenceSince: w.EvidenceSince}
	for _, x := range w.Samples {
		if !x.At.Before(w.EvidenceSince) {
			e.Samples = append(e.Samples, x)
		}
	}
	for _, a := range w.Awaiting {
		if !a.At.Before(w.EvidenceSince) {
			e.Awaiting = append(e.Awaiting, a)
		}
	}
	return e
}

// Covers reports whether the window's evidence covers the span from the
// given time to its newest sample with trusted samples, and the swing of
// surplus over them: the newest unbroken stretch of samples, none
// mid-change and none further from the one after it than a run survives
// (see gapBreaks), reaches back to a sample received at or before from. The
// swing is the difference between the highest and the lowest surplus of the
// stretch, back to that sample. ok is false where the stretch does not reach
// back that far: there is then no evidence of the swing over the span.
func (w Window) Covers(cfg Config, from time.Time) (swingW float64, ok bool) {
	e := w.Evidence()
	lo, hi := math.Inf(1), math.Inf(-1)
	var later time.Time
	for i := len(e.Samples) - 1; i >= 0; i-- {
		x := e.Samples[i]
		if x.MidChange || !later.IsZero() && cfg.gapBreaks(later.Sub(x.At)) {
			return 0, false
		}
		lo, hi, later = math.Min(lo, x.W), math.Max(hi, x.W), x.At
		if !x.At.After(from) {
			return hi - lo, true
		}
	}
	return 0, false
}

// Latest is the newest sample; ok is false when the window is empty.
func (w Window) Latest() (s Sample, ok bool) {
	if len(w.Samples) == 0 {
		return Sample{}, false
	}
	return w.Samples[len(w.Samples)-1], true
}

// Ceiling is the surplus that the site measurements newer than every sample
// allow a start or rise: the lowest W of the awaiting measurements, each
// counted at the most it can show once paired. A waiting measurement can
// only lower a start or rise, never justify one. ok is false when none
// awaits.
func (w Window) Ceiling() (ceilW float64, ok bool) {
	for i, a := range w.Awaiting {
		if x := a.W; i == 0 || x < ceilW {
			ceilW = x
		}
	}
	return ceilW, len(w.Awaiting) > 0
}

// At is the entry for the site measurement received at the given time: its
// sample, or, while it awaits the load's next measurement, its awaiting
// entry's sample, which carries no measurement after it. It finds the entry
// for every fresh site measurement, whether or not it counts as evidence. ok
// is false when the window holds no such site measurement.
func (w Window) At(at time.Time) (s Sample, ok bool) {
	for i := len(w.Awaiting) - 1; i >= 0; i-- {
		if w.Awaiting[i].At.Equal(at) {
			return w.Awaiting[i].Sample, true
		}
	}
	for i := len(w.Samples) - 1; i >= 0; i-- {
		if w.Samples[i].At.Equal(at) {
			return w.Samples[i], true
		}
	}
	return Sample{}, false
}

// Provisional is the window with every awaiting site measurement counted as
// a sample at the most it can show once paired. It is never
// evidence: it tells what the load's next measurement could at most make of
// the window.
func (w Window) Provisional() Window {
	p := Window{Samples: append([]Sample(nil), w.Samples...), Draw: w.Draw, EvidenceSince: w.EvidenceSince}
	for _, a := range w.Awaiting {
		p.Samples = append(p.Samples, a.Sample)
	}
	return p
}

// NextWindow advances the window by one tick, after the run has been
// advanced to run, given the load's latest draw measurement and its bounds.
// commands tells what the load's own commands say about its draw at a site
// measurement received at a given time (see Commands). The window is empty
// while the site's measurement is stale, so nothing seen before stale data
// is held after it. Otherwise it holds an entry for every fresh site
// measurement, whatever the run: a gap that ends the run ends only what
// counts as evidence (EvidenceSince, see [Window.Evidence]), never the
// load's draw estimated at a site measurement, which the cut and the floor
// hold read.
//
// It is the one place a site measurement is combined with a measurement of
// the load's draw (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY),
// and the one place the load's draw at a site measurement is worked out: each
// sample holds it once, as a range (Sample.Draw). The low end is the lowest
// the load's measurements allow, so a load that starts or stops drawing on its
// own, or whose meter is silent, never makes surplus look larger than it was:
//
//   - With a fresh measurement of the load's draw just before the site
//     measurement, the site measurement becomes a sample once the load's draw
//     has been measured after it (or at the same instant), counting the draw
//     at the lower of the two. Until then it awaits that measurement, counted
//     at its measurement just before (see Awaiting); the wait ends at the
//     load's next measurement, which pairs every awaiting site measurement
//     received at or before it.
//   - With no fresh measurement of the draw before it (none, none newer than
//     the draw's freshness bound, or the draw not freshly measured when the
//     site measurement is first seen), it is a sample at once, counting the
//     load's draw at the lowest it can plausibly be: the lower bound of its
//     plausible range, or zero if that bound is not below zero. A meter that
//     reads slightly negative (a standby load, a calibration offset) can be
//     paired as low as that bound, so an unmeasured draw never counts higher.
//   - A site measurement still awaiting when the draw goes stale has no
//     measurement after it to pair with, so it becomes a sample counting the
//     draw at that lowest too.
//
// The high end is the highest the load can have drawn: the greater of its
// measurements just before and after the site measurement, as far as each
// exists, except that one just before it taken no later than the end of the
// response time of a change of the load's counts, for a site measurement
// taken after that end, at no more than the commands then in force plus the
// load's usual excess over its command (see Commands.Settled): by then the
// load has had its response time to follow the change, so a reading of its
// draw from before a cut never holds the cut back by a site measurement,
// while one that steadily draws above its command is still counted at that
// excess. Where no fresh measurement follows the site measurement, or it was
// taken mid-change, also every command in force over the declared response
// time before it (see Commands), the commands standing in for a measurement
// missing after it or for a command the load may not have finished
// following. A load measured either side outside any change is taken as
// measured, so one that steadily draws less than its command is counted at
// what it draws. A measurement after the site measurement that follows a
// reduction made after it, and is not below the reduced command by more
// than the tolerance, may show only that reduction, so the commands still
// raise the high end, as if no measurement followed (see
// Commands.FollowedBy): a cut's own reduction never narrows the count it
// was made on. So a cut on a site measurement taken while the load's draw
// moved never goes below the export margin, a cut on a load steadily under
// its command is not held short by the command, and a floor hold never
// counts less import than the load can have caused.
//
// So an unmeasured draw never ends a stretch: it only understates surplus
// over it. A gap between consecutive site measurements, or since the latest
// one, that ends the run leaves every sample and awaiting measurement before
// it out of the evidence; only a span with no site measurement at all is
// bridged, within that bound. A sample's recent mean covers the samples of
// the run it was paired in only.
//
// A sample is mid-change when its site measurement was mid-change when first
// seen or is when paired: a later change can leave its site measurement
// before that change.
//
// Samples older than keep before the newest sample are dropped, except the
// newest of them, so a duration of keep is always represented however long
// the newest sample waited to be paired.
// The result never shares storage with prev.
func NextWindow(cfg Config, prev Window, run Run, in Inputs, draw Reading, drawB Bounds, commands func(time.Time) Commands, keep time.Duration, now time.Time) Window {
	if !cfg.Fresh(in, now) {
		return Window{}
	}
	drawFresh := drawB.Fresh(draw, now)
	ss := append([]Sample(nil), prev.Samples...)
	aw := append([]Awaiting(nil), prev.Awaiting...)
	// since: the oldest site measurement that counts as evidence, the run's
	// start; with no run, none does.
	since := run.Last.Add(time.Nanosecond)
	if run.Active() {
		since = run.Start
	}
	at := in.Grid.Received
	// first: a site measurement of the run seen for the first time.
	first := run.Active() && !at.Before(run.Start)
	if n := len(aw); n > 0 {
		first = first && at.After(aw[n-1].At)
	} else if n := len(ss); n > 0 {
		first = first && at.After(ss[n-1].At)
	}
	// unmeasuredW is the load's draw counted where no measurement bounds it.
	unmeasuredW := 0.0
	if drawB.Min < 0 {
		unmeasuredW = drawB.Min
	}
	// pair makes a site measurement whose grid reading is gridW a sample, the
	// load's draw counted at lowW at the low end of its range and at the
	// greatest of measured, the measurements of its draw either side (the one
	// before as Commands.highOf counts it), at the high end. followed tells whether measured holds one taken at or after
	// the site measurement that follows it (see Commands.FollowedBy); where
	// none does, or the site measurement was taken mid-change, the commands
	// raise the high end too.
	pair := func(at time.Time, c Commands, gridW, lowW float64, followed bool, measured ...float64) {
		r := Range{LowW: lowW}
		if !followed || c.MidChange {
			r.HighW = c.HighW
		}
		for _, m := range measured {
			r.HighW = math.Max(r.HighW, m)
		}
		ss = append(ss, cfg.withMean(ss, Sample{At: at, GridW: gridW, W: lowW - gridW, MidChange: c.MidChange, Draw: r}, since))
	}
	// The load's draw measured at or after an awaiting site measurement
	// pairs it at the lower of before and after; with the draw stale, none
	// will, so each counts the draw at its lowest.
	k := 0
	for ; k < len(aw); k++ {
		a := aw[k]
		c, cur := a.Commands, commands(a.At)
		c.MidChange, c.Later = a.MidChange || cur.MidChange, cur.Later
		beforeHighW := c.highOf(a.BeforeAt, a.BeforeW)
		if !drawFresh {
			pair(a.At, c, a.GridW, unmeasuredW, false, beforeHighW)
		} else if !draw.Received.Before(a.At) {
			pair(a.At, c, a.GridW, math.Min(a.BeforeW, draw.Value), c.FollowedBy(draw.Received, draw.Value), beforeHighW, draw.Value)
		} else {
			break
		}
	}
	aw = append([]Awaiting(nil), aw[k:]...)
	if first {
		c := commands(at)
		// The load's draw just before the site measurement: this tick's
		// reading when it is no newer, else the one an earlier tick saw.
		before := draw
		if draw.Received.After(at) {
			before = prev.Draw
		}
		// after: the load's draw measured at or after the site measurement,
		// where this tick has one.
		after := drawFresh && !draw.Received.Before(at)
		switch {
		case !drawFresh || before.Received.IsZero() || before.Received.After(at) || at.Sub(before.Received) >= drawB.MaxAge:
			if after {
				pair(at, c, in.Grid.Value, unmeasuredW, c.FollowedBy(draw.Received, draw.Value), draw.Value)
			} else {
				pair(at, c, in.Grid.Value, unmeasuredW, false)
			}
		case after:
			pair(at, c, in.Grid.Value, math.Min(before.Value, draw.Value), c.FollowedBy(draw.Received, draw.Value),
				c.highOf(before.Received, before.Value), draw.Value)
		default:
			r := Range{LowW: before.Value, HighW: math.Max(c.highOf(before.Received, before.Value), c.HighW)}
			s := Sample{At: at, GridW: in.Grid.Value, W: before.Value - in.Grid.Value, MidChange: c.MidChange, Draw: r}
			aw = append(aw, Awaiting{Sample: s, BeforeW: before.Value, BeforeAt: before.Received, Commands: c})
		}
	}
	// An awaiting measurement's mean is taken over the samples and the
	// awaiting measurements before it.
	prior := append([]Sample(nil), ss...)
	for i := range aw {
		aw[i].Sample = cfg.withMean(prior, aw[i].Sample, since)
		prior = append(prior, aw[i].Sample)
	}
	if !drawFresh {
		draw = Reading{}
	}
	w := trim(ss, aw, draw, keep)
	w.EvidenceSince = since
	return w
}

// withMean returns s with its recent mean over the samples before it,
// received no earlier than since: those of its own run.
func (c Config) withMean(before []Sample, s Sample, since time.Time) Sample {
	s.Mean = s.W
	if s.MidChange {
		return s
	}
	sum, k := s.W, 1
	for j := len(before) - 1; j >= 0 && !before[j].MidChange && !before[j].At.Before(s.At.Add(-c.Smooth)) &&
		!before[j].At.Before(since); j-- {
		sum += before[j].W
		k++
	}
	s.Mean = sum / float64(k)
	return s
}

// trim builds the window, dropping samples older than keep before the newest
// sample except the newest of them.
func trim(ss []Sample, aw []Awaiting, draw Reading, keep time.Duration) Window {
	w := Window{Draw: draw}
	if n := len(ss); n > 0 {
		i := 0
		for i < n-1 && !ss[i+1].At.After(ss[n-1].At.Add(-keep)) {
			i++
		}
		w.Samples = append([]Sample(nil), ss[i:]...)
	}
	if len(aw) > 0 {
		w.Awaiting = append([]Awaiting(nil), aw...)
	}
	return w
}

// SustainedFor is how long surplus has been sustained as ok judges it: the
// span from the oldest to the newest sample of the newest unbroken stretch
// of trusted samples that ok accepts. It measures to the newest trusted
// sample, not to the current time: evidence covers only the span it was
// measured over, so time passing with no new measurement adds none.
//
// A mid-change sample ends the stretch, whatever its value: its surplus is
// the grid reading net of the load's old measured draw, wrong in either
// direction while the load moves to its new command, so the surplus over it
// is unknown and evidence restarts at the first trusted sample after it. So
// a dip seen only mid-change is never bridged by samples from before it. A
// sample taken while the load's draw was unmeasured counts the draw at its
// lowest plausible value, so it neither ends the stretch nor overstates
// surplus over it; a site measurement still awaiting the load's next
// measurement is not a sample, so it neither ends nor extends the stretch. Only a span with no site
// measurement is bridged, as a run survives it (see gapBreaks): a gap between
// consecutive samples that would end a run ends the stretch.
//
// It is zero when the newest sample is mid-change or fails ok, when there is
// none, or when the stretch holds one sample. It reads the window's evidence
// alone ([Window.Evidence]), one unbroken run of fresh measurements, so the
// stretch never reaches across stale data or a gap either.
//
// The mid-change flag is the controlled load's; once several loads are
// controlled, a sample is mid-change while a commanded change of any of
// them is in progress (REQ-NO-OVERSTATED-SURPLUS-001.C2).
func (w Window) SustainedFor(cfg Config, ok func(Sample) bool) time.Duration {
	var newest, oldest time.Time
	w = w.Evidence()
	for i := len(w.Samples) - 1; i >= 0; i-- {
		s := w.Samples[i]
		if s.MidChange || !ok(s) || !oldest.IsZero() && cfg.gapBreaks(oldest.Sub(s.At)) {
			break
		}
		if newest.IsZero() {
			newest = s.At
		}
		oldest = s.At
	}
	if oldest.IsZero() {
		return 0
	}
	return newest.Sub(oldest)
}

// LoadCausedImport is the grid import the controlled load caused over a span
// in which the grid reading was gridW and the load drew drawW, split into its
// intended and unintended parts, in watt-hours (DEF-LOAD-CAUSED-IMPORT). The
// load caused the import it would not have occurred had it drawn nothing: the
// import, up to its draw. The part its guaranteed draw needed beyond the
// surplus is intended: guaranteed draw takes surplus first
// (DEC-GUARANTEED-DRAW-TAKES-SURPLUS-FIRST), so only what surplus did not
// cover of the guaranteed draw it drew is intended. The rest is unintended.
// Non-numeric values and a non-positive span cause no import.
func LoadCausedImport(gridW, drawW, guaranteedW float64, span time.Duration) (intendedWh, unintendedWh float64) {
	if !(span > 0) || !finite(gridW) || !finite(drawW) || !finite(guaranteedW) {
		return 0, 0
	}
	caused := math.Min(math.Max(drawW, 0), math.Max(gridW, 0))
	surplus := math.Max(drawW-gridW, 0)
	uncovered := math.Max(math.Min(math.Max(guaranteedW, 0), math.Max(drawW, 0))-surplus, 0)
	intended := math.Min(caused, uncovered)
	h := span.Hours()
	return intended * h, (caused - intended) * h
}

func finite(x float64) bool { return !math.IsNaN(x) && !math.IsInf(x, 0) }
