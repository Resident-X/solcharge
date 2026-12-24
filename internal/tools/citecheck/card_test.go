package citecheck

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cardScript is the dashboard card, relative to the module root.
const cardScript = "ha-card/solcharge-card.js"

// cardFindings is what the gate holds against a card's source: a delivery-chain
// ID or a node not in force cited in a comment, and no living node cited at all.
func cardFindings(rel, src string, g graph) []string {
	comments := scriptComments(src)
	out := append(deliveryIn(rel, comments), staleIn(rel, comments, g)...)
	for _, cg := range comments {
		for _, c := range cg {
			for _, id := range livingCitation.FindAllString(c.text, -1) {
				if !strings.HasPrefix(id, ".") {
					return out
				}
			}
		}
	}
	return append(out, rel+": no comment cites a living node: cite the requirement, decision or definition each rule implements")
}

// DEC-CODE-CITES-LIVING-NODES, PER-MAINTAINER-001.C7: the card's comments cite
// living nodes only, and at least one.
func TestTheCardCitesLivingNodes(t *testing.T) {
	root, _ := moduleFiles(t)
	g, err := readGraph(filepath.Join(root, "specs"))
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(filepath.Join(root, cardScript))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range cardFindings(cardScript, string(src), g) {
		t.Error(v)
	}
}

// DEC-CODE-CITES-LIVING-NODES, PER-MAINTAINER-001.C7: the card check refuses a
// delivery-chain ID, a missing node and an inactive one in either kind of
// comment, and a card that cites nothing, and accepts the same text where it is
// not a comment.
func TestTheCardCheckRefusesWhatGoCommentsAreRefused(t *testing.T) {
	g := graph{
		"DEC-LIVE": {id: "DEC-LIVE", typ: "decision", status: "active"},
		"DEC-OLD":  {id: "DEC-OLD", typ: "decision", status: "deprecated"},
	}
	const live = "// DEC-LIVE: a rule.\n"
	for _, c := range []struct {
		name, src string
		want      []string
	}{
		{"a living node in a line comment", live, nil},
		{"a living node in a block comment", "/* DEC-LIVE */\n", nil},
		{"no citation", "// a rule.\nconst a = 1;\n", []string{"c.js: no comment cites a living node"}},
		{"no comment at all", `const a = "// DEC-LIVE";`, []string{"c.js: no comment cites a living node"}},
		{"a delivery-chain ID in a line comment", live + "const a = 1; // SOL-X\n", []string{"c.js:2: comment cites delivery-chain ID SOL-X"}},
		{"a delivery-chain ID in a block comment", live + "/*\n TSK-Y\n*/\n", []string{"c.js:3: comment cites delivery-chain ID TSK-Y"}},
		{"a missing node", live + "// DEC-GONE\n", []string{"c.js:2: comment cites DEC-GONE: missing"}},
		{"an inactive node", live + "\n/* DEC-OLD */\n", []string{"c.js:3: comment cites DEC-OLD: deprecated"}},
		{"IDs in strings and templates", live + "const a = 'SOL-X', b = \"DEC-GONE // SOL-X\", c = `// SOL-X ${d(\"}\")} /* DEC-GONE */`;\n", nil},
		{"IDs in regular expressions holding quotes and slashes", live + "s.replace(/[\"'`]\\/\\/ SOL-X/g, x); return /[/]/.test(s); // SOL-Y\n", []string{"c.js:2: comment cites delivery-chain ID SOL-Y"}},
		{"a division is not a regular expression", live + "const a = b / 2; // SOL-X\n", []string{"c.js:2: comment cites delivery-chain ID SOL-X"}},
		{"a comment in a template substitution", live + "const a = `x ${b /* SOL-X */} y`; // SOL-Y\n", []string{"c.js:2: comment cites delivery-chain ID SOL-X", "c.js:2: comment cites delivery-chain ID SOL-Y"}},
	} {
		got := cardFindings("c.js", c.src, g)
		if len(got) != len(c.want) {
			t.Errorf("%s: %d findings, want %d: %q", c.name, len(got), len(c.want), got)
			continue
		}
		for i := range got {
			if !strings.HasPrefix(got[i], c.want[i]) {
				t.Errorf("%s: finding %q, want it to start %q", c.name, got[i], c.want[i])
			}
		}
	}
}

// DEC-CODE-CITES-LIVING-NODES: the doc comment of every test outside the frozen
// oracle cites a living node.
func TestEveryTestCitesALivingNode(t *testing.T) {
	root, files := moduleFiles(t)
	fset := token.NewFileSet()
	seen := 0
	for _, rel := range files {
		if !strings.HasSuffix(rel, "_test.go") || strings.HasPrefix(rel, "internal/oracle/") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(root, rel), nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		seen++
		for name, line := range testsCitingNothing(fset, f) {
			t.Errorf("%s:%d: %s: its doc comment cites no living node: %s", rel, line, name, citeInstead)
		}
	}
	if seen < 100 {
		t.Errorf("the walk found %d test files: it is not scanning the module", seen)
	}
}

// DEC-CODE-CITES-LIVING-NODES: a test with no doc comment, one whose comment
// holds no ID and one holding only a bare criterion or a delivery-chain ID are
// refused; a cited test, a helper and TestMain are accepted.
func TestTheUncitedTestCheckRefusesOnlyUncitedTests(t *testing.T) {
	const src = `package p

import "testing"

func TestNone(t *testing.T) {}

// TestWords does a thing.
func TestWords(t *testing.T) {}

// .C1 of SOL-X.C2.
func TestOnlySuffixAndDelivery(t *testing.T) {}

// REQ-X.C1: cited, but apart from the function.

func FuzzDetached(f *testing.F) {}

// REQ-X.C1: cited.
func TestCited(t *testing.T) {}

func TestMain(m *testing.M) {}

func TestHelper(n int) {}

func helper(t *testing.T) {}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x_test.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	got := testsCitingNothing(fset, f)
	want := map[string]int{"TestNone": 5, "TestWords": 8, "TestOnlySuffixAndDelivery": 11, "FuzzDetached": 15}
	if len(got) != len(want) {
		t.Errorf("uncited: %v, want %v", got, want)
	}
	for name, line := range want {
		if got[name] != line {
			t.Errorf("%s: line %d, want %d", name, got[name], line)
		}
	}
}
