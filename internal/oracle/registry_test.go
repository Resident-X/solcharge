package oracle

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/parity"
)

// predecessorTests parses the copied test files and returns, for every
// predecessor test, whether it calls the decision step: directly or through
// any function or method of the test files that does. The analysis is by name
// and so over-approximates, which only ever counts a test as calling.
func predecessorTests(t *testing.T) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	refs := map[string]map[string]bool{} // function or method name -> names it references
	var tests []string
	for _, name := range predecessorFiles(t) {
		if !strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			n := fn.Name.Name
			if fn.Recv == nil && strings.HasPrefix(n, "Test") {
				tests = append(tests, n)
			}
			if refs[n] == nil {
				refs[n] = map[string]bool{}
			}
			ast.Inspect(fn.Body, func(x ast.Node) bool {
				if id, ok := x.(*ast.Ident); ok {
					refs[n][id.Name] = true
				}
				return true
			})
		}
	}
	calls := map[string]bool{"parityStep": true}
	for changed := true; changed; {
		changed = false
		for fn, names := range refs {
			if calls[fn] {
				continue
			}
			for n := range names {
				if calls[n] {
					calls[fn], changed = true, true
					break
				}
			}
		}
	}
	out := map[string]bool{}
	for _, n := range tests {
		out[n] = calls[n]
	}
	return out
}

// SOL-CORE-FOUNDATION.C3: every predecessor test has exactly one registry
// entry, and every entry names a predecessor test.
// SOL-CORE-LOST-LOADS-AND-FULL-PARITY.C4: an entry keyed "Test/subtest" names
// a subtest of a predecessor test, which has its own entry too.
func TestRegistryCoversEveryPredecessorTest(t *testing.T) {
	tests := predecessorTests(t)
	if len(tests) == 0 {
		t.Fatal("no predecessor tests found")
	}
	var missing, unknown []string
	for n := range tests {
		if _, ok := parity.Registry[n]; !ok {
			missing = append(missing, n)
		}
	}
	for n := range parity.Registry {
		top, _, _ := strings.Cut(n, "/")
		if _, ok := tests[top]; !ok {
			unknown = append(unknown, n)
		}
	}
	sort.Strings(missing)
	sort.Strings(unknown)
	for _, n := range missing {
		t.Errorf("predecessor test %s has no parity registry entry", n)
	}
	for _, n := range unknown {
		t.Errorf("parity registry entry %s names no predecessor test", n)
	}
}

// SOL-CORE-FOUNDATION.C3: each entry is in a valid state for the test it
// names: an exclusion cites a key DEC-PREDECESSOR-DIVERGENCES lists, a pending
// owner exists in the graph, a test that calls the decision step is compared,
// excluded or pending, and a test that never calls it is pending only on the
// task criterion that owns energy accounting, sessions or schedules, or else
// is not a command test.
// SOL-CORE-LOST-LOADS-AND-FULL-PARITY.C4: an entry keyed to a subtest is held
// to the same rules, as its test calls the decision step or not.
func TestRegistryEntriesAreValid(t *testing.T) {
	listed, err := parity.ListedDivergences()
	if err != nil {
		t.Fatal(err)
	}
	root, err := parity.RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	taskOwners := map[string]bool{"TSK-ENERGY-ACCOUNTING.C2": true, "TSK-MULTI-LOAD-CONTROL.C2": true}
	tests := predecessorTests(t)
	for key, e := range parity.Registry {
		name, _, _ := strings.Cut(key, "/")
		calls, ok := tests[name]
		if !ok {
			continue // reported by TestRegistryCoversEveryPredecessorTest
		}
		name = key
		switch e.Status {
		case parity.Compared:
			if !calls {
				t.Errorf("%s is compared but never calls the decision step", name)
			}
		case parity.Excluded:
			if !calls {
				t.Errorf("%s is excluded but never calls the decision step", name)
			}
			if len(e.Keys) == 0 {
				t.Errorf("%s is excluded citing no divergence key", name)
			}
			for _, k := range e.Keys {
				if !listed[k] {
					t.Errorf("%s is excluded citing %q, which DEC-PREDECESSOR-DIVERGENCES does not list", name, k)
				}
			}
		case parity.Pending:
			exists, err := parity.NodeExists(root, e.Owner)
			if err != nil {
				t.Fatal(err)
			}
			if !exists {
				t.Errorf("%s is pending on %q, which is not a node under specs/", name, e.Owner)
			}
			if !strings.HasPrefix(e.Owner, "SOL-") && !taskOwners[e.Owner] {
				t.Errorf("%s is pending on %q, which is neither a solution nor the task criterion owning energy accounting, sessions or schedules", name, e.Owner)
			}
			if !calls && !taskOwners[e.Owner] {
				t.Errorf("%s is pending on %s but never calls the decision step, so it can never be compared", name, e.Owner)
			}
		case parity.NotCommand:
			if calls {
				t.Errorf("%s is registered as not a command test, but it calls the decision step", name)
			}
		case parity.Attributed:
			// SOL-CORE-RECORDED-DAY-PARITY.C1: only the recorded-day replay is
			// judged tick by tick, through its own harness.
			t.Errorf("%s is judged tick by tick, which only the recorded-day replay is (parity.RecordedDays)", name)
		default:
			t.Errorf("%s has no valid registry state (%d)", name, e.Status)
		}
	}
}

// SOL-CORE-RAISE-AND-START.C5: no predecessor test is left pending on the
// raise-and-start solution: each is compared, excluded on listed
// divergences, or pending on the sibling that owns its behaviour. The
// forced-run and learned-limit tests it handed to the requests and device
// limits solution are compared or excluded there.
func TestNoTestPendingOnRaiseAndStart(t *testing.T) {
	for name, e := range parity.Registry {
		if e.Status == parity.Pending && e.Owner == "SOL-CORE-RAISE-AND-START" {
			t.Errorf("%s is still pending on SOL-CORE-RAISE-AND-START", name)
		}
	}
	for _, name := range []string{"TestCarLimitedFastStaysAtMax", "TestNoRampWithoutTransaction", "TestCarMaxHint"} {
		if e := parity.Registry[name]; e.Status != parity.Compared && e.Status != parity.Excluded {
			t.Errorf("%s: %+v, want it compared or excluded by the solution that owns its behaviour", name, e)
		}
	}
}

// SOL-CORE-CUTS-CAPS-HOLDS.C5: no predecessor test is left pending on the
// cuts, caps and holds solution: each of its tests of ramping down, import
// ceilings on automatic draw, stop delay and floor holds, minimum-power
// holds, stale-data holds and a cycling house load is compared or excluded
// on the listed divergences its differences rest on, the test of the
// predecessor's optional solar check in recognising a cycling load on
// "cycling-from-cuts-alone"; an import ceiling under a forced run is compared
// or excluded by the sibling that owns forced runs.
func TestNoTestPendingOnCutsCapsHolds(t *testing.T) {
	for name, e := range parity.Registry {
		if e.Status == parity.Pending && e.Owner == "SOL-CORE-CUTS-CAPS-HOLDS" {
			t.Errorf("%s is still pending on SOL-CORE-CUTS-CAPS-HOLDS", name)
		}
	}
	for _, name := range []string{
		"TestKettleSpikeNoPause", "TestReviewNoRampWithoutChargerMeter", "TestRampDownIsImmediate",
		"TestStopDelayHoldsMinThenPauses", "TestStaleDataSolar", "TestStaleDataMinSolarNeverRampsUp", "TestGridBudget",
		"TestMinSolarBelowMinimumHolds", "TestLoadAwarePVTellsLoadFromCloud", "TestNightSolarAndMinSolar",
		"TestReviewBadChargerPower", "TestReviewBadSolarInput", "TestDownStepDeadband", "TestCyclingLoadRecognised",
	} {
		if e := parity.Registry[name]; e.Status != parity.Compared && e.Status != parity.Excluded {
			t.Errorf("%s: %+v, want it compared or excluded on listed divergences", name, e)
		}
	}
	if e := parity.Registry["TestLoadAwarePVTellsLoadFromCloud"]; !slices.Contains(e.Keys, "cycling-from-cuts-alone") {
		t.Errorf("TestLoadAwarePVTellsLoadFromCloud: %+v, want it to rest on cycling-from-cuts-alone", e)
	}
	if e := parity.Registry["TestImportCeiling"]; e.Status != parity.Compared && e.Status != parity.Excluded {
		t.Errorf("TestImportCeiling: %+v, want it compared or excluded by the solution that owns forced runs", e)
	}
}

// SOL-CORE-REQUESTS-AND-DEVICE-LIMITS.C5: no predecessor test is left pending
// on the requests and device limits solution. Each of its tests of boosts and
// forced runs, import ceilings under a forced run, stops, minimum on and off
// dwell, pause budgets, pause methods, restarts and a device limiting or
// rounding its draw is compared, or excluded naming the listed divergences
// its differences rest on; the tests whose remaining differences come from a
// faulted, offline or unplugged charger are pending on the solution that owns
// lost and faulted loads.
func TestNoTestPendingOnRequestsAndDeviceLimits(t *testing.T) {
	for name, e := range parity.Registry {
		if e.Status == parity.Pending && e.Owner == "SOL-CORE-REQUESTS-AND-DEVICE-LIMITS" {
			t.Errorf("%s is still pending on SOL-CORE-REQUESTS-AND-DEVICE-LIMITS", name)
		}
	}
	rests := map[string][]string{
		"TestImportCeiling":                        {"forced-run-at-once", "import-limit-cuts-to-off"},
		"TestCarLimitedFastStaysAtMax":             {"forced-run-at-once", "underdraw-headroom-in-forced-run"},
		"TestNoRampWithoutTransaction":             {"unmeasured-load-floor-or-off", "forced-run-at-once"},
		"TestCarMaxHint":                           {"rise-on-proportional-evidence", "calibration-proposed-not-applied"},
		"TestRelayBudgetPerHour":                   {"rise-on-proportional-evidence", "tuning-holds-delay-no-stop"},
		"TestRelayBudgetPerDayAndUserStopsCounted": {"rise-on-proportional-evidence", "tuning-holds-delay-no-stop", "start-after-stop-waits-for-confirmation"},
		"TestCalibrateHoldsLimitCappedAtHardMax":   {"calibration-at-declared-resolution"},
		"TestAfterCalibrationRestartsAtFloor":      {"rise-on-proportional-evidence"},
		"TestRestartStartsAtFloorAndRamps":         {"rise-on-proportional-evidence", "forced-run-at-once"},
		"TestMinOnDwell":                           {"rise-on-proportional-evidence", "tuning-holds-delay-no-stop"},
		"TestMinOffDwellAndModeChangeBypass":       {"rise-on-proportional-evidence"},
		"TestStaleDataFast":                        {"guaranteed-draw-waits-for-site-data"},
		"TestEffectiveMax":                         {"rise-on-proportional-evidence", "forced-run-at-once"},
		"TestPrecedence":                           nil,
		"TestBoostExpiry":                          {"forced-run-at-once"},
		"TestBoostSurvivesRestartAndIgnoresTarget": {"forced-run-at-once"},
		"TestPauseMethodNone":                      {"rise-on-proportional-evidence"},
		"TestOffStopsEvenWithPauseMethodNone":      {"forced-run-at-once"},
		"TestRestartAdoptsChargingTransaction":     nil,
		"TestNightFastUsesFastCurrent":             {"guaranteed-draw-waits-for-site-data"},
		"TestNightBoost":                           {"guaranteed-draw-waits-for-site-data"},
		"TestProfileSoftCap":                       {"change-budget-dropped"},
	}
	for name, keys := range rests {
		e := parity.Registry[name]
		switch {
		case keys == nil && e.Status != parity.Compared:
			t.Errorf("%s: %+v, want it compared", name, e)
		case keys != nil && (e.Status != parity.Excluded || !slices.Equal(e.Keys, keys)):
			t.Errorf("%s: %+v, want it excluded on %q", name, e, keys)
		}
	}
	for _, name := range []string{"TestFault", "TestCalibrateOverruledBySafety"} {
		if e := parity.Registry[name]; e.Status != parity.Compared && e.Status != parity.Excluded {
			t.Errorf("%s: %+v, want it compared or excluded by the solution that owns faulted, offline and unplugged loads", name, e)
		}
	}
}

// SOL-CORE-LOST-LOADS-AND-FULL-PARITY.C4: the tests of lost, self-stopped and
// faulted loads and the remaining command tests are compared, or excluded
// naming the listed divergences their differences rest on; the subtest of a
// calibration overruled by a reached session target is pending on the task
// that owns energy accounting, and the rest of that test is compared here.
func TestLostLoadTestsComparedOrExcluded(t *testing.T) {
	rests := map[string][]string{
		"TestChargerOfflineAndReconnect":         {"rise-on-proportional-evidence"},
		"TestStepDoesNotAliasSamples":            {"rise-on-proportional-evidence"},
		"TestResumeWatchdogFiresOnce":            {"rise-on-proportional-evidence"},
		"TestFault":                              {"forced-run-at-once", "start-after-stop-waits-for-confirmation"},
		"TestReconnectRestartsAtFloor":           {"forced-run-at-once"},
		"TestCarIdle":                            {"forced-run-at-once", "underdraw-headroom-in-forced-run"},
		"TestWatchdogNotArmedOnFirstStart":       {"forced-run-at-once", "underdraw-headroom-in-forced-run"},
		"TestReviewChargingAtZeroDraw":           {"forced-run-at-once", "underdraw-headroom-in-forced-run"},
		"TestUnplugged":                          {"forced-run-at-once", "unavailable-load-off"},
		"TestCalibrateOverruledBySafety":         {"unavailable-load-off"},
		"TestCalibrateOverruledBySafety/offline": nil,
		"TestCalibrateOverruledBySafety/fault":   nil,
		"TestReviewResultFinite":                 nil,
		"TestChargerMeterIntervalUsed":           nil,
	}
	for name, keys := range rests {
		e := parity.Registry[name]
		switch {
		case keys == nil && e.Status != parity.Compared:
			t.Errorf("%s: %+v, want it compared", name, e)
		case keys != nil && (e.Status != parity.Excluded || !slices.Equal(e.Keys, keys)):
			t.Errorf("%s: %+v, want it excluded on %q", name, e, keys)
		}
	}
	if e := parity.Registry["TestCalibrateOverruledBySafety/target"]; e.Status != parity.Pending || e.Owner != "TSK-ENERGY-ACCOUNTING.C2" {
		t.Errorf("TestCalibrateOverruledBySafety/target: %+v, want pending on TSK-ENERGY-ACCOUNTING.C2", e)
	}
}

// SOL-CORE-LOST-LOADS-AND-FULL-PARITY.C4: no test remains pending on this
// solution: each it owned is compared, or excluded on listed divergences, or
// pending on the task criterion that owns energy accounting, sessions or
// schedules. A test whose floor rises under a held command, as the voltage
// changes, is compared (DEC-RUNNING-LOAD-NEVER-BELOW-FLOOR).
func TestNoTestPendingOnLostLoadsAndFullParity(t *testing.T) {
	for name, e := range parity.Registry {
		if e.Status == parity.Pending && e.Owner == "SOL-CORE-LOST-LOADS-AND-FULL-PARITY" {
			t.Errorf("%s is still pending on SOL-CORE-LOST-LOADS-AND-FULL-PARITY", name)
		}
	}
	if e := parity.Registry["TestVoltageFallback"]; e.Status != parity.Compared {
		t.Errorf("TestVoltageFallback: %+v, want it compared", e)
	}
}
