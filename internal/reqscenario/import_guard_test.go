package reqscenario_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const harnessPath = "github.com/Resident-X/solcharge/internal/reqscenario"

// ownFiles are the harness's own tests, which may reach inside it.
var ownFiles = map[string]bool{"harness_test.go": true, "import_guard_test.go": true}

// DEC-REQUIREMENT-SCENARIO-HARNESS: every scenario file imports only the
// harness and the standard library, in the harness's external test package,
// so it can name nothing of the decision core.
func TestScenarioFilesImportOnlyTheHarnessAndTheStandardLibrary(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no test files found: %v", err)
	}
	scenarios := 0
	for _, name := range files {
		if ownFiles[name] {
			continue
		}
		scenarios++
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		if f.Name.Name != "reqscenario_test" {
			t.Errorf("%s is in package %s, not the external test package reqscenario_test", name, f.Name.Name)
		}
		for _, im := range f.Imports {
			path, _ := strconv.Unquote(im.Path.Value)
			if path != harnessPath && strings.Contains(strings.SplitN(path, "/", 2)[0], ".") {
				t.Errorf("%s imports %s: a scenario file may import only the harness and the standard library", name, path)
			}
		}
	}
	if scenarios == 0 {
		t.Errorf("no scenario file found to guard")
	}
}

// DEC-REQUIREMENT-SCENARIO-HARNESS: exactly one file of the harness, the
// adapter, imports the core, the load interface, the loop, the configuration
// and the simulated site, and its exported API carries none of their types.
func TestOnlyTheAdapterImportsTheCore(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		pkgs := map[string]bool{}
		for _, im := range f.Imports {
			path, _ := strconv.Unquote(im.Path.Value)
			if strings.HasPrefix(path, "github.com/") {
				pkgs[filepath.Base(path)] = true
			}
		}
		if name != "adapter.go" {
			if len(pkgs) > 0 {
				t.Errorf("%s imports %v: only adapter.go may import the core and its neighbours", name, pkgs)
			}
			continue
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || !fn.Name.IsExported() || !exportedReceiver(fn) {
				continue
			}
			ast.Inspect(fn.Type, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok && pkgs[id.Name] {
						t.Errorf("exported %s names %s.%s: the harness API carries no core, load or configuration type", fn.Name.Name, id.Name, sel.Sel.Name)
					}
				}
				return true
			})
		}
	}
}

// exportedReceiver reports whether a declaration is a function or a method of
// an exported type: methods of unexported types are not the harness's API.
func exportedReceiver(fn *ast.FuncDecl) bool {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return true
	}
	t := fn.Recv.List[0].Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	id, ok := t.(*ast.Ident)
	return ok && id.IsExported()
}
