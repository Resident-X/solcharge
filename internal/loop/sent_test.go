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
	l := &Loop{links: map[string]time.Time{}}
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
	} {
		if got := l.sentTo("car", core.Inputs{Link: c.link}, c.prev); got != c.want {
			t.Errorf("%s: sent %v W, want %v", c.name, got, c.want)
		}
	}
}
