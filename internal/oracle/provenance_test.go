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
// call of its decision step, its solar-share function or its session update
// through the hook the parity harness observes.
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
	{"session_test.go", 22, "		if got := solarShareW(c.ev, c.grid, c.fresh); got != c.want {", "		if got := parityShare(t, c.ev, c.grid, c.fresh); got != c.want {"},
	{"session_test.go", 33, "	acc, fin := updateSession(p, acc, c, 2300, 300, true, false, t0)", "	acc, fin := parityUpdateSession(t, \"session\", p, acc, c, 2300, 300, true, false, t0)"},
	{"session_test.go", 42, "		acc, _ = updateSession(p, acc, c, 2300, 300, true, false, now)", "		acc, _ = parityUpdateSession(t, \"session\", p, acc, c, 2300, 300, true, false, now)"},
	{"session_test.go", 53, "	acc2, _ := updateSession(p, acc, c, 2300, 300, true, false, now.Add(10*time.Minute))", "	acc2, _ := parityUpdateSession(t, \"session\", p, acc, c, 2300, 300, true, false, now.Add(10*time.Minute))"},
	{"session_test.go", 60, "	acc, fin = updateSession(p, acc2, c, 0, 0, true, false, now.Add(11*time.Minute))", "	acc, fin = parityUpdateSession(t, \"session\", p, acc2, c, 0, 0, true, false, now.Add(11*time.Minute))"},
	{"session_test.go", 66, "	acc, _ = updateSession(p, acc, c, 2300, 0, true, false, now.Add(12*time.Minute))", "	acc, _ = parityUpdateSession(t, \"session\", p, acc, c, 2300, 0, true, false, now.Add(12*time.Minute))"},
	{"session_test.go", 68, "	acc, _ = updateSession(p, acc, c, 2300, 0, true, false, now.Add(12*time.Minute+5*time.Second))", "	acc, _ = parityUpdateSession(t, \"session\", p, acc, c, 2300, 0, true, false, now.Add(12*time.Minute+5*time.Second))"},
	{"session_test.go", 73, "	acc, fin = updateSession(p, acc, ChargerState{Connected: true, Status: StatusUnknown}, 0, 0, true, false, now.Add(13*time.Minute))", "	acc, fin = parityUpdateSession(t, \"session\", p, acc, ChargerState{Connected: true, Status: StatusUnknown}, 0, 0, true, false, now.Add(13*time.Minute))"},
	{"session_test.go", 78, "	acc, fin = updateSession(p, acc, ChargerState{}, 0, 0, true, false, now.Add(14*time.Minute))", "	acc, fin = parityUpdateSession(t, \"session\", p, acc, ChargerState{}, 0, 0, true, false, now.Add(14*time.Minute))"},
	{"session_test.go", 84, "	acc, fin = updateSession(p, acc, ChargerState{Connected: true, Status: StatusAvailable}, 0, 0, true, true, end)", "	acc, fin = parityUpdateSession(t, \"session\", p, acc, ChargerState{Connected: true, Status: StatusAvailable}, 0, 0, true, true, end)"},
	{"session_test.go", 94, "	acc, _ := updateSession(p, SessionAcc{}, c, 0, 0, true, false, t0)", "	acc, _ := parityUpdateSession(t, \"session\", p, SessionAcc{}, c, 0, 0, true, false, t0)"},
	{"session_test.go", 96, "	acc, _ = updateSession(p, acc, c, 0, 0, true, false, t0.Add(time.Minute))", "	acc, _ = parityUpdateSession(t, \"session\", p, acc, c, 0, 0, true, false, t0.Add(time.Minute))"},
	{"session_test.go", 101, "	acc, _ = updateSession(p, acc, c, 0, 0, true, false, t0.Add(2*time.Minute))", "	acc, _ = parityUpdateSession(t, \"session\", p, acc, c, 0, 0, true, false, t0.Add(2*time.Minute))"},
	{"schedule_test.go", 43, "\t\t\tgot := ActiveRule(rules, c.now, sydney)", "\t\t\tgot := parityActiveRule(t, rules, c.now, sydney)"},
	{"schedule_test.go", 58, "\tif r := ActiveRule([]Rule{a, b}, at(2026, 12, 7, 10, 30), sydney); r == nil || r.ID != \"a\" {", "\tif r := parityActiveRule(t, []Rule{a, b}, at(2026, 12, 7, 10, 30), sydney); r == nil || r.ID != \"a\" {"},
	{"schedule_test.go", 61, "\tif r := ActiveRule([]Rule{b, a}, at(2026, 12, 7, 10, 30), sydney); r == nil || r.ID != \"b\" {", "\tif r := parityActiveRule(t, []Rule{b, a}, at(2026, 12, 7, 10, 30), sydney); r == nil || r.ID != \"b\" {"},
	{"schedule_test.go", 83, "\t\tif got := ActiveRule(r, c.now, sydney) != nil; got != c.want {", "\t\tif got := parityActiveRule(t, r, c.now, sydney) != nil; got != c.want {"},
	{"schedule_test.go", 89, "\tif ActiveRule(w, springStart.Add(time.Hour), sydney) == nil { // Sun 03:30 AEDT", "\tif parityActiveRule(t, w, springStart.Add(time.Hour), sydney) == nil { // Sun 03:30 AEDT"},
	{"schedule_test.go", 92, "\tif ActiveRule(w, time.Date(2026, 10, 3, 20, 0, 0, 0, time.UTC), sydney) != nil { // Sun 07:00 AEDT", "\tif parityActiveRule(t, w, time.Date(2026, 10, 3, 20, 0, 0, 0, time.UTC), sydney) != nil { // Sun 07:00 AEDT"},
	{"schedule_test.go", 99, "\tout, err := ValidateRules([]Rule{good, good}, 32)", "\tout, err := parityValidateRules(t, []Rule{good, good}, 32)"},
	{"schedule_test.go", 123, "\t\tif _, err := ValidateRules([]Rule{r}, 32); err == nil {", "\t\tif _, err := parityValidateRules(t, []Rule{r}, 32); err == nil {"},
	{"schedule_test.go", 128, "\tif _, err := ValidateRules([]Rule{{Days: []string{\"mon\"}, Start: \"09:00\", End: \"10:00\", Mode: ModeFast, MaxCurrent: ptr(20.0)}}, 16); err == nil {", "\tif _, err := parityValidateRules(t, []Rule{{Days: []string{\"mon\"}, Start: \"09:00\", End: \"10:00\", Mode: ModeFast, MaxCurrent: ptr(20.0)}}, 16); err == nil {"},
	{"schedule_test.go", 133, "\tif _, err := ValidateRules(dup, 32); err == nil || !strings.Contains(err.Error(), \"duplicate\") {", "\tif _, err := parityValidateRules(t, dup, 32); err == nil || !strings.Contains(err.Error(), \"duplicate\") {"},
	{"schedule_test.go", 136, "\tif _, err := ValidateRules(make([]Rule, MaxRules+1), 32); err == nil {", "\tif _, err := parityValidateRules(t, make([]Rule, MaxRules+1), 32); err == nil {"},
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

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: each substitution only routes a
// call through its hook, adding the test and the stream and changing nothing
// else.
func TestSubstitutionsOnlyRouteTheDecisionStep(t *testing.T) {
	routes := []struct {
		re   *regexp.Regexp
		name string // the predecessor function the hook routes
		rest int    // the submatch holding the call's own arguments
	}{
		{regexp.MustCompile(`^(.*)parityStep\((s\.t|t), (s|&st), (.*)$`), "Step", 4},
		{regexp.MustCompile(`^(.*)parityShare\(t, (.*)$`), "solarShareW", 2},
		{regexp.MustCompile(`^(.*)parityUpdateSession\(t, "session", (.*)$`), "updateSession", 2},
		{regexp.MustCompile(`^(.*)parityActiveRule\(t, (.*)$`), "ActiveRule", 2},
		{regexp.MustCompile(`^(.*)parityValidateRules\(t, (.*)$`), "ValidateRules", 2},
	}
	for _, s := range substitutions {
		ok := false
		for _, r := range routes {
			if m := r.re.FindStringSubmatch(s.routed); m != nil && m[1]+r.name+"("+m[r.rest] == s.original && strings.Count(s.original, r.name+"(") == 1 {
				ok = true
			}
		}
		if !ok {
			t.Errorf("%s:%d: %q is not %q routed through its hook", s.file, s.line, s.routed, s.original)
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
