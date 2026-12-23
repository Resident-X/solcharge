package core_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/calendar"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/request"
)

// dcfg is the base configuration with the deadline model tuned: a 15 minute
// margin, the cautious rate at the load's floor.
func dcfg() core.Config {
	cfg := coretest.Cfg
	cfg.Deadline = deadline.Config{Margin: 15 * time.Minute, Runs: 3, MinRun: 5 * time.Minute, Tolerance: 0.1,
		DefaultRateW: cfg.Load.FloorW, MaxRecords: 5}
	return cfg
}

// dplan is the plan of [plan] with the deadline model composed above the
// standing demands and the one-off request, as the control loop composes it
// for a decision; it adds no rule of its own.
type dplan struct {
	*plan
	dbook deadline.Book
	lr    deadline.Learner
	// planOf is the model's plan for each deadline demand at the latest step.
	planOf map[string]deadline.Plan
	// yield is the share of the load's draw that reaches its target, and regWh
	// the load's cumulative energy register: a load that delivers less than it
	// draws, or no less.
	yield, regWh float64
	trk          demand.Tracker
}

func newDPlan(t *testing.T, surplusW float64, entries ...demand.Entry) *dplan {
	return &dplan{plan: newPlan(t, dcfg(), surplusW, entries...), yield: 1}
}

func (p *dplan) tick() core.Decision {
	p.t.Helper()
	now := p.next()
	sess, ended := p.sess.Step(p.l.Available, p.cfg.SessionAbsence, now)
	if ended {
		p.deliveredWh = 0
	}
	book, v := p.book.At(now, p.cfg.Zone, sess, ended, p.cfg.Load.Conversion())
	p.sess, p.book, p.view = sess, book, v
	ov := demand.Override{}
	if v.Target.Set() {
		ov = demand.Override{TargetWh: v.Target.Wh, DeliveredWh: p.deliveredWh, Text: v.Target.Text, Ends: v.TargetEnds,
			By: v.Target.By, Since: v.Target.Since}
	}
	// What the loop does: the deadline model, then the demands resolved with
	// its plans, an urgent demand's guaranteed draw being the most the load
	// can draw.
	in := &p.l.In
	p.lr.Observe(p.cfg.Deadline, now, deadline.Register{Wh: p.regWh, At: now, Fresh: true}, p.l.Drawing(), deadline.Sent{W: p.l.D.Command.W(), CmdW: p.l.D.Command.W(), MostW: p.cfg.CeilingW(), StepW: p.cfg.StepW()}, true, p.l.Drawing() > 0, time.Minute)
	p.trk.Observe(time.UTC, p.entries, now, p.regWh, true, p.l.Drawing() > 0, time.Minute)
	f := deadline.Facts{Now: now, AchievableW: p.cfg.AchievableW(*in), DrawW: p.l.Drawing(), DrawFresh: true,
		Binding: string(p.l.D.Binding), Zone: time.UTC, MaxGap: time.Minute,
		Words: func(b string) string { return core.BindingWords(core.Binding(b)) }}
	p.planOf = p.dbook.Step(p.cfg.Deadline, p.lr, f, demand.Deadlines(time.UTC, p.entries, p.trk.Occ, now, ov))
	p.out = demand.ResolveWithPlans(time.UTC, p.entries, p.trk.Occ, now, ov, p.planOf)
	in.Request = core.Request{}
	switch v.Command {
	case request.Stop:
		in.Request = core.Request{Kind: core.RequestStop, Ends: v.Ends}
	case request.Forced:
		in.Request = core.Request{Kind: core.RequestForced, W: v.W, Ends: v.Ends}
	}
	in.OneOff, in.Standing = v.Target, p.out
	p.l.AllowanceW = p.out.AllowanceW
	if p.out.Urgent {
		p.l.AllowanceW = max(p.l.AllowanceW, p.cfg.AchievableW(*in))
	}
	if p.l.Available {
		p.deliveredWh += p.l.Drawing() * 5 / 3600 * p.yield
		p.regWh += p.l.Drawing() * 5 / 3600 * p.yield
	}
	return p.l.Tick()
}

func (p *dplan) run(d time.Duration) core.Decision {
	p.t.Helper()
	var last core.Decision
	for range int(d / (5 * time.Second)) {
		last = p.tick()
	}
	return last
}

// untilUrgent ticks until the demand is urgent, giving the time that took, or
// fails after limit.
func (p *dplan) untilUrgent(limit time.Duration) time.Duration {
	p.t.Helper()
	for range int(limit / (5 * time.Second)) {
		p.tick()
		if p.out.Urgent {
			return p.l.Now.Sub(coretest.T0)
		}
	}
	p.t.Fatalf("not urgent within %v: %+v", limit, p.out)
	return 0
}

// a target of 2800 Wh by four hours on: at the cautious 1400 W it needs two
// hours, so the latest start, with the 15 minute margin, is 1 h 45 min on.
const (
	dTargetWh    = 2800.0
	dLatestStart = time.Hour + 45*time.Minute
)

func oneOffBy(by time.Duration) request.Request {
	r := request.Request{Kind: request.Goal, WantWh: dTargetWh}
	if by != 0 {
		r.By = coretest.At(by)
	}
	return r
}

// REQ-ONE-OFF-LIFETIME-001.C4, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: a one-off deadline makes the load's
// highest-priority active demand a deadline demand for the session, in virtual
// time at the decision boundary with the request as an input. Positive: with
// two demands active the higher-priority one carries it, urgent at its latest
// start, which is one step later than the near-miss, the step before; the
// decision says what ends it in plain words. Near-miss: the lower-priority
// demand carries none. Boundary: a single active demand carries it.
func TestOneOffDeadlineIsCarriedByTheHighestPriorityActiveDemand(t *testing.T) {
	p := newDPlan(t, 0, allDay("high", 1, 0, 0), allDay("low", 2, 0, 0))
	p.tick() // the session starts before the request
	p.set(oneOffBy(4 * time.Hour))
	// One step before the latest start: not urgent, off with no surplus.
	for p.next().Before(coretest.At(dLatestStart)) {
		if d := p.tick(); d.Command.W() != 0 || p.out.Urgent {
			t.Fatalf("at %v, before the latest start: %+v, %+v, want off and not urgent", p.l.Now.Sub(coretest.T0), d, p.out)
		}
	}
	d := p.tick() // the latest start
	if got := p.l.Now.Sub(coretest.T0); got != dLatestStart {
		t.Fatalf("setup: the step is at %v", got)
	}
	if !p.out.Urgent || p.out.Entry != "high" || d.Command.W() < p.cfg.AchievableW(p.l.In) {
		t.Fatalf("at the latest start: %+v, %+v, want the higher-priority demand urgent at the most the load can draw", p.out, d)
	}
	if !strings.Contains(d.Reason, "urgent") || !strings.Contains(d.Reason, "the session ends") ||
		!strings.Contains(d.Reason, "the target is reached") {
		t.Errorf("the reason %q does not say it is urgent and what ends it", d.Reason)
	}
	// OBL-USABILITY-001.C1: the ending is said once in the decision's reason.
	if n := strings.Count(d.Reason, "is reached"); n != 1 {
		t.Errorf("the reason %q says \"is reached\" %d times, want once", d.Reason, n)
	}
	plainWords(t, "the urgent decision's reason", d.Reason)
	if _, ok := p.dbook.Pending["low"]; ok || p.dbook.Pending["high"] == nil {
		t.Errorf("the occurrences %v, want the deadline carried by the higher-priority demand only", p.dbook.Pending)
	}
	// Boundary: with a single active demand, it carries the deadline.
	s := newDPlan(t, 0, allDay("only", 1, 0, 0))
	s.tick()
	s.set(oneOffBy(4 * time.Hour))
	if got := s.untilUrgent(2 * time.Hour); got != dLatestStart || s.out.Entry != "only" {
		t.Errorf("a single demand became urgent at %v (%+v), want %v", got, s.out, dLatestStart)
	}
}

// REQ-ONE-OFF-LIFETIME-001.C4, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: with no deadline given the demand keeps the one
// it had, and the one-off target replaces its target.
func TestOneOffTargetKeepsTheDeadlineTheDemandHad(t *testing.T) {
	own := allDay("evening", 1, 0, 100)
	own.HasDeadline, own.Deadline = true, calendarClock(16, 0)
	p := newDPlan(t, 0, own)
	p.tick()
	p.set(oneOffBy(0))
	if got := p.untilUrgent(3 * time.Hour); got != dLatestStart {
		t.Errorf("urgent at %v, want %v: its own 16:00 deadline over the one-off target", got, dLatestStart)
	}
	// A deadline given replaces it: four hours on, not two.
	q := newDPlan(t, 0, own)
	q.tick()
	q.set(oneOffBy(3 * time.Hour))
	if got := q.untilUrgent(3 * time.Hour); got != 45*time.Minute {
		t.Errorf("urgent at %v, want 45m for the given deadline", got)
	}
}

// REQ-ONE-OFF-LIFETIME-001.C4: a one-off target set with no standing demand
// active is served as a demand of its own, by its deadline if one was given
// (urgent at its latest start, with the grid) and from surplus only otherwise.
func TestOneOffTargetWithNoStandingDemandIsServedByItsDeadline(t *testing.T) {
	p := newDPlan(t, 0, offDay("mondays", 1))
	p.tick()
	p.set(oneOffBy(4 * time.Hour))
	got := p.untilUrgent(3 * time.Hour)
	if got != dLatestStart || p.out.Entry != demand.OwnEntry || p.l.D.Command.W() == 0 {
		t.Fatalf("by its deadline: urgent at %v (%+v), %+v, want its own demand at its latest start %v, drawing", got, p.out, p.l.D, dLatestStart)
	}
	for _, w := range []string{"urgent", "the session ends", "the target is reached"} {
		if !strings.Contains(p.l.D.Reason, w) {
			t.Errorf("the reason %q does not say %q", p.l.D.Reason, w)
		}
	}
	// OBL-USABILITY-001.C1: alone too, the ending is said once.
	if n := strings.Count(p.l.D.Reason, "is reached"); n != 1 {
		t.Errorf("the reason %q says \"is reached\" %d times, want once", p.l.D.Reason, n)
	}
	// With no deadline it stays surplus only: no surplus, no draw, ever.
	q := newDPlan(t, 0, offDay("mondays", 1))
	q.tick()
	q.set(oneOffBy(0))
	for range 4 * 720 {
		if d := q.tick(); d.Command.W() != 0 || q.out.Urgent {
			t.Fatalf("with no deadline: %+v, %+v, want surplus only and off", d, q.out)
		}
	}
}

// REQ-LATE-DEADLINE-001.C1, REQ-LATE-DEADLINE-001.C2, REQ-DEADLINE-OUTCOME-001.C1: a demand that becomes active after its latest
// start is urgent at once and its load draws the most it may; after its
// deadline passes unmet it stays urgent until the target is reached, the
// record then saying missed, how far short and when it was reached
// (REQ-LATE-DEADLINE-001, REQ-DEADLINE-OUTCOME-001).
func TestALateDemandIsUrgentAtOnceAndAMissedDeadlineStaysUrgent(t *testing.T) {
	p := newDPlan(t, 0, allDay("d", 1, 0, 0))
	p.tick()
	r := request.Request{Kind: request.Goal, WantWh: 5000, By: coretest.At(10 * time.Minute)}
	p.set(r)
	d := p.tick()
	if !p.out.Urgent || d.Command.W() < p.cfg.AchievableW(p.l.In) {
		t.Fatalf("a deadline already too close: %+v, %+v, want urgent at once and drawing the most it may", p.out, d)
	}
	for p.l.Now.Before(coretest.At(10*time.Minute + 5*time.Second)) {
		p.tick()
	}
	if len(p.dbook.Records) != 0 {
		t.Fatalf("a record before the occurrence ended: %+v", p.dbook.Records)
	}
	// After the deadline, unmet, it stays urgent and still draws.
	d = p.run(10 * time.Minute)
	if !p.out.Urgent || d.Command.W() < p.cfg.AchievableW(p.l.In) || !strings.Contains(d.Reason, "stays urgent") {
		t.Fatalf("after the deadline: %+v, %+v, want it still urgent, drawing, and saying so", p.out, d)
	}
	plainWords(t, "the missed deadline's reason", d.Reason)
	// Until the target is reached; then it is off and the record is written.
	for range 600 {
		if d = p.tick(); d.Command.W() == 0 {
			break
		}
	}
	if d.Command.W() != 0 || len(p.dbook.Records) != 1 {
		t.Fatalf("after the target: %+v, records %+v, want off and one record", d, p.dbook.Records)
	}
	rec := p.dbook.Records[0]
	if rec.Met || rec.ShortfallWh <= 0 || rec.ShortfallWh >= 5000 || rec.ReachedAt.IsZero() || rec.Cause == "" {
		t.Errorf("the record %+v, want missed, short at the deadline, reached later, with a cause", rec)
	}
	plainWords(t, "the record", rec.Words)
	plainWords(t, "the record's cause", rec.CauseWords)
}

func calendarClock(h, m int) calendar.Clock { return calendar.Clock{Hour: h, Minute: m} }

// offDay is a standing demand on Mondays only: none is active on the tests' Friday.
func offDay(name string, rank int) demand.Entry {
	e := allDay(name, rank, 0, 0)
	e.Schedule.Days = []time.Weekday{time.Monday}
	return e
}

// by16 is a standing demand with a deadline of 16:00 on the Friday of the tests,
// whose window is the whole day.
func by16(targetWh float64) demand.Entry {
	e := allDay("by four", 1, 0, targetWh)
	e.HasDeadline, e.Deadline = true, calendarClock(16, 0)
	return e
}

// REQ-LATEST-START-001.C1: energy delivered from surplus before the latest start
// moves it later by the time it saves, and the demand is not urgent while
// surplus does the work; with no surplus the latest start does not move.
func TestSurplusProgressMovesTheLatestStartLaterByTheTimeItSaves(t *testing.T) {
	const rate = 2800.0
	build := func(surplus float64) *dplan {
		p := newDPlan(t, surplus, by16(5600))
		p.cfg.Deadline.DefaultRateW = rate
		return p
	}
	idle := build(0)
	idle.run(time.Hour)
	first := idle.planOf["by four"].LatestStart
	if want := coretest.At(4*time.Hour - 2*time.Hour - 15*time.Minute); !first.Equal(want) {
		t.Fatalf("with no progress the latest start is %v, want %v", first, want)
	}
	sun := build(3000)
	sun.run(time.Hour)
	if sun.deliveredWh <= 0 || sun.out.Urgent {
		t.Fatalf("with surplus the load delivered %.0f Wh and the demand is %+v", sun.deliveredWh, sun.out)
	}
	moved := sun.planOf["by four"].LatestStart.Sub(first)
	seen := sun.trk.Occ["by four"].EnergyWh // what the decision's plan was worked out on
	saves := time.Duration(seen / rate * float64(time.Hour))
	// A load still ramping up delivers a little under its predicted rate, which
	// the model allows for: within a minute of the hour it saves.
	if d := moved - saves; d < -time.Minute || d > time.Second {
		t.Errorf("%.0f Wh from surplus moved the latest start by %v, want the %v it saves", seen, moved, saves)
	}
}

// REQ-LATEST-START-001.C2: a load that delivers less than it was predicted to
// moves the latest start earlier than the prediction put it.
func TestSlowProgressMovesTheLatestStartEarlier(t *testing.T) {
	const rate = 4000.0
	p := newDPlan(t, 15000, by16(5000))              // offered its most: only that shows a load slow
	p.cfg.Deadline.DefaultRateW, p.yield = rate, 0.5 // draws freely, delivers half of it
	p.run(30 * time.Minute)
	remaining := 5000 - p.deliveredWh
	predicted := coretest.At(4 * time.Hour).Add(-time.Duration(remaining/rate*float64(time.Hour)) - 15*time.Minute)
	got := p.planOf["by four"].LatestStart
	if !got.Before(predicted.Add(-time.Minute)) {
		t.Errorf("the latest start %v, want earlier than the %v the unslowed rate gives", got, predicted)
	}
}

// REQ-LATEST-START-001.C3: the latest start allows for the draw the load can
// receive within its hard limits and the import cap value: a cap below the
// load's maximum puts it earlier.
func TestLatestStartAllowsForTheImportCap(t *testing.T) {
	free := newDPlan(t, 0, by16(5600))
	free.cfg.Deadline.DefaultRateW = 7400
	free.tick()
	capped := newDPlan(t, 0, by16(5600))
	capped.cfg.Deadline.DefaultRateW = 7400
	capped.l.In.PeakCapW = 2800
	capped.tick()
	a, b := free.planOf["by four"].LatestStart, capped.planOf["by four"].LatestStart
	if want := 4*time.Hour - 2*time.Hour; a.Sub(b) < want-time.Hour-time.Minute || !b.Before(a) {
		t.Errorf("latest start %v with a cap of 2800 W against %v without: want it earlier by the time the lower draw needs", b, a)
	}
}
