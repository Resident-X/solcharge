package ha_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/loop"
)

// OBL-USABILITY-001.C3, OBL-USABILITY-001.C2: a preview of a run held because
// the load is lost, faulted or unavailable says it does not run, why, and what
// has to clear, before the run's end where it has one, and after a withdrawal
// that leaves the run in place the same. A faulted or unavailable load's run
// that lapses with its session is also said to have to start before that
// (REQ-ONE-OFF-LIFETIME-001.C1); a lost load keeps its session.
func TestAPreviewSaysWhatHasToClearBeforeALostFaultedOrUnavailableLoadRuns(t *testing.T) {
	now := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
	end := now.Add(time.Hour)
	const (
		lost        = "The load has not reported. It is left to its own fail-safe."
		faulted     = "The load reports a fault, so it is stopped."
		unavailable = "The load is not available, so it stays off."
	)
	for _, c := range []struct {
		hold                      core.ForcedHold
		forced, energy, withdrawn string
	}{
		{core.ForcedHold{Lost: true},
			"The run does not go ahead now. " + lost + " It starts once the load reports again, if that is before 12:00.",
			"The run does not go ahead now. " + lost + " It starts once the load reports again.",
			"It does not go ahead now. " + lost + " It starts once the load reports again, if that is before 12:00."},
		{core.ForcedHold{Fault: true},
			"Does not run now. " + faulted + " It starts once the fault clears, if that is before 12:00.",
			"Does not run now. " + faulted + " It starts once the fault clears.",
			"It does not run now. " + faulted + " It starts once the fault clears, if that is before 12:00."},
		{core.ForcedHold{Unavailable: true},
			"Does not run now. " + unavailable + " It starts once the load is available, if that is before 12:00.",
			"Does not run now. " + unavailable + " It starts once the load is available.",
			"It does not run now. " + unavailable + " It starts once the load is available, if that is before 12:00."},
	} {
		p := loop.RequestPreview{Kind: request.Forced, Now: now, Until: end, PowerW: 3000, Hold: c.hold}
		if got, _ := ha.PreviewWords(p); got != c.forced {
			t.Errorf("a forced run reads %q, want %q", got, c.forced)
		}
		p.Until, p.EnergyWh = time.Time{}, 2000
		if got, _ := ha.PreviewWords(p); got != c.energy {
			t.Errorf("an energy-bounded run reads %q, want %q", got, c.energy)
		}
		p = loop.RequestPreview{Kind: request.Goal, Withdrawn: true, Now: now,
			After: loop.After{Forced: true, ForcedW: 3000, ForcedEnds: "until 12:00", ForcedHold: c.hold, Now: now, Until: end}}
		want := "Withdraws the target. The forced run at 3 kW goes on until 12:00. " + c.withdrawn
		if got, _ := ha.PreviewWords(p); got != want {
			t.Errorf("a withdrawal reads %q, want %q", got, want)
		}

		// The same run where it lapses with the load's session.
		ending := func(words string) string {
			if c.hold.Lost {
				return words
			}
			if rest, ok := strings.CutSuffix(words, ", if that is before 12:00."); ok {
				return rest + ", if that is before 12:00 and before its session ends."
			}
			return strings.TrimSuffix(words, ".") + ", if that is before its session ends."
		}
		p = loop.RequestPreview{Kind: request.Forced, Now: now, Until: end, PowerW: 3000, Hold: c.hold, EndsWithSession: true}
		if got, _ := ha.PreviewWords(p); got != ending(c.forced) {
			t.Errorf("a session's forced run reads %q, want %q", got, ending(c.forced))
		}
		p.Until, p.EnergyWh = time.Time{}, 2000
		if got, _ := ha.PreviewWords(p); got != ending(c.energy) {
			t.Errorf("a session's energy-bounded run reads %q, want %q", got, ending(c.energy))
		}
		p = loop.RequestPreview{Kind: request.Goal, Withdrawn: true, Now: now, After: loop.After{Forced: true, ForcedW: 3000,
			ForcedEnds: "until 12:00", ForcedHold: c.hold, Now: now, Until: end, EndsWithSession: true}}
		want = "Withdraws the target. The forced run at 3 kW goes on until 12:00. " + ending(c.withdrawn)
		if got, _ := ha.PreviewWords(p); got != want {
			t.Errorf("a withdrawal of a session's run reads %q, want %q", got, want)
		}
	}
}
