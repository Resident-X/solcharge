package loop_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// requestProgram is the running loop, the one-off request intake and the
// home-automation publisher on one test broker, over a simulated load: a
// command goes in on the load's command topic and the retained progress
// entities are read back.
type requestProgram struct {
	t         *testing.T
	r         *rig
	views     views // every decision's view, as the program's own count of the latest start
	pub       *ha.Publisher
	link      *broker.Link // the program's own
	publog    publisherLog
	stopMeter func()
	w         mqtt.Client // the reader
	got       inbox       // what the reader has received
	marks     atomic.Int64
	n         int
}

// inbox is what the reader has received. The messages it holds are read through
// [requestProgram.read] alone, which waits first for delivery; the one
// exception is the answer to a request just sent ([inbox.answered]), which the
// reader cannot already hold.
type inbox struct {
	mu     sync.Mutex
	last   map[string]string
	answer map[string]string
	count  map[string]int // how many answers each id has had
	marks  map[string]bool

	// While delivery is held, every message but an answer waits in waiting, in
	// order; queued is closed once a read's marker waits behind them.
	holding bool
	waiting [][2]string
	queued  chan struct{}
}

const (
	answerTopic = "solcharge/answer"
	// markerTopic carries a read's marker: outside the load and site topics.
	markerTopic = "harness/marker"
)

func (b *inbox) receive(topic, payload string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.holding || topic == answerTopic {
		b.apply(topic, payload)
		return
	}
	b.waiting = append(b.waiting, [2]string{topic, payload})
	if topic == markerTopic && b.queued != nil {
		close(b.queued)
		b.queued = nil
	}
}

// apply stores one message; the caller holds mu.
func (b *inbox) apply(topic, payload string) {
	b.last[topic] = payload
	if topic == markerTopic {
		b.marks[payload] = true
	}
	if topic == answerTopic {
		var a struct{ ID string }
		if json.Unmarshal([]byte(payload), &a) == nil {
			b.answer[a.ID] = payload
			b.count[a.ID]++
		}
	}
}

// hold keeps what is delivered from now on, answers apart, from the reader
// until [inbox.release]. The channel is closed once a read's marker is kept.
func (b *inbox) hold() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	queued := make(chan struct{})
	b.holding, b.queued = true, queued
	return queued
}

// release delivers what was held, in the order it arrived.
func (b *inbox) release() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, m := range b.waiting {
		b.apply(m[0], m[1])
	}
	b.holding, b.waiting, b.queued = false, nil, nil
}

// marked reports whether the reader has the marker.
func (b *inbox) marked(mark string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.marks[mark]
}

// answered is the latest answer under the id and how many it has had.
func (b *inbox) answered(id string) (string, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.answer[id], b.count[id]
}

// publisherLog keeps the publisher's report of a failure to publish: a failed
// publish leaves no round pending, so a read asks this too.
type publisherLog struct {
	mu      sync.Mutex
	failure string
}

func (l *publisherLog) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failure = strings.TrimSpace(string(b))
	if strings.HasSuffix(l.failure, "works again") {
		l.failure = ""
	}
	return len(b), nil
}

func (l *publisherLog) failing() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.failure
}

const carTopic = "solcharge/load/car/"

// lateRequests lets the intake reach the loop the rig makes after it.
type lateRequests struct{ r **rig }

func (l lateRequests) CheckRequest(n string, q request.Request) error {
	return (*l.r).loop.CheckRequest(n, q)
}
func (l lateRequests) Request(n string, q request.Request) error { return (*l.r).loop.Request(n, q) }
func (l lateRequests) Withdraw(n string, k request.Kind) error   { return (*l.r).loop.Withdraw(n, k) }
func (l lateRequests) PreviewRequest(n string, q request.Request) (loop.RequestPreview, error) {
	return (*l.r).loop.PreviewRequest(n, q)
}
func (l lateRequests) PreviewWithdraw(n string, k request.Kind) (loop.RequestPreview, error) {
	return (*l.r).loop.PreviewWithdraw(n, k)
}
func (l lateRequests) Held(n string, k request.Kind) bool {
	return *l.r != nil && (*l.r).loop.Held(n, k)
}

func startRequestProgram(t *testing.T, start time.Time, policy string) *requestProgram {
	t.Helper()
	return startProgram(t, start, policy, false)
}

// startProgram is the program of [startRequestProgram], with the owner's
// policy entry and the policy's presentation too where owner is set.
func startProgram(t *testing.T, start time.Time, policy string, owner bool) *requestProgram {
	t.Helper()
	return startProgramOn(t, start, policy, owner, fixture)
}

// startProgramOn is [startProgram] on the installation configuration site
// instead of the fixture. Each wrap stands between the intake and the loop.
func startProgramOn(t *testing.T, start time.Time, policy string, owner bool, site string, wrap ...func(lateRequests) ha.RequestLoop) *requestProgram {
	t.Helper()
	b := brokertest.Start(t)
	p := &requestProgram{t: t, got: inbox{last: map[string]string{}, answer: map[string]string{}, count: map[string]int{}, marks: map[string]bool{}}}
	p.w = mqtt.NewClient(mqtt.NewClientOptions().AddBroker(b.URL).SetClientID("watcher").SetCleanSession(true))
	if tok := p.w.Connect(); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatal("the watcher cannot connect")
	}
	t.Cleanup(func() { p.w.Disconnect(100) })
	if tok := p.w.Subscribe("#", 1, func(_ mqtt.Client, m mqtt.Message) {
		p.got.receive(m.Topic(), string(m.Payload()))
	}); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatal("the watcher cannot subscribe")
	}
	text := strings.Replace(windowText(policy), fixture, site, 1)
	if strings.Contains(policy, "  priority:") {
		text = site + "standing_policy:\n" + policy // the policy lists its own order
	}
	inst, rep := config.Parse([]byte(text), device.Compiled())
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	var rg *rig
	var intake *ha.Intake
	p.r = newRigAt(t, start, text, load.Passes{"car": true}, nil, func(o *loop.Options) {
		var ls []ha.RequestLoad
		for i, ld := range inst.Loads() {
			floor, ceiling := inst.PowerLimits(i)
			ls = append(ls, ha.RequestLoad{Name: ld.Name, FloorW: floor, CeilingW: ceiling, Policy: inst.Policy().OneOffOf(ld.Name)})
		}
		var requests ha.RequestLoop = lateRequests{&rg}
		for _, w := range wrap {
			requests = w(lateRequests{&rg})
		}
		ro := ha.RequestOptions{Clock: o.Clock, Base: "solcharge", Loop: requests, Loads: ls,
			MaxTargetKWh: inst.Policy().MaxTargetKWh, AnswerTime: inst.Tuning().AnswerTime,
			Changed: func() { p.pub.Refresh() }}
		if owner {
			ro.Policy = &ha.PolicyOptions{Start: inst.Policy(), Source: ha.SourceFile, Check: inst.CheckPolicy,
				Apply:   func(q config.Policy, doc json.RawMessage) { rg.loop.SetPolicy(q, doc) },
				Preview: func(q config.Policy) []loop.TodayDemand { return rg.loop.PreviewPolicy(q) }}
		}
		intake = ha.NewIntake(ro)
		ho := ha.Options{Clock: o.Clock, Names: config.HomeAutomation{BaseTopic: "solcharge", DiscoveryPrefix: "homeassistant", NodeID: "solcharge"},
			Interval: bound, Wait: time.Second, Requests: intake, Log: &p.publog}
		if owner {
			ho.Policy = intake
		}
		p.pub = ha.New(ho)
		o.Observe = func(ob loop.Observation) { p.pub.Observe(ob); p.views.set(ob) }
		o.MaxAlerts = inst.Tuning().AlertHistoryLen
	})
	rg = p.r
	p.pub.ReadAlerts(p.r.loop.Alerts)
	l, err := broker.Connect(broker.Options{URL: b.URL, ClientID: "solcharge-program", Topics: append(p.pub.Topics(), intake.Topics()...),
		Retry: 20 * time.Millisecond, Will: p.pub.Will(), OnConnect: p.pub.Connected}, func(m broker.Message) {
		if intake.Handles(m.Topic) {
			intake.Receive(m)
			return
		}
		p.pub.Receive(m)
	})
	if err != nil {
		t.Fatal(err)
	}
	p.link = l
	p.pub.Attach(l)
	intake.Attach(l)
	t.Cleanup(func() { intake.Close(); p.pub.Close(); l.Close() })
	p.r.site.SetHouse(simsite.Constant(500))
	p.r.site.SetSolar(simsite.Constant(0))
	p.r.loop.Start()
	p.stopMeter = p.r.meter(time.Second)
	t.Cleanup(func() { p.stopMeter(); p.r.loop.Stop() })
	return p
}

// catchUp bounds a read's wait for delivery and a poll's for a value; it only
// reports a failure.
const catchUp = 5 * time.Second

// read is the one way to read what the reader holds: it first waits until the
// reader has received everything the program had published, answers included.
// With no publishing round pending it publishes a marker on the program's own
// link, which the broker and the reader both keep in order behind all that the
// program published there before it, waits for the reader to have it, and reads
// if still no round is pending. It never ends the test, so it may run off the
// test goroutine (PER-MAINTAINER-001.C2).
func (p *requestProgram) read(bound time.Duration) (map[string]string, error) {
	end := time.Now().Add(bound)
	var why string
	for ; time.Now().Before(end); time.Sleep(time.Millisecond) {
		if why = p.unpublished(); why != "" {
			continue
		}
		mark := strconv.FormatInt(p.marks.Add(1), 10)
		if err := p.link.Publish(markerTopic, []byte(mark), false, time.Until(end)); err != nil {
			why = "the program's link did not take the marker: " + err.Error()
			continue // the link connects in the background
		}
		for !p.got.marked(mark) {
			if !time.Now().Before(end) {
				return nil, fmt.Errorf("the reader has not received what the program published within %s", bound)
			}
			time.Sleep(time.Millisecond)
		}
		if why = p.unpublished(); why == "" {
			p.got.mu.Lock()
			defer p.got.mu.Unlock()
			return maps.Clone(p.got.last), nil
		}
	}
	return nil, fmt.Errorf("the reader has not caught up within %s: %s", bound, why)
}

// unpublished says why the program's view may not all be published yet, or
// nothing.
func (p *requestProgram) unpublished() string {
	if p.pub.RoundPending() {
		return "a publishing round is pending"
	}
	return p.publog.failing()
}

// view is [requestProgram.read], failing the test when the reader never catches
// up.
func (p *requestProgram) view() map[string]string {
	p.t.Helper()
	v, err := p.read(catchUp)
	if err != nil {
		p.t.Fatal(err)
	}
	return v
}

func (p *requestProgram) get(topic string) string {
	p.t.Helper()
	return p.view()[topic]
}

// poll waits, in real time, until ok holds of what is read; the virtual clock
// is not touched.
func (p *requestProgram) poll(ok func(map[string]string) bool) (v map[string]string, err error) {
	for end := time.Now().Add(catchUp); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if v, err = p.read(catchUp); err != nil || ok(v) {
			return v, err
		}
	}
	return v, errors.New("it never did")
}

// settle waits until the load's topic holds the value.
func (p *requestProgram) settle(leaf, want string) {
	p.t.Helper()
	v, err := p.poll(func(v map[string]string) bool { return v[carTopic+leaf] == want })
	if err != nil {
		p.t.Fatalf("%s is %q, want %q: %v", leaf, v[carTopic+leaf], want, err)
	}
}

// unavailable waits for the entity to be shown as not applying.
func (p *requestProgram) unavailable(leaf string) {
	p.t.Helper()
	p.settle(leaf+"/availability", ha.Offline)
}

// request sends a command and returns its answer. The wait for the answer is
// the one that does not go through [requestProgram.read]: the reader cannot
// already hold it, as the answers it holds under the id are counted before the
// command is sent.
func (p *requestProgram) request(topic, id, body string) string {
	p.t.Helper()
	_, was := p.got.answered(id)
	payload := strings.Replace(body, "{", fmt.Sprintf(`{"id":%q,`, id), 1)
	if tok := p.w.Publish(topic, 1, false, payload); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		p.t.Fatal("the command was not sent")
	}
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if a, n := p.got.answered(id); n > was {
			return a
		}
	}
	p.t.Fatalf("no answer to %s", payload)
	return ""
}

// command sends a command on the load's command topic and returns its answer.
func (p *requestProgram) command(body string) string {
	p.t.Helper()
	p.n++
	return p.request(carTopic+"command", fmt.Sprintf("c%d", p.n), body)
}

func (p *requestProgram) target(kwh float64, by time.Time) {
	p.t.Helper()
	if a := p.command(fmt.Sprintf(`{"command":"target","kwh":%g,"by":%q}`, kwh, by.Format(time.RFC3339))); !strings.Contains(a, `"accepted":true`) {
		p.t.Fatalf("the target was not accepted: %s", a)
	}
}

// sessionOpen has the car registered with a session open, with the energy
// register at wh.
func (p *requestProgram) sessionOpen(wh float64) {
	registerAt(p.r, 0)
	p.r.clock.Advance(10 * time.Second)
	// The program is connected and showing no demand before a command is sent.
	p.settle("demand_source", "none")
	if wh > 0 {
		registerAt(p.r, wh)
		p.r.clock.Advance(10 * time.Second)
	}
}

// REQ-HA-LOAD-PROGRESS-001.C1, REQ-HA-LOAD-PROGRESS-001.C2,
// JRN-SESSION-TARGET-001.C5, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: a target
// with a deadline sent on the load's command topic is, as soon as it is
// accepted, the demand the load's device shows: its source a one-off request,
// its target and deadline, when it is expected to be met and whether that needs
// grid import. Before the command the device showed no demand, and the virtual
// clock is not advanced after the answer.
func TestOneOffTargetWithADeadlineIsShownOnTheLoadsDeviceAsSoonAsItIsAccepted(t *testing.T) {
	p := startRequestProgram(t, t0, "")
	p.sessionOpen(0)
	p.settle("demand_source", "none")
	p.unavailable("target_wh")
	deadline := t0.Add(8 * time.Hour)
	p.target(3, deadline)
	// Boundary: no clock advance since the accepted answer.
	p.settle("demand_source", loop.SourceOneOff)
	p.settle("demand", "one-off target")
	p.settle("target_wh", "3000.0")
	p.settle("expectation", loop.ExpectedByIt)
	p.settle("grid_import_needed", "OFF")
	p.settle("overdue", "OFF")
	if p.get(carTopic+"expected_completion/availability") != ha.Online || p.get(carTopic+"deadline/availability") != ha.Online {
		t.Error("the expected completion and the deadline are not shown for a one-off target with a deadline")
	}
	got, err := time.Parse(time.RFC3339, p.get(carTopic+"deadline"))
	if err != nil || !got.Equal(deadline) {
		t.Errorf("deadline shown %q, want %s", p.get(carTopic+"deadline"), deadline.Format(time.RFC3339))
	}
	if e, err := time.Parse(time.RFC3339, p.get(carTopic+"expected_completion")); err != nil || !e.After(t0) || e.After(deadline) {
		t.Errorf("expected completion %q, want a time before the deadline", p.get(carTopic+"expected_completion"))
	}
}

// REQ-HA-LOAD-PROGRESS-001.C2, JRN-SESSION-TARGET-001.C5: a one-off target
// that cannot be met by its deadline is shown as missed, overdue from the
// deadline; a second short of it it is not.
func TestOneOffTargetShowsOverdueAtItsDeadline(t *testing.T) {
	start := t0.Add(6*time.Hour + 30*time.Minute)
	p := startRequestProgram(t, start, "")
	p.sessionOpen(0)
	deadline := t0.Add(7 * time.Hour) // 18:00 local
	p.target(8, deadline)
	p.settle("grid_import_needed", "ON")
	registerAt(p.r, 2300)
	p.r.clock.Advance(deadline.Add(-2 * time.Second).Sub(p.r.clock.Now())) // two seconds before the deadline
	p.settle("overdue", "OFF")
	p.r.clock.Advance(2 * time.Second) // the deadline
	p.settle("overdue", "ON")
	p.settle("expectation", loop.ExpectedMissed)
	p.settle("demand_source", loop.SourceOneOff)
}

// REQ-HA-LOAD-PROGRESS-001.C2, JRN-SESSION-TARGET-001.C5: a one-off target is
// shown as needing grid import from the program's own count of its latest
// start, as the decision counts it (the first decision at or after it), and
// not at the decision before: the instant is read from the decision's own view,
// not set by hand.
func TestOneOffTargetShowsGridImportAtTheLatestStart(t *testing.T) {
	p := startRequestProgram(t, t0.Add(6*time.Hour+30*time.Minute), "")
	p.sessionOpen(0)
	p.target(3, t0.Add(10*time.Hour)) // 21:00 local, the latest start well after now
	latest := func() time.Time { return p.views.last().Loads[0].Progress.LatestStart }
	ls := latest()
	if ls.IsZero() || !ls.After(p.r.clock.Now().Add(10*time.Second)) {
		t.Fatalf("latest start %s, want one well after now (%s)", ls, p.r.clock.Now())
	}
	p.r.clock.Advance(ls.Sub(p.r.clock.Now()).Truncate(time.Second) - 5*time.Second) // whole seconds, on the decisions' grid
	for next := p.r.clock.Now().Add(time.Second); next.Before(latest()); next = p.r.clock.Now().Add(time.Second) {
		p.r.clock.Advance(time.Second)
	}
	// The newest decision is the last one before the latest start.
	decidedAtNow := func() loop.Observation {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
			if o := p.views.last(); o.At.Equal(p.r.clock.Now()) {
				return o
			}
		}
		t.Fatalf("no decision at %s, the newest is at %s", p.r.clock.Now(), p.views.last().At)
		return loop.Observation{}
	}
	o := decidedAtNow()
	if g := o.Loads[0].Progress; !o.At.Before(g.LatestStart) || g.ImportNeeded {
		t.Fatalf("decision at %s, latest start %s, import needed %v: want the last decision before it, not needing import", o.At, g.LatestStart, g.ImportNeeded)
	}
	p.settle("grid_import_needed", "OFF")
	p.r.clock.Advance(time.Second)
	o = decidedAtNow()
	if g := o.Loads[0].Progress; o.At.Before(g.LatestStart) || !g.ImportNeeded {
		t.Fatalf("decision at %s, latest start %s, import needed %v: want the first decision at or after it, needing import", o.At, g.LatestStart, g.ImportNeeded)
	}
	p.settle("grid_import_needed", "ON")
}

// REQ-HA-LOAD-PROGRESS-001.C1, REQ-ONE-OFF-LIFETIME-001.C1, JRN-SESSION-TARGET-001.C5:
// a target the intake refuses leaves the entities as they were: with no
// session open the answer is a refusal with the reason, and the load shows no
// demand; a target with a deadline already passed is refused the same way and
// the one-off target already shown is untouched.
func TestRefusedTargetLeavesTheDemandShownAsItWas(t *testing.T) {
	t.Run("no session open", func(t *testing.T) {
		p := startRequestProgram(t, t0, "")
		p.sessionOpen(0)
		since := p.r.unplug(t)
		p.r.clock.Advance(since.Add(31 * time.Second).Sub(p.r.clock.Now())) // past the configured absence
		p.settle("demand_source", "none")
		a := p.command(fmt.Sprintf(`{"command":"target","kwh":3,"by":%q}`, t0.Add(8*time.Hour).Format(time.RFC3339)))
		if !strings.Contains(a, `"accepted":false`) || !strings.Contains(a, "No session is open") {
			t.Fatalf("answer %s, want a refusal that says no session is open", a)
		}
		p.settle("demand_source", "none")
		p.settle("demand", "none")
		p.unavailable("target_wh")
		p.unavailable("deadline")
	})
	t.Run("deadline already passed", func(t *testing.T) {
		p := startRequestProgram(t, t0, "")
		p.sessionOpen(0)
		p.target(3, t0.Add(8*time.Hour))
		p.settle("target_wh", "3000.0")
		past := p.r.clock.Now()
		a := p.command(fmt.Sprintf(`{"command":"target","kwh":5,"by":%q}`, past.Format(time.RFC3339)))
		if !strings.Contains(a, `"accepted":false`) || !strings.Contains(a, "The deadline is not after the time of the request.") {
			t.Fatalf("answer %s, want a refusal that says the deadline is not after the request", a)
		}
		p.settle("demand_source", loop.SourceOneOff)
		p.settle("target_wh", "3000.0")
		got, err := time.Parse(time.RFC3339, p.get(carTopic+"deadline"))
		if want := t0.Add(8 * time.Hour); err != nil || !got.Equal(want) {
			t.Errorf("deadline shown %q, want the earlier %s untouched", p.get(carTopic+"deadline"), want.Format(time.RFC3339))
		}
	})
}

// REQ-HA-LOAD-PROGRESS-001.C1, JRN-SESSION-TARGET-001.C5: a one-off target
// that is withdrawn is no longer shown as the demand: the source and the target
// entities go back to no demand, from the decision the withdrawal triggers.
func TestWithdrawnOneOffTargetIsNoLongerShown(t *testing.T) {
	p := startRequestProgram(t, t0, "")
	p.sessionOpen(0)
	p.target(3, t0.Add(8*time.Hour))
	p.settle("demand_source", loop.SourceOneOff)
	if a := p.command(`{"command":"withdraw","request":"target"}`); !strings.Contains(a, `"accepted":true`) {
		t.Fatalf("the withdrawal was not accepted: %s", a)
	}
	p.settle("demand_source", "none")
	p.settle("demand", "none")
	p.unavailable("target_wh")
	p.unavailable("deadline")
	p.unavailable("expected_completion")
}

// REQ-HA-LOAD-PROGRESS-001.C1, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: a
// one-off target replaced by a newer one is still a one-off request, now with
// the new target and deadline and none of the old.
func TestReplacedOneOffTargetShowsTheNewTargetAndDeadlineAndNoneOfTheOld(t *testing.T) {
	p := startRequestProgram(t, t0, "")
	p.sessionOpen(0)
	p.target(3, t0.Add(8*time.Hour))
	p.settle("target_wh", "3000.0")
	second := t0.Add(9 * time.Hour)
	p.target(5, second)
	p.settle("target_wh", "5000.0")
	p.settle("demand_source", loop.SourceOneOff)
	got, err := time.Parse(time.RFC3339, p.get(carTopic+"deadline"))
	if err != nil || !got.Equal(second) {
		t.Errorf("deadline shown %q, want the new %s", p.get(carTopic+"deadline"), second.Format(time.RFC3339))
	}
}

// REQ-HA-LOAD-PROGRESS-001.C1: a one-off target is no longer shown once the
// session it was made in has ended, and once it is reached, to the Wh.
func TestOneOffTargetIsNoLongerShownWhenItsSessionEndsOrItIsReached(t *testing.T) {
	t.Run("reached", func(t *testing.T) {
		p := startRequestProgram(t, t0, "")
		p.sessionOpen(0)
		p.target(3, t0.Add(8*time.Hour))
		registerAt(p.r, 2999)
		p.r.clock.Advance(10 * time.Second)
		p.settle("delivered_wh", "2999.0")
		p.settle("demand_source", loop.SourceOneOff)
		registerAt(p.r, 3000)
		p.r.clock.Advance(10 * time.Second)
		p.settle("demand_source", "none")
		p.unavailable("target_wh")
	})
	t.Run("session ended", func(t *testing.T) {
		p := startRequestProgram(t, t0, "")
		p.sessionOpen(0)
		p.target(3, t0.Add(8*time.Hour))
		p.settle("demand_source", loop.SourceOneOff)
		// The session ends once the car has been gone for the configured
		// absence (30 s): a second short of it the target is still shown.
		since := p.r.unplug(t)
		p.r.clock.Advance(since.Add(29 * time.Second).Sub(p.r.clock.Now()))
		p.settle("demand_source", loop.SourceOneOff)
		p.r.clock.Advance(time.Second)
		p.settle("demand_source", "none")
		p.unavailable("target_wh")
	})
}

// REQ-HA-LOAD-PROGRESS-001.C1, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: a
// one-off target that replaced a standing target and is then withdrawn gives the
// device back the standing demand, its figures and its source.
func TestWithdrawnOneOffTargetGivesBackTheStandingDemand(t *testing.T) {
	p := startRequestProgram(t, t0.Add(6*time.Hour+30*time.Minute), evening)
	registerAt(p.r, 0)
	p.r.clock.Advance(10 * time.Second)
	p.settle("demand_source", loop.SourceStanding)
	p.settle("target_wh", "8000.0")
	p.target(12, t0.Add(7*time.Hour+time.Hour))
	p.settle("demand_source", loop.SourceOneOff)
	p.settle("target_wh", "12000.0")
	if a := p.command(`{"command":"withdraw","request":"target"}`); !strings.Contains(a, `"accepted":true`) {
		t.Fatalf("the withdrawal was not accepted: %s", a)
	}
	p.settle("demand_source", loop.SourceStanding)
	p.settle("demand", "by evening")
	p.settle("target_wh", "8000.0")
}
