package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fixture writes files into dir.
func fixture(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// buildChecks builds the tool into a temporary directory.
func buildChecks(t *testing.T) string {
	t.Helper()
	for _, tool := range []string{"go"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	bin := filepath.Join(t.TempDir(), "checks")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("building the tool: %v\n%s", err, out)
	}
	return bin
}

// checks runs the built tool in dir and returns its output and exit code.
func checks(t *testing.T, bin, dir string, env []string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	// A fixture run never writes the real CI run summary: the parent's
	// GITHUB_STEP_SUMMARY is blanked unless the caller names its own file.
	cmd.Env = append(append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GITHUB_STEP_SUMMARY="), env...)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return string(out), code
}

// DEC-BUILD-TIME-REPORTED-NOT-JUDGED: end to end in a throwaway module, round
// runs the fast tests, compiles every test (slow ones included) without
// running slow ones, passes with a warning when a fast test, the fast suite
// or the checks are over their targets, and fails, naming it, a test that
// hangs past the hard limit; full runs the slow tests too and names each
// failure with its platform in the log and the run summary.
// PER-MAINTAINER-001.C5
// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: the tool refuses to run without its
// tuning flags, and takes no comparison base.
// Slow: it builds and runs go many times.
// PER-MAINTAINER-001.C5
func TestChecksEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs go in a throwaway module")
	}
	noSummaryLeak(t)
	bin := buildChecks(t)
	dir := t.TempDir()
	fixture(t, dir, map[string]string{
		"go.mod": "module example.com/fx\n\ngo 1.26\n",
		"a/a.go": "package a\n\nfunc A() int { return 1 }\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n\n" +
			"func TestSlowA(t *testing.T) {\n\tif testing.Short() {\n\t\tt.Skip(\"slow\")\n\t}\n\tt.Fatal(\"slow test ran\")\n}\n",
		"b/b.go":      "package b\n\nimport \"example.com/fx/a\"\n\nfunc B() int { return a.A() }\n",
		"b/b_test.go": "package b\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) {}\n",
		"c/c.go":      "package c\n",
		"c/c_test.go": "package c\n\nimport \"testing\"\n\nfunc TestC(t *testing.T) {\n\tif !testing.Short() {\n\t\tt.Fatal(\"slow part ran\")\n\t}\n}\n",
	})
	noLint(t, dir)
	round := []string{"round", "-build-target", "60s", "-suite-target", "30s", "-test-target", "1s", "-test-timeout", "3m", "-check-timeout", "5m"}
	p := platform()

	// The fast tests pass; a's slow test is skipped.
	out, code := checks(t, bin, dir, nil, round...)
	if code != 0 || !strings.Contains(out, "Build checks: all passed on "+p) {
		t.Fatalf("clean round: exit %d\n%s", code, out)
	}

	// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: a missing tuning flag, or the
	// comparison base the round no longer takes, refuses to run.
	for _, args := range [][]string{
		{"round", "-build-target", "60s", "-test-target", "1s"},
		append([]string{"round", "-base", "main"}, round[1:]...),
		{"daily"},
		{"full"},
		{"full", "-test-timeout", "0s"},
		{"full", "-test-timeout", "3m"},
		{"full", "-test-timeout", "3m", "-check-timeout", "0s"},
		{"round", "-build-target", "60s", "-suite-target", "30s", "-test-target", "1s", "-test-timeout", "3m"},
		{"round", "-build-target", "60s", "-suite-target", "30s", "-test-target", "1s", "-test-timeout", "3m", "-check-timeout", "0s"},
	} {
		if out, code := checks(t, bin, dir, nil, args...); code != 2 || strings.Contains(out, "== go") {
			t.Errorf("%q: exit %d, want a refusal before any check\n%s", args, code, out)
		}
	}

	// A compile error in a slow test fails the checks: every build compiles
	// every test.
	fixture(t, dir, map[string]string{"c/slow_test.go": "package c\n\nimport \"testing\"\n\nfunc TestSlowC(t *testing.T) {\n\tif testing.Short() {\n\t\tt.Skip()\n\t}\n\tundefined()\n}\n"})
	out, code = checks(t, bin, dir, nil, round...)
	if code == 0 || !strings.Contains(out, marker+p+" (go vet ./... failed)") {
		t.Fatalf("broken slow test: exit %d\n%s", code, out)
	}
	fixture(t, dir, map[string]string{"c/slow_test.go": "package c\n\nimport \"testing\"\n\nfunc TestSlowC(t *testing.T) {\n\tif testing.Short() {\n\t\tt.Skip()\n\t}\n\tt.Fatal(\"slow test ran\")\n}\n"})

	// C1, C3: every time over its target with all tests passing passes, with a
	// warning for each, and the round reports its times, the cached ones marked.
	fixture(t, dir, map[string]string{"b/b_test.go": "package b\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestB(t *testing.T) { time.Sleep(300 * time.Millisecond) }\n"})
	over := []string{"round", "-build-target", "1ms", "-suite-target", "200ms", "-test-target", "100ms", "-test-timeout", "3m", "-check-timeout", "5m"}
	out, code = checks(t, bin, dir, nil, over...)
	for _, want := range []string{
		"Build checks: all passed on " + p,
		"warning: the build checks took ", "over the build target of 1ms",
		"warning: the fast suite took ", "over the suite target of 200ms",
		"warning: b.TestB took ", "over the per-test target of 100ms: a candidate to mark slow",
		"time: slowest: b.TestB 3",
	} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("every time over its target: exit %d, want %q\n%s", code, want, out)
		}
	}
	if strings.Contains(out, marker) {
		t.Fatalf("a warning carried the failure marker\n%s", out)
	}
	out, code = checks(t, bin, dir, nil, over...)
	if code != 0 || !strings.Contains(out, "warning: b.TestB took ") || !strings.Contains(out, "(cached), over the per-test target of 100ms") {
		t.Fatalf("cached time: exit %d\n%s", code, out)
	}

	// C2: a test still running at the hard limit is stopped and fails the
	// round, named as a failure and not as a time warning.
	fixture(t, dir, map[string]string{"b/b_test.go": "package b\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestHang(t *testing.T) { time.Sleep(time.Hour) }\n"})
	hang := []string{"round", "-build-target", "60s", "-suite-target", "30s", "-test-target", "1s", "-test-timeout", "2s", "-check-timeout", "5m"}
	began := time.Now()
	out, code = checks(t, bin, dir, nil, hang...)
	if code == 0 || !strings.Contains(out, marker+p+" b.TestHang (cut off at the time limit)") || !strings.Contains(out, "test timed out after 2s") || strings.Contains(out, "warning: b.TestHang") {
		t.Fatalf("hanging test: exit %d\n%s", code, out)
	}
	if took := time.Since(began); took > time.Minute {
		t.Errorf("a hang at a 2s limit took %s", took)
	}
	// PER-MAINTAINER-001.C5: the full run stops a hung test at its hard time
	// limit too, naming it as a failure.
	began = time.Now()
	out, code = checks(t, bin, dir, nil, "full", "-test-timeout", "2s", "-check-timeout", "5m")
	if code == 0 || !strings.Contains(out, marker+p+" b.TestHang (cut off at the time limit)") || !strings.Contains(out, "test timed out after 2s") {
		t.Fatalf("full run hanging test: exit %d\n%s", code, out)
	}
	if took := time.Since(began); took > time.Minute {
		t.Errorf("a full run hang at a 2s limit took %s", took)
	}
	// PER-MAINTAINER-001.C5: a hung subtest, to which the runner attaches its
	// panic, still gets the runner's message and list, and the failure line
	// says it was cut off and names the subtests that were running.
	fixture(t, dir, map[string]string{"b/b_test.go": "package b\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestHang(t *testing.T) {\n\tt.Log(\"own line\")\n\tt.Run(\"outer\", func(t *testing.T) { t.Run(\"inner\", func(t *testing.T) { time.Sleep(time.Hour) }) })\n}\n"})
	for _, args := range [][]string{hang, {"full", "-test-timeout", "2s", "-check-timeout", "5m"}} {
		out, code = checks(t, bin, dir, nil, args...)
		line := marker + p + " b.TestHang (cut off at the time limit while running TestHang/outer, TestHang/outer/inner)"
		at := strings.Index(out, "--- FAIL b.TestHang (cut off")
		if code == 0 || !strings.Contains(out, line) || at < 0 || !strings.HasPrefix(out[at:], "--- FAIL b.TestHang (cut off at the time limit while running TestHang/outer, TestHang/outer/inner)\npanic: test timed out after 2s\n\trunning tests:\n\t\tTestHang ") {
			t.Fatalf("%q with a hung subtest: exit %d\n%s", args[0], code, out)
		}
	}
	fixture(t, dir, map[string]string{"b/b_test.go": "package b\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) {}\n"})

	// The full run runs slow tests too and names each failure with its
	// platform, in the log and the run summary.
	summary := filepath.Join(t.TempDir(), "summary.md")
	out, code = checks(t, bin, dir, []string{"GITHUB_STEP_SUMMARY=" + summary}, "full", "-test-timeout", "10m", "-check-timeout", "5m")
	for _, want := range []string{marker + p + " a.TestSlowA", marker + p + " c.TestSlowC", marker + p + " c.TestC"} {
		if code == 0 || !strings.Contains(out, want) {
			t.Errorf("full run: exit %d, want %q\n%s", code, want, out)
		}
	}
	// Each test package's time is printed beside the limit, with the slowest
	// tests, on this failing run.
	for _, want := range []string{"time: package a took ", "time: package b took ", "time: package c took ", " (hard limit 10m0s)", "time: slowest: "} {
		if !strings.Contains(out, want) {
			t.Errorf("full run: missing %q\n%s", want, out)
		}
	}
	if got := FailuresInLog(out); len(got) != 3 {
		t.Errorf("failures read back from the log: %v", got)
	}
	b, err := os.ReadFile(summary)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "`"+p+"` `a.TestSlowA`") || !strings.Contains(string(b), "`"+p+"` `c.TestSlowC`") {
		t.Errorf("run summary:\n%s", b)
	}
}

// fakeGo writes a go wrapper first on the path that sleeps for secs seconds
// before the named subcommand and then runs the real go, and returns the
// environment that puts it there.
func fakeGo(t *testing.T, sub string, secs int) []string {
	t.Helper()
	real, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go not installed")
	}
	dir := t.TempDir()
	// go test with -exec is the compile-only pass of the test binaries, not
	// the test run, so the test run's delay skips it.
	script := "#!/bin/sh\nif [ \"$1\" = " + sub + " ]; then case \" $* \" in *\" -exec \"*) ;; *) sleep " + strconv.Itoa(secs) + " ;; esac; fi\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return []string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")}
}

// fakeGoTestBuild is fakeGo for the compile-only pass of the test binaries: it
// sleeps only when go test is given -exec, so the real test run is not delayed.
func fakeGoTestBuild(t *testing.T, secs int) []string {
	t.Helper()
	real, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go not installed")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = test ]; then case \" $* \" in *\" -exec \"*) sleep " + strconv.Itoa(secs) + " ;; esac; fi\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return []string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")}
}

// PER-MAINTAINER-001.C5, DEC-BUILD-TIME-REPORTED-NOT-JUDGED: end to end in a
// throwaway module, a build of the test binaries that hangs past the hard time
// limit is stopped and fails the round and the full run by name, as a failure
// and not a time warning, before the tests run; one that takes about a second
// under a ten-second limit passes and the tests then run; a zero or missing
// limit is refused before any check.
// Slow: it runs go several times.
func TestChecksStopAHungTestBuildPass(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs go in a throwaway module")
	}
	noSummaryLeak(t)
	bin := buildChecks(t)
	dir := t.TempDir()
	fixture(t, dir, map[string]string{
		"go.mod":      "module example.com/fx\n\ngo 1.26\n",
		"a/a.go":      "package a\n\nfunc A() int { return 1 }\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n",
	})
	noLint(t, dir)
	p := platform()
	round := func(limit string) []string {
		return []string{"round", "-build-target", "60s", "-suite-target", "30s", "-test-target", "1s", "-test-timeout", "3m", "-check-timeout", limit}
	}
	name := "go test -exec true ./..."
	stopped := "(" + name + " stopped at the hard time limit 2s)"
	for _, args := range [][]string{round("2s"), {"full", "-test-timeout", "3m", "-check-timeout", "2s"}} {
		began := time.Now()
		out, code := checks(t, bin, dir, fakeGoTestBuild(t, 600), args...)
		if code != 1 || !strings.Contains(out, marker+p+" "+stopped) {
			t.Fatalf("hung test build in %s: exit %d\n%s", args[0], code, out)
		}
		if got := FailuresInLog(out); !slices.Contains(got, p+" "+stopped) {
			t.Errorf("%s: the daily verdict reads %v", args[0], got)
		}
		if time.Since(began) > time.Minute {
			t.Errorf("%s: a hung test build at a 2s limit took %s", args[0], time.Since(began))
		}
	}

	// Near-miss: a pass of about a second under a ten-second limit passes and
	// the tests then run.
	out, code := checks(t, bin, dir, fakeGoTestBuild(t, 1), round("10s")...)
	if code != 0 || strings.Contains(out, "stopped at the hard time limit") || !strings.Contains(out, "Build checks: all passed on "+p) {
		t.Errorf("a test build under its limit: exit %d\n%s", code, out)
	}

	// Boundary: a zero or missing limit is refused before any check runs.
	for _, args := range [][]string{round("0s"), round("")[:len(round(""))-2], {"full", "-test-timeout", "3m", "-check-timeout", "0s"}} {
		if out, code := checks(t, bin, dir, fakeGoTestBuild(t, 600), args...); code != 2 || strings.Contains(out, "== go") {
			t.Errorf("%q: exit %d, want a refusal before any check\n%s", args, code, out)
		}
	}
}

// PER-MAINTAINER-001.C5, DEC-BUILD-TIME-REPORTED-NOT-JUDGED: end to end in a
// throwaway module, a vet or build that hangs past the hard time limit for the
// non-test checks is stopped and fails the round and the full run, named with
// the platform in the log and the run summary as a failure and not a time
// warning, and the checks that follow still run; one that takes about a
// second under a ten-second limit passes.
// Slow: it builds and runs go several times.
func TestChecksStopAHungCompileCheck(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs go in a throwaway module")
	}
	noSummaryLeak(t)
	bin := buildChecks(t)
	dir := t.TempDir()
	fixture(t, dir, map[string]string{
		"go.mod":      "module example.com/fx\n\ngo 1.26\n",
		"a/a.go":      "package a\n\nfunc A() int { return 1 }\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n",
	})
	p := platform()
	round := func(limit string) []string {
		return []string{"round", "-build-target", "60s", "-suite-target", "30s", "-test-target", "1s", "-test-timeout", "3m", "-check-timeout", limit}
	}
	summary := filepath.Join(t.TempDir(), "summary.md")
	for _, c := range []struct {
		sub, name string
		args      []string
	}{
		{"vet", "go vet ./...", round("2s")},
		{"build", "CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -buildvcs=false ./...", round("2s")},
		{"vet", "go vet ./...", []string{"full", "-test-timeout", "3m", "-check-timeout", "2s"}},
	} {
		began := time.Now()
		out, code := checks(t, bin, dir, append(fakeGo(t, c.sub, 600), "GITHUB_STEP_SUMMARY="+summary), c.args...)
		stopped := "(" + c.name + " stopped at the hard time limit 2s)"
		if code != 1 || !strings.Contains(out, marker+p+" "+stopped) {
			t.Fatalf("hung %s in %s: exit %d\n%s", c.sub, c.args[0], code, out)
		}
		if got := FailuresInLog(out); !slices.Contains(got, p+" "+stopped) {
			t.Errorf("hung %s in %s: the daily verdict reads %v", c.sub, c.args[0], got)
		}
		if !strings.Contains(out, "== go test") {
			t.Errorf("hung %s in %s: the tests did not run after it\n%s", c.sub, c.args[0], out)
		}
		if took := time.Since(began); took > time.Minute {
			t.Errorf("a hung %s at a 2s limit took %s", c.sub, took)
		}
	}
	b, err := os.ReadFile(summary)
	if err != nil || !strings.Contains(string(b), "`"+p+"` `(go vet ./... stopped at the hard time limit 2s)`") {
		t.Errorf("run summary: %v\n%s", err, b)
	}

	// Near-miss: a vet that takes about a second under a ten-second limit passes.
	out, code := checks(t, bin, dir, fakeGo(t, "vet", 1), round("10s")...)
	if strings.Contains(out, "stopped at the hard time limit") || strings.Contains(out, "(go vet ./... failed)") {
		t.Errorf("a vet under its limit: exit %d\n%s", code, out)
	}
}

// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: in a throwaway module with a warm cache,
// the check round runs the whole fast suite and re-runs, and fails where it
// should, exactly the tests affected by a new package importing a guarded
// package (the guard walks every Go file), a deleted file a test looks up by
// pattern, and an edit to a Go file in another package; every other result is
// reused from the cache.
// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: on that warm cache the full run re-runs
// every test.
//
// Every fixture test calls a tripwire that fails while a sentinel file
// exists. It checks the file through syscall, which the test cache does not
// record, so a cached result never sees it: with the sentinel in place, the
// round's failure lines name exactly the tests that re-ran. The fixture's
// files are dated well in the past, since the toolchain does not cache a test
// that read a file changed in the last few seconds, and the module path is
// unique to the run, so no earlier run's cache entries answer for it.
// Slow: it runs the checks in a throwaway module ten times.
// PER-MAINTAINER-001.C5
func TestCheckRoundReRunsOnlyAffectedTests(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs go in a throwaway module")
	}
	noSummaryLeak(t)
	bin := buildChecks(t)
	dir := t.TempDir()
	sentinel := filepath.Join(t.TempDir(), "re-run")
	module := fmt.Sprintf("example.com/cache%d", time.Now().UnixNano())
	dated := time.Now().Add(-2 * time.Hour)
	write := func(files map[string]string) {
		t.Helper()
		fixture(t, dir, files)
		for name := range files {
			dated = dated.Add(time.Minute) // each write a new, old time
			if err := os.Chtimes(filepath.Join(dir, name), dated, dated); err != nil {
				t.Fatal(err)
			}
		}
	}
	remove := func(name string) {
		t.Helper()
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	trip := func(on bool) {
		t.Helper()
		if !on {
			if err := os.Remove(sentinel); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			return
		}
		if err := os.WriteFile(sentinel, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	test := func(name, body string) string {
		return "package " + name + "\n\nimport (\n" + body[:strings.Index(body, ")\n")] + "\t\"testing\"\n\n\t\"" + module + "/internal/trip\"\n)\n" + body[strings.Index(body, ")\n")+2:]
	}
	aGo := "package a\n\nfunc A() int { return 1 }\n"
	write(map[string]string{
		"go.mod": "module " + module + "\n\ngo 1.26\n",
		"internal/trip/trip.go": "package trip\n\nimport (\n\t\"syscall\"\n\t\"testing\"\n)\n\n" +
			"// Wire fails a test that runs while the sentinel exists.\nfunc Wire(t *testing.T) {\n\tvar st syscall.Stat_t\n" +
			"\tif syscall.Stat(" + strconv.Quote(sentinel) + ", &st) == nil {\n\t\tt.Error(\"re-ran\")\n\t}\n}\n",
		"internal/guarded/guarded.go": "package guarded\n\nfunc G() int { return 1 }\n",
		"internal/guarded/guard_test.go": test("guarded", "\t\"io/fs\"\n\t\"os\"\n\t\"path/filepath\"\n\t\"strings\"\n)\n"+
			"\n// TestGuard walks every Go file under internal/: none outside the guarded package imports it.\n"+
			"func TestGuard(t *testing.T) {\n\ttrip.Wire(t)\n"+
			"\terr := filepath.WalkDir(\"..\", func(path string, d fs.DirEntry, err error) error {\n"+
			"\t\tif err != nil || d.IsDir() || !strings.HasSuffix(path, \".go\") || strings.HasPrefix(filepath.ToSlash(path), \"../guarded/\") {\n\t\t\treturn err\n\t\t}\n"+
			"\t\tb, err := os.ReadFile(path)\n\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n"+
			"\t\tif strings.Contains(string(b), `\""+module+"/internal/guarded\"`) {\n\t\t\tt.Errorf(\"%s imports the guarded package\", path)\n\t\t}\n\t\treturn nil\n\t})\n"+
			"\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n"),
		"internal/a/a.go":      aGo,
		"internal/a/a_test.go": test("a", ")\n\nfunc TestA(t *testing.T) {\n\ttrip.Wire(t)\n\tt.Logf(\"A() = %d\", A())\n}\n"),
		"internal/b/b.go":      "package b\n\nimport \"" + module + "/internal/a\"\n\nfunc B() int { return a.A() }\n",
		"internal/b/b_test.go": test("b", ")\n\nfunc TestB(t *testing.T) {\n\ttrip.Wire(t)\n\tif B() != 1 {\n\t\tt.Errorf(\"B() = %d, want 1\", B())\n\t}\n}\n"),
		"internal/c/c.go":      "package c\n",
		"internal/c/c_test.go": test("c", ")\n\nfunc TestC(t *testing.T) { trip.Wire(t) }\n"),
		"days/days.go":         "package days\n",
		"days/days_test.go": test("days", "\t\"path/filepath\"\n)\n\nfunc TestDays(t *testing.T) {\n\ttrip.Wire(t)\n"+
			"\tdays, err := filepath.Glob(\"testdata/*.day\")\n\tif err != nil || len(days) != 2 {\n\t\tt.Errorf(\"found %d days (%v), want 2\", len(days), err)\n\t}\n}\n"),
		"days/testdata/one.day": "one\n",
		"days/testdata/two.day": "two\n",
	})
	all := []string{"days.TestDays", "internal/a.TestA", "internal/b.TestB", "internal/c.TestC", "internal/guarded.TestGuard"}
	p := platform()

	// checksRun runs a check and returns the tests (or checks) its marker
	// lines name as failing, sorted.
	checksRun := func(args ...string) ([]string, string, int) {
		t.Helper()
		out, code := checks(t, bin, dir, nil, args...)
		var failed []string
		for _, f := range FailuresInLog(out) {
			failed = append(failed, strings.TrimPrefix(f, p+" "))
		}
		slices.Sort(failed)
		return failed, out, code
	}
	noLint(t, dir)
	round := []string{"round", "-build-target", "10m", "-suite-target", "10m", "-test-target", "1m", "-test-timeout", "10m", "-check-timeout", "5m"}
	// warm runs the round with no sentinel, so every test passes and its
	// result is cached, then sets the sentinel.
	warm := func(step string) {
		t.Helper()
		trip(false)
		if failed, out, code := checksRun(round...); code != 0 || failed != nil {
			t.Fatalf("%s: warming round: exit %d, failed %v\n%s", step, code, failed, out)
		}
		trip(true)
	}
	// expect runs the round with the sentinel set and wants exactly want to
	// re-run, with each of the outputs showing a real failure.
	expect := func(step string, want []string, outputs ...string) {
		t.Helper()
		failed, out, code := checksRun(round...)
		if !slices.Equal(failed, want) {
			t.Errorf("%s: re-ran %v, want exactly %v\n%s", step, failed, want, out)
		}
		if want != nil && (code != 1 || !strings.Contains(out, "Build checks: "+strconv.Itoa(len(want))+" failing on "+p)) {
			t.Errorf("%s: exit %d without its failing line\n%s", step, code, out)
		}
		for _, o := range outputs {
			if !strings.Contains(out, o) {
				t.Errorf("%s: output lacks %q\n%s", step, o, out)
			}
		}
	}

	warm("first round")
	expect("no change: every result reused", nil)

	// A new package imports the guarded package: only the guard re-runs.
	write(map[string]string{"internal/intruder/intruder.go": "package intruder\n\nimport \"" + module + "/internal/guarded\"\n\nvar X = guarded.G()\n"})
	expect("new package importing the guarded one", []string{"internal/guarded.TestGuard"}, "intruder.go imports the guarded package")
	remove("internal/intruder")
	warm("after the new package")

	// A file a test looks up by pattern is deleted: only that test re-runs.
	remove("days/testdata/two.day")
	expect("deleted file looked up by pattern", []string{"days.TestDays"}, "found 1 days")
	write(map[string]string{"days/testdata/two.day": "two\n"})
	warm("after the deleted file")

	// An edit to a's Go file re-runs a's tests, b's (b imports a), and the
	// guard, which reads every Go file; c and days are reused.
	write(map[string]string{"internal/a/a.go": strings.Replace(aGo, "1", "2", 1)})
	expect("edit to a Go file in another package", []string{"internal/a.TestA", "internal/b.TestB", "internal/guarded.TestGuard"}, "B() = 2, want 1")
	write(map[string]string{"internal/a/a.go": aGo})
	warm("after the edit")
	expect("warm again: every result reused", nil)

	// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: the full run reuses none of the
	// cached results: every test re-runs.
	failed, out, code := checksRun("full", "-test-timeout", "10m", "-check-timeout", "5m")
	if code != 1 || !slices.Equal(failed, all) {
		t.Errorf("full run on a warm cache: exit %d, re-ran %v, want every test %v\n%s", code, failed, all, out)
	}
}

// noLint gives a fixture module, for the tests of the checks' other steps, the
// pinned linter where the gate looks for it (the gate runs nothing else), a
// configuration that enables only ineffassign, which none of those fixtures
// trips, an empty exceptions list, and a git repository whose origin/main
// holds neither, so the lint step passes and the other steps are what is
// tested. It skips when the linter is not installed.
func noLint(t *testing.T, dir string) {
	t.Helper()
	linter := pinnedLinter(t)
	config := `{"version": "2", "run": {"tests": true}, "linters": {"default": "none", "enable": ["ineffassign"], "exclusions": {"generated": "disable"}},` +
		` "issues": {"uniq-by-line": false, "max-issues-per-linter": 0, "max-same-issues": 0}}` + "\n"
	fixture(t, dir, map[string]string{lintConfig: config, exceptionsFile: "[]\n", ".gitignore": "/.tools/\n"})
	installLinter(t, dir, func(bin string) error { return os.Symlink(linter, bin) })
	withOrigin(t, dir)
}

// installLinter puts a linter where the gate looks for it in dir.
func installLinter(t *testing.T, dir string, put func(bin string) error) {
	t.Helper()
	bin := filepath.Join(dir, filepath.FromSlash(lintBin))
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := put(bin); err != nil {
		t.Fatal(err)
	}
}

// withOrigin makes dir a git repository whose main commits paths (none:
// nothing) and is pushed to a bare origin beside it, so the gate's
// origin/main is a real remote branch, never the change itself.
func withOrigin(t *testing.T, dir string, paths ...string) {
	t.Helper()
	origin := filepath.Join(t.TempDir(), "origin.git")
	gitIn(t, dir, "init", "-q", "--bare", origin)
	gitIn(t, dir, "init", "-q", "-b", "main")
	gitIn(t, dir, "remote", "add", "origin", origin)
	if len(paths) > 0 {
		gitIn(t, dir, append([]string{"add"}, paths...)...)
	}
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "main")
	gitIn(t, dir, "push", "-q", "origin", "main")
}

// gitIn runs git in dir as a throwaway identity.
func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=checks", "-c", "user.email=checks@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// noSummaryLeak points the test's own GITHUB_STEP_SUMMARY at a file and fails
// the test if a fixture run wrote to it: on CI that file is the real run
// summary, where fixture failures read as real ones.
// PER-MAINTAINER-001.C5
func noSummaryLeak(t *testing.T) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "parent-summary.md")
	t.Setenv("GITHUB_STEP_SUMMARY", p)
	t.Cleanup(func() {
		if b, err := os.ReadFile(p); err == nil && len(b) > 0 {
			t.Errorf("a fixture run wrote the parent's run summary:\n%s", b)
		}
	})
}

// syncBuffer is an output buffer a test reads while the program writes it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// fixtureModule writes a one-package throwaway module.
func fixtureModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	fixture(t, dir, map[string]string{
		"go.mod":      "module example.com/fx\n\ngo 1.26\n",
		"a/a.go":      "package a\n\nfunc A() int { return 1 }\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n",
	})
	return dir
}

// PER-MAINTAINER-001.C5, DEC-BUILD-TIME-REPORTED-NOT-JUDGED: end to end, a
// module-path read that hangs past the hard time limit for the non-test
// checks fails the round and the full run through the same failure path as
// any check: named with the platform in the log and the run summary, and the
// run ends with a failing exit.
// Slow: it builds and runs go in a throwaway module.
func TestChecksNameAHungModuleRead(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs go in a throwaway module")
	}
	noSummaryLeak(t)
	bin := buildChecks(t)
	dir := fixtureModule(t)
	p := platform()
	summary := filepath.Join(t.TempDir(), "summary.md")
	for _, args := range [][]string{
		{"round", "-build-target", "60s", "-suite-target", "30s", "-test-target", "1s", "-test-timeout", "3m", "-check-timeout", "2s"},
		{"full", "-test-timeout", "3m", "-check-timeout", "2s"},
	} {
		out, code := checks(t, bin, dir, append(fakeGo(t, "list", 600), "GITHUB_STEP_SUMMARY="+summary), args...)
		stopped := "(go list -m stopped at the hard time limit 2s)"
		if code != 1 || !slices.Contains(FailuresInLog(out), p+" "+stopped) {
			t.Errorf("hung module read in %s: exit %d, the daily verdict reads %v\n%s", args[0], code, FailuresInLog(out), out)
		}
	}
	b, err := os.ReadFile(summary)
	if err != nil || !strings.Contains(string(b), "`"+p+"` `(go list -m stopped at the hard time limit 2s)`") {
		t.Errorf("run summary: %v\n%s", err, b)
	}
}

// slowCompileHungTests is a go whose compile-only pass of the test binaries
// takes three seconds and whose test run hangs, so a signal sent once the
// test run has started is sent well after the compile pass began.
func slowCompileHungTests(t *testing.T) []string {
	t.Helper()
	real, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go not installed")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = test ]; then case \" $* \" in *\" -exec \"*) sleep 3 ;; *) sleep 600 ;; esac; fi\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return []string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")}
}

// PER-MAINTAINER-001.C5: end to end, an interrupt (and a termination) during a
// non-test check or during the tests stops the command and its children,
// starts no further check or test, names what it stopped as a failure and ends
// the process with a failing exit; the signal is not swallowed.
// Slow: it builds and runs go in a throwaway module.
func TestChecksStopOnInterrupt(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs go in a throwaway module")
	}
	bin := buildChecks(t)
	for _, c := range []struct {
		name, sub, running, stopped string
		sig                         os.Signal
		testsRun                    bool
		env                         func(*testing.T) []string
	}{
		{"during vet", "vet", "== go vet", "(go vet ./... interrupted)", syscall.SIGINT, false, nil},
		// The test run is told from the compile pass of the test binaries by
		// its -json: the pass before it prints a line with the same start.
		{"during the tests", "test", "== go test -json", "(go test interrupted)", syscall.SIGTERM, true, nil},
		// Near miss: a compile pass that takes seconds is no reason to read
		// the signal as sent during it.
		{"during the tests after a slow compile pass", "test", "== go test -json", "(go test interrupted)", syscall.SIGTERM, true, slowCompileHungTests},
		// Boundary: sent during the compile pass itself, the stop is named so.
		{"during the compile pass", "test", "== go test -exec", "(go test -exec true ./... interrupted)", syscall.SIGTERM, false, func(t *testing.T) []string { return fakeGoTestBuild(t, 600) }},
	} {
		for _, task := range [][]string{
			{"round", "-build-target", "60s", "-suite-target", "30s", "-test-target", "1s", "-test-timeout", "3m", "-check-timeout", "5m"},
			{"full", "-test-timeout", "3m", "-check-timeout", "5m"},
		} {
			dir := fixtureModule(t)
			cmd := exec.Command(bin, task...)
			cmd.Dir = dir
			fake := fakeGo(t, c.sub, 600)
			if c.env != nil {
				fake = c.env(t)
			}
			cmd.Env = append(append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GITHUB_STEP_SUMMARY="), fake...)
			var out syncBuffer
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			for i := 0; i < 600 && !strings.Contains(out.String(), c.running); i++ {
				time.Sleep(100 * time.Millisecond)
			}
			time.Sleep(300 * time.Millisecond)
			if err := cmd.Process.Signal(c.sig); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				var ee *exec.ExitError
				if !errors.As(err, &ee) || ee.ExitCode() != 1 {
					t.Errorf("%s %s: ended with %v, want exit 1\n%s", task[0], c.name, err, out.String())
				}
			case <-time.After(time.Minute):
				_ = cmd.Process.Kill()
				t.Fatalf("%s %s: still running a minute after the signal\n%s", task[0], c.name, out.String())
			}
			got := out.String()
			if !slices.Contains(FailuresInLog(got), platform()+" "+c.stopped) {
				t.Errorf("%s %s: the interrupt was not named %q\n%s", task[0], c.name, c.stopped, got)
			}
			if ran := strings.Contains(got, "== go test -json"); ran != c.testsRun {
				t.Errorf("%s %s: tests started = %v, want %v\n%s", task[0], c.name, ran, c.testsRun, got)
			}
			if c.sub == "vet" && strings.Contains(got, "== go test") {
				t.Errorf("%s %s: a test pass started after the interrupt\n%s", task[0], c.name, got)
			}
			if c.sub == "vet" && strings.Contains(got, "== CGO_ENABLED") {
				t.Errorf("%s %s: the build started after the interrupt\n%s", task[0], c.name, got)
			}
		}
	}
}

// slowGit writes a git wrapper first on the path that sleeps for secs seconds
// before the named subcommand and then runs the real git, and returns the
// environment that puts it there.
func slowGit(t *testing.T, sub string, secs int) []string {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = " + sub + " ]; then sleep " + strconv.Itoa(secs) + "; fi\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return []string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")}
}

// PER-MAINTAINER-001.C5, DEC-BUILD-TIME-REPORTED-NOT-JUDGED: end to end, the
// lint run's fetch of origin/main that hangs past the hard time limit for the
// non-test checks is stopped and fails the round and the full run, named
// through the log marker and the run summary, with exit 1; a fetch that
// returns under the limit is not stopped. The fetch is the lint run's first
// command, so the linter is not needed.
// Slow: it builds and runs the checks in a throwaway module.
func TestChecksNameAHungFetchOfMain(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs the checks in a throwaway module")
	}
	noSummaryLeak(t)
	bin := buildChecks(t)
	p := platform()
	// A module in a git repository whose origin/main is not fetched yet.
	module := func() string {
		dir := fixtureModule(t)
		fixture(t, dir, map[string]string{exceptionsFile: "[]\n"})
		withOrigin(t, dir)
		gitIn(t, dir, "update-ref", "-d", "refs/remotes/origin/main")
		return dir
	}
	round := func(limit string) []string {
		return []string{"round", "-build-target", "60s", "-suite-target", "30s", "-test-target", "1s", "-test-timeout", "3m", "-check-timeout", limit}
	}
	summary := filepath.Join(t.TempDir(), "summary.md")
	for _, args := range [][]string{round("3s"), {"full", "-test-timeout", "3m", "-check-timeout", "3s"}} {
		out, code := checks(t, bin, module(), append(slowGit(t, "fetch", 600), "GITHUB_STEP_SUMMARY="+summary), args...)
		var named []string
		for _, f := range FailuresInLog(out) {
			if strings.HasPrefix(f, p+" (lint: ") && strings.Contains(f, "git fetch") && strings.HasSuffix(f, "stopped at the hard time limit 3s)") {
				named = append(named, f)
			}
		}
		if code != 1 || len(named) != 1 || !strings.Contains(out, marker+named[0]) {
			t.Errorf("hung fetch in %s: exit %d, named %v\n%s", args[0], code, named, out)
		}
	}
	b, err := os.ReadFile(summary)
	if err != nil || !strings.Contains(string(b), "git fetch") || !strings.Contains(string(b), "stopped at the hard time limit 3s)`") {
		t.Errorf("run summary: %v\n%s", err, b)
	}

	// Near-miss: a fetch that takes about a second under a 30-second limit is
	// not stopped.
	out, code := checks(t, bin, module(), slowGit(t, "fetch", 1), round("30s")...)
	if !strings.Contains(out, "== git fetch origin main") || strings.Contains(out, "stopped at the hard time limit") {
		t.Errorf("a fetch under its limit: exit %d\n%s", code, out)
	}
}
