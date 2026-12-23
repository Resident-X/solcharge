// Package request is the plan layer for one-off requests and sessions: the
// request a household member makes of one load (a target, a stop or a forced
// run), how long it lasts, which of two conflicting requests governs, and the
// session it belongs to (DEC-LAYERED-PURE-DECISION-CORE,
// DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION). It is pure: the clock and the
// session are passed in, and nothing is read or written here.
package request

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/Resident-X/solcharge/internal/core/plain"
)

// ErrNoEnergy refuses a target of no energy.
var ErrNoEnergy = errors.New("the target has no energy")

// Kind is what a one-off request asks.
type Kind int

// The kinds of one-off request.
const (
	None Kind = iota
	// Stop holds the load at zero.
	Stop
	// Forced runs the load at a set power whatever the surplus (DEF-FORCED-RUN).
	Forced
	// Goal asks for a target, served in place of the standing demands' own.
	Goal
)

// Session is the session state of one load, as far as a request needs it
// (DEF-SESSION): when the current session started and since when the load has
// been unavailable, zero while it is available.
type Session struct {
	Start       time.Time
	AbsentSince time.Time
	// TotalWh is the load's delivered energy in total at the instant, from the
	// energy record that covers every load and the time the program was down
	// (DEC-LOAD-ENERGY-FOLLOWS-DEVICE-METER). A forced run bounded by an amount
	// of energy counts from the total at its intake, and a target of a load
	// with no sessions counts from it. [Session.Step] leaves it as given.
	TotalWh float64
}

// Step advances the session at now: whether the load is available, and how
// long it must be unavailable before the session has ended (zero: at once).
// A load that is available with no session starts one; one unavailable for at
// least the absence ends it, and the returned session is empty. A session
// that has not ended keeps its start, so a brief absence keeps its targets and
// energy across the device's own transactions (REQ-ONE-OFF-LIFETIME-001.C1).
func (s Session) Step(available bool, absence time.Duration, now time.Time) (next Session, ended bool) {
	if available {
		if s.Start.IsZero() {
			s.Start = now
		}
		s.AbsentSince = time.Time{}
		return s, false
	}
	if s.Start.IsZero() {
		return Session{}, false
	}
	if s.AbsentSince.IsZero() {
		s.AbsentSince = now
	}
	if now.Sub(s.AbsentSince) >= absence {
		return Session{}, true
	}
	return s, false
}

// Level is a target in a quantity the load does not report, such as a percent
// charge, with the value it starts from.
type Level struct {
	// Start and Goal are the starting and the target value, in percent.
	Start, Goal float64
	// CapacityWh is the capacity the request gives; zero takes the load's
	// configured one.
	CapacityWh float64
}

// Conversion is how delivered energy converts to a level: the load's
// configured capacity and efficiency (REQ-CHARGE-LEVEL-TARGET-001.C1).
// Efficiency is the share of the delivered energy that reaches the level; zero
// is unset and counts as one.
type Conversion struct {
	CapacityWh float64
	Efficiency float64
}

// NeededWh is the energy to deliver for the level to be reached: the
// difference converted at the capacity given with the request or else
// configured, and at the load's efficiency. It refuses a level that is not
// between 0 and 100 percent, a goal not above its start, and a capacity or an
// efficiency that is missing or out of range.
func (l Level) NeededWh(c Conversion) (float64, error) {
	if math.IsNaN(l.Start) || math.IsNaN(l.Goal) || l.Start < 0 || l.Goal > 100 || l.Goal <= l.Start || math.IsInf(l.Start, 0) {
		return 0, fmt.Errorf("target level %v %% must be above its start of %v %%, within 0 to 100 %%", l.Goal, l.Start)
	}
	capWh := l.CapacityWh
	if capWh == 0 {
		capWh = c.CapacityWh
	}
	if math.IsNaN(capWh) || math.IsInf(capWh, 0) || !(capWh > 0) {
		return 0, fmt.Errorf("no capacity is given with the request or configured for the load")
	}
	eff := c.Efficiency
	if eff == 0 {
		eff = 1
	}
	if math.IsNaN(eff) || eff < 0 || eff > 1 {
		return 0, fmt.Errorf("the configured efficiency %v must be above 0 and at most 1", eff)
	}
	return (l.Goal - l.Start) / 100 * capWh / eff, nil
}

// Target is a one-off target as the decision and the session record read it:
// the delivered energy that reaches it, in watt-hours, and what it says in
// plain words. The zero value is no target.
type Target struct {
	Wh   float64
	Text string
	// By is the one-off deadline the target is to be reached by, zero for
	// none, and Since when the target was set
	// (DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION).
	By, Since time.Time
	// BaseWh is the load's delivered total when the target was set, which a
	// load with no sessions counts its target's energy from.
	BaseWh float64
	// ByLevel is whether the target was stated as a level, and Start and Goal
	// the level it starts from and the one it reaches, in percent: a level the
	// load reports itself is judged against them directly
	// (REQ-CHARGE-LEVEL-TARGET-001.C2).
	ByLevel     bool
	Start, Goal float64
}

// Set reports whether there is a target.
func (t Target) Set() bool { return t.Wh > 0 }

// Request is one one-off request in force.
type Request struct {
	Kind Kind
	// W is a forced run's set power.
	W float64
	// WantWh and WantLevel are a target's: an amount of energy, or a level
	// with the value it starts from (WantLevel non-nil).
	WantWh    float64
	WantLevel *Level
	// By is a target's optional deadline: the time it is to be reached by.
	By time.Time
	// Until is the stated end; zero for none, so it lasts for its session.
	Until time.Time
	// For is a forced run's duration, taken as the end at the time of the
	// request, so a restart does not start it again; it is never held.
	For time.Duration
	// EnergyWh is a forced run's other bound: it ends once the load has
	// delivered this much since the request was made. A forced run has a
	// bound, an end or an energy, so none runs unbounded (DEF-FORCED-RUN).
	EnergyWh float64
	// BaseWh is the load's delivered total when the request was made.
	BaseWh float64
	// SetAt is when it was made, and Session the start of the session it was
	// made in, zero for a load with no sessions.
	SetAt   time.Time
	Session time.Time
}

// conflicts reports whether two requests on one load conflict, so the later
// governs and the earlier ends (REQ-ONE-OFF-LIFETIME-001.C3): a stop conflicts
// with every other request, a forced run with another forced run, a target
// with another target. A forced run ignores a target
// (DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION), so the two stand together.
func conflicts(a, b Kind) bool {
	if a == Stop || b == Stop {
		return true
	}
	return a == b
}

// Book is the requests in force on one load.
type Book struct {
	reqs []Request
}

// Set adds a request made at now in the load's session, ending each earlier
// one it conflicts with. A request made at the same instant as an earlier
// conflicting one is the later, so it governs. A target that cannot be
// converted with the conversion (the one every request passes through, so a
// capacity configured later cannot revive it) is refused with the reason, and
// the book is unchanged, so the earlier request stays in force
// (REQ-CHARGE-LEVEL-TARGET-001.C1). hasSessions is whether the load has
// sessions at all (false for one declared always available); a request made
// for a load that has them while none is open has no session to apply to and
// is refused the same way, never held to lapse unexplained
// (REQ-ONE-OFF-LIFETIME-001.C1, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION).
func (b Book) Set(r Request, now time.Time, s Session, hasSessions bool, c Conversion) (Book, error) {
	var problems []error
	if hasSessions && s.Start.IsZero() {
		problems = append(problems, errors.New("no session is open, so the request has nothing to apply to. Make it once the load is available"))
	}
	if r.For != 0 {
		if r.Kind != Forced || r.For < 0 || !r.Until.IsZero() {
			problems = append(problems, errors.New("a duration is only for a forced run with no stated end. It must be above zero"))
		} else {
			r.Until, r.For = now.Add(r.For), 0
		}
	}
	if err := r.admit(now, c); err != nil {
		problems = append(problems, err)
	}
	if len(problems) > 0 {
		return b, errors.Join(problems...)
	}
	r.SetAt, r.Session, r.BaseWh = now, s.Start, s.TotalWh
	var out []Request
	for _, e := range b.reqs {
		if !conflicts(e.Kind, r.Kind) {
			out = append(out, e)
		}
	}
	return Book{reqs: append(out, r)}, nil
}

// admit is the one validity check every request passes before it is held
// (REQ-CHARGE-LEVEL-TARGET-001.C1): the structural check, and the checks that
// need the time of the request and the conversion: a stated end and a deadline
// after now, and a target that converts. It names every problem it finds.
func (r Request) admit(now time.Time, c Conversion) error {
	var problems []error
	add := func(format string, a ...any) { problems = append(problems, fmt.Errorf(format, a...)) }
	if err := r.wellFormed(); err != nil {
		if r.Kind != Stop && r.Kind != Forced && r.Kind != Goal {
			return err
		}
		problems = append(problems, err)
	}
	if !r.Until.IsZero() && !r.Until.After(now) {
		add("The stated end is not after the time of the request.")
	}
	if r.Kind == Goal {
		if !r.By.IsZero() && !r.By.After(now) {
			add("The deadline is not after the time of the request.")
		}
		if _, _, err := targetOf(r, c); err != nil {
			problems = append(problems, err)
		}
	}
	return errors.Join(problems...)
}

// wellFormed is the structural half of the admission seam, which needs neither
// the time nor the conversion, so a request read back from the state file
// passes the same check as one just made (DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION,
// OBL-SAFETY-001.C3): a known kind, a forced run's power finite and not
// negative and its bound an end or an amount of energy, an amount of energy
// only on a forced run and a deadline only on a target. It names every problem.
func (r Request) wellFormed() error {
	var problems []error
	add := func(format string, a ...any) { problems = append(problems, fmt.Errorf(format, a...)) }
	switch r.Kind {
	case Stop, Forced, Goal:
	default:
		return fmt.Errorf("the request kind %d is not one this load takes", int(r.Kind))
	}
	if !r.By.IsZero() && r.Kind != Goal {
		add("A deadline is only for a target.")
	}
	if r.EnergyWh != 0 && r.Kind != Forced {
		add("An amount of energy to end on is only for a forced run.")
	}
	if r.Kind == Forced {
		if math.IsNaN(r.W) || math.IsInf(r.W, 0) || r.W < 0 {
			add("Forced run power %s is not a finite power from 0 W up.", plain.Power(r.W))
		}
		if math.IsNaN(r.EnergyWh) || math.IsInf(r.EnergyWh, 0) || r.EnergyWh < 0 {
			add("Forced run energy %s is not a finite amount above 0.", plain.Energy(r.EnergyWh))
		}
		if r.Until.IsZero() && !(r.EnergyWh > 0) {
			add("A forced run needs an end. Give a duration, a stated end or an amount of energy.")
		}
	}
	return errors.Join(problems...)
}

// Withdraw ends the request of the kind, if any.
func (b Book) Withdraw(k Kind) Book {
	var out []Request
	for _, e := range b.reqs {
		if e.Kind != k {
			out = append(out, e)
		}
	}
	return Book{reqs: out}
}

// Lapse is a request that ended, and why in plain words.
type Lapse struct {
	Kind Kind
	Why  string
}

// View is what the requests in force say at an instant.
type View struct {
	// Command is the stop or forced run in force, None for neither; W is a
	// forced run's set power, and Ends says in plain words what ends it.
	Command Kind
	W       float64
	Ends    string
	// EndsAt is the stated end of the command in force; zero where it states
	// none.
	EndsAt time.Time
	// Target is the one-off target in force, and TargetEnds what ends it.
	Target     Target
	TargetEnds string
	// Lapsed are the requests that ended at this step.
	Lapsed []Lapse
}

var kindWords = map[Kind]string{Stop: "stop", Forced: "forced run", Goal: "target"}

// Words is the kind of request in plain words.
func (k Kind) Words() string { return kindWords[k] }

// At is the requests in force at now, and the book without those that lapsed.
// A request lapses when the session it was made in has ended or a new one has
// started, and from its stated end, the end instant included; a request made
// in the step a session ends lapses with it (REQ-ONE-OFF-LIFETIME-001.C1).
// ended is whether the session ended at this step, and s the session after it.
// The conversion turns a level target into energy; a level that cannot be
// converted is no target; Set refuses one, so none is held unless the
// conversion changed after intake.
func (b Book) At(now time.Time, zone *time.Location, s Session, ended bool, c Conversion) (Book, View) {
	var v View
	var keep []Request
	for _, r := range b.reqs {
		switch {
		case ended || !r.Session.Equal(s.Start):
			v.Lapsed = append(v.Lapsed, Lapse{r.Kind, "its session ended"})
			continue
		case !r.Until.IsZero() && !now.Before(r.Until):
			v.Lapsed = append(v.Lapsed, Lapse{r.Kind, "its stated time passed"})
			continue
		case r.Kind == Forced && r.EnergyWh > 0 && r.BaseWh > s.TotalWh:
			// A total never falls, so this is an energy record that was lost:
			// the run cannot be measured, so it ends rather than run unbounded
			// (OBL-SAFETY-001.C1).
			v.Lapsed = append(v.Lapsed, Lapse{r.Kind, "its energy record is behind"})
			continue
		case r.Kind == Forced && r.EnergyWh > 0 && s.TotalWh-r.BaseWh >= r.EnergyWh:
			v.Lapsed = append(v.Lapsed, Lapse{r.Kind, "its energy was delivered"})
			continue
		}
		keep = append(keep, r)
		ends := endsWords(r, s, now, zone)
		switch r.Kind {
		case Stop, Forced:
			v.Command, v.W, v.Ends, v.EndsAt = r.Kind, r.W, ends, r.Until
		case Goal:
			if wh, text, err := targetOf(r, c); err == nil {
				t := Target{Wh: wh, Text: text, By: r.By, Since: r.SetAt, BaseWh: r.BaseWh}
				if r.WantLevel != nil {
					t.ByLevel, t.Start, t.Goal = true, r.WantLevel.Start, r.WantLevel.Goal
				}
				v.Target, v.TargetEnds = t, ends
			}
		}
	}
	return Book{reqs: keep}, v
}

func targetOf(r Request, c Conversion) (wh float64, text string, err error) {
	if r.WantLevel == nil {
		if !(r.WantWh > 0) || math.IsInf(r.WantWh, 0) {
			return 0, "", ErrNoEnergy
		}
		return r.WantWh, "a one-off target of " + plain.Energy(r.WantWh), nil
	}
	wh, err = r.WantLevel.NeededWh(c)
	if err != nil {
		return 0, "", err
	}
	return wh, fmt.Sprintf("a one-off target of %.0f %% from %.0f %%", r.WantLevel.Goal, r.WantLevel.Start), nil
}

// stopTime is a stated end in plain words: minutes never seconds, today or
// tomorrow or a dated day, and the year only for an end a year or more away, as a person says it; an end
// across the turn of the year within that reads without one
// (OBL-USABILITY-001.C1). It is said in the site's zone, its day by the site's
// date; lapses are judged on the unaltered times (REQ-ONE-OFF-LIFETIME-001.C1).
func stopTime(t, now time.Time, zone *time.Location) string {
	now = plain.In(now, zone)
	t = t.In(now.Location())
	out := t.Format("15:04") + " " + plain.Day(t, now)
	if !t.Before(now.AddDate(1, 0, 0)) {
		out += t.Format(" 2006")
	}
	return out
}

// stopEndsWords says in plain words how a stop ends, never with an end it was
// not given (DEC-STOP-WITHOUT-END-HOLDS-UNTIL-WITHDRAWN,
// REQ-HA-LOAD-PROGRESS-001.C5): its stated end, and on a load with sessions
// its session's end, and always its withdrawal.
func stopEndsWords(r Request, s Session, now time.Time, zone *time.Location) string {
	switch {
	case !r.Until.IsZero() && !s.Start.IsZero():
		return "until " + stopTime(r.Until, now, zone) + ", or sooner if its session ends or it is withdrawn"
	case !r.Until.IsZero():
		return "until " + stopTime(r.Until, now, zone) + ", or sooner if it is withdrawn"
	case !s.Start.IsZero():
		return "until its session ends or it is withdrawn"
	}
	return "until withdrawn"
}

// endsWords says in plain words what ends the request: its own ends, short,
// leaving out the withdrawal and the later request that end every request
// (OBL-USABILITY-001.C1).
func endsWords(r Request, s Session, now time.Time, zone *time.Location) string {
	if r.Kind == Stop {
		return stopEndsWords(r, s, now, zone)
	}
	var parts []string
	if !r.Until.IsZero() {
		parts = append(parts, stopTime(r.Until, now, zone))
	}
	if r.Kind == Forced && r.EnergyWh > 0 {
		parts = append(parts, plain.Energy(r.EnergyWh)+" is delivered")
	}
	if r.Kind == Goal {
		parts = append(parts, "the target is reached")
	}
	if !s.Start.IsZero() {
		parts = append(parts, "the session ends")
	}
	if len(parts) == 0 {
		return "until withdrawn"
	}
	out := parts[0]
	for i, p := range parts[1:] {
		if i == len(parts)-2 {
			out += " or " + p
		} else {
			out += ", " + p
		}
	}
	return "until " + out
}

// Requests are the requests in force, oldest first, for the record that keeps
// them across a restart.
func (b Book) Requests() []Request { return append([]Request(nil), b.reqs...) }

// MarshalJSON writes the requests in force, so the book is kept in the state
// file and read back as it was.
func (b Book) MarshalJSON() ([]byte, error) { return json.Marshal(b.reqs) }

// UnmarshalJSON reads the requests a book was written with, and refuses content
// no request made through Set could hold, naming every problem: a request that
// is not well formed, a duration still to convert, a base that is not a finite
// total from 0 up, or two requests that conflict. It is the one way, besides
// Set, to make a book, so none holds a request that would run unbounded
// (OBL-SAFETY-001.C3).
func (b *Book) UnmarshalJSON(data []byte) error {
	var reqs []Request
	if err := json.Unmarshal(data, &reqs); err != nil {
		return err
	}
	var problems []error
	for i, r := range reqs {
		if err := r.wellFormed(); err != nil {
			problems = append(problems, fmt.Errorf("request %d: %w", i+1, err))
		}
		if r.For != 0 {
			problems = append(problems, fmt.Errorf("request %d: a duration is never held", i+1))
		}
		if math.IsNaN(r.BaseWh) || math.IsInf(r.BaseWh, 0) || r.BaseWh < 0 {
			problems = append(problems, fmt.Errorf("request %d: the energy it was made at, %v Wh, is not a finite total from 0 up", i+1, r.BaseWh))
		}
		for j := 0; j < i; j++ {
			if conflicts(reqs[j].Kind, r.Kind) {
				problems = append(problems, fmt.Errorf("requests %d and %d conflict, and one ends the other", j+1, i+1))
			}
		}
	}
	if len(problems) > 0 {
		return errors.Join(problems...)
	}
	b.reqs = reqs
	return nil
}
