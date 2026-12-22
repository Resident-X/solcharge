package loop_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// The car's full draw is 4600 W, so 4.6 kWh needs exactly one hour at full draw.
func eveningTarget(kwh string) string {
	return `  demands:
    - name: by evening
      load: car
      days: [mon]
      from: "09:00"
      until: "20:00"
      minimum_power_w: 1500
      target_kwh: ` + kwh + `
      deadline: "18:00"
`
}

// learnedRuns is a state directory with n completed runs of w watts for the car.
func learnedRuns(t *testing.T, n int, w float64) string {
	t.Helper()
	dir := t.TempDir()
	samples := make([]float64, n)
	for i := range samples {
		samples[i] = w
	}
	f, err := state.Empty().With(loop.LearnedRateSection, map[string]deadline.Learner{"car": {Samples: samples}})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Write(dir, f); err != nil {
		t.Fatal(err)
	}
	return dir
}

// JRN-UNATTENDED-DAY-001.C3, REQ-HA-LOAD-PROGRESS-001.C2: a load not yet known,
// late on the cautious default but reachable at full draw, raises no alert at
// any decision while it is unknown, says its finish is not yet known and shows
// no expected time (near-miss).
func TestAnUnknownLoadReachableAtFullDrawRaisesNoAlertAndShowsNoTime(t *testing.T) {
	s := newStepIn(t, t.TempDir(), eveningTarget("12"))
	for i := 0; i < 60; i++ {
		l := s.step(time.Second, 0) // drawing with no progress
		g := l.Progress
		if hasDeadlineAlert(l) || g.WillMiss || !g.NotYetKnown || !g.Expected.IsZero() || g.Expectation() != loop.ExpectedNotYetKnown {
			t.Fatalf("decision %d: progress %+v, alerts %v, want the finish not yet known with no alert and no time", i, g, l.Alerts)
		}
	}
}

// JRN-UNATTENDED-DAY-001.C3: a measured rate past the deadline declares the
// miss and raises the alert before the deadline; one decision earlier, with no
// progress seen, it did not (positive and boundary of "known").
func TestAMeasuredRatePastTheDeadlineRaisesTheAlertAtTheDecisionItIsKnown(t *testing.T) {
	s := newStepIn(t, t.TempDir(), eveningTarget("12"))
	s.step(time.Second, 0)
	s.step(time.Second, 0)
	if l := s.step(time.Second, 0); hasDeadlineAlert(l) || !l.Progress.NotYetKnown {
		t.Fatalf("before progress is seen: %+v alerts %v, want not yet known and no alert", l.Progress, l.Alerts)
	}
	l := s.step(time.Second, 1000) // 12 kWh at 1 kW is 12 h against 7 h left
	g := l.Progress
	if !hasDeadlineAlert(l) || !g.WillMiss || g.NotYetKnown || g.Expectation() != loop.ExpectedMissed || g.Expected.IsZero() || !g.Expected.After(g.Deadline) {
		t.Fatalf("once progress is seen: %+v alerts %v, want a declared miss, its time and the alert", g, l.Alerts)
	}
}

// JRN-UNATTENDED-DAY-001.C3: a target out of reach at full draw is declared
// missed at the first decision, whatever the load is known to do; reachable by
// a second, it is not (boundary of full draw: 4.6 kWh at 4600 W is one hour).
func TestATargetOutOfReachAtFullDrawIsMissedAtTheFirstDecision(t *testing.T) {
	for _, c := range []struct {
		name   string
		offset time.Duration // from 11:00 local: 17:00 leaves exactly the hour
		miss   bool
	}{
		{"full draw completes at the deadline", 6 * time.Hour, false},
		{"full draw completes a second after it", 6*time.Hour + time.Second, true},
	} {
		start := t0.Add(c.offset)
		r, v := progressRig(t, start, t.TempDir(), eveningTarget("4.6"))
		r.loop.Start()
		l, ok := v.car(start)
		if !ok {
			t.Fatal("no first decision")
		}
		g := l.Progress
		if g.WillMiss != c.miss || hasDeadlineAlert(l) != c.miss || g.NotYetKnown == c.miss || (g.Expected.IsZero() != !c.miss) {
			t.Errorf("%s: progress %+v alerts %v, want miss %v", c.name, g, l.Alerts, c.miss)
		}
		r.loop.Stop()
	}
}

// JRN-UNATTENDED-DAY-001.C3: the run that makes the load known is the
// configured count (three): with one fewer a slow history is only a guess, with
// the count it is a known rate past the deadline.
func TestTheRunThatMakesALoadKnownIsTheConfiguredCount(t *testing.T) {
	for _, c := range []struct {
		name string
		runs int
		miss bool
	}{{"one run fewer than the count", 2, false}, {"the configured count of runs", 3, true}} {
		r, v := progressRig(t, t0, learnedRuns(t, c.runs, 1000), eveningTarget("12"))
		r.loop.Start()
		l, _ := v.car(t0)
		if g := l.Progress; g.WillMiss != c.miss || g.NotYetKnown == c.miss || hasDeadlineAlert(l) != c.miss {
			t.Errorf("%s: progress %+v alerts %v, want miss %v", c.name, g, l.Alerts, c.miss)
		}
		r.loop.Stop()
	}
}

// JRN-UNATTENDED-DAY-001.C3: a declared miss does not clear when the draw
// pauses and clears when a known prediction meets the deadline; a decision
// repeated on unchanged readings does not change it.
func TestADeclaredMissStandsThroughAPauseAndClearsOnAKnownPrediction(t *testing.T) {
	s := newStepIn(t, t.TempDir(), eveningTarget("12"))
	s.step(time.Second, 0)
	s.step(time.Second, 0)
	for i := 0; i < 5; i++ {
		s.step(time.Second, 1000)
	}
	if l := s.step(time.Second, 1000); !hasDeadlineAlert(l) || !l.Progress.WillMiss {
		t.Fatalf("the miss is not declared: %+v", l.Progress)
	}
	s.r.car.Silence() // the draw pauses: the measured rate is gone, the cautious default says late
	var l loop.LoadView
	for i := 0; i < 90; i++ {
		l = s.step(time.Second, 1000)
		if !hasDeadlineAlert(l) || !l.Progress.WillMiss || l.Progress.NotYetKnown {
			t.Fatalf("pause decision %d: %+v alerts %v, want the declared miss to stand", i, l.Progress, l.Alerts)
		}
	}
	s.r.car.Resume()
	s.step(time.Second, 4000) // draw back, no rise seen since: still the declared miss
	if l = s.step(time.Second, 4000); hasDeadlineAlert(l) || l.Progress.WillMiss || l.Progress.NotYetKnown || l.Progress.Expectation() != loop.ExpectedByIt {
		t.Fatalf("a known rate that meets the deadline: %+v alerts %v, want met and the alert cleared", l.Progress, l.Alerts)
	}
}

// JRN-UNATTENDED-DAY-001.C3: a miss declared stands across a restart, since a
// restart is not a known prediction.
func TestADeclaredMissSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	s := newStepIn(t, dir, eveningTarget("12"))
	s.step(time.Second, 0)
	s.step(time.Second, 0)
	for i := 0; i < 5; i++ {
		s.step(time.Second, 1000)
	}
	if l := s.step(time.Minute, 1000); !hasDeadlineAlert(l) || !l.Progress.WillMiss {
		t.Fatalf("the miss is not declared: %+v", l.Progress)
	}
	s.step(time.Minute, 1000) // past the write interval, so the state file holds it
	now := s.r.clock.Now()
	s.stop()
	s.r.loop.Stop()
	r2, v2 := progressRig(t, now, dir, eveningTarget("12"))
	r2.site.SetSolar(simsite.Constant(4000))
	r2.loop.Start()
	l, ok := v2.car(now)
	if !ok {
		t.Fatal("no decision after the restart")
	}
	if !l.Progress.WillMiss || l.Progress.NotYetKnown || !hasDeadlineAlert(l) {
		t.Errorf("after the restart %+v alerts %v, want the declared miss kept", l.Progress, l.Alerts)
	}
	r2.loop.Stop()
}

// JRN-UNATTENDED-DAY-001.C3: a miss declared stands across a restart even when
// nothing else in the saved state changed since the last write: the
// declaration alone is written at once, inside the write interval.
func TestADeclaredMissAloneIsWrittenWithoutWaitingForTheWriteInterval(t *testing.T) {
	dir := t.TempDir()
	s := newStepIn(t, dir, eveningTarget("12"))
	s.step(time.Second, 0)
	s.step(time.Second, 0)
	s.step(time.Second, 0) // the first write has been made by now
	for i := 0; i < 3; i++ {
		s.step(time.Second, 1000)
	}
	if l := s.step(time.Second, 1000); !hasDeadlineAlert(l) || !l.Progress.WillMiss {
		t.Fatalf("the miss is not declared: %+v", l.Progress)
	}
	now := s.r.clock.Now()
	s.stop() // no step past the write interval
	s.r.loop.Stop()
	r2, v2 := progressRig(t, now, dir, eveningTarget("12"))
	r2.site.SetSolar(simsite.Constant(4000))
	r2.loop.Start()
	l, ok := v2.car(now)
	if !ok {
		t.Fatal("no decision after the restart")
	}
	if !l.Progress.WillMiss || l.Progress.NotYetKnown || !hasDeadlineAlert(l) {
		t.Errorf("after the restart %+v alerts %v, want the declared miss kept", l.Progress, l.Alerts)
	}
	r2.loop.Stop()
}
