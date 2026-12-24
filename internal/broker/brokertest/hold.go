package brokertest

import (
	"sync"
	"testing"

	mqtt "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/packets"
)

// Hold keeps one client's publications on one topic from reaching any
// subscriber after the broker has acknowledged them, until [Hold.Release]: the
// window in which a publisher has been told its message was taken and no
// subscriber has it yet. The broker handles that client's later packets only
// once the hold is released, while other clients' messages are delivered.
type Hold struct {
	mqtt.HookBase
	client, topic string
	// matched is whether the client's publication in hand is on the topic;
	// only that client's own handler reads or writes it.
	matched bool
	once    sync.Once
	release chan struct{}
	entered chan struct{}
	enter   sync.Once
}

// HoldAfterAck holds what the client of that id publishes on the topic at QoS 1,
// from now until the hold is released, at the latest when the test ends. It is
// released before the broker closes when the broker was started first.
func (b *Broker) HoldAfterAck(tb testing.TB, client, topic string) *Hold {
	tb.Helper()
	h := &Hold{client: client, topic: topic, release: make(chan struct{}), entered: make(chan struct{})}
	if err := b.s.AddHook(h, nil); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(h.Release)
	return h
}

// Entered is closed once the broker holds a publication, having acknowledged it.
func (h *Hold) Entered() <-chan struct{} { return h.entered }

// Release lets what is held go on to its subscribers, and holds nothing more.
func (h *Hold) Release() { h.once.Do(func() { close(h.release) }) }

// ID names the hook to the broker.
func (h *Hold) ID() string { return "hold-" + h.client + "-" + h.topic }

// Provides says which of the broker's events the hold takes.
func (h *Hold) Provides(b byte) bool { return b == mqtt.OnPublish || b == mqtt.OnQosComplete }

// OnPublish notes whether the client's publication is one to hold.
func (h *Hold) OnPublish(cl *mqtt.Client, pk packets.Packet) (packets.Packet, error) {
	if cl.ID == h.client {
		h.matched = pk.TopicName == h.topic
	}
	return pk, nil
}

// OnQosComplete runs once the acknowledgement is written and before the message
// is fanned out, and waits there for the release.
func (h *Hold) OnQosComplete(cl *mqtt.Client, _ packets.Packet) {
	if cl.ID == h.client && h.matched {
		h.matched = false
		h.enter.Do(func() { close(h.entered) })
		<-h.release
	}
}
