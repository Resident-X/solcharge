package main

import (
	"bytes"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker/brokertest"
)

const (
	linuxEphemeralLow = 32768
	macosEphemeralLow = 49152
)

// PER-MAINTAINER-001.C2: the highest port the walk rig's picker may return is
// below the lowest ephemeral port of either supported platform, and the lowest
// is above the privileged ports, so a host's outbound connection cannot hold
// a picked port before the program binds it. The boundary is the draw's last
// step: the draw that gives the highest port, and the draw one past it.
func TestFreePortRangeLiesBelowEveryEphemeralRange(t *testing.T) {
	ports := &givenPorts{used: map[int]bool{}}
	var top, bottom int
	got := func(want *int) func(int) int {
		return func(n int) int {
			if want == &top {
				return n - 1
			}
			return 0
		}
	}
	var err error
	top, err = ports.pick(freePortLow, freePortHigh, got(&top), func(int) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	bottom, err = ports.pick(freePortLow, freePortHigh, got(&bottom), func(int) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if top != freePortHigh || bottom != freePortLow {
		t.Fatalf("the picker's extremes are %d and %d, want %d and %d", bottom, top, freePortLow, freePortHigh)
	}
	if top >= min(linuxEphemeralLow, macosEphemeralLow) {
		t.Errorf("the highest port the picker may return, %d, is not below the lowest ephemeral port, %d", top, min(linuxEphemeralLow, macosEphemeralLow))
	}
	if bottom <= 1023 {
		t.Errorf("the lowest port the picker may return, %d, is privileged", bottom)
	}
}

// PER-MAINTAINER-001.C2: a pick skips a port already handed out and a port
// that is not free, and gives up with an error rather than a held port.
func TestFreePortSkipsHeldAndGivenPorts(t *testing.T) {
	ports := &givenPorts{used: map[int]bool{}}
	next := 0
	draw := func(int) int { next++; return next }
	held := freePortLow + 1
	p, err := ports.pick(freePortLow, freePortHigh, draw, func(port int) bool { return port != held })
	if err != nil || p != freePortLow+2 {
		t.Fatalf("the picker returned %d (%v), want the port after the held one, %d", p, err, freePortLow+2)
	}
	next = 1 // draws the port just given again
	if q, _ := ports.pick(freePortLow, freePortHigh, draw, func(int) bool { return true }); q == p {
		t.Errorf("the picker gave %d twice", p)
	}
	if _, err := ports.pick(freePortLow, freePortHigh, func(int) int { return 7 }, func(int) bool { return false }); err == nil {
		t.Error("the picker returned a port when none was free")
	}
	// A real pick is in range and free.
	port, _ := strconv.Atoi(freePort(t))
	if port < freePortLow || port > freePortHigh || !bindFree(port) {
		t.Errorf("freePort returned %d, outside %d-%d or not free", port, freePortLow, freePortHigh)
	}
}

// PER-MAINTAINER-001.C2: a program that cannot take its listener, because the
// port is already held, does not say it is online: the wait on the program's
// own status that the release walk makes still fails, and the program's exit
// names the port it could not listen on.
func TestStatusIsNotOnlineWhenTheListenerPortIsHeld(t *testing.T) {
	passwordSet(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	b := brokertest.Start(t)
	dir := shortDir(t)
	cfg, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	text := string(cfg)
	for _, e := range [][2]string{
		{"tcp://broker.example:1883", b.URL},
		{"state_dir: /var/lib/solcharge", "state_dir: " + dir},
		{`listen: ":8887"`, `listen: "127.0.0.1:` + port + `"`},
	} {
		if !strings.Contains(text, e[0]) {
			t.Fatalf("the example has no %q", e[0])
		}
		text = strings.Replace(text, e[0], e[1], 1)
	}
	path := t.TempDir() + "/site.yaml"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &rwSite{t: t, b: b, last: map[string]string{}}
	w.watch()
	t.Cleanup(func() { w.obs.Disconnect(100) })
	var out, errOut bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- run([]string{"run", path}, &out, &errOut) }()
	select {
	case code := <-done:
		if code == exitOK {
			t.Error("the program exited cleanly with its listener port held")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the program neither took its listener nor stopped with the port held")
	}
	if !strings.Contains(errOut.String(), "cannot listen for chargers at 127.0.0.1:"+port) {
		t.Errorf("the program's stop does not name the port it could not take:\n%s", errOut.String())
	}
	if online := w.val("solcharge/status") == "online"; online {
		t.Error("the status says online though the program could not take its listener")
	}
	if w.waitFor(time.Second, func() bool { return w.val("solcharge/status") == "online" }) {
		t.Error("the wait on the status passed for a program that could not take its listener")
	}
}
