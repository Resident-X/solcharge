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
	wh, from := r.Progress().DeliveredWh, r.Elapsed()
	for seen := 0; seen < n; {
		if r.Elapsed() > from+time.Hour {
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
	t.Parallel()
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
	t.Run("near-miss: an unreadable register never makes the load slow", func(t *testing.T) {
		r, moved := stuckAfter(t, func(r *rs.Rig) { r.GarbleRegister(true) })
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
	return urgentByOverdueFor(t, 2400, "13:05", persist, apply)
}

// urgentByOverdueFor is urgentByOverdue for another demand.
func urgentByOverdueFor(t *testing.T, targetWh float64, deadline string, persist bool, apply func(*rs.Rig)) (*rs.Rig, rs.Progress) {
	t.Helper()
	r := coarseRig(t, targetWh, deadline, persist)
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
	t.Parallel()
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
	t.Run("positive: a second movement on track drops it after a slow first, across a restart", func(t *testing.T) {
		// A deadline late enough that a look after a slow first one finds the
		// latest start still ahead.
		r, _ := urgentByOverdueFor(t, 3600, "13:45", true, func(r *rs.Rig) { r.SetYield(0) })
		r.Run(10 * time.Minute)
		r.SetYield(coarseYield)
		if p := toMovement(t, r, 1); !p.Urgent {
			t.Fatalf("a slow first movement dropped the urgency: %+v", p)
		}
		r.Run(time.Minute) // past the write interval
		r.RestartAfter(time.Minute, "", "")
		r.SetSurplus(coarseSurplus)
		r.Run(decisionEvery)
		if !r.Progress().Urgent {
			t.Fatalf("after the restart the first look's movement was judged again: %+v", r.Progress())
		}
		if p := toMovement(t, r, 2); p.Urgent {
			t.Errorf("a second movement on track left it urgent: %+v", p)
		}
	})
	t.Run("positive: after a slow first look the slow span no longer slows the load", func(t *testing.T) {
		r, _ := urgentByOverdueFor(t, 3600, "13:45", false, func(r *rs.Rig) { r.SetYield(0) })
		r.Run(10 * time.Minute)
		r.SetYield(coarseYield)
		if p := toMovement(t, r, 1); !p.Urgent {
			t.Fatalf("a slow first movement dropped the urgency: %+v", p)
		}
		p := toMovement(t, r, 1)
		if want := predictedStart(r, p); p.Urgent || p.LatestStart.Before(want.Add(-time.Minute)) {
			t.Errorf("after a second movement on track: %+v, want not urgent on the predicted rate's %v", p, want)
		}
	})
	t.Run("positive: a run ending leaves the look open for a later run", func(t *testing.T) {
		r, _ := urgentByOverdue(t, false, stick)
		r.SilenceLoadMeter()
		r.Run(time.Minute)
		r.RestoreLoadMeter()
		r.Run(decisionEvery)
		if !r.Progress().Urgent {
			t.Fatalf("the urgency did not outlive the run: %+v", r.Progress())
		}
		release(t, r)
		if p := toMovement(t, r, 2); p.Urgent {
			t.Errorf("a later run's movement did not drop it: %+v", p)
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
	// However the run ends between the two looks, the span the first one found
	// slow is not remembered, so the second still drops the urgency and nothing
	// raises it again.
	for _, c := range []struct {
		name string
		cut  func(*testing.T, *rs.Rig)
	}{
		{"downtime", func(_ *testing.T, r *rs.Rig) { r.RestartAfter(time.Minute, "", "") }},
		{"a silent meter", func(_ *testing.T, r *rs.Rig) {
			r.SilenceLoadMeter()
			r.Run(time.Minute)
			r.RestoreLoadMeter()
		}},
		{"a lost link", func(_ *testing.T, r *rs.Rig) {
			r.LoseLink(true)
			r.Run(time.Minute)
			r.LoseLink(false)
		}},
		{"a stop", func(t *testing.T, r *rs.Rig) {
			if err := r.AskStop(); err != nil {
				t.Fatal(err)
			}
			r.Run(2 * time.Minute)
			if err := r.WithdrawStop(); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run("positive: a run ended by "+c.name+" after a slow first look", func(t *testing.T) {
			r, _ := urgentByOverdueFor(t, 3600, "13:45", true, func(r *rs.Rig) { r.SetYield(0) })
			r.Run(10 * time.Minute)
			r.SetYield(coarseYield)
			if p := toMovement(t, r, 1); !p.Urgent {
				t.Fatalf("premise: a slow first movement keeps it urgent: %+v", p)
			}
			r.Run(time.Minute) // past the write interval
			c.cut(t, r)
			r.SetSurplus(coarseSurplus)
			r.Run(decisionEvery)
			if p := toMovement(t, r, 2); p.Urgent {
				t.Fatalf("a second movement on track left it urgent: %+v", p)
			}
			from := len(r.Progresses())
			r.RestartAfter(time.Minute, "", "")
			r.SetSurplus(coarseSurplus)
			r.Run(10 * time.Minute)
			for _, p := range r.Progresses()[from:] {
				if p.Urgent {
					t.Fatalf("urgent again after the drop: %+v", p)
				}
			}
		})
	}
	// raisedAgain sticks or slows the register after a drop and runs until the
	// register makes the demand urgent once more.
	raisedAgain := func(t *testing.T, apply func(*rs.Rig)) *rs.Rig {
		t.Helper()
		r, _ := urgentByOverdueFor(t, 4800, "14:15", false, stick)
		if p := release(t, r); p.Urgent {
			t.Fatalf("premise: the first urgency drops: %+v", p)
		}
		toMovement(t, r, 1)
		apply(r)
		for !r.Progress().Urgent {
			if r.Elapsed() > 2*time.Hour {
				t.Fatal("never urgent again")
			}
			r.Run(decisionEvery)
		}
		if p := r.Progress(); !p.At.Before(predictedStart(r, p)) {
			t.Fatalf("premise: raised again by the register, ahead of the predicted latest start: %+v", p)
		}
		return r
	}
	t.Run("positive: a register that freezes twice drops both raises", func(t *testing.T) {
		r := raisedAgain(t, stick)
		if p := release(t, r); p.Urgent {
			t.Errorf("the second raise did not drop: %+v", p)
		}
	})
	t.Run("near-miss: a second raise behind at both looks is held", func(t *testing.T) {
		r := raisedAgain(t, func(r *rs.Rig) { r.SetYield(0) })
		r.SetYield(coarseYield / 4)
		for n := range 4 {
			if p := toMovement(t, r, 1); !p.Urgent {
				t.Fatalf("movement %d of a load at a quarter of its rate dropped the urgency: %+v", n+1, p)
			}
		}
	})
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a load that really is slower is still
// believed from the run whose first look found it so: the spans measured after
// that look teach its rate, and the next occurrence starts from it.
func TestASlowerLoadIsBelievedAfterAFailedFirstLook(t *testing.T) {
	t.Parallel()
	const targetWh = 3600.0
	r, _ := urgentByOverdueFor(t, targetWh, "13:45", false, func(r *rs.Rig) { r.SetYield(0) })
	r.Run(10 * time.Minute)
	r.SetYield(coarseYield / 2)
	if p := toMovement(t, r, 2); !p.Urgent {
		t.Fatalf("premise: a load at half its rate stays urgent: %+v", p)
	}
	toMovement(t, r, 3)
	runTo(r, decisionEvery, r.Epoch().Add(24*time.Hour+time.Minute))
	p := r.Progress()
	truth := time.Duration(targetWh / 1800 * float64(time.Hour))
	got := p.Deadline.Add(-r.Params().DeadlineMargin).Sub(p.LatestStart)
	if math.Abs(float64(got-truth)) > r.Params().DeadlineTolerance*float64(truth) {
		t.Errorf("the next latest start allows %v, want about the %v a load at half its rate takes: %+v", got, truth, p)
	}
}

// firstSlow runs until the latest start is earlier than the predicted rate
// gives, calling each at every decision, and says how long after from that was.
func firstSlow(t *testing.T, r *rs.Rig, from time.Time, each func()) time.Duration {
	t.Helper()
	for {
		if r.Elapsed() > 2*time.Hour {
			t.Fatal("never judged slow")
		}
		if each != nil {
			each()
		}
		r.Run(decisionEvery)
		if p := r.Progress(); p.LatestStart.Before(predictedStart(r, p).Add(-time.Second)) {
			return p.At.Sub(from)
		}
	}
}

// stepTime is how long a step is expected to take at w watts.
func stepTime(w float64) time.Duration { return time.Duration(coarseStepWh / w * float64(time.Hour)) }

// REQ-LATEST-START-001.C4: what the register should have shown is what was sent
// to the load. A load following a surplus below its expected rate is not overdue
// when it would be at that rate and imports nothing; with its register stuck it
// is judged slow once the energy sent to it exceeds the step. A commissioning
// check that holds the command below the decision counts at what it sends, a
// reading's age comes off the unmoved time, and time the link was being
// established again counts for nothing.
func TestTheRegisterIsOverdueOnWhatWasSentToTheLoad(t *testing.T) {
	t.Parallel()
	const followW, checkW = 1840.0, 1380.0
	following := func(t *testing.T) (*rs.Rig, rs.Progress) {
		t.Helper()
		r := coarseRig(t, 14400, "19:00", false)
		r.SetSurplus(followW)
		r.SetYield(1 + 1e-9) // the register counts what the load is sent
		r.Run(decisionEvery)
		return r, toMovement(t, r, 3)
	}
	t.Run("positive: following surplus it stays on the predicted rate and imports nothing", func(t *testing.T) {
		r, moved := following(t)
		if w := r.LevelW(); !(w > 0 && w < 3600) {
			t.Fatalf("premise: commanded below the expected rate, at %v W", w)
		}
		r.Run(3 * stepTime(followW))
		onPrediction(t, r, moved.At, r.Progress().At)
		if a := r.Accounts().Load.Total; a.IntendedWh != 0 {
			t.Errorf("imported %v Wh", a.IntendedWh)
		}
	})
	t.Run("near-miss: stuck, it is judged slow once what was sent exceeds the step", func(t *testing.T) {
		r, moved := following(t)
		due := stepTime(r.LevelW())
		r.StickRegister(true)
		if got := firstSlow(t, r, moved.At, nil); got < due || got > due+2*decisionEvery {
			t.Errorf("judged slow %v after the movement, want just after %v", got, due)
		}
	})
	t.Run("boundary: a reading's age comes off the unmoved time", func(t *testing.T) {
		r, moved := following(t)
		age := r.Params().LoadFreshness - decisionEvery
		due := stepTime(r.LevelW()) + age
		r.StickRegister(true)
		r.AgeRegister(age)
		if got := firstSlow(t, r, moved.At, nil); got < due || got > due+2*decisionEvery {
			t.Errorf("judged slow %v after the movement, want just after %v", got, due)
		}
	})

	// slowUnder is when a stuck register is judged slow under a check holding
	// the load at checkW, or with the loop commanding it, with the link
	// established again part of the way through or not (never under a check,
	// which the harness's safety check does not follow).
	slowUnder := func(t *testing.T, check, relink bool) time.Duration {
		t.Helper()
		r := coarseRig(t, 14400, "19:00", false)
		r.Run(decisionEvery)
		moved := toMovement(t, r, 3)
		var each func()
		if check {
			c := r.Claim()
			each = func() { c.Command(checkW) }
		}
		r.StickRegister(true)
		for range 6 {
			if each != nil {
				each()
			}
			r.Run(decisionEvery)
		}
		if relink {
			r.RenewLink()
			r.ArmFailSafe()
		}
		return firstSlow(t, r, moved.At, each)
	}
	t.Run("positive: a check's lower command counts at what it sends", func(t *testing.T) {
		// One decision at the loop's own level may precede the check's first.
		due := stepTime(checkW)
		if got := slowUnder(t, true, false); got < due-2*decisionEvery || got > due+2*decisionEvery {
			t.Errorf("judged slow %v after the movement, want about %v", got, due)
		}
	})
	t.Run("near-miss: a link established again accrues nothing", func(t *testing.T) {
		without, with := slowUnder(t, false, false), slowUnder(t, false, true)
		if with <= without {
			t.Errorf("judged slow %v after the movement with a relink, %v without", with, without)
		}
	})
}

// REQ-LATEST-START-001.C4: a draw below what the load was sent by more than the
// configured tolerance says nothing of the register, so a stuck one is never
// judged slow; within the tolerance it is.
func TestADrawBelowWhatWasSentBeyondTheToleranceAccruesNothing(t *testing.T) {
	for _, c := range []struct {
		name  string
		share float64 // of the draw at the tolerance
		slow  bool
	}{{"just inside the tolerance", 1.01, true}, {"just beyond it", 0.99, false}} {
		r := coarseRig(t, 14400, "19:00", false)
		r.Run(decisionEvery)
		toMovement(t, r, 3)
		r.CapLoad(3600 * (1 - r.Params().DeadlineTolerance) * c.share)
		r.StickRegister(true)
		r.Run(3 * expectedMove)
		p := r.Progress()
		if slow := p.LatestStart.Before(predictedStart(r, p).Add(-time.Second)); slow != c.slow {
			t.Errorf("%s: slow %v, want %v (latest start %v, predicted %v)", c.name, slow, c.slow, p.LatestStart.Sub(r.Epoch()), predictedStart(r, p).Sub(r.Epoch()))
		}
	}
}

// REQ-LATEST-START-001.C4: what the register should have shown is what the gate
// sent, not what the decision asked for. A device no commissioning pass covers
// has every raise refused, so it holds the command in force while the decisions
// ask for more, and is overdue only when that command's energy exceeds the step.
func TestARaiseTheGateRefusesIsNotExpected(t *testing.T) {
	const followW = 1840.0
	r := latestStartSetup{hours: 4, deadline: "19:00"}.rig(t, 1+1e-9, rs.Setup{CautiousRateW: coarseRateW, LoadHardLimitA: "16",
		Commissioned: "reached", Load: rs.LoadModel{RegisterStepWh: coarseStepWh}})
	r.SetSurplus(followW)
	r.Run(decisionEvery)
	moved := toMovement(t, r, 3)
	held := r.LevelW()
	r.ReplaceDevice("another device")
	r.SetSurplus(coarseSurplus)
	r.StickRegister(true)
	got := firstSlow(t, r, moved.At, nil)
	if w := r.LevelW(); w != held || !(held < 3600) {
		t.Fatalf("premise: the raise is refused: held %v W then %v W", held, w)
	}
	if due := stepTime(held); got < due || got > due+2*decisionEvery {
		t.Errorf("judged slow %v after the movement, want just after %v", got, due)
	}
}

// REQ-LATE-DEADLINE-001.C3: the urgency an overdue register raised can still
// drop on a movement one decision before the deadline, and is held on one at the
// deadline or after it.
func TestOverdueUrgencyDropsUpToTheDeadline(t *testing.T) {
	// The demand is a watt-hour more than the register shows at its eighth step,
	// and the register is let move at a chosen decision near the deadline.
	const targetWh = 2401.0
	deadlineIn := 50 * time.Minute // 12:50
	for _, c := range []struct {
		name  string
		at    time.Duration // of the movement, from the deadline
		drops bool
	}{{"a decision before", -decisionEvery, true}, {"at the deadline", 0, false}, {"a decision after", decisionEvery, false}} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, rs.Setup{CautiousRateW: coarseRateW, LoadHardLimitA: "16",
				Load:            rs.LoadModel{EnergyMeter: true, Yield: coarseYield, RegisterStepWh: coarseStepWh},
				Tuning:          map[string]string{"deadline_margin": "0s"},
				StandingDemands: []rs.Window{{Days: allDaysList, From: "12:00", Until: "20:00", TargetKWh: targetWh / 1000, Deadline: "12:50"}}})
			r.SetSurplus(coarseSurplus)
			r.Run(decisionEvery)
			toMovement(t, r, 2)
			r.StickRegister(true)
			// The register stops counting just past the step it is to show.
			for r.RegisterWh() < 8*coarseStepWh {
				r.Run(decisionEvery)
			}
			r.SetYield(0)
			by := r.Progress().Deadline
			if by.Sub(r.Epoch()) != deadlineIn {
				t.Fatalf("premise: the deadline is %v", by.Sub(r.Epoch()))
			}
			runTo(r, decisionEvery, by.Add(c.at-decisionEvery))
			if p := r.Progress(); !p.Urgent {
				t.Fatalf("premise: urgent until the movement: %+v", p)
			}
			r.StickRegister(false)
			r.Run(decisionEvery)
			p := r.Progress()
			if p.DeliveredWh != 8*coarseStepWh || !p.At.Equal(by.Add(c.at)) {
				t.Fatalf("premise: the movement is seen at %v: %+v", c.at, p)
			}
			if p.Urgent == c.drops {
				t.Errorf("urgent %v, want %v", p.Urgent, !c.drops)
			}
		})
	}
}

// REQ-LATEST-START-001.C4: a draw of zero ends the run, and the overdue
// register with it: once the load draws again it is back on its expected rate.
func TestADrawOfZeroEndsTheOverdueRun(t *testing.T) {
	r := coarseRig(t, 14400, "19:00", false)
	r.Run(decisionEvery)
	moved := toMovement(t, r, 3)
	r.StickRegister(true)
	firstSlow(t, r, moved.At, nil)
	r.Satisfy(true)
	r.Run(time.Minute)
	r.Satisfy(false)
	from := r.Progress().At
	for r.Progress().At.Sub(from) < time.Minute || r.DrawW() == 0 {
		if r.Progress().At.Sub(from) > 30*time.Minute {
			t.Fatal("never drew again")
		}
		r.Run(decisionEvery)
	}
	r.Run(time.Minute)
	if p := r.Progress(); p.Urgent || p.LatestStart.Before(predictedStart(r, p).Add(-time.Second)) {
		t.Errorf("drawing again it is still slow: latest start %v, predicted %v", p.LatestStart.Sub(r.Epoch()), predictedStart(r, p).Sub(r.Epoch()))
	}
}

// learnedAfterARun runs a demand on a load taken to need 7000 W, more than its
// 16 A give, commanded in steps of an amp, on a register that counts half of
// what it draws; ends the run; and reports whether its latest start is then the
// one a learned rate gives, far ahead of the one its full 16 A would. The
// reported voltage drops by wobble volts below and above 230 V, mostly above.
func learnedAfterARun(t *testing.T, surplus, wobble float64) (learned bool, levelW float64) {
	t.Helper()
	r := latestStartSetup{hours: 1.5, deadline: "19:00"}.rig(t, 0.5, rs.Setup{CautiousRateW: "7000", LoadHardLimitA: "16",
		StepA: "1", Tuning: map[string]string{"deadline_runs": "1"}, Load: rs.LoadModel{RegisterStepWh: coarseStepWh}})
	r.SetSurplus(surplus)
	for i := range int(time.Hour / decisionEvery) {
		if wobble > 0 {
			v := 230 + wobble
			if i/4%4 == 0 {
				v = 230 - wobble
			}
			r.SetVoltage(v)
		}
		r.Run(decisionEvery)
	}
	levelW = r.LevelW()
	r.SetVoltage(230)
	r.SetSurplus(0)
	r.Run(10 * time.Minute)
	if w := r.DrawW(); w != 0 {
		t.Fatalf("premise: the run has ended, drawing %v W", w)
	}
	p, k := r.Progress(), r.Params()
	full := p.Deadline.Add(-k.DeadlineMargin - time.Duration((p.TargetWh-p.DeliveredWh)/(16*230)*float64(time.Hour)))
	return p.LatestStart.Before(full.Add(-30 * time.Minute)), levelW
}

// REQ-LATEST-START-001.C2: a load's rate is learned unless the system left a
// whole step of it unused.
//   - Positive: commanded all it can be, its rate is learned, also while the
//     reported voltage wobbles so that the level sent is rounded down a step.
//   - Near-miss: commanded a step or more less, nothing is learned and the
//     cautious rate stands.
func TestALoadCommandedWithinAStepOfFullIsLearned(t *testing.T) {
	for _, c := range []struct {
		name            string
		surplus, wobble float64
		learned         bool
	}{
		{"all it can be commanded", coarseSurplus, 0, true},
		{"all it can be, the voltage wobbling", coarseSurplus, 0.7, true},
		{"a whole step or more less", 3500, 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			learned, w := learnedAfterARun(t, c.surplus, c.wobble)
			if !c.learned && !(w > 0 && w <= 15*230) {
				t.Fatalf("premise: commanded a step or more below its 16 A, at %v W", w)
			}
			if learned != c.learned {
				t.Errorf("learned %v, want %v", learned, c.learned)
			}
		})
	}
}

// REQ-LATEST-START-001.C4: a stuck register falls due on what was sent, a
// command rounded down to the load's step, and not on the command: a check's
// 2050 W is sent as 8 A, 1840 W.
func TestAStuckRegisterFallsDueOnTheLevelSent(t *testing.T) {
	const checkW, sentW = 2050.0, 8 * 230.0
	r := latestStartSetup{hours: 4, deadline: "19:00"}.rig(t, coarseYield, rs.Setup{CautiousRateW: coarseRateW, LoadHardLimitA: "16",
		StepA: "1", Load: rs.LoadModel{RegisterStepWh: coarseStepWh}})
	r.SetSurplus(coarseSurplus)
	r.Run(decisionEvery)
	moved := toMovement(t, r, 3)
	c := r.Claim()
	r.StickRegister(true)
	got := firstSlow(t, r, moved.At, func() { c.Command(checkW) })
	// One decision at the loop's own level may precede the check's first.
	if due := stepTime(sentW); got < due-2*decisionEvery || got > due+2*decisionEvery {
		t.Errorf("judged slow %v after the movement, want about %v (the command would give %v)", got, due, stepTime(checkW))
	}
}
