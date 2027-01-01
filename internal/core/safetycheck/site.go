package safetycheck

import (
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
	judged  time.Time // the decision last judged, so it is judged once
}

// round is one load's part in one decision, for the site's judgement.
type round struct {
	now        time.Time
	due, lost  bool
	since      time.Time
	fromW, toW float64
	importW    float64
	limitW     float64
}

// Join makes the checks of one site's loads judge the site's import limit
// together, in place of each requiring its own load to be lowered. At every
// decision past the cap time, once every load's command has been judged: no
// load is above the command it had when the stretch began, and the commands
// have fallen from those by at least the excess in all, or every load is off. A
// lost load counts for neither.
func Join(checks ...*Check) {
	s := &siteCheck{tb: checks[0].tb, members: checks}
	for _, c := range checks {
		c.site = s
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
	var fallen, excess float64
	var since time.Time
	due, allOff := false, true
	for _, c := range s.members {
		r := c.round
		if r.lost {
			continue
		}
		if r.due {
			due, since, excess = true, r.since, r.importW-r.limitW
		}
		fallen += r.fromW - r.toW
		allOff = allOff && !(r.toW > 0)
	}
	if !due {
		return
	}
	if !since.Equal(s.since) {
		s.since, s.excessW = since, excess
	}
	for _, c := range s.members {
		if r := c.round; !r.lost && r.due && r.toW > r.fromW {
			s.tb.Errorf("safetycheck: at %s a command of %v W is above the %v W in force when import went above the import limit at %s",
				now.Format(time.RFC3339), r.toW, r.fromW, since.Format(time.RFC3339))
		}
	}
	if !allOff && fallen < s.excessW {
		s.tb.Errorf("safetycheck: at %s the loads' commands have fallen %v W in all since import went above the import limit at %s, short of the %v W over it, with a load still on",
			now.Format(time.RFC3339), fallen, since.Format(time.RFC3339), s.excessW)
	}
}

// part records this load's part in the decision at now and judges the site
// once every load's is in.
func (c *Check) part(cfg core.Config, in core.Inputs, now time.Time, toW float64, lost bool) {
	since, fromW, due := c.overLimit(cfg, in, now, c.last.W())
	c.round = round{now: now, due: due, lost: lost, since: since, fromW: fromW, toW: toW,
		importW: in.Site.Grid.Value, limitW: cfg.ImportLimitW}
	c.site.judge(now)
}
