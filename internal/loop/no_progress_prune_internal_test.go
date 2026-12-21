package loop

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/load"
)

// REQ-NO-PROGRESS-001.C1: a load no longer decided has no spell, so one added
// again starts its time from its first decision and is not alerted from an
// older one. Near-miss: the spell of a load still decided is kept.
func TestTheSpellOfALoadNoLongerDecidedIsDropped(t *testing.T) {
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := &Loop{noProg: map[string]noProgressSpell{"gone": {Last: 10, Since: old}, "kept": {Last: 10, Since: old}}}
	l.settleAlerts(load.Snapshot{}, []pending{{name: "kept"}}, old.Add(time.Hour))
	if _, ok := l.noProg["gone"]; ok {
		t.Error("the spell of a load no longer decided is kept")
	}
}

// REQ-NO-PROGRESS-001.C1: a clock stepped back while a spell is open gives no
// alert, and clears a raised one, until it catches up: the quiet direction.
// Positive: at the time the same spell raises. Near-miss: one nanosecond short.
func TestAClockSteppedBackWithinASpellRaisesNoAlert(t *testing.T) {
	const T = 20 * time.Minute
	since := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	spell := noProgressSpell{Last: 40, Since: since}
	for _, c := range []struct {
		name string
		now  time.Time
		want noProgressVerdict
	}{
		{"positive: at the time", since.Add(T), noProgressRaised},
		{"near-miss: one nanosecond short", since.Add(T - 1), noProgressQuiet},
		{"the clock a minute behind the spell's start", since.Add(-time.Minute), noProgressQuiet},
		{"the clock an hour behind the spell's start", since.Add(-time.Hour), noProgressQuiet},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, got := stepSpell(spell, true, 40, c.now, T); got != c.want {
				t.Errorf("verdict %v, want %v", got, c.want)
			}
		})
	}
}
