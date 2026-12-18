package core

// LoadState is what a household member is told a load is doing, in one word.
type LoadState string

// The states, in the order of their precedence.
const (
	StateFaulted       LoadState = "faulted"
	StateNotResponding LoadState = "not responding"
	StateCommissioning LoadState = "under commissioning"
	StateReached       LoadState = "reached"
	StateIdle          LoadState = "idle"
	StateRunning       LoadState = "running"
	StateHeld          LoadState = "held"
	StateOff           LoadState = "off"
)

// LoadStates is every state, for the one that publishes them to list.
var LoadStates = []LoadState{StateFaulted, StateNotResponding, StateCommissioning, StateReached,
	StateIdle, StateRunning, StateHeld, StateOff}

// StateOf is the load's state at a decision, from the decision's typed
// conditions and command, whether a commissioning check claims the load, and
// the in-force inputs (the standing demands and any request), never from the
// reason's text. It judges the effective request itself, so no caller can
// omit it. Precedence: faulted, not responding, under commissioning, reached
// (only when no request is in force: a forced run masks it, and a stop is off), idle, running
// (command above zero), off (a stop request, or no demand covers the time, or
// no standing demand at all) and held (command zero while a demand or a
// forced run governs). Idle is only a load that reports itself satisfied
// (REQ-HA-LOAD-PROGRESS-001.C3, REQ-SELF-STOPPED-LOAD-001.C1).
func StateOf(d Decision, claimed bool, in Inputs) LoadState {
	c := d.Conditions
	req, _ := effectiveRequest(in)
	switch {
	case c.Fault:
		return StateFaulted
	case c.NotResponding:
		return StateNotResponding
	case claimed:
		return StateCommissioning
	case in.Standing.Reached && req.Kind == RequestNone:
		return StateReached
	case c.Idle:
		return StateIdle
	case d.Command.W() > 0:
		return StateRunning
	case req.Kind == RequestStop, req.Kind == RequestNone && in.Standing.Entry == "":
		return StateOff
	}
	return StateHeld
}
