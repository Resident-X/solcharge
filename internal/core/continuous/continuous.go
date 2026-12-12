// Package continuous is the controller for one continuous controlled load:
// the layer above the site layer and below the decision step. It holds the
// load's upward path: when the load may start, how far and on what evidence
// it may rise, when its last change counts as confirmed, and how far above
// its draw a load that takes less than it is offered may be offered.
//
// It is pure: configuration, the injected inputs, its previous state and the
// current time go in; the command and the limit that set it come out. It
// reads no clock and performs no input or output. Stale measurements are
// the decision step's to handle before it is called: every measurement it
// is given is fresh.
package continuous

import (
	"math"
	"time"

	"github.com/Resident-X/solcharge/internal/core/site"
)

// Config is the controller's part of the installation configuration, in
// watts. Every time, margin and tolerance is configuration.
type Config struct {
	// Site is the site layer's configuration, whose gap rule bounds how long
	// a stretch of sustained surplus survives missing site measurements only:
	// a site measurement taken mid-change ends the stretch. The decision step
	// sets it, and
	// FloorW, from the one place each is configured.
	Site site.Config
	// FloorW and MaxW bound the load's command when it runs; StepW is the
	// resolution it is commanded in. Every level is a whole number of steps.
	FloorW, MaxW, StepW float64
	// ResponseTime is the device type's declared response time: how long
	// after a change the load's draw may take to follow it.
	ResponseTime time.Duration
	// ExportMarginW is the surplus left unused below every level.
	ExportMarginW float64
	// HysteresisW is how far above a new level every sample a rise rests on,
	// and the recent mean a start rests on, must be.
	HysteresisW float64
	// StartTime is how long surplus must have sustained the floor before the
	// load starts.
	StartTime time.Duration
	// EvidencePerW is the time of sustained surplus a rise needs per watt of
	// rise, between EvidenceMin and EvidenceFull; surplus sustained for
	// EvidenceFull supports a rise of any size.
	EvidencePerW              time.Duration
	EvidenceMin, EvidenceFull time.Duration
	// ToleranceW is how far below or above its command a running load may
	// draw and still count as following it.
	ToleranceW float64
	// UnderdrawTime is how long the load must draw less than its command,
	// beyond the tolerance, before its offer is capped at HeadroomW above its
	// measured draw, or at its floor where that is higher.
	UnderdrawTime time.Duration
	HeadroomW     float64
}

// Keep is how far back the site window must reach for these rules.
func (c Config) Keep() time.Duration {
	return max(c.StartTime, c.EvidenceFull, c.EvidenceMin, c.Site.Smooth)
}

// Limit names what set a decision of the controller. The decision step
// documents each as a binding constraint.
type Limit int

// The controller's limits.
const (
	// NotSustained: surplus has not been sustained long enough for a start,
	// or for any rise the latest measurement would support.
	NotSustained Limit = iota + 1
	// Latest: the newest measurement, less the export margin, supports no
	// higher level.
	Latest
	// Hysteresis: surplus supports a higher level only without the
	// hysteresis.
	Hysteresis
	// Maximum: the load is at its maximum.
	Maximum
	// Unconfirmed: the load's last change is not confirmed by a measurement
	// of its own draw taken after the response time and within the tolerance
	// of its command, or the newest sample was taken mid-change.
	Unconfirmed
	// Headroom: the load has drawn less than offered for long enough that its
	// offer is capped at the higher of its floor and its measured draw plus
	// the headroom.
	Headroom
	// Awaiting: a site measurement newer than the evidence waits for the
	// load's next measurement of its own draw, and holds the start or rise
	// below what it could at most give once paired: counted at the most it
	// could show, it would start or raise the load further.
	Awaiting
)

// Inputs are what the controller decides on for one tick, for a load that is
// available. Every measurement is fresh.
type Inputs struct {
	// AllowanceW is the grid draw the load's demand entitles it to at its
	// floor; zero for a demand served from surplus only.
	AllowanceW float64
	// Draw is the load's own measured draw.
	Draw site.Reading
	// Window is the site window, this tick's measurements included.
	Window site.Window
}

// State is the controller's memory between ticks. The zero value is a load
// that has never been commanded.
type State struct {
	// Change is when the command last changed; zero if it never has. Site
	// measurements taken from it to the end of the response time are taken
	// mid-change (MidChange).
	Change time.Time
	// Judged is the receive time of the site measurement the last start or
	// rise was judged on, and Judgement the limit that held it: one is judged
	// per site measurement, so time passing adds no evidence.
	Judged    time.Time
	Judgement Limit
	// UnderSince is when the load was first seen drawing less than its
	// command, beyond the tolerance; Capped is set once that has lasted the
	// configured time.
	UnderSince time.Time
	Capped     bool
}

// Observe updates the state with this tick's measurement of the load's draw,
// before a decision. cmdW is the command in force. fresh reports whether the
// measurement is fresh: a stale one tells nothing.
func (s State) Observe(cfg Config, cmdW float64, draw site.Reading, fresh bool, now time.Time) State {
	after := fresh && draw.Received.After(s.Change.Add(cfg.ResponseTime))
	switch {
	case !(cmdW > 0):
		s.UnderSince, s.Capped = time.Time{}, false
	case !after: // no measurement since the change took effect: keep
	case draw.Value >= cmdW-cfg.ToleranceW:
		s.UnderSince, s.Capped = time.Time{}, false
	default:
		if s.UnderSince.IsZero() {
			s.UnderSince = now
		}
		since := s.UnderSince
		if t := s.Change.Add(cfg.ResponseTime); t.After(since) {
			since = t
		}
		if now.Sub(since) >= cfg.UnderdrawTime {
			s.Capped = true
		}
	}
	return s
}

// MidChange reports whether a site measurement received at the given time is
// taken mid-change: after the last change and no later than the first
// measurement of the load's draw showing its response, or the end of the
// response time if that comes first. Only a measurement taken more than the
// response time after the change can show the response (following), so the
// span always ends at the end of the response time. It is the one rule for
// the span. A load that has not responded by then is not following: what
// holds its starts and rises is following, not this span, so site
// measurements after it count as evidence, with the load's draw at the
// lowest its measurements allow, and a load that comes back, such as a car
// plugged in again, can start on them.
func (s State) MidChange(cfg Config, at time.Time) bool {
	if s.Change.IsZero() || !at.After(s.Change) {
		return false
	}
	return !at.After(s.Change.Add(cfg.ResponseTime))
}

// Changed records a change of the command at now.
func (s State) Changed(now time.Time) State {
	s.Change = now
	return s
}

// following reports whether the load's latest draw measurement confirms its
// last change, and so whether a start or rise may rest on it: it was taken
// more than the response time after the change and shows the load drawing
// within the tolerance of its command. For a running load that holds on both
// sides: a load drawing above its command beyond the tolerance, such as one
// that ignored a reduction, has not followed it either. A load commanded off
// need only not read below zero beyond the tolerance: what it draws on its
// own is counted by the site window's pairing, not here. A load never
// commanded, including any load after a restart, has no response time to
// wait out. Which site measurements a start or rise may rest on is the site
// window's pairing.
func (s State) following(cfg Config, cmdW float64, draw site.Reading) bool {
	if !s.Change.IsZero() && !draw.Received.After(s.Change.Add(cfg.ResponseTime)) {
		return false
	}
	if cmdW > 0 && draw.Value > cmdW+cfg.ToleranceW {
		return false
	}
	return draw.Value >= cmdW-cfg.ToleranceW
}

// Command decides the command of an available load for one tick, from the
// command in force, cmdW. It lowers a command only to cap a load that draws
// less than it is offered: cuts are not this layer's. It takes no current
// time: a start or rise rests only on measurements, so time passing with no
// new one adds no evidence.
//
// A start or rise rests only on the window's samples: site measurements
// paired with the load's own draw measured after them. A site measurement
// still awaiting that measurement is no evidence and can only lower a start
// or rise: either goes no higher than it shows with the load counted at its
// measurement just before (site.Window.Ceiling). Whenever that bound holds
// the start or rise below what the window would give once the awaiting
// measurements are paired, counted at the most they could show, the decision
// names the wait (Awaiting); it ends at the load's next measurement.
func Command(cfg Config, in Inputs, cmdW float64, s State) (float64, Limit, State) {
	if s.Capped && cmdW > 0 {
		capW := cfg.step(in.Draw.Value + cfg.HeadroomW)
		return math.Min(cmdW, math.Max(cfg.FloorW, math.Min(cfg.MaxW, capW))), Headroom, s
	}
	if !s.following(cfg, math.Max(cmdW, 0), in.Draw) {
		return cmdW, Unconfirmed, s
	}
	next, why, judged := cfg.judge(in, in.Window, cmdW, s)
	if why != Maximum && len(in.Window.Awaiting) > 0 {
		if alt, _, _ := cfg.judge(in, in.Window.Provisional(), cmdW, State{}); alt > next {
			why = Awaiting
		}
	}
	return next, why, judged
}

// judge decides a start or rise on the samples of w, for a load that follows
// its command. A rise is judged once per sample: with nothing new since the
// last judgement, the command and its limit are held.
func (cfg Config) judge(in Inputs, w site.Window, cmdW float64, s State) (float64, Limit, State) {
	latest, ok := w.Latest()
	switch {
	case !ok:
		return cmdW, NotSustained, s
	case latest.MidChange:
		return cmdW, Unconfirmed, s
	case !(cmdW > 0):
		return cfg.start(in, w, latest, s)
	case !latest.At.After(s.Judged):
		return cmdW, s.Judgement, s
	}
	next, why := cfg.rise(w, latest, cmdW)
	s.Judged, s.Judgement = latest.At, why
	return next, why, s
}

// start decides for a load that is off: it starts once surplus, with its
// demand's grid allowance, has sustained its floor for the start time, at
// the level the evidence supports above the floor. Over the start time,
// every sample of an unbroken stretch, less the export margin, and each
// one's recent mean (the configured smoothing span), less the margin and the
// hysteresis, each with the allowance, must cover the floor, as the
// predecessor compares its smoothed surplus with the floor before a start.
// A mid-change sample ends the stretch (see site.Window.SustainedFor); a
// sample taken while the load's draw was unmeasured counts it at its lowest
// plausible value, so surplus seen before the load became available counts.
// A start is judged on every tick, not once per site measurement, so a load
// that becomes available after surplus has persisted starts at once;
// persistence is still measured only over the samples, never to the current
// time. A site measurement awaiting the load's next measurement bounds the
// start as it bounds a rise, with the load counted at its measurement just
// before it: no start goes ahead while, so counted, it would fail the test
// every sample of the stretch passes, and none goes above the level it
// supports. Counting the load lower there would hold an off load that draws
// on its own from ever starting near the threshold whenever its meter
// reports just before the site's; the cost, a start on a load's own drop
// that house load filled, is bounded and attributed
// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY).
func (cfg Config) start(in Inputs, w site.Window, latest site.Sample, s State) (float64, Limit, State) {
	floorOK := func(x site.Sample) bool {
		return cfg.step(x.W+in.AllowanceW-cfg.ExportMarginW) >= cfg.FloorW &&
			cfg.step(x.Mean+in.AllowanceW-cfg.ExportMarginW-cfg.HysteresisW) >= cfg.FloorW
	}
	// The newest sample must cover the floor whatever the configured start
	// time: with a start time of zero, the stretch's length alone would let a
	// load start on a measurement showing import.
	if !floorOK(latest) || w.SustainedFor(cfg.Site, floorOK) < cfg.StartTime {
		return 0, NotSustained, s
	}
	for _, a := range w.Awaiting {
		if !floorOK(a.Sample) {
			if cfg.step(a.W+in.AllowanceW-cfg.ExportMarginW) < cfg.FloorW {
				return 0, Latest, s
			}
			return 0, Hysteresis, s
		}
	}
	next, why := cfg.rise(w, latest, cfg.FloorW)
	s.Judged, s.Judgement = latest.At, why
	return next, why, s
}

// rise is the evidence-proportional rise from base on the latest sample: the
// highest level L, at or below the maximum and the level the newest site
// measurement supports less the export margin, whose support has lasted long
// enough: every fresh measurement of a stretch spanning at least
// need(L − base), the latest included, shows surplus of at least L plus the
// margin and the hysteresis. While site measurements await the load's next
// measurement, the lowest of them, counted at the load's measurement just
// before it, must support L with the margin and the hysteresis too, as it
// would once paired and part of the stretch. It reads no recent mean: the
// stretch's minimum already bounds it. The levels tried are those the
// samples support. It never returns less than base, and names the limit that
// kept it from going higher: the newest site measurement (the latest sample
// or that awaiting measurement, whichever is lower) when it supports no
// higher level less the margin, else the hysteresis when it does only
// without it.
func (cfg Config) rise(w site.Window, latest site.Sample, base float64) (float64, Limit) {
	newestW := latest.W
	top := cfg.MaxW
	if ceilW, ok := w.Ceiling(); ok {
		newestW = math.Min(newestW, ceilW)
		top = math.Min(top, cfg.step(ceilW-cfg.ExportMarginW-cfg.HysteresisW))
	}
	latestW := cfg.step(newestW - cfg.ExportMarginW)
	hystW := cfg.step(newestW - cfg.ExportMarginW - cfg.HysteresisW)
	top = math.Min(top, latestW)
	best := base
	for _, x := range w.Samples {
		if x.MidChange {
			continue
		}
		l := math.Min(cfg.step(x.W-cfg.ExportMarginW-cfg.HysteresisW), top)
		if l <= best {
			continue
		}
		held := w.SustainedFor(cfg.Site, func(y site.Sample) bool {
			return cfg.step(y.W-cfg.ExportMarginW-cfg.HysteresisW) >= l
		})
		if held >= cfg.need(l-base) {
			best = l
		}
	}
	switch {
	case best >= cfg.MaxW:
		return best, Maximum
	case latestW <= best:
		return best, Latest
	case hystW <= best:
		return best, Hysteresis
	}
	return best, NotSustained
}

// need is how long surplus must have been sustained for a rise of riseW:
// proportional to the rise, between the minimum and the full period.
func (cfg Config) need(riseW float64) time.Duration {
	d := time.Duration(math.Round(riseW*float64(cfg.EvidencePerW)/float64(time.Millisecond))) * time.Millisecond
	return min(max(d, cfg.EvidenceMin), max(cfg.EvidenceFull, cfg.EvidenceMin))
}

// step rounds w down to a whole number of steps.
func (cfg Config) step(w float64) float64 {
	st := cfg.StepW
	if !(st > 0) {
		st = 1
	}
	return math.Floor(w/st+1e-9) * st
}
