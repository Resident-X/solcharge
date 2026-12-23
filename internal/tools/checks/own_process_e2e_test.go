package main

import (
	"bytes"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// PER-MAINTAINER-001.C5: what the run reports of a slow program test that runs
// in a process of its own, read as the run reads it: a hung one is named as cut
// off with the subtests that process was running, and a passing one took the
// flags given and still shows what it logged.
// Slow: it builds the program's tests and waits out a time limit.
func TestATestInItsOwnProcessIsReportedByTheRun(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: builds and runs the program's tests")
	}
	// Read so the test cache re-runs this when the runner it drives changes.
	if _, err := os.ReadFile("../../../cmd/solcharge/own_process_test.go"); err != nil {
		t.Fatal(err)
	}
	const probe = "TestOwnProcessEndToEndProbe"
	run := func(how string, args ...string) (Results, []byte) {
		t.Helper()
		cmd := exec.Command("go", append([]string{"test", "-json", "-count=1", "-run", "^" + probe + "$", "../../../cmd/solcharge"}, args...)...)
		cmd.Env = append(os.Environ(), "SOLCHARGE_TEST_OWN_PROBE="+how)
		out, _ := cmd.Output() // a failing run exits non-zero
		res, err := ParseResults(bytes.NewReader(out), "github.com/Resident-X/solcharge")
		if err != nil {
			t.Fatal(err)
		}
		return res, out
	}

	res, out := run("own-hang", "-timeout", "12s")
	want := "cmd/solcharge." + probe + " (cut off at the time limit while running " + probe + "/sub)"
	if !slices.Equal(res.Failed, []string{want}) {
		t.Fatalf("a hang in a process of its own: failed %q, want %q\n%s", res.Failed, want, out)
	}
	if o := res.Output[want]; !strings.Contains(o, "(the time left to this test's own process, not the configured limit)") {
		t.Errorf("the report gives the process's limit as the configured one:\n%s", o)
	}

	res, out = run("own-flags", "-v", "-timeout", "2m", "-update-synthetic-day")
	const logged = "in its own process: true, update-synthetic-day=true"
	if len(res.Failed) != 0 || res.Packages != 1 || !bytes.Contains(out, []byte(logged)) {
		t.Errorf("a pass in a process of its own: failed %q, want none and %q logged\n%s", res.Failed, logged, out)
	}
}
