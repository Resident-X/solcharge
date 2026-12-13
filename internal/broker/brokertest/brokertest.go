// Package brokertest runs an MQTT broker inside a test, so the link to the
// site's message broker is tested against a real broker without a host. It
// uses github.com/mochi-mqtt/server/v2, a widely used pure-Go MQTT broker: the
// Go standard library has none (DEC-DEPENDENCIES-ONLY-WHERE-STDLIB-LACKS). It
// is imported only by tests, so it never reaches the artefact.
package brokertest

import (
	"errors"
	"io"
	"log/slog"
	"net"
	"testing"

	mqtt "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/hooks/auth"
	"github.com/mochi-mqtt/server/v2/listeners"
	"github.com/mochi-mqtt/server/v2/packets"
)

// Broker is a broker run inside a test.
type Broker struct {
	s   *mqtt.Server
	URL string
	// sessions carries the client id of each session established.
	sessions chan string
}

// established tells the broker of each session a client establishes.
type established struct {
	mqtt.HookBase
	to chan<- string
}

func (h *established) ID() string { return "established" }

func (h *established) Provides(b byte) bool { return b == mqtt.OnSessionEstablished }

func (h *established) OnSessionEstablished(cl *mqtt.Client, _ packets.Packet) { h.to <- cl.ID }

// Start runs a broker on a free local port until the test ends.
func Start(tb testing.TB) *Broker { return StartAt(tb, "127.0.0.1:0") }

// FreeAddress returns a local address nothing listens on now, for a test that
// starts a broker there later with [StartAt].
func FreeAddress(tb testing.TB) string {
	tb.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

// StartAt runs a broker at addr until the test ends.
func StartAt(tb testing.TB, addr string) *Broker {
	tb.Helper()
	if !testing.Testing() {
		panic("brokertest: for tests only")
	}
	s := mqtt.New(&mqtt.Options{InlineClient: true, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err := s.AddHook(new(auth.AllowHook), nil); err != nil {
		tb.Fatal(err)
	}
	sessions := make(chan string, 64)
	if err := s.AddHook(&established{to: sessions}, nil); err != nil {
		tb.Fatal(err)
	}
	l := listeners.NewTCP(listeners.Config{ID: "test", Address: addr})
	if err := s.AddListener(l); err != nil {
		tb.Fatal(err)
	}
	if err := s.Serve(); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = s.Close() })
	return &Broker{s: s, URL: "tcp://" + l.Address(), sessions: sessions}
}

// Publish publishes a message as a publisher on the site would.
func (b *Broker) Publish(tb testing.TB, topic string, payload []byte, retain bool) {
	tb.Helper()
	if err := b.s.Publish(topic, payload, retain, 1); err != nil {
		tb.Fatal(err)
	}
}

// Drop drops the named client's connection, as a network fault would; it
// reports false when the client is not connected.
func (b *Broker) Drop(id string) bool {
	cl, ok := b.s.Clients.Get(id)
	if !ok || cl.Closed() {
		return false
	}
	for len(b.sessions) > 0 {
		<-b.sessions
	}
	cl.Stop(errors.New("dropped by the test"))
	return true
}

// Reconnected waits until the named client establishes a session again after
// it was dropped ([Broker.Drop]); the test's own time limit bounds the wait.
func (b *Broker) Reconnected(id string) {
	for got := range b.sessions {
		if got == id {
			return
		}
	}
}
