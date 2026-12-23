package loop

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
)

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: nothing counts as sent to a
// load while its link is lost or being established again, a link a
// commissioning check's commands already took into the held state included.
// Near-miss: the same link, and the decision after, count the command in force.
func TestNothingIsSentAcrossALostOrNewLink(t *testing.T) {
	at := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	l := &Loop{links: map[string]time.Time{}, most: map[string]commandable{}}
	held := func(link, lost time.Time) core.State {
		return core.State{Command: core.Level(1400), Link: link, LostSince: lost}
	}
	later := at.Add(time.Minute)
	for _, c := range []struct {
		name string
		link time.Time
		prev core.State
		want float64
	}{
		{"the first link", at, held(at, time.Time{}), 1400},
		{"a lost load", at, held(at, at), 0},
		{"a new link taken into the held state", later, held(later, time.Time{}), 0},
		{"the decision after", later, held(later, time.Time{}), 1400},
		{"a new link not yet taken in", later.Add(time.Minute), held(later, time.Time{}), 0},
		{"no link", time.Time{}, held(later, time.Time{}), 1400},
		// The held state took the newer link before this judged it, so only
		// the link last seen here shows it, across the decision with none.
		{"a new link after none", later.Add(2 * time.Minute), held(later.Add(2*time.Minute), time.Time{}), 0},
	} {
		if got := l.sentTo("car", core.Config{}, core.Inputs{Link: c.link}, c.prev, 1400).W; got != c.want {
			t.Errorf("%s: sent %v W, want %v", c.name, got, c.want)
		}
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a link the held state knew
// and the loop has not seen, as after a restart, is still seen to be new.
func TestANewLinkAgainstTheHeldStateSendsNothing(t *testing.T) {
	l := &Loop{links: map[string]time.Time{}, most: map[string]commandable{}}
	at := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	prev := core.State{Command: core.Level(1400), Link: at}
	if got := l.sentTo("car", core.Config{}, core.Inputs{Link: at.Add(time.Minute)}, prev, 1400).W; got != 0 {
		t.Errorf("sent %v W, want nothing", got)
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: the most the load could be
// commanded to is the one in force when the command was sent, not the one the
// measured voltage gives at the decision that judges it.
func TestTheMostCommandableIsTheSendingDecisions(t *testing.T) {
	l := &Loop{links: map[string]time.Time{}, most: map[string]commandable{}}
	at := func(maxW float64) core.Config {
		var c core.Config
		c.Control.MaxW = maxW
		return c
	}
	for i, c := range []struct{ now, want float64 }{{3680, 3680}, {3700, 3680}, {3660, 3700}} {
		if got := l.sentTo("car", at(c.now), core.Inputs{}, core.State{}, 0).MostW; got != c.want {
			t.Errorf("decision %d: the most was %v W, want %v", i, got, c.want)
		}
	}
}
