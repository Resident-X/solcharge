package main

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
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
	for _, bad := range []string{`{"Issues":`, `{"Issues":[{"Text":"no linter","Pos":{"Filename":"a.go","Line":1}}]}`} {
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
	odd := []Finding{found("core/core.go", 556, "Decide", "gocyclo", "too complex")}
	if got := Judge(odd, exceptions[:1], nil, false, list); len(got) != 1 || !strings.Contains(got[0], "its measured value cannot be read") {
		t.Errorf("unreadable value: %q", got)
	}
}

// PER-MAINTAINER-001.C6: compared with the main branch's list, an exception
// main lacks, or one recording a higher value than main's, fails; dropping or
// lowering one passes; with no list on main the first list lands as the
// baseline.
// DEC-STATIC-ANALYSIS-GATE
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
