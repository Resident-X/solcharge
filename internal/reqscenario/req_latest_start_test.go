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
	deadAt   time.Duration // the deadline, from the rig's epoch
}

// surplusRun is a rig with the demand, whose load meters its energy at the
// share of its draw that yield says (zero: all of it), fed surplus for the first
// runFor and none after. It gives the rig, run to just before until, and the
// energy the load had delivered when it ended.
type surplusRun struct {
	r    *rs.Rig
	step time.Duration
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
