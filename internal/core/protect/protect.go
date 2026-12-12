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
}

// Begin is the state at the core's first decision. Whatever is not known is
// taken as the most restrictive (REQ-PROTECTION-STATE-UNKNOWN-001): a load
// found running has just started, one found stopped has just stopped, and one
// whose state is unknown has done both.
func Begin(now time.Time, f Found) State {
	s := State{Begun: now}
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

// Learn records whether a load whose run state was unknown runs, once that is
// known. Its start and stop stay where Begin assumed them.
func (s State) Learn(f Found) State {
	if s.Known || f == Unknown {
		return s
	}
	s.Known, s.Running = true, f == Running
	return s
}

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
