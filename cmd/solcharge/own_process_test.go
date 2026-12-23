package main

import (
	"fmt"
	"os"
	"os/exec"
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
	out, err := runOwnProcess(t.Name(), limit)
	switch ownVerdict(t.Name(), out, err) {
	case "PASS":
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

// runOwnProcess runs the one named test in a new process of this test binary.
func runOwnProcess(name string, limit time.Duration) (string, error) {
	cmd := exec.Command(os.Args[0], "-test.run=^"+name+"$", "-test.v", "-test.count=1", "-test.timeout="+limit.String())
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
// the process's output, empty when it was not cut off.
func passedOnCutOff(out string) string {
	i := strings.Index("\n"+out, "\npanic: test timed out after ")
	if i < 0 {
		return ""
	}
	lines := strings.Split(out[i:], "\n")
	n := 1
	for n < len(lines) && (lines[n] == "\trunning tests:" || strings.HasPrefix(lines[n], "\t\t")) {
		n++
	}
	return "\n" + strings.Join(lines[:n], "\n") + "\n\n"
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
	case "hang":
		t.Run("sub", func(*testing.T) { time.Sleep(time.Hour) })
	default:
		t.Skip("a probe of another test's")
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
		{"pass", "TestNoSuchProbe", "FAIL"},
		{"hang", "TestOwnProcessProbe", "FAIL"},
	} {
		t.Setenv(ownProbeEnv, c.probe)
		limit := time.Minute
		if c.probe == "hang" {
			limit = time.Second
		}
		out, err := runOwnProcess(c.name, limit)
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
		for _, want := range []string{"\npanic: test timed out after 1s\n\trunning tests:\n", "\t\tTestOwnProcessProbe/sub ("} {
			if !strings.Contains(report, want) {
				t.Errorf("the hang passed on %q, want it to hold %q", report, want)
			}
		}
		if strings.Contains(report, "goroutine") {
			t.Errorf("the hang passed on more than the message and list: %q", report)
		}
	}
}
