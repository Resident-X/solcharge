// Package profiledev is the one built-in adapter that reads and commands a
// device on the site's message broker through its device profile: every load
// that selects a profile is served by it, whatever the device, so a new device
// type of an existing control shape needs a profile and no code
// (REQ-DEVICE-PROFILE-001.C1, DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES). It sits
// behind the one load interface: each load it serves is a [load.Driver] that
// delivers only a command its own interface's gate passed, and its readings go
// through the one value binding every broker measurement is read with
// ([binding.Read]), through the one intake of the system's broker link, so a
// message the broker marked retained or redelivered is never taken for a
// current one (OBL-SAFETY-001.C14, REQ-FRESHNESS-001.C2).
//
// The adapter judges nothing the decision core judges: whether a reading is
// fresh is the core's rule. It reports what it cannot read, and what the
// device's own link needs: every interruption of the path between the system
// and the device is a new establishment of the load's link, which must confirm
// the load's device fail-safe again before anything above its floor
// (REQ-LINK-ESTABLISHMENT-001, DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR). Time is
// the injected clock's; the adapter never reads the real one.
package profiledev

import (
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/load"
)

// Publisher is where the adapter publishes the commands and the fail-safe
// refreshes it sends: the system's one broker link ([broker.Link]).
type Publisher interface {
	// Publish publishes one message, waiting at most the given time for the
	// broker, and never queues it for a later connection.
	Publish(topic string, payload []byte, retain bool, wait time.Duration) error
}

// errNoPublisher is why a message is not published while the adapter has not
// been given the broker link.
var errNoPublisher = errors.New("no broker link to publish on")

// route is one role of one load found on a topic.
type route struct {
	d    *Driver
	role string
}

// Adapter is the adapter of every load of an installation that selects a
// profile.
type Adapter struct {
	clk  clock.Clock
	wait time.Duration
	loss time.Duration

	order  []*Driver
	byName map[string]*Driver
	routes map[string][]route
	topics []string

	mu     sync.Mutex
	cond   *sync.Cond
	pub    Publisher
	queue  []func()
	busy   bool
	closed bool
}

// New is the adapter of the loads of inst that select a profile, on the clock
// clk. It holds a driver for each and starts one goroutine that publishes in
// order, so no caller waits on the broker; [Adapter.Close] stops it.
func New(inst *config.Installation, clk clock.Clock) *Adapter {
	t := inst.Tuning()
	a := &Adapter{clk: clk, wait: t.DecisionBound, loss: t.LossBound, byName: map[string]*Driver{}, routes: map[string][]route{}}
	a.cond = sync.NewCond(&a.mu)
	seen := map[string]bool{}
	for _, l := range inst.Loads() {
		if l.Profile == "" {
			continue
		}
		d := newDriver(a, l)
		a.order = append(a.order, d)
		a.byName[l.Name] = d
		for _, role := range d.subscribed() {
			topic := l.Roles[role].Topic
			a.routes[topic] = append(a.routes[topic], route{d, role})
			if !seen[topic] {
				seen[topic] = true
				a.topics = append(a.topics, topic)
			}
		}
	}
	sort.Strings(a.topics)
	if len(a.order) > 0 {
		go a.work()
	}
	return a
}

// Serves reports whether the adapter serves any load.
func (a *Adapter) Serves() bool { return len(a.order) > 0 }

// Drivers are the adapter's drivers by load name.
func (a *Adapter) Drivers() map[string]load.Driver {
	ds := make(map[string]load.Driver, len(a.order))
	for _, d := range a.order {
		ds[d.name] = d
	}
	return ds
}

// Topics are the broker topics the profile loads' values are read from.
func (a *Adapter) Topics() []string { return append([]string(nil), a.topics...) }

// Attach gives the adapter the broker link it publishes on, and publishes what
// waited for it: the fail-safe refresh an establishment began with, and a
// command not yet sent.
func (a *Adapter) Attach(p Publisher) {
	a.mu.Lock()
	a.pub = p
	a.mu.Unlock()
	a.resend()
}

// Connected is told each time the system's broker link is connected: a new
// establishment of every profile load's link, whether or not the earlier one
// was seen to be lost (REQ-LINK-ESTABLISHMENT-001.C3).
func (a *Adapter) Connected() {
	now := a.clk.Now()
	for _, d := range a.order {
		d.establish(now)
	}
}

// Receive takes one message from the broker's intake: each role of each load
// found on its topic reads it. A message on a topic no role is found on is
// ignored.
func (a *Adapter) Receive(m broker.Message) {
	rs := a.routes[m.Topic]
	if len(rs) == 0 {
		return
	}
	now := a.clk.Now()
	for _, d := range a.order {
		var roles []string
		for _, r := range rs {
			if r.d == d {
				roles = append(roles, r.role)
			}
		}
		if len(roles) > 0 {
			sort.Strings(roles)
			d.receive(m, roles, now)
		}
	}
}

// Quiesce waits until everything the adapter has queued to publish has been
// tried, for a test that waits for the broker to have been written to.
func (a *Adapter) Quiesce() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for len(a.queue) > 0 || a.busy {
		a.cond.Wait()
	}
}

// Close stops the adapter: nothing more is published and each load's refresh
// timer stops.
func (a *Adapter) Close() {
	a.mu.Lock()
	a.closed = true
	a.cond.Broadcast()
	a.mu.Unlock()
	for _, d := range a.order {
		d.stop()
	}
}

// resend publishes, for each load, what has not been delivered on its current
// establishment: the refresh it began with and the command last passed.
func (a *Adapter) resend() {
	for _, d := range a.order {
		d.resend()
	}
}

// enqueue queues f to run on the publishing goroutine, in order.
func (a *Adapter) enqueue(f func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return
	}
	a.queue = append(a.queue, f)
	a.cond.Broadcast()
}

// work runs the queued publishes in order until the adapter is closed.
func (a *Adapter) work() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for {
		for len(a.queue) == 0 && !a.closed {
			a.cond.Wait()
		}
		if a.closed {
			a.queue = nil
			a.cond.Broadcast()
			return
		}
		f := a.queue[0]
		a.queue = a.queue[1:]
		a.busy = true
		a.mu.Unlock()
		f()
		a.mu.Lock()
		a.busy = false
		a.cond.Broadcast()
	}
}

// publish publishes one message without the retain flag, so nothing from
// before a start is acted on by the device
// (DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES).
func (a *Adapter) publish(topic string, payload []byte) error {
	a.mu.Lock()
	p := a.pub
	a.mu.Unlock()
	if p == nil {
		return errNoPublisher
	}
	return p.Publish(topic, payload, false, a.wait)
}
