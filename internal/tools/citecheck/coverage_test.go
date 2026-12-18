package citecheck

import (
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const exceptionsPath = "testdata/uncovered-control-criteria.txt"

func readList(t *testing.T, b []byte) []string {
	t.Helper()
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return out
}

// scenarioCitations are the criteria cited in the comments of the
// requirement-scenario package's test files, where a scenario is a test there
// (DEC-REQUIREMENT-SCENARIO-HARNESS).
func scenarioCitations(t *testing.T, root string) map[string]bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(root, "internal/reqscenario/*_test.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no scenario test files found (%v): the gate is not reading the scenarios", err)
	}
	cited := map[string]bool{}
	for _, p := range files {
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for id := range citedCriteria(f) {
			cited[id] = true
		}
	}
	return cited
}

// PER-MAINTAINER-001.C2: every control requirement criterion (derived,
// transitively, from the safety and objective obligations) is cited by a
// scenario of the requirement-scenario package, or is a named exception. The
// graph is read in process, so the gate re-runs whenever a node changes.
// A listed exception that is now cited, or no longer a control criterion,
// fails, so the list only shrinks.
func TestEveryControlCriterionHasAScenarioOrANamedException(t *testing.T) {
	root, _ := moduleFiles(t)
	g, err := readGraph(filepath.Join(root, "specs"))
	if err != nil {
		t.Fatal(err)
	}
	want := g.controlCriteria()
	if len(want) < 50 {
		t.Fatalf("only %d control criteria found: the gate is not reading the derivation", len(want))
	}
	b, err := os.ReadFile(exceptionsPath)
	if err != nil {
		t.Fatal(err)
	}
	gap, stale := uncovered(want, scenarioCitations(t, root), readList(t, b))
	for _, id := range gap {
		t.Errorf("%s: a control requirement criterion with no scenario citing it in internal/reqscenario; add a scenario whose comment cites it (a named exception may only be removed, never added)", id)
	}
	for _, id := range stale {
		t.Errorf("%s: listed in %s but now cited or not a control criterion; delete it from the list", id, exceptionsPath)
	}
}

// PER-MAINTAINER-001.C2: the gate's rules, on a small graph: a cited criterion
// passes (near-miss), an uncited one with no exception fails, an exception
// that is now cited fails, and the exception list may not grow against main.
func TestCoverageGateRules(t *testing.T) {
	g := graph{
		"OBL-SAFETY-001":    {id: "OBL-SAFETY-001", typ: "requirement", status: "active"},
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
		t.Fatalf("control criteria %v: want the two derived from safety, directly and transitively, not the usability one", want)
	}
	gap, stale := uncovered(want, map[string]bool{"REQ-A-001.C1": true}, nil)
	if !slices.Equal(gap, []string{"REQ-B-001.C1"}) || len(stale) != 0 {
		t.Errorf("an uncited criterion with no exception: gap %v stale %v", gap, stale)
	}
	gap, stale = uncovered(want, map[string]bool{"REQ-A-001.C1": true}, []string{"REQ-B-001.C1"})
	if len(gap) != 0 || len(stale) != 0 {
		t.Errorf("a named exception: gap %v stale %v", gap, stale)
	}
	gap, stale = uncovered(want, map[string]bool{"REQ-A-001.C1": true, "REQ-B-001.C1": true}, []string{"REQ-B-001.C1"})
	if len(gap) != 0 || !slices.Equal(stale, []string{"REQ-B-001.C1"}) {
		t.Errorf("an exception now cited: gap %v stale %v", gap, stale)
	}
	if got := grown([]string{"A", "B"}, []string{"A"}); len(got) != 0 {
		t.Errorf("a shrunk list reads as grown: %v", got)
	}
	if got := grown([]string{"A"}, []string{"A", "C"}); !slices.Equal(got, []string{"C"}) {
		t.Errorf("a grown list: %v", got)
	}
}

// PER-MAINTAINER-001.C2: a scenario is a test whose comment cites the
// criterion: a citation in the doc comment of a top-level Test function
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

// PER-MAINTAINER-001.C2: the exception list holds no entry the main branch's
// list lacks. Without an origin/main ref (a checkout with no remote) the
// comparison is skipped and reported; CI always has it.
func TestExceptionListOnlyShrinksAgainstMain(t *testing.T) {
	out, err := exec.Command("git", "show", "origin/main:internal/tools/citecheck/"+exceptionsPath).Output()
	if err != nil {
		t.Skipf("no origin/main copy of %s to compare with: %v", exceptionsPath, err)
	}
	now, err := os.ReadFile(exceptionsPath)
	if err != nil {
		t.Fatal(err)
	}
	if g := grown(readList(t, out), readList(t, now)); len(g) > 0 {
		t.Errorf("%s gained %v against origin/main: an exception may only be removed", exceptionsPath, g)
	}
}
