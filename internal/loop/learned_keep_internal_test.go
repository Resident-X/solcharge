package loop

import (
	"slices"
	"testing"

	"github.com/Resident-X/solcharge/internal/core/onoff"
	"github.com/Resident-X/solcharge/internal/state"
)

// REQ-DISCRETE-ON-DRAW-001.C2: what the load interface and the state file keep
// of a learned draw follows every change of the runs it was learned from, so
// a restart resumes the count from the runs the load has really had. A run
// that adds nothing the file does not already hold writes nothing (boundary);
// one that changes an earlier run of a full window while the count and the
// newest run stay the same still writes (near-miss of the old comparison); and
// one that changes the newest run writes (positive).
func TestKeepLearnedPersistsWhatChangedInTheRunsAndOnlyThat(t *testing.T) {
	for _, c := range []struct {
		name      string
		was, now  []float64
		wantWrite bool
	}{
		{"positive: the newest run changed", []float64{1500, 1500, 1500}, []float64{1500, 1500, 1400}, true},
		{"near-miss: an earlier run of the full window changed, count and newest the same",
			[]float64{1400, 1500, 1500}, []float64{1500, 1500, 1500}, true},
		{"boundary: the same runs again", []float64{1500, 1500, 1500}, []float64{1500, 1500, 1500}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			l := &Loop{learnedNow: map[string]onoff.Saved{}, saver: state.NewWriter(dir)}
			// The learned draw is unchanged in every case, so the load interface
			// is not told anything: the case is the runs alone.
			l.keepLearned("heater", onoff.State{Learned: 1500, Runs: c.was}, onoff.State{Learned: 1500, Runs: c.now})
			if err := l.saver.Close(); err != nil {
				t.Fatal(err)
			}
			f, err := state.Read(dir)
			if !c.wantWrite {
				if err == nil {
					if ok, _ := f.Get(OnOffSection, &map[string]onoff.Saved{}); ok {
						t.Errorf("the runs were unchanged and the section was written")
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("a changed run was not written: %v", err)
			}
			got := map[string]onoff.Saved{}
			if ok, err := f.Get(OnOffSection, &got); !ok || err != nil {
				t.Fatalf("no learned-draw section after a changed run: %v %v", ok, err)
			}
			if !slices.Equal(got["heater"].Runs, c.now) {
				t.Errorf("the file holds runs %v, want %v", got["heater"].Runs, c.now)
			}
		})
	}
}
