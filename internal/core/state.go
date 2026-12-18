package core

import "github.com/Resident-X/solcharge/internal/core/demand"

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

// StateOf is the load's state at a decision, from its typed conditions, its
// command, whether a commissioning check claims it and what its standing
// demands say, never from the reason's text: faulted, not responding, under
// commissioning, reached, idle, running (command above zero), held (command
// zero while a demand governs) or off (no demand covers the time, or the load has no standing demand at all). Idle is
// only a load that reports itself satisfied; a load at zero command under a
// governing demand is held (REQ-HA-LOAD-PROGRESS-001.C3,
// REQ-SELF-STOPPED-LOAD-001.C1).
func StateOf(c Conditions, commandW float64, claimed bool, standing demand.Outcome) LoadState {
	switch {
	case c.Fault:
		return StateFaulted
	case c.NotResponding:
		return StateNotResponding
	case claimed:
		return StateCommissioning
	case standing.Reached:
		return StateReached
	case c.Idle:
		return StateIdle
	case commandW > 0:
		return StateRunning
	case standing.Entry == "":
		return StateOff
	}
	return StateHeld
}
