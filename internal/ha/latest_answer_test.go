package ha_test

import (
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/simsite"
)

const latestTopic = "solcharge/site/latest_answer"

// events are the payloads published on the site's latest-answer topic, in order.
func (p *pubs) events() []pubd {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []pubd
	for _, m := range p.log {
		if m.topic == latestTopic {
			out = append(out, m)
		}
	}
	return out
}

func (p *pubs) answerPayloads() []pubd {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []pubd
	for _, m := range p.log {
		if m.topic == "solcharge/answer" {
			out = append(out, m)
		}
	}
	return out
}

func asMap(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("not JSON: %v: %s", err, s)
	}
	return m
}

// eventFor waits for the event of the answer to id and returns it with the
// answer's own payload.
func (p *pubs) eventFor(t *testing.T, id string) (event, answer map[string]any) {
	t.Helper()
	eventually(t, "an event for "+id, func() bool {
		for _, m := range p.events() {
			if asMap(t, m.payload)["id"] == id {
				event = asMap(t, m.payload)
				return true
			}
		}
		return false
	})
	for _, m := range p.answerPayloads() {
		if a := asMap(t, m.payload); a["id"] == id {
			answer = a
		}
	}
	return event, answer
}

// OBL-USABILITY-001.C3, REQ-HA-REQUEST-ANSWER-001.C3,
// DEC-HA-CARD-AND-ANSWERED-COMMANDS: each answer, accepted, refused (with
// every reason) or a preview, is also an event carrying the answer's own
// content and its event type, unretained; a preview is marked "preview" and a
// refused preview "refused", never "accepted".
func TestEachAnswerIsAnnouncedAsAnEventWithItsWholeContent(t *testing.T) {
	r := newPolicyRig(t)
	for _, c := range []struct{ id, load, fields, want string }{
		{"e-acc", "heater", `"command":"forced_run","power_w":2000,"minutes":30`, "accepted"},
		{"e-ref", "car", `"command":"forced_run","power_w":1399`, "refused"},
		{"e-pre", "heater", `"command":"target","kwh":3,"preview":true`, "preview"},
		{"e-prefail", "heater", `"command":"boil","preview":true`, "refused"},
	} {
		r.send(c.load, `{"id":"`+c.id+`",`+c.fields+`}`)
		ev, ans := r.conn.eventFor(t, c.id)
		if ev["event_type"] != c.want {
			t.Errorf("%s: event_type %v, want %s", c.id, ev["event_type"], c.want)
		}
		delete(ev, "event_type")
		if a, b := mustJSON(ev), mustJSON(ans); a != b {
			t.Errorf("%s: event content %s differs from the answer %s", c.id, a, b)
		}
	}
	if ev, _ := r.conn.eventFor(t, "e-ref"); len(ev["reasons"].([]any)) != 2 {
		t.Errorf("a refusal's event does not name every reason: %v", ev["reasons"])
	}
	if ev, _ := r.conn.eventFor(t, "e-pre"); ev["preview"] != true || ev["words"] == "" {
		t.Errorf("a preview's event lacks its marking or words: %v", ev)
	}
	// A policy change is an event with no load.
	r.sendPolicy(`{"id":"e-pol","policy":{"forced_runs_allowed":true}}`)
	if ev, _ := r.conn.eventFor(t, "e-pol"); ev["event_type"] != "accepted" || ev["command"] != "policy change" || ev["load"] != nil {
		t.Errorf("a policy change's event is %v", ev)
	}
	r.sendPolicy(`{"id":"e-polbad","policy":{"bad":true}}`)
	if ev, _ := r.conn.eventFor(t, "e-polbad"); ev["event_type"] != "refused" {
		t.Errorf("a refused policy change's event is %v", ev)
	}
	for _, m := range r.conn.events() {
		if m.retain {
			t.Errorf("an event was published retained: %s", m.payload)
		}
	}
}

func mustJSON(m map[string]any) string { b, _ := json.Marshal(m); return string(b) }

// OBL-USABILITY-001.C3, DEC-HA-CARD-AND-ANSWERED-COMMANDS: a command that is
// ignored (retained or redelivered, unreadable, without an id, or an id
// already accepted) gets no answer and so no event; the one after it does.
func TestAnIgnoredCommandFiresNoEvent(t *testing.T) {
	r := newPolicyRig(t)
	topic := "solcharge/load/heater/command"
	r.in.Receive(broker.Message{Topic: topic, Payload: []byte(`{"id":"i1","command":"stop"}`), Replayed: true})
	r.in.Receive(broker.Message{Topic: topic, Payload: []byte(`not json`)})
	r.in.Receive(broker.Message{Topic: topic, Payload: []byte(`{"command":"stop"}`)})
	r.in.Receive(broker.Message{Topic: "solcharge/site/policy/command", Payload: []byte(`{"policy":{}}`), Replayed: true})
	r.send("heater", `{"id":"ok","command":"stop"}`)
	r.conn.eventFor(t, "ok")
	r.send("heater", `{"id":"ok","command":"stop"}`) // an accepted id, resent
	r.send("heater", `{"id":"after","command":"withdraw","request":"stop"}`)
	r.conn.eventFor(t, "after")
	if got, ans := len(r.conn.events()), len(r.conn.answerPayloads()); got != 2 || ans != 2 {
		t.Errorf("%d events and %d answers, want 2 and 2 (the ignored commands give neither)", got, ans)
	}
}

// REQ-HA-REQUEST-ANSWER-001.C3, OBL-USABILITY-001.C3: the event is due when the
// answer is. The answer is published first, with what is left of the answer
// time; the event is given what is left after that publish returned, never less
// than 1 ms, so a stalled broker cannot hold the worker past the answer time.
// Boundary: a stall leaving exactly 1 ms and one leaving 2 ms; near-miss: the
// stall using the whole time leaves the floor, never a non-positive bound.
func TestTheEventIsDueWhenTheAnswerIsAndNeverDelaysIt(t *testing.T) {
	for _, c := range []struct {
		name  string
		stall time.Duration
		want  time.Duration
	}{
		{"no stall", 0, answerTime},
		{"stall leaves 2ms", answerTime - 2*time.Millisecond, 2 * time.Millisecond},
		{"boundary: stall leaves exactly 1ms", answerTime - time.Millisecond, time.Millisecond},
		{"near-miss: stall uses the whole time", answerTime, time.Millisecond},
		{"stall past the time", answerTime + time.Second, time.Millisecond},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newIntakeRig(t)
			conn := &stallConn{pubs: r.conn, clk: r.clk, stall: c.stall}
			r.in.Attach(conn)
			r.send("heater", `{"id":"t","command":"stop"}`)
			r.conn.eventFor(t, "t")
			ans, ev := r.conn.answerPayloads(), r.conn.events()
			if len(ans) != 1 || len(ev) != 1 {
				t.Fatalf("%d answers and %d events", len(ans), len(ev))
			}
			if ans[0].wait != answerTime {
				t.Errorf("the answer was given %v, want the whole answer time: the entity must not shorten it", ans[0].wait)
			}
			if ev[0].wait != c.want {
				t.Errorf("the event was given %v, want %v", ev[0].wait, c.want)
			}
			if !ans[0].at.Equal(ev[0].at) && c.stall == 0 {
				t.Errorf("answer and event not due together: %v %v", ans[0].at, ev[0].at)
			}
			// Answer first: its publish precedes the event's.
			r.conn.mu.Lock()
			order := []string{}
			for _, m := range r.conn.log {
				order = append(order, m.topic)
			}
			r.conn.mu.Unlock()
			if len(order) != 2 || order[0] != "solcharge/answer" {
				t.Errorf("publish order %v, want the answer first", order)
			}
		})
	}
}

// stallConn is a broker that takes stall of the bound it is given to publish
// on the answer topic, in virtual time.
type stallConn struct {
	*pubs
	clk   interface{ Advance(time.Duration) }
	stall time.Duration
}

func (s *stallConn) Publish(topic string, payload []byte, retain bool, wait time.Duration) error {
	err := s.pubs.Publish(topic, payload, retain, wait)
	if topic == "solcharge/answer" {
		s.clk.Advance(min(s.stall, wait))
	}
	return err
}

// OBL-USABILITY-001.C3, DEC-HA-CARD-AND-ANSWERED-COMMANDS: the site device
// announces one "Latest answer" event entity, with the event types the intake
// publishes, on the same topic the intake publishes to, whenever the program
// takes commands; a site that takes none does not announce it.
func TestTheSiteDeviceAnnouncesTheLatestAnswerEntity(t *testing.T) {
	r := newRequestRig(t)
	r.observe(up("car"), up("heater"))
	const cfg = "homeassistant/event/solcharge/latest_answer/config"
	eventually(t, "the entity is announced", func() bool { return r.w.get(cfg) != "" })
	var body struct {
		Name   string         `json:"name"`
		ID     string         `json:"unique_id"`
		State  string         `json:"state_topic"`
		Types  []string       `json:"event_types"`
		Device map[string]any `json:"device"`
	}
	if err := json.Unmarshal([]byte(r.w.get(cfg)), &body); err != nil {
		t.Fatal(err)
	}
	if body.Name != "Latest answer" || body.State != latestTopic || body.State != ha.LatestAnswerTopic("solcharge") ||
		strings.Join(body.Types, ",") != "accepted,refused,preview" || body.ID != "solcharge_latest_answer" {
		t.Errorf("announced %+v", body)
	}
	if got, _ := body.Device["identifiers"].([]any); len(got) != 1 || got[0] != "solcharge" {
		t.Errorf("the entity is on device %v, want the site device", body.Device)
	}
	// Near-miss: a site that takes no commands announces no such entity.
	q := newRig(t)
	q.observe(-3000, 4500, up("charger"))
	q.w.expect(t, "solcharge/status", "online")
	time.Sleep(200 * time.Millisecond)
	if got := q.w.get(cfg); got != "" {
		t.Errorf("announced without commands: %s", got)
	}
	// A real command reaches the entity's topic with the answer's content.
	r.w.publish(t, "solcharge/load/heater/command", `{"id":"live","command":"stop"}`, false)
	eventually(t, "the event arrives on the entity's topic", func() bool { return strings.Contains(r.w.get(latestTopic), `"id":"live"`) })
	if ev := asMap(t, r.w.get(latestTopic)); ev["event_type"] != "accepted" {
		t.Errorf("event %v", ev)
	}
}

var parenKeys = regexp.MustCompile("\\(((?:`[a-z_]+`(?:, )?)+)\\)")

// OBL-USABILITY-001.C3, DEC-HA-CARD-AND-ANSWERED-COMMANDS: docs/MQTT.md names
// the entity beside the answer topic and every key its payload carries, and
// no key it does not.
func TestDocumentationNamesTheLatestAnswerEntityAndEveryKeyItCarries(t *testing.T) {
	b, err := os.ReadFile("../../docs/MQTT.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, want := range []string{"<base>/site/latest_answer", "<prefix>/event/<node>/latest_answer/config", "Latest answer", "`event_type`", "`preview`", "`refused`", "`accepted`"} {
		if !strings.Contains(doc, want) {
			t.Errorf("docs/MQTT.md does not state %q", want)
		}
	}
	// Keys the event carries: from a refusal (reasons) and a preview.
	r := newIntakeRig(t)
	r.send("car", `{"id":"k1","command":"forced_run","power_w":3001}`)
	r.send("heater", `{"id":"k2","command":"target","kwh":3,"preview":true}`)
	carried := map[string]bool{}
	for _, id := range []string{"k1", "k2"} {
		ev, _ := r.conn.eventFor(t, id)
		for k := range ev {
			carried[k] = true
		}
	}
	i := strings.Index(doc, `### The "Latest answer" entity`)
	if i < 0 {
		t.Fatal("no section on the entity")
	}
	sec := doc[i:]
	if j := strings.Index(sec[5:], "\n## "); j >= 0 {
		sec = sec[:j+5]
	}
	named := map[string]bool{"event_type": strings.Contains(sec, "`event_type`")}
	m := parenKeys.FindStringSubmatch(sec)
	if m == nil {
		t.Fatal("the section lists no keys")
	}
	for _, k := range regexp.MustCompile("`([a-z_]+)`").FindAllStringSubmatch(m[1], -1) {
		named[k[1]] = true
	}
	var got, want []string
	for k := range carried {
		want = append(want, k)
	}
	for k := range named {
		got = append(got, k)
	}
	sort.Strings(got)
	sort.Strings(want)
	// "preview" is only on a preview and "load" only where a load is asked; both
	// are in the union already via k2.
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("the document names %v, the payload carries %v", got, want)
	}
}

// OBL-USABILITY-001.C3, DEC-HA-CARD-AND-ANSWERED-COMMANDS: the entity is
// re-announced when everything is published again, and withdrawn (its retained
// announcement cleared) when the site stops taking commands.
func TestTheLatestAnswerEntityIsReannouncedAndWithdrawnWithTheSiteDevice(t *testing.T) {
	r := newRequestRig(t)
	r.observe(up("car"), up("heater"))
	const cfg = "homeassistant/event/solcharge/latest_answer/config"
	eventually(t, "the entity is announced", func() bool { return r.w.get(cfg) != "" })
	first := r.w.get(cfg)
	n := r.w.count(cfg)
	r.pub.Connected() // a full publish: the broker connection was made again
	eventually(t, "the entity is announced again", func() bool { return r.w.count(cfg) > n })
	if got := r.w.get(cfg); got != first {
		t.Errorf("re-announced as %s, was %s", got, first)
	}
	n = r.w.count(cfg)
	r.pub.DropPanels()
	eventually(t, "the entity is withdrawn", func() bool { return r.w.count(cfg) > n })
	eventually(t, "the retained announcement is empty", func() bool { return r.w.get(cfg) == "" })
}

// failEvents is a broker that refuses (or, in virtual time, stalls and then
// refuses) the publish on the latest-answer topic only.
type failEvents struct {
	*pubs
	stall time.Duration
}

func (f *failEvents) Publish(topic string, payload []byte, retain bool, wait time.Duration) error {
	err := f.pubs.Publish(topic, payload, retain, wait)
	if topic == latestTopic {
		f.clk.Advance(min(f.stall, wait))
		return errors.New("the broker did not take it")
	}
	return err
}

type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// delayLoop takes d of virtual time to judge the first request it is given: the
// request is that old when its answer is published.
type delayLoop struct {
	*bookLoop
	d    time.Duration
	once sync.Once
}

func (l *delayLoop) CheckRequest(n string, r request.Request) error {
	l.once.Do(func() { l.clk.Advance(l.d) })
	return l.bookLoop.CheckRequest(n, r)
}

// newLoggedRig is the intake rig with a log and a count of the times the
// view was told to change, and a loop that takes delay to judge a request.
func newLoggedRig(t *testing.T, delay time.Duration) (*intakeRig, *lockedBuf, *atomic.Int32) {
	t.Helper()
	clk := simsite.NewVirtual(t0)
	log, changed := &lockedBuf{}, &atomic.Int32{}
	bl := newBookLoop(clk, "car", "heater")
	r := &intakeRig{clk: clk, loop: bl, conn: &pubs{clk: clk}}
	r.in = ha.NewIntake(ha.RequestOptions{Clock: clk, Base: "solcharge", Loop: &delayLoop{bookLoop: bl, d: delay}, AnswerTime: answerTime,
		MaxTargetKWh: 80, Log: log, Changed: func() { changed.Add(1) },
		Loads: []ha.RequestLoad{{Name: "heater", FloorW: 2000, CeilingW: 2000}, {Name: "car", FloorW: 1400, CeilingW: 7000}}})
	t.Cleanup(r.in.Close)
	return r, log, changed
}

// OBL-USABILITY-001.C3, REQ-HA-REQUEST-ANSWER-001.C3: an event publish that
// fails, or stalls its whole bound and then fails, is logged once and changes
// nothing: the answer is published with the whole answer time, and the view is
// told to change.
func TestAFailedOrStalledEventPublishIsLoggedOnceAndChangesNothing(t *testing.T) {
	for _, c := range []struct {
		name  string
		stall time.Duration
	}{{"fails at once", 0}, {"stalls its whole bound", answerTime}} {
		t.Run(c.name, func(t *testing.T) {
			r, log, changed := newLoggedRig(t, 0)
			r.in.Attach(&failEvents{pubs: r.conn, stall: c.stall})
			r.send("heater", `{"id":"f1","command":"stop"}`)
			r.conn.eventFor(t, "f1")
			eventually(t, "the view told to change", func() bool { return changed.Load() == 1 })
			if n := strings.Count(log.String(), "\n"); n != 1 || !strings.Contains(log.String(), "latest answer for request f1") {
				t.Errorf("log has %d lines, want the one: %q", n, log.String())
			}
			ans := r.conn.answerPayloads()
			if len(ans) != 1 || ans[0].wait != answerTime || !asMap(t, ans[0].payload)["accepted"].(bool) {
				t.Errorf("the answer was changed by the failed event: %+v", ans)
			}
			if got := r.loop.held("heater"); len(got) != 1 {
				t.Errorf("the request was not kept: %v", got)
			}
		})
	}
}

// REQ-HA-REQUEST-ANSWER-001.C3: the event's bound is measured from when the
// request reached the program, not from when it was answered. A request judged
// 3 ms after it arrived gives the answer and the event what is left, 3 ms less;
// one judged at exactly the answer time is still answered, with the floor.
func TestTheEventsBoundIsMeasuredFromWhenTheRequestArrived(t *testing.T) {
	for _, c := range []struct {
		name  string
		delay time.Duration
		want  time.Duration
		ok    bool
	}{
		{"3 ms old", 3 * time.Millisecond, answerTime - 3*time.Millisecond, true},
		{"boundary: exactly the answer time old", answerTime, time.Millisecond, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, _, _ := newLoggedRig(t, c.delay)
			r.in.Attach(r.conn)
			r.send("heater", `{"id":"d1","command":"stop"}`)
			ev, _ := r.conn.eventFor(t, "d1")
			ans, evs := r.conn.answerPayloads(), r.conn.events()
			if len(ans) != 1 || len(evs) != 1 {
				t.Fatalf("%d answers, %d events", len(ans), len(evs))
			}
			if ans[0].wait != c.want || evs[0].wait != c.want {
				t.Errorf("answer given %v and event %v, want both %v", ans[0].wait, evs[0].wait, c.want)
			}
			if ev["accepted"] != c.ok {
				t.Errorf("accepted = %v, want %v", ev["accepted"], c.ok)
			}
		})
	}
}
