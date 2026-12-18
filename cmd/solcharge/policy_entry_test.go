package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/Resident-X/solcharge/internal/broker/brokertest"
)

// latest is the newest payload on each topic of some filters, as a reader of
// the broker sees it; it never holds a message back.
type latest struct {
	mu sync.Mutex
	m  map[string]string
}

func watchTopics(t *testing.T, b *brokertest.Broker, filters ...string) *latest {
	t.Helper()
	l := &latest{m: map[string]string{}}
	c := mqtt.NewClient(mqtt.NewClientOptions().AddBroker(b.URL).SetClientID("policy-watch").SetCleanSession(true))
	if tok := c.Connect(); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatal("the watcher cannot connect")
	}
	t.Cleanup(func() { c.Disconnect(100) })
	for _, f := range filters {
		tok := c.Subscribe(f, 1, func(_ mqtt.Client, m mqtt.Message) {
			l.mu.Lock()
			l.m[m.Topic()] = string(m.Payload())
			l.mu.Unlock()
		})
		if !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
			t.Fatal("the watcher cannot subscribe")
		}
	}
	return l
}

func (l *latest) get(topic string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.m[topic]
}

// The policy entry is proven through the whole program: the control mode on the
// release rig with the charger and the bridged profile heater, a real test
// broker, a virtual clock, and a simulated site whose solar the walk scripts.
// Every change is a message on the site's policy command topic; every reading
// is of the broker's topics, the loads' own draws or the state file.

const (
	policyTopic = "solcharge/site/policy/command"
	allDays     = `"days":["mon","tue","wed","thu","fri","sat","sun"],"from":"00:00","until":"00:00"`
)

// filePolicy is the standing policy the configuration file carries: a
// surplus-only demand for each load, the charger first.
const filePolicy = `
standing_policy:
  demands:
    - name: charge
      load: charger
      days: [mon, tue, wed, thu, fri, sat, sun]
      from: "00:00"
      until: "00:00"
    - name: hot
      load: heater
      days: [mon, tue, wed, thu, fri, sat, sun]
      from: "00:00"
      until: "00:00"
  priority:
    - {load: charger, demand: charge}
    - {load: heater, demand: hot}
`

// policyJSON is a policy document of the two surplus-only demands with the
// given priority list and extra top-level members.
func policyJSON(priority, extra string) string {
	return `{` + extra + `"demands":[{"name":"charge","load":"charger",` + allDays + `},{"name":"hot","load":"heater",` + allDays + `}],"priority":[` + priority + `]}`
}

const (
	chargerFirst = `{"load":"charger","demand":"charge"},{"load":"heater","demand":"hot"}`
	heaterFirst  = `{"load":"heater","demand":"hot"},{"load":"charger","demand":"charge"}`
)

// policyWalk is a run of the program a walk sends policy changes to.
type policyWalk struct {
	t       *testing.T
	r       *relRig
	answers *answerLog
	view    *latest
	n       int
}

// newPolicyWalk is the two-load rig with the file's standing policy, the
// loads commissioned.
func newPolicyWalk(t *testing.T, file string) *policyWalk {
	t.Helper()
	r := twoLoads(t, nil, nil)
	b, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	// The rig's own import limit is lifted, as the unattended day lifts it.
	text := strings.Replace(string(b), "  import_limit_w: 500\n", "  import_limit_w: 0\n", 1)
	if err := os.WriteFile(r.path, []byte(text+file), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &policyWalk{t: t, r: r, answers: collectAnswers(t, r.b), view: watchTopics(t, r.b, "solcharge/site/policy", "solcharge/site/policy/source", "solcharge/load/+/+", "homeassistant/+/+/+/config")}
	r.solar = func(time.Time) float64 { return 0 }
	if code, out := r.commission(); code != exitOK {
		t.Fatalf("the commissioning check did not pass: exit %d\n%s", code, out)
	}
	r.step = 2 * time.Second
	return w
}

// send publishes a command carrying id and the body, and waits for its answer.
func (w *policyWalk) send(id, body string) answerSeen {
	w.t.Helper()
	_, was := w.answers.to(id)
	w.r.b.Publish(w.t, policyTopic, []byte(`{"id":"`+id+`",`+body+`}`), false)
	return w.wait(id, was)
}

// change sends a whole policy under a fresh id and waits for the answer.
func (w *policyWalk) change(doc string) answerSeen {
	w.t.Helper()
	w.n++
	return w.send(fmt.Sprintf("policy-%d", w.n), `"policy":`+doc)
}

// wait is the answer to the id once there are more than was of them.
func (w *policyWalk) wait(id string, was int) answerSeen {
	w.t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if a, n := w.answers.to(id); n > was {
			w.r.settle()
			return a
		}
	}
	w.t.Fatalf("no answer to %s", id)
	return answerSeen{}
}

// run plays the script in a run of the program.
func (w *policyWalk) run(script func()) string {
	w.t.Helper()
	code, log, _ := w.r.control(script)
	if code != exitOK {
		w.t.Fatalf("the program exited %d:\n%s", code, log)
	}
	return log
}

// drawsOver are the charger's and the heater's draw at the end of a stretch of
// d, after it has settled.
func (w *policyWalk) drawsAfter(d time.Duration) (charger, heater float64) {
	w.r.advance(d)
	now := w.r.vclk.Now()
	return w.r.cp.DrawW(now), w.r.heaterDrawW(now)
}

func within(got, want, tol float64) bool { return got >= want-tol && got <= want+tol }

const (
	equalGroup    = `{"group":[{"load":"charger","demand":"charge"},{"load":"heater","demand":"hot"}]}`
	weightedGroup = `{"group":[{"load":"charger","demand":"charge","weight":1},{"load":"heater","demand":"hot","weight":2}]}`
)

// idle is a stretch with no solar, long enough for both loads to have stopped.
func (w *policyWalk) idle() {
	w.r.solar = func(time.Time) float64 { return 0 }
	w.r.advance(5 * time.Minute)
}

// solarOf has the simulated site generate watts, which less the house's 400 W
// is the surplus.
func (w *policyWalk) solarOf(watts float64) { w.r.solar = func(time.Time) float64 { return watts } }

// JRN-SET-POLICY-001.C8: the owner orders demands, lets them share a rank and
// weights the shares, and the allocator follows at the next decision, without a
// restart. Positive: a reorder made while both loads are stopped gives the
// first listed the surplus that covers one load; two loads put into one group
// share the spare surplus equally, and after a weight of 2 on one, by weight.
// Near-miss: with surplus for both, a reorder changes no command. Boundary:
// surplus exactly covering both members' minimums is shared exactly.
func TestPolicyOrderGroupsAndWeightsReachTheAllocator(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
	w := newPolicyWalk(t, filePolicy)
	var failures []string
	fail := func(f string, a ...any) { failures = append(failures, fmt.Sprintf(f, a...)) }
	accepted := func(what, doc string) {
		if a := w.change(doc); !a.Accepted {
			fail("%s: the change was answered %+v", what, a)
		}
	}
	w.run(func() {
		w.r.pubOn = true
		// Positive: the heater listed first takes the 3100 W that covers one load.
		w.idle()
		accepted("heater first", policyJSON(heaterFirst, ""))
		w.solarOf(3500)
		if c, h := w.drawsAfter(4 * time.Minute); h < 1900 || c > 100 {
			fail("heater first: the charger draws %.0f W and the heater %.0f W, want the heater served first", c, h)
		}
		// Equal group: the heater's equal share of the 3600 W is less than its
		// 2000 W, so it is unserved and the charger takes it all.
		w.idle()
		accepted("equal group", policyJSON(equalGroup, ""))
		w.solarOf(4000)
		eqC, eqH := w.drawsAfter(4 * time.Minute)
		t.Logf("equal group: charger %.0f heater %.0f", eqC, eqH)
		// Weighted group.
		w.idle()
		accepted("weighted group", policyJSON(weightedGroup, ""))
		w.solarOf(4000)
		wC, wH := w.drawsAfter(4 * time.Minute)
		t.Logf("weighted group: charger %.0f heater %.0f", wC, wH)
		if !(wH >= 1900) || wH <= eqH+500 {
			fail("a weight of 2 on the heater left the heater at %.0f W (equal: %.0f W)", wH, eqH)
		}
		// Boundary: at 4000 W of solar the surplus (3600 W) covers both
		// members' minimums, the charger's 1380 W and the heater's 2000 W, with
		// what the program needs to start the charger beside the running heater;
		// at 3950 W it does not cover the charger's.
		const both = 4000
		w.idle()
		w.solarOf(both - 50)
		uC, uH := w.drawsAfter(4 * time.Minute)
		if uC > 100 || uH < 1900 {
			fail("50 W under both minimums gave the charger %.0f W and the heater %.0f W, want the heater only", uC, uH)
		}
		w.idle()
		w.solarOf(both)
		bC, bH := w.drawsAfter(4 * time.Minute)
		if !within(bC, 1380, 120) || !within(bH, 2000, 60) {
			fail("surplus exactly covering both minimums gave the charger %.0f W and the heater %.0f W", bC, bH)
		}
		// Near-miss: with surplus for both, a reorder changes no command.
		w.solarOf(9000)
		c, h := w.drawsAfter(4 * time.Minute)
		accepted("plain reorder", policyJSON(chargerFirst, ""))
		c2, h2 := w.drawsAfter(2 * time.Minute)
		if !within(c2, c, 200) || !within(h2, h, 50) || h < 1900 {
			fail("a reorder of two demands that never compete moved the draws from %.0f/%.0f W to %.0f/%.0f W", c, h, c2, h2)
		}
	})
	for _, f := range failures {
		t.Error(f)
	}
}

// quiet waits a moment of real time and reports whether any more answers were
// published than before: for a command the program ignores.
func (w *policyWalk) answeredMoreThan(n int) bool {
	time.Sleep(300 * time.Millisecond)
	w.r.settle()
	return w.answers.count() > n
}

// untilTopic waits for a topic of the watcher to hold a payload that satisfies ok.
func (w *policyWalk) untilTopic(topic string, ok func(string) bool) string {
	w.t.Helper()
	var got string
	until(w.t, topic, func() bool { got = w.view.get(topic); return ok(got) })
	return got
}

// SOL-HA-POLICY-ENTRY.C2, .C4, .C5 through REQ-BATTERY-DRAW-001.C5's checker, OBL-SAFETY-001.C14:
// a change is checked by the installation configuration's checker and a
// refused one names every problem, changes nothing and consumes its id; the
// policy in force is published whole, in the shape the command takes, and
// follows each accepted change; a command retained before the program started,
// a redelivered id, an unreadable payload and one with no id get no answer and
// change nothing.
func TestPolicyChangeIsCheckedAnsweredAndPublished(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
	w := newPolicyWalk(t, filePolicy)
	// A change retained on the broker before the program starts.
	w.r.b.Publish(t, policyTopic, []byte(`{"id":"before-start","policy":`+policyJSON(heaterFirst, "")+`}`), true)
	var failures []string
	fail := func(f string, a ...any) { failures = append(failures, fmt.Sprintf(f, a...)) }
	w.run(func() {
		w.r.pubOn = true
		doc := w.untilTopic("solcharge/site/policy", func(s string) bool { return s != "" })
		if !strings.Contains(doc, `"priority":[{"demand":"charge","load":"charger"},{"demand":"hot","load":"heater"}]`) {
			fail("the policy in force at start is not the file's: %s", doc)
		}
		if src := w.view.get("solcharge/site/policy/source"); src != "the installation configuration" {
			fail("the policy's source at start is %q", src)
		}
		w.solarOf(3500)
		if c, h := w.drawsAfter(4 * time.Minute); c < 2500 || h > 100 {
			fail("the retained change was acted on: the charger draws %.0f W and the heater %.0f W", c, h)
		}
		if _, n := w.answers.to("before-start"); n != 0 {
			fail("a change retained before the program started was answered")
		}
		// Refused: a weight of zero, named; nothing changes and the id is free.
		zero := strings.Replace(policyJSON(`{"group":[{"load":"charger","demand":"charge","weight":0},{"load":"heater","demand":"hot"}]}`, ""), "", "", 1)
		a := w.send("c-1", `"policy":`+zero)
		if a.Accepted || !strings.Contains(strings.Join(a.Reasons, "|"), "weight") {
			fail("a weight of zero was answered %+v", a)
		}
		// Two problems are both named: a demand left out and an unknown load.
		two := `{"peak_import_cap_w":-5,"demands":[{"name":"charge","load":"kettle",` + allDays + `},{"name":"hot","load":"heater",` + allDays + `}],"priority":[{"load":"heater","demand":"hot"}]}`
		a = w.send("c-2", `"policy":`+two)
		if a.Accepted || len(a.Reasons) < 2 || !strings.Contains(strings.Join(a.Reasons, "|"), "kettle") || !strings.Contains(strings.Join(a.Reasons, "|"), "peak_import_cap_w") {
			fail("a policy with two problems was answered %+v", a)
		}
		a = w.send("c-3", `"policy":{"peak_import_cap_w":-1}`)
		if a.Accepted || !strings.Contains(strings.Join(a.Reasons, "|"), "peak_import_cap_w") {
			fail("a negative cap was answered %+v", a)
		}
		a = w.send("c-4", `"policy":{"demands":[{"name":"x","load":"charger","days":["mon"],"from":"00:00","until":"23:00","minimum_power_w":99999}],"priority":[{"load":"charger","demand":"x"}]}`)
		if a.Accepted || !strings.Contains(strings.Join(a.Reasons, "|"), "99999") {
			fail("a minimum beyond the load's hard limit was answered %+v", a)
		}
		if doc := w.view.get("solcharge/site/policy"); !strings.Contains(doc, `"priority":[{"demand":"charge","load":"charger"},{"demand":"hot","load":"heater"}]`) {
			fail("a refused change altered the policy in force: %s", doc)
		}
		if c, h := w.drawsAfter(2 * time.Minute); c < 2500 || h > 100 {
			fail("a refused change moved the loads: the charger draws %.0f W and the heater %.0f W", c, h)
		}
		// The refused id is free: the same id, corrected, is judged afresh. The
		// smallest weight the checker takes is any above zero.
		tiny := policyJSON(`{"group":[{"load":"charger","demand":"charge","weight":1e-9},{"load":"heater","demand":"hot"}]}`, "")
		if a = w.send("c-1", `"policy":`+tiny); !a.Accepted {
			fail("a corrected resend under a refused id was answered %+v", a)
		}
		// Accepted: the policy in force is published whole, as it was sent.
		a = w.send("c-5", `"policy":`+policyJSON(heaterFirst, `"peak_import_cap_w":6000,`))
		if !a.Accepted {
			fail("a valid change was answered %+v", a)
		}
		doc = w.untilTopic("solcharge/site/policy", func(s string) bool { return strings.Contains(s, `"peak_import_cap_w":6000`) })
		if !strings.Contains(doc, `"priority":[{"demand":"hot","load":"heater"},{"demand":"charge","load":"charger"}]`) || strings.Contains(doc, `"id"`) {
			fail("the policy published after a change is %s", doc)
		}
		if src := w.untilTopic("solcharge/site/policy/source", func(s string) bool { return s != "" }); src != "the owner's last accepted change" {
			fail("the source after a change is %q", src)
		}
		// What is published is what can be sent back.
		var back struct {
			Policy json.RawMessage `json:"policy"`
		}
		if json.Unmarshal([]byte(doc), &back) != nil {
			t.Fatalf("the published policy is not JSON: %s", doc)
		}
		if a = w.send("c-6", `"policy":`+string(back.Policy)); !a.Accepted {
			fail("the published policy sent back was answered %+v", a)
		}
		// Ignored: a redelivered id, an unreadable payload, one with no id.
		n := w.answers.count()
		w.r.b.Publish(t, policyTopic, []byte(`{"id":"c-5","policy":`+policyJSON(chargerFirst, "")+`}`), false)
		w.r.b.Publish(t, policyTopic, []byte(`not json`), false)
		w.r.b.Publish(t, policyTopic, []byte(`{"policy":`+policyJSON(chargerFirst, "")+`}`), false)
		if w.answeredMoreThan(n) {
			fail("a redelivered id, an unreadable payload or one with no id was answered")
		}
		if doc := w.view.get("solcharge/site/policy"); !strings.Contains(doc, `"priority":[{"demand":"hot","load":"heater"}`) {
			fail("an ignored command changed the policy: %s", doc)
		}
	})
	for _, f := range failures {
		t.Error(f)
	}
}
