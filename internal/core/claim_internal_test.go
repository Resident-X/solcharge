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
	ruleUncommissioned: "barred from taking room by Config.ClaimW",
	ruleSelfStopped:    "barred from taking room by Config.ClaimW",
	ruleIdle:           "held to the floor it is held at by Config.ClaimW",
	ruleLost:           "not reducible: claims nothing",
	ruleFault:          "not reducible: claims nothing",
	ruleAlternative:    "not reducible: claims nothing",
	ruleUnavailable:    "not reducible: claims nothing",
	ruleFloorLift:      "the levels it starts from are floor or above",
	ruleStandClamp:     "the ceiling and the guaranteed level",
	ruleFailSafe:       "held to the floor",
	ruleFound:          "held to the floor",
	ruleNoDemand:       "no guaranteed level and no surplus permitted",
	ruleProtection:     "heldOff and heldOn",
	ruleRequest:        "the effective request and its level",
	ruleScheduledRun:   "the guaranteed level",
	ruleController:     "the ceiling, the floor, the underdraw cap and the command not followed",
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

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a load measured, after the
// response time of its last change, drawing below its command less the
// tolerance claims that command until it is measured following it; with no
// such measurement yet its claim is not lowered.
func TestOnlyALoadMeasuredNotToFollowClaimsItsCommand(t *testing.T) {
	cfg := testCfg()
	cfg.Kind = KindContinuous
	const response, tol, cmd = 10 * time.Second, 300.0, 2000.0
	for _, c := range []struct {
		name    string
		drawW   float64
		taken   time.Duration
		under   bool // seen under its command before this change
		lowered bool
	}{
		{"near-miss: under inside the response time", 0, response - time.Second, false, false},
		{"boundary: under at exactly the response time", 0, response, false, false},
		{"positive: under after the response time", 0, response + time.Nanosecond, false, true},
		{"boundary: the tolerance below the command", cmd - tol, 2 * response, false, false},
		{"near-miss: a watt further below", cmd - tol - 1, 2 * response, false, true},
		{"seen under, no measurement since the change", cmd, response, true, true},
		{"seen under, then measured following", cmd, 2 * response, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			prev := State{Command: Hold(cmd), Control: continuous.State{Commands: []continuous.Commanded{{At: t0, W: cmd}}}}
			if c.under {
				prev.Control.UnderSince = t0.Add(-time.Second)
			}
			now := t0.Add(c.taken)
			got := cfg.ClaimW(freshAt(now, 0, c.drawW), prev, true, false, false, now)
			want := cfg.CeilingW()
			if c.lowered {
				want = cmd
			}
			if got != want {
				t.Errorf("the claim is %v W, want %v W", got, want)
			}
		})
	}
}
