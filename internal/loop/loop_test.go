package loop_test

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

const fixture = `broker:
  url: tcp://broker.invalid:1883
site:
  zone: Europe/London
  hard_limit_a: 40
  import_limit_w: 0
  import_limit_time: 45s
  fallback_grace: 3m
  import_value: 0.30
  export_value: 0.05
  grid:
    topic: meter/grid
    unit: W
    freshness: 50s
    plausible: {min_w: -20000, max_w: 20000}
ocpp:
  listen: ":8887"
state_dir: /var/lib/solcharge
loads:
  - name: car
    type: ocpp-charger
    variant: single-phase
    hard_limit_a: 20
    fail_safe_confirm_time: 90s
    charge_point_id: cp-1
    draw:
      freshness: 25s
      plausible: {min_w: -40, max_w: 9000}
`

var t0 = time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

// bound is the decision bound's built-in default.
const bound = 5 * time.Second

// decision is one decision the recorder saw, with the command the gate passed
// for it; sent is false for one dropped as too late.
type decision struct {
	at   time.Time
	cfg  core.Config
	in   core.Inputs
	prev core.State
	cmd  core.Command
	sent bool
}

// recorder is a load's decision step: the core through the safety check,
// judging the command the gate passed, with every decision recorded. slow,
// where set, is how long each decision takes on the virtual clock.
type recorder struct {
	check *safetycheck.Check
	clock *simsite.Virtual
	mu    sync.Mutex
	seen  []decision
	slow  time.Duration
	// timed, where set, makes a slow decision take its time with the clock's
	// timers running, as on a real clock, not skipped past.
	timed bool
	block chan struct{}
	// arm, where set, runs once from the next decision.
	arm func()
}

func (r *recorder) Decide(cfg core.Config, in core.Inputs, prev core.State, now time.Time) (core.Decision, core.State) {
	r.mu.Lock()
	slow, block, arm := r.slow, r.block, r.arm
	r.arm = nil
	r.seen = append(r.seen, decision{at: now, cfg: cfg, in: in, prev: prev})
	r.mu.Unlock()
	if arm != nil {
		arm()
	}
	if block != nil {
		<-block
	}
	if slow > 0 && r.timed {
		r.clock.Advance(slow)
	} else if slow > 0 {
		r.clock.Skip(slow)
	}
	return r.check.Decide(cfg, in, prev, now)
}

func (r *recorder) Passed(cfg core.Config, in core.Inputs, now time.Time, cmd core.Command, resume bool) {
	r.mu.Lock()
	r.seen[len(r.seen)-1].cmd, r.seen[len(r.seen)-1].sent = cmd, true
	r.mu.Unlock()
	r.check.Passed(cfg, in, now, cmd, resume)
}

func (r *recorder) Dropped() { r.check.Dropped() }

func (r *recorder) decisions() []decision {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]decision(nil), r.seen...)
}

// rig is one control loop on the simulated site, over one in-memory load
// that follows its commands and is a simulated device of the site.
type rig struct {
	clock *simsite.Virtual
	site  *simsite.Site
	car   *loadtest.Memory
	loads load.Paths
	rec   *recorder
	loop  *loop.Loop
	log   *bytes.Buffer
}

func newRig(t *testing.T, passes load.Passes) *rig {
	t.Helper()
	return newRigWith(t, passes, nil)
}

// newRigWith is [newRig] with the car's driver wrapped by wrap, where set.
func newRigWith(t *testing.T, passes load.Passes, wrap func(*loadtest.Memory) load.Driver) *rig {
	t.Helper()
	return newRigOn(t, fixture, passes, wrap)
}

// newRigOn is [newRigWith] on the installation configured by text.
func newRigOn(t *testing.T, text string, passes load.Passes, wrap func(*loadtest.Memory) load.Driver) *rig {
	t.Helper()
	return newRigAt(t, t0, text, passes, wrap, nil)
}

// newRigAt is [newRigOn] on a virtual clock starting at start, with the loop's
// options changed by tweak, where set.
func newRigAt(t *testing.T, start time.Time, text string, passes load.Passes, wrap func(*loadtest.Memory) load.Driver, tweak func(*loop.Options)) *rig {
	t.Helper()
	return newRigIn(t, start, device.Compiled(), text, passes, wrap, tweak)
}

// newRigIn is [newRigAt] with the device types the installation is read
// against given.
func newRigIn(t *testing.T, start time.Time, reg *device.Registry, text string, passes load.Passes, wrap func(*loadtest.Memory) load.Driver, tweak func(*loop.Options)) *rig {
	t.Helper()
	inst, rep := config.Parse([]byte(text), reg)
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	if inst.Tuning().DecisionBound != bound {
		t.Fatalf("the decision bound's default is %s, want %s", inst.Tuning().DecisionBound, bound)
	}
	c := simsite.NewVirtual(start)
	s := simsite.New(c)
	car := loadtest.Following(c.Now, start.Add(-time.Hour))
	s.Register(car)
	var drv load.Driver = car
	if wrap != nil {
		drv = wrap(car)
	}
	loads, err := load.New(inst, c, s, map[string]load.Driver{"car": drv})
	if err != nil {
		t.Fatal(err)
	}
	check := safetycheck.New(t)
	check.Gated()
	rec := &recorder{check: check, clock: c}
	r := &rig{clock: c, site: s, car: car, loads: loads, rec: rec, log: &bytes.Buffer{}}
	o := loop.Options{Clock: c, Loads: loads.Control, Log: r.log,
		Steps: func(string) loop.Step { return rec }, Passes: passes}
	if tweak != nil {
		tweak(&o)
	}
	r.loop = loop.New(o)
	return r
}

// measure delivers the site meter's reading now to the load interface's site
// source and tells the loop it arrived.
func (r *rig) measure() {
	r.site.Measure()
	r.loop.Measured()
}

// meter delivers the site meter's reading every interval, telling the loop of
// each, until the returned stop is called.
func (r *rig) meter(every time.Duration) (stop func()) {
	return r.site.Meter(every, func(site.Reading) { r.loop.Measured() })
}

// lines stops the loop and returns what it logged.
func (r *rig) lines() []string {
	r.loop.Stop()
	s := strings.TrimSpace(r.log.String())
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// REQ-DECISION-TIMING-001.C1: each new site measurement delivered to the loop
// is decided on within the bound of its arrival, without waiting for the
// periodic decision, however irregularly they arrive, one just after a
// decision included.
func TestEachMeasurementDecidedWithinBound(t *testing.T) {
	r := newRig(t, load.Passes{"car": true})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(4000))
	r.loop.Start()
	var arrivals []time.Time
	for _, gap := range []time.Duration{300 * time.Millisecond, time.Millisecond, 4900 * time.Millisecond,
		2500 * time.Millisecond, time.Millisecond, 7 * time.Second, 19 * time.Second, 2499 * time.Millisecond} {
		r.clock.Advance(gap)
		arrivals = append(arrivals, r.clock.Now())
		r.measure()
	}
	ds := r.rec.decisions()
	for _, at := range arrivals {
		answered := false
		for _, d := range ds {
			if d.in.Site.Grid.Received.Equal(at) && d.sent && !d.at.Before(at) && d.at.Sub(at) <= bound {
				answered = d.at.Equal(at) // at once, not at the next periodic decision
				break
			}
		}
		if !answered {
			t.Errorf("the measurement received at %s was not decided on at once", at.Sub(t0))
		}
	}
	if lines := r.lines(); len(lines) != 0 {
		t.Errorf("a stall was reported while every measurement was decided on: %q", lines)
	}
}

// REQ-DECISION-TIMING-001.C2: with no inputs arriving, every time-dependent
// condition the core reads takes effect within the bound of falling due: a
// stale site measurement holds a running load to its floor, the stale grace
// then stops it, and the loss bound marks a silent load lost, so it is no
// longer commanded.
func TestTimersActWithNoInputs(t *testing.T) {
	r := newRig(t, load.Passes{"car": true})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(6000))
	r.loop.Start()
	stop := r.meter(10 * time.Second)
	r.clock.Advance(10 * time.Minute)
	stop()
	last := r.rec.decisions()
	lastReading := last[len(last)-1].in.Site.Grid.Received
	if w := last[len(last)-1].cmd.W(); !(w > 1380) {
		t.Fatalf("the load runs at %v W on 5500 W of surplus, want above its floor", w)
	}
	r.clock.Advance(5 * time.Minute)
	// Silence the load: its last report is now.
	r.car.Report()
	silent := r.clock.Now()
	r.car.Silence()
	r.clock.Advance(2 * time.Minute)

	first := func(from time.Time, ok func(decision) bool) (time.Time, bool) {
		for _, d := range r.rec.decisions() {
			if !d.at.Before(from) && d.sent && ok(d) {
				return d.at, true
			}
		}
		return time.Time{}, false
	}
	for _, c := range []struct {
		what string
		due  time.Time
		ok   func(decision) bool
	}{
		{"the stale hold at the floor", lastReading.Add(50 * time.Second), func(d decision) bool { return d.cmd.W() > 0 && d.cmd.W() <= 1380 }},
		{"the stop at the end of the stale grace", lastReading.Add(50*time.Second + 3*time.Minute), func(d decision) bool { return d.cmd.W() == 0 && !d.cmd.None() }},
		{"the loss of a silent load", silent.Add(time.Minute), func(d decision) bool { return d.cmd.None() }},
	} {
		at, ok := first(lastReading, c.ok)
		if !ok {
			t.Errorf("%s never took effect", c.what)
			continue
		}
		if at.Before(c.due) || at.Sub(c.due) > bound {
			t.Errorf("%s fell due at %s and took effect at %s, not within %s", c.what, c.due.Sub(t0), at.Sub(t0), bound)
		}
	}
	if lines := r.lines(); len(lines) != 0 {
		t.Errorf("a stall was reported with timers deciding on time: %q", lines)
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE, DEC-LAYERED-PURE-DECISION-CORE:
// the whole loop runs on the virtual clock with in-memory loads; every
// command reaches the load through the one gate, from the decision core and
// from a second caller alike; the core runs on surplus alone; and, holding no
// commissioning pass, the control mode starts nothing.
func TestWholeLoopThroughOneGate(t *testing.T) {
	r := newRig(t, nil)
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(6000))
	r.loop.Start()
	stop := r.meter(10 * time.Second)
	r.clock.Advance(5 * time.Minute)
	// A second caller, the commissioning check, commands through the same
	// gate, and is still held to its rules.
	ps := r.loads.Commissioning.Pass([]load.Issued{{Load: "car", Command: load.Command{Kind: load.Level, W: 9000}}},
		r.loads.Commissioning.Snapshot(), nil)
	if ps[0].Command().W != 0 || ps[0].Reason() != load.ReasonHardLimit {
		t.Errorf("the second caller's 9000 W passed as %+v (%q)", ps[0].Command(), ps[0].Reason())
	}
	r.clock.Advance(time.Minute)
	stop()
	sent := r.car.Sent()
	if len(sent) < 30 {
		t.Fatalf("the load received %d commands in 6 minutes", len(sent))
	}
	for _, p := range sent {
		if p.Command().W > 0 {
			t.Errorf("with no commissioning pass the load received %+v", p.Command())
		}
	}
	var fromCore int
	for _, d := range r.rec.decisions() {
		if d.in.AllowanceW != 0 || d.in.Request.Kind != core.RequestNone || d.in.PeakCapW != 0 {
			t.Errorf("the core was given a demand, request or cap: %+v", d.in)
		}
		if d.sent {
			fromCore++
		}
	}
	if fromCore != len(sent)-1 {
		t.Errorf("%d decisions sent and %d commands received; want one more, the second caller's", fromCore, len(sent))
	}
	if err := r.car.Send(load.Passed{}); err == nil {
		t.Error("the in-memory driver accepts a command the gate did not pass")
	}
	r.lines()
}

// DEC-LAYERED-PURE-DECISION-CORE: given a commissioning pass, the same loop
// starts the load on sustained surplus, so the gate, not the loop, is what
// holds a load without one back.
func TestLoopStartsLoadWithPass(t *testing.T) {
	r := newRig(t, load.Passes{"car": true})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(6000))
	r.loop.Start()
	stop := r.meter(10 * time.Second)
	r.clock.Advance(5 * time.Minute)
	stop()
	if g := r.site.GridW(); !(g > -5500) {
		t.Errorf("the grid reads %v W: the running load's draw does not show at the site meter", g)
	}
	running := false
	for _, p := range r.car.Sent() {
		running = running || p.Command().W >= 1380
	}
	if !running {
		t.Error("with a pass and 5500 W of surplus the load was never started")
	}
	r.lines()
}

// REQ-BATTERY-SURPLUS-001.C1, DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED: through
// the whole loop (the core, the safety check and the gate), a load with no
// guaranteed draw is never started on a battery's charging while the grid
// imports: a battery charging 6 kW whatever the site draws, beside 2.5 kW of
// grid import, starts nothing in an hour. The same site with the battery at
// rest, exporting 3.5 kW, starts the load.
func TestLoopNeverStartsOnBatteryChargingBesideGridImport(t *testing.T) {
	text := strings.Replace(fixture, "ocpp:\n", `  battery:
    power:
      topic: meter/battery
      unit: W
      freshness: 50s
      plausible: {min_w: -10000, max_w: 10000}
ocpp:
`, 1)
	for _, c := range []struct {
		name     string
		batteryW float64
		gridW    float64
		starts   bool
	}{
		{"battery charging beside grid import", -6000, 2500, false},
		{"battery at rest beside export", 0, -3500, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRigOn(t, text, load.Passes{"car": true}, nil)
			r.site.SetHouse(simsite.Constant(500))
			r.site.SetSolar(simsite.Constant(4000))
			r.site.SetBattery(simsite.Constant(c.batteryW))
			r.loop.Start()
			stop := r.meter(10 * time.Second)
			r.clock.Advance(time.Minute)
			if g := r.site.GridW(); g != c.gridW {
				t.Fatalf("setup: the grid reads %v W, want %v W", g, c.gridW)
			}
			r.clock.Advance(59 * time.Minute)
			stop()
			started := false
			for _, p := range r.car.Sent() {
				started = started || p.Command().W > 0
			}
			if started != c.starts {
				t.Errorf("started: %v, want %v", started, c.starts)
			}
			r.lines()
		})
	}
}

// DEC-STATE-IN-ONE-ATOMIC-FILE, REQ-COMMISSIONING-VALIDITY-001.C1: a load with
// no covering pass is reported uncommissioned in one log line naming the
// command that commissions it, once for as long as it stays uncovered, and is
// reported again if it becomes uncovered again; a covered load is not reported.
func TestUncommissionedLoadReportedOnce(t *testing.T) {
	r := newRig(t, nil)
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(4000))
	r.loop.Start()
	for i := 0; i < 5; i++ {
		r.clock.Advance(5 * time.Second)
		r.measure()
	}
	var lines []string
	for _, l := range r.lines() {
		if strings.Contains(l, "uncommissioned") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "load car is uncommissioned") || !strings.Contains(lines[0], "solcharge commission") ||
		!strings.Contains(lines[0], " car") {
		t.Errorf("the uncommissioned load is reported %q, want one line naming the commissioning command", lines)
	}
	for _, p := range r.car.Sent() {
		if p.Command().W > 1380 {
			t.Errorf("an uncommissioned load was sent %+v", p.Command())
		}
	}
}

// DEC-LAYERED-PURE-DECISION-CORE: the loop runs the core's accounting phase once per
// decision over all loads and holds the ledger between decisions, so the
// totals are readable without the core's internals.
func TestLoopHoldsTheCoresLedger(t *testing.T) {
	r := newRig(t, load.Passes{"car": true})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(4000))
	r.loop.Start()
	stop := r.meter(time.Second)
	r.clock.Advance(3 * time.Minute)
	stop()
	l := r.loop.Ledger()
	if !l.At.After(t0) {
		t.Fatalf("the ledger has not followed the decisions: at %s", l.At)
	}
	car, ok := l.Loads["car"]
	if !ok {
		t.Fatal("the ledger holds no totals for the load")
	}
	if got, want := l.Site.Total, car.Total; got != want {
		t.Errorf("the site's totals %+v are not the load's %+v", got, want)
	}
	if car.Total.Sum() <= 0 {
		t.Errorf("a load that was started on surplus drew no accounted energy: %+v", car.Total)
	}
	r.loop.Stop()
}
