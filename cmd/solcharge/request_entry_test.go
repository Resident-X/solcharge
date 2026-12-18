package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/profiledev"
	"github.com/Resident-X/solcharge/internal/simprofile"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// answerLog collects every answer published on the answer topic, in order.
type answerLog struct {
	mu     sync.Mutex
	list   []answerSeen
	events []answerSeen
}

type answerSeen struct {
	ID       string   `json:"id"`
	Load     string   `json:"load"`
	Accepted bool     `json:"accepted"`
	Reasons  []string `json:"reasons"`
	Preview  bool     `json:"preview"`
	Words    string   `json:"words"`
	Type     string   `json:"event_type"`
}

func collectAnswers(t *testing.T, b *brokertest.Broker) *answerLog {
	t.Helper()
	l := &answerLog{}
	c := mqtt.NewClient(mqtt.NewClientOptions().AddBroker(b.URL).SetClientID("answers").SetCleanSession(true))
	if tok := c.Connect(); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatal("the answer log cannot connect")
	}
	t.Cleanup(func() { c.Disconnect(100) })
	tok := c.Subscribe("solcharge/answer", 1, func(_ mqtt.Client, m mqtt.Message) {
		var a answerSeen
		if json.Unmarshal(m.Payload(), &a) == nil {
			l.mu.Lock()
			l.list = append(l.list, a)
			l.mu.Unlock()
		}
	})
	if !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatal("the answer log cannot subscribe")
	}
	tok = c.Subscribe("solcharge/site/latest_answer", 1, func(_ mqtt.Client, m mqtt.Message) {
		var a answerSeen
		if json.Unmarshal(m.Payload(), &a) == nil {
			l.mu.Lock()
			l.events = append(l.events, a)
			l.mu.Unlock()
		}
	})
	if !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatal("the answer log cannot subscribe to the latest answer")
	}
	return l
}

// event is the latest-answer event for the id and how many there are.
func (l *answerLog) event(id string) (answerSeen, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out answerSeen
	n := 0
	for _, a := range l.events {
		if a.ID == id {
			out, n = a, n+1
		}
	}
	return out, n
}

func answersEventAccepted(l *answerLog, id string) bool {
	ev, _ := l.event(id)
	return ev.Type == "accepted"
}

func (l *answerLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.list)
}

func (l *answerLog) eventCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.events)
}

func (l *answerLog) to(id string) (answerSeen, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out answerSeen
	n := 0
	for _, a := range l.list {
		if a.ID == id {
			out, n = a, n+1
		}
	}
	return out, n
}

// REQ-HA-REQUEST-ANSWER-001.C1, REQ-HA-REQUEST-ANSWER-001.C2, JRN-OVERRIDE-001.C4,
// OBL-SAFETY-001.C14, DEC-HA-CARD-AND-ANSWERED-COMMANDS: a run of the program
// over the test broker against simulated devices takes one-off requests on each
// load's command topic. Positive: a forced run at exactly the greatest power
// the standing policy allows is accepted and the load runs at it. Near-miss: one
// watt above is refused, names the most allowed, and the load does not run.
// Boundary: the load's hard limit binds where the policy says nothing. A request
// retained before the program started and a redelivered id are not acted on;
// the plain controls are offered only where the policy allows, and the latest
// answer is shown on the load's device.
func TestOneOffRequestsReachTheRunningProgramAndAreAnswered(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a whole simulated run in virtual time over a real broker; runs in the daily full run and on demand")
	}
	b := brokertest.Start(t)
	v := watchBroker(t, b)
	answers := collectAnswers(t, b)
	// A request retained on the broker before the program starts.
	b.Publish(t, "solcharge/load/device/command", []byte(`{"id":"before-start","command":"forced_run","power_w":2000,"minutes":30}`), true)
	path := profileTrial(t)
	body, _ := os.ReadFile(path)
	text := strings.Replace(string(body), "tcp://broker.example:1883", b.URL, 1)
	text += "\nstanding_policy:\n  one_off_requests:\n    - load: device\n      forced_run_max_w: 2500\n    - load: onoff-device\n      stops_allowed: false\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	passwordSet(t)
	vclk := simsite.NewVirtual(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC))
	var a *profiledev.Adapter
	var fleet *simprofile.Fleet
	advance := func(d time.Duration) {
		for done := time.Duration(0); done < d; done += time.Second {
			a.Quiesce()
			vclk.Advance(time.Second)
			a.Quiesce()
		}
	}
	wasClock, wasStop, wasProf, wasCheck := runClock, stopped, simulatedProfiles, checkLoad
	t.Cleanup(func() { runClock, stopped, simulatedProfiles, checkLoad = wasClock, wasStop, wasProf, wasCheck })
	simulatedProfiles = func(ad *profiledev.Adapter, f *simprofile.Fleet) { a, fleet = ad, f }
	var failures []string
	fail := func(f string, args ...any) { failures = append(failures, fmt.Sprintf(f, args...)) }
	asked := 0
	ask := func(load, fields string) answerSeen {
		asked++
		id := fmt.Sprintf("req-%d", asked)
		v.publish(t, "solcharge/load/"+load+"/command", fmt.Sprintf(`{"id":%q,%s}`, id, fields))
		var got answerSeen
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
			if ans, n := answers.to(id); n > 0 {
				got = ans
				break
			}
		}
		if got.ID == "" {
			fail("%s: no answer to %s", load, fields)
		}
		return got
	}
	runClock = func() (clock.Clock, func(time.Duration)) { return vclk, advance }
	stopped = func() {
		fleet.Device("onoff-device").SetUnavailable(true) // only the continuous load is run for the check
		fleet.Device("onoff-device").Report()
		advance(10 * time.Minute)
		// The controls are offered where the policy allows the action.
		for _, k := range []string{"homeassistant/switch/solcharge_device/stop/config", "homeassistant/switch/solcharge_device/forced_run/config",
			"homeassistant/number/solcharge_device/session_target_kwh/config", "homeassistant/sensor/solcharge_device/request_answer/config",
			"homeassistant/switch/solcharge_onoff-device/forced_run/config"} {
			until(t, k+" is announced", func() bool { return v.get(k) != "" })
		}
		if got := v.get("homeassistant/switch/solcharge_onoff-device/stop/config"); got != "" {
			fail("a stop control is announced for a load whose policy allows no stop")
		}
		// The load follows the spare solar until a stop is asked of it through
		// the plain control; the refused request that follows changes nothing,
		// so the stop is still in force.
		if w := fleet.Device("device").DrawW(vclk.Now()); w < 2900 {
			fail("the load draws %.0f W on the spare solar before any request, want about 3000 W", w)
		}
		v.publish(t, "solcharge/load/device/stop/set", "ON")
		until(t, "the stop is shown held", func() bool { return v.get("solcharge/load/device/stop") == "ON" })
		advance(2 * time.Minute)
		if w := fleet.Device("device").DrawW(vclk.Now()); w > 100 {
			fail("a held stop left the load drawing %.0f W", w)
		}
		// Near-miss: one watt above what the policy allows.
		over := ask("device", `"command":"forced_run","power_w":2501,"minutes":30`)
		if over.Accepted || !strings.Contains(strings.Join(over.Reasons, "|"), "above the most allowed for device, 2500 W") {
			fail("a forced run one watt above the policy was answered %+v", over)
		}
		advance(2 * time.Minute)
		if w := fleet.Device("device").DrawW(vclk.Now()); w > 100 {
			fail("a refused forced run changed what the load does: it draws %.0f W under the held stop", w)
		}
		if got := v.get("solcharge/load/device/stop"); got != "ON" {
			fail("a refused forced run changed the held stop: %q", got)
		}
		if got := v.get("solcharge/load/device/request_answer"); !strings.HasPrefix(got, "Refused: ") || !strings.Contains(got, "2500 W") {
			fail("the load's device shows the latest answer %q, want the refusal", got)
		}
		// Boundary: exactly the allowed power is accepted and the load runs.
		ok := ask("device", `"command":"forced_run","power_w":2500,"minutes":30`)
		if !ok.Accepted {
			fail("a forced run at exactly the allowed power was answered %+v", ok)
		}
		advance(2 * time.Minute)
		if w := fleet.Device("device").DrawW(vclk.Now()); w < 2400 || w > 2500 {
			fail("the load runs at %.0f W under an accepted forced run of 2500 W", w)
		}
		until(t, "the forced run is shown held", func() bool { return v.get("solcharge/load/device/forced_run") == "ON" })
		// A redelivered id is not answered or acted on again.
		before := answers.count()
		v.publish(t, "solcharge/load/device/command", `{"id":"req-2","command":"stop"}`)
		time.Sleep(200 * time.Millisecond)
		if _, n := answers.to("req-2"); n != 1 || answers.count() != before {
			fail("an id already answered was answered again")
		}
		// An unreadable payload and one with no id are ignored.
		v.publish(t, "solcharge/load/device/command", `{"command":"stop"}`)
		v.publish(t, "solcharge/load/device/command", `stop please`)
		time.Sleep(200 * time.Millisecond)
		if answers.count() != before {
			fail("a payload with no id or that cannot be read was answered")
		}
		// OBL-USABILITY-001.C3, DEC-HA-CARD-AND-ANSWERED-COMMANDS: each answer
		// is also one event on the site's latest-answer entity, with the same
		// content; the ignored commands gave no answer and no event.
		time.Sleep(200 * time.Millisecond)
		for id, want := range map[string]answerSeen{"req-1": over, "req-2": ok} {
			ev, n := answers.event(id)
			if n != 1 || ev.Accepted != want.Accepted || strings.Join(ev.Reasons, "|") != strings.Join(want.Reasons, "|") {
				fail("the event for %s is %+v (%d of them), want the content of the answer %+v", id, ev, n, want)
			}
		}
		if ev, _ := answers.event("req-2"); ev.Type != "accepted" {
			fail("an accepted answer's event type is %q", ev.Type)
		}
		if ev, _ := answers.event("req-1"); ev.Type != "refused" {
			fail("a refused answer's event type is %q", ev.Type)
		}
		if answers.eventCount() != before {
			fail("%d events for %d answers: an ignored command fired one", answers.eventCount(), before)
		}
		// An unknown load is answered, naming it.
		unknown := ask("kettle", `"command":"stop"`)
		if unknown.Accepted || !strings.Contains(strings.Join(unknown.Reasons, "|"), `"kettle"`) {
			fail("a command to an unknown load was answered %+v", unknown)
		}
		// OBL-USABILITY-001.C3, DEC-HA-CARD-AND-ANSWERED-COMMANDS: one command of
		// each other kind, a preview, a policy change, a press of a plain control
		// and a request for an unknown load, gives one event of the matching type.
		pre := ask("device", `"command":"forced_run","power_w":2000,"minutes":30,"preview":true`)
		pol := func() answerSeen {
			id := "pol-1"
			v.publish(t, "solcharge/site/policy/command", `{"id":"`+id+`","policy":{"unknown_member":1}}`)
			for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
				if ans, n := answers.to(id); n > 0 {
					return ans
				}
			}
			fail("no answer to the policy change")
			return answerSeen{}
		}()
		time.Sleep(200 * time.Millisecond)
		for _, c := range []struct {
			what, id, want string
		}{
			{"a preview", pre.ID, "preview"}, {"a policy change", pol.ID, "refused"}, {"an unknown load", unknown.ID, "refused"},
		} {
			if ev, n := answers.event(c.id); n != 1 || ev.Type != c.want {
				fail("%s gave %d events, the last of type %q, want one of %q", c.what, n, ev.Type, c.want)
			}
		}
		if !pre.Preview {
			fail("a preview was answered %+v", pre)
		}
		if pol.Accepted {
			fail("a policy change with an unknown member was accepted: %+v", pol)
		}
		presses := 0
		answers.mu.Lock()
		for _, e := range answers.events {
			if strings.HasPrefix(e.ID, "press-") {
				presses++
				if e.Type != "accepted" && e.Type != "refused" {
					fail("the plain control's event %q has type %q", e.ID, e.Type)
				}
			}
		}
		answers.mu.Unlock()
		if presses != 1 {
			fail("%d events for the one press of a plain control, want 1", presses)
		}
		// Undo from the plain control: the forced run's switch off withdraws it
		// and the load goes back to the spare solar.
		v.publish(t, "solcharge/load/device/forced_run/set", "OFF")
		until(t, "the forced run is shown withdrawn", func() bool { return v.get("solcharge/load/device/forced_run") == "OFF" })
		advance(2 * time.Minute)
		if w := fleet.Device("device").DrawW(vclk.Now()); w < 2900 {
			fail("after the forced run was withdrawn the load draws %.0f W, want the spare solar's 3000 W", w)
		}
	}
	var out bytes.Buffer
	errOut := &safeBuf{}
	if code := run([]string{"simulate", path}, &out, errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	for _, f := range failures {
		t.Errorf("%s", f)
	}
	if _, n := answers.to("before-start"); n != 0 {
		t.Errorf("a request retained before the program started was answered")
	}
	if t.Failed() {
		t.Logf("%s", errOut.String())
	}
}
