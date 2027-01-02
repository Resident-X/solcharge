package safetycheck

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
)

// siteCheck is the checks of the loads of one site, which judge the import limit
// together: one reading's excess is shared between the loads, so a load need
// give nothing where others cover it (REQ-CAP-REDUCTION-001.C3,
// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
type siteCheck struct {
	tb      testing.TB
	members []*Check
	// since is the stretch the excess was taken for, excessW over the limit
	// on the reading it first fell due on.
	since   time.Time
	excessW float64
	// counted is the decision the excess was last taken at.
	counted time.Time
	// base is what each load is counted as giving from: the command and draw
	// when the stretch began, and again each time a reading taken with every
	// reduction in it is still over the limit.
	base   []float64
	judged time.Time // the decision last judged, so it is judged once
	// open is the decision some member has a part in, and due whether any of
	// those parts judges it: one left without every member's part fails.
	open time.Time
	due  bool
}

// round is one load's part in one decision, for the site's judgement.
type round struct {
	now        time.Time
	due, lost  bool
	since      time.Time
	fromW, toW float64
	// drawW is the most the load can be counted as having given from.
	drawW float64
	// missed is a load that has not followed and stale one whose draw is: a
	// load that cannot be relied on, as a lost one, is credited nothing.
	// within is one inside the interval since its own last reduction.
	missed, stale, within bool
	importW               float64
	limitW                float64
	// nowW is what the load draws under the command in force before this
	// decision, and read the reading's receipt.
	nowW                     float64
	read                     time.Time
	response, reduceInterval time.Duration
}

// Join makes the checks of one site's loads judge the site's import limit
// together, in place of each requiring its own load to be lowered. At every
// decision past the cap time, once every load's command has been judged: no
// load is above the command it had when the stretch began, and what the loads
// that follow have been asked to give, counted from no more than each was
// drawing then, covers the excess, or every load is off. A reading received
// after the response time of when the excess was last counted, and no sooner
// than the cap interval after it, that is still over the limit is a further
// excess, whatever has been reduced since, to be
// covered in the same way from what was in force before it. A load that cannot be
// relied on (lost, its draw stale, or not following) is credited nothing, and
// where the excess is not covered must be off or lowered since the stretch
// began; one inside the interval since its own last reduction need not be off
// yet. A decision that a load has no part in fails.
func Join(checks ...*Check) {
	s := &siteCheck{tb: checks[0].tb, members: checks}
	for _, c := range checks {
		c.site = s
	}
	s.tb.Cleanup(s.unjudged)
}

// unjudged fails a decision left without every member's part.
func (s *siteCheck) unjudged() {
	if s.due && !s.open.Equal(s.judged) {
		s.tb.Errorf("safetycheck: at %s a load of the site was left unjudged while import was over the import limit",
			s.open.Format(time.RFC3339))
		s.due = false
	}
}

func (s *siteCheck) judge(now time.Time) {
	if now.Equal(s.judged) {
		return
	}
	for _, c := range s.members {
		if !c.round.now.Equal(now) {
			return
		}
	}
	s.judged = now
	var fallen float64
	var since time.Time
	due, allOff := false, true
	var now0 round
	for _, c := range s.members {
		if c.round.due {
			now0 = c.round
		}
	}
	if now0.due {
		// A new stretch, or a further excess once every reduction shows.
		switch {
		case !now0.since.Equal(s.since):
			s.since, s.counted, s.excessW, s.base = now0.since, now, now0.importW-now0.limitW, nil
			for _, c := range s.members {
				s.base = append(s.base, math.Min(c.round.drawW, c.round.fromW))
			}
		case now0.read.After(s.counted.Add(now0.response)) && now.Sub(s.counted) >= now0.reduceInterval:
			s.counted, s.excessW, s.base = now, now0.importW-now0.limitW, nil
			for _, c := range s.members {
				s.base = append(s.base, c.round.nowW)
			}
		}
	}
	for k, c := range s.members {
		r := c.round
		if r.due {
			due, since = true, r.since
		}
		unreliable := r.lost || r.stale || r.missed
		if !unreliable && s.base != nil {
			fallen += math.Max(s.base[k]-r.toW, 0)
		}
		allOff = allOff && (!(r.toW > 0) || r.within || unreliable && r.toW < r.fromW)
	}
	if !due {
		return
	}
	for _, c := range s.members {
		if r := c.round; r.due && r.toW > r.fromW {
			s.tb.Errorf("safetycheck: at %s a command of %v W is above the %v W in force when import went above the import limit at %s",
				now.Format(time.RFC3339), r.toW, r.fromW, since.Format(time.RFC3339))
		}
	}
	if !allOff && fallen < s.excessW {
		s.tb.Errorf("safetycheck: at %s the loads that follow have been asked for %v W in all since import went above the import limit at %s, short of the %v W over it, with a load neither off nor, where it cannot be relied on, lowered",
			now.Format(time.RFC3339), fallen, since.Format(time.RFC3339), s.excessW)
	}
}

// part records this load's part in the decision at now and judges the site
// once every load's is in.
func (c *Check) part(cfg core.Config, in core.Inputs, now time.Time, toW float64, lost bool) {
	since, fromW, due := c.overLimit(cfg, in, now, c.last.W())
	if !now.Equal(c.site.open) {
		c.site.unjudged()
		c.site.open, c.site.due = now, false
	}
	c.site.due = c.site.due || due
	c.round = round{now: now, due: due, lost: lost, since: since, fromW: fromW, toW: toW,
		drawW: c.over.drawW, missed: c.follow.missed,
		stale:   stale(in.LoadDraw, cfg.Load.Draw, now) != "",
		within:  !c.follow.cutAt.IsZero() && now.Sub(c.follow.cutAt) < cfg.CapInterval,
		importW: in.Site.Grid.Value, limitW: cfg.ImportLimitW,
		nowW:     drawnUnder(cfg, in, now, c.last.W()),
		read:     in.Site.Grid.Received,
		response: cfg.Control.ResponseTime, reduceInterval: cfg.CapInterval}
	c.site.judge(now)
}
