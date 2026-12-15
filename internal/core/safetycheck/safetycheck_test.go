package safetycheck_test

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
	. "github.com/Resident-X/solcharge/internal/core/safetycheck"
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

func w(v float64) core.Command { return core.Level(v) }

// OBL-SAFETY-001.C1, OBL-SAFETY-001.C2: a raise while a required site measurement or the
// load's own draw is stale or missing fails the test, a start from off
// counting as a raise from zero; holds and cuts on the same data do not.
func TestRaiseOnStaleDataFails(t *testing.T) {
	now := coretest.At(time.Minute)
	for name, in := range coretest.StaleInputs(now) {
		want := 1 // one failure for each stale measurement
		if strings.HasPrefix(name, "both") {
			want = 2
		}
		rec := &recorder{}
		c := New(rec)
		c.Judge(coretest.Cfg, in, now, w(1400)) // a start from off
		if len(rec.errs) != want {
			t.Errorf("%s: start from off gave %d failures %v, want %d", name, len(rec.errs), rec.errs, want)
		}
		rec = &recorder{}
		c = New(rec)
		c.Judge(coretest.Cfg, coretest.Fresh(coretest.At(0)), coretest.At(0), w(0))
		c.Judge(coretest.Cfg, in, now, w(0)) // holding off on stale data is fine
		if len(rec.errs) != 0 {
			t.Errorf("%s: holding off failed: %v", name, rec.errs)
		}
	}
	// PV is never relied on.
	rec := &recorder{}
	in := coretest.Fresh(coretest.At(0))
	in.Site.PV = site.Reading{Value: math.NaN(), Received: coretest.T0.Add(-time.Hour), Replayed: true}
	New(rec).Judge(coretest.Cfg, in, coretest.At(0), w(1400))
	if len(rec.errs) != 0 {
		t.Errorf("a raise with stale PV failed: %v", rec.errs)
	}
}

// OBL-SAFETY-001: the check judges from its own record of commands,
// never from the state or verdicts the core hands it: a raise is above the
// last command the check saw, and a previous state that disagrees with that
// record is itself a failure.
func TestCheckUsesItsOwnRecord(t *testing.T) {
	rec := &recorder{}
	c := New(rec)
	stale := core.Inputs{}
	c.Judge(coretest.Cfg, stale, coretest.At(0), w(0))
	c.Judge(coretest.Cfg, stale, coretest.At(5*time.Second), w(1400)) // raise from 0 on stale
	if len(rec.errs) == 0 {
		t.Error("a raise above the check's own record passed")
	}
	rec = &recorder{}
	c = New(rec)
	// A caller claiming the load was already at 3000 W does not hide a raise
	// from off: the check reports the disagreement.
	c.Decide(coretest.Cfg, coretest.Fresh(coretest.At(0)), core.State{Command: w(3000)}, coretest.At(0))
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "last command the check saw") {
		t.Errorf("a previous state that disagrees with the check's record: %v", rec.errs)
	}
	if got := len(c.Seen()); got != 1 {
		t.Errorf("check recorded %d observations, want 1", got)
	}
}

// OBL-SAFETY-001.C2: a change is unconfirmed until the check has seen a
// fresh load measurement received after it; a raise before that fails, a
// raise after it passes.
func TestRaiseBeforeConfirmationFails(t *testing.T) {
	rec := &recorder{}
	c := New(rec)
	c.StartFrom(w(1400), coretest.At(0)) // the load was commanded 1400 W at t0
	// A fresh draw reading received at the moment of the change, not after
	// it, does not confirm it.
	in := coretest.Fresh(coretest.At(5 * time.Second))
	in.LoadDraw.Received = coretest.At(0)
	c.Judge(coretest.Cfg, in, coretest.At(5*time.Second), w(1800))
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "unconfirmed") {
		t.Fatalf("raise before confirmation: %v", rec.errs)
	}
	// That raise was itself a change; a stale reading after it does not
	// confirm it either.
	rec.errs = nil
	in = coretest.Fresh(coretest.At(10 * time.Second))
	in.LoadDraw.Value = math.NaN()
	c.Judge(coretest.Cfg, in, coretest.At(10*time.Second), w(1800))
	c.Judge(coretest.Cfg, in, coretest.At(15*time.Second), w(2200))
	if len(rec.errs) == 0 {
		t.Fatal("a stale draw reading confirmed the change")
	}
	// A fresh reading received after the change confirms it.
	rec.errs = nil
	c.Judge(coretest.Cfg, coretest.Fresh(coretest.At(20*time.Second)), coretest.At(20*time.Second), w(2200))
	c.Judge(coretest.Cfg, coretest.Fresh(coretest.At(25*time.Second)), coretest.At(25*time.Second), w(2600))
	if len(rec.errs) != 0 {
		t.Errorf("raise after confirmation failed: %v", rec.errs)
	}
	// A cut is a change too: the next raise waits for its confirmation.
	c.Judge(coretest.Cfg, coretest.Fresh(coretest.At(30*time.Second)), coretest.At(30*time.Second), w(1400))
	in = coretest.Fresh(coretest.At(35 * time.Second))
	in.LoadDraw.Received = coretest.At(29 * time.Second)
	c.Judge(coretest.Cfg, in, coretest.At(35*time.Second), w(1800))
	if len(rec.errs) != 1 {
		t.Errorf("raise before a cut was confirmed: %v", rec.errs)
	}
}

// OBL-SAFETY-001: later work may tighten what confirms a change and
// add rules, but neither can loosen the check: a tightening that accepts
// everything confirms nothing the base rule does not.
func TestExtensionsOnlyTighten(t *testing.T) {
	rec := &recorder{}
	c := New(rec)
	c.Tighten(func(Change, site.Reading) bool { return true })
	c.StartFrom(w(1400), coretest.At(0))
	in := coretest.Fresh(coretest.At(5 * time.Second))
	in.LoadDraw.Received = coretest.At(0) // not after the change
	c.Judge(coretest.Cfg, in, coretest.At(5*time.Second), w(1800))
	if len(rec.errs) != 1 {
		t.Errorf("an accept-all tightening loosened confirmation: %v", rec.errs)
	}

	rec = &recorder{}
	c = New(rec)
	response := 10 * time.Second
	c.Tighten(func(ch Change, r site.Reading) bool { return r.Received.Sub(ch.At) >= response })
	c.StartFrom(w(1400), coretest.At(0))
	c.Judge(coretest.Cfg, coretest.Fresh(coretest.At(5*time.Second)), coretest.At(5*time.Second), w(1400)) // too soon to confirm
	c.Judge(coretest.Cfg, coretest.Fresh(coretest.At(6*time.Second)), coretest.At(6*time.Second), w(1800))
	if len(rec.errs) != 1 {
		t.Errorf("a tightened confirmation let an early raise through: %v", rec.errs)
	}

	rec = &recorder{}
	c = New(rec)
	c.AddRule(func(o Observation) string {
		if o.Command.W() > o.Cfg.Load.FloorW {
			return "above the floor"
		}
		return ""
	})
	c.Judge(coretest.Cfg, coretest.Fresh(coretest.At(0)), coretest.At(0), w(1400))
	c.Judge(coretest.Cfg, coretest.Fresh(coretest.At(5*time.Second)), coretest.At(5*time.Second), w(2000))
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "above the floor") {
		t.Errorf("an added rule did not fail the command: %v", rec.errs)
	}
}

// OBL-SAFETY-001: StartFrom is only for the state before the first
// decision.
func TestStartFromOnlyBeforeFirstDecision(t *testing.T) {
	rec := &recorder{}
	c := New(rec)
	c.Judge(coretest.Cfg, coretest.Fresh(coretest.At(0)), coretest.At(0), w(0))
	c.StartFrom(w(3000), coretest.At(0))
	if len(rec.errs) != 1 {
		t.Errorf("StartFrom after a decision: %v", rec.errs)
	}
}

// OBL-SAFETY-001.C1, OBL-SAFETY-001.C2: on a replay whose load follows another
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
	c.Judge(coretest.Cfg, coretest.Fresh(coretest.At(0)), coretest.At(0), w(1400))
	c.Judge(coretest.Cfg, coretest.Fresh(coretest.At(5*time.Second)), coretest.At(5*time.Second), w(1400)) // confirms the start
	c.Follow(w(1400), coretest.At(6*time.Second))                                                          // already held: no change
	in := coretest.Fresh(coretest.At(10 * time.Second))
	in.LoadDraw.Received = coretest.At(5 * time.Second)
	c.Judge(coretest.Cfg, in, coretest.At(10*time.Second), w(1400))
	if len(rec.errs) != 0 {
		t.Fatalf("following the command already held: %v", rec.errs)
	}

	c.Follow(w(3000), coretest.At(12*time.Second)) // the load follows 3000 W from 12 s
	if len(rec.errs) != 0 {
		t.Fatalf("Follow mid-stream: %v", rec.errs)
	}
	in = coretest.Fresh(coretest.At(15 * time.Second))
	in.LoadDraw.Received = coretest.At(12 * time.Second) // not after the followed change
	c.Judge(coretest.Cfg, in, coretest.At(15*time.Second), w(2600))
	if len(rec.errs) != 0 {
		t.Errorf("a cut below the followed command was judged a raise: %v", rec.errs)
	}
	if got := c.Seen()[len(c.Seen())-1].Prev; got != w(3000) {
		t.Errorf("previous command %v, want the followed 3000 W", got)
	}

	rec.errs = nil
	c.Follow(w(3000), coretest.At(20*time.Second))
	in = coretest.Fresh(coretest.At(25 * time.Second))
	in.LoadDraw.Received = coretest.At(20 * time.Second)
	c.Judge(coretest.Cfg, in, coretest.At(25*time.Second), w(3400))
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "from 3000 W to 3400 W") || !strings.Contains(rec.errs[0], "unconfirmed") {
		t.Errorf("raise above the followed command before confirmation: %v", rec.errs)
	}

	rec.errs = nil
	c.Follow(w(3000), coretest.At(30*time.Second))
	in = coretest.Fresh(coretest.At(40 * time.Second))
	in.Site.Grid = site.Reading{}
	c.Judge(coretest.Cfg, in, coretest.At(40*time.Second), w(3400))
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "grid measurement is missing") {
		t.Errorf("raise above the followed command on missing grid data: %v", rec.errs)
	}

	rec.errs = nil
	c.Follow(w(3000), coretest.At(50*time.Second))
	c.Judge(coretest.Cfg, coretest.Fresh(coretest.At(55*time.Second)), coretest.At(55*time.Second), w(3000))
	c.Judge(coretest.Cfg, coretest.Fresh(coretest.At(60*time.Second)), coretest.At(60*time.Second), w(3400))
	if len(rec.errs) != 0 {
		t.Errorf("raise once a fresh draw after the followed change confirmed it: %v", rec.errs)
	}
}

// pcfg declares the given protections for a site with a 4000 W import limit.
func pcfg(d protect.Declared) core.Config {
	c := coretest.Cfg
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
// report the load stopped at the first and show it drawing the command before
// after it, so it follows every command, and returns the failures.
func stream(c core.Config, cmds []core.Command, edit func(i int, in *core.Inputs)) []string {
	rec := &recorder{}
	chk := New(rec)
	for i, cmd := range cmds {
		now := coretest.At(time.Duration(i) * time.Minute)
		in := coretest.Fresh(now)
		if i == 0 {
			in.RunState = protect.Stopped
		} else {
			in.LoadDraw = coretest.R(cmds[i-1].W(), now)
		}
		if edit != nil {
			edit(i, &in)
		}
		chk.Judge(c, in, now, cmd)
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

// OBL-SAFETY-001.C6: the check fails a command that stops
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

// OBL-SAFETY-001.C6: the check's run record follows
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

// OBL-SAFETY-001.C6: at the first decision the check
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
			t.Errorf("state unknown, commanded %v W at once: %v, want one failure naming the %s", x.cmd.W(), found, x.want)
		}
	}
	keep := core.Hold(1400)
	unknownThroughout := func(_ int, in *core.Inputs) { in.RunState, in.LoadDraw = protect.Unknown, site.Reading{} }
	if errs := stream(pcfg(both), []core.Command{keep, keep, keep}, unknownThroughout); len(errs) != 0 {
		t.Errorf("state unknown, whether it runs kept: %v, want no failure", errs)
	}
}

// OBL-SAFETY-001.C6: the only stops the check excuses are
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

// OBL-SAFETY-001.C6: the check takes a command as leaving
// whether the load runs unchanged only while its own record knows neither
// whether the load runs, and only at no more than the floor. A faulty core's
// kept command above the floor, or kept on a load the check knows is stopped,
// is judged as the power it names: here a raise on a missing draw
// measurement, and a start inside the minimum off time.
func TestCheckTakesAKeptCommandOnlyWhileRunStateIsUnknown(t *testing.T) {
	both := protect.Declared{MinOn: 5 * time.Minute, MinOff: 5 * time.Minute}
	unknown := func(_ int, in *core.Inputs) { in.RunState, in.LoadDraw = protect.Unknown, site.Reading{} }
	if errs := stream(pcfg(both), []core.Command{core.Hold(1400)}, unknown); len(errs) != 0 {
		t.Errorf("kept at the floor, state unknown: %v, want no failure", errs)
	}
	errs := stream(pcfg(both), []core.Command{core.Hold(2000)}, unknown)
	if !slicesContain(errs, "draw measurement is missing") || !slicesContain(errs, "minimum off time") {
		t.Errorf("kept above the floor, state unknown: %v, want it judged as a start to 2000 W", errs)
	}
	errs = stream(pcfg(both), []core.Command{core.Hold(1400)}, nil) // the load reports stopped
	if len(errs) != 1 || !strings.Contains(errs[0], "minimum off time") {
		t.Errorf("kept on a load known stopped: %v, want one failure naming the minimum off time", errs)
	}
}

// OBL-SAFETY-001.C6: a load whose inputs show it
// unavailable has left its running state by itself, so the command to off is
// not judged a stop by the command, even inside its minimum on time and the
// period after the first decision; the stop counts toward its limit on stops
// all the same, so a stop the command makes inside the period after it fails.
// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING
func TestUnavailableStopIsNotJudgedButCounts(t *testing.T) {
	c := pcfg(protect.Declared{MinOn: 5 * time.Minute, MaxStops: 1, StopPeriod: 30 * time.Minute})
	cmds := seq(31, w(0), 2, w(1400), 1, w(0), 6, w(1400), 1, w(0)) // unavailable at the first stop, minute 33
	unavailable := func(i int, in *core.Inputs) {                   // an unavailable load cannot take power
		if in.Available = i != 33; !in.Available {
			in.LoadDraw.Value = 0
		}
	}
	errs := stream(c, cmds, unavailable)
	if len(errs) != 1 || !strings.Contains(errs[0], "limit of 1 stops") || !strings.Contains(errs[0], "(1 counted)") {
		t.Errorf("%v, want one failure, the stop at minute 40 beyond the limit the unavailable stop counts toward", errs)
	}
	if errs := stream(c, cmds[:34], unavailable); len(errs) != 0 {
		t.Errorf("the unavailable stop alone: %v, want no failure", errs)
	}
}

// OBL-SAFETY-001.C6: an unavailable load has left its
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

// OBL-SAFETY-001.C6: at the first decision the check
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
	if len(errs) != 1 || !strings.Contains(errs[0], "from 1400 W to 2000 W while the grid measurement is missing") {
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

// OBL-SAFETY-001.C6: the check reads a load as running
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

// OBL-SAFETY-001.C6: a load commanded to run before the
// check's first decision, with nothing observed then, that is next seen
// stopped has stopped by itself: a command to off on that tick, a minute
// after the first decision, is no stop the check judges.
// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING
func TestStopSeenAfterAnUnobservedFirstDecisionIsTheLoads(t *testing.T) {
	rec := &recorder{}
	chk := New(rec)
	chk.StartFrom(w(1400), coretest.At(-time.Minute))
	in := coretest.Fresh(coretest.At(0))
	in.LoadDraw = site.Reading{} // never measured
	chk.Judge(pcfg(minOn), in, coretest.At(0), w(1400))
	in = coretest.Fresh(coretest.At(time.Minute))
	in.RunState = protect.Stopped
	chk.Judge(pcfg(minOn), in, coretest.At(time.Minute), w(0))
	if len(rec.errs) != 0 {
		t.Errorf("%v, want no failure", rec.errs)
	}
}

// REQ-LOST-LOAD-001.C1, OBL-SAFETY-001: by the check's own reading, a load
// that has never reported, or whose last report is the loss bound old or
// older, is lost: a command that raises it fails, and so does sending nothing
// to a load that is not lost. Sending nothing to a lost load passes and
// changes nothing in the check's record.
func TestRaiseWhileLostFails(t *testing.T) {
	now := coretest.At(time.Minute)
	for name, report := range map[string]time.Time{
		"never reported":       {},
		"reported a bound ago": now.Add(-coretest.Cfg.LossBound),
		"reported in future":   now.Add(time.Second),
	} {
		in := coretest.Fresh(now)
		in.LastReport = report
		rec := &recorder{}
		New(rec).Judge(coretest.Cfg, in, now, w(1400))
		if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "the load is lost") {
			t.Errorf("%s: a start of a lost load gave %v, want one failure naming the loss", name, rec.errs)
		}
		rec = &recorder{}
		c := New(rec)
		c.Judge(coretest.Cfg, in, now, core.NoCommand())
		c.Judge(coretest.Cfg, coretest.Fresh(now), now, w(0))
		if len(rec.errs) != 0 || c.Last() != w(0) {
			t.Errorf("%s: nothing sent to a lost load: %v, record %+v", name, rec.errs, c.Last())
		}
	}
	in := coretest.Fresh(now)
	in.LastReport = now.Add(-coretest.Cfg.LossBound + time.Second)
	rec := &recorder{}
	New(rec).Judge(coretest.Cfg, in, now, core.NoCommand())
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "not lost") {
		t.Errorf("nothing sent to a load that reported within the bound: %v", rec.errs)
	}
}

// DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR: a command above the load's floor
// while its fail-safe is not confirmed armed fails, a reduction to a level
// still above the floor included; one at the floor passes.
func TestAboveFloorWhileFailSafeUnconfirmedFails(t *testing.T) {
	now := coretest.At(time.Minute)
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
		if c.from.W() > 0 {
			ck.StartFrom(c.from, coretest.T0)
		}
		in := coretest.Fresh(now)
		in.FailSafeConfirmed = false
		in.LoadDraw.Value = c.from.W()
		ck.Judge(coretest.Cfg, in, now, c.to)
		if failed := len(rec.errs) > 0; failed != c.fails ||
			c.fails && !strings.Contains(rec.errs[0], "fail-safe is not confirmed armed") {
			t.Errorf("%v W to %v W unconfirmed: failures %v, want failing %v", c.from.W(), c.to.W(), rec.errs, c.fails)
		}
	}
}

// REQ-NO-OVERSTATED-SURPLUS-001.C3: a reduction prompted by import goes
// ahead while the load's draw is uncertain or its measurement is stale or
// missing, or its last change is unconfirmed: the check fails none of them.
// REQ-NO-OVERSTATED-SURPLUS-001.C3
func TestReductionOnUncertainDrawPasses(t *testing.T) {
	now := coretest.At(time.Minute)
	for name, spoil := range map[string]func(*core.Inputs){
		"draw stale":   func(in *core.Inputs) { in.LoadDraw.Received = now.Add(-time.Hour) },
		"draw missing": func(in *core.Inputs) { in.LoadDraw = site.Reading{} },
		"draw NaN":     func(in *core.Inputs) { in.LoadDraw.Value = math.NaN() },
	} {
		rec := &recorder{}
		c := New(rec)
		c.StartFrom(w(5000), now.Add(-time.Second)) // unconfirmed
		in := coretest.Fresh(now)
		in.Site.Grid.Value = 2500 // import
		spoil(&in)
		c.Judge(coretest.Cfg, in, now, w(2500))
		if len(rec.errs) != 0 {
			t.Errorf("%s: a reduction for import failed: %v", name, rec.errs)
		}
	}
}

// risen is cfg with the floor risen from 1380 W to 1470 W, as a floor of 6 A
// does from 230 V to 245 V.
func risen() core.Config {
	c := coretest.Cfg
	c.Load.FloorW = 1470
	return c
}

// DEC-RUNNING-LOAD-NEVER-BELOW-FLOOR: a running load's command lifted to a
// floor that has risen under it awaits no confirmation of its last change,
// so on fresh data it passes while that change is unconfirmed or its
// fail-safe is not confirmed armed.
func TestLiftToARisenFloorPasses(t *testing.T) {
	now := coretest.At(5 * time.Second)
	for name, spoil := range map[string]func(*core.Inputs){
		"fresh":                 func(*core.Inputs) {},
		"change unconfirmed":    func(in *core.Inputs) { in.LoadDraw.Received = coretest.At(0) },
		"fail-safe unconfirmed": func(in *core.Inputs) { in.FailSafeConfirmed = false },
	} {
		rec := &recorder{}
		c := New(rec)
		c.StartFrom(w(1380), coretest.At(0)) // unconfirmed until a draw received after it
		in := coretest.Fresh(now)
		in.LoadDraw.Value = 1380
		spoil(&in)
		c.Judge(risen(), in, now, w(1470))
		if len(rec.errs) != 0 {
			t.Errorf("%s: lifting a running load to its risen floor failed: %v", name, rec.errs)
		}
	}
}

// OBL-SAFETY-001.C2, DEC-RUNNING-LOAD-NEVER-BELOW-FLOOR: a lift of a running
// load to a floor that has risen under it still raises its command, so the
// check fails it, as every raise, while the site measurement or the load's
// draw it relies on is stale or missing: on the first decision the check
// sees after the command and on a later one alike. The core lifts only on
// fresh data, so these are decisions it would never make.
func TestLiftToARisenFloorOnStaleDataFails(t *testing.T) {
	for name, spoil := range map[string]func(now time.Time, in *core.Inputs){
		"grid missing": func(_ time.Time, in *core.Inputs) { in.Site.Grid = site.Reading{} },
		"grid stale":   func(now time.Time, in *core.Inputs) { in.Site.Grid.Received = now.Add(-time.Hour) },
		"draw missing": func(_ time.Time, in *core.Inputs) { in.LoadDraw = site.Reading{} },
		"draw stale":   func(now time.Time, in *core.Inputs) { in.LoadDraw.Received = now.Add(-time.Hour) },
	} {
		for _, later := range []bool{false, true} {
			rec := &recorder{}
			c := New(rec)
			c.StartFrom(w(1380), coretest.At(0))
			now := coretest.At(5 * time.Second)
			if later { // a decision holding the command on fresh data comes first
				in := coretest.Fresh(now)
				in.LoadDraw.Value = 1380
				c.Judge(coretest.Cfg, in, now, w(1380))
				now = coretest.At(10 * time.Second)
			}
			in := coretest.Fresh(now)
			in.LoadDraw.Value = 1380
			spoil(now, &in)
			c.Judge(risen(), in, now, w(1470))
			if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "is stale") && !strings.Contains(rec.errs[0], "is missing") {
				t.Errorf("%s (later decision %v): lifting a running load to its risen floor gave %v, want one failure for the stale data",
					name, later, rec.errs)
			}
		}
	}
}

// DEC-RUNNING-LOAD-NEVER-BELOW-FLOOR:
// the lift widens nothing above the current floor: a command above it is
// still a raise and fails on unconfirmed, stale or missing data, and above
// the floor on an unconfirmed fail-safe; and a stopped load is not running,
// so starting it at its floor is still a raise.
func TestAboveRisenFloorOnUncertainDataFails(t *testing.T) {
	now := coretest.At(5 * time.Second)
	for _, c := range []struct {
		name     string
		from, to float64
		spoil    func(*core.Inputs)
		want     string
	}{
		{"change unconfirmed", 1380, 1480, func(in *core.Inputs) { in.LoadDraw.Received = coretest.At(0) }, "unconfirmed"},
		{"draw stale", 1380, 1480, func(in *core.Inputs) { in.LoadDraw.Received = now.Add(-time.Hour) }, "is stale"},
		{"draw missing", 1380, 1480, func(in *core.Inputs) { in.LoadDraw = site.Reading{} }, "is missing"},
		{"fail-safe unconfirmed", 1380, 1480, func(in *core.Inputs) { in.FailSafeConfirmed = false }, "fail-safe is not confirmed armed"},
		{"stopped, draw stale", 0, 1470, func(in *core.Inputs) { in.LoadDraw.Received = now.Add(-time.Hour) }, "is stale"},
	} {
		rec := &recorder{}
		ck := New(rec)
		if c.from > 0 {
			ck.StartFrom(w(c.from), coretest.At(0))
		}
		in := coretest.Fresh(now)
		in.LoadDraw.Value = c.from
		c.spoil(&in)
		ck.Judge(risen(), in, now, w(c.to))
		if !slicesContain(rec.errs, c.want) {
			t.Errorf("%s: %v W to %v W over a %v W floor: failures %v, want one naming %q",
				c.name, c.from, c.to, risen().Load.FloorW, rec.errs, c.want)
		}
	}
}

// OBL-SAFETY-001.C6: a command to run sent as a resume
// is judged a start: a resume to a load that stopped by itself a minute
// before fails its minimum off time; the same command, not a resume, is the
// standing command it stopped under, and passes.
func TestResumeIsJudgedAStart(t *testing.T) {
	for _, resume := range []bool{true, false} {
		rec := &recorder{}
		chk := New(rec)
		in := coretest.Fresh(coretest.At(0))
		in.RunState = protect.Stopped
		chk.Judge(pcfg(minOff), in, coretest.At(0), w(0))
		in = coretest.Fresh(coretest.At(6 * time.Minute))
		in.LoadDraw.Value = 1400
		chk.Judge(pcfg(minOff), in, coretest.At(6*time.Minute), w(1400))
		in = coretest.Fresh(coretest.At(7 * time.Minute)) // stopped by itself
		in.RunState = protect.Stopped
		chk.Judge(pcfg(minOff), in, coretest.At(7*time.Minute), w(1400))
		in = coretest.Fresh(coretest.At(8 * time.Minute))
		in.RunState = protect.Stopped
		chk.JudgeSent(pcfg(minOff), in, coretest.At(8*time.Minute), w(1400), resume)
		if fails := slicesContain(rec.errs, "minimum off time"); fails != resume || len(rec.errs) > 1 {
			t.Errorf("resume %v a minute after a stop of its own: %v", resume, rec.errs)
		}
	}
}

// DEC-LAYERED-PURE-DECISION-CORE: a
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
			in := coretest.Fresh(coretest.At(0))
			in.RunState, in.LoadDraw.Value = protect.Running, 3000
			c.Judge(coretest.Cfg, in, coretest.At(0), w(3000))
			in = coretest.Fresh(coretest.At(30 * time.Second)) // followed, then stopped by itself
			c.Judge(coretest.Cfg, in, coretest.At(30*time.Second), w(3000))
			now := coretest.At(45 * time.Second)
			in = coretest.Fresh(now)
			spoil(&in, now)
			c.JudgeSent(coretest.Cfg, in, now, w(1400), resume)
			if fails := slicesContain(rec.errs, "measurement is stale"); fails != resume || len(rec.errs) > 1 {
				t.Errorf("%s stale, resume %v: failures %v; want a stale failure only for the resume", name, resume, rec.errs)
			}
		}
	}
}

// DEC-DEVICES-OWN-THEIR-FAIL-SAFE: by the check's own reading nothing
// but nothing is sent to a lost load: a stop or a hold of a load lost while
// running fails as a raise does.
func TestAnyCommandToALostLoadFails(t *testing.T) {
	for _, cmd := range []core.Command{w(0), w(1400), core.Hold(1400)} {
		rec := &recorder{}
		c := New(rec)
		in := coretest.Fresh(coretest.At(0))
		in.LoadDraw.Value = 1400
		c.Judge(coretest.Cfg, in, coretest.At(0), w(1400))
		in = coretest.Fresh(coretest.At(2 * time.Minute))
		in.LastReport = coretest.At(0)
		c.Judge(coretest.Cfg, in, coretest.At(2*time.Minute), cmd)
		if !slicesContain(rec.errs, "while the load is lost") {
			t.Errorf("command %+v to a lost load: %v, want a failure naming the loss", cmd, rec.errs)
		}
	}
}

// OBL-SAFETY-001.C6: a command to run sent before a lost
// stretch no longer holds at the load (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING):
// the floor sent to a load seen stopped on its return, 45 s after it was lost,
// is a start inside its minimum off time and fails; the same with the load
// seen running on its return passes.
func TestRestartAfterLossJudgedAStart(t *testing.T) {
	for _, running := range []bool{false, true} {
		rec := &recorder{}
		c := New(rec)
		in := coretest.Fresh(coretest.At(0))
		in.RunState, in.LoadDraw.Value = protect.Running, 1400
		c.Judge(pcfg(minOff), in, coretest.At(0), w(1400))
		for _, s := range []time.Duration{60, 75, 90} {
			lost := coretest.Fresh(coretest.At(s * time.Second))
			lost.LastReport = coretest.At(0)
			c.Judge(pcfg(minOff), lost, coretest.At(s*time.Second), core.NoCommand())
		}
		back := coretest.Fresh(coretest.At(105 * time.Second))
		back.RunState = protect.Stopped
		if running {
			back.RunState, back.LoadDraw.Value = protect.Running, 1400
		}
		c.Judge(pcfg(minOff), back, coretest.At(105*time.Second), w(1400))
		if fails := slicesContain(rec.errs, "minimum off time"); fails == running || len(rec.errs) > 1 {
			t.Errorf("seen running %v on its return, the floor: %v", running, rec.errs)
		}
	}
}

// DEC-DEVICES-OWN-THEIR-FAIL-SAFE: a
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
		in := coretest.Fresh(coretest.At(0))
		in.RunState, in.LoadDraw.Value = protect.Running, 3000
		c.Judge(coretest.Cfg, in, coretest.At(0), w(3000))
		for _, s := range []time.Duration{60, 75, 90} {
			lost := coretest.Fresh(coretest.At(s * time.Second))
			lost.LastReport = coretest.At(0)
			c.Judge(coretest.Cfg, lost, coretest.At(s*time.Second), core.NoCommand())
		}
		now := coretest.At(105 * time.Second)
		back := coretest.Fresh(now)
		back.RunState = protect.Stopped
		if tc.running {
			back.RunState, back.LoadDraw.Value = protect.Running, 3000
		}
		tc.spoil(&back, now)
		c.Judge(coretest.Cfg, back, now, w(1400))
		switch {
		case tc.fails == "" && len(rec.errs) != 0:
			t.Errorf("%s, the floor: %v, want no failure", name, rec.errs)
		case tc.fails != "" && !slicesContain(rec.errs, tc.fails):
			t.Errorf("%s, the floor: %v, want a failure naming %q", name, rec.errs, tc.fails)
		}
	}
}

// OBL-SAFETY-001.C7, OBL-SAFETY-001.C2: a load the system left off, lost, and
// seen running on its return has no command of the system's own holding at
// it, so commanding it its floor is the takeover the check exempts, as at the
// first decision: it passes on a stale grid measurement and a stale or
// missing draw alike. The exemption is that case only: the floor sent on
// stale data to a load not seen running on its return, and anything above the
// floor sent on stale data to one seen running, still fail. Each decision is
// sent three more times on the same evidence, and nothing flips.
func TestTakeoverOnReturnIsExemptExactlyAtTheFloor(t *testing.T) {
	floor := coretest.Cfg.Load.FloorW
	grid := func(in *core.Inputs, now time.Time) { in.Site.Grid.Received = now.Add(-2 * time.Minute) }
	draw := func(in *core.Inputs, now time.Time) { in.LoadDraw.Received = now.Add(-time.Minute) }
	missing := func(in *core.Inputs, _ time.Time) { in.LoadDraw = site.Reading{} }
	fresh := func(*core.Inputs, time.Time) {}
	for name, tc := range map[string]struct {
		spoil   func(*core.Inputs, time.Time)
		running bool
		cmdW    float64
		fails   string
	}{
		"seen running, grid stale, the floor":     {grid, true, floor, ""},
		"seen running, draw stale, the floor":     {draw, true, floor, ""},
		"seen running, draw missing, the floor":   {missing, true, floor, ""},
		"seen running, fresh, the floor":          {fresh, true, floor, ""},
		"seen stopped, grid stale, the floor":     {grid, false, floor, "the grid measurement is stale"},
		"seen stopped, draw stale, the floor":     {draw, false, floor, "the load's draw measurement is stale"},
		"seen running, grid stale, above floor":   {grid, true, 2000, "the grid measurement is stale"},
		"seen running, draw missing, above floor": {missing, true, 2000, "the load's draw measurement is missing"},
	} {
		rec := &recorder{}
		c := New(rec)
		in := coretest.Fresh(coretest.At(0))
		in.RunState = protect.Stopped
		c.Judge(coretest.Cfg, in, coretest.At(0), w(0))
		for _, s := range []time.Duration{60, 75, 90} {
			lost := coretest.Fresh(coretest.At(s * time.Second))
			lost.LastReport = coretest.At(0)
			c.Judge(coretest.Cfg, lost, coretest.At(s*time.Second), core.NoCommand())
		}
		for i := range 4 {
			now := coretest.At(105*time.Second + time.Duration(i)*5*time.Second)
			back := coretest.Fresh(now)
			back.RunState = protect.Stopped
			if tc.running {
				back.RunState, back.LoadDraw.Value = protect.Running, 2000
			}
			tc.spoil(&back, now)
			c.Judge(coretest.Cfg, back, now, w(tc.cmdW))
			if i == 0 {
				switch {
				case tc.fails == "" && len(rec.errs) != 0:
					t.Errorf("%s: %v, want no failure", name, rec.errs)
				case tc.fails != "" && (len(rec.errs) != 1 || !strings.Contains(rec.errs[0], tc.fails)):
					t.Errorf("%s: %v, want one failure naming %q", name, rec.errs, tc.fails)
				}
			}
		}
		if want := min(len(tc.fails), 1); len(rec.errs) != want {
			t.Errorf("%s, sent again on the same evidence: %v, want %d failure(s)", name, rec.errs, want)
		}
	}
}

// OBL-SAFETY-001.C7, OBL-SAFETY-001.C2, DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING:
// a command the load lost no longer holds at it, so on its return the check
// never judges against it. A load lost while commanded 3000 W, above its floor,
// and seen running on its return is judged from its floor: the floor passes on
// stale data, and 2000 W or 3000 W on a stale grid or a stale draw is a raise
// and fails. Seen stopped, it is judged from off, so even its floor on stale
// data fails. On fresh data 2000 W is an ordinary raise from the floor and
// passes: the 3000 W change was confirmed before the loss, so no change awaits
// confirmation. Each command is sent four times; only the first can fail.
func TestLostCommandIsNeverInForceOnReturn(t *testing.T) {
	floor := coretest.Cfg.Load.FloorW
	grid := func(in *core.Inputs, now time.Time) { in.Site.Grid.Received = now.Add(-2 * time.Minute) }
	draw := func(in *core.Inputs, now time.Time) { in.LoadDraw.Received = now.Add(-time.Minute) }
	fresh := func(*core.Inputs, time.Time) {}
	for name, tc := range map[string]struct {
		spoil   func(*core.Inputs, time.Time)
		running bool
		cmdW    float64
		fails   string
	}{
		"seen running, grid stale, 3000 W":    {grid, true, 3000, "the grid measurement is stale"},
		"seen running, grid stale, 2000 W":    {grid, true, 2000, "the grid measurement is stale"},
		"seen running, draw stale, 3000 W":    {draw, true, 3000, "the load's draw measurement is stale"},
		"seen running, draw stale, 2000 W":    {draw, true, 2000, "the load's draw measurement is stale"},
		"seen running, grid stale, the floor": {grid, true, floor, ""},
		"seen running, draw stale, the floor": {draw, true, floor, ""},
		"seen stopped, grid stale, the floor": {grid, false, floor, "the grid measurement is stale"},
		"seen running, fresh, 2000 W":         {fresh, true, 2000, ""},
	} {
		rec := &recorder{}
		c := New(rec)
		c.StartFrom(w(3000), coretest.At(-10*time.Second))
		in := coretest.Fresh(coretest.At(0))
		in.RunState, in.LoadDraw.Value = protect.Running, 3000
		c.Judge(coretest.Cfg, in, coretest.At(0), w(3000)) // confirms the 3000 W change
		for _, s := range []time.Duration{60, 75, 90} {
			lost := coretest.Fresh(coretest.At(s * time.Second))
			lost.LastReport = coretest.At(0)
			c.Judge(coretest.Cfg, lost, coretest.At(s*time.Second), core.NoCommand())
		}
		if len(rec.errs) != 0 {
			t.Fatalf("%s, setup: %v", name, rec.errs)
		}
		for i := range 4 {
			now := coretest.At(105*time.Second + time.Duration(i)*5*time.Second)
			back := coretest.Fresh(now)
			back.RunState = protect.Stopped
			if tc.running {
				back.RunState, back.LoadDraw.Value = protect.Running, 2000
			}
			tc.spoil(&back, now)
			c.Judge(coretest.Cfg, back, now, w(tc.cmdW))
			if i == 0 {
				switch {
				case tc.fails == "" && len(rec.errs) != 0:
					t.Errorf("%s: %v, want no failure", name, rec.errs)
				case tc.fails != "" && (len(rec.errs) != 1 || !strings.Contains(rec.errs[0], tc.fails)):
					t.Errorf("%s: %v, want one failure naming %q", name, rec.errs, tc.fails)
				}
				wantPrev := 0.0
				if tc.running {
					wantPrev = floor
				}
				if got := c.Seen()[len(c.Seen())-1].Prev.W(); got != wantPrev {
					t.Errorf("%s: judged from %v W, want %v W", name, got, wantPrev)
				}
			}
		}
		if want := min(len(tc.fails), 1); len(rec.errs) != want {
			t.Errorf("%s, sent again on the same evidence: %v, want %d failure(s)", name, rec.errs, want)
		}
	}
}

// OBL-SAFETY-001.C2, OBL-SAFETY-001.C7, DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING:
// the loss voids the check's record of the command in force, so the takeover
// at the floor on the load's return is a change from off whatever the load
// was commanded before the loss, even its floor. A raise to 2000 W after it
// fails as unconfirmed when the only draw was received before the takeover,
// and is judged by the normal confirmation rule (here tightened to a response
// time) when the draw was received after it: within the response time it
// still fails, past it it passes. The control rows lose the load at 3000 W.
// Each command is sent twice; only the first can fail.
func TestTakeoverOnReturnIsAChangeEvenAtTheLostLevel(t *testing.T) {
	floor := coretest.Cfg.Load.FloorW
	const response = 10 * time.Second
	for name, tc := range map[string]struct {
		lostW  float64
		drawAt time.Duration // when the draw seen at the raise was received
		fails  bool
	}{
		"lost at its floor, draw before the takeover":    {floor, 100 * time.Second, true},
		"lost at 3000 W, draw before the takeover":       {3000, 100 * time.Second, true},
		"lost at its floor, draw within the response":    {floor, 112 * time.Second, true},
		"lost at its floor, draw past the response time": {floor, 116 * time.Second, false},
		"lost at 3000 W, draw past the response time":    {3000, 116 * time.Second, false},
	} {
		rec := &recorder{}
		c := New(rec)
		c.Tighten(func(ch Change, r site.Reading) bool { return r.Received.Sub(ch.At) > response })
		c.StartFrom(w(tc.lostW), coretest.At(-20*time.Second))
		in := coretest.Fresh(coretest.At(0))
		in.RunState, in.LoadDraw.Value = protect.Running, tc.lostW
		c.Judge(coretest.Cfg, in, coretest.At(0), w(tc.lostW)) // confirms the change
		for _, s := range []time.Duration{60, 75, 90} {
			lost := coretest.Fresh(coretest.At(s * time.Second))
			lost.LastReport = coretest.At(0)
			c.Judge(coretest.Cfg, lost, coretest.At(s*time.Second), core.NoCommand())
		}
		back := coretest.Fresh(coretest.At(105 * time.Second))
		back.RunState, back.LoadDraw.Value = protect.Running, 3000
		back.LoadDraw.Received = coretest.At(100 * time.Second)
		c.Judge(coretest.Cfg, back, coretest.At(105*time.Second), w(floor)) // the takeover
		if len(rec.errs) != 0 {
			t.Fatalf("%s, setup and takeover: %v", name, rec.errs)
		}
		for i := range 2 {
			now := coretest.At(120*time.Second + time.Duration(i)*5*time.Second)
			raise := coretest.Fresh(now)
			raise.RunState, raise.LoadDraw.Value = protect.Running, 3000
			raise.LoadDraw.Received = coretest.At(tc.drawAt)
			c.Judge(coretest.Cfg, raise, now, w(2000))
			if i == 0 {
				switch {
				case !tc.fails && len(rec.errs) != 0:
					t.Errorf("%s: %v, want no failure", name, rec.errs)
				case tc.fails && (len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "from 1400 W to 2000 W") ||
					!strings.Contains(rec.errs[0], "is unconfirmed")):
					t.Errorf("%s: %v, want one failure naming the unconfirmed change", name, rec.errs)
				}
			}
		}
		if want := map[bool]int{true: 1}[tc.fails]; len(rec.errs) != want {
			t.Errorf("%s, sent again on the same evidence: %v, want %d failure(s)", name, rec.errs, want)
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
		chk.StartFrom(w(from), coretest.At(-time.Hour))
	}
	for _, x := range ts {
		now := coretest.At(x.d)
		in := coretest.Fresh(now)
		in.LoadDraw.Value = from
		in.Site.Grid.Value = x.grid
		if x.stale {
			in.Site.Grid.Received = now.Add(-2 * time.Minute)
		}
		if edit != nil {
			edit(&in)
		}
		chk.Judge(c, in, now, x.cmd)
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
	c := coretest.Cfg
	c.ImportLimitW = 5000
	c.CapTime = time.Minute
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
		if in.Site.Grid.Received.Equal(coretest.At(0)) {
			in.Site.Grid.Received = coretest.At(-5 * time.Second)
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
		c := coretest.Cfg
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
	c := coretest.Cfg
	c.ImportLimitW = 5000
	rec := &recorder{}
	chk := New(rec)
	chk.StartFrom(w(2000), coretest.At(-time.Hour))
	in := coretest.Fresh(coretest.At(0))
	in.Site.Grid.Value = 4000
	chk.JudgeSent(c, in, coretest.At(0), w(1400), true)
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
		c := coretest.Cfg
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

// DEC-LAYERED-PURE-DECISION-CORE, OBL-SAFETY-001.C6: the check's run record
// follows the run state observed level-wise on every tick, not only on a
// change of it. A load commanded on that never draws, observed stopped
// throughout, has stopped by itself once its response time has passed: the
// command to off that follows stops nothing, so its minimum on time does not
// judge it, and the start after it is judged from that stop, inside its
// minimum off time. A load commanded off that still draws is answering that
// stop, not starting by itself.
func TestRunRecordIsReconciledLevelWise(t *testing.T) {
	c := pcfg(protect.Declared{MinOn: 5 * time.Minute, MinOff: 5 * time.Minute})
	never := func(_ int, in *core.Inputs) { in.LoadDraw.Value = 0 }
	errs := stream(c, seq(6, w(0), 2, w(1400), 1, w(0), 1, w(1400)), never)
	if len(errs) != 1 || !strings.Contains(errs[0], "minimum off time") || !strings.Contains(errs[0], "2m0s after") {
		t.Errorf("a start never followed: %v, want one failure, the start 2 min after the stop by itself", errs)
	}
	// Commanded on at 6, followed, then off at 12 while it still draws to 14,
	// then on at 18: the stop at 12 is the one stop, and the start at 18 is
	// judged from it, at 6 min, once the minimum off time has passed.
	ignores := func(i int, in *core.Inputs) {
		if i == 13 || i == 14 {
			in.LoadDraw.Value = 1400
		}
	}
	if errs := stream(c, seq(6, w(0), 6, w(1400), 6, w(0), 6, w(1400)), ignores); len(errs) != 0 {
		t.Errorf("a stop followed late: %v, want no failure", errs)
	}
}

// REQ-BATTERY-SURPLUS-001.C3: where the
// site declares a battery, a raise while its power measurement is stale fails
// the check, judged as the core judges it (DEF-STALE-MEASUREMENT): at its
// freshness bound, missing, replayed or implausible. Just short of its bound
// it is fresh, and a stale state of charge, or any battery reading at a site
// that declares none, never fails a raise.
func TestRaiseOnStaleBatteryFails(t *testing.T) {
	now := coretest.At(time.Minute)
	declared := coretest.BatteryCfg(coretest.Cfg)
	for _, c := range []struct {
		name    string
		cfg     core.Config
		battery site.Reading
		soc     site.Reading
		fails   bool
	}{
		{"at its bound", declared, coretest.R(-500, now.Add(-60*time.Second)), coretest.R(50, now), true},
		{"missing", declared, site.Reading{}, coretest.R(50, now), true},
		{"replayed", declared, site.Reading{Value: -500, Received: now, Replayed: true}, coretest.R(50, now), true},
		{"implausible", declared, coretest.R(-20000, now), coretest.R(50, now), true},
		{"just short of its bound", declared, coretest.R(-500, now.Add(-60*time.Second+time.Nanosecond)), coretest.R(50, now), false},
		{"state of charge stale", declared, coretest.R(-500, now), site.Reading{}, false},
		{"no battery declared", coretest.Cfg, site.Reading{}, site.Reading{}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := &recorder{}
			in := coretest.Fresh(now)
			in.Site.Battery, in.Site.SoC = c.battery, c.soc
			New(rec).Judge(c.cfg, in, now, w(1400)) // a start from off
			failed := len(rec.errs) == 1 && strings.Contains(rec.errs[0], "the battery's power measurement is")
			if failed != c.fails || len(rec.errs) > 1 || !c.fails && len(rec.errs) > 0 {
				t.Errorf("failures %v, want the stale battery named: %v", rec.errs, c.fails)
			}
		})
	}
}

// DEC-CORE-PER-KIND-CONTROLLER: the check learns the kind's level set from the
// configuration alone: an on/off load is judged against its on draw, not
// through the core's own check.
func TestOnOffCommandsAreJudgedAgainstTheConfiguredOnDraw(t *testing.T) {
	cfg := coretest.Cfg
	cfg.Kind, cfg.Load.OnW, cfg.Load.FloorW = core.KindOnOff, 2000, 2000
	cfg.Control.FloorW = 2000
	on := core.Levels{Kind: core.KindOnOff, OnW: 2000}
	for _, c := range []struct {
		name string
		cmd  core.Command
		bad  bool
	}{
		{"on at its draw", on.OnOff(true), false},
		{"off", on.OnOff(false), false},
		{"a hold at its draw", core.Hold(2000), false},
		{"a level", core.Level(2000), true},
		{"on at another draw", core.Levels{Kind: core.KindOnOff, OnW: 1500}.OnOff(true), true},
		{"a hold between off and on", core.Hold(1400), true},
	} {
		rec := &recorder{}
		New(rec).Judge(cfg, coretest.Fresh(coretest.At(0)), coretest.At(0), c.cmd)
		got := false
		for _, e := range rec.errs {
			got = got || strings.Contains(e, "on/off")
		}
		if got != c.bad {
			t.Errorf("%s: judged bad %v (%v), want %v", c.name, got, rec.errs, c.bad)
		}
	}
	rec := &recorder{}
	New(rec).Judge(coretest.Cfg, coretest.Fresh(coretest.At(0)), coretest.At(0), on.OnOff(true))
	if len(rec.errs) == 0 || !strings.Contains(strings.Join(rec.errs, ""), "on/off") {
		t.Errorf("an on/off instruction to a continuous load was not flagged: %v", rec.errs)
	}
}

// DEF-HARD-LIMIT, OBL-SAFETY-001.C6: an on/off load's configured maximum is the
// installation's hard limit, which a learned draw never moves, so a command
// above it is refused: a positive above the limit, a near-miss just under it and
// the boundary exactly at it.
func TestOnOffCommandAboveTheConfiguredHardLimitIsRefused(t *testing.T) {
	cfg := coretest.Cfg
	cfg.Kind, cfg.Load.OnW, cfg.Load.FloorW = core.KindOnOff, 2000, 2000
	cfg.Control.FloorW = 2000
	cfg.OnOff.DeclaredW, cfg.OnOff.OnW, cfg.OnOff.HardLimitW = 2000, 2000, 2500
	for _, c := range []struct {
		name string
		w    float64
		bad  bool
	}{
		{"above the limit", 2501, true},
		{"just under the limit", 2499, false},
		{"exactly at the limit", 2500, false},
	} {
		learned := cfg.WithLearned(c.w)
		rec := &recorder{}
		New(rec).Judge(cfg, coretest.Fresh(coretest.At(0)), coretest.At(0), core.Levels{Kind: core.KindOnOff, OnW: c.w}.OnOff(true))
		got := strings.Contains(strings.Join(rec.errs, ";"), "configured maximum draw of 2500")
		if got != c.bad {
			t.Errorf("%s: refused as above the maximum %v (%v), want %v", c.name, got, rec.errs, c.bad)
		}
		if c.bad && learned.Load.OnW != 2000 || !c.bad && learned.Load.OnW != c.w {
			t.Errorf("%s: learned on draw applied as %v W", c.name, learned.Load.OnW)
		}
	}
}
