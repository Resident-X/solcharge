package citecheck

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

// cardHelpers are the card's methods and functions that state no rule
// (DEC-CODE-CITES-LIVING-NODES). A new one states no rule only if it decides
// nothing a requirement or decision could say otherwise.
var cardHelpers = []string{
	"setConfig", "hass", "getCardSize", "getStubConfig", "_devices", "esc", "loadPlace", "slug",
	"kw", "kwh", "shareOf", "setShare", "unitInput", "stat", "knownZone", "wallAt",
}

var (
	cardClass    = regexp.MustCompile(`^(?:export\s+)?class\s`)
	cardFunction = regexp.MustCompile(`^(?:export\s+)?(?:async\s+)?function\*?\s+([A-Za-z_$][\w$]*)\s*\(`)
	cardMethod   = regexp.MustCompile(`^  (?:(?:static|get|set|async)\s+)*\*?(#?[A-Za-z_$][\w$]*)\s*\(`)
)

// cardRuleFindings is what the gate holds against each method of a card's
// classes and each of its top-level functions: no living citation in the
// comment lines directly above it or in a comment inside it, unless it is one of
// the helpers, and a helper that is gone or now cites. It reads the layout the
// card is written in: a top-level function closes with "}" and a method with
// "  }". It does not see constants, nor an uncited rule inside a method that
// cites something else.
func cardRuleFindings(rel, src string, helpers []string) []string {
	// cites is the lines a comment holding a living citation stands on.
	cites := map[int]bool{}
	for _, cg := range scriptComments(src) {
		for _, c := range cg {
			for i, l := range strings.Split(c.text, "\n") {
				for _, id := range livingCitation.FindAllString(l, -1) {
					if !strings.HasPrefix(id, ".") {
						cites[c.line+i] = true
					}
				}
			}
		}
	}
	lines := strings.Split(src, "\n")
	var out []string
	inClass := false
	found := map[string]bool{}
	for i, l := range lines {
		name, closing := "", ""
		switch {
		case cardClass.MatchString(l):
			inClass = true
		case l == "}":
			inClass = false
		case cardFunction.MatchString(l):
			name, closing = cardFunction.FindStringSubmatch(l)[1], "}"
		case inClass && cardMethod.MatchString(l):
			name, closing = cardMethod.FindStringSubmatch(l)[1], "  }"
		}
		if name == "" {
			continue
		}
		cited := false
		for j := i - 1; j >= 0 && isCommentLine(lines[j]); j-- {
			cited = cited || cites[j+1]
		}
		end := i
		for !strings.HasSuffix(strings.TrimSpace(lines[i]), "}") && end+1 < len(lines) && lines[end] != closing {
			end++
		}
		for j := i; j <= end; j++ {
			cited = cited || cites[j+1]
		}
		helper := slices.Contains(helpers, name)
		found[name] = true
		switch {
		case helper && cited:
			out = append(out, fmt.Sprintf("%s:%d: %s is listed as a helper that states no rule, but cites: take it off the list", rel, i+1, name))
		case !helper && !cited:
			out = append(out, fmt.Sprintf("%s:%d: %s cites no living node: cite the requirement, decision or definition it implements in the comment above or inside it, or list it as a helper if it states no rule", rel, i+1, name))
		}
	}
	for _, h := range helpers {
		if !found[h] {
			out = append(out, fmt.Sprintf("%s: %s is listed as a helper but is gone: take it off the list", rel, h))
		}
	}
	return out
}

func isCommentLine(l string) bool {
	t := strings.TrimSpace(l)
	return strings.HasPrefix(t, "//") || strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "*")
}

// DEC-CODE-CITES-LIVING-NODES, PER-MAINTAINER-001.C7: every method and top-level
// function of the card cites what it implements, or is a listed helper.
func TestEveryCardRuleCitesALivingNode(t *testing.T) {
	root, _ := moduleFiles(t)
	src, err := os.ReadFile(filepath.Join(root, cardScript))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range cardRuleFindings(cardScript, string(src), cardHelpers) {
		t.Error(v)
	}
}

// DEC-CODE-CITES-LIVING-NODES, PER-MAINTAINER-001.C7: the gate fails an uncited
// method or function and a helper entry that is gone or now cites, and does not
// count a citation in a string, apart from the function or as a bare criterion.
func TestTheCardRuleCheckRefusesUncitedRules(t *testing.T) {
	const cited = "// DEC-LIVE: a rule.\n"
	body := func(inside string) string { return "function f() {\n" + inside + "  return 1;\n}\n" }
	method := func(above, inside string) string {
		return "class C {\n" + above + "  m(a) {\n" + inside + "    if (a) {\n    }\n  }\n}\n"
	}
	for _, c := range []struct {
		name, src string
		helpers   []string
		want      []string
	}{
		{"cited above a function", cited + body(""), nil, nil},
		{"cited inside a function", body("  " + cited), nil, nil},
		{"cited on a trailing comment", body("  a(); // DEC-LIVE\n"), nil, nil},
		{"cited above a method", method("  "+cited, ""), nil, nil},
		{"cited inside a method", method("", "    "+cited), nil, nil},
		{"cited above in a block comment", "/*\n * DEC-LIVE\n */\n" + body(""), nil, nil},
		{"an uncited function", body(""), nil, []string{"c.js:1: f cites no living node"}},
		{"an uncited method", method("", ""), nil, []string{"c.js:2: m cites no living node"}},
		{"an uncited static method", "class C {\n  static m() {\n    return {};\n  }\n}\n", nil, []string{"c.js:2: m cites no living node"}},
		{"an uncited async function on one line", "async function f() { return 1; }\n" + cited, nil, []string{"c.js:1: f cites no living node"}},
		{"a citation a blank line above", cited + "\n" + body(""), nil, []string{"c.js:3: f cites no living node"}},
		{"a citation above the one before", cited + body("") + body(""), nil, []string{"c.js:5: f cites no living node"}},
		{"a citation only in a string", body("  a = \"// DEC-LIVE\";\n"), nil, []string{"c.js:1: f cites no living node"}},
		{"a citation only in a template", body("  a = `\n// DEC-LIVE\n`;\n"), nil, []string{"c.js:1: f cites no living node"}},
		{"a bare criterion", "// .C1\n" + body(""), nil, []string{"c.js:2: f cites no living node"}},
		{"a listed helper", body(""), []string{"f"}, nil},
		{"a listed helper that now cites", cited + body(""), []string{"f"}, []string{"c.js:2: f is listed as a helper that states no rule, but cites"}},
		{"a listed helper that is gone", cited + body(""), []string{"g"}, []string{"c.js: g is listed as a helper but is gone"}},
	} {
		got := cardRuleFindings("c.js", c.src, c.helpers)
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
