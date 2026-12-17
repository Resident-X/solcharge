package main

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The toolchain's test cache judges each file a test opens by its size, mode
// and modification time, and each directory a test lists by its entries'
// names and stats, so a fresh checkout's new times make every test that reads
// repository files miss the cache (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY).
// pin-times gives a checkout times that depend on content alone. Only CI runs
// it: the check round never does, so a developer's tree is never rewritten.

// pinEpoch is the fixed past instant file times count from, never the run's
// own time: 1990-01-01 UTC. A file's time is this plus up to 2^28 seconds
// (about 8.5 years, so no later than 1998), always years before any run and
// far beyond the toolchain's 2-second recent-modification cutoff.
var pinEpoch = time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC)

// pinDirTime is the one time every directory is pinned to. A directory's
// content change still moves the toolchain's hash through its entries' names
// and stats, so a fixed time hides nothing.
var pinDirTime = pinEpoch

// pinFileTime derives a file's time from its git blob hash: 28 bits of
// seconds and 30 bits of nanoseconds, 58 bits in all, so two contents of equal
// size practically never share a time.
func pinFileTime(blob string) (time.Time, error) {
	raw, err := hex.DecodeString(blob)
	if err != nil || len(raw) < 8 {
		return time.Time{}, fmt.Errorf("blob hash %q is not a hash", blob)
	}
	var h uint64
	for _, b := range raw[:8] {
		h = h<<8 | uint64(b)
	}
	secs := int64(h >> 36)
	nanos := int64(h>>6) & (1<<30 - 1) % 1_000_000_000
	return pinEpoch.Add(time.Duration(secs)*time.Second + time.Duration(nanos)), nil
}

// pinTimes pins the checkout at dir: each tracked file's time from its
// content hash, then git's index refreshed so no later git command rewrites
// it and moves .git's time, then every directory (.git itself and untracked
// ones such as .tools included, .git's own contents not walked) to one time,
// the root last. It refuses a tracked symlink or submodule before changing
// anything.
func pinTimes(w io.Writer, dir string) error {
	out, err := gitOutput(dir, "ls-files", "-s", "-z")
	if err != nil {
		return err
	}
	type tracked struct {
		path string
		at   time.Time
	}
	var files []tracked
	for _, rec := range strings.Split(out, "\x00") {
		if rec == "" {
			continue
		}
		meta, path, ok := strings.Cut(rec, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 3 {
			return fmt.Errorf("pin-times: unreadable index entry %q", rec)
		}
		switch f[0] {
		case "120000":
			return fmt.Errorf("pin-times: %s is a tracked symlink, which it refuses (a link's target is outside its own time)", path)
		case "160000":
			return fmt.Errorf("pin-times: %s is a submodule, which it refuses", path)
		}
		at, err := pinFileTime(f[1])
		if err != nil {
			return fmt.Errorf("pin-times: %s: %v", path, err)
		}
		files = append(files, tracked{path, at})
	}
	for _, f := range files {
		if err := os.Chtimes(filepath.Join(dir, f.path), f.at, f.at); err != nil {
			return fmt.Errorf("pin-times: %v", err)
		}
	}
	if _, err := gitOutput(dir, "update-index", "--refresh"); err != nil {
		return err
	}
	var dirs []string
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			if d.Name() == ".git" {
				return fs.SkipDir
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("pin-times: %v", err)
	}
	// Deepest first, the root last.
	sort.SliceStable(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, d := range dirs {
		if err := os.Chtimes(d, pinDirTime, pinDirTime); err != nil {
			return fmt.Errorf("pin-times: %v", err)
		}
	}
	sayf(w, "pinned the times of %d tracked files and %d directories\n", len(files), len(dirs))
	return nil
}

// gitOutput runs git in dir without optional locks, so a read never rewrites
// the index and moves .git's time.
func gitOutput(dir string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("pin-times: git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
