package safetycheck

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/protect"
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
	Site:      site.Config{Grid: site.Bounds{MaxAge: 60 * time.Second, Min: -30000, Max: 30000}, MaxGap: 12 * time.Second},
	Load:      core.Load{FloorW: 1400, Draw: site.Bounds{MaxAge: 30 * time.Second, Min: -50, Max: 10800}},
	Control:   continuous.Config{MaxW: 7400},
	LossBound: time.Minute,
}

func fresh(now time.Time) core.Inputs {
	return core.Inputs{
		Site:      site.Inputs{Grid: site.Reading{Value: -4000, Received: now}},
		LoadDraw:  site.Reading{Value: 0, Received: now},
		Available: true,
		// The load reported at now and its fail-safe is confirmed armed.
		LastReport: now, FailSafeConfirmed: true,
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

// SOL-CORE-RECORDED-DAY-PARITY.C2: on a replay whose load follows another
// controller's commands, the check is re-anchored mid-stream to the command
// the load actually follows, and judges every later command against it: that
// command is a change awaiting confirmation, so a raise above it before a
// fresh draw received after it, or on stale data, fails, while a command
// between the check's own last and the followed one is no raise. Following
// the command already held changes nothing, so it never unconfirms or
// confirms anything by itself.
func TestFollowJudgesAgainstTheFollowedCommand(t *testing.T) {
	rec := &recorder{}
	c := New(rec)
	c.judge(cfg, fresh(at(0)), at(0), w(1400))
	c.judge(cfg, fresh(at(5*time.Second)), at(5*time.Second), w(1400)) // confirms the start
	c.Follow(w(1400), at(6*time.Second))                               // already held: no change
	in := fresh(at(10 * time.Second))
	in.LoadDraw.Received = at(5 * time.Second)
	c.judge(cfg, in, at(10*time.Second), w(1400))
	if len(rec.errs) != 0 {
		t.Fatalf("following the command already held: %v", rec.errs)
	}

	c.Follow(w(3000), at(12*time.Second)) // the load follows 3000 W from 12 s
	if len(rec.errs) != 0 {
		t.Fatalf("Follow mid-stream: %v", rec.errs)
	}
	in = fresh(at(15 * time.Second))
	in.LoadDraw.Received = at(12 * time.Second) // not after the followed change
	c.judge(cfg, in, at(15*time.Second), w(2600))
	if len(rec.errs) != 0 {
		t.Errorf("a cut below the followed command was judged a raise: %v", rec.errs)
	}
	if got := c.Seen()[len(c.Seen())-1].Prev; got != w(3000) {
		t.Errorf("previous command %v, want the followed 3000 W", got)
	}

	rec.errs = nil
	c.Follow(w(3000), at(20*time.Second))
	in = fresh(at(25 * time.Second))
	in.LoadDraw.Received = at(20 * time.Second)
	c.judge(cfg, in, at(25*time.Second), w(3400))
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "from 3000 W to 3400 W") || !strings.Contains(rec.errs[0], "unconfirmed") {
		t.Errorf("raise above the followed command before confirmation: %v", rec.errs)
	}

	rec.errs = nil
	c.Follow(w(3000), at(30*time.Second))
	in = fresh(at(40 * time.Second))
	in.Site.Grid = site.Reading{}
	c.judge(cfg, in, at(40*time.Second), w(3400))
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "grid measurement is missing") {
		t.Errorf("raise above the followed command on missing grid data: %v", rec.errs)
	}

	rec.errs = nil
	c.Follow(w(3000), at(50*time.Second))
	c.judge(cfg, fresh(at(55*time.Second)), at(55*time.Second), w(3000))
	c.judge(cfg, fresh(at(60*time.Second)), at(60*time.Second), w(3400))
	if len(rec.errs) != 0 {
		t.Errorf("raise once a fresh draw after the followed change confirmed it: %v", rec.errs)
	}
}

// pcfg declares the given protections for a site with a 4000 W import limit.
func pcfg(d protect.Declared) core.Config {
	c := cfg
	c.Control.ToleranceW = 300
	c.Load.Protections = d
	c.ImportLimitW = 4000
	return c
}

var (
	minOn    = protect.Declared{MinOn: 5 * time.Minute}
	minOff   = protect.Declared{MinOff: 5 * time.Minute}
	maxStops = protect.Declared{MaxStops: 2, StopPeriod: 30 * time.Minute}
)

// stream judges commands one a minute from t0, each against fresh inputs that
// report the load stopped at the first, and returns the failures.
func stream(c core.Config, cmds []core.Command, edit func(i int, in *core.Inputs)) []string {
	rec := &recorder{}
	chk := New(rec)
	for i, cmd := range cmds {
		now := at(time.Duration(i) * time.Minute)
		in := fresh(now)
		if i == 0 {
			in.RunState = protect.Stopped
		}
		if edit != nil {
			edit(i, &in)
		}
		chk.judge(c, in, now, cmd)
	}
	return rec.errs
}

// seq lists commands, n of each: seq(3, off, 2, on) is off, off, off, on, on.
func seq(parts ...any) []core.Command {
	var out []core.Command
	for i := 0; i < len(parts); i += 2 {
		for range parts[i].(int) {
			out = append(out, parts[i+1].(core.Command))
		}
	}
	return out
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C6: the check fails a command that stops
// the load inside its declared minimum on time, starts it inside its declared
// minimum off time (from the stop assumed at the first decision too), or stops
// it beyond its declared limit on stops within the period, the stops before
// the first decision taken as reaching the limit; it passes the same commands
// spaced as the protections allow. It judges from its own record of the
// commands it sees, so a command it is handed fails whatever decided it.
func TestProtectionBreachesFail(t *testing.T) {
	off, on := w(0), w(1400)
	cases := []struct {
		name string
		d    protect.Declared
		cmds []core.Command
		want string
	}{
		{"start inside the minimum off time from the first decision", minOff, seq(3, off, 1, on), "minimum off time"},
		{"start once that has passed", minOff, seq(5, off, 1, on), ""},
		{"start inside the minimum off time after a stop", minOff, seq(5, off, 2, on, 4, off, 1, on), "minimum off time"},
		{"start once that has passed after a stop", minOff, seq(5, off, 2, on, 5, off, 1, on), ""},
		{"stop inside the minimum on time", minOn, seq(1, off, 3, on, 1, off), "minimum on time"},
		{"stop once that has passed", minOn, seq(1, off, 5, on, 1, off), ""},
		{"stop within the period after the first decision", maxStops, seq(1, off, 5, on, 1, off), "limit of 2 stops"},
		{"two stops in the period, a period after the first decision", maxStops, seq(1, off, 29, on, 1, off, 1, on, 1, off), ""},
		{"a third stop within the period", maxStops, seq(1, off, 29, on, 1, off, 1, on, 1, off, 1, on, 1, off), "limit of 2 stops"},
		{"a third stop once the first has left the period", maxStops, seq(1, off, 29, on, 1, off, 1, on, 1, off, 30, on, 1, off), ""},
	}
	for _, x := range cases {
		errs := stream(pcfg(x.d), x.cmds, nil)
		switch {
		case x.want == "" && len(errs) != 0:
			t.Errorf("%s: %v, want no failure", x.name, errs)
		case x.want != "" && (len(errs) != 1 || !strings.Contains(errs[0], x.want)):
			t.Errorf("%s: %v, want one failure naming the %s", x.name, errs, x.want)
		}
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C6: the check's run record follows
// what the load reports it does by itself. Commanded on from minute 1, the
// load stops by itself and restarts by itself (each reported); a command to
// off two minutes after the restart is inside its minimum on time, which runs
// from the restart, and two stops of its own in the period bring a command to
// off to the limit on stops: both fail. The same commands with no stop of the
// load's own pass.
func TestSelfStopsAndRestartsAreJudged(t *testing.T) {
	off, on := w(0), w(1400)
	reports := func(stopped ...int) func(int, *core.Inputs) {
		return func(i int, in *core.Inputs) {
			if i == 0 {
				return
			}
			in.RunState, in.LoadDraw.Value = protect.Running, 1400
			for _, k := range stopped {
				if i == k {
					in.RunState, in.LoadDraw.Value = protect.Stopped, 0
				}
			}
		}
	}
	cases := []struct {
		name string
		d    protect.Declared
		cmds []core.Command
		edit func(int, *core.Inputs)
		want string
	}{
		{"a stop two minutes after a restart of its own", minOn, seq(1, off, 10, on, 1, off), reports(8), "minimum on time"},
		{"the same stop with no stop of its own", minOn, seq(1, off, 10, on, 1, off), reports(), ""},
		{"a stop after two stops of its own in the period", maxStops, seq(1, off, 35, on, 1, off), reports(31, 33), "limit of 2 stops"},
		{"the same stop with no stop of its own", maxStops, seq(1, off, 35, on, 1, off), reports(), ""},
	}
	for _, x := range cases {
		errs := stream(pcfg(x.d), x.cmds, x.edit)
		switch {
		case x.want == "" && len(errs) != 0:
			t.Errorf("%s: %v, want no failure", x.name, errs)
		case x.want != "" && (len(errs) != 1 || !strings.Contains(errs[0], x.want)):
			t.Errorf("%s: %v, want one failure naming the %s", x.name, errs, x.want)
		}
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C6: at the first decision the check
// sees, a load found running, by its report or by drawing above the tolerance,
// is taken as having just started, and one it knows nothing of as having both
// started and stopped, so a restart cannot cycle it against its minimum on or
// off time.
func TestProtectionsAssumedAtTheFirstDecision(t *testing.T) {
	running := []func(in *core.Inputs){
		func(in *core.Inputs) { in.RunState = protect.Running },
		func(in *core.Inputs) { in.RunState, in.LoadDraw.Value = protect.Unknown, 2000 },
	}
	for i, found := range running {
		for _, cmds := range [][]core.Command{{w(0)}, {w(1400), w(1400), w(0)}} {
			errs := stream(pcfg(minOn), cmds, func(k int, in *core.Inputs) {
				if k == 0 {
					found(in)
				} else {
					in.LoadDraw.Value = 1400 // still running: no stop of its own
				}
			})
			if len(errs) != 1 || !strings.Contains(errs[0], "minimum on time") {
				t.Errorf("found running (%d), stopped %d min on: %v, want one failure naming the minimum on time", i, len(cmds)-1, errs)
			}
		}
	}
	if errs := stream(pcfg(minOn), []core.Command{w(0)}, nil); len(errs) != 0 {
		t.Errorf("found stopped, left off: %v, want no failure", errs)
	}
	unknown := func(k int, in *core.Inputs) {
		if k == 0 {
			in.RunState, in.LoadDraw = protect.Unknown, site.Reading{}
		}
	}
	both := protect.Declared{MinOn: 5 * time.Minute, MinOff: 5 * time.Minute}
	for _, x := range []struct {
		cmd  core.Command
		want string
	}{{w(0), "minimum on time"}, {w(1400), "minimum off time"}} {
		var found []string
		for _, e := range stream(pcfg(both), []core.Command{x.cmd}, unknown) {
			if strings.Contains(e, "minimum") {
				found = append(found, e)
			}
		}
		if len(found) != 1 || !strings.Contains(found[0], x.want) {
			t.Errorf("state unknown, commanded %v W at once: %v, want one failure naming the %s", x.cmd.W, found, x.want)
		}
	}
	keep := core.Command{W: 1400, Keep: true}
	unknownThroughout := func(_ int, in *core.Inputs) { in.RunState, in.LoadDraw = protect.Unknown, site.Reading{} }
	if errs := stream(pcfg(both), []core.Command{keep, keep, keep}, unknownThroughout); len(errs) != 0 {
		t.Errorf("state unknown, whether it runs kept: %v, want no failure", errs)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C6: the only stops the check excuses are
// those while the site's import, fresh by its own reading, is above the
// site's import limit, and those of a load that reports a fault; import above
// the limit on a stale reading, or at it, excuses nothing.
func TestProtectionExceptionsAreImportLimitAndFault(t *testing.T) {
	c := pcfg(protect.Declared{MinOn: 5 * time.Minute, MaxStops: 1, StopPeriod: time.Hour})
	cmds := seq(1, w(0), 2, w(1400), 1, w(0)) // a stop 2 min after the start, inside the hour after the first decision
	for _, x := range []struct {
		name   string
		edit   func(in *core.Inputs)
		excuse bool
	}{
		{"import above the limit", func(in *core.Inputs) { in.Site.Grid.Value = 4500 }, true},
		{"a reported fault", func(in *core.Inputs) { in.Fault = true }, true},
		{"import at the limit", func(in *core.Inputs) { in.Site.Grid.Value = 4000 }, false},
		{"import above the limit, stale", func(in *core.Inputs) {
			in.Site.Grid.Value, in.Site.Grid.Received = 4500, in.Site.Grid.Received.Add(-2*time.Minute)
		}, false},
	} {
		errs := stream(c, cmds, func(k int, in *core.Inputs) {
			if k == len(cmds)-1 {
				x.edit(in)
			}
		})
		if x.excuse && len(errs) != 0 || !x.excuse && len(errs) != 2 {
			t.Errorf("%s: %v, want excused %v (unexcused, it breaks both the minimum on time and the limit on stops)", x.name, errs, x.excuse)
		}
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C6: the check takes a command as leaving
// whether the load runs unchanged only while its own record knows neither
// whether the load runs, and only at no more than the floor. A faulty core's
// kept command above the floor, or kept on a load the check knows is stopped,
// is judged as the power it names: here a raise on a missing draw
// measurement, and a start inside the minimum off time.
func TestCheckTakesAKeptCommandOnlyWhileRunStateIsUnknown(t *testing.T) {
	both := protect.Declared{MinOn: 5 * time.Minute, MinOff: 5 * time.Minute}
	unknown := func(_ int, in *core.Inputs) { in.RunState, in.LoadDraw = protect.Unknown, site.Reading{} }
	if errs := stream(pcfg(both), []core.Command{{W: 1400, Keep: true}}, unknown); len(errs) != 0 {
		t.Errorf("kept at the floor, state unknown: %v, want no failure", errs)
	}
	errs := stream(pcfg(both), []core.Command{{W: 2000, Keep: true}}, unknown)
	if !slicesContain(errs, "draw measurement is missing") || !slicesContain(errs, "minimum off time") {
		t.Errorf("kept above the floor, state unknown: %v, want it judged as a start to 2000 W", errs)
	}
	errs = stream(pcfg(both), []core.Command{{W: 1400, Keep: true}}, nil) // the load reports stopped
	if len(errs) != 1 || !strings.Contains(errs[0], "minimum off time") {
		t.Errorf("kept on a load known stopped: %v, want one failure naming the minimum off time", errs)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C6: a load whose inputs show it
// unavailable has left its running state by itself, so the command to off is
// not judged a stop by the command, even inside its minimum on time and the
// period after the first decision; the stop counts toward its limit on stops
// all the same, so a stop the command makes inside the period after it fails.
// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING
func TestUnavailableStopIsNotJudgedButCounts(t *testing.T) {
	c := pcfg(protect.Declared{MinOn: 5 * time.Minute, MaxStops: 1, StopPeriod: 30 * time.Minute})
	cmds := seq(31, w(0), 2, w(1400), 1, w(0), 6, w(1400), 1, w(0)) // unavailable at the first stop, minute 33
	errs := stream(c, cmds, func(i int, in *core.Inputs) { in.Available = i != 33 })
	if len(errs) != 1 || !strings.Contains(errs[0], "limit of 1 stops") || !strings.Contains(errs[0], "(1 counted)") {
		t.Errorf("%v, want one failure, the stop at minute 40 beyond the limit the unavailable stop counts toward", errs)
	}
	if errs := stream(c, cmds[:34], func(i int, in *core.Inputs) { in.Available = i != 33 }); len(errs) != 0 {
		t.Errorf("the unavailable stop alone: %v, want no failure", errs)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C6: an unavailable load has left its
// running state by itself only where no fresh draw above the tolerance shows
// it still running. A command to off two minutes after it started, while it
// reports unavailable but its fresh draw is 1400 W, stops it inside its
// minimum on time and fails; with its draw at zero it is not judged.
func TestUnavailableStillDrawingIsJudged(t *testing.T) {
	cmds := seq(1, w(0), 2, w(1400), 1, w(0))
	for _, x := range []struct {
		drawW float64
		fails bool
	}{{1400, true}, {0, false}} {
		errs := stream(pcfg(minOn), cmds, func(i int, in *core.Inputs) {
			if i > 0 {
				in.LoadDraw.Value = 1400
			}
			if i == 3 {
				in.Available, in.LoadDraw.Value = false, x.drawW
			}
		})
		if got := len(errs) == 1 && strings.Contains(errs[0], "minimum on time"); got != x.fails || !x.fails && len(errs) != 0 {
			t.Errorf("unavailable, drawing %v W: %v, want a failure naming the minimum on time: %v", x.drawW, errs, x.fails)
		}
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C6: at the first decision the check
// takes a load found running by a fresh draw above the tolerance, with no
// report, exactly as one that reports running: as drawing at least its floor.
// Its floor is then no raise while the grid reading is missing; a command
// above the floor still is, and fails.
func TestFoundRunningByDrawIsTakenAtLeastAtItsFloor(t *testing.T) {
	missingGrid := func(_ int, in *core.Inputs) {
		in.RunState, in.LoadDraw.Value, in.Site.Grid = protect.Unknown, 3000, site.Reading{}
	}
	if errs := stream(pcfg(minOn), []core.Command{w(1400)}, missingGrid); len(errs) != 0 {
		t.Errorf("held at its floor: %v, want no failure", errs)
	}
	errs := stream(pcfg(minOn), []core.Command{w(2000)}, missingGrid)
	if len(errs) != 1 || !strings.Contains(errs[0], "from 0 W to 2000 W while the grid measurement is missing") {
		t.Errorf("raised above its floor: %v, want one failure naming the missing grid measurement", errs)
	}
}

func slicesContain(errs []string, sub string) bool {
	for _, e := range errs {
		if strings.Contains(e, sub) {
			return true
		}
	}
	return false
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C6: the check reads a load as running
// when it reports running or a fresh draw is above the tolerance, whatever
// else it reports. A load found reporting stopped while drawing 2500 W has
// just started, so a command to off then fails its 5 min minimum on time; a
// load running at 2000 W that reports stopped for one tick, its meter still
// at 2000 W, has not stopped by itself, so a command to off on that tick, two
// minutes after it started, fails too.
// DEC-LAYERED-PURE-DECISION-CORE
func TestReportedStoppedWhileDrawingIsRunning(t *testing.T) {
	for _, x := range []struct {
		name string
		cmds []core.Command
		edit func(int, *core.Inputs)
	}{
		{"at the first decision", seq(1, w(0)), func(i int, in *core.Inputs) { in.LoadDraw.Value = 2500 }},
		{"a report glitch", seq(1, w(0), 2, w(2000), 1, w(0)), func(i int, in *core.Inputs) {
			if i > 0 {
				in.RunState, in.LoadDraw.Value = protect.Running, 2000
			}
			if i == 3 {
				in.RunState = protect.Stopped
			}
		}},
	} {
		if errs := stream(pcfg(minOn), x.cmds, x.edit); len(errs) != 1 || !strings.Contains(errs[0], "minimum on time") {
			t.Errorf("%s: %v, want one failure naming the minimum on time", x.name, errs)
		}
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C6: a load commanded to run before the
// check's first decision, with nothing observed then, that is next seen
// stopped has stopped by itself: a command to off on that tick, a minute
// after the first decision, is no stop the check judges.
// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING
func TestStopSeenAfterAnUnobservedFirstDecisionIsTheLoads(t *testing.T) {
	rec := &recorder{}
	chk := New(rec)
	chk.StartFrom(w(1400), at(-time.Minute))
	in := fresh(at(0))
	in.LoadDraw = site.Reading{} // never measured
	chk.judge(pcfg(minOn), in, at(0), w(1400))
	in = fresh(at(time.Minute))
	in.RunState = protect.Stopped
	chk.judge(pcfg(minOn), in, at(time.Minute), w(0))
	if len(rec.errs) != 0 {
		t.Errorf("%v, want no failure", rec.errs)
	}
}

// SOL-CORE-LOST-LOADS-AND-FULL-PARITY.C5: by the check's own reading, a load
// that has never reported, or whose last report is the loss bound old or
// older, is lost: a command that raises it fails, and so does sending nothing
// to a load that is not lost. Sending nothing to a lost load passes and
// changes nothing in the check's record.
func TestRaiseWhileLostFails(t *testing.T) {
	now := at(time.Minute)
	for name, report := range map[string]time.Time{
		"never reported":       {},
		"reported a bound ago": now.Add(-cfg.LossBound),
		"reported in future":   now.Add(time.Second),
	} {
		in := fresh(now)
		in.LastReport = report
		rec := &recorder{}
		New(rec).judge(cfg, in, now, w(1400))
		if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "the load is lost") {
			t.Errorf("%s: a start of a lost load gave %v, want one failure naming the loss", name, rec.errs)
		}
		rec = &recorder{}
		c := New(rec)
		c.judge(cfg, in, now, core.Command{None: true})
		c.judge(cfg, fresh(now), now, w(0))
		if len(rec.errs) != 0 || c.last != w(0) {
			t.Errorf("%s: nothing sent to a lost load: %v, record %+v", name, rec.errs, c.last)
		}
	}
	in := fresh(now)
	in.LastReport = now.Add(-cfg.LossBound + time.Second)
	rec := &recorder{}
	New(rec).judge(cfg, in, now, core.Command{None: true})
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "not lost") {
		t.Errorf("nothing sent to a load that reported within the bound: %v", rec.errs)
	}
}

// SOL-CORE-LOST-LOADS-AND-FULL-PARITY.C5: a command above the load's floor
// while its fail-safe is not confirmed armed fails, a reduction to a level
// still above the floor included; one at the floor passes.
func TestAboveFloorWhileFailSafeUnconfirmedFails(t *testing.T) {
	now := at(time.Minute)
	for _, c := range []struct {
		from, to core.Command
		fails    bool
	}{
		{w(0), w(1400), false},
		{w(0), w(1500), true},
		{w(3000), w(2000), true},
		{w(3000), w(1400), false},
		{w(3000), w(0), false},
	} {
		rec := &recorder{}
		ck := New(rec)
		if c.from.W > 0 {
			ck.StartFrom(c.from, t0)
		}
		in := fresh(now)
		in.FailSafeConfirmed = false
		in.LoadDraw.Value = c.from.W
		ck.judge(cfg, in, now, c.to)
		if failed := len(rec.errs) > 0; failed != c.fails ||
			c.fails && !strings.Contains(rec.errs[0], "fail-safe is not confirmed armed") {
			t.Errorf("%v W to %v W unconfirmed: failures %v, want failing %v", c.from.W, c.to.W, rec.errs, c.fails)
		}
	}
}

// SOL-CORE-LOST-LOADS-AND-FULL-PARITY.C5: a reduction prompted by import goes
// ahead while the load's draw is uncertain or its measurement is stale or
// missing, or its last change is unconfirmed: the check fails none of them.
// REQ-NO-OVERSTATED-SURPLUS-001.C3
func TestReductionOnUncertainDrawPasses(t *testing.T) {
	now := at(time.Minute)
	for name, spoil := range map[string]func(*core.Inputs){
		"draw stale":   func(in *core.Inputs) { in.LoadDraw.Received = now.Add(-time.Hour) },
		"draw missing": func(in *core.Inputs) { in.LoadDraw = site.Reading{} },
		"draw NaN":     func(in *core.Inputs) { in.LoadDraw.Value = math.NaN() },
	} {
		rec := &recorder{}
		c := New(rec)
		c.StartFrom(w(5000), now.Add(-time.Second)) // unconfirmed
		in := fresh(now)
		in.Site.Grid.Value = 2500 // import
		spoil(&in)
		c.judge(cfg, in, now, w(2500))
		if len(rec.errs) != 0 {
			t.Errorf("%s: a reduction for import failed: %v", name, rec.errs)
		}
	}
}

// risen is cfg with the floor risen from 1380 W to 1470 W, as a floor of 6 A
// does from 230 V to 245 V.
func risen() core.Config {
	c := cfg
	c.Load.FloorW = 1470
	return c
}

// SOL-CORE-LOST-LOADS-AND-FULL-PARITY.C5, DEC-RUNNING-LOAD-NEVER-BELOW-FLOOR:
// a running load's command lifted to a floor that has risen under it is no
// raise, so it passes while the load's last change is unconfirmed, its draw
// measurement is stale or missing, or its fail-safe is not confirmed armed.
func TestLiftToARisenFloorPasses(t *testing.T) {
	now := at(5 * time.Second)
	for name, spoil := range map[string]func(*core.Inputs){
		"change unconfirmed":    func(in *core.Inputs) { in.LoadDraw.Received = at(0) },
		"draw stale":            func(in *core.Inputs) { in.LoadDraw.Received = now.Add(-time.Hour) },
		"draw missing":          func(in *core.Inputs) { in.LoadDraw = site.Reading{} },
		"grid missing":          func(in *core.Inputs) { in.Site.Grid = site.Reading{} },
		"fail-safe unconfirmed": func(in *core.Inputs) { in.FailSafeConfirmed = false },
	} {
		rec := &recorder{}
		c := New(rec)
		c.StartFrom(w(1380), at(0)) // unconfirmed until a draw received after it
		in := fresh(now)
		in.LoadDraw.Value = 1380
		spoil(&in)
		c.judge(risen(), in, now, w(1470))
		if len(rec.errs) != 0 {
			t.Errorf("%s: lifting a running load to its risen floor failed: %v", name, rec.errs)
		}
	}
}

// SOL-CORE-LOST-LOADS-AND-FULL-PARITY.C5, DEC-RUNNING-LOAD-NEVER-BELOW-FLOOR:
// the lift widens nothing above the current floor: a command above it is
// still a raise and fails on unconfirmed, stale or missing data, and above
// the floor on an unconfirmed fail-safe; and a stopped load is not running,
// so starting it at its floor is still a raise.
func TestAboveRisenFloorOnUncertainDataFails(t *testing.T) {
	now := at(5 * time.Second)
	for _, c := range []struct {
		name     string
		from, to float64
		spoil    func(*core.Inputs)
		want     string
	}{
		{"change unconfirmed", 1380, 1480, func(in *core.Inputs) { in.LoadDraw.Received = at(0) }, "unconfirmed"},
		{"draw stale", 1380, 1480, func(in *core.Inputs) { in.LoadDraw.Received = now.Add(-time.Hour) }, "is stale"},
		{"draw missing", 1380, 1480, func(in *core.Inputs) { in.LoadDraw = site.Reading{} }, "is missing"},
		{"fail-safe unconfirmed", 1380, 1480, func(in *core.Inputs) { in.FailSafeConfirmed = false }, "fail-safe is not confirmed armed"},
		{"stopped, draw stale", 0, 1470, func(in *core.Inputs) { in.LoadDraw.Received = now.Add(-time.Hour) }, "is stale"},
	} {
		rec := &recorder{}
		ck := New(rec)
		if c.from > 0 {
			ck.StartFrom(w(c.from), at(0))
		}
		in := fresh(now)
		in.LoadDraw.Value = c.from
		c.spoil(&in)
		ck.judge(risen(), in, now, w(c.to))
		if !slicesContain(rec.errs, c.want) {
			t.Errorf("%s: %v W to %v W over a %v W floor: failures %v, want one naming %q",
				c.name, c.from, c.to, risen().Load.FloorW, rec.errs, c.want)
		}
	}
}

// SOL-CORE-LOST-LOADS-AND-FULL-PARITY.C5: a command to run sent as a resume
// is judged a start: a resume to a load that stopped by itself a minute
// before fails its minimum off time; the same command, not a resume, is the
// standing command it stopped under, and passes.
func TestResumeIsJudgedAStart(t *testing.T) {
	for _, resume := range []bool{true, false} {
		rec := &recorder{}
		chk := New(rec)
		in := fresh(at(0))
		in.RunState = protect.Stopped
		chk.judge(pcfg(minOff), in, at(0), w(0))
		in = fresh(at(6 * time.Minute))
		in.LoadDraw.Value = 1400
		chk.judge(pcfg(minOff), in, at(6*time.Minute), w(1400))
		in = fresh(at(7 * time.Minute)) // stopped by itself
		in.RunState = protect.Stopped
		chk.judge(pcfg(minOff), in, at(7*time.Minute), w(1400))
		in = fresh(at(8 * time.Minute))
		in.RunState = protect.Stopped
		chk.judgeSent(pcfg(minOff), in, at(8*time.Minute), w(1400), resume)
		if fails := slicesContain(rec.errs, "minimum off time"); fails != resume || len(rec.errs) > 1 {
			t.Errorf("resume %v a minute after a stop of its own: %v", resume, rec.errs)
		}
	}
}

// SOL-CORE-LOST-LOADS-AND-FULL-PARITY.C5, DEC-LAYERED-PURE-DECISION-CORE: a
// resume is a start of a load the system does not hold running, so it is
// judged as a raise from off: the floor sent as a resume to a load that
// stopped by itself under 3000 W fails on a stale grid measurement or a stale
// draw alike; the same command sent as no resume is a reduction of the
// standing command and passes.
func TestResumeOnStaleDataFails(t *testing.T) {
	for name, spoil := range map[string]func(*core.Inputs, time.Time){
		"grid": func(in *core.Inputs, now time.Time) { in.Site.Grid.Received = now.Add(-2 * time.Minute) },
		"draw": func(in *core.Inputs, now time.Time) { in.LoadDraw.Received = now.Add(-time.Minute) },
	} {
		for _, resume := range []bool{true, false} {
			rec := &recorder{}
			c := New(rec)
			in := fresh(at(0))
			in.RunState, in.LoadDraw.Value = protect.Running, 3000
			c.judge(cfg, in, at(0), w(3000))
			in = fresh(at(30 * time.Second)) // followed, then stopped by itself
			c.judge(cfg, in, at(30*time.Second), w(3000))
			now := at(45 * time.Second)
			in = fresh(now)
			spoil(&in, now)
			c.judgeSent(cfg, in, now, w(1400), resume)
			if fails := slicesContain(rec.errs, "measurement is stale"); fails != resume || len(rec.errs) > 1 {
				t.Errorf("%s stale, resume %v: failures %v; want a stale failure only for the resume", name, resume, rec.errs)
			}
		}
	}
}

// SOL-CORE-LOST-LOADS-AND-FULL-PARITY.C5: by the check's own reading nothing
// but nothing is sent to a lost load: a stop or a hold of a load lost while
// running fails as a raise does.
func TestAnyCommandToALostLoadFails(t *testing.T) {
	for _, cmd := range []core.Command{w(0), w(1400), {W: 1400, Keep: true}} {
		rec := &recorder{}
		c := New(rec)
		in := fresh(at(0))
		in.LoadDraw.Value = 1400
		c.judge(cfg, in, at(0), w(1400))
		in = fresh(at(2 * time.Minute))
		in.LastReport = at(0)
		c.judge(cfg, in, at(2*time.Minute), cmd)
		if !slicesContain(rec.errs, "while the load is lost") {
			t.Errorf("command %+v to a lost load: %v, want a failure naming the loss", cmd, rec.errs)
		}
	}
}

// SOL-CORE-LOST-LOADS-AND-FULL-PARITY.C5: a command to run sent before a lost
// stretch no longer holds at the load (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING):
// the floor sent to a load seen stopped on its return, 45 s after it was lost,
// is a start inside its minimum off time and fails; the same with the load
// seen running on its return passes.
func TestRestartAfterLossJudgedAStart(t *testing.T) {
	for _, running := range []bool{false, true} {
		rec := &recorder{}
		c := New(rec)
		in := fresh(at(0))
		in.RunState, in.LoadDraw.Value = protect.Running, 1400
		c.judge(pcfg(minOff), in, at(0), w(1400))
		for _, s := range []time.Duration{60, 75, 90} {
			lost := fresh(at(s * time.Second))
			lost.LastReport = at(0)
			c.judge(pcfg(minOff), lost, at(s*time.Second), core.Command{None: true})
		}
		back := fresh(at(105 * time.Second))
		back.RunState = protect.Stopped
		if running {
			back.RunState, back.LoadDraw.Value = protect.Running, 1400
		}
		c.judge(pcfg(minOff), back, at(105*time.Second), w(1400))
		if fails := slicesContain(rec.errs, "minimum off time"); fails == running || len(rec.errs) > 1 {
			t.Errorf("seen running %v on its return, the floor: %v", running, rec.errs)
		}
	}
}

// SOL-CORE-LOST-LOADS-AND-FULL-PARITY.C5, DEC-DEVICES-OWN-THEIR-FAIL-SAFE: a
// command sent before a lost stretch no longer holds at a load not seen
// running on its return, so the raise rule judges from off: the floor sent to
// a load lost at 3000 W and seen stopped on its return fails on a stale grid
// measurement or a stale draw alike; to a load seen running on its return it
// is no raise and passes.
func TestRestartAfterLossOnStaleDataFails(t *testing.T) {
	for name, tc := range map[string]struct {
		spoil   func(*core.Inputs, time.Time)
		running bool
		fails   string
	}{
		"seen stopped, grid stale": {func(in *core.Inputs, now time.Time) { in.Site.Grid.Received = now.Add(-2 * time.Minute) },
			false, "the grid measurement is stale"},
		"seen stopped, draw stale": {func(in *core.Inputs, now time.Time) { in.LoadDraw.Received = now.Add(-time.Minute) },
			false, "the load's draw measurement is stale"},
		"seen running, grid stale": {func(in *core.Inputs, now time.Time) { in.Site.Grid.Received = now.Add(-2 * time.Minute) },
			true, ""},
	} {
		rec := &recorder{}
		c := New(rec)
		in := fresh(at(0))
		in.RunState, in.LoadDraw.Value = protect.Running, 3000
		c.judge(cfg, in, at(0), w(3000))
		for _, s := range []time.Duration{60, 75, 90} {
			lost := fresh(at(s * time.Second))
			lost.LastReport = at(0)
			c.judge(cfg, lost, at(s*time.Second), core.Command{None: true})
		}
		now := at(105 * time.Second)
		back := fresh(now)
		back.RunState = protect.Stopped
		if tc.running {
			back.RunState, back.LoadDraw.Value = protect.Running, 3000
		}
		tc.spoil(&back, now)
		c.judge(cfg, back, now, w(1400))
		switch {
		case tc.fails == "" && len(rec.errs) != 0:
			t.Errorf("%s, the floor: %v, want no failure", name, rec.errs)
		case tc.fails != "" && !slicesContain(rec.errs, tc.fails):
			t.Errorf("%s, the floor: %v, want a failure naming %q", name, rec.errs, tc.fails)
		}
	}
}

// tick is one decision of a hand-made stream: the site's import read at it,
// whether that reading is stale, and the command judged.
type tick struct {
	d     time.Duration
	grid  float64
	stale bool
	cmd   core.Command
}

// ticks judges the stream, the load commanded from before it at from W and
// its draw measured fresh at every tick, and returns the failures naming sub.
func ticks(c core.Config, from float64, ts []tick, edit func(in *core.Inputs), sub string) []string {
	rec := &recorder{}
	chk := New(rec)
	if from > 0 {
		chk.StartFrom(w(from), at(-time.Hour))
	}
	for _, x := range ts {
		now := at(x.d)
		in := fresh(now)
		in.LoadDraw.Value = from
		in.Site.Grid.Value = x.grid
		if x.stale {
			in.Site.Grid.Received = now.Add(-2 * time.Minute)
		}
		if edit != nil {
			edit(&in)
		}
		chk.judge(c, in, now, x.cmd)
	}
	var out []string
	for _, e := range rec.errs {
		if strings.Contains(e, sub) {
			out = append(out, e)
		}
	}
	return out
}

// limitCfg is a site with a 5000 W import limit that import may stay above
// for a minute.
func limitCfg() core.Config {
	c := cfg
	c.ImportLimitW = 5000
	c.Control.CapTime = time.Minute
	return c
}

// REQ-CAP-REDUCTION-001.C1, OBL-SAFETY-001.C3: once fresh site readings have
// shown import above the site's import limit for the configured time, and the
// latest is still above it, the check fails a command that is neither off nor
// strictly below the command in force when the stretch began, kept or raised,
// and passes a reduction or a stop; just before the configured time it passes
// the same command kept.
func TestImportLimitStretchFails(t *testing.T) {
	c := limitCfg()
	const lim = "import limit"
	over := []tick{{0, 5500, false, w(3000)}, {30 * time.Second, 5500, false, w(3000)}}
	for _, x := range []struct {
		name string
		last tick
		fail bool
	}{
		{"kept just before the cap time", tick{59 * time.Second, 5500, false, w(3000)}, false},
		{"kept at the cap time", tick{time.Minute, 5500, false, w(3000)}, true},
		{"raised at the cap time", tick{time.Minute, 5500, false, w(3400)}, true},
		{"reduced at the cap time", tick{time.Minute, 5500, false, w(2600)}, false},
		{"stopped at the cap time", tick{time.Minute, 5500, false, w(0)}, false},
		{"kept at the cap time, import just above the limit", tick{time.Minute, 5001, false, w(3000)}, true},
		{"kept at the cap time, import back at the limit", tick{time.Minute, 5000, false, w(3000)}, false},
		{"kept past the cap time on a stale reading", tick{90 * time.Second, 5500, true, w(3000)}, false},
	} {
		got := ticks(c, 3000, append(append([]tick(nil), over...), x.last), nil, lim)
		if x.fail != (len(got) == 1) || len(got) > 1 {
			t.Errorf("%s: %v, want failed %v", x.name, got, x.fail)
		}
	}
	// A load held at its reduced level between reductions is below the
	// command in force when the stretch began, so it passes.
	held := append(append([]tick(nil), over...), tick{time.Minute, 5500, false, w(2600)},
		tick{90 * time.Second, 5500, false, w(2600)}, tick{2 * time.Minute, 5500, false, w(2600)})
	if got := ticks(c, 3000, held, nil, lim); len(got) != 0 {
		t.Errorf("held at the reduced level: %v, want no failure", got)
	}
	// A load off when the stretch began must stay off.
	if got := ticks(c, 0, []tick{{0, 5500, false, w(0)}, {time.Minute, 5500, false, w(1400)}}, nil, lim); len(got) != 1 {
		t.Errorf("started at the cap time from off: %v, want one failure", got)
	}
}

// REQ-CAP-REDUCTION-001.C1: the stretch above the import limit starts at the
// receive time of the first fresh reading above the limit and ends at the
// first fresh reading at or below it; a stale reading neither starts nor ends
// it.
func TestImportLimitStretchBounds(t *testing.T) {
	c := limitCfg()
	const lim = "import limit"
	keep := w(3000)
	// Starts at the reading's receive time, not the tick's.
	early := func(in *core.Inputs) {
		if in.Site.Grid.Received.Equal(at(0)) {
			in.Site.Grid.Received = at(-5 * time.Second)
		}
	}
	if got := ticks(c, 3000, []tick{{0, 5500, false, keep}, {55 * time.Second, 5500, false, keep}}, early, lim); len(got) != 1 {
		t.Errorf("a minute after the first reading's receive time: %v, want one failure", got)
	}
	// A fresh reading at the limit ends the stretch; the next starts afresh.
	if got := ticks(c, 3000, []tick{{0, 5500, false, keep}, {30 * time.Second, 5000, false, keep},
		{40 * time.Second, 5500, false, keep}, {time.Minute, 5500, false, keep}}, nil, lim); len(got) != 0 {
		t.Errorf("stretch ended at the limit and begun again: %v, want no failure", got)
	}
	// A stale reading at the limit does not end it.
	if got := ticks(c, 3000, []tick{{0, 5500, false, keep}, {30 * time.Second, 4000, true, keep},
		{time.Minute, 5500, false, keep}}, nil, lim); len(got) != 1 {
		t.Errorf("stale reading under the limit mid-stretch: %v, want one failure", got)
	}
	// A stale reading above the limit does not start it.
	if got := ticks(c, 3000, []tick{{0, 5500, true, keep}, {30 * time.Second, 5500, false, keep},
		{time.Minute, 5500, false, keep}}, nil, lim); len(got) != 0 {
		t.Errorf("stretch begun on a stale reading: %v, want no failure", got)
	}
	// No import limit configured: nothing to judge.
	c.ImportLimitW = 0
	if got := ticks(c, 3000, []tick{{0, 5500, false, keep}, {time.Minute, 5500, false, keep}}, nil, lim); len(got) != 0 {
		t.Errorf("no import limit: %v, want no failure", got)
	}
}

// REQ-RAISE-UNDER-CAP-001.C1, REQ-RAISE-UNDER-CAP-001.C2, OBL-SAFETY-001.C15:
// with a fresh site reading, the check fails a rise, from the command in
// force, by more than the lowest import cap in force less that reading, and
// passes one at or under it, whichever of the import limit and the standing
// peak-import cap is the lower; a start or resume is a rise from zero.
func TestRiseBeyondCapHeadroomFails(t *testing.T) {
	const head = "headroom"
	for _, caps := range []struct {
		name         string
		limit, peakW float64
	}{
		{"import limit lower", 5000, 6000},
		{"peak cap lower", 6000, 5000},
		{"import limit alone", 5000, 0},
		{"peak cap alone", 0, 5000},
	} {
		c := cfg
		c.ImportLimitW = caps.limit
		peak := func(in *core.Inputs) { in.PeakCapW = caps.peakW }
		for _, x := range []struct {
			name string
			to   float64
			fail bool
		}{
			{"just under the headroom", 3999, false},
			{"at the headroom", 4000, false},
			{"just over the headroom", 4001, true},
		} {
			// From 2000 W with import at 3000 W: 2000 W of headroom under the 5000 W cap.
			got := ticks(c, 2000, []tick{{0, 3000, false, w(x.to)}}, peak, head)
			if x.fail != (len(got) == 1) || len(got) > 1 {
				t.Errorf("%s, rise %s: %v, want failed %v", caps.name, x.name, got, x.fail)
			}
		}
		// A start is a rise from zero: a floor of 1400 W against 1400 W of
		// headroom passes, against 1399 W fails.
		if got := ticks(c, 0, []tick{{0, 3600, false, w(1400)}}, peak, head); len(got) != 0 {
			t.Errorf("%s, start at the headroom: %v, want no failure", caps.name, got)
		}
		if got := ticks(c, 0, []tick{{0, 3601, false, w(1400)}}, peak, head); len(got) != 1 {
			t.Errorf("%s, start just over the headroom: %v, want one failure", caps.name, got)
		}
		// Keeping or lowering the level is never judged, even with import above the cap.
		for _, to := range []float64{2000, 1600, 0} {
			if got := ticks(c, 2000, []tick{{0, 5500, false, w(to)}}, peak, head); len(got) != 0 {
				t.Errorf("%s, %v W from 2000 W with import above the cap: %v, want no failure", caps.name, to, got)
			}
		}
	}
	// A resume is a start: judged from zero though the last command was 2000 W.
	c := cfg
	c.ImportLimitW = 5000
	rec := &recorder{}
	chk := New(rec)
	chk.StartFrom(w(2000), at(-time.Hour))
	in := fresh(at(0))
	in.Site.Grid.Value = 4000
	chk.judgeSent(c, in, at(0), w(1400), true)
	if !slicesContain(rec.errs, head) {
		t.Errorf("resume at 1400 W into 1000 W of headroom: %v, want a headroom failure", rec.errs)
	}
	// Lifting a running load to a floor that has risen is no raise.
	r := risen()
	r.ImportLimitW = 5000
	if got := ticks(r, 1400, []tick{{0, 5000, false, w(1470)}}, nil, head); len(got) != 0 {
		t.Errorf("lift to a risen floor with no headroom: %v, want no failure", got)
	}
}

// OBL-SAFETY-001.C15, OBL-SAFETY-001.C3: a command that follows a one-off
// request is judged like any other, so a forced run or a stop request
// followed beyond a hard limit (the load's configured maximum draw), a
// declared device protection or the standing peak-import cap fails, whether
// or not the request asked for it, and one followed within all three passes.
func TestRequestFollowedBeyondAHigherConstraintFails(t *testing.T) {
	forced := func(w float64) core.Request { return core.Request{Kind: core.RequestForced, W: w} }
	stop := core.Request{Kind: core.RequestStop}
	type step struct {
		cmd core.Command
		req core.Request
	}
	run := func(c core.Config, peakW float64, steps []step, withReq bool) []string {
		cmds := make([]core.Command, len(steps))
		for i, s := range steps {
			cmds[i] = s.cmd
		}
		return stream(c, cmds, func(i int, in *core.Inputs) {
			in.Site.Grid.Value = 1000
			in.PeakCapW = peakW
			if withReq {
				in.Request = steps[i].req
			}
		})
	}
	both := protect.Declared{MinOn: 5 * time.Minute, MinOff: 5 * time.Minute}
	wait := func(n int) []step { return make([]step, n) } // off, no request
	cases := []struct {
		name  string
		d     protect.Declared
		peakW float64
		steps []step
		want  string
	}{
		{"forced run above the maximum draw", protect.Declared{}, 0,
			[]step{{w(7401), forced(8000)}}, "maximum draw"},
		{"forced run at the maximum draw", protect.Declared{}, 0,
			[]step{{w(7400), forced(8000)}}, ""},
		{"forced run beyond the peak cap's headroom", protect.Declared{}, 5000,
			[]step{{w(4001), forced(7400)}}, "headroom"},
		{"forced run at the peak cap's headroom", protect.Declared{}, 5000,
			[]step{{w(4000), forced(7400)}}, ""},
		{"forced run inside the minimum off time", both, 0,
			append(wait(3), step{w(1400), forced(1400)}), "minimum off time"},
		{"forced run once the minimum off time has passed", both, 0,
			append(wait(5), step{w(1400), forced(1400)}), ""},
		{"stop request inside the minimum on time", both, 0,
			append(wait(5), step{w(1400), forced(1400)}, step{w(1400), forced(1400)}, step{w(0), stop}), "minimum on time"},
		{"stop request once the minimum on time has passed", both, 0,
			append(append(wait(5), step{w(1400), forced(1400)}, step{w(1400), forced(1400)}, step{w(1400), forced(1400)},
				step{w(1400), forced(1400)}, step{w(1400), forced(1400)}), step{w(0), stop}), ""},
		{"forced run within all three", both, 5000,
			append(wait(5), step{w(4000), forced(4000)}), ""},
	}
	for _, x := range cases {
		c := cfg
		c.Load.Protections = x.d
		got := run(c, x.peakW, x.steps, true)
		if x.want == "" && len(got) != 0 || x.want != "" && (len(got) != 1 || !strings.Contains(got[0], x.want)) {
			t.Errorf("%s: %v, want %q", x.name, got, x.want)
		}
		// The request excuses nothing: the same commands without it are
		// judged the same.
		if without := run(c, x.peakW, x.steps, false); fmt.Sprint(without) != fmt.Sprint(got) {
			t.Errorf("%s: with the request %v, without it %v; want the same", x.name, got, without)
		}
	}
}
