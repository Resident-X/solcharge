// Package simsite is the one simulated site (DEC-ONE-SIMULATED-SITE): a
// virtual clock with ordered timers, a simulated site meter whose grid reading
// follows the configured or scripted house load, solar generation and site
// battery and the draw of every simulated device registered with it, and a
// household state set from outside. The control loop's tests and every later
// test above the core drive it, and it runs unchanged on the real clock
// ([clock.Real]).
package simsite

import (
	"sort"
	"sync"
	"time"

	"github.com/Resident-X/solcharge/internal/clock"
)

// Virtual is a virtual clock: time moves only when [Virtual.Advance] or
// [Virtual.Skip] moves it, and its timers run in order of when they fall due,
// those due at the same moment in the order they were set, each on the
// goroutine that advances the clock.
type Virtual struct {
	mu     sync.Mutex
	now    time.Time
	seq    int
	timers []*vtimer
}

type vtimer struct {
	c   *Virtual
	at  time.Time
	seq int
	f   func()
}

// NewVirtual is a virtual clock reading start.
func NewVirtual(start time.Time) *Virtual { return &Virtual{now: start} }

// Now is the virtual time.
func (c *Virtual) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// AfterFunc sets f to run once d has passed on the virtual clock.
func (c *Virtual) AfterFunc(d time.Duration, f func()) clock.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	t := &vtimer{c: c, at: c.now.Add(d), seq: c.seq, f: f}
	c.timers = append(c.timers, t)
	return t
}

// Stop cancels the timer.
func (t *vtimer) Stop() bool {
	c := t.c
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, x := range c.timers {
		if x == t {
			c.timers = append(c.timers[:i], c.timers[i+1:]...)
			return true
		}
	}
	return false
}

// Advance moves the clock on by d, running every timer that falls due by
// then in order, each at the time it falls due, or later where a timer before
// it skipped past it ([Virtual.Skip]).
func (c *Virtual) Advance(d time.Duration) {
	c.mu.Lock()
	until := c.now.Add(d)
	c.mu.Unlock()
	for {
		c.mu.Lock()
		sort.SliceStable(c.timers, func(i, j int) bool {
			a, b := c.timers[i], c.timers[j]
			return a.at.Before(b.at) || a.at.Equal(b.at) && a.seq < b.seq
		})
		if len(c.timers) == 0 || c.timers[0].at.After(until) {
			if c.now.Before(until) {
				c.now = until
			}
			c.mu.Unlock()
			return
		}
		t := c.timers[0]
		c.timers = c.timers[1:]
		if t.at.After(c.now) {
			c.now = t.at
		}
		c.mu.Unlock()
		t.f()
	}
}

// Skip moves the clock on by d without running any timer: a stretch in which
// nothing scheduled runs, as on a busy or suspended host. Timers that fell
// due meanwhile run late, at the next [Virtual.Advance].
func (c *Virtual) Skip(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// Next is the instant the earliest timer set falls due, and false where none
// is set. It reads the clock and changes nothing.
func (c *Virtual) Next() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var at time.Time
	for i, t := range c.timers {
		if i == 0 || t.at.Before(at) {
			at = t.at
		}
	}
	return at, len(c.timers) > 0
}
