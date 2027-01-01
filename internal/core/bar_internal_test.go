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
	// binding is what a bar's decision is named and its missed surplus is
	// counted against; a wait has none.
	binding Binding
	// set puts an off load in the state; ends is when a timed bar ends.
	set func(in *Inputs, prev *State, ends time.Time)
}

var (
	stopOpen  = barCase{"stop with no end", barOpen, "Stopped at the household's request.", BindingRequest, func(in *Inputs, _ *State, _ time.Time) { in.Request = Request{Kind: RequestStop} }}
	stopTimed = barCase{"stop with an end", barTimed, "Stopped at the household's request.", BindingRequest, func(in *Inputs, _ *State, ends time.Time) {
		in.Request = Request{Kind: RequestStop, EndsAt: ends}
	}}
	minOff = barCase{"minimum off time", barTimed, "Its minimum off time has to pass", BindingProtection, func(in *Inputs, prev *State, ends time.Time) {
		prev.Protect.StoppedAt = ends.Add(-time.Hour)
	}}
	restartWait = barCase{"restart wait", barTimed, "The load stopped by itself. It is restarted no earlier than", BindingSelfStopped, func(in *Inputs, prev *State, ends time.Time) {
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
	"Lost":        {{"lost", barOpen, reasons[BindingLost], BindingLost, func(in *Inputs, _ *State, _ time.Time) { in.LastReport = time.Time{} }}},
	"Fault":       {{"fault", barOpen, reasons[BindingFault], BindingFault, func(in *Inputs, _ *State, _ time.Time) { in.Fault = true }}},
	"Unavailable": {{"unavailable", barOpen, reasons[BindingUnavailable], BindingUnavailable, func(in *Inputs, _ *State, _ time.Time) { in.Available = false }}},
	"Stopped":     {stopOpen, stopTimed},
	"StopEnds":    {{name: "words of the stop", class: barNone}},
	"StopEndsAt":  {stopTimed},
	"UnderCheck":  {{"under check", barWait, reasons[BindingMaximum], "", func(in *Inputs, _ *State, _ time.Time) { in.UnderCheck = true }}},
	"Uncommissioned": {{"no commissioning pass", barOpen, uncommissionedWords, BindingUncommissioned,
		func(in *Inputs, _ *State, _ time.Time) { in.Uncommissioned = true }}},
	"Stale": {{"stale reading", barWait, reasons[BindingStale], "", func(in *Inputs, _ *State, _ time.Time) {
		in.Site.Grid.Received = in.Site.Grid.Received.Add(-time.Hour)
	}}},
	"FailSafe":    {{"fail-safe unconfirmed", barWait, reasons[BindingFailSafe], "", func(in *Inputs, _ *State, _ time.Time) { in.FailSafeConfirmed = false }}},
	"Protected":   {minOff},
	"Stopping":    {{name: "a stop a protection delays", class: barNone}},
	"Protection":  {minOff},
	"SelfStopped": {restartWait},
	"RestartAt":   {restartWait},
	"RestartSpent": {{"restarts spent", barOpen, "It is not restarted again.", BindingSelfStopped, func(_ *Inputs, prev *State, _ time.Time) {
		prev.SelfStopped, prev.Retries = true, 3
		leftItsCommand(prev)
	}}},
	"Satisfied":  {{"satisfied", barOpen, satisfiedWords, BindingIdle, func(in *Inputs, _ *State, _ time.Time) { in.Satisfied = true }}},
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
	return urgentBeside(t, cfg, in, prev, now, surplusW, allocate.Room{HardA: 40})
}

// urgentBeside is [urgentAlone] in the room given, with each of the others
// sharing it.
func urgentBeside(t testing.TB, cfg Config, in Inputs, prev State, now time.Time, surplusW float64, room allocate.Room,
	others ...allocate.Load) Decision {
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
		allocate.Pool{W: surplusW, OK: true, Room: room}, append([]allocate.Load{ld}, others...))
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
	// Another load whose forced run holds all but less than the floor of the
	// room, under each of the site's limits.
	const perW = 1.0 / 230
	holder := allocate.Load{Name: "b", Rank: 1, Forced: true, FloorW: 1400, MaxW: 7400, StepW: 100, CmdW: 2000,
		GuaranteedW: 2000, ClaimW: 2000, OwnClaimW: 2000, CountA: 2000 * perW, AmpsPerW: perW}
	limits := map[string]allocate.Room{"the hard limit": {HardA: 2500 * perW}, "an import cap": {Capped: true, CapW: 2500}}
	for field, rows := range barRows {
		for _, c := range rows {
			if c.class == barNone {
				continue
			}
			if (c.class == barWait) != (c.binding == "") {
				t.Errorf("%s: %s has no binding a bar is counted against", field, c.name)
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
				if c.class == barWait {
					return
				}
				if ledgerBinding(d.Binding) != c.binding {
					t.Errorf("counted against %q, want %q", d.Binding, c.binding)
				}
				for limit, room := range limits {
					owed := in
					owed.AllowanceW = own.CeilingW()
					d := urgentBeside(t, own, owed, prev, now, surplusW, room, holder)
					if !strings.Contains(d.Reason, c.says) || strings.Contains(d.Reason, "limit holds") ||
						strings.Contains(d.Reason, "Limited by") {
						t.Errorf("under %s says %q, want %q", limit, d.Reason, c.says)
					}
					if d.Binding != c.binding || ledgerBinding(d.Binding) != c.binding {
						t.Errorf("under %s binds %q, want %q", limit, d.Binding, c.binding)
					}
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
	ruleSelfStopped:     "SelfStopped",
	ruleIdle:            "Satisfied",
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

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME, OBL-USABILITY-001.C2: an
// out-of-date reading and an unconfirmed fail-safe keep their place in the
// order of holds: behind a missing commissioning pass, ahead of an idle
// report.
func TestAStaleReadingKeepsItsPlaceAmongTheBars(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	cfg := testCfg()
	cfg.Kind, cfg.ImportLimitW = KindContinuous, 0
	stale := func(in *Inputs) { in.Site.Grid.Received = now.Add(-time.Hour) }
	unsafe := func(in *Inputs) { in.FailSafeConfirmed = false }
	for _, c := range []struct {
		name string
		set  []func(*Inputs)
		want Binding
	}{
		{"idle and stale", []func(*Inputs){stale, func(in *Inputs) { in.Satisfied = true }}, BindingStale},
		{"idle and fail-safe", []func(*Inputs){unsafe, func(in *Inputs) { in.Satisfied = true }}, BindingFailSafe},
		{"no pass and stale", []func(*Inputs){stale, func(in *Inputs) { in.Uncommissioned = true }}, BindingUncommissioned},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := freshAt(now, 0, 0)
			in.RunState = protect.Stopped
			for _, set := range c.set {
				set(&in)
			}
			prev := State{Protect: protect.State{Begun: now.Add(-3 * time.Hour), Known: true, StoppedAt: now.Add(-2 * time.Hour)}}
			if d := urgentAlone(t, cfg, in, prev, now, 0); d.Binding != c.want {
				t.Errorf("binds %q (%q), want %q", d.Binding, d.Reason, c.want)
			}
		})
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a bar is told ahead of a
// site room limit also where the load is owed nothing and surplus alone would
// serve it.
func TestABarIsToldAheadOfTheLimitWhereNothingIsOwed(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	cfg := testCfg()
	cfg.Kind, cfg.ImportLimitW, cfg.RetryCount, cfg.RetryInterval = KindContinuous, 0, 3, time.Hour
	const perW = 1.0 / 230
	holder := allocate.Load{Name: "b", Rank: 1, Forced: true, FloorW: 1400, MaxW: 7400, StepW: 100, CmdW: 2000,
		GuaranteedW: 2000, ClaimW: 2000, OwnClaimW: 2000, CountA: 2000 * perW, AmpsPerW: perW}
	in := freshAt(now, 0, 0)
	in.RunState = protect.Stopped
	prev := State{Protect: protect.State{Begun: now.Add(-3 * time.Hour), Known: true, StoppedAt: now.Add(-2 * time.Hour)},
		SelfStopped: true, Retries: 3}
	leftItsCommand(&prev)
	d := urgentBeside(t, cfg, in, prev, now, 10000, allocate.Room{HardA: 2500 * perW}, holder)
	if d.Binding != BindingSelfStopped || d.Reason != "The load stopped by itself. It is not restarted again." {
		t.Errorf("binds %q and says %q", d.Binding, d.Reason)
	}
}

// REQ-LOSS-BY-CONSTRAINT-001.C1: a load seen drawing again is told what governs
// its command on that decision, not a stop or a wait the decision has cleared.
func TestARecoveredLoadIsNotToldABarThisDecisionClears(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	cfg := testCfg()
	cfg.Kind, cfg.ImportLimitW, cfg.RetryCount, cfg.RetryInterval = KindContinuous, 0, 3, time.Hour
	cfg.Load.Protections.MinOff = time.Hour
	stopped := func() State {
		return State{Protect: protect.State{Begun: now.Add(-3 * time.Hour), Known: true, StoppedAt: now.Add(-2 * time.Hour)}}
	}
	for _, c := range []struct {
		name string
		prev func() State
		// surplus is the surplus measured, w the command and binding what
		// governs it.
		surplus, w float64
		binding    Binding
	}{
		{"restart sent", func() State {
			p := stopped()
			p.SelfStopped, p.Retries, p.RetriedAt = true, 1, now.Add(-time.Minute)
			leftItsCommand(&p)
			p.Command, p.SentAt = Level(1400), now.Add(-time.Minute)
			return p
		}, 10000, cfg.CeilingW(), BindingMaximum},
		{"restarts spent, resumed on its own", func() State {
			p := stopped()
			p.SelfStopped, p.Retries = true, 3
			leftItsCommand(&p)
			p.Protect.Running = false
			p.Command, p.SentAt = Level(1400), now.Add(-time.Minute)
			return p
		}, 10000, cfg.CeilingW(), BindingMaximum},
		{"minimum off time, started on its own", func() State {
			p := stopped()
			p.Protect.StoppedAt = now.Add(-time.Minute)
			return p
		}, 0, 0, BindingLatest},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := freshAt(now, 0, 1400)
			in.RunState = protect.Running
			d := urgentAlone(t, cfg, in, c.prev(), now, c.surplus)
			if d.Command.W() != c.w || d.Binding != c.binding {
				t.Errorf("commands %v W, binds %q and says %q, want %v W and %q",
					d.Command.W(), d.Binding, d.Reason, c.w, c.binding)
			}
		})
	}
}
