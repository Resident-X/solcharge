package core_test

import (
	"math"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/calendar"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/request"
)

// plan composes the plan layer above the decision, as a caller does each
// step: the session, the requests in force, the standing demands resolved
// with a one-off target, then the decision, in virtual time on the closed
// loop. It adds no rule of its own.
type plan struct {
	t       *testing.T
	cfg     core.Config
	l       *coretest.Loop
	entries []demand.Entry
	book    request.Book
	sess    request.Session
	view    request.View
	out     demand.Outcome
	// deliveredWh is the energy delivered in the session.
	deliveredWh float64
}

func newPlan(t *testing.T, cfg core.Config, surplusW float64, entries ...demand.Entry) *plan {
	t.Helper()
	return newPlanWith(t, cfg, surplusW, func(*coretest.Loop) {}, entries...)
}

// newPlanWith is newPlan with the loop adjusted before the first decision.
func newPlanWith(t *testing.T, cfg core.Config, surplusW float64, setup func(*coretest.Loop), entries ...demand.Entry) *plan {
	t.Helper()
	p := &plan{t: t, cfg: cfg, l: coretest.NewLoop(t, cfg), entries: entries}
	p.l.SurplusW = surplusW
	setup(p.l)
	p.tick() // the session starts before any request is made in it
	return p
}

// next is the time of the next decision.
func (p *plan) next() time.Time { return p.l.Now.Add(5 * time.Second) }

// set makes a request arriving in the next step.
func (p *plan) set(r request.Request) {
	b, err := p.book.Set(r, p.next(), p.sess, !p.cfg.Load.AlwaysAvailable, p.cfg.Load.Conversion())
	if err != nil {
		p.t.Fatalf("request refused: %v", err)
	}
	p.book = b
}

func (p *plan) tick() core.Decision {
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
		ov = demand.Override{TargetWh: v.Target.Wh, DeliveredWh: p.deliveredWh, Text: v.Target.Text, Ends: v.TargetEnds}
	}
	p.out = demand.ResolveWith(time.UTC, p.entries, nil, now, ov)
	in := &p.l.In
	in.Request = core.Request{}
	switch v.Command {
	case request.Stop:
		in.Request = core.Request{Kind: core.RequestStop, Ends: v.Ends, EndsAt: v.EndsAt}
	case request.Forced:
		in.Request = core.Request{Kind: core.RequestForced, W: v.W, Ends: v.Ends}
	}
	in.OneOff, in.Standing = v.Target, p.out
	p.l.AllowanceW = p.out.AllowanceW
	if p.l.Available {
		p.deliveredWh += p.l.Drawing() * 5 / 3600
	}
	return p.l.Tick()
}

func (p *plan) run(d time.Duration) core.Decision {
	p.t.Helper()
	var d0 core.Decision
	for range int(d / (5 * time.Second)) {
		d0 = p.tick()
	}
	return d0
}

// allDay is a standing demand on every day, all day, on a Friday-based clock
// (the tests' T0 is a Friday).
func allDay(name string, rank int, minW, targetWh float64) demand.Entry {
	return demand.Entry{Name: name, Kind: demand.KindDemand, Rank: rank, MinW: minW, TargetWh: targetWh,
		Schedule: calendar.Weekly{Days: []time.Weekday{time.Friday}}}
}

// internalIdentifier matches an identifier internal to the code or the graph.
var internalIdentifier = regexp.MustCompile(`[A-Z]{2,}-[A-Z0-9-]+|no-demand|no-sustained-surplus|\bBinding|request\.[A-Za-z]`)

func plainWords(t *testing.T, what, words string) {
	t.Helper()
	if words == "" || internalIdentifier.MatchString(words) {
		t.Errorf("%s says %q: want plain words with no identifier of the code or the graph", what, words)
	}
}

// REQ-ONE-OFF-LIFETIME-001.C4: with
// no standing demand a one-off target is served from surplus only, a demand
// of its own, and the load is off once the session's energy has reached it,
// the decision saying so and what ends the target.
func TestOneOffTargetWithNoStandingDemandIsServedFromSurplusThenOff(t *testing.T) {
	p := newPlan(t, coretest.Cfg, 3000)
	p.set(request.Request{Kind: request.Goal, WantWh: 60})
	var started bool
	for range 60 { // 5 minutes
		d := p.tick()
		if d.Command.W() > 0 && !started {
			started = true
			if d.Binding == core.BindingRequest || !strings.Contains(d.Reason, "one-off target of 0.06 kWh") ||
				!strings.Contains(d.Reason, "the session ends") {
				t.Errorf("served: %+v, want the target and what ends it in the reason", d)
			}
		}
		if p.deliveredWh >= 60 {
			if d.Command.W() <= 0 {
				t.Errorf("at the decision that delivers the target the load is already off: %+v", d)
			}
			break
		}
		if d.Command.W() <= 0 && started {
			t.Fatalf("off before the target was delivered (%.1f Wh): %+v", p.deliveredWh, d)
		}
	}
	if !started {
		t.Fatal("a one-off target on surplus was never served")
	}
	// The first decision with the delivered energy covering the target is off.
	d := p.run(5 * time.Second)
	if d.Command.W() != 0 || d.Binding != core.BindingNoDemand || !strings.Contains(d.Reason, "has been reached") {
		t.Fatalf("after the target: %+v, want off, naming that it has been reached", d)
	}
	if d = p.run(time.Minute); d.Command.W() != 0 {
		t.Errorf("a reached target is not served again: %+v", d)
	}
}

// REQ-ONE-OFF-LIFETIME-001.C4: a one-off target is served from surplus only:
// with no surplus the load is not started and takes nothing from the grid.
func TestOneOffTargetWithNoSurplusDrawsNothingFromTheGrid(t *testing.T) {
	p := newPlan(t, coretest.Cfg, 0)
	p.set(request.Request{Kind: request.Goal, WantWh: 5000})
	for range 120 { // 10 minutes
		if d := p.tick(); d.Command.W() != 0 {
			t.Fatalf("started with no surplus: %+v", d)
		}
	}
	if p.out.AllowanceW != 0 || p.out.Entry != demand.OwnEntry {
		t.Errorf("standing outcome %+v, want the target on its own with no allowance", p.out)
	}
}

// DEF-SESSION, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: a one-off target replaces for the
// session the target of the active standing demand, which keeps its grid
// allowance: a standing demand that has met its own target is served again
// towards the new one, at its minimum power, and ends when it is reached.
func TestOneOffTargetReplacesTheStandingTargetAndKeepsItsAllowance(t *testing.T) {
	p := newPlan(t, coretest.Cfg, 0, allDay("evening", 1, 1500, 10)) // a 10 Wh target
	p.run(2 * time.Minute)                                           // no surplus: the minimum power runs it
	if p.l.D.Command.W() < 1500 {
		t.Fatalf("setup: the allowance runs the load: %+v", p.l.D)
	}
	p.deliveredWh = 100 // the standing 10 Wh target is long met, so a load with it would be off
	p.set(request.Request{Kind: request.Goal, WantWh: 5000})
	d := p.tick()
	if p.out.Entry != "evening" || p.out.AllowanceW != 1500 || d.Command.W() < 1500 {
		t.Fatalf("the target replaced, the demand keeping its allowance: %+v, %+v", p.out, d)
	}
	if !strings.Contains(d.Reason, "replaces its target") {
		t.Errorf("reason %q", d.Reason)
	}
}

// REQ-ONE-OFF-LIFETIME-001.C4: a
// request arriving one step before the end of a standing demand's window
// replaces that demand's target; one arriving at the end instant, the same step
// the window ends, is served on its own, at no guaranteed draw.
func TestRequestAtTheEndOfAStandingWindow(t *testing.T) {
	window := demand.Entry{Name: "evening", Kind: demand.KindDemand, Rank: 1, MinW: 1500, TargetWh: 1,
		Schedule: calendar.Weekly{Days: []time.Weekday{time.Friday},
			Window: calendar.Window{Start: calendar.Clock{Hour: 12}, End: calendar.Clock{Hour: 12, Minute: 10}}}}
	end := coretest.At(10 * time.Minute)
	for _, c := range []struct {
		name  string
		step  time.Duration // the arrival, relative to the end
		entry string
		allow float64
	}{
		{"near-miss: one step before the end", -5 * time.Second, "evening", 1500},
		{"boundary: the end instant", 0, demand.OwnEntry, 0},
		{"positive: one step after the end", 5 * time.Second, demand.OwnEntry, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newPlan(t, coretest.Cfg, 0, window)
			p.deliveredWh = 100
			for p.next().Before(end.Add(c.step)) {
				p.tick()
			}
			p.set(request.Request{Kind: request.Goal, WantWh: 5000})
			if !p.next().Equal(end.Add(c.step)) {
				t.Fatalf("setup: arrival %s", p.next())
			}
			p.tick()
			if p.out.Entry != c.entry || p.out.AllowanceW != c.allow {
				t.Errorf("%+v, want %q at %v W", p.out, c.entry, c.allow)
			}
		})
	}
}

// REQ-ONE-OFF-LIFETIME-001.C1: a
// stop holds the load at zero until its stated time: still in force one step
// before it, lapsed at it and after it, the decision saying what ends it
// while it lasts.
func TestStopHoldsUntilItsStatedTimeThenTheLoadReturnsToSurplus(t *testing.T) {
	p := newPlan(t, coretest.Cfg, 3000)
	p.run(3 * time.Minute)
	if p.l.D.Command.W() == 0 {
		t.Fatalf("setup: the load runs on surplus: %+v", p.l.D)
	}
	until := p.next().Add(time.Minute)
	p.set(request.Request{Kind: request.Stop, Until: until})
	for p.next().Before(until) {
		d := p.tick()
		if d.Command.W() != 0 || d.Binding != core.BindingRequest {
			t.Fatalf("at %s before its stated time: %+v, want off naming the request", until.Sub(p.l.Now), d)
		}
		if !strings.Contains(d.Reason, "Stopped at the household's request. It holds until 12:") || !strings.Contains(d.Reason, "its session ends or it is withdrawn") {
			t.Errorf("reason %q lacks what ends the stop", d.Reason)
		}
		plainWords(t, "the stop's reason", d.Reason)
	}
	d := p.tick() // the decision at the stated time
	if !p.l.Now.Equal(until) || d.Binding == core.BindingRequest || len(p.view.Lapsed) != 1 {
		t.Fatalf("at its stated time: %+v lapsed %+v", d, p.view.Lapsed)
	}
	p.run(3 * time.Minute)
	if p.l.D.Command.W() == 0 {
		t.Errorf("after the stop lapsed the load returns to surplus: %+v", p.l.D)
	}
}

// REQ-ONE-OFF-LIFETIME-001.C1: a stop
// holds the load at zero until its session ends, and the next session does not
// inherit it; a gap shorter than the configured absence is not the end.
func TestStopLastsForTheSessionAndEndsWithIt(t *testing.T) {
	cfg := coretest.Cfg
	cfg.SessionAbsence = 30 * time.Second
	p := newPlan(t, cfg, 3000)
	p.set(request.Request{Kind: request.Stop})
	p.run(time.Minute)
	if d := p.l.D; d.Binding != core.BindingRequest || d.Command.W() != 0 {
		t.Fatalf("the stop: %+v", d)
	}
	// Near-miss: gone for one step short of the absence, the session and its stop stay.
	p.l.Available = false
	p.run(25 * time.Second)
	p.l.Available = true
	if d := p.tick(); d.Binding != core.BindingRequest {
		t.Fatalf("back within the absence: %+v, want the stop still in force", d)
	}
	// Boundary: gone for exactly the absence, the session ends and the stop with it.
	p.l.Available = false
	p.run(30 * time.Second)
	d := p.tick() // 30 s after the load was first seen unavailable
	if len(p.view.Lapsed) != 1 || d.Binding != core.BindingUnavailable {
		t.Fatalf("gone for the absence: lapsed %+v, %+v", p.view.Lapsed, d)
	}
	p.l.Available = true
	p.run(4 * time.Minute)
	if d := p.l.D; d.Binding == core.BindingRequest || d.Command.W() == 0 {
		t.Errorf("the next session inherited the stop: %+v", d)
	}
}

// REQ-HA-LOAD-PROGRESS-001.C5, DEC-STOP-WITHOUT-END-HOLDS-UNTIL-WITHDRAWN: a
// stop with no stated end is shown as a stop in the reason for as long as it
// will be in force, through the decision one step short of its session ending,
// and not at the decision the session ends, when it has lapsed.
func TestStopWithoutEndIsNamedUntilTheSessionEndsAndNotAfter(t *testing.T) {
	cfg := coretest.Cfg
	cfg.SessionAbsence = 30 * time.Second
	p := newPlan(t, cfg, 3000)
	p.set(request.Request{Kind: request.Stop})
	const named = "until its session ends or it is withdrawn"
	d := p.run(time.Minute)
	if !strings.Contains(d.Reason, named) {
		t.Fatalf("setup: the stop in force: %q", d.Reason)
	}
	p.l.Available = false
	var steps int
	for {
		d = p.tick()
		steps++
		if len(p.view.Lapsed) > 0 {
			break // the decision the session ends
		}
		if steps > 20 {
			t.Fatal("the session never ended")
		}
		// Positive, and near-miss at the step just short of the end.
		if !strings.Contains(d.Reason, named) {
			t.Fatalf("step %d, before the session ends: reason %q does not name the stop", steps, d.Reason)
		}
	}
	// Boundary: the session ends at the absence, 30 s after the load was first
	// seen unavailable, the step after the 25 s one.
	if steps != 7 {
		t.Errorf("the session ended at step %d, want 7 (the configured absence)", steps)
	}
	if strings.Contains(d.Reason, named) || strings.Contains(d.Reason, "Stopped at the household's request") {
		t.Errorf("at the decision the session ends: reason %q still names the stop", d.Reason)
	}
}

// REQ-HA-LOAD-PROGRESS-001.C5, DEC-STOP-WITHOUT-END-HOLDS-UNTIL-WITHDRAWN: a
// stop on a load whose session target is already reached is shown as the stop
// (its reason, the state off), not as the target reached; without the stop the
// load is shown as reached as before.
func TestStopOnALoadWhoseTargetIsReachedIsShownAsTheStop(t *testing.T) {
	// The standing demands' outcome is reached (a demand's target met), given
	// to the decision as the plan layer gives it; a one-off goal would not do,
	// as a later stop request ends it.
	decide := func(t *testing.T, stop bool) (core.Decision, core.LoadState) {
		l := coretest.NewLoop(t, coretest.Cfg)
		l.SurplusW = 3000
		l.Run(time.Minute)
		l.In.Standing = demand.Outcome{Governed: true, Reached: true,
			Reason: "every standing demand in its window has reached its target or bound, so the load is off"}
		l.In.Request = core.Request{}
		if stop {
			l.In.Request = core.Request{Kind: core.RequestStop, Ends: "until its session ends or it is withdrawn"}
		}
		d := l.Tick()
		return d, core.StateOf(d, false, l.In)
	}
	t.Run("near-miss: no stop shows the target reached", func(t *testing.T) {
		d, st := decide(t, false)
		if st != core.StateReached || !strings.Contains(d.Reason, "reached its target") || d.Command.W() != 0 {
			t.Errorf("state %q reason %q command %v, want reached", st, d.Reason, d.Command.W())
		}
	})
	t.Run("positive: a stop shows the stop", func(t *testing.T) {
		d, st := decide(t, true)
		if st != core.StateOff {
			t.Errorf("state %q, want off", st)
		}
		if !strings.Contains(d.Reason, "Stopped at the household's request") ||
			!strings.Contains(d.Reason, "until its session ends or it is withdrawn") ||
			strings.Contains(d.Reason, "reached") {
			t.Errorf("reason %q, want the stop's wording and not the target's", d.Reason)
		}
		if d.Command.W() != 0 {
			t.Errorf("command %v, want off", d.Command.W())
		}
	})
}

// REQ-ONE-OFF-LIFETIME-001.C3: the
// later of two conflicting requests governs at the next decision and the
// earlier ends, so withdrawing the later does not bring the earlier back.
func TestLaterRequestGovernsTheDecision(t *testing.T) {
	p := newPlan(t, coretest.Cfg, 0)
	p.set(request.Request{Kind: request.Stop})
	if d := p.run(10 * time.Second); d.Command.W() != 0 || d.Binding != core.BindingRequest {
		t.Fatalf("the stop: %+v", d)
	}
	p.set(request.Request{Kind: request.Forced, W: 3000, EnergyWh: 1e6})
	if d := p.tick(); d.Command.W() != 3000 || d.Binding != core.BindingRequest {
		t.Fatalf("a forced run after the stop: %+v", d)
	}
	p.set(request.Request{Kind: request.Stop})
	if d := p.tick(); d.Command.W() != 0 || d.Binding != core.BindingRequest {
		t.Fatalf("a stop after the forced run: %+v", d)
	}
	p.book = p.book.Withdraw(request.Stop)
	if d := p.tick(); d.Binding == core.BindingRequest {
		t.Errorf("withdrawn: %+v, want no request in force", d)
	}
}

// DEF-SESSION, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: a request made in the step its
// session ends lapses with it, the decision naming no request.
func TestRequestMadeInTheStepASessionEndsLapsesWithIt(t *testing.T) {
	p := newPlan(t, coretest.Cfg, 3000) // no absence: the session ends at the first step unavailable
	p.l.Available = false
	p.set(request.Request{Kind: request.Forced, W: 3000, EnergyWh: 1e6})
	d := p.tick()
	if d.Binding == core.BindingRequest || d.Command.W() != 0 || len(p.view.Lapsed) != 1 {
		t.Errorf("%+v lapsed %+v, want the request lapsed with its session", d, p.view.Lapsed)
	}
}

// DEF-SESSION, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: the core's own session follows the
// one session rule: it ends only after the configured absence, and a new
// session starts when the load returns after it.
func TestDecisionSessionFollowsTheConfiguredAbsence(t *testing.T) {
	for _, c := range []struct {
		name  string
		gone  time.Duration
		kept  bool
		start func(core.State) bool
	}{
		{"near-miss: one step short", 25 * time.Second, true, nil},
		{"boundary: exactly the absence", 30 * time.Second, false, nil},
		{"positive: one step over", 35 * time.Second, false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := coretest.Cfg
			cfg.SessionAbsence = 30 * time.Second
			l := coretest.NewLoop(t, cfg)
			l.Tick()
			first := l.St.SessionStart
			if first.IsZero() {
				t.Fatal("no session started")
			}
			l.Available = false
			l.Run(c.gone + 5*time.Second) // unavailable for gone, from the first step it was seen so
			l.Available = true
			l.Tick()
			if kept := l.St.SessionStart.Equal(first); kept != c.kept {
				t.Errorf("gone %s: session kept %v, want %v (%s, was %s)", c.gone, kept, c.kept, l.St.SessionStart, first)
			}
		})
	}
}

// DEF-SESSION, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: every request in force says in
// plain words what ends it in the decision's reason, without an identifier of
// the code or the graph.
func TestDecisionReasonsSayWhatEndsAStopAndAForcedRun(t *testing.T) {
	for name, r := range map[string]request.Request{
		"stop":       {Kind: request.Stop},
		"forced run": {Kind: request.Forced, W: 3000, EnergyWh: 1e6},
	} {
		p := newPlan(t, coretest.Cfg, 3000)
		p.set(r)
		d := p.run(10 * time.Second)
		plainWords(t, name+" reason", d.Reason)
		wants := []string{"It holds until 1000 kWh is delivered or the session ends."}
		if r.Kind == request.Stop {
			// REQ-HA-LOAD-PROGRESS-001.C5: a stop is named as a stop, and a
			// later request does not replace it (a conflicting one ends it).
			wants = []string{"Stopped at the household's request", "until its session ends or it is withdrawn"}
		}
		for _, want := range wants {
			if !strings.Contains(d.Reason, want) {
				t.Errorf("%s: reason %q lacks %q", name, d.Reason, want)
			}
		}
	}
}

// DEF-SESSION, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: the states the leaf introduces
// add no binding: a reached target is the existing one for a load no demand
// calls for, so the documented set and its words are whole.
func TestRequestStatesAddNoUndocumentedBinding(t *testing.T) {
	p := newPlan(t, coretest.Cfg, 3000)
	p.set(request.Request{Kind: request.Goal, WantWh: 1})
	seen := map[core.Binding]bool{}
	for range 80 {
		seen[p.tick().Binding] = true
	}
	documented := map[core.Binding]bool{}
	for _, b := range core.Bindings() {
		documented[b] = true
	}
	for b := range seen {
		if !documented[b] {
			t.Errorf("binding %q is not in the documented set", b)
		}
	}
	if !seen[core.BindingNoDemand] {
		t.Errorf("a reached target never named %s: %v", core.BindingNoDemand, seen)
	}
}

// OBL-SAFETY-001: a forced run whose power is not a finite power from 0 up,
// handed to the decision by a caller that bypassed the book, is never
// commanded: the load runs at its floor, never NaN, infinite or negative.
func TestForcedPowerThatIsNotUsableIsNeverCommanded(t *testing.T) {
	for name, w := range map[string]float64{"NaN": math.NaN(), "+Inf": math.Inf(1), "-Inf": math.Inf(-1), "negative": -500} {
		t.Run(name, func(t *testing.T) {
			l := coretest.NewLoop(t, coretest.Cfg)
			l.In.Request = core.Request{Kind: core.RequestForced, W: w}
			for range 8 {
				d := l.Tick()
				if c := d.Command.W(); math.IsNaN(c) || math.IsInf(c, 0) || c < 0 || c > coretest.Cfg.MaxW() {
					t.Fatalf("commanded %v W", c)
				}
			}
		})
	}
}

// REQ-ONE-OFF-LIFETIME-001.C4, JRN-SESSION-TARGET-001.C1: after a target is
// reached, a brief absence within the configured absence does not split the
// session or restart the target: the load stays off when it returns in the
// same session. (The record's reached time is pinned in ledger_sessions_test.go;
// this is a core test of what the predecessor comparison for a session target cannot assert.)
func TestReachedTargetSurvivesABriefAbsence(t *testing.T) {
	cfg := coretest.Cfg
	cfg.SessionAbsence = 2 * time.Minute
	p := newPlan(t, cfg, 3000)
	p.set(request.Request{Kind: request.Goal, WantWh: 60})
	for range 120 {
		p.tick()
		if p.deliveredWh >= 60 {
			break
		}
	}
	if d := p.run(5 * time.Second); d.Command.W() != 0 || !strings.Contains(d.Reason, "has been reached") {
		t.Fatalf("setup: %+v", d)
	}
	start := p.sess.Start
	p.l.Available = false
	p.run(30 * time.Second) // under the configured absence
	p.l.Available = true
	for range 24 { // two minutes back
		if d := p.tick(); d.Command.W() != 0 {
			t.Fatalf("the load returned to a reached target and was served: %+v", d)
		}
	}
	if !p.sess.Start.Equal(start) {
		t.Errorf("the session was split: started %v, now %v", start, p.sess.Start)
	}
}

// REQ-ONE-OFF-LIFETIME-001.C4: a target served by a standing demand's
// guaranteed draw, at night with fresh site data and no solar, ends the
// charge within 20 minutes of a 1 kWh target at 6 kW; with the site data
// stale the guaranteed draw does not start (DEC-PREDECESSOR-DIVERGENCES,
// guaranteed-draw-waits-for-site-data).
func TestNightGuaranteedDrawEndsAtTheTarget(t *testing.T) {
	night := allDay("night", 1, 6000, 0)
	run := func(gridOff bool) (*plan, int) {
		p := newPlanWith(t, coretest.Cfg, 0, func(l *coretest.Loop) { l.GridOff = gridOff }, night)
		p.set(request.Request{Kind: request.Goal, WantWh: 1000})
		for i := range 240 { // 20 minutes
			p.tick()
			if p.deliveredWh >= 1000 {
				return p, i + 1
			}
		}
		return p, -1
	}
	p, n := run(false)
	if n < 0 {
		t.Fatalf("not reached in 20 minutes: %+v", p.l.D)
	}
	if d := p.tick(); d.Command.W() != 0 || !strings.Contains(d.Reason, "has been reached") {
		t.Errorf("after the target: %+v, want off, naming that it has been reached", d)
	}
	if d := p.run(time.Minute); d.Command.W() != 0 {
		t.Errorf("a reached target is served again: %+v", d)
	}
	q, n := run(true)
	if n >= 0 || q.deliveredWh != 0 {
		t.Errorf("with stale site data %.0f Wh was delivered (%d), want the guaranteed draw not started: %+v", q.deliveredWh, n, q.l.D)
	}
}

// DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: a forced run ignores a target, so
// it goes on after the session's delivered energy has reached the target (the
// divergence forced-run-ignores-target).
func TestForcedRunContinuesAfterTheTargetIsReached(t *testing.T) {
	p := newPlan(t, coretest.Cfg, 3000)
	p.set(request.Request{Kind: request.Goal, WantWh: 30})
	p.set(request.Request{Kind: request.Forced, W: 3000, EnergyWh: 1e6})
	for range 60 {
		p.tick()
		if p.deliveredWh >= 30 {
			break
		}
	}
	if p.deliveredWh < 30 {
		t.Fatalf("setup: %.1f Wh delivered", p.deliveredWh)
	}
	for range 12 { // a minute past the target
		d := p.tick()
		if d.Command.W() != 3000 || d.Binding != core.BindingRequest {
			t.Fatalf("a forced run after the target was reached: %+v, want it to go on at 3000 W", d)
		}
	}
}

// REQ-ONE-OFF-LIFETIME-001.C1, DEF-SESSION, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION:
// a request made while the load has sessions and none is open is refused with
// a plain reason and leaves the book as it was; a load declared always
// available keeps admitting.
func TestRequestWithNoSessionOpenIsRefused(t *testing.T) {
	cfg := coretest.Cfg
	for name, r := range map[string]request.Request{
		"stop":   {Kind: request.Stop},
		"forced": {Kind: request.Forced, W: 3000, EnergyWh: 1e6},
		"goal":   {Kind: request.Goal, WantWh: 500},
	} {
		t.Run(name, func(t *testing.T) {
			book := request.Book{}
			nb, err := book.Set(r, coretest.At(5*time.Second), request.Session{}, !cfg.Load.AlwaysAvailable, cfg.Load.Conversion())
			if err == nil {
				t.Fatal("a request with no session open was admitted")
			}
			plainWords(t, "the refusal", err.Error())
			if _, v := nb.At(coretest.At(10*time.Second), cfg.Zone, request.Session{}, false, cfg.Load.Conversion()); v.Command != request.None || v.Target.Set() || len(v.Lapsed) != 0 {
				t.Errorf("a refused request left %+v in the book", v)
			}
		})
	}
	t.Run("always available", func(t *testing.T) {
		if _, err := (request.Book{}).Set(request.Request{Kind: request.Forced, W: 3000, EnergyWh: 1e6}, coretest.At(5*time.Second), request.Session{}, false, cfg.Load.Conversion()); err != nil {
			t.Errorf("a load with no sessions refused a request: %v", err)
		}
	})
	t.Run("earlier request stays in force", func(t *testing.T) {
		p := newPlan(t, cfg, 3000)
		p.set(request.Request{Kind: request.Forced, W: 3000, EnergyWh: 1e6})
		held := p.book
		nb, err := p.book.Set(request.Request{Kind: request.Stop}, p.next(), request.Session{}, true, cfg.Load.Conversion())
		if err == nil {
			t.Fatal("admitted")
		}
		if !reflect.DeepEqual(nb, held) {
			t.Errorf("the refused request changed the book")
		}
		if _, v := nb.At(p.next(), cfg.Zone, p.sess, false, cfg.Load.Conversion()); v.Command != request.Forced {
			t.Errorf("the earlier forced run is not in force: %+v", v)
		}
	})
}
