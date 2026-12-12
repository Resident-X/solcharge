// Package site is the bottom layer of the decision core. It judges whether
// each measurement is fresh, tracks the unbroken run of fresh site
// measurements that sustained surplus rests on, and keeps a bounded window of
// surplus samples over that run, each a site measurement net of the
// controlled load's own measured draw, paired so that measurements taken at
// different moments never overstate surplus. The window answers how long
// surplus has been sustained at a level.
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

// Surplus is the power the controlled load could draw without grid import,
// carried with its validity.
type Surplus struct {
	// W is the grid reading with the load's measured draw taken out, as
	// surplus: positive when the site would export without the load. It is
	// meaningful only when Valid.
	W float64
	// Valid holds only while the grid reading and the load's own draw
	// measurement are both fresh. Nothing may be raised on an invalid surplus.
	Valid bool
	// GridW is the latest grid reading, available whenever GridFresh, even
	// while the load's draw is unknown.
	GridW     float64
	GridFresh bool
	// DrawFresh reports whether the load's own draw measurement is fresh.
	DrawFresh bool
}

// NetSurplus derives surplus from the site's grid reading and the load's own
// measured draw. The measured draw is taken out whether or not the system
// commanded it. It pairs the latest reading of each, whatever their timing,
// so no start or rise rests on its W: those rest only on the window's
// samples, paired by NextWindow.
func NetSurplus(cfg Config, in Inputs, draw Reading, drawBounds Bounds, now time.Time) Surplus {
	s := Surplus{GridFresh: cfg.Fresh(in, now), DrawFresh: drawBounds.Fresh(draw, now)}
	if s.GridFresh {
		s.GridW = in.Grid.Value
	}
	if s.GridFresh && s.DrawFresh {
		s.W, s.Valid = draw.Value-in.Grid.Value, true
	}
	return s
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
	// At is the receive time of the site measurement.
	At time.Time
	// W is the surplus in watts: the load's draw less the grid reading,
	// positive when the site would export with the load off.
	W float64
	// Mean is the recent mean of surplus as of this sample: the mean of this
	// sample and the window's samples before it received no more than
	// Config.Smooth before it, back to the newest mid-change sample, which
	// ends a stretch of evidence and so ends the mean too. A mid-change
	// sample's own mean is its value; nothing reads it.
	Mean float64
	// MidChange marks a sample taken while a commanded change of the load was
	// in progress, before the load showed its response. Such a sample
	// justifies holding or reducing draw and never raising it: it ends any
	// stretch the sustained query measures, and the mean leaves it out.
	MidChange bool
}

// Awaiting is a fresh site measurement whose load draw has not yet been
// measured after it, so it is no evidence yet. Its Sample holds the most it
// can show once paired: W is the grid reading net of the load's draw measured
// just before it, and Mean is taken with that W.
type Awaiting struct {
	Sample
	GridW, BeforeW float64
}

// Window is the bounded window of surplus samples over the current unbroken
// run of fresh measurements, oldest first, with the site measurements that
// await the load's next measurement after them. The zero value is empty.
type Window struct {
	// Samples are the site measurements paired with the load's draw: the
	// evidence a start or rise rests on.
	Samples []Sample
	// Awaiting are the site measurements newer than every sample, oldest
	// first, that wait for a measurement of the load's own draw taken after
	// them before they become samples.
	Awaiting []Awaiting
	// Barrier is the receive time of the newest site measurement of the run
	// that could not be paired with the load's draw: first seen while the
	// load's own draw was not freshly measured, with no fresh measurement of
	// the draw before it, or waiting when the draw went stale. It ends the
	// stretch for good: no sample is ever taken from a site measurement
	// received at or before it, even once the draw is measured again.
	Barrier time.Time
	// Draw is the newest fresh measurement of the load's draw seen at an
	// earlier tick, the draw just before a site measurement that arrives
	// after it; zero once a tick sees the draw stale.
	Draw Reading
}

// Latest is the newest sample; ok is false when the window is empty.
func (w Window) Latest() (s Sample, ok bool) {
	if len(w.Samples) == 0 {
		return Sample{}, false
	}
	return w.Samples[len(w.Samples)-1], true
}

// Ceiling is the most surplus any site measurement newer than every sample
// can show once paired: the lowest W of the awaiting measurements. ok is
// false when none awaits.
func (w Window) Ceiling() (ceilW float64, ok bool) {
	for i, a := range w.Awaiting {
		if i == 0 || a.W < ceilW {
			ceilW = a.W
		}
	}
	return ceilW, len(w.Awaiting) > 0
}

// Provisional is the window with every awaiting site measurement counted as
// a sample at the most it can show once paired. It is never evidence: it
// tells what the load's next measurement could at most make of the window.
func (w Window) Provisional() Window {
	p := Window{Samples: append([]Sample(nil), w.Samples...), Barrier: w.Barrier, Draw: w.Draw}
	for _, a := range w.Awaiting {
		p.Samples = append(p.Samples, a.Sample)
	}
	return p
}

// NextWindow advances the window by one tick, after the run has been
// advanced to run, given the load's latest draw measurement and its bounds.
// midChange reports whether a site measurement received at a given time was
// taken mid-change. The window holds samples over the current run only: with
// no run it is empty, and samples from before the run's start are dropped,
// so surplus seen before stale data or a gap never counts after it.
//
// It is the one place a site measurement is combined with a measurement of
// the load's draw (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY).
// The two are measured at different moments, and the load can change its own
// draw between them, so a site measurement becomes a sample only once the
// load's draw has been measured after it (or at the same instant), and the
// sample counts the load's draw at the lower of its measurements just before
// and just after the site measurement. A load that starts or stops drawing on
// its own between them then never makes surplus look larger than it was.
// Until that measurement arrives the site measurement awaits it. The wait
// ends at the load's next measurement, which pairs every awaiting site
// measurement received at or before it.
//
// A site measurement that cannot be paired yields no trusted surplus: one
// first seen while the load's own draw is not freshly measured, one with no
// fresh measurement of the draw before it, and any still awaiting when the
// draw goes stale. The newest such becomes the barrier, which drops every
// sample before it and keeps it from ever becoming a sample itself, so the
// surplus over that span is unknown and is never bridged. A gap between
// consecutive site measurements, or since the latest one, that would end a
// run drops every sample and awaiting measurement before it too; only a span
// with no site measurement at all is bridged, within that bound.
//
// A sample is mid-change when its site measurement was mid-change when first
// seen or is when paired: a later change can leave its site measurement
// before that change.
//
// Samples older than keep before the newest sample are dropped, except the
// newest of them, so a duration of keep is always represented however long
// the newest sample waited to be paired.
// The result never shares storage with prev.
func NextWindow(cfg Config, prev Window, run Run, in Inputs, draw Reading, drawB Bounds, midChange func(time.Time) bool, keep time.Duration, now time.Time) Window {
	if !run.Active() {
		return Window{}
	}
	barrier := prev.Barrier
	drawFresh := drawB.Fresh(draw, now)
	var ss []Sample
	for _, o := range prev.Samples {
		if !o.At.Before(run.Start) {
			ss = append(ss, o)
		}
	}
	var aw []Awaiting
	for _, a := range prev.Awaiting {
		if !a.At.Before(run.Start) {
			aw = append(aw, a)
		}
	}
	// untrusted makes the newest site measurement up to at the barrier.
	untrusted := func(at time.Time) {
		if at.After(barrier) {
			barrier = at
		}
		ss, aw = nil, nil
	}
	newest := func() (time.Time, bool) {
		if n := len(aw); n > 0 {
			return aw[n-1].At, true
		}
		if n := len(ss); n > 0 {
			return ss[n-1].At, true
		}
		return time.Time{}, false
	}
	at := in.Grid.Received
	gridFresh := cfg.Fresh(in, now)
	// first: a site measurement of the run seen for the first time.
	first := gridFresh && !at.Before(run.Start) && at.After(barrier)
	last, any := newest()
	if any {
		first = first && at.After(last)
		gap := now.Sub(last)
		if first {
			gap = at.Sub(last)
		}
		if cfg.gapBreaks(gap) {
			ss, aw = nil, nil
		}
	}
	if !drawFresh {
		if n := len(aw); n > 0 {
			untrusted(aw[n-1].At)
		}
		if first {
			untrusted(at)
		}
		return trim(ss, nil, barrier, Reading{}, keep)
	}
	// The load's draw measured at or after an awaiting site measurement
	// pairs it.
	k := 0
	for k < len(aw) && !draw.Received.Before(aw[k].At) {
		a := aw[k]
		ss = append(ss, cfg.withMean(ss, Sample{At: a.At, W: math.Min(a.BeforeW, draw.Value) - a.GridW,
			MidChange: a.MidChange || midChange(a.At)}))
		k++
	}
	aw = append([]Awaiting(nil), aw[k:]...)
	if first {
		// The load's draw just before the site measurement: this tick's
		// reading when it is no newer, else the one an earlier tick saw.
		before := draw
		if draw.Received.After(at) {
			before = prev.Draw
		}
		switch {
		case before.Received.IsZero() || before.Received.After(at) || at.Sub(before.Received) >= drawB.MaxAge:
			untrusted(at)
		case !draw.Received.Before(at):
			ss = append(ss, cfg.withMean(ss, Sample{At: at, W: math.Min(before.Value, draw.Value) - in.Grid.Value,
				MidChange: midChange(at)}))
		default:
			aw = append(aw, Awaiting{Sample: Sample{At: at, W: before.Value - in.Grid.Value, MidChange: midChange(at)},
				GridW: in.Grid.Value, BeforeW: before.Value})
		}
	}
	// An awaiting measurement's mean is taken over the samples and the
	// awaiting measurements before it, each at the most it can show.
	prov := append([]Sample(nil), ss...)
	for i := range aw {
		aw[i].Sample = cfg.withMean(prov, aw[i].Sample)
		prov = append(prov, aw[i].Sample)
	}
	return trim(ss, aw, barrier, draw, keep)
}

// withMean returns s with its recent mean over the samples before it.
func (c Config) withMean(before []Sample, s Sample) Sample {
	s.Mean = s.W
	if s.MidChange {
		return s
	}
	sum, k := s.W, 1
	for j := len(before) - 1; j >= 0 && !before[j].MidChange && !before[j].At.Before(s.At.Add(-c.Smooth)); j-- {
		sum += before[j].W
		k++
	}
	s.Mean = sum / float64(k)
	return s
}

// trim builds the window, dropping samples older than keep before the newest
// sample except the newest of them.
func trim(ss []Sample, aw []Awaiting, barrier time.Time, draw Reading, keep time.Duration) Window {
	w := Window{Barrier: barrier, Draw: draw}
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
// a dip seen only mid-change is never bridged by samples from before it. (A
// site measurement that could not be paired with the load's draw ends it
// too: it becomes the window's barrier. One still awaiting the load's next
// measurement is not a sample, so it neither ends nor extends the stretch.) Only a span with no site measurement
// is bridged, as a run survives it (see gapBreaks): a gap between consecutive
// trusted samples that would end a run ends the stretch.
//
// It is zero when the newest sample is mid-change or fails ok, when there is
// none, or when the stretch holds one sample. The window holds one unbroken run of
// fresh measurements, so the stretch never reaches across stale data or a
// gap either.
//
// The mid-change flag is the controlled load's; once several loads are
// controlled, a sample is mid-change while a commanded change of any of
// them is in progress (REQ-NO-OVERSTATED-SURPLUS-001.C2).
func (w Window) SustainedFor(cfg Config, ok func(Sample) bool) time.Duration {
	var newest, oldest time.Time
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
