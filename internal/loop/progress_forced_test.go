package loop_test

import (
	"slices"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/loop"
)

// forcedFor asks for a one-off forced run on the car for d.
func forcedFor(t *testing.T, r *rig, d time.Duration) {
	t.Helper()
	mustRequest(t, r, request.Request{Kind: request.Forced, W: 3000, For: d})
}

// underForcedRun is what the view shows during a one-off forced run, given what
// it shows without it: the source alone differs, and with no demand the run
// names itself.
func underForcedRun(without loop.Progress) loop.Progress {
	without.Source = loop.SourceOneOff
	if without.Demand == "" {
		without.Demand = "one-off forced run"
	}
	return without
}

// REQ-HA-LOAD-PROGRESS-001.C1, DEC-FORCED-RUN-KEEPS-THE-DEMAND-NAME: a one-off
// forced run reads as a one-off request over every demand and over none, and
// changes nothing else: the name and every figure are those of the decision
// without it, taken at the same instant. Near miss: before the request the
// source is the demand's own. Boundary: the decision that accepts the run shows
// it, and so does the last one before its end; the one at its end reads as
// without it.
func TestViewShowsAOneOffForcedRunAsAOneOffRequestAndNothingElseChanged(t *testing.T) {
	for _, c := range []struct {
		name           string
		policy         string
		at             time.Duration // from t0, 11:00 local
		wh             float64       // drawn before the run
		target         float64       // a one-off target in Wh, zero for none
		demand, source string        // without the run
		targetWh       float64
	}{
		{"standing demand", evening, 0, 1500, 0, "by evening", loop.SourceStanding, 8000},
		{"one-off target replacing a standing one", evening, 0, 1500, 12000, "by evening", loop.SourceOneOff, 12000},
		{"one-off target with no standing demand active", tuesdayOnly, 0, 0, 3000, "one-off target", loop.SourceOneOff, 3000},
		{"one-off target on a load with no standing demands", "", 0, 0, 3000, "one-off target", loop.SourceOneOff, 3000},
		{"scheduled forced run", freePower, 45 * time.Minute, 0, 0, "free power", loop.SourceForcedRun, 0},
		{"scheduled forced run over a standing demand", freePower + evening, 45 * time.Minute, 0, 0, "free power", loop.SourceForcedRun, 0},
		{"window closed", tuesdayOnly, 0, 0, 0, "", "", 0},
		{"every target reached", evening, 0, 8000, 0, "", "", 0},
		{"no standing demands", "", 0, 0, 0, "", "", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, v := progressRig(t, t0.Add(c.at), t.TempDir(), c.policy)
			r.loop.Start()
			defer r.loop.Stop()
			stop := r.meter(time.Second)
			defer stop()
			registerAt(r, 0)
			r.clock.Advance(10 * time.Second)
			if c.target > 0 {
				oneOffWh(t, r, c.target, time.Time{})
			}
			registerAt(r, c.wh)
			r.clock.Advance(10 * time.Second)
			r.loop.Measured() // a second decision at this instant, as the run's is
			without := v.last().Loads[0].Progress
			if without.Demand != c.demand || without.Source != c.source || without.TargetWh != c.targetWh {
				t.Fatalf("before the run progress %+v, want demand %q from %q toward %v Wh", without, c.demand, c.source, c.targetWh)
			}
			forcedFor(t, r, time.Minute)
			accepted := v.last()
			end := accepted.At.Add(time.Minute)
			if g, want := accepted.Loads[0].Progress, underForcedRun(without); g != want {
				t.Errorf("as the run is accepted progress\n%+v\nwant\n%+v", g, want)
			}
			r.clock.Advance(end.Add(-time.Second).Sub(r.clock.Now()))
			if g := progressAt(t, v, end.Add(-time.Second)); g.Source != loop.SourceOneOff || g.Demand != underForcedRun(without).Demand || g.TargetWh != c.targetWh {
				t.Errorf("a second before the run ends progress %+v", g)
			}
			r.clock.Advance(time.Second)
			if g := progressAt(t, v, end); g.Source != c.source || g.Demand != c.demand || g.TargetWh != c.targetWh {
				t.Errorf("as the run ends progress %+v, want demand %q from %q again", g, c.demand, c.source)
			}
		})
	}
}

// DEC-FORCED-RUN-KEEPS-THE-DEMAND-NAME: the energy the run draws counts toward
// the demand's progress, and a target the run reaches leaves no demand, so the
// run names itself. Near miss: short of the target the demand is still shown.
func TestViewCountsTheForcedRunsEnergyTowardTheDemandItRunsBeside(t *testing.T) {
	for _, c := range []struct {
		name   string
		policy string
		target float64 // a one-off target in Wh, zero for the standing 8 kWh
	}{{"standing demand", evening, 0}, {"one-off target", "", 3000}} {
		t.Run(c.name, func(t *testing.T) {
			r, v := progressRig(t, t0, t.TempDir(), c.policy)
			r.loop.Start()
			defer r.loop.Stop()
			stop := r.meter(time.Second)
			defer stop()
			registerAt(r, 0)
			r.clock.Advance(10 * time.Second)
			want := 8000.0
			if c.target > 0 {
				want = c.target
				oneOffWh(t, r, c.target, time.Time{})
			}
			name := v.last().Loads[0].Progress.Demand
			forcedFor(t, r, time.Hour)
			registerAt(r, want-100) // short by more than the run draws meanwhile
			r.clock.Advance(10 * time.Second)
			g := v.last().Loads[0].Progress
			if g.Demand != name || g.Source != loop.SourceOneOff || g.TargetWh != want || g.DeliveredWh < want-100 || g.DeliveredWh >= want {
				t.Errorf("short of the target progress %+v, want %q with about %v of %v Wh delivered", g, name, want-100, want)
			}
			registerAt(r, want)
			r.clock.Advance(10 * time.Second)
			if g := v.last().Loads[0].Progress; g != (loop.Progress{Demand: "one-off forced run", Source: loop.SourceOneOff}) {
				t.Errorf("at the target progress %+v, want the run alone with no target", g)
			}
		})
	}
}

// DEC-FORCED-RUN-KEEPS-THE-DEMAND-NAME: the missed-deadline alert, the
// expectation, grid import needed and overdue are unchanged by a one-off forced
// run, before the deadline and past it.
func TestViewKeepsTheMissedDeadlineAlertThroughAForcedRun(t *testing.T) {
	for _, c := range []struct {
		name    string
		before  time.Duration // how long before the 18:00 deadline the run is asked for
		overdue bool
	}{{"will miss", 10 * time.Minute, false}, {"missed", -time.Minute, true}} {
		t.Run(c.name, func(t *testing.T) {
			r, v := progressRig(t, t0.Add(6*time.Hour+30*time.Minute), t.TempDir(), evening)
			r.loop.Start()
			defer r.loop.Stop()
			stop := r.meter(time.Second)
			defer stop()
			registerAt(r, 0)
			r.clock.Advance(t0.Add(7 * time.Hour).Add(-c.before).Sub(r.clock.Now()))
			r.loop.Measured() // a second decision at this instant, as the run's is
			without := v.last().Loads[0]
			if !without.Progress.WillMiss || !without.Progress.ImportNeeded || without.Progress.Overdue != c.overdue || !slices.Contains(kinds(without.Alerts), loop.AlertDeadline) {
				t.Fatalf("before the run progress %+v, alerts %v", without.Progress, kinds(without.Alerts))
			}
			forcedFor(t, r, time.Hour)
			g := v.last().Loads[0]
			if want := underForcedRun(without.Progress); g.Progress != want {
				t.Errorf("during the run progress\n%+v\nwant\n%+v", g.Progress, want)
			}
			if !slices.Equal(g.Alerts, without.Alerts) || g.Progress.Expectation() != without.Progress.Expectation() {
				t.Errorf("during the run alerts %+v, want %+v", g.Alerts, without.Alerts)
			}
		})
	}
}
