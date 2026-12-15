package core_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// stopLimit declares a limit on stops wide enough that none of these stops is
// held by it, over a period that has passed since the core began by the time
// the load runs steadily, so only the stops counted after that are read.
var stopLimit = protect.Declared{MaxStops: 5, StopPeriod: 2 * time.Minute}

// stopsOnce ticks the loop, whose load has just been commanded off, until it
// has been seen stopped for a while, and checks the stop was counted toward
// the declared limit on stops once.
func stopsOnce(t *testing.T, l *coretest.Loop) {
	t.Helper()
	l.Run(30 * time.Second) // seen stopped
	if n := len(l.St.Protect.Stops); n != 1 || l.St.Protect.StopPending {
		t.Fatalf("stops counted %v (pending %v) after the stop at %s, want one", l.St.Protect.Stops,
			l.St.Protect.StopPending, l.Now.Format(time.RFC3339))
	}
}

// lostStop is a stop cause of a lost load: from a load the core runs (or, with
// off, one its record holds stopped), the steps after it has run past the
// part of the stop period before the core began: "lose" (its last report
// ages past the loss bound), "unknown" (it reports again with its run state
// neither reported nor measured), "running" (it reports again, or is still
// seen, running at the draw it last had), "cut" (an import cuts its command
// above its floor), "off" (a stop request, kept from then on) and "stopped"
// (it reports itself stopped). With alt its device type declares the
// alternative reduction, and every tick it is seen running reports the
// command refused. With counts, each step is ticked again 3 times on the same
// evidence and the stops counted after it are counts[i]; without, the stop is
// counted once by the end. engaged names the step after which the
// alternative reduction must be engaged, and heldOnReturn says the stop
// request is held by the minimum on time on the "running" step.
type lostStop struct {
	off, alt, heldOnReturn bool
	minOn                  time.Duration
	steps                  []string
	counts                 []int
	engaged                string
}

// REQ-PROTECTION-STATE-UNKNOWN-001.C3: every stop of a load counts toward its
// declared limit on stops, once, whatever caused it: surplus gone (the floor
// hold's import bound), a reduction for the peak-import cap to off, one for
// the site's import limit (the one cause excused from the protections),
// stale data outlasting its grace, a fault, a stop request, the floor hold's
// time limit, and a lost load falling to its device fail-safe, which counts
// once it is seen stopped or next started, whatever is known of it on its
// return, never twice and never not at all. While its run state is unknown,
// the stop its return assumes and a fail-safe stop in a later lost stretch
// are one possible stop, counted once. DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING.
func TestEveryStopCauseCountsOnce(t *testing.T) {
	for name, c := range map[string]struct {
		cfg   func(*core.Config)
		cause func(*coretest.Loop)
		want  core.Binding
		limit time.Duration
		lost  *lostStop
	}{
		"surplus gone": {
			cfg:   func(c *core.Config) { c.Control.FloorHoldImportWh = 5 },
			cause: func(l *coretest.Loop) { l.SurplusW = 1000 },
			want:  core.BindingNoSustainedSurplus, limit: 3 * time.Minute,
		},
		"import cut to off": {
			cause: func(l *coretest.Loop) { l.SurplusW, l.In.PeakCapW = -3000, 500 },
			want:  core.BindingImportCap, limit: time.Minute,
		},
		"import limit": {
			cfg:   func(c *core.Config) { c.ImportLimitW = 500 },
			cause: func(l *coretest.Loop) { l.SurplusW = -3000 },
			want:  core.BindingImportCap, limit: time.Minute,
		},
		"stale data": {
			cause: func(l *coretest.Loop) { l.GridOff = true },
			want:  core.BindingStale, limit: 4 * time.Minute,
		},
		"fault": {
			cause: func(l *coretest.Loop) { l.In.Fault = true },
			want:  core.BindingFault, limit: time.Minute,
		},
		"request": {
			cause: func(l *coretest.Loop) { l.In.Request = core.Request{Kind: core.RequestStop} },
			want:  core.BindingRequest, limit: time.Minute,
		},
		"floor-hold expiry": {
			cause: func(l *coretest.Loop) { l.SurplusW = 1350 },
			want:  core.BindingNoSustainedSurplus, limit: 7 * time.Minute,
		},
		"lost, seen stopped on its return": {lost: &lostStop{steps: []string{"lose", "stopped"}}},
		"lost, unknown on its return, then seen stopped": {
			lost: &lostStop{steps: []string{"lose", "unknown", "stopped"}}},
		// Its minimum on time, taken as running from its return, holds the
		// command to off, so it is seen stopped before the core stops it.
		"lost, unknown on its return, held running, then seen stopped": {
			lost: &lostStop{minOn: 10 * time.Minute, steps: []string{"lose", "unknown", "stopped"}}},
		"lost, unknown on its return and held, lost again, then seen stopped": {
			lost: &lostStop{minOn: 10 * time.Minute, steps: []string{"lose", "unknown", "lose", "stopped"}}},
		// Its minimum on time, taken as running from its return, holds it as
		// it is, so its record never holds it running before it is seen.
		"stopped by the record, lost, unknown on its return and held, lost again, then seen stopped": {
			lost: &lostStop{off: true, minOn: 10 * time.Minute, steps: []string{"lose", "unknown", "lose", "stopped"}}},
		// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING: the alternative reduction
		// enforces only the core's own commanded stop, never the possible stop
		// of a load that runs by the record, so nothing counts until the off.
		"lost, seen running on its return, the alternative engages, then off and seen stopped": {
			lost: &lostStop{alt: true, steps: []string{"lose", "running", "off", "stopped"},
				counts: []int{0, 0, 1, 1}, engaged: "running"}},
		"the alternative engaged, lost, seen running on its return, then off and seen stopped": {
			lost: &lostStop{alt: true, steps: []string{"cut", "lose", "running", "off", "stopped"},
				counts: []int{0, 0, 0, 1, 1}, engaged: "cut"}},
		"lost, unknown on its return and held, the cut refused, then seen stopped": {
			lost: &lostStop{alt: true, minOn: 10 * time.Minute, steps: []string{"lose", "unknown", "cut", "stopped"},
				counts: []int{0, 0, 0, 1}}},
		"commanded off, refused, the alternative engages, then seen stopped": {
			lost: &lostStop{alt: true, steps: []string{"off", "stopped"}, counts: []int{1, 1}, engaged: "off"}},
		// A load seen running on its return while its record holds it stopped
		// has started then: its minimum on time holds the stop request from
		// the return, and its next stop is a second one.
		"commanded off, still running, lost, seen running on its return, then seen stopped": {
			lost: &lostStop{minOn: 2 * time.Minute, heldOnReturn: true, steps: []string{"off", "lose", "running", "stopped"},
				counts: []int{0, 0, 1, 2}}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := protected(stopLimit)
			if c.cfg != nil {
				c.cfg(&cfg)
			}
			if c.lost != nil {
				lostStopsOnce(t, cfg, *c.lost)
				return
			}
			l := coretest.Steady(t, cfg)
			if len(l.St.Protect.Stops) != 0 {
				t.Fatalf("setup: stops %v before the cause", l.St.Protect.Stops)
			}
			c.cause(l)
			from := l.Now
			for l.D.Command.W() > 0 && l.Now.Sub(from) <= c.limit {
				l.Tick()
			}
			if l.D.Command.W() != 0 || l.D.Binding != c.want {
				t.Fatalf("%+v at +%s, want off naming %s", l.D, l.Now.Sub(from), c.want)
			}
			stopsOnce(t, l)
		})
	}
}

// lostStopsOnce runs the lost-load cause c and checks the stop was counted
// once, with nothing left pending.
func lostStopsOnce(t *testing.T, cfg core.Config, c lostStop) {
	t.Helper()
	cfg.Load.Protections.MinOn = c.minOn
	cfg.Load.Alternative = c.alt
	cfg.LossBound = 30 * time.Second
	stopReq := false
	base := func(now time.Time) core.Inputs {
		in := drawing(now, 0)
		if c.off {
			in.Site.Grid = coretest.R(500, now) // no surplus: it stays off
		}
		if stopReq {
			in.Request = core.Request{Kind: core.RequestStop}
		}
		return in
	}
	w := 3000.0
	if c.off {
		w = 0
	}
	chk, st := running(t, w)
	// Running (or off) past the part of the stop period before the core began.
	var d core.Decision
	now := coretest.T0
	for now.Before(coretest.At(3 * time.Minute)) {
		now = now.Add(5 * time.Second)
		in := base(now)
		in.LoadDraw = coretest.R(st.Command.W(), now)
		d, st = chk.Decide(cfg, in, st, now)
	}
	if (d.Command.W() > 0) == c.off || st.Protect.Running == c.off || len(st.Protect.Stops) != 0 {
		t.Fatalf("setup: %+v, protection record %+v", d, st.Protect)
	}
	lastW := st.Command.W() // the draw it keeps while it refuses
	for i, step := range c.steps {
		if step == "off" {
			stopReq = true
		}
		tick := func() {
			now = now.Add(5 * time.Second)
			in := base(now)
			switch step {
			case "unknown":
				in.LoadDraw = site.Reading{}
			case "stopped":
				in.RunState = protect.Stopped
			case "running", "off", "cut":
				in.RunState, in.LoadDraw, in.Refused = protect.Running, coretest.R(lastW, now), c.alt
				if step == "cut" {
					in.Site.Grid = coretest.R(500, now) // an import: the command is cut, above its floor
				}
				if step == "cut" && !st.Protect.Known {
					in.RunState, in.LoadDraw = protect.Unknown, site.Reading{}
				}
			}
			d, st = chk.Decide(cfg, in, st, now)
		}
		if step == "lose" {
			last := now
			for range 8 { // its last report ages past the loss bound
				now = now.Add(5 * time.Second)
				in := base(now)
				in.LoadDraw, in.LastReport = site.Reading{}, last
				d, st = chk.Decide(cfg, in, st, now)
			}
			if !d.Command.None() {
				t.Fatalf("setup: not lost: %+v", d)
			}
		} else {
			tick()
		}
		if step == "running" && c.heldOnReturn && !(d.Command.W() > 0) {
			t.Fatalf("on its return: %+v, want the stop request held by the minimum on time", d)
		}
		if c.counts == nil {
			continue
		}
		if step != "lose" {
			for range 3 { // re-ticks on the same evidence count nothing more
				tick()
			}
		}
		if step == "cut" && c.engaged == "cut" && !(d.Command.W() > cfg.Load.FloorW) {
			t.Fatalf("after the cut: %+v, want a command above the floor", d)
		}
		if step == c.engaged && !st.Alternative {
			t.Fatalf("after %q: the alternative reduction is not engaged (%+v)", step, d)
		}
		if n := len(st.Protect.Stops); n != c.counts[i] {
			t.Fatalf("after %q (%+v): stops counted %v (pending %v), want %d", step, d, st.Protect.Stops,
				st.Protect.StopPending, c.counts[i])
		}
	}
	want := 1
	if c.counts != nil {
		want = c.counts[len(c.counts)-1]
	}
	if n := len(st.Protect.Stops); n != want || st.Protect.StopPending {
		t.Fatalf("after %v (%+v): stops counted %v (pending %v), want %d and none pending", c.steps, d,
			st.Protect.Stops, st.Protect.StopPending, want)
	}
	for range 3 { // re-ticks on the same evidence count nothing more
		now = now.Add(5 * time.Second)
		in := base(now)
		in.RunState = protect.Stopped
		d, st = chk.Decide(cfg, in, st, now)
	}
	if n := len(st.Protect.Stops); n != want || st.Protect.StopPending {
		t.Fatalf("after re-ticks (%+v): stops counted %v (pending %v), want %d", d,
			st.Protect.Stops, st.Protect.StopPending, want)
	}
}
