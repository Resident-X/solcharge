// Package coretest holds the fixtures every core test package shares: the
// start time, the freshness helpers, the base configuration, the ways a
// measurement can be stale, and the closed-loop harness. Only tests import
// it; no production code does.
package coretest

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// T0 is the start time every core test counts from.
var T0 = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

// At is the time d after T0.
func At(d time.Duration) time.Time { return T0.Add(d) }

// Cfg is the base configuration: a continuous load with a 1400 W floor, and
// the bounds, times and margins every core test starts from.
var Cfg = core.Config{
	Site: site.Config{Grid: site.Bounds{MaxAge: 60 * time.Second, Min: -30000, Max: 30000}, MaxGap: 12 * time.Second,
		Smooth: 30 * time.Second},
	Load: core.Load{FloorW: 1400, Draw: site.Bounds{MaxAge: 30 * time.Second, Min: -50, Max: 10800}},
	Control: continuous.Config{
		MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second,
		ExportMarginW: 100, HysteresisW: 50,
		StartTime:    60 * time.Second,
		EvidencePerW: 20 * time.Millisecond, EvidenceMin: 10 * time.Second, EvidenceFull: 60 * time.Second,
		ToleranceW: 300, UnderdrawTime: 45 * time.Second, HeadroomW: 400,
		FloorHoldTime: 5 * time.Minute,
	},
	StaleGrace: 2 * time.Minute,
	LossBound:  time.Minute,
}

// R is a reading of w received at the given time.
func R(w float64, received time.Time) site.Reading { return site.Reading{Value: w, Received: received} }

// Sourced is [R] from a source that reports its own clock and its
// availability: stamped by the source at the moment it was received.
func Sourced(w float64, received time.Time) site.Reading {
	r := R(w, received)
	r.SourceTime, r.SourceAvailable = received, true
	return r
}

// Fresh is a tick's inputs with every measurement received at now, for an
// available load that reported at now and whose fail-safe is confirmed armed.
func Fresh(now time.Time) core.Inputs {
	return core.Inputs{Site: site.Inputs{Grid: R(-3000, now), PV: R(4000, now)}, LoadDraw: R(0, now), Available: true,
		LastReport: now, FailSafeConfirmed: true}
}

// StaleInputs are the ways a measurement the command relies on can be stale:
// one of the grid reading and the load's draw, or both missing.
func StaleInputs(now time.Time) map[string]core.Inputs {
	out := map[string]core.Inputs{}
	set := func(name string, f func(*core.Inputs)) {
		in := Fresh(now)
		f(&in)
		out[name] = in
	}
	set("grid missing", func(in *core.Inputs) { in.Site.Grid = site.Reading{} })
	set("grid too old", func(in *core.Inputs) { in.Site.Grid.Received = now.Add(-time.Minute) })
	set("grid non-numeric", func(in *core.Inputs) { in.Site.Grid.Value = math.NaN() })
	set("grid implausible", func(in *core.Inputs) { in.Site.Grid.Value = -31000 })
	set("grid implausibly high", func(in *core.Inputs) { in.Site.Grid.Value = 40000 })
	set("grid replayed", func(in *core.Inputs) { in.Site.Grid.Replayed = true })
	set("grid from the future", func(in *core.Inputs) { in.Site.Grid.Received = now.Add(time.Second) })
	set("draw missing", func(in *core.Inputs) { in.LoadDraw = site.Reading{} })
	set("draw too old", func(in *core.Inputs) { in.LoadDraw.Received = now.Add(-30 * time.Second) })
	set("draw non-numeric", func(in *core.Inputs) { in.LoadDraw.Value = math.Inf(1) })
	set("draw implausible", func(in *core.Inputs) { in.LoadDraw.Value = 20000 })
	set("draw implausibly low", func(in *core.Inputs) { in.LoadDraw.Value = -100 })
	set("draw replayed", func(in *core.Inputs) { in.LoadDraw.Replayed = true })
	set("both missing", func(in *core.Inputs) { in.Site, in.LoadDraw = site.Inputs{}, site.Reading{} })
	return out
}

// Loop is a closed-loop site with one continuous load, ticked every 5 s in
// virtual time. The load draws the command decided at the previous tick, up
// to its own cap, and nothing while unavailable. The grid meter reports at
// every tick; the load's meter at every tick or on its own schedule. Surplus
// is what the site would export with the load off.
type Loop struct {
	T   *testing.T
	Cfg core.Config
	C   *safetycheck.Check
	St  core.State
	In  core.Inputs
	Now time.Time
	D   core.Decision

	SurplusW    float64
	CapW        float64
	Available   bool
	AllowanceW  float64
	GridOff     bool          // the grid meter is silent
	GridEvery   time.Duration // the grid meter reports every this; 0: every tick
	MeterOff    bool          // the load's meter is silent
	FailSafeOff bool          // the load's device fail-safe is not confirmed armed
	Silent      bool          // the load itself has stopped reporting: its last report is not renewed
	MeterEvery  time.Duration // the load's meter reports every this; 0: every tick
	MeterOffset time.Duration // with meterEvery, its readings come this long after each multiple
	MeterLag    time.Duration // each load reading is this old when it arrives
	MeterHeld   bool          // the next load reading shows the draw before this tick's change: taken before it
	FollowLag   time.Duration // the load keeps its old draw this long after a change
	OldW        float64       // the command before the last change
	SelfW       float64       // what the load draws on its own while commanded off
	IgnoreW     float64       // while non-zero, the load draws this whatever its command
	Changes     int
	LastChange  time.Time
	SawBindings map[core.Binding]bool

	// Battery, where set, is a site battery's power given the site's net
	// draw before it (positive while it discharges): the grid shows the net
	// less it, and its meter reports it every tick unless BatteryOff. SoC,
	// where SoCOn is set, is its state of charge, reported every tick.
	Battery    func(netW float64) float64
	BatteryOff bool
	SoC        float64
	SoCOn      bool
}

// BatteryCfg is cfg with a site battery declared: its power bounded at
// ±10 kW and fresh for 60 s, its state of charge fresh for 2 min.
func BatteryCfg(cfg core.Config) core.Config {
	cfg.Site.BatteryDeclared = true
	cfg.Site.Battery = site.Bounds{MaxAge: 60 * time.Second, Min: -10000, Max: 10000}
	cfg.Site.SoC = site.Bounds{MaxAge: 2 * time.Minute, Min: 0, Max: 100}
	return cfg
}

// Following is a battery run by its own controller: it charges from what the
// site would otherwise export, up to chargeW, and covers what it would
// otherwise import, up to dischargeW.
func Following(chargeW, dischargeW float64) func(float64) float64 {
	return func(netW float64) float64 { return math.Max(-chargeW, math.Min(dischargeW, netW)) }
}

// Fixed is a battery whose power is w whatever the site draws.
func Fixed(w float64) func(float64) float64 { return func(float64) float64 { return w } }

// NewLoop starts an available load, off, at T0. Its safety check is
// tightened to the declared response time: a load measurement taken sooner
// after a change never confirms it.
func NewLoop(t *testing.T, cfg core.Config) *Loop {
	t.Helper()
	l := &Loop{T: t, Cfg: cfg, C: safetycheck.New(t), Now: T0, CapW: math.Inf(1), Available: true,
		SawBindings: map[core.Binding]bool{}}
	resp := cfg.ResponseTime()
	l.C.Tighten(func(ch safetycheck.Change, r site.Reading) bool { return r.Received.Sub(ch.At) >= resp })
	return l
}

// Drawing is what the load draws now.
func (l *Loop) Drawing() float64 {
	if !l.Available {
		return 0
	}
	if l.IgnoreW != 0 {
		return l.IgnoreW
	}
	if l.FollowLag > 0 && !l.LastChange.IsZero() && l.Now.Sub(l.LastChange) <= l.FollowLag {
		return math.Min(l.OldW, l.CapW)
	}
	if !(l.St.Command.W() > 0) {
		return l.SelfW
	}
	return math.Min(l.St.Command.W(), l.CapW)
}

// Tick advances the loop 5 s and decides on what its meters then show.
func (l *Loop) Tick() core.Decision {
	l.T.Helper()
	l.Now = l.Now.Add(5 * time.Second)
	w := l.Drawing()
	netW, batW := w-l.SurplusW, 0.0
	if l.Battery != nil {
		batW = l.Battery(netW)
		if !l.BatteryOff {
			l.In.Site.Battery = R(batW, l.Now)
		}
	}
	if l.SoCOn {
		l.In.Site.SoC = R(l.SoC, l.Now)
	}
	if !l.GridOff && (l.GridEvery == 0 || l.Now.Sub(T0)%l.GridEvery == 0) {
		l.In.Site.Grid = R(netW-batW, l.Now)
	}
	if !l.MeterOff && (l.MeterEvery == 0 || (l.Now.Sub(T0)-l.MeterOffset)%l.MeterEvery == 0) {
		v := w
		if l.MeterHeld {
			v, l.MeterHeld = l.In.LoadDraw.Value, false
		}
		l.In.LoadDraw = R(v, l.Now.Add(-l.MeterLag))
	}
	l.In.Available, l.In.AllowanceW = l.Available, l.AllowanceW
	if !l.Silent {
		l.In.LastReport = l.Now
	}
	l.In.FailSafeConfirmed = !l.FailSafeOff
	prev := l.St.Command
	l.D, l.St = l.C.Decide(l.Cfg, l.In, l.St, l.Now)
	if l.D.Command != prev {
		l.Changes++
		l.LastChange, l.OldW = l.Now, prev.W()
	}
	l.SawBindings[l.D.Binding] = true
	return l.D
}

// Run ticks the loop for d.
func (l *Loop) Run(d time.Duration) {
	l.T.Helper()
	for range int(d / (5 * time.Second)) {
		l.Tick()
	}
}

// Until ticks until the command changes, for at most limit, and returns how
// long that took; every tick before the change must name want, unless want
// is empty.
func (l *Loop) Until(limit time.Duration, want core.Binding) time.Duration {
	l.T.Helper()
	from, n := l.Now, l.Changes
	for l.Now.Sub(from) < limit {
		l.Tick()
		if l.Changes != n {
			return l.Now.Sub(from)
		}
		if want != "" && l.D.Binding != want {
			l.T.Fatalf("at +%s: %+v, want the command held naming %s", l.Now.Sub(from), l.D, want)
		}
	}
	l.T.Fatalf("no change within %s: %+v", limit, l.D)
	return 0
}

// Steady brings the load to a steady 2000 W on 2200 W of surplus: started at
// once on surplus sustained for the full period, then held because 2100 W
// is needed above the level with the hysteresis.
func Steady(t *testing.T, cfg core.Config) *Loop {
	t.Helper()
	l := NewLoop(t, cfg)
	l.SurplusW = 2200
	l.Run(3 * time.Minute)
	if l.D.Command.W() != 2000 || l.D.Binding != core.BindingHysteresis || l.Changes != 1 {
		t.Fatalf("setup: %+v after %d changes", l.D, l.Changes)
	}
	return l
}

// WaitsForTheMeter ticks until the command changes, for at most limit. Once a
// tick names the wait for the load's meter, every tick names it until the
// change, which comes at most interval after the first.
func (l *Loop) WaitsForTheMeter(limit, interval time.Duration) {
	l.T.Helper()
	from, n := l.Now, l.Changes
	var since time.Time
	for l.Now.Sub(from) < limit {
		l.Tick()
		if l.Changes != n {
			if since.IsZero() {
				l.T.Fatalf("at +%s: %+v without naming the wait for the load's meter", l.Now.Sub(T0), l.D)
			}
			if waited := l.Now.Sub(since); waited > interval {
				l.T.Fatalf("at +%s: %+v after waiting %s for the load's meter, more than its %s interval",
					l.Now.Sub(T0), l.D, waited, interval)
			}
			return
		}
		switch {
		case l.D.Binding == core.BindingAwaitingLoadReading && since.IsZero():
			since = l.Now
		case l.D.Binding != core.BindingAwaitingLoadReading && !since.IsZero():
			l.T.Fatalf("at +%s: %+v; the wait for the load's meter was named from +%s", l.Now.Sub(T0), l.D, since.Sub(T0))
		}
	}
	l.T.Fatalf("no change within %s: %+v", limit, l.D)
}

// StopsAt ticks until the load is stopped and returns how long after from
// that was; the load must be held at its floor naming want until then.
func (l *Loop) StopsAt(from time.Time, limit time.Duration, want core.Binding) time.Duration {
	l.T.Helper()
	for l.Now.Sub(from) < limit {
		d := l.Tick()
		if d.Command.W() == 0 {
			if d.Binding != core.BindingNoSustainedSurplus {
				l.T.Fatalf("stopped naming %s, want %s", d.Binding, core.BindingNoSustainedSurplus)
			}
			return l.Now.Sub(from)
		}
		if d.Command.W() != l.Cfg.Load.FloorW || want != "" && d.Binding != want {
			l.T.Fatalf("at +%s: %+v, want the floor held naming %s", l.Now.Sub(from), d, want)
		}
	}
	l.T.Fatalf("not stopped within %s: %+v", limit, l.D)
	return 0
}
