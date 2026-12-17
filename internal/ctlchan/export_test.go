package ctlchan

import (
	"bufio"
	"net"
	"testing"
	"time"
)

// RawCall writes one line to the socket and gives the first line back.
func RawCall(t *testing.T, sock, line string) string {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err := c.Write([]byte(line + "\n")); err != nil {
		t.Fatal(err)
	}
	s, _ := bufio.NewReader(c).ReadString('\n')
	return s
}

// SetRequestWait sets how long a caller has to send its request line, and
// gives the function that restores it.
func SetRequestWait(d time.Duration) (restore func()) {
	was := requestWait
	requestWait = d
	return func() { requestWait = was }
}

// MaxRequest is the bound of one request line.
const MaxRequest = maxRequest
