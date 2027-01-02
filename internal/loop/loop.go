// Package loop is the control mode's control loop: the one place the clock and
// the inputs are read. It runs the pure decision core for every load on each
// new site measurement, and on a timer with no inputs arriving, within the
// configured decision bound (REQ-DECISION-TIMING-001); it hands each
// decision's commands to the loads only through the one load interface and
// its gate, and writes what the gate passed back into the core's state
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE). A gap in deciding longer than
// the bound is reported as a stall of the system, and while it lasts no
// command is sent, so each load's own fail-safe takes over (OBL-SAFETY-001.C4).
package loop

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/allocate"
	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/onoff"
	"github.com/Resident-X/solcharge/internal/core/plain"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/state"
)

// Step is the decision step for one load, and what is told what the load
// received.
type Step interface {
	// Decide is the decision step.
	Decide(cfg core.Config, in core.Inputs, prev core.State, now time.Time) (core.Decision, core.State)
	// Passed is told the command the gate passed for the decision just
	// taken, and whether it went as a resume.
	Passed(cfg core.Config, in core.Inputs, now time.Time, cmd core.Command, resume bool)
	// Dropped is told the decision just taken was too late and sent nothing.
	Dropped()
}

// Core is the decision core as the control mode's decision step.
type Core struct{}

// Decide is the decision core's decision step, with the clock and inputs
// injected (DEC-LAYERED-PURE-DECISION-CORE).
func (Core) Decide(cfg core.Config, in core.Inputs, prev core.State, now time.Time) (core.Decision, core.State) {
	return core.Decide(cfg, in, prev, now)
}

// Passed needs nothing: the loop writes the command back into the core's
// state itself.
func (Core) Passed(core.Config, core.Inputs, time.Time, core.Command, bool) {}

// Dropped needs nothing.
func (Core) Dropped() {}

// Options are what a loop runs on.
type Options struct {
	Clock clock.Clock
	// Loads is the control mode's own handle on the one load interface.
	Loads *load.Path
	// Log is where the stall is reported, one line as it begins and one as it
	// ends, for the installer on the host.
	Log io.Writer
	// Steps gives a load's decision step; nil gives the core for every load.
	Steps func(load string) Step
	// CheckedAt, where set, is when the named load's latest passed
	// commissioning check ended, zero for none: an observed step kept from
	// before it is not restored.
	CheckedAt func(load string) time.Time
	// Passes judges, at each decision, whether a load has a commissioning pass
	// that covers its current device and configuration
	// (REQ-COMMISSIONING-VALIDITY-001). Nil covers none, so no load is
	// started or raised.
	Passes load.Coverage
	// StateDir is the directory of the one state file the energy totals are
	// kept in; empty keeps them for the run only, as the simulation mode
	// does (DEC-STATE-IN-ONE-ATOMIC-FILE). WriteInterval is how often they
	// are written, and MaxUnaccounted the length of the list of intervals no
	// device meter covered.
	StateDir       string
	WriteInterval  time.Duration
	MaxUnaccounted int
	// MaxSessions is the length of the history of ended sessions.
	MaxSessions int
	// OnWrite, where set, is told the outcome of each write of the state
	// file, from the writer's own goroutine.
	OnWrite func(error)
	// Observe, where set, is handed what each decision saw and decided, for
	// the home-automation view. It must only enqueue and return: deciding
	// never waits on it (OBL-SAFETY-001.C11).
	Observe func(Observation)
	// Write, where set, writes the state file in place of [state.Write]: the
	// seam by which a scenario gives the writer slow, blocked or failing
	// storage. Nil writes the file as the program does.
	Write func(dir string, f state.File) error
	// Passed, where set, is handed each decision's commands as the gate
	// passed them, with the snapshot they were judged on, after the gate and
	// before the next decision: the running system's finisher of a check the
	// limits cut short watches them and commands nothing
	// (REQ-COMMISSIONING-CHECK-001.C11). It runs inside the decision, so it
	// must not block (OBL-SAFETY-001.C11).
	Passed func(snap load.Snapshot, issued []load.Issued, passed []load.Passed)
	// ConfigFile is the installation configuration file the system runs on,
	// named in the report of an uncommissioned load.
	ConfigFile string
	// Retrying is set by a run that tries a failed commissioning check again
	// itself, the simulation, and is whether it still will. With it set no
	// command is named for an uncommissioned load
	// (DEC-SIMULATE-COMMISSIONS-EACH-SIMULATED-DEVICE); nil in the control mode.
	Retrying func() bool
	// MaxAlerts is the length of the history of cleared alerts, the oldest
	// dropped first (REQ-HA-ALERTS-001.C3); zero keeps none.
	MaxAlerts int
	// Policy, where set, is the standing policy the loop starts from, in place
	// of the installation configuration's: the owner's last accepted change,
	// read back from the state file (DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET).
	Policy *config.Policy
}

// Observation is what one decision saw, as the home-automation view shows it.
type Observation struct {
	// At is the decision's time.
	At time.Time
	// Cfg is the site's configuration the decision judged freshness by.
	Cfg site.Config
	// Real is the site's measurements as the site source gave them, and
	// Control the site's measurements as the decision used them; the grid
	// figure control decided on is Control.Grid. The two are the same
	// figures until a simulated draw is added to the real grid.
	Real, Control site.Inputs
	// Loads is every load, in the installation's order.
	Loads []LoadView
	// Site is the site's energy totals as the ledger holds them: the energy
	// exported while a demand could have absorbed it is in its losses.
	Site core.Totals
	// Today is every standing demand and scheduled forced run in the one
	// priority order, with what it will do today, worked out once by the
	// decision.
	Today []TodayDemand
}

// LoadView is what one decision saw of one load.
type LoadView struct {
	Name string
	// Draw is the load's own measured draw, with the bounds it is judged by.
	Draw   site.Reading
	Bounds site.Bounds
	// Lost is whether the decision carries the lost condition, and Linked
	// whether the load's report has a link.
	Lost, Linked bool
	// Reason is the decision's reason for the load's command in plain words:
	// its binding constraint, and what governs it by its standing demands.
	Reason string
	// Progress is the demand the decision served and how far it has come
	// (REQ-HA-LOAD-PROGRESS-001), worked out once by the decision.
	Progress Progress
	// Energy is the load's energy for the local day so far and in total, in
	// the three classes with their cost and losses, as the ledger holds it.
	Energy core.Totals
	// Open is the load's session in progress, nil for none, and Sessions its
	// recent ended sessions, the newest last.
	Open     *core.Session
	Sessions []core.Session
	// Outcomes are the load's recent deadline occurrences that ended, the
	// newest last, in the site's zone.
	Outcomes []deadline.Record
	// State is what the load is doing, in one word (core.StateOf).
	State string
	// StopHeld and ForcedHeld are whether a one-off stop or forced run is in
	// force on the load at this decision.
	StopHeld, ForcedHeld bool
	// Alerts are the load's active alerts, in the order raised
	// (REQ-HA-ALERTS-001).
	Alerts []Alert
}

// Stall is the loop's record of its latest stall: a gap in deciding longer
// than the bound.
type Stall struct {
	// Active is whether it lasts now.
	Active bool
	// Began is when the gap began: the last decision taken within the bound
	// before it.
	Began time.Time
	// Ended is the first decision taken within the bound again, and Lasted
	// how long the gap lasted; both zero while it is active.
	Ended  time.Time
	Lasted time.Duration
}

// Loop is one control loop.
type Loop struct {
	o Options
	// bound is the decision bound: a decision follows each new site
	// measurement, and each time-dependent condition falling due, within it.
	// It is the load interface's own, so the gate's deadlines and the loop's
	// age check, stall and timers use one value (REQ-DECISION-TIMING-001).
	bound time.Duration

	mu     sync.Mutex // one decision at a time
	states map[string]core.State
	ledger core.Ledger                              // the energy ledger, held in memory between decisions
	conds  map[string]map[load.ConditionKind]string // each load's conditions as last reported
	uncomm map[string]bool                          // the loads last reported uncommissioned
	// noProg is each load's spell of drawing as commanded with a fresh trusted
	// progress reading, for the no-progress alert (REQ-NO-PROGRESS-001.C1).
	noProg map[string]noProgressSpell
	// checking is the loads last reported under a commissioning check.
	checking map[string]bool
	// failedCheck is, for each load whose latest check did not pass, what it
	// found, carried in the load's report until the next check ends.
	failedCheck map[string]string
	// fmu guards failedCheck alone, so the finisher, called inside a decision,
	// can tell the loop how a check now stands without waiting on mu.
	fmu   sync.Mutex
	steps map[string]Step
	alloc allocate.State           // the allocator's memory between decisions
	lastD map[string]core.Decision // each load's latest decision, for what holds it
	// gives is, per load, the surplus-drawn power it would give up for a forced
	// run, as the last allocation found it.
	gives map[string]float64
	// keeps is, per satisfied load, the part of its minimum offer it is not
	// drawing, which a forced run does not withdraw.
	keeps map[string]float64
	// offeredMost is, for each deadline load, whether its command is the most,
	// or came down from there by the underdraw headroom alone, for how the learner
	// judges its draw.
	offeredMost map[string]bool
	// reqs is each load's request book: the one-off requests in force on it,
	// kept in the state file across a restart (REQ-ONE-OFF-LIFETIME-001.C2).
	reqs    map[string]request.Book
	tick    clock.Timer
	stopped bool

	// standing is each load's standing demands, and windows the record of each
	// one's occurrences, kept in the state file across a restart
	// (REQ-WINDOW-ENERGY-001); a load with no standing demands has neither.
	standing map[string][]demand.Entry
	windows  map[string]*demand.Tracker
	// learners and books are, for each load with a deadline demand, what is
	// known of its rate towards its targets and its deadline occurrences, kept
	// in the state file across a restart (REQ-TIME-TO-TARGET-001.C3,
	// REQ-DEADLINE-OUTCOME-001).
	learners map[string]*deadline.Learner
	// links is each load's link as the learner last saw it.
	links map[string]time.Time
	// most is the most and the step each load could be commanded at its last
	// decision, at the voltage that decision's command was reckoned at.
	most  map[string]commandable
	books map[string]*deadline.Book
	// house is the site's house load over houseOver
	// (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
	house     houseLoad
	houseOver time.Duration
	// held is the level a site limit holds each load at.
	held map[string]float64
	// deadlined is the loads whose learned rate and deadline occurrences are
	// kept in the state file: those with a standing target demand and those
	// a one-off deadline has been asked of. Every load is planned toward a
	// one-off deadline, but a load with none keeps nothing for it.
	deadlined map[string]bool
	// progress is each load's latest demand and its progress, worked out by
	// the decision for the view.
	progress map[string]Progress
	// stretches is each load's run of drawing and progress, for the expected completion shown.
	stretches map[string]*deadline.Stretch
	// today is each load's standing demands' plan for today, worked out by the
	// decision.
	today map[string][]TodayDemand
	// saved is what the state file kept of each on/off load's learned draw,
	// read once at the start; learnedNow is what is kept now, by load.
	saved      map[string]onoff.Saved
	learnedNow map[string]onoff.Saved
	// observed is each load's observed step as kept now.
	observed map[string]observedStep

	saver   *state.Writer // writes the energy section; nil keeps totals for the run only
	lastPut time.Time     // when the energy section was last handed to the saver

	pmu       sync.Mutex // the persistence record; never held while deciding
	restarted time.Time  // when counting restarted from zero, until a write succeeds
	failing   bool       // whether a write failure has been reported and not cleared

	// alerts is the alert record, under its own lock, never held while deciding.
	alerts alertBook

	// holds is which one-off requests are in force on each load, under its own
	// lock so the request intake reads it without waiting on a decision
	// (OBL-SAFETY-001.C11).
	hmu   sync.Mutex
	holds map[string][]request.Kind

	smu   sync.Mutex // the stall record; never held while deciding
	last  time.Time  // the last decision taken within the bound
	began time.Time  // when the decision in progress began; zero while none is
	stall Stall
	watch clock.Timer
	log   *reporter
}

// New is a loop on the given options; it decides nothing until started.
func New(o Options) *Loop {
	l := &Loop{o: o, bound: o.Loads.DecisionBound(), states: map[string]core.State{}, steps: map[string]Step{},
		conds: map[string]map[load.ConditionKind]string{}, uncomm: map[string]bool{}, noProg: map[string]noProgressSpell{}, checking: map[string]bool{}, failedCheck: map[string]string{}, log: newReporter(o.Log),
		lastD:       map[string]core.Decision{},
		gives:       map[string]float64{},
		keeps:       map[string]float64{},
		offeredMost: map[string]bool{},
		houseOver:   o.Loads.Tuning().HouseLoadMeanTime,
		held:        map[string]float64{},
		reqs:        map[string]request.Book{},
		holds:       map[string][]request.Kind{},
		learnedNow:  map[string]onoff.Saved{},
		observed:    map[string]observedStep{}}
	l.ledger.MaxUnaccounted, l.ledger.MaxSessions = o.MaxUnaccounted, o.MaxSessions
	l.alerts.max = o.MaxAlerts
	l.standing, l.windows = map[string][]demand.Entry{}, map[string]*demand.Tracker{}
	l.learners, l.books, l.deadlined = map[string]*deadline.Learner{}, map[string]*deadline.Book{}, map[string]bool{}
	l.links, l.most = map[string]time.Time{}, map[string]commandable{}
	l.progress = map[string]Progress{}
	l.stretches = map[string]*deadline.Stretch{}
	l.today = map[string][]TodayDemand{}
	for _, n := range o.Loads.Names() {
		es := o.Loads.StandingDemands(n)
		if o.Policy != nil {
			es = o.Policy.DemandsOf(n)
		}
		if len(es) > 0 {
			l.standing[n], l.windows[n] = es, &demand.Tracker{}
		}
		// Every load is planned toward a deadline, since a one-off deadline can
		// be asked of any load (DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION).
		l.learners[n], l.books[n] = &deadline.Learner{}, &deadline.Book{}
		// A target with no deadline is predicted by the same learned rate, so a
		// load with any target demand keeps its rate (REQ-HA-LOAD-PROGRESS-001.C2).
		l.deadlined[n] = slices.ContainsFunc(l.standing[n], func(e demand.Entry) bool {
			return e.HasDeadline || (e.Kind == demand.KindDemand && e.TargetWh > 0)
		})
	}
	if o.StateDir != "" {
		l.restoreWindows()
		l.restoreDeadlines()
		l.restoreRequests()
		l.restore()
		l.saver = state.NewNotifyingWriterWith(o.StateDir, o.Write, l.written)
	}
	for _, n := range o.Loads.Names() {
		var s Step = Core{}
		if o.Steps != nil {
			s = o.Steps(n)
		}
		l.steps[n] = s
	}
	return l
}

// WritePending reports whether state handed to the state file's writer is not
// yet written ([state.Writer.Pending]); false where the loop keeps no state
// file. It is a count-only view for a test that moves a virtual clock
// (PER-MAINTAINER-001.C2); it changes nothing the loop does.
func (l *Loop) WritePending() bool { return l.saver != nil && l.saver.Pending() }

// Bound is the decision bound the loop decides within: the load interface's
// own ([load.Interface.DecisionBound]).
func (l *Loop) Bound() time.Duration { return l.bound }

// Start takes the first decision and keeps deciding. The gap in deciding is
// measured from the start, so a first decision that never completes is a
// stall too.
func (l *Loop) Start() {
	l.smu.Lock()
	l.last = l.o.Clock.Now()
	l.watch = l.o.Clock.AfterFunc(l.bound+time.Millisecond, l.watchdog)
	l.smu.Unlock()
	l.decide()
}

// Stop stops deciding and reporting.
func (l *Loop) Stop() {
	l.mu.Lock()
	l.stopped = true
	if l.tick != nil {
		l.tick.Stop()
	}
	l.mu.Unlock()
	l.smu.Lock()
	if l.watch != nil {
		l.watch.Stop()
	}
	l.smu.Unlock()
	if l.saver != nil {
		_ = l.saver.Close() // each failure was reported as it happened
	}
	l.log.close()
}

// Measured is told a new site measurement has arrived at the load
// interface's site source, and decides on it at once, without waiting for the
// timer (REQ-DECISION-TIMING-001.C1). The measurement itself is read from that
// source into the decision's snapshot, never handed over here.
func (l *Loop) Measured() { l.decide() }

// RequestsSection is the section of the state file the one-off requests in
// force are kept in, by load name, beside the sections of other records
// (DEC-STATE-IN-ONE-ATOMIC-FILE).
const RequestsSection = "one-off-requests"

// Request hands one load a one-off request and decides on it at once
// (REQ-REQUEST-PROMPTNESS-001.C2). It goes through the load's request book,
// whose one validation names every problem it finds; a refused request changes
// nothing, neither the book nor what the load is commanded. The bounds the
// installation configuration and the standing policy set are the caller's
// (DEC-REQUEST-AUTHORITY-FROM-HOME-AUTOMATION). A request is judged against
// the session the energy record holds, so it survives a restart with it.
func (l *Loop) Request(name string, r request.Request) error {
	l.mu.Lock()
	book, err := l.admit(name, r)
	if err != nil {
		l.mu.Unlock()
		return err
	}
	l.reqs[name] = book
	l.noteHeld(name)
	// A target with no deadline is predicted by the load's learned rate, as a
	// standing one is, so the load keeps its rate across a restart
	// (REQ-HA-LOAD-PROGRESS-001.C2).
	if !r.By.IsZero() || r.Kind == request.Goal {
		l.deadlined[name] = true
	}
	// The session the request was made in is in the energy record by the time
	// the request is: that record is handed to the writer with this decision.
	l.lastPut = time.Time{}
	l.keepRequests()
	l.mu.Unlock()
	l.decide()
	return nil
}

// CheckRequest says what [Loop.Request] would answer to the request, naming
// every problem the request rules find, and changes nothing: not the load's
// requests, not its command.
func (l *Loop) CheckRequest(name string, r request.Request) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, err := l.admit(name, r)
	return err
}

// admit is the one admission of a request: the load must exist and not be
// held by a commissioning check, which alone commands it, and the load's
// request book must take the request. It returns the book with the request,
// leaving the loop's own as it was. The caller holds mu.
func (l *Loop) admit(name string, r request.Request) (request.Book, error) {
	if !slices.Contains(l.o.Loads.Names(), name) {
		return request.Book{}, fmt.Errorf("there is no load %q to make the request of", name)
	}
	if l.o.Loads.Claimed(name) {
		return request.Book{}, fmt.Errorf("the load %q is being checked for commissioning. The check alone commands it. Ask again once the check has ended", name)
	}
	snap := l.o.Loads.Snapshot()
	cfg, now := snap.Config(name), snap.Time()
	sess, _ := l.sessionAt(name, cfg, snap.Inputs(name), now)
	return l.reqs[name].Set(r, now, sess, !cfg.Load.AlwaysAvailable, cfg.Load.Conversion())
}

// Withdraw ends the request of one kind on the named load, and no other, and
// decides at once. Withdrawing a kind none holds changes nothing.
func (l *Loop) Withdraw(name string, kind request.Kind) error {
	l.mu.Lock()
	if !slices.Contains(l.o.Loads.Names(), name) {
		l.mu.Unlock()
		return fmt.Errorf("there is no load %q to withdraw the request of", name)
	}
	l.reqs[name] = l.reqs[name].Withdraw(kind)
	l.noteHeld(name)
	l.keepRequests()
	l.mu.Unlock()
	l.decide()
	return nil
}

// sessionAt is the load's session at now as the energy record will hold it
// after this decision, with the load's delivered total: the record's open
// session stepped by the load's availability, the same step the record takes,
// so a request's session and the session record agree in the same decision.
// A lost load keeps its session as it is, and one declared always available
// has none (REQ-SESSION-RECORD-001.C1). The caller holds mu.
func (l *Loop) sessionAt(name string, cfg core.Config, in core.Inputs, now time.Time) (s request.Session, ended bool) {
	if !cfg.Load.AlwaysAvailable {
		open := l.ledger.Open[name]
		s = request.Session{Start: open.Start, AbsentSince: open.AbsentSince}
		if !cfg.Lost(in, now) {
			s, ended = s.Step(in.Available, cfg.SessionAbsence, now)
		}
	}
	s.TotalWh = l.ledger.Loads[name].Total.Sum()
	return s, ended
}

// requestsAt brings the load's request book to now, keeping the book without
// the requests that lapsed, and gives the decision's inputs what it says: the
// stop or forced run in force, the one-off target and the override the
// standing demands are resolved with. The caller holds mu.
func (l *Loop) requestsAt(name string, in core.Inputs, cfg core.Config, lv levelReading, now time.Time) (core.Inputs, demand.Override) {
	sess, ended := l.sessionAt(name, cfg, in, now)
	book, v := l.reqs[name].At(now, l.o.Loads.Zone(), sess, ended, cfg.Load.Conversion())
	if len(v.Lapsed) > 0 {
		l.reqs[name] = book
		for _, lp := range v.Lapsed {
			l.log.say("load %s: the one-off %s ended: %s", name, lp.Kind.Words(), lp.Why)
		}
		l.keepRequests()
	}
	l.noteHeld(name)
	return requested(in, v), l.overrideOf(name, v, sess, cfg, lv)
}

// requested is the decision's inputs carrying what the view of the load's
// one-off requests says.
func requested(in core.Inputs, v request.View) core.Inputs {
	in.Request = core.Request{}
	switch v.Command {
	case request.Stop:
		in.Request = core.Request{Kind: core.RequestStop, Ends: v.Ends, EndsAt: v.EndsAt}
	case request.Forced:
		in.Request = core.Request{Kind: core.RequestForced, W: v.W, Ends: v.Ends}
	}
	in.OneOff = v.Target
	return in
}

// overrideOf is the one-off target the requests' view holds, as the standing
// demands are resolved with it. The caller holds mu.
func (l *Loop) overrideOf(name string, v request.View, sess request.Session, cfg core.Config, lv levelReading) demand.Override {
	if !v.Target.Set() {
		return demand.Override{}
	}
	// A target counts the session's energy, or for a load with no sessions the
	// energy since it was set (DEF-SESSION).
	delivered := max(sess.TotalWh-v.Target.BaseWh, 0)
	if !cfg.Load.AlwaysAvailable {
		delivered = l.ledger.Open[name].EnergyWh()
	}
	// A charge level the load reports replaces the estimate from delivered
	// energy (REQ-CHARGE-LEVEL-TARGET-001.C2).
	if lv.Ok && v.Target.ByLevel {
		delivered = deliveredAtLevel(v.Target, lv.Pct)
	}
	return demand.Override{TargetWh: v.Target.Wh, DeliveredWh: delivered, Text: v.Target.Text, Ends: v.TargetEnds,
		By: v.Target.By, Since: v.Target.Since}
}

// keepRequests hands the requests in force to the state file's writer, off the
// decision path, whenever a request is accepted, withdrawn or lapses. The
// caller holds mu.
func (l *Loop) keepRequests() {
	if l.saver == nil {
		return
	}
	held := map[string]request.Book{}
	for n, b := range l.reqs {
		if len(b.Requests()) > 0 {
			held[n] = b
		}
	}
	if err := l.saver.PutSection(RequestsSection, held); err != nil {
		l.written(err)
	}
}

// restoreRequests resumes each load's requests from the state file, so a
// request in force at a restart is in force afterwards to its own session, end
// or energy, and one that ended during the outage lapses at the first decision
// (REQ-ONE-OFF-LIFETIME-001.C2). A record that is unreadable starts with no
// requests and says so once, so each load falls back to its demands and is
// never raised.
func (l *Loop) restoreRequests() {
	f, err := state.Read(l.o.StateDir)
	if err != nil {
		return
	}
	var raw map[string]json.RawMessage
	ok, err := f.Get(RequestsSection, &raw)
	if err != nil {
		l.log.say("the one-off requests are lost: %v; every load goes on from its demands", err)
		return
	}
	if !ok {
		return
	}
	var bad []string
	snap := l.o.Loads.Snapshot()
	for _, n := range l.o.Loads.Names() {
		data, has := raw[n]
		if !has {
			continue
		}
		var b request.Book
		if err := json.Unmarshal(data, &b); err != nil {
			bad = append(bad, n)
			continue
		}
		// A request of a load with sessions that names none has no session to
		// lapse with, so it would never end.
		if !snap.Config(n).Load.AlwaysAvailable && slices.ContainsFunc(b.Requests(), func(r request.Request) bool { return r.Session.IsZero() }) {
			bad = append(bad, n)
			continue
		}
		l.reqs[n] = b
		l.noteHeld(n)
		for _, r := range b.Requests() {
			if !r.By.IsZero() || r.Kind == request.Goal {
				l.deadlined[n] = true
			}
		}
	}
	if len(bad) > 0 {
		l.log.say("the one-off requests of %s could not be read back; each goes on from its demands", strings.Join(bad, ", "))
	}
}

// Keep hands the state file's writer the content one section is to hold, off
// the decision path: the running system, never a command, writes what the
// commissioning check found (DEC-STATE-IN-ONE-ATOMIC-FILE). It reports a
// failure to write and gives it; a loop that keeps no state file gives an error.
func (l *Loop) Keep(section string, v any) error {
	if l.saver == nil {
		return errNoStateFile
	}
	err := l.saver.PutSection(section, v)
	if err != nil {
		l.written(err)
	}
	return err
}

// ReasonUnderCommissioning is the reason a load's report gives for as long as
// a commissioning check holds it (REQ-COMMISSIONING-CHECK-001.C6).
const ReasonUnderCommissioning = "under commissioning: only the check commands it until the check ends"

// CheckEnded tells the loop how a load's latest commissioning check ended: the
// failure it found, empty for a pass. The load's report carries a failure until
// the next check ends (REQ-COMMISSIONING-CHECK-001.C3).
func (l *Loop) CheckEnded(name, failure string) {
	l.fmu.Lock()
	defer l.fmu.Unlock()
	if failure == "" {
		delete(l.failedCheck, name)
		return
	}
	l.failedCheck[name] = failure
}

// failure is what the load's latest commissioning check found, empty where it
// passed or none has ended.
func (l *Loop) failure(name string) string {
	l.fmu.Lock()
	defer l.fmu.Unlock()
	return l.failedCheck[name]
}

// notPassed says, in a run that tries a failed check again itself, that a
// load's check has not passed, and that it will be tried again while it will.
func (l *Loop) notPassed(name string) string {
	words := plain.Sentences(name+" has not passed its commissioning check", "It is not started or raised until it passes")
	if l.o.Retrying() {
		words = plain.Sentences(words, "The check will be tried again")
	}
	return words
}

var errNoStateFile = errors.New("the loop keeps no state file")

// Stall is the loop's latest stall, for later readers.
func (l *Loop) Stall() Stall {
	l.smu.Lock()
	defer l.smu.Unlock()
	return l.stall
}

// interval is how long the loop waits, with no inputs arriving, before it
// decides again: half the bound, so a time-dependent condition takes effect
// within the bound of falling due (REQ-DECISION-TIMING-001.C2), and the
// watchdog, at the bound, never mistakes the wait for a stall.
func (l *Loop) interval() time.Duration { return l.bound / 2 }

// pending is one load's decision awaiting the gate.
type pending struct {
	name string
	cfg  core.Config
	in   core.Inputs
	prev core.State
	d    core.Decision
	next core.State
	// claimed is whether a commissioning check holds the load: the check alone
	// commands it, so the loop issues it nothing.
	claimed bool
}

// decide takes one decision for every load and hands its commands to them
// through the gate, unless it was taken too late to act on.
func (l *Loop) decide() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return
	}
	// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: every load's report and the
	// site's measurements are read once, into the one snapshot the core and
	// the gate both judge; the decision's time is the time the interface's
	// clock read it at.
	snap := l.o.Loads.Snapshot()
	now := snap.Time()
	l.smu.Lock()
	l.began = now
	l.smu.Unlock()
	defer func() {
		l.smu.Lock()
		l.began = time.Time{}
		l.smu.Unlock()
	}()
	names := l.o.Loads.Names()
	ps, overrides := make([]pending, 0, len(names)), make([]demand.Override, 0, len(names))
	for _, n := range names {
		p := pending{name: n, cfg: snap.Config(n), in: l.judgedInputs(n, snap), prev: l.foldChecked(n, snap), claimed: l.o.Loads.Claimed(n)}
		// The inputs carry the load's accepted one-off request, if any.
		var ov demand.Override
		p.in, ov = l.requestsAt(n, p.in, p.cfg, l.reportedLevel(n, snap, p.cfg, now), now)
		ps, overrides = append(ps, p), append(overrides, ov)
	}
	// Every load's records are brought up to date before any load is planned,
	// so the one outlook reads them as a look ahead after this decision does.
	l.observeHouse(snap, ps, now)
	all := make([]shown, 0, len(ps))
	for i := range ps {
		p := &ps[i]
		l.observeRecords(*p, snap, overrides[i], now)
		all = append(all, shown{name: p.name, cfg: &p.cfg, in: &p.in, prev: &p.prev, ov: overrides[i], entries: l.standing[p.name]})
	}
	look := l.outlook(snap, all, now)
	for i := range ps {
		p := &ps[i]
		p.in = l.withStanding(p.name, snap, p.in, p.prev, p.cfg, now, overrides[i], look)
		l.progress[p.name] = l.progress[p.name].underRequest(p.in.Request)
	}
	// REQ-NO-OVERSTATED-SURPLUS-001.C2: a site measurement taken while any
	// other load was mid-change justifies no start or raise, so each load's
	// decision is given the others as held from earlier ticks.
	if len(ps) > 1 {
		for i := range ps {
			for j := range ps {
				if i != j {
					ps[i].in.Others = append(ps[i].in.Others, ps[j].cfg.OtherOf(ps[j].prev))
				}
			}
		}
	}
	// The cross-load allocator hands each load what it may draw before the
	// per-load decisions, and the ledger its rank and group
	// (DEC-LAYERED-PURE-DECISION-CORE).
	order, giveWay := l.allocate(snap, ps, now)
	var issued []load.Issued
	var sent []int // the loads the loop issues a command to, by place in ps
	l.decideShared(ps, giveWay, now)
	l.oneChange(ps, order, now)
	for i, p := range ps {
		// DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM: a load under a
		// check is commanded only by the check; its draw is still counted
		// like any other's, in the snapshot and the allocation.
		l.underCheck(p.name, p.claimed)
		if p.claimed {
			l.steps[p.name].Dropped()
			continue
		}
		issued = append(issued, load.Issued{Load: p.name, Command: load.FromCore(p.d.Command), Binding: p.d.Binding})
		sent = append(sent, i)
		if r, ok := snap.Report(p.name); ok {
			l.conditions(p.name, r.Conditions)
			l.commissioned(p.name, r)
		}
	}
	l.account(snap, ps, now)
	l.settleAlerts(snap, ps, now)
	l.observe(snap, ps, now)
	l.arm()
	// OBL-SAFETY-001.C4: no command is sent from a decision older than the
	// bound, so a load is refreshed only while decisions are current.
	if done := l.o.Clock.Now(); done.Sub(now) > l.bound {
		for _, i := range sent {
			l.steps[ps[i].name].Dropped()
		}
		l.stalled(done)
		return
	}
	// The gate judges the snapshot's age and its own deadline again, at its
	// own clock, immediately before each send, so time spent passing and
	// sending is covered too; a command it held back was not sent, so the
	// load's state is left as it was.
	passed := l.o.Loads.Pass(issued, snap, l.o.Passes)
	if l.o.Passed != nil {
		l.o.Passed(snap, issued, passed)
	}
	late := false
	for k, i := range sent {
		p := ps[i]
		if passed[k].Held() {
			late = true
			l.steps[p.name].Dropped()
			continue
		}
		cmd := passed[k].Command().Core(p.cfg.Levels())
		l.states[p.name] = core.Received(p.cfg, p.in, p.prev, now, cmd)
		l.keepLearned(p.name, p.prev.OnOff, l.states[p.name].OnOff)
		l.steps[p.name].Passed(p.cfg, p.in, now, cmd, p.d.Resume && cmd == p.d.Command)
	}
	if late {
		l.stalled(l.o.Clock.Now())
		return
	}
	l.keepObserved(now)
	l.current(now)
}

// foldChecked is the named load's held state with each command the commissioning
// check delivered to it since the last decision written back, in order and at
// its send time, as the command in force, through the one write-back a passed
// command gets; the other loads' decisions then judge the check's changes
// mid-change by the same predicate as any other change
// (REQ-NO-OVERSTATED-SURPLUS-001.C2). The caller holds mu.
func (l *Loop) foldChecked(name string, snap load.Snapshot) core.State {
	cfg := snap.Config(name)
	prev := l.stateOf(name, cfg)
	cs := snap.Checked(name)
	if len(cs) == 0 {
		return prev
	}
	in := snap.Inputs(name)
	for _, c := range cs {
		// The load had reported by the time the command was sent: its latest
		// report, stamped after that, would read as one not yet received.
		at := in
		if !at.LastReport.IsZero() && at.LastReport.After(c.At) {
			at.LastReport = c.At
		}
		next := core.Received(cfg, at, prev, c.At, c.Command.Core(cfg.Levels()))
		l.keepLearned(name, prev.OnOff, next.OnOff)
		prev = next
	}
	l.states[name] = prev
	return prev
}

// unlisted is the rank of a load that serves no listed demand: below every
// listed demand, in the installation's order.
func (l *Loop) unlisted(idx, top int) int {
	for _, es := range l.standing {
		for _, e := range es {
			top = max(top, e.Rank)
		}
	}
	return top + 1 + idx
}

// allocate runs the cross-load allocator over the loads and writes each load's
// grant into its inputs, returning the order in which a start or raise may go
// ahead. A site with one load has nothing to share, and its load is decided on
// its own limits as it always was. The caller holds mu.
func (l *Loop) allocate(snap load.Snapshot, ps []pending, now time.Time) (order, giveWay []int) {
	bat, batteryMember := l.batteryClaim(snap, ps, now)
	if len(ps) < 2 && !batteryMember {
		return nil, nil
	}
	draws := make([]site.PairedDraw, 0, len(ps))
	midChange := false
	var marginW float64
	loads := make([]allocate.Load, len(ps))
	for i, p := range ps {
		r, _ := snap.Report(p.name)
		draws = append(draws, site.PairedDraw{Window: p.prev.Window, Reading: r.Draw, Bounds: p.cfg.Load.Draw})
		if p.cfg.MidChange(p.prev, p.in.Site.Grid.Received) {
			midChange = true
		}
		// One margin per site (OBL-OBJECTIVE-001.C3): every load's margin is the one site tuning value, so the max is that value.
		marginW = max(marginW, p.cfg.Control.ExportMarginW, p.cfg.OnOff.ExportMarginW)
		loads[i] = l.allocLoad(snap, p, i, bat.Rank, now)
		l.recordGives(loads[i])
	}
	for i := range ps {
		ps[i].in.OthersKeptW = l.othersKept(ps[i].name)
	}
	// Each load is counted at its draw when the site measurement was taken,
	// the lower of its measurements either side, and a site measurement is used
	// only once every load has been measured at or after it
	// (REQ-NO-OVERSTATED-SURPLUS-001.C4,
	// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY).
	surplus, paired, ok := ps[0].cfg.Site.PairedSurplus(ps[0].in.Site, draws, now)
	room := allocRoom(snap, ps[0], surplus, ok)
	if batteryMember {
		loads = append(loads, l.batteryLoad(bat, snap.Site().Battery, surplus))
	}
	res, st := allocate.Allocate(allocate.Config{GiveWay: giveWayTime(ps), ExportMarginW: marginW}, l.alloc, now, allocate.Pool{W: surplus, OK: ok && paired, Unpaired: ok && !paired, MidChange: midChange, Room: room}, loads)
	l.alloc = st
	for i := range ps {
		ps[i].in.Alloc = core.Allocation{Set: true, Grant: res.Grants[i]}
	}
	isLoad := func(i int) bool { return i < len(ps) } // the battery is no load to start, raise or lower
	return filter(res.RaiseOrder, isLoad), filter(res.GiveWayOrder, isLoad)
}

// allocLoad is load i as the allocator sees it; batteryRank is the rank of the
// battery's entry in the priority list.
func (l *Loop) allocLoad(snap load.Snapshot, p pending, i, batteryRank int, now time.Time) allocate.Load {
	r, _ := snap.Report(p.name)
	fresh := p.cfg.DrawFresh(r.Draw, now)
	o := p.in.Standing
	ld := allocate.Load{Name: p.name, Rank: o.Rank, Group: o.Group, Weight: o.Weight, Urgent: o.Urgent, FloorW: p.cfg.Load.FloorW,
		MaxW: p.cfg.CeilingW(), StepW: p.cfg.StepW(), CmdW: p.prev.Command.W(),
		GuaranteedW: p.cfg.GuaranteedLevelW(p.in, p.prev, now), StartNeedW: p.cfg.StartNeedW(p.in, p.prev, now)}
	// A load with no demand listed in the priority order, and one whose only
	// demand is a one-off target of its own, sit below every listed demand
	// (DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION, DEC-PRIORITY-ATTACHES-TO-DEMANDS).
	if o.Entry == "" || o.Entry == demand.OwnEntry {
		ld.Rank, ld.Group, ld.Weight = l.unlisted(i, batteryRank), "", 0
	}
	if fresh {
		ld.DrawW = max(r.Draw.Value, 0)
		ld.ReserveW = p.cfg.ReserveW(p.prev, p.in.Observed.StepW, ld.DrawW)
	}
	in := p.in
	reducible := p.cfg.Reducible(in, now)
	ld.CannotReduce = !reducible
	ld.NotFollowing = !p.claimed && p.cfg.NotFollowing(in, p.prev, now)
	ld.TakesSpare = reducible && !in.Satisfied &&
		in.Request.Kind == core.RequestNone && in.Standing.RunW == 0 && !in.Standing.None()
	ld.Satisfied = in.Satisfied && p.cfg.Kind != core.KindOnOff
	ld.HeldBy = l.heldBy(p, now)
	if p.claimed {
		// The check commands it: it is counted at its draw, and is neither
		// reduced nor offered spare surplus by the allocator.
		ld.CannotReduce, ld.TakesSpare, ld.Satisfied = true, false, false
	}
	ld.Forced = in.Request.Kind == core.RequestForced || in.Standing.RunW > 0
	ld.Protected = ld.HeldBy != "" && ld.CmdW > 0
	heldOff := ld.HeldBy != "" && ld.CmdW <= 0
	ld.ClaimW = p.cfg.ClaimW(in, p.prev, ld.TakesSpare, heldOff, ld.Protected, now)
	ld.OwnClaimW = p.cfg.OwnClaimW(in, p.prev, ld.TakesSpare, heldOff, ld.Protected, now)
	_, ld.CountA, ld.AmpsPerW = snap.SiteCount(p.name)
	if !p.claimed {
		ld.ForcedW = p.cfg.ForcedW(in, p.prev, heldOff, ld.Protected, now)
	}
	return ld
}

// recordGives records what load ld can still give up and what it keeps beyond
// its draw.
func (l *Loop) recordGives(ld allocate.Load) {
	l.gives[ld.Name], l.keeps[ld.Name] = 0, 0
	if ld.Satisfied && ld.CmdW > 0 {
		l.keeps[ld.Name] = max(ld.CmdW-ld.DrawW, 0)
	}
	if !ld.Forced && !ld.CannotReduce && !ld.NotFollowing && !ld.Satisfied {
		kept := ld.GuaranteedW
		if ld.Protected {
			kept = max(kept, ld.FloorW)
		}
		l.gives[ld.Name] = max(ld.CmdW-kept, 0)
	}
}

// allocRoom is what the site's limits leave the loads: the hard limit, and
// under an import cap what the cap leaves. first is the first load's inputs,
// which hold what every load's say of the site; ok is whether the surplus is
// known.
func allocRoom(snap load.Snapshot, first pending, surplus float64, ok bool) allocate.Room {
	room := allocate.Room{}
	room.HardA, _, _ = snap.SiteCount(first.name)
	// Under an import cap the loads may draw the cap less what the grid meter
	// shows beyond their own paired draw; a battery's discharge is not counted.
	if c := first.cfg.LowestCap(first.in.PeakCapW); c > 0 && ok {
		drawn := surplus + first.in.Site.Grid.Value
		if first.cfg.Site.BatteryDeclared {
			drawn += first.in.Site.Battery.Value
		}
		room.Capped, room.CapW = true, math.Max(c+drawn-first.in.Site.Grid.Value, 0)
	}
	return room
}

func filter(in []int, keep func(int) bool) []int {
	var out []int
	for _, i := range in {
		if keep(i) {
			out = append(out, i)
		}
	}
	return out
}

// heldBy says in plain words which protection hold, start or stop, keeps the
// load where it is: the hold the load's previous decision recorded while it
// still runs, else the stop or start hold judged on this tick's own state,
// which closes the lag on a first tick or after a restart, and sees a hold no
// decision has run into (REQ-GIVE-WAY-001.C1, .C2, OBL-SAFETY-001.C6).
func (l *Loop) heldBy(p pending, now time.Time) string {
	if h := l.lastD[p.name].Hold; h != nil && h.Ends.After(now) {
		return core.HoldWords(*h, p.cfg.Zone)
	}
	return p.cfg.HeldWords(p.prev, now)
}

// batteryName is the name the battery goes by in the allocator.
const batteryName = "battery"

// batteryClaim is the battery's entry in the priority list where it claims its
// place on this decision: a declared battery with a threshold, below it
// (REQ-BATTERY-PRIORITY-001.C1, .C3). Above its threshold, or with no entry or
// no threshold, it claims no surplus and its charging is free for loads
// (DEC-BATTERY-THRESHOLD-ON-LIST-ENTRY).
func (l *Loop) batteryClaim(snap load.Snapshot, ps []pending, now time.Time) (site.Threshold, bool) {
	th := snap.BatteryThreshold()
	if len(ps) == 0 || !ps[0].cfg.Site.BatteryDeclared || th.Rank == 0 {
		return th, false
	}
	return th, ps[0].cfg.Site.Below(th, snap.Site().SoC, now)
}

// batteryLoad is the battery as a member of the allocator's priority list: a
// load that is not commanded, whose charging power is its draw. Alone at its
// rank it claims the power it is charging from, so no lower-ranked demand is
// raised into it; in a share group it also claims its weighted share of the
// rank's spare surplus, leaving it at least its own
// (REQ-BATTERY-PRIORITY-001.C5, DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS).
//
// The charging is read from the battery's power reading without its own
// freshness test, and need not have one: a declared battery whose reading is
// stale makes the site's measurements stale (site.Config.Fresh), so no surplus
// is offered and no load is raised or started whatever this claims
// (REQ-BATTERY-SURPLUS-001.C1, OBL-SAFETY-001).
func (l *Loop) batteryLoad(th site.Threshold, bat site.Reading, pool float64) allocate.Load {
	charging := math.Max(-bat.Value, 0)
	most := charging
	if th.Group != "" {
		most = math.Max(pool, charging)
	}
	return allocate.Load{Name: batteryName, Rank: th.Rank, Group: th.Group, Weight: th.Weight, TakesSpare: true,
		MaxW: most, StepW: 1, CmdW: math.MaxFloat64 / 4, DrawW: charging, CannotReduce: true}
}

// oneChange lets at most one load be started or raised in a step, the first in
// the allocator's order, so the next measurement attributes the effect to that
// load; every other raise is held back and reported as such. Reductions are
// never deferred (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME). The caller
// holds mu.
//
// A raise or start that an accepted one-off request causes is never held, and
// does not use the step's one change: a forced run starts without waiting for
// any hold the system applies to its automatic behaviour
// (REQ-REQUEST-PROMPTNESS-001.C2). It still goes through the gate, which
// enforces every hard limit and device protection.
func (l *Loop) oneChange(ps []pending, order []int, now time.Time) {
	by := ""
	for _, i := range order {
		p := &ps[i]
		// The gate neither starts nor raises an uncommissioned load, so it
		// takes no step and waits for none.
		if p.claimed || p.in.Uncommissioned || !(p.d.Command.W() > p.prev.Command.W()) {
			continue
		}
		if p.in.Request.Kind != core.RequestNone {
			continue
		}
		if by == "" {
			by = p.name
			continue
		}
		p.d = core.HeldForOneChange(p.cfg, p.d, p.prev, by)
		p.next = core.Received(p.cfg, p.in, p.prev, now, p.d.Command)
		l.lastD[p.name] = p.d
	}
}

// WindowsSection is the section of the state file the energy and running time
// of each standing demand's window occurrence are kept in, beside the energy
// ledger's (DEC-STATE-IN-ONE-ATOMIC-FILE).
const WindowsSection = "demand-windows"

// restoreWindows resumes each load's window occurrences from the state file, so
// a restart inside a window goes on toward the same target and does not draw
// it again (REQ-WINDOW-ENERGY-001.C1). A record that is missing or unreadable
// starts every occurrence from zero, as the energy ledger's does.
func (l *Loop) restoreWindows() {
	if len(l.windows) == 0 {
		return
	}
	f, err := state.Read(l.o.StateDir)
	if err != nil {
		return
	}
	var saved map[string]*demand.Tracker
	if ok, err := f.Get(WindowsSection, &saved); !ok || err != nil {
		return
	}
	for n, t := range saved {
		if _, has := l.windows[n]; has && t != nil {
			l.windows[n] = t
		}
	}
}

// withStanding brings the load's window records up to date at the decision and
// gives the inputs what its standing demands say: the guaranteed draw a demand
// entitles, the scheduled forced run in force and whether none covers the time.
// Running time counts only while the draw reading is fresh: a stale or missing
// draw counts none and ends no bound early (AGENTS.md safety rule). The energy is the load's own cumulative register, so energy drawn in several
// sessions of one occurrence adds up. A load with no standing demands is left as
// it was (DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET). The caller
// holds mu.
func (l *Loop) withStanding(name string, snap load.Snapshot, in core.Inputs, prev core.State, cfg core.Config, now time.Time, ov demand.Override, look deadline.Outlook) core.Inputs {
	entries := l.standing[name]
	l.stretchOf(name).Begin()     // ends the stretch unless the last decision served a target and observed it
	l.progress[name] = Progress{} // this tick's demand only, none until one is served
	l.today[name] = nil
	r, _ := snap.Report(name)
	tr, zone := l.windows[name], l.o.Loads.Zone()
	drawFresh := snap.Config(name).DrawFresh(r.Draw, now)
	if len(entries) == 0 && ov.TargetWh <= 0 {
		// Nothing is served now, but an occurrence a one-off target began is
		// still open when its session ended or it was withdrawn: closing it
		// leaves its record (REQ-DEADLINE-OUTCOME-001.C1).
		if b := l.books[name]; b != nil && len(b.Pending) > 0 {
			l.planDeadlines(name, r, in, cfg, drawFresh, nil, zone, now, look)
		}
		return in
	}
	if tr == nil { // a one-off target served as a demand of its own
		tr = &demand.Tracker{}
	}
	served := demand.ServedDemands(zone, entries, tr.Occ, now, ov)
	plans := l.planDeadlines(name, r, in, cfg, drawFresh, served, zone, now, look)
	in.Standing = demand.ResolveWithPlans(zone, entries, tr.Occ, now, ov, plans)
	l.progress[name] = l.progressOf(name, in.Standing, served, plans, cfg, in, zone, now, drawFresh && r.Draw.Value > 0)
	l.today[name] = l.todayFor(name, entries, ov, todaySnap{now: now, cfg: cfg, in: in, prev: prev, look: look})
	in.AllowanceW = in.Standing.AllowanceW
	if in.Standing.Urgent {
		// An urgent demand's guaranteed draw is the most its load can draw, so
		// it starts without waiting for surplus to be sustained and takes
		// surplus first (DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST, DEF-GUARANTEED-DRAW).
		in.AllowanceW = math.Max(in.AllowanceW, cfg.CeilingW())
	}
	return in
}

// observeRecords counts what the decision saw of one load into the records its
// plans read: the energy and running time of each window's occurrence and the
// learned rate. It is taken for a load with standing demands, a one-off target
// or an occurrence still open. The caller holds mu.
func (l *Loop) observeRecords(p pending, snap load.Snapshot, ov demand.Override, now time.Time) {
	entries := l.standing[p.name]
	if b := l.books[p.name]; len(entries) == 0 && ov.TargetWh <= 0 && (b == nil || len(b.Pending) == 0) {
		return
	}
	r, _ := snap.Report(p.name)
	drawFresh := p.cfg.DrawFresh(r.Draw, now)
	if tr := l.windows[p.name]; tr != nil && (len(entries) > 0 || ov.TargetWh > 0) {
		tr.Observe(l.o.Loads.Zone(), entries, now, r.Energy.Value, energyReadable(r.Energy), drawFresh && r.Draw.Value > 0, l.bound)
	}
	lr := l.learners[p.name]
	if lr == nil {
		return
	}
	reg := deadline.Register{Wh: r.Energy.Value, At: r.Energy.Received, MaxAge: p.cfg.Load.Draw.MaxAge,
		Fresh: core.EnergyUsable(r.Energy, now, p.cfg.Load.Draw.MaxAge)}
	lr.Observe(p.cfg.Deadline, now, reg, r.Draw.Value, l.sentTo(p.name, p.cfg, p.in, p.prev, snap.SentW(p.name)), drawFresh, drawFresh && r.Draw.Value > 0, l.bound)
}

// energyReadable reports whether a load's cumulative energy reading is a
// number it can count: one that never arrived, or arrived unreadable (a profile
// load whose energy could not be read through its profile), is passed on as no
// energy, as for a device type that reports none, and counting resumes at the
// next readable value (REQ-DEVICE-PROFILE-001.C5).
func energyReadable(e site.Reading) bool {
	return !e.Received.IsZero() && !math.IsNaN(e.Value) && !math.IsInf(e.Value, 0)
}

// planDeadlines brings the load's deadline occurrences up to date at the
// decision and gives each deadline demand's plan: its latest start from the
// energy still to deliver, the learned rate, what the outlook leaves the load
// and the declared minimum off time still to pass, and whether it is urgent
// (REQ-LATEST-START-001, REQ-LATE-DEADLINE-001). A load with no deadline demand
// has none. The caller holds mu.
func (l *Loop) planDeadlines(name string, r load.Report, in core.Inputs, cfg core.Config, drawFresh bool,
	served []demand.Served, zone *time.Location, now time.Time, look deadline.Outlook) map[string]deadline.Plan {
	book, lr := l.books[name], l.learners[name]
	if book == nil {
		return nil
	}
	achievable := cfg.AchievableW(in)
	// A load commanded the most it can draw is held there by its limit: the
	// import cap where that is what bounds it, and its full draw otherwise,
	// whatever the controller names for a command nothing lowers.
	binding := l.lastD[name].Binding
	if w := l.lastD[name].Command.W(); w > 0 && w >= achievable {
		binding = core.BindingMaximum
		if achievable < cfg.CeilingW() {
			binding = core.BindingImportCap
		}
	}
	facts := deadline.Facts{Now: now, AchievableW: achievable, OffLeft: cfg.OffLeft(l.stateOf(name, cfg), now),
		DrawW: r.Draw.Value, DrawFresh: drawFresh, Binding: string(binding),
		Words: func(b string) string { return core.BindingWords(core.Binding(b)) }, Zone: zone, MaxGap: l.bound,
		Stopped: in.Request.Kind == core.RequestStop, StartW: look.Load(name).StartW, MostW: cfg.CeilingW(),
		Leads: func(key string) func(time.Time, time.Duration) time.Duration { return look.Lead(name, key) }}
	plans := book.Step(cfg.Deadline, lr, facts, demand.DeadlinesOf(served))
	for _, p := range plans {
		if p.LookFailed {
			lr.RestartTotals()
		}
	}
	return plans
}

// sentTo is what was sent to the load for the time since the last decision,
// with the command, the most and the step of the decision that sent it, whether
// that command came down from within a step of the most by the underdraw
// headroom alone, and the draw at or below which the load is not drawing. The
// level is what the load's driver accepted, and nothing while its link was lost
// or is being established again, when the device's fail-safe commands it
// (DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE). The link last seen here is
// compared too, since a commissioning check's commands take a new link into the
// held state before this judges it. The caller holds mu.
func (l *Loop) sentTo(name string, cfg core.Config, in core.Inputs, prev core.State, sentW float64) deadline.Sent {
	now := commandable{most: cfg.CeilingW(), step: cfg.StepW()}
	then, seen := l.most[name]
	if !seen {
		then = now
	}
	l.most[name] = now
	relinked := core.Relinked(prev.Link, in.Link) || core.Relinked(l.links[name], in.Link)
	if !in.Link.IsZero() {
		l.links[name] = in.Link
	}
	// The held state carries the coarsest step observed up to the sending
	// decision, what that decision saw included.
	sent := deadline.Sent{W: sentW, CmdW: prev.Command.W(), MostW: then.most, StepW: max(then.step, prev.StepW)}
	if relinked || !prev.LostSince.IsZero() {
		sent.W = 0
	}
	sent.IdleW = cfg.ToleranceW()
	// The load is offered its most while every command since the last one
	// within a step of the most was down by the underdraw headroom alone, which
	// is the core's judgement of the sending decision. It is kept from decision
	// to decision, since a command another limit lowered stays lowered once the
	// headroom level has fallen to it. A restart starts it unset.
	switch {
	case sent.CmdW+sent.StepW > sent.MostW*(1+1e-9):
		l.offeredMost[name] = true
	case !prev.ByHeadroom:
		l.offeredMost[name] = false
	}
	sent.HeadroomOnly = l.offeredMost[name]
	// A run a site limit holds, or that the underdraw headroom then lowered
	// from there, is remembered by the share it delivers of that room. A load
	// drawing less than the room is waited on to confirm the change before the
	// headroom lowers it, and the command is still the room's while it is.
	switch b := l.lastD[name].Binding; {
	case b == core.BindingSiteHardLimit || b == core.BindingImportCap:
		l.held[name] = sent.W
	case b == core.BindingUnconfirmed && prev.Command.W() == l.held[name]:
	case !prev.ByHeadroom && b != core.BindingHeadroom:
		delete(l.held, name)
	}
	sent.HeldW = l.held[name]
	return sent
}

// commandable is what a load could be commanded at a decision: the most, and
// its configured step.
type commandable struct{ most, step float64 }

// observe hands what the decision saw to the observer, which only enqueues.
// The caller holds mu.
func (l *Loop) observe(snap load.Snapshot, ps []pending, now time.Time) {
	if l.o.Observe == nil || len(ps) == 0 {
		return
	}
	o := Observation{At: now, Cfg: ps[0].cfg.Site, Real: snap.Site(), Control: ps[0].in.Site}
	for _, p := range ps {
		r, _ := snap.Report(p.name)
		why := p.d.Reason
		fail := l.failure(p.name)
		switch {
		case p.claimed:
			// The check commands it, so the core's own decision is not what governs it.
			why = ReasonUnderCommissioning
		case fail != "":
			why = "its latest commissioning check failed: " + fail
			if l.o.Retrying != nil && l.o.Retrying() {
				why += "; it will be tried again"
			}
		}
		v := LoadView{Name: p.name, Draw: r.Draw, Bounds: p.cfg.Load.Draw,
			Lost: p.d.Conditions.Lost, Linked: !r.Link.IsZero(), Reason: why, State: string(core.StateOf(p.d, p.claimed, p.in)), Progress: l.progress[p.name], Energy: l.ledger.Loads[p.name],
			StopHeld: p.in.Request.Kind == core.RequestStop, ForcedHeld: p.in.Request.Kind == core.RequestForced}
		l.recordsOf(&v)
		l.alertsOf(&v)
		o.Loads = append(o.Loads, v)
	}
	o.Site = l.ledger.Site.Totals
	for _, p := range ps {
		from := len(o.Today)
		o.Today = append(o.Today, l.today[p.name]...)
		// The plan names the limit only where the status does: a check's words
		// outrank it, and a one-off request's limit is not the scheduled run's.
		l.fmu.Lock()
		outranked := p.claimed || l.failedCheck[p.name] != ""
		l.fmu.Unlock()
		switch {
		case outranked:
		case p.d.Limit.Holds() && p.d.Limit.Scheduled:
			l.holdToday(o.Today[from:], p.name, p.in.Standing.Entry, p.d.Limit, p.cfg, now)
		case p.in.Request.Kind == core.RequestNone && p.in.Standing.RunW > 0:
			holdBarredRun(o.Today[from:], p, now)
		}
	}
	o.Today = rankedToday(o.Today)
	l.o.Observe(o)
}

// Ledger is the energy ledger as of the latest decision: each load's and the
// site's energy in the three classes (REQ-INTENDED-IMPORT-001).
func (l *Loop) Ledger() core.Ledger {
	l.mu.Lock()
	out := l.ledger
	l.mu.Unlock()
	l.pmu.Lock()
	out.RestartedAt = l.restarted
	l.pmu.Unlock()
	return out
}

// EnergySection is the section of the state file the energy ledger is kept in,
// beside the sections of other records (DEC-STATE-IN-ONE-ATOMIC-FILE).
const EnergySection = "energy"

// restore resumes the energy ledger from the state file. A record that is
// missing or unreadable starts counting from zero: the time it restarted is
// kept for the totals to report, one line is logged, and control goes on
// (REQ-RECORDS-PERSIST-001.C2).
func (l *Loop) restore() {
	f, err := state.Read(l.o.StateDir)
	var saved core.Ledger
	ok := false
	if err == nil {
		if _, derr := f.Get(OnOffSection, &l.saved); derr != nil {
			l.saved = nil
			l.log.say("the learned on draws are lost: %v", derr)
		}
		// REQ-DISCRETE-ON-DRAW-001.C2: each saved learned draw is told to the
		// interface before the first snapshot, so the first decision and the
		// gate judge one set of levels, the learned ones.
		for _, n := range l.o.Loads.Names() {
			if sv, kept := l.saved[n]; kept {
				l.o.Loads.SetLearned(n, onoff.Restore(sv, l.o.Loads.OnOffConfig(n)).Learned)
			}
		}
		var steps map[string]observedStep
		if _, derr := f.Get(ObservedStepSection, &steps); derr != nil {
			l.log.say("the observed steps are lost: %v", derr)
		} else {
			l.restoreObserved(steps)
		}
		ok, err = f.Get(EnergySection, &saved)
		if err == nil && !ok {
			err = state.ErrMissing
		}
	}
	if err != nil {
		l.restarted = l.o.Clock.Now()
		l.log.say("energy totals restart from zero at %s: no readable record: %v", l.restarted.Format(time.RFC3339), err)
		return
	}
	l.ledger = core.Restore(saved, l.o.MaxUnaccounted, l.o.MaxSessions, l.o.Loads.Names())
}

// LearnedRateSection and DeadlinesSection are the sections of the state file a
// load's learned rate towards its targets and its deadline occurrences are kept
// in, by load name, beside the sections of other records
// (DEC-STATE-IN-ONE-ATOMIC-FILE): a load's prediction is the same immediately
// after a restart (REQ-TIME-TO-TARGET-001.C3), and its records and pending
// occurrences survive it (REQ-DEADLINE-OUTCOME-001).
const (
	LearnedRateSection = "time-to-target"
	DeadlinesSection   = "deadlines"
)

// restoreDeadlines resumes each load's learned rate and deadline occurrences
// from the state file. A record that is missing or unreadable starts the load
// from the cautious rate and every occurrence afresh.
func (l *Loop) restoreDeadlines() {
	if len(l.books) == 0 {
		return
	}
	f, err := state.Read(l.o.StateDir)
	if err != nil {
		return
	}
	var rates map[string]*deadline.Learner
	if ok, err := f.Get(LearnedRateSection, &rates); ok && err == nil {
		for n, v := range rates {
			if _, has := l.learners[n]; has && v != nil {
				l.learners[n], l.deadlined[n] = v, true
			}
		}
	}
	var house houseLoad
	if ok, err := f.Get(HouseLoadSection, &house); ok && err == nil {
		l.house = house
	}
	var books map[string]*deadline.Book
	if ok, err := f.Get(DeadlinesSection, &books); ok && err == nil {
		for n, v := range books {
			if _, has := l.books[n]; has && v != nil {
				l.books[n], l.deadlined[n] = v, true
			}
		}
	}
}

// OnOffSection is the section of the state file an on/off load's learned draw
// is kept in, by load name, beside the sections of other records
// (DEC-STATE-IN-ONE-ATOMIC-FILE): the learned draw is the same immediately
// after a restart (REQ-DISCRETE-ON-DRAW-001.C2).
const OnOffSection = "onoff-draw"

// stateOf is the decision state of the load: the one the loop holds, or, for a
// load not decided yet, the zero state carrying the learned draw the state
// file kept for it (the load interface was told it at the restore, before the
// first snapshot, so the gate judges the levels the first decision does).
func (l *Loop) stateOf(name string, cfg core.Config) core.State {
	st, ok := l.states[name]
	if ok {
		return st
	}
	if sv, kept := l.saved[name]; kept {
		st.OnOff = onoff.Restore(sv, cfg.OnOff)
		l.states[name] = st
		l.learnedNow[name] = st.OnOff.Save()
	}
	return st
}

// keepLearned keeps a learned draw that changed: the load interface is told, so
// its gate and the next snapshot carry it, and the section is handed to the
// writer. The caller holds mu.
func (l *Loop) keepLearned(name string, was, now onoff.State) {
	if was.Learned == now.Learned && slices.Equal(was.Runs, now.Runs) {
		return
	}
	if was.Learned != now.Learned {
		l.o.Loads.SetLearned(name, now.Learned)
	}
	l.learnedNow[name] = now.Save()
	if l.saver == nil {
		return
	}
	if err := l.saver.PutSection(OnOffSection, l.learnedNow); err != nil {
		l.written(err)
	}
}

// persist hands the energy section to the writer once per write interval,
// off the decision path: the write runs on the writer's goroutine and a
// failure is reported once and never reaches control
// (DEC-STATE-IN-ONE-ATOMIC-FILE). The caller holds mu.
func (l *Loop) persist(now time.Time) {
	if l.saver == nil || (!l.lastPut.IsZero() && now.Sub(l.lastPut) < l.o.WriteInterval) {
		return
	}
	l.lastPut = now
	if err := l.saver.PutSection(EnergySection, l.ledger); err != nil {
		l.written(err)
	}
	if len(l.windows) > 0 {
		if err := l.saver.PutSection(WindowsSection, l.windows); err != nil {
			l.written(err)
		}
	}
	l.putDeadlines()
}

// putDeadlines hands the writer the learned rates and deadline occurrences of
// the loads that keep them. The caller holds mu.
func (l *Loop) putDeadlines() {
	if l.saver == nil || len(l.deadlined) == 0 {
		return
	}
	rates, books := map[string]*deadline.Learner{}, map[string]*deadline.Book{}
	for n, kept := range l.deadlined {
		if kept {
			rates[n], books[n] = l.learners[n], l.books[n]
		}
	}
	if len(books) > 0 {
		if err := l.saver.PutSection(LearnedRateSection, rates); err != nil {
			l.written(err)
		}
		if err := l.saver.PutSection(DeadlinesSection, books); err != nil {
			l.written(err)
		}
		// The mean house load is kept with the time-to-target records.
		if err := l.saver.PutSection(HouseLoadSection, l.house); err != nil {
			l.written(err)
		}
	}
}

// written is told the outcome of each write of the state file.
func (l *Loop) written(err error) {
	if l.o.OnWrite != nil {
		defer l.o.OnWrite(err)
	}
	l.pmu.Lock()
	defer l.pmu.Unlock()
	if err == nil {
		l.alerts.clear(l.o.Clock.Now(), "", AlertStateFile)
		l.restarted = time.Time{}
		if l.failing {
			l.failing = false
			l.log.say("the state file can be written again")
		}
		return
	}
	l.alerts.raise(l.o.Clock.Now(), "", AlertStateFile, plain.Sentences("Energy totals cannot be saved", "Those since the last save would be lost on a restart", "The system's log gives the cause"))
	if !l.failing {
		l.failing = true
		l.log.say("the state file cannot be written, so energy totals since the last write would be lost on a restart: %v", err)
	}
}

// account runs the core's accounting phase once over all loads, after their
// decisions. Ranks and share groups are the allocator's; a site with one
// load ranks it by the configuration's order. Every load counts as one that could take
// surplus unless its demand (or its own state) says otherwise (REQ-MISSED-SURPLUS-001.C2).
// The caller holds mu.
func (l *Loop) account(snap load.Snapshot, ps []pending, now time.Time) {
	if len(ps) == 0 {
		return
	}
	loads := make([]core.LedgerLoad, len(ps))
	for i, p := range ps {
		r, _ := snap.Report(p.name)
		loads[i] = core.LedgerLoad{Name: p.name, Cfg: p.cfg, In: p.in, Next: p.next, Rank: i, Decision: p.d, Energy: r.Energy}
		if p.in.Alloc.Set {
			loads[i].Rank, loads[i].Group = p.in.Alloc.Rank, p.in.Alloc.Group
		}
	}
	l.ledger = core.Account(l.ledger, ps[0].cfg.Site, ps[0].in.Site, loads, l.bound, l.o.Loads.Zone(), now)
	l.persist(now)
}

// conditions reports, in the control mode's log, each condition the load's
// driver reports as it appears and as it clears: a load that cannot be read
// or lacks a capability its device type relies on, so no command is sent to
// it, and a device fail-safe not confirmed armed in the configured time, so
// it is held at no more than its floor (REQ-LINK-ESTABLISHMENT-001.C1,
// DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR). The caller holds mu.
func (l *Loop) conditions(name string, now []load.Condition) {
	was := l.conds[name]
	is := map[load.ConditionKind]string{}
	for _, c := range now {
		is[c.Kind] = c.Cause
	}
	for _, c := range now {
		if cause, ok := was[c.Kind]; ok && cause == c.Cause {
			continue
		}
		switch c.Kind {
		case load.Unreadable:
			l.log.say("load %s cannot be read: %s; no command is sent to it until it can", name, c.Cause)
		case load.MissingCapability:
			l.log.say("load %s lacks a capability its device type relies on: %s; no command is sent to it until its link is established again", name, c.Cause)
		case load.FailSafeUnconfirmed:
			l.log.say("load %s: its device fail-safe is not confirmed armed: %s; it is held at no more than its floor until it is", name, c.Cause)
		default:
			l.log.say("load %s: %s: %s", name, c.Kind, c.Cause)
		}
	}
	for k := range was {
		if _, ok := is[k]; ok {
			continue
		}
		switch k {
		case load.Unreadable:
			l.log.say("load %s can be read again", name)
		case load.MissingCapability:
			l.log.say("load %s no longer lacks a capability: its link was established again", name)
		case load.FailSafeUnconfirmed:
			l.log.say("load %s: its device fail-safe is confirmed armed", name)
		default:
			l.log.say("load %s: %s has cleared", name, k)
		}
	}
	l.conds[name] = is
}

// commissioned reports, once for each spell in which it has no covering
// commissioning pass, a load that is neither started nor raised for want of
// one, naming the command that commissions it (REQ-COMMISSIONING-VALIDITY-001.C1,
// REQ-COMMISSIONING-VALIDITY-001.C2). The caller holds mu.
func (l *Loop) commissioned(name string, r load.Report) {
	covered, why := false, "it has no commissioning pass"
	if l.o.Passes != nil {
		covered, why = l.o.Passes.Covers(name, r)
	}
	if covered {
		l.uncomm[name] = false
		return
	}
	if l.uncomm[name] {
		return
	}
	l.uncomm[name] = true
	if l.o.Retrying != nil {
		// Only a load whose check failed is said to have failed one.
		if l.failure(name) == "" {
			l.log.say("load %s is uncommissioned (%s): it is neither started nor raised until it is commissioned", name, why)
			return
		}
		again := ""
		if l.o.Retrying() {
			again = "; the check will be tried again"
		}
		l.log.say("load %s has not passed its commissioning check: it is neither started nor raised until it passes%s", name, again)
		return
	}
	l.log.say("load %s is uncommissioned (%s): it is neither started nor raised until it is commissioned; run: solcharge commission %s %s",
		name, why, l.o.ConfigFile, name)
}

// underCheck reports, once for each spell, that a load is under a commissioning
// check, and that the spell ended. The caller holds mu.
func (l *Loop) underCheck(name string, claimed bool) {
	if claimed == l.checking[name] {
		return
	}
	l.checking[name] = claimed
	if claimed {
		l.log.say("load %s is under commissioning: only the check commands it until the check ends", name)
		return
	}
	l.log.say("load %s is no longer under commissioning", name)
}

// arm sets the timer for the next decision with no inputs arriving.
func (l *Loop) arm() {
	if l.tick != nil {
		l.tick.Stop()
	}
	l.tick = l.o.Clock.AfterFunc(l.interval(), l.decide)
}

// current records a decision taken within the bound at now: a gap since the
// last one longer than the bound was a stall, reported now if the watchdog
// has not reported it, and any stall ends here (REQ-DECISION-TIMING-001.C3).
func (l *Loop) current(now time.Time) {
	l.smu.Lock()
	defer l.smu.Unlock()
	if now.Sub(l.last) > l.bound {
		l.begin()
	}
	if l.stall.Active {
		l.alerts.clear(now, "", AlertStall)
		l.stall = Stall{Began: l.stall.Began, Ended: now, Lasted: now.Sub(l.stall.Began)}
		l.log.say("deciding has resumed at %s after a stall: it began at %s and lasted %s; the loads are refreshed again",
			l.at(now), l.at(l.stall.Began), l.stall.Lasted)
	}
	l.last = now
	if l.watch != nil {
		l.watch.Stop()
	}
	l.watch = l.o.Clock.AfterFunc(l.bound+time.Millisecond, l.watchdog)
}

// stalled records a decision finished at now too late to act on.
func (l *Loop) stalled(time.Time) {
	l.smu.Lock()
	defer l.smu.Unlock()
	l.begin()
}

// watchdog reports a stall once no decision has been taken within the bound,
// without waiting for deciding to resume. A decision in progress that began
// after the last one is judged from its own start: it is not yet late for a
// command sent from it, so the watchdog looks again once the bound has passed
// since it began (REQ-DECISION-TIMING-001.C3).
func (l *Loop) watchdog() {
	l.smu.Lock()
	defer l.smu.Unlock()
	from, now := l.last, l.o.Clock.Now()
	if l.began.After(from) {
		from = l.began
	}
	if now.Sub(from) > l.bound {
		l.begin()
		return
	}
	if l.began.After(l.last) && !l.stall.Active {
		l.watch = l.o.Clock.AfterFunc(from.Add(l.bound+time.Millisecond).Sub(now), l.watchdog)
	}
}

// begin starts a stall, once however many causes overlap; the caller holds
// smu.
func (l *Loop) begin() {
	if l.stall.Active {
		return
	}
	l.stall = Stall{Active: true, Began: l.last}
	l.alerts.raise(l.o.Clock.Now(), "", AlertStall, fmt.Sprintf("Deciding has stalled. No decision since %s, longer than the %s allowed. Each load falls back to its own fail-safe until deciding resumes.", l.saidAt(l.last), l.bound))
	l.log.say("deciding has stalled: no decision has been taken since %s, longer than the %s allowed; the loads are no longer refreshed, so each falls back to its own fail-safe until deciding resumes",
		l.at(l.last), l.bound)
}

// at is a time as the installer reads it: in the site's local time.
func (l *Loop) at(t time.Time) string {
	if z := l.o.Loads.Zone(); z != nil {
		t = t.In(z)
	}
	return t.Format("2006-01-02 15:04:05 MST")
}

// saidAt is a time in an alert, as a person says it: the local clock and its
// day, never a year or an ISO date (OBL-USABILITY-001.C1).
func (l *Loop) saidAt(t time.Time) string {
	now := l.o.Clock.Now()
	if z := l.o.Loads.Zone(); z != nil {
		t, now = t.In(z), now.In(z)
	}
	return t.Format("15:04:05") + " " + plain.Day(t, now)
}

// reporter writes log lines in its own goroutine, so reporting never makes
// deciding wait.
type reporter struct {
	mu    sync.Mutex
	lines []string
	wake  chan struct{}
	done  chan struct{}
	shut  bool
}

func newReporter(w io.Writer) *reporter {
	r := &reporter{wake: make(chan struct{}, 1), done: make(chan struct{})}
	go r.run(w)
	return r
}

// say queues one line and returns at once.
func (r *reporter) say(format string, a ...any) {
	r.mu.Lock()
	r.lines = append(r.lines, fmt.Sprintf(format, a...))
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *reporter) run(w io.Writer) {
	defer close(r.done)
	for {
		r.mu.Lock()
		lines, shut := r.lines, r.shut
		r.lines = nil
		r.mu.Unlock()
		for _, s := range lines {
			if w != nil {
				_, _ = fmt.Fprintln(w, s)
			}
		}
		if shut && len(lines) == 0 {
			return
		}
		if !shut {
			<-r.wake
		}
	}
}

// close writes every queued line and stops.
func (r *reporter) close() {
	r.mu.Lock()
	r.shut = true
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
	<-r.done
}

// rankOf is the demand's place in the priority list.
func rankOf(entries []demand.Entry, key string) int {
	for _, e := range entries {
		if e.Name == key && e.Rank > 0 {
			return e.Rank
		}
	}
	return urankUnlisted
}

// urankUnlisted ranks a demand the priority list does not name.
const urankUnlisted = 1 << 20
