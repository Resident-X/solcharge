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

// REQ-PROTECTION-STATE-UNKNOWN-001.C3: every stop of a load counts toward its
// declared limit on stops, once, whatever caused it: surplus gone (the floor
// hold's import bound), a reduction for the peak-import cap to off, one for
// the site's import limit (the one cause excused from the protections),
// stale data outlasting its grace, a fault, a stop request, and the floor
// hold's time limit. DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING.
func TestEveryStopCauseCountsOnce(t *testing.T) {
	for name, c := range map[string]struct {
		cfg   func(*core.Config)
		cause func(*coretest.Loop)
		want  core.Binding
		limit time.Duration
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
	} {
		t.Run(name, func(t *testing.T) {
			cfg := protected(stopLimit)
			if c.cfg != nil {
				c.cfg(&cfg)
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

// REQ-PROTECTION-STATE-UNKNOWN-001.C3: a load the core runs that is lost, and
// stopped by its device fail-safe while lost, has stopped once, whatever is
// known of it on its return: the stop counts toward its declared limit on
// stops once it is seen stopped or next started, never twice and never not
// at all. DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING.
func TestLostLoadsFailSafeStopCountsOnce(t *testing.T) {
	unknown := func(now time.Time) core.Inputs {
		in := drawing(now, 0)
		in.LoadDraw = site.Reading{}
		return in
	}
	stopped := func(now time.Time) core.Inputs {
		in := drawing(now, 0)
		in.RunState = protect.Stopped
		return in
	}
	for name, c := range map[string]struct {
		minOn time.Duration
		ret   []func(now time.Time) core.Inputs
	}{
		"seen stopped on its return":               {ret: []func(time.Time) core.Inputs{stopped}},
		"unknown on its return, then seen stopped": {ret: []func(time.Time) core.Inputs{unknown, stopped}},
		// Its minimum on time, taken as running from its return, holds the
		// command to off, so it is seen stopped before the core stops it.
		"unknown on its return, held running, then seen stopped": {minOn: 10 * time.Minute,
			ret: []func(time.Time) core.Inputs{unknown, stopped}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := protected(stopLimit)
			cfg.Load.Protections.MinOn = c.minOn
			cfg.LossBound = 30 * time.Second
			chk, st := running(t, 3000)
			// Running past the part of the stop period before the core began.
			var d core.Decision
			now := coretest.T0
			for now.Before(coretest.At(3 * time.Minute)) {
				now = now.Add(5 * time.Second)
				d, st = chk.Decide(cfg, drawing(now, st.Command.W), st, now)
			}
			if !(d.Command.W > 0) || !st.Protect.Running || len(st.Protect.Stops) != 0 {
				t.Fatalf("setup: %+v, protection record %+v", d, st.Protect)
			}
			last := now
			for range 8 { // lost: its last report ages past the loss bound
				now = now.Add(5 * time.Second)
				in := drawing(now, 0)
				in.LoadDraw, in.LastReport = site.Reading{}, last
				d, st = chk.Decide(cfg, in, st, now)
			}
			if !d.Command.None {
				t.Fatalf("setup: not lost: %+v", d)
			}
			for _, r := range c.ret {
				now = now.Add(5 * time.Second)
				d, st = chk.Decide(cfg, r(now), st, now)
			}
			if n := len(st.Protect.Stops); n != 1 || st.Protect.StopPending {
				t.Fatalf("after its return (%+v): stops counted %v (pending %v), want the fail-safe stop once",
					d, st.Protect.Stops, st.Protect.StopPending)
			}
		})
	}
}
