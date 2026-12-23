package brokertest

import (
	"sync"
	"testing"

	mqtt "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/packets"
)

type retainedSent struct {
	mqtt.HookBase
	client string
	once   sync.Once
	then   func()
}

func (h *retainedSent) ID() string { return "retained-sent-" + h.client }

func (h *retainedSent) Provides(b byte) bool { return b == mqtt.OnRetainPublished }

func (h *retainedSent) OnRetainPublished(cl *mqtt.Client, _ packets.Packet) {
	if cl.ID == h.client {
		h.once.Do(h.then)
	}
}

// OnceRetainedSent calls then once, when the broker has queued the first
// retained message for the client of that id. The rest of the retained messages,
// and that client's later packets, wait until then returns.
func (b *Broker) OnceRetainedSent(tb testing.TB, client string, then func()) {
	tb.Helper()
	if err := b.s.AddHook(&retainedSent{client: client, then: then}, nil); err != nil {
		tb.Fatal(err)
	}
}
