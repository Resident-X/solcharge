package core_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/device"
)

const module = "github.com/Resident-X/solcharge/"

// layers ranks the core's packages, bottom first: a package may import only
// packages of a lower rank. A new core package must be given a rank here.
var layers = map[string]int{
	"internal/core/plain":      -1,
	"internal/core/site":       0,
	"internal/core/calendar":   0,
	"internal/core/deadline":   0,
	"internal/core/continuous": 1,
	"internal/core/demand":     1,
	"internal/core/protect":    1,
	"internal/core/request":    1,
	"internal/core/onoff":      2,
	"internal/core/allocate":   2,
	"internal/core":            3,
}

// notCore are packages under internal/core that are test helpers, not layers
// of the decision core.
var notCore = map[string]bool{"internal/core/safetycheck": true, "internal/core/coretest": true}

// forbiddenImports give a package a clock, file, network or process facility,
// or other input or output.
var forbiddenImports = []string{
	"os", "os/", "net", "net/", "syscall", "io/ioutil", "io/fs", "path/filepath", "embed",
	"log", "log/", "crypto/rand", "runtime", "plugin", "unsafe", "testing",
}

// forbiddenCalls are the selectors of allowed packages that read the clock,
// wait on it or perform input or output. The time package's types and
// arithmetic stay allowed.
var forbiddenCalls = map[string][]string{
	"time": {"Now", "Since", "Until", "Sleep", "After", "AfterFunc", "Tick", "NewTimer", "NewTicker", "Timer", "Ticker"},
	"fmt":  {"Print", "Println", "Printf", "Scan", "Scanln", "Scanf"},
}

func forbiddenImport(p string) bool {
	for _, f := range forbiddenImports {
		if p == f || strings.HasSuffix(f, "/") && strings.HasPrefix(p, f) {
			return true
		}
	}
	return false
}

// purityViolations checks one non-test file of the core package pkg (its
// module-relative path) against the purity and layering rules.
func purityViolations(fset *token.FileSet, pkg string, f *ast.File) []string {
	var out []string
	rank, ok := layers[pkg]
	if !ok {
		return []string{pkg + " is a core package with no layer: give it a rank in layers"}
	}
	names := map[string]string{} // local name -> import path, for forbidden selectors
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		pos := fset.Position(imp.Pos()).String()
		if forbiddenImport(p) {
			out = append(out, pos+": imports "+p+", a clock, file, network or process facility")
		}
		if rel, ok := strings.CutPrefix(p, module); ok {
			if r, isCore := layers[rel]; !isCore || r >= rank {
				out = append(out, pos+": "+pkg+" imports "+rel+", which is not a layer below it")
			}
		}
		local := p[strings.LastIndex(p, "/")+1:]
		if imp.Name != nil {
			local = imp.Name.Name
		}
		names[local] = p
	}
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		x, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		for _, bad := range forbiddenCalls[names[x.Name]] {
			if sel.Sel.Name == bad {
				out = append(out, fset.Position(sel.Pos()).String()+": uses "+names[x.Name]+"."+bad)
			}
		}
		return true
	})
	return out
}

// DEC-LAYERED-PURE-DECISION-CORE, OBL-LOCAL-CORE-001.C3: no core package uses a clock, file, network or
// process facility or reads the wall clock, and no layer imports one above it.
// PER-MAINTAINER-001.C2: this is the gate that fails if the decision core reads
// the clock or does I/O, so every control behaviour is a deterministic test.
// PER-MAINTAINER-001.C4: it also fails on an import of any driver or device
// package, which sit outside the core's layers.
func TestCoreIsPureAndLayered(t *testing.T) {
	fset := token.NewFileSet()
	seen := map[string]bool{}
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "testdata" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		pkg := filepath.ToSlash(filepath.Join("internal/core", filepath.Dir(p)))
		if notCore[pkg] {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		seen[pkg] = true
		for _, v := range purityViolations(fset, pkg, f) {
			t.Error(v)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for pkg := range layers {
		if !seen[pkg] {
			t.Errorf("layer %s has no source files: the walk is not finding the core", pkg)
		}
	}
}

// DEC-LAYERED-PURE-DECISION-CORE: the purity check catches each kind of violation and
// allows the time package's types, so it can neither pass vacuously nor
// forbid the injected time.
func TestPurityCheckCatchesViolations(t *testing.T) {
	cases := []struct {
		pkg, src string
		want     int
	}{
		{"internal/core", "package core\nimport \"time\"\nfunc f(now time.Time, d time.Duration) time.Time { return now.Add(d).Truncate(time.Second) }", 0},
		{"internal/core", "package core\nimport \"time\"\nfunc f() time.Time { return time.Now() }", 1},
		{"internal/core", "package core\nimport clock \"time\"\nfunc f(t clock.Time) clock.Duration { return clock.Since(t) }", 1},
		{"internal/core", "package core\nimport \"time\"\nfunc f() { time.Sleep(1); <-time.After(1); time.NewTicker(1) }", 3},
		{"internal/core", "package core\nimport \"time\"\nvar t *time.Timer", 1},
		{"internal/core", "package core\nimport \"os\"\nvar x = os.Getenv(\"X\")", 1},
		{"internal/core", "package core\nimport \"net/http\"", 1},
		{"internal/core", "package core\nimport \"os/exec\"", 1},
		{"internal/core", "package core\nimport \"fmt\"\nfunc f() { fmt.Println(1) }", 1},
		{"internal/core", "package core\nimport \"fmt\"\nfunc f() string { return fmt.Sprintf(\"%d\", 1) }", 0},
		{"internal/core/site", "package site\nimport \"github.com/Resident-X/solcharge/internal/core\"", 1},
		{"internal/core", "package core\nimport \"github.com/Resident-X/solcharge/internal/core/site\"", 0},
		{"internal/core", "package core\nimport \"github.com/Resident-X/solcharge/internal/parity\"", 1},
		{"internal/core/plan", "package plan", 1},
	}
	for _, c := range cases {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "x.go", c.src, 0)
		if err != nil {
			t.Fatalf("%s: %v", c.src, err)
		}
		if got := purityViolations(fset, c.pkg, f); len(got) != c.want {
			t.Errorf("%s in %s: %d findings %v, want %d", c.src, c.pkg, len(got), got, c.want)
		}
	}
}

// namingViolations lists every identifier and string literal of a core file
// that equals (ignoring case) one of the names, which are device types and
// driver packages. Comments are not looked at.
func namingViolations(fset *token.FileSet, f *ast.File, names []string) []string {
	var out []string
	hit := func(pos token.Pos, s, kind string) {
		for _, n := range names {
			if strings.EqualFold(s, n) {
				out = append(out, fset.Position(pos).String()+": "+kind+" "+strconv.Quote(s)+" names the device type or driver "+n)
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			hit(x.Pos(), x.Name, "identifier")
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				if s, err := strconv.Unquote(x.Value); err == nil {
					hit(x.Pos(), s, "string literal")
				}
			}
		}
		return true
	})
	return out
}

// driverPackages are the packages that drive a load: no core file may name them.
var driverPackages = []string{"ocpp", "profiledev"}

// PER-MAINTAINER-001.C4: the decision core imports no device or driver package
// (the layering check above) and names no compiled device type or driver
// package in an identifier or string literal, so a device of an existing
// control shape is supported without changing scheduling, allocation or
// safety.
func TestCoreNamesNoDeviceTypeOrDriver(t *testing.T) {
	names := append(device.Compiled().Supported(), driverPackages...)
	if len(names) < 3 {
		t.Fatalf("names to refuse %v: the compiled registry is not read", names)
	}
	fset := token.NewFileSet()
	files := 0
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "testdata" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, 0) // no comments: they may say "charger"
		if err != nil {
			return err
		}
		files++
		for _, v := range namingViolations(fset, f, names) {
			t.Error(v)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 10 {
		t.Errorf("the walk found %d core files: it is not scanning the core", files)
	}
}

// PER-MAINTAINER-001.C4: the naming check catches an identifier and a string
// literal that equal a device type or driver, and passes names that merely
// contain one and comments (near-misses).
func TestNamingCheckCatchesDeviceTypesAndDrivers(t *testing.T) {
	cases := []struct {
		src  string
		want int
	}{
		{"package core\nvar charger = 1", 1},
		{"package core\nvar x = \"Charger\"", 1},
		{"package core\nvar x = \"ocpp\"", 1},
		{"package core\nfunc profiledev() {}", 1},
		{"package core\nvar chargerLimit, x = 1, \"charger limit\"", 0},
		{"package core\n// a charger over ocpp\nvar x = 1", 0},
	}
	for _, c := range cases {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "x.go", c.src, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := namingViolations(fset, f, []string{"charger", "ocpp", "profiledev"}); len(got) != c.want {
			t.Errorf("%q: %d findings %v, want %d", c.src, len(got), got, c.want)
		}
	}
}
