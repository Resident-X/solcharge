package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

// daemonEntry is the one executable the release archive holds
// (DEC-MAINTAINER-JOURNEYS-WALKED-AT-THE-RELEASED-COMMIT: the release does not
// ship the benchmark tool).
const daemonEntry = "release/solcharge"

// cmdRunner runs a command in the working directory and returns its combined
// output; the walk's only way to run a test or the benchmark, so its guards
// are tested without running either.
type cmdRunner func(name string, args ...string) (string, error)

// walkStep is one run that proves a journey clause through the tools' outside:
// a named test, which must run and pass (a skipped test proves nothing), or a
// command whose output must hold a line.
type walkStep struct {
	Pkg     string // the test's package, or the command's package for a run
	Test    string // the test's name; empty for a command run
	Args    []string
	Want    string   // a run: text its output must hold
	NotWant []string // a run: text its output must not hold
	Timeout string
}

// walkClause is one clause of a maintainer journey with the runs that prove
// it, or the reason none does yet.
type walkClause struct {
	ID       string
	Steps    []walkStep
	Unproven string
}

// benchNoChange runs the benchmark once with a candidate equal to its baseline
// (REQ-BENCH-COMPARE-001.C2): every row must read no change.
var benchNoChange = walkStep{
	Pkg:     "./internal/tools/bench",
	Args:    []string{"-scenarios=clear-summer/2", "-from=9h", "-to=10h", "-candidate-set=export_margin_w=100"},
	Want:    "no change",
	NotWant: []string{"\tchange\n", "ranking differs"},
	Timeout: "10m",
}

func benchTest(name string) walkStep {
	return walkStep{Pkg: "./internal/tools/bench", Test: name, Timeout: "10m"}
}

// walkClauses are the clauses of the two maintainer journeys, tuning the
// control and adding a device type, each with the existing proof that reaches
// it through the tools' outside (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY).
var walkClauses = []walkClause{
	{ID: "JRN-TUNE-CONTROL-001.C1", Steps: []walkStep{benchTest("TestBenchmarkIsReproducibleAndMatchesTheScoreGolden"),
		benchTest("TestMultiLoadScenariosAreReproducibleAndMatchTheirScoreGolden"),
		benchTest("TestMultiLoadWholeDaysAreReproducibleAndMatchTheirScoreGolden"),
		benchTest("TestEveryScenarioClassWholeDayIsReproducibleAndMatchesItsScoreGolden")}},
	{ID: "JRN-TUNE-CONTROL-001.C2", Steps: []walkStep{benchTest("TestReportStatesTheReferenceValuesAndTotalDeadlines")}},
	{ID: "JRN-TUNE-CONTROL-001.C3", Steps: []walkStep{benchTest("TestTuningSetsReportWhereTheCandidateLosesByBindingConstraint")}},
	{ID: "JRN-TUNE-CONTROL-001.C4", Unproven: "it needs recorded days, which are private and not part of the repository; they are read from $SOLCHARGE_REAL_DAYS"},
	{ID: "JRN-TUNE-CONTROL-001.C5", Steps: []walkStep{benchTest("TestDefaultScenarioSetCarriesFastChangingSolarAndHouseLoad")}},
	{ID: "JRN-TUNE-CONTROL-001.C6", Steps: []walkStep{
		benchNoChange,
		{Pkg: "./internal/tools/bench", Test: "TestFullSweepOfUnchangedTuningIsNoChange", Timeout: "30m"},
	}},
	{ID: "JRN-ADD-DEVICE-TYPE-001.C2", Steps: []walkStep{
		{Pkg: "./internal/device", Test: "TestRegistryRefusesIncomplete", Timeout: "5m"},
		{Pkg: "./cmd/solcharge", Test: "TestProfileDeclarationItemsAreEachRequired", Timeout: "5m"},
	}},
	{ID: "JRN-ADD-DEVICE-TYPE-001 (a profile-only device is commissioned and controlled)", Steps: []walkStep{
		{Pkg: "./internal/loop", Test: "TestProfileOnlyLoadIsAllocatedAndCutExactlyAsTheCharger", Timeout: "5m"},
		{Pkg: "./internal/profiledev", Test: "TestProfileOnlyLoadsAreReadAndCommandedThroughTheGate", Timeout: "5m"},
	}},
}

// CheckReleasedCommit judges that the checkout is the commit the tag names:
// HEAD equals the tag's commit and no tracked file is modified (untracked
// files are ignored). It returns the full commit.
func CheckReleasedCommit(git gitRunner, tag string) (string, error) {
	if !releaseTag.MatchString(tag) {
		return "", fmt.Errorf("%q is not a release tag (vMAJOR.MINOR.PATCH)", tag)
	}
	out, err := git("rev-list", "-n", "1", "refs/tags/"+tag)
	if err != nil {
		return "", fmt.Errorf("cannot read the commit of %s: %v", tag, err)
	}
	released := strings.TrimSpace(out)
	out, err = git("rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("cannot read HEAD: %v", err)
	}
	head := strings.TrimSpace(out)
	if released == "" || head != released {
		return "", fmt.Errorf("the checkout is at %s, not the released commit %s of %s", short(head), short(released), tag)
	}
	out, err = git("status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return "", fmt.Errorf("cannot read the checkout's state: %v", err)
	}
	if strings.TrimSpace(out) != "" {
		return "", fmt.Errorf("the checkout is at %s but has tracked changes, so it is not that commit", tag)
	}
	return released, nil
}

// CheckArchive judges the published release archive: its checksum matches the
// one in the checksum file, and its only executable is the daemon. It reads
// the archive and never runs it. It returns the archive's SHA-256.
func CheckArchive(archive, sums string) (string, error) {
	data, err := os.ReadFile(archive)
	if err != nil {
		return "", fmt.Errorf("the archive: %w", err)
	}
	sumFile, err := os.ReadFile(sums)
	if err != nil {
		return "", fmt.Errorf("the checksum file: %w", err)
	}
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	want := ""
	name := filepath.Base(archive)
	sc := bufio.NewScanner(bytes.NewReader(sumFile))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			want = f[0]
		}
	}
	switch {
	case want == "":
		return "", fmt.Errorf("the checksum file %s has no line for %s", sums, name)
	case !strings.EqualFold(want, got):
		return "", fmt.Errorf("the archive %s has checksum %s, the checksum file says %s", name, got, want)
	}
	execs, err := archiveExecutables(data)
	if err != nil {
		return "", fmt.Errorf("the archive %s: %v", name, err)
	}
	if len(execs) != 1 || execs[0] != daemonEntry {
		return "", fmt.Errorf("the archive %s must hold only %s as an executable, it holds %s", name, daemonEntry, strings.Join(execs, ", "))
	}
	return got, nil
}

// archiveExecutables lists the regular files of a gzip tar that are compiled
// executables (ELF, Mach-O or PE), by their content.
func archiveExecutables(data []byte) ([]string, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(zr)
	var execs []string
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return execs, nil
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		head := make([]byte, 4)
		n, _ := io.ReadFull(tr, head)
		if isExecutable(head[:n]) {
			execs = append(execs, path.Clean(h.Name))
		}
	}
}

func isExecutable(head []byte) bool {
	for _, magic := range [][]byte{
		{0x7f, 'E', 'L', 'F'},
		{0xcf, 0xfa, 0xed, 0xfe}, {0xfe, 0xed, 0xfa, 0xcf}, {0xca, 0xfe, 0xba, 0xbe}, // Mach-O
		{'M', 'Z'},
	} {
		if bytes.HasPrefix(head, magic) {
			return true
		}
	}
	return false
}

// runStep runs one step and returns what proved it, or why it did not.
func runStep(run cmdRunner, s walkStep) (string, error) {
	if s.Test != "" {
		out, err := run("go", "test", "-count=1", "-timeout", s.Timeout, "-v", "-run", "^"+s.Test+"$", s.Pkg)
		if err != nil {
			return "", fmt.Errorf("%s %s failed: %v", s.Pkg, s.Test, err)
		}
		if !strings.Contains(out, "--- PASS: "+s.Test+" ") {
			return "", fmt.Errorf("%s %s did not run and pass (skipped or absent)", s.Pkg, s.Test)
		}
		return "test " + s.Pkg + " " + s.Test, nil
	}
	args := append([]string{"run", s.Pkg}, s.Args...)
	out, err := run("go", args...)
	if err != nil {
		return "", fmt.Errorf("go run %s failed: %v", s.Pkg, err)
	}
	for _, bad := range s.NotWant {
		if strings.Contains(out, bad) {
			return "", fmt.Errorf("go run %s %s: a candidate equal to its baseline reported a difference", s.Pkg, strings.Join(s.Args, " "))
		}
	}
	if s.Want != "" && !strings.Contains(out, s.Want) {
		return "", fmt.Errorf("go run %s %s: output lacks %q", s.Pkg, strings.Join(s.Args, " "), s.Want)
	}
	return "run " + s.Pkg + " " + strings.Join(s.Args, " "), nil
}

// MaintainerWalk walks the maintainer journeys at the released commit and
// writes the plain-text record; it returns the exit code, 0 when the checkout
// is the released commit, the archive is as published and every proved clause
// holds. A clause with no outside proof is reported as unproven.
// (JRN-TUNE-CONTROL-001, JRN-ADD-DEVICE-TYPE-001,
// DEC-MAINTAINER-JOURNEYS-WALKED-AT-THE-RELEASED-COMMIT)
func MaintainerWalk(w io.Writer, git gitRunner, run cmdRunner, tag, archive, sums string) int {
	commit, err := CheckReleasedCommit(git, tag)
	if err != nil {
		sayln(w, "refused")
		sayln(w, err.Error())
		return 1
	}
	sha, err := CheckArchive(archive, sums)
	if err != nil {
		sayln(w, "refused")
		sayln(w, "tag="+tag)
		sayln(w, "commit="+commit)
		sayln(w, err.Error())
		return 1
	}
	var lines []string
	failed, unproven := 0, 0
	for _, c := range walkClauses {
		if c.Unproven != "" {
			unproven++
			lines = append(lines, fmt.Sprintf("%s: unproven: %s", c.ID, c.Unproven))
			continue
		}
		var proofs []string
		var fail error
		for _, s := range c.Steps {
			p, err := runStep(run, s)
			if err != nil {
				fail = err
				break
			}
			proofs = append(proofs, p)
		}
		if fail != nil {
			failed++
			lines = append(lines, fmt.Sprintf("%s: FAILED: %v", c.ID, fail))
			continue
		}
		lines = append(lines, fmt.Sprintf("%s: proved by %s", c.ID, strings.Join(proofs, "; ")))
	}
	verdict := "ok"
	if failed > 0 {
		verdict = "failed"
	}
	sayln(w, verdict)
	sayln(w, "tag="+tag)
	sayln(w, "commit="+commit)
	sayln(w, "archive="+filepath.Base(archive)+" sha256="+sha)
	sayln(w, "the release archive holds no benchmark tool: its only executable is "+daemonEntry)
	for _, l := range lines {
		sayln(w, l)
	}
	sayf(w, "%d clauses proved, %d failed, %d unproven\n", len(walkClauses)-failed-unproven, failed, unproven)
	if failed > 0 {
		return 1
	}
	return 0
}

func runCmd(name string, args ...string) (string, error) {
	var out bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

// maintainerWalkCmd runs `checks maintainer-walk`; it runs go test, so it
// runs on demand and never in a build.
//
//	checks maintainer-walk -release <vX.Y.Z> -archive <tar.gz> -sums <SHA256SUMS>
func maintainerWalkCmd(args []string, git gitRunner, run cmdRunner, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("maintainer-walk", flag.ContinueOnError)
	fs.SetOutput(stderr)
	tag := fs.String("release", "", "the release tag the checkout must be at (required)")
	archive := fs.String("archive", "", "the published release archive (required)")
	sums := fs.String("sums", "", "the published checksum file (required)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := noArgs(fs); err != nil {
		sayln(stderr, "checks maintainer-walk:", err)
		return 2
	}
	if err := required(fs, "release", "archive", "sums"); err != nil {
		sayln(stderr, "checks maintainer-walk:", err)
		return 2
	}
	return MaintainerWalk(stdout, git, run, *tag, *archive, *sums)
}
