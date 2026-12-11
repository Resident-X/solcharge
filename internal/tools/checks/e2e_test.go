package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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

// gitIsolated keeps the host's git configuration out of every git the test
// runs, its own and the tool's, so a maintainer's settings (diff.renames=false,
// core.quotePath=false) cannot mask a regression.
// SOL-CORE-FOUNDATION.C1: the change detection is proven against git's defaults.
var gitIsolated = []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), gitIsolated...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// checks runs the built tool in dir and returns its output and exit code.
func checks(t *testing.T, bin, dir string, env []string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = append(append(append(os.Environ(), "GOWORK=off", "GOFLAGS="), gitIsolated...), env...)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return string(out), code
}

// SOL-CORE-FOUNDATION.C1, .C2: end to end in a throwaway module, round runs
// only the fast tests of the packages a branch affects, compiles every test
// (slow and unaffected ones included) without running slow ones, fails a fast
// test over the per-test budget naming it, fails checks over the build
// budget, selects both packages of a rename, selects the package of a
// test-data file whose name git would quote or a space would cut, committed
// or untracked, and selects everything on a module-file change; full runs the slow tests too
// and names each failure with its platform in the log and the run summary.
// Slow: it builds and runs go and git many times.
// PER-MAINTAINER-001.C5
func TestChecksEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs go and git in a throwaway module")
	}
	for _, tool := range []string{"git", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	bin := filepath.Join(t.TempDir(), "checks")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("building the tool: %v\n%s", err, out)
	}
	dir := t.TempDir()
	fixture(t, dir, map[string]string{
		"go.mod":             "module example.com/fx\n\ngo 1.26\n",
		"a/a.go":             "package a\n\nfunc A() int { return 1 }\n",
		"a/testdata/day.txt": "a recorded day\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n\n" +
			"func TestSlowA(t *testing.T) {\n\tif testing.Short() {\n\t\tt.Skip(\"slow\")\n\t}\n\tt.Fatal(\"slow test ran\")\n}\n",
		"b/b.go":      "package b\n\nimport \"example.com/fx/a\"\n\nfunc B() int { return a.A() }\n",
		"b/b_test.go": "package b\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) {}\n",
		"c/c.go":      "package c\n",
		"c/c_test.go": "package c\n\nimport \"testing\"\n\nfunc TestC(t *testing.T) { t.Fatal(\"unaffected package ran\") }\n",
	})
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "base")
	git(t, dir, "checkout", "-q", "-b", "change")

	round := []string{"round", "-base", "main", "-build-budget", "60s", "-test-budget", "1s"}

	// SOL-CORE-FOUNDATION.C1: a committed rename of a test-data file out of a
	// into b changes both packages: a, which lost the file, is selected
	// along with b, not only the destination's package.
	fixture(t, dir, map[string]string{"b/testdata/day.txt": "a recorded day\n"})
	if err := os.Remove(filepath.Join(dir, "a/testdata/day.txt")); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "move a's test data to b")
	out, code := checks(t, bin, dir, nil, round...)
	if code != 0 || !strings.Contains(out, "affected packages (2 of 3): example.com/fx/a example.com/fx/b\n") {
		t.Fatalf("rename out of a: exit %d\n%s", code, out)
	}
	git(t, dir, "branch", "-f", "main", "HEAD") // the rename is no longer part of the change

	// SOL-CORE-FOUNDATION.C1: a test-data file whose name has non-ASCII bytes
	// and a space (git quotes the one by default, a space splits the other)
	// selects its package, untracked and then committed.
	fixture(t, dir, map[string]string{"a/testdata/café day.json": "{}\n"})
	out, code = checks(t, bin, dir, nil, round...)
	if code != 0 || !strings.Contains(out, "affected packages (2 of 3): example.com/fx/a example.com/fx/b\n") {
		t.Fatalf("untracked café day.json in a: exit %d\n%s", code, out)
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "a recorded day with a quoted name")
	out, code = checks(t, bin, dir, nil, round...)
	if code != 0 || !strings.Contains(out, "affected packages (2 of 3): example.com/fx/a example.com/fx/b\n") {
		t.Fatalf("committed café day.json in a: exit %d\n%s", code, out)
	}
	git(t, dir, "branch", "-f", "main", "HEAD") // the new file is no longer part of the change

	// A change to a: a and b are tested, c is not, a's slow test is skipped.
	fixture(t, dir, map[string]string{"a/a.go": "package a\n\nfunc A() int { return 2 }\n"})
	out, code = checks(t, bin, dir, nil, round...)
	if code != 0 || !strings.Contains(out, "affected packages (2 of 3): example.com/fx/a example.com/fx/b\n") {
		t.Fatalf("change to a: exit %d\n%s", code, out)
	}

	// A compile error in a slow test of an unaffected package fails the
	// checks: every build compiles every test.
	fixture(t, dir, map[string]string{"c/slow_test.go": "package c\n\nimport \"testing\"\n\nfunc TestSlowC(t *testing.T) {\n\tif testing.Short() {\n\t\tt.Skip()\n\t}\n\tundefined()\n}\n"})
	git(t, dir, "add", "c/slow_test.go")
	git(t, dir, "commit", "-q", "-m", "broken slow test") // a/a.go stays an uncommitted change
	git(t, dir, "branch", "-f", "main", "HEAD")           // so c is not part of the change
	out, code = checks(t, bin, dir, nil, round...)
	if code == 0 || !strings.Contains(out, "affected packages (2 of 3)") || !strings.Contains(out, "(go vet ./... failed)") {
		t.Fatalf("broken slow test in an unaffected package: exit %d\n%s", code, out)
	}
	if err := os.Remove(filepath.Join(dir, "c/slow_test.go")); err != nil {
		t.Fatal(err)
	}

	// A fast test over the per-test budget fails, named with its time.
	fixture(t, dir, map[string]string{"b/b_test.go": "package b\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestB(t *testing.T) { time.Sleep(300 * time.Millisecond) }\n"})
	out, code = checks(t, bin, dir, nil, "round", "-base", "main", "-test-budget", "100ms")
	if code == 0 || !strings.Contains(out, "over budget: b TestB took") || !strings.Contains(out, "over the per-test budget of 100ms") {
		t.Fatalf("test over budget: exit %d\n%s", code, out)
	}

	// Checks over the build budget fail.
	out, code = checks(t, bin, dir, nil, "round", "-base", "main", "-build-budget", "1ms")
	if code == 0 || !strings.Contains(out, "over the build budget of 1ms") {
		t.Fatalf("build budget: exit %d\n%s", code, out)
	}

	// A module-file change selects every package (c's failing test runs).
	fixture(t, dir, map[string]string{"go.mod": "module example.com/fx\n\ngo 1.26.0\n"})
	out, code = checks(t, bin, dir, nil, round...)
	if code == 0 || !strings.Contains(out, "every package is affected") || !strings.Contains(out, "affected packages (3 of 3)") ||
		!strings.Contains(out, "c.TestC") {
		t.Fatalf("go.mod change: exit %d\n%s", code, out)
	}

	// The full run runs slow tests too and names each failure with its
	// platform, in the log and the run summary.
	summary := filepath.Join(t.TempDir(), "summary.md")
	out, code = checks(t, bin, dir, []string{"GITHUB_STEP_SUMMARY=" + summary}, "full")
	p := platform()
	for _, want := range []string{marker + p + " a.TestSlowA", marker + p + " c.TestC"} {
		if code == 0 || !strings.Contains(out, want) {
			t.Errorf("full run: exit %d, want %q\n%s", code, want, out)
		}
	}
	got := FailuresInLog(out)
	if len(got) != 2 {
		t.Errorf("failures read back from the log: %v", got)
	}
	b, err := os.ReadFile(summary)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "`"+p+"` `a.TestSlowA`") || !strings.Contains(string(b), "`"+p+"` `c.TestC`") {
		t.Errorf("run summary:\n%s", b)
	}
}
