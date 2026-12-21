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
