package loop

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/calendar"
	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/load"
)

// Where a demand's occurrence of today stands.
const (
	TodayUpcoming = "upcoming"
	TodayActive   = "active"
	TodayEnded    = "ended"
)

// TodayDemand is one standing demand or scheduled forced run and what it will
// do today, from the one planning step the decisions use
// (JRN-SET-POLICY-001.C5, .C6). Times are in the site's zone.
type TodayDemand struct {
	// Load names the load, and Entry is the demand as the standing policy
	// states it: its schedule, target, allowance, place, share group and weight.
	Load  string
	Entry demand.Entry
	// Applies says the demand has an occurrence today; State is then
	// [TodayUpcoming], [TodayActive] or [TodayEnded], and Start and End the
	// occurrence's window.
	Applies    bool
	State      string
	Start, End time.Time
	// Deadline is the occurrence's deadline, zero for none.
	Deadline time.Time
	// HasVerdict says the demand is judged; Met is then whether its target is
	// expected by its deadline, or for a minimum-power demand with no deadline
	// by its window's end. Expected is when the target is expected to be
	// reached, zero when it is not expected at all, and RunFrom when the
	// demand can first run today.
	HasVerdict bool
	Met        bool
	// NotYetKnown says a deadline demand is neither met nor missed yet: Met is
	// false, Expected is zero and the demand counts neither off track nor on
	// track (DEC-DEADLINE-MISS-DECLARED-ONLY-WHEN-DETERMINED).
	NotYetKnown bool
	Reached     bool
	Expected    time.Time
	RunFrom     time.Time
	// NeedsGrid says the demand is urgent when it can first run, so it draws
	// from the grid then; GridFrom is its latest start, when grid draw begins
	// if the target is still short, zero when it needs grid at once.
	NeedsGrid bool
	GridFrom  time.Time
	// DependsOnSurplus says whether the demand is met depends on surplus, which
	// is not known, so it has no verdict. AtLeast says it is a minimum-power
	// demand with no target to judge.
	DependsOnSurplus bool
	AtLeast          bool
	// HasOutcome says the occurrence ended today with a deadline judged;
	// OutcomeMet is whether it was met, and OutcomeWords says so in plain words.
	HasOutcome bool
	OutcomeMet bool
	// OutcomeStopped says the household's stop ended it early, which is
	// neither met nor missed.
	OutcomeStopped bool
	OutcomeWords   string
	// A scheduled forced run bounded by a duration or an energy: StopExpected
	// is when it is expected to stop, never past its window's end, zero when
	// that is not known or the run is unbounded or has ended; StopUnknown says
	// an energy bound's time cannot be estimated; BoundMet says the bound is
	// already met while the window is open (JRN-SET-POLICY-001.C6).
	StopExpected time.Time
	StopUnknown  bool
	BoundMet     bool
	// Limit is the limit that holds a scheduled forced run in force below its
	// power; its zero value is none.
	Limit core.ForcedLimit
	// Held says a policy preview found the load will not serve the demand now,
	// by Hold, or where that is none by Limit, which leaves it no room.
	Held bool
	Hold core.ForcedHold
}

// todayFacts are what a look at today needs of one load, all of it read, none
// written: a decision and a preview both build it, from the loop's own records.
type todayFacts struct {
	// startW and lead are what a latest start is worked out from, as the
	// decision's are.
	startW  float64
	lead    func(key string) func(time.Time, time.Duration) time.Duration
	zone    *time.Location
	now     time.Time
	cfg     core.Config
	in      core.Inputs
	prev    core.State
	learner deadline.Learner
	book    *deadline.Book
	occ     map[string]demand.Occurrence
	ov      demand.Override
	// surplusW is the expected surplus; nil, unknown, until a forecast gives it.
	surplusW *float64
	// live is the load's progress at its latest decision: a demand in force
	// shows the verdict and time the load shows.
	live Progress
}

// todayOf is what each of the load's standing entries does today. It never
// steps the deadline book or the learner: a demand not yet started is judged
// by [deadline.PlanDemand], the same step the decision takes, and nothing is
// recorded (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
func todayOf(load string, entries []demand.Entry, f todayFacts) []TodayDemand {
	served := demand.ServedDemands(f.zone, entries, f.occ, f.now, f.ov)
	out := make([]TodayDemand, 0, len(entries))
	for _, e := range entries {
		td := TodayDemand{Load: load, Entry: e}
		s, en, ok := spanToday(f.zone, e.Schedule, f.now)
		if !ok {
			out = append(out, td)
			continue
		}
		td.Applies, td.Start, td.End = true, s.In(f.zone), en.In(f.zone)
		switch {
		case !f.now.Before(en):
			td.State = TodayEnded
		case !f.now.Before(s):
			td.State = TodayActive
		default:
			td.State = TodayUpcoming
		}
		switch e.Kind {
		case demand.KindDemand:
			f.judge(&td, e, s, en, served)
		case demand.KindRun:
			f.runStop(&td, e, s, en)
		}
		out = append(out, td)
	}
	return out
}

// runStop is when a bounded scheduled forced run is expected to stop: the
// duration still to run, or the time the load's learned rate (never above the
// run's set power) needs for the energy still to draw, counted from the later
// of now and the window's start, and never past the window's end. It reads the
// window's record and the learner and records nothing (JRN-SET-POLICY-001.C6).
func (f todayFacts) runStop(td *TodayDemand, e demand.Entry, s, en time.Time) {
	if e.Bound == demand.BoundWindow || td.State == TodayEnded {
		return
	}
	var occ demand.Occurrence
	if o, ok := f.occ[e.Name]; ok && o.Start.Equal(s) && td.State == TodayActive {
		occ = o
	}
	if demand.BoundReached(e, occ) {
		td.BoundMet = true
		return
	}
	from := f.now
	if from.Before(s) {
		from = s
	}
	var left time.Duration
	if e.Bound == demand.BoundDuration {
		left = e.Duration - occ.Ran
	} else {
		powerW := e.PowerW
		if td.Limit.Holds() {
			powerW = math.Min(powerW, td.Limit.LevelW)
		}
		if !(powerW > 0) {
			td.StopUnknown = true
			return
		}
		left = f.learner.TimeToTarget(f.cfg.Deadline, e.EnergyWh-occ.EnergyWh, powerW)
		if left >= deadline.Forever {
			td.StopUnknown = true
			return
		}
	}
	td.StopExpected = from.Add(left)
	if td.StopExpected.After(en) {
		td.StopExpected = en
	}
	td.StopExpected = td.StopExpected.In(f.zone)
}

// judge is a demand's deadline, run time and verdict today.
func (f todayFacts) judge(td *TodayDemand, e demand.Entry, s, en time.Time, served []demand.Served) {
	target, delivered, by := e.TargetWh, 0.0, time.Time{}
	if e.HasDeadline {
		by = e.DeadlineOn(f.zone, s)
	}
	inForce := false
	if td.State == TodayActive {
		if i := slices.IndexFunc(served, func(sv demand.Served) bool { return sv.Key == e.Name }); i >= 0 {
			sv := served[i]
			target, delivered, by = sv.TargetWh, sv.DeliveredWh, sv.By
			inForce = f.inForce(sv)
		}
	}
	td.Deadline = by.In(f.zone)
	if by.IsZero() {
		td.Deadline = time.Time{}
	}
	if td.State == TodayEnded {
		if f.book != nil {
			for _, r := range f.book.Records {
				if r.Name == e.Name && r.Start.Equal(s) {
					td.HasOutcome, td.OutcomeMet, td.OutcomeStopped, td.OutcomeWords = true, r.Met, r.Stopped, r.Words
				}
			}
		}
		return
	}
	at := f.now
	if at.Before(s) {
		at = s
	}
	td.RunFrom = at.In(f.zone)
	remaining := max(target-delivered, 0)
	switch {
	case target <= 0:
		td.AtLeast = e.MinW > 0
		td.DependsOnSurplus = e.MinW <= 0
	case remaining <= 0:
		td.HasVerdict, td.Met, td.Reached = true, true, true
	case !by.IsZero():
		facts := deadline.Facts{Now: at, AchievableW: f.cfg.AchievableW(f.in), OffLeft: f.cfg.OffLeft(f.prev, at),
			StartW: f.startW, MostW: f.cfg.CeilingW(), TakenWh: delivered}
		if f.lead != nil {
			facts.Lead = f.lead(e.Name)
		}
		var prior deadline.Standing
		if occ := f.pending(e.Name, s); occ != nil && td.State == TodayActive {
			prior = occ.Standing()
		}
		j := deadline.PlanDemand(f.cfg.Deadline, f.learner, facts, by, remaining, prior, f.surplusW)
		td.HasVerdict = true
		if inForce {
			// The demand in force shows what the load shows
			// (DEC-DEADLINE-MISS-DECLARED-ONLY-WHEN-DETERMINED).
			td.Met, td.NotYetKnown = !f.live.WillMiss && !f.live.NotYetKnown, f.live.NotYetKnown
			td.Expected = f.live.Expected
		} else {
			occ := f.pending(e.Name, s)
			d := deadline.Determine(f.cfg.Deadline, f.learner, at, by, remaining, facts.AchievableW, 0, false,
				occ != nil && td.State == TodayActive && occ.MissDeclared)
			td.Met, td.NotYetKnown = d.Answer == deadline.AnswerMet, d.Answer == deadline.AnswerNotYetKnown
			td.Expected = d.Expected.In(f.zone)
			if d.Expected.IsZero() {
				td.Expected = time.Time{}
			}
		}
		td.NeedsGrid = j.Plan.Urgent
		if !j.Plan.Urgent {
			td.GridFrom = j.Plan.LatestStart.In(f.zone)
		}
	case e.MinW > 0:
		j := deadline.JudgeAtMinimum(f.cfg.Deadline, f.learner, at, en, remaining, e.MinW)
		td.HasVerdict, td.Met = true, j.Met
		if !j.Expected.IsZero() {
			td.Expected = j.Expected.In(f.zone)
		}
	default:
		td.DependsOnSurplus = true
	}
}

// inForce is whether the served demand is the one the load's latest decision
// is serving: the same demand, occurrence, target and deadline.
func (f todayFacts) inForce(sv demand.Served) bool {
	return f.live.Demand == sv.Key && f.live.HasTarget && !f.live.Deadline.IsZero() &&
		f.live.Deadline.Equal(sv.By) &&
		f.live.start.Equal(sv.Start) && f.live.TargetWh == sv.TargetWh
}

// pending is the deadline occurrence the book holds for the demand in the
// window that started at start, nil for none.
func (f todayFacts) pending(name string, start time.Time) *deadline.Occurrence {
	if f.book == nil {
		return nil
	}
	if p := f.book.Pending[name]; p != nil && p.Start.Equal(start) {
		return p
	}
	return nil
}

// spanToday is the occurrence of the window that belongs to today: one still
// running that began the day before, today's own once it has begun, one that
// began the day before and ended today, and today's still to begin. A span past
// midnight belongs to the day it began, and its end is excluded, so one ending
// at exactly the start of today is wholly yesterday's
// (REQ-DEMAND-WINDOWS-001.C1, JRN-SET-POLICY-001.C6).
func spanToday(zone *time.Location, w calendar.Weekly, now time.Time) (start, end time.Time, ok bool) {
	l := now.In(zone)
	yday := l.AddDate(0, 0, -1)
	ty, tm, td := l.Date()
	// The midnight a window's end reads as, so a zone that skips local midnight
	// ends yesterday's span at the same instant as the window's own end.
	midnight := calendar.Clock{}.At(zone, ty, tm, td, calendar.EndEdge)
	var ys, ye, ts, te time.Time
	yOK, tOK := slices.Contains(w.Days, yday.Weekday()), slices.Contains(w.Days, l.Weekday())
	if yOK {
		ys, ye = w.On(zone, yday)
	}
	if tOK {
		ts, te = w.On(zone, l)
	}
	// Yesterday's span that has not ended yet ends today, so it is the third
	// case below with the clock before its end.
	switch {
	case tOK && !now.Before(ts):
		return ts, te, true
	case yOK && ye.After(midnight):
		return ys, ye, true
	case tOK:
		return ts, te, true
	}
	return time.Time{}, time.Time{}, false
}

// todayFor is what the load's entries do today, from the loop's own records,
// read only. The caller holds mu.
func (l *Loop) todayFor(name string, entries []demand.Entry, ov demand.Override, snap todaySnap) []TodayDemand {
	if len(entries) == 0 {
		return nil
	}
	f := todayFacts{startW: snap.look.Load(name).StartW, lead: func(key string) func(time.Time, time.Duration) time.Duration { return snap.look.Lead(name, key) }, zone: l.o.Loads.Zone(), now: snap.now, cfg: snap.cfg, in: snap.in, prev: snap.prev, ov: ov, book: l.books[name], live: l.progress[name]}
	if snap.recap {
		f.live = Progress{}
	}
	if lr := l.learners[name]; lr != nil {
		f.learner = *lr
	}
	if tr := l.windows[name]; tr != nil {
		f.occ = tr.Occ
	}
	return todayOf(name, entries, f)
}

// holdToday gives the scheduled forced run in force, of the load's entries
// of today, the limit that holds it below its power at this decision, and
// reckons an energy bound's end at no more than that level
// (REQ-LIMITED-FORCED-RUN-002.C1). The caller holds mu.
func (l *Loop) holdToday(today []TodayDemand, name, entry string, lim core.ForcedLimit, cfg core.Config, now time.Time) {
	f := todayFacts{zone: l.o.Loads.Zone(), now: now, cfg: cfg}
	if lr := l.learners[name]; lr != nil {
		f.learner = *lr
	}
	if tr := l.windows[name]; tr != nil {
		f.occ = tr.Occ
	}
	for i := range today {
		td := &today[i]
		if td.Load != name || td.Entry.Name != entry || td.Entry.Kind != demand.KindRun || td.State != TodayActive || td.BoundMet {
			continue
		}
		td.Limit, td.StopExpected, td.StopUnknown = lim, time.Time{}, false
		// The span as [spanToday] gave it, whose end the stop never passes.
		f.runStop(td, td.Entry, td.Start, td.End)
	}
}

// holdBarredRun marks the scheduled run's row where the limits leave it no
// room and a bar holds the load too. The decision's reason names the bar in the
// limit's place, so the row is judged as a preview judges it
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
func holdBarredRun(today []TodayDemand, p pending, now time.Time) {
	run := p.cfg.ForcedRunNow(p.in, p.prev, now)
	if !run.Hold.Holds() || !run.Limit.Holds() || run.Limit.LevelW > 0 {
		return
	}
	for i := range today {
		td := &today[i]
		if td.Entry.Name == p.in.Standing.Entry && td.Entry.Kind == demand.KindRun && td.State == TodayActive && !td.BoundMet {
			td.Held, td.Hold, td.Limit, td.StopExpected, td.StopUnknown = true, run.Hold, run.Limit, time.Time{}, false
		}
	}
}

// todaySnap is the snapshot's view of one load at a decision.
type todaySnap struct {
	now  time.Time
	cfg  core.Config
	in   core.Inputs
	prev core.State
	// look is what the latest starts read of the loads, as they are shown.
	look deadline.Outlook
	// recap says the verdicts are judged under a cap other than the one in force.
	recap bool
}

// rankedToday puts every load's demands in the one priority order, the
// listing order kept among equals.
func rankedToday(all []TodayDemand) []TodayDemand {
	sort.SliceStable(all, func(i, j int) bool { return all[i].Entry.Rank < all[j].Entry.Rank })
	return all
}

// judgedInputs are the load's inputs as the decision and a preview judge its
// holds: the snapshot's, with whether a commissioning pass covers the load and
// whether a check claims it, which the load gate judges.
func (l *Loop) judgedInputs(name string, snap load.Snapshot) core.Inputs {
	in := snap.Inputs(name)
	covered := false
	r, reported := snap.Report(name)
	if reported && l.o.Passes != nil {
		covered, _ = l.o.Passes.Covers(name, r)
	}
	// A load that has never reported is not known to lack a pass.
	in.Uncommissioned, in.UnderCheck = !covered && !r.LastReport.IsZero(), l.o.Loads.Claimed(name)
	for n, w := range l.gives {
		if n != name {
			in.OthersGiveW += w
		}
	}
	in.OthersKeptW = l.othersKept(name)
	return in
}

// othersKept is what the other loads' minimum offers hold that they are not
// drawing, as the latest allocation saw them ([core.Inputs.OthersKeptW]).
func (l *Loop) othersKept(name string) (w float64) {
	for n, k := range l.keeps {
		if n != name {
			w += k
		}
	}
	return w
}

// holds reports whether a run judged by the core is held, or has no room.
func holds(run core.ForcedRun) bool {
	return run.Hold.Holds() || run.Limit.Holds() && !(run.Limit.LevelW > 0)
}

// holdRows marks each row of the load's demands that the load will not serve:
// the rows in force, and those still to begin that a stop, a protection or
// restart time, spent restarts or a missing commissioning pass is known to
// outlast. A held row states no verdict and no time it is expected
// by. A scheduled run that a limit holds below its power says so, as the plan
// in force does (OBL-USABILITY-001.C3, REQ-LIMITED-FORCED-RUN-002.C1).
func (l *Loop) holdRows(rows []TodayDemand, name string, cfg core.Config, in core.Inputs, now time.Time, look deadline.Outlook) {
	for i := range rows {
		td := &rows[i]
		if !td.Applies || td.State == TodayEnded || td.Reached || td.BoundMet {
			continue
		}
		asked := in
		if td.Entry.Kind == demand.KindRun && in.Request.Kind == core.RequestNone {
			asked.Request = core.Request{Kind: core.RequestForced, W: td.Entry.PowerW}
		}
		// A scheduled run turns other loads' surplus-drawn power down at once,
		// so it is judged by the room that leaves; a demand waits for room
		// another load will give up.
		var run core.ForcedRun
		var held bool
		if td.Entry.Kind == demand.KindRun {
			run = l.heldNow(name, cfg, asked, now)
			held = holds(run)
		} else {
			run, held = l.demandHeld(name, cfg, asked, now, look)
		}
		if td.State == TodayUpcoming {
			h, o := run.Hold, run.Hold.Outlook()
			lasts := o.Never || o.NotBefore.After(td.Start) || h.Stopped && (h.StopEndsAt.IsZero() || h.StopEndsAt.After(td.Start))
			if !lasts {
				continue
			}
		}
		if !held {
			// The one-off request's limit is not the scheduled run's.
			if td.Entry.Kind == demand.KindRun && in.Request.Kind == core.RequestNone && td.State == TodayActive {
				if r := cfg.ForcedRunNow(asked, l.states[name], now); r.Limit.Holds() {
					r.Limit.Scheduled = true
					l.holdToday(rows, name, td.Entry.Name, r.Limit, cfg, now)
				}
			}
			continue
		}
		td.Hold, td.Limit = run.Hold, run.Limit
		td.HasVerdict, td.Met, td.NotYetKnown, td.NeedsGrid, td.AtLeast, td.DependsOnSurplus = false, false, false, false, false, false
		td.Expected, td.GridFrom, td.StopExpected, td.StopUnknown = time.Time{}, time.Time{}, time.Time{}, false
		td.Held = true
	}
}

// PreviewPolicy is what the policy would do today, were it in force now: each
// of its demands judged by the decision's own planning step, from the records
// the loop holds now. It changes nothing: no request, standing demand, window
// record, deadline occurrence or learned rate (OBL-USABILITY-001.C3).
func (l *Loop) PreviewPolicy(p config.Policy) []TodayDemand {
	l.mu.Lock()
	defer l.mu.Unlock()
	snap := l.o.Loads.Snapshot()
	now := snap.Time()
	look := l.outlook(snap, l.shownAhead(snap, now, p.DemandsOf, l.bookOf, p.PeakImportCapW), now)
	var all []TodayDemand
	for _, n := range l.o.Loads.Names() {
		cfg, in := snap.Config(n), l.judgedInputs(n, snap)
		// Judged with the candidate's own import cap, so the load's live
		// verdict, judged under another, is not shown for it.
		recap := in.PeakCapW != p.PeakImportCapW
		in.PeakCapW = p.PeakImportCapW
		sess, ended := l.sessionAt(n, cfg, in, now)
		_, v := l.reqs[n].At(now, l.o.Loads.Zone(), sess, ended, cfg.Load.Conversion())
		ov := l.overrideOf(n, v, sess, cfg, l.reportedLevel(n, snap, cfg, now))
		rows := l.todayFor(n, p.DemandsOf(n), ov, todaySnap{now: now, cfg: cfg, in: in, prev: l.states[n], recap: recap, look: look})
		l.holdRows(rows, n, cfg, l.governedAhead(n, p.DemandsOf(n), ov, cfg, requested(in, v), now, look), now, look)
		all = append(all, rows...)
	}
	return rankedToday(all)
}

// RequestPreview is what a request, or the withdrawal of one, would do now if
// it were applied (OBL-USABILITY-001.C3).
type RequestPreview struct {
	// Now is the instant it is judged at, in the site's zone.
	Now time.Time
	// Kind is the request's kind, and Withdrawn is set where it is a withdrawal.
	Kind      request.Kind
	Withdrawn bool
	// NoChange says applying it would change nothing.
	NoChange bool
	// A target's outcome: Reached says it is already reached; Expected when it
	// is expected to be reached, zero where it is not expected at all, which is
	// when the load can deliver nothing (CannotDeliver). Deadline is its
	// deadline, zero for none, and Met whether it is expected by it. NeedsGrid
	// says it needs grid import now; GridFrom is when grid draw begins if the
	// target is still short.
	TargetWh      float64
	Reached       bool
	Expected      time.Time
	CannotDeliver bool
	Deadline      time.Time
	Met           bool
	// NotYetKnown says the deadline demand is neither met nor missed yet; Met
	// is false and Expected is zero (DEC-DEADLINE-MISS-DECLARED-ONLY-WHEN-DETERMINED).
	NotYetKnown bool
	NeedsGrid   bool
	GridFrom    time.Time
	// A forced run's power and end: PowerW is its power at the load's own step,
	// Until its stated end, zero for none, and EnergyWh the energy it stops at
	// where that bounds it. Limit is the limit that holds it below its power as
	// the site reads now, and OwnMaximum says that is the load's own maximum.
	PowerW     float64
	Until      time.Time
	EnergyWh   float64
	Limit      core.ForcedLimit
	OwnMaximum bool
	// Hold is what outranks the limits and keeps it lower; on a stop or a
	// target it is what keeps the load from doing what is asked.
	Hold core.ForcedHold
	// EndsWithSession says the run lapses when the load's session ends: it is
	// a request's, on a load that has sessions.
	EndsWithSession bool
	// After is what the load does once a withdrawal has taken effect.
	After After
}

// After is what the load does after a withdrawal: the one-off requests that
// remain and the standing policy.
type After struct {
	Stop, Forced, Target bool
	ForcedW              float64
	ForcedEnds           string
	// ForcedLimit is the limit that holds the remaining forced run now, and
	// ForcedHold what outranks the limits and does. Scheduled
	// says the run that remains is the standing policy's, whose limit is said
	// only beside a hold. Now is the instant judged at, and Until the run's stated end,
	// zero for none.
	ForcedLimit core.ForcedLimit
	ForcedHold  core.ForcedHold
	Scheduled   bool
	// Held and HeldLimit are, with no forced run remaining, what keeps the load
	// from doing what governs next, or from stopping.
	Held      core.ForcedHold
	HeldLimit core.ForcedLimit
	// Off says the load is then meant to be off.
	Off        bool
	Now, Until time.Time
	// EndsWithSession says the remaining forced run lapses when the load's
	// session ends; the standing policy's scheduled run does not.
	EndsWithSession bool
	TargetText      string
	// Standing is the standing demand that governs, empty for none; Governed
	// says the load has standing demands at all.
	Standing string
	Governed bool
	// TargetReached says the remaining one-off target is already reached. A
	// target that is not, with no standing demand governing, is served as the
	// load's own demand. AllReached says no one-off target remains and every
	// standing demand covering now has reached its target or bound.
	TargetReached, AllReached bool
}

// PreviewRequest is what the request would do now if the load took it, and
// the reasons it would be refused. It changes nothing: not the load's
// requests, its records, its learned rate or its command.
func (l *Loop) PreviewRequest(name string, r request.Request) (RequestPreview, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cand, err := l.admit(name, r)
	if err != nil {
		return RequestPreview{}, err
	}
	return l.preview(name, cand, RequestPreview{Kind: r.Kind, PowerW: r.W, EnergyWh: r.EnergyWh}), nil
}

// PreviewWithdraw is what withdrawing the request of the kind would do now.
func (l *Loop) PreviewWithdraw(name string, kind request.Kind) (RequestPreview, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !slices.Contains(l.o.Loads.Names(), name) {
		return RequestPreview{}, fmt.Errorf("there is no load %q to withdraw the request of", name)
	}
	return l.preview(name, l.reqs[name].Withdraw(kind), RequestPreview{Kind: kind, Withdrawn: true}), nil
}

// preview judges the candidate request book against the one in force at the
// decision's instant. The caller holds mu.
func (l *Loop) preview(name string, cand request.Book, p RequestPreview) RequestPreview {
	snap := l.o.Loads.Snapshot()
	cfg, in, now := snap.Config(name), l.judgedInputs(name, snap), snap.Time()
	zone := l.o.Loads.Zone()
	sess, ended := l.sessionAt(name, cfg, in, now)
	_, v0 := l.reqs[name].At(now, zone, sess, ended, cfg.Load.Conversion())
	_, v1 := cand.At(now, zone, sess, ended, cfg.Load.Conversion())
	books := func(n string) request.Book {
		if n == name {
			return cand
		}
		return l.bookOf(n)
	}
	look := l.outlook(snap, l.shownAhead(snap, now, l.standingOf, books, in.PeakCapW), now)
	p.Now, p.NoChange = now.In(zone), sameView(v0, v1)
	switch {
	case p.Withdrawn:
		lv := l.reportedLevel(name, snap, cfg, now)
		ov := l.overrideOf(name, v1, sess, cfg, lv)
		// The demand named is the one the next decision would serve, so it is
		// judged as the decision judges it, urgency included
		// (DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION,
		// DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST).
		served := demand.ServedDemands(zone, l.standing[name], l.windowOcc(name), now, ov)
		out := demand.ResolveWithPlans(zone, l.standing[name], l.windowOcc(name), now, ov, l.plansAhead(name, served, cfg, in, now, look))
		p.After = After{Stop: v1.Command == request.Stop, Forced: v1.Command == request.Forced, ForcedW: v1.W, ForcedEnds: v1.Ends,
			Target: v1.Target.Set(), TargetText: v1.Target.Text, Standing: out.Entry, Governed: out.Governed,
			TargetReached: ov.Reached(), AllReached: out.Reached && !v1.Target.Set(), Now: p.Now}
		if out.Entry == demand.OwnEntry {
			p.After.Standing = ""
		}
		// A forced run left in place is the remaining one-off, or failing one the
		// standing policy's scheduled run, which a stop outranks
		// (DEF-FORCED-RUN).
		p.After.Scheduled = !p.After.Forced && !p.After.Stop && out.RunW > 0
		if p.After.Forced || p.After.Scheduled {
			with, end := requested(in, v1), v1.EndsAt
			if p.After.Scheduled {
				with.Standing, end = out, out.EndsAt
			}
			run := cfg.ForcedRunNow(with, l.states[name], now)
			p.After.ForcedLimit, p.After.ForcedHold = run.Limit, run.Hold
			p.After.EndsWithSession = p.After.Forced && !cfg.Load.AlwaysAvailable
			if !end.IsZero() {
				p.After.Until = end.In(zone)
			}
		} else {
			with := requested(in, v1)
			with = governedBy(with, out, cfg)
			off := p.After.Stop || p.After.TargetReached && p.After.Standing == "" || p.After.AllReached ||
				out.Governed && out.Entry == ""
			p.After.Off = off
			if off {
				// The load is to be off: only a link that carries nothing, or a
				// protection that delays the stop, keeps it from that.
				if h := cfg.StopNow(with, l.states[name], now); h.Lost || h.Stopping {
					h.Stopped = p.After.Stop
					p.After.Held = h
				}
			} else if run, held := l.demandHeld(name, cfg, with, now, look); held {
				p.After.Held, p.After.HeldLimit = run.Hold, run.Limit
			}
		}
	case p.Kind == request.Stop:
		if h := cfg.StopNow(requested(in, v1), l.states[name], now); h.Lost || h.Stopping {
			p.Hold = h
		}
	case p.Kind == request.Forced:
		run := cfg.ForcedRunNow(requested(in, v1), l.states[name], now)
		p.PowerW, p.Limit, p.OwnMaximum, p.Hold = run.PowerW, run.Limit, run.OwnMaximum, run.Hold
		p.EndsWithSession = !cfg.Load.AlwaysAvailable
		if !v1.EndsAt.IsZero() {
			p.Until = v1.EndsAt.In(zone)
		}
	case p.Kind == request.Goal:
		l.previewTarget(name, &p, v1, sess, cfg, in, l.reportedLevel(name, snap, cfg, now), now, look)
		p.EndsWithSession = !cfg.Load.AlwaysAvailable
	}
	return p
}

// previewTarget is a target's expectation: the demand the one-off target
// governs, judged by the planning step the decision takes. The caller holds mu.
func (l *Loop) previewTarget(name string, p *RequestPreview, v request.View, sess request.Session, cfg core.Config, in core.Inputs, lv levelReading, now time.Time, look deadline.Outlook) {
	zone := l.o.Loads.Zone()
	ov := l.overrideOf(name, v, sess, cfg, lv)
	served := demand.ServedDemands(zone, l.standing[name], l.windowOcc(name), now, ov)
	s, ok := oneOffServed(p, served)
	if !ok {
		return
	}
	p.TargetWh = s.TargetWh
	remaining := max(s.TargetWh-s.DeliveredWh, 0)
	if remaining <= 0 {
		p.Reached = true
		return
	}
	// A held load's target states no verdict and declares no miss.
	if run, held := l.demandHeld(name, cfg, l.governedAhead(name, l.standing[name], ov, cfg, requested(in, v), now, look), now, look); held {
		p.Hold, p.Limit = run.Hold, run.Limit
		if !s.By.IsZero() {
			p.Deadline = s.By.In(zone)
		}
		return
	}
	var lr deadline.Learner
	if x := l.learners[name]; x != nil {
		lr = *x
	}
	if s.By.IsZero() {
		ttt := lr.TimeToTarget(cfg.Deadline, remaining, cfg.AchievableW(in))
		if ttt >= deadline.Forever {
			p.CannotDeliver = true
			return
		}
		p.Expected = now.Add(ttt).In(zone)
		return
	}
	f := todayFacts{book: l.books[name], live: l.progress[name]}
	occ := f.pending(s.Key, s.Start)
	facts := l.factsAhead(name, cfg, in, now, look)
	facts.TakenWh, facts.Lead = s.DeliveredWh, facts.Leads(s.Key)
	j := planAhead(cfg, lr, facts, occ, s.By, remaining)
	p.Deadline, p.NeedsGrid = s.By.In(zone), j.Plan.Urgent
	var expected time.Time
	switch {
	case f.inForce(s):
		// The demand already in force shows what the load shows.
		p.Met, p.NotYetKnown, expected = !f.live.WillMiss && !f.live.NotYetKnown, f.live.NotYetKnown, f.live.Expected
	default:
		d := deadline.Determine(cfg.Deadline, lr, now, s.By, remaining, facts.AchievableW, 0, false, occ != nil && occ.MissDeclared)
		p.Met, p.NotYetKnown, expected = d.Answer == deadline.AnswerMet, d.Answer == deadline.AnswerNotYetKnown, d.Expected
	}
	switch {
	case p.NotYetKnown:
	case expected.IsZero():
		p.CannotDeliver = true
	default:
		p.Expected = expected.In(zone)
	}
	if !j.Plan.Urgent {
		p.GridFrom = j.Plan.LatestStart.In(zone)
	}
}

// factsAhead is what a look at the next decision's plan reads of the load. The
// caller holds mu.
func (l *Loop) factsAhead(name string, cfg core.Config, in core.Inputs, now time.Time, look deadline.Outlook) deadline.Facts {
	return deadline.Facts{Now: now, AchievableW: cfg.AchievableW(in), OffLeft: cfg.OffLeft(l.states[name], now),
		StartW: look.Load(name).StartW, MostW: cfg.CeilingW(),
		Leads: func(key string) func(time.Time, time.Duration) time.Duration { return look.Lead(name, key) }}
}

// planAhead is the decision's planning step for one demand, read only: from
// the urgency its pending occurrence already holds, nil for none.
func planAhead(cfg core.Config, lr deadline.Learner, facts deadline.Facts, occ *deadline.Occurrence, by time.Time, remaining float64) deadline.Judged {
	var prior deadline.Standing
	if occ != nil {
		prior = occ.Standing()
	}
	return deadline.PlanDemand(cfg.Deadline, lr, facts, by, remaining, prior, nil)
}

// plansAhead is the plan the next decision would give each served deadline
// demand, worked out without stepping the deadline records. As there, a demand
// whose occurrence is finished, or whose target is reached, has none. The
// caller holds mu.
func (l *Loop) plansAhead(name string, served []demand.Served, cfg core.Config, in core.Inputs, now time.Time, look deadline.Outlook) map[string]deadline.Plan {
	var lr deadline.Learner
	if x := l.learners[name]; x != nil {
		lr = *x
	}
	f, facts := todayFacts{book: l.books[name]}, l.factsAhead(name, cfg, in, now, look)
	plans := map[string]deadline.Plan{}
	for _, d := range demand.DeadlinesOf(served) {
		occ := f.pending(d.Key, d.Start)
		if occ != nil && occ.Done || d.DeliveredWh >= d.TargetWh {
			continue
		}
		facts.TakenWh, facts.Lead = d.DeliveredWh, facts.Leads(d.Key)
		plans[d.Key] = planAhead(cfg, lr, facts, occ, d.Deadline, d.TargetWh-d.DeliveredWh).Plan
	}
	return plans
}

// oneOffServed is the one-off target among the served demands. Where none is
// served, applying the request changes no target, so the preview says it would
// change nothing and never a zero target (OBL-USABILITY-001.C3).
func oneOffServed(p *RequestPreview, served []demand.Served) (demand.Served, bool) {
	i := slices.IndexFunc(served, func(s demand.Served) bool { return s.OneOff })
	if i < 0 {
		p.NoChange = true
		return demand.Served{}, false
	}
	return served[i], true
}

// heldNow is [core.Config.HeldNow] with what the decision itself would command
// on the inputs, read from the decision step and sent nowhere. The caller holds
// mu.
func (l *Loop) heldNow(name string, cfg core.Config, in core.Inputs, now time.Time) core.ForcedRun {
	d, _ := (Core{}).Decide(cfg, in, l.states[name], now)
	return cfg.HeldNow(in, l.states[name], now, d.Command.W())
}

// demandHeld is [core.Config.DemandHeld] in the room the outlook leaves the
// load, an import cap's room being what the house load now leaves of it, more
// than all of it on surplus (DEC-PREVIEW-START-PROMISE-FROM-EVERY-HOLD). The
// caller holds mu.
func (l *Loop) demandHeld(name string, cfg core.Config, in core.Inputs, now time.Time, look deadline.Outlook) (core.ForcedRun, bool) {
	d, _ := (Core{}).Decide(cfg, in, l.states[name], now)
	x := look.Load(name)
	// The outlook's cap is less the recent mean house load; a hold is read
	// from the house load now.
	capW := x.CapW + l.house.mean(now, l.houseOver) - l.houseNow(cfg, in, now)
	return cfg.DemandHeld(in, l.states[name], now, d.Command.W(), capW, x.LeftA, x.AmpsPerW)
}

// houseNow is the grid's import as it reads now less what the controlled loads
// draw, so room another load will give up is not counted against a cap; zero
// with no fresh reading, and below zero on surplus. The caller holds mu.
func (l *Loop) houseNow(cfg core.Config, in core.Inputs, now time.Time) float64 {
	if !cfg.Site.Grid.Fresh(in.Site.Grid, now) {
		return 0
	}
	w, snap := in.Site.Grid.Value, l.o.Loads.Snapshot()
	for _, n := range l.o.Loads.Names() {
		if r, ok := snap.Report(n); ok && snap.Config(n).DrawFresh(r.Draw, now) {
			w -= max(r.Draw.Value, 0)
		}
	}
	return w
}

// governedAhead gives the inputs what the next decision would read of the
// load's standing demands and one-off target, worked out without stepping any
// record. The caller holds mu.
func (l *Loop) governedAhead(name string, entries []demand.Entry, ov demand.Override, cfg core.Config, in core.Inputs, now time.Time, look deadline.Outlook) core.Inputs {
	if len(entries) == 0 && ov.TargetWh <= 0 {
		return in
	}
	zone := l.o.Loads.Zone()
	served := demand.ServedDemands(zone, entries, l.windowOcc(name), now, ov)
	out := demand.ResolveWithPlans(zone, entries, l.windowOcc(name), now, ov, l.plansAhead(name, served, cfg, in, now, look))
	return governedBy(in, out, cfg)
}

// governedBy is the inputs under the outcome of the standing demands, as
// [Loop.withStanding] gives them to a decision.
func governedBy(in core.Inputs, out demand.Outcome, cfg core.Config) core.Inputs {
	in.Standing, in.AllowanceW = out, out.AllowanceW
	if out.Urgent {
		in.AllowanceW = math.Max(in.AllowanceW, cfg.CeilingW())
	}
	return in
}

// standingOf is the load's standing demands in force. The caller holds mu.
func (l *Loop) standingOf(name string) []demand.Entry { return l.standing[name] }

// bookOf is the load's one-off requests in force. The caller holds mu.
func (l *Loop) bookOf(name string) request.Book { return l.reqs[name] }

// windowOcc is the load's standing demands' window records, read only.
func (l *Loop) windowOcc(name string) map[string]demand.Occurrence {
	if tr := l.windows[name]; tr != nil {
		return tr.Occ
	}
	return nil
}

// sameView is whether two views of the requests in force command the load the
// same: the same stop or forced run to the same end, the same target by the
// same deadline.
func sameView(a, b request.View) bool {
	return a.Command == b.Command && a.W == b.W && a.EndsAt.Equal(b.EndsAt) && a.Ends == b.Ends &&
		a.Target.Wh == b.Target.Wh && a.Target.By.Equal(b.Target.By)
}
