// Package ctlchan is the running system's local control channel: a socket on
// the host that admits only a caller with the installer's access to the
// installation, never reachable through the message broker or home automation
// (DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM,
// DEC-REQUEST-AUTHORITY-FROM-HOME-AUTOMATION). A request is one line naming its
// kind, so more than one kind of request can travel over it (a commissioning
// check, later an adoption); the reply is a stream of lines, the last of which
// ends the request. A caller that goes away ends the request it made, so
// whatever the request started can end safely.
package ctlchan

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The names of what the channel keeps in its directory under the state
// directory, which only the user the system runs as can enter.
const (
	subdir     = "control"
	socketName = "s.sock"
	tokenName  = "token"
)

// maxPath is the longest socket path the host's sockets take.
const maxPath = 100

// requestWait is how long a caller has to send its request line.
var requestWait = 10 * time.Second

// maxRequest bounds one request line.
const maxRequest = 64 << 10

// Request is one request: its kind, the load it is for where it names one, and
// the proof of the caller's access.
type Request struct {
	Kind string `json:"kind"`
	Load string `json:"load,omitempty"`
	// Proposal is the identity of the proposal an adoption names.
	Proposal string `json:"proposal,omitempty"`
	Token    string `json:"token"`
}

// Message types of a reply.
const (
	// Progress is a line of progress, Text.
	Progress = "progress"
	// Report is the report of what was done, Text.
	Report = "report"
	// Refused ends a request that was not carried out, Text giving the reason.
	Refused = "refused"
	// Done ends a request that was carried out; Passed is whether it succeeded.
	Done = "done"
)

// Message is one line of a reply.
type Message struct {
	Type   string `json:"type"`
	Text   string `json:"text,omitempty"`
	Passed bool   `json:"passed,omitempty"`
}

// Handler carries out one kind of request. Its context ends when the caller
// goes away or the server closes; it sends the lines of its reply through send
// and returns, ending the request with the message it gives (a Done or a
// Refused).
type Handler func(ctx context.Context, req Request, send func(Message)) Message

// ErrNotRunning is the error for a channel nothing serves.
var ErrNotRunning = errors.New("the system is not running on this installation")

// ErrNoAccess is the error for a caller that cannot read the channel's proof of
// access: it has not the installer's access to the installation.
var ErrNoAccess = errors.New("no access to the installation's control channel")

// ErrDropped is the error for a channel that ended before the request did.
var ErrDropped = errors.New("the channel dropped before the request ended")

// Server is a serving channel.
type Server struct {
	ln       net.Listener
	token    string
	handlers map[string]Handler
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	path     string
}

// Serve starts the channel under the state directory dir: a directory only the
// system's user may enter, holding the socket and a token only that user may
// read, and serves each request kind through its handler.
func Serve(dir string, handlers map[string]Handler) (*Server, error) {
	d := filepath.Join(dir, subdir)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(d, 0o700); err != nil {
		return nil, err
	}
	sock := filepath.Join(d, socketName)
	if len(sock) > maxPath {
		return nil, fmt.Errorf("the control channel's socket path %s is longer than the %d characters a socket takes: give the state directory a shorter path", sock, maxPath)
	}
	if c, err := net.DialTimeout("unix", sock, time.Second); err == nil {
		_ = c.Close()
		return nil, fmt.Errorf("another system already serves the control channel at %s", sock)
	}
	_ = os.Remove(sock)
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(b[:])
	if err := writePrivate(filepath.Join(d, tokenName), []byte(token)); err != nil {
		return nil, err
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{ln: ln, token: token, handlers: handlers, ctx: ctx, cancel: cancel, path: sock}
	s.wg.Add(1)
	go s.accept()
	return s, nil
}

// writePrivate writes a file only its owner may read, replacing one before it.
func writePrivate(path string, b []byte) error {
	_ = os.Remove(path)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// Close stops serving, ends every request in progress as its caller going
// away does, and waits until each handler has returned.
func (s *Server) Close() {
	s.cancel()
	_ = s.ln.Close()
	s.wg.Wait()
	_ = os.Remove(s.path)
}

func (s *Server) accept() {
	defer s.wg.Done()
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.serve(c)
		}()
	}
}

// serve reads one request and carries it out, ending it when the caller goes
// away.
func (s *Server) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	// A request line is read up to its bound and no further, so a caller that
	// sends without end holds no more than the bound.
	r := bufio.NewReader(io.LimitReader(c, maxRequest+1))
	// A caller that never finishes its request line is dropped after a bound.
	rctx, rcancel := context.WithTimeout(s.ctx, requestWait)
	stop := context.AfterFunc(rctx, func() { _ = c.Close() })
	line, err := r.ReadBytes('\n')
	stop()
	rcancel()
	if err != nil || len(line) > maxRequest {
		return
	}
	var req Request
	enc := json.NewEncoder(c)
	if err := json.Unmarshal(line, &req); err != nil {
		_ = enc.Encode(Message{Type: Refused, Text: "the request is not understood"})
		return
	}
	if subtle.ConstantTimeCompare([]byte(req.Token), []byte(s.token)) != 1 {
		_ = enc.Encode(Message{Type: Refused, Text: "the caller has not the installer's access to this installation"})
		return
	}
	h, ok := s.handlers[req.Kind]
	if !ok {
		_ = enc.Encode(Message{Type: Refused, Text: fmt.Sprintf("this system does not serve a request of kind %q", req.Kind)})
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	// A caller that disconnects, or says anything more, ends the request.
	go func() {
		_, _ = io.Copy(io.Discard, c)
		cancel()
	}()
	var mu sync.Mutex
	send := func(m Message) {
		mu.Lock()
		defer mu.Unlock()
		if err := enc.Encode(m); err != nil {
			cancel()
		}
	}
	end := h(ctx, req, send)
	send(end)
}

// Call makes one request of the system serving dir's channel, handing each
// line of the reply to on, and gives the message that ends it. Its context
// ending ends the request, as a caller that goes away does.
func Call(ctx context.Context, dir string, req Request, on func(Message)) (Message, error) {
	d := filepath.Join(dir, subdir)
	tok, err := os.ReadFile(filepath.Join(d, tokenName))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return Message{}, ErrNotRunning
	case err != nil:
		return Message{}, fmt.Errorf("%w: %v", ErrNoAccess, err)
	}
	req.Token = string(tok)
	var dial net.Dialer
	c, err := dial.DialContext(ctx, "unix", filepath.Join(d, socketName))
	switch {
	case errors.Is(err, os.ErrPermission):
		return Message{}, fmt.Errorf("%w: %v", ErrNoAccess, err)
	case err != nil:
		return Message{}, ErrNotRunning
	}
	defer func() { _ = c.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	b, _ := json.Marshal(req)
	if _, err := c.Write(append(b, '\n')); err != nil {
		return Message{}, ErrDropped
	}
	dec := json.NewDecoder(c)
	for {
		var m Message
		if err := dec.Decode(&m); err != nil {
			if ctx.Err() != nil {
				return Message{}, ctx.Err()
			}
			return Message{}, ErrDropped
		}
		if m.Type == Done || m.Type == Refused {
			return m, nil
		}
		if on != nil {
			on(m)
		}
	}
}
