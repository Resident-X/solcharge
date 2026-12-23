package ha_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// OBL-USABILITY-001.C1, OBL-USABILITY-001.C2: no sentence literal in the
// code that writes the program's own words can carry a semicolon, a
// year-first date, or a run of words longer than the guard allows, so a
// sentence added later cannot skip the table in
// TestEveryProgramSentenceIsShortAndPlain. A literal that is not a sentence
// (an identifier, a topic, a log line for the installer) has no space-
// separated run of that many words and is not matched.
func TestNoSentenceLiteralBreaksThePlainRules(t *testing.T) {
	// Every file whose text reaches a person: load reasons, alerts, answers,
	// plan and progress wording, entity names, the refusals of a policy change
	// that come from the configuration reader, and the card's visible text.
	// The clause "needs no knowledge of how the system decides" is judged by
	// review at attestation; this scan is its floor.
	files := []string{
		"plan.go", "intake.go", "requestview.go", "ha.go", "alerts.go", "progress.go", "loadstate.go",
		"../loop/alerts.go", "../loop/todayplan.go", "../loop/progress.go",
		"../core/reason.go", "../core/core.go",
		"../core/request/request.go", "../core/deadline/deadline.go",
		"../core/allocate/allocate.go",
		"../config/standing.go", "../config/read.go", "../config/policy.go",
		"../ocpp/driver.go", "../profiledev/driver.go",
		"../../cmd/solcharge/policywords.go",
		"../../ha-card/solcharge-card.js",
	}
	// Files left out of the scan, each with its reason: installer-facing text
	// that never reaches a household member.
	left := map[string]string{
		"../config/config.go":      "the installer's command-line report of the installation file",
		"../config/fingerprint.go": "the installer's command-line text about a changed installation",
		"../../cmd/solcharge":      "installer command-line text and log lines, but for policywords.go",
	}
	if len(left) == 0 {
		t.Fatal("the scan names no file it leaves out")
	}
	iso := regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)
	const maxSentence = 90
	fset := token.NewFileSet()
	check := func(pos, s string) {
		if strings.Count(s, " ") < 3 {
			return
		}
		if strings.Contains(s, "; ") {
			t.Errorf("%s: %q has a semicolon", pos, s)
		}
		if iso.MatchString(s) {
			t.Errorf("%s: %q has a year-first date", pos, s)
		}
		for _, sentence := range strings.Split(s, ". ") {
			if len(sentence) > maxSentence {
				t.Errorf("%s: a sentence of %d characters in %q", pos, len(sentence), s)
			}
		}
	}
	scanned := 0
	for _, f := range files {
		if strings.HasSuffix(f, ".js") {
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			scanned++
			for _, l := range jsStringLiterals(string(src)) {
				check(f+":"+strconv.Itoa(l.line), l.text)
			}
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		scanned++
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			if s, err := strconv.Unquote(lit.Value); err == nil {
				check(fset.Position(lit.Pos()).String(), s)
			}
			return true
		})
	}
	if scanned != len(files) {
		t.Fatalf("scanned only %d files: the scan has lost its sources", scanned)
	}
}

type jsLiteral struct {
	line int
	text string
}

var (
	jsStyle = regexp.MustCompile(`(?s)<style>.*?</style>`)
	jsTag   = regexp.MustCompile(`(?s)<[^>]*>`)
)

// jsStringLiterals lists the visible text of the JavaScript source's quoted
// strings and template literals, without running it: comments, embedded
// expressions, markup tags and style blocks are left out, and each run of text
// between tags is one entry.
func jsStringLiterals(src string) []jsLiteral {
	var out []jsLiteral
	line := 1
	emit := func(at int, raw string) {
		raw = jsStyle.ReplaceAllString(raw, "")
		for _, seg := range strings.Split(jsTag.ReplaceAllString(raw, "\n"), "\n") {
			if seg = strings.TrimSpace(seg); seg != "" {
				out = append(out, jsLiteral{at, seg})
			}
		}
	}
	var expr func(i int) int
	// quoted scans the literal opened at src[i] and returns the index of its
	// closing quote.
	quoted := func(i int) int {
		c, startLine := src[i], line
		var text strings.Builder
		for i++; i < len(src) && src[i] != c; i++ {
			switch {
			case src[i] == '\\' && i+1 < len(src):
				text.WriteByte(src[i+1])
				i++
			case c == '`' && src[i] == '$' && i+1 < len(src) && src[i+1] == '{':
				i = expr(i + 2)
			case src[i] == '\n':
				line++
				text.WriteByte('\n')
				if c != '`' {
					emit(startLine, text.String())
					return i
				}
			default:
				text.WriteByte(src[i])
			}
		}
		emit(startLine, text.String())
		return i
	}
	// expr scans an embedded expression to its closing brace.
	expr = func(i int) int {
		depth := 1
		for ; i < len(src) && depth > 0; i++ {
			switch c := src[i]; {
			case c == '\n':
				line++
			case c == '{':
				depth++
			case c == '}':
				depth--
			case c == '"' || c == '\'' || c == '`':
				i = quoted(i)
			}
		}
		return i - 1
	}
	for i := 0; i < len(src); i++ {
		switch c := src[i]; {
		case c == '\n':
			line++
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			for i < len(src) && src[i] != '\n' {
				i++
			}
			line++
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			for i += 2; i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/'); i++ {
				if src[i] == '\n' {
					line++
				}
			}
			i++
		case c == '"' || c == '\'' || c == '`':
			i = quoted(i)
		}
	}
	return out
}

// OBL-USABILITY-001.C1: the card extractor the scan relies on yields the
// visible text of quoted and template literals, leaving out markup, embedded
// expressions, style blocks and comments, and sees a long sentence or a
// semicolon in it.
func TestCardTextExtractorSeesVisibleText(t *testing.T) {
	src := "// a; comment with words in it here\nconst a = \"Plain words here ok\";\nconst b = `<style>x { a: b; c: d; }</style><b>Hello there you ${f(\"in; side\")} all</b><i>Next one here now</i>`;\n"
	var got []string
	for _, l := range jsStringLiterals(src) {
		got = append(got, l.text)
	}
	want := []string{"Plain words here ok", "in; side", "Hello there you  all", "Next one here now"}
	if len(got) != len(want) {
		t.Fatalf("extracted %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("literal %d is %q, want %q", i, got[i], want[i])
		}
	}
}
