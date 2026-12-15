package reqscenario_test

import (
	"math"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// multipleOf reports whether w is a whole number of steps.
func multipleOf(w, step float64) bool { return math.Abs(w/step-math.Round(w/step)) < 1e-9 }

// wholeSteps is the largest whole number of steps at or below w.
func wholeSteps(w, step float64) float64 { return math.Floor(w/step) * step }

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: a load seen to apply its commands at a
// coarser resolution than configured is thereafter commanded only in whole
// steps of it, at or below the intended draw (the surplus less the export
// margin). A coarser step is seen once the load is running and applies to
// every command after it.
func TestACoarserLoadIsCommandedCoarsely(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	const surplus = 3000.0
	intended := surplus - p.ExportMarginW
	// A level is held a hysteresis under the intended draw before it counts as sustained.
	settled := intended - p.HysteresisW
	run := func(observed float64) *rs.Rig {
		r := rs.New(t, rs.Setup{})
		r.SetSurplus(surplus)
		r.Run(5 * time.Minute)
		seen := len(r.Delivered())
		r.Observe(rs.Observation{StepW: observed})
		r.SetSurplus(surplus + 1) // a new site measurement to decide on
		r.Run(10 * time.Minute)
		for _, d := range r.Delivered()[seen:] {
			if d.W == 0 {
				continue
			}
			if !multipleOf(d.W, observed) || d.W > intended {
				t.Errorf("commanded at %v W after a step of %v W was seen, want a whole number of them at or below the intended %v W", d.W, observed, intended)
				break
			}
		}
		return r
	}
	t.Run("positive", func(t *testing.T) {
		coarse := 1000.0
		r := run(coarse)
		if got, want := r.LevelW(), wholeSteps(settled, coarse); got != want {
			t.Errorf("level %v W, want %v W: the surplus less the margin in whole steps of %v W", got, want, coarse)
		}
	})
	t.Run("near-miss: observed no coarser than configured", func(t *testing.T) {
		r := run(p.StepW)
		if got, want := r.LevelW(), wholeSteps(settled, p.StepW); got != want {
			t.Errorf("level %v W, want the configured resolution's %v W unchanged", got, want)
		}
	})
	t.Run("boundary: observed a watt coarser than configured", func(t *testing.T) {
		r := run(p.StepW + 1)
		if got, want := r.LevelW(), wholeSteps(settled, p.StepW+1); got != want {
			t.Errorf("level %v W, want %v W: whole steps of %v W at or below the intended %v W", got, want, p.StepW+1, intended)
		}
	})
}

// compare is the case table of the observations that would loosen how the load
// is commanded: one characteristic, its configured value, and the observation
// that is looser, equal to it and tighter.
type loosening struct {
	name           string
	loose          rs.Observation
	equal, tighter rs.Observation
	what           string
	observed       float64
	configured     float64
}

// asLooseAsItGets runs the case: a looser observation is reported with the
// observed and the configured values and changes no command; an equal and a
// tighter one are not reported.
func asLooseAsItGets(t *testing.T, c loosening, drive func(*rs.Rig)) {
	t.Helper()
	control := rs.New(t, rs.Setup{})
	drive(control)
	control.Run(10 * time.Minute)
	for _, k := range []struct {
		name     string
		o        rs.Observation
		reported bool
	}{{"positive", c.loose, true}, {"near-miss: tighter", c.tighter, false}, {"boundary: equal", c.equal, false}} {
		r := rs.New(t, rs.Setup{})
		r.Observe(k.o)
		drive(r)
		r.Run(10 * time.Minute)
		var got *rs.Reported
		for _, rep := range r.Reports() {
			if rep.What == c.what {
				got = &rep
			}
		}
		if k.reported {
			if got == nil || got.Observed != c.observed || got.Configured != c.configured {
				t.Errorf("%s: %s reported as %v (reports %v), want observed %v against configured %v", k.name, c.name, got, r.Reports(), c.observed, c.configured)
			}
			if !sameCommands(control, r) {
				t.Errorf("%s: a looser %s changed the commands the load received: applied, not only reported", k.name, c.name)
			}
		} else if got != nil {
			t.Errorf("%s: %s of %v reported (%v), want it not", k.name, c.name, k.o, got)
		}
	}
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C2: a higher draw than configured, seen of the
// load, is reported and not applied: a forced run is delivered at the
// configured maximum, and nothing is reported at or under it.
func TestAHigherMaximumIsReportedAndNotApplied(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	asLooseAsItGets(t, loosening{name: "maximum", what: "maximum", observed: p.MaxW + 1, configured: p.MaxW,
		loose: rs.Observation{MaxW: p.MaxW + 1}, equal: rs.Observation{MaxW: p.MaxW}, tighter: rs.Observation{MaxW: p.MaxW - 1}},
		func(r *rs.Rig) { r.RequestForced(2 * p.MaxW) })
	r := rs.New(t, rs.Setup{})
	r.Observe(rs.Observation{MaxW: 2 * p.MaxW})
	r.RequestForced(2 * p.MaxW)
	r.Run(time.Minute)
	if maxLevel(r) > p.MaxW {
		t.Errorf("commanded at %v W on an observed maximum above the configured %v W", maxLevel(r), p.MaxW)
	}
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C2: a finer resolution than configured, seen
// of the load, is reported and not applied: commands stay in whole steps of the
// configured one.
func TestAFinerResolutionIsReportedAndNotApplied(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	asLooseAsItGets(t, loosening{name: "resolution", what: "resolution", observed: p.StepW - 1, configured: p.StepW,
		loose: rs.Observation{StepW: p.StepW - 1}, equal: rs.Observation{StepW: p.StepW}, tighter: rs.Observation{StepW: p.StepW + 1}},
		func(r *rs.Rig) { r.SetSurplus(3000) })
	r := rs.New(t, rs.Setup{})
	r.Observe(rs.Observation{StepW: p.StepW / 2})
	r.SetSurplus(3000)
	r.Run(10 * time.Minute)
	if !multipleOf(r.LevelW(), p.StepW) {
		t.Errorf("commanded at %v W on a finer observed resolution, want whole steps of the configured %v W", r.LevelW(), p.StepW)
	}
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C2: a faster response than configured, seen of
// the load, is reported and not applied: the load is raised on the configured
// time, the same moments as with nothing seen.
func TestAFasterResponseIsReportedAndNotApplied(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	asLooseAsItGets(t, loosening{name: "response time", what: "response-time", observed: (p.ResponseTime - decisionEvery).Seconds(), configured: p.ResponseTime.Seconds(),
		loose: rs.Observation{ResponseTime: p.ResponseTime - decisionEvery}, equal: rs.Observation{ResponseTime: p.ResponseTime}, tighter: rs.Observation{ResponseTime: p.ResponseTime + decisionEvery}},
		func(r *rs.Rig) { r.SetSurplus(3000) })
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C2: a higher reading of the load's draw than
// configured (the load reading less than it draws) is reported and not applied:
// commands are as with a reading taken as it is.
func TestAHigherDrawReadingIsReportedAndNotApplied(t *testing.T) {
	asLooseAsItGets(t, loosening{name: "draw scale", what: "draw-scale", observed: 1.01, configured: 1,
		loose: rs.Observation{DrawScale: 1.01}, equal: rs.Observation{DrawScale: 1}, tighter: rs.Observation{DrawScale: 0.99}},
		func(r *rs.Rig) { r.SetSurplus(3000) })
}
