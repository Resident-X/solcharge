package ha_test

import (
	"encoding/json"
	"fmt"
	"strings"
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
	clk := simsite.NewVirtual(t0)
	r := &requestRig{b: b, clk: clk, w: watch(t, b), loop: newBookLoop(clk, "car", "heater")}
	po := &ha.PolicyOptions{Start: config.Policy{}, Source: ha.SourceFile,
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
	o := ha.Options{Clock: clk, Names: names, Interval: interval, Wait: 2 * time.Second,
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
