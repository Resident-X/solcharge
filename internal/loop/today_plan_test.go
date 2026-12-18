package loop_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// todayFirst is the decision's plan for today at start, for the demand named,
// as the observer sees it (the decision boundary, in virtual time).
func todayAt(t *testing.T, start time.Time, policy, name string) (loop.TodayDemand, *rig, *views) {
	t.Helper()
	r, v := progressRig(t, start, t.TempDir(), policy)
	r.loop.Start()
	t.Cleanup(r.loop.Stop)
	for _, d := range v.last().Today {
		if d.Entry.Name == name {
			return d, r, v
		}
	}
	t.Fatalf("no demand %q in today's plan %+v", name, v.last().Today)
	return loop.TodayDemand{}, nil, nil
}

func eveningWith(target, days string) string {
	return `  demands:
    - name: by evening
      load: car
      days: ` + days + `
      from: "09:00"
      until: "20:00"
      target_kwh: ` + target + `
      deadline: "18:00"
`
}

// JRN-SET-POLICY-001.C6: today's plan judges a deadline demand at its
// achievable draw and its verdict follows expected completion alone. Positive:
// a deadline demand surplus can meet shows a run time and met, with no grid
// needed now and grid from its latest start if still short. Near-miss: one
// whose expected completion is after the deadline is expected to miss, and one
// whose day is not today is not shown as applying today. Boundary: expected
// completion equal to the deadline is met; a second later it is not.
func TestTodaysPlanJudgesADeadlineDemandByItsExpectedCompletion(t *testing.T) {
	d, _, _ := todayAt(t, t0, eveningWith("8", "[mon]"), "by evening")
	if !d.Applies || d.State != loop.TodayActive || !d.HasVerdict || !d.Met || d.Reached || d.NeedsGrid {
		t.Errorf("positive: %+v, want an active demand expected to be met with no grid needed now", d)
	}
	// 8 kWh at the predicted 1380 W is 5 h 47 m 49.6 s.
	if want := t0.Add(5*time.Hour + 47*time.Minute + 49*time.Second); d.Expected.Sub(want).Abs() > time.Second || !d.RunFrom.Equal(t0) {
		t.Errorf("positive: runs from %s, expected %s, want from %s to %s", d.RunFrom, d.Expected, t0, want)
	}
	if want := t0.Add(latestStart); d.GridFrom.Sub(want).Abs() > time.Second || d.Deadline.Location().String() != "Europe/London" {
		t.Errorf("positive: grid from %s in %s, want %s in the site's zone", d.GridFrom, d.Deadline.Location(), want)
	}

	if d, _, _ := todayAt(t, t0, eveningWith("12", "[mon]"), "by evening"); !d.HasVerdict || d.Met || !d.Expected.After(d.Deadline) {
		t.Errorf("near-miss: %+v, want expected to miss, completion after the deadline", d)
	}
	if d, _, _ := todayAt(t, t0, eveningWith("8", "[tue]"), "by evening"); d.Applies || d.HasVerdict || d.DependsOnSurplus {
		t.Errorf("near-miss: a demand of Tuesday on a Monday is %+v, want it not applying today", d)
	}

	// The load needs 6 hours at its predicted 1380 W for 8.28 kWh: from 12:00 it
	// completes at the deadline.
	for _, c := range []struct {
		name string
		at   time.Duration
		met  bool
	}{{"completion equal to the deadline", time.Hour, true}, {"a second later", time.Hour + time.Second, false}} {
		d, _, _ := todayAt(t, t0.Add(c.at), eveningWith("8.28", "[mon]"), "by evening")
		if d.Met != c.met || !d.HasVerdict {
			t.Errorf("boundary, %s: %+v, want met %v", c.name, d, c.met)
		}
	}
}

// JRN-SET-POLICY-001.C6: a minimum-power demand with a target and no deadline
// is judged at its minimum power across its window; one with no target gets no
// verdict; a surplus-only demand shows its window and that its being met depends
// on surplus, with no verdict; a scheduled forced run shows its start and end
// and no verdict. Boundary: completion at the window's end is met, a watt-hour
// more is not.
func TestTodaysPlanJudgesAMinimumPowerDemandAtItsMinimumAndLeavesTheRestUnjudged(t *testing.T) {
	window := func(minW, target string) string {
		return `  demands:
    - name: top up
      load: car
      days: [mon]
      from: "11:30"
      until: "15:00"
      minimum_power_w: ` + minW + `
` + target
	}
	// 11:30 to 15:00 is 3.5 hours: 4.83 kWh at 1380 W, the lowest the load runs
	// at, reaches the target at the window's end.
	for _, c := range []struct {
		name   string
		target string
		met    bool
	}{{"well inside", "      target_kwh: 1\n", true}, {"at the window's end", "      target_kwh: 4.83\n", true}, {"a watt-hour more", "      target_kwh: 4.831\n", false}} {
		d, _, v := todayAt(t, t0, window("1380", c.target), "top up")
		if d.State != loop.TodayUpcoming || !d.HasVerdict || d.Met != c.met || !d.RunFrom.Equal(t0.Add(30*time.Minute)) {
			t.Errorf("%s: %+v, want an upcoming demand running from 11:30, met %v", c.name, d, c.met)
		}
		if c.name == "at the window's end" && !d.Expected.Equal(d.End) {
			t.Errorf("%s: expected %s, want the window's end %s", c.name, d.Expected, d.End)
		}
		// Judging a demand that has not started reads the plan and records
		// nothing: no occurrence, no outcome.
		if o := v.last().Loads[0].Outcomes; len(o) != 0 {
			t.Errorf("%s: outcomes %+v recorded by looking at a demand not yet started", c.name, o)
		}
	}
	if d, _, _ := todayAt(t, t0, window("1380", ""), "top up"); !d.AtLeast || d.HasVerdict || d.DependsOnSurplus {
		t.Errorf("no target: %+v, want at least its minimum power and no verdict", d)
	}
	surplus := `  demands:
    - name: any surplus
      load: car
      days: [mon]
      from: "09:00"
      until: "20:00"
`
	if d, _, _ := todayAt(t, t0, surplus, "any surplus"); !d.DependsOnSurplus || d.HasVerdict || d.Start.IsZero() || d.End.IsZero() {
		t.Errorf("surplus only: %+v, want its window and that being met depends on surplus, with no verdict", d)
	}
	if d, _, _ := todayAt(t, t0.Add(45*time.Minute), freePower, "free power"); !d.Applies || d.HasVerdict || d.DependsOnSurplus || d.State != loop.TodayActive ||
		!d.Start.Equal(t0.Add(30*time.Minute)) || !d.End.Equal(t0.Add(90*time.Minute)) {
		t.Errorf("forced run: %+v, want its start and end and no verdict", d)
	}
}

// JRN-SET-POLICY-001.C5, JRN-SET-POLICY-001.C6: a demand that ended today keeps
// its met or missed outcome, a demand reached is met, and the plan follows each
// decision.
func TestTodaysPlanKeepsTheOutcomeOfADemandThatEndedToday(t *testing.T) {
	const policy = `  demands:
    - name: early
      load: car
      days: [mon]
      from: "09:00"
      until: "10:30"
      target_kwh: 8
      deadline: "10:00"
`
	// 09:30 local, inside the window, with nothing delivered.
	r, v := progressRig(t, t0.Add(-90*time.Minute), t.TempDir(), policy)
	r.site.SetSolar(simsite.Constant(0))
	r.loop.Start()
	stop := r.meter(time.Second)
	defer stop()
	registerAt(r, 0)
	r.clock.Advance(time.Minute)
	if d := v.last().Today[0]; d.State != loop.TodayActive || d.HasOutcome {
		t.Fatalf("inside the window %+v, want it active with no outcome yet", d)
	}
	r.clock.Advance(2 * time.Hour) // 11:31, the window ended at 10:30
	d := v.last().Today[0]
	if d.State != loop.TodayEnded || !d.HasOutcome || d.OutcomeMet || d.OutcomeWords == "" {
		t.Errorf("after the window %+v, want it ended, its outcome missed in words", d)
	}
	r.loop.Stop()
}
