package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// walkRepo makes a temporary repository with two commits; the first is tagged
// v1.0.0. It returns its directory and a git runner in it.
func walkRepo(t *testing.T) (string, gitRunner) {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=w", "-c", "user.email=w@example.com", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return string(out), errors.New(string(out))
		}
		return string(out), nil
	}
	must := func(args ...string) {
		if out, err := git(args...); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	must("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	must("add", "a.txt")
	must("commit", "-q", "-m", "one")
	must("tag", "v1.0.0")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	must("commit", "-q", "-am", "two")
	return dir, git
}

// DEC-MAINTAINER-JOURNEYS-WALKED-AT-THE-RELEASED-COMMIT: the walk's evidence
// is only at the released commit: at the tag is accepted; one commit after it,
// or at it with a tracked edit, is refused; an untracked file is ignored.
func TestWalkRefusesACheckoutThatIsNotTheReleasedCommit(t *testing.T) {
	dir, git := walkRepo(t)
	if _, err := CheckReleasedCommit(git, "v1.0.0"); err == nil || !strings.Contains(err.Error(), "not the released commit") {
		t.Errorf("one commit after the tag: err = %v", err)
	}
	if _, err := git("checkout", "-q", "v1.0.0"); err != nil {
		t.Fatal(err)
	}
	want, _ := git("rev-parse", "HEAD")
	got, err := CheckReleasedCommit(git, "v1.0.0")
	if err != nil || got != strings.TrimSpace(want) || len(got) != 40 {
		t.Errorf("at the tag: %q, %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckReleasedCommit(git, "v1.0.0"); err != nil {
		t.Errorf("an untracked file refused the walk: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckReleasedCommit(git, "v1.0.0"); err == nil || !strings.Contains(err.Error(), "tracked changes") {
		t.Errorf("at the tag with a tracked edit: err = %v", err)
	}
	for _, bad := range []string{"main", "v1.0", "1.0.0", "v01.0.0"} {
		if _, err := CheckReleasedCommit(git, bad); err == nil {
			t.Errorf("%q was accepted as a release tag", bad)
		}
	}
	if _, err := CheckReleasedCommit(git, "v9.9.9"); err == nil {
		t.Error("a tag that does not exist was accepted")
	}
}

type archFile struct {
	name string
	body []byte
}

var (
	elf       = []byte{0x7f, 'E', 'L', 'F', 2, 1, 1}
	plainBody = []byte("plain text")
)

// walkArchive writes a gzip tar of files and its checksum file, returning
// both paths.
func walkArchive(t *testing.T, files []archFile) (archive, sums string) {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o755, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(f.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	archive = filepath.Join(dir, "solcharge-v1.0.0-linux-amd64.tar.gz")
	if err := os.WriteFile(archive, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	sums = filepath.Join(dir, "SHA256SUMS")
	if err := os.WriteFile(sums, []byte(hex.EncodeToString(sum[:])+"  "+filepath.Base(archive)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return archive, sums
}

// DEC-MAINTAINER-JOURNEYS-WALKED-AT-THE-RELEASED-COMMIT: the release does not
// ship the benchmark tool: the archive passes when its only executable is the
// daemon; a second executable, no daemon, a missing or mismatched checksum
// each refuse it.
func TestWalkJudgesTheArchiveByChecksumAndItsOnlyExecutable(t *testing.T) {
	good := []archFile{{"release/solcharge", elf}, {"release/SETUP.md", plainBody}, {"release/solcharge-card.js", plainBody}}
	a, s := walkArchive(t, good)
	if sum, err := CheckArchive(a, s); err != nil || len(sum) != 64 {
		t.Errorf("the published shape was refused: %q, %v", sum, err)
	}
	a2, s2 := walkArchive(t, append(append([]archFile{}, good...), archFile{"release/bench", elf}))
	if _, err := CheckArchive(a2, s2); err == nil || !strings.Contains(err.Error(), "release/bench") {
		t.Errorf("a second executable: err = %v", err)
	}
	a3, s3 := walkArchive(t, []archFile{{"release/SETUP.md", plainBody}})
	if _, err := CheckArchive(a3, s3); err == nil {
		t.Error("an archive with no daemon was accepted")
	}
	if err := os.WriteFile(s, []byte(strings.Repeat("0", 64)+"  "+filepath.Base(a)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckArchive(a, s); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Errorf("a mismatched checksum: err = %v", err)
	}
	if err := os.WriteFile(s, []byte(strings.Repeat("0", 64)+"  other.tar.gz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckArchive(a, s); err == nil || !strings.Contains(err.Error(), "no line") {
		t.Errorf("a checksum file without the archive: err = %v", err)
	}
	if _, err := CheckArchive(a, filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("a missing checksum file was accepted")
	}
}

// passing answers every go test with a passing run of the test it names and
// every go run with a no-change report.
func passing(fail string) cmdRunner {
	return func(name string, args ...string) (string, error) {
		line := strings.Join(args, " ")
		if fail != "" && strings.Contains(line, fail) {
			return "FAIL", errors.New("exit status 1")
		}
		if args[0] == "test" {
			m := regexp.MustCompile(`-run \^(\w+)\$`).FindStringSubmatch(line)
			return "--- PASS: " + m[1] + " (0.00s)\n", nil
		}
		return "clear-summer/2\tx\tno change\n", nil
	}
}

// DEC-MAINTAINER-JOURNEYS-WALKED-AT-THE-RELEASED-COMMIT: the record names the
// tag, the full commit, the archive checksum, the no-benchmark-tool line and a
// line per journey clause; a clause with no outside proof is reported as
// unproven, a failing proof fails the walk, a skipped test proves nothing.
func TestWalkRecordNamesTheCommitAndEveryClause(t *testing.T) {
	_, git := walkRepo(t)
	if _, err := git("checkout", "-q", "v1.0.0"); err != nil {
		t.Fatal(err)
	}
	commit, _ := git("rev-parse", "HEAD")
	a, s := walkArchive(t, []archFile{{"release/solcharge", elf}})

	var out bytes.Buffer
	if code := MaintainerWalk(&out, git, passing(""), "v1.0.0", a, s); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out.String())
	}
	rec := out.String()
	for _, want := range []string{"ok\n", "tag=v1.0.0", "commit=" + strings.TrimSpace(commit), "sha256=", "holds no benchmark tool",
		"JRN-TUNE-CONTROL-001.C1: proved by", "JRN-ADD-DEVICE-TYPE-001.C2: proved by", "JRN-TUNE-CONTROL-001.C4: unproven:", "1 unproven"} {
		if !strings.Contains(rec, want) {
			t.Errorf("record lacks %q:\n%s", want, rec)
		}
	}

	out.Reset()
	if code := MaintainerWalk(&out, git, passing("TestRegistryRefusesIncomplete"), "v1.0.0", a, s); code != 1 || !strings.Contains(out.String(), "JRN-ADD-DEVICE-TYPE-001.C2: FAILED") {
		t.Errorf("a failing proof: exit %d\n%s", code, out.String())
	}

	skipped := func(name string, args ...string) (string, error) {
		return "--- SKIP: TestX (0.00s)\n", nil
	}
	out.Reset()
	if code := MaintainerWalk(&out, git, skipped, "v1.0.0", a, s); code != 1 || !strings.Contains(out.String(), "did not run and pass") {
		t.Errorf("a skipped test: exit %d\n%s", code, out.String())
	}

	changed := func(name string, args ...string) (string, error) {
		if args[0] == "run" {
			return "clear-summer/2\tx\tchange\n", nil
		}
		return passing("")(name, args...)
	}
	out.Reset()
	if code := MaintainerWalk(&out, git, changed, "v1.0.0", a, s); code != 1 || !strings.Contains(out.String(), "equal to its baseline reported a difference") {
		t.Errorf("a baseline compared to itself that reads a change: exit %d\n%s", code, out.String())
	}
}

// DEC-MAINTAINER-JOURNEYS-WALKED-AT-THE-RELEASED-COMMIT: a walk at a later
// commit, or over a bad archive, runs no proof and exits 1; the subcommand
// refuses a missing flag with exit 2.
func TestWalkRunsNothingWhenAGuardRefuses(t *testing.T) {
	_, git := walkRepo(t) // HEAD is one commit after v1.0.0
	a, s := walkArchive(t, []archFile{{"release/solcharge", elf}})
	ran := false
	spy := func(string, ...string) (string, error) { ran = true; return "", nil }
	var out bytes.Buffer
	if code := MaintainerWalk(&out, git, spy, "v1.0.0", a, s); code != 1 || ran || !strings.HasPrefix(out.String(), "refused") {
		t.Errorf("later commit: exit %d, ran %v\n%s", code, ran, out.String())
	}
	if _, err := git("checkout", "-q", "v1.0.0"); err != nil {
		t.Fatal(err)
	}
	bad, bs := walkArchive(t, []archFile{{"release/solcharge", elf}, {"release/bench", elf}})
	out.Reset()
	if code := MaintainerWalk(&out, git, spy, "v1.0.0", bad, bs); code != 1 || ran || !strings.Contains(out.String(), "refused") {
		t.Errorf("bad archive: exit %d, ran %v\n%s", code, ran, out.String())
	}
	var o, e bytes.Buffer
	if code := run([]string{"maintainer-walk", "-release", "v1.0.0"}, &o, &e); code != 2 {
		t.Errorf("missing flags: exit %d", code)
	}
}

// JRN-TUNE-CONTROL-001, JRN-ADD-DEVICE-TYPE-001: every test the walk names
// exists in its package, so a renamed proof fails here and not at a release.
func TestWalkNamesOnlyTestsThatExist(t *testing.T) {
	for _, c := range walkClauses {
		if (c.Unproven == "") == (len(c.Steps) == 0) {
			t.Errorf("%s: it has either steps or a reason it is unproven", c.ID)
		}
		for _, s := range c.Steps {
			if s.Test == "" {
				continue
			}
			found := false
			files, _ := filepath.Glob(filepath.Join("..", "..", "..", s.Pkg, "*_test.go"))
			for _, f := range files {
				b, err := os.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				if bytes.Contains(b, []byte("func "+s.Test+"(t *testing.T)")) {
					found = true
				}
			}
			if !found {
				t.Errorf("%s: no test %s in %s", c.ID, s.Test, s.Pkg)
			}
		}
	}
}
