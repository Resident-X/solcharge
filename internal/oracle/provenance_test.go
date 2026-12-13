package oracle

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// substitution is one line of a predecessor test file changed to route a
// decision-step call through parityStep.
type substitution struct {
	file     string
	line     int
	original string
	routed   string
}

// substitutions lists every change made to the predecessor's test files.
var substitutions = []substitution{
	{"helpers_test.go", 131, "\tr, st := Step(s.p, s.s, s.in, s.st, s.now)", "\tr, st := parityStep(s.t, s, s.p, s.s, s.in, s.st, s.now)"},
	{"engine_test.go", 565, "\tStep(s.p, s.s, s.in, st, s.now.Add(5*time.Second))", "\tparityStep(t, s, s.p, s.s, s.in, st, s.now.Add(5*time.Second))"},
	{"engine_test.go", 598, "\tr, _ := Step(s.p, s.s, s.in, s.st, s.now)", "\tr, _ := parityStep(t, s, s.p, s.s, s.in, s.st, s.now)"},
	{"review_test.go", 29, "\t\tr, st = Step(p, s, in, st, now)", "\t\tr, st = parityStep(t, &st, p, s, in, st, now)"},
	{"review_test.go", 53, "\t\t\tr, st = Step(p, s, in, st, now)", "\t\t\tr, st = parityStep(t, &st, p, s, in, st, now)"},
	{"review_test.go", 102, "\tr, _ := Step(s.p, s.s, s.in, s.st, s.now)", "\tr, _ := parityStep(t, s, s.p, s.s, s.in, s.st, s.now)"},
}

// provenance reads the recorded commit, the predecessor files' hashes and the
// added files from the package documentation.
func provenance(t *testing.T) (commit string, hashes map[string]string, added []string) {
	t.Helper()
	b, err := os.ReadFile("doc.go")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	if m := regexp.MustCompile(`(?m)^// Provenance commit: ([0-9a-f]{40})$`).FindStringSubmatch(doc); m != nil {
		commit = m[1]
	}
	hashes = map[string]string{}
	for _, m := range regexp.MustCompile(`(?m)^//\t([0-9a-f]{64}) (\S+)$`).FindAllStringSubmatch(doc, -1) {
		hashes[m[2]] = m[1]
	}
	if m := regexp.MustCompile(`(?s)// Files this repository adds: (.*?)\.\n`).FindStringSubmatch(doc); m != nil {
		for _, f := range strings.Split(strings.ReplaceAll(m[1], "//", ""), ",") {
			added = append(added, strings.TrimSpace(f))
		}
	}
	if commit == "" || len(hashes) == 0 || len(added) == 0 {
		t.Fatalf("doc.go does not record the provenance commit (%q), the file hashes (%d) and the added files (%d)", commit, len(hashes), len(added))
	}
	return commit, hashes, added
}

// predecessorFiles returns the names of the copied predecessor files.
func predecessorFiles(t *testing.T) []string {
	t.Helper()
	_, hashes, _ := provenance(t)
	var names []string
	for n := range hashes {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// undo restores a copied file's predecessor content: the package clause and
// the recorded substitutions are reversed, and nothing else is touched.
func undo(name string, content []byte) ([]byte, error) {
	lines := strings.Split(string(content), "\n")
	clauses := 0
	for i, l := range lines {
		if l == "package oracle" {
			lines[i] = "package engine"
			clauses++
		}
	}
	if clauses != 1 {
		return nil, fmt.Errorf("%s: want one package clause \"package oracle\", found %d", name, clauses)
	}
	for _, s := range substitutions {
		if s.file != name {
			continue
		}
		if s.line < 1 || s.line > len(lines) || lines[s.line-1] != s.routed {
			return nil, fmt.Errorf("%s:%d: the routed line is not as recorded", name, s.line)
		}
		lines[s.line-1] = s.original
	}
	return []byte(strings.Join(lines, "\n")), nil
}

func sha(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: every copied file matches the recorded predecessor
// commit once the package clause and the routed decision-step calls are
// undone, and the package holds nothing else but the listed added files.
func TestProvenance(t *testing.T) {
	commit, hashes, added := provenance(t)
	if commit != "d565138ff3fdd7940db8121a09735daa57d3e0c4" {
		t.Errorf("provenance commit %s", commit)
	}
	known := map[string]bool{}
	for _, a := range added {
		if _, dup := hashes[a]; dup {
			t.Errorf("%s is listed both as copied and as added", a)
		}
		known[a] = true
	}
	for name, want := range hashes {
		known[name] = true
		b, err := os.ReadFile(name)
		if err != nil {
			t.Errorf("copied file missing: %v", err)
			continue
		}
		restored, err := undo(name, b)
		if err != nil {
			t.Error(err)
			continue
		}
		if got := sha(restored); got != want {
			t.Errorf("%s differs from the predecessor commit beyond the package clause and the routed calls: sha256 %s, recorded %s", name, got, want)
		}
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !known[e.Name()] {
			t.Errorf("%s is neither a copied predecessor file nor a listed added file", e.Name())
		}
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: each substitution only routes a decision-step call
// through parityStep, adding the test and the stream and changing nothing else.
func TestSubstitutionsOnlyRouteTheDecisionStep(t *testing.T) {
	route := regexp.MustCompile(`^(.*)parityStep\((s\.t|t), (s|&st), (.*)$`)
	for _, s := range substitutions {
		m := route.FindStringSubmatch(s.routed)
		if m == nil || m[1]+"Step("+m[4] != s.original || strings.Count(s.original, "Step(") != 1 {
			t.Errorf("%s:%d: %q is not %q routed through parityStep", s.file, s.line, s.routed, s.original)
		}
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: the provenance check fails on any other change to a
// copied file, so it cannot pass a drifted copy.
func TestProvenanceDetectsChanges(t *testing.T) {
	_, hashes, _ := provenance(t)
	engine, err := os.ReadFile("engine.go")
	if err != nil {
		t.Fatal(err)
	}
	edited := bytes.Replace(engine, []byte("return t.r, t.st"), []byte("return t.r, t.st "), 1)
	if restored, err := undo("engine.go", edited); err != nil || sha(restored) == hashes["engine.go"] {
		t.Errorf("an edited engine file passes the provenance check (err %v)", err)
	}
	helpers, err := os.ReadFile("helpers_test.go")
	if err != nil {
		t.Fatal(err)
	}
	unrouted := bytes.Replace(helpers, []byte("parityStep(s.t, s, "), []byte("Step("), 1)
	if _, err := undo("helpers_test.go", unrouted); err == nil {
		t.Error("an unrouted decision-step call passes the provenance check")
	}
	if _, err := undo("types.go", bytes.Replace(engine, []byte("package oracle"), []byte("package other"), 1)); err == nil {
		t.Error("a changed package clause passes the provenance check")
	}
}
