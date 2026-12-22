package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const offsiteImage = "debian:12-slim"

// minPlayRecord is the least a play's record can be and still hold a day to
// compare.
const minPlayRecord = 1000

// readPlayRecord reads the record a play wrote, or says which way it cannot be
// compared: missing, not openable, or too short.
func readPlayRecord(path string) (string, error) {
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("the record is missing: %w", err)
	case err != nil:
		return "", fmt.Errorf("the record cannot be opened: %w", err)
	case len(b) < minPlayRecord:
		return "", fmt.Errorf("the record is too short: %d bytes, want at least %d", len(b), minPlayRecord)
	}
	return string(b), nil
}

// OBL-LOCAL-CORE-001.C1: the two plays are compared only on records that were
// read whole enough: a missing, unopenable or short one fails, naming which.
func TestAPlaysRecordIsReadOrTheFailureNamesWhy(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, n int) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(strings.Repeat("x", n)), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// A path through a file cannot be opened by any user, root included.
	unopenable := filepath.Join(write("file", 1), "record")
	for _, c := range []struct {
		name, path string
		want       []string
	}{
		{"missing", filepath.Join(dir, "absent"), []string{"is missing", "no such file"}},
		{"unopenable", unopenable, []string{"cannot be opened", "not a directory"}},
		{"one byte under the minimum", write("under", minPlayRecord-1), []string{"too short", "999 bytes"}},
	} {
		got, err := readPlayRecord(c.path)
		if err == nil {
			t.Errorf("%s: the record was read (%d bytes), want a failure", c.name, len(got))
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: the failure is %q, want it to say %q", c.name, err, w)
			}
		}
	}
	got, err := readPlayRecord(write("at", minPlayRecord))
	if err != nil || len(got) != minPlayRecord {
		t.Errorf("a record of exactly the minimum: read %d bytes with %v, want %d and no failure", len(got), err, minPlayRecord)
	}
}

// containerRuntime is the container program on this host, or the reason the
// differential run cannot be made here.
func containerRuntime(t *testing.T) string {
	t.Helper()
	for _, rt := range []string{"docker", "podman"} {
		path, err := exec.LookPath(rt)
		if err != nil {
			continue
		}
		if err := exec.Command(path, "info").Run(); err != nil {
			continue
		}
		if exec.Command(path, "image", "exists", offsiteImage).Run() != nil && exec.Command(path, "image", "inspect", offsiteImage).Run() != nil {
			if out, err := exec.Command(path, "pull", "-q", offsiteImage).CombinedOutput(); err != nil {
				t.Skipf("the %s image cannot be pulled by %s: %v: %s", offsiteImage, rt, err, out)
			}
		}
		return path
	}
	t.Skip("no container runtime (docker or podman) is available here: the differential run is made where there is one, and in the daily full run")
	return ""
}

// OBL-LOCAL-CORE-001.C1: the deterministic play of the synthetic day, run as a
// statically linked binary in a minimal container, records the same readings,
// commands, energy totals and published messages with no network but loopback
// as with the container's normal network, so no off-site connection changes
// what the core does. Slow: it builds a program and runs two containers, so it
// runs in the daily full run and on demand (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY),
// and skips where no container runtime is available.
func TestAPlayWithNoOffSiteNetworkRecordsTheSameAsOneWithIt(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: builds a static test program and runs two containers; runs in the daily full run and on demand")
	}
	if os.Getenv(relPlayEnv) != "" {
		t.Skip("a child play")
	}
	rt := containerRuntime(t)
	out := t.TempDir()
	build := exec.Command("go", "test", "-c", "-o", filepath.Join(out, "solcharge.test"), ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the static test program: %v\n%s", err, b)
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	play := func(network, name string) string {
		t.Helper()
		args := []string{"run", "--rm", "--network", network, "-v", repo + ":/repo:ro", "-v", out + ":/out", "-w", "/repo/cmd/solcharge",
			"-e", relPlayEnv + "=/out/" + name, offsiteImage, "/out/solcharge.test", "-test.run=^TestReleasePlayChildSynthetic$", "-test.count=1"}
		if b, err := exec.Command(rt, args...).CombinedOutput(); err != nil {
			t.Fatalf("the play on network %q: %v\n%s", network, err, b)
		}
		record, err := readPlayRecord(filepath.Join(out, name))
		if err != nil {
			t.Fatalf("the play on network %q: %v", network, err)
		}
		return record
	}
	interfaces := func(network string) []string {
		b, err := exec.Command(rt, "run", "--rm", "--network", network, offsiteImage, "ls", "/sys/class/net").CombinedOutput()
		if err != nil {
			t.Fatalf("listing the interfaces on network %q: %v\n%s", network, err, b)
		}
		return strings.Fields(string(b))
	}
	// The isolation is real: with none, loopback is the only interface, and
	// the normal network has another.
	if got := interfaces("none"); len(got) != 1 || got[0] != "lo" {
		t.Fatalf("the isolated container has the interfaces %q, want loopback alone", got)
	}
	if got := interfaces("bridge"); len(got) < 2 {
		t.Fatalf("the normal network has the interfaces %q, want more than loopback", got)
	}
	isolated, normal := play("none", "isolated.txt"), play("bridge", "normal.txt")
	if isolated != normal {
		t.Errorf("the plays differ at %s", firstDifference(isolated, normal))
	}
}
