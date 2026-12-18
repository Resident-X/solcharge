package ha_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

const answerTime = 5 * time.Second

// bookLoop is a control loop for the intake's tests: each load holds a real
// request book with a session open, so the request rules are the real ones. A
// gate holds a request inside the loop until the test lets it go, and a
// checked load refuses what it is asked, as a commissioning check does.
type bookLoop struct {
	clk     *simsite.Virtual
	mu      sync.Mutex
	books   map[string]request.Book
	checked map[string]bool
	closedS map[string]bool // a load with no session open
	gate    chan struct{}   // when set, Request waits for it
	entered chan struct{}
	calls   int
	// canned is what a preview answers with; previews counts them, and
	// withdrew the withdrawals made for real.
	canned   loop.RequestPreview
	previews int
	withdrew int
}

func newBookLoop(clk *simsite.Virtual, loads ...string) *bookLoop {
	b := &bookLoop{clk: clk, books: map[string]request.Book{}, checked: map[string]bool{}, closedS: map[string]bool{}}
	for _, l := range loads {
		b.books[l] = request.Book{}
	}
	return b
}

func (b *bookLoop) set(name string, r request.Request) (request.Book, error) {
	if _, ok := b.books[name]; !ok {
		return request.Book{}, fmt.Errorf("there is no load %q", name)
	}
	if b.checked[name] {
		return request.Book{}, errors.New("the load is being checked for commissioning")
	}
	now := b.clk.Now()
	sess := request.Session{Start: now.Add(-time.Hour)}
	if b.closedS[name] {
		sess = request.Session{}
	}
	return b.books[name].Set(r, now, sess, true, request.Conversion{CapacityWh: 50000})
}

func (b *bookLoop) CheckRequest(name string, r request.Request) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, err := b.set(name, r)
	return err
}

func (b *bookLoop) Request(name string, r request.Request) error {
	b.mu.Lock()
	gate, entered := b.gate, b.entered
	b.calls++
	b.mu.Unlock()
	if gate != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-gate
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	book, err := b.set(name, r)
	if err == nil {
		b.books[name] = book
	}
	return err
}

func (b *bookLoop) PreviewRequest(name string, r request.Request) (loop.RequestPreview, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.previews++
	_, err := b.set(name, r)
	p := b.canned
	p.Kind = r.Kind
	return p, err
}

func (b *bookLoop) PreviewWithdraw(name string, k request.Kind) (loop.RequestPreview, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.previews++
	p := b.canned
	p.Kind, p.Withdrawn = k, true
	return p, nil
}

func (b *bookLoop) Withdraw(name string, k request.Kind) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.withdrew++
	if _, ok := b.books[name]; !ok {
		return fmt.Errorf("there is no load %q", name)
	}
	b.books[name] = b.books[name].Withdraw(k)
	return nil
}

func (b *bookLoop) held(name string) []request.Request {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.books[name].Requests()
}

// pubs is a connection that records what is published.
type pubs struct {
	clk *simsite.Virtual
	mu  sync.Mutex
	log []pubd
}

type pubd struct {
	topic   string
	payload string
	wait    time.Duration
	at      time.Time
	retain  bool
}

func (p *pubs) Publish(topic string, payload []byte, retain bool, wait time.Duration) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.log = append(p.log, pubd{topic, string(payload), wait, p.clk.Now(), retain})
	return nil
}

type reply struct {
	ID       string   `json:"id"`
	Load     string   `json:"load"`
	Command  string   `json:"command"`
	Accepted bool     `json:"accepted"`
	Reasons  []string `json:"reasons"`
}

// answers are the answers published so far, in order, with when each was.
func (p *pubs) answers(t *testing.T) (rs []reply, at []time.Time) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, m := range p.log {
		if m.topic != "solcharge/answer" {
			continue
		}
		var r reply
		if err := json.Unmarshal([]byte(m.payload), &r); err != nil {
			t.Fatalf("an answer is not JSON: %v: %s", err, m.payload)
		}
		rs, at = append(rs, r), append(at, m.at)
	}
	return rs, at
}

// answerTo waits for the answer to the request with the id.
func (p *pubs) answerTo(t *testing.T, id string) reply {
	t.Helper()
	var out reply
	eventually(t, "an answer to "+id, func() bool {
		rs, _ := p.answers(t)
		for _, r := range rs {
			if r.ID == id {
				out = r
				return true
			}
		}
		return false
	})
	return out
}

// count is how many answers have been published (each answer also gives one
// event on the latest-answer topic, counted by events).
func (p *pubs) count() int { return len(p.answerPayloads()) }

type intakeRig struct {
	clk   *simsite.Virtual
	loop  *bookLoop
	conn  *pubs
	in    *ha.Intake
	asked int
}

// 'car' is a load a policy bounds: forced runs up to 3000 W of a hard 7000 W,
// and no stop requests. 'heater' has no bounds.
func newIntakeRig(t *testing.T) *intakeRig {
	t.Helper()
	clk := simsite.NewVirtual(t0)
	r := &intakeRig{clk: clk, loop: newBookLoop(clk, "car", "heater"), conn: &pubs{clk: clk}}
	r.in = ha.NewIntake(ha.RequestOptions{Clock: clk, Base: "solcharge", Loop: r.loop, AnswerTime: answerTime,
		MaxTargetKWh: 80,
		Loads: []ha.RequestLoad{
			{Name: "car", FloorW: 1400, CeilingW: 7000, Policy: config.OneOffLimits{MaxForcedRunW: 3000, StopsSet: true, Stops: false}},
			{Name: "heater", FloorW: 2000, CeilingW: 2000},
		}})
	r.in.Attach(r.conn)
	t.Cleanup(r.in.Close)
	return r
}

func (r *intakeRig) send(load, payload string) {
	r.in.Receive(broker.Message{Topic: "solcharge/load/" + load + "/command", Payload: []byte(payload)})
}

// ask sends a command with a fresh id and returns the answer to it.
func (r *intakeRig) ask(t *testing.T, load, fields string) reply {
	t.Helper()
	r.asked++
	id := fmt.Sprintf("c%d", r.asked)
	r.send(load, fmt.Sprintf(`{"id":%q,%s}`, id, fields))
	return r.conn.answerTo(t, id)
}

func joined(rs []string) string { return strings.Join(rs, " | ") }

// REQ-HA-REQUEST-ANSWER-001.C1, JRN-OVERRIDE-001.C4: a forced run is accepted at
// exactly the greatest power the standing policy allows and refused one watt
// above, naming that; a request with two problems names both. Positive: a run
// within the bounds is accepted and held. Near-miss: one watt above. Boundary:
// exactly the allowed power.
func TestAForcedRunIsAcceptedOnlyWithinThePolicysBounds(t *testing.T) {
	r := newIntakeRig(t)
	if a := r.ask(t, "car", `"command":"forced_run","power_w":3000,"minutes":30`); !a.Accepted || len(a.Reasons) != 0 {
		t.Fatalf("a forced run at exactly the allowed power was answered %+v, want accepted", a)
	}
	if got := r.loop.held("car"); len(got) != 1 || got[0].Kind != request.Forced || got[0].W != 3000 {
		t.Fatalf("the accepted forced run is not held: %+v", got)
	}
	a := r.ask(t, "car", `"command":"forced_run","power_w":3001,"minutes":30`)
	if a.Accepted || !strings.Contains(joined(a.Reasons), "above the most allowed for car, 3000 W") {
		t.Fatalf("a forced run one watt above was answered %+v, want refused naming the most allowed", a)
	}
	// Positive for the hard limit: the policy says nothing of the heater, so
	// the hard limit binds, exactly and one above.
	if a := r.ask(t, "heater", `"command":"forced_run","power_w":2000,"minutes":30`); !a.Accepted {
		t.Errorf("a forced run at the heater's hard limit was answered %+v", a)
	}
	if a := r.ask(t, "heater", `"command":"forced_run","power_w":2001,"minutes":30`); a.Accepted || !strings.Contains(joined(a.Reasons), "2000 W") {
		t.Errorf("a forced run above the heater's hard limit was answered %+v", a)
	}
	// The lowest running power: exactly it is accepted, a watt under is not.
	if a := r.ask(t, "car", `"command":"forced_run","power_w":1400,"minutes":30`); !a.Accepted {
		t.Errorf("a forced run at exactly the load's lowest running power was answered %+v", a)
	}
	// The bounds of a forced run's duration and energy, each at and past it.
	for _, c := range []struct {
		fields string
		want   bool
	}{
		{`"power_w":2000,"minutes":10080`, true}, {`"power_w":2000,"minutes":10080.5`, false},
		{`"power_w":2000,"energy_kwh":80`, true}, {`"power_w":2000,"energy_kwh":80.01`, false},
		{`"power_w":2000,"minutes":0.5`, true}, {`"power_w":2000,"minutes":0`, false},
	} {
		if a := r.ask(t, "heater", `"command":"forced_run",`+c.fields); a.Accepted != c.want {
			t.Errorf("a forced run with %s was answered %+v, want accepted=%v", c.fields, a, c.want)
		}
	}
	// Two problems, one the policy finds and one the request rules find, are
	// named together.
	a = r.ask(t, "car", `"command":"forced_run","power_w":3001`)
	if a.Accepted || len(a.Reasons) != 2 || !strings.Contains(joined(a.Reasons), "above the most allowed") || !strings.Contains(joined(a.Reasons), "needs an end") {
		t.Errorf("a forced run with no end and too much power was answered %+v, want both problems", a)
	}
}

// REQ-HA-REQUEST-ANSWER-001.C1: each refusal reason is in words that need no
// knowledge of the system's internals, and a stop the policy does not allow, a
// target above the maximum, an unknown load and a field value that is not
// valid are each refused and answered.
func TestRefusalsNameEveryReasonInPlainWords(t *testing.T) {
	r := newIntakeRig(t)
	for _, c := range []struct {
		name, load, fields, want string
	}{
		{"a stop the policy does not allow", "car", `"command":"stop"`, "stop requests are not allowed for car"},
		{"a target above the most", "heater", `"command":"target","kwh":80.1`, "at most the most allowed, 80 kWh"},
		{"a bad field value", "heater", `"command":"forced_run","power_w":"fast","minutes":5`, `"power_w" must be a number`},
		{"a field the command does not take", "heater", `"command":"stop","kwh":3`, `"kwh" is not a field of a stop command`},
		{"an unknown command", "heater", `"command":"boil"`, `"boil" is not a command`},
		{"a forced run below the lowest running power", "car", `"command":"forced_run","power_w":1399,"minutes":5`, "below the lowest car can run at, 1400 W"},
		{"a level target with no start", "heater", `"command":"target","level_percent":80`, `"start_percent" is missing`},
		{"a bad deadline", "heater", `"command":"target","kwh":5,"by":"tomorrow"`, `"by" "tomorrow" is not a time`},
	} {
		a := r.ask(t, c.load, c.fields)
		if a.Accepted || !strings.Contains(joined(a.Reasons), c.want) {
			t.Errorf("%s: answered %+v, want a refusal saying %q", c.name, a, c.want)
		}
	}
	// Near-miss for the target's maximum: exactly the most is accepted.
	if a := r.ask(t, "heater", `"command":"target","kwh":80`); !a.Accepted {
		t.Errorf("a target of exactly the most was answered %+v", a)
	}
	// An unknown load is answered, naming it.
	r.send("kettle", `{"id":"u1","command":"stop"}`)
	if a := r.conn.answerTo(t, "u1"); a.Accepted || !strings.Contains(joined(a.Reasons), `no load called "kettle"`) {
		t.Errorf("a command for an unknown load was answered %+v", a)
	}
	// A refusal for a load under a commissioning check names the check, and a
	// withdrawal is still accepted.
	r.loop.checked["heater"] = true
	if a := r.ask(t, "heater", `"command":"stop"`); a.Accepted || !strings.Contains(joined(a.Reasons), "checked for commissioning") {
		t.Errorf("a stop under a check was answered %+v", a)
	}
	if a := r.ask(t, "heater", `"command":"withdraw","request":"stop"`); !a.Accepted {
		t.Errorf("a withdrawal under a check was answered %+v, want accepted", a)
	}
}

// REQ-HA-REQUEST-ANSWER-001.C2: after a refused request every request in force
// is as it was, and nothing is adjusted to fit: a refused forced run, target
// and stop leave the book as it was and a forced run above the allowed power
// is not held at the allowed power.
func TestARefusedRequestChangesNothing(t *testing.T) {
	r := newIntakeRig(t)
	if a := r.ask(t, "heater", `"command":"forced_run","power_w":2000,"minutes":30`); !a.Accepted {
		t.Fatal(a)
	}
	if a := r.ask(t, "heater", `"command":"target","kwh":4`); !a.Accepted {
		t.Fatal(a)
	}
	before := fmt.Sprintf("%+v", r.loop.held("heater"))
	carBefore := fmt.Sprintf("%+v", r.loop.held("car"))
	r.loop.mu.Lock()
	calls := r.loop.calls
	r.loop.mu.Unlock()
	for _, f := range []string{
		`"command":"forced_run","power_w":2500,"minutes":30`,
		`"command":"target","kwh":500`,
		`"command":"forced_run","power_w":2000`,
	} {
		if a := r.ask(t, "heater", f); a.Accepted {
			t.Fatalf("%s was accepted", f)
		}
	}
	if a := r.ask(t, "car", `"command":"stop"`); a.Accepted {
		t.Fatal("a stop the policy does not allow was accepted")
	}
	if a := r.ask(t, "car", `"command":"forced_run","power_w":9000,"minutes":30`); a.Accepted {
		t.Fatal("a forced run above the allowed power was accepted")
	}
	if got := fmt.Sprintf("%+v", r.loop.held("heater")); got != before {
		t.Errorf("refused requests changed the heater's requests:\nbefore %s\nafter  %s", before, got)
	}
	if got := fmt.Sprintf("%+v", r.loop.held("car")); got != carBefore {
		t.Errorf("refused requests changed the car's requests: %s", got)
	}
	r.loop.mu.Lock()
	defer r.loop.mu.Unlock()
	if r.loop.calls != calls {
		t.Errorf("the loop was handed %d requests the intake refused", r.loop.calls-calls)
	}
}

// REQ-HA-REQUEST-ANSWER-001.C3: the answer is published within the configured
// answer time of the request reaching the program, with the time the broker
// has left, so a slow broker cannot make it late. Boundary: a request handled
// exactly at the answer time is acted on and answered. Near-miss: one
// nanosecond later it is not acted on, and is answered asking to resend.
func TestTheAnswerIsPublishedWithinTheAnswerTime(t *testing.T) {
	for _, c := range []struct {
		name     string
		held     time.Duration
		accepted bool
	}{
		{"positive: handled at once", 0, true},
		{"boundary: handled exactly at the answer time", answerTime, true},
		{"near-miss: a nanosecond past the answer time", answerTime + time.Nanosecond, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newIntakeRig(t)
			// A first request holds the worker inside the loop while the second
			// waits its turn.
			r.loop.gate, r.loop.entered = make(chan struct{}), make(chan struct{}, 1)
			r.send("heater", `{"id":"first","command":"stop"}`)
			<-r.loop.entered
			r.send("heater", `{"id":"second","command":"forced_run","power_w":2000,"minutes":10}`)
			r.clk.Advance(c.held)
			close(r.loop.gate)
			a := r.conn.answerTo(t, "second")
			if a.Accepted != c.accepted {
				t.Fatalf("held %v: answered %+v, want accepted=%v", c.held, a, c.accepted)
			}
			if !c.accepted {
				if !strings.Contains(joined(a.Reasons), "send it again") {
					t.Errorf("the late request's answer is %+v, want it to ask for a resend", a)
				}
				if got := r.loop.held("heater"); len(got) != 1 || got[0].Kind != request.Stop {
					t.Errorf("a request handled too late changed the book: %+v", got)
				}
			}
			var last pubd
			r.conn.mu.Lock()
			for _, m := range r.conn.log {
				if m.topic == "solcharge/answer" && strings.Contains(m.payload, `"second"`) {
					last = m
				}
			}
			r.conn.mu.Unlock()
			if left := max(answerTime-c.held, time.Millisecond); last.wait > left && c.held <= answerTime {
				t.Errorf("the broker was given %v to take an answer with only %v of the answer time left", last.wait, left)
			}
		})
	}
}

// OBL-SAFETY-001.C14, REQ-HA-REQUEST-ANSWER-001.C2: a retained or redelivered
// copy, an id already accepted in this run, a payload that cannot be read and
// one with no id are each ignored: no answer, no change, nothing handed to the
// loop. A readable command with an id and a bad value is answered.
func TestRetainedRedeliveredAndUnreadableRequestsAreIgnored(t *testing.T) {
	r := newIntakeRig(t)
	topic := "solcharge/load/heater/command"
	body := `{"id":"x1","command":"forced_run","power_w":2000,"minutes":10}`
	r.in.Receive(broker.Message{Topic: topic, Payload: []byte(body), Replayed: true})
	for _, p := range []string{`not json`, `{"command":"stop"}`, `{"id":"","command":"stop"}`, `{"id":7,"command":"stop"}`, `[]`, `null`, ``} {
		r.in.Receive(broker.Message{Topic: topic, Payload: []byte(p)})
	}
	// A message after those, so the worker has gone through all before it.
	if a := r.ask(t, "heater", `"command":"stop"`); !a.Accepted {
		t.Fatal(a)
	}
	rs, _ := r.conn.answers(t)
	if len(rs) != 1 {
		t.Fatalf("%d answers after messages that were to be ignored, want only the one to the valid request: %+v", len(rs), rs)
	}
	r.loop.mu.Lock()
	calls := r.loop.calls
	r.loop.mu.Unlock()
	if calls != 1 {
		t.Errorf("the loop was handed %d requests, want only the valid one", calls)
	}
	// A copy of an answered id, even with another body, is not answered again.
	r.send("heater", `{"id":"c1","command":"forced_run","power_w":2000,"minutes":10}`)
	r.ask(t, "heater", `"command":"withdraw","request":"stop"`)
	if rs, _ := r.conn.answers(t); len(rs) != 2 {
		t.Errorf("a redelivered id was answered again: %+v", rs)
	}
	if got := r.loop.held("heater"); len(got) != 0 {
		t.Errorf("a redelivered request was acted on: %+v", got)
	}
	// A readable command with an id and a bad value is refused and answered.
	if a := r.ask(t, "heater", `"command":"forced_run","power_w":"x"`); a.Accepted {
		t.Errorf("a bad field value was accepted: %+v", a)
	}
	// Not a command topic at all: nothing.
	r.in.Receive(broker.Message{Topic: "solcharge/load/heater/other", Payload: []byte(body)})
}

// DEC-HA-CARD-AND-ANSWERED-COMMANDS: when requests arrive faster than they are
// handled, the excess are refused with an answer asking the sender to resend,
// never dropped unanswered, and what is handled is handled in order.
func TestRequestsBeyondWhatCanBeHandledAreRefusedWithAnAnswer(t *testing.T) {
	r := newIntakeRig(t)
	r.loop.gate, r.loop.entered = make(chan struct{}), make(chan struct{}, 1)
	r.send("heater", `{"id":"first","command":"stop"}`)
	<-r.loop.entered
	const total = 200 // the first waits in the loop, 64 more wait their turn, the rest are refused
	for n := 0; n < total; n++ {
		r.send("heater", fmt.Sprintf(`{"id":"n%d","command":"target","kwh":1}`, n))
	}
	close(r.loop.gate)
	refused, accepted := 0, 0
	for n := 0; n < total; n++ {
		a := r.conn.answerTo(t, fmt.Sprintf("n%d", n))
		switch {
		case a.Accepted:
			accepted++
		case strings.Contains(joined(a.Reasons), "send it again"):
			refused++
		default:
			t.Fatalf("request %d was refused for %v", n, a.Reasons)
		}
	}
	if accepted != 64 || refused != total-64 {
		t.Errorf("%d accepted and %d refused of %d, want exactly 64 waiting accepted and every other answered and refused", accepted, refused, total)
	}
	// Boundary: the 64th waiting request is taken, the 65th is the first refused.
	if a := r.conn.answerTo(t, "n63"); !a.Accepted {
		t.Errorf("the 64th waiting request was answered %+v, want accepted", a)
	}
	if a := r.conn.answerTo(t, "n64"); a.Accepted {
		t.Errorf("the 65th waiting request was answered %+v, want refused", a)
	}
}

// DEC-HA-CARD-AND-ANSWERED-COMMANDS, REQ-HA-REQUEST-ANSWER-001.C2: the plain
// controls publish the same commands and get the same answers. Stop is a
// switch whose off withdraws the held stop; the forced-run switch starts the
// minutes last entered at the greatest power the policy allows, and with none
// entered is refused asking for them; each press is answered with its own id;
// withdrawing what is not held is accepted and changes nothing.
func TestPlainControlsPublishTheSameCommandsAndAreAnswered(t *testing.T) {
	r := newIntakeRig(t)
	press := func(load, key, payload string) {
		r.in.Receive(broker.Message{Topic: "solcharge/load/" + load + "/" + key + "/set", Payload: []byte(payload)})
	}
	// The car's policy allows no stop, so no stop control is taken for it.
	if r.in.Handles("solcharge/load/car/stop/set") || !r.in.Handles("solcharge/load/heater/stop/set") {
		t.Fatal("the stop control is taken for a load whose policy allows no stop, or not for one that does")
	}
	press("heater", "stop", "ON")
	eventually(t, "the stop is held", func() bool { return len(r.loop.held("heater")) == 1 })
	press("heater", "stop", "OFF")
	eventually(t, "the stop is withdrawn", func() bool { return len(r.loop.held("heater")) == 0 })
	press("heater", "stop", "OFF") // nothing held: accepted, nothing changes
	press("heater", "forced_run", "ON")
	eventually(t, "the refusal to start with no minutes", func() bool {
		rs, _ := r.conn.answers(t)
		return len(rs) == 4
	})
	rs, _ := r.conn.answers(t)
	if last := rs[3]; last.Accepted || !strings.Contains(joined(last.Reasons), "set the minutes for the forced run first") || len(r.loop.held("heater")) != 0 {
		t.Fatalf("the forced run with no minutes was answered %+v and held %+v", last, r.loop.held("heater"))
	}
	press("car", "forced_run_minutes", "45")
	press("car", "forced_run", "ON")
	eventually(t, "the forced run is held", func() bool { return len(r.loop.held("car")) == 1 })
	got := r.loop.held("car")[0]
	if got.Kind != request.Forced || got.W != 3000 || !got.Until.Equal(t0.Add(45*time.Minute)) {
		t.Errorf("the plain forced run is %+v, want 3000 W (the policy's greatest) until 45 minutes on", got)
	}
	press("car", "forced_run", "OFF")
	eventually(t, "the forced run is withdrawn", func() bool { return len(r.loop.held("car")) == 0 })
	press("car", "session_target_kwh", "12")
	eventually(t, "the target is held", func() bool { return len(r.loop.held("car")) == 1 })
	press("car", "session_target_kwh", "81") // above the most
	eventually(t, "the refusal is shown", func() bool { return strings.HasPrefix(r.in.State("car").Answer, "Refused:") })
	if st := r.in.State("car"); !strings.Contains(st.AnswerFull, "at most the most allowed, 80 kWh") || st.TargetKWh != 12 {
		t.Errorf("the car's latest answer is %+v", st)
	}
	// An unreadable press is ignored, and every press that was handled has its
	// own id.
	press("car", "forced_run", "maybe")
	press("car", "session_target_kwh", "lots")
	rs, _ = r.conn.answers(t)
	ids := map[string]bool{}
	for _, a := range rs {
		if ids[a.ID] {
			t.Errorf("the id %s answers two presses", a.ID)
		}
		ids[a.ID] = true
	}
	if len(rs) != 9 {
		t.Errorf("%d answers to 9 presses (and 2 unreadable that are ignored)", len(rs))
	}
}

// lastFor is the latest answer published under the id.
func (p *pubs) lastFor(t *testing.T, id string) reply {
	t.Helper()
	rs, _ := p.answers(t)
	for k := len(rs) - 1; k >= 0; k-- {
		if rs[k].ID == id {
			return rs[k]
		}
	}
	t.Fatalf("no answer to %s", id)
	return reply{}
}
