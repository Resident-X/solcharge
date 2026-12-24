package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// The learned-time scenarios run a load that is held at a steady draw by a
// standing minimum power, from the rig's epoch, for a large target by the end of
// the day. The load is made to run and stop by being satisfied and not: each
// stretch it draws for is one run. A run's rate is what the load delivers over
// it, the draw times the yield.
const (
	learnW         = 3680 // the minimum power, and so the draw, of the load
	learnTargetWh  = 10000
	learnDeadlineH = 11*time.Hour + 30*time.Minute // 23:30, from the epoch
)

type learnRig struct {
	*rs.Rig
	p rs.Params
}

func newLearnRig(t *testing.T, yield float64, persist bool, limitA ...string) learnRig {
	t.Helper()
	var limit string
	if len(limitA) > 0 {
		limit = limitA[0]
	}
	r := rs.New(t, rs.Setup{Persist: persist, LoadHardLimitA: limit, Load: rs.LoadModel{EnergyMeter: true, Yield: yield},
		StandingDemands: []rs.Window{{Days: allDaysList, From: "12:00", Until: "00:00", PowerW: learnW, TargetKWh: learnTargetWh / 1000, Deadline: "23:30"}}})
	p := r.Params()
	if p.StepW <= 0 || float64(int(learnW/p.StepW))*p.StepW != learnW || learnW < p.FloorW || learnW > p.MaxW {
		t.Fatalf("the scenario's premise is a draw the load can be commanded at: %v W", learnW)
	}
	return learnRig{Rig: r, p: p}
}

// run is one run: the load draws for the given time, is then satisfied for a
// little while, and the latest start the program holds then is given.
func (l learnRig) run(drawFor time.Duration) rs.Progress {
	for l.DrawW() == 0 {
		l.Run(decisionEvery)
	}
	l.Run(drawFor)
	l.Satisfy(true)
	l.Run(30 * time.Second)
	p := l.Progress()
	l.Satisfy(false)
	return p
}

// fullRun is a run comfortably over the minimum a run must last to count.
func (l learnRig) fullRun() rs.Progress { return l.run(l.p.DeadlineMinRun + 30*time.Second) }

// latestAt is the latest start a prediction at rateW gives with wh delivered.
func (l learnRig) latestAt(rateW, wh float64) time.Time {
	return l.Epoch().Add(learnDeadlineH - l.p.DeadlineMargin - time.Duration((learnTargetWh-wh)/rateW*float64(time.Hour)))
}

// predicted is the time to the target the program predicts at a decision: the
// deadline, less the margin, less the latest start.
func (l learnRig) predicted(p rs.Progress) time.Duration {
	return l.Epoch().Add(learnDeadlineH).Add(-l.p.DeadlineMargin).Sub(p.LatestStart)
}

// REQ-TIME-TO-TARGET-001.C1: until a load has run the configured number of
// times its prediction is no shorter than the cautious default.
//   - Positive: after fewer completed runs than that, the latest start is the
//     one the cautious rate gives, whatever the load has been seen to deliver.
//   - Near-miss: the run that completes the configured number moves the latest
//     start later, to the rate the runs show.
//   - Boundary: a run one step short of the minimum a run must last does not
//     count, however many there are; one of exactly the minimum does.
func TestPredictionIsCautiousUntilTheConfiguredRuns(t *testing.T) {
	n := newLearnRig(t, 1, false).p.DeadlineRuns
	if n < 2 {
		t.Fatalf("the scenario's premise is a configured number of runs above one: %d", n)
	}
	t.Run("positive: fewer runs than configured leave the prediction at the cautious default", func(t *testing.T) {
		l := newLearnRig(t, 1, false)
		for i := 1; i < n; i++ {
			p := l.fullRun()
			if want := l.latestAt(l.p.CautiousRateW, l.RegisterWh()); !sameTime(p.LatestStart, want) {
				t.Errorf("after %d runs the latest start is %v, want the cautious %v", i, p.LatestStart.Sub(l.Epoch()), want.Sub(l.Epoch()))
			}
			if short := (learnTargetWh - l.RegisterWh()) / l.p.CautiousRateW; l.predicted(p) < time.Duration(short*float64(time.Hour))-time.Millisecond {
				t.Errorf("after %d runs the predicted time %v is shorter than the cautious %v h", i, l.predicted(p), short)
			}
		}
	})
	t.Run("near-miss: the run that completes the configured number moves the latest start later", func(t *testing.T) {
		l := newLearnRig(t, 1, false)
		var p rs.Progress
		for i := 0; i < n; i++ {
			p = l.fullRun()
		}
		want := l.latestAt(learnW, l.RegisterWh())
		if !sameTime(p.LatestStart, want) || !p.LatestStart.After(l.latestAt(l.p.CautiousRateW, l.RegisterWh())) {
			t.Errorf("after %d runs the latest start is %v, want %v, later than the cautious %v", n, p.LatestStart.Sub(l.Epoch()), want.Sub(l.Epoch()), l.latestAt(l.p.CautiousRateW, l.RegisterWh()).Sub(l.Epoch()))
		}
	})
	t.Run("boundary: a run one step short of the minimum does not count, one of the minimum does", func(t *testing.T) {
		for _, c := range []struct {
			name    string
			last    time.Duration
			counted bool
		}{{"a step short", -decisionEvery, false}, {"the minimum", 0, true}} {
			l := newLearnRig(t, 1, false)
			for i := 1; i < n; i++ {
				l.fullRun()
			}
			var p rs.Progress
			for i := 0; i < n; i++ { // several short runs, more than the configured number
				p = l.run(l.p.DeadlineMinRun + c.last)
				if c.counted {
					break
				}
			}
			rate := l.p.CautiousRateW
			if c.counted {
				rate = learnW
			}
			if want := l.latestAt(rate, l.RegisterWh()); !sameTime(p.LatestStart, want) {
				t.Errorf("after a last run of %s: latest start %v, want %v (counted %v)", c.name, p.LatestStart.Sub(l.Epoch()), want.Sub(l.Epoch()), c.counted)
			}
		}
	})
}

// REQ-TIME-TO-TARGET-001.C2: for a simulated load whose true rate differs from
// the default, the prediction comes within the configured tolerance of the true
// time after the configured number of runs. The tolerance is the configured
// learn tolerance as a share of the true time, a prediction exactly that far
// from it counting as within.
//   - Positive: a load several times the cautious rate is predicted within
//     tolerance after the configured number of runs, and not after one fewer.
//   - Near-miss: a load a little beyond the tolerance from the default is
//     predicted outside it after one run fewer and inside it after the number.
//   - Boundary: a load whose true time sits exactly the tolerance from the
//     cautious default is within it at once, and one a little inside it too.
func TestPredictionConvergesWithinTheConfiguredTolerance(t *testing.T) {
	probe := newLearnRig(t, 1, false)
	n, tol, rate := probe.p.DeadlineRuns, probe.p.DeadlineTolerance, probe.p.CautiousRateW
	if !(tol > 0) {
		t.Fatalf("the scenario's premise is a configured tolerance: %v", tol)
	}
	within := func(predicted, truth time.Duration) bool {
		d := float64(predicted - truth)
		if d < 0 {
			d = -d
		}
		return d <= tol*float64(truth)*(1+1e-9)
	}
	for _, c := range []struct {
		name       string
		trueW      float64
		earlyWithn bool // within tolerance after one run fewer than the number
	}{
		{"positive: several times the cautious rate", learnW, false},
		{"near-miss: a little beyond the tolerance from the default", rate * (1 + tol) * 1.05, false},
		{"boundary: exactly the tolerance from the default", rate * (1 + tol), true},
		{"boundary: a little inside the tolerance", rate * (1 + tol) * 0.95, true},
		{"boundary: just outside the tolerance", rate * (1 + tol*1.01), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newLearnRig(t, c.trueW/learnW, false)
			var p rs.Progress
			for i := 1; i < n; i++ {
				p = l.fullRun()
			}
			trueTime := func() time.Duration {
				return time.Duration((learnTargetWh - l.RegisterWh()) / c.trueW * float64(time.Hour))
			}
			if got := within(l.predicted(p), trueTime()); got != c.earlyWithn {
				t.Errorf("after %d runs the predicted %v against the true %v: within %v, want %v", n-1, l.predicted(p), trueTime(), got, c.earlyWithn)
			}
			p = l.fullRun()
			if !within(l.predicted(p), trueTime()) {
				t.Errorf("after %d runs the predicted %v against the true %v is outside the tolerance %v", n, l.predicted(p), trueTime(), tol)
			}
		})
	}
}

// REQ-TIME-TO-TARGET-001.C3: the prediction for a load is the same immediately
// after a restart as before it.
//   - Positive: after the configured number of runs a restart that keeps the
//     state gives the same latest start at its first decision.
//   - Near-miss: a restart that loses the state falls back to the cautious
//     default.
//   - Boundary: with one run fewer than the number completed, a restart in the
//     middle of a slow run keeps what that run showed: the prediction at the
//     first decision after it is the slow pace's, as it was before.
func TestPredictionIsTheSameAfterARestart(t *testing.T) {
	first := func(r *rs.Rig, from int) rs.Progress {
		t.Helper()
		ps := r.Progresses()
		if len(ps) <= from {
			t.Fatal("no decision after the restart")
		}
		return ps[from]
	}
	t.Run("positive: the learned prediction survives a restart", func(t *testing.T) {
		l := newLearnRig(t, 1, true)
		var before rs.Progress
		for i := 0; i < l.p.DeadlineRuns; i++ {
			before = l.fullRun()
		}
		n := len(l.Progresses())
		l.Restart()
		l.Run(decisionEvery)
		if got := first(l.Rig, n); !sameTime(got.LatestStart, before.LatestStart) || got.DeliveredWh != before.DeliveredWh {
			t.Errorf("first decision after the restart: %+v, want the latest start %v of before", got, before.LatestStart.Sub(l.Epoch()))
		}
	})
	t.Run("near-miss: a restart that loses the state is back at the cautious default", func(t *testing.T) {
		l := newLearnRig(t, 1, false)
		for i := 0; i < l.p.DeadlineRuns; i++ {
			l.fullRun()
		}
		n := len(l.Progresses())
		l.Restart()
		l.Run(decisionEvery)
		got := first(l.Rig, n)
		if want := l.latestAt(l.p.CautiousRateW, got.DeliveredWh); !sameTime(got.LatestStart, want) {
			t.Errorf("first decision after the restart: latest start %v, want the cautious %v", got.LatestStart.Sub(l.Epoch()), want.Sub(l.Epoch()))
		}
	})
	t.Run("boundary: a restart in the middle of a slow run keeps what the run showed", func(t *testing.T) {
		const slow = 0.25
		for _, persist := range []bool{true, false} {
			// Held to 16 A, the draw: its earlier runs are offered the most.
			l := newLearnRig(t, slow, persist, "16")
			for i := 1; i < l.p.DeadlineRuns; i++ {
				l.fullRun()
			}
			for l.DrawW() == 0 {
				l.Run(decisionEvery)
			}
			l.Run(l.p.DeadlineMinRun + time.Minute + 30*time.Second)
			pace := slow * l.DrawW()
			before := l.Progress()
			if want := l.latestAt(pace, l.RegisterWh()); !sameTime(before.LatestStart, want) {
				t.Fatalf("setup: in the run the latest start is %v, want the slow pace's %v", before.LatestStart.Sub(l.Epoch()), want.Sub(l.Epoch()))
			}
			n := len(l.Progresses())
			l.Restart()
			l.Run(decisionEvery)
			got := first(l.Rig, n)
			rate := l.p.CautiousRateW
			if persist {
				rate = pace
			}
			if want := l.latestAt(rate, got.DeliveredWh); !sameTime(got.LatestStart, want) {
				t.Errorf("persist %v: first decision after the restart: latest start %v, want %v", persist, got.LatestStart.Sub(l.Epoch()), want.Sub(l.Epoch()))
			}
		}
	})
}
