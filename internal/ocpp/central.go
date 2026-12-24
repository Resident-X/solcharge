// Package ocpp is the charger driver: an OCPP-J 1.6 central system that every
// charger load's charger connects to over WebSocket, read and commanded with
// the 1.6 core and smart-charging messages, one call at a time, each within
// the configured call timeout (DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM).
// One central system serves every charger load of an installation, routing
// each connection by the charge point id it connects with, and admits only
// a configured id, with its password where one is set
// (DEC-CHARGER-ADMISSION-AND-PAUSE). Each load's [Driver] is a driver of the
// one load interface: it forwards only what that interface's gate passed
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
//
// Every connection is a new link establishment: any charging profile kept
// from before it is cleared first, then the charger's own default limit, at
// no more than its floor, is installed as its fail-safe, confirmed only by
// the charger accepting it on that link (REQ-LINK-ESTABLISHMENT-001). Every
// limit sent lapses to that fail-safe within the declared fail-safe time
// unless refreshed, so a stopped system leaves the charger at no more than
// its floor (DEC-DEVICES-OWN-THEIR-FAIL-SAFE).
//
// The WebSocket is github.com/coder/websocket: the Go standard library has no
// WebSocket implementation (DEC-DEPENDENCIES-ONLY-WHERE-STDLIB-LACKS).
package ocpp

import (
	"crypto/subtle"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/coder/websocket"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/ocpp/ocppj"
)

// readLimit is the largest frame a charger may send; a larger one drops its
// link. Inbound connections are untrusted.
const readLimit = 1 << 16

// Central is the OCPP-J 1.6 central system of one installation.
type Central struct {
	clk    clock.Clock
	tuning config.Tuning
	byID   map[string]*Driver
	byName map[string]load.Driver

	lmu sync.Mutex
	log io.Writer

	mu     sync.Mutex
	closed bool

	// beforeAttach, where set, runs between a connection's admission and its
	// attach, for tests of a Close that runs in between.
	beforeAttach func()
}

// New is the central system for every load of the installation whose device
// type is reached over OCPP-J 1.6, on the clock clk, logging what it admits
// and refuses to log.
func New(inst *config.Installation, clk clock.Clock, log io.Writer) *Central {
	c := &Central{clk: clk, tuning: inst.Tuning(), byID: map[string]*Driver{}, byName: map[string]load.Driver{}, log: log}
	for i, l := range inst.Loads() {
		if l.Declaration.Protocol != device.OCPP16 {
			continue
		}
		d := newDriver(c, l)
		d.ceilingA = inst.CommandCeiling(i)
		d.statable = func(floorA float64) bool {
			return inst.RefusalOf(i, func(e *config.Load) { e.Resolution, e.StepA, e.Floor = wholeA, wholeA, floorA }) == ""
		}
		c.byID[l.ChargePointID] = d
		c.byName[l.Name] = d
	}
	return c
}

// Drivers are the drivers of the central system's loads, by load name.
func (c *Central) Drivers() map[string]load.Driver {
	out := make(map[string]load.Driver, len(c.byName))
	for n, d := range c.byName {
		out[n] = d
	}
	return out
}

// say writes one line to the log.
func (c *Central) say(format string, a ...any) {
	c.lmu.Lock()
	defer c.lmu.Unlock()
	if c.log != nil {
		_, _ = fmt.Fprintf(c.log, format+"\n", a...)
	}
}

// ServeHTTP accepts a charger's WebSocket at any path ending in its charge
// point id (for example /ocpp/<id>). DEC-CHARGER-ADMISSION-AND-PAUSE: only an
// id configured for a charger load is admitted, with its password where one is
// set; any other is refused before the WebSocket opens, so it is never read
// or commanded.
func (c *Central) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := lastSegment(r.URL.Path)
	d, ok := c.byID[id]
	if !ok || id == "" {
		c.say("refused a charger connecting as %q from %s: no charger load is configured with that charge point id", id, r.RemoteAddr)
		http.NotFound(w, r)
		return
	}
	if d.password != "" {
		user, pass, ok := r.BasicAuth()
		if !ok || subtle.ConstantTimeCompare([]byte(user), []byte(id)) != 1 ||
			subtle.ConstantTimeCompare([]byte(pass), []byte(d.password)) != 1 {
			c.say("refused charger %s (load %s) from %s: its password is missing or wrong", id, d.name, r.RemoteAddr)
			w.Header().Set("WWW-Authenticate", `Basic realm="ocpp"`)
			http.Error(w, "unauthorised", http.StatusUnauthorized)
			return
		}
	}
	if c.isClosed() {
		http.Error(w, "shutting down", http.StatusServiceUnavailable)
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols:       []string{ocppj.Subprotocol},
		InsecureSkipVerify: true, // a charger is not a browser: no origin to check
	})
	if err != nil {
		c.say("charger %s (load %s): its connection could not be opened: %v", id, d.name, err)
		return
	}
	ws.SetReadLimit(readLimit)
	if c.beforeAttach != nil {
		c.beforeAttach()
	}
	l := d.attach(ws)
	c.say("charger %s (load %s) connected from %s", id, d.name, r.RemoteAddr)
	l.read()
}

// isClosed reports whether the central system has closed.
func (c *Central) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// Close drops every charger's link and refuses new ones; a link attached
// while it runs drops itself ([Driver.attach]).
func (c *Central) Close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	for _, d := range c.byID {
		d.mu.Lock()
		l := d.cur
		d.mu.Unlock()
		if l != nil {
			l.close()
		}
	}
}

// lastSegment is the last part of a URL path.
func lastSegment(p string) string {
	p = strings.TrimRight(p, "/")
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		p = p[i+1:]
	}
	return p
}
