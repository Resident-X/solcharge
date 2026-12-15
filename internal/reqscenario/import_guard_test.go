package reqscenario_test

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	harnessPath    = "github.com/Resident-X/solcharge/internal/reqscenario"
	internalPrefix = "github.com/Resident-X/solcharge/internal/"
	adapterFile    = "adapter.go"
)

// exempt is the explicit list of test files that are not scenarios: the
// harness's own internal tests (only wiring_test.go is in the internal package;
// the other test files are in reqscenario_test and are scenarios). A listed file is exempt only if its package
// clause is the internal package reqscenario; one in reqscenario_test (the
// scenarios' namespace) is judged as a scenario. Every other test file, whatever it is named or marks
// itself as, is judged as a scenario.
var exempt = []string{"wiring_test.go"}

// reachAround are the standard-library packages that could reach a harness
// type's unexported fields (and so the core types in them) around the typed
// vocabulary; a scenario file may not import them.
var reachAround = []string{"unsafe", "reflect", "runtime"}

// internalPath reports whether an import is one of the project's internal
// packages other than the harness itself.
func internalPath(path string) bool {
	return strings.HasPrefix(path, internalPrefix) && path != harnessPath
}

// scenarioViolations judges one test file of the harness's directory: unless
// it is an exempt file in package reqscenario it is a scenario, in the external test package,
// importing only the harness and the standard library.
func scenarioViolations(name, text string) []string {
	f, err := parser.ParseFile(token.NewFileSet(), name, text, parser.ImportsOnly)
	if err != nil {
		return []string{fmt.Sprintf("%s: %v", name, err)}
	}
	// Only a listed file in the harness's own internal package is exempt from
	// the scenario rules (not from the API judgement: harnessViolations type-checks
	// it with the package); the package clause decides, not the name alone.
	if f.Name.Name == "reqscenario" && slices.Contains(exempt, filepath.Base(name)) {
		return nil
	}
	var out []string
	if f.Name.Name != "reqscenario_test" {
		out = append(out, fmt.Sprintf("%s is in package %s, not the external test package reqscenario_test", name, f.Name.Name))
	}
	for _, im := range f.Imports {
		path, _ := strconv.Unquote(im.Path.Value)
		if slices.Contains(reachAround, path) {
			out = append(out, fmt.Sprintf("%s imports %s: a scenario file may not reach around the harness's vocabulary", name, path))
		}
		if path != harnessPath && strings.Contains(strings.SplitN(path, "/", 2)[0], ".") {
			out = append(out, fmt.Sprintf("%s imports %s: a scenario file may import only the harness and the standard library", name, path))
		}
	}
	return out
}

// source is one non-test file of the harness package.
type source struct{ name, text string }

var (
	sharedImp  types.Importer
	impOnce    sync.Once
	impFailure error
)

// sharedImporter resolves the project's packages and the standard library
// from the export data the toolchain compiles into its build cache, listed
// once per run.
func sharedImporter(t testing.TB) types.Importer {
	t.Helper()
	impOnce.Do(func() {
		raw, err := exec.Command("go", "list", "-export", "-deps", "-f", "{{.ImportPath}}={{.Export}}",
			".", internalPrefix+"core", internalPrefix+"load").Output()
		if err != nil {
			impFailure = fmt.Errorf("go list -export: %w", err)
			return
		}
		files := map[string]string{}
		for _, line := range strings.Split(string(raw), "\n") {
			if p, f, ok := strings.Cut(line, "="); ok && f != "" {
				files[p] = f
			}
		}
		sharedImp = importer.ForCompiler(token.NewFileSet(), "gc", func(path string) (io.ReadCloser, error) {
			f, ok := files[path]
			if !ok {
				return nil, fmt.Errorf("no export data for %s", path)
			}
			return os.Open(f)
		})
	})
	if impFailure != nil {
		t.Fatal(impFailure)
	}
	return sharedImp
}

// stdlib reports whether a package belongs to the standard library.
func stdlib(path string) bool { return !strings.Contains(strings.SplitN(path, "/", 2)[0], ".") }

// harnessViolations is the one judge of the harness package. Only the adapter
// file may import the project's internal packages; and, by the type system,
// every type reachable from what the package exports (each exported object,
// each exported type's method set with promoted methods, and everything their
// types name, inferred types and type arguments included) belongs to the
// harness package or the standard library. The package judged is the non-test
// files plus the _test.go files in package reqscenario: an external test
// package reaches those through exported identifiers (the export_test.go
// idiom), so they get no exemption from the type walk; they may import the
// core and use it unexported.
func harnessViolations(t testing.TB, srcs []source) []string {
	t.Helper()
	var out []string
	fset := token.NewFileSet()
	var files []*ast.File
	for _, s := range srcs {
		f, err := parser.ParseFile(fset, s.name, s.text, 0)
		if err != nil {
			out = append(out, fmt.Sprintf("%s: %v", s.name, err))
			continue
		}
		isTest := strings.HasSuffix(s.name, "_test.go")
		if isTest && f.Name.Name != "reqscenario" {
			continue // the external test package is judged by the scenario guard
		}
		files = append(files, f)
		for _, im := range f.Imports {
			if path, _ := strconv.Unquote(im.Path.Value); internalPath(path) && s.name != adapterFile && !isTest {
				out = append(out, fmt.Sprintf("%s imports %s: only %s may import the core and its neighbours", s.name, path, adapterFile))
			}
		}
	}
	conf := types.Config{Importer: sharedImporter(t), Error: func(err error) { out = append(out, "type error: "+err.Error()) }}
	pkg, _ := conf.Check(harnessPath, fset, files, nil)
	if pkg == nil {
		return out
	}
	w := &typeWalk{pkg: pkg, seen: map[types.Type]bool{}, report: func(what string, named *types.Named) {
		out = append(out, fmt.Sprintf("exported %s reaches %s.%s: the harness API carries no core, load or configuration type", what, named.Obj().Pkg().Path(), named.Obj().Name()))
	}, reportAny: func(what string) {
		out = append(out, fmt.Sprintf("exported %s carries an empty interface (any): it could smuggle a core value past the type guard", what))
	}}
	for _, name := range pkg.Scope().Names() {
		if obj := pkg.Scope().Lookup(name); obj.Exported() {
			w.what = name
			w.walk(obj.Type())
		}
	}
	return out
}

// typeWalk visits every type reachable from a type and reports each named
// type outside the harness package and the standard library.
type typeWalk struct {
	pkg    *types.Package
	seen   map[types.Type]bool
	what   string
	report func(what string, named *types.Named)
	// reportAny is called for an exported empty-interface value.
	reportAny func(what string)
}

func (w *typeWalk) walkMethods(t types.Type) {
	ms := types.NewMethodSet(t)
	for i := 0; i < ms.Len(); i++ {
		if m := ms.At(i); m.Obj().Exported() {
			w.walk(m.Type())
		}
	}
}

func (w *typeWalk) walk(t types.Type) {
	t = types.Unalias(t)
	if t == nil || w.seen[t] {
		return
	}
	w.seen[t] = true
	switch t := t.(type) {
	case *types.Named:
		o := t.Obj()
		if o.Pkg() != nil && o.Pkg() != w.pkg && !stdlib(o.Pkg().Path()) {
			w.report(w.what, t)
			return
		}
		for i := 0; i < t.TypeArgs().Len(); i++ {
			w.walk(t.TypeArgs().At(i))
		}
		if o.Pkg() == w.pkg {
			w.walk(t.Underlying())
			w.walkMethods(t)
			w.walkMethods(types.NewPointer(t))
		}
	case *types.Pointer:
		w.walk(t.Elem())
	case *types.Slice:
		w.walk(t.Elem())
	case *types.Array:
		w.walk(t.Elem())
	case *types.Chan:
		w.walk(t.Elem())
	case *types.Map:
		w.walk(t.Key())
		w.walk(t.Elem())
	case *types.Struct:
		for i := 0; i < t.NumFields(); i++ {
			if f := t.Field(i); f.Exported() || f.Embedded() {
				w.walk(f.Type())
			}
		}
	case *types.Signature:
		w.walk(t.Params())
		w.walk(t.Results())
	case *types.Tuple:
		for i := 0; i < t.Len(); i++ {
			w.walk(t.At(i).Type())
		}
	case *types.Interface:
		if t.Empty() {
			w.reportAny(w.what)
			return
		}
		for i := 0; i < t.NumMethods(); i++ {
			if m := t.Method(i); m.Exported() {
				w.walk(m.Type())
			}
		}
		for i := 0; i < t.NumEmbeddeds(); i++ {
			w.walk(t.EmbeddedType(i))
		}
	case *types.Union:
		for i := 0; i < t.Len(); i++ {
			w.walk(t.Term(i).Type())
		}
	case *types.TypeParam:
		// A bare any constraint carries no value; only a real one is walked.
		if c, ok := types.Unalias(t.Constraint()).(*types.Interface); !ok || !c.Empty() {
			w.walk(t.Constraint())
		}
	}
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
// harness and the standard library (but not unsafe, reflect or runtime), in the harness's external test package,
// so it can name nothing of the decision core. A test file is a scenario
// unless it is on the guard's explicit exempt list.
func TestScenarioFilesImportOnlyTheHarnessAndTheStandardLibrary(t *testing.T) {
	scenarios := 0
	for _, s := range readDir(t, "*_test.go", func(string) bool { return true }) {
		for _, v := range scenarioViolations(s.name, s.text) {
			t.Error(v)
		}
		if f, err := parser.ParseFile(token.NewFileSet(), s.name, s.text, parser.PackageClauseOnly); err != nil || f.Name.Name != "reqscenario" || !slices.Contains(exempt, filepath.Base(s.name)) {
			scenarios++
		}
	}
	if scenarios == 0 {
		t.Errorf("no scenario file found to guard")
	}
}

// DEC-REQUIREMENT-SCENARIO-HARNESS: exactly one file of the harness, the
// adapter, imports the core, the load interface, the loop, the configuration
// and the simulated site, and, judged by the type system, nothing the package
// exports (method sets and inferred types included) carries one of their types.
func TestOnlyTheAdapterImportsTheCore(t *testing.T) {
	srcs := readDir(t, "*.go", func(string) bool { return true })
	for _, v := range harnessViolations(t, srcs) {
		t.Error(v)
	}
}

const (
	coreImport = `import "github.com/Resident-X/solcharge/internal/core"`
	loadImport = `import "github.com/Resident-X/solcharge/internal/load"`
)

// DEC-REQUIREMENT-SCENARIO-HARNESS: the guard rejects each way round it that
// an earlier version let through, and accepts unexported use in the adapter.
// Each rejected source type-checks, so the judgement is what rejects it.
func TestTheGuardRejectsWhatItMustAndAcceptsWhatItShould(t *testing.T) {
	adapter := func(body string) []source {
		return []source{{adapterFile, "package reqscenario\n" + coreImport + "\n" + loadImport + "\nvar _ core.State\nvar _ load.Command\n" + body}}
	}
	reject := map[string][]source{
		"an exported alias to a core type":             adapter("type Delivery = core.Command"),
		"an exported var typed with a load type":       adapter("var Gate load.Command"),
		"an exported var holding a load function":      adapter("var Gate = load.New"),
		"an exported struct field of a core type":      adapter("type Report struct{ State core.State }"),
		"an exported interface method":                 adapter("type Steps interface{ Next() core.State }"),
		"an exported function result":                  adapter("func Next() core.State { return core.State{} }"),
		"an exported method of an exported type":       adapter("type R struct{}\nfunc (R) Cmd() load.Command { return load.Command{} }"),
		"an exported function through an alias":        adapter("type hidden = core.State\nfunc Next() hidden { return hidden{} }"),
		"an exported var whose type is inferred":       adapter("func mk() core.State { return core.State{} }\nvar Cmd = mk()"),
		"a method promoted from an unexported type":    adapter("type step struct{}\nfunc (s *step) Decide() core.State { return core.State{} }\ntype Probe struct{ *step }"),
		"a generic instance with a core argument":      adapter("type box[T any] struct{ V T }\nvar B box[core.State]"),
		"a core type inside standard-library generics": adapter("var P = new(map[string][]core.State)"),
		"a field reached through an unexported struct": adapter("type inner struct{ S core.State }\ntype Outer struct{ inner }"),
		"an exported any result":                       adapter("func Raw() any { return core.State{} }"),
		"an exported interface{} parameter":            adapter("func Put(v interface{}) {}"),
		"an exported any field":                        adapter("type Box struct{ V any }"),
		"an exported any var":                          adapter("var Anything any"),
		"an any behind a standard-library generic":     adapter("var Bag = new([]any)"),
		"an aliased import selector":                   {{adapterFile, "package reqscenario\nimport corepkg \"github.com/Resident-X/solcharge/internal/core\"\nfunc Next() corepkg.State { return corepkg.State{} }"}},
		"a dot import in the adapter":                  {{adapterFile, "package reqscenario\nimport . \"github.com/Resident-X/solcharge/internal/core\"\nfunc Next() State { return State{} }"}},
		"an internal test file exporting a core type":  {{"wiring_test.go", "package reqscenario\n" + coreImport + "\nfunc ExportedLeak() core.State { return core.State{} }"}},
		"an alias declared in another file":            {{adapterFile, "package reqscenario\n" + coreImport + "\ntype Cmd = core.Command"}, {"harness.go", "package reqscenario\nfunc F() Cmd { return Cmd{} }"}},
	}
	for name, srcs := range reject {
		vs := harnessViolations(t, srcs)
		if len(vs) == 0 {
			t.Errorf("the guard accepted %s", name)
		}
		for _, v := range vs {
			if strings.HasPrefix(v, "type error") {
				t.Errorf("%s does not compile, so it proves nothing: %s", name, v)
			}
		}
	}
	outside := map[string][]source{
		"an internal import outside the adapter": {{"harness.go", "package reqscenario\n" + coreImport + "\nvar _ core.State"}},
		"an aliased internal import outside it":  {{"generator.go", "package reqscenario\nimport c \"github.com/Resident-X/solcharge/internal/core\"\nfunc F() c.State { return c.State{} }"}},
		"a blank internal import outside it":     {{"generator.go", "package reqscenario\nimport _ \"github.com/Resident-X/solcharge/internal/core\""}},
	}
	for name, srcs := range outside {
		if len(harnessViolations(t, srcs)) == 0 {
			t.Errorf("the guard accepted %s", name)
		}
	}
	accept := adapter("type Rig struct{ c core.State; Name string }\ntype step struct{ s core.State }\nfunc (s *step) decide() core.State { return s.s }\nfunc (r *Rig) Level() float64 { return 0 }\nfunc build() load.Command { return load.Command{} }\nvar Count = len(os.Args)")
	accept[0].text = strings.Replace(accept[0].text, "package reqscenario\n", "package reqscenario\nimport \"os\"\n", 1)
	if v := harnessViolations(t, accept); len(v) != 0 {
		t.Errorf("the guard rejected unexported use inside the adapter: %v", v)
	}

	internalTest := []source{{adapterFile, "package reqscenario\n"}, {"wiring_test.go", "package reqscenario\n" + coreImport + "\nvar _ core.State\nfunc leak() core.State { return core.State{} }"}, {"req_q_test.go", "package reqscenario_test\nfunc Exported() int { return 0 }"}}
	if v := harnessViolations(t, internalTest); len(v) != 0 {
		t.Errorf("the guard rejected an internal test file using the core unexported: %v", v)
	}

	for name, c := range map[string]struct{ file, text string }{
		"a marked file that is not on the exempt list":  {"zz_test.go", "// harness-internal test\npackage reqscenario_test\nimport \"github.com/Resident-X/solcharge/internal/core\"\nvar _ core.State\n"},
		"a scenario file named req_ importing the core": {"req_y_test.go", "package reqscenario_test\nimport \"github.com/Resident-X/solcharge/internal/core\"\nvar _ core.State\n"},
		"a scenario in the harness's own package":       {"req_w_test.go", "package reqscenario\n"},
		"a listed name in the scenarios' package":       {"helpers_test.go", "package reqscenario_test\nimport \"github.com/Resident-X/solcharge/internal/core\"\nfunc Raw() core.State { return core.State{} }\n"},
		"a scenario importing unsafe":                   {"req_u_test.go", "package reqscenario_test\nimport \"unsafe\"\nvar _ unsafe.Pointer\n"},
		"a scenario importing reflect":                  {"req_v_test.go", "package reqscenario_test\nimport \"reflect\"\nvar _ = reflect.DeepEqual\n"},
		"a scenario importing runtime":                  {"req_t_test.go", "package reqscenario_test\nimport \"runtime\"\nvar _ = runtime.GOOS\n"},
		"an unlisted file named like a harness test":    {"harness_extra_test.go", "package reqscenario_test\nimport \"github.com/Resident-X/solcharge/internal/load\"\nvar _ load.Command\n"},
	} {
		if len(scenarioViolations(c.file, c.text)) == 0 {
			t.Errorf("the guard accepted %s", name)
		}
	}
	if v := scenarioViolations("wiring_test.go", "package reqscenario\nimport \"github.com/Resident-X/solcharge/internal/core\"\nvar _ core.State\n"); len(v) != 0 {
		t.Errorf("the guard rejected a listed file in the internal package: %v", v)
	}
	if v := scenarioViolations("req_z_test.go", "package reqscenario_test\nimport (\n\t\"testing\"\n\trs \""+harnessPath+"\"\n)\nfunc TestZ(t *testing.T) {}\n"); len(v) != 0 {
		t.Errorf("the guard rejected a clean scenario: %v", v)
	}
}
