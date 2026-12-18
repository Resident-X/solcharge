package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// DEC-STATIC-ANALYSIS-GATE: each finding is placed in the declaration that
// holds it: a function, a method by its receiver's type, a type, variable or
// constant by its name, and the file itself outside any declaration or where
// the file does not parse; the linter's JSON output is read for each finding's
// file, line, linter and message.
// PER-MAINTAINER-001.C6
func TestLintFindingsArePlacedInTheirDeclaration(t *testing.T) {
	src := `package p

import "fmt"

// Doc of F.
func F() {
	fmt.Println()
}

type T struct{ n int }

func (t *T) Ptr() {}

func (t T) Val() {}

type G[K comparable] struct{}

func (g *G[K]) Gen() {}

var (
	a = 1
	b = func() int {
		return 2
	}()
)

const c = 3
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	for line, want := range map[int]string{
		1: fileDeclaration, 3: fileDeclaration, 5: "F", 7: "F", 10: "T", 12: "(*T).Ptr", 14: "T.Val",
		18: "(*G).Gen", 20: "a", 21: "a", 23: "b", 27: "c", 28: fileDeclaration,
	} {
		if got := DeclarationAt(fset, f, line); got != want {
			t.Errorf("line %d: %q, want %q", line, got, want)
		}
	}

	dir := t.TempDir()
	fixture(t, dir, map[string]string{"x/p.go": src, "x/broken.go": "package p\n\nfunc {\n"})
	findings, err := ParseLint(strings.NewReader(`{"Issues":[` +
		`{"FromLinter":"errcheck","Text":"Error return value is not checked","Pos":{"Filename":"x/p.go","Line":7}},` +
		`{"FromLinter":"unused","Text":"var a is unused","Pos":{"Filename":"x/p.go","Line":21}},` +
		`{"FromLinter":"typecheck","Text":"expected name","Pos":{"Filename":"x/broken.go","Line":3}},` +
		`{"FromLinter":"gofmt","Text":"File is not properly formatted","Pos":{"Filename":"x/gone.go","Line":1}}` +
		`],"Report":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	Place(dir, findings)
	want := []Finding{
		{File: "x/p.go", Line: 7, Declaration: "F", Linter: "errcheck", Text: "Error return value is not checked"},
		{File: "x/p.go", Line: 21, Declaration: "a", Linter: "unused", Text: "var a is unused"},
		{File: "x/broken.go", Line: 3, Declaration: fileDeclaration, Linter: "typecheck", Text: "expected name"},
		{File: "x/gone.go", Line: 1, Declaration: fileDeclaration, Linter: "gofmt", Text: "File is not properly formatted"},
	}
	if !slices.Equal(findings, want) {
		t.Errorf("placed %+v,\nwant %+v", findings, want)
	}
	for _, bad := range []string{
		`{"Issues":`,
		`{"Issues":[{"Text":"no linter","Pos":{"Filename":"a.go","Line":1}}]}`,
		`{"Issues":[{"FromLinter":"errcheck","Text":"x","Pos":{"Filename":"a.go","Line":1}}],"issues":[]}`,
		`{"Issues":[{"FromLinter":"errcheck","Text":"x","Pos":{"Filename":"../core/core.go","Line":1}}]}`,
		`{"Issues":[{"FromLinter":"errcheck","Text":"x","Pos":{"Filename":"x/../../core.go","Line":1}}]}`,
		`{"Issues":[{"FromLinter":"errcheck","Text":"x","Pos":{"Filename":"/abs/core.go","Line":1}}]}`,
	} {
		if _, err := ParseLint(strings.NewReader(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	if got, err := ParseLint(strings.NewReader(`{"Issues":null,"Report":{}}`)); err != nil || len(got) != 0 {
		t.Errorf("no findings: %v, %v", got, err)
	}
}

// PER-MAINTAINER-001.C6: an exception names its file, declaration, linter and
// the node whose work removes it; a size or complexity exception records its
// measured value and no other does; one place is listed once; anything else
// in the list is refused, naming the entry.
// DEC-STATIC-ANALYSIS-GATE
func TestLintExceptionsAreNamedOwnedAndBounded(t *testing.T) {
	good := `[
		{"file":"a.go","declaration":"F","linter":"gocyclo","value":31,"owner":"DEC-X"},
		{"file":"a.go","declaration":"F","linter":"funlen","value":120,"owner":"SOL-MAINT-Y"},
		{"file":"a.go","declaration":"F","linter":"errcheck","owner":"DEC-X"}
	]`
	list, err := ParseExceptions([]byte(good))
	if err != nil || len(list) != 3 || list[0].Value != 31 || list[1].Owner != "SOL-MAINT-Y" {
		t.Fatalf("%+v, %v", list, err)
	}
	for in, want := range map[string]string{
		`{}`: "not a JSON list",
		`[{"file":"a.go","declaration":"F","linter":"errcheck","owner":"DEC-X","why":"x"}]`: "unknown field",
		`[{"file":"","declaration":"F","linter":"errcheck","owner":"DEC-X"}]`:               "must name its file, declaration and linter",
		`[{"file":"a.go","declaration":" ","linter":"errcheck","owner":"DEC-X"}]`:           "must name its file, declaration and linter",
		`[{"file":"a.go","declaration":"F","linter":"","owner":"DEC-X"}]`:                   "must name its file, declaration and linter",
		`[{"file":"a.go","declaration":"F","linter":"errcheck"}]`:                           `owner "" is not a graph node ID`,
		`[{"file":"a.go","declaration":"F","linter":"errcheck","owner":"someone"}]`:         `owner "someone" is not a graph node ID`,
		`[{"file":"a.go","declaration":"F","linter":"gocyclo","owner":"DEC-X"}]`:            "a gocyclo exception must record the measured value",
		`[{"file":"a.go","declaration":"F","linter":"funlen","value":0,"owner":"DEC-X"}]`:   "a funlen exception must record the measured value",
		`[{"file":"a.go","declaration":"F","linter":"errcheck","value":3,"owner":"DEC-X"}]`: "errcheck measures no value",
		`[{"file":"a.go","declaration":"F","linter":"errcheck","owner":"DEC-X"},` +
			`{"file":"a.go","declaration":"F","linter":"errcheck","owner":"DEC-Z"}]`: `entry 2 {"file":"a.go","declaration":"F","linter":"errcheck"}: listed twice`,
		`[{"file":"a.go","declaration":"F","linter":"errcheck","linter":"gofmt","owner":"DEC-X"}]`: `key "linter" at [0].linter repeats "linter"`,
		`[{"file":"a.go","declaration":"F","linter":"errcheck","Linter":"gofmt","owner":"DEC-X"}]`: `key "Linter" at [0].Linter repeats "linter"`,
		`[{"file":"a.go","declaration":"F","Linter":"errcheck","owner":"DEC-X"}]`:                  `key "Linter" at [0].Linter is not lowercase`,
		`[] []`: "more than one JSON value",
	} {
		if _, err := ParseExceptions([]byte(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", in, err, want)
		}
	}
}

// exc and found build an exception and a finding at one place.
func exc(file, decl, linter string, value int, owner string) Exception {
	return Exception{File: file, Declaration: decl, Linter: linter, Value: value, Owner: owner}
}

func found(file string, line int, decl, linter, text string) Finding {
	return Finding{File: file, Line: line, Declaration: decl, Linter: linter, Text: text}
}

// PER-MAINTAINER-001.C6: a finding no exception names fails, named by file,
// declaration, linter and message, and so does one of another linter in an
// excepted declaration; a size or complexity finding above its recorded value
// fails, at or below it passes; an exception that matches no finding fails as
// stale, naming the entry to delete and its owner. Every line says what to
// change.
// DEC-STATIC-ANALYSIS-GATE
func TestLintFailsUnlistedExceededAndStaleFindings(t *testing.T) {
	const list = "lint-exceptions.json"
	exceptions := []Exception{
		exc("core/core.go", "Decide", "gocyclo", 74, "DEC-CORE-PER-KIND-CONTROLLER"),
		exc("core/core.go", "Decide", "funlen", 135, "DEC-CORE-PER-KIND-CONTROLLER"),
		exc("oracle/engine.go", "(*tick).charge", "errcheck", 0, "DEC-REBUILD-WITH-PREDECESSOR-PARITY"),
		exc("core/core.go", "gone", "funlen", 120, "SOL-MAINT-OWNER"),
	}
	findings := []Finding{
		found("core/core.go", 556, "Decide", "gocyclo", "cyclomatic complexity 74 of func `Decide` is high (> 30)"),
		found("core/core.go", 556, "Decide", "funlen", "Function 'Decide' is too long (136 > 100)"),
		found("core/core.go", 600, "Decide", "errcheck", "Error return value of `f.Close` is not checked"),
		found("oracle/engine.go", 600, "(*tick).charge", "errcheck", "Error return value of `x` is not checked"),
		found("oracle/engine.go", 610, "(*tick).charge", "errcheck", "Error return value of `y` is not checked"),
		found("site/site.go", 3, fileDeclaration, "gofmt", "File is not properly formatted"),
	}
	got := Judge(findings, exceptions, nil, false, list)
	want := []string{
		"lint core/core.go:556 Decide: funlen: Function 'Decide' is too long (136 > 100) (measured 136, above the 135 lint-exceptions.json records for DEC-CORE-PER-KIND-CONTROLLER: bring it back to 135 or below)",
		"lint core/core.go:600 Decide: errcheck: Error return value of `f.Close` is not checked (fix it: no exception in lint-exceptions.json covers it, and the list only shrinks)",
		"lint site/site.go:3 (file): gofmt: File is not properly formatted (fix it: no exception in lint-exceptions.json covers it, and the list only shrinks)",
		`lint stale exception: delete {"file":"core/core.go","declaration":"gone","linter":"funlen"} (owner SOL-MAINT-OWNER) from lint-exceptions.json: it matches no finding`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("failures:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// At or below the recorded value passes; every exception used, nothing fails.
	below := []Finding{
		found("core/core.go", 556, "Decide", "gocyclo", "cyclomatic complexity 60 of func `Decide` is high (> 30)"),
		found("core/core.go", 556, "Decide", "funlen", "Function 'Decide' is too long (135 > 100)"),
		found("oracle/engine.go", 600, "(*tick).charge", "errcheck", "Error return value of `x` is not checked"),
		found("core/core.go", 900, "gone", "funlen", "Function 'gone' is too long (101 > 100)"),
	}
	if got := Judge(below, exceptions, exceptions, true, list); len(got) != 0 {
		t.Errorf("within the recorded values: %q", got)
	}

	// A bound finding whose message carries no value is not covered.
	odd := []Finding{found("core/core.go", 556, "Decide", "gocyclo", "cyclomatic complexity high of func `Decide`")}
	if got := Judge(odd, exceptions[:1], nil, false, list); len(got) != 1 || !strings.Contains(got[0], "its measured value cannot be read") {
		t.Errorf("unreadable value: %q", got)
	}
}

// DEC-STATIC-ANALYSIS-GATE: a function-scoped finding is judged only where
// its message's function is declared. Each linter's naming of a function, a
// method on a value and on a pointer, and a generic type's method matches
// the declaration Place resolved; a finding whose message names another
// function, or none, fails naming both and is not covered by the exception
// recorded for the declaration at its position, which goes stale.
func TestLintFunctionFindingsMustNameTheirDeclaration(t *testing.T) {
	for _, f := range []Finding{
		found("a.go", 1, "Free", "gocyclo", "cyclomatic complexity 36 of func `Free` is high (> 30)"),
		found("a.go", 1, "(*T).Ptr", "gocyclo", "cyclomatic complexity 36 of func `(*T).Ptr` is high (> 30)"),
		found("a.go", 1, "T.Val", "gocyclo", "cyclomatic complexity 36 of func `(T).Val` is high (> 30)"),
		found("a.go", 1, "(*G).Gen", "gocognit", "cognitive complexity 35 of func `(*G).Gen` is high (> 30)"),
		found("a.go", 1, "Free", "funlen", "Function 'Free' is too long (107 > 100)"),
		found("a.go", 1, "(*T).Ptr", "funlen", "Function 'Ptr' has too many statements (50 > 40)"),
		found("a.go", 1, "T.Val", "cyclop", "calculated cyclomatic complexity for function Val is 36, max is 10"),
		found("a.go", 1, "Free", "errcheck", "Error return value of `os.Remove` is not checked"),
	} {
		if why := Misplaced(f); why != "" {
			t.Errorf("%s %s %q: %s", f.Declaration, f.Linter, f.Text, why)
		}
	}
	for _, f := range []Finding{
		found("a.go", 1, "Decide", "gocyclo", "cyclomatic complexity 40 of func `Moved` is high (> 30)"),
		found("a.go", 1, "T.Val", "gocyclo", "cyclomatic complexity 40 of func `(*T).Val` is high (> 30)"),
		found("a.go", 1, "(*T).Ptr", "funlen", "Function 'Other' is too long (107 > 100)"),
		found("a.go", 1, fileDeclaration, "funlen", "Function 'Free' is too long (107 > 100)"),
		found("a.go", 1, "Decide", "cyclop", "calculated cyclomatic complexity for function Moved is 36, max is 10"),
		found("a.go", 1, "Decide", "gocognit", "too complex"),
	} {
		if Misplaced(f) == "" {
			t.Errorf("%s %s %q was taken as placed", f.Declaration, f.Linter, f.Text)
		}
	}

	exceptions := []Exception{exc("core/core.go", "Decide", "gocyclo", 74, "DEC-CORE-PER-KIND-CONTROLLER")}
	moved := []Finding{found("core/core.go", 4, "Decide", "gocyclo", "cyclomatic complexity 40 of func `Moved` is high (> 30)")}
	want := []string{
		"lint core/core.go:4 Decide: gocyclo: cyclomatic complexity 40 of func `Moved` is high (> 30) (it measures function Moved but its position is in Decide, so no exception for Decide covers it)",
		`lint stale exception: delete {"file":"core/core.go","declaration":"Decide","linter":"gocyclo"} (owner DEC-CORE-PER-KIND-CONTROLLER) from lint-exceptions.json: it matches no finding`,
	}
	if got := Judge(moved, exceptions, exceptions, true, "lint-exceptions.json"); !slices.Equal(got, want) {
		t.Errorf("failures:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// PER-MAINTAINER-001.C6: compared with the main branch's list, an exception
// main lacks, or one recording a higher value than main's, fails (positive:
// raised by one); keeping every value unchanged passes (boundary); dropping or
// lowering one passes (near-miss); with no list on main the first list lands
// as the baseline.
// DEC-STATIC-ANALYSIS-GATE, DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY
func TestLintExceptionsOnlyShrinkAgainstMain(t *testing.T) {
	const list = "lint-exceptions.json"
	onMain := []Exception{
		exc("a.go", "F", "gocyclo", 40, "DEC-X"),
		exc("a.go", "G", "errcheck", 0, "DEC-X"),
		exc("b.go", "H", "funlen", 150, "DEC-X"),
	}
	findings := []Finding{
		found("a.go", 1, "F", "gocyclo", "cyclomatic complexity 41 of func `F` is high (> 30)"),
		found("a.go", 9, "G", "errcheck", "Error return value is not checked"),
		found("c.go", 2, "N", "unused", "func N is unused"),
	}
	grown := []Exception{
		exc("a.go", "F", "gocyclo", 41, "DEC-X"),
		exc("a.go", "G", "errcheck", 0, "DEC-X"),
		exc("c.go", "N", "unused", 0, "DEC-X"),
	}
	got := Judge(findings, grown, onMain, true, list)
	want := []string{
		`lint exception raised: {"file":"a.go","declaration":"F","linter":"gocyclo"} records 41 where the main branch's lint-exceptions.json records 40: restore 40 and bring the finding back within it`,
		`lint exception added: {"file":"c.go","declaration":"N","linter":"unused"} (owner DEC-X) is not in the main branch's lint-exceptions.json: remove it and fix the finding, the list only shrinks`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("failures:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// The same list with no list on main is the baseline: nothing to compare.
	if got := Judge(findings, grown, nil, false, list); len(got) != 0 {
		t.Errorf("baseline: %q", got)
	}
	// The list unchanged from main's, each value-bearing entry at the value
	// main records, passes.
	same := []Finding{
		found("a.go", 1, "F", "gocyclo", "cyclomatic complexity 40 of func `F` is high (> 30)"),
		found("a.go", 9, "G", "errcheck", "Error return value is not checked"),
		found("b.go", 4, "H", "funlen", "Function 'H' is too long (150 > 100)"),
	}
	if got := Judge(same, onMain, onMain, true, list); len(got) != 0 {
		t.Errorf("unchanged list: %q", got)
	}
	// Dropping an entry and lowering another passes.
	shrunk := []Exception{exc("a.go", "F", "gocyclo", 39, "DEC-X")}
	low := []Finding{found("a.go", 1, "F", "gocyclo", "cyclomatic complexity 39 of func `F` is high (> 30)")}
	if got := Judge(low, shrunk, onMain, true, list); len(got) != 0 {
		t.Errorf("shrunk list: %q", got)
	}
}

// PER-MAINTAINER-001.C6: the repository's own exceptions list parses, and
// each of its entries names a living decision or solution as its owner, by
// the file a graph node is stored in.
// DEC-STATIC-ANALYSIS-GATE
func TestRepositoryExceptionsAreOwned(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	b, err := os.ReadFile(filepath.Join(root, "lint-exceptions.json"))
	if err != nil {
		t.Fatal(err)
	}
	list, err := ParseExceptions(b)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		matches, err := filepath.Glob(filepath.Join(root, "specs", "*", e.Owner+".req.yaml"))
		if err != nil || len(matches) != 1 {
			t.Errorf("%s: owner %s is not a node in specs/ (%v)", e, e.Owner, err)
			continue
		}
		node, err := os.ReadFile(matches[0])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(node), "\nstatus: active\n") {
			t.Errorf("%s: owner %s is not active", e, e.Owner)
		}
	}
}

// PER-MAINTAINER-001.C6: no comment in the code can hide a finding from the
// gate: a nolint directive, in any of the forms the linter reads, and a
// generated-code header each fail, named by file, line, declaration and rule,
// in every Go file of the module, tests included, nested packages included,
// and in a file that does not parse; prose that mentions either does not. A
// second module (a go.mod below the root, which the module's checks neither
// lint nor test) fails too, as does a Go file in a directory ./... skips
// (testdata, or a name starting with _ or .), which builds but is never
// linted.
// DEC-STATIC-ANALYSIS-GATE
func TestLintRefusesSuppressionComments(t *testing.T) {
	src := `// Code generated by hand. DO NOT EDIT.

package p

import "os"

// F mentions a //nolint directive and the words nolint and DO NOT EDIT in prose.
func F() {
	os.Remove("a") //nolint:errcheck
	os.Remove("b") // nolint
	/* nolint:errcheck */
	s := "//nolint:errcheck in a string is no comment"
	_ = s
}

/*
 * nolint:all
 */
var v = 1 //NOLINT is not read as a directive
//line other.go:4
func G() { /*line other.go:9*/ }

// line 3 of a table is prose, not a directive
var w = 2 //lineup is not one either
`
	nolint := suppressionRules["nolint"]
	want := []string{
		"lint x/p.go:1 (file): generated: " + suppressionRules["generated"],
		"lint x/p.go:9 F: nolint: " + nolint,
		"lint x/p.go:10 F: nolint: " + nolint,
		"lint x/p.go:11 F: nolint: " + nolint,
		"lint x/p.go:17 (file): nolint: " + nolint,
		"lint x/p.go:20 G: line: " + suppressionRules["line"],
		"lint x/p.go:21 G: line: " + suppressionRules["line"],
	}
	if got := SuppressionsIn("x/p.go", []byte(src)); !slices.Equal(got, want) {
		t.Errorf("failures:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	broken := "package p\n\nfunc {\n\tos.Remove(\"a\") //nolint\n/*line x.go:1*/ }\n//line x.go:2\n"
	if got := SuppressionsIn("b.go", []byte(broken)); !slices.Equal(got, []string{
		"lint b.go:4 (file): nolint: " + nolint,
		"lint b.go:5 (file): line: " + suppressionRules["line"],
		"lint b.go:6 (file): line: " + suppressionRules["line"],
	}) {
		t.Errorf("unparsed file: %q", got)
	}

	dir := t.TempDir()
	fixture(t, dir, map[string]string{
		"a.go":                 "package a\n\nfunc A() {} //nolint\n",
		"deep/inner/b_test.go": "package inner\n\n//nolint:unused\nfunc b() {}\n",
		"clean/c.go":           "package clean\n\n// C is clean.\nfunc C() {}\n",
		"notes.txt":            "//nolint\n",
		".tools/x/t.go":        "package x //nolint\n",
		".tools/x/go.mod":      "module x\n",
		"vendor/v/v.go":        "package v //nolint\n",
		"go.mod":               "module example.com/m\n",
		"deep/inner/go.mod":    "module example.com/inner\n",
		"_x/x.go":              "package x\n",
		"a/testdata/t.go":      "package t\n",
		"a/.hidden/deep/h.go":  "package h\n",
		"a/b_c/ok.go":          "package ok\n",
		"a/testdata/data.txt":  "not go\n",
		"a/vendor/w/w.go":      "package w\n",
		"vendor/modules.txt":   "# no Go file, no failure\n",
		".tools/golangci-lint": "binary\n",
		".git/x/g.go":          "package g //nolint\n",
	})
	got, err := ScanModule(dir)
	unlinted := suppressionRules["unlinted"]
	want = []string{
		"lint .tools/x/go.mod:1 (file): module: " + suppressionRules["module"],
		"lint .tools/x/t.go:1 (file): unlinted: " + unlinted,
		"lint .tools/x/t.go:1 (file): nolint: " + nolint,
		"lint _x/x.go:1 (file): unlinted: " + unlinted,
		"lint a/.hidden/deep/h.go:1 (file): unlinted: " + unlinted,
		"lint a/testdata/t.go:1 (file): unlinted: " + unlinted,
		"lint a/vendor/w/w.go:1 (file): unlinted: " + vendoredCode,
		"lint a.go:3 A: nolint: " + nolint,
		"lint deep/inner/b_test.go:3 b: nolint: " + nolint,
		"lint deep/inner/go.mod:1 (file): module: " + suppressionRules["module"],
		"lint vendor/v/v.go:1 (file): unlinted: " + vendoredCode,
		"lint vendor/v/v.go:1 (file): nolint: " + nolint,
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("module scan: %q, %v\nwant %q", got, err, want)
	}
	if _, err := ScanModule(filepath.Join(dir, "missing")); err == nil {
		t.Error("a module that cannot be read passed")
	}
}

// fakeGit answers git with the output or error given for each argument list,
// failing any call it was not given.
func fakeGit(t *testing.T, answers map[string]string, fails map[string]error) gitRunner {
	return func(args ...string) (string, error) {
		k := strings.Join(args, " ")
		if err, ok := fails[k]; ok {
			return "", err
		}
		out, ok := answers[k]
		if !ok {
			t.Errorf("unexpected git %s", k)
			return "", errors.New("unexpected")
		}
		return out, nil
	}
}

// PER-MAINTAINER-001.C6, DEC-STATIC-ANALYSIS-GATE: a gate input (the
// exceptions list, the linter's configuration) is compared with origin/main's
// copy, and skipped as the baseline only when no file anywhere on main has its
// name; when main holds one elsewhere (the module moved), it fails naming both
// paths; any git error fails closed showing the error. The ref is fixed, so
// no change can compare its list with itself.
func TestLintBaselineOnlyWhenMainHoldsNoList(t *testing.T) {
	resolve := map[string]string{
		"rev-parse --verify --quiet origin/main^{commit}": "abc\n",
		"rev-parse --show-prefix":                         "\n",
	}
	tree := func(names ...string) map[string]string {
		a := map[string]string{"ls-tree -r -z --full-tree --name-only origin/main^{commit}": strings.Join(names, "\x00") + "\x00"}
		for k, v := range resolve {
			a[k] = v
		}
		return a
	}
	var w bytes.Buffer

	// Baseline: main holds no file of that name.
	for _, name := range []string{exceptionsFile, lintConfig} {
		w.Reset()
		b, onMain, err := mainFile(&w, fakeGit(t, tree("go.mod", "internal/a.go"), nil), name)
		if err != nil || onMain || b != nil || !strings.Contains(w.String(), "origin/main holds no "+name+": this one lands as the baseline") {
			t.Errorf("baseline %s: %q %v %v\n%s", name, b, onMain, err, w.String())
		}
	}

	// Main holds it at the same path: compared.
	answers := tree("go.mod", "lint-exceptions.json")
	answers["show origin/main:lint-exceptions.json"] = "[]"
	if b, onMain, err := mainFile(&w, fakeGit(t, answers, nil), exceptionsFile); err != nil || !onMain || string(b) != "[]" {
		t.Errorf("same path: %q %v %v", b, onMain, err)
	}

	// From a subdirectory, the path is read from the root.
	sub := tree("tools/.golangci.json")
	sub["rev-parse --show-prefix"] = "tools/\n"
	sub["show origin/main:tools/.golangci.json"] = "{}"
	if _, onMain, err := mainFile(&w, fakeGit(t, sub, nil), lintConfig); err != nil || !onMain {
		t.Errorf("from a subdirectory: %v %v", onMain, err)
	}

	// The module moved to another directory while main holds the list at
	// the root.
	moved := tree("lint-exceptions.json")
	moved["rev-parse --show-prefix"] = "cfg/\n"
	_, _, err := mainFile(&w, fakeGit(t, moved, nil), exceptionsFile)
	if err == nil || err.Error() != "the checks read cfg/lint-exceptions.json but origin/main holds it at lint-exceptions.json: keep it where the main branch has it, so it is compared with main's" {
		t.Errorf("moved: %v", err)
	}

	// Every git error fails closed and shows the error.
	gitErr := errors.New("git: fatal: bad object")
	for call := range tree() {
		fails := map[string]error{call: gitErr}
		if strings.HasPrefix(call, "rev-parse --verify") {
			// An unresolved ref is fetched once and resolved again.
			fails["fetch --quiet --no-tags --depth=1 origin +refs/heads/main:refs/remotes/origin/main"] = gitErr
		}
		if _, _, err := mainFile(&w, fakeGit(t, tree("lint-exceptions.json"), fails), exceptionsFile); err == nil || !strings.Contains(err.Error(), "fatal: bad object") {
			t.Errorf("git %s failing: %v", call, err)
		}
	}
	showFails := map[string]error{"show origin/main:lint-exceptions.json": gitErr}
	if _, _, err := mainFile(&w, fakeGit(t, tree("lint-exceptions.json"), showFails), exceptionsFile); err == nil || !strings.Contains(err.Error(), "fatal: bad object") {
		t.Errorf("git show failing: %v", err)
	}
}

// PER-MAINTAINER-001.C6, DEC-STATIC-ANALYSIS-GATE: the gate runs the linter
// lint:install put in the tools directory, never one the change supplies, so
// each file git tracks there fails by name and rule, none passes, and a git
// error fails closed showing the error.
func TestLintRefusesTrackedTools(t *testing.T) {
	call := "ls-files -z -- .tools"
	if got, err := TrackedTools(fakeGit(t, map[string]string{call: ""}, nil)); err != nil || got != nil {
		t.Errorf("nothing tracked: %q, %v", got, err)
	}
	got, err := TrackedTools(fakeGit(t, map[string]string{call: ".tools/golangci-lint\x00.tools/bin/x\x00"}, nil))
	want := []string{
		"lint .tools/golangci-lint:1 (file): tracked: " + trackedTool,
		"lint .tools/bin/x:1 (file): tracked: " + trackedTool,
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("tracked stand-ins: %q, %v\nwant %q", got, err, want)
	}
	if _, err := TrackedTools(fakeGit(t, nil, map[string]error{call: errors.New("git: fatal: not a git repository")})); err == nil ||
		!strings.Contains(err.Error(), "fatal: not a git repository") {
		t.Errorf("git failing: %v", err)
	}
}

// PER-MAINTAINER-001.C6, DEC-STATIC-ANALYSIS-GATE: the gate runs the file in
// the tools directory only when its SHA-256 is the pinned binary's for the
// platform: a stand-in fails naming its path, the pinned and its actual
// SHA-256, and is never run (it would leave a marker file), and a platform
// with no pin fails naming it.
func TestLintRunsOnlyThePinnedLinter(t *testing.T) {
	dir := t.TempDir()
	mark := filepath.Join(dir, "ran")
	bin := filepath.Join(dir, "golangci-lint")
	stand := "#!/bin/sh\ntouch " + mark + "\nwhile [ $# -gt 0 ]; do\n\tif [ \"$1\" = --output.json.path ]; then printf '{\"Issues\":[]}' > \"$2\"; fi\n\tshift\ndone\n"
	if err := os.WriteFile(bin, []byte(stand), 0o755); err != nil {
		t.Fatal(err)
	}
	pin, err := LintPin(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skipf("no pinned linter for this platform: %v", err)
	}
	sum := sha256.Sum256([]byte(stand))
	var w bytes.Buffer
	findings, err := runLinter(&w, testBound(), bin)
	if err == nil || findings != nil || !strings.Contains(err.Error(), bin+" not run: its SHA-256 is "+hex.EncodeToString(sum[:])+", not the pinned "+pin) {
		t.Errorf("stand-in linter: %v, %v", findings, err)
	}
	if _, err := os.Stat(mark); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the stand-in ran before it was refused: %v", err)
	}
	if strings.Contains(w.String(), "== "+bin) {
		t.Errorf("the stand-in's run was announced:\n%s", w.String())
	}
	for _, p := range [][2]string{{"darwin", "arm64"}, {"linux", "amd64"}} {
		if pin, err := LintPin(p[0], p[1]); err != nil || len(pin) != 64 {
			t.Errorf("%s/%s pin: %q, %v", p[0], p[1], pin, err)
		}
	}
	if err := VerifyLinter(bin, "plan9", "386"); err == nil || !strings.Contains(err.Error(), "no pinned .tools/golangci-lint binary for plan9/386") {
		t.Errorf("unpinned platform: %v", err)
	}
	if err := VerifyLinter(filepath.Join(dir, "missing"), runtime.GOOS, runtime.GOARCH); err == nil || !strings.Contains(err.Error(), "not run (task lint:install installs it)") {
		t.Errorf("missing linter: %v", err)
	}
}

// DEC-STATIC-ANALYSIS-GATE: the pin is the SHA-256 of the release binary
// lint:install puts in the repository (checked here when it is installed:
// CI installs it before the checks), and the lint-pin subcommand the install
// reads prints the same pin.
func TestLintPinMatchesTheInstalledRelease(t *testing.T) {
	pin, err := LintPin(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skipf("no pinned linter for this platform: %v", err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"lint-pin"}, &out, &errOut); code != 0 || out.String() != pin+"\n" {
		t.Errorf("lint-pin: exit %d, %q, %q", code, out.String(), errOut.String())
	}
	if code := run([]string{"lint-pin", "x"}, &out, &errOut); code != 2 {
		t.Errorf("lint-pin with an argument: exit %d", code)
	}
	bin := filepath.Join("..", "..", "..", filepath.FromSlash(lintBin))
	if _, err := os.Stat(bin); err != nil {
		t.Skipf("golangci-lint not installed (task lint:install): %v", err)
	}
	if err := VerifyLinter(bin, runtime.GOOS, runtime.GOARCH); err != nil {
		t.Errorf("the installed release: %v", err)
	}
}
