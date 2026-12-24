package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// JRN-UNATTENDED-DAY-001.C3, OBL-OBJECTIVE-001.C4: a deadline that a configured
// limit makes unmeetable is reported, as the deadline-will-be-missed alert the
// loop raises to the owner, before the deadline passes. The cause is a limit
// of the configuration, never the clock or the simulated load, whose own cap is
// never set: the load's hard limit, the site's hard limit or the standing
// policy's peak-import cap, each the binding one because the load's cautious
// rate is stated above them.
//   - Positive: a limit far below what the target needs is reported before the
//     deadline, the target then missed.
//   - Near-miss: a limit that just suffices, the target sized to it with slack
//     for the load's start-up, gives no report and the target is met.
//   - Boundary: a limit one step (an amp, or the power step) short of that is
//     reported before the deadline, the target then missed.
func TestADeadlineALimitMakesUnmeetableIsReportedBeforeItPasses(t *testing.T) {
	t.Parallel()
	const slack = time.Minute // for the load's start-up: its first draw comes a decision after the request
	epoch := rs.New(t, rs.Setup{}).Epoch()
	deadline := epoch.Add(90 * time.Minute)
	base := rs.Setup{CautiousRateW: "9000", Load: rs.LoadModel{EnergyMeter: true}}
	// A limit is a setup and a peak cap, and the power it lets the load draw.
	type limit struct {
		setup rs.Setup
		capW  float64
	}
	// drawW is the power a limit lets the load draw: the lower of the load's
	// ceiling under its hard limits and the peak cap where there is one.
	drawW := func(l limit) float64 {
		w := rs.New(t, l.setup).Params().MaxW
		if l.capW > 0 {
			w = min(w, l.capW)
		}
		return w
	}
	withLoad := func(a string) limit { s := base; s.LoadHardLimitA = a; return limit{setup: s} }
	withSite := func(a string) limit { s := base; s.SiteHardLimitA = a; return limit{setup: s} }
	step := rs.New(t, base).Params().StepW
	withCap := func(w float64) limit { return limit{setup: base, capW: w} }
	for _, kind := range []struct {
		name                 string
		suffices, short, far limit
	}{
		{"the load's hard limit", withLoad("16"), withLoad("15"), withLoad("8")},
		{"the site's hard limit", withSite("16"), withSite("15"), withSite("8")},
		{"the policy's peak-import cap", withCap(3680), withCap(3680 - step), withCap(1800)},
	} {
		// The target the sufficing limit just carries, less the start-up slack.
		window := deadline.Sub(epoch.Add(time.Minute)) - slack
		target := drawW(kind.suffices) * window.Hours()
		judge := func(t *testing.T, l limit) (alerts []rs.Alert, outs []rs.Outcome, r *rs.Rig) {
			t.Helper()
			r = rs.New(t, l.setup)
			if l.capW > 0 {
				r.PeakCap(l.capW)
			}
			r.Run(time.Minute)
			if err := r.RequestTarget(target, deadline); err != nil {
				t.Fatal(err)
			}
			runTo(r, 2500*time.Millisecond, deadline.Add(time.Minute))
			var missing []rs.Alert
			for _, a := range r.Alerts() {
				if a.Kind == rs.DeadlineMissAlert {
					missing = append(missing, a)
				}
			}
			return missing, r.Outcomes(), r
		}
		t.Run(kind.name+": a limit far below what the target needs is reported before the deadline", func(t *testing.T) {
			alerts, outs, r := judge(t, kind.far)
			if len(alerts) == 0 || !alerts[0].Raised.Before(deadline) || !alerts[0].Raised.Equal(firstServed(r)) {
				t.Errorf("alerts %+v, want the deadline-will-be-missed alert raised before the deadline %v, at the first decision that serves the request (%v), not once the load has drawn", alerts, deadline.Sub(epoch), firstServed(r).Sub(epoch))
			}
			if len(outs) != 0 || !r.Progress().Overdue {
				t.Errorf("outcomes %+v, progress %+v, want the target still short after the deadline: the scenario's premise is a limit that leaves it unreachable", outs, r.Progress())
			}
		})
		t.Run(kind.name+": a limit that just suffices gives no report", func(t *testing.T) {
			alerts, outs, r := judge(t, kind.suffices)
			if len(alerts) != 0 {
				t.Errorf("alerts %+v, want none under a limit that just suffices", alerts)
			}
			if len(outs) != 1 || !outs[0].Met {
				t.Errorf("outcomes %+v, want the target met: the scenario's premise is a limit that just suffices (drawing %v W)", outs, r.DrawW())
			}
		})
		t.Run(kind.name+": a limit one step short is reported before the deadline", func(t *testing.T) {
			alerts, outs, r := judge(t, kind.short)
			if len(alerts) == 0 || !alerts[0].Raised.Before(deadline) || !alerts[0].Raised.Equal(firstServed(r)) {
				t.Errorf("alerts %+v, want the deadline-will-be-missed alert raised before the deadline %v, at the first decision that serves the request (%v), not once the load has drawn", alerts, deadline.Sub(epoch), firstServed(r).Sub(epoch))
			}
			if len(outs) != 0 || !r.Progress().Overdue {
				t.Errorf("outcomes %+v, progress %+v, want the target still short after the deadline: the scenario's premise is a limit one step short", outs, r.Progress())
			}
		})
	}
}

// firstServed is the first decision at which the load's demand showed a target.
func firstServed(r *rs.Rig) time.Time {
	for _, p := range r.Progresses() {
		if p.HasTarget {
			return p.At
		}
	}
	return time.Time{}
}
