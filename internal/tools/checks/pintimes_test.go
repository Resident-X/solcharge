package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: on two fresh clones of a throwaway
// module at one path, sharing one test cache, with pin-times applied to each,
// every package whose inputs are unchanged is served from the cache, a test
// that reads a repository file by path and one that walks the tree from the
// root included. Near-miss: a same-size content change to a file a test reads
// re-runs that test and not a package of pure code. Boundary: a file added to a directory a test walks
// re-runs the walker. After pin-times the round's compile build leaves the
// root's and .git's times unchanged, so the test that lists the root is still
// cached.
// Slow: it clones and runs go's tests several times.
// PER-MAINTAINER-001.C5, DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY
func TestPinTimesReusesResultsAcrossFreshCheckouts(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: clones and runs go's tests in a throwaway module")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	bin := buildChecks(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	origin, work, cache := filepath.Join(base, "origin"), filepath.Join(base, "work"), filepath.Join(base, "gocache")
	const module = "example.com/pin"
	fixture(t, origin, map[string]string{
		"go.mod":                "module " + module + "\n\ngo 1.26\n",
		"data.txt":              "alpha\n",
		"tree/keep.txt":         "k\n",
		"pure/pure.go":          "package pure\n\nfunc One() int { return 1 }\n",
		"pure/pure_test.go":     "package pure\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) {\n\tif One() != 1 {\n\t\tt.Fatal()\n\t}\n}\n",
		"reader/reader_test.go": "package reader\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestReads(t *testing.T) {\n\tif _, err := os.ReadFile(\"../data.txt\"); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n",
		"walker/walker_test.go": "package walker\n\nimport (\n\t\"io/fs\"\n\t\"path/filepath\"\n\t\"strings\"\n\t\"testing\"\n)\n\nfunc TestWalks(t *testing.T) {\n\terr := filepath.WalkDir(\"..\", func(p string, d fs.DirEntry, err error) error {\n\t\tif err == nil && d.IsDir() && strings.HasPrefix(d.Name(), \".\") && p != \"..\" {\n\t\t\treturn fs.SkipDir\n\t\t}\n\t\treturn err\n\t})\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n",
		"lister/lister_test.go": "package lister\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestLists(t *testing.T) {\n\tes, err := os.ReadDir(\"..\")\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n\tfor _, e := range es {\n\t\tif _, err := e.Info(); err != nil {\n\t\t\tt.Fatal(err)\n\t\t}\n\t}\n}\n",
		"cmd/m/main.go":         "package main\n\nfunc main() {}\n",
	})
	gitIn(t, base, "init", "-q", origin)
	gitIn(t, origin, "add", "-A")
	gitIn(t, origin, "commit", "-q", "-m", "one")

	// fresh makes a brand new clone of origin's head at the one path and pins
	// its times.
	fresh := func() {
		t.Helper()
		if err := os.RemoveAll(work); err != nil {
			t.Fatal(err)
		}
		gitIn(t, base, "clone", "-q", origin, work)
		if out, code := checks(t, bin, work, nil, "pin-times", "."); code != 0 {
			t.Fatalf("pin-times: exit %d\n%s", code, out)
		}
	}
	// ran runs the fast tests in the clone and returns the packages that
	// ran rather than took their results from the shared cache.
	ran := func() []string {
		t.Helper()
		cmd := exec.Command("go", "test", "-json", "-short", "./...")
		cmd.Dir = work
		cmd.Env = append(os.Environ(), "GOCACHE="+cache, "GOWORK=off", "GOFLAGS=")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go test: %v\n%s", err, out)
		}
		res, err := ParseResults(strings.NewReader(string(out)), module)
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(res.Ran)
		return res.Ran
	}
	expect := func(step string, want ...string) {
		t.Helper()
		if got := ran(); !slices.Equal(got, want) {
			t.Fatalf("%s: packages that ran %q, want %q", step, got, want)
		}
	}
	all := []string{"lister", "pure", "reader", "walker"}

	fresh()
	expect("cold cache", all...)
	fresh()
	expect("second fresh clone, nothing changed")

	// Near-miss: the same size, different content. The edit re-runs the test
	// that reads the file, and the two that list or walk the directory it is
	// in see its changed time too; the package of pure code stays cached.
	fixture(t, origin, map[string]string{"data.txt": "omega\n"})
	gitIn(t, origin, "commit", "-q", "-a", "-m", "same-size edit")
	fresh()
	expect("same-size edit of a file a test reads", "lister", "reader", "walker")
	fresh()
	expect("fresh clone after it")

	// Boundary: a file added to a directory the walker lists.
	fixture(t, origin, map[string]string{"tree/new.txt": "n\n"})
	gitIn(t, origin, "add", "-A")
	gitIn(t, origin, "commit", "-q", "-m", "add a file")
	fresh()
	if got := ran(); !slices.Contains(got, "walker") || slices.Contains(got, "pure") || slices.Contains(got, "reader") {
		t.Fatalf("a file added to a walked directory: packages that ran %q, want the walker and not pure or reader", got)
	}

	// The round's compile build leaves the root's and .git's times alone.
	if !slices.Contains(compileBuildArgs, "-buildvcs=false") {
		t.Fatalf("the compile build %q does not leave version stamping off", compileBuildArgs)
	}
	fresh()
	expect("fresh clone before the build")
	times := func() [2]time.Time {
		var got [2]time.Time
		for i, p := range []string{work, filepath.Join(work, ".git")} {
			st, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			got[i] = st.ModTime()
		}
		return got
	}
	before := times()
	build := exec.Command("go", compileBuildArgs...)
	build.Dir = work
	build.Env = append(os.Environ(), "GOCACHE="+cache, "GOWORK=off", "GOFLAGS=", "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("the compile build: %v\n%s", err, out)
	}
	if after := times(); after != before {
		t.Fatalf("the compile build moved the root's or .git's time: %v, then %v", before, after)
	}
	expect("after the compile build, the test that lists the root")
}

// PER-MAINTAINER-001.C5, DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: a file's pinned time is derived from
// its content hash, always in the past by far more than the toolchain's
// 2-second recent-modification cutoff, differing between contents, and inside
// the range at both ends (the lowest hash at the epoch, the highest short of
// 2^28 seconds on). A value that is not a hash is refused.
func TestPinFileTimeFromContentHash(t *testing.T) {
	limit := pinEpoch.Add((1 << 28) * time.Second)
	blobs := []string{
		"0000000000000000000000000000000000000000",
		"0000000000000040000000000000000000000000", // one step above the lowest
		"e69de29bb2d1d6434b8b29ae775ad8c2e48c5391",
		"ce013625030ba8dba906f756967f9e9ca394464a",
		"ffffffffffffffffffffffffffffffffffffffff",
	}
	seen := map[time.Time]string{}
	for _, b := range blobs {
		at, err := pinFileTime(b)
		if err != nil {
			t.Fatalf("%s: %v", b, err)
		}
		if at.Before(pinEpoch) || !at.Before(limit) {
			t.Errorf("%s: time %v outside [%v, %v)", b, at, pinEpoch, limit)
		}
		if time.Since(at) < time.Hour {
			t.Errorf("%s: time %v is not well in the past", b, at)
		}
		if other, dup := seen[at]; dup {
			t.Errorf("%s and %s share the time %v", b, other, at)
		}
		seen[at] = b
	}
	if at, _ := pinFileTime(blobs[0]); !at.Equal(pinEpoch) {
		t.Errorf("lowest hash: %v, want the epoch %v", at, pinEpoch)
	}
	if _, err := pinFileTime("not-a-hash"); err == nil {
		t.Error("a value that is not a hash was accepted")
	}
	if _, err := pinFileTime("abcd"); err == nil {
		t.Error("a hash too short to derive a time from was accepted")
	}
}

// PER-MAINTAINER-001.C5, DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: pin-times refuses a tracked symlink
// (at the root or in a subdirectory) and a submodule, and a refused run
// changes no file's or directory's time.
func TestPinTimesRefusesLinksAndSubmodulesChangingNoTime(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	cases := []struct {
		name, path, want string
		add              func(t *testing.T, repo string)
	}{
		{"symlink", "link", "link is a tracked symlink", func(t *testing.T, repo string) {
			if err := os.Symlink("data.txt", filepath.Join(repo, "link")); err != nil {
				t.Skipf("no symlinks here: %v", err)
			}
		}},
		{"nested symlink", "sub/link", "sub/link is a tracked symlink", func(t *testing.T, repo string) {
			if err := os.Symlink("../data.txt", filepath.Join(repo, "sub", "link")); err != nil {
				t.Skipf("no symlinks here: %v", err)
			}
		}},
		{"submodule", "mod", "mod is a submodule", func(t *testing.T, repo string) {}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			fixture(t, repo, map[string]string{"data.txt": "alpha\n", "sub/keep.txt": "k\n"})
			gitIn(t, repo, "init", "-q")
			c.add(t, repo)
			if c.name != "submodule" {
				gitIn(t, repo, "add", "-A")
			} else {
				gitIn(t, repo, "add", "-A")
				gitIn(t, repo, "update-index", "--add", "--cacheinfo", "160000,e69de29bb2d1d6434b8b29ae775ad8c2e48c5391,mod")
			}
			gitIn(t, repo, "commit", "-q", "-m", "one")
			watched := []string{repo, filepath.Join(repo, "data.txt"), filepath.Join(repo, "sub"), filepath.Join(repo, "sub", "keep.txt")}
			mtimes := func() []time.Time {
				var got []time.Time
				for _, p := range watched {
					st, err := os.Stat(p)
					if err != nil {
						t.Fatal(err)
					}
					got = append(got, st.ModTime())
				}
				return got
			}
			before := mtimes()
			var out strings.Builder
			err = pinTimes(&out, repo)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got error %v, want one containing %q", err, c.want)
			}
			if after := mtimes(); !slices.Equal(after, before) {
				t.Fatalf("a refused run changed times: %v, then %v", before, after)
			}
		})
	}
}
