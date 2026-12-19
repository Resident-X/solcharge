package ha_test

import (
	"encoding/json"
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

// requestRig is the publisher and the request intake on one real broker link,
// over a car whose policy allows forced runs up to 3000 W and no stop, and a
// heater with no bounds.
type requestRig struct {
	b    *brokertest.Broker
	clk  *simsite.Virtual
	pub  *ha.Publisher
	in   *ha.Intake
	loop *bookLoop
	w    *watcher
	link *broker.Link
}

func newRequestRig(t *testing.T) *requestRig { return newRequestRigOn(t, brokertest.Start(t)) }

func newRequestRigOn(t *testing.T, b *brokertest.Broker) *requestRig {
	t.Helper()
	clk := simsite.NewVirtual(t0)
	r := &requestRig{b: b, clk: clk, w: watch(t, b), loop: newBookLoop(clk, "car", "heater")}
	r.in = ha.NewIntake(ha.RequestOptions{Clock: clk, Base: "solcharge", Loop: r.loop, AnswerTime: answerTime, MaxTargetKWh: 80,
		Loads: []ha.RequestLoad{
			{Name: "car", FloorW: 1400, CeilingW: 7000, Policy: config.OneOffLimits{MaxForcedRunW: 3000, StopsSet: true, Stops: false}},
			{Name: "heater", FloorW: 2000, CeilingW: 2000},
		}, Changed: func() { r.pub.Refresh() }})
	r.pub = ha.New(ha.Options{Clock: clk, Names: names, Interval: interval, Wait: 2 * time.Second,
		Solar: site.Bounds{MaxAge: 50 * time.Second, Max: 20000}, HasSolar: true, Requests: r.in})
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

func (r *requestRig) observe(loads ...loop.LoadView) {
	in := site.Inputs{Grid: site.Reading{Value: 0, Received: r.clk.Now()}, PV: site.Reading{Value: 0, Received: r.clk.Now()}}
	for i := range loads {
		loads[i].Draw = site.Reading{Received: r.clk.Now()}
		loads[i].Bounds = site.Bounds{MaxAge: 25 * time.Second, Min: -40, Max: 9000}
	}
	r.pub.Observe(loop.Observation{At: r.clk.Now(), Cfg: siteCfg, Real: in, Control: in, Loads: loads})
}

// DEC-HA-CARD-AND-ANSWERED-COMMANDS: each load's device announces plain
// controls by discovery for stop (a switch), a forced run (minutes and a
// switch) and a session target, only where the standing policy allows the
// action; a request made on them is answered on the answer topic, and the
// latest answer, with every reason, is shown on the load's device. A retained
// request on the broker, which is published before the program started, is
// not acted on.
func TestPlainControlsAreAnnouncedWhereThePolicyAllowsAndShowTheLatestAnswer(t *testing.T) {
	r := newRequestRig(t)
	r.observe(up("car"), up("heater"))
	cfg := func(component, load, key string) string {
		return r.w.get("homeassistant/" + component + "/solcharge_" + load + "/" + key + "/config")
	}
	eventually(t, "the controls are announced", func() bool {
		return cfg("sensor", "heater", "request_answer") != "" && cfg("sensor", "car", "request_answer") != ""
	})
	for _, c := range []struct{ component, load, key string }{
		{"switch", "heater", "stop"}, {"switch", "heater", "forced_run"}, {"number", "heater", "forced_run_minutes"},
		{"number", "heater", "session_target_kwh"}, {"sensor", "heater", "request_answer"},
		{"switch", "car", "forced_run"}, {"number", "car", "forced_run_minutes"}, {"number", "car", "session_target_kwh"}, {"sensor", "car", "request_answer"},
	} {
		raw := cfg(c.component, c.load, c.key)
		if raw == "" {
			t.Errorf("no %s %s on %s's device", c.component, c.key, c.load)
			continue
		}
		var body struct {
			Device struct{ Name string } `json:"device"`
			Cmd    string                `json:"command_topic"`
		}
		_ = json.Unmarshal([]byte(raw), &body)
		if c.component != "sensor" && body.Cmd != "solcharge/load/"+c.load+"/"+c.key+"/set" {
			t.Errorf("%s %s takes commands on %q", c.load, c.key, body.Cmd)
		}
	}
	// Near-miss: a stop the policy does not allow is not offered.
	if raw := cfg("switch", "car", "stop"); raw != "" {
		t.Errorf("a stop is announced for a load whose policy allows none: %s", raw)
	}
	// A refusal is shown with every reason, on the device.
	r.w.publish(t, "solcharge/load/car/command", `{"id":"a1","command":"stop"}`, false)
	r.w.expect(t, "solcharge/load/car/request_answer", "Refused. Stop requests are not allowed for car.")
	eventually(t, "the answer is published", func() bool { return strings.Contains(r.w.get("solcharge/answer"), `"id":"a1"`) })
	var ans reply
	if err := json.Unmarshal([]byte(r.w.get("solcharge/answer")), &ans); err != nil || ans.Accepted || ans.Load != "car" {
		t.Errorf("the answer on the answer topic is %q: %v", r.w.get("solcharge/answer"), err)
	}
	// Plain presses are answered and shown; the held state is shown by the switch.
	r.w.publish(t, "solcharge/load/heater/forced_run_minutes/set", "20", false)
	r.w.expect(t, "solcharge/load/heater/forced_run_minutes", "20")
	r.w.publish(t, "solcharge/load/heater/forced_run/set", "ON", false)
	eventually(t, "the forced run is held", func() bool { return len(r.loop.held("heater")) == 1 })
	r.observe(loop.LoadView{Name: "car", Linked: true}, loop.LoadView{Name: "heater", Linked: true, ForcedHeld: true})
	r.w.expect(t, "solcharge/load/heater/forced_run", "ON")
	r.w.expect(t, "solcharge/load/heater/stop", "OFF")
	r.w.expect(t, "solcharge/load/heater/request_answer", "Accepted: forced run")
}

// OBL-SAFETY-001.C14: a request retained on the broker before the program
// starts is not acted on and not answered, and one published after the start
// is. Near-miss: the same request published live is answered.
func TestARequestRetainedBeforeTheProgramStartedIsIgnored(t *testing.T) {
	b := brokertest.Start(t)
	b.Publish(t, "solcharge/load/car/command", []byte(`{"id":"old","command":"target","kwh":5}`), true)
	r := newRequestRigOn(t, b)
	r.observe(up("car"), up("heater"))
	// Once the intake takes a press, its subscriptions are in place, and the
	// retained request has been delivered, as a replay, before it.
	eventually(t, "the intake is subscribed", func() bool {
		r.w.publish(t, "solcharge/load/car/forced_run_minutes/set", "7", false)
		time.Sleep(20 * time.Millisecond)
		return r.in.State("car").HaveMinutes
	})
	r.w.publish(t, "solcharge/load/car/command", `{"id":"new","command":"target","kwh":6}`, false)
	eventually(t, "the live request is answered", func() bool { return strings.Contains(r.w.get("solcharge/answer"), `"id":"new"`) })
	if r.w.countAnswersTo(`"id":"old"`) != 0 || len(r.loop.held("car")) != 1 || r.loop.held("car")[0].WantWh != 6000 {
		t.Errorf("held %+v: want only the live request held and the retained one never answered", r.loop.held("car"))
	}
}

// countAnswersTo is how many answers carry the text.
func (w *watcher) countAnswersTo(text string) (n int) {
	for _, m := range w.seen() {
		if m.topic == "solcharge/answer" && strings.Contains(m.payload, text) {
			n++
		}
	}
	return n
}

// DEC-HA-CARD-AND-ANSWERED-COMMANDS, REQ-HA-REQUEST-ANSWER-001.C4: while
// requests are taken, every load's device announces a text entity, "Request
// command", on the load's own command topic, not retained and taking at most
// 255 characters, so any home-automation user can send a load command where
// the message publish action is for administrators only. It is announced
// whatever the policy offers (the car offers no stop), so a request in force
// can always be withdrawn. Near-miss: a system that takes no requests
// announces none.
func TestEachLoadAnnouncesItsRequestCommandWhileRequestsAreTaken(t *testing.T) {
	r := newRequestRig(t)
	r.observe(up("car"), up("heater"))
	for _, load := range []string{"car", "heater"} {
		topic := "homeassistant/text/solcharge_" + load + "/command/config"
		eventually(t, load+"'s request command is announced", func() bool { return r.w.get(topic) != "" })
		var body struct {
			Name     string              `json:"name"`
			ID       string              `json:"unique_id"`
			Cmd      string              `json:"command_topic"`
			State    *string             `json:"state_topic"`
			Retain   *bool               `json:"retain"`
			Max      int                 `json:"max"`
			Mode     string              `json:"mode"`
			Category string              `json:"entity_category"`
			Avail    []map[string]string `json:"availability"`
		}
		if err := json.Unmarshal([]byte(r.w.get(topic)), &body); err != nil {
			t.Fatal(err)
		}
		if body.Name != "Request command" || body.ID != "solcharge_"+load+"_command" || body.Cmd != r.in.CommandTopic(load) ||
			body.Cmd != "solcharge/load/"+load+"/command" || body.State != nil || body.Retain == nil || *body.Retain ||
			body.Max != 255 || body.Mode != "text" || body.Category != "config" ||
			len(body.Avail) != 2 || body.Avail[1]["topic"] != "solcharge/load/"+load+"/availability" {
			t.Errorf("%s's request command is announced as %s", load, r.w.get(topic))
		}
	}
	// What the entity writes is a command like any other, and is answered.
	r.w.publish(t, "solcharge/load/heater/command", `{"id":"t1","command":"stop","preview":true}`, false)
	eventually(t, "the command written into the entity is answered", func() bool { return strings.Contains(r.w.get("solcharge/answer"), `"id":"t1"`) })

	plain := newRig(t)
	plain.observe(0, 0, up("car"))
	plain.w.expect(t, "solcharge/status", "online")
	eventually(t, "the car's draw is announced", func() bool { return plain.w.get("homeassistant/sensor/solcharge_car/draw_w/config") != "" })
	for _, m := range plain.w.seen() {
		if strings.HasPrefix(m.topic, "homeassistant/text/") {
			t.Errorf("a system taking no requests announces %s", m.topic)
		}
	}
}
