package brokertest

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// hung bounds each wait in these tests. It only turns a hang into a failure
// that names its case: no shutdown depends on it.
const hung = 10 * time.Second

// shutDown shuts b down and fails the test, naming the case, if that does not
// finish.
func shutDown(t *testing.T, b *Broker, name string) {
	t.Helper()
	finishes(t, name, func() { _ = b.s.Close() })
}

// finishes runs a shutdown and fails the test, naming the case, if it does not
// return.
func finishes(t *testing.T, name string, shutdown func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		shutdown()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(hung):
		t.Fatalf("broker shutdown did not finish: %s", name)
	}
}

// dial opens a connection to b that sends nothing.
func dial(t *testing.T, b *Broker) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", strings.TrimPrefix(b.URL, "tcp://"))
	if err != nil {
		t.Fatal(err)
	}
	// Close with a reset, so a long sweep leaves no ports waiting.
	if err := c.(*net.TCPConn).SetLinger(0); err != nil {
		t.Fatal(err)
	}
	if err := c.SetDeadline(time.Now().Add(hung)); err != nil {
		t.Fatal(err)
	}
	return c
}

// connect opens a connection to b and completes an MQTT 3.1.1 connect as id.
func connect(t *testing.T, b *Broker, id string) net.Conn {
	t.Helper()
	c := dial(t, b)
	packet := []byte{0x10, byte(12 + len(id)), 0, 4, 'M', 'Q', 'T', 'T', 4, 2, 0, 60, 0, byte(len(id))}
	if _, err := c.Write(append(packet, id...)); err != nil {
		t.Fatal(err)
	}
	ack := make([]byte, 4)
	if _, err := io.ReadFull(c, ack); err != nil || ack[0] != 0x20 || ack[3] != 0 {
		t.Fatalf("connect %s: answered %x, %v", id, ack, err)
	}
	return c
}

// closedByBroker fails the test unless the broker has closed c.
func closedByBroker(t *testing.T, c net.Conn) {
	t.Helper()
	if _, err := io.Copy(io.Discard, c); errors.Is(err, os.ErrDeadlineExceeded) {
		t.Error("shutdown left a connection the broker accepted open")
	}
}

// awaitGoroutine waits until a goroutine whose stack names fn is in one of the
// states, so the case under test is in place before shutdown begins.
func awaitGoroutine(t *testing.T, fn string, states ...string) {
	t.Helper()
	buf := make([]byte, 4<<20)
	for deadline := time.Now().Add(hung); time.Now().Before(deadline); runtime.Gosched() {
		for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
			header, _, _ := strings.Cut(g, "\n")
			for _, s := range states {
				if strings.Contains(header, "["+s) && strings.Contains(g, fn) {
					return
				}
			}
		}
	}
	t.Fatalf("no goroutine reached %s", fn)
}

// PER-MAINTAINER-001.C2: a connection that has not completed its connect does
// not keep the broker from shutting down, and is closed by it.
func TestShutdownClosesAConnectionThatNeverConnected(t *testing.T) {
	b := start(t, "127.0.0.1:0")
	c := dial(t, b)
	defer func() { _ = c.Close() }()
	awaitGoroutine(t, "(*Server).readConnectionPacket", "IO wait")
	shutDown(t, b, "a connection open that has not completed its connect")
	closedByBroker(t, c)
}

// PER-MAINTAINER-001.C2: with one session more than the record of sessions
// holds, and none read, the broker still shuts down and closes every one.
func TestShutdownFinishesWithMoreSessionsThanTheRecordHolds(t *testing.T) {
	b := start(t, "127.0.0.1:0")
	var cs []net.Conn
	defer func() {
		for _, c := range cs {
			_ = c.Close()
		}
	}()
	for i := range cap(b.sessions) + 1 {
		cs = append(cs, connect(t, b, fmt.Sprint("c", i)))
	}
	// The last session's handler is waiting for room in the full record.
	awaitGoroutine(t, "(*established).OnSessionEstablished", "chan send", "select")
	if len(b.sessions) != cap(b.sessions) {
		t.Fatalf("the record holds %d sessions, want it full", len(b.sessions))
	}
	shutDown(t, b, "more sessions established than the record holds, with none read")
	for _, c := range cs {
		closedByBroker(t, c)
	}
}

// PER-MAINTAINER-001.C2: clients disconnecting while the broker shuts down do
// not hang it. The race needs the shutdown to meet a client's removal, so the
// start of the shutdown is swept across the disconnects; run with -count to
// lengthen the sweep.
func TestShutdownFinishesWhileClientsDisconnect(t *testing.T) {
	const clients, offsets, step = 12, 100, 3 * time.Microsecond
	for i := range offsets {
		offset := time.Duration(i) * step
		b := start(t, "127.0.0.1:0")
		var cs [clients]net.Conn
		for j := range cs {
			cs[j] = connect(t, b, fmt.Sprint("c", j))
			<-b.sessions
		}
		for _, c := range cs {
			if _, err := c.Write([]byte{0xe0, 0}); err != nil { // DISCONNECT
				t.Fatal(err)
			}
		}
		for begun := time.Now(); time.Since(begun) < offset; {
		}
		shutDown(t, b, fmt.Sprintf("clients disconnecting while it closes, %v after they asked to", offset))
		for _, c := range cs {
			_ = c.Close()
		}
	}
}

// PER-MAINTAINER-001.C2: shutting down never asks the library to list its
// clients, which is what its closer does and what deadlocks.
func TestShutdownNeverCallsTheLibrarysCloser(t *testing.T) {
	b := start(t, "127.0.0.1:0")
	c := connect(t, b, "c")
	defer func() { _ = c.Close() }()
	l, ok := b.s.Listeners.Get("test")
	if !ok {
		t.Fatal("the broker has no listener")
	}
	finishes(t, "the listener closed with a client connected", func() {
		l.Close(func(string) { t.Error("shutdown called the library's closer, which lists the clients") })
	})
	closedByBroker(t, c)
	shutDown(t, b, "the broker, after its listener closed")
}

// PER-MAINTAINER-001.C2: a connection accepted once shutdown has begun is
// closed at once and never handled.
func TestListenerClosesAConnectionArrivingAfterShutdownBegan(t *testing.T) {
	l := newListener("127.0.0.1:0")
	if err := l.Init(nil); err != nil {
		t.Fatal(err)
	}
	l.Close(nil)
	accepted, client := net.Pipe()
	defer func() { _ = client.Close() }()
	l.handle(accepted, func(string, net.Conn) error {
		t.Error("a connection arriving after shutdown began was handled")
		return nil
	})
	// A pipe's end reads at once when the other is closed; open, it would wait
	// out the deadline, which a closed pipe refuses to take.
	_ = client.SetReadDeadline(time.Now().Add(hung))
	closedByBroker(t, client)
}

// PER-MAINTAINER-001.C2: shutting down waits for each connection's handler, so
// nothing of the broker runs on into what the test does next.
func TestListenerCloseWaitsForHandlers(t *testing.T) {
	l := newListener("127.0.0.1:0")
	if err := l.Init(nil); err != nil {
		t.Fatal(err)
	}
	accepted, client := net.Pipe()
	defer func() { _ = client.Close() }()
	ended, release := make(chan struct{}), make(chan struct{})
	l.handle(accepted, func(_ string, c net.Conn) error {
		_, err := c.Read(make([]byte, 1))
		close(ended) // the connection was closed under it
		<-release
		return err
	})
	closed := make(chan struct{})
	go func() {
		l.Close(nil)
		close(closed)
	}()
	select {
	case <-ended:
	case <-time.After(hung):
		t.Fatal("shutdown did not close the handler's connection")
	}
	select {
	case <-closed:
		t.Error("shutdown returned while a handler was still running")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-closed:
	case <-time.After(hung):
		t.Fatal("broker shutdown did not finish once its handler returned")
	}
}
