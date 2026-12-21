package brokertest

import (
	"net"
	"testing"
	"time"
)

// reaches reports whether a connection made to the proxy now stays up to the
// broker, judged by it not being closed on us at once.
func reaches(t *testing.T, p *Proxy) bool {
	t.Helper()
	c, err := net.Dial("tcp", p.URL[len("tcp://"):])
	if err != nil {
		return false
	}
	defer func() { _ = c.Close() }()
	_ = c.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	buf := make([]byte, 1)
	_, err = c.Read(buf)
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		return true // the broker sent nothing and the proxy did not close it
	}
	return false
}

// PER-MAINTAINER-001.C2: a path that is down refuses each connection made to it
// until it is brought up, where a cut path accepts the next at once.
func TestProxyDownRefusesConnectionsUntilUp(t *testing.T) {
	p := NewProxy(t, Start(t))
	if !reaches(t, p) {
		t.Fatal("a new path does not reach the broker")
	}
	p.Cut()
	if !reaches(t, p) {
		t.Error("a cut path refused the next connection; a cut accepts new ones at once")
	}
	p.Down()
	if reaches(t, p) {
		t.Error("a path that is down accepted a connection")
	}
	p.Up()
	if !reaches(t, p) {
		t.Error("a path brought up again does not reach the broker")
	}
}
