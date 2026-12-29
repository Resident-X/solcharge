package core

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/allocate"
	"github.com/Resident-X/solcharge/internal/core/protect"
)

// barClass is what a hold on a load is to the room it may take.
type barClass int

const (
	// barOpen: no known end. No claim, no time kept, held in a preview.
	barOpen barClass = iota + 1
	// barTimed: a known end. No claim, time kept only for a deadline after it,
	// held in a preview.
	barTimed
	// barWait: it ends with no time known. The claim and the time stay, and a
	// preview holds it.
	barWait
	// barNone: no hold of its own.
	barNone
)

type barCase struct {
	name  string
	class barClass
	// says is what the reason of the decision on an urgent load so held names.
	says string
	// set puts an off load in the state; ends is when a timed bar ends.
	set func(in *Inputs, prev *State, ends time.Time)
}

var (
	stopOpen  = barCase{"stop with no end", barOpen, "Stopped at the household's request.", func(in *Inputs, _ *State, _ time.Time) { in.Request = Request{Kind: RequestStop} }}
	stopTimed = barCase{"stop with an end", barTimed, "Stopped at the household's request.", func(in *Inputs, _ *State, ends time.Time) {
		in.Request = Request{Kind: RequestStop, EndsAt: ends}
	}}
	minOff = barCase{"minimum off time", barTimed, "Its minimum off time has to pass", func(in *Inputs, prev *State, ends time.Time) {
		prev.Protect.StoppedAt = ends.Add(-time.Hour)
	}}
	restartWait = barCase{"restart wait", barTimed, "The load stopped by itself. It is restarted no earlier than", func(in *Inputs, prev *State, ends time.Time) {
		prev.SelfStopped, prev.Retries, prev.RetriedAt = true, 1, ends.Add(-time.Hour)
		leftItsCommand(prev)
	}}
)

// leftItsCommand makes the load one still commanded to run that was seen
// running, so a measurement of no draw finds it stopped by itself.
func leftItsCommand(prev *State) {
	prev.Protect.Running, prev.Protect.SeenRunning = true, true
	prev.Command, prev.SentAt = Level(7400), prev.Protect.StoppedAt
	prev.SessionStart = prev.Protect.Begun // the same session, so its resumes stay counted
}

// barRows is the rows of each field of [ForcedHold]; a field that only
// describes another's hold has one of class barNone.
var barRows = map[string][]barCase{
	"Lost":        {{"lost", barOpen, reasons[BindingLost], func(in *Inputs, _ *State, _ time.Time) { in.LastReport = time.Time{} }}},
	"Fault":       {{"fault", barOpen, reasons[BindingFault], func(in *Inputs, _ *State, _ time.Time) { in.Fault = true }}},
	"Unavailable": {{"unavailable", barOpen, reasons[BindingUnavailable], func(in *Inputs, _ *State, _ time.Time) { in.Available = false }}},
	"Stopped":     {stopOpen, stopTimed},
	"StopEnds":    {{name: "words of the stop", class: barNone}},
	"StopEndsAt":  {stopTimed},
	"UnderCheck":  {{"under check", barWait, reasons[BindingMaximum], func(in *Inputs, _ *State, _ time.Time) { in.UnderCheck = true }}},
	"Uncommissioned": {{"no commissioning pass", barOpen, uncommissionedWords,
		func(in *Inputs, _ *State, _ time.Time) { in.Uncommissioned = true }}},
	"Stale": {{"stale reading", barWait, reasons[BindingStale], func(in *Inputs, _ *State, _ time.Time) {
		in.Site.Grid.Received = in.Site.Grid.Received.Add(-time.Hour)
	}}},
	"FailSafe":    {{"fail-safe unconfirmed", barWait, reasons[BindingFailSafe], func(in *Inputs, _ *State, _ time.Time) { in.FailSafeConfirmed = false }}},
	"Protected":   {minOff},
	"Stopping":    {{name: "a stop a protection delays", class: barNone}},
	"Protection":  {minOff},
	"SelfStopped": {restartWait},
	"RestartAt":   {restartWait},
	"RestartSpent": {{"restarts spent", barOpen, "It is not restarted again.", func(_ *Inputs, prev *State, _ time.Time) {
		prev.SelfStopped, prev.Retries = true, 3
		leftItsCommand(prev)
	}}},
	"Satisfied":  {{"satisfied", barOpen, reasons[BindingMaximum], func(in *Inputs, _ *State, _ time.Time) { in.Satisfied = true }}},
	"Unentitled": {{name: "words of the hold", class: barNone}},
	"LevelW":     {{name: "the held level", class: barNone}},
	"Room":       {{name: "a limit beside a hold", class: barNone}},
}

// CheckedDecide is the decision step through the safety check, which only the
// external test package can import.
var CheckedDecide func(testing.TB, Config, Inputs, State, time.Time) Decision

// urgentAlone is the decision on the load owed its full draw, with the surplus
// given, the site's hard limit leaving room for it, shared by the allocator as the
// loop shares it.
func urgentAlone(t testing.TB, cfg Config, in Inputs, prev State, now time.Time, surplusW float64) Decision {
	in.AllowanceW = cfg.CeilingW()
	heldOff := cfg.StartHeldWords(prev, now) != ""
	const perW = 1.0 / 230
	ld := allocate.Load{Name: "a", Rank: 1, Urgent: true, FloorW: cfg.Load.FloorW, MaxW: cfg.CeilingW(), StepW: cfg.StepW(),
		GuaranteedW: cfg.GuaranteedLevelW(in, prev, now), TakesSpare: cfg.Reducible(in, now) && !in.Satisfied,
		ClaimW:    cfg.ClaimW(in, prev, true, heldOff, false, now),
		OwnClaimW: cfg.OwnClaimW(in, prev, true, heldOff, false, now), AmpsPerW: perW}
	if heldOff {
		ld.HeldBy = cfg.StartHeldWords(prev, now)
	}
	res, _ := allocate.Allocate(allocate.Config{}, allocate.State{}, now,
		allocate.Pool{W: surplusW, OK: true, Room: allocate.Room{HardA: 40}}, []allocate.Load{ld})
	in.Alloc = Allocation{Set: true, Grant: res.Grants[0]}
	return CheckedDecide(t, cfg, in, prev, now)
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: whether a load can take
// room is judged once, so each hold gives its claim, the time kept for its
// deadline and its preview's held answer together. A hold added to
// [ForcedHold] without a row here fails.
func TestEveryHoldAnswersTheClaimTheTimeKeptAndThePreview(t *testing.T) {
	t.Parallel()
	for _, f := range reflect.VisibleFields(reflect.TypeFor[ForcedHold]()) {
		if len(barRows[f.Name]) == 0 {
			t.Errorf("no row says what ForcedHold.%s is to the room a load may take", f.Name)
		}
	}
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	ends := now.Add(30 * time.Minute)
	cfg := testCfg()
	cfg.Kind, cfg.RetryCount, cfg.RetryInterval = KindContinuous, 3, time.Hour
	cfg.Load.Protections.MinOff = time.Hour
	for field, rows := range barRows {
		for _, c := range rows {
			if c.class == barNone {
				continue
			}
			t.Run(field+": "+c.name, func(t *testing.T) {
				// The minimum off time is declared for its own rows alone.
				own := cfg
				own.ImportLimitW = 0
				if c.name != minOff.name {
					own.Load.Protections.MinOff = 0
				}
				in, prev := freshAt(now, 0, 0), State{Protect: protect.State{Begun: now.Add(-3 * time.Hour), Known: true, StoppedAt: now.Add(-2 * time.Hour)}}
				in.RunState = protect.Stopped
				c.set(&in, &prev, ends)
				// A start protection is named only where surplus would start
				// the load; every other hold is judged with none.
				surplusW := 0.0
				if c.name == minOff.name {
					surplusW = 10000
				}
				barred := c.class != barWait
				if claim := own.ClaimW(in, prev, true, false, false, now); barred && claim != 0 && !in.Satisfied || !barred && claim == 0 {
					t.Errorf("claims %v W", claim)
				}
				bar := own.Bar(in, prev, now)
				for _, at := range []struct {
					by   time.Time
					kept bool
				}{{ends.Add(-time.Minute), c.class == barWait}, {ends, c.class == barWait}, {ends.Add(time.Minute), c.class != barOpen}} {
					if got := bar.LeavesTime(at.by); got != at.kept {
						t.Errorf("time kept for %v: %v, want %v", at.by.Format("15:04"), got, at.kept)
					}
				}
				if _, held := own.DemandHeld(in, prev, now, 0, math.Inf(1), math.Inf(1), 0); !held {
					t.Error("a preview does not hold it")
				}
				d := urgentAlone(t, own, in, prev, now, surplusW)
				if !strings.Contains(reasons[d.Binding]+d.Reason, c.says) || strings.Contains(d.Reason, reasons[BindingLatest]) {
					t.Errorf("says %q, want %q", d.Reason, c.says)
				}
			})
		}
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a preview holds a demand
// for room only where the load's floor does not fit what a latest start is
// left of the limits; room another load holds now is a wait.
func TestOnlyAFloorThatDoesNotFitIsHeldForRoom(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	cfg := testCfg()
	cfg.Kind, cfg.ImportLimitW = KindContinuous, 0
	const perW = 1.0 / 230
	inf := math.Inf(1)
	for _, c := range []struct {
		name        string
		capW, leftA float64
		by          string
	}{
		{"near-miss: both leave the floor", 1400, 1400 * perW, ""},
		{"boundary: the cap exactly the floor", 1400, inf, ""},
		{"a watt under the floor", 1399, inf, limitPeakCap},
		{"the hard limit a watt under", inf, 1399 * perW, limitSiteHard},
		{"no limit", inf, inf, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := freshAt(now, 0, 0)
			// Another load holds all the room there is now.
			in.SiteRoom = Room{Set: true}
			run, held := cfg.DemandHeld(in, State{Protect: protect.State{Known: true}}, now, 0, c.capW, c.leftA, perW)
			if held != (c.by != "") || run.Limit.By != c.by {
				t.Errorf("held %v by %q, want %q", held, run.Limit.By, c.by)
			}
		})
	}
}

// offRules says of every rule of the precedence table what bars a load from
// room where the rule can command it off: a row of [barRows] by its field,
// room itself (the previews take it from the outlook), a wait, or that it
// never commands a load off.
var offRules = map[ruleID]string{
	ruleLost:            "Lost",
	ruleUncommissioned:  "Uncommissioned",
	ruleFault:           "Fault",
	ruleAlternative:     "never off",
	ruleUnavailable:     "Unavailable",
	ruleLimitReduction:  "room",
	ruleFloorLift:       "never off",
	ruleStandClamp:      "never off",
	ruleRestartLost:     "never off",
	ruleRestartFault:    "never off",
	ruleCapReduction:    "room",
	ruleImportCut:       "room",
	ruleStale:           "Stale",
	ruleFailSafe:        "FailSafe",
	ruleFound:           "never off",
	ruleFloorHold:       "never off",
	ruleNoDemand:        "no demand to keep time for",
	ruleForcedRoom:      "room",
	ruleAllocAwaiting:   "wait",
	ruleAllocGuaranteed: "room",
	ruleAllocHigher:     "room",
	ruleAllocShared:     "room",
	ruleAllocGiveWay:    "wait",
	ruleAllocRoom:       "room",
	ruleAllocCapRoom:    "room",
	ruleAllocProtected:  "Protected",
	ruleAllocated:       "room",
	ruleOneChange:       "wait",
	ruleBatteryHold:     "room",
	ruleProtection:      "Protected",
	ruleRequest:         "Stopped",
	ruleScheduledRun:    "never off",
	ruleMinOffHold:      "wait",
	ruleController:      "wait",
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a rule added to the table
// says what it is to the bar, and one naming a hold names one with a row.
func TestEveryRuleThatCanCommandALoadOffHasARow(t *testing.T) {
	t.Parallel()
	for _, e := range precedence {
		switch what := offRules[e.rule]; what {
		case "never off", "room", "wait", "no demand to keep time for":
		default:
			if len(barRows[what]) == 0 {
				t.Errorf("rule %v (%q) has no row: %q", e.rule, e.binding, what)
			}
		}
	}
}
