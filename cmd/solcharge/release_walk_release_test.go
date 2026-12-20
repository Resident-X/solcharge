package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// The release walk runs the program as the release ships it: unpacked from the
// release directory the release task builds (or from a published release
// archive named to the walk), checked against the release's own checksum file,
// and run as its own process in real time
// (DEC-RELEASE-WALK-RUNS-THE-RELEASED-BINARY-IN-REAL-TIME). This file holds
// how the walk finds and judges that release, which journeys it must walk, and
// when it is skipped; the rig and the journeys are in release_walk_test.go.

// walkArchiveEnv names a published release archive (solcharge-vX-linux-amd64.tar.gz)
// the walk unpacks in place of building the release.
const walkArchiveEnv = "SOLCHARGE_RELEASE_ARCHIVE"

// walkSkipReason is why the release walk does not run here, or "" where it
// does: it is slow, so the fast suite skips it, and the release targets only
// linux/amd64 (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY, DEC-SUPPORTED-PLATFORMS).
func walkSkipReason(short bool, goos, goarch string) string {
	if short {
		return "the release walk is slow: it runs on demand (task test:slow PKG=./cmd/solcharge) and in the daily full run"
	}
	if goos != "linux" || goarch != "amd64" {
		return fmt.Sprintf("the release targets linux/amd64 and this host is %s/%s, so the released program cannot run here; "+
			"start the daily workflow by hand to walk it on a hosted runner", goos, goarch)
	}
	return ""
}

// releaseCheck is the judgement of an unpacked release directory against its
// checksum file.
type releaseCheck struct {
	// Sums is the SHA-256 of the checksum file itself: the release's identity.
	Sums string
}

// checkRelease judges an unpacked release directory: its checksum file lists
// the program and every other file in it, and every listed file has the digest
// listed. A program that is not the release's own, such as one built from the
// working tree and put in its place, has a digest the file does not hold.
func checkRelease(dir string) (releaseCheck, error) {
	sums, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		return releaseCheck{}, fmt.Errorf("the release has no checksum file: %w", err)
	}
	listed := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(sums)), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			return releaseCheck{}, fmt.Errorf("the checksum file has a line that is not a digest and a name: %q", line)
		}
		listed[f[1]] = f[0]
	}
	if _, ok := listed["solcharge"]; !ok {
		return releaseCheck{}, errors.New("the checksum file does not list the program, solcharge")
	}
	var problems []string
	for name, want := range listed {
		got, err := fileDigest(filepath.Join(dir, name))
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", name, err))
		} else if got != want {
			problems = append(problems, fmt.Sprintf("%s: its digest %s is not the release's %s", name, got, want))
		}
	}
	err = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel != "SHA256SUMS" {
			if _, ok := listed[filepath.ToSlash(rel)]; !ok {
				problems = append(problems, rel+": not listed in the checksum file")
			}
		}
		return nil
	})
	if err != nil {
		return releaseCheck{}, err
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return releaseCheck{}, errors.New("the directory is not the release: " + strings.Join(problems, "; "))
	}
	h := sha256.Sum256(sums)
	return releaseCheck{Sums: hex.EncodeToString(h[:])}, nil
}

func fileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// walkedRelease is the release the walk unpacked.
type walkedRelease struct {
	dir    string // the unpacked release directory
	bin    string // its program
	sums   string // SHA-256 of its checksum file
	source string // where it came from, for the evidence
	commit string // the commit it was built at, "unknown" for a published archive
}

// unpackRelease copies the built release directory, or unpacks the archive,
// into a directory of the test's own and judges it there.
func unpackRelease(t *testing.T, root string) walkedRelease {
	t.Helper()
	dst := t.TempDir()
	source, commit := "", "unknown"
	if archive := os.Getenv(walkArchiveEnv); archive != "" {
		if err := untar(archive, dst); err != nil {
			t.Fatalf("the release archive %s cannot be unpacked: %v", archive, err)
		}
		source = "published archive " + filepath.Base(archive)
		// An archive may hold the release in one directory of its own.
		if _, err := os.Stat(filepath.Join(dst, "SHA256SUMS")); err != nil {
			es, _ := os.ReadDir(dst)
			if len(es) == 1 && es[0].IsDir() {
				dst = filepath.Join(dst, es[0].Name())
			}
		}
	} else {
		cmd := exec.Command("task", "release")
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("the release task failed: %v\n%s", err, out)
		}
		built := filepath.Join(root, "dist", "release")
		if err := copyTree(built, dst); err != nil {
			t.Fatalf("the built release cannot be unpacked: %v", err)
		}
		// The unpacked copy is the built release, as built.
		a, _ := os.ReadFile(filepath.Join(built, "SHA256SUMS"))
		b, _ := os.ReadFile(filepath.Join(dst, "SHA256SUMS"))
		if !bytes.Equal(a, b) {
			t.Fatal("the unpacked checksum file is not the built release's")
		}
		source = "the release task's dist/release"
		commit = commitBuilt(root)
	}
	c, err := checkRelease(dst)
	if err != nil {
		t.Fatalf("the program to be walked is not the release's own: %v", err)
	}
	return walkedRelease{dir: dst, bin: filepath.Join(dst, "solcharge"), sums: c.Sums, source: source, commit: commit}
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		to := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(to, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(to, b, info.Mode().Perm())
	})
}

func untar(archive, dst string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		to := filepath.Join(dst, filepath.Clean("/"+h.Name))
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(to, 0o755)
		case tar.TypeReg:
			if err = os.MkdirAll(filepath.Dir(to), 0o755); err == nil {
				var b []byte
				if b, err = io.ReadAll(tr); err == nil {
					err = os.WriteFile(to, b, os.FileMode(h.Mode).Perm())
				}
			}
		}
		if err != nil {
			return err
		}
	}
}

// commitBuilt is the commit of the working tree the release task built the
// release from, for the evidence; a published archive is not built here, so it
// never calls this.
func commitBuilt(root string) string {
	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}

// siteRoleJourneys are the journeys active at release that a site's people
// walk: every journey in the graph that is active and does not derive from the
// maintainer persona (whose journeys are walked at the released commit,
// DEC-MAINTAINER-JOURNEYS-WALKED-AT-THE-RELEASED-COMMIT). They are read from
// the specs, never from the walk, so a journey added later without a walk
// fails the walk.
func siteRoleJourneys(root string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(root, "specs", "journeys", "JRN-*-001.req.yaml"))
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var n struct {
			ID     string `yaml:"id"`
			Status string `yaml:"status"`
			Links  []struct {
				Target string `yaml:"target"`
				Type   string `yaml:"type"`
			} `yaml:"links"`
		}
		if err := yaml.Unmarshal(b, &n); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		if n.Status != "active" {
			continue
		}
		maintainer := false
		for _, l := range n.Links {
			if l.Type == "derives-from" && strings.HasPrefix(l.Target, "PER-MAINTAINER-") {
				maintainer = true
			}
		}
		if !maintainer {
			ids = append(ids, n.ID)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// repoRoot is the repository root, where go.mod is.
func walkRepoRoot(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the working directory")
		}
		dir = parent
	}
}
