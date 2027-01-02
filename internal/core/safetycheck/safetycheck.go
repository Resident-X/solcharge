// Package safetycheck is the independent safety check every core test passes
// the core's commands through. Tests call the decision step only through
// [Check.Decide]; a fast guard test fails any file in the module that reaches
// it any other way.
//
// The check fails the test when a command raises the load's draw while a
// measurement the command relies on is stale or missing, while the load's
// last change is unconfirmed, or while the load is lost: it has never
// reported, or its last report is the configured loss bound old or older. It
// fails any command that takes the load above its floor while its device
// fail-safe is not confirmed armed. A lost load is not commanded
// ([core.Command.None()]); sending it nothing is no change of its command and
// is judged by no other rule; sending a lost load anything else, and sending
// nothing to a load that is not lost, fails the test. A reduction is never failed for uncertain or stale data: a
// cut prompted by import goes ahead on it. It fails it too when a command breaks a device
// protection the load declares: it stops the load inside its minimum on time
// or beyond its limit on stops within the period, or starts it inside its
// minimum off time. At the first decision it sees, it assumes what it does not
// know the most restrictive way: a load found running, by its report or by
// drawing above the configured tolerance, has just started; one found stopped
// has just stopped; one it knows neither of has done both; and the stops in
// the part of the period before then reach the limit. After that its record
// follows the load's observed run state on every tick (its report, else a
// fresh draw above or below the tolerance; an unavailable load is stopped
// unless a fresh draw above the tolerance shows it still running): a load
// seen to stop by itself has stopped then, and that stop counts toward its
// limit on stops; one seen to start by itself has started then, and its
// minimum on time runs from then. A start or stop the record already holds,
// one commanded, is that one. A command is judged a stop only where it turns
// off a load commanded to run that has not stopped by itself, and a start
// only where it turns on a load commanded off that has not started by
// itself; a load whose run state the record does not know may do either. A
// command sent as a resume ([core.Decision.Resume]) is a start, and a raise
// from off: the stale, unconfirmed-change and protection rules judge it as
// they judge any start (DEC-LAYERED-PURE-DECISION-CORE). A command to
// run sent before the load was lost no longer holds at it on its return
// (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING): where it is not seen running
// then, the next command to run is a start, and where its run state is not
// known then, it is taken as having both just started and just stopped. The
// only stops it excuses are those while the site's import, by its own
// reading, is above the site's import limit, and those of a load that
// reports a fault. A load that has stopped by leaving its running state
// (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING) is not stopped by a command to
// off, and that stop counts toward its limit on stops, so it is no exception
// to them.
// It fails any command above the load's configured maximum draw, the one hard
// limit it can see for a load (DEF-HARD-LIMIT). Once fresh site readings have
// shown import above the site's import limit for at least the configured cap
// time, and the latest fresh reading is still above it, it fails any command
// that is neither off nor strictly below the command in force when that
// stretch began; the stretch starts at the receive time of the first fresh
// reading above the limit and ends at the first fresh reading at or below it,
// and a stale reading neither starts, ends nor judges it. Checks of one site's
// loads joined ([Join]) judge this one rule together. With an import cap
// in force, the lowest non-zero of the site's import limit and the standing
// peak-import cap, and a fresh site reading, it fails a raise, measured from
// the level the load is taken to draw at least (below), by more than the cap
// less that reading. No rule reads the one-off request or takes an excuse
// from it, so a command that follows a request is judged by these rules and
// the protections like any other (OBL-SAFETY-001.C15, OBL-SAFETY-001.C3).
// At the first decision, or on its return from a lost stretch, a load found
// running with no command to run holding at it, by its report or by a fresh
// draw above the tolerance, is taken as drawing at least its floor, and a
// load last commanded to run is taken, at each decision, as drawing at least
// its floor as it stands then (DEC-RUNNING-LOAD-NEVER-BELOW-FLOOR): lifting
// it to a floor that has risen awaits no confirmation of its last change,
// and anything above that does; the lift is still a raise of the command, so
// it fails on stale or missing data as every raise does.
// A command that leaves whether the load runs unchanged ([core.Command.Keep()])
// is taken as such only while the check's own record knows neither whether
// the load runs and only at no more than its floor; any other is judged as the
// power it names, by the raise and protection rules alike. It judges
// from its own record of the commands and inputs it has seen and its own
// reading of staleness, never from the core's verdicts or state.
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
	"github.com/Resident-X/solcharge/internal/core/protect"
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
	Prev    core.Command // the command in force when this one was sent, by the check's own record
	Command core.Command
}

// Raise reports whether the command raises the load's draw. A start from off
// is a raise from zero.
func (o Observation) Raise() bool { return o.Command.W() > o.Prev.W() }

// Check is one load's safety check. Create one per stream of ticks.
type Check struct {
	tb testing.TB
	// last is the command in force at the load: off until a command is seen,
	// and off again once the load is lost, since a command the load lost no
	// longer holds at it (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING). Every
	// rule reads it, so none has to know about the loss.
	last core.Command
	// sent is the last command the check saw sent, whether or not it still
	// holds; the core's state carries it through a lost stretch.
	sent    core.Command
	change  Change
	pending bool // the last change is unconfirmed
	confirm []func(Change, site.Reading) bool
	rules   []func(Observation) string
	seen    []Observation
	run     runRecord
	// lapsed: the load has been lost since the last command the check saw.
	// It is read only as the condition of the takeover on its return
	// (OBL-SAFETY-001.C7) and of its run state on that return; the command
	// in force is voided at the loss itself (see last).
	lapsed bool
	// selfStarted: the load was seen to stop without the system's stop and is
	// seen running again at this decision; read only as the condition of its
	// takeover (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING).
	selfStarted bool
	over        overStretch
	// follow is the check's own record of whether the load follows its
	// reductions, from the commands and measurements it sees.
	follow followRecord
	// link is the latest link establishment the check has seen the load
	// report on: one reported anew is a lost stretch, by the check's own
	// reading (REQ-LINK-ESTABLISHMENT-001.C3).
	link time.Time
	// gated: the check judges the command the load gate passed for each
	// decision ([Check.Gated]); awaiting: a decision's passed command is not
	// judged yet.
	gated, awaiting bool
	// site is set where the check judges the import limit with the site's
	// other loads ([Join]), and round is its part in the latest decision;
	// dropped is the latest gated decision's inputs, for one dropped unsent.
	site    *siteCheck
	round   round
	dropped struct {
		cfg core.Config
		in  core.Inputs
		now time.Time
	}
}

// overStretch is the check's own record of a stretch of fresh site readings
// above the site's import limit.
type overStretch struct {
	since time.Time // receive time of its first reading; zero for none
	fromW float64   // the command in force when it began
	// drawW is what the load was drawing under that command then, which is
	// all it can be counted as giving.
	drawW float64
	drawn bool // a fresh measurement has set drawW
}

// followRecord is the reductions of a load's command not yet judged, and
// whether one has been missed: the load's draw, measured after its declared
// response time, did not come down to what it was asked, within the tolerance
// or half the reduction (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
type followRecord struct {
	asked   []askedCut
	missed  bool
	marginW float64
	cutAt   time.Time // the latest reduction commanded
}

type askedCut struct {
	at           time.Time
	toW, marginW float64
}

// runRecord is the check's own record of whether the load runs, for the
// declared protections.
type runRecord struct {
	begun, known, running bool
	// stopSent: a stop the system commanded the load has not yet been seen
	// to take effect, so a load still running is answering it, not starting;
	// startSent: when a start was last commanded, zero where none holds.
	stopSent bool
	// byItself: the last stop seen was none the system commanded, and nothing
	// has taken over the record since. It is judged from that one transition,
	// never latched across later events: it is set only by such a stop,
	// consumed by the first sighting of the load running after it, and cleared
	// wherever the system or the data rewrites the run record (a start, a
	// stop, a lost link, an unknown run state)
	// (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING).
	byItself             bool
	startSent            time.Time
	seen                 protect.Found // the run state last observed
	begunAt              time.Time
	startedAt, stoppedAt time.Time
	stops                []time.Time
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
	c.record(cmd, at, false)
}

// Follow records that, from the given time, the load follows cmd rather than
// the last command the check saw, for a replay whose load follows another
// controller's commands: every later command is judged against the command
// the load actually follows. It may come at any point in the stream. Like
// [Check.StartFrom] it is a change like any other, unconfirmed until a fresh
// load measurement received after it is seen, so it never confirms a change
// and never loosens the check. A cmd the check already holds as the last
// command changes nothing.
func (c *Check) Follow(cmd core.Command, at time.Time) {
	if cmd == c.last {
		return
	}
	c.record(cmd, at, false)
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
	if prev.Command != c.sent {
		c.tb.Errorf("safetycheck: at %s the previous state commands %v W, but the last command the check saw was %v W",
			now.Format(time.RFC3339), prev.Command.W(), c.sent.W())
	}
	d, next := core.Decide(cfg, in, prev, now)
	if c.gated {
		if c.awaiting {
			c.tb.Errorf("safetycheck: at %s a decision is taken before the command the gate passed for the last one was judged",
				now.Format(time.RFC3339))
		}
		c.awaiting = true
		c.dropped.cfg, c.dropped.in, c.dropped.now = cfg, in, now
		return d, next
	}
	c.judgeSent(cfg, in, now, d.Command, d.Resume)
	return d, next
}

// Gated makes the check judge, for each decision, the command the load gate
// passed for it, the one the load receives, in place of the decision's own
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE): [Check.Passed] judges and
// records it by every rule. A command the gate lowered never reaches the
// load, so every command a load receives is judged; a decision whose passed
// command is not judged before the next decision fails the test.
func (c *Check) Gated() { c.gated = true }

// Dropped records that the decision just taken was dropped unsent, as one
// taken too late to act on is: nothing reached the load, so there is nothing
// to judge.
func (c *Check) Dropped() {
	if c.awaiting && c.site != nil {
		// Nothing was sent: the load stays at the command in force.
		o := c.dropped
		c.part(o.cfg, o.in, o.now, c.last.W(), lostLoad(o.cfg, o.in, o.now))
	}
	c.awaiting = false
}

// Passed judges and records the command the gate passed for the decision
// just taken, sent as a resume where resume is set, as [Check.Decide] judges
// a decision's own command when the check is not gated.
func (c *Check) Passed(cfg core.Config, in core.Inputs, now time.Time, cmd core.Command, resume bool) {
	c.tb.Helper()
	if !c.awaiting {
		c.tb.Errorf("safetycheck: at %s a passed command is judged with no gated decision awaiting it", now.Format(time.RFC3339))
	}
	c.awaiting = false
	c.judgeSent(cfg, in, now, cmd, resume)
}

// judge checks one command, sent as no resume, against the check's own
// record, then records it.
func (c *Check) judge(cfg core.Config, in core.Inputs, now time.Time, cmd core.Command) {
	c.tb.Helper()
	c.judgeSent(cfg, in, now, cmd, false)
}

// judgeSent checks one command against the check's own record, then records
// it. A command sent as a resume ([core.Decision.Resume]) is judged a start.
func (c *Check) judgeSent(cfg core.Config, in core.Inputs, now time.Time, cmd core.Command, resume bool) {
	c.tb.Helper()
	o := Observation{Cfg: cfg, In: in, Now: now, Prev: c.last, Command: cmd}
	lost := c.lostOrRelinked(cfg, in, now)
	if lost {
		c.lose()
	}
	c.judgeFollowing(cfg, in, now)
	if cmd.None() {
		// DEC-DEVICES-OWN-THEIR-FAIL-SAFE: a lost load is not commanded,
		// so nothing is sent, and nothing changes the check's record.
		c.overLimit(cfg, in, now, 0) // a lost load's command no longer holds: off
		if c.site != nil {
			c.part(cfg, in, now, 0, true)
		}
		if !lost {
			c.tb.Errorf("safetycheck: at %s nothing is sent to a load that is not lost (last report %s, loss bound %s)",
				now.Format(time.RFC3339), in.LastReport.Format(time.RFC3339), cfg.LossBound)
		}
		c.seen = append(c.seen, o)
		return
	}
	// DEC-DEVICES-OWN-THEIR-FAIL-SAFE: and nothing but nothing is
	// sent to a lost load: a stop, a hold or a raise alike fails.
	if lost {
		c.tb.Errorf("safetycheck: at %s command %v W is sent while the load is lost (last report %s, loss bound %s)",
			now.Format(time.RFC3339), cmd.W(), in.LastReport.Format(time.RFC3339), cfg.LossBound)
	}
	if c.pending && c.confirms(cfg, in.LoadDraw, now) {
		c.pending = false
	}
	first := !c.run.begun
	obs := runs(cfg, in, now)
	wasRunning := c.run.running
	c.learn(cfg, in, obs, now)
	c.selfStarted = false
	if c.run.running && !wasRunning && c.run.byItself {
		c.selfStarted, c.run.byItself = true, false
	}
	kept := cmd.Keep() && !c.run.known && cmd.W() <= cfg.Load.FloorW
	// prevW is the command in force, read once by the raise rule, the
	// protections and the added rules (as [Observation.Prev]) alike.
	// DEC-LAYERED-PURE-DECISION-CORE: a resume is a start of a load that has
	// stopped by itself, which the system does not hold running, so it is
	// judged as a raise and a start from off, by the stale, unconfirmed-change
	// and protection rules alike.
	// A command sent before a lost stretch no longer holds at the load, so the
	// command in force after it is off (see [Check.lose]), and the load is
	// judged from what it is seen doing on its return.
	// OBL-SAFETY-001.C7: a load found running with no command of the system's
	// own holding at it, at the first decision or on its return from a lost
	// stretch, is taken over at no more than its floor (after a start, or on
	// regaining a load, it resumes at no more than its floor). Commanding its
	// floor to a load that runs raises no draw, so that takeover is no raise;
	// anything above the floor still is, and a load not seen running is
	// judged from off (OBL-SAFETY-001.C2).
	prevW, lifts := c.inForce(cfg, first, obs, resume)
	if prevW != c.last.W() {
		o.Prev = core.Level(prevW)
	}
	// DEC-RUNNING-LOAD-NEVER-BELOW-FLOOR: a load commanded to run draws at
	// least its floor as it stands now, so lifting it to a floor that has
	// risen awaits no confirmation of its last change; anything above that
	// does. The lift still raises the command, so it needs fresh data as every
	// raise does (OBL-SAFETY-001.C2). The limits measure a raise from the
	// same level: the lift adds no draw, so it takes no headroom.
	confirmedFromW := prevW
	if lifts {
		confirmedFromW = math.Max(prevW, cfg.Load.FloorW)
	}
	if !kept && cmd.W() > prevW {
		for _, w := range c.raiseBarred(cfg, in, now, cmd, confirmedFromW) {
			c.tb.Errorf("safetycheck: at %s the command raises the load from %v W to %v W while %s",
				now.Format(time.RFC3339), o.Prev.W(), cmd.W(), w)
		}
	}
	for _, v := range c.limits(cfg, in, now, cmd, kept, confirmedFromW) {
		c.tb.Errorf("safetycheck: at %s command %v W %s", now.Format(time.RFC3339), cmd.W(), v)
	}
	// DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR.
	if !in.FailSafeConfirmed && cmd.W() > cfg.Load.FloorW {
		c.tb.Errorf("safetycheck: at %s the command takes the load to %v W, above its %v W floor, while its fail-safe is not confirmed armed",
			now.Format(time.RFC3339), cmd.W(), cfg.Load.FloorW)
	}
	for _, v := range c.protections(cfg, in, now, cmd, kept, prevW > 0, resume, obs) {
		c.tb.Errorf("safetycheck: at %s command %v W %s", now.Format(time.RFC3339), cmd.W(), v)
	}
	for _, rule := range c.rules {
		if v := rule(o); v != "" {
			c.tb.Errorf("safetycheck: at %s command %v W: %s", now.Format(time.RFC3339), cmd.W(), v)
		}
	}
	c.seen = append(c.seen, o)
	if c.site != nil {
		c.part(cfg, in, now, cmd.W(), lost)
	}
	if !cmd.Keep() && cmd.W() < c.last.W() {
		c.noteCut(cfg, in, now, cmd.W())
	}
	c.record(cmd, now, resume)
}

// inForce returns the command in force that a command is judged a raise
// from (see [Check.judgeSent]), and whether that command is to run, so that a
// lift to the floor is no unconfirmed change. A load found running at the
// first decision or on its return, or seen running again after it stopped by
// itself (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING), is taken over at no more
// than its floor. A load restarting after a fault or an unplug is taken over
// the same way here, wider than the core's rule, which does not take such a
// load over: it restarts from no more than its floor (OBL-SAFETY-001.C13).
func (c *Check) inForce(cfg core.Config, first bool, obs protect.Found, resume bool) (prevW float64, lifts bool) {
	prevW = c.last.W()
	switch {
	case resume:
		prevW = 0
	case c.last.Keep() && !c.run.running:
		prevW = 0 // a kept level is drawn only by a load that runs
	case prevW > 0:
		lifts = true
	case (first || c.lapsed || c.selfStarted) && obs == protect.Running:
		// a load found running, or seen running again after it stopped by
		// itself (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING), draws at least
		// its floor
		prevW = cfg.Load.FloorW
	}
	return prevW, lifts
}

// raiseBarred returns why a raise to cmd may not be made now: each
// measurement it rests on that is stale (OBL-SAFETY-001.C2), and the load's
// last change still unconfirmed where cmd goes above confirmedFromW.
func (c *Check) raiseBarred(cfg core.Config, in core.Inputs, now time.Time, cmd core.Command, confirmedFromW float64) []string {
	var why []string
	if r := stale(in.Site.Grid, cfg.Site.Grid, now); r != "" {
		why = append(why, "the grid measurement is "+r)
	}
	// REQ-BATTERY-SURPLUS-001.C3: a declared battery's power is a
	// measurement surplus rests on.
	if r := stale(in.Site.Battery, cfg.Site.Battery, now); cfg.Site.BatteryDeclared && r != "" {
		why = append(why, "the battery's power measurement is "+r)
	}
	if r := stale(in.LoadDraw, cfg.Load.Draw, now); r != "" {
		why = append(why, "the load's draw measurement is "+r)
	}
	if c.pending && cmd.W() > confirmedFromW {
		why = append(why, fmt.Sprintf("the load's last change (%v W to %v W at %s) is unconfirmed",
			c.change.From.W(), c.change.To.W(), c.change.At.Format(time.RFC3339)))
	}
	return why
}

// limits judges the command against the load's hard limit, the site's import
// limit and the headroom under the lowest import cap in force, from the
// configuration and the check's own record alone (OBL-SAFETY-001.C15,
// OBL-SAFETY-001.C3). prevW is the level the load is taken to draw at least,
// from which the unconfirmed-change rule measures a raise. None reads the one-off request, so a command that follows one is judged
// like any other.
func (c *Check) limits(cfg core.Config, in core.Inputs, now time.Time, cmd core.Command, kept bool, prevW float64) []string {
	var out []string
	// DEF-HARD-LIMIT: the load's configured maximum draw.
	if cmd.W() > cfg.MaxW() {
		out = append(out, fmt.Sprintf("is above the load's configured maximum draw of %v W", cfg.MaxW()))
	}
	// DEC-CORE-PER-KIND-CONTROLLER: a command is one its load's kind can give,
	// judged from the configuration alone, not through the core's own check:
	// an on/off load is given an on/off instruction or a hold at off or its on
	// draw, nothing between, and a continuous load no on/off instruction.
	if !cmd.None() {
		switch cfg.Kind {
		case core.KindOnOff:
			if !(cfg.Load.OnW > 0) || cfg.Load.FloorW != cfg.Load.OnW {
				out = append(out, "is for an on/off load whose floor is not its on draw")
			}
			if (cmd.W() != 0 && cmd.W() != cfg.Load.OnW) || !(cmd.IsOnOff() || cmd.Keep()) {
				out = append(out, fmt.Sprintf("is not off or the on/off load's on draw of %v W as an on/off instruction or a hold", cfg.Load.OnW))
			}
		default:
			if cmd.IsOnOff() {
				out = append(out, "is an on/off instruction to a continuous load")
			}
		}
	}
	g := in.Site.Grid
	gridFresh := stale(g, cfg.Site.Grid, now) == ""
	// REQ-CAP-REDUCTION-001.C1: import may stay above the site's import limit
	// for no longer than the configured time.
	// A load joined with others is judged with them ([Join]).
	if since, fromW, due := c.overLimit(cfg, in, now, prevW); due && c.site == nil && cmd.W() > 0 && !(cmd.W() < fromW) {
		out = append(out, fmt.Sprintf("is neither off nor below the %v W in force when import went above the %v W import limit at %s, %s ago (cap time %s, import now %v W)",
			fromW, cfg.ImportLimitW, since.Format(time.RFC3339), now.Sub(since), cfg.CapTime, g.Value))
	}
	// REQ-RAISE-UNDER-CAP-001.C1, .C2: no rise or start into more than the
	// headroom the lowest import cap in force leaves.
	if capW := lowestCap(cfg.ImportLimitW, in.PeakCapW); capW > 0 && gridFresh && !kept && cmd.W() > prevW {
		if room := capW - g.Value; cmd.W()-prevW > room {
			out = append(out, fmt.Sprintf("raises the load from %v W by %v W, beyond the %v W headroom under the %v W import cap (import %v W)",
				prevW, cmd.W()-prevW, room, capW, g.Value))
		}
	}
	return out
}

// overLimit brings the check's record of the stretch above the site's import
// limit up to the tick, fromW being the command in force, and reports when it
// began, the command in force then, and whether a command is now judged by
// it: the latest reading is fresh and still above the limit, and the stretch
// has lasted at least the configured cap time. A stale reading changes
// nothing and judges nothing.
func (c *Check) overLimit(cfg core.Config, in core.Inputs, now time.Time, fromW float64) (time.Time, float64, bool) {
	g := in.Site.Grid
	if !(cfg.ImportLimitW > 0) || stale(g, cfg.Site.Grid, now) != "" {
		return c.over.since, c.over.fromW, false
	}
	if !(g.Value > cfg.ImportLimitW) {
		c.over = overStretch{}
		return time.Time{}, 0, false
	}
	if c.over.since.IsZero() {
		c.over = overStretch{since: g.Received, fromW: fromW}
	}
	// A load with no fresh measurement is counted as drawing nothing until it
	// has one.
	if !c.over.drawn && stale(in.LoadDraw, cfg.Load.Draw, now) == "" {
		c.over.drawW, c.over.drawn = drawnUnder(cfg, in, now, c.over.fromW), true
	}
	return c.over.since, c.over.fromW, now.Sub(c.over.since) >= cfg.CapTime
}

// drawnUnder is what a fresh measurement shows the load drawing under a
// command of w watts, and w where there is none.
func drawnUnder(cfg core.Config, in core.Inputs, now time.Time, w float64) float64 {
	if stale(in.LoadDraw, cfg.Load.Draw, now) != "" {
		return w
	}
	return math.Min(math.Max(in.LoadDraw.Value, 0), w)
}

// judgeFollowing brings the follow record up to the load's measurement.
func (c *Check) judgeFollowing(cfg core.Config, in core.Inputs, now time.Time) {
	if stale(in.LoadDraw, cfg.Load.Draw, now) != "" {
		return
	}
	response := cfg.Control.ResponseTime
	if cfg.Kind == core.KindOnOff {
		response = cfg.OnOff.ResponseTime
	}
	draw, f := in.LoadDraw, &c.follow
	if f.missed && draw.Value <= c.last.W()+f.marginW {
		f.missed = false
	}
	var waiting []askedCut
	for _, a := range f.asked {
		switch {
		case !draw.Received.After(a.at.Add(response)):
			waiting = append(waiting, a)
		case draw.Value > a.toW+a.marginW:
			f.missed, f.marginW = true, a.marginW
		}
	}
	f.asked = waiting
}

// noteCut records a reduction of the command in force to toW, to be judged.
func (c *Check) noteCut(cfg core.Config, in core.Inputs, now time.Time, toW float64) {
	c.follow.cutAt = now
	w := drawnUnder(cfg, in, now, c.last.W())
	if stale(in.LoadDraw, cfg.Load.Draw, now) == "" && w > toW {
		c.follow.asked = append(c.follow.asked,
			askedCut{at: now, toW: toW, marginW: math.Min(cfg.ToleranceW(), (w-toW)/2)})
	}
}

// lowestCap is the lowest non-zero of the caps, zero for none.
func lowestCap(caps ...float64) float64 {
	low := 0.0
	for _, w := range caps {
		if w > 0 && (low == 0 || w < low) {
			low = w
		}
	}
	return low
}

// lostOrRelinked is the check's own reading of a load lost by the loss rule
// or reporting on a link established anew since it last saw one, which is a
// lost stretch too (REQ-LINK-ESTABLISHMENT-001.C3); it records the link.
func (c *Check) lostOrRelinked(cfg core.Config, in core.Inputs, now time.Time) bool {
	relinked := !c.link.IsZero() && !in.Link.IsZero() && !in.Link.Equal(c.link)
	if !in.Link.IsZero() {
		c.link = in.Link
	}
	return relinked || lostLoad(cfg, in, now)
}

// lostLoad is the check's own reading of a lost load: it has never reported,
// its last report is stamped after now, or it is the configured loss bound
// old or older.
func lostLoad(cfg core.Config, in core.Inputs, now time.Time) bool {
	r := in.LastReport
	return r.IsZero() || r.After(now) || now.Sub(r) >= cfg.LossBound
}

// runs is the load's run state as the inputs show it, by the check's own
// reading of the one rule (DEC-LAYERED-PURE-DECISION-CORE): running when it
// reports running or a fresh draw is above the tolerance; stopped only when
// neither holds and it reports stopped, a fresh draw is below the tolerance,
// or it is unavailable; otherwise unknown.
func runs(cfg core.Config, in core.Inputs, now time.Time) protect.Found {
	fresh := stale(in.LoadDraw, cfg.Load.Draw, now) == ""
	drawing := fresh && in.LoadDraw.Value > cfg.ToleranceW()
	switch {
	case in.RunState == protect.Running || drawing:
		return protect.Running
	case in.RunState == protect.Stopped || fresh || !in.Available:
		return protect.Stopped
	}
	return protect.Unknown
}

// learn brings the check's run record up to the tick's observed run state,
// obs, level-wise on every tick, never only on a change of what was last
// observed (DEC-LAYERED-PURE-DECISION-CORE). At the first decision it assumes
// the most restrictive state; a load whose state was unknown is known once it
// is observed. After that the record is reconciled with the observation: a
// load observed running that the record holds stopped, with no stop commanded
// that it has yet to follow, has started by itself; one observed stopped that
// the record holds running has stopped by itself, counted at once, once the
// observation postdates its response time after the start last commanded. A
// faulted load, and an unavailable one not observed running, is observed
// stopped at once.
func (c *Check) learn(cfg core.Config, in core.Inputs, obs protect.Found, now time.Time) {
	r := &c.run
	if obs != protect.Unknown {
		r.seen = obs
	}
	if !r.begun {
		running, ok := obs == protect.Running, obs != protect.Unknown
		if c.last.W() > 0 && !c.last.Keep() { // commanded before the first decision
			running, ok = true, true
		}
		r.begun, r.begunAt, r.startedAt, r.stoppedAt = true, now, now, now
		r.known, r.running = ok, running
	}
	if c.lapsed && obs == protect.Unknown {
		// Back from a lost stretch, run state unknown: taken as having both
		// just started and just stopped, its counted stops kept.
		r.known, r.running, r.startedAt, r.stoppedAt, r.seen = false, false, now, now, protect.Unknown
		r.byItself = false
		return
	}
	at := in.LastReport
	if stale(in.LoadDraw, cfg.Load.Draw, now) == "" {
		at = in.LoadDraw.Received
	}
	settled := r.startSent.IsZero() || at.After(r.startSent.Add(cfg.ResponseTime()))
	if in.Fault || !in.Available && obs != protect.Running {
		obs, settled = protect.Stopped, true
	}
	switch {
	case obs == protect.Unknown:
	case !r.known:
		r.known, r.running, r.byItself = true, obs == protect.Running, false
	case obs == protect.Running && !r.running && !r.stopSent:
		r.running, r.startedAt = true, now // byItself is consumed by the caller, on this sighting
	case obs == protect.Stopped && r.running && settled:
		r.byItself = !r.stopSent // also after a fault or an unplug: OBL-SAFETY-001.C13
		r.stops = append(r.stops, now)
		r.running, r.stoppedAt, r.startSent = false, now, time.Time{}
	}
	if obs == protect.Stopped && !r.running {
		r.stopSent = false
	}
}

// protections judges the command against the load's declared protections from
// the check's own run record, then records any start or stop it makes. While
// the check knows neither whether the load runs, a command to run is judged as
// a start and one to be off as a stop. A command kept (see [Check.judge]) makes
// neither. A command is a stop only from a previous command to run (prevOn)
// and a start only from one to be off, so a load that stopped or started by
// itself is neither stopped nor started by the command in force. A load its
// inputs show unavailable, with no fresh draw showing it still running (obs),
// has stopped by itself: a command to off is not judged, and the stop is
// counted.
func (c *Check) protections(cfg core.Config, in core.Inputs, now time.Time, cmd core.Command, kept, prevOn, resume bool,
	obs protect.Found) []string {
	if kept {
		return nil
	}
	d, r := cfg.Load.Protections, &c.run
	var out []string
	on := cmd.W() > 0
	stop := !on && (!r.known || r.running && prevOn)
	// Unavailable and not seen running: it has left its running state by
	// itself, not been stopped by the system, because unavailable means it
	// cannot take power (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING); so no
	// third exception to its protections, and the stop counts.
	if stop && !in.Available && obs != protect.Running {
		r.stops = append(r.stops, now)
		r.known, r.running, r.stoppedAt, r.byItself = true, false, now, false
		return nil
	}
	start := on && (resume || !r.known || !r.running && !prevOn)
	if stop && !c.excused(cfg, in, now) {
		if on := now.Sub(r.startedAt); on < d.MinOn {
			out = append(out, fmt.Sprintf("stops the load %s after it started, inside its declared minimum on time of %s", on, d.MinOn))
		}
		if d.MaxStops > 0 {
			n := 0
			for _, t := range r.stops {
				if now.Sub(t) < d.StopPeriod {
					n++
				}
			}
			if now.Sub(r.begunAt) < d.StopPeriod {
				n += d.MaxStops // the stops before the first decision are unknown
			}
			if n >= d.MaxStops {
				out = append(out, fmt.Sprintf("stops the load beyond its declared limit of %d stops in %s (%d counted)", d.MaxStops, d.StopPeriod, n))
			}
		}
	}
	if start {
		if off := now.Sub(r.stoppedAt); off < d.MinOff {
			out = append(out, fmt.Sprintf("starts the load %s after it stopped, inside its declared minimum off time of %s", off, d.MinOff))
		}
	}
	switch {
	case stop && r.running:
		r.stops = append(r.stops, now)
		r.running, r.stoppedAt, r.stopSent, r.startSent, r.byItself = false, now, true, time.Time{}, false
	case start && (resume || !r.running):
		r.running, r.startedAt, r.stopSent, r.startSent, r.byItself = true, now, false, now, false
	}
	if stop || start {
		r.known = true
	}
	return out
}

// excused reports whether a stop is one of the two the protections give way
// to: the site's import, fresh by the check's own reading, above the site's
// import limit, or a load that reports a fault.
func (c *Check) excused(cfg core.Config, in core.Inputs, now time.Time) bool {
	g := in.Site.Grid
	return in.Fault || cfg.ImportLimitW > 0 && stale(g, cfg.Site.Grid, now) == "" && g.Value > cfg.ImportLimitW
}

// lose records that the load is lost. DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING,
// DEC-DEVICES-OWN-THEIR-FAIL-SAFE: the command the load held stops holding
// when its link is lost, since its own fail-safe then commands it. So the
// check's record of the command in force is voided here, once: from now on
// no command of the system's holds at the load (off), and no change from
// before the loss awaits confirmation or stands confirmed. The first command
// after the return is then a change from off, recorded as such, so no draw
// measured before it confirms a later raise (OBL-SAFETY-001.C2).
func (c *Check) lose() {
	c.last, c.change, c.pending, c.lapsed = core.Command{}, Change{}, false, true
	c.follow.asked = nil
	c.run.stopSent, c.run.startSent, c.run.byItself = false, time.Time{}, false
}

// record records cmd as sent at the given time and in force at the load. A
// change from the command in force awaits confirmation; a resume is a change
// from off.
func (c *Check) record(cmd core.Command, at time.Time, resume bool) {
	if cmd != c.last || resume { // a resume is a change from off
		c.change = Change{At: at, From: c.last, To: cmd}
		if resume {
			c.change.From = core.Command{}
		}
		c.pending = true
	}
	c.last, c.sent = cmd, cmd
	c.lapsed = false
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
