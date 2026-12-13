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
	// differ must be attributed by the harness's [Attribution] map to a listed
	// divergence, by the core's binding constraint, the direction of the
	// difference, the predecessor's hold reason, whether the predecessor's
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
	tuning     = "tuning-holds-delay-no-stop"
	atOnce     = "forced-run-at-once"
	changes    = "change-budget-dropped"
	forcedCap  = "underdraw-headroom-in-forced-run"
	calibStep  = "calibration-at-declared-resolution"
	afterStop  = "start-after-stop-waits-for-confirmation"
	unplugged  = "unavailable-load-off"
)

// Divergence keys of DEC-PREDECESSOR-DIVERGENCES that the attribution map
// cites.
const (
	highest       = "cut-counts-load-at-its-highest"
	persisted     = "persistence-over-measurements"
	afterResponse = "evidence-after-response-time"
	withinSpell   = "floor-hold-import-within-spell"
	usualExcess   = "cut-counts-usual-excess"
	runBreaks     = "surplus-run-breaks-at-change"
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

// Attribution assigns each way a tick of a recorded day can differ to the
// divergence of DEC-PREDECESSOR-DIVERGENCES it rests on. Every divergence it
// cites must be listed, as for exclusions. Each entry names one mechanism;
// the hold reasons are the predecessor's own (its Hold values), spans is
// whether the predecessor's run of surplus evidence starts before its own
// latest change, and Measured is the three-state [MeasuredRun], RunAny where
// the mechanism does not depend on it, declared in the entry itself. No entry
// whose hold means the predecessor did not rise names a state. The replay
// judges every differing tick against these entries; it does not check an
// entry against the ticks it attributes beyond that.
var Attribution = map[Difference]string{
	// The core counts the load at the most it can have drawn when the site
	// measurement was taken, so a measurement taken while the predecessor's
	// last cut took effect is not cut again for import that cut already
	// meets, and the load counts at the higher of its readings around the
	// measurement. The predecessor paired it with the load's latest, already
	// reduced, reading and cut below the export margin, to its floor where
	// that is below it; where its evidence spans its change, the cut is the
	// same.
	{Binding: core.BindingImportCut, Direction: Above, Hold: "cut", Measured: RunAny}:                      highest,
	{Binding: core.BindingUnconfirmed, Direction: Above, Hold: "cut", Measured: RunAny}:                    highest,
	{Binding: core.BindingUnconfirmed, Direction: Above, Hold: "cut", SpansChange: true, Measured: RunAny}: highest,
	{Binding: core.BindingUnconfirmed, Direction: Above, Hold: "floor_dip", Measured: RunAny}:              highest,

	// A load reading taken before the response time of the predecessor's
	// last cut had passed counts, for a later site measurement, at the
	// commands then in force at the decision's voltage; the reading was taken
	// at a higher voltage, so the core cuts a step deeper, to the export
	// margin, where the predecessor counted the reading and left import just
	// above it. Re-anchored to the predecessor's command, the core cuts again
	// on the same site measurement while the predecessor waits to confirm.
	{Binding: core.BindingImportCut, Direction: Below, Hold: "cut", Measured: RunAny}:                        usualExcess,
	{Binding: core.BindingImportCut, Direction: Below, Hold: "confirm", Measured: RunAny}:                    usualExcess,
	{Binding: core.BindingImportCut, Direction: Below, Hold: "confirm", SpansChange: true, Measured: RunAny}: usualExcess,

	// The predecessor's own cycling-load rule held it below the level before
	// a drop the core recognised no cycle in, or below the core's own hold
	// through a cycle; and where the core recognised a cycle from its cuts,
	// it held through it while the predecessor rose.
	{Binding: core.BindingNoSustainedSurplus, Direction: Above, Hold: "cycle_load", Measured: RunAny}:         cycling,
	{Binding: core.BindingHysteresis, Direction: Above, Hold: "cycle_load", Measured: RunAny}:                 cycling,
	{Binding: core.BindingLatest, Direction: Above, Hold: "cycle_load", Measured: RunAny}:                     cycling,
	{Binding: core.BindingCycling, Direction: Above, Hold: "cycle_load", Measured: RunAny}:                    cycling,
	{Binding: core.BindingCycling, Direction: Below, Hold: "evidence", Measured: RunAny}:                      cycling,
	{Binding: core.BindingCycling, Direction: Below, Hold: "evidence", SpansChange: true, Measured: RunAny}:   cycling,
	{Binding: core.BindingCycling, Direction: Below, Hold: "hysteresis", Measured: RunAny}:                    cycling,
	{Binding: core.BindingCycling, Direction: Below, Hold: "hysteresis", SpansChange: true, Measured: RunAny}: cycling,
	{Binding: core.BindingCycling, Direction: Below, Hold: "gap", Measured: RunAny}:                           cycling,
	{Binding: core.BindingCycling, Direction: Below, Hold: "gap", SpansChange: true, Measured: RunAny}:        cycling,

	// After a change, the core counts the site measurements taken once the
	// load's response time has passed; the predecessor set them aside until a
	// load reading after its settle allowance had arrived, holding for
	// confirmation or for evidence it had not yet counted, so the core rose
	// sooner (where it also held below a cycle it recognised, by that hold).
	{Binding: core.BindingNoSustainedSurplus, Direction: Above, Hold: "evidence", Measured: RunAny}:                   afterResponse,
	{Binding: core.BindingNoSustainedSurplus, Direction: Above, Hold: "confirm", SpansChange: true, Measured: RunAny}: afterResponse,
	{Binding: core.BindingHysteresis, Direction: Above, Hold: "evidence", Measured: RunAny}:                           afterResponse,
	{Binding: core.BindingHysteresis, Direction: Above, Hold: "confirm", SpansChange: true, Measured: RunAny}:         afterResponse,
	{Binding: core.BindingLatest, Direction: Above, Hold: "evidence", Measured: RunAny}:                               afterResponse,
	{Binding: core.BindingLatest, Direction: Above, Hold: "evidence", SpansChange: true, Measured: RunAny}:            afterResponse,
	{Binding: core.BindingCycling, Direction: Above, Hold: "evidence", Measured: RunAny}:                              afterResponse,

	// The predecessor rose on a run of surplus evidence that starts before
	// its own latest change, bridging the site measurements it set aside
	// while that change took effect; the core's run ends at a measurement
	// taken mid-change, so it rose later, on surplus measured since.
	{Binding: core.BindingNoSustainedSurplus, Direction: Below, Hold: "evidence", SpansChange: true, Measured: RunMetNeed}:   runBreaks,
	{Binding: core.BindingNoSustainedSurplus, Direction: Below, Hold: "gap", SpansChange: true, Measured: RunMetNeed}:        runBreaks,
	{Binding: core.BindingNoSustainedSurplus, Direction: Below, Hold: "hysteresis", SpansChange: true, Measured: RunMetNeed}: runBreaks,

	// A start rests on surplus persisted from the first to the latest site
	// measurement showing it; the predecessor counted from the decision that
	// first saw it to the current one, so it started a measurement interval
	// earlier, or, held by its start delay, later.
	{Binding: core.BindingNoSustainedSurplus, Direction: Below, Hold: "start", Measured: RunAny}: persisted,
	{Binding: core.BindingHysteresis, Direction: Above, Hold: "start_delay", Measured: RunAny}:   persisted,
	// Where its measured run was short of its need, it rose only by counting
	// time on to the decision, so the core's run of measured surplus rose later.
	{Binding: core.BindingNoSustainedSurplus, Direction: Below, Hold: "evidence", Measured: RunFellShort}:   persisted,
	{Binding: core.BindingNoSustainedSurplus, Direction: Below, Hold: "gap", Measured: RunFellShort}:        persisted,
	{Binding: core.BindingNoSustainedSurplus, Direction: Below, Hold: "hysteresis", Measured: RunFellShort}: persisted,

	// The floor hold counts the import of its spell only; the predecessor
	// also counted the decision interval before it and stopped a decision
	// earlier.
	{Binding: core.BindingNoSustainedSurplus, Direction: Above, Hold: "below_floor", Measured: RunAny}: withinSpell,

	// A site measurement is used for a start or rise only once the load has
	// been measured after it, the load counted at the lower of its
	// measurements either side, where the predecessor paired the latest of
	// each: the core waits for the load's reading, or rises a step less at the
	// edge of the hysteresis.
	{Binding: core.BindingAwaitingLoadReading, Direction: Below, Hold: "start", Measured: RunAny}:         paired,
	{Binding: core.BindingHysteresis, Direction: Below, Hold: "gap", Measured: RunAny}:                    paired,
	{Binding: core.BindingNoSustainedSurplus, Direction: Below, Hold: "evidence", Measured: RunMetNeed}:   paired,
	{Binding: core.BindingNoSustainedSurplus, Direction: Below, Hold: "gap", Measured: RunMetNeed}:        paired,
	{Binding: core.BindingNoSustainedSurplus, Direction: Below, Hold: "hysteresis", Measured: RunMetNeed}: paired,
}

// RecordedDayTest is the recorded-day replay, the one test judged tick by
// tick; its harness is [RecordedDays].
const RecordedDayTest = "TestRecordedDayParity"

// RecordedDays is the harness the recorded-day replay uses: its registry holds
// the replay alone, judged tick by tick through [Attribution], and the core is
// re-anchored at every tick to the command the load follows (see
// [Harness.Follow]).
var RecordedDays = &Harness{
	Registry:    map[string]Entry{RecordedDayTest: {Status: Attributed}},
	Listed:      ListedDivergences,
	Attribution: Attribution,
	Follow:      true,
}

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
	// a reached session target is energy accounting's.
	"TestCalibrateOverruledBySafety":         excluded(unplugged),
	"TestCalibrateOverruledBySafety/offline": compared,
	"TestCalibrateOverruledBySafety/fault":   compared,
	"TestCalibrateOverruledBySafety/target":  pending(OwnerEnergy),
	// Non-numeric inputs, and a meter interval the charger accepted, give the
	// same commands.
	"TestReviewResultFinite":       compared,
	"TestChargerMeterIntervalUsed": compared,
	// Two ticks at the same instant with the voltage changing from 230 V to
	// 245 V: the floor rises under the core's held command, which is lifted
	// to it (DEC-RUNNING-LOAD-NEVER-BELOW-FLOOR), so it holds 6 A as the
	// predecessor does.
	"TestVoltageFallback": compared,

	// Energy accounting and sessions.
	"TestLedgerNightNoGridData":               pending(OwnerEnergy),
	"TestLedgerCauses":                        pending(OwnerEnergy),
	"TestLedgerDayRollover":                   pending(OwnerEnergy),
	"TestLedgerFastSwitchAndTinyEvents":       pending(OwnerEnergy),
	"TestSessionTarget":                       pending(OwnerEnergy),
	"TestTargetReachedSurvivesTransactionEnd": pending(OwnerEnergy),
	"TestNightSessionTarget":                  pending(OwnerEnergy),
	"TestSolarShare":                          pending(OwnerEnergy),
	"TestSessionAccounting":                   pending(OwnerEnergy),
	"TestSessionSurvivesCentralSystemRestart": pending(OwnerEnergy),

	// Schedules.
	"TestNightScheduleRuleWithTarget":     pending(OwnerSchedule),
	"TestDailyRuleTargetResetsEachWindow": pending(OwnerSchedule),
	"TestActiveRule":                      pending(OwnerSchedule),
	"TestActiveRuleFirstMatchWins":        pending(OwnerSchedule),
	"TestActiveRuleDST":                   pending(OwnerSchedule),
	"TestValidateRules":                   pending(OwnerSchedule),

	// Tests that never call the decision step.
	"TestExpectedCarPowerAfterChange": notCommand,
	"TestMeterScaleParam":             notCommand,
	"TestApplyAllowanceParam":         notCommand,
	"TestEVPowerEstimate":             notCommand,
	"TestSanitize":                    notCommand,
	"TestRelayLogPrune":               notCommand,
}
