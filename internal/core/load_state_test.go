package core_test

import (
	"math"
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
	forced := core.Request{Kind: core.RequestForced, W: 3000}
	stop := core.Request{Kind: core.RequestStop}
	all := core.Conditions{Fault: true, NotResponding: true, Idle: true}
	for _, c := range []struct {
		name    string
		cond    core.Conditions
		cmd     float64
		claimed bool
		st      demand.Outcome
		req     core.Request
		want    core.LoadState
	}{
		{"fault beats everything", all, 1000, true, reached, core.Request{}, core.StateFaulted},
		{"not responding next", core.Conditions{NotResponding: true, Idle: true}, 1000, true, reached, core.Request{}, core.StateNotResponding},
		{"commissioning next", core.Conditions{Idle: true}, 1000, true, reached, core.Request{}, core.StateCommissioning},
		{"reached next", core.Conditions{Idle: true}, 1000, false, reached, core.Request{}, core.StateReached},
		{"idle next", core.Conditions{Idle: true}, 1000, false, gov, core.Request{}, core.StateIdle},
		{"running at the smallest command", core.Conditions{}, 1, false, gov, core.Request{}, core.StateRunning},
		{"zero command under a demand is held, not idle", core.Conditions{}, 0, false, gov, core.Request{}, core.StateHeld},
		{"no demand covers the time is off", core.Conditions{}, 0, false, none, core.Request{}, core.StateOff},
		{"a load with no standing demands at zero command is off, not held", core.Conditions{}, 0, false, demand.Outcome{}, core.Request{}, core.StateOff},
		{"a load with no standing demands that runs is running", core.Conditions{}, 500, false, demand.Outcome{}, core.Request{}, core.StateRunning},
		{"unconfirmed fail-safe is not a fault", core.Conditions{FailSafeUnconfirmed: true}, 0, false, gov, core.Request{}, core.StateHeld},
		// A request in force: a forced run is a demand and masks reached; a stop is no demand.
		{"forced run at zero command under a governing entry is held", core.Conditions{}, 0, false, gov, forced, core.StateHeld},
		{"forced run at zero command with no standing demand is held", core.Conditions{}, 0, false, demand.Outcome{}, forced, core.StateHeld},
		{"forced run at zero command on a reached load is held, not reached", core.Conditions{}, 0, false, reached, forced, core.StateHeld},
		{"forced run at the smallest command on a reached load is running", core.Conditions{}, 1, false, reached, forced, core.StateRunning},
		{"forced run on a load that reports itself satisfied is idle", core.Conditions{Idle: true}, 0, false, gov, forced, core.StateIdle},
		{"forced run does not outrank a claim", core.Conditions{}, 0, true, reached, forced, core.StateCommissioning},
		{"scheduled forced run masks reached", core.Conditions{}, 0, false, demand.Outcome{Governed: true, Reached: true, Entry: "d", RunW: 3000}, core.Request{}, core.StateHeld},
		{"stop request over a governing entry is off, not held", core.Conditions{}, 0, false, gov, stop, core.StateOff},
		{"stop request on a reached load is off, not reached", core.Conditions{}, 0, false, reached, stop, core.StateOff},
		{"near-miss: no request on a reached load is reached", core.Conditions{}, 0, false, reached, core.Request{}, core.StateReached},
		{"near-miss: a forced run's NaN power still holds the demand", core.Conditions{}, 0, false, gov, core.Request{Kind: core.RequestForced, W: math.NaN()}, core.StateHeld},
	} {
		in := core.Inputs{Standing: c.st, Request: c.req}
		d := core.Decision{Conditions: c.cond, Command: core.Level(c.cmd)}
		if got := core.StateOf(d, c.claimed, in); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
