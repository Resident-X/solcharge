package main

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// oldQuiet is longer than any fixed sleep the walks' checks once judged by.
const oldQuiet = 400 * time.Millisecond

func programLink(t *testing.T, b *brokertest.Broker, id string, topics []string, handle func(broker.Message)) *broker.Link {
	t.Helper()
	l, err := broker.Connect(broker.Options{URL: b.URL, ClientID: id, Topics: topics}, handle)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	// Subscribed, not only connected, so no command sent next is missed.
	waitFor(t, "the program's link to subscribe", l.Subscribed)
	return l
}

// heldFirst stands for the program's link and holds the first message put on it
// until release is called.
type heldFirst struct {
	closer
	mu       sync.Mutex
	taken    bool
	released chan struct{}
	release  func()
}

func newHeldFirst(t *testing.T, c closer) *heldFirst {
	h := &heldFirst{closer: c, released: make(chan struct{})}
	h.release = sync.OnceFunc(func() { close(h.released) })
	t.Cleanup(h.release)
	return h
}

func (h *heldFirst) Publish(topic string, payload []byte, retain bool, wait time.Duration) error {
	h.mu.Lock()
	first := !h.taken
	h.taken = true
	h.mu.Unlock()
	if first {
		<-h.released
	}
	return h.closer.Publish(topic, payload, retain, wait)
}

// PER-MAINTAINER-001.C2: a check that expects no answer is decided by the answer
// to a later refused command. It passes a command the program ignores; it fails
// a command answered only after the later one is sent, which a fixed sleep had
// passed, and one answered at once. The program's own intake takes the
// commands, and a refused command stands for an ignored one wrongly answered.
func TestACheckForNoAnswerSeesALateOne(t *testing.T) {
	for _, c := range []struct {
		name, payload  string
		held, answered bool
	}{
		{name: "ignored", payload: `{"policy":{}}`},
		{name: "answered late", payload: `{"id":"ignored","policy":{}}`, held: true, answered: true},
		{name: "answered at once", payload: `{"id":"ignored","policy":{}}`, answered: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := brokertest.Start(t)
			answers := collectAnswers(t, b)
			in := ha.NewIntake(ha.RequestOptions{Clock: simsite.NewVirtual(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)), Base: "solcharge",
				Policy: &ha.PolicyOptions{Check: func([]byte) (config.Policy, []string) { return config.Policy{}, []string{"refused"} }}})
			t.Cleanup(in.Close)
			link := newHeldFirst(t, programLink(t, b, "program", in.Topics(), in.Receive))
			if !c.held {
				link.release()
			}
			in.Attach(link)

			b.Publish(t, in.PolicyTopic(), []byte(c.payload), false)
			if c.held {
				time.Sleep(oldQuiet)
				if n := answers.count(); n != 0 {
					t.Fatalf("%d answer(s) arrived while the answer was held", n)
				}
			}
			others := answers.besides(0, func() answerSeen {
				b.Publish(t, in.PolicyTopic(), []byte(`{"id":"later","policy":{}}`), false)
				link.release()
				var got answerSeen
				waitFor(t, "the answer to the later command", func() bool {
					a, n := answers.to("later")
					got = a
					return n > 0
				})
				return got
			})
			switch {
			case !c.answered && len(others) != 0:
				t.Errorf("an ignored command failed the check: %+v", others)
			case c.answered && (len(others) != 1 || others[0].ID != "ignored"):
				t.Errorf("the check saw %+v, want the one answer to the command it expected none for", others)
			}
		})
	}
}

// readerWalk is a simulate-command walk's reader with no program running: a link
// standing for the program's and a publisher on it.
func readerWalk(t *testing.T, b *brokertest.Broker, link closer) *unreachableWalk {
	t.Helper()
	cfg := config.HomeAutomation{BaseTopic: "solcharge", DiscoveryPrefix: "homeassistant"}
	pub := ha.New(ha.Options{Zone: time.UTC, Clock: simsite.NewVirtual(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)), Names: cfg})
	t.Cleanup(pub.Close)
	w := &unreachableWalk{t: t, bound: 10 * time.Second}
	w.listen(watchBroker(t, b))
	w.pub.Store(pub)
	w.link.Store(&link)
	return w
}

// PER-MAINTAINER-001.C2: a simulate-command walk's read returns with what the
// program had published, delivered at once or held in the broker past the sleep
// it replaced, and keeps each availability payload in order.
func TestASimulateWalkReadWaitsForDelivery(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(map[bool]string{false: "delivered at once", true: "delivery held"}[held], func(t *testing.T) {
			b := brokertest.Start(t)
			link := &standIn{closer: programLink(t, b, "program", nil, func(broker.Message) {})}
			w := readerWalk(t, b, link)
			if held {
				link.hold = b.HoldAfterAck(t, "program", walkOther)
			}
			for _, p := range []string{"offline", "online"} {
				if err := link.Publish(walkOther, []byte(p), false, 5*time.Second); err != nil {
					t.Fatal(err)
				}
				if held {
					break
				}
			}
			want := "online"
			if held {
				want = "offline"
				time.Sleep(oldQuiet)
				if n := len(w.msgs); n != 0 {
					t.Fatalf("the reader has %d message(s) while delivery is held", n)
				}
			}
			if got := w.get(walkOther); got != want {
				t.Errorf("the read shows %q, want %q", got, want)
			}
			if got := strings.Join(w.history(walkOther), ","); got != map[bool]string{false: "offline,online", true: "offline"}[held] {
				t.Errorf("the availability kept is %q", got)
			}
		})
	}
}

// PER-MAINTAINER-001.C2: a read does not return while the program has a
// publishing round pending: with the round held on its first message the read
// gives up saying so, and once released it shows what the round published.
func TestASimulateWalkReadWaitsForThePublishingRound(t *testing.T) {
	b := brokertest.Start(t)
	real := programLink(t, b, "program", nil, func(broker.Message) {})
	w := readerWalk(t, b, real)
	pub, held := w.pub.Load(), newHeldFirst(t, real)
	pub.Observe(loop.Observation{})
	pub.Attach(held)
	if err := w.read(100 * time.Millisecond); err == nil || !strings.Contains(err.Error(), "a publishing round is still pending") {
		t.Fatalf("with a round held the read gave %v, want it to say a round is pending", err)
	}
	time.AfterFunc(oldQuiet, held.release)
	if got := w.get(walkStatus); got != ha.Online {
		t.Errorf("the read after the round shows the status %q, want %q", got, ha.Online)
	}
}

// PER-MAINTAINER-001.C2, DEC-BUILD-TIME-REPORTED-NOT-JUDGED: a walk whose reader
// never receives what was published fails at once and says so.
func TestASimulateWalkReaderThatNeverCatchesUpFailsTheWalk(t *testing.T) {
	b := brokertest.Start(t)
	w := readerWalk(t, b, programLink(t, b, "program", nil, func(broker.Message) {}))
	w.client.Disconnect(0)
	failed := &failureSeen{TB: t}
	w.t, w.bound = failed, 200*time.Millisecond
	returned := false
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.get(walkOther)
		returned = true
	}()
	<-done
	if returned || !strings.Contains(failed.said, "did not receive the marker") {
		t.Errorf("the read returned: %v, failing the walk with %q", returned, failed.said)
	}
}

// PER-MAINTAINER-001.C2, DEC-BUILD-TIME-REPORTED-NOT-JUDGED: an
// acknowledgement later than the program's own wait ends its publishing round,
// so a read on that link returns without what the round had still to send; on a
// simulate-command walk's link the round goes on and the read shows it.
func TestASimulateWalkLinkKeepsARoundWithALateAcknowledgementGoing(t *testing.T) {
	for _, patient := range []bool{false, true} {
		t.Run(map[bool]string{false: "the program's wait", true: "the walk's link"}[patient], func(t *testing.T) {
			b := brokertest.Start(t)
			var link closer = slowAck{closer: programLink(t, b, "program", nil, func(broker.Message) {}), takes: 6 * time.Second}
			if patient {
				link = patientLink{link}
			}
			w := readerWalk(t, b, link)
			pub := w.pub.Load()
			pub.Observe(loop.Observation{})
			pub.Attach(link)
			if got, want := w.get(walkStatus), map[bool]string{false: "", true: ha.Online}[patient]; got != want {
				t.Errorf("the read shows the status %q, want %q", got, want)
			}
		})
	}
}
