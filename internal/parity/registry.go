package parity

import (
	"fmt"
	"strings"
)

// Status is a predecessor test's parity state.
type Status int

const (
	// Compared: every difference fails the test.
	Compared Status = iota + 1
	// Excluded: the test rests on listed divergences, named by Keys; its
	// differences are reported without failing.
	Excluded
	// Pending: Owner (a solution, or for energy accounting, sessions and
	// schedules the task criterion that owns them) will compare it; until
	// then its differences are reported without failing.
	Pending
	// NotCommand: the test never calls the decision step and is not a test of
	// energy accounting, sessions or schedules; it runs only as the
	// predecessor's own test, with nothing to compare.
	NotCommand
)

// Entry is one predecessor test's registry entry.
type Entry struct {
	Status Status
	// Keys are the divergence keys an Excluded test rests on: one for each
	// listed divergence its differences follow from.
	Keys  []string
	Owner string // the owning node id, for Pending
}

func (e Entry) describe() string {
	switch e.Status {
	case Compared:
		return "compared"
	case Excluded:
		if len(e.Keys) > 1 {
			return "excluded on divergences " + quoted(e.Keys)
		}
		return "excluded on divergence " + quoted(e.Keys)
	case Pending:
		return "pending: " + e.Owner + " will compare it"
	case NotCommand:
		return "not a command test"
	}
	return "no valid registry state"
}

// Divergence keys of DEC-PREDECESSOR-DIVERGENCES that exclusions cite.
const (
	rise       = "rise-on-proportional-evidence"
	unmeasured = "unmeasured-load-floor-or-off"
	paired     = "site-reading-waits-for-load-reading"
	budget     = "grid-budget-dropped"
	cycling    = "cycling-from-cuts-alone"
	waitsSite  = "guaranteed-draw-waits-for-site-data"
)

// Owners of pending predecessor tests.
const (
	requests = "SOL-CORE-REQUESTS-AND-DEVICE-LIMITS"
	lost     = "SOL-CORE-LOST-LOADS-AND-FULL-PARITY"
	energy   = "TSK-ENERGY-ACCOUNTING.C2"
	schedule = "TSK-MULTI-LOAD-CONTROL.C2"
)

func pending(owner string) Entry { return Entry{Status: Pending, Owner: owner} }

func excluded(keys ...string) Entry { return Entry{Status: Excluded, Keys: keys} }

var compared = Entry{Status: Compared}

// quoted lists keys as "a", "a" and "b", or "a", "b" and "c".
func quoted(keys []string) string {
	q := make([]string, len(keys))
	for i, k := range keys {
		q[i] = fmt.Sprintf("%q", k)
	}
	if len(q) < 2 {
		return strings.Join(q, "")
	}
	return strings.Join(q[:len(q)-1], ", ") + " and " + q[len(q)-1]
}

var notCommand = Entry{Status: NotCommand}

// Registry holds one entry for every predecessor engine test. A command test
// is compared, excluded on the listed divergences its differences follow
// from, or pending on the solution whose criterion will compare it.
var Registry = map[string]Entry{
	// Starting, start delay, raising, confirmation before a raise, and a load
	// drawing less than it is offered.
	//
	// The charger's meter reports 5 s after each grid reading. At the start
	// tick the predecessor starts at 13 A on a meter reading 5 s older than
	// the grid reading; the core waits for the charger's next meter reading
	// after that grid reading, naming the wait, and starts at the next tick,
	// the same. That one tick is the only difference.
	"TestCarCappedMidSessionNoStepUp": excluded(paired),
	// The predecessor creeps up by a fixed step where the core rises in one
	// change on proportional evidence, its creep mapped to the same rate (see
	// Evidence): the core starts on the same tick at the level the evidence
	// supports, or waits for the evidence of a whole rise and takes it at
	// once; once the commands differ, the core is fed the predecessor's draw
	// and caps or confirms on it: a draw above the core's command beyond the
	// tolerance has not followed it, so the core holds its command, naming
	// the unconfirmed change, for as long as the predecessor draws so
	// (SOL-CORE-RAISE-AND-START.C3).
	"TestCarLimitedTracksCar":              excluded(rise),
	"TestSolarStartDelayRampAndReason":     excluded(rise),
	"TestStartDelayNeedsContinuousSurplus": excluded(rise),
	"TestReviewSlowApplyNotCarLimited":     excluded(rise),
	// The charger's meter is silent while it is unplugged; the core counts
	// those site measurements with its draw at its lowest plausible value
	// (below zero by the predecessor's meter range), so it starts on the same
	// tick as the predecessor in every case. It starts above the floor, at
	// the level the evidence supports, where the predecessor creeps from it.
	"TestStartDelayAcrossPlugIn": excluded(rise),
	// The load's meter reports 5 s after the grid meter, or every 30 s. A
	// grid reading counts only once the load's meter has reported after it,
	// so the core starts a tick or more later. Where the predecessor's draw,
	// fed to the core, rose between two meter readings, the core counts the
	// lower, so in two streams it starts or rises lower than it would on the
	// newer one. Once started, it rises on proportional evidence, and, fed the
	// predecessor's draw once the commands differ, holds as unconfirmed while
	// that draw is above its command beyond the tolerance, as above.
	"TestNoOscillationWithSkewedSensors": excluded(paired, rise),
	// The meter stops: the core falls to the floor where the predecessor
	// holds its limit, and once the stale grace has passed, off.
	"TestTrimNeedsConfirmation": excluded(unmeasured),
	// No meter reading ever: the core never starts the load.
	"TestNoJumpWithoutMeterValues": excluded(unmeasured),

	// Ramping down, import ceilings, stop delay and floor holds,
	// minimum-power holds, stale-data holds and a cycling house load.
	//
	// A load holding its minimum power with no surplus gives the same
	// commands throughout.
	"TestMinSolarBelowMinimumHolds": compared,
	// Each reaches its steady charge, or comes back from a dip, by the
	// predecessor's creep, where the core rises in one change on the
	// evidence; once the commands differ the core is fed the predecessor's
	// draw and holds as unconfirmed while that is above its command beyond
	// the tolerance. Every cut, stop delay, stale hold and pause gives the
	// same command on the same tick: the kettle's cut and the absence of a
	// pause through it, the immediate ramp-down, the floor held for the stop
	// delay and the pause at its end, the floor held through the stale grace
	// and the pause after it, the minimum power held on stale data, the
	// export inside the margin that cuts nothing and the import that cuts to
	// the margin.
	"TestKettleSpikeNoPause":            excluded(rise),
	"TestRampDownIsImmediate":           excluded(rise),
	"TestStopDelayHoldsMinThenPauses":   excluded(rise),
	"TestStaleDataSolar":                excluded(rise),
	"TestStaleDataMinSolarNeverRampsUp": excluded(rise),
	"TestReviewBadSolarInput":           excluded(rise),
	"TestDownStepDeadband":              excluded(rise),
	// A minimum-power load whose charger never reports its draw is never
	// started; a running one whose charger reports an implausible draw is
	// held at its floor and stopped once the stale grace has passed, where
	// the predecessor held the floor for its stop delay.
	"TestReviewNoRampWithoutChargerMeter": excluded(unmeasured),
	"TestReviewBadChargerPower":           excluded(unmeasured),
	// The predecessor's grid budget raises the load above its minimum power.
	"TestGridBudget": excluded(budget),
	// At night, with no grid data at all, the minimum-power load is not
	// started; the surplus-only load gives the same commands.
	"TestNightSolarAndMinSolar": excluded(waitsSite),
	// Repeated cloud dips of the same size are a cycling house load to the
	// core, which recognises one from its cuts alone; the predecessor's
	// optional check of solar generation told them apart. The other two
	// streams give the same commands.
	"TestLoadAwarePVTellsLoadFromCloud": excluded(cycling),
	// The start waits for the load's reading after the grid's, one tick. The
	// core recognises the cycle at its third similar cut, one cycle before
	// the predecessor, whose first step, sized between two of its samples,
	// was not similar; and it ends the hold two ticks before it, measuring
	// the swing over its configured window.
	"TestCyclingLoadRecognised": excluded(paired, cycling),
	// An import ceiling under a forced run.
	"TestImportCeiling": pending(requests),

	// Boosts and forced runs, stops, dwell, pause budgets, pause methods,
	// restarts, and a device limiting or rounding its draw.
	"TestCarLimitedFastStaysAtMax":             pending(requests), // a forced run
	"TestNoRampWithoutTransaction":             pending(requests), // a forced run
	"TestCarMaxHint":                           pending(requests), // a learned limit
	"TestRelayBudgetPerHour":                   pending(requests),
	"TestRelayBudgetPerDayAndUserStopsCounted": pending(requests),
	"TestCalibrateHoldsLimitCappedAtHardMax":   pending(requests),
	"TestCalibrateOverruledBySafety":           pending(requests),
	"TestAfterCalibrationRestartsAtFloor":      pending(requests),
	"TestRestartStartsAtFloorAndRamps":         pending(requests),
	"TestMinOnDwell":                           pending(requests),
	"TestMinOffDwellAndModeChangeBypass":       pending(requests),
	"TestStaleDataFast":                        pending(requests),
	"TestFault":                                pending(requests),
	"TestEffectiveMax":                         pending(requests),
	"TestPrecedence":                           pending(requests),
	"TestBoostExpiry":                          pending(requests),
	"TestBoostSurvivesRestartAndIgnoresTarget": pending(requests),
	"TestPauseMethodNone":                      pending(requests),
	"TestOffStopsEvenWithPauseMethodNone":      pending(requests),
	"TestRestartAdoptsChargingTransaction":     pending(requests),
	"TestNightFastUsesFastCurrent":             pending(requests),
	"TestNightBoost":                           pending(requests),
	"TestProfileSoftCap":                       pending(requests),

	// Lost and self-stopped loads, and the remaining command tests the
	// whole-core comparison covers.
	"TestResumeWatchdogFiresOnce":      pending(lost),
	"TestWatchdogNotArmedOnFirstStart": pending(lost),
	"TestChargerOfflineAndReconnect":   pending(lost),
	"TestUnplugged":                    pending(lost),
	"TestCarIdle":                      pending(lost),
	"TestReconnectRestartsAtFloor":     pending(lost),
	"TestReviewChargingAtZeroDraw":     pending(lost),
	"TestReviewResultFinite":           pending(lost),
	"TestStepDoesNotAliasSamples":      pending(lost),
	"TestVoltageFallback":              pending(lost),
	"TestChargerMeterIntervalUsed":     pending(lost),

	// Energy accounting and sessions.
	"TestLedgerNightNoGridData":               pending(energy),
	"TestLedgerCauses":                        pending(energy),
	"TestLedgerDayRollover":                   pending(energy),
	"TestLedgerFastSwitchAndTinyEvents":       pending(energy),
	"TestSessionTarget":                       pending(energy),
	"TestTargetReachedSurvivesTransactionEnd": pending(energy),
	"TestNightSessionTarget":                  pending(energy),
	"TestSolarShare":                          pending(energy),
	"TestSessionAccounting":                   pending(energy),
	"TestSessionSurvivesCentralSystemRestart": pending(energy),

	// Schedules.
	"TestNightScheduleRuleWithTarget":     pending(schedule),
	"TestDailyRuleTargetResetsEachWindow": pending(schedule),
	"TestActiveRule":                      pending(schedule),
	"TestActiveRuleFirstMatchWins":        pending(schedule),
	"TestActiveRuleDST":                   pending(schedule),
	"TestValidateRules":                   pending(schedule),

	// Tests that never call the decision step.
	"TestExpectedCarPowerAfterChange": notCommand,
	"TestMeterScaleParam":             notCommand,
	"TestApplyAllowanceParam":         notCommand,
	"TestEVPowerEstimate":             notCommand,
	"TestSanitize":                    notCommand,
	"TestRelayLogPrune":               notCommand,
}
