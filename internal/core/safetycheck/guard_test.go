package safetycheck_test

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

const corePath = "github.com/Resident-X/solcharge/internal/core"

// decisionStepBypasses reports every place a file of the module reaches the
// core's decision step other than through the safety check. rel is the file's
// path relative to the module root. The rules, which hold for every file,
// test or not:
//   - a dot import of the core is a finding, since its Decide would be bare;
//   - <import name>.Decide on the core's path is allowed only inside the body
//     of the method Check.Decide in this package, or of the method Core.Decide
//     in the control loop's production code, the daemon that runs the core
//     (DEC-LAYERED-PURE-DECISION-CORE), and there only as the function of a
//     call, so the sanctioned body cannot hand the raw step on as a value;
//   - in the core's own package, any Decide identifier other than the name in
//     the decision step's own declaration is a finding, so the core cannot
//     export a wrapper around it.
func decisionStepBypasses(fset *token.FileSet, rel string, f *ast.File) []string {
	var out []string
	finding := func(n ast.Node) {
		out = append(out, fset.Position(n.Pos()).String()+": uses the core's decision step other than through the safety check")
	}
	coreNames := map[string]bool{}
	for _, imp := range f.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); p != corePath {
			continue
		}
		switch {
		case imp.Name == nil:
			coreNames["core"] = true
		case imp.Name.Name == ".":
			finding(imp)
		case imp.Name.Name != "_":
			coreNames[imp.Name.Name] = true
		}
	}
	dir := path.Dir(rel)
	inCore := dir == "internal/core" && f.Name.Name == "core"
	for _, decl := range f.Decls {
		fd, _ := decl.(*ast.FuncDecl)
		sanctioned := fd != nil && dir == "internal/core/safetycheck" && f.Name.Name == "safetycheck" &&
			fd.Name.Name == "Decide" && receiverIs(fd, "Check") ||
			fd != nil && dir == "internal/loop" && f.Name.Name == "loop" && !strings.HasSuffix(rel, "_test.go") &&
				fd.Name.Name == "Decide" && receiverIs(fd, "Core")
		own := (*ast.Ident)(nil) // the decision step's own name, in its declaration
		if fd != nil && inCore && fd.Recv == nil && fd.Name.Name == "Decide" {
			own = fd.Name
		}
		called := map[ast.Expr]bool{}
		if sanctioned {
			called = callFuns(decl)
		}
		sels := map[*ast.Ident]bool{}
		ast.Inspect(decl, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				x, ok := sel.X.(*ast.Ident)
				if ok && x.Obj == nil && coreNames[x.Name] && sel.Sel.Name == "Decide" && !called[sel] {
					finding(sel)
					sels[sel.Sel] = true
				}
				return true
			}
			if id, ok := n.(*ast.Ident); ok && inCore && id.Name == "Decide" && id != own && !sels[id] {
				finding(id)
			}
			return true
		})
	}
	return out
}

// callFuns collects every expression that is the function of a call within
// the node: the only position in which a sanctioned body may name the raw
// decision step.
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

// receiverIs reports whether fd is a method of the named type or a pointer
// to it.
func receiverIs(fd *ast.FuncDecl, name string) bool {
	if fd.Recv == nil || len(fd.Recv.List) != 1 {
		return false
	}
	t := fd.Recv.List[0].Type
	if st, ok := t.(*ast.StarExpr); ok {
		t = st.X
	}
	id, ok := t.(*ast.Ident)
	return ok && id.Name == name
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

// DEC-LAYERED-PURE-DECISION-CORE: no file anywhere in the module reaches the core's
// decision step other than through the safety check.
func TestDecisionStepOnlyThroughSafetyCheck(t *testing.T) {
	root, files := moduleFiles(t)
	seen := map[string]bool{}
	fset := token.NewFileSet()
	for _, rel := range files {
		seen[rel] = true
		f, err := parser.ParseFile(fset, filepath.Join(root, rel), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range decisionStepBypasses(fset, rel, f) {
			t.Error(v)
		}
	}
	for _, must := range []string{"internal/core/core.go", "internal/core/safetycheck/safetycheck.go", "internal/parity/parity.go", "internal/core/core_test.go"} {
		if !seen[must] {
			t.Errorf("the walk did not find %s: it is not scanning the module", must)
		}
	}
}

// DEC-LAYERED-PURE-DECISION-CORE: the guard catches each way a file could reach the
// core's decision step other than through the safety check, so it cannot pass
// vacuously; inside Check.Decide the raw step may only be called, never held
// as a value.
func TestDecisionStepGuardCatchesBypasses(t *testing.T) {
	const imp = "import \"github.com/Resident-X/solcharge/internal/core\"\n"
	const dot = "import . \"github.com/Resident-X/solcharge/internal/core\"\n"
	const sanctioned = "func (c *Check) Decide(a, b, c, d int) { core.Decide(a, b, c, d) }\n"
	cases := []struct {
		name, path, src string
		want            int
	}{
		{"direct call in the core's tests", "internal/core/core_test.go", "package core_test\n" + imp + "func f() { core.Decide(core.Config{}, core.Inputs{}, core.State{}, now) }", 1},
		{"renamed import, method value", "internal/core/core_test.go", "package core_test\nimport c \"github.com/Resident-X/solcharge/internal/core\"\nvar step = c.Decide", 1},
		{"bare call in an internal core test", "internal/core/x_test.go", "package core\nfunc f() { Decide(Config{}, Inputs{}, State{}, now) }", 1},
		{"parity calls the core", "internal/parity/parity.go", "package parity\n" + imp + "func f() { core.Decide(a, b, c, d) }", 1},
		{"dot import into the core's tests", "internal/core/core_test.go", "package core_test\n" + dot + "func f() { Decide(a, b, c, d) }", 1},
		{"dot import into parity", "internal/parity/parity.go", "package parity\n" + dot + "func f() { Decide(a, b, c, d) }", 1},
		{"exported wrapper in the core", "internal/core/core.go", "package core\nfunc Decide(a, b, c, d int) {}\nfunc Wrap(a, b, c, d int) { Decide(a, b, c, d) }", 1},
		{"method named Decide in the core", "internal/core/core.go", "package core\nfunc Decide() {}\nfunc (s State) Decide() {}", 1},
		{"second call in the safety check", "internal/core/safetycheck/safetycheck.go", "package safetycheck\n" + imp + sanctioned + "func g(a, b, c, d int) { core.Decide(a, b, c, d) }", 1},
		{"raw step stored in a variable inside Check.Decide", "internal/core/safetycheck/safetycheck.go", "package safetycheck\n" + imp + "func (c *Check) Decide(a, b, c, d int) { raw := core.Decide; raw(a, b, c, d) }\n", 1},
		{"raw step passed on from inside Check.Decide", "internal/core/safetycheck/safetycheck.go", "package safetycheck\n" + imp + "func (c *Check) Decide(a, b, c, d int) { keep(core.Decide) }\n", 1},
		{"Decide on another type in the safety check", "internal/core/safetycheck/safetycheck.go", "package safetycheck\n" + imp + "type Other struct{}\nfunc (o Other) Decide(a, b, c, d int) { core.Decide(a, b, c, d) }", 1},
		{"wrapper in an outside package", "internal/x/x.go", "package x\n" + imp + "func Step(a, b, c, d int) { core.Decide(a, b, c, d) }", 1},
		{"the decision step's own declaration", "internal/core/core.go", "package core\nfunc Decide(a, b, c, d int) {}", 0},
		{"the safety check's own call", "internal/core/safetycheck/safetycheck.go", "package safetycheck\n" + imp + sanctioned, 0},
		{"the control loop's own call", "internal/loop/loop.go", "package loop\n" + imp + "type Core struct{}\nfunc (Core) Decide(a, b, c, d int) { core.Decide(a, b, c, d) }\n", 0},
		{"a second call in the control loop", "internal/loop/loop.go", "package loop\n" + imp + "func (l *Loop) decide(a, b, c, d int) { core.Decide(a, b, c, d) }\n", 1},
		{"the control loop's call in its tests", "internal/loop/loop_test.go", "package loop\n" + imp + "type Core struct{}\nfunc (Core) Decide(a, b, c, d int) { core.Decide(a, b, c, d) }\n", 1},
		{"raw step passed on from the control loop", "internal/loop/loop.go", "package loop\n" + imp + "type Core struct{}\nfunc (Core) Decide(a, b, c, d int) { keep(core.Decide) }\n", 1},
		{"calls through the safety check", "internal/core/core_test.go", "package core_test\nfunc f(c checker) { c.Decide(a, b, c, d) }", 0},
		{"a local named core", "internal/x/x_test.go", "package x\n" + imp + "func f(core checker) { core.Decide(a, b, c, d) }", 0},
	}
	for _, c := range cases {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, c.path, c.src, 0)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := decisionStepBypasses(fset, c.path, f); len(got) != c.want {
			t.Errorf("%s (%s): %d findings %v, want %d", c.name, c.path, len(got), got, c.want)
		}
	}
}
