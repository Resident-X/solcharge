package main

import (
	"bytes"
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

// offsitePlatform is the platform of the image and of the static test program
// run in it: Linux on this host's architecture.
const offsitePlatform = "linux/" + runtime.GOARCH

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

// containerRuntime is the container program on this host, with the image ready
// to run, or the reason the differential run cannot be made here, which says on
// its own what was missing. A runtime that does not answer is passed over for
// the next; the first that answers is the one used, so an image it cannot pull
// is the reason, not a cause to try the next. An image held for another platform
// is not the one wanted, so it is pulled for this one.
func containerRuntime() (string, error) {
	var missing []error
	for _, rt := range []string{"docker", "podman"} {
		path, err := exec.LookPath(rt)
		if err != nil {
			continue
		}
		if out, err := exec.Command(path, "info").CombinedOutput(); err != nil {
			missing = append(missing, fmt.Errorf("the container runtime %s is on the PATH but does not answer: `%s info` gave %w: %s", rt, rt, err, bytes.TrimSpace(out)))
			continue
		}
		held, err := exec.Command(path, "image", "inspect", "--format", "{{.Os}}/{{.Architecture}}", offsiteImage).Output()
		if err != nil || string(bytes.TrimSpace(held)) != offsitePlatform {
			if out, err := exec.Command(path, "pull", "-q", "--platform", offsitePlatform, offsiteImage).CombinedOutput(); err != nil {
				missing = append(missing, fmt.Errorf("the container image %s for %s is not on this host and could not be pulled: `%s pull` gave %w: %s", offsiteImage, offsitePlatform, rt, err, bytes.TrimSpace(out)))
				return "", errors.Join(missing...)
			}
		}
		return path, nil
	}
	if len(missing) == 0 {
		return "", errors.New("no container runtime is on the PATH: neither docker nor podman was found")
	}
	return "", errors.Join(missing...)
}

// runInImage runs a command in the image on one network and returns what the
// command wrote to standard output. What the runtime or the command says on
// standard error is never part of it: it is given only with a failure.
func runInImage(rt, network string, options []string, command ...string) (string, error) {
	args := append([]string{"run", "--rm", "--platform", offsitePlatform, "--network", network}, options...)
	args = append(append(args, offsiteImage), command...)
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(rt, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w\n%s%s", err, stdout.Bytes(), stderr.Bytes())
	}
	return stdout.String(), nil
}

// OBL-LOCAL-CORE-001.C1: what a container lists is read from its standard output
// alone, so a warning of the runtime's is not taken for a network interface; the
// image is run for this host's platform; and a failed run gives both outputs.
func TestTheOffSiteContainersOutputIsReadWithoutTheRuntimesWarnings(t *testing.T) {
	rt := filepath.Join(t.TempDir(), "docker")
	script := `#!/bin/sh
echo "WARNING: a warning of the runtime" >&2
[ "$*" = "run --rm --platform ` + offsitePlatform + ` --network none -w /repo ` + offsiteImage + ` ls /sys/class/net" ] || { echo "asked to: $*"; exit 1; }
echo lo
`
	if err := os.WriteFile(rt, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := runInImage(rt, "none", []string{"-w", "/repo"}, "ls", "/sys/class/net"); err != nil || got != "lo\n" {
		t.Errorf("the container's output is %q with %v, want the interface alone", got, err)
	}
	_, err := runInImage(rt, "none", nil, "false")
	if err == nil {
		t.Fatal("a run that failed gave no failure")
	}
	for _, w := range []string{"exit status 1", "a warning of the runtime", "asked to: run"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("the failure is %q, want it to say %q", err, w)
		}
	}
}

// mustCompare reports whether a run has to make the differential comparison, so
// that one it cannot make is a failure and not a skip: a hosted run on
// linux/amd64, where the daily full run is made (DEC-CI-GITHUB-HOSTED-RUNNERS).
// It reads only what the runner says it is, so no variable of this repository's
// own can turn the failure back into a skip. The fast suite's -short leaves the
// comparison out before this is asked; the full run does not pass it.
func mustCompare(hosted bool, goos, goarch string) bool {
	return hosted && goos == "linux" && goarch == "amd64"
}

// OBL-LOCAL-CORE-001.C1: a comparison that cannot be made fails only on a hosted
// linux/amd64 run; a local run and the hosted macOS runner may skip it.
func TestTheOffSiteComparisonMustBeMadeOnlyOnAHostedLinuxAmd64Run(t *testing.T) {
	for _, c := range []struct {
		name         string
		hosted       bool
		goos, goarch string
		want         bool
	}{
		{"the hosted linux/amd64 run", true, "linux", "amd64", true},
		{"a local linux/amd64 run", false, "linux", "amd64", false},
		{"the hosted macOS runner", true, "darwin", "arm64", false},
		{"hosted on linux, another architecture", true, "linux", "arm64", false},
		{"hosted on amd64, another system", true, "darwin", "amd64", false},
		{"a local macOS run", false, "darwin", "arm64", false},
	} {
		if got := mustCompare(c.hosted, c.goos, c.goarch); got != c.want {
			t.Errorf("%s: must compare is %v, want %v", c.name, got, c.want)
		}
	}
}

// OBL-LOCAL-CORE-001.C1: the reason a comparison cannot be made names what was
// missing (no runtime on the path, each runtime found that does not answer, or
// the image not pulled), the last two with the runtime's own output; and a
// runtime that answers with the image is used, docker before podman.
func TestTheReasonTheOffSiteComparisonCannotBeMadeNamesWhatIsMissing(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	const (
		silent  = `echo "${0##*/}: cannot reach the engine" >&2; exit 1`
		ready   = `case "$1" in image) echo ` + offsitePlatform + `;; pull) echo "pulled an image it had" >&2; exit 1;; esac`
		pulls   = `case "$1" in image) exit 1;; esac`
		noImage = `case "$1" in image) exit 1;; pull) echo "${0##*/}: registry unreachable" >&2; exit 1;; esac`
		// The image is held for another platform: only a pull for this one gives it.
		other    = `case "$*" in image*) echo linux/other;; "pull -q --platform ` + offsitePlatform + ` ` + offsiteImage + `") ;; pull*) echo "asked to: $*" >&2; exit 1;; esac`
		otherOff = `case "$1" in image) echo linux/other;; pull) echo "${0##*/}: registry unreachable" >&2; exit 1;; esac`
		noneSaid = "no container runtime is on the PATH"
	)
	for _, c := range []struct {
		name           string
		docker, podman string // the stub's script, or empty for not on the path
		use            string // the runtime used, or empty for none
		want, not      []string
	}{
		{"none on the path", "", "", "", []string{noneSaid, "docker", "podman"}, nil},
		{"one, not answering", "", silent, "", []string{"podman is on the PATH but does not answer", "exit status 1", "podman: cannot reach the engine"}, []string{noneSaid, "docker"}},
		{"both, neither answering", silent, silent, "", []string{"docker is on the PATH but does not answer", "docker: cannot reach the engine", "podman is on the PATH but does not answer", "podman: cannot reach the engine"}, []string{noneSaid}},
		{"the image not pulled", noImage, "", "", []string{"image " + offsiteImage, "could not be pulled", "exit status 1", "docker: registry unreachable"}, []string{noneSaid, "does not answer"}},
		{"the first answers without the image: the second is not tried", noImage, ready, "", []string{"could not be pulled", "docker: registry unreachable"}, []string{"podman"}},
		{"the first does not answer, the second has no image", silent, noImage, "", []string{"docker is on the PATH but does not answer", "docker: cannot reach the engine", "could not be pulled", "podman: registry unreachable"}, nil},
		{"the first does not answer, the second is used", silent, ready, "podman", nil, nil},
		{"both ready: the first is used", ready, ready, "docker", nil, nil},
		{"the image is pulled when it is not there", pulls, "", "docker", nil, nil},
		{"the image held for another platform is pulled for this one", other, "", "docker", nil, nil},
		{"the image held for another platform, and not pulled", otherOff, "", "", []string{"image " + offsiteImage + " for " + offsitePlatform, "could not be pulled", "docker: registry unreachable"}, []string{noneSaid, "does not answer"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, script := range map[string]string{"docker": c.docker, "podman": c.podman} {
				if script == "" {
					continue
				}
				if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", dir)
			got, err := containerRuntime()
			if c.use != "" {
				if err != nil || got != filepath.Join(dir, c.use) {
					t.Fatalf("the runtime is %q with %v, want %s", got, err, c.use)
				}
				return
			}
			if err == nil {
				t.Fatalf("the runtime %q was given, want a reason there is none", got)
			}
			reason := err.Error()
			for _, w := range c.want {
				if !strings.Contains(reason, w) {
					t.Errorf("the reason is %q, want it to say %q", reason, w)
				}
			}
			for _, w := range c.not {
				if strings.Contains(reason, w) {
					t.Errorf("the reason is %q, want nothing of %q", reason, w)
				}
			}
		})
	}
}

// OBL-LOCAL-CORE-001.C1: the comparison itself, run where there is no container
// runtime, fails with the reason when the environment says it is a hosted
// linux/amd64 run and skips with the reason otherwise, also with the variable
// that marks a child play set, which must not excuse it. It stops before anything
// is built or run in a container, so it is fast; the failing half is reached
// only when this test runs on linux/amd64, as the build checks do.
func TestTheOffSiteComparisonWithNoRuntimeFailsWhereItMustBeMade(t *testing.T) {
	for _, hosted := range []string{"true", ""} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAPlayWithNoOffSiteNetworkRecordsTheSameAsOneWithIt$", "-test.count=1", "-test.v")
		cmd.Env = append(os.Environ(), "PATH="+t.TempDir(), "GITHUB_ACTIONS="+hosted, relPlayEnv+"="+filepath.Join(t.TempDir(), "day.txt"))
		out, err := cmd.CombinedOutput()
		mustFail, verdict := hosted == "true" && runtime.GOOS == "linux" && runtime.GOARCH == "amd64", "--- SKIP"
		if mustFail {
			verdict = "--- FAIL"
		}
		if (err != nil) != mustFail || !strings.Contains(string(out), verdict) {
			t.Errorf("GITHUB_ACTIONS=%q on %s/%s: the run ended with %v, want %s:\n%s", hosted, runtime.GOOS, runtime.GOARCH, err, verdict, out)
		}
		if !strings.Contains(string(out), "no container runtime is on the PATH") {
			t.Errorf("GITHUB_ACTIONS=%q: the run does not say what was missing:\n%s", hosted, out)
		}
	}
}

// OBL-LOCAL-CORE-001.C1: the deterministic play of the synthetic day, run as a
// statically linked binary in a minimal container, records the same readings,
// commands, energy totals and published messages with no network but loopback
// as with the container's normal network, so no off-site connection changes
// what the core does. Slow: it builds a program and runs two containers, so it
// runs in the daily full run and on demand (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY),
// and where it cannot be made it fails on a hosted linux/amd64 run and skips
// anywhere else, saying what was missing.
func TestAPlayWithNoOffSiteNetworkRecordsTheSameAsOneWithIt(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		t.Skip("slow: builds a static test program and runs two containers; runs in the daily full run and on demand")
	}
	rt, err := containerRuntime()
	if err != nil {
		if mustCompare(os.Getenv("GITHUB_ACTIONS") == "true", runtime.GOOS, runtime.GOARCH) {
			t.Fatalf("off-site independence was not checked: a hosted linux/amd64 run must compare a play with no off-site network against one with it, and could not: %v", err)
		}
		t.Skipf("the comparison of a play with no off-site network against one with it cannot be made here (a hosted linux/amd64 run would fail): %v", err)
	}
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
		options := []string{"-v", repo + ":/repo:ro", "-v", out + ":/out", "-w", "/repo/cmd/solcharge", "-e", relPlayEnv + "=/out/" + name}
		if _, err := runInImage(rt, network, options, "/out/solcharge.test", "-test.run=^TestReleasePlayChildSynthetic$", "-test.count=1"); err != nil {
			t.Fatalf("the play on network %q: %v", network, err)
		}
		record, err := readPlayRecord(filepath.Join(out, name))
		if err != nil {
			t.Fatalf("the play on network %q: %v", network, err)
		}
		return record
	}
	interfaces := func(network string) []string {
		listed, err := runInImage(rt, network, nil, "ls", "/sys/class/net")
		if err != nil {
			t.Fatalf("listing the interfaces on network %q: %v", network, err)
		}
		return strings.Fields(listed)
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
