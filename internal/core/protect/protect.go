// Package protect holds a controlled load's declared device protections and
// the state they are judged on: when the load last started and stopped, and
// its recent stops. It is a layer beside the load controllers, not part of
// one, so every control shape reads the same protections.
//
// It is pure: configuration, the state and the current time go in. It reads
// no clock and performs no input or output.
package protect

import (
	"sort"
	"time"
)

// Declared are the protections a device type declares to protect the device
// itself (DEF-DEVICE-PROTECTION), as the installation configuration gives
// them. The zero value declares none.
type Declared struct {
	// MinOn is how long the load must run after it starts before it may be
	// stopped; MinOff how long it must stay stopped before it may start.
	MinOn, MinOff time.Duration
	// MaxStops is how many stops the load may make within any StopPeriod;
	// zero for no limit.
	MaxStops   int
	StopPeriod time.Duration
}

// Any reports whether any protection is declared.
func (d Declared) Any() bool {
	return d.MinOn > 0 || d.MinOff > 0 || d.MaxStops > 0
}

// Found is what is known of whether the load runs.
type Found int

// What can be known of whether the load runs.
const (
	// Unknown: its run state is not reported and its draw not measured.
	Unknown Found = iota
	Running
	Stopped
)

// State is what the protections are judged on. The zero value is the state
// before the core's first decision.
type State struct {
	// Begun is the core's first decision; zero before it.
	Begun time.Time
	// Known is whether the load's run state is known, and Running whether it
	// runs. A load whose state was unknown when the core began is taken as
	// having both started and stopped then.
	Known, Running bool
	// StartedAt and StoppedAt are when the load last started and stopped.
	StartedAt, StoppedAt time.Time
	// Stops are the times of the load's stops within the stop period, oldest
	// first, each counted when it took effect.
	Stops []time.Time
	// StopPending is whether a stop is pending: the one stop the load may
	// have made since it was last counted, not yet counted. There is at most
	// one, whatever caused it, and [State.MayRun] reads which it is: where
	// the record holds the load stopped (!MayRun), it is the core's own
	// commanded stop ([State.Stopped]); where the load may run, it is a
	// possible stop, one its fail-safe may make while lost ([State.Lost]) or
	// the one assumed when its run state became unknown ([State.Unknown]). It
	// counts once, when the load is next judged stopped ([State.Reconcile])
	// or started ([State.Started]), and, where it is the core's own commanded
	// stop, when the alternative reduction enforces it ([State.Enforced]);
	// never while the load runs by the record
	// (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING).
	StopPending bool
	// StopSent is whether a stop commanded to the load ([State.Stopped]) has
	// not yet been seen to take effect: while it has not, a load judged
	// running is still answering that stop, not starting by itself. It is
	// apart from StopPending, which the alternative reduction may count
	// first. A lost link ends it: the device fail-safe, not that command,
	// then commands the load.
	StopSent bool
	// StartSent is when a start was last commanded to the load
	// ([State.Started]) or a load seen running with no command in force was
	// taken over ([State.Taken]); zero where none holds, as for one that
	// started by itself, or one whose link was lost since. A load judged stopped while the record holds it running is
	// counted stopped only once that start has had the load's response time.
	StartSent time.Time
	// Seen is the run state last judged from the data, Unknown until one is.
	Seen Found
	// SeenRunning is whether the load has been judged running since the last
	// start was commanded to it: set where [State.Reconcile] judges it running
	// while the record holds it running, or finds it started by itself, and
	// cleared by a commanded start or stop, a lost link and an unknown run
	// state, never by the load's own stop. A load that stopped by itself
	// keeps it, so its restart is told from a command that was never followed
	// (REQ-SELF-STOPPED-LOAD-001.C1, DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING).
	SeenRunning bool
}

// Begin is the state at the core's first decision. Whatever is not known is
// taken as the most restrictive (REQ-PROTECTION-STATE-UNKNOWN-001): a load
// found running has just started, one found stopped has just stopped, and one
// whose state is unknown has done both.
//
// The run state observed is seen apart from f, which may also take in a
// command in force before the core began.
func Begin(now time.Time, f, seen Found) State {
	s := State{Begun: now, Seen: seen}
	switch f {
	case Running:
		s.Known, s.Running, s.StartedAt, s.SeenRunning = true, true, now, seen == Running
	case Stopped:
		s.Known, s.StoppedAt = true, now
	default:
		s.StartedAt, s.StoppedAt = now, now
	}
	return s
}

// Lost records that the load's link is lost at now while it may run
// ([State.MayRun]): its device fail-safe, not the core, now commands it and
// may stop it, so a stop is pending from now. It counts once, when the load
// is seen stopped, seen leaving its running state or started
// (REQ-PROTECTION-STATE-UNKNOWN-001.C3); a load seen running on its return
// has made no stop yet, and the pending stop is the next one it makes. The
// load is not seen while lost, so its last sighting is forgotten: its return
// sighting is judged against the record. The fail-safe, not the core's last
// command, commands it from now, so a commanded stop it had not yet followed
// and a start it had not yet answered no longer hold: a load seen running on
// its return while the record holds it stopped has started, a commanded stop
// still pending counted then (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING).
func (s State) Lost() State {
	if s.MayRun() {
		s.StopPending = true
	}
	s.Seen, s.StopSent, s.StartSent, s.SeenRunning = Unknown, false, time.Time{}, false
	return s
}

// Unknown records that whether the load runs is no longer known at now, for
// example on its return after a lost stretch with its run state neither
// reported nor measured: as at [Begin], it is taken as having both just
// started and just stopped (REQ-PROTECTION-STATE-UNKNOWN-001). That assumed
// stop is a stop, so it is pending and counts once it takes effect
// ([State.TookEffect]), never at once: until the load is next seen, the
// assumed stop, a fail-safe stop in a later lost stretch and a stop the core
// commands are one possible stop, counted once (.C3). The stops already
// counted and when the core began are kept.
func (s State) Unknown(now time.Time) State {
	s.Known, s.Running, s.StartedAt, s.StoppedAt, s.Seen = false, false, now, now, Unknown
	s.StopPending, s.StopSent, s.StartSent, s.SeenRunning = true, false, time.Time{}, false
	return s
}

// MayRun reports whether the load may be running: its record holds it
// running, or its run state is unknown. It is the one test of whether a stop
// the load makes, or is commanded to make, is a stop that counts
// (REQ-PROTECTION-STATE-UNKNOWN-001.C3).
func (s State) MayRun() bool { return s.Running || !s.Known }

// Started records a start commanded at now. A start implies the last stop
// took effect, so a stop still pending is counted, at now, before the start is
// recorded: a pending stop is never dropped uncounted, whichever of the two a
// tick records first.
func (s State) Started(d Declared, now time.Time) State {
	s = s.startedBy(d, now)
	s.StartSent, s.SeenRunning = now, false
	return s
}

// Taken records the takeover of a load found running with no command to run
// of the core's in force, at the first decision: the takeover is the start the
// load's response time runs from, so a stop read within it is no stop by itself
// (REQ-PROTECTION-STATE-UNKNOWN-001.C1).
func (s State) Taken(now time.Time) State {
	s.StartSent = now
	return s
}

// startedBy records a start at now, the pending stop counted first.
func (s State) startedBy(d Declared, now time.Time) State {
	s = s.TookEffect(d, now)
	s.Known, s.Running, s.StartedAt, s.StopSent = true, true, now, false
	return s
}

// Stopped records a stop commanded at now: the load is off from now, and the
// stop is counted once it takes effect ([State.TookEffect]).
func (s State) Stopped(now time.Time) State {
	s = s.stoppedBy(now)
	s.StopSent, s.SeenRunning = true, false
	return s
}

// stoppedBy records a stop at now, pending until it is counted.
func (s State) stoppedBy(now time.Time) State {
	s.Known, s.Running, s.StoppedAt, s.StopPending, s.StartSent = true, false, now, true, time.Time{}
	return s
}

// TookEffect counts the pending stop, once, at now, the moment it is seen to
// take effect: every stop counts, whatever caused it.
func (s State) TookEffect(d Declared, now time.Time) State {
	if !s.StopPending {
		return s
	}
	keep := make([]time.Time, 0, len(s.Stops)+1)
	for _, t := range s.Stops {
		if now.Sub(t) < d.StopPeriod {
			keep = append(keep, t)
		}
	}
	s.Stops, s.StopPending = append(keep, now), false
	return s
}

// Enforced counts, at now, the stop the declared alternative reduction
// enforces: only the core's own commanded stop, pending while the record
// holds the load stopped. A possible stop of a load that may run is not
// the one the alternative enforces, so it is left pending
// (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING).
func (s State) Enforced(d Declared, now time.Time) State {
	if s.MayRun() {
		return s
	}
	return s.TookEffect(d, now)
}

// StopsIn is the number of stops counted in the stop period up to now. The
// stops in the part of the period before the core began are unknown, so they
// are taken as reaching the limit.
func (d Declared) StopsIn(s State, now time.Time) int {
	if d.MaxStops <= 0 {
		return 0
	}
	n := 0
	for _, t := range s.Stops {
		if now.Sub(t) < d.StopPeriod {
			n++
		}
	}
	if now.Sub(s.Begun) < d.StopPeriod {
		n += d.MaxStops
	}
	return n
}

// MayStop reports whether the protections let the load stop now: its minimum
// on time has passed since it started, and a stop now stays within its limit
// on stops.
func (d Declared) MayStop(s State, now time.Time) bool {
	if now.Sub(s.StartedAt) < d.MinOn {
		return false
	}
	return d.MaxStops <= 0 || d.StopsIn(s, now) < d.MaxStops
}

// MayStart reports whether the protections let the load start now: its
// minimum off time has passed since it stopped.
func (d Declared) MayStart(s State, now time.Time) bool {
	return now.Sub(s.StoppedAt) >= d.MinOff
}

// Hold is a declared protection that holds a load where the core would change
// it, and when it ends: the time from which the protections let the change be
// made (REQ-PROTECTION-STATE-UNKNOWN-001, OBL-SAFETY-001.C6).
type Hold struct {
	// What is the protection that ends last, in plain words: the minimum on
	// time, the minimum off time or the limit on stops.
	What string
	// Ends is the first moment the protections let the change be made.
	Ends time.Time
}

// The protections a [Hold] names.
const (
	HoldMinOn    = "minimum on time"
	HoldMinOff   = "minimum off time"
	HoldMaxStops = "limit on stops"
)

// StopHold is the hold on a stop at now: the protection that keeps the load
// from stopping, and when the last of them lets it. ok is false where none
// holds it ([Declared.MayStop]) (DEF-DEVICE-PROTECTION, OBL-SAFETY-001.C6).
func (d Declared) StopHold(s State, now time.Time) (h Hold, ok bool) {
	if d.MayStop(s, now) {
		return Hold{}, false
	}
	end, what := s.StartedAt.Add(d.MinOn), HoldMinOn
	if end.Before(now) {
		end = now
	}
	if d.MaxStops > 0 {
		// The limit lets a stop through once enough stops have left the
		// period: each leaves it a period after it was counted, and the stops
		// before the core began, taken as reaching the limit, all leave it
		// together a period after the core began.
		at := append([]time.Time{s.Begun.Add(d.StopPeriod)}, s.Stops...)
		for i := 1; i < len(at); i++ {
			at[i] = at[i].Add(d.StopPeriod)
		}
		sort.Slice(at, func(i, j int) bool { return at[i].Before(at[j]) })
		t := end
		for _, c := range at {
			if d.MayStop(s, t) {
				break
			}
			if c.After(t) {
				t = c
			}
		}
		if t.After(end) {
			end, what = t, HoldMaxStops
		}
	}
	return Hold{What: what, Ends: end}, true
}

// StartHold is the hold on a start at now: the minimum off time, until it
// has passed since the load stopped. ok is false where it does not hold.
func (d Declared) StartHold(s State, now time.Time) (h Hold, ok bool) {
	if d.MayStart(s, now) {
		return Hold{}, false
	}
	return Hold{What: HoldMinOff, Ends: s.StoppedAt.Add(d.MinOff)}, true
}

// Reconcile brings the record to the run state f judged from the latest data
// at now by the core's one run-state rule, level-wise, on every decision and
// never only on a change of what was last seen
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE, DEC-LAYERED-PURE-DECISION-CORE).
// settled is whether the evidence postdates the response time of the start
// last commanded ([State.StartSent]), so a commanded start not yet taken
// effect is not undone; a fault or unavailability is judged stopped and
// settled at once by the caller (OBL-SAFETY-001.C13).
//   - Judged running while the record holds the load stopped, with no
//     commanded stop it has yet to follow: it has started by itself, now, a
//     stop still pending counted first.
//   - Judged running with a commanded stop it has yet to follow: nothing; the
//     stop stays pending, so a load that ignores a stop is no new start.
//   - Judged stopped, settled, while the record holds it running: it has
//     stopped by itself, now, and the stop counts at once.
//   - Judged stopped otherwise: a pending stop has taken effect and counts.
//
// A load whose run state was unknown is known from the first judgement; its
// start and stop stay where they were assumed. An Unknown judgement changes
// nothing. Each start and each stop is recorded once, when the record and the
// data first disagree, so reconciling the same judgement again changes nothing
// (REQ-PROTECTION-STATE-UNKNOWN-001.C3).
func (s State) Reconcile(d Declared, f Found, settled bool, now time.Time) State {
	if f == Unknown {
		return s
	}
	s.Seen = f
	if !s.Known {
		s.Known, s.Running = true, f == Running
	} else if f == Running && !s.Running && !s.StopSent {
		s = s.startedBy(d, now)
		s.SeenRunning = true
		return s
	} else if f == Stopped && s.Running && settled {
		s = s.stoppedBy(now)
	}
	if f == Running && s.Running {
		s.SeenRunning = true
	}
	if f == Stopped && !s.Running {
		s.StopSent = false
		s = s.TookEffect(d, now)
	}
	return s
}
