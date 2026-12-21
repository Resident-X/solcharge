package load_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
)

// restartRig drives the gate and the decision core side by side over one
// protected charger (minimum on time 10 minutes, minimum off time 5) whose
// report a test sets at each tick, writing what the gate passed back into the
// core's state as the command in force.
type restartRig struct {
	t *testing.T
	// satisfied is whether the load reports itself satisfied in a repeat.
	satisfied bool
	inst      *config.Installation
	m         *loadtest.Memory
	f         load.Paths
	state     core.State
	check     *safetycheck.Check
}

func newRestartRig(t *testing.T) *restartRig {
	inst := installation(t, "protected-charger", "40", "5000")
	m := loadtest.New(report(0, t0))
	check := safetycheck.New(t)
	check.Gated()
	return &restartRig{t: t, inst: inst, m: m, f: gate(t, inst, m), check: check}
}

// tick sets the load's report to r at d after t0, then passes w by the path
// with the site's reading fresh or stale, and steps the core on the same
// report with a forced run at w. It returns what passed and the core's
// decision and next state.
func (g *restartRig) tick(d time.Duration, r load.Report, by caller, w float64, siteFresh bool,
	passes load.Passes) (load.Passed, core.Decision, core.State) {
	g.t.Helper()
	now := t0.Add(d)
	g.m.Set(func(x *load.Report) { *x = r })
	gr := site.Reading{Value: -4000, Received: now}
	if !siteFresh {
		gr.Received = now.Add(-time.Hour)
	}
	cmd := level(w)
	if w < 0 {
		cmd = load.Command{Kind: load.None}
	}
	p := passOne(g.t, g.f, g.m, by, cmd, measured{Grid: gr}, passes, now)
	cfg := g.inst.CoreConfig(0, r.Voltage, now)
	cin := r.Inputs(gr, 0)
	cin.Request = core.Request{Kind: core.RequestForced, W: max(w, 0)}
	cd, next := g.check.Decide(cfg, cin, g.state, now)
	g.check.Passed(cfg, cin, now, p.Command().Core(cfg.Levels()), false)
	g.state = core.Received(cfg, cin, g.state, now, p.Command().Core(cfg.Levels()))
	return p, cd, next
}

// at is a load drawing w at d after t0, reporting run.
func at(d time.Duration, w float64, run protect.Found) load.Report {
	r := report(w, t0.Add(d))
	r.RunState = run
	return r
}

// DEC-LAYERED-PURE-DECISION-CORE, DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE,
// OBL-SAFETY-001.C6, REQ-RAISE-UNDER-CAP-001.C3,
// REQ-PROTECTION-STATE-UNKNOWN-001.C1, .C3: a load runs, for the gate as for
// the core, only while the one protection record holds it running. A restart
// after a lost link it returns from stopped,
// and on a return of unknown run state, is each a start: refused inside the
// minimum off time, on a stale site reading and with no commissioning pass,
// and left off (or, where it is not seen stopped, as it is at no more than its
// floor, so the independent safety check sees no stop inside its minimum on
// time), never the command in force; on the tick the stop shows, the core
// reads each as a start too. Re-judging the same readings changes nothing, so
// the minimum off time runs from the stop and the start passes once it is
// over.
func TestRestartIsJudgedAsStart(t *testing.T) {
	const runW = 2300.0
	start := func(g *restartRig) {
		g.tick(0, at(0, 0, protect.Stopped), commissioning, 0, true, nil)
		want(t, firstOf(g.tick(6*time.Minute, at(6*time.Minute, 0, protect.Stopped), commissioning, runW, true, nil)), runW, "")
		want(t, firstOf(g.tick(7*time.Minute, at(7*time.Minute, runW, protect.Running), commissioning, runW, true, nil)), runW, "")
	}
	unknown := func(d time.Duration) load.Report {
		r := at(d, 0, protect.Unknown)
		r.Draw.Received = t0.Add(d - time.Hour) // no fresh draw, no run state reported
		return r
	}
	for _, c := range []struct {
		name string
		// stop brings the started load to where the record holds it off from
		// stopAt, and gives its report from then.
		stop   func(g *restartRig)
		stopAt time.Duration
		report func(d time.Duration) load.Report
		// mayRun: it is not seen stopped, so a refused start leaves it as it
		// is at no more than its floor; unknown: its run state is unknown.
		mayRun, unknown bool
	}{
		{name: "lost link, back seen stopped", stopAt: 10 * time.Minute,
			stop: func(g *restartRig) {
				r := at(7*time.Minute, runW, protect.Running) // no report since 7m: lost by 9m
				g.tick(9*time.Minute, r, control, -1, true, covered)
			},
			report: func(d time.Duration) load.Report { return at(d, 0, protect.Stopped) }},
		{name: "lost link, back of unknown run state", stopAt: 10 * time.Minute, mayRun: true, unknown: true,
			stop: func(g *restartRig) {
				g.tick(9*time.Minute, at(7*time.Minute, runW, protect.Running), control, -1, true, covered)
			},
			report: unknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newRestartRig(t)
			start(g)
			if c.stop != nil {
				c.stop(g)
			}
			off := func(p load.Passed, reason load.Reason) {
				t.Helper()
				if c.mayRun {
					if p.Command().Kind != load.Keep || p.Command().W > floorW || p.Reason() != reason {
						t.Errorf("passed %+v (%q), want it left as it is at no more than its floor (%q)", p.Command(), p.Reason(), reason)
					}
					return
				}
				want(t, p, 0, reason)
			}
			// On the tick the stop shows, and re-judged a minute later on the
			// same readings: inside the minimum off time.
			for _, d := range []time.Duration{c.stopAt, c.stopAt + time.Minute} {
				p, cd, next := g.tick(d, c.report(d), control, runW, true, covered)
				off(p, load.ReasonProtection)
				if d == c.stopAt && !(cd.Resume || !next.Protect.Known || !next.Protect.Running) {
					t.Errorf("at %s the core holds the load running (%+v): it does not read the restart as a start", d, next.Protect)
				}
			}
			// The minimum off time over from the stop: still a start, so held
			// on a stale site reading and with no commissioning pass.
			over := c.stopAt + 5*time.Minute + time.Second
			p, _, _ := g.tick(over, c.report(over), control, runW, false, covered)
			off(p, load.ReasonSiteStale)
			p, _, _ = g.tick(over, c.report(over), control, runW, true, nil)
			off(p, load.ReasonNoPass)
			// With every rule met it starts: re-judging moved nothing.
			r := c.report(over)
			if c.unknown {
				r = at(over, 0, protect.Stopped)
			}
			p, _, _ = g.tick(over, r, control, runW, true, covered)
			want(t, p, runW, "")
		})
	}
}

func firstOf(p load.Passed, _ core.Decision, _ core.State) load.Passed { return p }

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE, DEC-LAYERED-PURE-DECISION-CORE:
// whether a load runs is judged each decision by the core's one run-state
// rule, so a load that reports running while it draws nothing is running, as
// the predecessor held it: a command to run it is no start and passes as the
// command in force, for the gate as for the core, however often it is
// re-judged.
func TestReportsRunningAtNoDrawIsNotAStart(t *testing.T) {
	const runW = 2300.0
	g := newRestartRig(t)
	startAt6(g, runW)
	for _, d := range []time.Duration{8 * time.Minute, 8 * time.Minute, 9 * time.Minute} {
		p, _, next := g.tick(d, at(d, 0, protect.Running), control, runW, true, covered)
		want(t, p, runW, "")
		if !next.Protect.Running || !next.Protect.StartedAt.Equal(t0.Add(6*time.Minute)) {
			t.Errorf("at %s the core does not hold the load running from its start: %+v", d, next.Protect)
		}
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE, OBL-SAFETY-001.C6: the sequence
// the edge-triggered record let through. A load that reports running at no
// draw, then draws by itself, then is cut while it still draws, has stopped
// only once it is seen stopped after the cut, and the minimum off time runs
// from the cut: a restart inside it is refused on every re-judgement and
// passes once it is over.
func TestCutWhileDrawingThenRestartIsHeldByMinimumOffTime(t *testing.T) {
	const runW = 2300.0
	g := newRestartRig(t)
	startAt6(g, runW)
	for _, d := range []time.Duration{8 * time.Minute, 9 * time.Minute} { // running at no draw
		want(t, firstOf(g.tick(d, at(d, 0, protect.Running), control, runW, true, covered)), runW, "")
	}
	for _, d := range []time.Duration{10 * time.Minute, 16 * time.Minute} { // drawing by itself
		want(t, firstOf(g.tick(d, at(d, runW, protect.Running), control, runW, true, covered)), runW, "")
	}
	cut := 17 * time.Minute
	want(t, firstOf(g.tick(cut, at(cut, runW, protect.Running), control, 0, true, covered)), 0, "")
	for _, d := range []time.Duration{cut + 30*time.Second, cut + 30*time.Second, cut + time.Minute, cut + 4*time.Minute} {
		want(t, firstOf(g.tick(d, at(d, 0, protect.Stopped), control, runW, true, covered)), 0, load.ReasonProtection)
	}
	over := cut + 5*time.Minute + time.Second
	want(t, firstOf(g.tick(over, at(over, 0, protect.Stopped), control, runW, true, covered)), runW, "")
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: a load that stopped by itself
// and then draws again by itself has started by itself: it runs, so a command
// to run it inside the minimum off time from its stop passes as it stands
// rather than being refused as a start, and its minimum on time runs from that
// start, for the gate as for the core.
func TestSelfResumeIsAStartTheRecordFollows(t *testing.T) {
	const runW = 2300.0
	g := newRestartRig(t)
	startAt6(g, runW)
	g.tick(8*time.Minute, at(8*time.Minute, 0, protect.Stopped), control, runW, true, covered)
	resume := 10 * time.Minute // inside the minimum off time from the stop at 8 min
	for _, d := range []time.Duration{resume, resume, resume + time.Minute} {
		p, _, next := g.tick(d, at(d, runW, protect.Running), control, runW, true, covered)
		want(t, p, runW, "")
		if !next.Protect.Running || !next.Protect.StartedAt.Equal(t0.Add(resume)) {
			t.Errorf("at %s the core does not hold the load started by itself at %s: %+v", d, resume, next.Protect)
		}
		if gp := load.ProtectionOf(g.f, "car"); !gp.Running || !gp.StartedAt.Equal(t0.Add(resume)) {
			t.Errorf("at %s the gate does not hold the load started by itself at %s: %+v", d, resume, gp)
		}
	}
}

// startAt6 starts the rig's load at 6 min, the commissioning check's start,
// and sees it drawing at 7 min.
func startAt6(g *restartRig, runW float64) {
	g.t.Helper()
	g.tick(0, at(0, 0, protect.Stopped), commissioning, 0, true, nil)
	want(g.t, firstOf(g.tick(6*time.Minute, at(6*time.Minute, 0, protect.Stopped), commissioning, runW, true, nil)), runW, "")
	want(g.t, firstOf(g.tick(7*time.Minute, at(7*time.Minute, runW, protect.Running), commissioning, runW, true, nil)), runW, "")
}

// rigStep is one tick of a run-state path: the load's report at d, and the
// command a path issues (negative for none).
type rigStep struct {
	d   time.Duration
	r   load.Report
	by  caller
	w   float64
	cov load.Passes
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE, DEC-LAYERED-PURE-DECISION-CORE,
// REQ-PROTECTION-STATE-UNKNOWN-001.C3: on every path a load's run state takes,
// the gate's record and the core's follow the run state judged from the data
// level-wise and agree on whether the load runs, when it last started and
// stopped and whether a stop is pending uncounted; every tick is a fixed point, so judging
// the same readings again at the same time passes the same command and moves
// neither record.
func TestEveryRunStatePathIsAFixedPoint(t *testing.T) {
	const runW = 2300.0
	min := func(m float64) time.Duration { return time.Duration(m * float64(time.Minute)) }
	run := func(m float64, w float64, f protect.Found) rigStep {
		return rigStep{min(m), at(min(m), w, f), control, runW, covered}
	}
	cmd := func(s rigStep, w float64) rigStep { s.w = w; return s }
	lostAt := func(m float64) rigStep { // no report since 7 min: lost by m
		return rigStep{min(m), at(7*time.Minute, runW, protect.Running), control, -1, covered}
	}
	unknownAt := func(m float64) rigStep {
		r := at(min(m), 0, protect.Unknown)
		r.Draw.Received = t0.Add(min(m) - time.Hour)
		return rigStep{min(m), r, control, runW, covered}
	}
	for _, c := range []struct {
		name    string
		steps   []rigStep
		running bool
		started time.Duration
		stopped time.Duration // checked where the load is off
		pending bool          // a stop is pending, not yet counted
	}{
		{"stops by itself", []rigStep{run(8, 0, protect.Stopped)}, false, min(6), min(8), false},
		{"missed response", []rigStep{cmd(run(17, 0, protect.Stopped), 0), run(23, 0, protect.Stopped),
			run(24, 0, protect.Stopped)}, false, min(23), min(24), false},
		{"reports running at no draw", []rigStep{run(8, 0, protect.Running)}, true, min(6), 0, false},
		{"resumes by itself", []rigStep{run(8, 0, protect.Stopped), run(10, runW, protect.Running)}, true, min(10), 0, false},
		{"cut while drawing", []rigStep{cmd(run(17, runW, protect.Running), 0), cmd(run(18, runW, protect.Running), 0)},
			false, min(6), min(17), true},
		{"cut while drawing, then seen stopped", []rigStep{cmd(run(17, runW, protect.Running), 0),
			cmd(run(18, 0, protect.Stopped), 0)}, false, min(6), min(17), false},
		{"lost link, back stopped", []rigStep{lostAt(9), run(10, 0, protect.Stopped)}, false, min(6), min(10), false},
		{"lost link, back running", []rigStep{lostAt(9), run(10, runW, protect.Running)}, true, min(6), 0, true},
		{"lost link, back unknown", []rigStep{lostAt(9), unknownAt(10)}, false, min(10), min(10), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newRestartRig(t)
			startAt6(g, runW)
			for _, s := range c.steps {
				p1, _, _ := g.tick(s.d, s.r, s.by, s.w, true, s.cov)
				gp1, cp1 := load.ProtectionOf(g.f, "car"), g.state.Protect
				p2, _, _ := g.tick(s.d, s.r, s.by, s.w, true, s.cov)
				gp2, cp2 := load.ProtectionOf(g.f, "car"), g.state.Protect
				if p1.Command() != p2.Command() || p1.Reason() != p2.Reason() || !reflect.DeepEqual(gp1, gp2) ||
					!reflect.DeepEqual(cp1, cp2) {
					t.Fatalf("at %s re-judging the same readings: passed %+v (%q) then %+v (%q); gate %+v then %+v; core %+v then %+v",
						s.d, p1.Command(), p1.Reason(), p2.Command(), p2.Reason(), gp1, gp2, cp1, cp2)
				}
				if gp2.Known != cp2.Known || gp2.Running != cp2.Running || !gp2.StartedAt.Equal(cp2.StartedAt) ||
					!gp2.StoppedAt.Equal(cp2.StoppedAt) || gp2.StopPending != cp2.StopPending {
					t.Fatalf("at %s the gate's record %+v and the core's %+v disagree", s.d, gp2, cp2)
				}
			}
			gp := load.ProtectionOf(g.f, "car")
			if gp.Running != c.running || !gp.StartedAt.Equal(t0.Add(c.started)) || gp.StopPending != c.pending ||
				!c.running && !gp.StoppedAt.Equal(t0.Add(c.stopped)) {
				t.Fatalf("record %+v; want running %v, started at %s, stopped at %s, stop pending %v", gp, c.running,
					c.started, c.stopped, c.pending)
			}
		})
	}
}

// cutRig starts the rig's load, draws it, and has the gate cut it at the
// returned time while it still draws.
func cutRig(t *testing.T, runW float64) (*restartRig, time.Duration) {
	t.Helper()
	g := newRestartRig(t)
	startAt6(g, runW)
	cut := 17 * time.Minute // past the minimum on time from the start at 6 min
	want(t, firstOf(g.tick(cut, at(cut, runW, protect.Running), control, 0, true, covered)), 0, "")
	return g, cut
}

// OBL-SAFETY-001.C6, DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: a start
// refused for the minimum off time, offered while the load still reports
// running as it answers the stop the gate commanded, is passed off, never a
// level at or above the floor that would resume it; re-judging the same
// readings changes nothing.
func TestRefusedStartWhileAnsweringACommandedStopPassesNoLevel(t *testing.T) {
	const runW = 2300.0
	g, cut := cutRig(t, runW)
	d := cut + time.Second
	for range 3 {
		p := firstOf(g.tick(d, at(d, runW, protect.Running), control, runW, true, covered))
		want(t, p, 0, load.ReasonProtection)
		if p.Command().Kind != load.Level {
			t.Errorf("passed kind %v, want a Level 0 stop", p.Command().Kind)
		}
	}
}

// OBL-SAFETY-001.C6: near-miss. Once seen stopped and past the minimum off
// time the start is delivered, so the narrowed refusal does not hold a load
// off beyond its protection.
func TestRestartPastMinimumOffTimeIsDeliveredAfterCommandedStop(t *testing.T) {
	const runW = 2300.0
	g, cut := cutRig(t, runW)
	over := cut + 5*time.Minute + time.Second
	want(t, firstOf(g.tick(cut+time.Second, at(cut+time.Second, runW, protect.Running), control, runW, true, covered)), 0, load.ReasonProtection)
	want(t, firstOf(g.tick(over, at(over, 0, protect.Stopped), control, runW, true, covered)), runW, "")
}

// OBL-SAFETY-001.C6: boundary. A start at exactly the minimum off time from
// the commanded stop is delivered (the bar is >=), and one second before it
// is refused off.
func TestRestartAtExactlyMinimumOffTimeIsDelivered(t *testing.T) {
	const runW = 2300.0
	g, cut := cutRig(t, runW)
	before := cut + 5*time.Minute - time.Second
	want(t, firstOf(g.tick(before, at(before, 0, protect.Stopped), control, runW, true, covered)), 0, load.ReasonProtection)
	exact := cut + 5*time.Minute
	want(t, firstOf(g.tick(exact, at(exact, 0, protect.Stopped), control, runW, true, covered)), runW, "")
}

// lostRig starts the rig's load, then has it lost: its last report is the one
// at 7 minutes (running at runW, or stopped where stopped), and the gate
// judges at 9 minutes, past the loss bound.
func lostRig(t *testing.T, runW float64, stopped bool) (*restartRig, load.Report) {
	t.Helper()
	g := newRestartRig(t)
	startAt6(g, runW)
	r := at(7*time.Minute, runW, protect.Running)
	if stopped {
		r = at(7*time.Minute, 0, protect.Stopped)
	}
	g.tick(9*time.Minute, r, control, -1, true, covered)
	return g, r
}

// OBL-SAFETY-001.C6, DEC-DEVICES-OWN-THEIR-FAIL-SAFE: a lost load, one the
// record kept running when its link went or one it held stopped, is passed
// nothing whatever is issued, a start refused for the minimum off time, a
// start no rule refuses, or a stop included; the independent safety check
// (run by the rig on each pass) fails any command sent to a lost load, and
// re-judging the same readings changes nothing.
func TestLostLoadIsPassedNothing(t *testing.T) {
	const runW = 2300.0
	for _, c := range []struct {
		name    string
		stopped bool
		fresh   bool // site reading fresh: a start no rule refuses
	}{
		{"running when lost, start refused", false, false},
		{"stopped when lost, start refused", true, false},
		{"running when lost, start offered", false, true},
		{"stopped when lost, start offered", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, r := lostRig(t, runW, c.stopped)
			for _, d := range []time.Duration{10 * time.Minute, 10 * time.Minute, 11 * time.Minute} {
				p, _, _ := g.tick(d, r, control, runW, c.fresh, covered)
				if p.Command().Kind != load.None || p.Command().W != 0 || p.Reason() != load.ReasonLost {
					t.Errorf("at %s a lost load was passed %+v (%q), want nothing", d, p.Command(), p.Reason())
				}
			}
		})
	}
}

// OBL-SAFETY-001.C6: near-miss. Back from the lost link with its run state
// unknown, a refused start holds the load at no more than its floor, and
// seen stopped inside the minimum off time it is passed off: the lost guard
// ends with the loss.
func TestBackFromLostLinkRefusedStartIsJudgedByRunState(t *testing.T) {
	const runW = 2300.0
	g, _ := lostRig(t, runW, false)
	unknown := func(d time.Duration) load.Report {
		r := at(d, 0, protect.Unknown)
		r.Draw.Received = t0.Add(d - time.Hour)
		return r
	}
	for range 3 {
		p := firstOf(g.tick(10*time.Minute, unknown(10*time.Minute), control, runW, true, covered))
		if p.Command().Kind != load.Keep || p.Command().W > floorW || p.Reason() != load.ReasonProtection {
			t.Errorf("unknown after the loss: passed %+v (%q), want a floor hold", p.Command(), p.Reason())
		}
	}
	g, _ = lostRig(t, runW, true)
	for range 3 {
		want(t, firstOf(g.tick(10*time.Minute, at(10*time.Minute, 0, protect.Stopped), control, runW, true, covered)), 0, load.ReasonProtection)
	}
}

// REQ-PROTECTION-STATE-UNKNOWN-001.C1, OBL-SAFETY-001.C6: a gate that has
// never seen the load, finding its run state unknown, holds a refused start
// at no more than the floor, not off.
func TestUnknownAtFreshStartHoldsFloor(t *testing.T) {
	g := newRestartRig(t)
	r := at(0, 0, protect.Unknown)
	r.Draw.Received = t0.Add(-time.Hour)
	for range 3 {
		p := firstOf(g.tick(0, r, control, 2300, true, covered))
		if p.Command().Kind != load.Keep || p.Command().W > floorW || p.Reason() != load.ReasonProtection {
			t.Errorf("passed %+v (%q), want a floor hold", p.Command(), p.Reason())
		}
	}
}

// REQ-LOST-LOAD-001.C2, OBL-SAFETY-001.C8: with one load lost at a high last
// command, the gate counts it at that command until its device fail-safe time
// has passed since it was last commanded, and at its fail-safe draw after: the
// other load's raise to just inside the site limit passes only from the
// fail-safe time on. Positive after the time, near-miss a second before it,
// boundary exactly at it, and the sum exactly at the limit (30 A) passes while
// one over (3000 W is 13 A, 33 A together) does not.
func TestLostLoadCountsAtLastCommandUntilItsFailSafeTime(t *testing.T) {
	const failSafe = 5 * time.Minute // the charger's declared fail-safe time
	// A 30 A site; the car last commanded 20 A (4600 W), then lost. The charger's
	// fail-safe draw is its floor, 6 A (1380 W).
	for _, c := range []struct {
		name    string
		after   time.Duration // since the car's last command
		vanW    float64
		passed  float64
		reasonW load.Reason
	}{
		{"before the fail-safe time, over the limit", failSafe - time.Second, 3000, 0, load.ReasonSiteHardLimit},
		{"before the fail-safe time, exactly at the limit", failSafe - time.Second, 2300, 2300, ""},
		{"at the fail-safe time, counted at its fail-safe draw", failSafe, 3000, 3000, ""},
		{"after the fail-safe time, at the limit", failSafe + time.Minute, maxW, maxW, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			inst := installation(t, "ocpp-charger", "30", "0").WithLoadAs(0, "van")
			car, van := loadtest.New(report(0, t0)), loadtest.New(report(0, t0))
			f := gate(t, inst, car, van)
			ps := passAt(t, f, f.Control, []load.Issued{{Load: "car", Command: level(maxW)}, {Load: "van", Command: level(0)}},
				grid(-10000, t0), covered, t0)
			want(t, ps[0], maxW, "")
			// The car falls silent: its report stays at t0. The van reports on.
			now := t0.Add(c.after)
			van.Set(func(x *load.Report) { *x = report(0, now) })
			ps = passAt(t, f, f.Control, []load.Issued{{Load: "van", Command: level(c.vanW)}}, grid(-10000, now), covered, now)
			want(t, ps[0], c.passed, c.reasonW)
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2, DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING:
// positive. A repeat of the system's own command to run, still holding at a
// load, is no start its protection against starts bars where the load was
// never seen running under it or reports itself satisfied: each is passed the
// command again, at every re-judgement, inside the minimum off time, and the
// gate's record keeps what the load reports.
func TestRepeatOfACommandStillHoldingIsNotARefusedStart(t *testing.T) {
	const runW = 2300.0
	for _, c := range []struct {
		name  string
		start func(g *restartRig)
		from  time.Duration
	}{
		{"satisfied", func(g *restartRig) { startAt6(g, runW); g.satisfied = true }, 8 * time.Minute},
		{"never drew", func(g *restartRig) {
			g.tick(0, at(0, 0, protect.Stopped), commissioning, 0, true, nil)
			want(t, firstOf(g.tick(6*time.Minute, at(6*time.Minute, 0, protect.Stopped), commissioning, runW, true, nil)), runW, "")
		}, 8 * time.Minute},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newRestartRig(t)
			c.start(g)
			for _, d := range []time.Duration{c.from, c.from, c.from + time.Minute, c.from + 3*time.Minute} {
				r := at(d, 0, protect.Stopped)
				r.Satisfied = g.satisfied
				want(t, firstOf(g.tick(d, r, control, runW, true, covered)), runW, "")
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2: boundary. The repeat is passed at the command in
// force and never above it: one watt more is a raise of a load held stopped,
// refused by the protection as before.
func TestRepeatOfACommandIsNeverPassedAboveTheCommandInForce(t *testing.T) {
	const runW = 2300.0
	d := 8 * time.Minute
	for _, c := range []struct {
		w      float64
		passed float64
		reason load.Reason
	}{
		{runW - 1, runW - 1, ""},
		{runW, runW, ""},
		{runW + 1, 0, load.ReasonProtection},
	} {
		g := newRestartRig(t)
		g.tick(0, at(0, 0, protect.Stopped), commissioning, 0, true, nil)
		want(t, firstOf(g.tick(6*time.Minute, at(6*time.Minute, 0, protect.Stopped), commissioning, runW, true, nil)), runW, "")
		want(t, firstOf(g.tick(d, at(d, 0, protect.Stopped), control, c.w, true, covered)), c.passed, c.reason)
	}
}

// REQ-SELF-STOPPED-LOAD-001.C1, .C2, OBL-SAFETY-001.C6: near-miss and
// boundary. A load seen running that stops by itself and does not report itself
// satisfied is refused a repeat of the command it stopped under inside its
// minimum off time (5 minutes from when it stopped, at 8), at every
// re-judgement, one step before it has passed; at the minimum off time the
// command is a start its protection lets through, and the protection's
// start is recorded then.
func TestSelfStoppedLoadIsRefusedItsRepeatInsideTheMinimumOffTime(t *testing.T) {
	const runW = 2300.0
	g := newRestartRig(t)
	startAt6(g, runW)
	stop := 8 * time.Minute
	for _, d := range []time.Duration{stop, stop, stop + time.Minute, stop + 5*time.Minute - time.Second} {
		want(t, firstOf(g.tick(d, at(d, 0, protect.Stopped), control, runW, true, covered)), 0, load.ReasonProtection)
	}
	if p := load.ProtectionOf(g.f, "car"); p.StartedAt.After(t0.Add(6 * time.Minute)) {
		t.Errorf("a refused repeat moved the protection's start to %v", p.StartedAt)
	}
	d := stop + 5*time.Minute
	want(t, firstOf(g.tick(d, at(d, 0, protect.Stopped), control, runW, true, covered)), runW, "")
	if p := load.ProtectionOf(g.f, "car"); !p.StartedAt.Equal(t0.Add(d)) {
		t.Errorf("the start the protection let through was recorded at %v, want %v", p.StartedAt, t0.Add(d))
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2: near-miss. A load told to start that was seen
// running is a load that followed the command: once the gate has sent the
// restart after its minimum off time, a load that never follows that restart is
// passed it again, as a load never seen running under it.
func TestARestartThatIsNeverFollowedIsRepeated(t *testing.T) {
	const runW = 2300.0
	g := newRestartRig(t)
	startAt6(g, runW)
	g.tick(8*time.Minute, at(8*time.Minute, 0, protect.Stopped), control, 0, true, covered) // stops by itself
	d := 13 * time.Minute
	want(t, firstOf(g.tick(d, at(d, 0, protect.Stopped), control, runW, true, covered)), runW, "")
	for _, e := range []time.Duration{d + time.Second, d + time.Minute, d + 4*time.Minute} {
		want(t, firstOf(g.tick(e, at(e, 0, protect.Stopped), control, runW, true, covered)), runW, "")
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2: near-miss. A start of a load the system
// stopped, and a command to run after the link was lost, are still refused by
// the protection against starts: neither is one of the system's commands to run
// still holding.
func TestAStartAfterASystemStopOrALostLinkIsStillRefused(t *testing.T) {
	const runW = 2300.0
	t.Run("stopped by the system", func(t *testing.T) {
		g, cut := cutRig(t, runW)
		for _, d := range []time.Duration{cut + 30*time.Second, cut + 4*time.Minute} {
			want(t, firstOf(g.tick(d, at(d, 0, protect.Stopped), control, runW, true, covered)), 0, load.ReasonProtection)
		}
	})
	t.Run("link lost", func(t *testing.T) {
		g := newRestartRig(t)
		startAt6(g, runW)
		g.tick(9*time.Minute, at(7*time.Minute, runW, protect.Running), control, -1, true, covered) // lost
		d := 10 * time.Minute
		want(t, firstOf(g.tick(d, at(d, 0, protect.Stopped), control, runW, true, covered)), 0, load.ReasonProtection)
	})
}

// repeatCase is a rig whose load has been commanded to run at runW and is, at
// 8 minutes, seen stopped and satisfied, or never drew (told to start from
// off), so the next command to run at runW is a repeat of one still holding
// that its protection does not bar.
type repeatCase struct {
	name  string
	start func(g *restartRig, runW float64)
}

var repeatCases = []repeatCase{
	{"satisfied", func(g *restartRig, runW float64) { startAt6(g, runW); g.satisfied = true }},
	{"never drew", func(g *restartRig, runW float64) {
		g.tick(0, at(0, 0, protect.Stopped), commissioning, 0, true, nil)
		want(g.t, firstOf(g.tick(6*time.Minute, at(6*time.Minute, 0, protect.Stopped), commissioning, runW, true, nil)), runW, "")
	}},
}

// repeat passes w again at 8 minutes, the load stopped, on a grid reading of
// gridW received age before, with the passes given.
func (g *restartRig) repeat(w, gridW float64, age time.Duration, passes load.Passes) load.Passed {
	g.t.Helper()
	d := 8 * time.Minute
	now := t0.Add(d)
	g.m.Set(func(x *load.Report) { *x = at(d, 0, protect.Stopped); x.Satisfied = g.satisfied })
	return passOne(g.t, g.f, g.m, control, level(w), measured{Grid: site.Reading{Value: gridW, Received: now.Add(-age)}}, passes, now)
}

// REQ-SELF-STOPPED-LOAD-001.C2, REQ-RAISE-UNDER-CAP-001.C3: near-miss. A repeat
// of a command to run still holding is exempt only from the protection against
// starts: on a stale site reading it is still refused, and the exact freshness
// boundary (the configured 50 s) is the same as for any raise: a reading one
// nanosecond inside it passes, one at it is stale.
func TestRepeatOfACommandStillHoldingIsRefusedOnAStaleSite(t *testing.T) {
	const runW = 2300.0
	for _, c := range repeatCases {
		for _, b := range []struct {
			name   string
			age    time.Duration
			passed float64
			reason load.Reason
		}{
			{"fresh, just inside the limit", 50*time.Second - time.Nanosecond, runW, ""},
			{"boundary: at the limit", 50 * time.Second, 0, load.ReasonSiteStale},
			{"stale", time.Hour, 0, load.ReasonSiteStale},
		} {
			t.Run(c.name+"/"+b.name, func(t *testing.T) {
				g := newRestartRig(t)
				c.start(g, runW)
				want(t, g.repeat(runW, -4000, b.age, covered), b.passed, b.reason)
			})
		}
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2, REQ-RAISE-UNDER-CAP-001.C3: near-miss. A
// repeat of a command to run still holding with no commissioning pass is still
// refused for want of one, and passes with it.
func TestRepeatOfACommandStillHoldingNeedsAPass(t *testing.T) {
	const runW = 2300.0
	for _, c := range repeatCases {
		t.Run(c.name, func(t *testing.T) {
			g := newRestartRig(t)
			c.start(g, runW)
			want(t, g.repeat(runW, -4000, 0, nil), 0, load.ReasonNoPass)
		})
		t.Run(c.name+"/covered", func(t *testing.T) {
			g := newRestartRig(t)
			c.start(g, runW)
			want(t, g.repeat(runW, -4000, 0, covered), runW, "")
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2, REQ-RAISE-UNDER-CAP-001.C2: near-miss. A repeat
// of a command to run still holding is still held to the headroom under the
// import limit (5000 W): with the site importing 2700 W the headroom is 2300 W
// and the repeat passes; one watt more import and it is refused for headroom.
func TestRepeatOfACommandStillHoldingIsHeldToTheHeadroom(t *testing.T) {
	const runW = 2300.0
	for _, c := range repeatCases {
		for _, b := range []struct {
			name   string
			gridW  float64
			passed float64
			reason load.Reason
		}{
			{"at the headroom", 2700, runW, ""},
			{"one watt over it", 2701, 0, load.ReasonHeadroom},
		} {
			t.Run(c.name+"/"+b.name, func(t *testing.T) {
				g := newRestartRig(t)
				c.start(g, runW)
				want(t, g.repeat(runW, b.gridW, 0, covered), b.passed, b.reason)
			})
		}
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2, OBL-SAFETY-001.C6: a repeat of a command still
// holding does not restart the protection's minimum off clock: the gate's
// record of when the load started stays as the first start left it.
func TestRepeatOfACommandStillHoldingDoesNotRestartTheProtectionClock(t *testing.T) {
	const runW = 2300.0
	for _, c := range repeatCases {
		t.Run(c.name, func(t *testing.T) {
			g := newRestartRig(t)
			c.start(g, runW)
			started := load.ProtectionOf(g.f, "car").StartedAt
			for range 2 {
				want(t, g.repeat(runW, -4000, 0, covered), runW, "")
				if got := load.ProtectionOf(g.f, "car").StartedAt; !got.Equal(started) {
					t.Errorf("a repeat moved the protection's start from %v to %v", started, got)
				}
			}
		})
	}
}
