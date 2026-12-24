package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// offEdgeMargin is the deadline margin the latest-start scenarios configure: a
// quarter of an hour and half a decision step.
const offEdgeMargin = 15*time.Minute + decisionEvery/2

// latestStartSetup is the demand the latest-start scenarios use: a standing
// demand from the rig's epoch, surplus only, for hours of the cautious rate's
// energy by the deadline (hh:mm), its window running to the evening.
type latestStartSetup struct {
	hours    float64 // the energy asked for, in hours at the cautious rate
	deadline string
}

func (s latestStartSetup) rig(t *testing.T, yield float64, extra rs.Setup) *rs.Rig {
	t.Helper()
	probe := rs.New(t, rs.Setup{CautiousRateW: extra.CautiousRateW})
	rate := probe.Params().CautiousRateW
	extra.Load.EnergyMeter, extra.Load.Yield = true, yield
	// The margin is set so that no latest start falls on a decision: the program
	// works a latest start out in floating point, and one that lands on the very
	// edge of a decision would be at it or a step past it by rounding alone.
	if extra.Tuning == nil {
		extra.Tuning = map[string]string{}
	}
	extra.Tuning["deadline_margin"] = offEdgeMargin.String()
	extra.StandingDemands = []rs.Window{{Days: allDaysList, From: "12:00", Until: "20:00", TargetKWh: s.hours * rate / 1000, Deadline: s.deadline}}
	return rs.New(t, extra)
}

// firstUrgent is the first decision at which the load's demand was urgent, and
// the progress the decision before it showed.
func firstUrgent(r *rs.Rig) (at time.Time, before rs.Progress, ok bool) {
	var prev rs.Progress
	for _, p := range r.Progresses() {
		if p.Urgent {
			return p.At, prev, true
		}
		prev = p
	}
	return time.Time{}, rs.Progress{}, false
}

// REQ-LATEST-START-001.C1: energy delivered from surplus before the latest
// start moves the latest start later by the time it saves, which is the energy
// over the load's predicted rate.
//   - Positive: with surplus delivering energy before the original latest start
//     the load is not drawing from the grid at that moment, and the demand goes
//     urgent at the shifted latest start, within a decision step of it.
//   - Near-miss: the same day without surplus draws from the grid at the
//     original latest start, and not a step before it.
//   - Boundary: the decision before urgency began is short of the shifted latest
//     start and the one at which it began is at or past it, the shift being the
//     energy delivered over the predicted rate.
func TestSurplusDeliveredEnergyDelaysTheLatestStart(t *testing.T) {
	t.Parallel()
	s := latestStartSetup{hours: 1, deadline: "14:00"}
	rate := s.rig(t, 1, rs.Setup{}).Params()
	surplusW := 2 * rate.CautiousRateW
	margin := rate.DeadlineMargin
	if margin%decisionEvery == 0 {
		t.Fatalf("the scenario's premise is a margin off the decision edge: %v", margin)
	}
	epoch := rs.New(t, rs.Setup{}).Epoch()
	deadline := epoch.Add(2 * time.Hour)
	original := deadline.Add(-time.Hour - margin) // the deadline less an hour at the cautious rate, less the margin
	atOriginal := decisionAtOrAfter(epoch, decisionEvery, original)
	const surplusFor = 20 * time.Minute

	run := func(t *testing.T, surplus bool) (r *rs.Rig, step time.Duration, delivered float64) {
		r = s.rig(t, 1, rs.Setup{})
		if surplus {
			r.SetSurplus(surplusW)
		}
		r.Run(surplusFor)
		r.SetSurplus(0)
		step = decisionStep(t, r)
		runTo(r, step, original.Add(-time.Minute))
		delivered = r.RegisterWh()
		runTo(r, step, original.Add(time.Hour))
		return r, step, delivered
	}
	t.Run("positive: surplus energy moves the latest start later, so the grid is not drawn from at the original one", func(t *testing.T) {
		r, _, e := run(t, true)
		if e < 100 {
			t.Fatalf("the scenario's premise is surplus energy before the original latest start: %v Wh", e)
		}
		shifted := original.Add(time.Duration(e / rate.CautiousRateW * float64(time.Hour)))
		if p, ok := progressAt(r, atOriginal); !ok || p.Urgent || !sameTime(p.LatestStart, shifted) || levelAt(r, atOriginal.Sub(epoch)) != 0 || r.Params().FloorW <= 0 {
			t.Errorf("at the original latest start: %+v (seen %v) commanded %v W, want not urgent, off, the latest start moved to %v", p, ok, levelAt(r, atOriginal.Sub(epoch)), shifted)
		}
	})
	t.Run("boundary: urgency begins at the first decision at or past the shifted latest start, the one before is short of it", func(t *testing.T) {
		r, step, e := run(t, true)
		shifted := original.Add(time.Duration(e / rate.CautiousRateW * float64(time.Hour)))
		if shifted.Sub(epoch)%step == 0 {
			t.Fatalf("the scenario's premise is a shifted latest start off the decision edge: %v", shifted.Sub(epoch))
		}
		u, before, ok := firstUrgent(r)
		if !ok || u.Before(shifted) || !u.Before(shifted.Add(step)) || !sameTime(before.LatestStart, shifted) || !before.At.Add(step).Equal(u) || before.Urgent {
			t.Errorf("urgent from %v (seen %v), want the first decision at or after the shifted latest start %v, one step after %v", u.Sub(epoch), ok, shifted.Sub(epoch), before.At.Sub(epoch))
		}
		if c, ok := firstRaiseFrom(r, epoch.Add(surplusFor+10*time.Minute)); !ok || !c.At.Equal(u) || c.W <= rate.FloorW {
			t.Errorf("the grid draw began with %+v (seen %v), want it commanded at the decision urgency began, %v", c, ok, u.Sub(epoch))
		}
	})
	t.Run("near-miss: with no surplus the grid is drawn from at the original latest start, and not a step before", func(t *testing.T) {
		r, step, e := run(t, false)
		if e != 0 {
			t.Fatalf("the scenario's premise is no surplus energy: %v Wh", e)
		}
		u, before, ok := firstUrgent(r)
		if !ok || !u.Equal(atOriginal) || !before.At.Equal(atOriginal.Add(-step)) || before.Urgent || !sameTime(before.LatestStart, original) {
			t.Errorf("urgent from %v (seen %v), want exactly the original latest start %v, not a step before", u.Sub(epoch), ok, original.Sub(epoch))
		}
		if c, ok := firstRaiseFrom(r, epoch); !ok || !c.At.Equal(atOriginal) || c.W <= rate.FloorW {
			t.Errorf("the grid draw began with %+v (seen %v), want it commanded at the original latest start %v", c, ok, original.Sub(epoch))
		}
	})
}

// REQ-LATEST-START-001.C2: when the load progresses more slowly than predicted
// the latest start moves earlier and the demand becomes urgent no later than
// the new latest start. The load meters the share of its draw that yield says,
// so the energy it delivers lags what its draw predicts.
//   - Positive: with the load delivering a quarter of what its draw predicts the
//     latest start, once its pace is known, is earlier than the one the
//     predicted rate gives, by what the slower pace implies, and the demand
//     turns urgent earlier than a normal-rate run's on the same day.
//   - Near-miss: the normal-rate run's latest start is unchanged: it is the one
//     the predicted rate gives, in the run and after it.
//   - Boundary: urgency begins at the first decision at or past the new latest
//     start; the decision before it is short of it.
func TestASlowerThanPredictedLoadTurnsUrgentEarlier(t *testing.T) {
	t.Parallel()
	s := latestStartSetup{hours: 1, deadline: "15:00"}
	const slow, runFor = 0.25, 20 * time.Minute
	rate := s.rig(t, 1, rs.Setup{}).Params()
	epoch := rs.New(t, rs.Setup{}).Epoch()
	deadline := epoch.Add(3 * time.Hour)
	targetWh := s.hours * rate.CautiousRateW
	// cautious is the latest start the predicted rate gives with energy wh delivered.
	cautious := func(wh float64) time.Time {
		return deadline.Add(-rate.DeadlineMargin - time.Duration((targetWh-wh)/rate.CautiousRateW*float64(time.Hour)))
	}
	type result struct {
		r           *rs.Rig
		step        time.Duration
		inRun       rs.Progress // the decision ten minutes in, the run counting its pace
		inRunWh     float64
		inRunDrawW  float64
		finalWh     float64
		finalLatest time.Time
		urgentAt    time.Time
		before      rs.Progress
	}
	run := func(t *testing.T, yield float64) result {
		r := s.rig(t, yield, rs.Setup{})
		r.SetSurplus(2 * rate.CautiousRateW)
		r.Run(10 * time.Minute)
		step := decisionStep(t, r)
		res := result{r: r, step: step, inRunWh: r.RegisterWh(), inRunDrawW: r.DrawW()}
		res.inRun = r.Progress()
		r.Run(runFor - 10*time.Minute)
		r.SetSurplus(0)
		runTo(r, step, epoch.Add(runFor+10*time.Minute))
		res.finalWh = r.RegisterWh()
		res.finalLatest = cautious(res.finalWh)
		runTo(r, step, res.finalLatest.Add(10*time.Minute))
		var ok bool
		if res.urgentAt, res.before, ok = firstUrgent(r); !ok {
			t.Fatalf("yield %v: the demand never turned urgent", yield)
		}
		return res
	}
	normal, slowRun := run(t, 1), run(t, slow)
	t.Run("positive: slow progress puts the latest start earlier and the demand urgent earlier", func(t *testing.T) {
		pace := slow * slowRun.inRunDrawW
		want := deadline.Add(-rate.DeadlineMargin - time.Duration((targetWh-slowRun.inRunWh)/pace*float64(time.Hour)))
		if got := slowRun.inRun.LatestStart; !sameTime(got, want) || !got.Before(cautious(slowRun.inRunWh).Add(-time.Hour)) {
			t.Errorf("ten minutes in, the latest start is %v, want %v (at the pace of %v W), well before the %v the predicted rate gives", got.Sub(epoch), want.Sub(epoch), pace, cautious(slowRun.inRunWh).Sub(epoch))
		}
		if !slowRun.urgentAt.Before(normal.urgentAt) {
			t.Errorf("the slow load turned urgent at %v, the normal-rate load at %v, want the slow one first", slowRun.urgentAt.Sub(epoch), normal.urgentAt.Sub(epoch))
		}
		if delay, saved := normal.urgentAt.Sub(slowRun.urgentAt), time.Duration((normal.finalWh-slowRun.finalWh)/rate.CautiousRateW*float64(time.Hour)); delay < saved-normal.step || delay > saved+normal.step {
			t.Errorf("the slow load turned urgent %v earlier, want the energy it did not deliver over the predicted rate, %v", delay, saved)
		}
	})
	t.Run("near-miss: a normal-rate load's latest start is the one the predicted rate gives", func(t *testing.T) {
		if got, want := normal.inRun.LatestStart, cautious(normal.inRunWh); !sameTime(got, want) {
			t.Errorf("ten minutes in, the latest start is %v, want %v", got.Sub(epoch), want.Sub(epoch))
		}
		if !sameTime(normal.before.LatestStart, normal.finalLatest) {
			t.Errorf("after the run the latest start is %v, want %v", normal.before.LatestStart.Sub(epoch), normal.finalLatest.Sub(epoch))
		}
	})
	t.Run("boundary: urgency begins at the first decision at or past the new latest start", func(t *testing.T) {
		for _, c := range []struct {
			name string
			res  result
		}{{"slow", slowRun}, {"normal", normal}} {
			want := decisionAtOrAfter(epoch, c.res.step, c.res.finalLatest)
			if c.res.finalLatest.Sub(epoch)%c.res.step == 0 {
				t.Fatalf("%s: the scenario's premise is a latest start off the decision edge", c.name)
			}
			if !c.res.urgentAt.Equal(want) || c.res.before.Urgent || !c.res.before.At.Equal(want.Add(-c.res.step)) || !sameTime(c.res.before.LatestStart, c.res.finalLatest) {
				t.Errorf("%s: urgent from %v, the decision before %+v, want urgent from %v with the latest start at %v", c.name, c.res.urgentAt.Sub(epoch), c.res.before, want.Sub(epoch), c.res.finalLatest.Sub(epoch))
			}
		}
	})
}

// REQ-LATEST-START-001.C3: the latest start allows for the draw the load can
// receive within its hard limits and any import cap, and for device protections
// that can delay its start.
//   - Positive: an import cap or a site hard limit below the load's predicted
//     rate puts the latest start earlier by what the lower draw implies, and
//     urgency begins earlier than without it; a minimum off time still to pass
//     puts it earlier by the time that remains.
//   - Near-miss: a hard limit equal to the predicted rate leaves it where it
//     was; once the minimum off time has passed it is where it was; an import
//     cap just sufficient to deliver the target by its deadline meets it.
//   - Boundary: a hard limit one step below the predicted rate, and an import
//     cap one step short of what delivers the target by its deadline, which
//     misses it.
func TestLatestStartAllowsForWhatCanBeDrawn(t *testing.T) {
	t.Parallel()
	s := latestStartSetup{hours: 1, deadline: "15:00"}
	base := rs.Setup{CautiousRateW: "4140"}
	p0 := s.rig(t, 1, base).Params()
	epoch := rs.New(t, rs.Setup{}).Epoch()
	deadline := epoch.Add(3 * time.Hour)
	targetWh := s.hours * p0.CautiousRateW
	latestAt := func(drawW float64) time.Time {
		return deadline.Add(-p0.DeadlineMargin - time.Duration(targetWh/drawW*float64(time.Hour)))
	}
	reported := func(set rs.Setup, capW float64) rs.Progress {
		r := s.rig(t, 1, set)
		r.PeakCap(capW)
		r.Run(time.Minute)
		return r.Progress()
	}
	step := p0.StepW
	t.Run("positive: an import cap below the predicted rate puts the latest start earlier", func(t *testing.T) {
		capW := p0.CautiousRateW / 2
		if p := reported(base, capW); !sameTime(p.LatestStart, latestAt(capW)) || !p.LatestStart.Before(latestAt(p0.CautiousRateW)) {
			t.Errorf("under a cap of %v W the latest start is %v, want %v (uncapped %v)", capW, p.LatestStart.Sub(epoch), latestAt(capW).Sub(epoch), latestAt(p0.CautiousRateW).Sub(epoch))
		}
		r := s.rig(t, 1, base)
		r.PeakCap(capW)
		r.Run(latestAt(capW).Sub(epoch) + time.Minute)
		capped, _, ok := firstUrgent(r)
		uncapped := latestAt(p0.CautiousRateW)
		if !ok || capped.Before(latestAt(capW)) || !capped.Before(uncapped) || capped.Sub(latestAt(capW)) > decisionEvery {
			t.Errorf("capped urgency began at %v (seen %v), want at the capped latest start %v, before the uncapped %v", capped.Sub(epoch), ok, latestAt(capW).Sub(epoch), uncapped.Sub(epoch))
		}
	})
	t.Run("positive and boundary: a site hard limit below the predicted rate puts it earlier, one equal to it does not", func(t *testing.T) {
		for _, c := range []struct {
			name   string
			amps   string
			limitW float64
			moved  bool
		}{{"equal to the rate", "18", 0, false}, {"a step below the rate", "17", 0, true}, {"further below", "16", 0, true}} {
			set := base
			set.SiteHardLimitA = c.amps
			limitW := s.rig(t, 1, set).Params().SiteLimitW
			want := latestAt(min(limitW, p0.CautiousRateW))
			p := reported(set, 0)
			if !sameTime(p.LatestStart, want) || (p.LatestStart.Before(latestAt(p0.CautiousRateW))) != c.moved {
				t.Errorf("a limit %s (%v W): latest start %v, want %v, moved earlier %v", c.name, limitW, p.LatestStart.Sub(epoch), want.Sub(epoch), c.moved)
			}
		}
	})
	t.Run("near-miss and boundary: an import cap just sufficient meets the deadline, one step short misses it", func(t *testing.T) {
		late := dlWindow("13:30", "13:00", 0)
		setup := func(target, capW float64) *rs.Rig {
			late.TargetKWh = target / 1000
			r := rs.New(t, rs.Setup{Load: rs.LoadModel{EnergyMeter: true}, StandingDemands: []rs.Window{late}})
			r.PeakCap(capW)
			return r
		}
		sufficient := p0.FloorW + 10*step
		probe := setup(99000, sufficient)
		probe.Run(time.Minute)
		first, ok := firstRaiseFrom(probe, probe.Epoch())
		if !ok || !near(probe.DrawW(), sufficient, 1e-6) {
			t.Fatalf("setup: the capped load draws %v W (first command %+v), want %v W", probe.DrawW(), first, sufficient)
		}
		// A target the sufficient cap delivers with half a step of its draw to spare.
		target := (sufficient - step/2) * deadline.Add(-2*time.Hour).Sub(first.At).Hours()
		for _, c := range []struct {
			name string
			capW float64
			met  bool
		}{{"just sufficient", sufficient, true}, {"one step short", sufficient - step, false}} {
			r := setup(target, c.capW)
			r.Run(100 * time.Minute) // past the window's end, when an unmet occurrence is closed
			got := r.Outcomes()
			if len(got) != 1 || got[0].Met != c.met {
				t.Errorf("a cap %s (%v W): outcomes %+v, want met %v", c.name, c.capW, got, c.met)
			}
		}
	})
	t.Run("positive and near-miss: a minimum off time still to pass puts the latest start earlier by what remains, none once it has passed", func(t *testing.T) {
		const off = 10 * time.Minute
		r := s.rig(t, 1, rs.Setup{Protections: map[string]string{"min_off": off.String()}})
		r.SetSurplus(2 * r.Params().CautiousRateW)
		r.Run(10 * time.Minute)
		r.SetSurplus(0)
		runTo(r, decisionEvery, epoch.Add(25*time.Minute))
		stopped, ok := lastStop(r)
		if !ok {
			t.Fatal("the load was never stopped")
		}
		wh := r.RegisterWh()
		pm := r.Params()
		plain := deadline.Add(-pm.DeadlineMargin - time.Duration((s.hours*pm.CautiousRateW-wh)/pm.CautiousRateW*float64(time.Hour)))
		for _, at := range []time.Duration{decisionEvery, 2 * time.Minute, off - decisionEvery, off, off + decisionEvery, off + 2*time.Minute} {
			pr, seen := progressAt(r, stopped.Add(at))
			if !seen {
				t.Fatalf("no decision at %v after the stop", at)
			}
			// The off time runs from when the stop is seen, within a step of the command.
			left := plain.Sub(pr.LatestStart)
			lo, hi := max(off-at-decisionEvery, 0), max(off-at+decisionEvery, 0)
			if left < lo-time.Millisecond || left > hi+time.Millisecond {
				t.Errorf("%v after the stop the latest start is %v earlier than without the off time, want between %v and %v", at, left, lo, hi)
			}
		}
	})
}

// lastStop is when the load was last commanded off after running, and whether
// it ever was.
func lastStop(r *rs.Rig) (time.Time, bool) {
	cs, at, ok := r.Changes(), time.Time{}, false
	for i := 1; i < len(cs); i++ {
		if cs[i].W == 0 && cs[i-1].W > 0 {
			at, ok = cs[i].At, true
		}
	}
	return at, ok
}

// REQ-LATEST-START-001.C2: when the load progresses more slowly than predicted
// the latest start moves earlier and the demand becomes urgent no later than
// the new latest start, while the load is still running. A load's pace is known
// only once its run has counted the configured minimum run, so the pace-based
// latest start is first judged at the decision at which that happens.
//   - Positive: a load delivering a quarter of its draw, with surplus flowing
//     past the slow pace's latest start, turns urgent at the decision at which
//     its pace is first known, while it is still running; the decision before,
//     still on the predicted rate, is not urgent.
//   - Near-miss: a target that puts the pace-based latest start half a decision
//     step after that decision keeps the load not urgent while it keeps running
//     at that pace; a normal-rate load in the same setting stays on the
//     predicted rate's latest start.
//   - Boundary: a target that puts the pace-based latest start half a decision
//     step before that decision turns urgent at it.
func TestASlowLoadStillRunningTurnsUrgentAtThePaceBasedLatestStart(t *testing.T) {
	t.Parallel()
	const slow = 0.25
	s := latestStartSetup{hours: 2, deadline: "15:00"}
	probe := s.rig(t, slow, rs.Setup{})
	rate := probe.Params()
	surplusW := 2 * rate.CautiousRateW
	epoch := probe.Epoch()
	deadline := epoch.Add(3 * time.Hour)

	type result struct {
		r          *rs.Rig
		step       time.Duration
		knownAt    time.Time   // the decision at which the load's pace is first known
		before, at rs.Progress // the decisions before it and at it
		wh, drawW  float64     // the energy at that decision and the draw before it
		firstOn    time.Time
		targetWh   float64
		after      []rs.Progress // the decisions in the half hour after it
	}
	// run drives a load with surplus flowing to the decision at which its pace is
	// first known, then for half an hour more, and reports what the program showed.
	run := func(t *testing.T, yield float64, hours float64) result {
		t.Helper()
		r := latestStartSetup{hours: hours, deadline: s.deadline}.rig(t, yield, rs.Setup{})
		r.SetSurplus(surplusW)
		r.Run(decisionEvery)
		res := result{r: r, step: decisionStep(t, r), targetWh: hours * rate.CautiousRateW}
		on, ok := firstRaiseFrom(r, epoch)
		for ; !ok && r.Elapsed() < 10*time.Minute; on, ok = firstRaiseFrom(r, epoch) {
			r.Run(res.step)
		}
		if !ok {
			t.Fatal("the load was never started from surplus")
		}
		res.firstOn = on.At
		// The pace is known at the first decision at which the run has counted
		// the minimum run: the first decision that long after the load began.
		res.knownAt = decisionAtOrAfter(epoch, res.step, res.firstOn.Add(rate.DeadlineMinRun))
		if res.knownAt.Sub(epoch)%res.step != 0 {
			t.Fatalf("the pace is known off a decision edge: %v", res.knownAt.Sub(epoch))
		}
		runTo(r, res.step, res.knownAt.Add(-res.step))
		res.before, res.drawW = r.Progress(), r.DrawW() // the draw the load's pace was reached at
		runTo(r, res.step, res.knownAt)
		res.at, res.wh = r.Progress(), r.RegisterWh()
		runTo(r, res.step, res.knownAt.Add(30*time.Minute))
		for _, p := range r.Progresses() {
			if p.At.After(res.knownAt) {
				res.after = append(res.after, p)
			}
		}
		return res
	}
	// predicted is the latest start the predicted rate gives with wh delivered.
	predicted := func(targetWh, wh float64) time.Time {
		return deadline.Add(-rate.DeadlineMargin - time.Duration((targetWh-wh)/rate.CautiousRateW*float64(time.Hour)))
	}
	// aimed is the target, in hours at the cautious rate, that puts the pace-based
	// latest start the given time after the decision at which the pace is known,
	// for a load delivering slow of the draw it had then.
	big := run(t, slow, s.hours)
	pace := slow * big.drawW
	aimed := func(after time.Duration) float64 {
		wh := big.wh + pace*(deadline.Add(-rate.DeadlineMargin).Sub(big.knownAt.Add(after))).Hours()
		return wh / rate.CautiousRateW
	}

	t.Run("positive: the load turns urgent at the decision at which its pace is known, while it runs and surplus flows", func(t *testing.T) {
		res := big
		if !res.knownAt.Equal(res.firstOn.Add(rate.DeadlineMinRun)) {
			t.Errorf("the pace is known at %v, want exactly the minimum run %v after the load began at %v", res.knownAt.Sub(epoch), rate.DeadlineMinRun, res.firstOn.Sub(epoch))
		}
		u, before, ok := firstUrgent(res.r)
		if !ok || !u.Equal(res.knownAt) || before.Urgent || !before.At.Equal(res.knownAt.Add(-res.step)) {
			t.Errorf("urgent from %v (seen %v), want the decision at which the pace is known, %v, with the one before not urgent: %+v", u.Sub(epoch), ok, res.knownAt.Sub(epoch), before)
		}
		if want := predicted(res.targetWh, res.wh); res.before.LatestStart.Before(res.knownAt) || res.before.LatestStart.Sub(want) > 2*time.Minute || want.Sub(res.before.LatestStart) > 2*time.Minute {
			t.Errorf("the decision before shows a latest start of %v, want the predicted rate's, about %v, after the decision", res.before.LatestStart.Sub(epoch), want.Sub(epoch))
		}
		if want := deadline.Add(-rate.DeadlineMargin - time.Duration((res.targetWh-res.wh)/pace*float64(time.Hour))); !sameTime(res.at.LatestStart, want) || res.at.LatestStart.After(res.knownAt) {
			t.Errorf("at the decision the latest start is %v, want %v at the pace of %v W, not after the decision %v", res.at.LatestStart.Sub(epoch), want.Sub(epoch), pace, res.knownAt.Sub(epoch))
		}
		if !res.at.Urgent || res.drawW <= 0 || res.r.Progress().At.Before(res.knownAt) {
			t.Errorf("the load draws %v W at the decision, want it still running", res.drawW)
		}
		if c, ok := firstRaiseFrom(res.r, res.knownAt); !ok || !c.At.Equal(res.knownAt) || c.W <= surplusW {
			t.Errorf("urgency began with %+v (seen %v), want the load commanded above the %v W of surplus at the decision, %v", c, ok, surplusW, res.knownAt.Sub(epoch))
		}
	})
	t.Run("boundary: a pace-based latest start half a step before the decision is urgent at it", func(t *testing.T) {
		res := run(t, slow, aimed(-big.step/2))
		u, before, ok := firstUrgent(res.r)
		if !ok || !u.Equal(res.knownAt) || before.Urgent || !sameTime(res.at.LatestStart, res.knownAt.Add(-res.step/2)) {
			t.Errorf("urgent from %v (seen %v), latest start at the decision %v, want urgent at %v with the latest start half a step before it", u.Sub(epoch), ok, res.at.LatestStart.Sub(epoch), res.knownAt.Sub(epoch))
		}
	})
	t.Run("boundary: a pace-based latest start exactly at the decision is urgent at it", func(t *testing.T) {
		// The target is in hours as a float, so the latest start lands a few
		// nanoseconds either side of the aim; find the aim at which it is exactly the
		// decision.
		for off := -8 * time.Nanosecond; off <= 8*time.Nanosecond; off += time.Nanosecond {
			res := run(t, slow, aimed(off))
			if !res.at.LatestStart.Equal(res.knownAt) {
				continue
			}
			u, before, ok := firstUrgent(res.r)
			if !ok || !u.Equal(res.knownAt) || before.Urgent {
				t.Errorf("urgent from %v (seen %v) with the latest start exactly at the decision, want urgent at %v and not the decision before", u.Sub(epoch), ok, res.knownAt.Sub(epoch))
			}
			return
		}
		t.Fatal("no target puts the pace-based latest start exactly at the decision")
	})
	t.Run("near-miss: a pace-based latest start half a step after the decision keeps the load not urgent while it runs", func(t *testing.T) {
		res := run(t, slow, aimed(big.step/2))
		if !sameTime(res.at.LatestStart, res.knownAt.Add(res.step/2)) {
			t.Fatalf("the scenario's premise is a latest start half a step after the decision: %v, want %v", res.at.LatestStart.Sub(epoch), res.knownAt.Add(res.step/2).Sub(epoch))
		}
		if _, _, ok := firstUrgent(res.r); ok {
			t.Errorf("the load turned urgent, want it not urgent while it keeps running at its pace: %+v", res.r.Progresses()[len(res.r.Progresses())-1])
		}
		if len(res.after) == 0 || res.drawW <= 0 || res.r.DrawW() <= 0 {
			t.Errorf("the scenario's premise is a load still running with surplus flowing: %v W", res.r.DrawW())
		}
		for _, p := range res.after {
			if p.Urgent || p.LatestStart.Before(p.At) {
				t.Fatalf("at %v the latest start %v and urgent %v, want it still ahead and not urgent", p.At.Sub(epoch), p.LatestStart.Sub(epoch), p.Urgent)
			}
		}
	})
	t.Run("near-miss: a normal-rate load in the same setting is on the predicted rate's latest start and not urgent before it", func(t *testing.T) {
		res := run(t, 1, s.hours)
		if want := predicted(res.targetWh, res.wh); !sameTime(res.at.LatestStart, want) || res.at.Urgent || res.at.LatestStart.Before(res.knownAt) {
			t.Errorf("at the decision the latest start is %v, want the predicted rate's %v, not urgent (%v)", res.at.LatestStart.Sub(epoch), want.Sub(epoch), res.at.Urgent)
		}
		for _, p := range res.after {
			if p.Urgent {
				t.Fatalf("at %v the normal-rate load turned urgent before its latest start %v", p.At.Sub(epoch), res.at.LatestStart.Sub(epoch))
			}
		}
	})
}

// REQ-LATEST-START-001.C3: the latest start allows for the draw the load can
// receive within its hard limits and any import cap. The load's own hard limit
// and an import cap equal to the predicted rate are the clauses proven here;
// the minimum off time, the only start-delaying protection a device type can
// declare, is proven in TestLatestStartAllowsForWhatCanBeDrawn.
//   - Positive: a hard limit below the predicted rate puts the latest start
//     earlier by what the lower draw implies, and an import cap one step below
//     the rate does the same; the demand turns urgent at the earlier one.
//   - Near-miss: a hard limit equal to the predicted rate, and a cap equal to
//     it, leave the latest start where it was.
//   - Boundary: a hard limit one step below the predicted rate, and a cap one
//     step below it, move it earlier.
func TestLatestStartAllowsForTheLoadsOwnLimitAndACapAtThePredictedRate(t *testing.T) {
	t.Parallel()
	s := latestStartSetup{hours: 1, deadline: "15:00"}
	base := rs.Setup{CautiousRateW: "4140"}
	p0 := s.rig(t, 1, base).Params()
	epoch := rs.New(t, rs.Setup{}).Epoch()
	deadline := epoch.Add(3 * time.Hour)
	targetWh := s.hours * p0.CautiousRateW
	latestAt := func(drawW float64) time.Time {
		return deadline.Add(-p0.DeadlineMargin - time.Duration(targetWh/drawW*float64(time.Hour)))
	}
	unchanged := latestAt(p0.CautiousRateW)
	reported := func(set rs.Setup, capW float64) rs.Progress {
		r := s.rig(t, 1, set)
		r.PeakCap(capW)
		r.Run(time.Minute)
		return r.Progress()
	}
	urgentAt := func(set rs.Setup, capW float64, by time.Time) (time.Time, bool) {
		r := s.rig(t, 1, set)
		r.PeakCap(capW)
		r.Run(by.Sub(epoch) + time.Minute)
		u, _, ok := firstUrgent(r)
		return u, ok
	}
	t.Run("positive, near-miss and boundary: the load's own hard limit at, a step below and further below the predicted rate", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			amps  string
			moved bool
		}{{"equal to the rate", "18", false}, {"a step below the rate", "17", true}, {"further below", "16", true}} {
			set := base
			set.LoadHardLimitA = c.amps
			limitW := s.rig(t, 1, set).Params().MaxW
			if c.moved == (limitW >= p0.CautiousRateW) || (!c.moved && limitW != p0.CautiousRateW) {
				t.Fatalf("the scenario's premise is a load limit %s: %v W against a rate of %v W", c.name, limitW, p0.CautiousRateW)
			}
			want := latestAt(min(limitW, p0.CautiousRateW))
			p := reported(set, 0)
			if !sameTime(p.LatestStart, want) || p.LatestStart.Before(unchanged) != c.moved {
				t.Errorf("a load limit %s (%v W): latest start %v, want %v, moved earlier %v", c.name, limitW, p.LatestStart.Sub(epoch), want.Sub(epoch), c.moved)
			}
			u, ok := urgentAt(set, 0, unchanged)
			if wantU := decisionAtOrAfter(epoch, decisionEvery, want); !ok || !u.Equal(wantU) {
				t.Errorf("a load limit %s: urgent from %v (seen %v), want the first decision at or after the latest start, %v", c.name, u.Sub(epoch), ok, wantU.Sub(epoch))
			}
		}
	})
	t.Run("near-miss and boundary: an import cap equal to the predicted rate leaves the latest start, one step below moves it earlier", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			capW  float64
			moved bool
		}{{"a step above the rate", p0.CautiousRateW + p0.StepW, false}, {"equal to the rate", p0.CautiousRateW, false}, {"a step below the rate", p0.CautiousRateW - p0.StepW, true}} {
			want := latestAt(min(c.capW, p0.CautiousRateW))
			p := reported(base, c.capW)
			if !sameTime(p.LatestStart, want) || p.LatestStart.Before(unchanged) != c.moved {
				t.Errorf("a cap %s (%v W): latest start %v, want %v, moved earlier %v", c.name, c.capW, p.LatestStart.Sub(epoch), want.Sub(epoch), c.moved)
			}
			u, ok := urgentAt(base, c.capW, unchanged)
			if wantU := decisionAtOrAfter(epoch, decisionEvery, want); !ok || !u.Equal(wantU) {
				t.Errorf("a cap %s: urgent from %v (seen %v), want the first decision at or after the latest start, %v", c.name, u.Sub(epoch), ok, wantU.Sub(epoch))
			}
		}
	})
}

// OBL-OBJECTIVE-001.C4: from zero surplus a deadline target reachable within the
// load's limit is first commanded above off at the first decision at or after
// the latest start its progress reports, the configured deadline margin before
// the latest moment that still allows the target, and not one decision before,
// and is met by its deadline. The load takes what it is commanded, so the limit
// alone bounds its draw.
//   - Positive: a load limit above the predicted rate draws from the latest start
//     and meets the target.
//   - Near-miss: the decision before the first draw commands nothing above off,
//     and no command above off comes before the reported latest start.
//   - Boundary: a load limit exactly the predicted rate draws from the latest
//     start and meets the target; a latest start half a step before a decision
//     and half a step after one each draw at the first decision at or after it.
func TestADeadlineTargetReachableWithinTheLimitIsFirstDrawnAtTheReportedLatestStartAndMet(t *testing.T) {
	t.Parallel()
	s := latestStartSetup{hours: 1, deadline: "15:00"}
	epoch := rs.New(t, rs.Setup{}).Epoch()
	deadline := epoch.Add(3 * time.Hour)
	for _, c := range []struct {
		name string
		amps string
	}{
		{"positive: a load limit above the predicted rate", "20"},
		{"boundary: a load limit exactly the predicted rate", "18"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := s.rig(t, 1, rs.Setup{CautiousRateW: "4140", LoadHardLimitA: c.amps})
			p := r.Params()
			if p.MaxW < p.CautiousRateW {
				t.Fatalf("the load's limit %v W is below the predicted rate %v W: the scenario's premise is a target reachable within it", p.MaxW, p.CautiousRateW)
			}
			r.Run(time.Minute)
			step := decisionStep(t, r)
			runTo(r, step, deadline.Add(10*step))
			var latest time.Time
			for _, pr := range r.Progresses() {
				if pr.HasTarget && !pr.LatestStart.IsZero() {
					latest = pr.LatestStart
					break
				}
			}
			if want := deadline.Add(-p.DeadlineMargin - time.Hour); !sameTime(latest, want) {
				t.Fatalf("the progress reports a latest start of %v, want the deadline less the margin and the hour the target takes at the predicted rate, %v", latest.Sub(epoch), want.Sub(epoch))
			}
			first, ok := firstRaiseFrom(r, epoch)
			if want := decisionAtOrAfter(epoch, step, latest); !ok || !first.At.Equal(want) {
				t.Errorf("first commanded above off at %v (seen %v), want the first decision at or after the latest start, %v", first.At.Sub(epoch), ok, want.Sub(epoch))
			}
			if before, drew := firstRaiseFrom(r, epoch); drew && before.At.Before(latest) {
				t.Errorf("commanded above off at %v, before the latest start %v", before.At.Sub(epoch), latest.Sub(epoch))
			}
			if outs := r.Outcomes(); len(outs) != 1 || !outs[0].Met || outs[0].ReachedAt.After(deadline) {
				t.Errorf("outcomes %+v, want the target met by the deadline %v", outs, deadline.Sub(epoch))
			}
		})
	}
	t.Run("near-miss: a decision before the first draw commands nothing above off", func(t *testing.T) {
		r := s.rig(t, 1, rs.Setup{CautiousRateW: "4140"})
		r.Run(time.Minute)
		step := decisionStep(t, r)
		latest := deadline.Add(-r.Params().DeadlineMargin - time.Hour)
		runTo(r, step, decisionAtOrAfter(epoch, step, latest).Add(-step))
		if c, drew := firstRaiseFrom(r, epoch); drew {
			t.Errorf("commanded %v W at %v, a decision before the latest start's first decision %v", c.W, c.At.Sub(epoch), decisionAtOrAfter(epoch, step, latest).Sub(epoch))
		}
		runTo(r, step, decisionAtOrAfter(epoch, step, latest))
		if c, drew := firstRaiseFrom(r, epoch); !drew || !c.At.Equal(decisionAtOrAfter(epoch, step, latest)) {
			t.Errorf("first command above off %+v (seen %v), want it at the first decision at or after the latest start", c, drew)
		}
	})
}
