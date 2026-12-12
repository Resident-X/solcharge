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
)

// Owners of pending predecessor tests.
const (
	cuts     = "SOL-CORE-CUTS-CAPS-HOLDS"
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
	// change on proportional evidence; once the commands differ, the core is
	// fed the predecessor's draw and caps or confirms on it.
	"TestCarLimitedTracksCar":              excluded(rise),
	"TestSolarStartDelayRampAndReason":     excluded(rise),
	"TestStartDelayNeedsContinuousSurplus": excluded(rise),
	"TestReviewSlowApplyNotCarLimited":     excluded(rise),
	// No meter reading before plug-in: the core takes no surplus sample while
	// the load's draw is unmeasured. With surplus before plug-in, its start
	// delay runs from plug-in, so it starts later. With none, the zero-surplus
	// samples from before the load's first reading are missing from its recent
	// mean, which reaches the floor at once, so it starts 15 s before the
	// predecessor. It starts above the floor where the predecessor creeps
	// from it.
	"TestStartDelayAcrossPlugIn": excluded(unmeasured, rise),
	// The load's meter reports 5 s after the grid meter. The core starts later:
	// the grid readings before the load's first meter reading end the stretch
	// instead of counting, and a grid reading counts only once the load's
	// meter has reported after it. Where the predecessor's draw, fed to the
	// core, rose between two meter readings, the core counts the lower, so in
	// two streams it starts or rises lower than it would on the newer one.
	// Once started, it rises on proportional evidence.
	"TestNoOscillationWithSkewedSensors": excluded(unmeasured, paired, rise),
	// The zero-surplus samples from before the load's first meter reading are
	// missing from the core's recent mean, which reaches the floor sooner, so
	// it starts 10 s before the predecessor. Later the meter stops: the core
	// falls to the floor where the predecessor holds its limit.
	"TestTrimNeedsConfirmation": excluded(unmeasured),
	// No meter reading ever: the core never starts the load.
	"TestNoJumpWithoutMeterValues": excluded(unmeasured),

	// Ramping down, import ceilings, stop delay and floor holds,
	// minimum-power holds, stale-data holds and a cycling house load.
	"TestKettleSpikeNoPause":              pending(cuts),
	"TestReviewNoRampWithoutChargerMeter": pending(cuts), // a minimum-power hold
	"TestRampDownIsImmediate":             pending(cuts),
	"TestStopDelayHoldsMinThenPauses":     pending(cuts),
	"TestStaleDataSolar":                  pending(cuts),
	"TestStaleDataMinSolarNeverRampsUp":   pending(cuts),
	"TestImportCeiling":                   pending(cuts),
	"TestGridBudget":                      pending(cuts),
	"TestMinSolarBelowMinimumHolds":       pending(cuts),
	"TestLoadAwarePVTellsLoadFromCloud":   pending(cuts),
	"TestNightSolarAndMinSolar":           pending(cuts),
	"TestReviewBadChargerPower":           pending(cuts),
	"TestReviewBadSolarInput":             pending(cuts),
	"TestDownStepDeadband":                pending(cuts),
	"TestCyclingLoadRecognised":           pending(cuts),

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
