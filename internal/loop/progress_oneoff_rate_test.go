package loop_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// REQ-HA-LOAD-PROGRESS-001.C2, DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a one-off
// target with no deadline is predicted by the load's learned rate, as a standing
// target with no deadline is, so the load's rate is kept in the state file and
// a restart in the session goes on from it, not from the cautious default.
func TestOneOffTargetWithNoDeadlineKeepsTheLoadsLearnedRateAcrossARestart(t *testing.T) {
	dir := t.TempDir()
	r, v := progressRig(t, t0, dir, "")
	r.site.SetSolar(simsite.Constant(4000))
	r.loop.Start()
	stop := r.meter(time.Second)
	registerAt(r, 0)
	r.clock.Advance(10 * time.Second)
	if err := r.loop.Request("car", request.Request{Kind: request.Goal, WantWh: 6000}); err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(3 * time.Minute)
	registerAt(r, 600)
	r.clock.Advance(10 * time.Second)
	g := v.last().Loads[0].Progress
	if g.Source != loop.SourceOneOff || !g.HasTarget || g.Expected.IsZero() || !g.Deadline.IsZero() {
		t.Fatalf("progress %+v, want a one-off target with a predicted time and no deadline", g)
	}
	stop()
	r.loop.Stop()
	f, err := state.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	var rates map[string]deadline.Learner
	if ok, err := f.Get(loop.LearnedRateSection, &rates); !ok || err != nil {
		t.Fatalf("no learned rate section for a one-off target with no deadline: %v %v", ok, err)
	}
	if _, ok := rates["car"]; !ok {
		t.Errorf("learned rates %+v, want the car's", rates)
	}
	// The rate the load has learned by the end of its runs, as the state file
	// carries it into the restart, with the rest of the file as it was.
	f, err = f.With(loop.LearnedRateSection, map[string]deadline.Learner{"car": {Samples: []float64{4600, 4600, 4600}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Write(dir, f); err != nil {
		t.Fatal(err)
	}
	r2, v2 := progressRig(t, r.clock.Now(), dir, "")
	r2.site.SetSolar(simsite.Constant(4000))
	r2.loop.Start()
	registerAt(r2, 600)
	r2.clock.Advance(time.Second)
	g2 := v2.last().Loads[0].Progress
	if g2.Source != loop.SourceOneOff || !g2.HasTarget || g2.Expected.IsZero() {
		t.Fatalf("after the restart progress %+v, want the one-off target still shown with a predicted time", g2)
	}
	// The remaining energy at the learned 4600 W is under 1 h 20 m; at the
	// cautious default it is over four hours.
	if left := g2.Expected.Sub(r2.clock.Now()); left <= 0 || left > 80*time.Minute {
		t.Errorf("after the restart the target is expected in %s, want it predicted from the learned 4600 W (under 80 min), not the cautious default", left)
	}
	r2.loop.Stop()
}
