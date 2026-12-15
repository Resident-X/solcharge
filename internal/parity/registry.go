package parity

import (
	"fmt"
	"sort"
	"strings"

	"github.com/Resident-X/solcharge/internal/core"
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
	// Attributed: the test is judged tick by tick: every tick whose commands
	// differ must be attributed by the harness's [Harness.Attribution] map to
	// a listed divergence, by the core's binding constraint, the direction of
	// the difference, the predecessor's hold reason, whether the predecessor's
	// run of surplus evidence spans its own latest change and whether its
	// measured run met its evidence need; a differing tick the map does not
	// attribute fails the test.
	Attributed
)

// Entry is one predecessor test's registry entry.
type Entry struct {
	Status Status
	// Keys are the divergence keys an Excluded test rests on: one for each
	// listed divergence its differences follow from.
	Keys  []string
	Owner string // the owning node id, for Pending
	// Accounts marks a test of energy accounting or sessions whose totals are
	// compared with the core's whatever its status for the commands: the
	// energy, the part from solar and the load-caused import, which must
	// agree. AccountKeys are the listed divergences a test's totals rest on
	// where they differ: the differences are then reported without failing.
	Accounts    bool
	AccountKeys []string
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
	case Attributed:
		return "judged tick by tick through the attribution map"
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
	limitOff   = "import-limit-cuts-to-off"
	calibrated = "calibration-proposed-not-applied"
	// forcedIgnoresTarget: a forced run, a calibration run included, goes on
	// after the session's target is reached.
	forcedIgnoresTarget = "forced-run-ignores-target"
	tuning              = "tuning-holds-delay-no-stop"
	atOnce              = "forced-run-at-once"
	changes             = "change-budget-dropped"
	forcedCap           = "underdraw-headroom-in-forced-run"
	calibStep           = "calibration-at-declared-resolution"
	afterStop           = "start-after-stop-waits-for-confirmation"
	unplugged           = "unavailable-load-off"

	offRule = "schedule-off-rule-dropped"

	deviceMeter = "energy-from-device-meter"
)

// The task criteria that own the predecessor tests of energy accounting,
// sessions and schedules: the only owners of a pending test that are not
// solutions. Every reader names them through these.
const (
	OwnerEnergy   = "TSK-ENERGY-ACCOUNTING.C2"
	OwnerSchedule = "TSK-MULTI-LOAD-CONTROL.C2"
)

// TaskOwner reports whether id is one of the task criteria that own the
// predecessor tests of energy accounting, sessions and schedules.
func TaskOwner(id string) bool { return id == OwnerEnergy || id == OwnerSchedule }

// PendingOnDelivered lists, sorted by test, each registry entry still pending
// on an owner that delivered resolves to a delivered solution (the solution
// itself or one of its criteria), naming the predecessor test, the owner as
// written and, when it differs, the delivered solution. An entry pending on a
// task criterion is not judged.
func PendingOnDelivered(reg map[string]Entry, delivered func(owner string) (solution string, delivered bool)) []string {
	var out []string
	for name, e := range reg {
		if e.Status != Pending || TaskOwner(e.Owner) {
			continue
		}
		sol, done := delivered(e.Owner)
		if !done {
			continue
		}
		owner := e.Owner + ","
		if sol != e.Owner {
			owner = fmt.Sprintf("%s, a criterion of %s,", e.Owner, sol)
		}
		out = append(out, fmt.Sprintf("parity registry entry %s is still pending on %s which the graph records as delivered "+
			"(every active criterion has active, passing evidence): compare it, exclude it on the listed divergences "+
			"its differences rest on, or make it pending on the solution or task criterion that now owns it", name, owner))
	}
	sort.Strings(out)
	return out
}

func pending(owner string) Entry { return Entry{Status: Pending, Owner: owner} }

func excluded(keys ...string) Entry { return Entry{Status: Excluded, Keys: keys} }

var compared = Entry{Status: Compared}

// accounted is the entry with its energy accounting compared too.
func (e Entry) accounted() Entry { e.Accounts = true; return e }

// accountedExcluding is the entry with its accounting compared except where
// the totals rest on the listed divergences keys name.
func (e Entry) accountedExcluding(keys ...string) Entry {
	e.Accounts, e.AccountKeys = true, keys
	return e
}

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

// Direction is the sign of the core's current minus the predecessor's at a
// differing tick, not charging counting as zero current.
type Direction int

const (
	Below Direction = -1 // the core's command is below the predecessor's
	Above Direction = 1  // the core's command is above the predecessor's
)

func (d Direction) String() string {
	switch d {
	case Below:
		return "below"
	case Above:
		return "above"
	}
	return "level"
}

// Difference is how a tick's commands differ, as the attribution map keys
// it: the core's binding constraint, the direction of the difference, the
// reason the predecessor gives for its own command (its hold reason),
// whether the predecessor's run of surplus evidence spans its own latest
// change and whether its measured run met its evidence need (or it did not
// rise), so each key names one mechanism.
type Difference struct {
	Binding     core.Binding
	Direction   Direction
	Hold        string
	SpansChange bool
	Measured    MeasuredRun
}

// MeasuredRun is the fifth part of a [Difference]: where the predecessor's own
// measured run of surplus stood at the tick, in three states.
type MeasuredRun int

const (
	// RunAny, written in an attribution entry only, declares the part a
	// don't-care: the entry's mechanism does not depend on it. It matches
	// every state; a tick never has it.
	RunAny MeasuredRun = iota
	// RunDidNotRise: the predecessor did not rise at this decision.
	RunDidNotRise
	// RunFellShort: the predecessor rose, and its measured run alone fell
	// short of its evidence need, so it counted time on to the decision.
	RunFellShort
	// RunMetNeed: the predecessor rose, and its measured run alone met its
	// evidence need.
	RunMetNeed
)

// RecordedDayTest is the recorded-day replay, the one test judged tick by
// tick, through the harness and attribution map the predecessor package
// builds for it: the map's hold reasons are the predecessor's own hold values.
const RecordedDayTest = "TestRecordedDayParity"

// Registry holds one entry for every predecessor engine test. A command test
// is compared, excluded on the listed divergences its differences follow
// from, or pending on the solution whose criterion will compare it. An entry
// keyed "Test/subtest" governs that one subtest; the test's own entry governs
// its other subtests.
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
	// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY).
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
	// An import ceiling under a forced run: the forced run starts at once at
	// the headroom under the ceiling where the predecessor crept up to it; the
	// reduction after 30 s above it is the same; with the house alone above it
	// the core reduces the load to off where the predecessor held its floor.
	"TestImportCeiling": excluded(atOnce, limitOff),

	// Boosts and forced runs, stops, dwell, pause budgets, pause methods,
	// restarts, and a device limiting or rounding its draw. The predecessor's
	// fast mode, boosts included, is a forced run at its effective maximum, its
	// off mode a stop request and a calibration a forced run at the calibration
	// current; its minimum off dwell is the core's minimum off hold, and its
	// minimum on dwell and pause and change budgets are tuning the core does
	// not keep (see CoreInputs and CoreConfig).
	//
	// A forced run goes to its set power in one change where the predecessor
	// crept up from the floor; the stops, expiries and lowered rates give the
	// same commands on the same ticks.
	"TestBoostExpiry":                          excluded(atOnce),
	"TestBoostSurvivesRestartAndIgnoresTarget": excluded(atOnce),
	"TestOffStopsEvenWithPauseMethodNone":      excluded(atOnce),
	// Forced runs at once as above; the solar and minimum-power cases rise on
	// the evidence and, fed the predecessor's draw once the commands differ,
	// hold as unconfirmed while it is above their command (see the rise
	// exclusions above).
	"TestEffectiveMax":                 excluded(rise, atOnce),
	"TestRestartStartsAtFloorAndRamps": excluded(rise, atOnce),
	// The vehicle draws 16 A: the core offers it its draw plus the headroom,
	// 18 A, where the predecessor kept its fast mode at 32 A.
	"TestCarLimitedFastStaysAtMax": excluded(atOnce, forcedCap),
	// No meter readings until the transaction starts, so the core does not
	// start the load where the predecessor held its floor; then a forced run
	// at once.
	"TestNoRampWithoutTransaction": excluded(unmeasured, atOnce),
	// No grid data at all: a forced run is not started.
	"TestStaleDataFast":            excluded(waitsSite),
	"TestNightFastUsesFastCurrent": excluded(waitsSite),
	"TestNightBoost":               excluded(waitsSite),
	// The core starts at the level the evidence supports and, fed the
	// predecessor's draw while it creeps up, holds as unconfirmed; the
	// minimum off hold and the mode change that bypasses it give the same
	// commands.
	"TestMinOffDwellAndModeChangeBypass":  excluded(rise),
	"TestPauseMethodNone":                 excluded(rise),
	"TestAfterCalibrationRestartsAtFloor": excluded(rise),
	// As above, and the predecessor's calibrated car maximum, a calibration
	// result the core does not apply, stops its creep at the hint.
	"TestCarMaxHint": excluded(rise, calibrated),
	// As above, and the load is stopped at the floor hold's bound where the
	// predecessor's minimum on dwell, or its spent pause budget, held it at its
	// floor.
	"TestMinOnDwell":         excluded(rise, tuning),
	"TestRelayBudgetPerHour": excluded(rise, tuning),
	// As above, and after the one-tick stop request the core waits for the
	// load to be seen following the stop, and for surplus sustained since,
	// before it starts again, where the predecessor started at once.
	"TestRelayBudgetPerDayAndUserStopsCounted": excluded(rise, tuning, afterStop),
	// A sub-amp calibration current is commanded in whole steps.
	"TestCalibrateHoldsLimitCappedAtHardMax": excluded(calibStep),
	// The predecessor holds a half-amp rise back once its own count of current
	// changes is spent; the core keeps no such budget.
	"TestProfileSoftCap": excluded(changes),
	// The same commands throughout: off is a stop request, a schedule rule a
	// minimum power and a boost a forced run; a charging transaction found at a
	// restart is taken over at its floor and stopped at the floor hold's bound.
	"TestPrecedence":                       compared,
	"TestRestartAdoptsChargingTransaction": compared,

	// Lost and self-stopped loads, faulted loads, and the remaining command
	// tests the whole-core comparison covers.
	//
	// The charger goes offline: the core finds it lost on the first offline
	// tick and sends nothing, as the predecessor; on reconnecting it resumes at
	// its floor. Before that, the core rises on proportional evidence.
	"TestChargerOfflineAndReconnect": excluded(rise),
	"TestStepDoesNotAliasSamples":    excluded(rise),
	"TestResumeWatchdogFiresOnce":    excluded(rise),
	// A fault stops the load on the same tick; once it clears, the core waits
	// for the load to be seen following the stop before it starts again, at
	// its floor. Before it, a forced run at once.
	"TestFault": excluded(atOnce, afterStop),
	// A reconnect never seen as offline: the fail-safe is confirmed again, so
	// the core holds the forced run at its floor on that tick, as the
	// predecessor restarted from it. Before it, a forced run at once.
	"TestReconnectRestartsAtFloor": excluded(atOnce),
	// A forced run at once, then offered its draw plus the headroom, where the
	// predecessor crept up to its maximum. The core resumes the car that does
	// not draw, which changes no power command.
	"TestCarIdle":                      excluded(atOnce, forcedCap),
	"TestWatchdogNotArmedOnFirstStart": excluded(atOnce, forcedCap),
	"TestReviewChargingAtZeroDraw":     excluded(atOnce, forcedCap),
	// No car plugged in: the core keeps the charger off, where the predecessor
	// preset it to its floor in a minimum-power or forced mode.
	"TestUnplugged": excluded(atOnce, unplugged),
	// A calibration overruled: by an unplugged vehicle, off where the
	// predecessor preset the floor; offline and faulted give the same commands;
	// a reached session target does not end a forced or calibration run in
	// the core, where it ended the predecessor's.
	"TestCalibrateOverruledBySafety":         excluded(unplugged),
	"TestCalibrateOverruledBySafety/offline": compared,
	"TestCalibrateOverruledBySafety/fault":   compared,
	"TestCalibrateOverruledBySafety/target":  excluded(calibrated, forcedIgnoresTarget),
	// Non-numeric inputs, and a meter interval the charger accepted, give the
	// same commands.
	"TestReviewResultFinite":       compared,
	"TestChargerMeterIntervalUsed": compared,
	// Two ticks at the same instant with the voltage changing from 230 V to
	// 245 V: the floor rises under the core's held command, which is lifted
	// to it (DEC-RUNNING-LOAD-NEVER-BELOW-FLOOR), so it holds 6 A as the
	// predecessor does.
	"TestVoltageFallback": compared,

	// Energy accounting and sessions: the energy, solar and load-caused
	// import totals of each are compared whatever the test's commands. The
	// ledger tests run the predecessor's fast mode, which the core starts at
	// once and not without site data, and its solar creep, so their commands
	// are excluded on the listed divergences those follow from; the session
	// tests that feed the predecessor register readings that jump between
	// transactions rest on the energy being accounted from the device meter.
	// The tests of a session's target outcome run the predecessor's fast mode,
	// which it ramps to and the core starts at once. The harness compares
	// none of their commands; what the target does is guarded by the core's own
	// tests (a charge ends at the first decision the energy covers the target,
	// a night guaranteed draw ends at it, a forced run goes on past it, and a
	// brief absence keeps it reached), since the night session has no site
	// data, which a guaranteed draw waits for, and is replayed nowhere.
	"TestLedgerNightNoGridData":               excluded(waitsSite).accounted(),
	"TestLedgerCauses":                        excluded(rise).accounted(),
	"TestLedgerDayRollover":                   excluded(atOnce).accounted(),
	"TestLedgerFastSwitchAndTinyEvents":       excluded(atOnce, rise).accounted(),
	"TestSessionTarget":                       excluded(atOnce),
	"TestTargetReachedSurvivesTransactionEnd": excluded(atOnce),
	"TestNightSessionTarget":                  excluded(atOnce, waitsSite),
	"TestSolarShare":                          compared.accounted(),
	"TestSessionAccounting":                   compared.accountedExcluding(deviceMeter),
	"TestSessionSurvivesCentralSystemRestart": compared.accountedExcluding(deviceMeter),

	// Schedules. The demand model reads each rule of the predecessor's schedule
	// as a demand or scheduled forced run, ranked by its place, the first the
	// highest, and its windows and validation are compared; an off rule has no
	// counterpart.
	// The night site gives no grid reading, so the core, which starts a
	// guaranteed draw only on site data, waits where the predecessor's fast
	// rule charges at once.
	"TestNightScheduleRuleWithTarget":     excluded(waitsSite),
	"TestDailyRuleTargetResetsEachWindow": excluded(waitsSite),
	"TestActiveRule":                      compared,
	"TestActiveRuleFirstMatchWins":        excluded(offRule),
	"TestActiveRuleDST":                   compared,
	"TestValidateRules":                   excluded(budget),

	// Tests that never call the decision step.
	"TestExpectedCarPowerAfterChange": notCommand,
	"TestMeterScaleParam":             notCommand,
	"TestApplyAllowanceParam":         notCommand,
	"TestEVPowerEstimate":             notCommand,
	"TestSanitize":                    notCommand,
	"TestRelayLogPrune":               notCommand,
}
