package ctlchan_test

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/ctlchan"
)

// shortDir is a directory whose path leaves room for a socket under it.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "cc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

func echo(_ context.Context, r ctlchan.Request, send func(ctlchan.Message)) ctlchan.Message {
	send(ctlchan.Message{Type: ctlchan.Progress, Text: "working on " + r.Load})
	return ctlchan.Message{Type: ctlchan.Done, Passed: true, Text: r.Kind}
}

// DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM: a request of a kind the
// system serves is carried out and its progress streamed; the channel serves
// more than one kind of request by the kind the request names, and refuses a
// kind it does not serve.
func TestChannelServesEachRequestKind(t *testing.T) {
	dir := shortDir(t)
	s, err := ctlchan.Serve(dir, map[string]ctlchan.Handler{"commission": echo, "adopt": echo})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, kind := range []string{"commission", "adopt"} {
		var got []string
		end, err := ctlchan.Call(context.Background(), dir, ctlchan.Request{Kind: kind, Load: "car"}, func(m ctlchan.Message) { got = append(got, m.Text) })
		if err != nil || end.Type != ctlchan.Done || end.Text != kind || len(got) != 1 || got[0] != "working on car" {
			t.Errorf("%s: %+v %v %v", kind, end, err, got)
		}
	}
	end, err := ctlchan.Call(context.Background(), dir, ctlchan.Request{Kind: "reboot"}, nil)
	if err != nil || end.Type != ctlchan.Refused || !strings.Contains(end.Text, "reboot") {
		t.Errorf("an unserved kind: %+v %v", end, err)
	}
}

// Near-miss, DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM: a caller that
// cannot show the installer's access is refused and nothing runs, whether it
// presents no proof or a wrong one, or cannot read the channel's proof; the
// channel's socket, directory and proof admit only their owner.
func TestChannelRefusesACallerWithoutTheInstallersAccess(t *testing.T) {
	dir := shortDir(t)
	ran := false
	s, err := ctlchan.Serve(dir, map[string]ctlchan.Handler{"commission": func(context.Context, ctlchan.Request, func(ctlchan.Message)) ctlchan.Message {
		ran = true
		return ctlchan.Message{Type: ctlchan.Done}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, p := range []struct {
		path string
		mode os.FileMode
	}{{"control", 0o700}, {"control/s.sock", 0o600}, {"control/token", 0o600}} {
		fi, err := os.Stat(filepath.Join(dir, p.path))
		if err != nil || fi.Mode().Perm() != p.mode {
			t.Errorf("%s: %v %v, want mode %v", p.path, fi, err, p.mode)
		}
	}
	// A wrong proof, presented by hand over the socket.
	raw := ctlchan.RawCall(t, filepath.Join(dir, "control", "s.sock"), `{"kind":"commission","load":"car","token":"guess"}`)
	if !strings.Contains(raw, "refused") || !strings.Contains(raw, "installer's access") {
		t.Errorf("a wrong proof: %q", raw)
	}
	raw = ctlchan.RawCall(t, filepath.Join(dir, "control", "s.sock"), `{"kind":"commission","load":"car"}`)
	if !strings.Contains(raw, "refused") {
		t.Errorf("no proof: %q", raw)
	}
	// A caller that cannot read the proof.
	if os.Getuid() != 0 {
		tok := filepath.Join(dir, "control", "token")
		if err := os.Chmod(tok, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := ctlchan.Call(context.Background(), dir, ctlchan.Request{Kind: "commission"}, nil); !errors.Is(err, ctlchan.ErrNoAccess) {
			t.Errorf("an unreadable proof: %v", err)
		}
	}
	if ran {
		t.Error("a request of a caller without access ran")
	}
}

// DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM:
// Boundary: no system serving the directory is said so, not hung on.
func TestChannelNobodyServing(t *testing.T) {
	dir := shortDir(t)
	if _, err := ctlchan.Call(context.Background(), dir, ctlchan.Request{Kind: "commission"}, nil); !errors.Is(err, ctlchan.ErrNotRunning) {
		t.Errorf("no channel: %v", err)
	}
	s, err := ctlchan.Serve(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := ctlchan.Call(context.Background(), dir, ctlchan.Request{Kind: "commission"}, nil); !errors.Is(err, ctlchan.ErrNotRunning) {
		t.Errorf("a stopped channel: %v", err)
	}
}

// Boundary, DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM: a caller that
// goes away ends the request it made, and the server closing ends a request in
// progress and waits for its handler to return.
func TestChannelEndsARequestWhenItsCallerOrTheServerGoes(t *testing.T) {
	dir := shortDir(t)
	started, ended := make(chan struct{}), make(chan struct{}, 2)
	s, err := ctlchan.Serve(dir, map[string]ctlchan.Handler{"commission": func(ctx context.Context, _ ctlchan.Request, send func(ctlchan.Message)) ctlchan.Message {
		send(ctlchan.Message{Type: ctlchan.Progress, Text: "begun"})
		started <- struct{}{}
		<-ctx.Done()
		ended <- struct{}{}
		return ctlchan.Message{Type: ctlchan.Done}
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := ctlchan.Call(ctx, dir, ctlchan.Request{Kind: "commission"}, nil)
		done <- err
	}()
	<-started
	cancel() // the client disconnects mid-request
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the request was not ended by its caller going away")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("the caller's error: %v", err)
	}
	// The server stopping mid-request.
	go func() {
		_, err := ctlchan.Call(context.Background(), dir, ctlchan.Request{Kind: "commission"}, nil)
		done <- err
	}()
	<-started
	s.Close()
	select {
	case <-ended:
	default:
		t.Error("Close returned before the handler had returned")
	}
	if err := <-done; err != nil {
		t.Errorf("a request ended by the server stopping: %v", err)
	}
}

// DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM:
// A socket path longer than a socket takes is refused with the way to fix it.
func TestChannelRefusesATooLongPath(t *testing.T) {
	dir := filepath.Join(shortDir(t), strings.Repeat("d", 120))
	if _, err := ctlchan.Serve(dir, nil); err == nil || !strings.Contains(err.Error(), "shorter path") {
		t.Errorf("a long path: %v", err)
	}
}

// DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM:
// A second system on the same directory is refused, not served beside.
func TestChannelRefusesASecondServer(t *testing.T) {
	dir := shortDir(t)
	s, err := ctlchan.Serve(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := ctlchan.Serve(dir, nil); err == nil {
		t.Error("a second server was started")
	}
}

// paddedRequest is a valid request line of exactly n bytes with its newline.
func paddedRequest(t *testing.T, dir string, n int) string {
	t.Helper()
	tok, err := os.ReadFile(filepath.Join(dir, "control", "token"))
	if err != nil {
		t.Fatal(err)
	}
	head := `{"kind":"commission","load":"car","token":"` + string(tok) + `"}`
	if n < len(head)+1 {
		t.Fatalf("a %d-byte line cannot hold the request", n)
	}
	return head + strings.Repeat(" ", n-len(head)-1)
}

// Boundary, DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM: a request line
// of the bound is served; one byte over it is dropped with nothing run, and a
// caller that sends without end holds no more than the bound.
func TestChannelBoundsTheRequestLine(t *testing.T) {
	dir := shortDir(t)
	var ran atomic.Int32
	s, err := ctlchan.Serve(dir, map[string]ctlchan.Handler{"commission": func(context.Context, ctlchan.Request, func(ctlchan.Message)) ctlchan.Message {
		ran.Add(1)
		return ctlchan.Message{Type: ctlchan.Done, Passed: true}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sock := filepath.Join(dir, "control", "s.sock")
	// RawCall adds the newline, so n-1 padded bytes make a line of n.
	for _, c := range []struct {
		n      int
		served bool
	}{{ctlchan.MaxRequest - 1, true}, {ctlchan.MaxRequest, true}, {ctlchan.MaxRequest + 1, false}, {ctlchan.MaxRequest * 4, false}} {
		before := ran.Load()
		raw := sendLine(t, sock, paddedRequest(t, dir, c.n))
		if got := strings.Contains(raw, `"done"`); got != c.served || (ran.Load() > before) != c.served {
			t.Errorf("a line of %d bytes (bound %d): reply %q, served=%v, want served=%v", c.n, ctlchan.MaxRequest, raw, ran.Load() > before, c.served)
		}
	}
}

// DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM:
// Boundary: a caller that sends part of a line and stalls is dropped after the
// wait, with nothing run; a caller that finishes within the wait is served.
func TestChannelDropsACallerThatStallsMidLine(t *testing.T) {
	defer ctlchan.SetRequestWait(200 * time.Millisecond)()
	dir := shortDir(t)
	var ran atomic.Int32
	s, err := ctlchan.Serve(dir, map[string]ctlchan.Handler{"commission": func(context.Context, ctlchan.Request, func(ctlchan.Message)) ctlchan.Message {
		ran.Add(1)
		return ctlchan.Message{Type: ctlchan.Done, Passed: true}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sock := filepath.Join(dir, "control", "s.sock")
	line := paddedRequest(t, dir, 200)
	stalled, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stalled.Close() }()
	if _, err := stalled.Write([]byte(line[:50])); err != nil {
		t.Fatal(err)
	}
	_ = stalled.SetReadDeadline(time.Now().Add(5 * time.Second))
	start := time.Now()
	if n, err := stalled.Read(make([]byte, 1)); n != 0 || err == nil || time.Since(start) > 4*time.Second {
		t.Errorf("the stalled caller was not dropped: %d bytes, %v after %v", n, err, time.Since(start))
	}
	if ran.Load() != 0 {
		t.Error("a request never finished was run")
	}
	// Near-miss: the same line sent whole in time is served.
	if raw := ctlchan.RawCall(t, sock, line); !strings.Contains(raw, `"done"`) {
		t.Errorf("a whole line in time: %q", raw)
	}
}

// sendLine writes the line and its newline and gives the first line of the
// reply, "" where the server dropped the caller; a write the server cut short
// is not an error here.
func sendLine(t *testing.T, sock, line string) string {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = c.Write([]byte(line + "\n"))
	s, _ := bufio.NewReader(c).ReadString('\n')
	return s
}
