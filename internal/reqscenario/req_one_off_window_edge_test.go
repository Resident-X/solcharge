package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// REQ-ONE-OFF-LIFETIME-001.C4: a one-off target made exactly as the load's
// standing window ends is served as a demand of its own, and one made exactly
// as that window starts replaces the standing demand's target instead. The
// window is 12:05 to 12:30; the rig begins at 12:00.
func TestAOneOffTargetAtAWindowEdgeIsItsOwnDemandOnlyWithTheWindowClosed(t *testing.T) {
	t.Parallel()
	const own, standing = "one-off target", "demand0"
	served := func(t *testing.T, at time.Duration) string {
		r := rs.New(t, rs.Setup{StandingDemands: []rs.Window{{Days: allDaysList, From: "12:05", Until: "12:30", PowerW: 1610}}})
		r.SetSurplus(0)
		r.Run(at)
		if err := r.RequestTarget(20000, time.Time{}); err != nil {
			t.Fatal(err)
		}
		r.Run(0)
		return r.Progress().Demand
	}
	for _, c := range []struct {
		name string
		at   time.Duration
		want string
	}{
		{"at the window's end", 30 * time.Minute, own},
		{"just before the window's end", 30*time.Minute - time.Second, standing},
		{"at the window's start", 5 * time.Minute, standing},
		{"just before the window's start", 5*time.Minute - time.Second, own},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := served(t, c.at); got != c.want {
				t.Errorf("a target made %s is served as %q, want %q", c.name, got, c.want)
			}
		})
	}
}

// REQ-ONE-OFF-LIFETIME-001.C4: a one-off target of its own with a deadline
// ranks below another load's standing demand before its latest start, even on
// the load listed first: it takes only the surplus that demand leaves. From
// its latest start it takes surplus ahead of it.
func TestAOneOffTargetWithADeadlineRanksLastBeforeItsLatestStart(t *testing.T) {
	t.Parallel()
	// the surplus carries the standing load at its most and leaves less than
	// the other's floor
	r, p, q := secondStandingRig(t, func(p, _ rs.Params) float64 { return p.FloorW - 2*p.StepW })
	standing := r.Second().LevelW()
	if standing < q.MaxW-q.StepW {
		t.Fatalf("premise: the standing demand's load is at %v W, want near its maximum %v W", standing, q.MaxW)
	}
	by := r.Epoch().Add(r.Elapsed() + 6*time.Hour)
	if err := r.RequestTarget(3000, by); err != nil {
		t.Fatal(err)
	}
	r.Run(20 * time.Minute)
	if pr := r.Progress(); pr.Demand != "one-off target" || pr.Urgent || !pr.LatestStart.After(pr.At) {
		t.Fatalf("premise: the one-off before its latest start: %+v", pr)
	}
	if got := r.LevelW(); got != 0 {
		t.Errorf("before its latest start the one-off is at %v W beside a standing demand that leaves less than its floor, want off", got)
	}
	if got := r.Second().LevelW(); got < standing {
		t.Errorf("before its latest start the one-off lowered the standing demand's load to %v W from %v W", got, standing)
	}
	for r.LevelW() == 0 && r.Epoch().Add(r.Elapsed()).Before(by) {
		r.Run(time.Minute)
	}
	if got := r.LevelW(); got < p.FloorW {
		t.Errorf("from its latest start the one-off is at %v W, want it drawing at least its floor %v W", got, p.FloorW)
	}
	r.Run(5 * time.Minute)
	if got := r.Second().LevelW(); got >= standing {
		t.Errorf("from its latest start the one-off takes no surplus from the standing demand: its load stays at %v W", got)
	}
}
