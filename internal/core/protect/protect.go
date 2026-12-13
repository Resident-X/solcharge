// Package protect holds a controlled load's declared device protections and
// the state they are judged on: when the load last started and stopped, and
// its recent stops. It is a layer beside the load controllers, not part of
// one, so every control shape reads the same protections.
//
// It is pure: configuration, the state and the current time go in. It reads
// no clock and performs no input or output.
package protect

import "time"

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
	// StopPending is whether the last stop is recorded but has not yet been
	// seen to take effect, so it is not yet counted. It is counted no later
	// than the load's next start.
	StopPending bool
	// Seen is the run state last observed, Unknown until one is: a change of
	// it is a transition the load made ([State.Observe]).
	Seen Found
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
		s.Known, s.Running, s.StartedAt = true, true, now
	case Stopped:
		s.Known, s.StoppedAt = true, now
	default:
		s.StartedAt, s.StoppedAt = now, now
	}
	return s
}

// Observe brings the state up to the run state observed at now, f, on every
// tick after the first decision. A load whose run state was unknown is known
// once it is observed; its start and stop stay where Begin assumed them.
// After that, a change of the observed run state is a transition the load
// made:
//   - running to stopped is a stop. Where the load was running by the core's
//     record, it stopped by itself: it is off from now and the stop counts
//     at once, a stop pending from a lost link included ([State.Lost])
//     (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING); where the core's stop is
//     pending, it is that stop, counted once.
//   - stopped to running is a start: where the load was off by the core's
//     record, it started by itself now, a stop still pending counted first.
//
// A transition the core's record already holds, a start or stop it decided,
// is that one, so nothing is recorded twice. An Unknown observation is no
// transition. Where nothing has been observed since the core began but the
// state is known (from a command in force then), the change is judged
// against whether the load runs by the core's record.
func (s State) Observe(d Declared, f Found, now time.Time) State {
	if f == Unknown {
		return s
	}
	was := s.Seen
	s.Seen = f
	if !s.Known {
		s.Known, s.Running = true, f == Running
		return s
	}
	if was == Unknown {
		was = Stopped
		if s.Running {
			was = Running
		}
	}
	switch {
	case was == Running && f == Stopped && s.Running:
		s = s.Stopped(now).TookEffect(d, now)
	case was == Running && f == Stopped && s.StopPending:
		s = s.TookEffect(d, now)
	case was == Stopped && f == Running && !s.Running:
		s = s.Started(d, now)
	}
	return s
}

// Left records that the load has left its running state by itself at now,
// for example by becoming unavailable: where it may have run ([State.MayRun]),
// it stopped by itself then, and that stop, like a stop of the
// core's still pending, counts at once
// (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING). A command to off is then no
// stop the protections hold.
func (s State) Left(d Declared, now time.Time) State {
	if s.MayRun() {
		s = s.Stopped(now)
	}
	return s.TookEffect(d, now)
}

// Lost records that the load's link is lost at now while it may run
// ([State.MayRun]): its device fail-safe, not the core, now commands it and
// may stop it, so a stop is pending from now. Like a stop the core commands,
// it counts once, when the load is seen stopped or next started, whatever is
// known of it on its return (REQ-PROTECTION-STATE-UNKNOWN-001.C3); a load
// seen running on its return has made no stop yet, and the pending stop is
// the next one it makes. The record keeps it as it was until it is seen
// otherwise.
func (s State) Lost() State {
	if s.MayRun() {
		s.StopPending = true
	}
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
	s.StopPending = true
	return s
}

// MayRun reports whether the load may be running: its record holds it
// running, or its run state is unknown. It is the one test of whether a stop
// the load makes, or is commanded to make, is a stop that counts
// (REQ-PROTECTION-STATE-UNKNOWN-001.C3).
func (s State) MayRun() bool { return s.Running || !s.Known }

// Started records a start at now. A start implies the last stop took effect,
// so a stop still pending is counted, at now, before the start is recorded: a
// pending stop is never dropped uncounted, whichever of the two a tick records
// first.
func (s State) Started(d Declared, now time.Time) State {
	s = s.TookEffect(d, now)
	s.Known, s.Running, s.StartedAt = true, true, now
	return s
}

// Stopped records a stop decided at now: the load is off from now, and the
// stop is counted once it takes effect ([State.TookEffect]).
func (s State) Stopped(now time.Time) State {
	s.Known, s.Running, s.StoppedAt, s.StopPending = true, false, now, true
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
