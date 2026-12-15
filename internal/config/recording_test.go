package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/device"
)

func recordingConfig(t *testing.T, section string) (*Installation, Report) {
	t.Helper()
	return Parse([]byte(validFile+section), device.Compiled())
}

// REQ-SITE-RECORDER-001.C1, REQ-LIVE-SIMULATION-001.C6: a recording location
// inside a directory holding a version-control entry (a directory, or a file
// as a worktree has) is refused with the other problems, also when the
// location does not exist yet or is reached through a link, and the same
// location just outside it is accepted; a relative location and a retention
// that is not a whole number of days are refused; unset records nothing.
func TestRecordingLocationInsideARepositoryIsRefused(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "repo")
	worktree := filepath.Join(root, "worktree")
	outside := filepath.Join(root, "outside")
	for _, d := range []string{repo, worktree, outside, filepath.Join(repo, "sub")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: elsewhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(outside, "link")
	if err := os.Symlink(filepath.Join(repo, "sub"), link); err != nil {
		t.Fatal(err)
	}

	for name, loc := range map[string]string{
		"repository itself":         repo,
		"existing sub directory":    filepath.Join(repo, "sub"),
		"missing deep directory":    filepath.Join(repo, "sub", "a", "b"),
		"worktree with a .git file": filepath.Join(worktree, "rec"),
		"through a link":            filepath.Join(link, "rec"),
	} {
		_, rep := recordingConfig(t, "recording:\n  location: "+loc+"\n")
		if len(rep) != 1 || !strings.Contains(rep.Error(), "recording.location") || !strings.Contains(rep.Error(), "inside a repository") {
			t.Errorf("%s: report %v, want one problem naming recording.location inside a repository", name, rep)
		}
	}
	for name, loc := range map[string]string{
		"just outside":              outside,
		"missing under outside":     filepath.Join(outside, "days", "x"),
		"sibling of the repository": filepath.Join(root, "recordings"),
	} {
		in, rep := recordingConfig(t, "recording:\n  location: "+loc+"\n  retention_days: 30\n")
		if len(rep) != 0 {
			t.Fatalf("%s: refused: %v", name, rep)
		}
		if got := in.Recording(); got.Location != loc || got.RetentionDays != 30 {
			t.Errorf("%s: read %+v", name, got)
		}
	}

	if in, rep := recordingConfig(t, ""); len(rep) != 0 || in.Recording().Location != "" {
		t.Errorf("unset: %v %+v, want nothing recorded", rep, in.Recording())
	}
	for _, bad := range []string{
		"recording:\n  location: relative/dir\n",
		"recording:\n  location: " + outside + "\n  retention_days: 0\n",
		"recording:\n  location: " + outside + "\n  retention_days: 1.5\n",
		"recording:\n  location: " + outside + "\n  keep: 3\n",
		"recording:\n  retention_days: 3\n",
	} {
		if _, rep := recordingConfig(t, bad); len(rep) == 0 {
			t.Errorf("accepted %q", bad)
		}
	}
}
