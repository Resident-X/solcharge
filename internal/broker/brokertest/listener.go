package brokertest

import (
	"log/slog"
	"net"
	"sync"

	"github.com/mochi-mqtt/server/v2/listeners"
)

// listener is the test broker's TCP listener, used in place of the library's so
// that a shutdown always finishes (PER-MAINTAINER-001.C2). The library's asks
// the broker to list its clients, which takes one read lock twice, so a client
// being removed at that moment deadlocks it; and it leaves open a connection
// that has not completed its connect, then waits for it for ever. This one
// closes every connection it accepted itself and never lists the clients.
type listener struct {
	address string
	ln      net.Listener
	// closing is closed, under mu, as shutdown begins: a connection that
	// arrives after that is closed at once.
	closing  chan struct{}
	mu       sync.Mutex
	conns    map[net.Conn]struct{}
	handlers sync.WaitGroup
}

func newListener(address string) *listener {
	return &listener{address: address, closing: make(chan struct{}), conns: map[net.Conn]struct{}{}}
}

func (l *listener) ID() string { return "test" }

func (l *listener) Protocol() string { return "tcp" }

// Address is the address listened on, once Init has run.
func (l *listener) Address() string {
	if l.ln != nil {
		return l.ln.Addr().String()
	}
	return l.address
}

func (l *listener) Init(*slog.Logger) (err error) {
	l.ln, err = net.Listen("tcp", l.address)
	return err
}

func (l *listener) Serve(establish listeners.EstablishFn) {
	for {
		c, err := l.ln.Accept()
		if err != nil {
			return
		}
		l.handle(c, establish)
	}
}

// handle runs the broker's handler for one accepted connection, keeping track
// of it until the handler returns.
func (l *listener) handle(c net.Conn, establish listeners.EstablishFn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case <-l.closing:
		_ = c.Close()
		return
	default:
	}
	l.conns[c] = struct{}{}
	l.handlers.Add(1)
	go func() {
		defer l.handlers.Done()
		_ = establish(l.ID(), c) // the handler's error is the client's end
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.conns, c)
	}()
}

// Close stops accepting, closes every connection accepted and waits for their
// handlers. It never calls the library's closer, which lists the clients.
func (l *listener) Close(listeners.CloseFn) {
	l.mu.Lock()
	select {
	case <-l.closing:
	default:
		close(l.closing)
		_ = l.ln.Close()
		for c := range l.conns {
			_ = c.Close()
		}
	}
	l.mu.Unlock()
	l.handlers.Wait()
}
