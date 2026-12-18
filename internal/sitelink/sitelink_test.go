package sitelink_test

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/sitelink"
)

// minimal is the minimum measurement set: the net power at the grid
// connection, and the load's own draw, which its device reports.
const minimal = `broker:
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
    topic: site/meter
    field: grid
    unit: W
    freshness: 50s
    plausible: {min_w: -20000, max_w: 20000}
SOLAR
ocpp:
  listen: ":8887"
state_dir: /var/lib/solcharge
loads:
  - name: car
    type: ocpp-charger
    charge_point_id: car
    variant: single-phase
    hard_limit_a: 20
    fail_safe_confirm_time: 90s
    draw:
      freshness: 25s
      plausible: {min_w: -40, max_w: 9000}
`

func parse(t *testing.T, solar string, reg *device.Registry, file string) *config.Installation {
	t.Helper()
	if file == "" {
		file = minimal
	}
	inst, rep := config.Parse([]byte(strings.Replace(file, "SOLAR\n", solar, 1)), reg)
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	return inst
}

var t0 = time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

const clientID = "solcharge-test"

// link is the site link connected to a broker run inside the test, with each
// arrival signalled once the control loop, where one is set, has decided on
// it.
type link struct {
	b       *brokertest.Broker
	site    *sitelink.Site
	conn    *broker.Link
	arrived chan struct{}

	mu     sync.Mutex
	decide func()
}

func connect(t *testing.T, inst *config.Installation, clk *simsite.Virtual, b *brokertest.Broker) *link {
	t.Helper()
	l := &link{b: b, site: sitelink.New(inst, clk), arrived: make(chan struct{}, 64)}
	l.site.OnArrival(func() {
		l.mu.Lock()
		d := l.decide
		l.mu.Unlock()
		if d != nil {
			d()
		}
		l.arrived <- struct{}{}
	})
	c, err := broker.Connect(broker.Options{URL: b.URL, ClientID: clientID, Topics: l.site.Topics(), Retry: 20 * time.Millisecond}, l.site.Receive)
	if err != nil {
		t.Fatal(err)
	}
	l.conn = c
	t.Cleanup(c.Close)
	for end := time.Now().Add(5 * time.Second); !c.Subscribed() && time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
	}
	if !c.Subscribed() {
		t.Fatal("the link never connected and subscribed")
	}
	return l
}

// await waits for one arrival.
func (l *link) await(t *testing.T) {
	t.Helper()
	select {
	case <-l.arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("a published measurement never arrived")
	}
}

// publish publishes one message and waits until it has arrived and been
// decided on, so the virtual clock stands still while it travels.
func (l *link) publish(t *testing.T, topic, payload string, retain bool) {
	t.Helper()
	l.b.Publish(t, topic, []byte(payload), retain)
	l.await(t)
}

// DEC-SITE-MEASUREMENTS-FROM-THE-BROKER, DEF-STALE-MEASUREMENT: each configured site measurement is read
// from the broker at its topic and field, in its unit, scale and sign,
// stamped with its arrival time on the injected clock, and the control loop is
// told of it; a payload with no usable value, or outside the plausible range,
// replaces the previous reading as a stale one and never reads as zero.
func TestMeasurementsReadAsConfigured(t *testing.T) {
	solar := `  solar:
    topic: inverter/state
    field: ac.power
    unit: kW
    scale: 2
    sign: inverted
    freshness: 2m
    plausible: {min_w: -15000, max_w: 100}
`
	inst := parse(t, solar, device.Compiled(), "")
	clk := simsite.NewVirtual(t0)
	l := connect(t, inst, clk, brokertest.Start(t))
	gb := site.Bounds{MaxAge: 50 * time.Second, Min: -20000, Max: 20000}
	clk.Advance(3 * time.Second)
	l.publish(t, "site/meter", `{"grid": -1234.5}`, false)
	if g := l.site.Grid(); g.Value != -1234.5 || !g.Received.Equal(clk.Now()) || g.Replayed || !gb.Fresh(g, clk.Now()) {
		t.Errorf("the grid reading is %+v, want -1234.5 W received now and fresh", g)
	}
	l.publish(t, "inverter/state", `{"ac": {"power": 1.5}}`, false)
	if p := l.site.PV(); p.Value != -3000 || !p.Received.Equal(clk.Now()) {
		t.Errorf("the solar reading is %+v, want 1.5 kW scaled by 2 and inverted: -3000 W", p)
	}
	// A message on a topic nothing is bound to is not taken.
	l.b.Publish(t, "elsewhere", []byte("5"), false)
	for _, bad := range []string{`{"grid": "unavailable"}`, `{"power": 10}`, ``, `{"grid": 25000}`} {
		clk.Advance(time.Second)
		l.publish(t, "site/meter", bad, false)
		g := l.site.Grid()
		if g.Value == 0 || gb.Fresh(g, clk.Now()) || !g.Received.Equal(clk.Now()) {
			t.Errorf("payload %q left the grid reading %+v; want a stale reading received now that is not zero", bad, g)
		}
	}
	select {
	case <-l.arrived:
		t.Error("a message on an unbound topic was taken as a measurement")
	default:
	}
}

// REQ-FRESHNESS-001.C1: the time a message
// carries is recorded but never judged: a publisher whose clock runs an hour
// ahead, or an hour behind, gives the same fresh or stale verdict at the same
// moments as one whose clock is right.
func TestSourceClockNeverJudged(t *testing.T) {
	inst := parse(t, "", device.Compiled(), "")
	gb := site.Bounds{MaxAge: 50 * time.Second, Min: -20000, Max: 20000}
	verdicts := map[string][]bool{}
	for _, skew := range []time.Duration{0, time.Hour, -time.Hour} {
		clk := simsite.NewVirtual(t0)
		l := connect(t, inst, clk, brokertest.Start(t))
		stamp := clk.Now().Add(skew).Format(time.RFC3339Nano)
		l.publish(t, "site/meter", fmt.Sprintf(`{"grid": 500, "time": %q}`, stamp), false)
		g := l.site.Grid()
		if !g.SourceTime.Equal(clk.Now().Add(skew)) {
			t.Errorf("skew %s: source time %v not recorded", skew, g.SourceTime)
		}
		var v []bool
		for _, at := range []time.Duration{0, 49 * time.Second, 50 * time.Second, 10 * time.Minute} {
			v = append(v, gb.Fresh(g, t0.Add(at)))
		}
		verdicts[skew.String()] = v
		l.conn.Close()
	}
	right := fmt.Sprint(verdicts["0s"])
	if right != "[true true false false]" {
		t.Fatalf("a right clock gives %s", right)
	}
	for k, v := range verdicts {
		if fmt.Sprint(v) != right {
			t.Errorf("a publisher clock off by %s gives %v, where a right one gives %s", k, v, right)
		}
	}
}

// DEC-SITE-SIGNAL-NET-OF-CONTROLLED-LOADS: a load whose device does not report its
// own draw has it read from the broker, and that reading is its draw in the
// snapshot the decision core and the gate judge.
func TestBrokerDrawIsTheLoadsDraw(t *testing.T) {
	d := device.Charger
	d.Type = "meterless-charger"
	d.Measurements = []device.Report{{Name: device.MeasureDraw}, {Name: device.MeasureVoltage, Reported: true}, {Name: device.MeasureEnergy, Reported: true}}
	reg, err := device.NewRegistry(d)
	if err != nil {
		t.Fatal(err)
	}
	file := strings.Replace(strings.Replace(minimal, "type: ocpp-charger", "type: meterless-charger", 1),
		"    draw:\n      freshness: 25s\n", "    draw:\n      topic: car/power\n      unit: W\n      freshness: 25s\n", 1)
	inst := parse(t, "", reg, file)
	clk := simsite.NewVirtual(t0)
	l := connect(t, inst, clk, brokertest.Start(t))
	car := loadtest.New(load.Report{Available: true, RunState: protect.Unknown})
	ps, err := load.New(inst, clk, l.site, map[string]load.Driver{"car": car})
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)
	l.publish(t, "car/power", "2300", false)
	in := ps.Control.Snapshot().Inputs("car")
	if in.LoadDraw.Value != 2300 || !in.LoadDraw.Received.Equal(clk.Now()) {
		t.Errorf("the load's draw in the snapshot is %+v, want the broker's 2300 W received now", in.LoadDraw)
	}
	if _, ok := l.site.Draw("other"); ok {
		t.Error("a load with no broker draw binding has one")
	}
}

// step is a load's decision step: the core through the independent safety
// check, judging the command the gate passed, with every decision recorded.
type step struct {
	check *safetycheck.Check
	mu    sync.Mutex
	seen  []seen
}

type seen struct {
	at  time.Time
	in  core.Inputs
	cmd core.Command
}

func (s *step) Decide(cfg core.Config, in core.Inputs, prev core.State, now time.Time) (core.Decision, core.State) {
	s.mu.Lock()
	s.seen = append(s.seen, seen{at: now, in: in})
	s.mu.Unlock()
	return s.check.Decide(cfg, in, prev, now)
}

func (s *step) Passed(cfg core.Config, in core.Inputs, now time.Time, cmd core.Command, resume bool) {
	s.mu.Lock()
	s.seen[len(s.seen)-1].cmd = cmd
	s.mu.Unlock()
	s.check.Passed(cfg, in, now, cmd, resume)
}

func (s *step) Dropped() { s.check.Dropped() }

func (s *step) all() []seen {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]seen(nil), s.seen...)
}

// run is one closed loop in virtual time: the simulated site's physics, one
// in-memory load that follows its commands and reports its own draw, and the
// control loop with a commissioning pass. Its site measurements reach the
// loop either straight from the simulated meter (fed directly) or through the
// broker and the link.
type run struct {
	clk  *simsite.Virtual
	sim  *simsite.Site
	car  *loadtest.Memory
	loop *loop.Loop
	step *step
	l    *link // nil when fed directly
	// extra is published beside the grid value in each message.
	extra string
	// battery is set where the site's battery power is published, on its
	// own topic after each grid reading, with batteryExtra beside it.
	battery      bool
	batteryExtra string
}

func newRun(t *testing.T, inst *config.Installation, viaBroker bool) *run {
	t.Helper()
	r := &run{clk: simsite.NewVirtual(t0)}
	r.sim = simsite.New(r.clk)
	r.car = loadtest.Following(r.clk.Now, t0.Add(-time.Hour))
	r.sim.Register(r.car)
	var src load.SiteSource = r.sim
	if viaBroker {
		r.l = connect(t, inst, r.clk, brokertest.Start(t))
		src = r.l.site
	}
	ps, err := load.New(inst, r.clk, src, map[string]load.Driver{"car": r.car})
	if err != nil {
		t.Fatal(err)
	}
	check := safetycheck.New(t)
	check.Gated()
	r.step = &step{check: check}
	r.loop = loop.New(loop.Options{Clock: r.clk, Loads: ps.Control, Steps: func(string) loop.Step { return r.step },
		Passes: load.Passes{"car": true}})
	t.Cleanup(r.loop.Stop)
	return r
}

// start starts the loop; from then on each arrival is decided on at once.
func (r *run) start() {
	if r.l != nil {
		r.l.mu.Lock()
		r.l.decide = r.loop.Measured
		r.l.mu.Unlock()
	}
	r.loop.Start()
}

// meter delivers the site meter's reading every 10 s for d.
func (r *run) meter(t *testing.T, d time.Duration) {
	t.Helper()
	for end := r.clk.Now().Add(d); r.clk.Now().Before(end); {
		r.clk.Advance(10 * time.Second)
		if r.l == nil {
			r.sim.Measure()
			r.loop.Measured()
			continue
		}
		r.l.publish(t, "site/meter", `{"grid": `+strconv.FormatFloat(r.sim.GridW(), 'g', -1, 64)+r.extra+`}`, false)
		if r.battery {
			r.publishBattery(t)
		}
	}
}

// publishBattery publishes the battery's power now.
func (r *run) publishBattery(t *testing.T) {
	t.Helper()
	r.l.publish(t, "site/battery", `{"power": `+strconv.FormatFloat(r.sim.BatteryW(), 'g', -1, 64)+r.batteryExtra+`}`, false)
}

// scenario runs the site through a start, a raise, a cut and a stale grid
// reading, and returns every command the load was given, with when.
func (r *run) scenario(t *testing.T) []string {
	t.Helper()
	r.sim.SetHouse(simsite.Constant(500))
	r.sim.SetSolar(simsite.Constant(4000))
	r.start()
	r.meter(t, 5*time.Minute) // starts
	r.sim.SetSolar(simsite.Constant(8000))
	r.meter(t, 5*time.Minute) // raises
	r.sim.SetHouse(simsite.Constant(3500))
	r.meter(t, 2*time.Minute) // cuts
	r.clk.Advance(2 * time.Minute)
	var cmds []string
	for _, s := range r.step.all() {
		cmds = append(cmds, fmt.Sprintf("%s %v", s.at.Sub(t0), s.cmd))
	}
	return cmds
}

// phases reports the commands' high points: the first start, the most
// reached, the level after the cut and the level once the grid reading went
// stale.
func phases(t *testing.T, r *run) {
	t.Helper()
	const floor = 6 * 230
	var started, peak, cut, stale float64
	all := r.step.all()
	staleFrom := all[len(all)-1].at.Add(-2 * time.Minute).Add(50 * time.Second)
	for _, s := range all {
		w := s.cmd.W()
		switch {
		case s.at.After(staleFrom.Add(5 * time.Second)):
			stale = math.Max(stale, w)
		case started == 0 && w >= floor:
			started = w
		case w > peak:
			peak = w
		case peak > 0 && w < peak:
			cut = w
		}
	}
	if started < floor || peak <= started || cut <= 0 || cut >= peak || stale <= 0 || stale > floor {
		t.Errorf("start %v W, peak %v W, after the cut %v W, on a stale grid %v W: want it started, raised, cut and held at the floor (%v W)",
			started, peak, cut, stale, float64(floor))
	}
}

// REQ-SITE-MEASUREMENTS-001.C1: a site
// configured with only its grid power and the load's own draw runs, through
// the broker, every control and safety behaviour, judged by the independent
// safety check: it starts, raises, cuts and falls to the floor on a stale
// grid reading, giving exactly the commands it gives when the same site is
// fed to the control loop directly.
func TestMinimumSetRunsThroughTheLink(t *testing.T) {
	inst := parse(t, "", device.Compiled(), "")
	direct := newRun(t, inst, false)
	want := direct.scenario(t)
	phases(t, direct)
	through := newRun(t, inst, true)
	got := through.scenario(t)
	phases(t, through)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("through the broker the load was given\n%s\nwhere fed directly it was given\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, s := range through.step.all() {
		if s.in.Site.PV != (site.Reading{}) {
			t.Fatalf("a site with no solar binding had a solar reading: %+v", s.in.Site.PV)
		}
	}
}

// REQ-SITE-MEASUREMENTS-001.C2: the solar
// generation reading, the one optional site measurement the configuration
// accepts, changes no decision while it is missing, never sent, stale,
// non-numeric or out of range: the load is given exactly the commands a site
// without one is given.
func TestOptionalSolarNeverMakesSurplusStale(t *testing.T) {
	without := newRun(t, parse(t, "", device.Compiled(), ""), true)
	want := strings.Join(without.scenario(t), "\n")
	shared := `  solar:
    topic: site/meter
    field: solar
    unit: W
    freshness: 30s
    plausible: {min_w: 0, max_w: 12000}
`
	own := strings.Replace(shared, "topic: site/meter", "topic: inverter", 1)
	for _, c := range []struct {
		name, binding, extra, before string
	}{
		{"missing from every message", shared, "", ""},
		{"never sent", own, "", ""},
		{"stale", own, "", "4000"},
		{"non-numeric", shared, `, "solar": "unavailable"`, ""},
		{"out of range", shared, `, "solar": 50000`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRun(t, parse(t, c.binding, device.Compiled(), ""), true)
			r.extra = c.extra
			if c.before != "" {
				// Received once, before the loop starts, and never again.
				r.l.publish(t, "inverter", c.before, false)
			}
			if got := strings.Join(r.scenario(t), "\n"); got != want {
				t.Errorf("with the solar reading %s the load was given\n%s\nwhere without one it was given\n%s", c.name, got, want)
			}
			fresh := site.Bounds{MaxAge: 30 * time.Second, Min: 0, Max: 12000}
			sawReading := false
			for _, s := range r.step.all() {
				pv := s.in.Site.PV
				if fresh.Fresh(pv, s.at) {
					t.Fatalf("the solar reading %+v was fresh at %s", pv, s.at.Sub(t0))
				}
				sawReading = sawReading || !pv.Received.IsZero()
			}
			if c.name != "never sent" && !sawReading {
				t.Error("the solar reading never reached the decision core")
			}
		})
	}
}

// OBL-SAFETY-001.C14, REQ-FRESHNESS-001.C2: a grid reading
// retained at the broker from before start, showing ample surplus, is marked
// replayed and never acted on: the load is not started on it, on connect or
// again after a reconnect, while a reading published while the system runs is
// taken as current.
func TestRetainedReadingNeverActedOn(t *testing.T) {
	inst := parse(t, "", device.Compiled(), "")
	b := brokertest.Start(t)
	b.Publish(t, "site/meter", []byte(`{"grid": -9000}`), true)
	r := &run{clk: simsite.NewVirtual(t0)}
	r.l = connect(t, inst, r.clk, b)
	r.l.await(t) // the retained reading, on connect
	if g := r.l.site.Grid(); !g.Replayed || g.Value != -9000 {
		t.Fatalf("the retained reading arrived as %+v, want it marked replayed", g)
	}
	r.car = loadtest.Following(r.clk.Now, t0.Add(-time.Hour))
	ps, err := load.New(inst, r.clk, r.l.site, map[string]load.Driver{"car": r.car})
	if err != nil {
		t.Fatal(err)
	}
	check := safetycheck.New(t)
	check.Gated()
	r.step = &step{check: check}
	r.loop = loop.New(loop.Options{Clock: r.clk, Loads: ps.Control, Steps: func(string) loop.Step { return r.step },
		Passes: load.Passes{"car": true}})
	t.Cleanup(r.loop.Stop)
	r.start()
	r.clk.Advance(5 * time.Minute)
	// Across a reconnect the broker sends the retained reading again.
	if !b.Drop(clientID) {
		t.Fatal("the link is not connected")
	}
	r.l.await(t)
	if g := r.l.site.Grid(); !g.Replayed {
		t.Fatalf("the retained reading after a reconnect arrived as %+v, want it marked replayed", g)
	}
	r.clk.Advance(5 * time.Minute)
	for _, s := range r.step.all() {
		if s.cmd.W() > 0 {
			t.Fatalf("at %s the load was given %v on a retained reading", s.at.Sub(t0), s.cmd)
		}
	}
	n := len(r.step.all())
	r.l.publish(t, "site/meter", `{"grid": -9000}`, false)
	last := r.step.all()[n]
	if last.in.Site.Grid.Replayed || last.in.Site.Grid.Value != -9000 {
		t.Errorf("a reading published while the system runs reached the core as %+v", last.in.Site.Grid)
	}
}

// battery declares a site battery whose power is published on its own topic,
// with the given state-of-charge binding (empty for none).
func battery(soc string) string {
	return `  battery:
    power:
      topic: site/battery
      field: power
      unit: W
      freshness: 50s
      plausible: {min_w: -10000, max_w: 10000}
` + soc
}

// batteryScenario runs a site whose battery its own controller runs through
// a start on the battery's charging alone, a raise, a cut on the battery's
// discharge and a stale grid reading while the battery's stays fresh, and
// returns every command the load was given, with when.
func (r *run) batteryScenario(t *testing.T) []string {
	t.Helper()
	r.battery = true
	r.sim.SetBatteryFollowing(3000, 3000)
	r.sim.SetHouse(simsite.Constant(500))
	r.sim.SetSolar(simsite.Constant(2500)) // the battery takes all 2000 W: the grid shows none
	r.start()
	r.meter(t, 5*time.Minute) // starts on the battery's charging
	r.sim.SetSolar(simsite.Constant(8000))
	r.meter(t, 5*time.Minute) // raises
	r.sim.SetHouse(simsite.Constant(6000))
	r.meter(t, 2*time.Minute) // the battery covers the load: cuts
	for end := r.clk.Now().Add(2 * time.Minute); r.clk.Now().Before(end); {
		r.clk.Advance(10 * time.Second)
		r.publishBattery(t) // the grid reading goes stale, the battery's does not
	}
	var cmds []string
	for _, s := range r.step.all() {
		cmds = append(cmds, fmt.Sprintf("%s %v", s.at.Sub(t0), s.cmd))
	}
	return cmds
}

// REQ-SITE-MEASUREMENTS-001.C1: a site
// configured with only its grid power, the load's own draw and its battery's
// power runs, through the broker, every control and safety behaviour, judged
// by the independent safety check: with the grid balanced it starts on the
// battery's charging alone, raises, cuts when the battery covers the load,
// and falls to the floor on a stale grid reading while the battery's stays
// fresh. The battery's readings reach the core on their own topic.
func TestMinimumSetWithBatteryRunsThroughTheLink(t *testing.T) {
	r := newRun(t, parse(t, battery(""), device.Compiled(), ""), true)
	r.batteryScenario(t)
	phases(t, r)
	for _, s := range r.step.all() {
		if s.cmd.W() > 0 {
			if s.in.Site.Grid.Value != 0 || !(s.in.Site.Battery.Value < 0) {
				t.Errorf("started at %s with the grid at %v W and the battery at %v W; want it started on the battery's charging with the grid balanced",
					s.at.Sub(t0), s.in.Site.Grid.Value, s.in.Site.Battery.Value)
			}
			break
		}
	}
	cutOnDischarge := false
	all := r.step.all()
	for i := 1; i < len(all); i++ {
		s := all[i]
		if s.cmd.W() > 0 && s.cmd.W() < all[i-1].cmd.W() && s.in.Site.Battery.Value > 0 && s.in.Site.Grid.Value <= 0 {
			cutOnDischarge = true
		}
	}
	if !cutOnDischarge {
		t.Error("the load was never cut while the battery covered it with the grid showing no import")
	}
}

// REQ-SITE-MEASUREMENTS-001.C2: the
// battery's state of charge, an optional measurement, changes no decision
// while the standing policy sets no threshold, whether it is missing, never
// sent, stale, non-numeric or out of range: the load is given exactly the
// commands a site whose battery has no state-of-charge binding is given.
func TestOptionalStateOfChargeNeverMakesSurplusStale(t *testing.T) {
	without := newRun(t, parse(t, battery(""), device.Compiled(), ""), true)
	want := strings.Join(without.batteryScenario(t), "\n")
	shared := `    state_of_charge:
      topic: site/battery
      field: soc
      unit: percent
      freshness: 30s
      plausible: {min_pct: 0, max_pct: 100}
`
	own := strings.Replace(shared, "topic: site/battery", "topic: battery/soc", 1)
	for _, c := range []struct {
		name, binding, extra, before string
	}{
		{"missing from every message", shared, "", ""},
		{"never sent", own, "", ""},
		{"stale", own, "", "90"},
		{"non-numeric", shared, `, "soc": "unavailable"`, ""},
		{"out of range", shared, `, "soc": 140`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRun(t, parse(t, battery(c.binding), device.Compiled(), ""), true)
			r.batteryExtra = c.extra
			if c.before != "" {
				r.l.publish(t, "battery/soc", c.before, false)
			}
			if got := strings.Join(r.batteryScenario(t), "\n"); got != want {
				t.Errorf("with the state of charge %s the load was given\n%s\nwhere without one it was given\n%s", c.name, got, want)
			}
			for _, s := range r.step.all() {
				if (site.Bounds{MaxAge: 30 * time.Second, Min: 0, Max: 100}).Fresh(s.in.Site.SoC, s.at) {
					t.Fatalf("the state of charge %+v was fresh at %s", s.in.Site.SoC, s.at.Sub(t0))
				}
			}
		})
	}
}

// REQ-SITE-MEASUREMENTS-001.C1, DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED: a declared battery's power and state of
// charge are read from the broker at their topic and field, in their unit,
// scale and sign, each stamped with its arrival time; the standing policy's
// battery threshold is the one the configuration starts it from, unset where
// it sets none.
func TestBatteryReadAsConfigured(t *testing.T) {
	soc := `    state_of_charge:
      topic: battery/state
      field: soc
      unit: percent
      scale: 100
      freshness: 5m
      plausible: {min_pct: 0, max_pct: 100}
`
	bat := strings.NewReplacer("topic: site/battery", "topic: battery/state", "field: power", "field: dc.p",
		"unit: W", "unit: kW\n      sign: inverted").Replace(battery(soc))
	inst := parse(t, bat, device.Compiled(), "")
	clk := simsite.NewVirtual(t0)
	l := connect(t, inst, clk, brokertest.Start(t))
	clk.Advance(3 * time.Second)
	l.publish(t, "battery/state", `{"dc": {"p": 1.25}, "soc": 0.42}`, false)
	if b := l.site.Battery(); b.Value != -1250 || !b.Received.Equal(clk.Now()) || b.Replayed {
		t.Errorf("the battery's power is %+v, want 1.25 kW charging reported positive, inverted: -1250 W received now", b)
	}
	if s := l.site.SoC(); s.Value != 42 || !s.Received.Equal(clk.Now()) {
		t.Errorf("the battery's state of charge is %+v, want 0.42 scaled by 100: 42 %% received now", s)
	}
	if th := l.site.BatteryThreshold(); th.Set {
		t.Errorf("with no standing-policy section the threshold is %+v, want unset", th)
	}
	clk.Advance(time.Second)
	l.publish(t, "battery/state", `{"dc": {"p": "n/a"}}`, false)
	if b := l.site.Battery(); !math.IsNaN(b.Value) || !b.Received.Equal(clk.Now()) {
		t.Errorf("a payload with no usable battery power left %+v; want a stale reading received now that is not zero", b)
	}
	withPolicy := parse(t, bat, device.Compiled(), strings.Replace(minimal, "SOLAR\n", bat, 1)+"standing_policy:\n  priority:\n    - battery:\n        threshold:\n          - state_of_charge: 60\n")
	if th := sitelink.New(withPolicy, clk).BatteryThreshold(); !th.Set || th.Percent != 60 || th.Rank != 1 {
		t.Errorf("with a 60 %% threshold configured the link serves %+v", th)
	}
}

// JRN-SET-POLICY-001.C4, SOL-HA-POLICY-ENTRY.C6: the site link reads the
// peak-import cap and the battery's entry from the standing policy in force, so
// the file's values hold at the start and a change made at run time governs from
// the next read; a policy that sets none leaves none.
func TestSiteFollowsThePolicyInForce(t *testing.T) {
	inst := parse(t, "", device.Compiled(), "")
	s := sitelink.New(inst, simsite.NewVirtual(t0))
	if s.PeakCapW() != 0 || s.BatteryThreshold().Set {
		t.Fatalf("a file with no standing policy gave cap %v and threshold %+v", s.PeakCapW(), s.BatteryThreshold())
	}
	book := config.NewPolicyBook(config.Policy{PeakImportCapW: 4200, Battery: config.BatteryEntry{Listed: true, Rank: 2, ThresholdSet: true, ThresholdPct: 60}})
	s.FollowPolicy(book)
	if got, th := s.PeakCapW(), s.BatteryThreshold(); got != 4200 || !th.Set || th.Percent != 60 || th.Rank != 2 {
		t.Errorf("the site link reads cap %v and threshold %+v, want 4200 W and 60 percent at rank 2", got, th)
	}
	book.Set(config.Policy{PeakImportCapW: 4199, Battery: config.BatteryEntry{Listed: true, Rank: 1, ThresholdSet: true, ThresholdPct: 75}})
	if got, th := s.PeakCapW(), s.BatteryThreshold(); got != 4199 || th.Percent != 75 || th.Rank != 1 {
		t.Errorf("after a change the site link reads cap %v and threshold %+v", got, th)
	}
	book.Set(config.Policy{})
	if s.PeakCapW() != 0 || s.BatteryThreshold().Set {
		t.Errorf("a policy that sets none left cap %v and threshold %+v", s.PeakCapW(), s.BatteryThreshold())
	}
}
