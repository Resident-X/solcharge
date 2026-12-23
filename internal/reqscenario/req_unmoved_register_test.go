package reqscenario_test

import (
	"math"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// The coarse register of these scenarios: at a cautious rate of 3600 W, one
// watt-hour a second, a step of 300 Wh is expected to take 300 seconds. The
// load is held to 16 A, 3680 W, of which the register counts just the cautious
// rate (a hair over, so a step is not missed by rounding).
const (
	coarseStepWh  = 300.0
	coarseRateW   = "3600"
	coarseDrawW   = 3680.0
	coarseYield   = 3600 * (1 + 1e-9) / coarseDrawW
	coarseSurplus = 7200.0
	expectedMove  = 300 * time.Second
)

// coarseRig is a demand for targetWh by deadline (hh:mm), from surplus, on a
// load whose register moves in coarse steps.
func coarseRig(t *testing.T, targetWh float64, deadline string, persist bool) *rs.Rig {
	t.Helper()
	s := latestStartSetup{hours: targetWh / 3600, deadline: deadline}
	r := s.rig(t, coarseYield, rs.Setup{CautiousRateW: coarseRateW, Persist: persist, LoadHardLimitA: "16",
		Load: rs.LoadModel{RegisterStepWh: coarseStepWh}})
	r.SetSurplus(coarseSurplus)
	return r
}

// toMovement runs the rig to the decision at which the register has moved n
// more times, and says what it showed.
func toMovement(t *testing.T, r *rs.Rig, n int) rs.Progress {
	t.Helper()
	wh := r.Progress().DeliveredWh
	for seen := 0; seen < n; {
		if r.Elapsed() > time.Hour {
			t.Fatalf("the register moved %d of %d times in an hour", seen, n)
		}
		r.Run(decisionEvery)
		if now := r.Progress().DeliveredWh; now != wh {
			wh, seen = now, seen+1
		}
	}
	return r.Progress()
}

// predictedStart is the latest start the cautious rate gives for the demand
// with what the progress shows delivered.
func predictedStart(r *rs.Rig, p rs.Progress) time.Time {
	k := r.Params()
	return p.Deadline.Add(-k.DeadlineMargin - time.Duration((p.TargetWh-p.DeliveredWh)/k.CautiousRateW*float64(time.Hour)))
}

// onPrediction fails unless every decision after from, up to and including
// to, showed the latest start the cautious rate predicts and no urgency.
func onPrediction(t *testing.T, r *rs.Rig, from, to time.Time) {
	t.Helper()
	n := 0
	for _, p := range r.Progresses() {
		if p.At.Before(from) || p.At.After(to) {
			continue
		}
		n++
		if want := predictedStart(r, p); !sameTime(p.LatestStart, want) || p.Urgent {
			t.Fatalf("at %v the latest start is %v (urgent %v), want the predicted rate's %v", p.At.Sub(r.Epoch()), p.LatestStart.Sub(r.Epoch()), p.Urgent, want.Sub(r.Epoch()))
		}
	}
	if n == 0 {
		t.Fatal("no decision to judge")
	}
}

// REQ-LATEST-START-001.C4: a load whose energy register has not moved is
// predicted at its expected rate until the register should have moved at that
// rate. The expected time of a 300 Wh step at 3600 W is 300 s.
//   - Positive: at the first newly received unchanged reading after that time
//     the latest start is earlier than the predicted rate gives.
//   - Boundary: at exactly that time it is still the predicted one.
//   - Near-miss: a register that stops arriving, or whose readings arrive as
//     old as the freshness bound, never makes the load slow; a step under the
//     bound does; and a register that never moved leaves the expected rate.
func TestAnUnmovedRegisterIsSlowOnlyOnceItShouldHaveMoved(t *testing.T) {
	// stuckAfter runs the load until its register has moved three times, then
	// applies what to do to the register from that movement on.
	stuckAfter := func(t *testing.T, apply func(*rs.Rig)) (*rs.Rig, rs.Progress) {
		t.Helper()
		r := coarseRig(t, 14400, "19:00", false)
		r.Run(decisionEvery)
		moved := toMovement(t, r, 3)
		apply(r)
		return r, moved
	}
	stick := func(r *rs.Rig) { r.StickRegister(true) }

	t.Run("positive and boundary: judged slow at the first unchanged reading after the expected movement", func(t *testing.T) {
		r, moved := stuckAfter(t, stick)
		runTo(r, decisionEvery, moved.At.Add(expectedMove))
		onPrediction(t, r, moved.At, moved.At.Add(expectedMove))
		r.Run(decisionEvery)
		p := r.Progress()
		if want := predictedStart(r, p); !p.At.Equal(moved.At.Add(expectedMove+decisionEvery)) || !p.LatestStart.Before(want) {
			t.Errorf("at %v the latest start is %v, want earlier than the predicted %v from the decision after the register should have moved", p.At.Sub(r.Epoch()), p.LatestStart.Sub(r.Epoch()), want.Sub(r.Epoch()))
		}
		// The rate falls gradually from the expected one: just after, the
		// latest start has hardly moved.
		if d := predictedStart(r, p).Sub(p.LatestStart); d > 10*time.Minute {
			t.Errorf("just overdue the latest start moved %v earlier, want a gradual fall", d)
		}
	})
	t.Run("near-miss: a register that keeps moving stays on the predicted rate", func(t *testing.T) {
		r, moved := stuckAfter(t, func(*rs.Rig) {})
		r.Run(2 * expectedMove)
		onPrediction(t, r, moved.At, r.Progress().At)
	})
	t.Run("near-miss: a register that stops arriving never makes the load slow", func(t *testing.T) {
		r, moved := stuckAfter(t, func(r *rs.Rig) { r.QuietRegister(true) })
		r.Run(4 * expectedMove)
		onPrediction(t, r, moved.At, r.Progress().At)
	})
	t.Run("boundary: readings as old as the freshness bound are no evidence, a step younger are", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			under time.Duration
			slow  bool
		}{{"at the bound", 0, false}, {"a decision under the bound", decisionEvery, true}} {
			r, moved := stuckAfter(t, func(r *rs.Rig) {
				r.StickRegister(true)
				r.AgeRegister(r.Params().LoadFreshness - c.under)
			})
			r.Run(2 * expectedMove)
			p := r.Progress()
			if slow := p.LatestStart.Before(predictedStart(r, p).Add(-time.Second)); slow != c.slow {
				t.Errorf("%s: slow %v (latest start %v from %v), want %v", c.name, slow, p.LatestStart.Sub(r.Epoch()), moved.At.Sub(r.Epoch()), c.slow)
			}
		}
	})
	t.Run("near-miss: a register that never moved leaves the expected rate", func(t *testing.T) {
		r := coarseRig(t, 14400, "19:00", false)
		r.StickRegister(true)
		r.Run(5 * expectedMove)
		onPrediction(t, r, r.Epoch(), r.Progress().At)
	})
}

// REQ-LATEST-START-001.C4: the register's step is kept across a restart, so a
// register stuck from the restart on is judged overdue; with no record kept
// the step is unknown and the expected rate stands.
func TestTheRegisterStepSurvivesARestart(t *testing.T) {
	for _, persist := range []bool{true, false} {
		r := coarseRig(t, 14400, "19:00", persist)
		r.Run(decisionEvery)
		toMovement(t, r, 3)
		r.Run(time.Minute) // past the write interval
		r.StickRegister(true)
		r.RestartAfter(time.Minute, "", "")
		r.SetSurplus(coarseSurplus)
		from := r.Elapsed()
		r.Run(2 * expectedMove)
		p := r.Progress()
		if slow := p.LatestStart.Before(predictedStart(r, p).Add(-time.Second)); slow != persist {
			t.Errorf("persisted %v: slow %v after the restart at %v (latest start %v, predicted %v)", persist, slow, from, p.LatestStart.Sub(r.Epoch()), predictedStart(r, p).Sub(r.Epoch()))
		}
	}
}

// REQ-LATEST-START-001.C2: progress the coarse register shows to be slower
// than predicted still moves the latest start earlier, to the one the measured
// rate gives; a load at the predicted rate stays on the predicted one.
func TestSlowProgressOnACoarseRegisterMovesTheLatestStartEarlier(t *testing.T) {
	for _, c := range []struct {
		name  string
		yield float64
	}{{"positive: a quarter of the draw", 0.25}, {"near-miss: all of the draw", 1}} {
		s := latestStartSetup{hours: 1, deadline: "19:00"}
		r := s.rig(t, c.yield*coarseYield, rs.Setup{CautiousRateW: coarseRateW, LoadHardLimitA: "16",
			Load: rs.LoadModel{RegisterStepWh: coarseStepWh}})
		r.SetSurplus(coarseSurplus)
		r.Run(decisionEvery)
		p := toMovement(t, r, 2)
		want := predictedStart(r, p)
		if c.yield < 1 {
			// The pace the movements show, a quarter of the draw.
			pace := c.yield * 3600
			want = p.Deadline.Add(-r.Params().DeadlineMargin - time.Duration((p.TargetWh-p.DeliveredWh)/pace*float64(time.Hour)))
		}
		if p.Urgent {
			t.Fatalf("%s: the premise is a demand not yet urgent: %+v", c.name, p)
		}
		if d := p.LatestStart.Sub(want); d < -5*time.Minute || d > 5*time.Minute {
			t.Errorf("%s: latest start %v, want about %v", c.name, p.LatestStart.Sub(r.Epoch()), want.Sub(r.Epoch()))
		}
	}
}

// urgentByOverdue is a demand whose register sticks once it has moved twice,
// run until the overdue register makes it urgent, ahead of the latest start
// the predicted rate gives.
func urgentByOverdue(t *testing.T, persist bool, apply func(*rs.Rig)) (*rs.Rig, rs.Progress) {
	t.Helper()
	r := coarseRig(t, 2400, "13:05", persist)
	r.Run(decisionEvery)
	toMovement(t, r, 2)
	apply(r)
	for r.Progress().At.Before(predictedStart(r, r.Progress())) && !r.Progress().Urgent {
		r.Run(decisionEvery)
	}
	p := r.Progress()
	if !p.Urgent || !p.At.Before(predictedStart(r, p)) {
		t.Fatalf("the premise is urgency raised by the overdue register before the predicted latest start: %+v", p)
	}
	return r, p
}

// release lets a stuck register show all the energy drawn and runs to the
// decision that sees it move.
func release(t *testing.T, r *rs.Rig) rs.Progress {
	t.Helper()
	// Released just as the register reaches a step, so what it then shows is
	// what was drawn and not up to a step less.
	for math.Mod(r.RegisterWh(), coarseStepWh) > 3 {
		r.Run(decisionEvery)
	}
	r.StickRegister(false)
	return toMovement(t, r, 1)
}

// REQ-LATE-DEADLINE-001.C3: before its deadline, a demand made urgent only
// because its load's register was overdue stops being urgent when the register
// shows the load on track; urgency raised otherwise is held.
//   - Positive: the register catches up and the demand is not urgent, its
//     latest start ahead, also across a restart, and the grid import already
//     drawn stays intended.
//   - Near-miss: a movement showing slow progress keeps it urgent; urgency
//     from the predicted latest start and measured slow progress is kept.
//   - Boundary: it drops once; raised again by the register it is held.
func TestUrgencyFromAnOverdueRegisterEndsWhenTheLoadIsShownOnTrack(t *testing.T) {
	stick := func(r *rs.Rig) { r.StickRegister(true) }

	t.Run("positive: the register catches up and the urgency drops", func(t *testing.T) {
		r, _ := urgentByOverdue(t, false, stick)
		r.SetSurplus(0)
		r.Run(time.Minute)
		drawn := r.Accounts().Load.Total.IntendedWh
		if drawn <= 0 {
			t.Fatalf("the premise is grid drawn for the urgent demand: %+v", r.Accounts().Load)
		}
		p := release(t, r)
		if p.Urgent || !p.LatestStart.After(p.At) {
			t.Errorf("on track the demand is %+v, want not urgent with its latest start ahead", p)
		}
		if got := r.Accounts().Load.Total.IntendedWh; got < drawn {
			t.Errorf("the intended import fell from %v to %v Wh when the urgency dropped", drawn, got)
		}
	})
	t.Run("positive: it drops after a restart too", func(t *testing.T) {
		r, _ := urgentByOverdue(t, true, stick)
		r.Run(time.Minute)
		r.RestartAfter(time.Minute, "", "")
		r.SetSurplus(coarseSurplus)
		r.Run(decisionEvery)
		if !r.Progress().Urgent {
			t.Fatalf("after the restart the demand is not urgent: %+v", r.Progress())
		}
		release(t, r)
		if p := toMovement(t, r, 2); p.Urgent {
			t.Errorf("after the register moved the demand is still urgent: %+v", p)
		}
	})
	t.Run("near-miss: a movement showing slow progress keeps it urgent", func(t *testing.T) {
		r, _ := urgentByOverdue(t, false, func(r *rs.Rig) { r.SetYield(0) })
		r.Run(15 * time.Minute)
		r.SetYield(1)
		if p := toMovement(t, r, 1); !p.Urgent {
			t.Errorf("a slow movement dropped the urgency: %+v", p)
		}
		r.Run(5 * time.Minute)
		if p := r.Progress(); !p.Urgent {
			t.Errorf("the urgency did not stay: %+v", p)
		}
	})
	t.Run("near-miss: urgency from the predicted latest start is kept through movements", func(t *testing.T) {
		// Six hours at the predicted rate with an hour to the deadline: urgent
		// at once, from the latest start and not from any register.
		r := coarseRig(t, 21600, "13:00", false)
		r.Run(decisionEvery)
		if !r.Progress().Urgent {
			t.Fatalf("not urgent at once: %+v", r.Progress())
		}
		if p := toMovement(t, r, 4); !p.Urgent {
			t.Errorf("a register movement dropped urgency from the latest start: %+v", p)
		}
	})
	t.Run("boundary: it drops once, and is held when raised again", func(t *testing.T) {
		r, _ := urgentByOverdue(t, false, stick)
		if p := release(t, r); p.Urgent {
			t.Fatalf("premise: the first urgency drops: %+v", p)
		}
		r.StickRegister(true)
		for !r.Progress().Urgent {
			if r.Elapsed() > time.Hour {
				t.Fatal("never urgent again")
			}
			r.Run(decisionEvery)
		}
		if p := r.Progress(); !p.At.Before(predictedStart(r, p)) {
			t.Fatalf("premise: raised again by the register, ahead of the predicted latest start: %+v", p)
		}
		if p := release(t, r); !p.Urgent {
			t.Errorf("urgency raised a second time dropped: %+v", p)
		}
	})
}
