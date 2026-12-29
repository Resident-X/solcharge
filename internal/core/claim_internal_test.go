package core

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: once an underdraw cap ends
// the claim stays capped until the load draws more than it did under the cap by
// more than the tolerance, or a new session begins, for a load with no sessions
// a new demand occurrence. An unchanged draw, a stop, and a rise of exactly the
// tolerance do not return the full claim.
func TestAnEndedUnderdrawCapKeepsTheClaimUntilTheLoadShowsMore(t *testing.T) {
	const tol = 100.0
	t0 := time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC)
	in := func(drawW float64, ends time.Time) Inputs {
		i := Inputs{LoadDraw: site.Reading{Value: drawW, Received: t0}}
		i.Standing.EndsAt = ends
		return i
	}
	for _, c := range []struct {
		name            string
		session, later  time.Time
		ends, laterEnds time.Time
		drawW           float64
		held            bool
	}{
		{"an unchanged draw", t0, t0, t0, t0, 2000, true},
		{"a stop to give way", t0, t0, t0, t0, 0, true},
		{"a rise of exactly the tolerance", t0, t0, t0, t0, 2000 + tol, true},
		{"a rise past the tolerance", t0, t0, t0, t0, 2000 + tol + 1, false},
		{"a new session", t0, t0.Add(time.Hour), t0, t0, 2000, false},
		{"no sessions, the same occurrence", time.Time{}, time.Time{}, t0, t0, 2000, true},
		{"no sessions, a new occurrence", time.Time{}, time.Time{}, t0, t0.Add(24 * time.Hour), 2000, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			capped := CapClaim{}.observe(tol, State{SessionStart: c.session, Control: continuous.State{Capped: true}}, in(2000, c.ends), true)
			if !capped.Held {
				t.Fatal("a cap in force is not remembered")
			}
			got := capped.observe(tol, State{SessionStart: c.later}, in(c.drawW, c.laterEnds), true)
			if got.Held != c.held {
				t.Errorf("the cap's claim is held %v, want %v", got.Held, c.held)
			}
		})
	}
}

// claimReflected is, for every rule the precedence table says bounds a claim,
// where [Config.ClaimW] applies it.
var claimReflected = map[ruleID]string{
	ruleLost:         "not reducible: claims nothing",
	ruleFault:        "not reducible: claims nothing",
	ruleAlternative:  "not reducible: claims nothing",
	ruleUnavailable:  "not reducible: claims nothing",
	ruleFloorLift:    "the levels it starts from are floor or above",
	ruleStandClamp:   "the ceiling and the guaranteed level",
	ruleFailSafe:     "held to the floor",
	ruleFound:        "held to the floor",
	ruleNoDemand:     "no guaranteed level and no surplus permitted",
	ruleProtection:   "heldOff and heldOn",
	ruleRequest:      "the effective request and its level",
	ruleScheduledRun: "the guaranteed level",
	ruleController:   "the ceiling, the floor, the underdraw cap and the command not yet followed",
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a rule classified as
// bounding a load's claim is applied by the claim: one added to the table
// without saying where fails here, as does one listed that no longer bounds.
func TestEveryRuleThatBoundsAClaimIsAppliedByIt(t *testing.T) {
	bounds := map[ruleID]bool{}
	for _, e := range precedence {
		if e.claim == claimBounds {
			bounds[e.rule] = true
			if claimReflected[e.rule] == "" {
				t.Errorf("rule %v (%q) bounds a claim and ClaimW is not said to apply it", e.rule, e.binding)
			}
		}
	}
	for id := range claimReflected {
		if !bounds[id] {
			t.Errorf("rule %v is listed as applied by the claim and bounds none", id)
		}
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a load not yet seen to
// follow its last command claims that command: until its draw is measured
// after the response time of the change, at the command within the tolerance.
func TestALoadNotYetSeenToFollowClaimsItsCommand(t *testing.T) {
	cfg := testCfg()
	cfg.Kind = KindContinuous
	const response, tol, cmd = 10 * time.Second, 300.0, 2000.0
	prev := State{Command: Hold(cmd), Control: continuous.State{Commands: []continuous.Commanded{{At: t0, W: cmd}}}}
	for _, c := range []struct {
		name   string
		drawW  float64
		taken  time.Duration
		follow bool
	}{
		{"near-miss: inside the response time", cmd, response - time.Second, false},
		{"boundary: exactly the response time", cmd, response, false},
		{"positive: after the response time", cmd, response + time.Nanosecond, true},
		{"boundary: the tolerance below the command", cmd - tol, 2 * response, true},
		{"near-miss: a watt further below", cmd - tol - 1, 2 * response, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			now := t0.Add(c.taken)
			in := freshAt(now, 0, c.drawW)
			got := cfg.ClaimW(in, prev, true, false, false, now)
			want := cmd
			if c.follow {
				want = cfg.CeilingW()
			}
			if got != want {
				t.Errorf("the claim is %v W, want %v W", got, want)
			}
		})
	}
}
