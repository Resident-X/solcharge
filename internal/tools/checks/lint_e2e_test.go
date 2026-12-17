package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// pinnedLinter is the linter lint:install puts in the repository, or a skip
// when it is not installed.
func pinnedLinter(t *testing.T) string {
	t.Helper()
	bin, err := filepath.Abs(filepath.Join("..", "..", "..", ".tools", "golangci-lint"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bin); err != nil {
		t.Skipf("golangci-lint not installed (task lint:install): %v", err)
	}
	return bin
}

// seededFindings is a module's code with one finding of each class the
// repository's configuration enables, the errcheck ones in a nested package,
// and the places each must fail at: file, declaration and linter.
func seededFindings() (map[string]string, [][3]string) {
	var bounded strings.Builder
	bounded.WriteString("package bound\n\n// Big is over the complexity and size bounds, both found on its first line.\nfunc Big(x int) int {\n\ty := 0\n")
	for i := range 32 {
		fmt.Fprintf(&bounded, "\tif x == %d {\n\t\ty++\n\t\ty *= 2\n\t}\n", i)
	}
	bounded.WriteString("\treturn y\n}\n")
	var body strings.Builder
	for i := range 20 {
		fmt.Fprintf(&body, "\ts += strconv.Itoa(n*%d) + \"-\" + strconv.Itoa(n+%d)\n", i+3, i+7)
	}
	files := map[string]string{
		"format/format.go": "package format\n\nfunc  Spaced() int {\n  return 1\n}\n",
		"vet/vet.go":       "package vet\n\nimport \"fmt\"\n\nfunc Wrong() string { return fmt.Sprintf(\"%d\", \"text\") }\n",
		"static/static.go": "package static\n\nimport \"time\"\n\nfunc Nap() { time.Sleep(1) }\n",
		"ineff/ineff.go":   "package ineff\n\nfunc Lost(n int) int {\n\tx := n\n\tx = 2\n\treturn x\n}\n",
		"deep/inner/errs/errs.go": "package errs\n\nimport \"os\"\n\nfunc Ignore() {\n" +
			"\tos.Remove(\"a\")\n\tos.Remove(\"b\")\n\tos.Remove(\"c\")\n\tos.Remove(\"d\")\n}\n",
		"unused/unused.go": "package unused\n\nfunc helper() int { return 1 }\n",
		"dup/dup.go": "package dup\n\nimport \"strconv\"\n\nfunc One(n int) string {\n\ts := \"\"\n" + body.String() + "\treturn s\n}\n\n" +
			"func Two(n int) string {\n\ts := \"\"\n" + body.String() + "\treturn s\n}\n",
		"bound/bound.go": bounded.String(),
	}
	want := [][3]string{
		{"format/format.go", "Spaced", "gofmt"},
		{"vet/vet.go", "Wrong", "govet"},
		{"static/static.go", "Nap", "staticcheck"},
		{"ineff/ineff.go", "Lost", "ineffassign"},
		{"deep/inner/errs/errs.go", "Ignore", "errcheck"},
		{"unused/unused.go", "helper", "unused"},
		{"dup/dup.go", "One", "dupl"},
		{"dup/dup.go", "Two", "dupl"},
		{"bound/bound.go", "Big", "gocyclo"},
		{"bound/bound.go", "Big", "funlen"},
	}
	return files, want
}

// lintFailures are the failure lines a run names for file, declaration and
// linter.
func lintFailures(out, file, decl, linter string) []string {
	var got []string
	for _, f := range FailuresInLog(out) {
		_, line, _ := strings.Cut(f, " ")
		if strings.HasPrefix(line, "lint "+file+":") && strings.Contains(line, " "+decl+": "+linter+": ") {
			got = append(got, line)
		}
	}
	return got
}

// PER-MAINTAINER-001.C6, DEC-STATIC-ANALYSIS-GATE: end to end in a throwaway
// module, with the pinned linter and the repository's own configuration, the
// build checks and the full run pass on a clean module with an empty list,
// and both fail on a seeded finding of every enabled class: an unformatted
// file, a vet, a staticcheck and an ineffassign finding, an unchecked error in
// a nested package, unused code, two duplicated blocks, and one function over
// the complexity and the size bound, both found on its first line. None is
// folded into another on its line or capped by count: four unchecked errors
// with one message fail four times.
// PER-MAINTAINER-001.C6, DEC-STATIC-ANALYSIS-GATE: an exception covers only
// its own file, declaration and linter, up to its recorded value; one above
// it, a stale one, and one the main branch's list lacks or records lower each
// fail, the stale one naming the entry to delete and its owner. A nolint
// directive, a generated-code header and a line directive each fail, a
// generated file is linted, and a function moved by a line directive onto an
// excepted function's line fails as a function other than the one there. An
// imported package in a directory ./... skips fails as unlinted. The list and the configuration are compared with a real
// origin/main, never the change itself, and one loosening of the
// configuration of each kind (a linter dropped, an exclusion rule, an
// excluded path, an excluded function, a raised threshold, findings folded)
// fails naming its key, as does a second module. A linter committed to the
// tools directory fails by name and is not run, and a stand-in there, untracked
// or committed, fails before it runs.
// Slow: it runs the linter and go in a throwaway module several times.
func TestLintGateEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs the linter and go in a throwaway module")
	}
	noSummaryLeak(t)
	linter := pinnedLinter(t)
	config, err := os.ReadFile(filepath.Join("..", "..", "..", lintConfig))
	if err != nil {
		t.Fatal(err)
	}
	bin := buildChecks(t)
	dir := t.TempDir()
	fixture(t, dir, map[string]string{
		"go.mod":       "module example.com/lintfx\n\ngo 1.26\n",
		lintConfig:     string(config),
		exceptionsFile: "[]\n",
		".gitignore":   "/.tools/\n",
		"a/a.go":       "package a\n\n// A is clean.\nfunc A() int { return 1 }\n",
		"a/a_test.go":  "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {\n\tif A() != 1 {\n\t\tt.Fatal(A())\n\t}\n}\n",
	})
	installLinter(t, dir, func(bin string) error { return os.Symlink(linter, bin) })
	// origin/main holds the configuration but no exceptions list yet, so the
	// first one lands as the baseline.
	withOrigin(t, dir, "go.mod", lintConfig, ".gitignore", "a")
	round := []string{"round", "-build-target", "10m", "-suite-target", "10m", "-test-target", "1m", "-test-timeout", "10m", "-check-timeout", "5m"}
	full := []string{"full", "-test-timeout", "10m", "-check-timeout", "5m"}
	p := platform()

	for _, args := range [][]string{round, full} {
		if out, code := checks(t, bin, dir, nil, args...); code != 0 || !strings.Contains(out, "lint: 0 findings, 0 listed exceptions, 0 failing") ||
			!strings.Contains(out, "origin/main holds no lint-exceptions.json: this one lands as the baseline") {
			t.Fatalf("%s on a clean module: exit %d\n%s", args[0], code, out)
		}
	}

	// A linter committed to the tools directory could be a stand-in that
	// writes an empty report: the gate fails naming it and does not run it.
	gitIn(t, dir, "add", "-f", lintBin)
	for _, args := range [][]string{round, full} {
		out, code := checks(t, bin, dir, nil, args...)
		if code != 1 || len(lintFailures(out, lintBin, fileDeclaration, "tracked")) != 1 || !strings.Contains(out, lintBin+" not run") {
			t.Errorf("%s with a tracked linter: exit %d\n%s", args[0], code, out)
		}
	}
	gitIn(t, dir, "rm", "-q", "--cached", lintBin)

	// A stand-in at the linter's place, untracked or committed, that would
	// write an empty report and leave a marker: it fails by its SHA-256, or by
	// being tracked, and is never run.
	mark := filepath.Join(t.TempDir(), "ran")
	place := filepath.Join(dir, filepath.FromSlash(lintBin))
	stand := "#!/bin/sh\ntouch " + mark + "\nwhile [ $# -gt 0 ]; do\n\tif [ \"$1\" = --output.json.path ]; then printf '{\"Issues\":[]}' > \"$2\"; fi\n\tshift\ndone\n"
	if err := os.Remove(place); err != nil {
		t.Fatal(err)
	}
	installLinter(t, dir, func(bin string) error { return os.WriteFile(bin, []byte(stand), 0o755) })
	for _, tracked := range []bool{false, true} {
		if tracked {
			gitIn(t, dir, "add", "-f", lintBin)
		}
		for _, args := range [][]string{round, full} {
			out, code := checks(t, bin, dir, nil, args...)
			refused := strings.Contains(out, lintBin+" not run: its SHA-256 is ")
			if tracked {
				refused = len(lintFailures(out, lintBin, fileDeclaration, "tracked")) == 1
			}
			if code != 1 || !refused || strings.Contains(out, "== "+lintBin) {
				t.Errorf("%s with a stand-in linter (tracked %v): exit %d\n%s", args[0], tracked, code, out)
			}
			if _, err := os.Stat(mark); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s ran the stand-in linter (tracked %v): %v", args[0], tracked, err)
			}
		}
	}
	gitIn(t, dir, "rm", "-q", "--cached", lintBin)
	if err := os.Remove(place); err != nil {
		t.Fatal(err)
	}
	installLinter(t, dir, func(bin string) error { return os.Symlink(linter, bin) })

	files, want := seededFindings()
	fixture(t, dir, files)
	for _, args := range [][]string{round, full} {
		out, code := checks(t, bin, dir, nil, args...)
		if code != 1 || !strings.Contains(out, "failing on "+p) {
			t.Errorf("%s with seeded findings: exit %d\n%s", args[0], code, out)
		}
		for _, w := range want {
			if len(lintFailures(out, w[0], w[1], w[2])) == 0 {
				t.Errorf("%s: no failure line for %s %s %s\n%s", args[0], w[0], w[1], w[2], out)
			}
		}
		if got := lintFailures(out, "deep/inner/errs/errs.go", "Ignore", "errcheck"); len(got) != 4 {
			t.Errorf("%s: %d unchecked-error failures, want all 4: %q", args[0], len(got), got)
		}
	}

	// No comment hides a finding: a nolint directive and a generated-code
	// header each fail by rule, and the generated file's own finding is
	// still reported.
	suppressed := map[string]string{
		"quiet/quiet.go": "package quiet\n\nimport \"os\"\n\nfunc Quiet() {\n\tos.Remove(\"q\") //nolint:errcheck\n}\n",
		"gen/gen.go":     "// Code generated by hand. DO NOT EDIT.\n\npackage gen\n\nimport \"os\"\n\nfunc Gen() { os.Remove(\"g\") }\n",
		// A line directive moves a function over the bounds onto Big's
		// first line, where its findings would be judged as Big's.
		"moved/moved.go": strings.Replace(strings.Replace(files["bound/bound.go"], "package bound", "package moved", 1),
			"// Big is over the complexity and size bounds, both found on its first line.\nfunc Big(", "//line ../bound/bound.go:4\nfunc Moved(", 1),
		// A package in a directory ./... skips builds when imported, but
		// the linter never reads it.
		"_hidden/hidden.go": "package hidden\n\nimport \"os\"\n\n// H drops an error.\nfunc H() { os.Remove(\"h\") }\n",
		"uses/uses.go":      "package uses\n\nimport \"example.com/lintfx/_hidden\"\n\n// U calls the hidden package.\nfunc U() { hidden.H() }\n",
	}
	fixture(t, dir, suppressed)
	for _, args := range [][]string{round, full} {
		out, code := checks(t, bin, dir, nil, args...)
		for _, w := range [][3]string{{"quiet/quiet.go", "Quiet", "nolint"}, {"gen/gen.go", fileDeclaration, "generated"}, {"gen/gen.go", "Gen", "errcheck"}, {"moved/moved.go", "Moved", "line"}, {"_hidden/hidden.go", fileDeclaration, "unlinted"}} {
			if code != 1 || len(lintFailures(out, w[0], w[1], w[2])) != 1 {
				t.Errorf("%s with suppressions: exit %d, no single failure line for %s %s %s\n%s", args[0], code, w[0], w[1], w[2], out)
			}
		}
		for _, linter := range []string{"gocyclo", "funlen"} {
			misplaced := 0
			for _, l := range lintFailures(out, "bound/bound.go", "Big", linter) {
				if strings.Contains(l, "it measures function Moved but its position is in Big") {
					misplaced++
				}
			}
			if misplaced != 1 {
				t.Errorf("%s: %d failures for the moved function's %s finding judged as Big's, want 1\n%s", args[0], misplaced, linter, out)
			}
		}
	}
	for name := range suppressed {
		if err := os.RemoveAll(filepath.Join(dir, filepath.Dir(name))); err != nil {
			t.Fatal(err)
		}
	}

	// The vet finding fails go vet itself, which no exception covers, so it
	// goes before the exceptions are tried.
	fixture(t, dir, map[string]string{"vet/vet.go": "package vet\n"})

	// The bound function's measured values, as the linter reports them.
	out, _ := checks(t, bin, dir, nil, round...)
	cyclo, length := measuredIn(t, out, "gocyclo"), measuredIn(t, out, "funlen")

	// Excepting every seeded finding at its measured value passes; an
	// exception of one linter does not cover another linter's finding in the
	// same declaration (the bound function's funlen stays unlisted here).
	listed := []string{
		`{"file":"format/format.go","declaration":"Spaced","linter":"gofmt","owner":"DEC-A"}`,
		`{"file":"static/static.go","declaration":"Nap","linter":"staticcheck","owner":"DEC-A"}`,
		`{"file":"ineff/ineff.go","declaration":"Lost","linter":"ineffassign","owner":"DEC-A"}`,
		`{"file":"ineff/ineff.go","declaration":"Lost","linter":"staticcheck","owner":"DEC-A"}`,
		`{"file":"deep/inner/errs/errs.go","declaration":"Ignore","linter":"errcheck","owner":"DEC-A"}`,
		`{"file":"unused/unused.go","declaration":"helper","linter":"unused","owner":"DEC-A"}`,
		`{"file":"dup/dup.go","declaration":"One","linter":"dupl","owner":"DEC-A"}`,
		`{"file":"dup/dup.go","declaration":"Two","linter":"dupl","owner":"DEC-A"}`,
		fmt.Sprintf(`{"file":"bound/bound.go","declaration":"Big","linter":"gocyclo","value":%d,"owner":"DEC-A"}`, cyclo),
	}
	writeList := func(entries ...string) {
		t.Helper()
		fixture(t, dir, map[string]string{"lint-exceptions.json": "[\n" + strings.Join(entries, ",\n") + "\n]\n"})
	}
	writeList(listed...)
	out, code := checks(t, bin, dir, nil, round...)
	if fails := FailuresInLog(out); code != 1 || len(fails) != 1 || len(lintFailures(out, "bound/bound.go", "Big", "funlen")) != 1 {
		t.Errorf("all but the size finding excepted: exit %d, failures %q\n%s", code, fails, out)
	}
	sized := fmt.Sprintf(`{"file":"bound/bound.go","declaration":"Big","linter":"funlen","value":%d,"owner":"DEC-A"}`, length)
	writeList(append(listed, sized)...)
	if out, code := checks(t, bin, dir, nil, round...); code != 0 {
		t.Fatalf("every finding excepted at its measured value: exit %d\n%s", code, out)
	}

	// The list lands on main as the baseline; from here it only shrinks.
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "baseline")
	gitIn(t, dir, "push", "-q", "origin", "main")

	// A finding above its recorded value fails, naming what to change.
	fixture(t, dir, map[string]string{"bound/bound.go": strings.Replace(files["bound/bound.go"], "\treturn y\n", "\tif x == 99 {\n\t\ty++\n\t}\n\treturn y\n", 1)})
	out, code = checks(t, bin, dir, nil, round...)
	if got := lintFailures(out, "bound/bound.go", "Big", "gocyclo"); code != 1 || len(got) != 1 ||
		!strings.Contains(got[0], fmt.Sprintf("measured %d, above the %d lint-exceptions.json records for DEC-A", cyclo+1, cyclo)) {
		t.Errorf("complexity above its recorded value: exit %d, %q\n%s", code, got, out)
	}
	fixture(t, dir, map[string]string{"bound/bound.go": files["bound/bound.go"]})

	// A fixed finding leaves its exception stale, which fails naming the
	// entry to delete and its owner.
	fixture(t, dir, map[string]string{"unused/unused.go": "package unused\n"})
	out, code = checks(t, bin, dir, nil, round...)
	stale := marker + p + ` lint stale exception: delete {"file":"unused/unused.go","declaration":"helper","linter":"unused"} (owner DEC-A) from lint-exceptions.json: it matches no finding`
	if code != 1 || !strings.Contains(out, stale) {
		t.Errorf("stale exception: exit %d\n%s", code, out)
	}

	// Against main's list, an added exception and a raised value each fail,
	// although the list matches the findings exactly.
	fixture(t, dir, map[string]string{"unused/unused.go": "package unused\n\nfunc helper() int { return 1 }\n\nfunc other() int { return 2 }\n"})
	raised := strings.Replace(sized, fmt.Sprintf(`"value":%d`, length), fmt.Sprintf(`"value":%d`, length+5), 1)
	writeList(append(listed, raised, `{"file":"unused/unused.go","declaration":"other","linter":"unused","owner":"DEC-A"}`)...)
	out, code = checks(t, bin, dir, nil, full...)
	for _, w := range []string{
		marker + p + ` lint exception added: {"file":"unused/unused.go","declaration":"other","linter":"unused"} (owner DEC-A) is not in the main branch's lint-exceptions.json`,
		marker + p + fmt.Sprintf(` lint exception raised: {"file":"bound/bound.go","declaration":"Big","linter":"funlen"} records %d where the main branch's lint-exceptions.json records %d`, length+5, length),
	} {
		if code != 1 || !strings.Contains(out, w) {
			t.Errorf("growing the list: exit %d, want %q\n%s", code, w, out)
		}
	}
	if n := len(FailuresInLog(out)); n != 2 {
		t.Errorf("growing the list: %d failures, want the 2 list changes\n%s", n, out)
	}

	// Back to main's list, the configuration may only tighten against
	// main's: one loosening of each kind fails on a line naming its key, and
	// a second module fails too.
	fixture(t, dir, map[string]string{"unused/unused.go": files["unused/unused.go"]})
	writeList(append(listed, sized)...)
	if out, code := checks(t, bin, dir, nil, round...); code != 0 {
		t.Fatalf("back to main's list: exit %d\n%s", code, out)
	}
	var cfg map[string]any
	if err := json.Unmarshal(config, &cfg); err != nil {
		t.Fatal(err)
	}
	linters := cfg["linters"].(map[string]any)
	linters["enable"] = slices.DeleteFunc(linters["enable"].([]any), func(l any) bool { return l == "dupl" })
	exclusions := linters["exclusions"].(map[string]any)
	exclusions["rules"] = append(exclusions["rules"].([]any), map[string]any{"path": "quiet/", "linters": []any{"errcheck"}})
	exclusions["paths"] = []any{"gen/"}
	settings := linters["settings"].(map[string]any)
	delete(settings, "dupl")
	settings["errcheck"] = map[string]any{"exclude-functions": []any{"os.Remove"}}
	settings["gocyclo"].(map[string]any)["min-complexity"] = 40
	cfg["issues"].(map[string]any)["uniq-by-line"] = true
	loose, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	fixture(t, dir, map[string]string{lintConfig: string(loose), "nested/go.mod": "module example.com/nested\n\ngo 1.26\n"})
	out, code = checks(t, bin, dir, nil, full...)
	if strings.Contains(out, "run failed") {
		t.Errorf("the loosened configuration is one the linter runs with, so each loosening is judged, not refused:\n%s", out)
	}
	for _, w := range []string{
		"lint config .golangci.json linters.enable: drops dupl (main: ",
		`lint config .golangci.json linters.exclusions.rules: {"path":"quiet/","linters":["errcheck"]} is not on the main branch (main: [`,
		`lint config .golangci.json linters.exclusions.paths: "gen/" is not on the main branch (main: null)`,
		`lint config .golangci.json linters.settings.errcheck.exclude-functions: is ["os.Remove"] where the main branch sets nothing`,
		"lint config .golangci.json linters.settings.gocyclo.min-complexity: is 40, above the main branch's 30",
		"lint config .golangci.json issues.uniq-by-line: is true; the gate requires false",
		"lint nested/go.mod:1 (file): module: ",
	} {
		if code != 1 || !strings.Contains(out, marker+p+" "+w) {
			t.Errorf("loosened configuration: exit %d, want %q\n%s", code, w, out)
		}
	}
}

// measuredIn reads the measured value of the bound function's finding of
// linter from a run's failure lines.
func measuredIn(t *testing.T, out, linter string) int {
	t.Helper()
	got := lintFailures(out, "bound/bound.go", "Big", linter)
	if len(got) != 1 {
		t.Fatalf("no single %s finding for Big: %q\n%s", linter, got, out)
	}
	_, text, _ := strings.Cut(got[0], linter+": ")
	v, ok := measured(Finding{Linter: linter, Text: text})
	if !ok {
		t.Fatalf("no measured value in %q", got[0])
	}
	return v
}
