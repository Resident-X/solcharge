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
	// The rate is kept after the restart as before it, not dropped from the file.
	if _, ok := learnedRates(t, dir)["car"]; !ok {
		t.Errorf("after the restart the state file holds no learned rate for the car")
	}
}

// learnedRates reads the learned-rate section of the state file in dir.
func learnedRates(t *testing.T, dir string) map[string]deadline.Learner {
	t.Helper()
	f, err := state.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	var rates map[string]deadline.Learner
	if _, err := f.Get(loop.LearnedRateSection, &rates); err != nil {
		t.Fatal(err)
	}
	return rates
}

// REQ-HA-LOAD-PROGRESS-001.C2, DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a one-off
// target with no deadline that was saved is restored as a load whose rate is
// learned, with nothing else in the state file marking the load as one that
// has a deadline: after the restart the session's runs are kept as the load's
// learned rate.
func TestRestoredOneOffTargetWithNoDeadlineHasItsLoadsRateLearned(t *testing.T) {
	dir := t.TempDir()
	r, _ := progressRig(t, t0, dir, "")
	r.site.SetSolar(simsite.Constant(4000))
	r.loop.Start()
	stop := r.meter(time.Second)
	registerAt(r, 0)
	r.clock.Advance(10 * time.Second)
	if err := r.loop.Request("car", request.Request{Kind: request.Goal, WantWh: 6000}); err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(20 * time.Second)
	stop()
	r.loop.Stop()
	// The file as it would be with only the saved request, no rate or deadlines.
	f, err := state.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Sections[loop.RequestsSection]; !ok {
		t.Fatal("the one-off target was not saved")
	}
	delete(f.Sections, loop.LearnedRateSection)
	delete(f.Sections, loop.DeadlinesSection)
	if err := state.Write(dir, f); err != nil {
		t.Fatal(err)
	}
	if len(learnedRates(t, dir)) != 0 {
		t.Fatal("the file still holds a learned rate")
	}
	r2, v2 := progressRig(t, r.clock.Now(), dir, "")
	r2.site.SetSolar(simsite.Constant(4000))
	r2.loop.Start()
	stop2 := r2.meter(time.Second)
	registerAt(r2, 0)
	r2.clock.Advance(10 * time.Second)
	if g := v2.last().Loads[0].Progress; g.Source != loop.SourceOneOff || !g.HasTarget {
		t.Fatalf("after the restart progress %+v, want the one-off target restored", g)
	}
	r2.clock.Advance(3 * time.Minute)
	registerAt(r2, 600)
	r2.clock.Advance(10 * time.Second)
	stop2()
	r2.loop.Stop()
	if _, ok := learnedRates(t, dir)["car"]; !ok {
		t.Errorf("learned rates %+v, want the car's learned from the restored one-off target", learnedRates(t, dir))
	}
}
