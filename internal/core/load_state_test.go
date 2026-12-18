package core_test

import (
	"testing"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/demand"
)

// REQ-HA-LOAD-PROGRESS-001.C3: the state follows the precedence faulted, not
// responding, under commissioning, reached, idle, running, held, off, from the
// typed conditions and never from the reason; a load at zero command under a
// governing demand is held, never idle.
func TestStateFollowsPrecedenceFromTypedConditions(t *testing.T) {
	gov := demand.Outcome{Governed: true, Entry: "d"}
	reached := demand.Outcome{Governed: true, Reached: true}
	none := demand.Outcome{Governed: true}
	all := core.Conditions{Fault: true, NotResponding: true, Idle: true}
	for _, c := range []struct {
		name    string
		cond    core.Conditions
		cmd     float64
		claimed bool
		st      demand.Outcome
		want    core.LoadState
	}{
		{"fault beats everything", all, 1000, true, reached, core.StateFaulted},
		{"not responding next", core.Conditions{NotResponding: true, Idle: true}, 1000, true, reached, core.StateNotResponding},
		{"commissioning next", core.Conditions{Idle: true}, 1000, true, reached, core.StateCommissioning},
		{"reached next", core.Conditions{Idle: true}, 1000, false, reached, core.StateReached},
		{"idle next", core.Conditions{Idle: true}, 1000, false, gov, core.StateIdle},
		{"running at the smallest command", core.Conditions{}, 1, false, gov, core.StateRunning},
		{"zero command under a demand is held, not idle", core.Conditions{}, 0, false, gov, core.StateHeld},
		{"no demand covers the time is off", core.Conditions{}, 0, false, none, core.StateOff},
		{"a load with no standing demands at zero command is off, not held", core.Conditions{}, 0, false, demand.Outcome{}, core.StateOff},
		{"a load with no standing demands that runs is running", core.Conditions{}, 500, false, demand.Outcome{}, core.StateRunning},
		{"unconfirmed fail-safe is not a fault", core.Conditions{FailSafeUnconfirmed: true}, 0, false, gov, core.StateHeld},
	} {
		if got := core.StateOf(c.cond, c.cmd, c.claimed, c.st); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
