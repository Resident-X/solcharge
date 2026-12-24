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

	// 40 kWh cannot be delivered by the deadline even at full draw: missed, at once.
	if d, _, _ := todayAt(t, t0, eveningWith("40", "[mon]"), "by evening"); !d.HasVerdict || d.Met || d.NotYetKnown || !d.Expected.After(d.Deadline) {
		t.Errorf("near-miss: %+v, want expected to miss, completion after the deadline", d)
	}
	// JRN-UNATTENDED-DAY-001.C3, REQ-HA-LOAD-PROGRESS-001.C2: 12 kWh is late at the
	// cautious rate but reachable at full draw: neither met nor missed, with no time.
	if d, _, _ := todayAt(t, t0, eveningWith("12", "[mon]"), "by evening"); !d.HasVerdict || d.Met || !d.NotYetKnown || !d.Expected.IsZero() {
		t.Errorf("near-miss: %+v, want the finish not yet known, with no expected time", d)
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

func windowDemand(from, until, days string) string {
	return `  demands:
    - name: night
      load: car
      days: ` + days + `
      from: "` + from + `"
      until: "` + until + `"
`
}

// REQ-DEMAND-WINDOWS-001.C1, JRN-SET-POLICY-001.C6: a window belongs to the
// day it began, so a span past midnight is today's plan the next morning, and
// the plan says upcoming, active or ended by the clock alone. Positive: one
// that began yesterday and runs on is active, one that began yesterday and
// ended today is ended, today's own is upcoming then active. Near-miss: a day
// not in the list and the day after a window ended do not apply. Boundary: the
// state flips exactly at the window's start and exactly at its end, and a
// second either side of each is the other state, whichever day began it.
func TestTodaysPlanClassifiesAWindowByItsOwnDayAndTheInstantsItStartsAndEnds(t *testing.T) {
	const (
		monStart = 11 * time.Hour // Monday 22:00 local, t0 being 11:00
		tueEnd   = 15 * time.Hour // Tuesday 02:00
		tueStart = 35 * time.Hour // Tuesday 22:00
		tueNoon  = 23 * time.Hour
		wedNoon  = 47 * time.Hour
	)
	type want struct {
		applies bool
		state   string
		start   time.Duration
		end     time.Duration
	}
	for _, c := range []struct {
		name  string
		days  string
		from  string
		until string
		at    time.Duration
		want  want
	}{
		{"overnight, a second before its start", "[mon]", "22:00", "02:00", monStart - time.Second, want{true, loop.TodayUpcoming, monStart, tueEnd}},
		{"overnight, exactly at its start", "[mon]", "22:00", "02:00", monStart, want{true, loop.TodayActive, monStart, tueEnd}},
		{"overnight, past midnight into the next day", "[mon]", "22:00", "02:00", 14 * time.Hour, want{true, loop.TodayActive, monStart, tueEnd}},
		{"overnight, a second before its end", "[mon]", "22:00", "02:00", tueEnd - time.Second, want{true, loop.TodayActive, monStart, tueEnd}},
		{"overnight, exactly at its end", "[mon]", "22:00", "02:00", tueEnd, want{true, loop.TodayEnded, monStart, tueEnd}},
		{"overnight, a second after its end", "[mon]", "22:00", "02:00", tueEnd + time.Second, want{true, loop.TodayEnded, monStart, tueEnd}},
		{"overnight, ended earlier on the day after it began", "[mon]", "22:00", "02:00", tueNoon, want{true, loop.TodayEnded, monStart, tueEnd}},
		{"overnight, two days after it began", "[mon]", "22:00", "02:00", wedNoon, want{}},
		{"overnight of two days, past midnight is yesterday's", "[mon, tue]", "22:00", "02:00", 14 * time.Hour, want{true, loop.TodayActive, monStart, tueEnd}},
		{"overnight of two days, exactly at yesterday's end", "[mon, tue]", "22:00", "02:00", tueEnd, want{true, loop.TodayEnded, monStart, tueEnd}},
		{"overnight of two days, the one ended today stays today's until the next begins", "[mon, tue]", "22:00", "02:00", tueStart - time.Second, want{true, loop.TodayEnded, monStart, tueEnd}},
		{"overnight of two days, today's exactly at its start", "[mon, tue]", "22:00", "02:00", tueStart, want{true, loop.TodayActive, tueStart, tueStart + 4*time.Hour}},
		{"daytime, a second before its start", "[mon]", "09:00", "20:00", -2*time.Hour - time.Second, want{true, loop.TodayUpcoming, -2 * time.Hour, 9 * time.Hour}},
		{"daytime, exactly at its start", "[mon]", "09:00", "20:00", -2 * time.Hour, want{true, loop.TodayActive, -2 * time.Hour, 9 * time.Hour}},
		{"daytime, a second before its end", "[mon]", "09:00", "20:00", 9*time.Hour - time.Second, want{true, loop.TodayActive, -2 * time.Hour, 9 * time.Hour}},
		{"daytime, exactly at its end", "[mon]", "09:00", "20:00", 9 * time.Hour, want{true, loop.TodayEnded, -2 * time.Hour, 9 * time.Hour}},
		{"daytime, on a day not listed", "[tue]", "09:00", "20:00", 0, want{}},
		{"daytime of the day before, not listed today", "[mon]", "09:00", "20:00", tueNoon, want{}},
	} {
		d, _, _ := todayAt(t, t0.Add(c.at), windowDemand(c.from, c.until, c.days), "night")
		got := want{d.Applies, d.State, 0, 0}
		if d.Applies {
			got.start, got.end = d.Start.Sub(t0), d.End.Sub(t0)
		}
		if got != c.want {
			t.Errorf("%s: applies %v, %v from %v to %v, want applies %v, %v from %v to %v", c.name,
				got.applies, got.state, got.start, got.end, c.want.applies, c.want.state, c.want.start, c.want.end)
		}
	}
}

func eveningFrom(from, target string) string {
	return `  demands:
    - name: by evening
      load: car
      days: [mon]
      from: "` + from + `"
      until: "20:00"
      target_kwh: ` + target + `
      deadline: "18:00"
`
}

// JRN-SET-POLICY-001.C6, DEC-MISSED-DEADLINE-STAYS-URGENT: a standing deadline
// demand needs grid from its latest start and not before, judged from the later
// of now and its window's start, and one already urgent stays urgent. The
// target of 8.28 kWh takes 6 hours at the predicted 1380 W, which with the
// margin gives a latest start of 11:45. Positive: from 11:45 it needs grid.
// Near-miss: a second before it does not, with grid from 11:45 shown. Boundary:
// a window beginning exactly at 11:45, seen before it begins, needs grid from
// its start, one beginning a minute earlier does not, and an active demand
// already urgent keeps needing grid when delivery since would have put its
// latest start well on, which one never urgent does not.
func TestTodaysPlanNeedsGridFromTheLatestStartOfAStandingDemandAndKeepsAnUrgentOne(t *testing.T) {
	t.Parallel()
	latest := 45 * time.Minute
	for _, c := range []struct {
		name string
		at   time.Duration
		grid bool
	}{{"a second before its latest start", latest - time.Second, false}, {"exactly at its latest start", latest, true}, {"a second after", latest + time.Second, true}} {
		d, _, _ := todayAt(t, t0.Add(c.at), eveningFrom("09:00", "8.28"), "by evening")
		if d.NeedsGrid != c.grid || !d.RunFrom.Equal(t0.Add(c.at)) {
			t.Errorf("%s: needs grid %v running from %s, want %v from now", c.name, d.NeedsGrid, d.RunFrom, c.grid)
		}
		if !c.grid && !d.GridFrom.Equal(t0.Add(latest)) {
			t.Errorf("%s: grid from %s, want its latest start %s", c.name, d.GridFrom, t0.Add(latest))
		}
	}
	for _, c := range []struct {
		name string
		from string
		run  time.Duration
		grid bool
	}{{"a window beginning a minute before the latest start", "11:44", 44 * time.Minute, false},
		{"a window beginning at the latest start", "11:45", 45 * time.Minute, true},
		{"a window beginning after it", "12:30", 90 * time.Minute, true}} {
		d, _, _ := todayAt(t, t0, eveningFrom(c.from, "8.28"), "by evening")
		if d.State != loop.TodayUpcoming || d.NeedsGrid != c.grid || !d.RunFrom.Equal(t0.Add(c.run)) {
			t.Errorf("%s: %v needs grid %v from %s, want upcoming, %v from %s", c.name, d.State, d.NeedsGrid, d.RunFrom, c.grid, t0.Add(c.run))
		}
	}

	// Delivery of 7 kWh leaves 1.28 kWh, whose latest start is hours later.
	// Urgent at 11:46 before that delivery, the demand stays urgent; with the
	// delivery before it, it never was.
	run := func(deliverAt time.Duration) loop.TodayDemand {
		r, v := progressRig(t, t0, t.TempDir(), eveningFrom("09:00", "8.28"))
		r.loop.Start()
		defer r.loop.Stop()
		stop := r.meter(time.Second)
		defer stop()
		registerAt(r, 0)
		r.clock.Advance(deliverAt)
		registerAt(r, 7000)
		r.clock.Advance(46*time.Minute - deliverAt)
		return v.last().Today[0]
	}
	if d := run(46*time.Minute - 10*time.Second); !d.NeedsGrid || d.State != loop.TodayActive {
		t.Errorf("already urgent: %+v, want it to keep needing grid after delivery", d)
	}
	if d := run(time.Minute); d.NeedsGrid || d.State != loop.TodayActive {
		t.Errorf("never urgent: %+v, want no grid needed with its target nearly reached", d)
	}
}
