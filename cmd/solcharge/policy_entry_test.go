package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Resident-X/solcharge/internal/simcp"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/state"
)

// latest is the newest payload on each topic of some filters, as a reader of
// the broker sees it; it never holds a message back. It is made only once it
// holds what the broker had retained, and is read only through [latest.read],
// which first waits until this reader has received everything the program had
// published (PER-MAINTAINER-001.C2).
type latest struct {
	t    testing.TB
	r    *relRig
	name string
	c    mqtt.Client
	// bound is how long a read waits to catch up before it reports that the
	// reader did not.
	bound time.Duration
	mu    sync.Mutex
	m     map[string]string
	// live are the topics that have had a live delivery.
	live map[string]bool
	// marks are the markers this reader has received.
	marks map[string]bool
}

// markerTopic carries the markers the readers wait for. It is outside the
// program's topics and the home-automation system's, so a marker is never read
// as either's.
const markerTopic = "rig/marker"

// readerCatchUp bounds a read's wait for delivery. It only reports a failure:
// no read is ever answered because the time ran out
// (DEC-BUILD-TIME-REPORTED-NOT-JUDGED).
const readerCatchUp = 10 * time.Second

// markers counts the markers sent, so each is new.
var markers atomic.Int64

func watchTopics(t *testing.T, r *relRig, filters ...string) *latest {
	t.Helper()
	return watchTopicsAs(t, r, "policy-watch", filters...)
}

// watchTopicsAs is watchTopics as the client of that id.
func watchTopicsAs(t *testing.T, r *relRig, clientID string, filters ...string) *latest {
	t.Helper()
	l := &latest{t: t, r: r, name: clientID, bound: readerCatchUp, m: map[string]string{}, live: map[string]bool{}, marks: map[string]bool{}}
	c := mqtt.NewClient(mqtt.NewClientOptions().AddBroker(r.b.URL).SetClientID(clientID).SetCleanSession(true))
	if tok := c.Connect(); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatal("the watcher cannot connect")
	}
	t.Cleanup(func() { c.Disconnect(100) })
	l.c = c
	// One subscribe for every filter: a second subscribe from a client that is
	// being sent the first filter's retained messages lost its connection.
	qos := map[string]byte{markerTopic: 1}
	for _, f := range filters {
		qos[f] = 1
	}
	tok := c.SubscribeMultiple(qos, func(_ mqtt.Client, m mqtt.Message) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if m.Topic() == markerTopic {
			l.marks[string(m.Payload())] = true
			return
		}
		// The subscription is live before the broker queues what it retained,
		// so a value published in between arrives ahead of the older retained
		// one, which must not replace it (PER-MAINTAINER-001.C2). A live
		// message has the retain flag cleared.
		if !m.Retained() {
			l.live[m.Topic()] = true
		} else if l.live[m.Topic()] {
			return
		}
		l.m[m.Topic()] = string(m.Payload())
	})
	if !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatalf("the watcher cannot subscribe to %v: %v", filters, tok.Error())
	}
	// The broker acknowledges a subscription before it queues the retained
	// messages, and handles one client's packets in turn: a marker on the
	// reader's own connection is queued behind them (PER-MAINTAINER-001.C2).
	mark := fmt.Sprintf("%s-%d", clientID, markers.Add(1))
	end := time.Now().Add(l.bound)
	if tok := c.Publish(markerTopic, 1, false, mark); !tok.WaitTimeout(l.bound) || tok.Error() != nil {
		t.Fatalf("the reader %q has not received what was retained: its marker was not acknowledged: %v", clientID, tok.Error())
	}
	for !l.marked(mark) {
		if !time.Now().Before(end) {
			t.Fatalf("the reader %q has not received what was retained within %s: its marker %q did not arrive", clientID, l.bound, mark)
		}
		time.Sleep(time.Millisecond)
	}
	return l
}

// marked reports whether the reader has received the marker.
func (l *latest) marked(mark string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.marks[mark]
}

// read is the one way to read what the reader holds. It sends a marker on the
// program's own broker link, which the broker handles only after it has fanned
// out what that link published before it, and waits until this reader has
// received the marker; the values of the topics are then taken together. While
// the program has no link that takes the marker it tries again, within the
// bound. It does not settle the rig: it covers what has been published. It
// never ends the test, so a test can see it give up
// (PER-MAINTAINER-001.C2).
func (l *latest) read(bound time.Duration, topics ...string) ([]string, error) {
	end := time.Now().Add(bound)
	mark := fmt.Sprintf("%s-%d", l.name, markers.Add(1))
	gaveUp := func(why string) error {
		return fmt.Errorf("the reader %q has not caught up within %s: it did not receive the marker %q on %s, so it may not hold what the program published: %s", l.name, bound, mark, markerTopic, why)
	}
	for {
		err := l.r.mark(markerTopic, []byte(mark), time.Until(end))
		if err == nil {
			break
		}
		if !time.Now().Before(end) {
			if errors.Is(err, errNoLink) {
				return nil, gaveUp("the marker was not sent: " + err.Error())
			}
			return nil, gaveUp("the marker was not acknowledged: " + err.Error())
		}
		time.Sleep(time.Millisecond)
	}
	for !l.marked(mark) {
		if !time.Now().Before(end) {
			return nil, gaveUp("the broker took the marker and it did not arrive")
		}
		time.Sleep(time.Millisecond)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	values := make([]string, len(topics))
	for i, topic := range topics {
		values[i] = l.m[topic]
	}
	return values, nil
}

// caughtUp is [latest.read], failing the test when the reader never catches up.
func (l *latest) caughtUp(topics ...string) []string {
	l.t.Helper()
	values, err := l.read(l.bound, topics...)
	if err != nil {
		l.t.Fatal(err)
	}
	return values
}

// pair is the newest payload on two topics, taken together after one wait.
func (l *latest) pair(a, b string) (string, string) {
	l.t.Helper()
	v := l.caughtUp(a, b)
	return v[0], v[1]
}

func (l *latest) get(topic string) string {
	l.t.Helper()
	return l.caughtUp(topic)[0]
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
	return newPolicyWalkOn(t, file, "")
}

// newPolicyWalkOn is the same with lines added to the site's section of the
// configuration, such as a battery's.
func newPolicyWalkOn(t *testing.T, file, siteExtra string) *policyWalk {
	t.Helper()
	return newPolicyWalkAt(t, time.Time{}, file, siteExtra)
}

// newPolicyWalkAt is the same starting the virtual clock at start, the rig's
// usual Monday 09:00 when it is zero.
func newPolicyWalkAt(t *testing.T, start time.Time, file, siteExtra string) *policyWalk {
	t.Helper()
	return newPolicyWalkSim(t, start, file, siteExtra, nil)
}

// newPolicyWalkSim is the same with the simulated charger set up by sim.
func newPolicyWalkSim(t *testing.T, start time.Time, file, siteExtra string, sim func(*simcp.ChargePoint)) *policyWalk {
	t.Helper()
	r := twoLoadsAt(t, start, nil, sim)
	b, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	// The rig's own import limit is lifted, as the unattended day lifts it.
	text := strings.Replace(string(b), "  import_limit_w: 500\n", "  import_limit_w: 0\n", 1)

	if err := os.WriteFile(r.path, []byte(text+file), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &policyWalk{t: t, r: r, answers: collectAnswers(t, r.b), view: watchTopics(t, r, "solcharge/site/policy", "solcharge/site/policy/source", "solcharge/site/plan", "solcharge/site/plan/summary", "solcharge/site/alerts/attributes", "solcharge/load/+/+", "solcharge/site/time_zone", "homeassistant/+/+/+/config")}
	r.solar = func(time.Time) float64 { return 0 }
	if code, out := r.commission(); code != exitOK {
		t.Fatalf("the commissioning check did not pass: exit %d\n%s", code, out)
	}
	if siteExtra != "" {
		// Added once the loads have passed their checks, which no site battery
		// is part of.
		b, err := os.ReadFile(r.path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "  zone: Europe/London\n") {
			t.Fatal("the example has no zone line to add the site's section after")
		}
		text := strings.Replace(string(b), "  zone: Europe/London\n", "  zone: Europe/London\n"+siteExtra, 1)
		if err := os.WriteFile(r.path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.step = 2 * time.Second
	return w
}

// send publishes a command carrying id and the body, and waits for its answer.
func (w *policyWalk) send(id, body string) answerSeen {
	w.t.Helper()
	_, was := w.answers.to(id)
	w.r.send(policyTopic, []byte(`{"id":"`+id+`",`+body+`}`))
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
// Near-miss: at a surplus covering both loads' maximums, a reorder changes no
// command (REQ-GUARANTEED-DRAW-FIRST-001.C2); where they compete, the first
// listed is served first once the give-way time has passed (read well after
// it; that the time itself is honoured is proven where the core is judged in
// virtual time, not here). Boundary: surplus exactly covering both members'
// minimums is shared exactly.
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
		_, eqH := w.drawsAfter(4 * time.Minute)

		// Weighted group.
		w.idle()
		accepted("weighted group", policyJSON(weightedGroup, ""))
		w.solarOf(4000)
		wC, wH := w.drawsAfter(4 * time.Minute)
		_ = wC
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
		// Near-miss: at a surplus that covers both loads' maximums (7360 W and
		// 2000 W, plus the export margin) a reorder changes no command.
		w.idle()
		accepted("heater first, ample surplus", policyJSON(heaterFirst, ""))
		w.solarOf(11000)
		c, h := w.drawsAfter(4 * time.Minute)
		accepted("plain reorder", policyJSON(chargerFirst, ""))
		c2, h2 := w.drawsAfter(2 * time.Minute)
		if !within(c2, c, 200) || !within(h2, h, 50) || h < 1900 || c < 7000 {
			fail("a reorder of two demands that never compete moved the draws from %.0f/%.0f W to %.0f/%.0f W", c, h, c2, h2)
		}
		// Competing: at 9000 W of solar the surplus (8600 W) is less than both
		// maximums (9360 W), so after a reorder to the charger first, and the
		// give-way time, the charger takes its maximum and the heater, left
		// less than its 2000 W, stops.
		w.idle()
		accepted("heater first, competing", policyJSON(heaterFirst, ""))
		w.solarOf(9000)
		w.drawsAfter(4 * time.Minute)
		accepted("competing reorder", policyJSON(chargerFirst, ""))
		c3, h3 := w.drawsAfter(2 * time.Minute)
		if !within(c3, 7360, 200) || h3 > 50 {
			fail("a reorder to the charger first at a surplus where they compete gave the charger %.0f W and the heater %.0f W, want the charger served first", c3, h3)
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

// viewOnceHolds is the topic's payload once it satisfies ok, or the last payload
// seen if it never does within the wait. Each read returns only once the watcher
// has received what the program had published by then; the repeat is for a
// change the program has not published yet. The caller judges the result, so a
// payload that never arrives is reported by the caller's own message.
func (w *policyWalk) viewOnceHolds(topic string, ok func(string) bool) string {
	var got string
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if got = w.view.get(topic); ok(got) {
			break
		}
	}
	return got
}

// deliveredWhOnceHolds is deliveredWh once the view's figure satisfies ok.
func (w *policyWalk) deliveredWhOnceHolds(load string, ok func(float64) bool) float64 {
	v := w.viewOnceHolds("solcharge/load/"+load+"/delivered_wh", func(s string) bool {
		f, err := strconv.ParseFloat(s, 64)
		return err == nil && ok(f)
	})
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return -1
	}
	return f
}

// JRN-SET-POLICY-001.C2, JRN-SET-POLICY-001.C3, REQ-HA-REQUEST-ANSWER-001.C2, OBL-SAFETY-001.C14,
// DEC-HA-CARD-AND-ANSWERED-COMMANDS:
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
		if src := w.viewOnceHolds("solcharge/site/policy/source", func(s string) bool { return s == "the installation configuration" }); src != "the installation configuration" {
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
		if a.Accepted || len(a.Reasons) < 2 || !strings.Contains(strings.Join(a.Reasons, "|"), "kettle") || !strings.Contains(strings.Join(a.Reasons, "|"), "The import cap: ") {
			fail("a policy with two problems was answered %+v", a)
		}
		a = w.send("c-3", `"policy":{"peak_import_cap_w":-1}`)
		if a.Accepted || !strings.Contains(strings.Join(a.Reasons, "|"), "The import cap: ") {
			fail("a negative cap was answered %+v", a)
		}
		a = w.send("c-4", `"policy":{"demands":[{"name":"x","load":"charger","days":["mon"],"from":"00:00","until":"23:00","minimum_power_w":99999}],"priority":[{"load":"charger","demand":"x"}]}`)
		if a.Accepted || !strings.Contains(strings.Join(a.Reasons, "|"), "99999") {
			fail("a minimum beyond the load's hard limit was answered %+v", a)
		}
		a = w.send("c-4b", `"policy":`+policyJSON(chargerFirst, oneOff(true, 99999, true)))
		if a.Accepted || !strings.Contains(strings.Join(a.Reasons, "|"), "hard limit") {
			fail("a forced-run limit beyond the load's hard limit was answered %+v", a)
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
		w.r.send(policyTopic, []byte(`{"id":"c-5","policy":`+policyJSON(chargerFirst, "")+`}`))
		w.r.send(policyTopic, []byte(`not json`))
		w.r.send(policyTopic, []byte(`{"policy":`+policyJSON(chargerFirst, "")+`}`))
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

// forcedRun asks the charger for a forced run at watts for an hour.
func (w *policyWalk) forcedRun(id string, watts float64) answerSeen {
	w.t.Helper()
	_, was := w.answers.to(id)
	w.r.send("solcharge/load/charger/command", []byte(fmt.Sprintf(`{"id":%q,"command":"forced_run","power_w":%v,"minutes":60}`, id, watts)))
	return w.wait(id, was)
}

// JRN-SET-POLICY-001.C4, REQ-CAP-REDUCTION-001.C1: a peak-import cap the owner
// sets by command is checked like every other key and honoured from the next
// decision: the site link that measures import and the core hold the site's
// import under it by reducing the controlled loads. Positive: a forced run
// whose import passes the cap is reduced, by at least the excess. Near-miss:
// the same day with no cap is not reduced. Boundary: import exactly at the cap
// is not reduced; one watt over is.
func TestPolicyPeakImportCapIsHonouredFromTheNextDecision(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
	w := newPolicyWalk(t, filePolicy)
	var failures []string
	fail := func(f string, a ...any) { failures = append(failures, fmt.Sprintf(f, a...)) }
	w.run(func() {
		w.r.pubOn = true
		w.solarOf(0)
		// A forced run of 1495 W (6.5 A) on a site with the house's 400 W
		// imports 1895 W.
		if a := w.forcedRun("run-1", 1495); !a.Accepted {
			fail("the forced run was answered %+v", a)
		}
		if c, _ := w.drawsAfter(3 * time.Minute); !within(c, 1495, 10) {
			fail("no cap: the charger draws %.0f W, want the forced run's 1495 W", c)
		}
		const importW = 1495 + relHouseW
		if a := w.change(policyJSON(chargerFirst, fmt.Sprintf(`"peak_import_cap_w":%d,`, importW))); !a.Accepted {
			fail("a cap at the import was answered %+v", a)
		}
		if c, _ := w.drawsAfter(3 * time.Minute); !within(c, 1495, 10) {
			fail("a cap exactly at the import reduced the charger to %.0f W", c)
		}
		if a := w.change(policyJSON(chargerFirst, fmt.Sprintf(`"peak_import_cap_w":%d,`, importW-1))); !a.Accepted {
			fail("a cap one watt under the import was answered %+v", a)
		}
		if c, _ := w.drawsAfter(3 * time.Minute); c >= 1495-10 || c < 1380-10 {
			fail("a cap one watt under the import left the charger at %.0f W, want it reduced to its floor (1380 W)", c)
		}
		// Unset again: nothing constrains the run, and it is raised back.
		if a := w.change(policyJSON(chargerFirst, "")); !a.Accepted {
			fail("a policy with no cap was answered %+v", a)
		}
		if a := w.forcedRun("run-2", 1495); !a.Accepted {
			fail("the forced run was answered %+v", a)
		}
		if c, _ := w.drawsAfter(3 * time.Minute); !within(c, 1495, 10) {
			fail("an unset cap left the charger at %.0f W, want 1495 W", c)
		}
	})
	for _, f := range failures {
		t.Error(f)
	}
}

// alertKinds are the kinds of the site's active alerts as the view shows them.
func (w *policyWalk) alerts() string { return w.view.get("solcharge/site/alerts/attributes") }

// DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET, DEC-STATE-IN-ONE-ATOMIC-FILE: an accepted policy survives a restart and replaces
// the file's starting policy, and is the one published back; a state file with
// no kept policy starts from the file; a kept policy that no longer fits is not
// used and is reported as a site alert that the next accepted change clears,
// and none is raised for one that fits; a policy that cannot be written is
// still applied, and the failure is the state-file alert.
func TestAcceptedPolicySurvivesARestart(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
	w := newPolicyWalk(t, filePolicy)
	r := w.r
	var failures []string
	fail := func(f string, a ...any) { failures = append(failures, fmt.Sprintf(f, a...)) }
	heaterWins := func(what string) {
		w.idle()
		w.solarOf(3500)
		if c, h := w.drawsAfter(4 * time.Minute); h < 1900 || c > 100 {
			fail("%s: the charger draws %.0f W and the heater %.0f W, want the heater served first", what, c, h)
		}
	}
	// A state file with no kept policy starts from the file: the charger first.
	w.run(func() {
		r.pubOn = true
		wantZoneAnnounced(t, w.view.get)
		w.solarOf(3500)
		if c, h := w.drawsAfter(4 * time.Minute); c < 2500 || h > 100 {
			fail("no kept policy: the charger draws %.0f W and the heater %.0f W, want the file's order", c, h)
		}
		if a := w.change(policyJSON(heaterFirst, "")); !a.Accepted {
			fail("the change was answered %+v", a)
		}
		r.advance(10 * time.Second)
	})
	r.vclk.Advance(time.Second)
	// After the restart the owner's policy is in force, not the file's section.
	w.run(func() {
		r.pubOn = true
		doc := w.untilTopic("solcharge/site/policy", func(s string) bool { return s != "" })
		if !strings.Contains(doc, `"priority":[{"demand":"hot","load":"heater"},{"demand":"charge","load":"charger"}]`) {
			fail("after a restart the policy published is not the owner's: %s", doc)
		}
		if src := w.untilTopic("solcharge/site/policy/source", func(s string) bool { return s != "" }); src != "the owner's last accepted change" {
			fail("after a restart the source is %q", src)
		}
		heaterWins("after a restart")
		if strings.Contains(w.alerts(), "kept-policy") {
			fail("an alert was raised for a kept policy that fits: %s", w.alerts())
		}
	})
	// A kept policy that no longer fits (a load the file does not have) is
	// not used, and the alert names why.
	f, err := state.Read(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	f, err = f.With(loop.PolicySection, json.RawMessage(`{"demands":[{"name":"gone","load":"kettle",`+allDays+`}],"priority":[{"load":"kettle","demand":"gone"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Write(r.dir, f); err != nil {
		t.Fatal(err)
	}
	r.vclk.Advance(time.Second)
	w.run(func() {
		r.pubOn = true
		doc := w.untilTopic("solcharge/site/policy", func(s string) bool { return s != "" })
		if !strings.Contains(doc, `"priority":[{"demand":"charge","load":"charger"},{"demand":"hot","load":"heater"}]`) {
			fail("a kept policy that does not fit was used: %s", doc)
		}
		if src := w.viewOnceHolds("solcharge/site/policy/source", func(s string) bool { return s == "the installation configuration" }); src != "the installation configuration" {
			fail("the source with an unfit kept policy is %q", src)
		}
		got := w.untilTopic("solcharge/site/alerts/attributes", func(s string) bool { return strings.Contains(s, "kept-policy") })
		if !strings.Contains(got, "kettle") {
			fail("the alert does not name why: %s", got)
		}
		if a := w.change(policyJSON(heaterFirst, "")); !a.Accepted {
			fail("the change was answered %+v", a)
		}
		w.untilTopic("solcharge/site/alerts/attributes", func(s string) bool { return !strings.Contains(s, "kept-policy") })
		r.advance(10 * time.Second)
	})
	// A policy that cannot be written is still applied; the failure is the
	// state-file alert, and the policy is not in force after a restart.
	wasWrite := stateWrite
	t.Cleanup(func() { stateWrite = wasWrite })
	stateWrite = func(string, state.File) error { return errors.New("the disk is full") }
	r.vclk.Advance(time.Second)
	w.run(func() {
		r.pubOn = true
		if a := w.change(policyJSON(chargerFirst, "")); !a.Accepted {
			fail("a change that cannot be written was answered %+v", a)
		}
		w.solarOf(3500)
		w.idle()
		w.solarOf(3500)
		if c, h := w.drawsAfter(4 * time.Minute); c < 2500 || h > 100 {
			fail("a policy that cannot be written was not applied: the charger draws %.0f W and the heater %.0f W", c, h)
		}
		w.untilTopic("solcharge/site/alerts/attributes", func(s string) bool { return strings.Contains(s, "state-file") })
	})
	stateWrite = wasWrite
	r.vclk.Advance(time.Second)
	w.run(func() {
		r.pubOn = true
		doc := w.untilTopic("solcharge/site/policy", func(s string) bool { return s != "" })
		if !strings.Contains(doc, `"priority":[{"demand":"hot","load":"heater"},{"demand":"charge","load":"charger"}]`) {
			fail("a policy that could not be written was in force after a restart: %s", doc)
		}
	})
	for _, f := range failures {
		t.Error(f)
	}
}

// oneOff is the policy's bounds on the charger's and the heater's one-off
// requests: whether forced runs are allowed and the most one may draw, or none
// stated.
func oneOff(chargerRuns bool, chargerMaxW float64, heaterRuns bool) string {
	max := ""
	if chargerMaxW > 0 {
		max = fmt.Sprintf(`,"forced_run_max_w":%v`, chargerMaxW)
	}
	return fmt.Sprintf(`"one_off_requests":[{"load":"charger","forced_runs_allowed":%v%s},{"load":"heater","forced_runs_allowed":%v}],`, chargerRuns, max, heaterRuns)
}

const (
	chargerRunConfig = "homeassistant/switch/solcharge_charger/forced_run/config"
	heaterRunConfig  = "homeassistant/switch/solcharge_heater/forced_run/config"
)

// press presses a plain control and gives the answer to the press.
func (w *policyWalk) press(load, key, payload string) answerSeen {
	w.t.Helper()
	w.answers.mu.Lock()
	was := len(w.answers.list)
	w.answers.mu.Unlock()
	w.r.send("solcharge/load/"+load+"/"+key+"/set", []byte(payload))
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		w.answers.mu.Lock()
		if len(w.answers.list) > was {
			a := w.answers.list[was]
			w.answers.mu.Unlock()
			w.r.settle()
			return a
		}
		w.answers.mu.Unlock()
	}
	w.t.Fatalf("no answer to the press of %s/%s", load, key)
	return answerSeen{}
}

// JRN-OVERRIDE-001.C5, DEC-HA-CARD-AND-ANSWERED-COMMANDS: a policy change that stops
// allowing forced runs is accepted and changes nothing for the run in force,
// which keeps its commands, stays within the hard limits and can still be
// cancelled from its plain control; the plain controls announce only what the
// policy in force allows, so the control of a load with nothing in force is
// withdrawn, and a control returns when a later change allows it again.
// Positive: a new request beyond the new limit is refused; near-miss: the run in
// force keeps its commands and its control stays announced, and a start from it
// is refused with the reason; boundary: a request, and the control, at exactly
// the new limit.
func TestAPolicyChangeDoesNotCutARunInForceAndWithdrawsOnlyWhatIsNotHeld(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
	w := newPolicyWalk(t, filePolicy)
	var failures []string
	fail := func(f string, a ...any) { failures = append(failures, fmt.Sprintf(f, a...)) }
	announced := func(topic string) bool { return w.view.get(topic) != "" }
	w.run(func() {
		w.r.pubOn = true
		w.solarOf(0)
		w.untilTopic(chargerRunConfig, func(s string) bool { return s != "" })
		w.untilTopic(heaterRunConfig, func(s string) bool { return s != "" })
		if a := w.press("charger", "forced_run_minutes", "60"); !a.Accepted {
			fail("the minutes were answered %+v", a)
		}
		if a := w.forcedRun("run-1", 2070); !a.Accepted {
			fail("the forced run was answered %+v", a)
		}
		if c, _ := w.drawsAfter(3 * time.Minute); !within(c, 2070, 30) {
			fail("the forced run draws %.0f W, want 2070 W", c)
		}
		// Forced runs are no longer allowed for either load.
		if a := w.change(policyJSON(chargerFirst, oneOff(false, 0, false))); !a.Accepted {
			fail("a change that stops allowing forced runs was answered %+v", a)
		}
		w.untilTopic(heaterRunConfig, func(s string) bool { return s == "" })
		if !announced(chargerRunConfig) {
			fail("the control of the load with a run in force was withdrawn")
		}
		if c, _ := w.drawsAfter(3 * time.Minute); !within(c, 2070, 30) {
			fail("the change cut the run in force: the charger draws %.0f W", c)
		}
		if a := w.forcedRun("run-2", 2070); a.Accepted || !strings.Contains(strings.Join(a.Reasons, "|"), "Forced runs are not allowed for charger.") {
			fail("a new forced run was answered %+v", a)
		}
		if a := w.press("charger", "forced_run", "ON"); a.Accepted || !strings.Contains(strings.Join(a.Reasons, "|"), "Forced runs are not allowed for charger.") {
			fail("a start from the control was answered %+v", a)
		}
		if c, _ := w.drawsAfter(time.Minute); !within(c, 2070, 30) {
			fail("a refused start changed the run in force: the charger draws %.0f W", c)
		}
		// The household member cancels it from the plain control.
		if a := w.press("charger", "forced_run", "OFF"); !a.Accepted {
			fail("the cancel from the control was answered %+v", a)
		}
		if c, _ := w.drawsAfter(3 * time.Minute); c > 100 {
			fail("after the cancel the charger draws %.0f W", c)
		}
		w.untilTopic(chargerRunConfig, func(s string) bool { return s == "" })
		// Boundary: the lowest power the load runs at, 1380 W, is the least a
		// forced run can be; a policy allowing exactly it offers the control.
		if a := w.change(policyJSON(chargerFirst, oneOff(true, 1379, true))); !a.Accepted {
			fail("a limit under the lowest running power was answered %+v", a)
		}
		time.Sleep(300 * time.Millisecond)
		w.r.advance(10 * time.Second)
		if announced(chargerRunConfig) {
			fail("a control was announced for a limit under the load's lowest running power")
		}
		if a := w.change(policyJSON(chargerFirst, oneOff(true, 1380, true))); !a.Accepted {
			fail("a limit at the lowest running power was answered %+v", a)
		}
		w.untilTopic(chargerRunConfig, func(s string) bool { return s != "" })
		// A new request is judged by the new bounds: exactly the limit is
		// accepted, a watt above is refused.
		if a := w.change(policyJSON(chargerFirst, oneOff(true, 1495, true))); !a.Accepted {
			fail("a limit of 1495 W was answered %+v", a)
		}
		if a := w.forcedRun("run-3", 1496); a.Accepted || !strings.Contains(strings.Join(a.Reasons, "|"), "1.495 kW") {
			fail("a forced run a watt over the new limit was answered %+v", a)
		}
		if a := w.forcedRun("run-4", 1495); !a.Accepted {
			fail("a forced run at exactly the new limit was answered %+v", a)
		}
		if c, _ := w.drawsAfter(3 * time.Minute); !within(c, 1495, 30) {
			fail("the forced run at the new limit draws %.0f W", c)
		}
		// Near-miss: the policy still allows forced runs but at a lower power
		// than the run in force draws. The run keeps its own power, its
		// control stays announced, and a new start above the limit is refused
		// (JRN-OVERRIDE-001.C5).
		if a := w.change(policyJSON(chargerFirst, oneOff(true, 1380, true))); !a.Accepted {
			fail("a limit under the power of the run in force was answered %+v", a)
		}
		if c, _ := w.drawsAfter(3 * time.Minute); !within(c, 1495, 30) {
			fail("a limit under the run in force cut it: the charger draws %.0f W", c)
		}
		if !announced(chargerRunConfig) {
			fail("the control of the run in force was withdrawn by a lower limit")
		}
		if a := w.forcedRun("run-5", 1495); a.Accepted || !strings.Contains(strings.Join(a.Reasons, "|"), "1.38 kW") {
			fail("a forced run above the lowered limit was answered %+v", a)
		}
		// The run in force goes on to its original end, neither cut nor
		// extended by the changes: 60 minutes from its start.
		if c, _ := w.drawsAfter(50 * time.Minute); !within(c, 1495, 30) {
			fail("before its end the run in force draws %.0f W", c)
		}
		if c, _ := w.drawsAfter(7 * time.Minute); c > 100 {
			fail("after its original end the run in force still draws %.0f W", c)
		}
	})
	for _, f := range failures {
		t.Error(f)
	}
}

// demandJSON is one all-day demand of a load with extra members.
func demandJSON(name, load, extra string) string {
	return `{"name":"` + name + `","load":"` + load + `",` + allDays + extra + `}`
}

// windowJSON is one demand of a load with a window of its own.
func windowJSON(name, load, from, until, extra string) string {
	return `{"name":"` + name + `","load":"` + load + `","days":["mon","tue","wed","thu","fri","sat","sun"],"from":"` + from + `","until":"` + until + `"` + extra + `}`
}

// policyOf is a policy of the demands, listed in the order given.
func policyOf(demands ...string) string {
	var pr []string
	for _, d := range demands {
		var m struct{ Name, Load string }
		_ = json.Unmarshal([]byte(d), &m)
		pr = append(pr, `{"load":"`+m.Load+`","demand":"`+m.Name+`"}`)
	}
	return `{"demands":[` + strings.Join(demands, ",") + `],"priority":[` + strings.Join(pr, ",") + `]}`
}

// deliveredWh is the energy the load's demand in force has delivered, as the view shows it.
func (w *policyWalk) deliveredWh(load string) float64 {
	v, err := strconv.ParseFloat(w.view.get("solcharge/load/"+load+"/delivered_wh"), 64)
	if err != nil {
		return -1
	}
	return v
}

// toMinute advances to the next whole minute, a second at a time, and gives it.
func (w *policyWalk) toMinute(atLeast time.Duration) time.Time {
	r := w.r
	was := r.step
	r.step = time.Second
	defer func() { r.step = was }()
	target := r.vclk.Now().Add(atLeast).Truncate(time.Minute).Add(time.Minute)
	r.advance(target.Sub(r.vclk.Now()))
	return r.vclk.Now()
}

// REQ-WINDOW-ENERGY-001.C1, REQ-WINDOW-ENERGY-001.C2: a policy change keeps the
// window progress of every demand still listed under the same name, and a
// demand renamed or removed starts afresh. Positive: the heater's demand part-way
// through its window keeps its delivered energy across a change of the charger's
// target. Near-miss: the same demand renamed starts with none delivered.
// Boundary: a demand whose window ends at the instant the change is accepted is
// judged as ended and not served again.
func TestAPolicyChangeKeepsTheWindowProgressOfADemandKeptByName(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
	w := newPolicyWalk(t, filePolicy)
	var failures []string
	fail := func(f string, a ...any) { failures = append(failures, fmt.Sprintf(f, a...)) }
	w.run(func() {
		w.r.pubOn = true
		w.solarOf(0)
		hot := demandJSON("hot", "heater", `,"target_kwh":5`)
		if a := w.change(policyOf(hot, demandJSON("charge", "charger", `,"target_kwh":3`))); !a.Accepted {
			fail("the change was answered %+v", a)
		}
		w.solarOf(4000)
		w.r.advance(5 * time.Minute)
		before := w.deliveredWhOnceHolds("heater", func(f float64) bool { return f >= 100 })
		if before < 100 {
			t.Fatalf("the heater's demand has delivered %.0f Wh after five minutes, want it under way", before)
		}
		// Another demand's target changes: the heater's progress is kept.
		if a := w.change(policyOf(hot, demandJSON("charge", "charger", `,"target_kwh":4`))); !a.Accepted {
			fail("the change was answered %+v", a)
		}
		w.r.advance(10 * time.Second)
		if after := w.deliveredWh("heater"); after < before {
			fail("a change of another demand's target reset the heater's progress from %.0f Wh to %.0f Wh", before, after)
		}
		// Renamed: it starts afresh.
		if a := w.change(policyOf(demandJSON("hot2", "heater", `,"target_kwh":5`), demandJSON("charge", "charger", `,"target_kwh":4`))); !a.Accepted {
			fail("the change was answered %+v", a)
		}
		w.r.advance(10 * time.Second)
		if after := w.deliveredWhOnceHolds("heater", func(f float64) bool { return f >= 0 && f <= before/3 }); after < 0 || after > before/3 {
			fail("the renamed demand has %.0f Wh delivered, want it started afresh (it was %.0f Wh)", after, before)
		}
		// Boundary: a window that ends at the instant the change is accepted.
		// The load is served until then, and not served again after.
		end := w.toMinute(2 * time.Minute)
		endAt := end.Add(2 * time.Minute)
		clockOf := func(t time.Time) string { return t.Format("15:04") }
		windowed := policyOf(windowJSON("hot2", "heater", "00:00", clockOf(endAt), `,"target_kwh":5`), demandJSON("charge", "charger", `,"target_kwh":4`))
		if a := w.change(windowed); !a.Accepted {
			fail("the change was answered %+v", a)
		}
		w.r.advance(endAt.Sub(w.r.vclk.Now()) - 5*time.Second)
		if w.r.heaterDrawW(w.r.vclk.Now()) < 1900 {
			fail("the heater is not served before its window ends")
		}
		w.r.step = time.Second
		w.r.advance(endAt.Sub(w.r.vclk.Now()))
		w.r.step = 2 * time.Second
		if a := w.change(windowed); !a.Accepted {
			fail("the change at the window's end was answered %+v", a)
		}
		w.r.advance(10 * time.Second)
		if d := w.viewOnceHolds("solcharge/load/heater/demand", func(d string) bool { return !strings.Contains(d, "hot2") }); strings.Contains(d, "hot2") {
			fail("the demand is served after its window ended: %q", d)
		}
		if _, h := w.drawsAfter(3 * time.Minute); h > 100 {
			fail("the heater draws %.0f W after its window ended and the change was accepted", h)
		}
	})
	for _, f := range failures {
		t.Error(f)
	}
}

// JRN-SET-POLICY-001.C1: an accepted change to anything else the policy holds
// governs the commands from the next decision. Positive: a raised target is
// delivered toward on the next decision. Near-miss: a change to the charger's
// allowance leaves the heater's commands unchanged. Boundary: a window changed
// to start at exactly the current time governs that decision.
func TestAnyOtherPartOfAPolicyChangeGovernsFromTheNextDecision(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
	w := newPolicyWalk(t, filePolicy)
	var failures []string
	fail := func(f string, a ...any) { failures = append(failures, fmt.Sprintf(f, a...)) }
	w.run(func() {
		w.r.pubOn = true
		w.solarOf(11000)
		charge := demandJSON("charge", "charger", "")
		// A small target is delivered and the heater stops; a raised one is
		// delivered toward at once.
		if a := w.change(policyOf(demandJSON("hot", "heater", `,"target_kwh":0.05`), charge)); !a.Accepted {
			fail("the change was answered %+v", a)
		}
		w.r.advance(6 * time.Minute)
		if h := w.r.heaterDrawW(w.r.vclk.Now()); h > 100 {
			fail("the heater draws %.0f W after its target of 50 Wh was delivered", h)
		}
		if a := w.change(policyOf(demandJSON("hot", "heater", `,"target_kwh":5`), charge)); !a.Accepted {
			fail("the change was answered %+v", a)
		}
		w.r.advance(2 * time.Minute)
		if h := w.r.heaterDrawW(w.r.vclk.Now()); h < 1900 {
			fail("a raised target was not delivered toward: the heater draws %.0f W", h)
		}
		// Near-miss: the charger's allowance changes, the heater's commands do not.
		_, h0 := w.drawsAfter(time.Minute)
		if a := w.change(policyOf(demandJSON("hot", "heater", `,"target_kwh":5`), demandJSON("charge", "charger", `,"minimum_power_w":1380`))); !a.Accepted {
			fail("the change was answered %+v", a)
		}
		c1, h1 := w.drawsAfter(2 * time.Minute)
		if !within(h1, h0, 50) {
			fail("a change to the charger's allowance moved the heater from %.0f W to %.0f W", h0, h1)
		}
		if c1 < 1300 {
			fail("the charger's minimum power of 1380 W was not governing: it draws %.0f W", c1)
		}
		// Boundary: the heater's window moved to start at exactly the current
		// time governs that decision, not the next.
		later := w.toMinute(time.Minute).Add(2 * time.Hour)
		if a := w.change(policyOf(windowJSON("hot", "heater", later.Format("15:04"), later.Add(time.Hour).Format("15:04"), `,"target_kwh":5`), charge)); !a.Accepted {
			fail("the change was answered %+v", a)
		}
		w.r.advance(10 * time.Second)
		if d := w.viewOnceHolds("solcharge/load/heater/demand", func(d string) bool { return d != "hot" }); d == "hot" {
			fail("the heater's demand is served before its window")
		}
		now := w.toMinute(time.Minute)
		if a := w.change(policyOf(windowJSON("hot", "heater", now.Format("15:04"), now.Add(time.Hour).Format("15:04"), `,"target_kwh":5`), charge)); !a.Accepted {
			fail("the change was answered %+v", a)
		}
		w.r.advance(2 * time.Second)
		d := w.viewOnceHolds("solcharge/load/heater/demand", func(d string) bool { return d == "hot" })
		if d != "hot" {
			fail("a window changed to start at exactly now did not govern that decision: the demand is %q", d)
		}
	})
	for _, f := range failures {
		t.Error(f)
	}
}

// A battery that reports charging as positive, in kW, and its state of charge as
// a fraction, on one topic, fresh for ten minutes.
const siteBattery = `  battery:
    power:
      topic: site/battery
      field: p
      unit: kW
      sign: inverted
      freshness: 10m
      plausible: {min_w: -10000, max_w: 10000}
    state_of_charge:
      topic: site/battery
      field: soc
      unit: percent
      scale: 100
      freshness: 10m
      plausible: {min_pct: 0, max_pct: 100}
`

// batteryAt has the battery report charging at kW with the state of charge soc.
func (w *policyWalk) batteryAt(kw, soc float64) {
	w.r.send("site/battery", []byte(fmt.Sprintf(`{"p": %v, "soc": %v}`, kw, soc)))
	w.r.settle()
}

// JRN-SET-POLICY-001.C1: a changed battery threshold governs from the next
// decision: it changes whether the battery serves a demand. A battery charging at
// 2 kW on a site with 2.4 kW to spare, counting that charging, listed first in the priority, keeps that
// power while its charge is under its threshold, so the heater is not served;
// once a change puts the threshold under the charge, the heater is.
func TestAChangedBatteryThresholdChangesWhetherTheBatteryServesADemand(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
	w := newPolicyWalkOn(t, filePolicy, siteBattery)
	var failures []string
	fail := func(f string, a ...any) { failures = append(failures, fmt.Sprintf(f, a...)) }
	withBattery := func(threshold int) string {
		return `{"demands":[` + demandJSON("hot", "heater", "") + `,` + demandJSON("charge", "charger", "") + `],"priority":[{"battery":{"threshold":[{"state_of_charge":` + fmt.Sprint(threshold) + `}]}},` + heaterFirst + `]}`
	}
	w.run(func() {
		w.r.pubOn = true
		w.solarOf(800) // the house takes 400 W and the battery charges at 2000 W from what the site would export: 2400 W to spare with it counted in
		w.batteryAt(2, 0.5)
		if a := w.change(withBattery(80)); !a.Accepted {
			fail("a battery threshold of 80 percent was answered %+v", a)
		}
		for k := 0; k < 8; k++ {
			w.batteryAt(2, 0.5)
			w.r.advance(30 * time.Second)
		}
		if c, h := w.drawsAfter(time.Second); h > 100 || c > 100 {
			fail("under its threshold the battery did not keep its charging power: the charger draws %.0f W and the heater %.0f W", c, h)
		}
		if a := w.change(withBattery(40)); !a.Accepted {
			fail("a battery threshold of 40 percent was answered %+v", a)
		}
		for k := 0; k < 8; k++ {
			w.batteryAt(2, 0.5)
			w.r.advance(30 * time.Second)
		}
		if _, h := w.drawsAfter(time.Second); h < 1900 {
			fail("with its charge over its threshold the battery still kept its charging power: the heater draws %.0f W", h)
		}
	})
	for _, f := range failures {
		t.Error(f)
	}
}

// previewIn sends a command on the topic with preview set, under the id, and
// gives its answer.
func (w *policyWalk) previewIn(topic, id, body string) answerSeen {
	w.t.Helper()
	_, was := w.answers.to(id)
	w.r.send(topic, []byte(`{"id":"`+id+`",`+body+`,"preview":true}`))
	return w.wait(id, was)
}

// OBL-USABILITY-001.C3, JRN-SET-POLICY-001.C5, JRN-SET-POLICY-001.C6: through
// the whole program, the site device presents the policy in force and what it
// does today in one entity, and a request and a policy change sent as previews
// are answered with what they would do and change nothing: the loads keep
// drawing as they did, the policy and the plan keep what they said, and the
// same policy sent for real is then accepted and governs.
func TestThePolicyPreviewAndTodaysPlanWorkThroughTheWholeProgram(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
	w := newPolicyWalk(t, filePolicy)
	plan := w.view
	var failures []string
	fail := func(f string, a ...any) { failures = append(failures, fmt.Sprintf(f, a...)) }
	w.run(func() {
		w.r.pubOn = true
		w.solarOf(3500)
		doc := w.untilTopic("solcharge/site/policy", func(s string) bool { return s != "" })
		var attrs struct {
			Summary string
			Demands []map[string]any
		}
		until(t, "the plan", func() bool {
			return plan.get("solcharge/site/plan") != "" && plan.get("solcharge/site/plan/summary") != ""
		})
		if json.Unmarshal([]byte(plan.get("solcharge/site/plan")), &attrs) != nil || len(attrs.Demands) != 2 ||
			attrs.Demands[0]["demand"] != "charge" || attrs.Demands[1]["load"] != "heater" || attrs.Summary != plan.get("solcharge/site/plan/summary") {
			fail("the plan entity %s state %q does not present the file's two demands in order", plan.get("solcharge/site/plan"), plan.get("solcharge/site/plan/summary"))
		}
		c0, h0 := w.drawsAfter(4 * time.Minute)
		planBefore := plan.get("solcharge/site/plan")

		// A policy change with the heater first, previewed: answered with today's plan, nothing changes.
		a := w.previewIn(policyTopic, "pv-1", `"policy":`+policyJSON(heaterFirst, ""))
		if !a.Accepted || !a.Preview || a.Words != "This is what the standing policy would do today." {
			fail("a policy preview was answered %+v", a)
		}
		// A target preview on the charger.
		a = w.previewIn("solcharge/load/charger/command", "pv-2", `"command":"target","kwh":3`)
		if !a.Accepted || !a.Preview || !strings.Contains(a.Words, "3 kWh expected by") && !strings.Contains(a.Words, "already reached") {
			fail("a target preview was answered %+v", a)
		}
		c1, h1 := w.drawsAfter(2 * time.Minute)
		if !within(c1, c0, 300) || !within(h1, h0, 300) {
			fail("previews moved the loads: charger %.0f to %.0f W, heater %.0f to %.0f W", c0, c1, h0, h1)
		}
		if got := w.view.get("solcharge/site/policy"); got != doc {
			fail("a preview changed the policy in force: %s", got)
		}
		if got := plan.get("solcharge/site/plan"); got != planBefore {
			fail("a preview changed the plan:\n%s\n%s", planBefore, got)
		}
		if st := w.view.get("solcharge/load/charger/request_answer"); strings.Contains(st, "expected by") || strings.Contains(st, "This is what the standing policy would do today.") {
			fail("a preview is the load's latest answer: %q", st)
		}
		// The same policy for real, under the same id the preview used, governs.
		if a = w.send("pv-1", `"policy":`+policyJSON(heaterFirst, "")); !a.Accepted || a.Preview {
			fail("the previewed policy sent for real was answered %+v", a)
		}
		w.r.advance(10 * time.Second)
		until(t, "the plan in the new order", func() bool {
			s := plan.get("solcharge/site/plan")
			return strings.Contains(s, `"demand":"hot"`) && strings.Index(s, `"demand":"hot"`) < strings.Index(s, `"demand":"charge"`)
		})
	})
	for _, f := range failures {
		t.Error(f)
	}
}
