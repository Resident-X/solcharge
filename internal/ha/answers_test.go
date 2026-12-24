package ha_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

const (
	answersState = "solcharge/site/answers"
	answersAttrs = "solcharge/site/answers/attributes"
)

// newAnswerRig is the publisher and an intake that takes requests and policy
// changes, on one real broker link, as the running system wires them. The
// policy checker refuses {"bad": true}.
func newAnswerRig(t *testing.T, b *brokertest.Broker, sim bool) *requestRig {
	t.Helper()
	return newAnswerRigSolar(t, b, sim, true)
}

// newAnswerRigSolar is newAnswerRig for a site that reads solar generation or
// one that does not.
func newAnswerRigSolar(t *testing.T, b *brokertest.Broker, sim, hasSolar bool) *requestRig {
	t.Helper()
	return newAnswerRigPolicy(t, b, sim, hasSolar, config.Policy{})
}

// newAnswerRigPolicy is newAnswerRigSolar starting on the standing policy given.
func newAnswerRigPolicy(t *testing.T, b *brokertest.Broker, sim, hasSolar bool, start config.Policy) *requestRig {
	t.Helper()
	clk := simsite.NewVirtual(t0)
	r := &requestRig{b: b, clk: clk, w: watch(t, b), loop: newBookLoop(clk, "car", "heater")}
	po := &ha.PolicyOptions{Start: start, Source: ha.SourceFile,
		Check: func(doc []byte) (config.Policy, []string) {
			if strings.Contains(string(doc), `"bad"`) {
				return config.Policy{}, []string{"bad: this is a problem"}
			}
			return config.Policy{}, nil
		},
		Apply:   func(config.Policy, json.RawMessage) {},
		Preview: func(config.Policy) []loop.TodayDemand { return nil }}
	r.in = ha.NewIntake(ha.RequestOptions{Clock: clk, Base: "solcharge", Loop: r.loop, AnswerTime: answerTime, MaxTargetKWh: 80,
		Loads: []ha.RequestLoad{
			{Name: "car", FloorW: 1400, CeilingW: 7000, Policy: config.OneOffLimits{MaxForcedRunW: 3000, StopsSet: true, Stops: false}},
			{Name: "heater", FloorW: 2000, CeilingW: 2000},
		}, Changed: func() { r.pub.Refresh() }, Policy: po})
	o := ha.Options{Zone: time.UTC, Clock: clk, Names: names, Interval: interval, Wait: 2 * time.Second,
		Solar: site.Bounds{MaxAge: 50 * time.Second, Max: 20000}, HasSolar: hasSolar, Requests: r.in, Policy: r.in}
	if sim {
		o.Simulation = &ha.Simulation{}
	}
	r.pub = ha.New(o)
	l, err := broker.Connect(broker.Options{URL: b.URL, ClientID: clientID, Topics: append(r.pub.Topics(), r.in.Topics()...), Retry: 20 * time.Millisecond,
		Will: r.pub.Will(), OnConnect: r.pub.Connected}, func(m broker.Message) {
		if r.in.Handles(m.Topic) {
			r.in.Receive(m)
			return
		}
		r.pub.Receive(m)
	})
	if err != nil {
		t.Fatal(err)
	}
	r.link = l
	r.pub.Attach(l)
	r.in.Attach(l)
	t.Cleanup(func() { r.in.Close(); r.pub.Close(); l.Close() })
	return r
}

// shownAnswer is one answer as the answers entity's attributes list it.
type shownAnswer struct {
	ID       string   `json:"id"`
	Load     string   `json:"load"`
	Command  string   `json:"command"`
	Accepted bool     `json:"accepted"`
	Reasons  []string `json:"reasons"`
	Preview  bool     `json:"preview"`
	Words    string   `json:"words"`
}

// shown is the answers entity's list as the home-automation system reads it.
func (r *requestRig) shown(t *testing.T) []shownAnswer {
	t.Helper()
	var d struct {
		Answers []shownAnswer `json:"answers"`
	}
	if raw := r.w.get(answersAttrs); raw != "" {
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			t.Fatalf("the answers' attributes are not JSON: %v: %s", err, raw)
		}
	}
	return d.Answers
}

// awaitShown waits until the answers entity's state is id, and returns its list.
func (r *requestRig) awaitShown(t *testing.T, id string) []shownAnswer {
	t.Helper()
	r.w.expect(t, answersState, id)
	eventually(t, "the list shows "+id, func() bool {
		l := r.shown(t)
		return len(l) > 0 && l[0].ID == id
	})
	return r.shown(t)
}

// REQ-HA-REQUEST-ANSWER-001.C4, DEC-HA-CARD-AND-ANSWERED-COMMANDS: the latest
// answers are a discovered entity on the site device, so whoever sent a
// request or a policy change reads its answer in the home-automation system
// without access to the broker. An accepted request, a refused one with every
// reason, a preview and a policy change each appear with their ids, newest
// first, and the entity's state is the newest id; a refused answer replaces
// nothing else.
func TestLatestAnswersAreAnnouncedOnTheSiteDeviceWithTheirIDs(t *testing.T) {
	r := newAnswerRig(t, brokertest.Start(t), false)
	r.observe(up("car"), up("heater"))
	cfg := r.w
	eventually(t, "the answers entity is announced", func() bool { return cfg.get("homeassistant/sensor/solcharge/answers/config") != "" })
	var body struct {
		Name, StateTopic, AttrTopic string
		Device                      struct{ Identifiers []string } `json:"device"`
	}
	raw := cfg.get("homeassistant/sensor/solcharge/answers/config")
	var m map[string]any
	_ = json.Unmarshal([]byte(raw), &m)
	_ = json.Unmarshal([]byte(raw), &body)
	if m["name"] != "Latest answers" || m["state_topic"] != answersState || m["json_attributes_topic"] != answersAttrs ||
		len(body.Device.Identifiers) != 1 || body.Device.Identifiers[0] != "solcharge" {
		t.Fatalf("the answers entity is announced as %s", raw)
	}
	// Before any answer, it says there is none.
	r.w.expect(t, answersState, "none")
	r.w.expect(t, answersAttrs, `{"answers":[]}`)

	r.w.publish(t, "solcharge/load/heater/command", `{"id":"ok-1","command":"target","kwh":5}`, false)
	r.awaitShown(t, "ok-1")
	r.w.publish(t, "solcharge/load/car/command", `{"id":"no-1","command":"forced_run","power_w":5000}`, false)
	r.awaitShown(t, "no-1")
	r.w.publish(t, "solcharge/load/heater/command", `{"id":"pv-1","command":"stop","preview":true}`, false)
	r.awaitShown(t, "pv-1")
	r.w.publish(t, policyTopic, `{"id":"pol-1","policy":{}}`, false)
	got := r.awaitShown(t, "pol-1")

	if len(got) != 4 {
		t.Fatalf("the answers are %+v, want four", got)
	}
	pol, pv, no, ok := got[0], got[1], got[2], got[3]
	if ok.ID != "ok-1" || !ok.Accepted || ok.Load != "heater" || ok.Command != "target" || ok.Preview {
		t.Errorf("the accepted request is shown as %+v", ok)
	}
	// The refusal names every reason, and replaced nothing: the accepted
	// answer before it is still shown.
	if no.ID != "no-1" || no.Accepted || no.Load != "car" || len(no.Reasons) != 2 ||
		!strings.Contains(strings.Join(no.Reasons, "|"), "is above the car's 3 kW limit") ||
		!strings.Contains(strings.Join(no.Reasons, "|"), "A forced run needs an end") {
		t.Errorf("the refused request is shown as %+v", no)
	}
	if pv.ID != "pv-1" || !pv.Preview || !pv.Accepted || pv.Words == "" {
		t.Errorf("the preview is shown as %+v", pv)
	}
	if pol.ID != "pol-1" || !pol.Accepted || pol.Command != "policy change" || pol.Load != "" {
		t.Errorf("the policy change is shown as %+v", pol)
	}
	// Each is shown exactly as the answer topic carried it.
	for _, a := range got {
		if r.w.countAnswersTo(fmt.Sprintf(`"id":%q`, a.ID)) != 1 {
			t.Errorf("%s is not on the answer topic once", a.ID)
		}
	}
	// A refused policy change is shown too, with its reasons, and replaces
	// nothing.
	r.w.publish(t, policyTopic, `{"id":"pol-2","policy":{"bad":true}}`, false)
	got = r.awaitShown(t, "pol-2")
	if len(got) != 5 || got[0].Accepted || len(got[0].Reasons) != 1 || got[1].ID != "pol-1" {
		t.Errorf("after a refused policy change the answers are %+v", got)
	}
}

// REQ-HA-REQUEST-ANSWER-001.C4: the entity holds the newest ten answers. At
// ten, the first is still shown; the eleventh drops only the oldest.
func TestLatestAnswersHoldTheNewestTen(t *testing.T) {
	r := newAnswerRig(t, brokertest.Start(t), false)
	r.observe(up("car"), up("heater"))
	r.w.expect(t, answersState, "none")
	for n := 1; n <= 10; n++ {
		r.w.publish(t, "solcharge/load/heater/command", fmt.Sprintf(`{"id":"a%d","command":"stop","preview":true}`, n), false)
		r.awaitShown(t, fmt.Sprintf("a%d", n))
	}
	got := r.shown(t)
	if len(got) != 10 || got[9].ID != "a1" || got[0].ID != "a10" {
		t.Fatalf("at ten answers the list is %+v, want a10 first and a1 last", ids(got))
	}
	r.w.publish(t, "solcharge/load/heater/command", `{"id":"a11","command":"stop","preview":true}`, false)
	got = r.awaitShown(t, "a11")
	if len(got) != 10 || got[9].ID != "a2" {
		t.Errorf("at eleven answers the list is %v, want a11 to a2", ids(got))
	}
}

func ids(as []shownAnswer) []string {
	out := make([]string, len(as))
	for i, a := range as {
		out[i] = a.ID
	}
	return out
}

// REQ-HA-REQUEST-ANSWER-001.C4: an answer from before a restart is not shown
// as current: the restarted system publishes the entity empty, which replaces
// what the broker kept. The entity's state is the newest id cut to 255
// characters, a longer id being cut and one of 255 kept whole.
func TestAnAnswerFromBeforeARestartIsNotShownAsCurrent(t *testing.T) {
	b := brokertest.Start(t)
	first := newAnswerRig(t, b, false)
	first.observe(up("car"), up("heater"))
	first.w.expect(t, answersState, "none")
	long := strings.Repeat("x", 255)
	first.w.publish(t, "solcharge/load/heater/command", fmt.Sprintf(`{"id":%q,"command":"stop","preview":true}`, long), false)
	first.awaitShown(t, long)
	longer := strings.Repeat("y", 256)
	first.w.publish(t, "solcharge/load/heater/command", fmt.Sprintf(`{"id":%q,"command":"stop","preview":true}`, longer), false)
	first.w.expect(t, answersState, longer[:255])
	eventually(t, "the longer id is listed whole", func() bool { l := first.shown(t); return len(l) == 2 && l[0].ID == longer })
	first.in.Close()
	first.pub.Close()
	first.link.Close()
	first.w.c.Disconnect(100) // the next view takes the same client id

	// The restarted system's home-automation view first reads what the broker
	// kept from before, then the restarted system replaces it.
	second := newAnswerRig(t, b, false)
	eventually(t, "the kept answer is delivered as retained", func() bool {
		for _, m := range second.w.seen() {
			if m.topic == answersState && m.retained && m.payload == longer[:255] {
				return true
			}
		}
		return false
	})
	second.observe(up("car"), up("heater"))
	second.w.expect(t, answersAttrs, `{"answers":[]}`)
	second.w.expect(t, answersState, "none")
}

// REQ-HA-REQUEST-ANSWER-001.C4: a load's latest-request answer from before a
// restart is not shown as current: the restarted system publishes the load's
// entity empty, which replaces what the broker kept, and a new answer then
// replaces the empty one.
func TestALoadsAnswerFromBeforeARestartIsNotShownAsCurrent(t *testing.T) {
	const state, attrs = "solcharge/load/car/request_answer", "solcharge/load/car/request_answer/attributes"
	b := brokertest.Start(t)
	first := newAnswerRig(t, b, false)
	first.observe(up("car"), up("heater"))
	first.w.expect(t, state, "none")
	first.w.publish(t, "solcharge/load/car/command", `{"id":"a1","command":"stop"}`, false)
	eventually(t, "the answer is shown", func() bool { return first.w.get(state) != "" && first.w.get(state) != "none" })
	kept := first.w.get(state)
	first.in.Close()
	first.pub.Close()
	first.link.Close()
	first.w.c.Disconnect(100) // the next view takes the same client id

	second := newAnswerRig(t, b, false)
	eventually(t, "the kept answer is delivered as retained", func() bool {
		for _, m := range second.w.seen() {
			if m.topic == state && m.retained && m.payload == kept {
				return true
			}
		}
		return false
	})
	second.observe(up("car"), up("heater"))
	second.w.expect(t, attrs, `{"answer":""}`)
	second.w.expect(t, state, "none")
	// Near-miss: another load's answer after the restart does not fill this
	// load's entity.
	second.w.publish(t, "solcharge/load/heater/command", `{"id":"h1","command":"stop"}`, false)
	eventually(t, "the other load's answer is shown", func() bool {
		h := second.w.get("solcharge/load/heater/request_answer")
		return h != "" && h != "none"
	})
	// A whole round after the other load's answer, shown by a reading only
	// that round carries, has read this load's panel too.
	in := site.Inputs{Grid: site.Reading{Value: 4242, Received: second.clk.Now()}, PV: site.Reading{Received: second.clk.Now()}}
	second.pub.Observe(loop.Observation{At: second.clk.Now(), Cfg: siteCfg, Real: in, Control: in, Loads: []loop.LoadView{up("car"), up("heater")}})
	second.w.expect(t, "solcharge/site/real_grid_w", "4242.0")
	if got := second.w.get(state); got != "none" {
		t.Errorf("the load's answer reads %q after another load was answered, want none", got)
	}
	// Boundary: this load's own answer after the restart is shown, not held empty.
	second.w.publish(t, "solcharge/load/car/command", `{"id":"b1","command":"stop"}`, false)
	eventually(t, "the new answer replaces the empty one", func() bool { return second.w.get(state) == kept })
	// The near-miss over everything the entity carried: a round reads each
	// load's panel in turn, so the other load's answer may reach this entity a
	// round after it was given, and the log holds it whenever it did.
	for _, m := range second.w.seen() {
		if m.topic == state && strings.HasPrefix(m.payload, "Accepted") {
			t.Errorf("the load's entity carried %q, another load's answer", m.payload)
		}
	}
}

// answerConn is a broker connection on virtual time that records when each
// message was published. Like a real broker that is slow to take a message, it
// holds an answer on the answer topic for the whole wait it is given
// (blockAnswer), so anything the program does after that publish lands that
// much later. Before it holds, it waits (in real time, at most a moment) for
// the latest-answers entity to carry the answer, so a program that has not
// refreshed the entity first is seen to be late.
type answerConn struct {
	clk         *simsite.Virtual
	blockAnswer atomic.Bool
	mu          sync.Mutex
	log         []pubd
}

func (c *answerConn) Publish(topic string, payload []byte, _ bool, wait time.Duration) error {
	c.mu.Lock()
	c.log = append(c.log, pubd{topic, string(payload), wait, c.clk.Now()})
	c.mu.Unlock()
	if c.blockAnswer.Load() && topic == "solcharge/answer" {
		var a struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(payload, &a)
		if a.ID == "second" {
			c.awaitEntity(a.ID)
			c.clk.Advance(wait)
		}
	}
	return nil
}

// awaitEntity waits, in real time and at most a few seconds (it returns as soon as it does), for the entity to
// carry the answer with this id.
func (c *answerConn) awaitEntity(id string) {
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if _, ok := c.entityAt(id); ok {
			return
		}
	}
}

// entityAt is when the latest-answers entity first carried the answer with
// this id: its list headed by the id, and its newest-answer topic equal to it.
func (c *answerConn) entityAt(id string) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var list, state time.Time
	var haveList, haveState bool
	for _, m := range c.log {
		switch m.topic {
		case answersAttrs:
			var d struct {
				Answers []struct {
					ID string `json:"id"`
				} `json:"answers"`
			}
			if json.Unmarshal([]byte(m.payload), &d) == nil && len(d.Answers) > 0 && d.Answers[0].ID == id && !haveList {
				list, haveList = m.at, true
			}
		case answersState:
			if m.payload == id && !haveState {
				state, haveState = m.at, true
			}
		}
	}
	if !haveList || !haveState {
		return time.Time{}, false
	}
	if state.After(list) {
		return state, true
	}
	return list, true
}

// answerTimeRig runs the publisher and the request intake on one virtual-time
// connection, with the intake's change hook as the program wires it and no
// periodic publish (so a timer round cannot hide a missing refresh).
type answerTimeRig struct {
	clk  *simsite.Virtual
	loop *bookLoop
	conn *answerConn
	pub  *ha.Publisher
	in   *ha.Intake
	// applyGate and applyEntered hold a policy change inside its handler.
	applyGate    chan struct{}
	applyEntered chan struct{}
}

func newAnswerTimeRig(t *testing.T, answerTime time.Duration, changed func(r *answerTimeRig)) *answerTimeRig {
	t.Helper()
	clk := simsite.NewVirtual(t0)
	r := &answerTimeRig{clk: clk, loop: newBookLoop(clk, "car", "heater"), conn: &answerConn{clk: clk}}
	r.applyEntered = make(chan struct{}, 1)
	po := &ha.PolicyOptions{Source: ha.SourceFile,
		Check: func([]byte) (config.Policy, []string) { return config.Policy{}, nil },
		Apply: func(config.Policy, json.RawMessage) {
			if g := r.applyGate; g != nil {
				r.applyEntered <- struct{}{}
				<-g
			}
		},
		Preview: func(config.Policy) []loop.TodayDemand { return nil }}
	r.in = ha.NewIntake(ha.RequestOptions{Clock: clk, Base: "solcharge", Loop: r.loop, AnswerTime: answerTime, MaxTargetKWh: 80,
		Loads: []ha.RequestLoad{
			{Name: "car", FloorW: 1400, CeilingW: 7000},
			{Name: "heater", FloorW: 2000, CeilingW: 2000},
		}, Changed: func() { changed(r) }, Policy: po})
	r.pub = ha.New(ha.Options{Clock: clk, Names: names, Wait: 2 * time.Second,
		Solar: site.Bounds{MaxAge: 50 * time.Second, Max: 20000}, HasSolar: true, Requests: r.in})
	r.pub.Attach(r.conn)
	r.in.Attach(r.conn)
	t.Cleanup(func() { r.in.Close(); r.pub.Close() })
	// One observation first, so the publisher has a view to publish; its
	// round settles before any request is sent.
	in := site.Inputs{Grid: site.Reading{Received: clk.Now()}, PV: site.Reading{Received: clk.Now()}}
	loads := []loop.LoadView{up("car"), up("heater")}
	for i := range loads {
		loads[i].Draw = site.Reading{Received: clk.Now()}
		loads[i].Bounds = site.Bounds{MaxAge: 25 * time.Second, Min: -40, Max: 9000}
	}
	r.pub.Observe(loop.Observation{At: clk.Now(), Cfg: siteCfg, Real: in, Control: in, Loads: loads})
	eventually(t, "the first view is published", func() bool { return r.conn.has(answersState) })
	return r
}

func (c *answerConn) has(topic string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, m := range c.log {
		if m.topic == topic {
			return true
		}
	}
	return false
}

// carriedLate is the check: the entity carried the answer later than the
// answer time after the request arrived.
func carriedLate(at, arrival time.Time, answerTime time.Duration) bool {
	return at.After(arrival.Add(answerTime))
}

// refreshNow is the change hook as the program wires it.
func refreshNow(r *answerTimeRig) { r.pub.Refresh() }

// askAfter sends a first command that holds the worker inside the loop, then
// the one asked about, lets the clock run on by held and releases the worker.
// The one asked about is held again inside its handler until the first
// answer's entity has settled, so the first answer's refresh cannot also carry
// the one asked about. It returns when the one asked about arrived.
func (r *answerTimeRig) askAfter(t *testing.T, held time.Duration, policy bool) time.Time {
	t.Helper()
	gate, entered := make(chan struct{}), make(chan struct{}, 1)
	r.loop.gate, r.loop.entered = gate, entered
	r.in.Receive(broker.Message{Topic: "solcharge/load/heater/command", Payload: []byte(`{"id":"first","command":"stop"}`)})
	<-entered
	arrival := r.clk.Now()
	hold := make(chan struct{})
	holdEntered := r.applyEntered
	if policy {
		r.applyGate = hold
		r.in.Receive(broker.Message{Topic: policyTopic, Payload: []byte(`{"id":"second","policy":{}}`)})
	} else {
		holdEntered = make(chan struct{}, 1)
		r.in.Receive(broker.Message{Topic: "solcharge/load/heater/command", Payload: []byte(`{"id":"second","command":"forced_run","power_w":2000,"minutes":10}`)})
	}
	r.clk.Advance(held)
	if !policy {
		// The loop is held again for the second request's own call.
		r.loop.gate, r.loop.entered = hold, holdEntered
	}
	close(gate)
	<-holdEntered
	r.conn.awaitEntity("first")
	close(hold)
	return arrival
}

// REQ-HA-REQUEST-ANSWER-001.C3, REQ-HA-REQUEST-ANSWER-001.C4: the latest-answers
// entity carries the answer to a request or a policy change by the configured
// answer time after the request reached the program, for the default time and
// a shorter configured one, even when the broker holds the answer topic's
// message for all the time it is given. Positive: handled at once. Boundary:
// handled exactly at the answer time, the entity carries it at exactly that
// time.
func TestTheLatestAnswersCarryEachAnswerWithinTheAnswerTime(t *testing.T) {
	for _, at := range []struct {
		name string
		time time.Duration
	}{{"the default answer time", 5 * time.Second}, {"a shorter configured answer time", 2 * time.Second}} {
		for _, kind := range []struct {
			name   string
			policy bool
		}{{"a request", false}, {"a policy change", true}} {
			for _, c := range []struct {
				name string
				held time.Duration
			}{{"positive: handled at once", 0}, {"boundary: handled exactly at the answer time", at.time}} {
				t.Run(at.name+"/"+kind.name+"/"+c.name, func(t *testing.T) {
					r := newAnswerTimeRig(t, at.time, refreshNow)
					r.conn.blockAnswer.Store(true)
					arrival := r.askAfter(t, c.held, kind.policy)
					eventually(t, "the entity carries the answer", func() bool { _, ok := r.conn.entityAt("second"); return ok })
					got, _ := r.conn.entityAt("second")
					if carriedLate(got, arrival, at.time) {
						t.Fatalf("the entity carried the answer at %v after the request, want by %v", got.Sub(arrival), at.time)
					}
					if c.held == at.time && got.Sub(arrival) != at.time {
						t.Errorf("handled at the boundary, the entity carried the answer at %v after the request, want exactly %v", got.Sub(arrival), at.time)
					}
				})
			}
		}
	}
}

// REQ-HA-REQUEST-ANSWER-001.C3: near-miss: a view refresh that lands one
// millisecond past the answer time is reported late by the same check.
func TestALatestAnswersRefreshOneMillisecondLateFailsTheCheck(t *testing.T) {
	for _, policy := range []bool{false, true} {
		answers := 0
		r := newAnswerTimeRig(t, answerTime, func(r *answerTimeRig) {
			// The first request's answer is on time; the one asked about lands
			// a millisecond late.
			if answers++; answers == 2 {
				r.clk.Advance(time.Millisecond)
			}
			r.pub.Refresh()
		})
		arrival := r.askAfter(t, answerTime, policy)
		eventually(t, "the entity carries the answer", func() bool { _, ok := r.conn.entityAt("second"); return ok })
		got, _ := r.conn.entityAt("second")
		if !carriedLate(got, arrival, answerTime) || got.Sub(arrival) != answerTime+time.Millisecond {
			t.Errorf("policy=%v: the entity carried the answer %v after the request, want the check to report it late at %v", policy, got.Sub(arrival), answerTime+time.Millisecond)
		}
	}
}
