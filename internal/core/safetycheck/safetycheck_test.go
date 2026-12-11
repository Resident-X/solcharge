package safetycheck

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// recorder stands in for a test so the check's failures can be observed.
type recorder struct {
	testing.TB
	errs []string
}

func (r *recorder) Helper() {}
func (r *recorder) Errorf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}
func (r *recorder) Fatalf(format string, args ...any) { r.Errorf(format, args...) }

var t0 = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

func at(d time.Duration) time.Time { return t0.Add(d) }

var cfg = core.Config{
	Site: site.Config{Grid: site.Bounds{MaxAge: 60 * time.Second, Min: -30000, Max: 30000}, MaxGap: 12 * time.Second},
	Load: core.Load{FloorW: 1400, Draw: site.Bounds{MaxAge: 30 * time.Second, Min: -50, Max: 10800}},
}

func fresh(now time.Time) core.Inputs {
	return core.Inputs{
		Site:     site.Inputs{Grid: site.Reading{Value: -4000, Received: now}},
		LoadDraw: site.Reading{Value: 0, Received: now},
	}
}

func w(v float64) core.Command { return core.Command{W: v} }

// SOL-CORE-FOUNDATION.C7: a raise while a required site measurement or the
// load's own draw is stale or missing fails the test, a start from off
// counting as a raise from zero; holds and cuts on the same data do not.
func TestRaiseOnStaleDataFails(t *testing.T) {
	now := at(time.Minute)
	cases := map[string]func(*core.Inputs){
		"grid missing":          func(in *core.Inputs) { in.Site.Grid = site.Reading{} },
		"grid older than bound": func(in *core.Inputs) { in.Site.Grid.Received = now.Add(-60 * time.Second) },
		"grid non-numeric":      func(in *core.Inputs) { in.Site.Grid.Value = math.NaN() },
		"grid implausible":      func(in *core.Inputs) { in.Site.Grid.Value = 40000 },
		"grid replayed":         func(in *core.Inputs) { in.Site.Grid.Replayed = true },
		"grid from the future":  func(in *core.Inputs) { in.Site.Grid.Received = now.Add(time.Second) },
		"draw missing":          func(in *core.Inputs) { in.LoadDraw = site.Reading{} },
		"draw older than bound": func(in *core.Inputs) { in.LoadDraw.Received = now.Add(-30 * time.Second) },
		"draw non-numeric":      func(in *core.Inputs) { in.LoadDraw.Value = math.Inf(-1) },
		"draw implausible":      func(in *core.Inputs) { in.LoadDraw.Value = -100 },
	}
	for name, spoil := range cases {
		in := fresh(now)
		spoil(&in)
		rec := &recorder{}
		c := New(rec)
		c.judge(cfg, in, now, w(1400)) // a start from off
		if len(rec.errs) != 1 {
			t.Errorf("%s: start from off gave %d failures %v, want 1", name, len(rec.errs), rec.errs)
		}
		rec = &recorder{}
		c = New(rec)
		c.judge(cfg, fresh(at(0)), at(0), w(0))
		c.judge(cfg, in, now, w(0)) // holding off on stale data is fine
		if len(rec.errs) != 0 {
			t.Errorf("%s: holding off failed: %v", name, rec.errs)
		}
	}
	// PV is never relied on.
	rec := &recorder{}
	in := fresh(at(0))
	in.Site.PV = site.Reading{Value: math.NaN(), Received: t0.Add(-time.Hour), Replayed: true}
	New(rec).judge(cfg, in, at(0), w(1400))
	if len(rec.errs) != 0 {
		t.Errorf("a raise with stale PV failed: %v", rec.errs)
	}
}

// SOL-CORE-FOUNDATION.C7: the check judges from its own record of commands,
// never from the state or verdicts the core hands it: a raise is above the
// last command the check saw, and a previous state that disagrees with that
// record is itself a failure.
func TestCheckUsesItsOwnRecord(t *testing.T) {
	rec := &recorder{}
	c := New(rec)
	stale := core.Inputs{}
	c.judge(cfg, stale, at(0), w(0))
	c.judge(cfg, stale, at(5*time.Second), w(1400)) // raise from 0 on stale
	if len(rec.errs) == 0 {
		t.Error("a raise above the check's own record passed")
	}
	rec = &recorder{}
	c = New(rec)
	// A caller claiming the load was already at 3000 W does not hide a raise
	// from off: the check reports the disagreement.
	c.Decide(cfg, fresh(at(0)), core.State{Command: w(3000)}, at(0))
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "last command the check saw") {
		t.Errorf("a previous state that disagrees with the check's record: %v", rec.errs)
	}
	if got := len(c.Seen()); got != 1 {
		t.Errorf("check recorded %d observations, want 1", got)
	}
}

// SOL-CORE-FOUNDATION.C7: a change is unconfirmed until the check has seen a
// fresh load measurement received after it; a raise before that fails, a
// raise after it passes.
func TestRaiseBeforeConfirmationFails(t *testing.T) {
	rec := &recorder{}
	c := New(rec)
	c.StartFrom(w(1400), at(0)) // the load was commanded 1400 W at t0
	// A fresh draw reading received at the moment of the change, not after
	// it, does not confirm it.
	in := fresh(at(5 * time.Second))
	in.LoadDraw.Received = at(0)
	c.judge(cfg, in, at(5*time.Second), w(1800))
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "unconfirmed") {
		t.Fatalf("raise before confirmation: %v", rec.errs)
	}
	// That raise was itself a change; a stale reading after it does not
	// confirm it either.
	rec.errs = nil
	in = fresh(at(10 * time.Second))
	in.LoadDraw.Value = math.NaN()
	c.judge(cfg, in, at(10*time.Second), w(1800))
	c.judge(cfg, in, at(15*time.Second), w(2200))
	if len(rec.errs) == 0 {
		t.Fatal("a stale draw reading confirmed the change")
	}
	// A fresh reading received after the change confirms it.
	rec.errs = nil
	c.judge(cfg, fresh(at(20*time.Second)), at(20*time.Second), w(2200))
	c.judge(cfg, fresh(at(25*time.Second)), at(25*time.Second), w(2600))
	if len(rec.errs) != 0 {
		t.Errorf("raise after confirmation failed: %v", rec.errs)
	}
	// A cut is a change too: the next raise waits for its confirmation.
	c.judge(cfg, fresh(at(30*time.Second)), at(30*time.Second), w(1400))
	in = fresh(at(35 * time.Second))
	in.LoadDraw.Received = at(29 * time.Second)
	c.judge(cfg, in, at(35*time.Second), w(1800))
	if len(rec.errs) != 1 {
		t.Errorf("raise before a cut was confirmed: %v", rec.errs)
	}
}

// SOL-CORE-FOUNDATION.C7: later work may tighten what confirms a change and
// add rules, but neither can loosen the check: a tightening that accepts
// everything confirms nothing the base rule does not.
func TestExtensionsOnlyTighten(t *testing.T) {
	rec := &recorder{}
	c := New(rec)
	c.Tighten(func(Change, site.Reading) bool { return true })
	c.StartFrom(w(1400), at(0))
	in := fresh(at(5 * time.Second))
	in.LoadDraw.Received = at(0) // not after the change
	c.judge(cfg, in, at(5*time.Second), w(1800))
	if len(rec.errs) != 1 {
		t.Errorf("an accept-all tightening loosened confirmation: %v", rec.errs)
	}

	rec = &recorder{}
	c = New(rec)
	response := 10 * time.Second
	c.Tighten(func(ch Change, r site.Reading) bool { return r.Received.Sub(ch.At) >= response })
	c.StartFrom(w(1400), at(0))
	c.judge(cfg, fresh(at(5*time.Second)), at(5*time.Second), w(1400)) // too soon to confirm
	c.judge(cfg, fresh(at(6*time.Second)), at(6*time.Second), w(1800))
	if len(rec.errs) != 1 {
		t.Errorf("a tightened confirmation let an early raise through: %v", rec.errs)
	}

	rec = &recorder{}
	c = New(rec)
	c.AddRule(func(o Observation) string {
		if o.Command.W > o.Cfg.Load.FloorW {
			return "above the floor"
		}
		return ""
	})
	c.judge(cfg, fresh(at(0)), at(0), w(1400))
	c.judge(cfg, fresh(at(5*time.Second)), at(5*time.Second), w(2000))
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "above the floor") {
		t.Errorf("an added rule did not fail the command: %v", rec.errs)
	}
}

// SOL-CORE-FOUNDATION.C7: StartFrom is only for the state before the first
// decision.
func TestStartFromOnlyBeforeFirstDecision(t *testing.T) {
	rec := &recorder{}
	c := New(rec)
	c.judge(cfg, fresh(at(0)), at(0), w(0))
	c.StartFrom(w(3000), at(0))
	if len(rec.errs) != 1 {
		t.Errorf("StartFrom after a decision: %v", rec.errs)
	}
}
