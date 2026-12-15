package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runCleanHostScript runs the clean-host demonstration script with the given
// environment overrides and returns its combined output and whether it failed.
func runCleanHostScript(t *testing.T, env ...string) (string, bool) {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on this host")
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "release", "clean-host.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(sh, script)
	// The demonstration's own overrides are the test's to set, never the host's, and the release directory is a
	// path that does not exist so the script stops at its first check whatever the host holds.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "SC_DEMO_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "SC_DEMO_RELEASE="+filepath.Join(t.TempDir(), "no-release"))
	cmd.Env = append(cmd.Env, env...)
	out, runErr := cmd.CombinedOutput()
	return string(out), runErr != nil
}

// REQ-SELF-CONTAINED-ARTEFACT-001.C1: the clean-host demonstration refuses a
// malformed override of its timings before it checks or runs anything, so a
// shortened demonstration cannot start on a value it misreads (a unit, a leading
// zero or a fraction would otherwise be read as a different number of seconds).
func TestCleanHostScriptRefusesMalformedTimingOverrides(t *testing.T) {
	const overrideMsg = "FAILED: a timing override must be whole seconds"
	const boundMsg = "FAILED: the commissioning bound must be whole seconds"
	cases := []struct {
		name string
		env  string
		want string
	}{
		{"fail-safe in minutes", "SC_DEMO_FAIL_SAFE_AFTER=1m", overrideMsg},
		{"fail-safe without a unit", "SC_DEMO_FAIL_SAFE_AFTER=20", overrideMsg},
		{"fail-safe leading zero", "SC_DEMO_FAIL_SAFE_AFTER=020s", overrideMsg},
		{"fail-safe zero", "SC_DEMO_FAIL_SAFE_AFTER=0s", overrideMsg},
		{"fail-safe fraction", "SC_DEMO_FAIL_SAFE_AFTER=2.5s", overrideMsg},
		{"fail-safe doubled unit", "SC_DEMO_FAIL_SAFE_AFTER=20ss", overrideMsg},
		{"report interval in milliseconds", "SC_DEMO_REPORT_INTERVAL=500ms", overrideMsg},
		{"response time in minutes", "SC_DEMO_RESPONSE_TIME=1m", overrideMsg},
		{"response time zero", "SC_DEMO_RESPONSE_TIME=0s", overrideMsg},
		{"meter interval fraction", "SC_DEMO_METER_INTERVAL=1.5s", overrideMsg},
		{"meter interval without a unit", "SC_DEMO_METER_INTERVAL=3", overrideMsg},
		{"fail-safe with a letter in the number", "SC_DEMO_FAIL_SAFE_AFTER=5xs", overrideMsg},
		{"fail-safe with a sign", "SC_DEMO_FAIL_SAFE_AFTER=+20s", overrideMsg},
		{"fail-safe a bare unit", "SC_DEMO_FAIL_SAFE_AFTER=s", overrideMsg},
		{"bound with a unit", "SC_DEMO_COMMISSION_BOUND=30s", boundMsg},
		{"bound zero", "SC_DEMO_COMMISSION_BOUND=0", boundMsg},
		{"bound leading zero", "SC_DEMO_COMMISSION_BOUND=007", boundMsg},
		{"bound fraction", "SC_DEMO_COMMISSION_BOUND=1.5", boundMsg},
		{"bound negative", "SC_DEMO_COMMISSION_BOUND=-1", boundMsg},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, failed := runCleanHostScript(t, c.env)
			if !failed {
				t.Fatalf("the script accepted %s; output:\n%s", c.env, out)
			}
			if !strings.Contains(out, c.want) {
				t.Fatalf("the script failed on %s, but not with %q; output:\n%s", c.env, c.want, out)
			}
			if strings.Contains(out, "checked against its checksum file") {
				t.Fatalf("the script began its checks on %s before refusing it; output:\n%s", c.env, out)
			}
		})
	}
}

// REQ-SELF-CONTAINED-ARTEFACT-001.C1: the values at the edge of what the script
// accepts (an unset or empty override, which means the default; the shortest whole second, the shipped candidate values, a long
// bound) are not refused as malformed: the script goes on to its first check.
func TestCleanHostScriptAcceptsWellFormedTimingOverrides(t *testing.T) {
	for _, env := range [][]string{
		nil,
		{"SC_DEMO_FAIL_SAFE_AFTER=", "SC_DEMO_REPORT_INTERVAL=", "SC_DEMO_COMMISSION_BOUND="},
		{"SC_DEMO_FAIL_SAFE_AFTER=1s", "SC_DEMO_REPORT_INTERVAL=1s", "SC_DEMO_COMMISSION_BOUND=1", "SC_DEMO_RESPONSE_TIME=1s", "SC_DEMO_METER_INTERVAL=1s"},
		{"SC_DEMO_FAIL_SAFE_AFTER=600s", "SC_DEMO_REPORT_INTERVAL=10s", "SC_DEMO_COMMISSION_BOUND=900"},
	} {
		out, _ := runCleanHostScript(t, env...)
		if strings.Contains(out, "must be whole seconds") {
			t.Fatalf("the script refused well-formed overrides %v; output:\n%s", env, out)
		}
		if !strings.Contains(out, "checked against its checksum file") {
			t.Fatalf("the script did not reach its first check on %v; output:\n%s", env, out)
		}
	}
}
