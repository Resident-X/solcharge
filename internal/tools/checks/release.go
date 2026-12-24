package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// Plan is what a release would publish: the commit the latest green full run
// verified, the version it takes and the notes listing what changed since the
// previous release (REQ-RELEASE-001.C1, REQ-RELEASE-001.C2,
// DEC-RELEASE-ON-DEMAND-FROM-MAIN).
type Plan struct {
	Commit  string
	Version string
	Notes   string
}

// releaseTag matches a release version in canonical form (each number is 0 or
// has no leading zero, so it renders back as the tag it came from); any other
// tag is ignored.
var releaseTag = regexp.MustCompile(`^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$`)

type semver struct{ major, minor, patch int }

func (v semver) String() string { return fmt.Sprintf("v%d.%d.%d", v.major, v.minor, v.patch) }

func (v semver) less(o semver) bool {
	if v.major != o.major {
		return v.major < o.major
	}
	if v.minor != o.minor {
		return v.minor < o.minor
	}
	return v.patch < o.patch
}

// step moves a version by the requested step; the first release is v0.1.0
// whatever the step.
func (v semver) step(s string) semver {
	switch s {
	case "major":
		return semver{v.major + 1, 0, 0}
	case "minor":
		return semver{v.major, v.minor + 1, 0}
	}
	return semver{v.major, v.minor, v.patch + 1}
}

// PlanRelease decides what a release publishes, or refuses with the reason.
// It releases the commit the latest full run of main verified when that run
// is green and that commit is start, the commit the release was started from,
// so the platform's provenance names the commit built
// (DEC-RELEASE-ON-DEMAND-FROM-MAIN, REQ-RELEASE-001.C3). It steps the highest release tag by step, and lists the pull
// requests merged since that tag from the first-parent history. It runs no
// tests: gh and git are injected and everything else is data.
func PlanRelease(gh Gh, git gitRunner, workflow, step, start string) (Plan, error) {
	switch step {
	case "patch", "minor", "major":
	default:
		return Plan{}, fmt.Errorf("the step must be patch, minor or major, got %q", step)
	}
	run, lines := latestFullRun(gh, workflow)
	if lines != nil {
		return Plan{}, fmt.Errorf("no verified commit to release: the full run's verdict is %s (%s)", lines[0], lines[1])
	}
	if run.Conclusion != "success" {
		return Plan{}, fmt.Errorf("the latest full run is red, not green: %s (%s); fix it or start a new full run first", run.URL, run.started())
	}
	if run.HeadSha == "" {
		return Plan{}, fmt.Errorf("the latest green full run %s names no commit it verified", run.URL)
	}
	sha := run.HeadSha
	if sha != start {
		return Plan{}, fmt.Errorf("the latest green full run %s verified %s, not %s, the commit this release was started from; start a full run of main and release before the next merge", run.URL, sha, start)
	}

	tags, err := git("tag", "--list")
	if err != nil {
		return Plan{}, fmt.Errorf("cannot read the tags: %v", err)
	}
	var prev semver
	havePrev := false
	for _, t := range strings.Fields(tags) {
		m := releaseTag.FindStringSubmatch(t)
		if m == nil {
			continue
		}
		v, ok := parseVersion(m)
		if !ok {
			continue // a number out of range is not a release version
		}
		if !havePrev || prev.less(v) {
			prev, havePrev = v, true
		}
	}

	next := semver{0, 1, 0}
	rng := sha
	if havePrev {
		next = prev.step(step)
		out, err := git("rev-list", "-n", "1", prev.String())
		if err != nil {
			return Plan{}, fmt.Errorf("cannot read the previous release %s: %v", prev, err)
		}
		prevCommit := strings.TrimSpace(out)
		// The verified commit being the previous release's commit, or older, means
		// nothing has merged since.
		if _, err := git("merge-base", "--is-ancestor", sha, prevCommit); err == nil {
			return Plan{}, fmt.Errorf("nothing has merged since the previous release %s: the verified commit %s is already in it", prev, short(sha))
		}
		chain, err := git("rev-list", "--first-parent", sha)
		if err != nil {
			return Plan{}, fmt.Errorf("cannot read the history of %s: %v", short(sha), err)
		}
		if !containsLine(chain, prevCommit) {
			return Plan{}, fmt.Errorf("the previous release %s is not in main's first-parent history of %s", prev, short(sha))
		}
		rng = prev.String() + ".." + sha
	}
	log, err := git("log", "--first-parent", "--format=%s", rng)
	if err != nil {
		return Plan{}, fmt.Errorf("cannot read the merged pull requests: %v", err)
	}
	notes, listed, unnumbered := ReleaseNotes(log)
	if listed == 0 {
		// Under DEC-MERGE-COMMITS-ONLY the number comes only from the merge-commit title the
		// repository setting writes, so a range listing nothing is not published as empty notes.
		return Plan{}, fmt.Errorf("the range %s lists no pull request: %d of its first-parent commits carry no pull request number at the end of their titles; the repository's merge-commit title setting is the likely cause (expected the pull request title)", rng, unnumbered)
	}
	return Plan{Commit: sha, Version: next.String(), Notes: notes}, nil
}

var prNumber = regexp.MustCompile(`\(#(\d+)\)\s*$`)
var conventionalType = regexp.MustCompile(`^([A-Za-z]+)(\([^)]*\))?!?:`)

// ReleaseNotes lists the pull requests in a first-parent log (one subject per
// line, newest first), grouped as features, fixes and other, each with its
// number. A subject with no pull request number is left out, and one with no
// conventional type is listed under other (REQ-RELEASE-001.C1). It also returns
// how many pull requests it listed and how many non-blank subjects it left out
// for carrying no number, so a caller can refuse an empty result.
func ReleaseNotes(log string) (notes string, listed, unnumbered int) {
	groups := []struct {
		heading string
		items   []string
	}{{"Features", nil}, {"Fixes", nil}, {"Other changes", nil}}
	for _, line := range strings.Split(log, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		m := prNumber.FindStringSubmatch(line)
		if m == nil {
			unnumbered++
			continue
		}
		listed++
		title := strings.TrimSpace(strings.TrimSuffix(line, m[0]))
		g := 2
		if t := conventionalType.FindStringSubmatch(title); t != nil {
			switch strings.ToLower(t[1]) {
			case "feat":
				g = 0
			case "fix":
				g = 1
			}
		}
		groups[g].items = append(groups[g].items, "- "+title+" (#"+m[1]+")")
	}
	var b strings.Builder
	for _, g := range groups {
		if len(g.items) == 0 {
			continue
		}
		b.WriteString("## " + g.heading + "\n\n" + strings.Join(g.items, "\n") + "\n\n")
	}
	return strings.TrimRight(b.String(), "\n") + "\n", listed, unnumbered
}

// parseVersion reads the three numbers of a release tag match; a number that
// does not fit an int means the tag is not a release version.
func parseVersion(m []string) (semver, bool) {
	var n [3]int
	for i := range n {
		v, err := strconv.Atoi(m[i+1])
		if err != nil {
			return semver{}, false
		}
		n[i] = v
	}
	return semver{n[0], n[1], n[2]}, true
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func containsLine(list, want string) bool {
	for _, l := range strings.Split(list, "\n") {
		if strings.TrimSpace(l) == want {
			return true
		}
	}
	return false
}

// releaseCmd runs `checks release`: on success it prints "ok", the commit and
// the version, and writes the notes to the -notes file; on a refusal it prints
// "refused" and the reason and exits 1.
func releaseCmd(args []string, gh Gh, git gitRunner, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("release", flag.ContinueOnError)
	fs.SetOutput(stderr)
	workflow := fs.String("workflow", "", "the full run's workflow file name (required)")
	step := fs.String("step", "", "the version step: patch, minor or major (required)")
	start := fs.String("start", "", "the full SHA of the commit the release was started from (required)")
	notes := fs.String("notes", "", "the file to write the release notes to (required)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := noArgs(fs); err != nil {
		sayln(stderr, "checks release:", err)
		return 2
	}
	if err := required(fs, "workflow", "step", "start", "notes"); err != nil {
		sayln(stderr, "checks release:", err)
		return 2
	}
	plan, err := PlanRelease(gh, git, *workflow, *step, *start)
	if err != nil {
		sayln(stdout, "refused")
		sayln(stdout, err.Error())
		return 1
	}
	if err := os.WriteFile(*notes, []byte(plan.Notes), 0o644); err != nil {
		sayln(stderr, "checks release:", err)
		return 1
	}
	sayln(stdout, "ok")
	sayln(stdout, "commit="+plan.Commit)
	sayln(stdout, "version="+plan.Version)
	return 0
}
