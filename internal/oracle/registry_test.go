package oracle

import (
	"go/ast"
	"go/parser"
	"go/token"
	"sort"
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/parity"
)

// predecessorTests parses the copied test files and returns, for every
// predecessor test, whether it calls the decision step or one of the
// accounting and schedule hooks: directly or through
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
	// The hooks of the decision step and of the accounting calls: a test that
	// reaches either is compared with the core.
	calls := map[string]bool{"parityStep": true, "parityShare": true, "parityUpdateSession": true, "parityActiveRule": true, "parityValidateRules": true}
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

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: every predecessor test has exactly one registry
// entry, and every entry names a predecessor test.
// DEC-REBUILD-WITH-PREDECESSOR-PARITY: an entry keyed "Test/subtest" names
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

// DEC-PREDECESSOR-DIVERGENCES: each entry is in a valid state for the test it
// names: an exclusion cites a key DEC-PREDECESSOR-DIVERGENCES lists, a pending
// owner exists in the graph, a test that calls the decision step is compared,
// excluded or pending, and a test that never calls it is pending only on the
// task criterion that owns energy accounting, sessions or schedules, or else
// is not a command test.
// DEC-REBUILD-WITH-PREDECESSOR-PARITY: an entry keyed to a subtest is held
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
	tests := predecessorTests(t)
	for key, e := range parity.Registry {
		name, _, _ := strings.Cut(key, "/")
		calls, ok := tests[name]
		if !ok {
			continue // reported by TestRegistryCoversEveryPredecessorTest
		}
		name = key
		if len(e.AccountKeys) > 0 && !e.Accounts {
			t.Errorf("%s cites accounting divergences but does not compare its accounting", name)
		}
		for _, k := range e.AccountKeys {
			if !listed[k] {
				t.Errorf("%s rests its accounting on %q, which DEC-PREDECESSOR-DIVERGENCES does not list", name, k)
			}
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
			if !strings.HasPrefix(e.Owner, "SOL-") && !parity.TaskOwner(e.Owner) {
				t.Errorf("%s is pending on %q, which is neither a solution nor the task criterion owning energy accounting, sessions or schedules", name, e.Owner)
			}
			if !calls && !parity.TaskOwner(e.Owner) {
				t.Errorf("%s is pending on %s but never calls the decision step, so it can never be compared", name, e.Owner)
			}
		case parity.NotCommand:
			if calls {
				t.Errorf("%s is registered as not a command test, but it calls the decision step", name)
			}
		case parity.Attributed:
			// DEC-REBUILD-WITH-PREDECESSOR-PARITY: only the recorded-day replay is
			// judged tick by tick, through its own harness.
			t.Errorf("%s is judged tick by tick, which only the recorded-day replay is (recordedDays)", name)
		default:
			t.Errorf("%s has no valid registry state (%d)", name, e.Status)
		}
	}
}
