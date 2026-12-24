package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/Resident-X/solcharge/internal/broker"
)

// forcedPublish is a broker link whose publishes end as a case says: handed to
// the real link or not, and returning the given error.
type forcedPublish struct {
	closer
	deliver bool
	err     error
}

func (f forcedPublish) Publish(topic string, payload []byte, retain bool, wait time.Duration) error {
	if f.deliver {
		if err := f.closer.Publish(topic, payload, retain, wait); err != nil {
			return err
		}
	}
	return f.err
}

// forcedRig is the release rig with its simulated profile devices and one
// broker link of its own, the program not running.
func forcedRig(t *testing.T) (*relRig, *relLink, *broker.Link) {
	t.Helper()
	r := twoLoads(t, nil, nil)
	real, err := broker.Connect(broker.Options{URL: r.b.URL, ClientID: "forced-publisher"}, func(broker.Message) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(real.Close)
	waitFor(t, "the link to connect", real.Connected)
	return r, &relLink{r: r, closer: real}, real
}

// deviceTopic is a topic a simulated device takes.
func deviceTopic(t *testing.T, r *relRig) string {
	t.Helper()
	var topics []string
	for topic := range r.bridge.toDevice {
		topics = append(topics, topic)
	}
	if len(topics) == 0 {
		t.Fatal("no device takes a topic")
	}
	slices.Sort(topics)
	return topics[0]
}

// PER-MAINTAINER-001.C2: a publish whose broker acknowledgement is late but
// whose message is delivered leaves the rig settled, the count sent matching
// the count received and the rig's record of what was published holding the
// message, whether a simulated device or a subscriber takes it.
func TestALateAcknowledgementLeavesTheRigSettled(t *testing.T) {
	r, l, real := forcedRig(t)
	var observed []string
	r.observe = func(topic string, _ []byte, _ bool) { observed = append(observed, topic) }
	late := errors.New("the broker did not acknowledge in time")
	l.closer = forcedPublish{closer: real, deliver: true, err: late}
	dev := deviceTopic(t, r)
	for _, topic := range []string{dev, "solcharge/forced/view"} {
		if err := l.Publish(topic, []byte("late"), false, time.Second); !errors.Is(err, late) {
			t.Fatalf("%s: the publish gave %v, want the late acknowledgement", topic, err)
		}
	}
	r.settle()
	if o, i := r.bridge.cmdOut.Load(), r.bridge.cmdIn.Load(); o != 1 || i != 1 {
		t.Errorf("the devices have taken %d of the %d messages published to them, want 1 of 1", i, o)
	}
	if got := r.bridge.toldOn(dev); len(got) != 1 || got[0].payload != "late" {
		t.Errorf("the record of what the device was told: %v", got)
	}
	if got := r.links.published(); len(got) != 1 || got[0].topic != "solcharge/forced/view" || got[0].payload != "late" {
		t.Errorf("the record of what was published: %v", got)
	}
	if !slices.Equal(observed, []string{dev, "solcharge/forced/view"}) {
		t.Errorf("the publications observed: %q", observed)
	}
}

// PER-MAINTAINER-001.C2: near-miss, a message handed to the broker that never
// arrives still leaves the rig reporting unsettled.
func TestAMessageThatNeverArrivesLeavesTheRigUnsettled(t *testing.T) {
	r, l, real := forcedRig(t)
	l.closer = forcedPublish{closer: real, err: errors.New("the broker did not acknowledge in time")}
	_ = l.Publish(deviceTopic(t, r), []byte("lost"), false, time.Second)
	if r.quiet() {
		t.Fatal("the rig is quiet with a message that was handed over and never arrived")
	}
	if n := strings.Join(r.unquiet(), "; "); !strings.Contains(n, "taken 0 of the 1 messages") {
		t.Errorf("the rig's report does not name the count: %q", n)
	}
}

// PER-MAINTAINER-001.C2: a publish refused before anything is sent, or failed
// while the rig has cut the path, is not counted and not recorded, so it
// cannot hold the rig.
func TestARefusedPublishIsNotCounted(t *testing.T) {
	r, l, _ := forcedRig(t)
	observed := 0
	r.observe = func(string, []byte, bool) { observed++ }
	// A link that has no connection refuses with the real link's own error.
	away, err := broker.Connect(broker.Options{URL: "tcp://127.0.0.1:1", ClientID: "forced-away"}, func(broker.Message) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(away.Close)
	l.closer = away
	for _, topic := range []string{deviceTopic(t, r), "solcharge/forced/view"} {
		if err := l.Publish(topic, []byte("refused"), false, time.Second); !errors.Is(err, broker.ErrNotConnected) {
			t.Fatalf("%s: the publish gave %v, want a refusal", topic, err)
		}
	}
	if n := r.unquiet(); len(n) != 0 || r.bridge.cmdOut.Load() != 0 {
		t.Errorf("a refused publish was counted: %d sent, %v", r.bridge.cmdOut.Load(), n)
	}
	// The connection dropping after the link's own check gives the client
	// library's refusal.
	l.closer = forcedPublish{err: mqtt.ErrNotConnected}
	for _, topic := range []string{deviceTopic(t, r), "solcharge/forced/view"} {
		_ = l.Publish(topic, []byte("dropped"), false, time.Second)
	}
	if n := r.unquiet(); len(n) != 0 || r.bridge.cmdOut.Load() != 0 {
		t.Errorf("the library's refusal was counted: %d sent, %v", r.bridge.cmdOut.Load(), n)
	}
	// While the rig has cut the path, a publish that fails reached nothing.
	r.cut.Store(true)
	l.closer = forcedPublish{err: errors.New("the broker did not acknowledge in time")}
	for _, topic := range []string{deviceTopic(t, r), "solcharge/forced/view"} {
		_ = l.Publish(topic, []byte("cut"), false, time.Second)
	}
	r.cut.Store(false)
	if n := r.unquiet(); len(n) != 0 || r.bridge.cmdOut.Load() != 0 {
		t.Errorf("a publish that reached nothing was counted: %d sent, %v", r.bridge.cmdOut.Load(), n)
	}
	if got := r.links.published(); len(got) != 0 || observed != 0 {
		t.Errorf("a publish that reached nothing was recorded: %v, observed %d", got, observed)
	}
}

// waitFor waits for an event that has been asked for, and fails if it never
// comes; it passes as soon as the event is seen.
func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// slowAck stands for a link whose broker takes that long to acknowledge: a
// publish given less is reported late.
type slowAck struct {
	closer
	takes time.Duration
}

func (s slowAck) Publish(topic string, payload []byte, retain bool, wait time.Duration) error {
	if wait < s.takes {
		return errors.New("the broker did not acknowledge in time")
	}
	return s.closer.Publish(topic, payload, retain, wait)
}

// PER-MAINTAINER-001.C2, DEC-BUILD-TIME-REPORTED-NOT-JUDGED: an
// acknowledgement a busy machine delivers after the program's own wait is not a
// failed publish on the rig, so no round of the program's ends early there; one
// that comes later than the rig's bound still is.
func TestAnAcknowledgementLaterThanTheProgramWaitsDoesNotFailThePublish(t *testing.T) {
	r, l, real := forcedRig(t)
	for _, topic := range []string{deviceTopic(t, r), "solcharge/forced/view"} {
		l.closer = slowAck{closer: real, takes: 6 * time.Second}
		if err := l.Publish(topic, []byte("x"), false, 5*time.Second); err != nil {
			t.Errorf("%s: a publish acknowledged after the program's wait failed: %v", topic, err)
		}
		l.closer = slowAck{closer: real, takes: relHandledReport + time.Second}
		if err := l.Publish(topic, []byte("x"), false, 5*time.Second); err == nil {
			t.Errorf("%s: a publish never acknowledged within the rig's bound was taken as handed over", topic)
		}
	}
}
