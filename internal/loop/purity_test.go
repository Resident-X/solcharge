package loop_test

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

// clockCalls are the standard library's ways of reading the real clock.
var clockCalls = map[string]bool{"Now": true, "Since": true, "Until": true, "Sleep": true, "After": true,
	"AfterFunc": true, "Tick": true, "NewTimer": true, "NewTicker": true}

// clockReads lists each use of the real clock in one parsed file.
func clockReads(rel string, f *ast.File) []string {
	var found []string
	names := map[string]bool{}
	for _, im := range f.Imports {
		if path, _ := strconv.Unquote(im.Path.Value); path == "time" {
			n := "time"
			if im.Name != nil {
				n = im.Name.Name
			}
			names[n] = true
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if x, ok := sel.X.(*ast.Ident); ok && names[x.Name] && clockCalls[sel.Sel.Name] {
				found = append(found, rel+": time."+sel.Sel.Name)
			}
		}
		return true
	})
	return found
}

// ioImports lists each import of a host I/O package (os, net and what is under
// them) in one parsed file.
func ioImports(rel string, f *ast.File) []string {
	var out []string
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		if p == "os" || p == "net" || strings.HasPrefix(p, "os/") || strings.HasPrefix(p, "net/") {
			out = append(out, rel+": imports "+p)
		}
	}
	return out
}

// DEC-LAYERED-PURE-DECISION-CORE, OBL-LOCAL-CORE-001.C3: the control loop is the only place the
// clock is read: it reads it through the clock it is given, and no
// production file of the system reads the real clock but the real clock's
// own (the checks tool aside, which runs no control).
func TestOnlyTheLoopReadsTheClock(t *testing.T) {
	var found []string
	for _, root := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel := filepath.ToSlash(p)
			if d.IsDir() && (strings.HasSuffix(rel, "internal/tools") || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") ||
				strings.HasSuffix(rel, "internal/clock/clock.go") {
				return nil
			}
			f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
			if err != nil {
				return err
			}
			found = append(found, clockReads(rel, f)...)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range found {
		t.Errorf("%s reads the real clock outside the clock the loop is given", f)
	}
}

// OBL-LOCAL-CORE-001.C3: the control loop imports no I/O package (os, net), so
// it cannot itself wait on anything off the host: it acts on what it is handed.
func TestLoopImportsNoIOPackage(t *testing.T) {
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
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		files++
		for _, v := range ioImports(p, f) {
			t.Error(v)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatal("no loop source files: the walk is not finding the loop")
	}
}

// OBL-LOCAL-CORE-001.C3: the loop's gates catch a real-clock read and an I/O
// import, and let the time package's types and unrelated packages through, so
// neither can pass vacuously nor forbid the injected clock.
func TestLoopGateCatchesViolations(t *testing.T) {
	cases := []struct {
		src       string
		clk, ioim int
	}{
		{"package loop\nimport \"time\"\nfunc f(now time.Time, d time.Duration) time.Time { return now.Add(d) }", 0, 0},
		{"package loop\nimport \"time\"\nfunc f() time.Time { return time.Now() }", 1, 0},
		{"package loop\nimport t \"time\"\nfunc f() { t.Sleep(1) }", 1, 0},
		{"package loop\nimport \"time\"\nfunc f() { <-time.After(1) }", 1, 0},
		{"package loop\nimport \"os\"\nvar x = os.Args", 0, 1},
		{"package loop\nimport \"net\"\nvar x net.Conn", 0, 1},
		{"package loop\nimport \"net/http\"", 0, 1},
		{"package loop\nimport \"os/exec\"", 0, 1},
		{"package loop\nimport \"network\"", 0, 0},
		{"package loop\nimport \"osx\"", 0, 0},
		{"package loop\nimport \"io\"\nimport \"fmt\"", 0, 0},
	}
	for _, c := range cases {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", c.src, 0)
		if err != nil {
			t.Fatalf("%s: %v", c.src, err)
		}
		if got := clockReads("x.go", f); len(got) != c.clk {
			t.Errorf("%s: %d clock reads %v, want %d", c.src, len(got), got, c.clk)
		}
		if got := ioImports("x.go", f); len(got) != c.ioim {
			t.Errorf("%s: %d I/O imports %v, want %d", c.src, len(got), got, c.ioim)
		}
	}
}
