package oracle

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const corePath = "github.com/Resident-X/solcharge/internal/core"

// decisionStepBypasses reports every place a file reaches a decision step
// other than through its sanctioned route: the core's Decide only from the
// safety check, and the predecessor's Step, in the oracle's test files, only
// from parityStep.
func decisionStepBypasses(fset *token.FileSet, path string, f *ast.File) []string {
	var out []string
	slash := filepath.ToSlash(path)
	if strings.HasSuffix(slash, "internal/core/safetycheck/safetycheck.go") {
		return nil // the one sanctioned caller of the core's decision step
	}
	coreNames := map[string]bool{}
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		if p != corePath {
			continue
		}
		name := "core"
		if imp.Name != nil {
			name = imp.Name.Name
		}
		coreNames[name] = true
	}
	sels := map[*ast.Ident]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		sels[sel.Sel] = true
		if x, ok := sel.X.(*ast.Ident); ok && coreNames[x.Name] && sel.Sel.Name == "Decide" {
			out = append(out, fset.Position(sel.Pos()).String()+": uses the core's decision step other than through the safety check")
		}
		return true
	})
	inCore := f.Name.Name == "core" && strings.Contains(slash, "internal/core/")
	inOracle := f.Name.Name == "oracle" && !strings.HasSuffix(slash, "parity_hook_test.go")
	ast.Inspect(f, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok || sels[id] || id.Obj != nil && id.Obj.Kind != ast.Fun {
			return true
		}
		switch {
		case inCore && id.Name == "Decide" && id.Obj == nil:
			out = append(out, fset.Position(id.Pos()).String()+": uses the core's decision step other than through the safety check")
		case inOracle && id.Name == "Step" && id.Obj == nil:
			out = append(out, fset.Position(id.Pos()).String()+": calls the predecessor's decision step other than through parityStep")
		}
		return true
	})
	return out
}

// guardedFiles are the files whose tests must reach the decision step only
// through the safety check: the core's tests, the oracle's tests and the
// parity code.
func guardedFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	add := func(root string, testsOnly bool) {
		root, err := filepath.Abs(root)
		if err != nil {
			t.Fatal(err)
		}
		err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "testdata" {
				return filepath.SkipDir
			}
			if !d.IsDir() && strings.HasSuffix(p, ".go") && (!testsOnly || strings.HasSuffix(p, "_test.go")) {
				files = append(files, p)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	add("../core", false) // the core's non-test code may only call Decide from the safety check
	add("../parity", false)
	add(".", true)
	return files
}

// SOL-CORE-FOUNDATION.C7: no test in the core, oracle or parity code reaches
// the decision step other than through the safety check.
func TestDecisionStepOnlyThroughSafetyCheck(t *testing.T) {
	fset := token.NewFileSet()
	files := guardedFiles(t)
	if len(files) < 10 {
		t.Fatalf("only %d files to guard: the walk is not finding the code", len(files))
	}
	for _, p := range files {
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if f.Name.Name == "core" && !strings.HasSuffix(p, "_test.go") {
			continue // the decision step's own package defines it
		}
		for _, v := range decisionStepBypasses(fset, p, f) {
			t.Error(v)
		}
	}
}

// SOL-CORE-FOUNDATION.C7: the guard catches each way a test could bypass the
// safety check, so it cannot pass vacuously.
func TestDecisionStepGuardCatchesBypasses(t *testing.T) {
	cases := []struct {
		path, src string
		want      int
	}{
		{"internal/core/core_test.go", "package core_test\nimport \"github.com/Resident-X/solcharge/internal/core\"\nfunc f() { core.Decide(core.Config{}, core.Inputs{}, core.State{}, now) }", 1},
		{"internal/core/core_test.go", "package core_test\nimport c \"github.com/Resident-X/solcharge/internal/core\"\nvar step = c.Decide", 1},
		{"internal/core/x_test.go", "package core\nfunc f() { Decide(Config{}, Inputs{}, State{}, now) }", 1},
		{"internal/parity/parity.go", "package parity\nimport \"github.com/Resident-X/solcharge/internal/core\"\nfunc f() { core.Decide(a, b, c, d) }", 1},
		{"internal/oracle/x_test.go", "package oracle\nfunc f() { Step(p, s, in, st, now) }", 1},
		{"internal/oracle/x_test.go", "package oracle\nvar g = Step", 1},
		{"internal/oracle/parity_hook_test.go", "package oracle\nfunc f() { Step(p, s, in, st, now) }", 0},
		{"internal/core/safetycheck/safetycheck.go", "package safetycheck\nimport \"github.com/Resident-X/solcharge/internal/core\"\nfunc f() { core.Decide(a, b, c, d) }", 0},
		{"internal/core/core_test.go", "package core_test\nfunc f(c checker) { c.Decide(a, b, c, d) }", 0},
		{"internal/oracle/x_test.go", "package oracle\nfunc f(s *site) { s.step() }\nfunc g() { r.Step = 1 }", 0},
	}
	for _, c := range cases {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, c.path, c.src, 0)
		if err != nil {
			t.Fatalf("%s: %v", c.src, err)
		}
		if got := decisionStepBypasses(fset, c.path, f); len(got) != c.want {
			t.Errorf("%s in %s: %d findings %v, want %d", c.src, c.path, len(got), got, c.want)
		}
	}
}
