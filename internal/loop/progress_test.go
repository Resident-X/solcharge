package loop_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// views is every decision's view of the car, in order, as the observer saw it.
type views struct {
	mu   sync.Mutex
	list []loop.Observation
}

func (v *views) set(o loop.Observation) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.list = append(v.list, o)
}

// car is the car's view at the decision taken at exactly at, and whether there was one.
func (v *views) car(at time.Time) (loop.LoadView, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, o := range v.list {
		if o.At.Equal(at) {
			for _, l := range o.Loads {
				if l.Name == "car" {
					return l, true
				}
			}
		}
	}
	return loop.LoadView{}, false
}

// count is how many decisions have been observed.
func (v *views) count() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.list)
}

// last is the newest observation.
func (v *views) last() loop.Observation {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.list[len(v.list)-1]
}

func progressRig(t *testing.T, start time.Time, dir, policy string) (*rig, *views) {
	t.Helper()
	v := &views{}
	r := newRigAt(t, start, windowText(policy), load.Passes{"car": true}, nil, func(o *loop.Options) {
		o.StateDir, o.WriteInterval, o.MaxUnaccounted, o.MaxSessions = dir, time.Minute, 4, 3
		o.Observe = v.set
	})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(0))
	return r, v
}

// knownRateDir is a state directory holding a learned rate of w watts for the
// car from the configured number of runs, so its prediction is known
// (DEC-DEADLINE-MISS-DECLARED-ONLY-WHEN-DETERMINED).
func knownRateDir(t *testing.T, w float64) string {
	t.Helper()
	dir := t.TempDir()
	f, err := state.Empty().With(loop.LearnedRateSection, map[string]deadline.Learner{"car": {Samples: []float64{w, w, w}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Write(dir, f); err != nil {
		t.Fatal(err)
	}
	return dir
}

func progressAt(t *testing.T, v *views, at time.Time) loop.Progress {
	t.Helper()
	l, ok := v.car(at)
	if !ok {
		t.Fatalf("no decision at %s", at)
	}
	return l.Progress
}

// REQ-HA-LOAD-PROGRESS-001.C1: the decision's view names the demand the load
// serves as the standing policy names it, where it comes from, its target,
// deadline and progress; a load whose window has ended serves none, and the demand
// shown changes at the decision where the demand in force changes.
func TestViewShowsTheDemandItsSourceTargetDeadlineAndProgress(t *testing.T) {
	r, v := progressRig(t, t0, t.TempDir(), evening)
	r.loop.Start()
	stop := r.meter(time.Second)
	registerAt(r, 0)
	r.clock.Advance(10 * time.Second)
	registerAt(r, 1500)
	r.clock.Advance(10 * time.Second)
	g := v.last().Loads[0].Progress
	if g.Demand != "by evening" || g.Source != loop.SourceStanding || !g.HasTarget || g.TargetWh != 8000 || g.DeliveredWh != 1500 {
		t.Errorf("progress %+v, want the standing demand by evening toward 8 kWh with 1.5 kWh delivered", g)
	}
	if want := t0.Add(7 * time.Hour); !g.Deadline.Equal(want) || g.Deadline.Location().String() != "Europe/London" {
		t.Errorf("deadline %s, want 18:00 local (%s)", g.Deadline, want)
	}
	// Near-miss and boundary: the decision after the window ends at 20:00 shows
	// no demand, the one before it shows the demand.
	end := t0.Add(9 * time.Hour)
	r.clock.Advance(end.Add(-time.Second).Sub(r.clock.Now()))
	if g := progressAt(t, v, end.Add(-time.Second)); g.Demand != "by evening" {
		t.Errorf("a second before the window ends the demand shown is %q", g.Demand)
	}
	r.clock.Advance(2 * time.Second)
	if g := progressAt(t, v, end); g.Demand != "" || g.Source != "" || g.HasTarget || g.Overdue {
		t.Errorf("when the window ends progress is %+v, want no demand", g)
	}
	stop()
	r.loop.Stop()
}

// REQ-HA-LOAD-PROGRESS-001.C1: a scheduled forced run is named as such, with no
// target.
func TestViewNamesAScheduledForcedRunAsItsSource(t *testing.T) {
	r, v := progressRig(t, t0.Add(45*time.Minute), t.TempDir(), freePower) // 11:45, inside 11:30 to 12:30
	r.loop.Start()
	stop := r.meter(time.Second)
	r.clock.Advance(10 * time.Second)
	g := v.last().Loads[0].Progress
	if g.Demand != "free power" || g.Source != loop.SourceForcedRun || g.HasTarget || !g.Deadline.IsZero() {
		t.Errorf("progress %+v, want the scheduled forced run free power, no target and no deadline", g)
	}
	stop()
	r.loop.Stop()
}

// REQ-HA-LOAD-PROGRESS-001.C2: a deadline demand that surplus alone can meet
// shows its expected time before the deadline and no import needed.
func TestViewExpectsASurplusMetDeadlineWithNoImport(t *testing.T) {
	r, v := progressRig(t, t0, t.TempDir(), evening)
	r.site.SetSolar(simsite.Constant(4000))
	r.loop.Start()
	stop := r.meter(time.Second)
	r.clock.Advance(time.Minute)
	g := v.last().Loads[0].Progress
	if g.Expected.IsZero() || !g.Expected.Before(g.Deadline) || g.WillMiss || g.ImportNeeded {
		t.Errorf("progress %+v, want an expected time before the deadline and no import", g)
	}
	if g.Expectation() != loop.ExpectedByIt {
		t.Errorf("the expectation reads %q", g.Expectation())
	}
	stop()
	r.loop.Stop()
}

// REQ-HA-LOAD-PROGRESS-001.C2: grid import is expected only once the latest start
// has passed with the target short: a step before it none is, at it the demand
// needs import.
func TestViewNeedsImportOnceTheLatestStartHasPassed(t *testing.T) {
	r, v := progressRig(t, t0, t.TempDir(), evening)
	r.loop.Start()
	stop := r.meter(time.Second)
	registerAt(r, 0)
	r.clock.Advance(latestStart - time.Second)
	if g := progressAt(t, v, t0.Add(latestStart-time.Second)); g.ImportNeeded || g.WillMiss || g.Expected.IsZero() {
		t.Errorf("a step before the latest start progress is %+v, want no import", g)
	}
	r.clock.Advance(time.Second) // the latest start is 11:57:11
	if g := progressAt(t, v, t0.Add(latestStart)); !g.ImportNeeded {
		t.Errorf("at the latest start progress is %+v, want grid import needed", g)
	}
	stop()
	r.loop.Stop()
}

// REQ-HA-LOAD-PROGRESS-001.C2: a demand whose expected time equals its deadline
// is expected by it; one second later it will miss it. The load starts at noon
// with 8.28 kWh to deliver at the predicted 1380 W: six hours, exactly the time
// to a deadline at 18:00.
func TestViewExpectedTimeEqualToTheDeadlineIsExpectedByIt(t *testing.T) {
	const policy = `  demands:
    - name: by evening
      load: car
      days: [mon]
      from: "09:00"
      until: "20:00"
      target_kwh: 8.28
      deadline: "18:00"
`
	for _, c := range []struct {
		name     string
		offset   time.Duration
		wantMiss bool
	}{
		{"expected time at the deadline", time.Hour, false},
		{"expected time a second after it", time.Hour + time.Second, true},
	} {
		start := t0.Add(c.offset)
		r, v := progressRig(t, start, knownRateDir(t, 1380), policy)
		r.loop.Start()
		g := progressAt(t, v, start)
		if g.WillMiss != c.wantMiss || (g.Expectation() == loop.ExpectedMissed) != c.wantMiss {
			t.Errorf("%s: progress %+v (%q), want will-miss %v", c.name, g, g.Expectation(), c.wantMiss)
		}
		r.loop.Stop()
	}
}

// REQ-HA-LOAD-PROGRESS-001.C2, DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a target with
// no deadline is predicted by the load's learner, which is kept in the state
// file; a demand with no target has no expectation.
func TestViewPredictsATargetWithNoDeadlineAndKeepsItsLearner(t *testing.T) {
	const policy = `  demands:
    - name: top up
      load: car
      days: [mon]
      from: "09:00"
      until: "20:00"
      target_kwh: 6
`
	dir := t.TempDir()
	r, v := progressRig(t, t0, dir, policy)
	r.site.SetSolar(simsite.Constant(4000))
	r.loop.Start()
	stop := r.meter(time.Second)
	r.clock.Advance(2 * time.Minute)
	g := v.last().Loads[0].Progress
	if g.Demand != "top up" || !g.HasTarget || g.Expected.IsZero() || !g.Deadline.IsZero() || g.ImportNeeded || g.Overdue || g.Expectation() != loop.ExpectedPredicted {
		t.Errorf("progress %+v, want a predicted time and no deadline, import or overdue", g)
	}
	if !g.Expected.After(r.clock.Now()) {
		t.Errorf("expected %s is not after now %s", g.Expected, r.clock.Now())
	}
	stop()
	r.loop.Stop()
	f, err := state.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	var rates map[string]deadline.Learner
	if ok, err := f.Get(loop.LearnedRateSection, &rates); !ok || err != nil {
		t.Fatalf("no learned rate section for a target with no deadline: %v %v", ok, err)
	}
	if _, ok := rates["car"]; !ok {
		t.Errorf("learned rates %+v, want the car's", rates)
	}
	if _, err := state.Read(dir); err != nil {
		t.Fatal(err)
	}
}

// REQ-HA-LOAD-PROGRESS-001.C2: a surplus-only demand with no target shows no
// expectation.
func TestViewGivesADemandWithNoTargetNoExpectation(t *testing.T) {
	const policy = `  demands:
    - name: any surplus
      load: car
      days: [mon]
      from: "09:00"
      until: "20:00"
`
	r, v := progressRig(t, t0, t.TempDir(), policy)
	r.loop.Start()
	g := v.last().Loads[0].Progress
	if g.Demand != "any surplus" || g.HasTarget || !g.Expected.IsZero() || g.Expectation() != loop.ExpectedNoTarget {
		t.Errorf("progress %+v, want the demand with no target and no expectation", g)
	}
	r.loop.Stop()
}

// REQ-HA-LOAD-PROGRESS-001.C4, JRN-UNATTENDED-DAY-001.C4: a deadline demand
// past its deadline and short of its target is overdue from the decision at the
// deadline, never before it, until its target is reached or its window ends; one
// that reached its target in the step the deadline fell in is not overdue. The
// view agrees with the deadline's recorded outcome.
func TestViewShowsAMissedDeadlineAsOverdueUntilTheTargetIsReachedOrTheWindowEnds(t *testing.T) {
	dir := t.TempDir()
	start := t0.Add(6*time.Hour + 30*time.Minute) // 17:30
	deadlineAt := t0.Add(7 * time.Hour)
	r, v := progressRig(t, start, dir, evening)
	r.loop.Start()
	stop := r.meter(time.Second)
	registerAt(r, 0)
	r.clock.Advance(29*time.Minute + 59*time.Second)
	registerAt(r, 2300)
	if g := progressAt(t, v, deadlineAt.Add(-time.Second)); g.Overdue || g.Demand == "" {
		t.Errorf("the decision before the deadline: %+v, want not overdue", g)
	}
	r.clock.Advance(time.Second) // 18:00:00
	if g := progressAt(t, v, deadlineAt); !g.Overdue || !g.ImportNeeded {
		t.Errorf("the decision at the deadline short of target: %+v, want overdue", g)
	}
	r.clock.Advance(time.Minute)
	if g := v.last().Loads[0].Progress; !g.Overdue || g.Demand != "by evening" {
		t.Errorf("a minute after the deadline: %+v, want still overdue", g)
	}
	registerAt(r, 8000)
	r.clock.Advance(2 * time.Second)
	if g := v.last().Loads[0].Progress; g.Overdue {
		t.Errorf("with the target reached: %+v, want not overdue", g)
	}
	r.clock.Advance(3 * time.Minute)
	stop()
	r.loop.Stop()
	recs := deadlinesOf(t, dir).Records
	if len(recs) != 1 || recs[0].Met {
		t.Fatalf("records %+v, want the one missed outcome the view agreed with", recs)
	}
	// The same miss, left unmet until the window ends at 20:00, stops showing
	// overdue at the decision where the window ends.
	r2, v2 := progressRig(t, start, t.TempDir(), evening)
	r2.loop.Start()
	stop2 := r2.meter(time.Second)
	registerAt(r2, 0)
	end := t0.Add(9 * time.Hour)
	r2.clock.Advance(end.Add(-time.Second).Sub(r2.clock.Now()))
	if g := progressAt(t, v2, end.Add(-time.Second)); !g.Overdue {
		t.Errorf("the decision before the window ends: %+v, want overdue", g)
	}
	r2.clock.Advance(time.Second)
	if g := progressAt(t, v2, end); g.Overdue || g.Demand != "" {
		t.Errorf("the decision where the window ends: %+v, want not overdue and no demand", g)
	}
	stop2()
	r2.loop.Stop()
}

// REQ-HA-LOAD-PROGRESS-001.C4: a demand that reaches its target in the step its
// deadline falls in is not overdue at that decision, where one a watt-hour short
// is; one that reached it before the deadline is never overdue.
func TestViewTargetReachedAtTheDeadlineStepIsNotOverdue(t *testing.T) {
	deadlineAt := t0.Add(7 * time.Hour)
	for _, c := range []struct {
		name    string
		wh      float64
		overdue bool
	}{
		{"reached at the deadline step", 8000, false},
		{"a watt-hour short", 7999, true},
	} {
		start := t0.Add(6*time.Hour + 30*time.Minute)
		r, v := progressRig(t, start, t.TempDir(), evening)
		r.loop.Start()
		stop := r.meter(time.Second)
		registerAt(r, 0)
		r.clock.Advance(29*time.Minute + 59*time.Second)
		registerAt(r, c.wh) // read at 17:59:59, so the decision at the deadline sees it
		r.clock.Advance(time.Second)
		stop()
		if g := progressAt(t, v, deadlineAt); g.Overdue != c.overdue {
			t.Errorf("%s: overdue is %v at the deadline decision, want %v", c.name, g.Overdue, c.overdue)
		}
		r.loop.Stop()
	}
	// Reached well before the deadline: never overdue at any decision.
	r, v := progressRig(t, t0, t.TempDir(), evening)
	r.loop.Start()
	stop := r.meter(time.Second)
	registerAt(r, 0)
	r.clock.Advance(latestStart + time.Minute)
	registerAt(r, 8100)
	r.clock.Advance(7 * time.Hour)
	stop()
	for _, o := range v.list {
		for _, l := range o.Loads {
			if l.Progress.Overdue {
				t.Fatalf("overdue at %s though the target was reached before the deadline", o.At)
			}
		}
	}
	r.loop.Stop()
}

// REQ-HA-LOAD-PROGRESS-001.C1, JRN-REVIEW-ENERGY-001.C2: the view carries the
// load's energy for today and in total in its three classes, adding up to the
// energy shown, its open session as current, and each deadline outcome with
// its shortfall and cause; the site's missed surplus is carried too.
func TestViewCarriesTheLoadsEnergySessionsAndDeadlineOutcomes(t *testing.T) {
	start := t0.Add(6*time.Hour + 30*time.Minute)
	r, v := progressRig(t, start, t.TempDir(), evening)
	r.loop.Start()
	stop := r.meter(time.Second)
	registerAt(r, 0)
	r.clock.Advance(29 * time.Minute)
	registerAt(r, 2300)
	r.clock.Advance(time.Minute + 30*time.Second)
	registerAt(r, 8000)
	r.clock.Advance(10 * time.Second)
	stop()
	o := v.last()
	l := o.Loads[0]
	if l.Energy.Total.Sum() <= 0 || l.Energy.Today.Sum() <= 0 || l.Energy.Today.Sum() > l.Energy.Total.Sum() {
		t.Errorf("energy %+v, want drawn energy today within the total", l.Energy)
	}
	if l.Open == nil || !l.Open.End.IsZero() || len(l.Sessions) != 0 {
		t.Errorf("open %+v and sessions %+v, want the session in progress shown as open and none recorded", l.Open, l.Sessions)
	}
	if o.Site.Total.Sum() != l.Energy.Total.Sum() || o.Site.TotalLosses.MissedWh < 0 {
		t.Errorf("the site's totals %+v are not the load's %+v", o.Site.Total, l.Energy.Total)
	}
	if len(l.Outcomes) != 1 || l.Outcomes[0].Met || l.Outcomes[0].ShortfallWh <= 0 || l.Outcomes[0].CauseWords == "" ||
		l.Outcomes[0].Deadline.Location().String() != "Europe/London" || !strings.HasPrefix(l.Outcomes[0].Words, "Missed.") {
		t.Errorf("outcomes %+v, want the one missed occurrence with its shortfall and cause in words", l.Outcomes)
	}
	r.loop.Stop() // the loop writes its state file until stopped, so the temp directory cannot be removed under it
}

// REQ-HA-LOAD-PROGRESS-001.C1: today's figures restart at local midnight while
// the total goes on.
func TestViewTodaysEnergyRestartsAtLocalMidnight(t *testing.T) {
	start := t0.Add(12*time.Hour + 48*time.Minute) // 23:48 local
	v := &views{}
	r := newRigAt(t, start, fixture, load.Passes{"car": true}, nil, func(o *loop.Options) { o.Observe = v.set })
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(4000))
	r.loop.Start()
	stop := r.meter(time.Second)
	midnight := t0.Add(13 * time.Hour)
	r.clock.Advance(midnight.Add(-time.Second).Sub(start))
	before := v.last().Loads[0].Energy
	r.clock.Advance(time.Minute) // 00:00:59 local
	if before.Today.Sum() <= 0 {
		t.Fatalf("nothing drawn before midnight: %+v", before)
	}
	var after loop.LoadView
	for _, o := range v.list {
		if o.At.Equal(midnight.Add(time.Second)) {
			after = o.Loads[0]
		}
	}
	if after.Energy.Today.Sum() >= before.Today.Sum() || after.Energy.Total.Sum() < before.Total.Sum() {
		t.Errorf("after midnight today %v (was %v) and total %v (was %v), want today restarted and the total kept",
			after.Energy.Today.Sum(), before.Today.Sum(), after.Energy.Total.Sum(), before.Total.Sum())
	}
	stop()
	r.loop.Stop()
}

// REQ-HA-LOAD-PROGRESS-001.C1, .C2: a deadline demand that has reached its
// target is no longer the demand in force, so the view shows none, no import
// needed and nothing overdue (the standing demand's reached target ends it);
// a watt-hour short at the same instant it is still the demand served, with its
// deadline, delivery and expectation; and at the deadline step a met demand is
// still not overdue.
func TestViewShowsATargetReachedAsMetAndOneWattHourShortAsStillServed(t *testing.T) {
	deadlineAt := t0.Add(7 * time.Hour)
	for _, c := range []struct {
		name string
		wh   float64
		met  bool
	}{
		{"reached", 8000, true},
		{"a watt-hour short", 7999, false},
	} {
		r, v := progressRig(t, t0, t.TempDir(), evening)
		r.loop.Start()
		stop := r.meter(time.Second)
		registerAt(r, 0)
		r.clock.Advance(time.Hour)
		registerAt(r, c.wh)
		r.clock.Advance(time.Minute)
		at := t0.Add(time.Hour + time.Minute)
		g := progressAt(t, v, at)
		switch {
		case c.met:
			if g.Demand != "" || g.ImportNeeded || g.Overdue {
				t.Errorf("%s: progress %+v, want no demand in force, no import and not overdue", c.name, g)
			}
			r.clock.Advance(deadlineAt.Sub(at))
			if g := progressAt(t, v, deadlineAt); g.Overdue || g.ImportNeeded {
				t.Errorf("%s: at the deadline step progress %+v, want not overdue", c.name, g)
			}
		default:
			if g.Demand == "" || g.DeliveredWh != c.wh || !g.Deadline.Equal(deadlineAt) || g.Overdue || !g.ImportNeeded {
				t.Errorf("%s: progress %+v, want the demand served with its deadline %s, delivered %v and import needed (the latest start has passed)", c.name, g, deadlineAt, c.wh)
			}
		}
		stop()
		r.loop.Stop()
	}
}

// oneOffWh asks for a one-off target of this many watt-hours on the car.
func oneOffWh(t *testing.T, r *rig, wh float64, by time.Time) {
	t.Helper()
	mustRequest(t, r, request.Request{Kind: request.Goal, WantWh: wh, By: by})
}

// tuesdayOnly is a standing demand that does not cover the Monday of the
// rig, so a one-off target is a demand of its own.
var tuesdayOnly = strings.Replace(evening, "days: [mon]", "days: [tue]", 1)

// REQ-HA-LOAD-PROGRESS-001.C1, .C2: with a one-off target replacing the
// standing target, the view's target, delivered energy, source and expectation
// all describe the one-off demand the decision served; without one the standing
// figures stand.
func TestViewFollowsTheOneOffTargetThatReplacesTheStandingTarget(t *testing.T) {
	r, v := progressRig(t, t0, t.TempDir(), evening)
	r.loop.Start()
	stop := r.meter(time.Second)
	registerAt(r, 0)
	r.clock.Advance(10 * time.Second)
	registerAt(r, 1500)
	r.clock.Advance(10 * time.Second)
	// Near-miss: no one-off request, the standing figures.
	if g := v.last().Loads[0].Progress; g.Source != loop.SourceStanding || g.TargetWh != 8000 || g.DeliveredWh != 1500 {
		t.Errorf("without a request progress %+v, want the standing 8 kWh with 1.5 kWh delivered", g)
	}
	oneOffWh(t, r, 12000, time.Time{})
	registerAt(r, 9000)
	r.clock.Advance(10 * time.Second)
	g := v.last().Loads[0].Progress
	if g.Source != loop.SourceOneOff || !g.HasTarget || g.TargetWh != 12000 || g.DeliveredWh < 9000 || g.DeliveredWh > g.TargetWh || g.Demand == "" || g.Overdue {
		t.Errorf("with a one-off 12 kWh progress %+v, want that target, source %q and its own delivered energy", g, loop.SourceOneOff)
	}
	if g.DeliveredWh >= 8000 && g.TargetWh == 8000 {
		t.Errorf("progress %+v mixes the standing target with the one-off delivery", g)
	}
	stop()
	r.loop.Stop()
}

// REQ-HA-LOAD-PROGRESS-001.C1: a one-off target with no standing demand
// covering the time is the demand the load serves, not "none", and at its
// target it is no longer served or shown.
func TestViewShowsAOneOffTargetServedAsADemandOfItsOwn(t *testing.T) {
	r, v := progressRig(t, t0, t.TempDir(), tuesdayOnly)
	r.loop.Start()
	stop := r.meter(time.Second)
	registerAt(r, 0)
	r.clock.Advance(10 * time.Second)
	oneOffWh(t, r, 3000, time.Time{})
	registerAt(r, 1000)
	r.clock.Advance(10 * time.Second)
	g := v.last().Loads[0].Progress
	if g.Demand != demand.OwnEntry || g.Source != loop.SourceOneOff || !g.HasTarget || g.TargetWh != 3000 {
		t.Errorf("progress %+v, want the one-off 3 kWh served as a demand of its own", g)
	}
	// Boundary: at exactly the target it is reached, so nothing is served.
	registerAt(r, 3000)
	r.clock.Advance(10 * time.Second)
	if g := v.last().Loads[0].Progress; g.Demand != "" || g.HasTarget {
		t.Errorf("at the one-off target progress %+v, want no demand served", g)
	}
	stop()
	r.loop.Stop()
}

// meterBoundRun is a scheduled forced run bounded by the energy it delivers.
const meterBoundRun = `  forced_runs:
    - name: free power
      load: car
      days: [mon]
      from: "11:30"
      until: "12:30"
      power_w: 3000
      bound: energy
      energy_kwh: 1
`

// bigMeterBoundRun is the same run with an energy bound the test never reaches.
var bigMeterBoundRun = strings.Replace(meterBoundRun, "energy_kwh: 1", "energy_kwh: 100", 1)

// REQ-HA-LOAD-PROGRESS-001.C1, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: a
// scheduled forced run that is active but already met does not hide a one-off
// target: the load serves it as a demand of its own and the view says so.
// Near miss: a forced run not yet met governs, and the view shows no one-off
// demand beside it. Boundary: at exactly the one-off target nothing is shown.
func TestViewShowsAOneOffTargetBesideAMetForcedRun(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name         string
		policy       string
		runWh, ownWh float64
		demand       string
		oneOff       bool
	}{
		{"forced run met", meterBoundRun, 1500, 1000, demand.OwnEntry, true},
		{"forced run not met", bigMeterBoundRun, 500, 1000, "", false},
		{"one-off at its target", meterBoundRun, 1500, 3000, "", false},
	} {
		r, v := progressRig(t, t0, t.TempDir(), c.policy)
		r.loop.Start()
		stop := r.meter(time.Second)
		registerAt(r, 0)
		r.clock.Advance(40 * time.Minute) // inside the run's window
		registerAt(r, 0)
		r.clock.Advance(10 * time.Second)
		registerAt(r, c.runWh)
		r.clock.Advance(10 * time.Second)
		oneOffWh(t, r, 3000, time.Time{})
		registerAt(r, c.runWh+c.ownWh)
		r.clock.Advance(10 * time.Second)
		g := v.last().Loads[0].Progress
		if c.oneOff && (g.Demand != c.demand || g.Source != loop.SourceOneOff || !g.HasTarget || g.TargetWh != 3000) {
			t.Errorf("%s: progress %+v, want the one-off 3 kWh served as a demand of its own", c.name, g)
		}
		if !c.oneOff && g.Source == loop.SourceOneOff && g.Demand != "" {
			t.Errorf("%s: progress %+v, want no one-off demand shown", c.name, g)
		}
		stop()
		r.loop.Stop()
	}
}

// REQ-HA-LOAD-PROGRESS-001.C1, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: a load
// with no standing demands serves a one-off target as a demand of its own; once
// that target is withdrawn the view shows no demand and none of its figures,
// never the last ones.
func TestViewShowsNothingOnceAOneOffTargetOnALoadWithNoStandingDemandsIsWithdrawn(t *testing.T) {
	r, v := progressRig(t, t0, t.TempDir(), "")
	r.loop.Start()
	stop := r.meter(time.Second)
	registerAt(r, 0)
	r.clock.Advance(10 * time.Second)
	oneOffWh(t, r, 3000, t0.Add(8*time.Hour))
	registerAt(r, 1000)
	r.clock.Advance(10 * time.Second)
	if g := v.last().Loads[0].Progress; g.Demand != demand.OwnEntry || !g.HasTarget || g.TargetWh != 3000 || g.Deadline.IsZero() {
		t.Fatalf("progress %+v, want the one-off 3 kWh with its deadline served", g)
	}
	if err := r.loop.Withdraw("car", request.Goal); err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(10 * time.Second)
	if g := v.last().Loads[0].Progress; g != (loop.Progress{}) {
		t.Errorf("after the target was withdrawn progress %+v, want none", g)
	}
	stop()
	r.loop.Stop()
}

// REQ-HA-LOAD-PROGRESS-001.C1: the same, when the one-off target is reached
// exactly: nothing is served or shown.
func TestViewShowsNothingOnceAOneOffTargetOnALoadWithNoStandingDemandsIsReached(t *testing.T) {
	r, v := progressRig(t, t0, t.TempDir(), "")
	r.loop.Start()
	stop := r.meter(time.Second)
	registerAt(r, 0)
	r.clock.Advance(10 * time.Second)
	oneOffWh(t, r, 3000, t0.Add(8*time.Hour))
	registerAt(r, 2999)
	r.clock.Advance(10 * time.Second)
	if g := v.last().Loads[0].Progress; !g.HasTarget {
		t.Fatalf("a Wh short progress %+v, want the target shown", g)
	}
	registerAt(r, 3000)
	r.clock.Advance(10 * time.Second)
	if g := v.last().Loads[0].Progress; g != (loop.Progress{}) {
		t.Errorf("at the target progress %+v, want none", g)
	}
	stop()
	r.loop.Stop()
}

// REQ-HA-LOAD-PROGRESS-001.C2: at exactly the latest start grid import is
// needed only while the target is short: reached or a Wh over, none is, and
// nothing is served; a Wh short it is, and the expectation says it will miss.
func TestViewImportAtTheLatestStartDependsOnTheTargetBeingShort(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		wh     float64
		at     time.Duration // the step: the latest start, a Wh short moves it 3 s later
		needed bool
	}{{"exactly the target", 8000, latestStart, false}, {"a Wh over", 8001, latestStart, false}, {"a Wh short", 1, latestStart + 5*time.Second, true}} {
		r, v := progressRig(t, t0, t.TempDir(), evening)
		r.loop.Start()
		stop := r.meter(time.Second)
		registerAt(r, 0)
		r.clock.Advance(c.at - time.Second)
		registerAt(r, c.wh)
		r.clock.Advance(time.Second)
		stop()
		g := progressAt(t, v, t0.Add(c.at))
		if g.ImportNeeded != c.needed {
			t.Errorf("%s: import needed is %v at the latest start, want %v (%+v)", c.name, g.ImportNeeded, c.needed, g)
		}
		if c.needed {
			if g.Expectation() != loop.ExpectedMissed && g.Expectation() != loop.ExpectedByIt || g.WillMiss != (g.Expectation() == loop.ExpectedMissed) {
				t.Errorf("%s: expectation %q and will-miss %v do not agree (%+v)", c.name, g.Expectation(), g.WillMiss, g)
			}
		} else if g.Demand != "" || g.HasTarget {
			t.Errorf("%s: progress %+v, want nothing served", c.name, g)
		}
		r.loop.Stop()
	}
}
