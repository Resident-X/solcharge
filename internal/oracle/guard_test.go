package oracle

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	oraclePath = "github.com/Resident-X/solcharge/internal/oracle"
	parityPath = "github.com/Resident-X/solcharge/internal/parity"
)

const (
	// replayFile is the one file of the daemon's command package that may
	// import the oracle, and replayEntry the oracle's one non-test file that
	// may reach the predecessor's decision step, in the one function
	// replayHook, for the whole-day accounting comparison
	// (DEC-ACCOUNTING-REPLAY-ADMITTED-BY-ORACLE-GUARD).
	replayFile  = "cmd/solcharge/accounting_replay_test.go"
	replayEntry = "internal/oracle/replay.go"
	replayHook  = "replayAccounting"
)

// within reports whether p is the path root or a path under it.
func within(p, root string) bool { return p == root || strings.HasPrefix(p, root+"/") }

// predecessorStepBypasses reports every place a file of the module reaches the
// predecessor's decision step other than through parityStep. rel is the
// file's path relative to the module root. The rules, which hold for every
// file, test or not:
//   - any import of the oracle is a finding: no other package, and no
//     external test package of the oracle, may reach Step at all;
//   - in the oracle's own package, a bare Step is allowed only as the name in
//     its own declaration and, inside the function parityStep, as the
//     function of a call, so neither the oracle's tests nor an added file can
//     wrap it and parityStep cannot hand it on as a value.
//
// It also reports every import of the parity harness, or any package under
// it, from a non-test file outside the parity and oracle packages: product code
// never depends on the harness, while any test may.
//
// The solar-share function and the session update, which the oracle's tests
// reach only through parityShare and parityUpdateSession, are guarded the same
// way in its test files, so no accounting test is left outside the comparison
// (REQ-INTENDED-IMPORT-001, DEC-REBUILD-WITH-PREDECESSOR-PARITY).
//
// The guard on the core's decision step is in internal/core/safetycheck; this
// half is removed with the oracle.
func predecessorStepBypasses(fset *token.FileSet, rel string, f *ast.File) []string {
	var out []string
	admitted := rel == replayFile
	for _, imp := range f.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); p == oraclePath && admitted && (imp.Name == nil || imp.Name.Name == "oracle") {
			// The one admitted file imports it under its own name, so its
			// uses below are all selectors on that name.
			continue
		}
		if p, _ := strconv.Unquote(imp.Path.Value); p == oraclePath {
			out = append(out, fset.Position(imp.Pos()).String()+": imports the oracle, whose decision step is reached only through parityStep")
		}
		if p, _ := strconv.Unquote(imp.Path.Value); within(p, parityPath) && !strings.HasSuffix(rel, "_test.go") {
			if d := path.Dir(rel); d != "internal/parity" && d != "internal/oracle" {
				out = append(out, fset.Position(imp.Pos()).String()+": product code imports the parity harness, which only tests and the oracle may use")
			}
		}
	}
	if admitted {
		// Everything it takes from the oracle is the replay's own type and
		// constructor: no other name of the oracle's package is named.
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "oracle" && !replayAPI[sel.Sel.Name] {
				out = append(out, fset.Position(sel.Pos()).String()+": the replay file reaches oracle."+sel.Sel.Name+", not part of the accounting replay")
			}
			return true
		})
	}
	if path.Dir(rel) != "internal/oracle" || f.Name.Name != "oracle" {
		return out
	}
	isTest := strings.HasSuffix(rel, "_test.go")
	for _, decl := range f.Decls {
		fd, _ := decl.(*ast.FuncDecl)
		for name, hook := range guardedCalls {
			hook := hook
			if name != "Step" && !isTest {
				continue // the predecessor's own code calls its own functions
			}
			called := map[ast.Expr]bool{}
			if rel == replayEntry && name == "Step" {
				hook = replayHook // the replay's file has its own sanctioned caller
			}
			if fd != nil && fd.Recv == nil && fd.Name.Name == hook {
				called = callFuns(decl) // the one sanctioned caller, calls only
			}
			own := (*ast.Ident)(nil)
			if fd != nil && fd.Recv == nil && fd.Name.Name == name && !isTest {
				own = fd.Name
			}
			sels := map[*ast.Ident]bool{}
			ast.Inspect(decl, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok {
					sels[sel.Sel] = true
					return true
				}
				id, ok := n.(*ast.Ident)
				if !ok || id.Name != name || id == own || sels[id] || called[id] || id.Obj != nil && id.Obj.Kind != ast.Fun {
					return true
				}
				out = append(out, fset.Position(id.Pos()).String()+": calls the predecessor's "+guardedWhat[name]+" other than through "+hook)
				return true
			})
		}
	}
	return out
}

// guardedCalls are the predecessor's functions the oracle's tests may reach
// only through a hook the parity harness observes: its decision step, its
// solar-share function and its session update. Its decision step is guarded
// in every file of the oracle's package; the other two in its tests, since its
// own code calls them from inside the decision step.
var guardedCalls = map[string]string{"Step": "parityStep", "solarShareW": "parityShare", "updateSession": "parityUpdateSession",
	"ActiveRule": "parityActiveRule", "ValidateRules": "parityValidateRules"}

// replayAPI is what the admitted replay file may name from the oracle: the
// accounting replay, never the decision step or anything else.
var replayAPI = map[string]bool{"Replay": true, "NewReplay": true, "ReplayReading": true}

var guardedWhat = map[string]string{"Step": "decision step", "solarShareW": "solar-share function", "updateSession": "session update",
	"ActiveRule": "active-rule lookup", "ValidateRules": "schedule validation"}

// callFuns collects every expression that is the function of a call within
// the node: the only position in which parityStep may name Step.
func callFuns(n ast.Node) map[ast.Expr]bool {
	out := map[ast.Expr]bool{}
	ast.Inspect(n, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			out[call.Fun] = true
		}
		return true
	})
	return out
}

// moduleFiles lists every Go file of the module, relative to its root, with
// the root. Test data, hidden directories and nested modules are not part of
// the module.
func moduleFiles(t *testing.T) (root string, files []string) {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for root = dir; ; root = filepath.Dir(root) {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) || filepath.Dir(root) == root {
			t.Fatalf("no module root above %s: %v", dir, err)
		}
	}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && p != root {
			if n := d.Name(); n == "testdata" || n == "vendor" || strings.HasPrefix(n, ".") || strings.HasPrefix(n, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
				return filepath.SkipDir
			}
		}
		if !d.IsDir() && strings.HasSuffix(p, ".go") {
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return root, files
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY, DEC-LAYERED-PURE-DECISION-CORE: no file anywhere in the
// module reaches the predecessor's decision step other than through
// parityStep, so every oracle test that calls it runs through the harness.
// DEC-REBUILD-WITH-PREDECESSOR-PARITY: no non-test file outside the parity
// and oracle packages imports the parity harness.
func TestDecisionStepOnlyThroughParityStep(t *testing.T) {
	root, files := moduleFiles(t)
	seen := map[string]bool{}
	fset := token.NewFileSet()
	for _, rel := range files {
		seen[rel] = true
		f, err := parser.ParseFile(fset, filepath.Join(root, rel), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range predecessorStepBypasses(fset, rel, f) {
			t.Error(v)
		}
	}
	for _, must := range []string{"internal/oracle/engine.go", "internal/oracle/engine_test.go", "internal/oracle/parity_hook_test.go", "internal/parity/parity.go"} {
		if !seen[must] {
			t.Errorf("the walk did not find %s: it is not scanning the module", must)
		}
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY, DEC-LAYERED-PURE-DECISION-CORE: the guard catches each way
// a file could reach the predecessor's decision step other than through
// parityStep, so it cannot pass vacuously; inside parityStep, Step may only
// be called, never held as a value.
// DEC-REBUILD-WITH-PREDECESSOR-PARITY: the guard fails on a non-test import
// of the parity harness from outside the parity and oracle packages, under
// any import name, and allows it from any test file.
func TestDecisionStepGuardCatchesBypasses(t *testing.T) {
	const hook = "func parityStep(p, s, in, st, now int) { Step(p, s, in, st, now) }\n"
	cases := []struct {
		name, path, src string
		want            int
	}{
		{"bare call in an oracle test", "internal/oracle/x_test.go", "package oracle\nfunc f() { Step(p, s, in, st, now) }", 1},
		{"method value in an oracle test", "internal/oracle/x_test.go", "package oracle\nvar g = Step", 1},
		{"second function in the hook's file", "internal/oracle/parity_hook_test.go", "package oracle\n" + hook + "func other() { Step(p, s, in, st, now) }", 1},
		{"a method named parityStep", "internal/oracle/x_test.go", "package oracle\nfunc (x T) parityStep() { Step(p, s, in, st, now) }", 1},
		{"wrapper in an added oracle file", "internal/oracle/run.go", "package oracle\nfunc Run() { Step(p, s, in, st, now) }", 1},
		{"external test package of the oracle", "internal/oracle/x_test.go", "package oracle_test\nimport \"github.com/Resident-X/solcharge/internal/oracle\"\nfunc f() { oracle.Step(p, s, in, st, now) }", 1},
		{"dot import of the oracle", "internal/parity/x.go", "package parity\nimport . \"github.com/Resident-X/solcharge/internal/oracle\"\nfunc f() { Step(p, s, in, st, now) }", 1},
		{"another package imports the oracle", "internal/x/x.go", "package x\nimport o \"github.com/Resident-X/solcharge/internal/oracle\"\nvar g = o.Step", 1},
		{"raw step stored in a variable inside parityStep", "internal/oracle/parity_hook_test.go", "package oracle\nfunc parityStep(p, s, in, st, now int) { stepFn := Step; stepFn(p, s, in, st, now) }\n", 1},
		{"raw step passed on from inside parityStep", "internal/oracle/parity_hook_test.go", "package oracle\nfunc parityStep(p, s, in, st, now int) { keep(Step) }\n", 1},
		{"product package imports the harness", "internal/x/x.go", "package x\nimport \"github.com/Resident-X/solcharge/internal/parity\"\nvar g = parity.Default", 1},
		{"the daemon imports the harness under another name", "cmd/solcharge/main.go", "package main\nimport h \"github.com/Resident-X/solcharge/internal/parity\"\nvar g = h.Default", 1},
		{"blank import of the harness", "internal/core/x.go", "package core\nimport _ \"github.com/Resident-X/solcharge/internal/parity\"", 1},
		{"product package imports a package below the harness", "internal/x/x.go", "package x\nimport \"github.com/Resident-X/solcharge/internal/parity/sub\"\nvar g = sub.Default", 1},
		{"a product test imports a package below the harness", "internal/x/x_test.go", "package x\nimport \"github.com/Resident-X/solcharge/internal/parity/sub\"\nvar g = sub.Default", 0},
		{"a package beside the harness sharing its prefix", "internal/x/x.go", "package x\nimport \"github.com/Resident-X/solcharge/internal/paritylike\"\nvar g = paritylike.Default", 0},
		{"a package below the harness imports it", "internal/parity/sub/x.go", "package sub\nimport \"github.com/Resident-X/solcharge/internal/parity\"\nvar g = parity.Default", 1},
		{"a product test imports the harness", "internal/x/x_test.go", "package x\nimport \"github.com/Resident-X/solcharge/internal/parity\"\nvar g = parity.Default", 0},
		{"an external test package imports the harness", "internal/x/x_test.go", "package x_test\nimport \"github.com/Resident-X/solcharge/internal/parity\"\nvar g = parity.Default", 0},
		{"an oracle file imports the harness", "internal/oracle/x.go", "package oracle\nimport \"github.com/Resident-X/solcharge/internal/parity\"\nvar g = parity.Default", 0},
		{"the hook", "internal/oracle/parity_hook_test.go", "package oracle\n" + hook, 0},
		{"a direct solar-share call in an oracle test", "internal/oracle/x_test.go", "package oracle\nfunc f() { solarShareW(1, 2, true) }", 1},
		{"a direct session update in an oracle test", "internal/oracle/x_test.go", "package oracle\nfunc f() { updateSession(p, a, c, 1, 2, true, false, now) }", 1},
		{"the session update held as a value in an oracle test", "internal/oracle/x_test.go", "package oracle\nvar g = updateSession", 1},
		{"the share hook calls the share function", "internal/oracle/parity_hook_test.go", "package oracle\nfunc parityShare(a, b, c int) { solarShareW(a, b, c) }", 0},
		{"the share hook holds the share function as a value", "internal/oracle/parity_hook_test.go", "package oracle\nfunc parityShare(a, b, c int) { keep(solarShareW) }", 1},
		{"the share hook calls the session update", "internal/oracle/parity_hook_test.go", "package oracle\nfunc parityShare(a, b, c int) { updateSession(a) }", 1},
		{"the session hook calls the session update", "internal/oracle/parity_hook_test.go", "package oracle\nfunc parityUpdateSession(a int) { updateSession(a) }", 0},
		{"the predecessor's own session code calls its functions", "internal/oracle/session.go", "package oracle\nfunc updateSession(a int) { solarShareW(a) }", 0},
		{"the replay entry calls the step in its one function", "internal/oracle/replay.go", "package oracle\nfunc replayAccounting(p, s, in, st, now int) { Step(p, s, in, st, now) }\n", 0},
		{"the replay entry calls the step in another function", "internal/oracle/replay.go", "package oracle\nfunc replayAccounting(p, s, in, st, now int) { Step(p, s, in, st, now) }\nfunc (r *Replay) Feed() { Step(p, s, in, st, now) }\n", 1},
		{"the replay entry holds the step as a value", "internal/oracle/replay.go", "package oracle\nfunc replayAccounting(p, s, in, st, now int) { keep(Step) }\n", 1},
		{"the replay entry's function in another oracle file", "internal/oracle/run.go", "package oracle\nfunc replayAccounting(p, s, in, st, now int) { Step(p, s, in, st, now) }\n", 1},
		{"the replay entry's function named in the parity hook's file", "internal/oracle/parity_hook_test.go", "package oracle\nfunc replayAccounting(p, s, in, st, now int) { Step(p, s, in, st, now) }\n", 1},
		{"the parity hook in the replay entry's file", "internal/oracle/replay.go", "package oracle\nfunc parityStep(p, s, in, st, now int) { Step(p, s, in, st, now) }\n", 1},
		{"the admitted replay file imports the oracle for the replay", replayFile, "package main\nimport \"github.com/Resident-X/solcharge/internal/oracle\"\nvar g = oracle.NewReplay(nil)\nvar _ oracle.ReplayReading\nvar _ *oracle.Replay\n", 0},
		{"the admitted replay file reaches the decision step", replayFile, "package main\nimport \"github.com/Resident-X/solcharge/internal/oracle\"\nvar g = oracle.Step\n", 1},
		{"the admitted replay file reaches another name of the oracle", replayFile, "package main\nimport \"github.com/Resident-X/solcharge/internal/oracle\"\nvar g = oracle.Params{}\n", 1},
		{"the admitted replay file imports the oracle under another name", replayFile, "package main\nimport o \"github.com/Resident-X/solcharge/internal/oracle\"\nvar g = o.NewReplay(nil)\n", 1},
		{"the admitted replay file dot-imports the oracle", replayFile, "package main\nimport . \"github.com/Resident-X/solcharge/internal/oracle\"\nvar g = Step\n", 1},
		{"another file of the daemon's package imports the oracle", "cmd/solcharge/release_test.go", "package main\nimport \"github.com/Resident-X/solcharge/internal/oracle\"\nvar g = oracle.NewReplay(nil)\n", 1},
		{"a file named like the replay file in another package", "internal/x/accounting_replay_test.go", "package x\nimport \"github.com/Resident-X/solcharge/internal/oracle\"\nvar g = oracle.NewReplay(nil)\n", 1},
		{"the daemon's non-test file imports the oracle", "cmd/solcharge/main.go", "package main\nimport \"github.com/Resident-X/solcharge/internal/oracle\"\nvar g = oracle.NewReplay(nil)\n", 1},
		{"Step's own declaration", "internal/oracle/engine.go", "package oracle\nfunc Step(p, s, in, st, now int) {}", 0},
		{"other steps and fields", "internal/oracle/x_test.go", "package oracle\nfunc f(s *site) { s.step() }\nfunc g() { r.Step = 1 }", 0},
	}
	for _, c := range cases {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, c.path, c.src, 0)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := predecessorStepBypasses(fset, c.path, f); len(got) != c.want {
			t.Errorf("%s (%s): %d findings %v, want %d", c.name, c.path, len(got), got, c.want)
		}
	}
}
