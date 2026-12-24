package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// splitModule is a throwaway module holding the split package, whose tests
// have the bodies given, and one other package.
func splitModule(t *testing.T, walk, accounting, other, beside string) string {
	t.Helper()
	dir := t.TempDir()
	src := "package main\n\nimport (\n\t\"os\"\n\t\"testing\"\n\t\"time\"\n)\n\nvar _, _ = os.Getpid, time.Sleep\n\n"
	for _, s := range []struct{ name, body string }{
		{splitTests[0].tests[0], walk}, {splitTests[1].tests[0], accounting}, {"TestAddedLater", other},
	} {
		src += "func " + s.name + "(t *testing.T) {\n" + s.body + "\n}\n\n"
	}
	fixture(t, dir, map[string]string{
		"go.mod":                       "module example.com/fx\n\ngo 1.26\n",
		splitPackage + "/main.go":      "package main\n\nfunc main() {}\n",
		splitPackage + "/main_test.go": src,
		"a/a.go":                       "package a\n",
		"a/a_test.go":                  "package a\n\nimport (\n\t\"os\"\n\t\"testing\"\n\t\"time\"\n)\n\nvar _, _ = os.Getpid, time.Sleep\n\nfunc TestA(t *testing.T) {\n" + beside + "\n}\n",
	})
	noLint(t, dir)
	return dir
}

// PER-MAINTAINER-001.C5, DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: end to end over a
// sample module holding the split package, a part with a failing subtest and a
// part cut off do not stop or hide the others: every failure is named with its
// part in the log and as the daily result reads it, each part's time names it,
// and a package failing outside any test is kept for every part.
// Slow: it builds and runs go in a throwaway module.
func TestTheFullRunReportsEachPartApart(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs go in a throwaway module")
	}
	noSummaryLeak(t)
	bin := buildChecks(t)
	p := platform()
	full := []string{"full", "-test-timeout", "5s", "-check-timeout", "5m"}
	dir := splitModule(t,
		"\tt.Run(\"clause\", func(t *testing.T) { t.Fatal(\"walk broke\") })",
		"\tt.Run(\"day\", func(t *testing.T) { time.Sleep(time.Hour) })",
		"\tt.Fatal(\"added test ran\")",
		"\tt.Fatal(\"other package ran\")")
	out, code := checks(t, bin, dir, nil, full...)
	walk, accounting := splitPackage+"["+splitTests[0].part+"]", splitPackage+"["+splitTests[1].part+"]"
	rest := splitPackage + "[" + restPart + "]"
	// The fixture holds none of these parts' tests, so they run none of them.
	long := splitPackage + "[" + splitTests[2].part + "]"
	previews := splitPackage + "[" + splitTests[3].part + "]"
	want := []string{
		"a.TestA",
		walk + "." + splitTests[0].tests[0] + "/clause",
		walk + "." + splitTests[0].tests[0],
		accounting + "." + splitTests[1].tests[0] + " (cut off at the time limit while running " + splitTests[1].tests[0] + "/day)",
		rest + ".TestAddedLater",
	}
	for i := range want {
		want[i] = p + " " + want[i]
	}
	got := FailuresInLog(out)
	slices.Sort(got)
	slices.Sort(want)
	if code != 1 || !slices.Equal(got, want) {
		t.Fatalf("exit %d, failures %q, want %q\n%s", code, got, want, out)
	}
	for _, pkg := range []string{"a", walk, accounting, long, previews, rest} {
		if !strings.Contains(out, "time: package "+pkg+" took ") {
			t.Errorf("no time for %s\n%s", pkg, out)
		}
	}

	// Each share runs its own runs and no other, and an unknown one is refused.
	for share, want := range map[string][]string{sharePackages: want[:1], shareProgram: want[1:]} {
		out, code = checks(t, bin, dir, nil, append(slices.Clone(full), "-share", share)...)
		got = FailuresInLog(out)
		slices.Sort(got)
		if code != 1 || !slices.Equal(got, want) {
			t.Fatalf("share %s: exit %d, failures %q, want %q\n%s", share, code, got, want, out)
		}
	}
	if out, code = checks(t, bin, dir, nil, append(slices.Clone(full), "-share", "programme")...); code != 2 {
		t.Fatalf("an unknown share: exit %d\n%s", code, out)
	}

	dir = splitModule(t, "", "", "", "")
	fixture(t, dir, map[string]string{splitPackage + "/exit_test.go": "package main\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tm.Run()\n\tos.Exit(1)\n}\n"})
	out, code = checks(t, bin, dir, nil, full...)
	want = nil
	for _, pkg := range []string{walk, accounting, long, previews, rest} {
		want = append(want, p+" "+pkg+" (package failed)")
	}
	got = FailuresInLog(out)
	slices.Sort(got)
	slices.Sort(want)
	if code != 1 || !slices.Equal(got, want) {
		t.Fatalf("package failures: exit %d, %q, want %q\n%s", code, got, want, out)
	}
}

// PER-MAINTAINER-001.C5: end to end, an interrupt stops every run the full run
// has side by side, names the tests as interrupted and fails.
// Slow: it builds and runs go in a throwaway module.
func TestAnInterruptStopsEveryRunSideBySide(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs go in a throwaway module")
	}
	noSummaryLeak(t)
	bin := buildChecks(t)
	pids := t.TempDir()
	body := func(name string) string {
		return "\tif err := os.WriteFile(os.Getenv(\"PIDS\")+\"/" + name + "\", []byte(fmt.Sprint(os.Getpid())), 0o644); err != nil {\n\t\tt.Fatal(err)\n\t}\n\ttime.Sleep(time.Hour)"
	}
	dir := splitModule(t, body("walk"), body("accounting"), body("rest"), body("a"))
	for _, f := range []string{splitPackage + "/main_test.go", "a/a_test.go"} {
		src, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		fixture(t, dir, map[string]string{f: strings.Replace(string(src), "import (\n", "import (\n\t\"fmt\"\n", 1)})
	}
	cmd := exec.Command(bin, "full", "-test-timeout", "3m", "-check-timeout", "5m")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GITHUB_STEP_SUMMARY=", "PIDS="+pids)
	var out syncBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	read := func() (running []int) {
		for _, n := range []string{"walk", "accounting", "rest", "a"} {
			if b, err := os.ReadFile(filepath.Join(pids, n)); err == nil {
				if pid, err := strconv.Atoi(string(b)); err == nil {
					running = append(running, pid)
				}
			}
		}
		return running
	}
	for i := 0; i < 1200 && len(read()) < 4; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	running := read()
	if len(running) != 4 {
		t.Fatalf("%d of the 4 tests ran at once\n%s", len(running), out.String())
	}
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 1 {
			t.Errorf("ended with %v, want exit 1\n%s", err, out.String())
		}
	case <-time.After(time.Minute):
		t.Fatalf("still running a minute after the signal\n%s", out.String())
	}
	if !slices.Contains(FailuresInLog(out.String()), platform()+" (go test interrupted)") {
		t.Errorf("the interrupt was not named\n%s", out.String())
	}
	for _, pid := range running {
		for i := 0; i < 50 && syscall.Kill(pid, 0) == nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if syscall.Kill(pid, 0) == nil {
			t.Errorf("test process %d still runs after the interrupt", pid)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}
