package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

// ownProcessEnv names the one test a test process of its own is to run.
const ownProcessEnv = "SOLCHARGE_TEST_OWN_PROCESS"

// cutOffMargin is how long before this binary's hard time limit a test's own
// process is stopped, so that what it says it was running can be passed on.
const cutOffMargin = 10 * time.Second

// inOwnProcess, called first by a slow test, runs that test in a process of its
// own beside the package's other slow tests, and reports whether it did: the
// caller then returns. The in-process rigs swap the program's package
// variables, so two of them cannot run in one process. The full run still runs
// every test (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY); under -short and inside
// that process the test runs here as it is.
func inOwnProcess(t *testing.T) bool {
	t.Helper()
	if testing.Short() || os.Getenv(ownProcessEnv) == t.Name() {
		return false
	}
	t.Parallel()
	var limit time.Duration // none
	if d, ok := t.Deadline(); ok {
		left := time.Until(d)
		limit = left - min(left/2, cutOffMargin)
	}
	out, err := runOwnProcess(flag.CommandLine, t.Name(), limit)
	switch ownVerdict(t.Name(), out, err) {
	case "PASS":
		t.Log(out) // what the test logged, shown under -v
	case "SKIP":
		t.Skip(out)
	default:
		if report := passedOnCutOff(out); report != "" {
			// The runner's own words, unindented, so the run's report names
			// what was running; this binary's limit then ends the wait.
			fmt.Print(report)
			select {}
		}
		t.Fatalf("in a process of its own: %v\n%s", err, out)
	}
	return true
}

// notForwarded are the flags a test's own process does not take from this one:
// those it is run with instead, and those naming a file this process writes,
// which the two would overwrite.
var notForwarded = []string{
	"test.run", "test.v", "test.count", "test.timeout",
	"test.testlogfile", "test.coverprofile", "test.gocoverdir", "test.cpuprofile",
	"test.memprofile", "test.blockprofile", "test.mutexprofile", "test.trace",
}

// forwardedArgs is every other flag this test binary was given, as arguments.
func forwardedArgs(set *flag.FlagSet) []string {
	var args []string
	set.Visit(func(f *flag.Flag) {
		if !slices.Contains(notForwarded, f.Name) {
			args = append(args, "-"+f.Name+"="+f.Value.String())
		}
	})
	return args
}

// runOwnProcess runs the one named test in a new process of this test binary,
// with the flags set holds.
func runOwnProcess(set *flag.FlagSet, name string, limit time.Duration) (string, error) {
	args := append(forwardedArgs(set), "-test.run=^"+name+"$", "-test.v", "-test.count=1", "-test.timeout="+limit.String())
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), ownProcessEnv+"="+name)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// ownVerdict is PASS or SKIP where the process ran the named test to that
// result and ended well, and FAIL otherwise, a process that ran no such test
// included.
func ownVerdict(name, out string, err error) string {
	for _, v := range []string{"PASS", "SKIP"} {
		if err == nil && strings.Contains("\n"+out, "\n--- "+v+": "+name+" (") {
			return v
		}
	}
	return "FAIL"
}

// passedOnCutOff is the runner's timeout panic and list of running tests from
// the process's output, empty when it was not cut off. The panic's line alone
// is not one: the runner follows it with that list, or with a blank line and
// the goroutines. The line passed on says whose limit ran out.
func passedOnCutOff(out string) string {
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		if !strings.HasPrefix(l, "panic: test timed out after ") {
			continue
		}
		n := i + 1
		for n < len(lines) && (lines[n] == "\trunning tests:" || strings.HasPrefix(lines[n], "\t\t")) {
			n++
		}
		if n == i+1 && (n+1 >= len(lines) || lines[n] != "" || !strings.HasPrefix(lines[n+1], "goroutine ")) {
			continue
		}
		head := l + " (the time left to this test's own process, not the configured limit)"
		return "\n" + strings.Join(append([]string{head}, lines[i+1:n]...), "\n") + "\n\n"
	}
	return ""
}

// ownProbeEnv tells TestOwnProcessProbe how to end.
const ownProbeEnv = "SOLCHARGE_TEST_OWN_PROBE"

// TestOwnProcessProbe is run only in a process of its own, by
// TestATestsOwnProcessIsReportedAsItEnded.
func TestOwnProcessProbe(t *testing.T) {
	switch os.Getenv(ownProbeEnv) {
	case "pass":
	case "fail":
		t.Fatal("probe failed")
	case "skip":
		t.Skip("probe skipped")
	case "quoted":
		fmt.Println("panic: test timed out after 1s")
		t.Fatal("probe failed")
	case "hang":
		t.Run("sub", func(*testing.T) { time.Sleep(time.Hour) })
	default:
		t.Skip("a probe of another test's")
	}
}

// TestOwnProcessEndToEndProbe goes through inOwnProcess itself, and is run only
// by the check tool's test of what go test reports of it.
func TestOwnProcessEndToEndProbe(t *testing.T) {
	probe := os.Getenv(ownProbeEnv)
	if probe != "own-hang" && probe != "own-flags" {
		t.Skip("run only by the check tool's test")
	}
	if inOwnProcess(t) {
		return
	}
	if probe == "own-hang" {
		t.Run("sub", func(*testing.T) { time.Sleep(time.Hour) })
		return
	}
	t.Logf("in its own process: %t, update-synthetic-day=%t", os.Getenv(ownProcessEnv) == t.Name(), *updateSyntheticDay)
}

// PER-MAINTAINER-001.C5: a test's own process takes every flag this binary was
// given, but those it is run with instead and those naming a file this process
// writes.
func TestATestsOwnProcessTakesTheFlagsGiven(t *testing.T) {
	set := flag.NewFlagSet("", flag.ContinueOnError)
	for _, name := range append([]string{"update-synthetic-day", "test.failfast", "test.unset"}, notForwarded...) {
		set.String(name, "", "")
		if name != "test.unset" {
			if err := set.Set(name, "v"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got, want := forwardedArgs(set), []string{"-test.failfast=v", "-update-synthetic-day=v"}; !slices.Equal(got, want) {
		t.Errorf("forwarded %q, want %q", got, want)
	}
}

// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY, PER-MAINTAINER-001.C5: a test run in a
// process of its own is reported as it ended: only a test that ran and passed
// passes, a failure, a hang and a process that ran no such test fail, and a
// hang passes on the runner's message and list of what was running.
func TestATestsOwnProcessIsReportedAsItEnded(t *testing.T) {
	for _, c := range []struct{ probe, name, want string }{
		{"pass", "TestOwnProcessProbe", "PASS"},
		{"fail", "TestOwnProcessProbe", "FAIL"},
		{"skip", "TestOwnProcessProbe", "SKIP"},
		{"quoted", "TestOwnProcessProbe", "FAIL"},
		{"pass", "TestNoSuchProbe", "FAIL"},
		{"hang", "TestOwnProcessProbe", "FAIL"},
	} {
		t.Setenv(ownProbeEnv, c.probe)
		limit := time.Minute
		if c.probe == "hang" {
			limit = time.Second
		}
		out, err := runOwnProcess(flag.NewFlagSet("", flag.ContinueOnError), c.name, limit)
		if got := ownVerdict(c.name, out, err); got != c.want {
			t.Errorf("%s %s: %s, want %s\n%s", c.probe, c.name, got, c.want, out)
		}
		report := passedOnCutOff(out)
		if c.probe != "hang" {
			if report != "" {
				t.Errorf("%s: a cut-off was reported: %q", c.probe, report)
			}
			continue
		}
		for _, want := range []string{"\npanic: test timed out after 1s (the time left to this test's own process, not the configured limit)\n\trunning tests:\n", "\t\tTestOwnProcessProbe/sub ("} {
			if !strings.Contains(report, want) {
				t.Errorf("the hang passed on %q, want it to hold %q", report, want)
			}
		}
		if strings.Contains(report, "goroutine") {
			t.Errorf("the hang passed on more than the message and list: %q", report)
		}
	}
}
