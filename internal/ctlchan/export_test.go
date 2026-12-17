package ctlchan

import (
	"bufio"
	"net"
	"testing"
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
