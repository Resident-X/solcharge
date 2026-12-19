package ha_test

import (
	"go/ast"
	"go/parser"
	"go/token"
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
	// The files that write what a household member reads. Installer-facing
	// configuration errors, log lines and command-line text are out of scope
	// (OBL-USABILITY-001.C6) and live in other files.
	files := []string{
		"plan.go", "intake.go", "requestview.go",
		"../loop/alerts.go", "../loop/todayplan.go",
		"../core/reason.go", "../core/core.go",
		"../core/request/request.go", "../core/deadline/deadline.go",
		"../core/allocate/allocate.go",
	}
	iso := regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)
	const maxSentence = 90
	fset := token.NewFileSet()
	scanned := 0
	{
		for _, f := range files {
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
				s, err := strconv.Unquote(lit.Value)
				if err != nil || strings.Count(s, " ") < 3 {
					return true
				}
				pos := fset.Position(lit.Pos())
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
				return true
			})
		}
	}
	if scanned != len(files) {
		t.Fatalf("scanned only %d files: the scan has lost its sources", scanned)
	}
}
