package reqscenario_test

import (
	"fmt"
	"math"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// The slower-run scenarios run a load held to 16 A (3680 W), from surplus, with
// an energy register that moves continuously, so a run's time is judged to the
// decision. The share of its draw the register counts is what it delivers, and
// each run ends when the load reports itself satisfied.

// ranRig is a demand for targetKWh by deadline, every day from 12:00, on a load
// whose rate is taken as cautiousW until it is known.
func ranRig(t *testing.T, cautiousW string, targetKWh float64, deadline string, mod ...func(*rs.Setup)) slowRig {
	t.Helper()
	setup := rs.Setup{CautiousRateW: cautiousW, LoadHardLimitA: "16", Load: rs.LoadModel{EnergyMeter: true},
		StandingDemands: []rs.Window{{Days: allDaysList, From: "12:00", Until: "00:00", TargetKWh: targetKWh, Deadline: deadline}}}
	for _, m := range mod {
		m(&setup)
	}
	r := rs.New(t, setup)
	r.SetSurplus(slowSurplusW)
	return slowRig{Rig: r, t: t, p: r.Params()}
}

// ran is one run of d with the load delivering rateW at its most, offered what
// surplusW gives.
func (s slowRig) ran(d time.Duration, surplusW, rateW float64) {
	s.t.Helper()
	s.SetYield(rateW / slowMostW * (1 + 1e-9))
	s.run(d, surplusW, slowMostW, 0)
}

// startsAt fails unless the latest start now is the one rateW gives.
func (s slowRig) startsAt(rateW float64, after string, lead ...time.Duration) {
	s.t.Helper()
	p := s.Progress()
	early := s.p.DeadlineMargin
	for _, d := range lead {
		early += d
	}
	want := p.Deadline.Add(-early - time.Duration((p.TargetWh-p.DeliveredWh)/rateW*float64(time.Hour)))
	if p.Urgent || !sameTime(p.LatestStart, want) {
		s.t.Errorf("%s: latest start %v (urgent %v), want the one at %v W, %v", after, p.LatestStart.Sub(s.Epoch()), p.Urgent, rateW, want.Sub(s.Epoch()))
	}
}

// expectsAt fails unless the finish shown, the load not drawing, is the one
// rateW gives.
func (s slowRig) expectsAt(rateW float64, after string) {
	s.t.Helper()
	p := s.Progress()
	want := p.At.Add(time.Duration((p.TargetWh - p.DeliveredWh) / rateW * float64(time.Hour)))
	if !sameTime(p.Expected, want) {
		s.t.Errorf("%s: expected finish %v, want the normal rule's %v", after, p.Expected.Sub(s.Epoch()), want.Sub(s.Epoch()))
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD, PER-OWNER-001.C7: one counted run slower
// than the rate in use moves the next latest start to the one its rate gives,
// while the expected finish shown before any live measurement stays as the
// normal rule gives it.
//   - Positive: one slow run, far fewer than the configured number.
//   - Near-miss: a run a control step short of the minimum changes nothing.
//   - Boundary: a run of exactly the minimum counts, and one at exactly the
//     rate in use leaves the latest start where it was.
func TestOneSlowerRunMovesTheNextLatestStart(t *testing.T) {
	t.Parallel()
	const cautiousW, slowW = 3600, 1840
	minRun := ranRig(t, "3600", 16, "23:30").p.DeadlineMinRun
	for _, c := range []struct {
		name   string
		d      time.Duration
		rateW  float64
		startW float64
	}{
		{"positive: a slow run", slowRun, slowW, slowW},
		{"near-miss: a step short of the minimum run", minRun - decisionEvery, slowW, cautiousW},
		{"boundary: exactly the minimum run", minRun, slowW, slowW},
		{"boundary: exactly the rate in use", slowRun, cautiousW, cautiousW},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := ranRig(t, "3600", 16, "23:30")
			if s.p.DeadlineRuns < 2 {
				t.Fatalf("premise: more than one run is configured before a rate is learned: %d", s.p.DeadlineRuns)
			}
			s.ran(c.d, slowSurplusW, c.rateW)
			s.startsAt(c.startW, "after one run")
			s.expectsAt(cautiousW, "after one run")
			if got := s.Alerts(); len(got) != 0 {
				t.Errorf("alerts %+v, want none", got)
			}
		})
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a slower run is believed at once on a
// load whose rate is already learned too, where the learned rate still holds
// the faster runs before it.
func TestOneSlowerRunMovesTheLatestStartOfALearnedLoad(t *testing.T) {
	t.Parallel()
	const slowW = 1840
	s := ranRig(t, "3000", 16, "23:30")
	for range s.p.DeadlineRuns {
		s.ran(slowRun, slowSurplusW, slowMostW)
	}
	s.startsAt(slowMostW, "after the configured number of normal runs")
	s.ran(slowRun, slowSurplusW, slowW)
	s.startsAt(slowW, "after one slow run of a learned load")
	// The finish shown keeps the normal rule, the mean of the latest runs.
	mean := (float64(s.p.DeadlineRuns-1)*slowMostW + slowW) / float64(s.p.DeadlineRuns)
	s.expectsAt(mean, "after one slow run of a learned load")
	if got := s.Alerts(); len(got) != 0 {
		t.Errorf("alerts %+v, want none", got)
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: offered less than one step
// under its most, a load counts as offered its most, so delivering less moves
// the latest start. The load is seen to apply a coarser step than configured,
// which holds its command less than one such step under the most.
func TestARunOfferedLessThanAStepUnderTheMostReadsAsSlower(t *testing.T) {
	t.Parallel()
	const slowW = 1840
	const most, offered, seenStepW = 15.5 * 230.0, 15 * 230.0, 230.0
	s := ranRig(t, "3600", 16, "23:30", func(u *rs.Setup) { u.LoadHardLimitA = "15.5" })
	// No earlier command, on the finer step, is left in force.
	s.SetSurplus(0)
	s.Run(2 * time.Minute)
	s.ApplySteps(seenStepW / 230)
	s.SetSurplus(slowSurplusW)
	s.SetYield(slowW / offered * (1 + 1e-9))
	s.Satisfy(false)
	s.Run(10 * time.Minute)
	if got := s.DrawW(); got != offered || !(got > most-seenStepW) {
		t.Fatalf("premise: the load is offered %v W, want %v W, less than one step under %v W: %s", got, offered, most, s.Reason())
	}
	s.Run(slowRun)
	s.Satisfy(true)
	s.Run(30 * time.Second)
	s.startsAt(slowW, "after a run offered less than a step under the most")
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a run whose timing uncertainty is above
// the limit changes nothing. On a 300 Wh register read every 75 s a run holding
// one measured step of a slow load is too uncertain, and one holding two is
// not.
func TestASlowerRunTooUncertainToCountChangesNothing(t *testing.T) {
	t.Parallel()
	const cautiousW, slowW = 3600, 1840
	hours := float64(coarseStepWh) / slowW
	step := time.Duration(hours * float64(time.Hour))
	for _, c := range []struct {
		name   string
		d      time.Duration
		startW float64
	}{
		{"near-miss: one measured step", 2*step + 2*time.Minute, cautiousW},
		{"positive: two measured steps", 3*step + 2*time.Minute, slowW},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := ranRig(t, "3600", 16, "23:30", func(u *rs.Setup) {
				u.Load = rs.LoadModel{EnergyMeter: true, RegisterStepWh: coarseStepWh, RegisterEvery: 75 * time.Second}
			})
			s.ran(c.d, slowSurplusW, slowW)
			if got := s.learnedW(); got < 0.95*c.startW || got > 1.05*c.startW {
				t.Errorf("the latest start allows %v W, want about %v W", got, c.startW)
			}
		})
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD, OBL-OBJECTIVE-001.C8: with a tight
// deadline one short tapering run makes the next occurrence start earlier, and
// raises no miss alert and shows no later finish.
func TestAShortTaperStartsTheNextOccurrenceEarlierWithoutAWarning(t *testing.T) {
	t.Parallel()
	const cautiousW, taperW, targetKWh = 3600, 1840, 5.4
	s := ranRig(t, "3600", targetKWh, "14:00")
	s.ran(s.p.DeadlineMinRun, slowSurplusW, taperW)

	// The next day, with no surplus: what draws is the grid, for the
	// deadline.
	next := s.Epoch().Add(24 * time.Hour)
	s.SetSurplus(0)
	runTo(s.Rig, decisionEvery, next.Add(-time.Minute))
	s.SetYield(1)
	s.Satisfy(false)
	from := len(s.Progresses())
	runTo(s.Rig, decisionEvery, next.Add(3*time.Hour))

	// At the cautious rate the load starts at 14:00 less the margin less
	// 1.5 h; the remembered taper asks for more than the two hours there are.
	cautious := next.Add(2*time.Hour - s.p.DeadlineMargin - time.Duration(targetKWh*1000/cautiousW*float64(time.Hour)))
	finish := next.Add(time.Duration(targetKWh * 1000 / cautiousW * float64(time.Hour)))
	first := true
	for _, p := range s.Progresses()[from:] {
		if p.At.Before(next) {
			continue
		}
		if first && (!p.Urgent || !p.At.Before(cautious)) {
			t.Errorf("at %v the next occurrence is %+v, want it urgent before the cautious latest start %v", p.At.Sub(next), p, cautious.Sub(next))
		}
		first = false
		if p.DeliveredWh < p.TargetWh && p.At.Before(p.Deadline) && (p.Expected.IsZero() || p.Expected.After(finish.Add(decisionEvery))) {
			t.Fatalf("at %v the finish shown is %v, want none later than the cautious %v", p.At.Sub(next), p.Expected.Sub(next), finish.Sub(next))
		}
	}
	if first {
		t.Fatal("no decision of the next occurrence")
	}
	for _, a := range s.Alerts() {
		if a.Kind == rs.DeadlineMissAlert && !a.Raised.Before(next) {
			t.Errorf("a miss alert was raised: %+v", a)
		}
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a faster rate waits for the configured
// number of runs, and a fast run after a slow one restores the normal rule
// only, never its own reading.
//   - Positive: one fast run does not move the latest start past the normal
//     rule's, after a slow run or with none.
//   - Near-miss: one run fewer than the configured number of fast runs leaves
//     the cautious default.
//   - Boundary: the run that completes the number brings the latest start to
//     the normal rule's.
func TestAFasterRunWaitsForTheConfiguredRuns(t *testing.T) {
	t.Parallel()
	const cautiousW, slowW, fastW = 3000, 1840, slowMostW
	t.Run("near-miss and boundary: fast runs only", func(t *testing.T) {
		s := ranRig(t, "3000", 16, "23:30")
		for i := 1; i < s.p.DeadlineRuns; i++ {
			s.ran(slowRun, slowSurplusW, fastW)
			s.startsAt(cautiousW, "one fast run fewer than the number")
		}
		s.ran(slowRun, slowSurplusW, fastW)
		s.startsAt(fastW, "the configured number of fast runs")
	})
	t.Run("a fast run after a slow one", func(t *testing.T) {
		s := ranRig(t, "3000", 16, "23:30")
		s.ran(slowRun, slowSurplusW, slowW)
		s.startsAt(slowW, "after the slow run")
		s.ran(slowRun, slowSurplusW, fastW)
		s.startsAt(cautiousW, "one fast run after the slow one")
	})
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a run held below the load's
// most, by surplus, by an import cap or by a shared limit, does not move the
// latest start earlier, after a slow run has moved it too.
//   - Positive: offered its most and delivering less, the load is followed down.
//   - Near-miss and boundary: offered one step under its most, it is not.
func TestARunHeldBelowTheMostDoesNotReadAsSlower(t *testing.T) {
	t.Parallel()
	const cautiousW, slowW, slowerW = 3600, 1840, 1000
	probe := ranRig(t, "3600", 16, "23:30").p
	under := slowMostW - probe.StepW
	// A site limit of 5750 W: what is left for the load beside the house's
	// draw, under an import cap, or beside a second load's, under the limit
	// the loads share.
	const limitA = 25
	const limitW = limitA * 230.0
	surplusHolds := func(w float64) func(slowRig) {
		return func(s slowRig) { s.SetSurplus(w) }
	}
	for _, c := range []struct {
		name string
		mod  func(*rs.Setup)
		// hold leaves the load offered one step under its most.
		hold func(slowRig)
		// minimum is whether a minimum power has the load draw with no surplus.
		minimum bool
	}{
		{"surplus", func(*rs.Setup) {}, surplusHolds(under + probe.ExportMarginW + 0.9*probe.StepW), false},
		{"import cap", func(u *rs.Setup) { u.ImportLimitW = fmt.Sprint(limitW) }, surplusHolds(under - limitW + probe.StepW/2), true},
		// The second load ranks higher and is held on its minimum power in two
		// windows, the run offered the most falling between them.
		{"shared limit", func(u *rs.Setup) {
			u.SecondLoad, u.SecondFirst, u.SiteHardLimitA = true, true, fmt.Sprint(limitA)
			for _, w := range [][2]string{{"12:00", "13:45"}, {"15:30", "17:15"}} {
				u.SecondDemands = append(u.SecondDemands, rs.Window{Days: allDaysList, From: w[0], Until: w[1], PowerW: limitW - under})
			}
		}, surplusHolds(0), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			mod := func(u *rs.Setup) {
				c.mod(u)
				if c.minimum {
					u.StandingDemands[0].PowerW = under
				}
			}
			s := ranRig(t, "3600", 12, "23:30", mod)
			held := func(rateW float64) {
				t.Helper()
				// No earlier, larger surplus is left for the load to start on.
				s.SetSurplus(0)
				s.Run(2 * time.Minute)
				c.hold(s)
				s.SetYield(rateW / under)
				s.Satisfy(false)
				for start := s.Elapsed(); s.DrawW() == 0 && s.Elapsed()-start < 10*time.Minute; {
					s.Run(decisionEvery)
				}
				s.Run(2 * time.Minute)
				if got := s.DrawW(); !(got > under-probe.StepW/2 && got < under+probe.StepW/2) {
					t.Fatalf("premise: the load draws %v W, want one step under its most, %v W: %s", got, under, s.Reason())
				}
				s.Run(slowRun)
				s.Satisfy(true)
				// With no surplus the load stops, or falls to its minimum, so
				// the next run starts afresh.
				s.SetSurplus(0)
				s.Run(2 * time.Minute)
			}
			// While the second load holds the room the start also leaves the
			// time it takes to give it up.
			var lead time.Duration
			if c.name == "shared limit" {
				lead = s.p.StartTime
			}
			held(slowerW)
			s.startsAt(cautiousW, "after a held run", lead)
			runTo(s.Rig, decisionEvery, s.Epoch().Add(2*time.Hour))
			s.ran(slowRun, slowSurplusW, slowW)
			s.startsAt(slowW, "offered its most and delivering less")
			runTo(s.Rig, decisionEvery, s.Epoch().Add(3*time.Hour+31*time.Minute))
			held(slowerW)
			s.startsAt(slowW, "after a held run following the slow one", lead)
		})
	}
}

// supportedRegister is the coarsest and rarest register a deadline is promised
// on (DEC-DEADLINE-REGISTER-STEPS-OF-100-WH-OR-FINER).
var supportedRegister = rs.LoadModel{EnergyMeter: true, RegisterStepWh: 100, RegisterEvery: 30 * time.Second}

// The shortest run and least energy the decision promises learning from.
const (
	supportedRun = 10 * time.Minute
	supportedWh  = 500
)

// supported is a demand on the supported register for a load held to limitA.
func supported(t *testing.T, cautiousW, limitA string, targetKWh float64) slowRig {
	t.Helper()
	return ranRig(t, cautiousW, targetKWh, "23:30", func(u *rs.Setup) {
		u.LoadHardLimitA, u.Load = limitA, supportedRegister
	})
}

// DEC-DEADLINE-REGISTER-STEPS-OF-100-WH-OR-FINER, OBL-OBJECTIVE-001.C8: on the
// supported register a load that has come to deliver more slowly than the rate
// in use is learned from one run, and each later reachable deadline is met.
//   - Positive: well slower, at the lowest running power and at a high draw.
func TestASlowerLoadOnASupportedRegisterMeetsLaterDeadlines(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, cautiousW, limitA string
		drawW, targetKWh        float64
	}{
		{"the lowest running power", "1380", "6", 6 * 230, 8},
		{"a high draw", "6000", "32", 32 * 230, 40},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := supported(t, c.cautiousW, c.limitA, c.targetKWh)
			trueW := 0.7 * c.drawW
			s.SetYield(0.7)
			d := max(supportedRun, time.Duration(supportedWh/trueW*float64(time.Hour))) + 2*time.Minute
			s.run(d, c.drawW+1000, c.drawW, 0)
			if got := s.learnedW(); math.Abs(got-trueW) > s.p.DeadlineTolerance*trueW {
				t.Fatalf("after one run the latest start allows %v W, want about %v W", got, trueW)
			}
			// From here only the grid, from the latest start.
			s.SetSurplus(0)
			s.Satisfy(false)
			for day := range 4 {
				runTo(s.Rig, decisionEvery, s.Epoch().Add(time.Duration(day)*24*time.Hour+12*time.Hour+time.Minute))
				outs := s.Outcomes()
				if len(outs) != day+1 || !outs[day].Met {
					t.Fatalf("day %d: outcomes %+v, want each deadline met", day+1, outs)
				}
			}
		})
	}
}

// DEC-DEADLINE-REGISTER-STEPS-OF-100-WH-OR-FINER: the shortest run promised.
//   - Near-miss: a run a control step short of the configured minimum run
//     teaches nothing, and the next latest start is at the rate in use.
//   - Boundary: a run of exactly 10 minutes and at least 500 Wh teaches.
func TestTheShortestRunOnASupportedRegisterThatTeaches(t *testing.T) {
	t.Parallel()
	const cautiousW, slowW = 3600, 0.85 * slowMostW
	minRun := supported(t, "3600", "16", 16).p.DeadlineMinRun
	if wh := slowW * supportedRun.Hours(); wh < supportedWh {
		t.Fatalf("premise: the run delivers %v Wh, under %v", wh, supportedWh)
	}
	for _, c := range []struct {
		name    string
		d       time.Duration
		teaches bool
	}{{"near-miss", minRun - decisionEvery, false}, {"boundary", supportedRun, true}} {
		t.Run(c.name, func(t *testing.T) {
			s := supported(t, "3600", "16", 16)
			s.ran(c.d, slowSurplusW, slowW)
			if !c.teaches {
				s.startsAt(cautiousW, "after a run under the minimum")
				return
			}
			if got := s.learnedW(); math.Abs(got-slowW) > s.p.DeadlineTolerance*slowW {
				t.Errorf("after the run the latest start allows %v W, want about %v W", got, slowW)
			}
		})
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD, PER-OWNER-001.C7, OBL-OBJECTIVE-001.C8,
// JRN-UNATTENDED-DAY-001.C5: a load that comes to deliver more slowly while it
// runs only on held-back surplus is not yet seen to, so the first deadline that
// needs it at full power is missed, once: the next ones are met.
func TestASlowdownOnHeldBackRunsCostsOneDeadline(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		yield   float64
		surplus []float64 // each day's surplus
		missed  int       // the day whose deadline is missed
	}{
		{"surplus days, then none", 0.5, []float64{2500, 2500, 2500, 0, 0, 0}, 3},
		{"surplus days, then weaker ones", 0.7, []float64{2500, 2500, 1400, 1400, 1400, 0}, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := supported(t, "3600", "16", 8)
			s.SetYield(c.yield)
			for day, w := range c.surplus {
				s.SetSurplus(w)
				s.Satisfy(false)
				runTo(s.Rig, decisionEvery, s.Epoch().Add(time.Duration(day)*24*time.Hour+23*time.Hour+31*time.Minute))
				outs := s.Outcomes()
				if len(outs) != day+1 || outs[day].Met == (day == c.missed) {
					t.Fatalf("day %d: outcomes %+v, want only day %d missed", day+1, outs, c.missed+1)
				}
			}
		})
	}
}

// REQ-TIME-TO-TARGET-001.C2: on the supported register, with runs of 500 Wh and
// 10 minutes or more, the prediction for a load whose true rate differs from
// the cautious default is within the tolerance after the configured number of
// runs.
//   - Positive: a load several times the default and one slower than it.
//   - Near-miss: a load faster than the default by a little more than the
//     tolerance is outside it after one run fewer.
//   - Boundary: a load exactly the tolerance from the default is within it.
//
// Both the latest start and the finish shown are judged: the latest start
// also allows for the latest run alone, so only the finish shows the mean a
// slower load has been learned at.
func TestPredictionConvergesOnASupportedRegister(t *testing.T) {
	t.Parallel()
	probe := supported(t, "2000", "16", 16).p
	const rate = 2000.0
	tol := probe.DeadlineTolerance
	for _, c := range []struct {
		name                        string
		cautiousW, targetKWh, trueW float64
		early                       bool // within tolerance after one run fewer than the number
	}{
		// A lower default, and a target it can still reach by the deadline.
		{"positive: several times the default", 1000, 8, slowMostW, false},
		{"positive: slower than the default", rate, 12, 0.6 * rate, true},
		{"near-miss: a little faster than the tolerance", rate, 12, rate * (1 + tol) * 1.05, false},
		{"boundary: exactly the tolerance from the default", rate, 12, rate * (1 + tol), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := supported(t, fmt.Sprint(c.cautiousW), "16", c.targetKWh)
			// The finish shown keeps the cautious default until the configured
			// number of runs, then the mean of them.
			shown := func(want bool, after string) {
				t.Helper()
				p := s.Progress()
				predicted := p.Expected.Sub(p.At)
				truth := time.Duration((p.TargetWh - p.DeliveredWh) / c.trueW * float64(time.Hour))
				if got := !p.Expected.IsZero() && math.Abs(float64(predicted-truth)) <= tol*float64(truth)*(1+1e-9); got != want {
					t.Errorf("%s: finish shown in %v against the true %v: within %v, want %v", after, predicted, truth, got, want)
				}
			}
			check := func(want bool, after string) {
				t.Helper()
				p := s.Progress()
				predicted := p.Deadline.Add(-s.p.DeadlineMargin).Sub(p.LatestStart)
				truth := time.Duration((p.TargetWh - p.DeliveredWh) / c.trueW * float64(time.Hour))
				if got := math.Abs(float64(predicted-truth)) <= tol*float64(truth)*(1+1e-9); p.Urgent || got != want {
					t.Errorf("%s: predicted %v against the true %v (urgent %v): within %v, want %v", after, predicted, truth, p.Urgent, got, want)
				}
			}
			d := max(supportedRun, time.Duration(supportedWh/c.trueW*float64(time.Hour))) + time.Minute
			for i := 1; i < s.p.DeadlineRuns; i++ {
				s.ran(d, slowSurplusW, c.trueW)
			}
			check(c.early, "one run fewer than the number")
			shown(math.Abs(c.cautiousW-c.trueW) <= tol*c.cautiousW*(1+1e-9), "one run fewer than the number")
			s.ran(d, slowSurplusW, c.trueW)
			check(true, "after the configured runs")
			shown(true, "after the configured runs")
		})
	}
}
