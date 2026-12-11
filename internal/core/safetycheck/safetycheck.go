// Package safetycheck is the independent safety check every core test passes
// the core's commands through. Tests call the decision step only through
// [Check.Decide]; a fast guard test fails any test in the core, oracle or
// parity code that calls it any other way.
//
// The check fails the test when a command raises the load's draw while a
// measurement the command relies on is stale or missing, or while the load's
// last change is unconfirmed. It judges from its own record of the commands
// and inputs it has seen and its own reading of staleness, never from the
// core's verdicts or state.
//
// Later work extends the check and may tighten it, never loosen it:
// [Check.Tighten] adds conditions a measurement must also meet to confirm a
// change, and [Check.AddRule] adds further reasons to fail a command.
package safetycheck

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// Change is one change of the command, as the check recorded it.
type Change struct {
	At       time.Time
	From, To core.Command
}

// Observation is one command the check saw, with what it was decided on.
type Observation struct {
	Cfg     core.Config
	In      core.Inputs
	Now     time.Time
	Prev    core.Command // the previous command, by the check's own record
	Command core.Command
}

// Raise reports whether the command raises the load's draw. A start from off
// is a raise from zero.
func (o Observation) Raise() bool { return o.Command.W > o.Prev.W }

// Check is one load's safety check. Create one per stream of ticks.
type Check struct {
	tb      testing.TB
	last    core.Command // off until a command is seen
	change  Change
	pending bool // the last change is unconfirmed
	confirm []func(Change, site.Reading) bool
	rules   []func(Observation) string
	seen    []Observation
}

// New returns a check that reports to tb. The load starts off, with no
// change awaiting confirmation.
func New(tb testing.TB) *Check {
	return &Check{tb: tb}
}

// StartFrom records that the load was commanded cmd at the given time before
// the first decision the check sees, for tests that begin from a running
// load. It is a change like any other: unconfirmed until a fresh load
// measurement received after it is seen.
func (c *Check) StartFrom(cmd core.Command, at time.Time) {
	c.tb.Helper()
	if len(c.seen) > 0 {
		c.tb.Fatalf("safetycheck: StartFrom after %d decisions", len(c.seen))
	}
	c.record(cmd, at)
}

// Tighten adds a condition a fresh load measurement must also meet before it
// confirms the load's last change. It can only hold a change unconfirmed for
// longer: the base rule still applies.
func (c *Check) Tighten(cond func(Change, site.Reading) bool) {
	c.confirm = append(c.confirm, cond)
}

// AddRule adds a further reason to fail a command. A rule returns a non-empty
// description of the violation, or "" when the command is acceptable.
func (c *Check) AddRule(rule func(Observation) string) {
	c.rules = append(c.rules, rule)
}

// Seen returns the commands and inputs the check has recorded, in order.
func (c *Check) Seen() []Observation { return append([]Observation(nil), c.seen...) }

// Decide runs the decision step and checks the command it returns.
func (c *Check) Decide(cfg core.Config, in core.Inputs, prev core.State, now time.Time) (core.Decision, core.State) {
	c.tb.Helper()
	if prev.Command != c.last {
		c.tb.Errorf("safetycheck: at %s the previous state commands %v W, but the last command the check saw was %v W",
			now.Format(time.RFC3339), prev.Command.W, c.last.W)
	}
	d, next := core.Decide(cfg, in, prev, now)
	c.judge(cfg, in, now, d.Command)
	return d, next
}

// judge checks one command against the check's own record, then records it.
func (c *Check) judge(cfg core.Config, in core.Inputs, now time.Time, cmd core.Command) {
	c.tb.Helper()
	if c.pending && c.confirms(cfg, in.LoadDraw, now) {
		c.pending = false
	}
	o := Observation{Cfg: cfg, In: in, Now: now, Prev: c.last, Command: cmd}
	if o.Raise() {
		var why []string
		if r := stale(in.Site.Grid, cfg.Site.Grid, now); r != "" {
			why = append(why, "the grid measurement is "+r)
		}
		if r := stale(in.LoadDraw, cfg.Load.Draw, now); r != "" {
			why = append(why, "the load's draw measurement is "+r)
		}
		if c.pending {
			why = append(why, fmt.Sprintf("the load's last change (%v W to %v W at %s) is unconfirmed",
				c.change.From.W, c.change.To.W, c.change.At.Format(time.RFC3339)))
		}
		for _, w := range why {
			c.tb.Errorf("safetycheck: at %s the command raises the load from %v W to %v W while %s",
				now.Format(time.RFC3339), o.Prev.W, cmd.W, w)
		}
	}
	for _, rule := range c.rules {
		if v := rule(o); v != "" {
			c.tb.Errorf("safetycheck: at %s command %v W: %s", now.Format(time.RFC3339), cmd.W, v)
		}
	}
	c.seen = append(c.seen, o)
	c.record(cmd, now)
}

func (c *Check) record(cmd core.Command, at time.Time) {
	if cmd != c.last {
		c.change = Change{At: at, From: c.last, To: cmd}
		c.pending = true
	}
	c.last = cmd
}

// confirms reports whether the load measurement confirms the last change: it
// is fresh and was received after the change, and every tightening agrees.
func (c *Check) confirms(cfg core.Config, draw site.Reading, now time.Time) bool {
	if stale(draw, cfg.Load.Draw, now) != "" || !draw.Received.After(c.change.At) {
		return false
	}
	for _, cond := range c.confirm {
		if !cond(c.change, draw) {
			return false
		}
	}
	return true
}

// stale is the check's own reading of DEF-STALE-MEASUREMENT at the injected
// time: missing, non-numeric, outside the source's plausible range, or older
// than its freshness bound. A reading marked replayed is not a current
// measurement either (REQ-FRESHNESS-001.C2), and neither is one received
// after now. It returns why the reading is stale, or "" when it is fresh.
func stale(r site.Reading, b site.Bounds, now time.Time) string {
	switch {
	case r.Received.IsZero():
		return "missing"
	case r.Replayed:
		return "replayed"
	case math.IsNaN(r.Value) || math.IsInf(r.Value, 0):
		return fmt.Sprintf("non-numeric (%v)", r.Value)
	case r.Value < b.Min || r.Value > b.Max:
		return fmt.Sprintf("outside its plausible range (%v not in [%v, %v])", r.Value, b.Min, b.Max)
	case r.Received.After(now):
		return fmt.Sprintf("received after the tick (%s)", r.Received.Format(time.RFC3339))
	case now.Sub(r.Received) >= b.MaxAge:
		return fmt.Sprintf("stale (%s old, bound %s)", now.Sub(r.Received), b.MaxAge)
	}
	return ""
}
