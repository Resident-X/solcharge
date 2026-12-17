package ctlchan_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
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
	started, ended := make(chan struct{}), make(chan error, 2)
	s, err := ctlchan.Serve(dir, map[string]ctlchan.Handler{"commission": func(ctx context.Context, _ ctlchan.Request, send func(ctlchan.Message)) ctlchan.Message {
		send(ctlchan.Message{Type: ctlchan.Progress, Text: "begun"})
		started <- struct{}{}
		<-ctx.Done()
		ended <- ctx.Err()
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

// A socket path longer than a socket takes is refused with the way to fix it.
func TestChannelRefusesATooLongPath(t *testing.T) {
	dir := filepath.Join(shortDir(t), strings.Repeat("d", 120))
	if _, err := ctlchan.Serve(dir, nil); err == nil || !strings.Contains(err.Error(), "shorter path") {
		t.Errorf("a long path: %v", err)
	}
}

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
