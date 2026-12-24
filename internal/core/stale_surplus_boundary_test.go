package core_test

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
)

// OBL-SAFETY-001.C1: a load already running is never raised on account of
// surplus that rests on a site measurement as old as its freshness bound, on
// every path that can raise it, while the same surplus a nanosecond inside the
// bound does raise it. Each case runs a load through the decision step and the
// safety check, and the report names the peak command reached.

const surplusW = 6000.0

// raisedFrom is the peak command reached over ticks decisions, 5 s apart from
// at, of a load that obeys its command and whose grid reading shows an export
// of surplusW more than it draws, received age before each decision.
func raisedFrom(c *safetycheck.Check, cfg core.Config, st core.State, at time.Time, ticks int, age time.Duration,
	base func(now time.Time, drawW float64) core.Inputs) float64 {
	peak, _ := decidedFrom(c, cfg, st, at, ticks, age, base, nil)
	return peak
}

// decidedFrom is [raisedFrom] with each tick's inputs edited further by spoil,
// and it reports as well how many of the decisions named the stale
// measurements as their binding constraint, where surplus counts as zero.
func decidedFrom(c *safetycheck.Check, cfg core.Config, st core.State, at time.Time, ticks int, age time.Duration,
	base func(now time.Time, drawW float64) core.Inputs, spoil func(in *core.Inputs, now time.Time)) (peak float64, stale int) {
	cmd := st.Command.W()
	for i := 1; i <= ticks; i++ {
		now := at.Add(time.Duration(i) * 5 * time.Second)
		in := base(now, cmd)
		in.Site.Grid = coretest.R(cmd-surplusW, now.Add(-age))
		if spoil != nil {
			spoil(&in, now)
		}
		var d core.Decision
		d, st = c.Decide(cfg, in, st, now)
		cmd = d.Command.W()
		peak = math.Max(peak, cmd)
		if d.Binding == core.BindingStale {
			stale++
		}
	}
	return peak, stale
}

// steadyLoop is the closed-loop load brought to a steady 2000 W under cfg,
// its battery, where declared, idle.
func steadyLoop(t *testing.T, cfg core.Config) *coretest.Loop {
	t.Helper()
	l := coretest.NewLoop(t, cfg)
	if cfg.Site.BatteryDeclared {
		l.Battery = coretest.Fixed(0)
	}
	l.SurplusW = 2200
	l.Run(3 * time.Minute)
	if l.D.Command.W() != 2000 {
		t.Fatalf("setup: %+v, want a steady 2000 W", l.D)
	}
	return l
}

// OBL-SAFETY-001.C1: a running load is not raised on a measurement as old as
// its freshness bound.
func TestRunningLoadNotRaisedOnSurplusAsOldAsItsBound(t *testing.T) {
	maxAge := coretest.Cfg.Site.Grid.MaxAge
	t.Run("grid, running load", func(t *testing.T) {
		peak := func(age time.Duration) float64 {
			l := steadyLoop(t, coretest.Cfg)
			return raisedFrom(l.C, coretest.Cfg, l.St, l.Now, 120, age, func(now time.Time, w float64) core.Inputs {
				in := coretest.Fresh(now)
				in.LoadDraw = coretest.R(w, now)
				return in
			})
		}
		if got := peak(maxAge - time.Nanosecond); got <= 2000 {
			t.Fatalf("surplus a nanosecond inside the bound left the load at %v W: the case proves nothing", got)
		}
		for _, age := range []time.Duration{maxAge, maxAge + time.Nanosecond} {
			// OBL-SAFETY-001.C1: removing the grid's age check lets the load rise above 2000 W
			if got := peak(age); got > 2000 {
				t.Errorf("surplus %s old, against a bound of %s, raised the running load to %v W", age, maxAge, got)
			}
		}
	})

	t.Run("declared battery, running load", func(t *testing.T) {
		bcfg := coretest.BatteryCfg(coretest.Cfg)
		bMax := bcfg.Site.Battery.MaxAge
		peak := func(age time.Duration) float64 {
			l := steadyLoop(t, bcfg)
			return raisedFrom(l.C, bcfg, l.St, l.Now, 120, 0, func(now time.Time, w float64) core.Inputs {
				in := coretest.Fresh(now)
				in.LoadDraw = coretest.R(w, now)
				in.Site.Battery = coretest.R(0, now.Add(-age))
				return in
			})
		}
		if got := peak(bMax - time.Nanosecond); got <= 2000 {
			t.Fatalf("a battery reading a nanosecond inside its bound left the load at %v W: the case proves nothing", got)
		}
		for _, age := range []time.Duration{bMax, bMax + time.Nanosecond} {
			// OBL-SAFETY-001.C1: removing the battery from the site's freshness rule lets the load rise
			if got := peak(age); got > 2000 {
				t.Errorf("a battery reading %s old, against a bound of %s, let the running load be raised to %v W", age, bMax, got)
			}
		}
	})

	t.Run("declared battery, load not running", func(t *testing.T) {
		bcfg := coretest.BatteryCfg(coretest.Cfg)
		bMax := bcfg.Site.Battery.MaxAge
		peak := func(age time.Duration) float64 {
			return raisedFrom(safetycheck.New(t), bcfg, core.State{}, coretest.T0, 60, 0, func(now time.Time, w float64) core.Inputs {
				in := coretest.Fresh(now)
				in.LoadDraw = coretest.R(w, now)
				in.Site.Battery = coretest.R(0, now.Add(-age))
				return in
			})
		}
		if got := peak(bMax - time.Nanosecond); got <= 0 {
			t.Fatal("a battery reading a nanosecond inside its bound never started the load: the case proves nothing")
		}
		for _, age := range []time.Duration{bMax, bMax + time.Nanosecond, time.Hour} {
			if got := peak(age); got > 0 {
				t.Errorf("a battery reading %s old, against a bound of %s, started the load at %v W", age, bMax, got)
			}
		}
	})

	t.Run("restart after a lost link, taken over at the floor", func(t *testing.T) {
		cfg := coretest.Cfg
		cfg.LossBound = 30 * time.Second
		floor := cfg.Load.FloorW
		peak := func(age time.Duration) float64 {
			c, d, st := lostAndBack(t, coretest.Cfg, nil, func(now time.Time) core.Inputs {
				in := drawing(now, 3000)
				in.RunState = protect.Running
				in.Site.Grid = coretest.R(3000-surplusW, now.Add(-age))
				return in
			})
			if d.Command.W() < floor {
				t.Fatalf("setup: on its return %+v, want at least the %v W floor", d, floor)
			}
			st.Command = d.Command
			return math.Max(d.Command.W(), raisedFrom(c, cfg, st, coretest.At(time.Minute), 120, age, func(now time.Time, w float64) core.Inputs {
				in := drawing(now, w)
				in.RunState = protect.Running
				return in
			}))
		}
		if got := peak(maxAge - time.Nanosecond); got <= floor {
			t.Fatalf("surplus a nanosecond inside the bound left the restarted load at %v W: the case proves nothing", got)
		}
		for _, age := range []time.Duration{maxAge, maxAge + time.Nanosecond} {
			// OBL-SAFETY-001.C1: a restart path that judged freshness on its own, or with > for >=, raises it
			if got := peak(age); got > floor {
				t.Errorf("surplus %s old, against a bound of %s, raised the restarted load to %v W (floor %v W)", age, maxAge, got, floor)
			}
		}
	})

	t.Run("resume of a load that stopped by itself", func(t *testing.T) {
		cfg := retrying()
		resumes := func(age time.Duration) (n int, peak float64) {
			c, st := running(t, 3000)
			for k := 1; k <= 60; k++ {
				now := coretest.At(time.Duration(k) * 5 * time.Second)
				w := 0.0 // it stops drawing after the first decision
				if k == 1 {
					w = 3000
				}
				in := drawing(now, w)
				in.Site.Grid = coretest.R(-surplusW, now.Add(-age))
				var d core.Decision
				d, st = c.Decide(cfg, in, st, now)
				if d.Resume {
					n++
				}
				peak = math.Max(peak, d.Command.W())
			}
			return n, peak
		}
		if n, _ := resumes(maxAge - time.Nanosecond); n == 0 {
			t.Fatal("surplus a nanosecond inside the bound never resumed the load: the case proves nothing")
		}
		for _, age := range []time.Duration{maxAge, maxAge + time.Nanosecond} {
			// OBL-SAFETY-001.C1: a resume that counted surplus the grid's age check refuses is made here
			if n, peak := resumes(age); n != 0 || peak > 3000 {
				t.Errorf("surplus %s old, against a bound of %s: %d resumes, peak %v W; want none and never above the standing 3000 W", age, maxAge, n, peak)
			}
		}
	})
}
