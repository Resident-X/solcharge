// harness-internal test
package reqscenario_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const (
	harnessPath    = "github.com/Resident-X/solcharge/internal/reqscenario"
	internalPrefix = "github.com/Resident-X/solcharge/internal/"
	adapterFile    = "adapter.go"
	// marker is the first line of each of the harness's own tests, the only
	// test files that are not scenarios.
	marker = "// harness-internal test"
)

var cited = regexp.MustCompile(`\b(REQ|OBL|JRN)-[A-Z0-9]`)

// internalPath reports whether an import is one of the project's internal
// packages other than the harness itself.
func internalPath(path string) bool {
	return strings.HasPrefix(path, internalPrefix) && path != harnessPath
}

// scenarioViolations judges one test file of the harness's directory. A file
// whose first line is the marker is one of the harness's own tests: it must
// not be named req_* nor carry a scenario, which is a comment citing a
// requirement, obligation or journey criterion. Every other file is a
// scenario: it imports only the harness and the standard library.
func scenarioViolations(name, text string) []string {
	f, err := parser.ParseFile(token.NewFileSet(), name, text, parser.ParseComments)
	if err != nil {
		return []string{fmt.Sprintf("%s: %v", name, err)}
	}
	var out []string
	marked := strings.HasPrefix(text, marker+"\n")
	if !marked && f.Name.Name != "reqscenario_test" {
		out = append(out, fmt.Sprintf("%s is in package %s, not the external test package reqscenario_test", name, f.Name.Name))
	}
	if marked {
		if strings.HasPrefix(filepath.Base(name), "req_") {
			out = append(out, fmt.Sprintf("%s carries the harness-internal marker but is named as a scenario file", name))
		}
		for _, cg := range f.Comments {
			if cited.MatchString(cg.Text()) {
				out = append(out, fmt.Sprintf("%s carries the harness-internal marker but holds a scenario (it cites a requirement criterion)", name))
				break
			}
		}
		return out
	}
	for _, im := range f.Imports {
		path, _ := strconv.Unquote(im.Path.Value)
		if path != harnessPath && strings.Contains(strings.SplitN(path, "/", 2)[0], ".") {
			out = append(out, fmt.Sprintf("%s imports %s: a scenario file may import only the harness and the standard library", name, path))
		}
	}
	return out
}

// source is one non-test file of the harness package.
type source struct{ name, text string }

type typeDef struct {
	spec  *ast.TypeSpec
	scope map[string]string
}

// harnessViolations is the one judge of the harness's exported API: no
// exported declaration of any non-test file of the package references a
// package qualifier that resolves, by its local name (alias honoured), to
// one of the project's internal packages. Only adapter.go may import them.
func harnessViolations(srcs []source) []string {
	var out []string
	fset := token.NewFileSet()
	type parsed struct {
		f     *ast.File
		name  string
		scope map[string]string
	}
	var ps []parsed
	defs := map[string]typeDef{}
	for _, s := range srcs {
		f, err := parser.ParseFile(fset, s.name, s.text, 0)
		if err != nil {
			out = append(out, fmt.Sprintf("%s: %v", s.name, err))
			continue
		}
		scope := map[string]string{}
		for _, im := range f.Imports {
			path, _ := strconv.Unquote(im.Path.Value)
			local := filepath.Base(path)
			if im.Name != nil {
				local = im.Name.Name
			}
			if local == "." && (s.name != adapterFile || internalPath(path)) {
				out = append(out, fmt.Sprintf("%s dot-imports %s: a dot import hides what the API names", s.name, path))
			}
			if internalPath(path) {
				if s.name != adapterFile {
					out = append(out, fmt.Sprintf("%s imports %s: only %s may import the core and its neighbours", s.name, path, adapterFile))
				}
				if local != "." && local != "_" {
					scope[local] = path
				}
			}
		}
		for _, d := range f.Decls {
			if g, ok := d.(*ast.GenDecl); ok {
				for _, sp := range g.Specs {
					if ts, ok := sp.(*ast.TypeSpec); ok {
						defs[ts.Name.Name] = typeDef{ts, scope}
					}
				}
			}
		}
		ps = append(ps, parsed{f, s.name, scope})
	}
	for _, p := range ps {
		seen := map[string]bool{}
		check := func(decl string, n ast.Node, scope map[string]string) {
			walkAPI(n, scope, defs, seen, func(sel string, path string) {
				out = append(out, fmt.Sprintf("%s: exported %s names %s (%s): the harness API carries no core, load or configuration type", p.name, decl, sel, path))
			})
		}
		for _, d := range p.f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Name.IsExported() && exportedReceiver(d) {
					check(d.Name.Name, d.Type, p.scope)
				}
			case *ast.GenDecl:
				for _, sp := range d.Specs {
					switch sp := sp.(type) {
					case *ast.TypeSpec:
						if sp.Name.IsExported() {
							check(sp.Name.Name, sp, p.scope)
						}
					case *ast.ValueSpec:
						for _, n := range sp.Names {
							if n.IsExported() {
								check(n.Name, sp, p.scope)
								break
							}
						}
					}
				}
			}
		}
	}
	return out
}

// walkAPI reports each internal qualifier the exported surface of n names:
// exported struct fields and interface methods only, and through unexported
// package-level types the surface refers to.
func walkAPI(n ast.Node, scope map[string]string, defs map[string]typeDef, seen map[string]bool, report func(sel, path string)) {
	ast.Inspect(n, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.StructType:
			for _, fl := range x.Fields.List {
				if len(fl.Names) == 0 || anyExported(fl.Names) {
					walkAPI(fl.Type, scope, defs, seen, report)
				}
			}
			return false
		case *ast.InterfaceType:
			for _, fl := range x.Methods.List {
				if len(fl.Names) == 0 || anyExported(fl.Names) {
					walkAPI(fl.Type, scope, defs, seen, report)
				}
			}
			return false
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok {
				if path, ok := scope[id.Name]; ok {
					report(id.Name+"."+x.Sel.Name, path)
				}
			}
		case *ast.Ident:
			if def, ok := defs[x.Name]; ok && !x.IsExported() && !seen[x.Name] {
				seen[x.Name] = true
				walkAPI(def.spec.Type, def.scope, defs, seen, report)
			}
		}
		return true
	})
}

func anyExported(ids []*ast.Ident) bool {
	for _, id := range ids {
		if id.IsExported() {
			return true
		}
	}
	return false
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

func readDir(t *testing.T, pattern string, keep func(string) bool) []source {
	t.Helper()
	files, err := filepath.Glob(pattern)
	if err != nil || len(files) == 0 {
		t.Fatalf("no files match %s: %v", pattern, err)
	}
	var out []source
	for _, name := range files {
		if !keep(name) {
			continue
		}
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, source{name, string(b)})
	}
	return out
}

// DEC-REQUIREMENT-SCENARIO-HARNESS: every scenario file imports only the
// harness and the standard library, in the harness's external test package,
// so it can name nothing of the decision core. A test file is a scenario
// unless its first line is the harness-internal marker, which a scenario
// file cannot carry.
func TestScenarioFilesImportOnlyTheHarnessAndTheStandardLibrary(t *testing.T) {
	scenarios := 0
	for _, s := range readDir(t, "*_test.go", func(string) bool { return true }) {
		for _, v := range scenarioViolations(s.name, s.text) {
			t.Error(v)
		}
		if !strings.HasPrefix(s.text, marker+"\n") {
			scenarios++
		}
	}
	if scenarios == 0 {
		t.Errorf("no scenario file found to guard")
	}
}

// DEC-REQUIREMENT-SCENARIO-HARNESS: exactly one file of the harness, the
// adapter, imports the core, the load interface, the loop, the configuration
// and the simulated site, and nothing the package exports carries one of
// their types, whichever file declares it.
func TestOnlyTheAdapterImportsTheCore(t *testing.T) {
	srcs := readDir(t, "*.go", func(n string) bool { return !strings.HasSuffix(n, "_test.go") })
	for _, v := range harnessViolations(srcs) {
		t.Error(v)
	}
}

const (
	coreImport = `import "github.com/Resident-X/solcharge/internal/core"`
	loadImport = `import "github.com/Resident-X/solcharge/internal/load"`
)

// DEC-REQUIREMENT-SCENARIO-HARNESS: the guard rejects each way round it that
// an earlier version let through, and accepts unexported use in the adapter.
func TestTheGuardRejectsWhatItMustAndAcceptsWhatItShould(t *testing.T) {
	adapter := func(body string) []source {
		return []source{{adapterFile, "package reqscenario\n" + coreImport + "\n" + loadImport + "\n" + body}}
	}
	reject := map[string][]source{
		"an exported alias to a core type":        adapter("type Delivery = core.Command"),
		"an exported var typed with a load type":  adapter("var Gate load.Command"),
		"an exported var holding a load function": adapter("var Gate = load.New"),
		"an exported struct field of a core type": adapter("type Report struct{ State core.State }"),
		"an exported interface method":            adapter("type Steps interface{ Next() core.State }"),
		"an exported function result":             adapter("func Next() core.State { return core.State{} }"),
		"an exported method of an exported type":  adapter("type R struct{}\nfunc (R) Cmd() load.Command { return load.Command{} }"),
		"an exported function through an alias":   adapter("type hidden = core.State\nfunc Next() hidden { return hidden{} }"),
		"a const of an internal-typed value":      adapter("const C = core.Limit"),
		"an aliased import selector":              {{adapterFile, "package reqscenario\nimport corepkg \"github.com/Resident-X/solcharge/internal/core\"\nfunc Next() corepkg.State { return corepkg.State{} }"}},
		"a dot import in the adapter":             {{adapterFile, "package reqscenario\nimport . \"github.com/Resident-X/solcharge/internal/core\"\nfunc Next() State { return State{} }"}},
		"a dot import in another file":            {{"harness.go", "package reqscenario\nimport . \"time\"\nfunc D() Duration { return 0 }"}},
		"an internal import outside the adapter":  {{"harness.go", "package reqscenario\n" + coreImport + "\nvar _ core.State"}},
		"an aliased internal import outside it":   {{"generator.go", "package reqscenario\nimport c \"github.com/Resident-X/solcharge/internal/core\"\nfunc F() c.State { return c.State{} }"}},
		"a blank internal import outside it":      {{"generator.go", "package reqscenario\nimport _ \"github.com/Resident-X/solcharge/internal/core\""}},
		"an alias declared in another file":       {{adapterFile, "package reqscenario\n" + coreImport + "\ntype Cmd = core.Command"}, {"harness.go", "package reqscenario\nfunc F() Cmd { return Cmd{} }"}},
	}
	for name, srcs := range reject {
		if len(harnessViolations(srcs)) == 0 {
			t.Errorf("the guard accepted %s", name)
		}
	}
	accept := adapter("type Rig struct{ c core.State; Name string }\ntype step struct{ s core.State }\nfunc (s *step) Decide() core.State { return s.c }\nfunc (r *Rig) Level() float64 { return 0 }\nfunc build() load.Command { return load.Command{} }")
	if v := harnessViolations(accept); len(v) != 0 {
		t.Errorf("the guard rejected unexported use inside the adapter: %v", v)
	}

	scenario := "// harness-internal test\npackage reqscenario_test\n\n// REQ-X-001.C1: a scenario.\nfunc TestX() {}\n"
	for name, c := range map[string]struct{ file, text string }{
		"a scenario in a file with the harness-test marker":   {"harness_test.go", scenario},
		"a scenario file named req_ carrying the marker":      {"req_x_test.go", "// harness-internal test\npackage reqscenario_test\nfunc TestX() {}\n"},
		"an unmarked scenario in the harness's own package":   {"req_w_test.go", "package reqscenario\n"},
		"an unmarked scenario importing the core":             {"req_y_test.go", "package reqscenario_test\nimport \"github.com/Resident-X/solcharge/internal/core\"\nvar _ core.State\n"},
		"an unmarked scenario named like the harness's tests": {"import_guard_test.go", "package reqscenario_test\nimport \"github.com/Resident-X/solcharge/internal/load\"\nvar _ load.Command\n"},
	} {
		if len(scenarioViolations(c.file, c.text)) == 0 {
			t.Errorf("the guard accepted %s", name)
		}
	}
	if v := scenarioViolations("req_z_test.go", "package reqscenario_test\nimport (\n\t\"testing\"\n\trs \""+harnessPath+"\"\n)\n// REQ-X-001.C1: ok\nfunc TestZ(t *testing.T) {}\n"); len(v) != 0 {
		t.Errorf("the guard rejected a clean scenario: %v", v)
	}
}
