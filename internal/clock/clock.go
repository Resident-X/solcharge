// Package clock is what the control loop and the simulated site read time
// from: the real clock, or the simulated site's virtual one, behind one
// interface, so the loop runs unchanged on either
// (DEC-LAYERED-PURE-DECISION-CORE, DEC-ONE-SIMULATED-SITE).
package clock

import "time"

// Clock tells the time and calls a function once a duration has passed.
type Clock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) Timer
}

// Timer is a pending call a clock will make.
type Timer interface {
	// Stop cancels the call, reporting whether it was still pending.
	Stop() bool
}

// Real is the real clock.
type Real struct{}

// Now is the time now.
func (Real) Now() time.Time { return time.Now() }

// AfterFunc calls f in its own goroutine once d has passed.
func (Real) AfterFunc(d time.Duration, f func()) Timer { return time.AfterFunc(d, f) }
