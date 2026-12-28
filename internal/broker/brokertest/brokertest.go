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
	"strings"
	"sync"
	"testing"

	mqtt "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/hooks/auth"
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
	// closing is closed as shutdown begins.
	closing <-chan struct{}
}

func (h *established) ID() string { return "established" }

func (h *established) Provides(b byte) bool { return b == mqtt.OnSessionEstablished }

// OnSessionEstablished records the session. With the record full and unread it
// waits for room, until shutdown begins: the broker's shutdown waits for this
// client's handler, so it must not wait here for a reader
// (PER-MAINTAINER-001.C2).
func (h *established) OnSessionEstablished(cl *mqtt.Client, _ packets.Packet) {
	select {
	case h.to <- cl.ID:
	case <-h.closing:
	}
}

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
	b := start(tb, addr)
	tb.Cleanup(func() { _ = b.s.Close() })
	return b
}

// start runs a broker at addr that the caller shuts down, once: the library
// panics on a second Close.
func start(tb testing.TB, addr string) *Broker {
	tb.Helper()
	if !testing.Testing() {
		panic("brokertest: for tests only")
	}
	s := mqtt.New(&mqtt.Options{InlineClient: true, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err := s.AddHook(new(auth.AllowHook), nil); err != nil {
		tb.Fatal(err)
	}
	l := newListener(addr)
	sessions := make(chan string, 64)
	if err := s.AddHook(&established{to: sessions, closing: l.closing}, nil); err != nil {
		tb.Fatal(err)
	}
	if err := s.AddListener(l); err != nil {
		tb.Fatal(err)
	}
	if err := s.Serve(); err != nil {
		tb.Fatal(err)
	}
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

// Proxy is a network path to a test broker that a test can cut, as a fault or a
// crashed host would: every connection through it ends at once, with no
// disconnect sent, so the broker sees a connection lost and publishes its
// client's will.
type Proxy struct {
	URL string
	ln  net.Listener
	mu  sync.Mutex
	cs  []net.Conn
	// refusing is set while the path is down: a connection made to it ends
	// at once, so a client that retries finds the path gone for as long as it
	// stays down, not open again the moment it is cut.
	refusing bool
	// open is closed while the path carries what it is given, and not while
	// it is silent; heard is called as it gives the broker anything.
	open  chan struct{}
	heard func()
}

// NewProxy runs a proxy to b until the test ends.
func NewProxy(tb testing.TB, b *Broker) *Proxy {
	tb.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	p := &Proxy{URL: "tcp://" + ln.Addr().String(), ln: ln, open: make(chan struct{})}
	close(p.open)
	target := strings.TrimPrefix(b.URL, "tcp://")
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			refuse := p.refusing
			p.mu.Unlock()
			if refuse {
				_ = c.Close()
				continue
			}
			p.mu.Lock()
			p.cs = append(p.cs, c)
			p.mu.Unlock()
			go p.join(c, target)
		}
	}()
	tb.Cleanup(func() { _ = ln.Close(); p.Cut(); p.Restore() })
	return p
}

// join carries the connection c to the broker at target, once the path is not
// silent.
func (p *Proxy) join(c net.Conn, target string) {
	<-p.gate()
	up, err := net.Dial("tcp", target)
	if err != nil {
		_ = c.Close()
		return
	}
	p.mu.Lock()
	p.cs = append(p.cs, up)
	p.mu.Unlock()
	go p.carry(up, c, true)
	go p.carry(c, up, false)
}

// carry copies from one end of a connection to the other, holding what it has
// while the path is silent.
func (p *Proxy) carry(to, from net.Conn, toBroker bool) {
	defer func() { _ = to.Close() }()
	b := make([]byte, 32*1024)
	for {
		n, err := from.Read(b)
		if n > 0 {
			<-p.gate()
			if toBroker {
				p.mu.Lock()
				heard := p.heard
				p.mu.Unlock()
				if heard != nil {
					heard()
				}
			}
			if _, werr := to.Write(b[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *Proxy) gate() chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.open
}

// Silence leaves the path silent, as a link does that carries nothing and says
// nothing: every connection stays open, and what either end sends, or a new
// connection, waits until [Proxy.Restore].
func (p *Proxy) Silence() {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-p.open:
		p.open = make(chan struct{})
	default:
	}
}

// Restore ends [Proxy.Silence]: what waited is carried on.
func (p *Proxy) Restore() {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-p.open:
	default:
		close(p.open)
	}
}

// OnHeard has fn called each time the path gives the broker anything, for a
// test that times a silence from the last of them.
func (p *Proxy) OnHeard(fn func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.heard = fn
}

// Cut ends every connection through the proxy at once; new ones are accepted.
func (p *Proxy) Cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.cs {
		_ = c.Close()
	}
	p.cs = nil
}

// Down takes the path down: every connection through it ends at once, as
// [Proxy.Cut] does, and each new one is refused until [Proxy.Up], so a client
// that retries finds it down for as long as the test keeps it so.
func (p *Proxy) Down() {
	p.mu.Lock()
	p.refusing = true
	p.mu.Unlock()
	p.Cut()
}

// Up brings the path back after [Proxy.Down]: a connection made now reaches the
// broker.
func (p *Proxy) Up() {
	p.mu.Lock()
	p.refusing = false
	p.mu.Unlock()
}
