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
	cardClass    = regexp.MustCompile(`\bclass\b(?:\s+[A-Za-z_$][\w$]*)?(?:\s+extends\s+[\w$.]+)?\s*\{`)
	cardFunction = regexp.MustCompile(`\bfunction\b\s*\*?\s*([A-Za-z_$][\w$]*)\s*\(`)
	cardConstant = regexp.MustCompile(`\b(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*=`)
	cardMethod   = regexp.MustCompile(`(#?[A-Za-z_$][\w$]*)\s*\(`)
	cardField    = regexp.MustCompile(`(#?[A-Za-z_$][\w$]*)\s*=`)
	cardModifier = regexp.MustCompile(`(?:(?:\b(?:static|get|set|async)\b|\*)\s*)+$`)
	cardPrefix   = regexp.MustCompile(`^\s*(?:(?:export|default|async|static|get|set)\s+|\*\s*)*$`)
	cardArrow    = regexp.MustCompile(`^(?:[A-Za-z_$][\w$]*)?\s*=>`)
	cardAsync    = regexp.MustCompile(`^\s*(?:async\b\s*)?`)
)

// cardRule is a method or function of a card, from the offset its declaration
// starts at to the offset just past its body.
type cardRule struct {
	name     string
	from, to int
}

// cardCode is a card's source with no comment or literal in it, and how many
// brackets are open before each of its bytes.
type cardCode struct {
	bare  string
	depth []int
}

func newCardCode(bare string) (cardCode, bool) {
	depth := make([]int, len(bare)+1)
	balanced := true
	for i := 0; i < len(bare); i++ {
		depth[i+1] = depth[i]
		switch bare[i] {
		case '(', '[', '{':
			depth[i+1]++
		case ')', ']', '}':
			depth[i+1]--
			balanced = balanced && depth[i+1] >= 0
		}
	}
	return cardCode{bare, depth}, balanced && depth[len(bare)] == 0
}

// past is the offset after the bracket that closes the one at open.
func (c cardCode) past(open int) int {
	for i := open + 1; i < len(c.bare); i++ {
		if c.depth[i+1] == c.depth[open] {
			return i + 1
		}
	}
	return len(c.bare)
}

// next is the offset of the first byte of code at or after i.
func (c cardCode) next(i int) int {
	return len(c.bare) - len(strings.TrimLeft(c.bare[i:], " \t\r\n"))
}

// block is where the body of a function ends whose parameter list opens at
// paren, and whether a body follows that list at all.
func (c cardCode) block(paren int) (int, bool) {
	i := c.next(c.past(paren))
	if i == len(c.bare) || c.bare[i] != '{' {
		return 0, false
	}
	return c.past(i), true
}

// value is where the function that starts at i ends, if what is assigned there
// is a function: a function expression or an arrow. An arrow with no braces
// ends at its ";", or else where a line starts at the margin.
func (c cardCode) value(i int) (int, bool) {
	i += len(cardAsync.FindString(c.bare[i:]))
	if i == len(c.bare) {
		return 0, false
	}
	if rest := c.bare[i:]; strings.HasPrefix(rest, "function") {
		if p := strings.IndexByte(rest, '('); p >= 0 {
			return c.block(i + p)
		}
		return 0, false
	}
	if c.bare[i] == '(' {
		i = c.next(c.past(i))
	}
	arrow := cardArrow.FindString(c.bare[i:])
	if arrow == "" {
		return 0, false
	}
	i = c.next(i + len(arrow))
	if i < len(c.bare) && c.bare[i] == '{' {
		return c.past(i), true
	}
	end := i
	for ; end < len(c.bare) && c.depth[end] >= c.depth[i]; end++ {
		if c.depth[end] != c.depth[i] {
			continue
		}
		if c.bare[end] == ';' {
			return end + 1, true
		}
		if n := c.next(end); c.bare[end] == '\n' && n < len(c.bare) && c.bare[n-1] == '\n' {
			break
		}
	}
	return end, true
}

// rules are the card's top-level functions, those assigned to a name included,
// and the methods of its classes, function-valued fields included.
func (c cardCode) rules() []cardRule {
	var out []cardRule
	assigned := map[int]bool{}
	for _, m := range cardConstant.FindAllStringSubmatchIndex(c.bare, -1) {
		if to, ok := c.value(c.next(m[1])); ok && c.depth[m[0]] == 0 {
			out = append(out, cardRule{c.bare[m[2]:m[3]], m[0], to})
			assigned[c.next(m[1]+len(cardAsync.FindString(c.bare[m[1]:])))] = true
		}
	}
	for _, m := range cardFunction.FindAllStringSubmatchIndex(c.bare, -1) {
		if to, ok := c.block(m[1] - 1); ok && c.depth[m[0]] == 0 && !assigned[m[0]] {
			out = append(out, cardRule{c.bare[m[2]:m[3]], m[0], to})
		}
	}
	for _, class := range cardClass.FindAllStringIndex(c.bare, -1) {
		open := class[1] - 1
		body := c.bare[:c.past(open)]
		member := func(at int) bool {
			if at <= open || c.depth[at] != c.depth[open]+1 {
				return false
			}
			before := cardModifier.ReplaceAllString(body[:at], "")
			code := strings.TrimRight(before, " \t\r\n")
			return strings.ContainsRune("{};", rune(code[len(code)-1])) || strings.Contains(before[len(code):], "\n")
		}
		for _, m := range cardMethod.FindAllStringSubmatchIndex(body, -1) {
			if to, ok := c.block(m[1] - 1); ok && member(m[0]) {
				out = append(out, cardRule{body[m[2]:m[3]], m[0], to})
			}
		}
		for _, m := range cardField.FindAllStringSubmatchIndex(body, -1) {
			if !member(m[0]) {
				continue
			}
			if to, ok := c.value(c.next(m[1])); ok {
				out = append(out, cardRule{body[m[2]:m[3]], m[0], to})
			}
		}
	}
	slices.SortFunc(out, func(a, b cardRule) int { return a.from - b.from })
	return out
}

// cites reports whether a living citation belongs to r: in a comment inside it,
// trailing its last line, or on the comment lines directly above it.
func (c cardCode) cites(src string, notes []span, r cardRule) bool {
	living := func(n span) bool {
		return slices.ContainsFunc(livingCitation.FindAllString(src[n.from:n.to], -1),
			func(id string) bool { return !strings.HasPrefix(id, ".") })
	}
	lineStart := func(i int) int { return strings.LastIndexByte(src[:i], '\n') + 1 }
	to := r.to
	if rest, _, _ := strings.Cut(c.bare[to:], "\n"); strings.Trim(rest, " \t\r;") == "" {
		to += len(rest)
	}
	// top is where the comment lines directly above the declaration start.
	top := lineStart(r.from)
	// Lines above belong to it only where nothing else stands before it.
	alone := cardPrefix.MatchString(src[top:r.from])
	for alone && top > 0 {
		above := lineStart(top - 1)
		text := src[above : top-1]
		if strings.TrimSpace(text) == "" || strings.TrimSpace(c.bare[above:top-1]) != "" ||
			!slices.ContainsFunc(notes, func(n span) bool { return n.from < top-1 && n.to > above }) {
			break
		}
		top = above
	}
	return slices.ContainsFunc(notes, func(n span) bool { return n.to > top && n.from < to && living(n) })
}

// cardRuleFindings is what the gate holds against each method of a card's
// classes and each of its top-level functions: no living citation in the
// comment lines directly above it or in a comment inside it, unless it is one of
// the helpers, and a helper that is gone or now cites. Where each starts and
// ends is read from the brackets of the code, not from its layout. It does not
// see constants, the methods of an object literal, a function a call returns,
// nor an uncited rule inside a method that cites something else.
func cardRuleFindings(rel, src string, helpers []string) []string {
	script := readScript(src)
	code, balanced := newCardCode(string(script.bare))
	if !balanced {
		return []string{rel + ": its brackets do not balance as read, so no function's end can be told"}
	}
	var out []string
	found := map[string]bool{}
	for _, r := range code.rules() {
		cited := code.cites(src, script.notes, r)
		helper := slices.Contains(helpers, r.name)
		found[r.name] = true
		line := 1 + strings.Count(src[:r.from], "\n")
		switch {
		case helper && cited:
			out = append(out, fmt.Sprintf("%s:%d: %s is listed as a helper that states no rule, but cites: take it off the list", rel, line, r.name))
		case !helper && !cited:
			out = append(out, fmt.Sprintf("%s:%d: %s cites no living node: cite the requirement, decision or definition it implements in the comment above or inside it, or list it as a helper if it states no rule", rel, line, r.name))
		}
	}
	for _, h := range helpers {
		if !found[h] {
			out = append(out, fmt.Sprintf("%s: %s is listed as a helper but is gone: take it off the list", rel, h))
		}
	}
	return out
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
		{"a one-line function does not borrow the next one's", "function f() { return 1; } // note\n" + cited + "function g() {\n}\n", nil, []string{"c.js:1: f cites no living node"}},
		{"a one-line method does not borrow the next one's", "class C {\n  m() { return 1; } // note\n  " + cited + "  n() {\n  }\n}\n", nil, []string{"c.js:2: m cites no living node"}},
		{"a brace at the margin in a template ends no class", "class C {\n  " + cited + "  m() {\n    return `\n}\n`;\n  }\n  n() {\n  }\n}\n", nil, []string{"c.js:8: n cites no living node"}},
		{"a brace in a string", body("  a = \"{\";\n") + cited + body(""), nil, []string{"c.js:1: f cites no living node"}},
		{"a brace in a regular expression", body("  a = /\\{/;\n") + cited + body(""), nil, []string{"c.js:1: f cites no living node"}},
		{"a brace in a comment", body("  // {\n") + cited + body(""), nil, []string{"c.js:1: f cites no living node"}},
		{"braces in a template substitution", body("  a = `{${b({})}{`;\n") + cited + body(""), nil, []string{"c.js:1: f cites no living node"}},
		{"an uncited arrow", "const f = (a) => {\n  return a;\n};\n", nil, []string{"c.js:1: f cites no living node"}},
		{"an uncited arrow with no braces", "const f = a => a;\n" + cited + body(""), nil, []string{"c.js:1: f cites no living node"}},
		{"an uncited arrow with no semicolon", "const f = (a) => a\n" + cited + "const g = 1\n", nil, []string{"c.js:1: f cites no living node"}},
		{"an uncited function expression", "export let f = async function () {\n};\n", nil, []string{"c.js:1: f cites no living node"}},
		{"an uncited arrow field", "class C {\n  m = async () => {\n  };\n}\n", nil, []string{"c.js:2: m cites no living node"}},
		{"a cited arrow", cited + "const f = (a = g()) =>\n  a;\n", nil, nil},
		{"cited inside an arrow with no braces", "const f = (a) =>\n  // DEC-LIVE\n  a;\n", nil, nil},
		{"a value and a call are not functions", "const a = (1 + 2) * 3;\nconst b = g(() => 1);\nclass C {\n  x = g(2);\n}\n", nil, nil},
		{"brackets that do not balance", cited + "function f() {\n", nil, []string{"c.js: its brackets do not balance"}},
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
