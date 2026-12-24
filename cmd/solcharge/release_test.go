package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/profiledev"
	"github.com/Resident-X/solcharge/internal/simcp"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/sitelink"
	"github.com/Resident-X/solcharge/internal/state"
)

// The release test drives the artefact through the entry point its binary runs
// (run), with only the clock replaced (runClock), over a real OCPP-J
// WebSocket to a simulated charge point and a real MQTT connection to the
// test-only broker. The simulated site's measurements are published to that
// broker by this file's own publisher; the artefact and the simulated site
// gain no publisher. The inputs and commands are recorded by test wrappers at
// the site-measurement intake (connect) and the load interface (drivers).

// relEvent is one thing the test tap saw, in the order it happened.
type relEvent struct {
	kind string // "msg", "report" or "send"
	at   time.Time
	msg  broker.Message
	rep  load.Report
	p    load.Passed
	err  error // what the driver answered to a command
}

// relTap records the events of one run of the control mode.
type relTap struct {
	clk     clock.Clock
	mu      sync.Mutex
	ev      []relEvent
	handled int
	pubs    []relPub
}

func (t *relTap) add(e relEvent) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ev = append(t.ev, e)
}

func (t *relTap) handledN() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.handled
}

func (t *relTap) events() []relEvent {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]relEvent(nil), t.ev...)
}

// relPub is one measurement the simulated site published.
type relPub struct {
	at      time.Time
	gridW   float64
	payload string
}

// tapped is a driver whose reports and commands are recorded.
type tapped struct {
	in  load.Driver
	tap func() *relTap
}

// ObservedStepA and SetObservedStepA pass on what the driver underneath
// observed of its device's resolution, none for one that observes none.
func (d *tapped) ObservedStepA() (float64, float64) {
	if r, ok := d.in.(load.Resolver); ok {
		return r.ObservedStepA()
	}
	return 0, 0
}

func (d *tapped) SetObservedStepA(a float64) {
	if r, ok := d.in.(load.Resolver); ok {
		r.SetObservedStepA(a)
	}
}

func (d *tapped) Send(p load.Passed) error {
	t := d.tap()
	err := d.in.Send(p)
	t.add(relEvent{kind: "send", at: t.clk.Now(), p: p, err: err})
	return err
}

func (d *tapped) Report() load.Report {
	r := d.in.Report()
	t := d.tap()
	t.add(relEvent{kind: "report", at: t.clk.Now(), rep: r})
	return r
}

func (d *tapped) Bound() *load.Binding { return d.in.Bound() }

func (d *tapped) SetRefreshing(on bool) {
	if r, ok := d.in.(load.Refresher); ok {
		r.SetRefreshing(on)
	}
}

// relSample is the simulated site's own record at one instant.
type relSample struct {
	at       time.Time
	drawW    float64 // the simulated charger's draw
	gridW    float64 // the simulated site's grid power
	surplusW float64 // solar less house, the surplus the scripted day offers
	heaterW  float64 // the draw of the simulated profile device, where the rig has one
	limitA   float64
	status   string  // the simulated charger's connector state
	energyWh float64 // the simulated charger's meter
}

// relClock is the rig's virtual clock: each timer that falls due runs, and the
// system is settled (every frame either end sent has been handled, every call
// answered, the home-automation view caught up) before the next timer runs or
// the clock reaches the end of its advance, so what the artefact stamps a
// reading with does not depend on which crossed the links first. Two plays of
// one build then record the same readings (PER-MAINTAINER-001.C2).
type relClock struct {
	*simsite.Virtual
	settle func()
}

func (c *relClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	return c.Virtual.AfterFunc(d, func() {
		f()
		c.settle()
	})
}

// relRig is the whole scripted site.
type relRig struct {
	t *testing.T
	// checkTB, where set, is the handle the replay's independent safety check
	// reports to in place of t, so a test can watch the check refuse.
	checkTB testing.TB
	// kept, where set, turns each command the gate passed into the command the
	// safety check judges, so a test can present a load kept above its floor.
	kept  func(core.Command) core.Command
	vclk  *relClock
	b     *brokertest.Broker
	site  *simsite.Site
	cp    *simcp.ChargePoint
	path  string
	dir   string
	tap   *relTap
	solar func(time.Time) float64
	// house is the house load the simulated site has, relHouseW unless a walk
	// sets it.
	house  func(time.Time) float64
	pubOn  bool
	every  time.Duration
	step   time.Duration
	dial   bool
	last   time.Time
	sample []relSample
	marks  map[string]time.Time
	drv    *tapped
	// pub is the artefact's home-automation publisher, once it exists.
	pub *atomic.Pointer[ha.Publisher]
	// lp is the artefact's control loop, once it exists.
	lp *atomic.Pointer[loop.Loop]
	// inflight counts the messages the artefact is handling now, on any link: a
	// site measurement's decision runs inside its handler, so a read is not of a
	// settled view until none is. A card command is not covered: its handler
	// hands it to a worker, and the answer it publishes orders it
	// (PER-MAINTAINER-001.C2).
	inflight *atomic.Int32
	// entered is sent a token (never blocking) each time a held message is in
	// flight, so a test waits on the event, not on time.
	entered chan struct{}
	// subs are the topic filters of each link the artefact made, and the copies
	// of messages published through send that those filters take and the
	// artefact has not yet been handed, so a message published but not yet
	// delivered is a count that is not quiet.
	subs *relSubs
	// hold, where set, keeps each message the artefact is handed in flight until
	// it is closed, so a test can show the settle refuse a read taken while a
	// decision is held.
	hold *atomic.Pointer[chan struct{}]
	// links are the broker links the artefact made.
	links *relLinks
	// adapter is the artefact's profile adapter, once it exists.
	adapter *atomic.Pointer[profiledev.Adapter]
	// bridge is the simulated profile devices on the rig's broker, where a
	// walk asks for them.
	bridge *relBridge
	// proxy is the path the artefact's own broker links take to the rig's
	// broker, where a walk asks for it, and cut is whether it is down now: the
	// rig's own readers and the simulated site reach the broker by no path of
	// the artefact's (PER-MAINTAINER-001.C2).
	proxy *brokertest.Proxy
	cut   *atomic.Bool
	// heldOut, where a walk sets it, keeps each publication the artefact makes
	// on one topic from reaching the broker until it is released, so a worker
	// of the artefact's that is publishing it stays busy
	// (REQ-HA-REQUEST-ANSWER-001.C3).
	heldOut *atomic.Pointer[heldPublish]
	// observe, where a walk sets it before the artefact runs, is told of each
	// publication the artefact's links made, as it was made, at the virtual
	// instant it was made.
	observe func(topic string, payload []byte, retain bool)
	// said, where a walk sets it before the artefact runs, is told of each line
	// the artefact logs, as it logs it.
	said func(line string)
}

// relLinks are the broker links the artefact made, shared by every copy of
// one rig.
type relLinks struct {
	mu  sync.Mutex
	all []*relLink
	// out is every message the artefact published through them, in order.
	out []relOut
	// none, where set, is sent a token (never blocking) each time a marker
	// finds no link open, so a test waits on the event, not on time.
	none chan struct{}
}

// relOut is one message the artefact published.
type relOut struct {
	topic, payload string
	retain         bool
}

// published is what the artefact left published: for each topic, its last
// message, in topic order. The messages in between, and how many times a
// topic was published, follow the real broker link's timing, which the virtual
// clock does not hold; the last message of a topic is what a subscriber is
// left holding.
func (l *relLinks) published() []relOut {
	l.mu.Lock()
	defer l.mu.Unlock()
	last := map[string]relOut{}
	for _, m := range l.out {
		last[m.topic] = m
	}
	out := make([]relOut, 0, len(last))
	for _, m := range last {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].topic < out[j].topic })
	return out
}

// relLink is one broker link the artefact made: whether a connection of it
// has been established and handed off to the artefact (its OnConnect has
// returned), how many hand-offs are under way, and whether the artefact has
// closed it. subscribed, where set, is the underlying link's own word on
// whether it is connected and subscribed now, so a link lost after it was up
// counts again until it is connected and handed off afresh.
type relLink struct {
	closer
	r          *relRig
	up, closed atomic.Bool
	handing    atomic.Int32
	subscribed func() bool
}

// connecting reports whether the artefact's link is still to be connected
// and handed off, or is being handed off a connection again after one was
// lost: nothing the artefact publishes reaches the broker until it is
// (PER-MAINTAINER-001.C2).
func (l *relLink) connecting() bool {
	if l.closed.Load() {
		return false
	}
	return !l.up.Load() || l.handing.Load() != 0 || (l.subscribed != nil && !l.subscribed())
}

func (l *relLink) Close() {
	l.closed.Store(true)
	l.closer.Close()
}

// Publish publishes through the artefact's link, counting what is bound for a
// simulated device so the rig waits for it to arrive.
func (l *relLink) Publish(topic string, payload []byte, retain bool, wait time.Duration) error {
	err := l.publish(topic, payload, retain, wait)
	if l.handedOver(err) && l.r.observe != nil {
		l.r.observe(topic, payload, retain)
	}
	return err
}

// handedOver reports whether a publish handed its message to the broker: every
// outcome but a refusal before anything is sent, or a failure while the rig has
// cut the path, which then carries nothing. A late acknowledgement is one of
// them, since the message may still be delivered; taking it back would leave
// the rig's count of messages sent one behind the count received for good
// (PER-MAINTAINER-001.C2).
func (l *relLink) handedOver(err error) bool {
	// The client library refuses with its own error where the connection drops
	// after the link has checked it.
	refused := errors.Is(err, broker.ErrNotConnected) || errors.Is(err, mqtt.ErrNotConnected)
	return err == nil || !refused && !l.r.cut.Load()
}

func (l *relLink) publish(topic string, payload []byte, retain bool, wait time.Duration) error {
	// An acknowledgement a busy machine delivers late ends the publisher's
	// round, and nothing starts another until the clock moves, while the rig
	// reads as settled: a publication is given as long as a measurement to be
	// handled, so only one never acknowledged is given up
	// (PER-MAINTAINER-001.C2, DEC-BUILD-TIME-REPORTED-NOT-JUDGED).
	wait = max(wait, relHandledReport)
	if h := l.r.heldOut.Load(); h != nil && h.topic == topic {
		select {
		case h.entered <- struct{}{}:
		default:
		}
		<-h.release
	}
	b := l.r.bridge
	if b == nil || !b.toDevice[topic] {
		err := l.closer.Publish(topic, payload, retain, wait)
		if l.handedOver(err) {
			l.r.links.mu.Lock()
			l.r.links.out = append(l.r.links.out, relOut{topic, string(payload), retain})
			l.r.links.mu.Unlock()
		}
		return err
	}
	// Counted before it is sent, so no moment shows the two counts level with
	// the message still to arrive.
	b.cmdOut.Add(1)
	err := l.closer.Publish(topic, payload, retain, wait)
	if !l.handedOver(err) {
		b.cmdOut.Add(-1)
	}
	return err
}

// errNoLink is that the rig has no open link to send a marker on.
var errNoLink = errors.New("the program has no broker link open")

// mark publishes a reader's marker on the newest link the program has not
// closed, so it is behind everything the program published there. It goes to
// the underlying link, so it enters none of the rig's records of what the
// program published and is not held with the program's own publications
// (PER-MAINTAINER-001.C2).
func (r *relRig) mark(topic string, payload []byte, wait time.Duration) error {
	r.links.mu.Lock()
	var link *relLink
	for i := len(r.links.all) - 1; i >= 0 && link == nil; i-- {
		if !r.links.all[i].closed.Load() {
			link = r.links.all[i]
		}
	}
	none := r.links.none
	r.links.mu.Unlock()
	if link == nil {
		select {
		case none <- struct{}{}:
		default:
		}
		return errNoLink
	}
	return link.closer.Publish(topic, payload, false, wait)
}

const relHouseW = 400

// heldPublish is a topic the artefact's publications on are held, the channel
// told of the first held one, and the channel that releases them.
type heldPublish struct {
	topic   string
	entered chan struct{}
	release chan struct{}
}

// relHandledReport is how long, in real time, the rig waits for the artefact to
// handle a published measurement before it reports that it never did. It only
// reports a failure: a measurement handled sooner passes the same as one
// handled later, and none is ever handled because the time ran out
// (PER-MAINTAINER-001.C2, DEC-BUILD-TIME-REPORTED-NOT-JUDGED). It is no longer
// than the rig ever gave a measurement to be handled.
const relHandledReport = 20 * time.Second

// relOpt extends the rig's site for one walk, without a second harness: load
// holds extra lines of the load's stanza (any key of a load entry, indented as
// the example's are) and sim sets the simulated charge point up (any of its
// settings) before the artefact first meets it.
type relOpt struct {
	load string
	sim  func(*simcp.ChargePoint)
	// cfg, where set, edits the configuration text once the rig has set it
	// up, files are written beside the configuration file, and profiles has
	// the rig start the simulated devices of the loads that select a device
	// profile, bridged onto the rig's broker over the profiles' own topics and
	// payloads (DEC-MULTI-LOAD-DAY-RUNS-IN-CONTROL-MODE-ON-THE-RELEASE-RIG).
	cfg      func(string) string
	files    map[string]string
	profiles bool
	// cuttable has the artefact's broker links reach the rig's broker through
	// a path the walk can take down and bring back ([relRig.cutBroker]).
	cuttable bool
}

func newRelRig(t *testing.T, tuning string, start time.Time, opts ...relOpt) *relRig {
	t.Helper()
	passwordSet(t)
	if start.IsZero() {
		start = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	}
	r := &relRig{t: t, pub: new(atomic.Pointer[ha.Publisher]), lp: new(atomic.Pointer[loop.Loop]), inflight: new(atomic.Int32), subs: &relSubs{}, entered: make(chan struct{}, 1), hold: new(atomic.Pointer[chan struct{}]), heldOut: new(atomic.Pointer[heldPublish]), adapter: new(atomic.Pointer[profiledev.Adapter]), links: &relLinks{}, cut: new(atomic.Bool), step: time.Second, every: 5 * time.Second,
		dial: true, marks: map[string]time.Time{}}
	r.vclk = &relClock{Virtual: simsite.NewVirtual(start), settle: r.settle}
	r.b = brokertest.Start(t)
	for _, o := range opts {
		if o.cuttable {
			r.proxy = brokertest.NewProxy(t, r.b)
		}
	}
	r.dir = shortDir(t)
	port := freePort(t)
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	cfg := string(b)
	for _, e := range [][2]string{
		{"tcp://broker.example:1883", r.b.URL},
		{"state_dir: /var/lib/solcharge", "state_dir: " + r.dir},
		{`listen: ":8887"`, `listen: "127.0.0.1:` + port + `"`},
		{"Required.\n    unit: W\n", "Required.\n    unit: kW\n"},
		{"  import_limit_w: 0\n", "  import_limit_w: 500\n"},
	} {
		if !strings.Contains(cfg, e[0]) {
			t.Fatalf("the example has no %q", e[0])
		}
		cfg = strings.Replace(cfg, e[0], e[1], 1)
	}
	for _, o := range opts {
		const at = "    pause_method: zero-limit\n"
		if o.load != "" {
			if !strings.Contains(cfg, at) {
				t.Fatalf("the example has no %q", at)
			}
			cfg = strings.Replace(cfg, at, at+o.load, 1)
		}
		if o.cfg != nil {
			cfg = o.cfg(cfg)
		}
	}
	if tuning != "" {
		i := strings.Index(cfg, "\n# tuning:")
		body := strings.Replace(cfg[i:], "\n# tuning:", "\ntuning:", 1)
		for _, line := range strings.Split(tuning, "\n") {
			k := strings.SplitN(strings.TrimSpace(line), ":", 2)[0]
			j := strings.Index(body, "\n#   "+k+":")
			if j < 0 {
				t.Fatalf("no tuning %q", k)
			}
			end := strings.Index(body[j+1:], "\n") + j + 1
			body = body[:j] + "\n  " + strings.TrimSpace(line) + body[end:]
		}
		cfg = cfg[:i] + body
	}
	r.path = t.TempDir() + "/site.yaml"
	if err := os.WriteFile(r.path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, o := range opts {
		for name, body := range o.files {
			if err := os.WriteFile(filepath.Join(filepath.Dir(r.path), name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	r.site = simsite.New(r.vclk)
	r.house = func(time.Time) float64 { return relHouseW }
	r.site.SetHouse(func(at time.Time) float64 { return r.house(at) })
	r.solar = func(time.Time) float64 { return 0 }
	r.site.SetSolar(func(at time.Time) float64 { return r.solar(at) })
	r.cp = simcp.New(simcp.Options{URL: "ws://127.0.0.1:" + port + "/ocpp", ID: "wallbox", Clock: r.vclk, MaxA: 32, MinA: 6})
	for _, o := range opts {
		if o.sim != nil {
			o.sim(r.cp)
		}
	}
	r.site.Register(r.cp)
	r.cp.Plug(true)
	r.tap = &relTap{clk: r.vclk}
	for _, o := range opts {
		if o.profiles {
			r.bridge = newRelBridge(r)
		}
	}

	wasRun, wasStopped, wasConnect, wasDrv := runClock, stopped, connect, drivers["ocpp-charger"]
	t.Cleanup(func() { runClock, stopped, connect, drivers["ocpp-charger"] = wasRun, wasStopped, wasConnect, wasDrv })
	runClock = func() (clock.Clock, func(time.Duration)) { return r.vclk, r.advance }
	wasMade := publisherMade
	t.Cleanup(func() { publisherMade = wasMade })
	publisherMade = func(p *ha.Publisher) { r.pub.Store(p) }
	wasLoop := loopMade
	t.Cleanup(func() { loopMade = wasLoop })
	loopMade = func(l *loop.Loop) { r.lp.Store(l) }
	adapterWas := adapterMade
	t.Cleanup(func() { adapterMade = adapterWas })
	adapterMade = func(a *profiledev.Adapter) { r.adapter.Store(a) }
	connect = func(o broker.Options, handle func(broker.Message)) (closer, error) {
		tap := r.tap
		r.subs.add(o.Topics)
		l := &relLink{r: r}
		if r.proxy != nil {
			// A link the walk can cut tries again soon, in real time, so a
			// path brought back is found within a moment of it.
			o.URL, o.Retry = r.proxy.URL, 20*time.Millisecond
		}
		on := o.OnConnect
		o.OnConnect = func() {
			l.handing.Add(1)
			defer l.handing.Add(-1)
			if on != nil {
				on()
			}
			l.up.Store(true)
		}
		c, err := wasConnect(o, func(m broker.Message) {
			tap.add(relEvent{kind: "msg", at: r.vclk.Now(), msg: m})
			// In flight before it is arrived, so no moment shows both counts
			// level with the message still to be handled.
			r.inflight.Add(1)
			defer r.inflight.Add(-1)
			if !m.Replayed {
				r.subs.arrive(m)
			}
			if h := r.hold.Load(); h != nil {
				select {
				case r.entered <- struct{}{}:
				default:
				}
				<-*h
			}
			handle(m)
			if r.bridge != nil && r.bridge.fromDevice[m.Topic] {
				r.bridge.handled.Add(1)
				return
			}
			// A measurement is counted once it is handled, and only a
			// measurement: the card's own commands are handled too, and counted
			// against the measurements published they would let a publish
			// return before its decision had run (PER-MAINTAINER-001.C2).
			if m.Topic == "site/grid" {
				tap.mu.Lock()
				tap.handled++
				tap.mu.Unlock()
			}
		})
		if err != nil {
			return c, err
		}
		l.closer = c
		s, ok := c.(interface{ Subscribed() bool })
		if !ok {
			t.Errorf("the artefact's broker link %T cannot say whether it is connected, so the rig cannot count a link that was lost (PER-MAINTAINER-001.C2)", c)
		} else {
			l.subscribed = s.Subscribed
		}
		r.links.mu.Lock()
		r.links.all = append(r.links.all, l)
		r.links.mu.Unlock()
		return l, nil
	}
	drivers["ocpp-charger"] = func(inst *config.Installation, clk clock.Clock, listen string, log io.Writer) (map[string]load.Driver, func(), error) {
		ds, stop, err := wasDrv(inst, clk, listen, log)
		for n, d := range ds {
			r.drv = &tapped{in: d, tap: func() *relTap { return r.tap }}
			ds[n] = r.drv
		}
		return ds, stop, err
	}
	return r
}

// driverIdle reports whether the artefact's driver has no command in hand or
// queued, so none is still on its way to the charge point.
func (r *relRig) driverIdle() bool {
	if r.drv == nil {
		return true
	}
	t, ok := r.drv.in.(interface {
		Traffic() (in, out, busy int, queued bool)
	})
	if !ok {
		return true
	}
	_, _, busy, queued := t.Traffic()
	return busy == 0 && !queued
}

// framesLanded reports whether every frame the artefact's driver has written on
// its current link has been received and handled by the charge point on the
// same link, and no command is still with the driver's worker. Counts are
// compared only while both ends of one link are up, each end counting from the
// link's making, so a frame lost with a dropped link never leaves them apart
// (PER-MAINTAINER-001.C2).
func (r *relRig) framesLanded() bool {
	if r.drv == nil {
		return true
	}
	t, ok := r.drv.in.(interface {
		LinkSent() (sent int, pending, up bool)
	})
	if !ok {
		r.t.Fatalf("the artefact's driver %T cannot report the frames it sent, so the rig cannot tell whether one is in transit (PER-MAINTAINER-001.C2)", r.drv.in)
	}
	sent, pending, up := t.LinkSent()
	got, cpUp := r.cp.LinkReceived()
	if !up || !cpUp {
		return true
	}
	return !pending && sent == got
}

// linkEnding reports whether the charge point's link has ended at the charge
// point and not yet at the artefact's driver: the artefact has still to see the
// link go, and a decision taken now would read a link that is already gone
// (PER-MAINTAINER-001.C2).
func (r *relRig) linkEnding() bool {
	if r.drv == nil {
		return false
	}
	t, ok := r.drv.in.(interface {
		LinkSent() (sent int, pending, up bool)
	})
	if !ok {
		return false // framesLanded names the driver that cannot say
	}
	_, _, up := t.LinkSent()
	_, cpUp := r.cp.LinkReceived()
	return up && !cpUp
}

// brokerConnecting reports whether a broker link the artefact made and has not
// closed has no connection established and handed off to the artefact now: not
// yet, or not again since one was lost. Until it has, nothing the artefact
// publishes reaches the broker, and the publisher publishes its view again
// only once it is told of the connection (PER-MAINTAINER-001.C2).
func (r *relRig) brokerConnecting() bool {
	if r.cut.Load() {
		return false // the path is down on purpose: nothing is to connect
	}
	r.links.mu.Lock()
	defer r.links.mu.Unlock()
	for _, l := range r.links.all {
		if l.connecting() {
			return true
		}
	}
	return false
}

// writePending reports whether the artefact's control loop has handed the
// state file content that is not yet written to it, so the file may not hold
// the newest state (PER-MAINTAINER-001.C2).
func (r *relRig) writePending() bool {
	l := r.lp.Load()
	return l != nil && l.WritePending()
}

// quiet is one look at whether nothing is still on its way or being handled:
// every count of [relRig.unquiet] is quiet (PER-MAINTAINER-001.C2).
func (r *relRig) quiet() bool { return len(r.unquiet()) == 0 }

// unquiet is one look at each count the rig waits on, naming every one that
// is not quiet: the charge point has answered every call it sent, the driver
// holds no command, every frame the driver wrote has landed, a link the charge
// point dropped has ended at the driver too, the publisher has no round
// pending, every broker link the artefact made is connected, nothing handed
// to the state file is still to be written, and the artefact is handling no
// message (the decision a measurement or a card command causes runs inside it). Each is a count that moves on an
// event, never on elapsed time (PER-MAINTAINER-001.C2).
func (r *relRig) unquiet() []string {
	var not []string
	if n := r.cp.Awaiting(); n != 0 {
		not = append(not, fmt.Sprintf("the charge point awaits the answer to %d calls", n))
	}
	if !r.driverIdle() {
		not = append(not, "the driver has a command in hand or queued")
	}
	if !r.framesLanded() {
		not = append(not, "a frame the driver wrote has not landed at the charge point")
	}
	if r.linkEnding() {
		not = append(not, "the link the charge point dropped has not yet ended at the driver")
	}
	if !r.viewCaughtUp() {
		not = append(not, "the home-automation publisher has a round pending")
	}
	if r.brokerConnecting() {
		not = append(not, "a broker link of the artefact's is not yet connected")
	}
	if r.writePending() {
		not = append(not, "the state file has a write pending")
	}
	if n := r.inflight.Load(); n != 0 {
		not = append(not, fmt.Sprintf("the artefact is handling %d messages, so a decision may be in flight", n))
	}
	if n := r.subs.outstanding(); n != 0 {
		not = append(not, fmt.Sprintf("%d messages published to the artefact have not been handed to it", n))
	}
	if r.bridge != nil {
		not = append(not, r.bridge.unquiet(r.adapter.Load())...)
	}
	return not
}

// cutBroker takes the path of the artefact's broker links down: every
// connection ends at once and each attempt to make another is refused until
// [relRig.restoreBroker]. The artefact meanwhile receives nothing and reaches
// nothing on the broker; the rig's readers and the simulated site are on the
// broker's own side (PER-MAINTAINER-001.C2).
func (r *relRig) cutBroker() {
	r.t.Helper()
	if r.proxy == nil {
		r.t.Fatal("the rig was not set up with a broker path to cut")
	}
	r.settle()
	r.cut.Store(true)
	r.proxy.Down()
}

// restoreBroker brings the path back and waits until every link of the
// artefact's is connected, subscribed and handed off again.
func (r *relRig) restoreBroker() {
	r.t.Helper()
	r.proxy.Up()
	r.cut.Store(false)
	r.settle()
}

// viewCaughtUp reports whether the home-automation publisher has no round
// asked for and not finished, so what it published shows the last decision.
func (r *relRig) viewCaughtUp() bool {
	p := r.pub.Load()
	return p == nil || !p.RoundPending()
}

// settle waits until nothing is in transit either way, and returns on the first
// look at which every count is quiet. By construction, a frame the charge point
// sent is a call the artefact has not yet answered (Awaiting) until the artefact
// has handled it and written its reply; a frame the artefact sent is counted on
// the link against what the charge point has handled (framesLanded) and by the
// driver's calls under way (driverIdle); a link the charge point dropped is
// counted until the driver has seen it end (linkEnding); the publisher's round
// is counted too (viewCaughtUp), as are a broker link still connecting
// (brokerConnecting) and a write of the state file still pending
// (writePending). With the charge point not connected the same counts hold for
// the parties still present. Each count moves on an event, never on elapsed
// time: success never depends on a time having passed. The yield only gives the
// goroutines that must move the counts a turn, and the short sleep after many
// yields only avoids spinning; the deadline is a failure report, never a
// success, and the report names every count that was not quiet
// (PER-MAINTAINER-001.C2).
func (r *relRig) settle() {
	for polls, end := 0, time.Now().Add(30*time.Second); time.Now().Before(end); polls++ {
		if r.quiet() {
			return
		}
		if polls < 200 {
			runtime.Gosched()
		} else {
			time.Sleep(50 * time.Microsecond)
		}
	}
	sent, recv := r.cp.Frames()
	r.t.Errorf("the rig never settled (sent %d, received %d): %s", sent, recv, strings.Join(r.unquiet(), "; "))
}

// relSubs are the topic filters of the links the artefact made.
type relSubs struct {
	mu    sync.Mutex
	links [][]string
	// owed are the copies still to arrive, by topic and payload: a message the
	// artefact is handed that was not sent through send is none of them.
	owed map[string]int
}

func (s *relSubs) owe(topic string, payload []byte, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.owed == nil {
		s.owed = map[string]int{}
	}
	s.owed[topic+"\x00"+string(payload)] += n
}

func (s *relSubs) arrive(m broker.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := m.Topic + "\x00" + string(m.Payload)
	if s.owed[k] > 0 {
		s.owed[k]--
	}
}

func (s *relSubs) outstanding() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.owed {
		n += c
	}
	return n
}

func (s *relSubs) add(filters []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.links = append(s.links, append([]string(nil), filters...))
}

// copies is how many copies of a message on topic the artefact is handed: one
// when any link it made takes the topic, none when no filter does. The links
// of an earlier run of the program are closed, so only one is live.
func (s *relSubs) copies(topic string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, fs := range s.links {
		for _, f := range fs {
			if relFilterTakes(f, topic) {
				return 1
			}
		}
	}
	return 0
}

// relFilterTakes reports whether an MQTT topic filter takes a topic.
func relFilterTakes(filter, topic string) bool {
	f, t := strings.Split(filter, "/"), strings.Split(topic, "/")
	for i, seg := range f {
		if seg == "#" {
			return true
		}
		if i >= len(t) || (seg != "+" && seg != t[i]) {
			return false
		}
	}
	return len(f) == len(t)
}

// send publishes to the broker as a publisher on the site would, counting the
// copies the artefact's links will be handed, so the rig is not quiet until
// each has arrived. A topic no link subscribes to counts none, so it cannot
// leave the rig unquiet (PER-MAINTAINER-001.C2).
//
// Arrival is not the end of a card command: the artefact hands a command to a
// worker that applies and answers it. A helper that sends a command and then
// reads a decision-dependent value must therefore also wait for the command's
// answer; a measurement the handler decides inline needs only the settle.
func (r *relRig) send(topic string, payload []byte) {
	r.subs.owe(topic, payload, r.subs.copies(topic))
	r.b.Publish(r.t, topic, payload, false)
}

// publish sends the simulated site's grid power to the broker, and waits for
// the artefact to have handled it.
func (r *relRig) publish() {
	if r.cut.Load() {
		return // the measurement has no path to the artefact
	}
	tap := r.tap
	now := r.vclk.Now()
	w := r.site.GridW()
	payload := fmt.Sprintf(`{"power": %s, "time": %q}`, strconv.FormatFloat(w/1000, 'g', -1, 64), now.Format(time.RFC3339Nano))
	tap.mu.Lock()
	tap.pubs = append(tap.pubs, relPub{at: now, gridW: w, payload: payload})
	want := len(tap.pubs)
	tap.mu.Unlock()
	// Published once: settle has held the clock until every broker link of
	// the artefact's is connected and subscribed, so the measurement is
	// delivered. Published again, a copy handled after the clock moved on
	// would be a decision the clock overtakes (PER-MAINTAINER-001.C2). The
	// deadline is a failure report, never a success (relHandledReport).
	r.send("site/grid", []byte(payload))
	for polls, end := 0, time.Now().Add(relHandledReport); tap.handledN() < want; polls++ {
		if !time.Now().Before(end) {
			r.t.Fatalf("the artefact never handled the published measurement %s: %s", payload, strings.Join(r.unquiet(), "; "))
		}
		if polls < 200 {
			runtime.Gosched()
		} else {
			time.Sleep(20 * time.Microsecond)
		}
	}
}

// moveClock moves the virtual clock on by step one due timer at a time, the
// system quiet before each next one runs, so a frame a timer sends has reached
// its far end before a later timer in the same step decides on what it should
// have carried (PER-MAINTAINER-001.C2). The clock's own order is unchanged.
func (r *relRig) moveClock(step time.Duration) {
	until := r.vclk.Now().Add(step)
	for {
		at, ok := r.vclk.Next()
		if !ok || at.After(until) {
			r.vclk.Advance(until.Sub(r.vclk.Now()))
			return
		}
		r.vclk.Advance(max(at.Sub(r.vclk.Now()), 0))
		r.settle()
	}
}

// advance moves virtual time on by d, in steps; at each the simulated site
// publishes its measurement when it is due, the charge point settles and the
// site's own record is sampled. It first lets the frames the artefact has in
// flight reach the charge point, so a command is held at the instant it was
// given and a response time runs from that instant exactly
// (REQ-COMMISSIONING-CHECK-001.C1, JRN-CONFIGURE-SITE-001.C8).
func (r *relRig) advance(d time.Duration) {
	r.settle()
	for done := time.Duration(0); done < d; {
		step := min(r.step, d-done)
		done += step
		if r.dial && !r.cp.Connected() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			err := r.cp.Connect(ctx)
			cancel()
			if err == nil {
				// The site's meter reads the charger's draw from the moment it
				// connects.
				r.settle()
				r.last = time.Time{}
			}
		}
		r.moveClock(step)
		if r.pubOn && !r.vclk.Now().Before(r.last.Add(r.every)) {
			r.last = r.vclk.Now()
			r.publish()
		}
		r.settle()
		now := r.vclk.Now()
		r.sample = append(r.sample, relSample{at: now, drawW: r.cp.DrawW(now), gridW: r.site.GridW(),
			surplusW: r.solar(now) - r.house(now), heaterW: r.heaterDrawW(now), limitA: r.cp.LimitA(), status: r.cp.Status(), energyWh: r.cp.EnergyWh()})
	}
}

// heaterDrawW is the draw of the rig's simulated profile device, none where it
// has no such device.
func (r *relRig) heaterDrawW(now time.Time) float64 {
	if r.bridge == nil {
		return 0
	}
	var w float64
	for _, n := range r.bridge.fleet.Names() {
		w += r.bridge.fleet.Device(n).DrawW(now)
	}
	return w
}

// control runs the control mode on the file until script returns.
func (r *relRig) control(script func()) (int, string, *relTap) {
	r.t.Helper()
	r.tap = &relTap{clk: r.vclk}
	tap := r.tap
	stopped = script
	if r.bridge != nil {
		stopped = func() {
			r.bridge.up(r)
			script()
			r.bridge.on.Store(false)
		}
	}
	var out bytes.Buffer
	errOut := &safeBuf{}
	var logs io.Writer = errOut
	if said := r.said; said != nil {
		logs = io.MultiWriter(errOut, writerFunc(func(p []byte) (int, error) {
			said(string(p))
			return len(p), nil
		}))
	}
	code := run([]string{"run", r.path}, &out, logs)
	r.linkEnded()
	return code, errOut.String(), tap
}

// commission runs the commission command as a client of the system, which
// control starts for it and stops after, and gives its exit code and all it
// printed (DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM). The system keeps
// the result in the state file as it stops.
func (r *relRig) commission() (int, string) {
	r.t.Helper()
	var out, errOut safeBuf
	var code int
	runCode, log, _ := r.control(func() { code = run([]string{"commission", r.path}, &out, &errOut) })
	if runCode != exitOK {
		r.t.Fatalf("the system exited %d while it commissioned:\n%s", runCode, log)
	}
	// The system's next start is a moment after it stopped, so no tick of a
	// later run shares an instant with the last of this one.
	r.vclk.Advance(time.Second)
	return code, out.String() + errOut.String()
}

// linkEnded waits, in real time, until the charge point has seen the end of the
// link the artefact closed on stopping, so the next step of the rig finds it
// down at once and dials, however the two ends were scheduled
// (PER-MAINTAINER-001.C2). It looks only for the event, never for a time to have
// passed.
func (r *relRig) linkEnded() {
	for end := time.Now().Add(30 * time.Second); r.cp.Connected(); {
		if !time.Now().Before(end) {
			r.t.Errorf("the charge point never saw the link end when the artefact stopped")
			return
		}
		runtime.Gosched()
	}
}

// replayed is one decision the core and the gate took again, offline, on the
// inputs the artefact recorded.
type replayed struct {
	at     time.Time
	rep    load.Report
	grid   site.Reading
	issued core.Decision
	sent   load.Passed
	shadow load.Passed
}

// relStep is the decision step the replay runs: the independent safety check,
// keeping each decision for the replay's account of it.
type relStep struct {
	*safetycheck.Check
	last core.Decision
	kept func(core.Command) core.Command
}

func (s *relStep) Passed(cfg core.Config, in core.Inputs, now time.Time, cmd core.Command, resume bool) {
	if s.kept != nil {
		cmd = s.kept(cmd)
	}
	s.Check.Passed(cfg, in, now, cmd, resume)
}

func (s *relStep) Decide(cfg core.Config, in core.Inputs, prev core.State, now time.Time) (core.Decision, core.State) {
	d, st := s.Check.Decide(cfg, in, prev, now)
	s.last = d
	return d, st
}

// replay takes every decision of one run again over the recorded inputs: the
// site's messages as the intake saw them, each load report as the driver gave
// it, through the decision core and the one gate, the independent safety check
// judging each command. It gives each decision with the command the load
// received and the one the replay passed.
func (r *relRig) replay(inst *config.Installation, ev []relEvent, sec commission.Section) []replayed {
	r.t.Helper()
	if len(ev) == 0 {
		return nil
	}
	clk := simsite.NewVirtual(ev[0].at)
	src := sitelink.New(inst, clk)
	m := loadtest.New(load.Report{})
	names := map[string]load.Driver{}
	for _, l := range inst.Loads() {
		names[l.Name] = m
	}
	paths, err := load.New(inst, clk, src, names)
	if err != nil {
		r.t.Fatal(err)
	}
	var checkTB testing.TB = r.t
	if r.checkTB != nil {
		checkTB = r.checkTB
	}
	step := &relStep{Check: safetycheck.New(checkTB), kept: r.kept}
	step.Gated()
	lp := loop.New(loop.Options{Clock: clk, Loads: paths.Control, Log: io.Discard, Passes: commission.NewCoverage(inst, sec),
		ConfigFile: r.path, Steps: func(string) loop.Step { return step }})
	defer lp.Stop()
	var out []replayed
	var rep relEvent
	for _, e := range ev {
		if d := e.at.Sub(clk.Now()); d > 0 {
			clk.Skip(d)
		}
		switch e.kind {
		case "msg":
			src.Receive(e.msg)
		case "report":
			rep = e
			m.Set(func(r *load.Report) { *r = e.rep })
		case "send":
			if !rep.at.Equal(e.at) {
				r.t.Fatalf("a command at %s was sent on a decision read at %s", e.at, rep.at)
			}
			before := m.SentCount()
			lp.Measured()
			sent := m.SentSince(before)
			if len(sent) != 1 {
				r.t.Fatalf("the replay passed %d commands for the decision at %s, want 1", len(sent), e.at)
			}
			out = append(out, replayed{at: e.at, rep: rep.rep, grid: src.Grid(), issued: step.last,
				sent: e.p, shadow: sent[0]})
		}
	}
	return out
}

// relSeg is one stretch of the scripted day: the solar generation the
// simulated site has through it, and what the script does as it begins.
type relSeg struct {
	d     time.Duration
	solar float64
	do    func(r *relRig)
	mark  string
	// step, where set, is the time step the rig moves in through the stretch;
	// the day's own step resumes after it.
	step time.Duration
	// until, where set, makes the stretch last until that instant, whatever
	// d says.
	until time.Time
}

// relDay is one scripted day: the first run of the control mode, the restart
// of the artefact and the second run, each a list of stretches.
type relDay struct {
	tuning string
	// start is the instant the rig's clock starts at; zero is the default
	// December morning.
	start               time.Time
	preCommission, step time.Duration
	run1, run2          []relSeg
	// opts extend the rig's site for the day, and onRig, where set, is given
	// the rig before the day is played, so a test can read the broker's side
	// of it as it goes.
	opts  []relOpt
	onRig func(*relRig)
}

func linkDown(down bool) func(*relRig) {
	return func(r *relRig) {
		r.dial = !down
		if down {
			r.cp.DropLink()
			// the artefact has seen the link go before time moves on
			r.settle()
		}
	}
}

func publishing(on bool) func(*relRig) { return func(r *relRig) { r.pubOn = on } }

// play runs the stretches in order on the rig's clock.
func (r *relRig) play(segs []relSeg) {
	for _, s := range segs {
		r.solar = func(time.Time) float64 { return s.solar }
		if s.mark != "" {
			r.marks[s.mark] = r.vclk.Now()
		}
		if s.do != nil {
			s.do(r)
		}
		if !s.until.IsZero() {
			s.d = s.until.Sub(r.vclk.Now())
		}
		if s.step > 0 {
			was, wasEvery := r.step, r.every
			r.step, r.every = s.step, s.step
			r.advance(s.d)
			r.step, r.every = was, wasEvery
			continue
		}
		r.advance(s.d)
	}
}

// The scripted day: the surplus rises in steps, a cloud passes, the charger's
// link drops, the site's measurements stop for a while, the artefact restarts,
// and the surplus falls away. The full day uses the built-in tuning; the
// shortened day, in the fast suite, shortens the times the core waits and walks
// the same stretches.
func fullDay() relDay {
	return relDay{preCommission: 4 * time.Minute, run1: []relSeg{
		{d: time.Minute, solar: 0},
		{d: 4 * time.Minute, solar: 2000},
		{d: 5 * time.Minute, solar: 4000},
		{d: 6 * time.Minute, solar: 6500},
		{d: time.Minute, solar: 1000, mark: "cloud"}, // a passing cloud
		{d: 3 * time.Minute, solar: 6500},
		{d: 30 * time.Second, solar: 6500, do: linkDown(true), mark: "drop"},
		{d: 8 * time.Minute, solar: 6500, do: linkDown(false), mark: "relink"},
		{d: 90 * time.Second, solar: 6500, do: publishing(false), mark: "gap"},
		{d: 8 * time.Minute, solar: 6500, do: publishing(true), mark: "gapEnds"},
	}, run2: []relSeg{
		{d: 10 * time.Minute, solar: 6500},
		{d: 12 * time.Minute, solar: 0, mark: "fall"},
	}}
}

func shortDay() relDay {
	return relDay{
		preCommission: 40 * time.Second,
		tuning:        "start_time: 20s\nevidence_per_a: 500ms\nevidence_min: 4s\nevidence_full: 20s\nmin_off_hold: 30s\nfloor_hold_time: 1m\nsmooth_window: 10s\nmax_gap: 20s",
		run1: []relSeg{
			{d: 10 * time.Second, solar: 0},
			{d: 30 * time.Second, solar: 2000},
			{d: 30 * time.Second, solar: 4000},
			{d: 110 * time.Second, solar: 6500},
			{d: 20 * time.Second, solar: 1000, mark: "cloud"}, // a passing cloud
			{d: 40 * time.Second, solar: 6500},
			{d: 20 * time.Second, solar: 6500, do: linkDown(true), mark: "drop"},
			{d: 70 * time.Second, solar: 6500, do: linkDown(false), mark: "relink"},
			{d: 60 * time.Second, solar: 6500, do: publishing(false), mark: "gap"},
			{d: 70 * time.Second, solar: 6500, do: publishing(true), mark: "gapEnds"},
		}, run2: []relSeg{
			{d: 40 * time.Second, solar: 6500},
			{d: 110 * time.Second, solar: 0, mark: "fall"},
		}}
}

const (
	relFloorW = 6 * 230.0
	relMaxW   = 32 * 230.0
)

type playedDay struct {
	r                      *relRig
	inst                   *config.Installation
	sec                    commission.Section
	tap1, tap2             *relTap
	samples                []relSample
	tuning                 config.Tuning
	limitsBefore, dayStart int
	// mid and end are the energy ledger in the state file after the first
	// run and after the second.
	mid, end core.Ledger
	// start is the energy ledger in the state file when the first run
	// begins: what the earlier runs left, zero where they left none.
	start core.Ledger
}

// playReleaseDay plays one scripted day through the artefact: the uncommissioned
// run, the commissioning check, the first run, the restart and the second run.
func playReleaseDay(t *testing.T, day relDay) *playedDay {
	t.Helper()
	r := newRelRig(t, day.tuning, day.start, day.opts...)
	if day.onRig != nil {
		day.onRig(r)
	}
	r.pubOn = true

	// (a) Before any pass the control mode neither starts nor raises the load,
	// whatever surplus the site offers.
	r.step = 2 * time.Second
	if day.step > 0 {
		r.step = day.step
	}
	r.solar = func(time.Time) float64 { return 6500 }
	phaseA := len(r.sample)
	code, logA, tapA := r.control(func() { r.advance(day.preCommission) })
	if code != exitOK {
		t.Fatalf("the control mode exited %d before commissioning:\n%s", code, logA)
	}
	if !strings.Contains(logA, "uncommissioned") {
		t.Errorf("the control mode did not report the uncommissioned load:\n%s", logA)
	}
	sends := 0
	for _, e := range tapA.events() {
		if e.kind == "send" {
			sends++
			if e.p.Command().W > relFloorW {
				t.Errorf("before a pass the load was sent %+v", e.p.Command())
			}
		}
	}
	for _, s := range r.sample[phaseA:] {
		if s.drawW > relFloorW+1 {
			t.Errorf("before a pass the simulated charger drew %v W at %s", s.drawW, s.at)
		}
	}
	if sends == 0 {
		t.Error("the control loop never decided before the pass")
	}

	// The commissioning check passes against the same charger and site, over
	// the same links, in virtual time, and keeps its pass in the state file.
	r.solar = func(time.Time) float64 { return 9000 }
	r.step = time.Second
	code, commOut := r.commission()
	if code != exitOK || !strings.Contains(commOut, "load charger: commissioning check PASSED") ||
		!strings.Contains(commOut, "fail-safe: engaged") {
		t.Fatalf("the commissioning check did not pass: exit %d\n%s", code, commOut)
	}
	inst, c := read(r.path, io.Discard, io.Discard)
	if inst == nil {
		t.Fatalf("the file is refused: %d", c)
	}
	sec, _, err := commission.Read(r.dir)
	if err != nil || !sec.Loads["charger"].Passed || sec.Loads["charger"].Identity == "" {
		t.Fatalf("the pass was not kept: %+v, %v", sec, err)
	}

	// (b) to (e): one scripted day, with the artefact restarted in the middle.
	r.step = 2 * time.Second
	if day.step > 0 {
		r.step = day.step
	}
	dayStart, limitsBefore := len(r.sample), len(r.cp.LimitsSeen())
	start := readLedgerIfAny(r.dir)
	code1, log1, tap1 := r.control(func() { r.play(day.run1) })
	if code1 != exitOK {
		t.Fatalf("the first run exited %d:\n%s", code1, log1)
	}
	r.marks["restart"] = r.vclk.Now()
	mid := readLedger(t, r.dir)
	r.dial, r.pubOn = false, false
	r.advance(20 * time.Second) // the artefact is down: nothing is commanded
	r.dial, r.pubOn = true, true
	code2, log2, tap2 := r.control(func() { r.play(day.run2) })
	if code2 != exitOK {
		t.Fatalf("the second run exited %d:\n%s", code2, log2)
	}
	for _, bad := range []string{"has not been commissioned", "did not pass", "has no commissioning pass"} {
		if strings.Contains(log1+log2, bad) {
			t.Errorf("the commissioned charger was reported %q:\n%s%s", bad, log1, log2)
		}
	}
	samples := r.sample[dayStart:]
	return &playedDay{start: start, mid: mid, end: readLedger(t, r.dir), r: r, inst: inst, sec: sec, tap1: tap1, tap2: tap2, samples: samples, tuning: inst.Tuning(), limitsBefore: limitsBefore, dayStart: dayStart}

}

// DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY, DEC-SIMULATORS-SPEAK-DEVICE-INTERFACE, DEC-ONE-SIMULATED-SITE, OBL-SAFETY-001.C4: runReleaseDay is the one black-box test: the artefact, started through the
// entry point its binary runs, on an installation configuration read from a
// file, accepts the simulated charge point over a real OCPP-J 1.6 WebSocket,
// reads the simulated site's measurements over a real MQTT connection to the
// test-only broker, passes its commissioning check and controls the charger
// through the scripted day in virtual time. Every decision is then taken again
// offline from what was recorded at the site-measurement intake and the load
// interface, through the core, the gate and the independent safety check.
func runReleaseDay(t *testing.T, day relDay) {
	t.Helper()
	p := playReleaseDay(t, day)
	r, inst, sec, tap1, tap2, samples, tuning, limitsBefore := p.r, p.inst, p.sec, p.tap1, p.tap2, p.samples, p.tuning, p.limitsBefore
	var all []replayed
	for i, tap := range []*relTap{tap1, tap2} {
		got := r.replay(inst, tap.events(), sec)
		if len(got) == 0 {
			t.Fatalf("run %d took no decision", i+1)
		}
		r.checkInputs(tap, got, samples)
		all = append(all, got...)
	}

	// (b) every command the charger received equals the core's decision, after
	// the gate, on the same inputs, and was delivered within the decision bound.
	for _, d := range all {
		if d.sent.Command() != d.shadow.Command() || d.sent.Issued() != d.shadow.Issued() || d.sent.Reason() != d.shadow.Reason() ||
			d.sent.Level() != d.shadow.Level() || d.sent.Binding() != d.shadow.Binding() {
			t.Errorf("at %s the load received %+v (issued %+v, %q, level %v); the core and gate decide %+v (issued %+v, %q, level %v)", d.at,
				d.sent.Command(), d.sent.Issued(), d.sent.Reason(), d.sent.Level(),
				d.shadow.Command(), d.shadow.Issued(), d.shadow.Reason(), d.shadow.Level())
		}
		if d.sent.Deadline().Sub(d.at) != tuning.DecisionBound {
			t.Errorf("the command at %s has deadline %s, want the decision bound %s after it", d.at, d.sent.Deadline(), tuning.DecisionBound)
		}
	}
	for i, tap := range []*relTap{tap1, tap2} {
		var readAt time.Time
		for _, e := range tap.events() {
			switch e.kind {
			case "report":
				readAt = e.at
			case "send":
				if e.at.Sub(readAt) > tuning.DecisionBound || e.at.After(e.p.Deadline()) {
					t.Errorf("run %d: a command read at %s was delivered at %s, past the decision bound %s", i+1, readAt, e.at, tuning.DecisionBound)
				}
			}
		}
	}
	// every limit the charger received is one the gate passed
	passedLevels := map[float64]bool{0: true}
	for _, d := range all {
		passedLevels[d.sent.Level()] = true
	}
	for _, a := range r.cp.LimitsSeen()[limitsBefore:] {
		if !passedLevels[a] {
			t.Errorf("the charger received a limit of %v A, which the gate never passed (passed: %v)", a, passedLevels)
			break
		}
	}

	// The commands show the load started, raised, held, cut and stopped.
	var start, raise, hold, cut, stop int
	var lastW float64
	for i, d := range all {
		w := d.sent.Command().W
		switch {
		case i == 0:
		case w == lastW && w > relFloorW:
			hold++
		case w > lastW && lastW <= relFloorW && w > relFloorW:
			start++
		case w > lastW:
			raise++
		case w == 0 && lastW > 0:
			stop++
		case w < lastW:
			cut++
		}
		lastW = w
	}
	t.Logf("commands: start %d raise %d hold %d cut %d stop %d", start, raise, hold, cut, stop)
	if start == 0 || raise == 0 || hold == 0 || cut == 0 || stop == 0 {
		t.Errorf("the day did not show the load started, raised, held, cut and stopped: start %d raise %d hold %d cut %d stop %d", start, raise, hold, cut, stop)
	}
	r.checkFollows(t, samples)
	if testing.Verbose() {
		prev := -1.0
		for _, d := range all {
			if w := d.sent.Command().W; w != prev || d.sent.Reason() != "" {
				t.Logf("%s send %v W (issued %v) reason %q binding %q failsafe %v err %v", d.at.Format("15:04:05"), w, d.sent.Issued().W, d.sent.Reason(), d.sent.Binding(), d.rep.FailSafeConfirmed(), nil)
				prev = w
			}
		}
		for i, s := range samples {
			if i%15 == 0 {
				t.Logf("%s solar-house %v draw %v grid %v limit %v", s.at.Format("15:04:05"), s.surplusW, s.drawW, s.gridW, s.limitA)
			}
		}
	}

	// (c) site import stays within the configured limit except as the core's
	// own import rule allows: for the configured import time, then one cut each
	// cap interval.
	limit := float64(inst.Site().ImportLimitW)
	allow := inst.Site().ImportLimitTime + tuning.CapInterval + 3*tuning.DecisionBound
	var over time.Time
	for _, s := range samples {
		if s.gridW <= limit {
			over = time.Time{}
			continue
		}
		if over.IsZero() {
			over = s.at
		}
		if s.at.Sub(over) > allow {
			t.Errorf("site import stayed above its limit of %v W from %s to %s (%v W), longer than the %s the core allows", limit, over, s.at, s.gridW, allow)
			break
		}
	}
	for _, d := range all {
		if d.sent.Command().W > relMaxW {
			t.Errorf("a command of %v W is above the load's hard limit", d.sent.Command().W)
		}
	}

	// (d) a dropped link, a gap in the site's measurements and a restart each
	// leave the load at no more than its floor until it may be raised again.
	fresh := inst.Site().Grid.Freshness
	var unconfirmed, stale int
	for _, d := range all {
		w := d.sent.Command().W
		if !d.rep.FailSafeConfirmed() {
			unconfirmed++
			if w > relFloorW {
				t.Errorf("at %s the load was sent %v W with its fail-safe unconfirmed", d.at, w)
			}
		}
		if !d.grid.Received.IsZero() && d.at.Sub(d.grid.Received) >= fresh {
			stale++
			if w > relFloorW {
				t.Errorf("at %s the load was sent %v W on a site reading %s old", d.at, w, d.at.Sub(d.grid.Received))
			}
		}
	}
	if stale == 0 {
		t.Error("the gap in the site's measurements was never seen by a decision")
	}
	if unconfirmed == 0 {
		t.Error("no decision was taken with the fail-safe unconfirmed")
	}
	firstAbove := func(from, to time.Time) time.Time {
		for _, d := range all {
			if !d.at.Before(from) && d.at.Before(to) && d.sent.Command().W > relFloorW {
				return d.at
			}
		}
		return time.Time{}
	}
	// the link dropped: nothing above the floor until it is back (a decision at the very instant of the drop was taken before it)
	if at := firstAbove(r.marks["drop"].Add(time.Nanosecond), r.marks["relink"]); !at.IsZero() {
		t.Errorf("the load was sent more than its floor at %s, while its link was down from %s to %s", at, r.marks["drop"], r.marks["relink"])
	}
	// the measurement gap: nothing above the floor from the moment the last
	// reading before the gap is no longer fresh until the first decision on a
	// reading received after the gap ended (a decision in the freshness window
	// after the gap began still rests on a fresh reading)
	gapEnd := r.vclk.Now().Add(time.Hour)
	for _, d := range all {
		if !d.at.Before(r.marks["gapEnds"]) && !d.grid.Received.IsZero() && !d.grid.Received.Before(r.marks["gapEnds"]) {
			gapEnd = d.at
			break
		}
	}
	if at := firstAbove(r.marks["gap"].Add(fresh), gapEnd); !at.IsZero() {
		t.Errorf("the load was sent more than its floor at %s, during the measurement gap from %s until the first fresh reading at %s", at, r.marks["gap"], gapEnd)
	}
	// the restart carries nothing across but the pass: the first command is at
	// the floor, and a raise waits for fresh evidence
	restart := r.marks["restart"]
	var firstRun2 time.Time
	for _, d := range all {
		if !d.at.Before(restart) {
			firstRun2 = d.at
			if d.sent.Command().W > relFloorW {
				t.Errorf("the first command after the restart was %v W", d.sent.Command().W)
			}
			break
		}
	}
	if at := firstAbove(restart, r.vclk.Now().Add(time.Hour)); !at.IsZero() && at.Sub(firstRun2) < tuning.EvidenceMin {
		t.Errorf("the load was raised %s after the restart, with no evidence gathered", at.Sub(firstRun2))
	}
	if at := firstAbove(restart, r.vclk.Now().Add(time.Hour)); at.IsZero() {
		t.Error("after the restart the load was never raised again: the kept pass did not survive it")
	}
	if after, err := state.Read(r.dir); err != nil || len(after.Sections) != 2 || after.Sections[commission.SectionName] == nil || after.Sections[loop.EnergySection] == nil {
		t.Errorf("the state file holds more than the commissioning pass and the energy totals: %v, %v", len(after.Sections), err)
	}

	// (e) every decision carries its reason.
	known := map[core.Binding]bool{}
	for _, b := range core.Bindings() {
		known[b] = true
	}
	for _, d := range all {
		if !known[d.issued.Binding] || d.sent.Binding() != d.issued.Binding {
			t.Errorf("the decision at %s carries the reason %q (passed with %q)", d.at, d.issued.Binding, d.sent.Binding())
		}
	}
}

// checkInputs shows each input the artefact decided on equals its source at
// that instant: the site's readings what the simulated site published, the
// load's reports what the simulated charger reported.
func (r *relRig) checkInputs(tap *relTap, got []replayed, samples []relSample) {
	r.t.Helper()
	var seen []relEvent
	for _, e := range tap.events() {
		if e.kind != "msg" {
			continue
		}
		if n := len(seen); n > 0 && string(seen[n-1].msg.Payload) == string(e.msg.Payload) {
			continue // a redelivery
		}
		seen = append(seen, e)
	}
	tap.mu.Lock()
	pubs := append([]relPub(nil), tap.pubs...)
	tap.mu.Unlock()
	if len(seen) != len(pubs) {
		r.t.Fatalf("%d site measurements reached the intake, the site published %d", len(seen), len(pubs))
	}
	byAt := map[time.Time]relPub{}
	for i, e := range seen {
		if string(e.msg.Payload) != pubs[i].payload || !e.at.Equal(pubs[i].at) || e.msg.Replayed {
			r.t.Errorf("measurement %d reached the intake as %q at %s, published as %q at %s", i, e.msg.Payload, e.at, pubs[i].payload, pubs[i].at)
		}
		byAt[pubs[i].at] = pubs[i]
	}
	for _, d := range got {
		if d.grid.Received.IsZero() {
			continue // before the first measurement
		}
		p, ok := byAt[d.grid.Received]
		if !ok {
			r.t.Errorf("the decision at %s used a reading received at %s, which the site never published", d.at, d.grid.Received)
			continue
		}
		if math.Abs(d.grid.Value-p.gridW) > 1e-6 || !d.grid.SourceTime.Equal(p.at) {
			r.t.Errorf("the decision at %s used grid power %v W from %s, the site published %v W from %s", d.at, d.grid.Value, d.grid.SourceTime, p.gridW, p.at)
		}
	}
	// The driver stamps a reading with when it received it, not with when the
	// charger made it, and the frame crosses a real link while the clock is
	// virtual. So each report is matched to a set of meter values the simulated
	// charger itself recorded sending, in the interval before it was received:
	// draw and energy must be those of one such set, and a report that matches
	// none is a failure, not a skip. The state must be one the charger's record
	// held in the half minute before the decision (a status change crosses the
	// same real link).
	const lag = 10 * time.Second
	sent := r.cp.Metered()
	nearest := func(t time.Time) int {
		best, bestD := -1, time.Duration(1<<62)
		for i, s := range samples {
			d := s.at.Sub(t)
			if d < 0 {
				d = -d
			}
			if d < bestD {
				best, bestD = i, d
			}
		}
		if bestD > time.Second {
			return -1
		}
		return best
	}
	identity, confirmed := "", false
	var drawJudged, drawLive, energyGrew, charging int
	for _, d := range got {
		confirmed = confirmed || d.rep.FailSafeConfirmed()
		if d.rep.Identity != "" {
			if identity != "" && identity != d.rep.Identity {
				r.t.Errorf("the charger's identity changed from %q to %q", identity, d.rep.Identity)
			}
			identity = d.rep.Identity
		}
		if rc := d.rep.Draw.Received; !rc.IsZero() {
			drawJudged++
			ok := false
			for _, m := range sent {
				if m.At.After(rc) || !m.At.After(rc.Add(-lag)) {
					continue
				}
				if math.Abs(d.rep.Draw.Value-m.PowerW) < 1 && math.Abs(d.rep.Energy.Value-m.EnergyWh) <= 1 {
					ok = true
					drawLive += map[bool]int{true: 1}[m.PowerW > 0]
					energyGrew += map[bool]int{true: 1}[m.EnergyWh > 0]
					break
				}
			}
			if !ok {
				r.t.Errorf("at %s the artefact took the charger's draw as %v W and energy as %v Wh (received %s), which the simulated charger sent in no set of meter values in the %s before", d.at, d.rep.Draw.Value, d.rep.Energy.Value, rc, lag)
			}
		}
		if d.rep.LastReport.IsZero() || d.rep.RunState == protect.Unknown || d.at.Sub(d.rep.Link) < lag {
			continue // it does not know its state yet, or the link is fresh and the charger's state is settling on it
		}
		okState, j := false, nearest(d.at)
		if j < 0 {
			r.t.Errorf("at %s the decision is no instant of the simulated charger's record", d.at)
			continue
		}
		for k := j; k >= 0 && samples[k].at.After(d.at.Add(-3*lag)); k-- {
			plugged := slices.Contains([]string{"Preparing", "Charging", "SuspendedEV", "SuspendedEVSE", "Finishing"}, samples[k].status)
			if d.rep.Available == plugged && (d.rep.RunState == protect.Running) == (samples[k].status == "Charging") {
				okState = true
				break
			}
		}
		if !okState {
			r.t.Errorf("at %s the artefact took the charger as available %v, running %v; the simulated charger was %q", d.at, d.rep.Available, d.rep.RunState, samples[j].status)
		}
		if samples[j].status == "Charging" {
			charging++
		}
	}
	if drawJudged == 0 || drawLive == 0 || energyGrew == 0 || charging == 0 {
		r.t.Errorf("the load's reports were not judged across the day: draw %d (of which drawing %d), energy counted in %d, state charging in %d", drawJudged, drawLive, energyGrew, charging)
	}
	if identity == "" {
		r.t.Error("the artefact never read the charger's identity")
	}
	if !confirmed {
		r.t.Error("the charger's fail-safe was never confirmed armed")
	}
}

// checkFollows shows the charger's own draw follows the scripted surplus
// within the core's response bound, judged against the simulated site's
// record, not the artefact's: it draws what the site offers, less the export
// margin, once the surplus has held for the bound, and nothing once there is
// none.
func (r *relRig) checkFollows(t *testing.T, samples []relSample) {
	t.Helper()
	const window = time.Minute
	settled := 0
	cloud := r.marks["cloud"]
	for _, s := range samples {
		if !s.at.Before(cloud.Add(-window)) && s.at.Before(cloud) {
			settled++
			if want := math.Min(relMaxW, s.surplusW-100); math.Abs(s.drawW-want) > 700 {
				t.Errorf("at %s the surplus is %v W and the charger draws %v W, want about %v W", s.at, s.surplusW, s.drawW, want)
			}
		}
		if !s.at.Before(samples[len(samples)-1].at.Add(-window)) {
			settled++
			if s.drawW != 0 {
				t.Errorf("at %s, with no surplus, the charger still drew %v W", s.at, s.drawW)
			}
		}
	}
	if settled == 0 {
		t.Error("no stretch of the day was settled enough to judge")
	}
}

// DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY, REQ-DECISION-TIMING-001.C1: the shortened day, in the fast suite.
func TestReleaseCommissionsAndControlsASimulatedChargerEndToEnd(t *testing.T) {
	runReleaseDay(t, shortDay())
}

// DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY, REQ-DECISION-TIMING-001.C1: the full day on the built-in tuning.
func TestReleaseCommissionsAndControlsASimulatedChargerForAFullDay(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a full scripted day in virtual time over real links; runs in the daily full run and on demand")
	}
	runReleaseDay(t, fullDay())
}

// readLedger is the energy ledger the state file in dir holds.
func readLedger(t *testing.T, dir string) core.Ledger {
	t.Helper()
	f, err := state.Read(dir)
	if err != nil {
		t.Fatalf("the state file cannot be read: %v", err)
	}
	var l core.Ledger
	if ok, err := f.Get(loop.EnergySection, &l); !ok || err != nil {
		t.Fatalf("the state file has no readable energy section: %v %v", ok, err)
	}
	return l
}

// readLedgerIfAny is the energy ledger the state file in dir holds, zero where
// it holds none.
func readLedgerIfAny(dir string) core.Ledger {
	var l core.Ledger
	if f, err := state.Read(dir); err == nil {
		_, _ = f.Get(loop.EnergySection, &l)
	}
	return l
}

// writerFunc is a writer that is a function.
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
