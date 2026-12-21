package citecheck

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// PER-MAINTAINER-001.C2: every control requirement criterion (derived,
// transitively, from the safety and objective obligations) is cited in the
// doc comment of a test, in any package (DEC-COVERAGE-GATE-IS-A-FLOOR). The
// graph is read in process, so the gate re-runs whenever a node changes. It
// judges no content and names no exception.
func TestEveryControlCriterionIsCitedByATest(t *testing.T) {
	root, files := moduleFiles(t)
	g, err := readGraph(filepath.Join(root, "specs"))
	if err != nil {
		t.Fatal(err)
	}
	want := g.controlCriteria()
	if len(want) < 50 {
		t.Fatalf("only %d control criteria found: the gate is not reading the derivation", len(want))
	}
	cited, err := citedByTests(root, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(cited) == 0 {
		t.Fatal("no citation found in any test file: the gate is not reading the tests")
	}
	for _, id := range gap(want, cited) {
		t.Errorf("%s: a control requirement criterion that no test cites; cite it in the doc comment of a test that exercises it", id)
	}
}

// PER-MAINTAINER-001.C2: the gate's scope and floor, on a small graph: the
// criteria derived from a control obligation, directly or through another
// requirement, are demanded (positive and boundary); an obligation's own
// criterion and one derived only from a non-control obligation are not
// (near-miss); a cited one passes and an uncited one fails.
func TestCoverageGateRules(t *testing.T) {
	g := graph{
		"OBL-SAFETY-001":    {id: "OBL-SAFETY-001", typ: "requirement", status: "active"},
		"OBL-SAFETY-001.C1": {id: "OBL-SAFETY-001.C1", typ: "criterion", status: "active", parent: "OBL-SAFETY-001"},
		"OBL-USABILITY-001": {id: "OBL-USABILITY-001", typ: "requirement", status: "active"},
		"REQ-A-001":         {id: "REQ-A-001", typ: "requirement", status: "active", derivesFrom: []string{"OBL-SAFETY-001.C2"}},
		"REQ-A-001.C1":      {id: "REQ-A-001.C1", typ: "criterion", status: "active", parent: "REQ-A-001"},
		"REQ-B-001":         {id: "REQ-B-001", typ: "requirement", status: "active", derivesFrom: []string{"REQ-A-001"}},
		"REQ-B-001.C1":      {id: "REQ-B-001.C1", typ: "criterion", status: "active", parent: "REQ-B-001"},
		"REQ-U-001":         {id: "REQ-U-001", typ: "requirement", status: "active", derivesFrom: []string{"OBL-USABILITY-001.C1"}},
		"REQ-U-001.C1":      {id: "REQ-U-001.C1", typ: "criterion", status: "active", parent: "REQ-U-001"},
	}
	want := g.controlCriteria()
	if !slices.Equal(want, []string{"REQ-A-001.C1", "REQ-B-001.C1"}) {
		t.Fatalf("control criteria %v: want the two derived from safety, directly and through another requirement, not the obligation's own or the usability one", want)
	}
	if got := gap(want, map[string]bool{"REQ-A-001.C1": true, "REQ-B-001.C1": true}); len(got) != 0 {
		t.Errorf("every demanded criterion cited: gap %v", got)
	}
	if got := gap(want, map[string]bool{"REQ-A-001.C1": true}); !slices.Equal(got, []string{"REQ-B-001.C1"}) {
		t.Errorf("one uncited criterion: gap %v", got)
	}
	if got := gap(want, map[string]bool{"REQ-U-001.C1": true}); !slices.Equal(got, want) {
		t.Errorf("a citation of an undemanded criterion covers nothing demanded: gap %v", got)
	}
}

// PER-MAINTAINER-001.C2: a criterion counts when cited in the doc comment of a
// top-level test of a test file in any package (positive, two packages), and
// not when the only top-level test function is in a non-test file (near-miss).
func TestCitationCountsInAnyPackagesTestFile(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, src string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("internal/a/a_test.go", "package a\n\n// REQ-A-001.C1: here.\nfunc TestA(t *testing.T) {}\n")
	write("internal/b/b_test.go", "package b\n\n// REQ-B-001.C1: there.\nfunc TestB(t *testing.T) {}\n")
	write("internal/c/c.go", "package c\n\n// REQ-C-001.C1: not a test file.\nfunc TestC(t *testing.T) {}\n")
	got, err := citedByTests(dir, []string{"internal/a/a_test.go", "internal/b/b_test.go", "internal/c/c.go"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal([]string{"REQ-A-001.C1", "REQ-B-001.C1"}, sortedKeys(got)) {
		t.Errorf("cited %v: want the two in test files, not the one in a non-test file", sortedKeys(got))
	}
}

func sortedKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// PER-MAINTAINER-001.C2: a citation in the doc comment of a top-level Test function
// counts (positive, with a bare suffix continuing the full ID), and one in a
// helper's comment, a method, a test with no doc comment or a free-floating
// comment does not (near-miss).
func TestOnlyATestsDocCommentCountsAsACitation(t *testing.T) {
	src := `package x

// REQ-A-001.C1 and .C2: a scenario.
func TestScenario(t *testing.T) {}

// REQ-B-001.C1: a helper, not a scenario.
func helper() {}

// REQ-C-001.C1: a method named like a test.
func (s *S) TestMethod() {}

// REQ-D-001.C1: free-floating.

func TestUndocumented(t *testing.T) {
	// REQ-E-001.C1: inside the body.
}
`
	f, err := parser.ParseFile(token.NewFileSet(), "x_test.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	got := citedCriteria(f)
	want := map[string]bool{"REQ-A-001.C1": true, "REQ-A-001.C2": true}
	if len(got) != len(want) {
		t.Fatalf("cited %v, want only %v", got, want)
	}
	for id := range want {
		if !got[id] {
			t.Errorf("%s in a test's doc comment is not counted: %v", id, got)
		}
	}
}
