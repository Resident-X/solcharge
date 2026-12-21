package loop

import (
	"math"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/plain"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
)

// levelReading is the charge level, in percent, a load reports at a decision;
// Ok is false when it reports none, or none that is fresh and plausible.
type levelReading struct {
	Pct float64
	Ok  bool
}

// progressReading is the load's fresh progress at a decision, in the unit its
// device type declares, ok false when it reports none or its reading is stale,
// missing or outside the unit's range. A reading is fresh by the load's own
// reading freshness; a stale or missing one is no progress, never a reason to
// raise a load (OBL-SAFETY-001).
//
// Progress shares the draw's freshness bound (cfg.Load.Draw.MaxAge): it is a
// reading the load itself reports, so it ages as the load's own draw does and
// no limit of its own is configured. The bound is exclusive, as every reading's
// is: a reading exactly that old is stale (REQ-NO-PROGRESS-001.C1,
// REQ-CHARGE-LEVEL-TARGET-001.C2). A percent progress is a level, so only 0 to
// 100 inclusive is a reading; one outside it is none, and the alert and the
// level both fall quiet or to the estimate on it. Another unit has no range.
func (l *Loop) progressReading(name string, snap load.Snapshot, cfg core.Config, now time.Time) (v float64, unit string, ok bool) {
	r, found := snap.Report(name)
	if !found {
		return 0, "", false
	}
	e, found := l.o.Loads.Entry(name)
	if !found || !e.Declaration.ReportsProgress() {
		return 0, "", false
	}
	unit = e.Declaration.ProgressUnit
	b := site.Bounds{Min: math.Inf(-1), Max: math.Inf(1), MaxAge: cfg.Load.Draw.MaxAge}
	if unit == "percent" {
		b.Min, b.Max = 0, 100
	}
	if !b.Fresh(r.Progress, now) {
		return 0, unit, false
	}
	return r.Progress.Value, unit, true
}

// reportedLevel is the charge level the load reports, only where its progress
// is in percent: a progress in another unit keeps the estimate
// (REQ-CHARGE-LEVEL-TARGET-001.C2). A reported level that is available (fresh
// and in range) is used whether or not the progress passed the commissioning
// check: only the no-progress alert needs the trust, since a wrong level can
// only end a target early or hold it to its hard limits while fresh.
func (l *Loop) reportedLevel(name string, snap load.Snapshot, cfg core.Config, now time.Time) levelReading {
	v, unit, ok := l.progressReading(name, snap, cfg, now)
	if !ok || unit != "percent" {
		return levelReading{}
	}
	return levelReading{Pct: v, Ok: true}
}

// deliveredAtLevel is the delivered energy a reported level stands for against
// the target's start and goal level. The level is judged against the goal
// directly: at or above it the target's whole energy is delivered, below it
// always less, however near, so a level one step short never ends the target
// (REQ-CHARGE-LEVEL-TARGET-001.C2).
func deliveredAtLevel(t request.Target, pct float64) float64 {
	switch {
	case pct >= t.Goal:
		return t.Wh
	case pct <= t.Start:
		return 0
	}
	got := (pct - t.Start) / (t.Goal - t.Start) * t.Wh
	return math.Min(got, math.Nextafter(t.Wh, 0))
}

// noProgressSpell is a load's spell of drawing as commanded with a fresh,
// trusted progress reading: the latest progress, when it was first seen at
// that value or last changed, and whether the change was a fall that has not
// since been followed by a rise.
type noProgressSpell struct {
	Last   float64
	Since  time.Time
	Fallen bool
}

// noProgressVerdict is what a decision says of a load's no-progress alert.
type noProgressVerdict int

const (
	noProgressQuiet  noProgressVerdict = iota // none holds: a raised one clears
	noProgressRaised                          // it holds
	noProgressKept                            // not judged: a raised one stays as it is
)

// drawingAsCommanded is whether a load is drawing as commanded at a decision,
// read from the conditions the decision holds: a command above zero, a fresh
// draw above zero, and the load not unresponsive, stopped by itself or
// satisfied (claimed and lost loads are not judged at all). A full,
// self-limited, suspended or satisfied load is not (REQ-NO-PROGRESS-001.C2).
func drawingAsCommanded(p pending, r load.Report, now time.Time) bool {
	c := p.d.Conditions
	return p.d.Command.W() > 0 && p.cfg.DrawFresh(r.Draw, now) && r.Draw.Value > 0 &&
		!c.NotResponding && !p.d.StoppedByItself && !c.Idle && !r.Satisfied
}

// noProgressAlert judges, at the decision, whether the load is making no
// progress, and gives the alert's words where it is: it draws as commanded, its
// progress is trusted (it passed the commissioning check) and fresh, and the
// progress has not advanced for the configured time, counted from the first
// decision of the spell. Any decision without all of these restarts the time
// (REQ-NO-PROGRESS-001.C1, REQ-NO-PROGRESS-001.C2).
//
// A reading that differs from the last is the progress having changed, so it
// restarts the time whichever way it went (a new session may begin lower than
// the last ended). Only a rise shows the load advancing, so only a rise clears
// a raised alert; a fall restarts the time and leaves a raised alert as it is
// until the progress rises or the time runs out again
// (REQ-NO-PROGRESS-001.C1). The caller holds mu.
func (l *Loop) noProgressAlert(p pending, snap load.Snapshot, r load.Report, now time.Time) (string, noProgressVerdict) {
	v, _, ok := l.progressReading(p.name, snap, p.cfg, now)
	pc, trusted := l.o.Passes.(load.ProgressCoverage)
	if !ok || !trusted || !pc.ProgressTrusted(p.name, r) || !drawingAsCommanded(p, r, now) {
		delete(l.noProg, p.name)
		return "", noProgressQuiet
	}
	s, held := l.noProg[p.name]
	t := l.o.Loads.Tuning().NoProgressTime
	s, verdict := stepSpell(s, held, v, now, t)
	l.noProg[p.name] = s
	if verdict == noProgressRaised {
		return plain.Stop(p.name + " is drawing power but its reported progress has not moved for " + plain.Duration(t)), verdict
	}
	return "", verdict
}

// stepSpell takes the spell on one more decision's reading v and gives it and
// the verdict. If the clock steps back while a spell is open, now falls before
// the spell's start, the time held is negative and no alert is raised until the
// clock catches up, and a raised one clears: the quiet direction, which never
// raises an alert or a load (REQ-NO-PROGRESS-001.C1).
func stepSpell(s noProgressSpell, held bool, v float64, now time.Time, t time.Duration) (noProgressSpell, noProgressVerdict) {
	switch {
	case !held, v > s.Last:
		s = noProgressSpell{Last: v, Since: now}
	case v < s.Last:
		s = noProgressSpell{Last: v, Since: now, Fallen: true}
	}
	switch {
	case now.Sub(s.Since) >= t:
		return s, noProgressRaised
	case s.Fallen:
		return s, noProgressKept
	}
	return s, noProgressQuiet
}
