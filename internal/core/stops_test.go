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
// neither reported nor measured) and "stopped" (it reports itself stopped).
type lostStop struct {
	off   bool
	minOn time.Duration
	steps []string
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
			for l.D.Command.W > 0 && l.Now.Sub(from) <= c.limit {
				l.Tick()
			}
			if l.D.Command.W != 0 || l.D.Binding != c.want {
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
	cfg.LossBound = 30 * time.Second
	base := func(now time.Time) core.Inputs {
		in := drawing(now, 0)
		if c.off {
			in.Site.Grid = coretest.R(500, now) // no surplus: it stays off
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
		in.LoadDraw = coretest.R(st.Command.W, now)
		d, st = chk.Decide(cfg, in, st, now)
	}
	if (d.Command.W > 0) == c.off || st.Protect.Running == c.off || len(st.Protect.Stops) != 0 {
		t.Fatalf("setup: %+v, protection record %+v", d, st.Protect)
	}
	for _, step := range c.steps {
		switch step {
		case "lose":
			last := now
			for range 8 { // its last report ages past the loss bound
				now = now.Add(5 * time.Second)
				in := base(now)
				in.LoadDraw, in.LastReport = site.Reading{}, last
				d, st = chk.Decide(cfg, in, st, now)
			}
			if !d.Command.None {
				t.Fatalf("setup: not lost: %+v", d)
			}
		case "unknown", "stopped":
			now = now.Add(5 * time.Second)
			in := base(now)
			if step == "unknown" {
				in.LoadDraw = site.Reading{}
			} else {
				in.RunState = protect.Stopped
			}
			d, st = chk.Decide(cfg, in, st, now)
		}
	}
	if n := len(st.Protect.Stops); n != 1 || st.Protect.StopPending {
		t.Fatalf("after %v (%+v): stops counted %v (pending %v), want the stop once", c.steps, d,
			st.Protect.Stops, st.Protect.StopPending)
	}
	for range 3 { // re-ticks on the same evidence count nothing more
		now = now.Add(5 * time.Second)
		in := base(now)
		in.RunState = protect.Stopped
		d, st = chk.Decide(cfg, in, st, now)
	}
	if n := len(st.Protect.Stops); n != 1 || st.Protect.StopPending {
		t.Fatalf("after re-ticks (%+v): stops counted %v (pending %v), want the stop once", d,
			st.Protect.Stops, st.Protect.StopPending)
	}
}
