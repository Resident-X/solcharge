package main

import (
	"io"
	"slices"
	"strings"
	"sync"
	"time"
)

// splitPackage is the package, relative to the module, that the full run runs
// in parts, each under the hard time limit of its own.
const splitPackage = "cmd/solcharge"

// splitTests are the tests of splitPackage that run as parts of their own, by
// the part's name. This one list builds both what each such part runs and what
// the part taking the rest skips, so every test of the package, one added or
// renamed included, runs in exactly one part (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY).
var splitTests = []struct {
	part  string
	tests []string
}{
	{"release-walk", []string{"TestReleaseWalkJourneysOnTheReleasedProgram"}},
	{"accounting-day", []string{"TestAccountedFullLocalDay"}},
	// The longest simulated days, so the part taking the rest keeps room under
	// the limit on a slow hosted runner.
	{"long-days", []string{
		"TestUnattendedFullDay",
		"TestACapThatMakesADeadlineUnreachableRaisesTheWillMissAlertBeforeTheDeadline",
		"TestLostLinkUnderAGuaranteeHeldThroughoutIsIntendedUpToIt",
		"TestAPlayWithNoOffSiteNetworkRecordsTheSameAsOneWithIt",
		"TestAPolicyChangeIsHeldToTheEndOfEveryKindOfProtection",
		"TestUnattendedDayRunsOnTheReleaseRigFromTheFileAlone",
		"TestACapThatLeavesADeadlineShortIsNamedInTheMissedRecord",
	}},
	// The preview and hold walks, a large share of what is left.
	{"previews", []string{
		"TestAForcedRunDrawsTheHighestStepThatFitsUnderEachLimit",
		"TestAForcedRunIsOffOnlyWhenItsFloorDoesNotFit",
		"TestAForcedRunSaysWhatLimitsItAndFollowsTheRoomBack",
		"TestAForcedRunIsNotRaisedOnStaleData",
		"TestAForcedRunHeldByTheLoadsOwnMaximumNamesWhatSetsIt",
		"TestAScheduledForcedRunAboveTheLoadsMaximumNamesWhatSetsIt",
		"TestAForcedRunNamesTheLimitThatGivesTheLowestLevel",
		"TestTodaysPlanSaysALimitedScheduledForcedRunAsTheReasonDoes",
		"TestAForcedRunPreviewStatesWhatTheLoadThenDraws",
		"TestARunningLoadWithNoRoomForItsFloorIsPreviewedAsNotRunning",
		"TestAForcedRunPreviewNamesThePeakImportCap",
		"TestAForcedRunPreviewNamesTheLoadsOwnMaximumAndPromisesNoRise",
		"TestAForcedRunPreviewForEnergyAloneAndForTheSameRun",
		"TestAWithdrawalPreviewSaysWhatHoldsTheForcedRunThatRemains",
		"TestAnOnOffLoadsForcedRunPreviewStatesWhatItThenDraws",
		"TestEachWithdrawalIsPreviewedInTheWordsTheLoadThenBearsOut",
		"TestAForcedRunPreviewSaysAStaleSiteMeasurementHoldsTheLoad",
		"TestAWithdrawalPreviewSaysAHeldScheduledRunDoesNotRun",
		"TestAForcedRunPreviewSaysAnUnconfirmedFailSafeHoldsTheLoad",
		"TestAForcedRunPreviewSaysALostLoadsRunDoesNotGoAhead",
		"TestPreviewsSayAMinimumOffTimeHoldsTheStart",
		"TestPreviewsSayAMinimumOnTimeDelaysTheStop",
		"TestPreviewsSayASatisfiedLoadDoesNotRun",
		"TestPreviewsSayASelfStoppedLoadAwaitsItsRestart",
		"TestTargetAndPolicyPreviewsSayWhatHoldsTheCharger",
		"TestATargetPreviewSaysAnUnconfirmedFailSafeHoldsTheLoad",
		"TestPreviewsSayAnUncommissionedLoadIsNotStarted",
		"TestPreviewsSayAHouseholdStopHoldsTheLoad",
		"TestPreviewsOfNoRoomKeepAProtectionTime",
		"TestPreviewsGiveTheLaterOfARestartAndAProtectionTime",
		"TestAPolicyPreviewIsJudgedWithItsOwnImportCap",
		"TestPreviewsSayASpentLoadIsNotRestarted",
		"TestPreviewsNeverSayAnOffLoadIsRaisedToItsFloor",
		"TestPreviewsAtTheLossBound",
		"TestPreviewsDuringACommissioningCheck",
		"TestPreviewsPromiseNoStartThatALastingHoldWouldStop",
		"TestARoundingChargerIsCommandedInWholeAmps",
		"TestAnyDisagreementLeadsToWholeAmps",
		"TestNothingElseCoarsensACharger",
		"TestAPassedCommissioningCheckClearsTheObservedStep",
		"TestTheConfiguredStepUnderAndFromAnAmp",
		"TestAFractionalFloorRisesToTheNextWholeAmp",
		"TestAnUnansweredCommandIsNotObserved",
	}},
}

// The shares of the full run: each platform runs each on a runner of its own,
// so the program package's parts do not contend with the other packages for one
// runner's processors. daily.yml runs a job for each share named here; no share
// is the whole run, as run by hand. This list and splitTests say what runs
// where (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY).
const (
	// sharePackages is every package but splitPackage, and the compile checks
	// and static-analysis gate.
	sharePackages = "packages"
	// shareProgram is splitPackage's parts.
	shareProgram = "program"
)

var shares = []string{sharePackages, shareProgram}

// inShare are the runs of one share, all of them for no share.
func inShare(runs []testRun, share string) []testRun {
	if share == "" {
		return runs
	}
	return slices.DeleteFunc(slices.Clone(runs), func(r testRun) bool { return (r.label != "") != (share == shareProgram) })
}

// restPart is the name of the part that runs splitPackage's other tests.
const restPart = "rest"

// testRun is one go test invocation of the full run.
type testRun struct {
	label string // the part's, empty for a run that is no part
	args  []string
}

// fullRuns are the full run's test invocations over the module's packages:
// splitPackage's parts and one run of every other package, or, in a module
// without that package, the one run of everything.
func fullRuns(module string, packages []string, limit time.Duration) []testRun {
	all := fullTestArgs(limit)
	split := module + "/" + splitPackage
	if !slices.Contains(packages, split) {
		return []testRun{{args: all}}
	}
	flags := all[:len(all)-1] // without the packages
	with := func(args ...string) []string { return append(slices.Clone(flags), args...) }
	var runs []testRun
	if others := slices.DeleteFunc(slices.Clone(packages), func(p string) bool { return p == split }); len(others) > 0 {
		runs = append(runs, testRun{args: with(others...)})
	}
	part := func(name, flag string, tests ...string) testRun {
		return testRun{
			label: "[" + name + "]",
			args:  with(flag, "^("+strings.Join(tests, "|")+")$", split),
		}
	}
	var own []string
	for _, s := range splitTests {
		runs = append(runs, part(s.part, "-run", s.tests...))
		own = append(own, s.tests...)
	}
	return append(runs, part(restPart, "-skip", own...))
}

// lockedWriter lets runs side by side write one log.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// fullTests runs the full run's invocations side by side and gives their
// results together, with the failures of any run that could not be read. One
// run failing does not stop another; the context stops them all.
func fullTests(w io.Writer, b limited, module string, limit time.Duration, share string) (Results, []string) {
	var res Results
	listed, err := b.output("go", "list", "./...")
	if err != nil {
		sayln(w, err)
		return res, []string{stoppedFailure("go list ./...", err)}
	}
	runs := inShare(fullRuns(module, strings.Fields(listed), limit), share)
	for _, r := range runs {
		sayf(w, "== go %s\n", strings.Join(r.args, " "))
	}
	log := &lockedWriter{w: w}
	results, errs := make([]Results, len(runs)), make([]error, len(runs))
	var wg sync.WaitGroup
	for i, r := range runs {
		wg.Go(func() { results[i], errs[i] = runTests(b.ctx, log, module, r) })
	}
	wg.Wait()
	if b.ctx.Err() != nil {
		return res, []string{stoppedFailure("go test", &stoppedError{label: "go test", interrupted: true})}
	}
	var broken []string
	for i, r := range runs {
		res.add(results[i])
		if errs[i] != nil {
			sayln(w, errs[i])
			broken = append(broken, runFailure(r.label))
			continue
		}
		ranCount(w, r.label, results[i])
	}
	return res, broken
}

// runFailure names a go test run that failed outside any result, with its
// part where it is one.
func runFailure(label string) string {
	if label == "" {
		return "(go test failed)"
	}
	return splitPackage + label + " (go test failed)"
}
