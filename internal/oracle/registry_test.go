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
		if _, ok := tests[n]; !ok {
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
	for name, calls := range predecessorTests(t) {
		e, ok := parity.Registry[name]
		if !ok {
			continue // reported by TestRegistryCoversEveryPredecessorTest
		}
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
		default:
			t.Errorf("%s has no valid registry state (%d)", name, e.Status)
		}
	}
}

// SOL-CORE-RAISE-AND-START.C5: no predecessor test is left pending on the
// raise-and-start solution: each is compared, excluded on listed
// divergences, or pending on the sibling that owns its behaviour.
func TestNoTestPendingOnRaiseAndStart(t *testing.T) {
	for name, e := range parity.Registry {
		if e.Status == parity.Pending && e.Owner == "SOL-CORE-RAISE-AND-START" {
			t.Errorf("%s is still pending on SOL-CORE-RAISE-AND-START", name)
		}
	}
	for name, owner := range map[string]string{
		"TestCarLimitedFastStaysAtMax": "SOL-CORE-REQUESTS-AND-DEVICE-LIMITS",
		"TestNoRampWithoutTransaction": "SOL-CORE-REQUESTS-AND-DEVICE-LIMITS",
		"TestCarMaxHint":               "SOL-CORE-REQUESTS-AND-DEVICE-LIMITS",
	} {
		if e := parity.Registry[name]; e.Status != parity.Pending || e.Owner != owner {
			t.Errorf("%s: %+v, want pending on %s, which owns its behaviour", name, e, owner)
		}
	}
}

// SOL-CORE-CUTS-CAPS-HOLDS.C5: no predecessor test is left pending on the
// cuts, caps and holds solution: each of its tests of ramping down, import
// ceilings on automatic draw, stop delay and floor holds, minimum-power
// holds, stale-data holds and a cycling house load is compared or excluded
// on the listed divergences its differences rest on, the test of the
// predecessor's optional solar check in recognising a cycling load on
// "cycling-from-cuts-alone"; an import ceiling under a forced run is pending
// on the sibling that owns forced runs.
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
	if e := parity.Registry["TestImportCeiling"]; e.Status != parity.Pending || e.Owner != "SOL-CORE-REQUESTS-AND-DEVICE-LIMITS" {
		t.Errorf("TestImportCeiling: %+v, want pending on SOL-CORE-REQUESTS-AND-DEVICE-LIMITS, which owns forced runs", e)
	}
}
