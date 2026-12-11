package parity

import "fmt"

// Status is a predecessor test's parity state.
type Status int

const (
	// Compared: every difference fails the test.
	Compared Status = iota + 1
	// Excluded: the test rests on a listed divergence, named by Key; its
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
	Key    string // the divergence key, for Excluded
	Owner  string // the owning node id, for Pending
}

func (e Entry) describe() string {
	switch e.Status {
	case Compared:
		return "compared"
	case Excluded:
		return fmt.Sprintf("excluded on divergence %q", e.Key)
	case Pending:
		return "pending: " + e.Owner + " will compare it"
	case NotCommand:
		return "not a command test"
	}
	return "no valid registry state"
}

// Owners of pending predecessor tests.
const (
	raise    = "SOL-CORE-RAISE-AND-START"
	cuts     = "SOL-CORE-CUTS-CAPS-HOLDS"
	requests = "SOL-CORE-REQUESTS-AND-DEVICE-LIMITS"
	lost     = "SOL-CORE-LOST-LOADS-AND-FULL-PARITY"
	energy   = "TSK-ENERGY-ACCOUNTING.C2"
	schedule = "TSK-MULTI-LOAD-CONTROL.C2"
)

func pending(owner string) Entry { return Entry{Status: Pending, Owner: owner} }

var notCommand = Entry{Status: NotCommand}

// Registry holds one entry for every predecessor engine test. No command test
// exercises only the foundation's behaviour, so every command test is pending
// on the solution whose criterion will compare it.
var Registry = map[string]Entry{
	// Starting, start delay, raising, confirmation before a raise, and a load
	// drawing less than it is offered.
	"TestCarLimitedTracksCar":              pending(raise),
	"TestCarLimitedFastStaysAtMax":         pending(raise),
	"TestNoOscillationWithSkewedSensors":   pending(raise),
	"TestCarMaxHint":                       pending(raise),
	"TestSolarStartDelayRampAndReason":     pending(raise),
	"TestStartDelayNeedsContinuousSurplus": pending(raise),
	"TestNoRampWithoutTransaction":         pending(raise),
	"TestReviewNoRampWithoutChargerMeter":  pending(raise),
	"TestReviewSlowApplyNotCarLimited":     pending(raise),
	"TestStartDelayAcrossPlugIn":           pending(raise),
	"TestCarCappedMidSessionNoStepUp":      pending(raise),
	"TestTrimNeedsConfirmation":            pending(raise),
	"TestNoJumpWithoutMeterValues":         pending(raise),

	// Ramping down, import ceilings, stop delay and floor holds,
	// minimum-power holds, stale-data holds and a cycling house load.
	"TestKettleSpikeNoPause":            pending(cuts),
	"TestRampDownIsImmediate":           pending(cuts),
	"TestStopDelayHoldsMinThenPauses":   pending(cuts),
	"TestStaleDataSolar":                pending(cuts),
	"TestStaleDataMinSolarNeverRampsUp": pending(cuts),
	"TestImportCeiling":                 pending(cuts),
	"TestGridBudget":                    pending(cuts),
	"TestMinSolarBelowMinimumHolds":     pending(cuts),
	"TestLoadAwarePVTellsLoadFromCloud": pending(cuts),
	"TestNightSolarAndMinSolar":         pending(cuts),
	"TestReviewBadChargerPower":         pending(cuts),
	"TestReviewBadSolarInput":           pending(cuts),
	"TestDownStepDeadband":              pending(cuts),
	"TestCyclingLoadRecognised":         pending(cuts),

	// Boosts and forced runs, stops, dwell, pause budgets, pause methods,
	// restarts, and a device limiting or rounding its draw.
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
