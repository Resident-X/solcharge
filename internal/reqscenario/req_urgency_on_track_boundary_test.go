package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// REQ-LATE-DEADLINE-001.C3: what "shows the load on track" means at its edge.
// The first counted movement is at the load's full rate, so the latest start it
// shows is the deadline, less the margin, less the energy left at that rate.
// Once the overdue register has raised the urgency, the margin is changed so
// that this latest start is a second ahead of the movement's decision, on it,
// or a second behind it. From its latest start a demand is urgent
// (DEF-LATEST-START), so only a latest start still ahead is on track.
func TestOnlyALatestStartStillAheadShowsTheLoadOnTrack(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		ahead  time.Duration // the shown latest start, from the movement
		urgent bool
	}{
		{"positive: a second ahead", time.Second, false},
		{"boundary: exactly now", 0, true},
		{"near-miss: a second past", -time.Second, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			// Where the movement falls does not depend on the margin, so a
			// first run of the same day finds the margin that places it.
			movement := func(margin time.Duration) (raised, p rs.Progress, r *rs.Rig) {
				r, raised = urgentByOverdue(t, true, func(r *rs.Rig) { r.StickRegister(true) })
				r.Run(time.Minute) // past the write interval
				r.RestartWithMargin(time.Minute, margin)
				r.SetSurplus(coarseSurplus)
				r.Run(decisionEvery)
				first := release(t, r)
				// The first movement read after the restart is only what the
				// later ones are compared with, so the next is the first
				// counted.
				if !first.Urgent {
					t.Fatalf("premise: held until a movement is counted: %+v", first)
				}
				return raised, toMovement(t, r, 1), r
			}
			_, probe, r := movement(offEdgeMargin)
			margin := offEdgeMargin + predictedStart(r, probe).Sub(probe.At) - c.ahead
			raised, p, r := movement(margin)
			if got := predictedStart(r, p).Sub(p.At); got != c.ahead {
				t.Fatalf("premise: the movement shows the latest start %v ahead, want %v", got, c.ahead)
			}
			if p.Urgent != c.urgent {
				t.Errorf("urgent %v, want %v: %+v", p.Urgent, c.urgent, p)
			}
			// Held, it keeps the latest start it was raised with rather than
			// being dropped and raised again.
			if c.urgent && !p.LatestStart.Equal(raised.LatestStart) {
				t.Errorf("latest start %v, want the raise's %v held", p.LatestStart.Sub(r.Epoch()), raised.LatestStart.Sub(r.Epoch()))
			}
		})
	}
}
