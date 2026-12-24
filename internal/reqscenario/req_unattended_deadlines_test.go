package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// PER-OWNER-001.C2: over four unattended days, with one demand for each weekday
// from the configuration alone and no surplus, a demand with a deadline is met
// on an easy day, and on a day whose target is all the load's limit can deliver
// by the deadline. A target one decision step of that limit beyond is reported
// missed, short by that step, and the easy day after it is met.
func TestConfiguredDeadlinesAreMetEveryAchievableDayUnattended(t *testing.T) {
	if testing.Short() {
		// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: slow, several virtual days.
		t.Skip("slow: several virtual days; runs in the daily full run and on demand")
	}
	t.Parallel()
	monday := londonMidnight(t, 2027, time.June, 7)
	const easyKWh, deadline = 1.0, time.Hour
	due := func(day int) time.Time { return monday.AddDate(0, 0, day).Add(deadline) }
	// rig is the site with each weekday's demand at its target.
	rig := func(t *testing.T, kwh ...float64) *rs.Rig {
		t.Helper()
		setup := dailySetup(monday)
		setup.LoadHardLimitA = "16"
		for i, k := range kwh {
			day := []string{"mon", "tue", "wed", "thu"}[i]
			setup.StandingDemands = append(setup.StandingDemands,
				rs.Window{Days: []string{day}, From: "00:00", Until: "00:00", TargetKWh: k, Deadline: "01:00"})
		}
		r := rs.New(t, setup)
		r.SetSurplus(0)
		return r
	}
	// deliverable is what the load has delivered at the day's deadline when
	// its demand asks for more than it can, after the days before it.
	deliverable := func(t *testing.T, before ...float64) float64 {
		t.Helper()
		r := rig(t, append(before, 100)...)
		runAt(r, due(len(before)))
		p, ok := progressAt(r, due(len(before)))
		if !ok {
			t.Fatalf("no decision at the deadline %v", due(len(before)))
		}
		// All it can deliver is what the load's limit allows by the deadline,
		// not whatever the program happened to deliver.
		if limit := r.Params().MaxW * deadline.Hours(); !wi(p.DeliveredWh, limit, 1e-6) {
			t.Fatalf("day %d: delivered %v Wh by the deadline, want the %v Wh the load's limit allows", len(before)+1, p.DeliveredWh, limit)
		}
		return p.DeliveredWh
	}
	// The float sums of a day's energy fall short of an equal target by a
	// rounding, so "all it can deliver" is a thousandth of a watt-hour less.
	just := (deliverable(t, easyKWh) - 0.001) / 1000
	all := deliverable(t, easyKWh, just)
	probe := rig(t, easyKWh)
	probe.Run(time.Minute)
	step := decisionStep(t, probe)
	stepWh := probe.Params().MaxW * step.Hours()
	if !(just > 2*easyKWh) || !(stepWh > 1) {
		t.Fatalf("premise: all the load can deliver is %v kWh and a step is %v Wh", just, stepWh)
	}

	r := rig(t, easyKWh, just, (all+stepWh)/1000, easyKWh)
	runAt(r, monday.AddDate(0, 0, 4))
	out := r.Outcomes()
	if len(out) != 4 {
		t.Fatalf("outcomes %+v, want one for each day", out)
	}
	for i, o := range out {
		if missed := i == 2; o.Met == missed || !o.Deadline.Equal(due(i)) {
			t.Errorf("day %d: outcome %+v, want met %v, due %v", i+1, o, !missed, due(i))
		}
	}
	if got := out[2].ShortfallWh; !wi(got, stepWh, 0.01) {
		t.Errorf("day 3: short by %v Wh, want the one step's %v Wh", got, stepWh)
	}
}
