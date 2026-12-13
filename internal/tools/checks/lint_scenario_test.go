package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The quality-bounds scenarios (PER-MAINTAINER-001.C6): every clause of the
// requirement criterion has a positive, a near-miss and, where the clause has
// a configured threshold, a boundary case (DEC-VERIFICATION-LEVELS), driven
// through the gate's own boundary: a synthetic module in, the gate's failure
// lines out. The bounds and the set of enabled linters and formatters are
// read from the repository's configuration (DEC-STATIC-ANALYSIS-GATE), never
// written here. Every synthetic function lives in a non-test file, because the
// configuration exempts test files from the complexity, size and duplication
// checks. One linter run serves every case. The run is marked slow: on a CI runner it
// took 1.5 s against the 1 s per-test budget (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY),
// so it runs on demand for this area and in full daily against the main branch.
//
// The exception clauses are proven fast at the exception judgement, by name:
//   - an exception's recorded value: a finding at or below it passes (boundary
//     and near-miss), one above it fails (positive):
//     TestLintFailsUnlistedExceededAndStaleFindings;
//   - each exception recorded with the work that removes it (its owner, one
//     field naming that node): a complete entry passes, one without it fails:
//     TestLintExceptionsAreNamedOwnedAndBounded;
//   - exceptions only ever removed: an unchanged value passes against the main
//     branch (boundary), one raised by one fails (positive), one lowered or
//     dropped passes (near-miss): TestLintExceptionsOnlyShrinkAgainstMain.
//
// That a failing check blocks the merge is not proven here: it is the
// branch-protection side of PER-MAINTAINER-001.C6.

// scenarioBounds are the configured thresholds the boundary cases sit on.
type scenarioBounds struct {
	// complexity is gocyclo's min-complexity: a function above it fails.
	complexity int
	// lines is funlen's lines: a function above it fails.
	lines int
	// clone is dupl's threshold: a clone of at least this many syntax units
	// fails, so the bound itself fails.
	clone int
}

// configInt reads one integer setting of a linter from the configuration.
func configInt(t *testing.T, cfg *LintConfig, linter, setting string) int {
	t.Helper()
	v, ok := cfg.Linters.Settings[linter][setting]
	if !ok {
		t.Fatalf("%s sets no linters.settings.%s.%s", lintConfig, linter, setting)
	}
	n, ok := v.(json.Number)
	if !ok {
		t.Fatalf("%s linters.settings.%s.%s is %v, not a number", lintConfig, linter, setting, v)
	}
	i, err := strconv.Atoi(n.String())
	if err != nil {
		t.Fatalf("%s linters.settings.%s.%s: %v", lintConfig, linter, setting, err)
	}
	return i
}

// repositoryConfig reads the repository's linter configuration, as bytes and
// parsed, with the bounds it sets.
func repositoryConfig(t *testing.T) ([]byte, *LintConfig, scenarioBounds) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", lintConfig))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseConfig(b)
	if err != nil {
		t.Fatal(err)
	}
	// funlen's statement bound is off (zero or below); a configuration that
	// turns it on needs its own boundary case here before it passes.
	if s := configInt(t, cfg, "funlen", "statements"); s > 0 {
		t.Fatalf("%s turns on funlen's statement bound (%d), which has no boundary case here: add one", lintConfig, s)
	}
	return b, cfg, scenarioBounds{
		complexity: configInt(t, cfg, "gocyclo", "min-complexity"),
		lines:      configInt(t, cfg, "funlen", "lines"),
		clone:      configInt(t, cfg, "dupl", "threshold"),
	}
}

// scenario is one case: a non-test file of the synthetic module and the
// gate's verdict on it. fails names the declarations the gate must fail, each
// for the case's linter; a passing case's file must draw no failure at all.
type scenario struct {
	name  string // the clause and the case kind
	file  string
	src   string
	fails []string
}

// complexFunc is a function whose cyclomatic complexity is exactly c: one for
// the function, one for its if, and one for each || in the if's condition.
func complexFunc(name string, c int) string {
	conds := make([]string, c-1)
	for i := range conds {
		conds[i] = fmt.Sprintf("x == %d", i)
	}
	return fmt.Sprintf("// %s has cyclomatic complexity %d.\nfunc %s(x int) int {\n\tif %s {\n\t\treturn 1\n\t}\n\treturn 0\n}\n",
		name, c, name, strings.Join(conds, " || "))
}

// longFunc is a function of n lines between its braces, the length funlen
// measures; its comment lines, which the configuration ignores, are outside.
func longFunc(name string, n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "// %s is %d lines long.\nfunc %s(x int) int {\n\ty := x\n", name, n, name)
	for range n - 2 {
		b.WriteString("\ty++\n")
	}
	b.WriteString("\treturn y\n}\n")
	return b.String()
}

// cloneFunc is a function of exactly units syntax units as the duplication
// check counts them (see cloneUnits): twelve for the declaration, its
// signature, body and return, and the returned sum of operands, two per
// operand less one, with a unary minus on the first operand when units-11 is
// odd.
func cloneFunc(name string, units int) string {
	rest := units - 11
	ops := make([]string, rest/2)
	for i := range ops {
		ops[i] = "a"
	}
	if rest%2 == 1 {
		ops[0] = "-a"
	}
	return fmt.Sprintf("func %s(a int) int {\n\treturn %s\n}\n", name, strings.Join(ops, " + "))
}

// cloneUnits counts the syntax units of the named function in src as the
// duplication check does: every node of its syntax tree, comments aside.
func cloneUnits(t *testing.T, src, name string) int {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "clone.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == name {
			n := 0
			ast.Inspect(fd, func(x ast.Node) bool {
				switch x.(type) {
				case nil, *ast.CommentGroup, *ast.Comment:
					return false
				}
				n++
				return true
			})
			return n
		}
	}
	t.Fatalf("no function %s in\n%s", name, src)
	return 0
}

// scenarios are the cases for every enabled linter and formatter, keyed by
// it, at the configured bounds.
func scenarios(b scenarioBounds) map[string][]scenario {
	pair := func(pkg string, units int) string {
		return "package " + pkg + "\n\n// A is one copy.\n" + cloneFunc("A", units) + "\n// B is the other.\n" + cloneFunc("B", units)
	}
	return map[string][]scenario{
		"gofmt": {
			{"formatting near-miss: a formatted file passes", "fmtok/fmtok.go", "package fmtok\n\n// Spaced is formatted.\nfunc Spaced() int {\n\treturn 1\n}\n", nil},
			{"formatting positive: an unformatted file fails", "fmtbad/fmtbad.go", "package fmtbad\n\n// Spaced is not formatted.\nfunc  Spaced() int {\n\treturn 1\n}\n", []string{"Spaced"}},
		},
		"govet": {
			{"vet near-miss: a function that returns once passes", "vetok/vetok.go", "package vetok\n\n// One returns 1.\nfunc One() int {\n\treturn 1\n}\n", nil},
			{"vet positive: code after a return fails as unreachable", "vetbad/vetbad.go", "package vetbad\n\n// One returns 1, then has code it never reaches.\nfunc One() int {\n\treturn 1\n\treturn 2\n}\n", []string{"One"}},
		},
		"staticcheck": {
			{"staticcheck near-miss: a sleep of a named duration passes", "staticok/staticok.go", "package staticok\n\nimport \"time\"\n\n// Nap sleeps a second.\nfunc Nap() { time.Sleep(time.Second) }\n", nil},
			{"staticcheck positive: a sleep of a bare small number fails", "staticbad/staticbad.go", "package staticbad\n\nimport \"time\"\n\n// Nap sleeps one nanosecond.\nfunc Nap() { time.Sleep(1) }\n", []string{"Nap"}},
		},
		"errcheck": {
			{"errcheck near-miss: a returned error passes", "errok/errok.go", "package errok\n\nimport \"errors\"\n\nfunc fail() error { return errors.ErrUnsupported }\n\n// Drop returns the error.\nfunc Drop() error { return fail() }\n", nil},
			{"errcheck positive: a dropped error fails", "errbad/errbad.go", "package errbad\n\nimport \"errors\"\n\nfunc fail() error { return errors.ErrUnsupported }\n\n// Drop drops the error.\nfunc Drop() { fail() }\n", []string{"Drop"}},
		},
		"unused": {
			{"unused near-miss: an unexported function that is called passes", "usedok/usedok.go", "package usedok\n\nfunc helper() int { return 1 }\n\n// Use calls helper.\nfunc Use() int { return helper() }\n", nil},
			{"unused positive: an unexported function never called fails", "usedbad/usedbad.go", "package usedbad\n\nfunc helper() int { return 1 }\n", []string{"helper"}},
		},
		"ineffassign": {
			{"ineffassign near-miss: an assignment read on one path passes", "ineffok/ineffok.go", "package ineffok\n\n// Pick keeps n unless it is positive.\nfunc Pick(n int) int {\n\tx := n\n\tif n > 0 {\n\t\tx = 2\n\t}\n\treturn x\n}\n", nil},
			{"ineffassign positive: an assignment never read fails", "ineffbad/ineffbad.go", "package ineffbad\n\n// Pick always gives 2.\nfunc Pick(n int) int {\n\tx := n\n\tx = 2\n\treturn x\n}\n", []string{"Pick"}},
		},
		"gocyclo": {
			{"complexity near-miss: a function one below the bound passes", "cyclonear/cyclonear.go", "package cyclonear\n\n" + complexFunc("Under", b.complexity-1), nil},
			{"complexity boundary: a function exactly at the bound passes", "cycloat/cycloat.go", "package cycloat\n\n" + complexFunc("At", b.complexity), nil},
			{"complexity positive: a function one over the bound fails", "cycloover/cycloover.go", "package cycloover\n\n" + complexFunc("Over", b.complexity+1), []string{"Over"}},
		},
		"funlen": {
			{"size near-miss: a function one line below the bound passes", "sizenear/sizenear.go", "package sizenear\n\n" + longFunc("Under", b.lines-1), nil},
			{"size boundary: a function exactly at the bound passes", "sizeat/sizeat.go", "package sizeat\n\n" + longFunc("At", b.lines), nil},
			{"size positive: a function one line over the bound fails", "sizeover/sizeover.go", "package sizeover\n\n" + longFunc("Over", b.lines+1), []string{"Over"}},
		},
		"dupl": {
			{"duplication near-miss: a clone one unit under the bound passes", "dupnear/dupnear.go", pair("dupnear", b.clone-1), nil},
			{"duplication boundary: a clone exactly at the bound fails", "dupat/dupat.go", pair("dupat", b.clone), []string{"A", "B"}},
		},
	}
}

// PER-MAINTAINER-001.C6, DEC-VERIFICATION-LEVELS, DEC-STATIC-ANALYSIS-GATE:
// the code is held within the configured complexity and size bounds, free of
// every defect class the configured analysis detects, and formatted, each
// clause proven by its cases through the gate with the pinned linter and the
// repository's configuration:
//   - complexity bound: near-miss one below passes, boundary at the bound
//     passes, positive one over fails measured at the bound plus one;
//   - size bound: the same, in lines;
//   - duplication bound (a minimum clone size, so the bound itself fails):
//     near-miss one syntax unit under passes, boundary at the bound fails;
//   - formatting and each other enabled linter, which has no threshold and so
//     no boundary case: near-miss clean code passes, positive seeded code
//     fails.
//
// The case set is the configuration's enable lists: an enabled linter or
// formatter with no case, or a case for one not enabled, fails. An absent
// linter skips; a present one that is not the pinned release fails.
func TestLintScenariosHoldEachClauseAtItsBound(t *testing.T) {
	t0 := time.Now()
	linter := pinnedLinter(t)
	config, cfg, bounds := repositoryConfig(t)
	cases := scenarios(bounds)

	enabled := slices.Concat(cfg.Linters.Enable, cfg.Formatters.Enable)
	for _, l := range enabled {
		if len(cases[l]) == 0 {
			t.Errorf("enabled %s has no scenario: add its near-miss and positive cases", l)
		}
	}
	for l := range cases {
		if !slices.Contains(enabled, l) {
			t.Errorf("scenario for %s, which %s does not enable", l, lintConfig)
		}
	}

	// The clone pair's sizes are the ones the duplication check counts, so
	// the near-miss sits one unit under the bound and the boundary on it.
	for _, c := range cases["dupl"] {
		want := bounds.clone
		if c.fails == nil {
			want--
		}
		for _, fn := range []string{"A", "B"} {
			if got := cloneUnits(t, c.src, fn); got != want {
				t.Fatalf("%s: %s is %d syntax units, want %d", c.name, fn, got, want)
			}
		}
	}

	dir := t.TempDir()
	files := map[string]string{
		"go.mod":   "module example.com/scenarios\n\ngo 1.26\n",
		lintConfig: string(config),
	}
	for _, cs := range cases {
		for _, c := range cs {
			if strings.HasSuffix(c.file, "_test.go") {
				t.Fatalf("%s: %s is a test file, which the bounds exempt", c.name, c.file)
			}
			files[c.file] = c.src
		}
	}
	fixture(t, dir, files)
	t.Chdir(dir)
	t1 := time.Now()
	_ = VerifyLinter(linter, runtime.GOOS, runtime.GOARCH)
	t2 := time.Now()
	findings, err := runLinter(io.Discard, linter)
	t.Errorf("TIMING setup=%v verify=%v runLinter(incl verify)=%v cpus=%d", t1.Sub(t0), t2.Sub(t1), time.Since(t2), runtime.NumCPU())
	if err != nil {
		t.Fatal(err)
	}
	Place(".", findings)
	failed := Judge(findings, nil, nil, false, exceptionsFile)

	// failuresIn are the gate's failure lines for file, and those for
	// declaration decl and linter l among them.
	failuresIn := func(file, decl, l string) (all, named []string) {
		for _, f := range failed {
			if !strings.HasPrefix(f, "lint "+file+":") {
				continue
			}
			all = append(all, f)
			if strings.Contains(f, " "+decl+": "+l+": ") {
				named = append(named, f)
			}
		}
		return all, named
	}
	for _, l := range enabled {
		for _, c := range cases[l] {
			t.Run(c.name, func(t *testing.T) {
				all, _ := failuresIn(c.file, "", l)
				if len(c.fails) == 0 {
					if len(all) != 0 {
						t.Errorf("the gate fails it: %q", all)
					}
					return
				}
				for _, decl := range c.fails {
					if _, named := failuresIn(c.file, decl, l); len(named) != 1 {
						t.Errorf("%d %s failures for %s, want 1; the file's failures: %q", len(named), l, decl, all)
					}
				}
			})
		}
	}

	// The positive cases of the measured bounds fail measured exactly one
	// over the bound, so the boundary cases sit exactly on it.
	for _, m := range []struct {
		linter, file string
		bound        int
	}{
		{"gocyclo", "cycloover/cycloover.go", bounds.complexity},
		{"funlen", "sizeover/sizeover.go", bounds.lines},
	} {
		for _, f := range findings {
			if f.File != m.file || f.Linter != m.linter {
				continue
			}
			if v, ok := measured(f); !ok || v != m.bound+1 {
				t.Errorf("%s positive case measured %d (%v), want %d: %s", m.linter, v, ok, m.bound+1, f.Text)
			}
		}
	}
}
