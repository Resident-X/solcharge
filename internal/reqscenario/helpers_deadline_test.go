package reqscenario_test

import (
	"math"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// dlCapW is what the closed-loop load draws whatever it is offered in the
// deadline scenarios: a steady draw, so the energy it delivers is its draw
// times the time it has drawn for, a number the scenario can work out from
// outside the program.
const dlCapW = 3600

// dlWindow is a standing demand of the load from the rig's epoch, surplus only,
// to reach targetWh by the deadline, which lies the given time after the epoch
// (hh:mm in the site's zone, the rig beginning at 12:00).
func dlWindow(until, deadline string, targetWh float64) rs.Window {
	return rs.Window{Days: allDaysList, From: "12:00", Until: until, TargetKWh: targetWh / 1000, Deadline: deadline}
}

// dlRig is a rig whose load meters its energy and draws dlCapW whatever it is
// offered, with the standing demand given.
func dlRig(t *testing.T, w rs.Window) *rs.Rig {
	t.Helper()
	r := rs.New(t, rs.Setup{Load: rs.LoadModel{EnergyMeter: true}, StandingDemands: []rs.Window{w}})
	r.Cap(dlCapW)
	return r
}

// decisionStep is the least time between two decisions of the load, the step
// the program counts a deadline's interval in.
func decisionStep(t *testing.T, r *rs.Rig) time.Duration {
	t.Helper()
	ds := r.Decisions()
	step := time.Duration(0)
	for i := 1; i < len(ds); i++ {
		if g := ds[i].At.Sub(ds[i-1].At); g > 0 && (step == 0 || g < step) {
			step = g
		}
	}
	if step == 0 {
		t.Fatal("the load has not decided twice")
	}
	return step
}

// runTo advances the rig to the virtual time at, a decision step at a time.
func runTo(r *rs.Rig, step time.Duration, at time.Time) {
	for r.Epoch().Add(r.Elapsed()).Before(at) {
		r.Run(min(step, at.Sub(r.Epoch().Add(r.Elapsed()))))
	}
}

// firstDrawAt is when the load was first commanded above off in a rig built
// with an urgent demand from the epoch: from then it draws dlCapW, so the
// energy it has delivered at a time is the draw times the time since.
func firstDrawAt(t *testing.T, w rs.Window) time.Time {
	t.Helper()
	r := dlRig(t, w)
	r.Run(time.Minute)
	for _, c := range r.Changes() {
		if c.W > 0 {
			return c.At
		}
	}
	t.Fatal("the probe load was never commanded above off")
	return time.Time{}
}

// deliveredBy is the energy a load drawing dlCapW since from has delivered at t.
func deliveredBy(from, t time.Time) float64 { return dlCapW * t.Sub(from).Hours() }

// progressAt is the load's progress at the decision taken at t.
func progressAt(r *rs.Rig, t time.Time) (rs.Progress, bool) {
	for _, p := range r.Progresses() {
		if p.At.Equal(t) {
			return p, true
		}
	}
	return rs.Progress{}, false
}

// wi is x within eps of want.
func wi(x, want, eps float64) bool { return math.Abs(x-want) <= eps }

// firstRaiseFrom is the first command at or after t that took the load above
// off, and whether there was one.
func firstRaiseFrom(r *rs.Rig, t time.Time) (rs.Delivery, bool) {
	for _, c := range r.Changes() {
		if c.W > 0 && !c.At.Before(t) {
			return c, true
		}
	}
	return rs.Delivery{}, false
}

// sameTime is a and b within a millisecond: the program's latest starts are
// worked out in floating point.
func sameTime(a, b time.Time) bool { return a.Sub(b) < time.Millisecond && b.Sub(a) < time.Millisecond }

// decisionAtOrAfter is the first decision at or after t, decisions falling a step
// apart from the rig's epoch.
func decisionAtOrAfter(epoch time.Time, step time.Duration, t time.Time) time.Time {
	d := t.Sub(epoch)
	n := d / step
	if d%step != 0 {
		n++
	}
	return epoch.Add(n * step)
}
