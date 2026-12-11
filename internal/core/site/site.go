// Package site is the bottom layer of the decision core. It judges whether
// each measurement is fresh, derives surplus from the grid reading net of the
// controlled load's own measured draw, tracks the unbroken run of fresh site
// measurements that sustained surplus rests on, and keeps a bounded window of
// the surplus samples taken over that run, which answers how long surplus has
// been sustained at a level.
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
	// DrawAt is the receive time of the load's draw measurement W is net of;
	// set only when Valid.
	DrawAt time.Time
}

// NetSurplus derives surplus from the site's grid reading and the load's own
// measured draw. The measured draw is taken out whether or not the system
// commanded it.
func NetSurplus(cfg Config, in Inputs, draw Reading, drawBounds Bounds, now time.Time) Surplus {
	s := Surplus{GridFresh: cfg.Fresh(in, now), DrawFresh: drawBounds.Fresh(draw, now)}
	if s.GridFresh {
		s.GridW = in.Grid.Value
	}
	if s.GridFresh && s.DrawFresh {
		s.W, s.Valid, s.DrawAt = draw.Value-in.Grid.Value, true, draw.Received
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

// Sample is one surplus value, taken from a fresh site measurement and a
// fresh measurement of the load's own draw.
type Sample struct {
	// At is the receive time of the site measurement.
	At time.Time
	// W is the surplus in watts, as [Surplus.W].
	W float64
	// DrawAt is the receive time of the load's draw measurement W is net of.
	// It can be older than At: the load's meter and the grid's report on
	// their own schedules. A start or rise never rests on a newest sample
	// whose DrawAt is older than its At (REQ-CHANGE-CONFIRMATION-001.C2).
	DrawAt time.Time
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

// Window is the bounded window of surplus samples over the current unbroken
// run of fresh measurements, oldest first. The zero value is empty.
type Window struct {
	Samples []Sample
	// Barrier is the receive time of the newest site measurement of the run
	// first seen without a trusted surplus, because the load's own draw was
	// not freshly measured. It ends the stretch for good: no sample is ever
	// taken from a site measurement received at or before it, even once the
	// draw is measured again while that site measurement is still the newest.
	Barrier time.Time
}

// Latest is the newest sample; ok is false when the window is empty.
func (w Window) Latest() (s Sample, ok bool) {
	if len(w.Samples) == 0 {
		return Sample{}, false
	}
	return w.Samples[len(w.Samples)-1], true
}

// NextWindow advances the window by one tick, after the run has been
// advanced to run. A new sample is added when surplus is valid and the site's
// grid reading is newer than the window's latest sample and its barrier;
// midChange marks it as taken mid-change. The window holds samples over the
// current run only: with no run it is empty, and samples from before the
// run's start are dropped, so surplus seen before stale data or a gap never
// counts after it.
//
// A site measurement first seen while the load's own draw is not freshly
// measured yields no trusted surplus: it becomes the barrier, which drops
// every sample before it and keeps it from ever becoming a sample itself, so
// the surplus over that span is unknown and is never bridged. A gap between
// consecutive samples, or since the latest one, that would end a run drops
// every sample before it too; only a span with no site measurement at all is
// bridged, within that bound.
//
// While the latest sample's site measurement is still the newest, a draw
// measurement received after it re-takes that sample net of the newer draw
// when the sample was taken net of one older than its site measurement: the
// newest sample then rests on a load measurement no older than the site
// measurement, as a start or rise requires.
//
// Samples older than keep before now are dropped, except the newest of them,
// so a duration of keep is always represented.
// The result never shares storage with prev.
func NextWindow(cfg Config, prev Window, run Run, in Inputs, s Surplus, midChange bool, keep time.Duration, now time.Time) Window {
	if !run.Active() {
		return Window{}
	}
	barrier := prev.Barrier
	var ss []Sample
	for _, o := range prev.Samples {
		if !o.At.Before(run.Start) {
			ss = append(ss, o)
		}
	}
	at := in.Grid.Received
	// first: a site measurement of the run seen for the first time.
	first := s.GridFresh && !at.Before(run.Start) && at.After(barrier)
	repair := false
	if n := len(ss); n > 0 {
		last := ss[n-1]
		first = first && at.After(last.At)
		repair = s.Valid && at.Equal(last.At) && last.DrawAt.Before(last.At) && s.DrawAt.After(last.DrawAt)
		gap := now.Sub(last.At)
		if first && s.Valid {
			gap = at.Sub(last.At)
		}
		if cfg.gapBreaks(gap) {
			ss, repair = nil, false
		}
	}
	if first && !s.Valid {
		barrier, ss = at, nil
	}
	if repair {
		// A sample taken mid-change stays mid-change, whatever the load's
		// state says now: a later change can leave its site measurement
		// before that change.
		midChange = midChange || ss[len(ss)-1].MidChange
		ss = ss[:len(ss)-1]
	}
	if first && s.Valid || repair {
		smp := Sample{At: at, W: s.W, DrawAt: s.DrawAt, MidChange: midChange}
		smp.Mean = smp.W
		sum, k := 0.0, 0
		all := append(ss, smp)
		for j := len(all) - 1; j >= 0 && !all[j].MidChange && !all[j].At.Before(smp.At.Add(-cfg.Smooth)); j-- {
			sum += all[j].W
			k++
		}
		if k > 0 {
			smp.Mean = sum / float64(k)
		}
		ss = append(ss, smp)
	}
	i := 0
	for i < len(ss)-1 && !ss[i+1].At.After(now.Add(-keep)) {
		i++
	}
	if len(ss) == 0 {
		return Window{Barrier: barrier}
	}
	return Window{Samples: ss[i:], Barrier: barrier}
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
// site measurement first seen while the load's draw is unmeasured ends it
// too: it becomes the window's barrier.) Only a span with no site measurement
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
