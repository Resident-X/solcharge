package core

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: once an underdraw cap ends
// the claim stays capped until the load draws more than it did under the cap by
// more than the tolerance, or a new session begins, for a load with no sessions
// a new demand occurrence. An unchanged draw, a stop, and a rise of exactly the
// tolerance do not return the full claim.
func TestAnEndedUnderdrawCapKeepsTheClaimUntilTheLoadShowsMore(t *testing.T) {
	const tol = 100.0
	t0 := time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC)
	in := func(drawW float64, ends time.Time) Inputs {
		i := Inputs{LoadDraw: site.Reading{Value: drawW, Received: t0}}
		i.Standing.EndsAt = ends
		return i
	}
	for _, c := range []struct {
		name            string
		session, later  time.Time
		ends, laterEnds time.Time
		drawW           float64
		held            bool
	}{
		{"an unchanged draw", t0, t0, t0, t0, 2000, true},
		{"a stop to give way", t0, t0, t0, t0, 0, true},
		{"a rise of exactly the tolerance", t0, t0, t0, t0, 2000 + tol, true},
		{"a rise past the tolerance", t0, t0, t0, t0, 2000 + tol + 1, false},
		{"a new session", t0, t0.Add(time.Hour), t0, t0, 2000, false},
		{"no sessions, the same occurrence", time.Time{}, time.Time{}, t0, t0, 2000, true},
		{"no sessions, a new occurrence", time.Time{}, time.Time{}, t0, t0.Add(24 * time.Hour), 2000, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			capped := CapClaim{}.observe(tol, State{SessionStart: c.session, Control: continuous.State{Capped: true}}, in(2000, c.ends), true)
			if !capped.Held {
				t.Fatal("a cap in force is not remembered")
			}
			got := capped.observe(tol, State{SessionStart: c.later}, in(c.drawW, c.laterEnds), true)
			if got.Held != c.held {
				t.Errorf("the cap's claim is held %v, want %v", got.Held, c.held)
			}
		})
	}
}
