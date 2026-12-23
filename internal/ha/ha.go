// Package ha publishes the system's site and loads to the home-automation
// system over the site's message broker, as discovered devices
// (DEC-SYSTEM-OWNS-HOME-AUTOMATION-INTEGRATION): one site device that shows
// the grid reading, the grid figure control decided on, solar generation and
// the surplus, each with whether it is fresh, and one device per load with its
// own availability. The wire is documented in docs/MQTT.md.
//
// Nothing stale is shown as current: each measurement has its own freshness
// topic that its entity's availability lists, judged again on the injected
// clock from the last readings seen, so a stalled loop cannot freeze the view
// as fresh (REQ-HA-SITE-VIEW-001.C1). A retained will marks the system, and so
// every entity, unavailable when the connection ends unclean, and a clean
// stop publishes the same word (REQ-HA-UNAVAILABLE-001.C1).
//
// The publisher never holds up a decision (OBL-SAFETY-001.C11): the control
// loop hands each decision to [Publisher.Observe], which only stores it, and a
// goroutine of the publisher's own works out what is to be shown from the
// newest observation and publishes only what changed, only while connected.
// A backlog never builds: what is published is always the newest state.
package ha

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/loop"
)

// The words of availability and freshness topics.
const (
	Online  = "online"
	Offline = "offline"
)

// Conn is the broker link as the publisher uses it.
type Conn interface {
	// Publish publishes one message, waiting at most wait for the broker.
	Publish(topic string, payload []byte, retain bool, wait time.Duration) error
}

// Options are what a publisher runs on.
type Options struct {
	// Zone is the site's time zone, announced for the card to show and take
	// times in; none announces nothing.
	Zone  *time.Location
	Clock clock.Clock
	Names config.HomeAutomation
	// Interval is how often freshness is judged again with no decision
	// arriving: the decision bound.
	Interval time.Duration
	// Wait is how long one publish waits for the broker before the round is
	// given up and tried again.
	Wait time.Duration
	// Solar is the bounds of the optional solar generation reading, where
	// HasSolar says the site reads one.
	Solar    site.Bounds
	HasSolar bool
	// Log is where the first failure to publish, and its end, are reported.
	Log io.Writer
	// Simulation, where set, says the run has simulated devices: the view
	// states it wherever the household reads it (REQ-LIVE-SIMULATION-001.C7).
	Simulation *Simulation
	// Controls are the household-set states of simulated devices offered as
	// controls, each with its own command topic
	// (REQ-LIVE-SIMULATION-001.C3).
	Controls []Control
	// Requests, where set, gives each load's device the plain controls for
	// the commonest one-off requests and the latest request's answer.
	Requests RequestPanel
	// Policy, where set, gives the site device the standing policy in force as
	// one retained document.
	Policy PolicyPanel
}

// PolicyPanel is what the publisher shows of the standing policy: the policy
// in force as the one document it is changed with, and where it came from.
type PolicyPanel interface {
	Policy() (doc, source string)
}

// Simulation says a run has simulated devices, and whether its site
// measurements are the real site's (Live) or scripted.
type Simulation struct{ Live bool }

// Mode is the words the view states the run's simulation in.
func (s Simulation) Mode() string {
	if s.Live {
		return "simulated devices on real site measurements"
	}
	return "simulated devices on scripted site measurements"
}

// ControlKind is the kind of control a household sees.
type ControlKind int

const (
	// Switch is an on/off control; its payloads are ON and OFF.
	Switch ControlKind = iota
	// Number is a bounded number.
	Number
)

// Control is one household-set state of a simulated load, offered to the
// home-automation system as a control on the load's device. A command is
// acted on only if it was published while the system runs (a retained or
// replayed one never is) and only within bounds; Set and Get only hand off and
// return (OBL-SAFETY-001.C11).
type Control struct {
	Load, Key, Name string
	Kind            ControlKind
	// Min and Max bound a Number; a command outside them is ignored.
	Min, Max float64
	// Unit is a Number's unit.
	Unit string
	// SetOn takes a Switch's command, SetNumber a Number's.
	SetOn     func(on bool)
	SetNumber func(v float64)
	// Get is the control's state now, as published, and whether it is known.
	Get func() (string, bool)
}

// Publisher is the home-automation view.
type Publisher struct {
	o        Options
	commands map[string]Control // by command topic

	mu   sync.Mutex
	obs  loop.Observation
	have bool
	full bool // everything is to be published again
	conn Conn
	// alerts reads the loop's alert record, nil until given.
	alerts func() loop.Alerts
	closed bool
	timer  clock.Timer
	// wanted is a round has been asked for and not yet begun; rounding is one
	// under way. Both are under mu.
	wanted, rounding bool

	wake chan struct{}
	stop chan struct{}
	done chan struct{}

	// Owned by the publisher's goroutine.
	sent    map[string]string
	online  bool
	failing bool

	// The command queue: accepted commands wait here for the worker, so a
	// control's Set callback never runs on the receiver's goroutine.
	qmu   sync.Mutex
	queue []queued
	qwake chan struct{}
	qdone chan struct{}
}

// maxQueued bounds the commands waiting for the worker.
const maxQueued = 32

// queued is one accepted command, applied by the worker.
type queued struct {
	topic string
	apply func()
}

// New is a publisher that publishes nothing until it has a connection
// ([Publisher.Attach]) and an observation, and it is running.
func New(o Options) *Publisher {
	if o.Wait <= 0 {
		o.Wait = 5 * time.Second
	}
	cmds := map[string]Control{}
	for _, c := range o.Controls {
		cmds[commandTopic(o.Names.BaseTopic, c)] = c
	}
	p := &Publisher{o: o, commands: cmds, full: true, wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}), sent: map[string]string{}, qwake: make(chan struct{}, 1), qdone: make(chan struct{})}
	go p.run()
	go p.work()
	p.mu.Lock()
	p.arm()
	p.mu.Unlock()
	return p
}

// StatusTopic is the topic the system's availability is published on, which
// is also its will.
func (p *Publisher) StatusTopic() string { return p.o.Names.BaseTopic + "/status" }

// Will is the retained message the broker publishes on the system's behalf
// when its connection ends without a clean disconnect.
func (p *Publisher) Will() *broker.Will {
	return &broker.Will{Topic: p.StatusTopic(), Payload: []byte(Offline), Retain: true}
}

// BirthTopic is the topic the home-automation system announces itself on.
func (p *Publisher) BirthTopic() string { return p.o.Names.DiscoveryPrefix + "/status" }

// commandTopic is the topic a control takes its commands on.
func commandTopic(base string, c Control) string {
	return base + "/load/" + Slug(c.Load) + "/" + c.Key + "/set"
}

// Topics are the broker topics the publisher listens on: the home-automation
// system's birth message and each control's command topic.
func (p *Publisher) Topics() []string {
	ts := []string{p.BirthTopic()}
	for t := range p.commands {
		ts = append(ts, t)
	}
	sort.Strings(ts[1:])
	return ts
}

// Handles reports whether the publisher takes messages on the topic.
func (p *Publisher) Handles(topic string) bool {
	_, ok := p.commands[topic]
	return ok || topic == p.BirthTopic()
}

// Attach gives the publisher its connection.
func (p *Publisher) Attach(c Conn) {
	p.mu.Lock()
	p.conn = c
	p.mu.Unlock()
	p.signal()
}

// Connected is told a connection to the broker was established: everything is
// published again. It only hands off and returns.
func (p *Publisher) Connected() {
	p.mu.Lock()
	p.full = true
	p.mu.Unlock()
	p.signal()
}

// Receive takes a message from the broker's intake. Only a birth message the
// home-automation system announces while the system runs is acted on: it
// announces everything again. A retained one, which the connection brings
// every time, needs nothing, as the connection's own announcement covers it.
// A control's command is checked here and handed to the worker. It only hands
// off and returns.
func (p *Publisher) Receive(m broker.Message) {
	// A retained or redelivered message was published before this run, so it is
	// never acted on (OBL-SAFETY-001.C14).
	if m.Replayed {
		return
	}
	if c, ok := p.commands[m.Topic]; ok {
		p.command(m.Topic, c, strings.TrimSpace(string(m.Payload)))
		return
	}
	if m.Topic != p.BirthTopic() || strings.TrimSpace(string(m.Payload)) != Online {
		return
	}
	p.Connected()
}

// command hands one control's command to the worker when its payload is a
// value within the control's bounds, and returns at once, so a slow control or
// storage never stalls the broker's intake, which carries the real
// measurements (OBL-SAFETY-001.C11). When the queue is full the oldest command
// for the same control and key is dropped (the last value wins), or the oldest
// of all when there is none; the receiver is never blocked.
func (p *Publisher) command(topic string, c Control, payload string) {
	var apply func()
	switch c.Kind {
	case Switch:
		if c.SetOn == nil || payload != "ON" && payload != "OFF" {
			return
		}
		on := payload == "ON"
		apply = func() { c.SetOn(on) }
	case Number:
		v, err := strconv.ParseFloat(payload, 64)
		if c.SetNumber == nil || err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < c.Min || v > c.Max {
			return
		}
		apply = func() { c.SetNumber(v) }
	default:
		return
	}
	p.qmu.Lock()
	if len(p.queue) >= maxQueued {
		drop := 0
		for i, q := range p.queue {
			if q.topic == topic {
				drop = i
				break
			}
		}
		p.queue = append(p.queue[:drop], p.queue[drop+1:]...)
	}
	p.queue = append(p.queue, queued{topic: topic, apply: apply})
	p.qmu.Unlock()
	select {
	case p.qwake <- struct{}{}:
	default:
	}
}

// work runs the queued commands one at a time, in the order they arrived, and
// has the view published again after each.
func (p *Publisher) work() {
	defer close(p.qdone)
	for {
		p.qmu.Lock()
		var q queued
		have := len(p.queue) > 0
		if have {
			q = p.queue[0]
			p.queue = p.queue[1:]
		}
		p.qmu.Unlock()
		if !have {
			select {
			case <-p.qwake:
				continue
			case <-p.stop:
				return
			}
		}
		select {
		case <-p.stop:
			return
		default:
		}
		q.apply()
		p.signal()
	}
}

// RoundPending reports whether a round of publishing has been asked for and
// not finished: the newest observation may not be on the broker yet. It is a
// count-only view for a test that moves a virtual clock and must hold it until
// the view has caught up with a decision (PER-MAINTAINER-001.C2); it changes
// nothing the publisher does.
func (p *Publisher) RoundPending() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.closed && (p.wanted || p.rounding)
}

// Observe is handed each decision. It stores the newest and returns at once.
func (p *Publisher) Observe(o loop.Observation) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.obs, p.have = o, true
	p.mu.Unlock()
	p.signal()
}

// Close stops publishing and says the system is offline, waiting at most the
// configured time for the broker, since a clean disconnect does not fire the
// will.
func (p *Publisher) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	if p.timer != nil {
		p.timer.Stop()
	}
	conn := p.conn
	p.mu.Unlock()
	close(p.stop)
	<-p.done
	// The worker stops after the command it is applying; a stuck control
	// cannot hold shutdown for longer than the publish wait.
	expired := make(chan struct{})
	t := p.o.Clock.AfterFunc(p.o.Wait, func() { close(expired) })
	select {
	case <-p.qdone:
	case <-expired:
	}
	t.Stop()
	if conn != nil {
		_ = conn.Publish(p.StatusTopic(), []byte(Offline), true, p.o.Wait)
	}
}

func (p *Publisher) signal() {
	p.mu.Lock()
	p.wanted = true
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// arm sets the timer that judges freshness again. The caller holds mu.
func (p *Publisher) arm() {
	if p.o.Interval <= 0 {
		return
	}
	p.timer = p.o.Clock.AfterFunc(p.o.Interval, func() {
		p.mu.Lock()
		if !p.closed {
			p.arm()
		}
		p.mu.Unlock()
		p.signal()
	})
}

func (p *Publisher) run() {
	defer close(p.done)
	for {
		select {
		case <-p.wake:
		case <-p.stop:
			return
		}
		p.mu.Lock()
		p.wanted, p.rounding = false, true
		p.mu.Unlock()
		p.round()
		p.mu.Lock()
		p.rounding = false
		p.mu.Unlock()
	}
}

// msg is one message to publish.
type msg struct{ topic, payload string }

// round publishes what the newest observation shows, at the clock's time,
// that has not been published.
func (p *Publisher) round() {
	p.mu.Lock()
	obs, have, full, conn := p.obs, p.have, p.full, p.conn
	p.full = false
	p.mu.Unlock()
	if !have || conn == nil {
		if full {
			p.mu.Lock()
			p.full = true
			p.mu.Unlock()
		}
		return
	}
	if full {
		p.sent, p.online = map[string]string{}, false
	}
	cfg, state := p.view(obs, p.o.Clock.Now())
	// An entity announced before and not now (a plain control the standing
	// policy no longer allows) is withdrawn: its retained announcement is
	// cleared, as discovery says.
	announced := make(map[string]bool, len(cfg))
	for _, m := range cfg {
		announced[m.topic] = true
	}
	for t := range p.sent {
		if strings.HasSuffix(t, "/config") && !announced[t] {
			if !p.send(conn, t, "", true) {
				return
			}
			delete(p.sent, t)
		}
	}
	for _, m := range append(cfg, state...) {
		if p.sent[m.topic] == m.payload {
			continue
		}
		if !p.send(conn, m.topic, m.payload, true) {
			return
		}
		p.sent[m.topic] = m.payload
	}
	if !p.online {
		if !p.send(conn, p.StatusTopic(), Online, true) {
			return
		}
		p.online = true
	}
	if p.failing {
		p.failing = false
		p.say("publishing to the home-automation system works again")
	}
}

// send publishes one message; a failure ends the round and has everything
// published again at the next.
func (p *Publisher) send(c Conn, topic, payload string, retain bool) bool {
	if err := c.Publish(topic, []byte(payload), retain, p.o.Wait); err != nil {
		p.mu.Lock()
		p.full = true
		p.mu.Unlock()
		if !p.failing {
			p.failing = true
			p.say("cannot publish to the home-automation system: %v. Control goes on, and the view is published again once it can be", err)
		}
		return false
	}
	return true
}

func (p *Publisher) say(format string, a ...any) {
	if p.o.Log != nil {
		_, _ = fmt.Fprintf(p.o.Log, format+"\n", a...)
	}
}

// The site device's entities.
type measure struct{ key, name string }

var siteMeasures = []measure{
	{"real_grid_w", "Grid power"},
	{"control_grid_w", "Grid power used for control"},
	{"solar_w", "Solar generation"},
	{"surplus_w", "Surplus"},
}

// Topic builders.
func (p *Publisher) siteTopic(key string) string  { return p.o.Names.BaseTopic + "/site/" + key }
func (p *Publisher) freshTopic(key string) string { return p.siteTopic(key) + "/freshness" }
func (p *Publisher) loadTopic(slug, leaf string) string {
	return p.o.Names.BaseTopic + "/load/" + slug + "/" + leaf
}

// Slug is a load's name as a topic and an id carry it: lower case letters,
// digits, - and _, anything else an underscore.
func Slug(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "load"
	}
	return b.String()
}

// slugs gives each load its own slug, in the observation's order.
func slugs(ls []loop.LoadView) []string {
	names := make([]string, len(ls))
	for i, l := range ls {
		names[i] = l.Name
	}
	return slugsOf(names)
}

// slugsOf gives each named load its own slug, in the order given.
func slugsOf(names []string) []string {
	used := map[string]bool{}
	out := make([]string, len(names))
	for i, n0 := range names {
		s := Slug(n0)
		for n := 2; used[s]; n++ {
			s = Slug(n0) + "_" + strconv.Itoa(n)
		}
		used[s] = true
		out[i] = s
	}
	return out
}

func watts(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) }

func word(ok bool) string {
	if ok {
		return Online
	}
	return Offline
}

// view is every message the observation shows at now: the discovery
// announcements, then the freshness and availability topics and the values.
func (p *Publisher) view(o loop.Observation, now time.Time) (announce, state []msg) {
	n := p.o.Names
	site1 := n.NodeID
	device := map[string]any{"identifiers": []string{site1}, "name": "Solcharge site", "manufacturer": "solcharge"}
	status := map[string]string{"topic": p.StatusTopic()}
	var vals []msg
	surplus, surplusOK := o.Cfg.Surplus(o.Control, drawsOf(o), now)
	fresh := map[string]bool{
		"real_grid_w":    o.Cfg.Grid.Fresh(o.Real.Grid, now),
		"control_grid_w": o.Cfg.Grid.Fresh(o.Control.Grid, now),
		"solar_w":        p.o.HasSolar && p.o.Solar.Fresh(o.Real.PV, now),
		"surplus_w":      surplusOK,
	}
	value := map[string]float64{"real_grid_w": o.Real.Grid.Value, "control_grid_w": o.Control.Grid.Value, "solar_w": o.Real.PV.Value, "surplus_w": surplus}
	for _, m := range siteMeasures {
		if m.key == "solar_w" && !p.o.HasSolar {
			continue
		}
		announce = append(announce,
			p.config("sensor", site1, m.key, map[string]any{
				"name": m.name, "unique_id": site1 + "_" + m.key, "state_topic": p.siteTopic(m.key),
				"availability": []map[string]string{status, {"topic": p.freshTopic(m.key)}}, "availability_mode": "all",
				"payload_available": Online, "payload_not_available": Offline,
				"unit_of_measurement": "W", "device_class": "power", "state_class": "measurement", "device": device,
			}),
			p.config("binary_sensor", site1, m.key+"_fresh", map[string]any{
				"name": m.name + " fresh", "unique_id": site1 + "_" + m.key + "_fresh", "state_topic": p.freshTopic(m.key),
				"payload_on": Online, "payload_off": Offline, "entity_category": "diagnostic",
				"availability": []map[string]string{status}, "payload_available": Online, "payload_not_available": Offline, "device": device,
			}))
		state = append(state, msg{p.freshTopic(m.key), word(fresh[m.key])})
		if fresh[m.key] {
			vals = append(vals, msg{p.siteTopic(m.key), watts(value[m.key])})
		}
	}
	// The site's time zone, which the card shows and takes times in
	// (OBL-USABILITY-001.C1).
	if p.o.Zone != nil {
		announce = append(announce, p.config("sensor", site1, "time_zone", map[string]any{
			"name": "Time zone", "unique_id": site1 + "_time_zone", "state_topic": p.siteTopic("time_zone"),
			"availability": []map[string]string{status}, "payload_available": Online, "payload_not_available": Offline,
			"entity_category": "diagnostic", "device": device,
		}))
		state = append(state, msg{p.siteTopic("time_zone"), p.o.Zone.String()})
	}
	if sim := p.o.Simulation; sim != nil {
		announce = append(announce, p.config("sensor", site1, "run_mode", map[string]any{
			"name": "Run mode", "unique_id": site1 + "_run_mode", "state_topic": p.siteTopic("run_mode"),
			"availability": []map[string]string{status}, "payload_available": Online, "payload_not_available": Offline,
			"entity_category": "diagnostic", "device": device,
		}))
		state = append(state, msg{p.siteTopic("run_mode"), sim.Mode()})
	}
	ann, st := p.siteEnergy(o, site1, device, status)
	announce, state = append(announce, ann...), append(state, st...)
	ann, st = p.siteAlerts(site1, device, status)
	announce, state = append(announce, ann...), append(state, st...)
	ann, st = p.sitePolicy(site1, device, status)
	announce, state = append(announce, ann...), append(state, st...)
	ann, st = p.sitePlan(o, now, site1, device, status)
	announce, state = append(announce, ann...), append(state, st...)
	ann, st = p.siteAnswers(site1, device, status)
	announce, state = append(announce, ann...), append(state, st...)
	for i, s := range slugs(o.Loads) {
		l := o.Loads[i]
		node := site1 + "_" + s
		name := l.Name
		if p.o.Simulation != nil {
			name += " (simulated)"
		}
		dev := map[string]any{"identifiers": []string{node}, "name": name, "via_device": site1, "manufacturer": "solcharge"}
		for _, c := range p.o.Controls {
			if c.Load != l.Name {
				continue
			}
			ann, st := p.control(c, s, node, dev, status)
			announce = append(announce, ann)
			state = append(state, st...)
		}
		avail := p.loadTopic(s, "availability")
		drawFresh := l.Bounds.Fresh(l.Draw, now)
		announce = append(announce, p.config("sensor", node, "draw_w", map[string]any{
			"name": "Draw", "unique_id": node + "_draw_w", "state_topic": p.loadTopic(s, "draw_w"),
			"availability": []map[string]string{status, {"topic": avail}, {"topic": p.loadTopic(s, "draw_w/freshness")}}, "availability_mode": "all",
			"payload_available": Online, "payload_not_available": Offline,
			"unit_of_measurement": "W", "device_class": "power", "state_class": "measurement", "device": dev,
		}))
		state = append(state, msg{avail, word(!l.Lost && l.Linked)}, msg{p.loadTopic(s, "draw_w/freshness"), word(drawFresh)})
		if drawFresh {
			vals = append(vals, msg{p.loadTopic(s, "draw_w"), watts(l.Draw.Value)})
		}
		ann, st := p.loadEntities(l, s, node, dev, status, avail)
		announce, vals = append(announce, ann...), append(vals, st...)
		a2, st2, v2 := p.loadStateEntities(o, now, l, s, node, dev, status)
		announce, state, vals = append(announce, a2...), append(state, st2...), append(vals, v2...)
		a3, s3 := p.requestEntities(l, s, node, dev, status)
		announce, state = append(announce, a3...), append(state, s3...)
		a4, st4 := p.loadAlerts(l, s, node, dev, status)
		announce, state = append(announce, a4...), append(state, st4...)
	}
	return announce, append(state, vals...)
}

// control is one control's discovery announcement and, once its state is known,
// that state.
func (p *Publisher) control(c Control, slug, node string, dev map[string]any, status map[string]string) (msg, []msg) {
	body := map[string]any{"name": c.Name, "unique_id": node + "_" + c.Key, "command_topic": p.loadTopic(slug, c.Key+"/set"),
		"state_topic": p.loadTopic(slug, c.Key), "availability": []map[string]string{status},
		"payload_available": Online, "payload_not_available": Offline, "device": dev}
	component := "switch"
	if c.Kind == Number {
		component = "number"
		body["min"], body["max"], body["step"], body["mode"] = c.Min, c.Max, 1, "box"
		if c.Unit != "" {
			body["unit_of_measurement"] = c.Unit
		}
	} else {
		body["payload_on"], body["payload_off"] = "ON", "OFF"
	}
	var st []msg
	if c.Get != nil {
		if v, ok := c.Get(); ok {
			st = append(st, msg{p.loadTopic(slug, c.Key), v})
		}
	}
	return p.config(component, node, c.Key, body), st
}

func drawsOf(o loop.Observation) []site.LoadDraw {
	ds := make([]site.LoadDraw, len(o.Loads))
	for i, l := range o.Loads {
		ds[i] = site.LoadDraw{Reading: l.Draw, Bounds: l.Bounds}
	}
	return ds
}

// config is one entity's discovery announcement.
func (p *Publisher) config(component, node, object string, body map[string]any) msg {
	b, _ := json.Marshal(body) // maps of strings, numbers and lists: cannot fail
	return msg{fmt.Sprintf("%s/%s/%s/%s/config", p.o.Names.DiscoveryPrefix, component, node, object), string(b)}
}
