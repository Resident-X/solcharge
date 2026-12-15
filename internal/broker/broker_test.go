package broker_test

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/broker/brokertest"
)

// inbox collects what the link hands on.
type inbox struct {
	mu   sync.Mutex
	msgs []broker.Message
}

func (b *inbox) take(m broker.Message) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.msgs = append(b.msgs, m)
}

func (b *inbox) all() []broker.Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]broker.Message(nil), b.msgs...)
}

// wait waits for the n-th message to arrive.
func (b *inbox) wait(t *testing.T, n int) broker.Message {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ms := b.all(); len(ms) >= n {
			return ms[n-1]
		}
	}
	t.Fatalf("message %d never arrived; got %+v", n, b.all())
	return broker.Message{}
}

const id = "solcharge-test"

func connect(t *testing.T, b *brokertest.Broker, in *inbox) *broker.Link {
	t.Helper()
	l, err := broker.Connect(broker.Options{URL: b.URL, ClientID: id, Topics: []string{"site/grid"}, Retry: 20 * time.Millisecond}, in.take)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	waitSubscribed(t, l)
	return l
}

// waitSubscribed waits for the link's first connection to be subscribed.
func waitSubscribed(t *testing.T, l *broker.Link) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if l.Subscribed() {
			return
		}
	}
	t.Fatal("the link never connected and subscribed")
}

// OBL-SAFETY-001.C14, REQ-FRESHNESS-001.C2: a retained message,
// published before the link connected, is marked replayed at the intake on
// connect and again on every reconnect; a message published while the link
// runs is not; and the session starts clean, so a message published while the
// link was disconnected is never delivered on its return.
func TestRetainedMarkedReplayedAndSessionClean(t *testing.T) {
	b := brokertest.Start(t)
	b.Publish(t, "site/grid", []byte("-6000"), true)
	in := &inbox{}
	connect(t, b, in)
	if m := in.wait(t, 1); !m.Replayed || string(m.Payload) != "-6000" {
		t.Errorf("the retained message on connect was handed on as %+v, want it marked replayed", m)
	}
	b.Publish(t, "site/grid", []byte("-100"), false)
	if m := in.wait(t, 2); m.Replayed || string(m.Payload) != "-100" {
		t.Errorf("a message published while the link runs was handed on as %+v, want it current", m)
	}
	if !b.Drop(id) {
		t.Fatal("the link is not connected")
	}
	// Published while the link is away: a clean session never delivers it.
	b.Publish(t, "site/grid", []byte("-7777"), false)
	b.Reconnected(id)
	if m := in.wait(t, 3); !m.Replayed || string(m.Payload) != "-6000" {
		t.Errorf("the retained message on reconnect was handed on as %+v, want it marked replayed", m)
	}
	b.Publish(t, "site/grid", []byte("-200"), false)
	in.wait(t, 4)
	for _, m := range in.all() {
		if string(m.Payload) == "-7777" {
			t.Errorf("a message queued while the link was away was delivered on its return: %+v", m)
		}
	}
}

// fake is a message as the client library delivers it.
type fake struct {
	mqtt.Message
	retained, dup bool
}

func (f fake) Topic() string   { return "t" }
func (f fake) Payload() []byte { return []byte("1") }
func (f fake) Retained() bool  { return f.retained }
func (f fake) Duplicate() bool { return f.dup }

// REQ-FRESHNESS-001.C2: the intake marks a redelivered message as
// replayed, as it does a retained one, and only those.
func TestIntakeMarksRedelivered(t *testing.T) {
	for _, c := range []struct {
		retained, dup, want bool
	}{{false, false, false}, {true, false, true}, {false, true, true}, {true, true, true}} {
		if got := broker.FromClient(fake{retained: c.retained, dup: c.dup}).Replayed; got != c.want {
			t.Errorf("retained %v, redelivered %v: replayed %v, want %v", c.retained, c.dup, got, c.want)
		}
	}
}

// DEC-SITE-MEASUREMENTS-FROM-THE-BROKER, REQ-FRESHNESS-001.C2: a broker that
// cannot be reached at the start is treated as one lost later: the link
// starts anyway, reports each failed attempt, and connects and subscribes
// when the broker appears.
func TestUnreachableBrokerRetriedAndReported(t *testing.T) {
	addr := brokertest.FreeAddress(t)
	var log syncBuf
	in := &inbox{}
	l, err := broker.Connect(broker.Options{URL: "tcp://" + addr, ClientID: id, Topics: []string{"site/grid"}, Retry: 20 * time.Millisecond, Log: &log}, in.take)
	if err != nil {
		t.Fatalf("an unreachable broker refused the start: %v", err)
	}
	t.Cleanup(l.Close)
	for end := time.Now().Add(5 * time.Second); !strings.Contains(log.String(), "Connect failed") && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	if !strings.Contains(log.String(), "Connect failed") {
		t.Errorf("no failed attempt was reported; log %q", log.String())
	}
	if l.Subscribed() {
		t.Error("the link claims to be subscribed with no broker")
	}
	b := brokertest.StartAt(t, addr)
	waitSubscribed(t, l)
	b.Publish(t, "site/grid", []byte("-1"), false)
	in.wait(t, 1)
}

// syncBuf is a log buffer safe to write from the client library's goroutines.
type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// OBL-SAFETY-001.C14: no message is handed on after Close returns: a handler
// still running when Close is called is waited for, and none starts later.
func TestCloseWaitsForHandlerInFlight(t *testing.T) {
	b := brokertest.Start(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var after atomic.Bool // set when a handler call ends
	l, err := broker.Connect(broker.Options{URL: b.URL, ClientID: id, Topics: []string{"site/grid"}}, func(broker.Message) {
		once.Do(func() { close(entered) })
		<-release
		after.Store(true)
	})
	if err != nil {
		t.Fatal(err)
	}
	waitSubscribed(t, l)
	b.Publish(t, "site/grid", []byte("1"), false)
	<-entered
	closed := make(chan struct{})
	go func() { l.Close(); close(closed) }()
	select {
	case <-closed:
		t.Fatal("Close returned while a handler was still running")
	case <-time.After(400 * time.Millisecond):
	}
	close(release)
	<-closed
	if !after.Load() {
		t.Error("Close returned before the running handler ended")
	}
}

// REQ-HA-UNAVAILABLE-001.C1: a link given a will has it published, retained, by
// the broker when the connection ends without a clean disconnect, and not when
// the link is closed cleanly; Publish reaches subscribers and refuses while there
// is no connection, never queueing for a later one.
func TestWillPublishedOnlyOnUncleanEnd(t *testing.T) {
	b := brokertest.Start(t)
	got := make(chan broker.Message, 8)
	watcher, err := broker.Connect(broker.Options{URL: b.URL, ClientID: "watcher", Topics: []string{"sys/#"}, Retry: 20 * time.Millisecond}, func(m broker.Message) { got <- m })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(watcher.Close)
	waitSubscribed(t, watcher)
	px := brokertest.NewProxy(t, b)
	opts := broker.Options{URL: px.URL, ClientID: id, Retry: 20 * time.Millisecond, KeepAlive: 2 * time.Second,
		Will: &broker.Will{Topic: "sys/status", Payload: []byte("offline"), Retain: true}}
	l, err := broker.Connect(opts, func(broker.Message) {})
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); !l.Connected() && time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
	}
	if err := l.Publish("sys/hello", []byte("hi"), false, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if m := <-got; m.Topic != "sys/hello" || string(m.Payload) != "hi" {
		t.Errorf("published, the watcher saw %+v", m)
	}
	px.Cut()
	select {
	case m := <-got:
		if m.Topic != "sys/status" || string(m.Payload) != "offline" {
			t.Errorf("the will is %+v", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the will was not published when the connection was lost")
	}
	l.Close()
	if err := l.Publish("sys/late", []byte("x"), false, time.Second); err != broker.ErrNotConnected {
		t.Errorf("a closed link published: %v", err)
	}
	select {
	case m := <-got:
		if m.Topic != "sys/status" {
			t.Errorf("a clean close published %+v", m)
		}
	case <-time.After(300 * time.Millisecond):
	}
}
