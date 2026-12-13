package load_test

import (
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
	t     *testing.T
	inst  *config.Installation
	m     *loadtest.Memory
	f     load.Paths
	state core.State
	check *safetycheck.Check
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
	passes map[string]bool) (load.Passed, core.Decision, core.State) {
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
	p := passOne(g.t, g.f, g.m, by, cmd, load.Site{Grid: gr}, passes, now)
	cfg := g.inst.CoreConfig(0, r.Voltage, now)
	cin := r.Inputs(gr)
	cin.Request = core.Request{Kind: core.RequestForced, W: max(w, 0)}
	cd, next := g.check.Decide(cfg, cin, g.state, now)
	g.check.Passed(cfg, cin, now, p.Command().Core(), false)
	g.state = core.Received(cfg, cin, g.state, now, p.Command().Core())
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
// after the load stopped by itself, after it did not follow a start within
// its response time (judged from its measured draw, even while it reports
// running), after a lost link it returns from stopped, and on a return of
// unknown run state, is each a start: refused inside the minimum off time,
// on a stale site reading and with no commissioning pass, and left off (or,
// where it is not seen stopped, as it is at no more than its floor, so the
// independent safety check sees no stop inside its minimum on time), never
// the command in force; on the tick the stop shows, the core reads each as a
// start too. Re-judging the same readings changes nothing, so the minimum off
// time runs from the stop and the start passes once it is over.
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
		{name: "stopped by itself", stopAt: 8 * time.Minute,
			report: func(d time.Duration) load.Report { return at(d, 0, protect.Stopped) }},
		{name: "did not follow within its response time, reporting running", stopAt: 8 * time.Minute, mayRun: true,
			report: func(d time.Duration) load.Report { return at(d, 0, protect.Running) }},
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
