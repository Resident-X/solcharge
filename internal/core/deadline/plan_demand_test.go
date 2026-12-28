package deadline_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/deadline"
)

// planFacts is a load that can draw 2000 W with the cautious rate of 2000 W,
// so 4000 Wh is two hours.
func planFacts(now time.Time) deadline.Facts {
	return deadline.Facts{Now: now, AchievableW: 2000}
}

// JRN-SET-POLICY-001.C6: a deadline demand is met when its expected completion
// is not after its deadline, and the verdict follows expected completion alone.
// Positive: well before. Boundary: completion equal to the deadline is met.
// Near-miss: a nanosecond after it is not. A load that can deliver nothing is
// expected at no time and does not meet it.
func TestPlanDemandJudgesExpectedCompletionAgainstTheDeadline(t *testing.T) {
	two := 2 * time.Hour
	for _, c := range []struct {
		name     string
		deadline time.Duration
		avail    float64
		met      bool
	}{
		{"well before the deadline", two + time.Hour, 2000, true},
		{"completion equal to the deadline", two, 2000, true},
		{"a nanosecond after the deadline", two - time.Nanosecond, 2000, false},
		{"a load that can deliver nothing", 100 * time.Hour, 0, false},
	} {
		f := planFacts(t0)
		f.AchievableW = c.avail
		j := deadline.PlanDemand(cfg, deadline.Learner{}, f, t0.Add(c.deadline), 4000, deadline.Standing{}, nil)
		if j.Met != c.met {
			t.Errorf("%s: met %v, want %v (expected %s)", c.name, j.Met, c.met, j.Expected)
		}
		if c.avail > 0 && !j.Expected.Equal(t0.Add(two)) {
			t.Errorf("%s: expected %s, want two hours on", c.name, j.Expected)
		}
		if c.avail == 0 && !j.Expected.IsZero() {
			t.Errorf("%s: expected %s, want none", c.name, j.Expected)
		}
	}
}

// DEC-MISSED-DEADLINE-STAYS-URGENT: a demand that is urgent stays urgent, with
// the latest start it became urgent at, whatever the later time to target;
// one not yet urgent turns urgent at its latest start and not a nanosecond
// before. Judging reads the learner and the prior standing and writes neither.
func TestPlanDemandKeepsUrgencyAndWritesNothing(t *testing.T) {
	deadlineAt := t0.Add(3 * time.Hour)
	// Two hours to target and a 15 minute margin: the latest start is 15 minutes after t0.
	ls := deadlineAt.Add(-2*time.Hour - cfg.Margin)
	l := deadline.Learner{Samples: []float64{2000, 2000, 2000}}
	before := deadline.Learner{Samples: append([]float64(nil), l.Samples...)}
	j := deadline.PlanDemand(cfg, l, planFacts(ls.Add(-time.Nanosecond)), deadlineAt, 4000, deadline.Standing{}, nil)
	if j.Plan.Urgent {
		t.Errorf("urgent a nanosecond before its latest start")
	}
	j = deadline.PlanDemand(cfg, l, planFacts(ls), deadlineAt, 4000, deadline.Standing{}, nil)
	if !j.Plan.Urgent || !j.Plan.UrgentAt.Equal(ls) {
		t.Errorf("at its latest start: %+v, want urgent from then", j.Plan)
	}
	// Once urgent it stays so with its latest start, when later facts would move both.
	prior := deadline.Standing{Urgent: true, UrgentAt: ls, LatestStart: ls}
	j = deadline.PlanDemand(cfg, l, planFacts(ls.Add(time.Hour)), deadlineAt, 100, prior, nil)
	if !j.Plan.Urgent || !j.Plan.LatestStart.Equal(ls) || !j.Plan.UrgentAt.Equal(ls) {
		t.Errorf("an urgent demand's plan %+v, want it urgent from the first latest start", j.Plan)
	}
	if !reflect.DeepEqual(before, l) || !reflect.DeepEqual(prior, deadline.Standing{Urgent: true, UrgentAt: ls, LatestStart: ls}) {
		t.Error("planning changed the learner or the standing it was given")
	}
}

// JRN-SET-POLICY-001.C6: expected surplus is an explicit input that is unknown
// today, and a deadline demand is judged at its achievable draw whatever it
// is: a known surplus leaves the verdict as unknown leaves it.
func TestExpectedSurplusDoesNotMoveADeadlineVerdict(t *testing.T) {
	surplus := 6000.0
	for _, deadlineIn := range []time.Duration{2 * time.Hour, 2*time.Hour - time.Nanosecond} {
		unknown := deadline.PlanDemand(cfg, deadline.Learner{}, planFacts(t0), t0.Add(deadlineIn), 4000, deadline.Standing{}, nil)
		known := deadline.PlanDemand(cfg, deadline.Learner{}, planFacts(t0), t0.Add(deadlineIn), 4000, deadline.Standing{}, &surplus)
		if !reflect.DeepEqual(unknown, known) {
			t.Errorf("deadline in %s: unknown surplus %+v, known %+v, want the same verdict", deadlineIn, unknown, known)
		}
	}
}

// JRN-SET-POLICY-001.C6: a demand with a target and no deadline is judged at
// its minimum power across its window, not at the load's learned rate. Boundary:
// completion at the window's end is met; a watt-hour more is not.
func TestMinimumPowerDemandIsJudgedAtItsMinimumPowerAcrossItsWindow(t *testing.T) {
	end := t0.Add(4 * time.Hour)
	l := deadline.Learner{}
	for _, c := range []struct {
		name string
		wh   float64
		met  bool
	}{
		{"well inside the window", 1000, true},
		{"completion at the window's end", 4000, true},
		{"a watt-hour more", 4001, false},
	} {
		j := deadline.JudgeAtMinimum(cfg, l, t0, end, c.wh, 1000)
		if j.Met != c.met {
			t.Errorf("%s: met %v, want %v (expected %s)", c.name, j.Met, c.met, j.Expected)
		}
	}
	// The cautious rate is 2000 W: judged at it, 4001 Wh would be met.
	if deadline.JudgeAtMinimum(cfg, l, t0, end, 4001, 1000).Met {
		t.Error("judged at the learned rate, not the minimum power")
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a counted run slower than the rate in
// use moves the latest start to the one its rate gives, and nothing else of the
// plan: the time to target, the expected time and whether the target is met
// keep the normal rule. Near-miss: a faster run, and an older slow one behind a
// later normal run, leave the latest start at the normal rule's. Boundary: a
// run at exactly the rate in use does too.
func TestOnlyTheLatestStartAllowsForASlowerRun(t *testing.T) {
	// 4000 Wh is two hours at the cautious 2000 W and four at 1000 W.
	by := t0.Add(5 * time.Hour)
	normal := by.Add(-2*time.Hour - cfg.Margin)
	for _, c := range []struct {
		name    string
		samples []float64
		start   time.Time
	}{
		{"one slower run", []float64{1000}, by.Add(-4*time.Hour - cfg.Margin)},
		{"a faster run", []float64{4000}, normal},
		{"a run at exactly the rate in use", []float64{2000}, normal},
		{"an older slow run behind a later one", []float64{1000, 4000}, normal},
	} {
		j := deadline.PlanDemand(cfg, deadline.Learner{Samples: c.samples}, planFacts(t0), by, 4000, deadline.Standing{}, nil)
		if !j.Plan.LatestStart.Equal(c.start) {
			t.Errorf("%s: latest start %v, want %v", c.name, j.Plan.LatestStart.Sub(t0), c.start.Sub(t0))
		}
		if j.Plan.TimeToTarget != 2*time.Hour || !j.Expected.Equal(t0.Add(2*time.Hour)) || !j.Met {
			t.Errorf("%s: time to target %v, expected %v, met %v, want the normal rule's two hours", c.name, j.Plan.TimeToTarget, j.Expected.Sub(t0), j.Met)
		}
	}
}

// REQ-LATE-DEADLINE-001.C3: urgency a remembered slower run raised is not
// urgency only an overdue register raised, so it is held.
func TestUrgencyFromARememberedRunIsNotFromAnOverdueRegister(t *testing.T) {
	by := t0.Add(3 * time.Hour)
	j := deadline.PlanDemand(cfg, deadline.Learner{Samples: []float64{1000}}, planFacts(t0), by, 4000, deadline.Standing{}, nil)
	if !j.Plan.Urgent || j.Plan.ByOverdue {
		t.Errorf("plan %+v, want urgent and not by an overdue register", j.Plan)
	}
}

// REQ-LATE-DEADLINE-001.C3, DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: the look at a
// counted movement allows for the latest counted run too, so urgency it would
// drop is not raised again in the same step: the demand stays urgent from when
// it first was, with nothing reported dropped. Near-miss: a latest run at the
// movement's rate lets the urgency drop.
func TestTheLookThatDropsUrgencyAllowsForASlowerRun(t *testing.T) {
	// 9200 Wh is two hours at 4600 W and four at 2300 W.
	for _, c := range []struct {
		name   string
		latest float64
		drops  bool
	}{{"a slower latest run", 2300, false}, {"a latest run at the movement's rate", 4600, true}} {
		l := movedLearner(t0.Add(time.Minute), 4600)
		l.Samples = []float64{4600, 4600, c.latest}
		prior := deadline.Standing{Urgent: true, UrgentAt: t0, LatestStart: t0, ByOverdue: true}
		f := facts(t0.Add(time.Minute))
		p := deadline.PlanDemand(cfg, l, f, f.Now.Add(3*time.Hour), 9200, prior, nil).Plan
		if p.Dropped != c.drops || p.Urgent == c.drops || (!c.drops && (!p.UrgentAt.Equal(t0) || !p.LookFailed)) {
			t.Errorf("%s: %+v, want dropped %v", c.name, p, c.drops)
		}
	}
}
