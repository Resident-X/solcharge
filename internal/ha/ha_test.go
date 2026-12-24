package ha_test

import (
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

var t0 = time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

const (
	interval = 5 * time.Second
	clientID = "solcharge-ha-test"
)

var names = config.HomeAutomation{BaseTopic: "solcharge", DiscoveryPrefix: "homeassistant", NodeID: "solcharge"}

// seenMsg is one message the broker carried, in the order it did.
type seenMsg struct {
	topic, payload string
	retained       bool
}

// watcher is a home-automation system's view of the broker: every message
// published, and the latest on each topic.
type watcher struct {
	c    mqtt.Client
	mu   sync.Mutex
	log  []seenMsg
	last map[string]string
}

func watch(t *testing.T, b *brokertest.Broker) *watcher {
	t.Helper()
	w := &watcher{last: map[string]string{}}
	c := mqtt.NewClient(mqtt.NewClientOptions().AddBroker(b.URL).SetClientID("watcher").SetCleanSession(true))
	if tok := c.Connect(); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatal("the watcher cannot connect")
	}
	t.Cleanup(func() { c.Disconnect(100) })
	w.c = c
	tok := c.Subscribe("#", 1, func(_ mqtt.Client, m mqtt.Message) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.log = append(w.log, seenMsg{m.Topic(), string(m.Payload()), m.Retained()})
		w.last[m.Topic()] = string(m.Payload())
	})
	if !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatal("the watcher cannot subscribe")
	}
	return w
}

// publish publishes as another client of the broker.
func (w *watcher) publish(t *testing.T, topic, payload string, retain bool) {
	t.Helper()
	if tok := w.c.Publish(topic, 1, retain, payload); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatal("the watcher cannot publish")
	}
}

func (w *watcher) get(topic string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.last[topic]
}

func (w *watcher) count(topic string) (n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, m := range w.log {
		if m.topic == topic {
			n++
		}
	}
	return n
}

func (w *watcher) seen() []seenMsg {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]seenMsg(nil), w.log...)
}

// eventually waits for cond, in real time since the broker is real.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("never: %s", what)
}

func (w *watcher) expect(t *testing.T, topic, payload string) {
	t.Helper()
	eventually(t, topic+" = "+payload+", is "+w.get(topic), func() bool { return w.get(topic) == payload })
}

// rig is the system's publisher on a real broker link and a virtual clock.
type rig struct {
	b    *brokertest.Broker
	clk  *simsite.Virtual
	pub  *ha.Publisher
	link *broker.Link
	w    *watcher
	net  *brokertest.Proxy // the link's network path, which a test can cut
	// connected is closed once the publisher has been told of the first
	// connection, and so has its announcement asked for.
	connected chan struct{}
	marks     int
}

// settled waits until the publisher has been told of the connection, has no
// round asked for or under way, and the watcher has received what the link
// published: a marker sent on the same link arrives behind it
// (PER-MAINTAINER-001.C2).
func (r *rig) settled(t *testing.T) {
	t.Helper()
	select {
	case <-r.connected:
	case <-time.After(5 * time.Second):
		t.Fatal("the link never connected")
	}
	eventually(t, "the publishing round to end", func() bool { return !r.pub.RoundPending() })
	r.marks++
	mark := strconv.Itoa(r.marks)
	if err := r.link.Publish("test/marker", []byte(mark), false, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	r.w.expect(t, "test/marker", mark)
}

func newRig(t *testing.T) *rig { return newRigEvery(t, interval) }

// newRigEvery is newRig with the publisher's own tick at every.
func newRigEvery(t *testing.T, every time.Duration) *rig {
	t.Helper()
	b := brokertest.Start(t)
	r := &rig{b: b, clk: simsite.NewVirtual(t0), w: watch(t, b), net: brokertest.NewProxy(t, b)}
	r.pub = ha.New(ha.Options{Clock: r.clk, Names: names, Interval: every, Wait: 2 * time.Second,
		Solar: site.Bounds{MaxAge: 50 * time.Second, Min: 0, Max: 20000}, HasSolar: true})
	r.connected = make(chan struct{})
	var once sync.Once
	l, err := broker.Connect(broker.Options{URL: r.net.URL, ClientID: clientID, Topics: r.pub.Topics(), Retry: 20 * time.Millisecond,
		Will: r.pub.Will(), OnConnect: func() {
			r.pub.Connected()
			once.Do(func() { close(r.connected) })
		}}, r.pub.Receive)
	if err != nil {
		t.Fatal(err)
	}
	r.link = l
	r.pub.Attach(l)
	t.Cleanup(func() { r.pub.Close(); l.Close() })
	return r
}

var siteCfg = site.Config{Grid: site.Bounds{MaxAge: 50 * time.Second, Min: -20000, Max: 20000},
	Battery: site.Bounds{MaxAge: 50 * time.Second, Min: -10000, Max: 10000}}

func (r *rig) reading(v float64) site.Reading { return site.Reading{Value: v, Received: r.clk.Now()} }

// observe hands the publisher one decision's view at the clock's time: the
// grid, solar, and each load as {draw, lost, linked}.
func (r *rig) observe(grid, solar float64, loads ...loop.LoadView) {
	in := site.Inputs{Grid: r.reading(grid), PV: r.reading(solar)}
	for i := range loads {
		if loads[i].Draw.Received.IsZero() {
			loads[i].Draw = r.reading(0)
		}
		loads[i].Bounds = site.Bounds{MaxAge: 25 * time.Second, Min: -40, Max: 9000}
	}
	r.pub.Observe(loop.Observation{At: r.clk.Now(), Cfg: siteCfg, Real: in, Control: in, Loads: loads})
}

func up(name string) loop.LoadView { return loop.LoadView{Name: name, Linked: true} }

var measures = []string{"real_grid_w", "control_grid_w", "solar_w", "surplus_w"}

func siteTopic(k string) string { return "solcharge/site/" + k }

// REQ-HA-SITE-VIEW-001.C1: the site device
// shows the real grid reading, the grid figure control decided on, solar
// generation and the surplus, each with its freshness, and every entity lists
// its freshness topic and the system's status as what makes it available.
func TestSiteMeasurementsShownWithFreshness(t *testing.T) {
	r := newRig(t)
	r.observe(-3000, 4500, loop.LoadView{Name: "car", Linked: true, Draw: r.reading(1000)})
	r.w.expect(t, "solcharge/status", "online")
	for _, k := range measures {
		r.w.expect(t, siteTopic(k)+"/freshness", "online")
	}
	for k, want := range map[string]string{"real_grid_w": "-3000.0", "control_grid_w": "-3000.0", "solar_w": "4500.0", "surplus_w": "4000.0"} {
		r.w.expect(t, siteTopic(k), want)
	}
	for _, k := range measures {
		var cfg struct {
			State string              `json:"state_topic"`
			Avail []map[string]string `json:"availability"`
			Mode  string              `json:"availability_mode"`
		}
		raw := r.w.get("homeassistant/sensor/solcharge/" + k + "/config")
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil || cfg.State != siteTopic(k) || cfg.Mode != "all" {
			t.Fatalf("the discovery config of %s is %q: %v", k, raw, err)
		}
		if len(cfg.Avail) != 2 || cfg.Avail[0]["topic"] != "solcharge/status" || cfg.Avail[1]["topic"] != siteTopic(k)+"/freshness" {
			t.Errorf("%s lists availability %v, want the system status and its freshness", k, cfg.Avail)
		}
		if f := r.w.get("homeassistant/binary_sensor/solcharge/" + k + "_fresh/config"); !strings.Contains(f, siteTopic(k)+"/freshness") {
			t.Errorf("%s has no fresh/stale indicator: %q", k, f)
		}
	}
	if cfg := r.w.get("homeassistant/sensor/solcharge/control_grid_w/config"); !strings.Contains(cfg, "Grid power used for control") {
		t.Errorf("the grid figure control decided on is not named as such: %s", cfg)
	}
}

// REQ-HA-SITE-VIEW-001.C1: with no decision
// arriving at all, each measurement is shown stale once it ages past its
// freshness bound, at the publisher's own time, so a stalled loop never freezes
// the view as fresh; a fresh reading shows it fresh again; and the surplus is
// stale whenever the grid reading is, or a declared battery's is.
func TestStaleIsShownAsStaleWithoutADecision(t *testing.T) {
	r := newRig(t)
	r.observe(-3000, 4500, loop.LoadView{Name: "car", Linked: true, Draw: r.reading(1000)})
	for _, k := range measures {
		r.w.expect(t, siteTopic(k)+"/freshness", "online")
	}
	r.clk.Advance(40 * time.Second)
	r.w.expect(t, "solcharge/load/car/draw_w/freshness", "offline") // the draw's 25 s
	for _, k := range measures {
		if got := r.w.get(siteTopic(k) + "/freshness"); got != "online" && k != "surplus_w" {
			t.Errorf("%s is %q at 40 s of silence, inside its 50 s bound", k, got)
		}
	}
	r.clk.Advance(20 * time.Second) // 60 s since every reading
	for _, k := range measures {
		r.w.expect(t, siteTopic(k)+"/freshness", "offline")
	}

	// Only solar fresh again: the grid, and so the surplus, stay stale.
	in := site.Inputs{Grid: site.Reading{Value: -1, Received: t0}, PV: r.reading(100)}
	r.pub.Observe(loop.Observation{At: r.clk.Now(), Cfg: siteCfg, Real: in, Control: in})
	r.w.expect(t, siteTopic("solar_w")+"/freshness", "online")
	r.w.expect(t, siteTopic("solar_w"), "100.0")
	for _, k := range []string{"real_grid_w", "control_grid_w", "surplus_w"} {
		r.w.expect(t, siteTopic(k)+"/freshness", "offline")
	}

	// A declared battery's stale power makes the surplus stale though the
	// grid is fresh.
	cfg := siteCfg
	cfg.BatteryDeclared = true
	in = site.Inputs{Grid: r.reading(-2000), PV: r.reading(100), Battery: site.Reading{Value: 500, Received: t0}}
	r.pub.Observe(loop.Observation{At: r.clk.Now(), Cfg: cfg, Real: in, Control: in})
	r.w.expect(t, siteTopic("real_grid_w")+"/freshness", "online")
	r.w.expect(t, siteTopic("surplus_w")+"/freshness", "offline")

	// A retained or replayed reading is never fresh.
	in = site.Inputs{Grid: site.Reading{Value: -2000, Received: r.clk.Now(), Replayed: true}, PV: r.reading(100)}
	r.pub.Observe(loop.Observation{At: r.clk.Now(), Cfg: siteCfg, Real: in, Control: in})
	r.w.expect(t, siteTopic("real_grid_w")+"/freshness", "offline")
}

// REQ-HA-SITE-VIEW-001.C1: only fresh load draws count towards the surplus.
func TestSurplusCountsOnlyFreshLoadDraws(t *testing.T) {
	r := newRig(t)
	r.observe(-3000, 4500, loop.LoadView{Name: "car", Linked: true, Draw: r.reading(1000)})
	r.w.expect(t, siteTopic("surplus_w"), "4000.0")
	r.clk.Advance(30 * time.Second) // the draw (25 s) is stale, the grid (50 s) is not
	in := site.Inputs{Grid: r.reading(-3000), PV: r.reading(4500)}
	r.pub.Observe(loop.Observation{At: r.clk.Now(), Cfg: siteCfg, Real: in, Control: in,
		Loads: []loop.LoadView{{Name: "car", Linked: true, Draw: site.Reading{Value: 1000, Received: t0},
			Bounds: site.Bounds{MaxAge: 25 * time.Second, Min: -40, Max: 9000}}}})
	r.w.expect(t, siteTopic("surplus_w"), "3000.0")
}

// REQ-HA-UNAVAILABLE-001.C1: a clean stop
// shows the system unavailable, which every entity lists as what makes it
// available; the broker would not, for a clean disconnect fires no will, so the
// system says it itself before it disconnects.
func TestCleanStopShowsUnavailable(t *testing.T) {
	r := newRig(t)
	r.observe(-3000, 4500, up("car"), up("heater"))
	r.w.expect(t, "solcharge/status", "online")
	for _, e := range []string{"homeassistant/sensor/solcharge_car/draw_w/config", "homeassistant/sensor/solcharge/surplus_w/config"} {
		raw := r.w.get(e)
		if !strings.Contains(raw, `"topic":"solcharge/status"`) {
			t.Errorf("%s does not list the system status as availability: %s", e, raw)
		}
	}
	r.pub.Close()
	r.w.expect(t, "solcharge/status", "offline")
	// And no later observation publishes it online again.
	r.observe(-3000, 4500, up("car"))
	r.clk.Advance(interval)
	time.Sleep(50 * time.Millisecond)
	if got := r.w.get("solcharge/status"); got != "offline" {
		t.Errorf("the status is %q after the stop", got)
	}
}

// REQ-HA-UNAVAILABLE-001.C1: when the
// process ends without a clean shutdown, or the link to the broker is lost,
// the broker publishes the system's retained will, "offline", with nobody left
// to say it; the same word as a clean stop.
func TestAbruptEndOrLostLinkFiresTheWill(t *testing.T) {
	r := newRig(t)
	r.observe(-3000, 4500, up("car"))
	r.w.expect(t, "solcharge/status", "online")
	// The broker is still handling the link's last message as the path is lost,
	// as on a busy machine. A client let back in by then takes the session over
	// and the broker sends no will, so the path is taken down, not cut; the
	// message is held longer than the link takes to try again
	// (PER-MAINTAINER-001.C2).
	r.settled(t)
	hold := r.b.HoldAfterAck(t, clientID, siteTopic("surplus_w"))
	r.observe(-1000, 4500, up("car"))
	select {
	case <-hold.Entered():
	case <-time.After(5 * time.Second):
		t.Fatal("the broker never held the link's message")
	}
	r.net.Down()
	time.Sleep(500 * time.Millisecond)
	hold.Release()
	eventually(t, "the will", func() bool {
		for _, m := range r.w.seen() {
			if m.topic == "solcharge/status" && m.payload == "offline" {
				return true
			}
		}
		return false
	})
	var will *seenMsg
	for _, m := range r.w.seen() {
		if m.topic == "solcharge/status" && m.payload == "offline" {
			will = &m
		}
	}
	if will == nil {
		t.Fatal("no will")
	}
	w := r.pub.Will()
	if !w.Retain || w.Topic != "solcharge/status" || string(w.Payload) != "offline" {
		t.Errorf("the will is %+v", w)
	}
}

// REQ-HA-UNAVAILABLE-001.C2: a load the
// decision finds lost, or whose report has no link, is shown unavailable on its
// own availability topic while the site and every other load stay as they were,
// and it is shown available again when it returns; this is the load's
// reachability, never its "vehicle plugged" report.
func TestOneUnreachableLoadShownUnavailableAlone(t *testing.T) {
	r := newRig(t)
	r.observe(-3000, 4500, up("car"), up("heater"), up("pump"))
	avail := func(l string) string { return "solcharge/load/" + l + "/availability" }
	for _, l := range []string{"car", "heater", "pump"} {
		r.w.expect(t, avail(l), "online")
	}
	lost := up("heater")
	lost.Lost = true
	r.observe(-3000, 4500, up("car"), lost, up("pump"))
	r.w.expect(t, avail("heater"), "offline")
	unlinked := loop.LoadView{Name: "pump"}
	r.observe(-3000, 4500, up("car"), lost, unlinked)
	r.w.expect(t, avail("pump"), "offline")
	for _, l := range []string{"car"} {
		if got := r.w.get(avail(l)); got != "online" {
			t.Errorf("load %s is %q while others are unreachable", l, got)
		}
	}
	for _, k := range measures {
		if got := r.w.get(siteTopic(k) + "/freshness"); got != "online" {
			t.Errorf("site %s is %q while a load is unreachable", k, got)
		}
	}
	if got := r.w.get("solcharge/status"); got != "online" {
		t.Errorf("the system is %q while a load is unreachable", got)
	}
	for _, m := range r.w.seen() {
		if m.payload == "offline" && strings.HasPrefix(m.topic, "solcharge/site/") {
			t.Errorf("an unreachable load made the site unavailable: %+v", m)
		}
	}
	// Each load's entity lists its own availability, and only its own.
	cfg := r.w.get("homeassistant/sensor/solcharge_heater/draw_w/config")
	if !strings.Contains(cfg, avail("heater")) || strings.Contains(cfg, avail("car")) {
		t.Errorf("the heater's entity lists the wrong availability: %s", cfg)
	}
	r.observe(-3000, 4500, up("car"), up("heater"), up("pump"))
	r.w.expect(t, avail("heater"), "online")
	r.w.expect(t, avail("pump"), "online")
}

// REQ-HA-UNAVAILABLE-001.C3: once the link
// to the broker is back every device and value is published again, freshness
// and availability before the system is "online", so what the broker kept from
// before is never shown as current.
func TestReconnectPublishesEverythingAgain(t *testing.T) {
	r := newRig(t)
	r.observe(-3000, 4500, up("car"))
	r.w.expect(t, "solcharge/status", "online")
	cfgTopic := "homeassistant/sensor/solcharge/surplus_w/config"
	before := r.w.count(cfgTopic)
	r.net.Cut()
	r.b.Reconnected(clientID)
	eventually(t, "everything again", func() bool { return r.w.count(cfgTopic) > before && r.w.get("solcharge/status") == "online" })
	time.Sleep(200 * time.Millisecond) // the announcement settles
	log := r.w.seen()
	lastOnline := -1
	for i, m := range log {
		if m.topic == "solcharge/status" && m.payload == "online" {
			lastOnline = i
		}
	}
	for _, topic := range []string{siteTopic("surplus_w") + "/freshness", "solcharge/load/car/availability"} {
		at := -1
		for i, m := range log {
			if m.topic == topic {
				at = i
			}
		}
		if at < 0 || at > lastOnline {
			t.Errorf("%s was last published at %d, after the system's \"online\" at %d", topic, at, lastOnline)
		}
	}
	r.w.expect(t, siteTopic("surplus_w"), "3000.0")
}

// REQ-HA-UNAVAILABLE-001.C3: when the
// home-automation system announces it has restarted, every device and value is
// announced again, even those it lost; a birth message that is retained, which
// each connection brings again, needs nothing.
func TestHomeAutomationRestartAnnouncesAgain(t *testing.T) {
	r := newRig(t)
	r.observe(-3000, 4500, up("car"))
	r.w.expect(t, "solcharge/status", "online")
	cfg := "homeassistant/sensor/solcharge_car/draw_w/config"
	eventually(t, "the car's config", func() bool { return r.w.get(cfg) != "" })
	want := r.w.get(cfg)
	// The home-automation system lost its devices and restarts.
	r.settled(t) // the connection's own announcement, which would overwrite "lost"
	r.w.publish(t, cfg, "lost", true)
	r.w.expect(t, cfg, "lost")
	n := r.w.count(cfg)

	r.pub.Receive(broker.Message{Topic: "homeassistant/status", Payload: []byte("online"), Replayed: true})
	r.pub.Receive(broker.Message{Topic: "homeassistant/status", Payload: []byte("offline")})
	r.settled(t)
	if r.w.count(cfg) != n {
		t.Fatal("a retained or an \"offline\" birth message announced again")
	}
	r.w.publish(t, "homeassistant/status", "online", false)
	r.w.expect(t, cfg, want)
}

// blocked is a broker that accepts nothing: a publish waits until released.
type blocked struct {
	mu      sync.Mutex
	release chan struct{}
	got     []string
	calls   int
}

func (b *blocked) Publish(topic string, payload []byte, _ bool, _ time.Duration) error {
	b.mu.Lock()
	b.calls++
	b.mu.Unlock()
	<-b.release
	b.mu.Lock()
	b.got = append(b.got, topic+"="+string(payload))
	b.mu.Unlock()
	return nil
}

func (b *blocked) calling() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

// OBL-SAFETY-001.C11: handing the publisher
// a decision, a birth message or a connection never waits, however slow or
// blocked the broker, and what is published once it answers is the newest
// state, never the backlog.
func TestObserveNeverWaitsAndKeepsOnlyTheNewest(t *testing.T) {
	clk := simsite.NewVirtual(t0)
	bl := &blocked{release: make(chan struct{})}
	pub := ha.New(ha.Options{Clock: clk, Names: names, Interval: interval, Wait: time.Second})
	pub.Attach(bl)
	t.Cleanup(func() {
		select {
		case <-bl.release:
		default:
			close(bl.release)
		}
		pub.Close()
	})
	obs := func(grid float64) loop.Observation {
		in := site.Inputs{Grid: site.Reading{Value: grid, Received: t0}}
		return loop.Observation{At: t0, Cfg: siteCfg, Real: in, Control: in, Loads: []loop.LoadView{{Name: "car", Linked: true,
			Draw: site.Reading{Received: t0}, Bounds: site.Bounds{MaxAge: time.Minute, Max: 9000}}}}
	}
	pub.Observe(obs(1))
	eventually(t, "the publisher to be blocked in the broker", func() bool { return bl.calling() > 0 })
	start := time.Now()
	for i := 2; i <= 2000; i++ {
		pub.Observe(obs(float64(i)))
		pub.Connected()
		pub.Receive(broker.Message{Topic: "homeassistant/status", Payload: []byte("online")})
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("2000 hand-offs to a blocked publisher took %s", d)
	}
	close(bl.release)
	eventually(t, "the newest value to be published", func() bool {
		bl.mu.Lock()
		defer bl.mu.Unlock()
		for _, g := range bl.got {
			if g == "solcharge/site/control_grid_w=2000.0" {
				return true
			}
		}
		return false
	})
	bl.mu.Lock()
	defer bl.mu.Unlock()
	n := 0
	for _, g := range bl.got {
		if strings.HasPrefix(g, "solcharge/site/control_grid_w=") {
			n++
		}
	}
	if n > 2 {
		t.Errorf("the grid value was published %d times for 2000 observations, want the first and the newest at most: no backlog", n)
	}
}

// DEC-SYSTEM-OWNS-HOME-AUTOMATION-INTEGRATION: names with characters a topic cannot carry are
// made into ones it can, and two loads never share one.
func TestLoadSlugs(t *testing.T) {
	for in, want := range map[string]string{"Car 1": "car_1", "heat/pump#": "heat_pump_", "ok-name_2": "ok-name_2", "": "load"} {
		if got := ha.Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

// checkConfig is the view gate over one discovery configuration: it lists
// every way the configuration lets a value look current when it is not.
func checkConfig(cfg map[string]any, status string) (problems []string) {
	var topics []string
	avail, _ := cfg["availability"].([]any)
	for _, a := range avail {
		if m, ok := a.(map[string]any); ok {
			topics = append(topics, m["topic"].(string))
		}
	}
	if !slicesContains(topics, status) {
		problems = append(problems, "availability lacks the system status")
	}
	if cfg["state_class"] == "measurement" {
		fresh := false
		for _, tp := range topics {
			fresh = fresh || strings.HasSuffix(tp, "/freshness")
		}
		if !fresh {
			problems = append(problems, "a time-varying value lists no freshness topic")
		}
		if cfg["availability_mode"] != "all" {
			problems = append(problems, "availability_mode is not all, so one source alone shows the value")
		}
	}
	return problems
}

func slicesContains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// discovered is every discovery configuration the watcher saw, by topic.
func discovered(t *testing.T, w *watcher) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, m := range w.seen() {
		if !strings.HasSuffix(m.topic, "/config") {
			continue
		}
		var cfg map[string]any
		if err := json.Unmarshal([]byte(m.payload), &cfg); err != nil {
			t.Fatalf("%s is not a JSON configuration: %v", m.topic, err)
		}
		out[m.topic] = cfg
	}
	return out
}

// OBL-USABILITY-001.C5: a gate over every discovered entity configuration, of
// the plain site and of a run with simulated devices and controls, fails any
// configuration that lacks the system status in its availability or, for a
// time-varying value, a freshness topic requiring every source. Near-miss: a
// configuration missing either is caught.
func TestEveryDiscoveredEntityIsAvailableAndAValueIsFresh(t *testing.T) {
	r := newRig(t)
	r.observe(-3000, 4500, loop.LoadView{Name: "car", Linked: true, Draw: r.reading(1000)})
	r.w.expect(t, siteTopic("surplus_w"), "4000.0")
	sim := newSimRig(t, false, nil)
	sim.w.expect(t, "solcharge/site/run_mode", "simulated devices on scripted site measurements")
	total := 0
	for _, w := range []*watcher{r.w, sim.w} {
		for topic, cfg := range discovered(t, w) {
			total++
			if p := checkConfig(cfg, "solcharge/status"); len(p) > 0 {
				t.Errorf("%s: %v", topic, p)
			}
		}
	}
	if total < 10 {
		t.Fatalf("the gate walked only %d configurations", total)
	}
	good := map[string]any{"state_class": "measurement", "availability_mode": "all",
		"availability": []any{map[string]any{"topic": "solcharge/status"}, map[string]any{"topic": "x/freshness"}}}
	if p := checkConfig(good, "solcharge/status"); len(p) != 0 {
		t.Fatalf("a complete configuration fails: %v", p)
	}
	for name, mutate := range map[string]func(map[string]any){
		"no status": func(c map[string]any) { c["availability"] = []any{map[string]any{"topic": "x/freshness"}} },
		"no fresh":  func(c map[string]any) { c["availability"] = []any{map[string]any{"topic": "solcharge/status"}} },
		"not all":   func(c map[string]any) { delete(c, "availability_mode") },
		"no avail":  func(c map[string]any) { delete(c, "availability") },
	} {
		c := map[string]any{}
		for k, v := range good {
			c[k] = v
		}
		mutate(c)
		if len(checkConfig(c, "solcharge/status")) == 0 {
			t.Errorf("%s: the gate passed a configuration that can show a stale value as current", name)
		}
	}
}

// REQ-HA-SITE-VIEW-001.C1: at exactly the configured freshness bound a reading
// is shown stale, one publisher tick before it is shown fresh, and one tick
// after it is still stale (OBL-USABILITY-001.C5).
func TestFreshnessBoundaryAndOneTickEitherSide(t *testing.T) {
	r := newRig(t)
	r.observe(-3000, 4500, loop.LoadView{Name: "car", Linked: true, Draw: r.reading(1000)})
	topic := siteTopic("real_grid_w") + "/freshness"
	r.w.expect(t, topic, "online")
	// settle advances the clock one tick and waits, against a deadline, until
	// the publisher has finished judging freshness at the new time (a round is
	// asked for as the timer fires, so none pending means it has judged).
	settle := func(d time.Duration) {
		t.Helper()
		r.clk.Advance(d)
		eventually(t, "the publisher judged freshness at the new time", func() bool { return !r.pub.RoundPending() })
	}
	for age := interval; age < 50*time.Second; age += interval {
		settle(interval)
		if got := r.w.get(topic); got != "online" {
			t.Fatalf("at %v, inside the 50 s bound: %s", age, got)
		}
	}
	settle(interval) // exactly the bound
	r.w.expect(t, topic, "offline")
	settle(interval)
	if got := r.w.get(topic); got != "offline" {
		t.Errorf("one tick past the bound: %s", got)
	}
}
