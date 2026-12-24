package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// releaseGit answers git from a fixture history: the tags, the commit each
// release tag names, the first-parent chain of the verified commit, the
// commits that are ancestors of the previous release's commit, and the log.
type releaseGit struct {
	tags      string
	tagCommit map[string]string
	chain     string
	ancestors map[string]bool // "sha" is in the previous release's history
	log       string
	asked     []string
}

func (g *releaseGit) run(args ...string) (string, error) {
	k := strings.Join(args, " ")
	g.asked = append(g.asked, k)
	switch {
	case k == "tag --list":
		return g.tags, nil
	case strings.HasPrefix(k, "rev-list -n 1 "):
		c, ok := g.tagCommit[strings.TrimPrefix(k, "rev-list -n 1 ")]
		if !ok {
			return "", errors.New("unknown tag")
		}
		return c + "\n", nil
	case strings.HasPrefix(k, "merge-base --is-ancestor "):
		if g.ancestors[strings.Fields(k)[2]] {
			return "", nil
		}
		return "", errors.New("exit status 1")
	case strings.HasPrefix(k, "rev-list --first-parent "):
		return g.chain, nil
	case strings.HasPrefix(k, "log --first-parent --format=%s "):
		return g.log, nil
	}
	return "", errors.New("unexpected git " + k)
}

func runJSON(id, conclusion, event, branch, sha string) string {
	return `{"databaseId":` + id + `,"conclusion":"` + conclusion + `","url":"u` + id + `","event":"` + event + `","headBranch":"` + branch + `","headSha":"` + sha + `"}`
}

func runs(rs ...string) *fakeGh { return &fakeGh{list: "[" + strings.Join(rs, ",") + "]"} }

// afterV123 is a history where v1.2.3 is at c3 and the verified commit is c5.
func afterV123() *releaseGit {
	return &releaseGit{
		tags:      "v1.2.3\nv1.2.0\nv0.9.0\n",
		tagCommit: map[string]string{"v1.2.3": "c3"},
		chain:     "c5\nc4\nc3\nc2\nc1\n",
		log:       "feat(x): add x (#5)\nfix: repair y (#4)\n",
	}
}

// REQ-RELEASE-001.C2: a release takes the commit the latest green full run
// verified and refuses with the reason when the latest run failed (even after a
// green one) or there is none.
func TestReleaseTakesTheVerifiedCommit(t *testing.T) {
	green := runJSON("7", "success", "schedule", "main", "c5")
	cases := []struct {
		name    string
		gh      *fakeGh
		want    string
		refusal string
	}{
		{"a green run of the start commit", runs(green), "c5", ""},
		{"a cancelled newer run is passed over", runs(runJSON("8", "cancelled", "workflow_dispatch", "main", "c9"), green), "c5", ""},
		{"a run of another branch never counts", runs(runJSON("8", "success", "workflow_dispatch", "fix", "c9"), green), "c5", ""},
		{"failed run newer than a green one", runs(runJSON("9", "failure", "schedule", "main", "c6"), green), "", "red"},
		{"timed out run", runs(runJSON("9", "timed_out", "schedule", "main", "c6")), "", "red"},
		{"no run", runs(), "", "none"},
		{"runs unreadable", &fakeGh{list: "<html>"}, "", "unknown"},
		{"workflow not on main", &fakeGh{listErr: errors.New("workflow daily.yml not found on the default branch")}, "", "none"},
		{"green run naming no commit", runs(runJSON("7", "success", "schedule", "main", "")), "", "names no commit"},
	}
	for _, c := range cases {
		p, err := PlanRelease(c.gh.run, afterV123().run, "daily.yml", "patch", "c5")
		if c.refusal != "" {
			if err == nil || !strings.Contains(err.Error(), c.refusal) {
				t.Errorf("%s: %+v, %v; want a refusal naming %q", c.name, p, err, c.refusal)
			}
			continue
		}
		if err != nil || p.Commit != c.want {
			t.Errorf("%s: %+v, %v; want commit %s", c.name, p, err, c.want)
		}
	}
}

// REQ-RELEASE-001.C1: the next version is the highest earlier release
// version stepped by the requested step; the first release is v0.1.0 whatever
// the step; tags that are not release versions are ignored and the highest is
// by number, not by text.
func TestReleaseVersionSteps(t *testing.T) {
	green := runs(runJSON("7", "success", "schedule", "main", "c5"))
	for step, want := range map[string]string{"patch": "v1.2.4", "minor": "v1.3.0", "major": "v2.0.0"} {
		p, err := PlanRelease(green.run, afterV123().run, "daily.yml", step, "c5")
		if err != nil || p.Version != want {
			t.Errorf("%s: %q, %v; want %s", step, p.Version, err, want)
		}
	}
	for _, step := range []string{"patch", "minor", "major"} {
		g := &releaseGit{tags: "", log: "feat: a (#1)\n"}
		p, err := PlanRelease(green.run, g.run, "daily.yml", step, "c5")
		if err != nil || p.Version != "v0.1.0" {
			t.Errorf("first release, %s: %q, %v; want v0.1.0", step, p.Version, err)
		}
	}
	// Tags that are not release versions are ignored; v0.10.0 is above v0.9.0.
	g := afterV123()
	// REQ-RELEASE-001.C1: a number out of int range is not a release version.
	g.tags = "v0.9.0\nv0.10.0\nv1.0\nv2.0.0-rc1\nlatest\n1.5.0\nv1.2.3.4\nv9.9.9x\nv99999999999999999999.0.0\nv1.99999999999999999999.0\n"
	g.tagCommit = map[string]string{"v0.10.0": "c3"}
	p, err := PlanRelease(green.run, g.run, "daily.yml", "patch", "c5")
	if err != nil || p.Version != "v0.10.1" {
		t.Errorf("tags that are not releases: %q, %v; want v0.10.1", p.Version, err)
	}
	// Only non-release tags: the first release.
	g = &releaseGit{tags: "latest\nv1.0\n", log: "fix: a (#1)\n"}
	if p, err := PlanRelease(green.run, g.run, "daily.yml", "major", "c5"); err != nil || p.Version != "v0.1.0" {
		t.Errorf("only non-release tags: %q, %v; want v0.1.0", p.Version, err)
	}
	// REQ-RELEASE-001.C1: a tag with a leading zero is not a release version
	// (it would render as a different tag); canonical and all-zero tags count.
	g = &releaseGit{tags: "v01.2.3\nv1.02.3\nv1.2.03\nv0.0.0\n", tagCommit: map[string]string{"v0.0.0": "c3"}, chain: "c5\nc4\nc3\nc2\nc1\n", log: "fix: a (#1)\n"}
	if p, err := PlanRelease(green.run, g.run, "daily.yml", "patch", "c5"); err != nil || p.Version != "v0.0.1" {
		t.Errorf("leading-zero tags ignored, v0.0.0 kept: %q, %v; want v0.0.1", p.Version, err)
	}
	g.tags = "v01.2.3\nv1.02.3\nv1.2.03\n"
	if p, err := PlanRelease(green.run, g.run, "daily.yml", "patch", "c5"); err != nil || p.Version != "v0.1.0" {
		t.Errorf("only leading-zero tags: %q, %v; want the first release v0.1.0", p.Version, err)
	}
	if _, err := PlanRelease(green.run, afterV123().run, "daily.yml", "huge", "c5"); err == nil {
		t.Error("an unknown step was accepted")
	}
}

// REQ-RELEASE-001.C1: a release is refused when nothing has merged since the
// previous release (the verified commit is that release's commit or older)
// and when the previous release is not in main's first-parent history; one
// merge after the previous release is enough.
func TestReleaseRefusals(t *testing.T) {
	green := runs(runJSON("7", "success", "schedule", "main", "c5"))
	cases := []struct {
		name    string
		mutate  func(*releaseGit)
		refusal string
	}{
		{"verified commit is the previous release's commit", func(g *releaseGit) {
			g.tagCommit["v1.2.3"] = "c5"
			g.ancestors = map[string]bool{"c5": true}
		}, "nothing has merged"},
		{"verified commit is older than the previous release", func(g *releaseGit) {
			g.tagCommit["v1.2.3"] = "c8"
			g.ancestors = map[string]bool{"c5": true}
		}, "nothing has merged"},
		{"previous release is on a side branch", func(g *releaseGit) { g.tagCommit["v1.2.3"] = "s1" }, "first-parent history"},
		{"previous release tag names no commit", func(g *releaseGit) { delete(g.tagCommit, "v1.2.3") }, "cannot read the previous release"},
		{"one merge after the previous release releases", func(g *releaseGit) {
			g.tagCommit["v1.2.3"] = "c4"
			g.ancestors = map[string]bool{"c4": true, "c3": true} // c5 is not in c4's history
			g.log = "fix: one (#9)\n"
		}, ""},
		{"verified commit is an ancestor of the previous release", func(g *releaseGit) {
			g.tagCommit["v1.2.3"] = "c4"
			g.ancestors = map[string]bool{"c5": true}
		}, "nothing has merged"},
	}
	for _, c := range cases {
		g := afterV123()
		c.mutate(g)
		p, err := PlanRelease(green.run, g.run, "daily.yml", "patch", "c5")
		if c.refusal == "" {
			if err != nil || p.Version != "v1.2.4" {
				t.Errorf("%s: %+v, %v", c.name, p, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.refusal) {
			t.Errorf("%s: %+v, %v; want a refusal naming %q", c.name, p, err, c.refusal)
		}
	}
}

// REQ-RELEASE-001.C1: the notes hold exactly the pull requests merged since the
// previous release, from the first-parent history, each once with its number,
// grouped as features, fixes and other; a commit with no pull request number
// is left out and an untyped title is listed under other.
func TestReleaseNotes(t *testing.T) {
	green := runs(runJSON("7", "success", "schedule", "main", "c5"))
	g := afterV123()
	g.log = strings.Join([]string{
		"feat(core): add the thing (#12)",
		"fix(mqtt)!: stop the leak (#11)",
		"docs: tidy the guide (#10)",
		"Tidy the readme (#9)",
		"chore(deps): bump (#8)",
		"feat: second feature (#7)",
		"Placeholder README",
		"",
	}, "\n")
	p, err := PlanRelease(green.run, g.run, "daily.yml", "patch", "c5")
	if err != nil {
		t.Fatal(err)
	}
	want := "## Features\n\n- feat(core): add the thing (#12)\n- feat: second feature (#7)\n\n" +
		"## Fixes\n\n- fix(mqtt)!: stop the leak (#11)\n\n" +
		"## Other changes\n\n- docs: tidy the guide (#10)\n- Tidy the readme (#9)\n- chore(deps): bump (#8)\n"
	if p.Notes != want {
		t.Errorf("notes:\n%s\nwant:\n%s", p.Notes, want)
	}
	// The log is first-parent only and bounded by the previous release and the released commit.
	if last := g.asked[len(g.asked)-1]; last != "log --first-parent --format=%s v1.2.3..c5" {
		t.Errorf("history read as %q", last)
	}
	// The first release lists the whole first-parent history up to the commit.
	g = &releaseGit{log: "feat: a (#2)\nPlaceholder README\n"}
	p, err = PlanRelease(green.run, g.run, "daily.yml", "patch", "c5")
	if err != nil || p.Notes != "## Features\n\n- feat: a (#2)\n" {
		t.Errorf("first release notes %q, %v", p.Notes, err)
	}
	if last := g.asked[len(g.asked)-1]; last != "log --first-parent --format=%s c5" {
		t.Errorf("first release history read as %q", last)
	}
	// A title that merely mentions a number inside, or a type word, is not mis-grouped.
	if n, _, _ := ReleaseNotes("prefix: mentions (#3) mid title\nfeature flags (#4)\n"); strings.Contains(n, "#3") || strings.Contains(n, "Features") {
		t.Errorf("mis-grouped notes %q", n)
	}
}

// REQ-RELEASE-001.C1: the subcommand prints the commit and version on success,
// writes the notes to the file, and prints a refusal with exit 1.
func TestReleaseCommand(t *testing.T) {
	dir := t.TempDir()
	notes := filepath.Join(dir, "notes.md")
	green := runs(runJSON("7", "success", "schedule", "main", "c5"))
	var out, errb strings.Builder
	code := releaseCmd([]string{"-workflow", "daily.yml", "-step", "minor", "-start", "c5", "-notes", notes}, green.run, afterV123().run, &out, &errb)
	if code != 0 || out.String() != "ok\ncommit=c5\nversion=v1.3.0\n" {
		t.Fatalf("code %d out %q err %q", code, out.String(), errb.String())
	}
	if b, _ := os.ReadFile(notes); !strings.Contains(string(b), "add x (#5)") {
		t.Errorf("notes file %q", b)
	}
	out.Reset()
	red := runs(runJSON("9", "failure", "schedule", "main", "c5"))
	if code := releaseCmd([]string{"-workflow", "daily.yml", "-step", "minor", "-start", "c5", "-notes", notes}, red.run, afterV123().run, &out, &errb); code != 1 || !strings.HasPrefix(out.String(), "refused\n") {
		t.Errorf("red: code %d out %q", code, out.String())
	}
	if code := releaseCmd([]string{"-step", "minor"}, green.run, afterV123().run, &out, &errb); code != 2 {
		t.Errorf("missing flags: code %d", code)
	}
	// Without the start commit the command is a usage error, whatever else it is given.
	errb.Reset()
	if code := releaseCmd([]string{"-workflow", "daily.yml", "-step", "minor", "-notes", notes}, green.run, afterV123().run, &out, &errb); code != 2 || !strings.Contains(errb.String(), "start") {
		t.Errorf("missing -start: code %d err %q", code, errb.String())
	}
	// The command judges the start commit it is given.
	out.Reset()
	if code := releaseCmd([]string{"-workflow", "daily.yml", "-step", "minor", "-start", "c6", "-notes", notes}, green.run, afterV123().run, &out, &errb); code != 1 || !strings.HasPrefix(out.String(), "refused\n") || !strings.Contains(out.String(), "verified c5, not c6") {
		t.Errorf("another start commit: code %d out %q", code, out.String())
	}
}

// REQ-RELEASE-001.C3, DEC-RELEASE-ON-DEMAND-FROM-MAIN: against a real
// repository, a verified commit equal to the start commit releases; one exactly
// one commit behind it is refused, naming both commits.
func TestReleaseRefusesAVerifiedCommitOtherThanTheStart(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	dir := t.TempDir()
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.invalid")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	inDir := func(a ...string) (string, error) { return runGit(append([]string{"-C", dir}, a...)...) }
	git := func(args ...string) string {
		t.Helper()
		out, err := inDir(args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "feat: first (#1)")
	behind := git("rev-parse", "HEAD")
	git("commit", "-q", "--allow-empty", "-m", "fix: second (#2)")
	tip := git("rev-parse", "HEAD")
	plan := func(verified, start string) (Plan, error) {
		return PlanRelease(runs(runJSON("7", "success", "schedule", "main", verified)).run, inDir, "daily.yml", "patch", start)
	}
	if p, err := plan(tip, tip); err != nil || p.Commit != tip {
		t.Errorf("verified commit is the start commit: %+v, %v", p, err)
	}
	for _, c := range []struct{ name, verified, start string }{
		{"one commit behind the start", behind, tip},
		{"ahead of the start", tip, behind},
		{"a shortened start commit", tip, tip[:12]},
	} {
		p, err := plan(c.verified, c.start)
		if err == nil || !strings.Contains(err.Error(), c.verified) || !strings.Contains(err.Error(), "not "+c.start+",") {
			t.Errorf("%s: %+v, %v; want a refusal naming %s and %s", c.name, p, err, c.verified, c.start)
		}
	}
}

func readWorkflow(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", workflowDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// REQ-RELEASE-001.C2, DEC-RELEASE-ON-DEMAND-FROM-MAIN: the full verification
// checks out the commit that triggered it, never the branch head when the job
// starts: the daily caller passes github.sha as the ref, and the shared
// workflow checks out exactly the ref it is given.
func TestFullVerificationChecksOutTheTriggeringCommit(t *testing.T) {
	daily := readWorkflow(t, "daily.yml")
	refs := regexp.MustCompile(`(?m)^\s+ref:\s*(.*)$`).FindAllStringSubmatch(daily, -1)
	if len(refs) != 1 || strings.TrimSpace(refs[0][1]) != "${{ github.sha }}" {
		t.Errorf("daily.yml refs %q, want exactly one, ${{ github.sha }}", refs)
	}
	if !strings.Contains(daily, "uses: ./.github/workflows/checks.yml") || !strings.Contains(daily, "task: check:full") {
		t.Error("daily.yml no longer runs the shared full verification")
	}
	checks := readWorkflow(t, "checks.yml")
	i := strings.Index(checks, "uses: actions/checkout@")
	if i < 0 {
		t.Fatal("checks.yml has no checkout")
	}
	step := checks[i:]
	if j := strings.Index(step, "- uses:"); j > 0 {
		step = step[:j]
	}
	if !strings.Contains(step, "ref: ${{ inputs.ref }}") {
		t.Errorf("the shared checkout does not take the caller's ref:\n%s", step)
	}
}

// REQ-RELEASE-001.C1: against a real repository, the production git runner
// answers the planning as the fixtures assume: the notes list the pull requests
// merged by first-parent, not the commits inside their branches, bounded by the
// previous release tag; and a verified commit that is the tag is refused.
func TestReleasePlanAgainstARealRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	dir := t.TempDir()
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.invalid")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	git := func(args ...string) string {
		t.Helper()
		out, err := runGit(append([]string{"-C", dir}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	// merge lands a branch of two commits on main with a merge commit titled as a pull request.
	merge := func(n, title string) {
		git("checkout", "-q", "-b", "b"+n)
		git("commit", "-q", "--allow-empty", "-m", "wip one (#"+n+"0)")
		git("commit", "-q", "--allow-empty", "-m", "wip two (#"+n+"1)")
		git("checkout", "-q", "main")
		git("merge", "-q", "--no-ff", "-m", title+" (#"+n+")", "b"+n)
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "Placeholder")
	merge("1", "feat: first")
	git("tag", "v0.1.0")
	merge("2", "fix: second")
	merge("3", "feat: third")
	head := git("rev-parse", "HEAD")
	run := runs(runJSON("7", "success", "schedule", "main", head))
	p, err := PlanRelease(run.run, func(a ...string) (string, error) { return runGit(append([]string{"-C", dir}, a...)...) }, "daily.yml", "minor", head)
	if err != nil || p.Version != "v0.2.0" || p.Commit != head {
		t.Fatalf("%+v, %v", p, err)
	}
	want := "## Features\n\n- feat: third (#3)\n\n## Fixes\n\n- fix: second (#2)\n"
	if p.Notes != want {
		t.Errorf("notes %q, want %q", p.Notes, want)
	}
	// A tag on a commit reachable only through a merge's second parent is not in
	// main's first-parent history, so it cannot be the previous release.
	git("tag", "v0.5.0", "b3~1")
	if _, err := PlanRelease(run.run, func(a ...string) (string, error) { return runGit(append([]string{"-C", dir}, a...)...) }, "daily.yml", "patch", head); err == nil || !strings.Contains(err.Error(), "first-parent history") {
		t.Errorf("tag on a side-branch commit: %v", err)
	}
	git("tag", "-d", "v0.5.0")
	// The verified commit being the tagged one: nothing has merged since.
	tagged := git("rev-parse", "v0.1.0^{commit}")
	same := runs(runJSON("8", "success", "schedule", "main", tagged))
	if _, err := PlanRelease(same.run, func(a ...string) (string, error) { return runGit(append([]string{"-C", dir}, a...)...) }, "daily.yml", "patch", tagged); err == nil || !strings.Contains(err.Error(), "nothing has merged") {
		t.Errorf("verified commit equal to the release: %v", err)
	}
}

// REQ-RELEASE-001.C1, DEC-MERGE-COMMITS-ONLY, DEC-RELEASE-ON-DEMAND-FROM-MAIN: against a
// real repository, a range whose first-parent merges carry no number at the end of their
// titles (including the platform's other title form) is refused with that reason instead
// of publishing empty notes; one numbered merge among them releases and lists only it.
func TestReleaseRefusesARangeListingNoPullRequest(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	dir := t.TempDir()
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.invalid")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	git := func(args ...string) string {
		t.Helper()
		out, err := runGit(append([]string{"-C", dir}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	merge := func(branch, title string) {
		git("checkout", "-q", "-b", branch)
		git("commit", "-q", "--allow-empty", "-m", "wip on "+branch)
		git("checkout", "-q", "main")
		git("merge", "-q", "--no-ff", "-m", title, branch)
	}
	plan := func() (Plan, error) {
		head := git("rev-parse", "HEAD")
		run := runs(runJSON("7", "success", "schedule", "main", head))
		return PlanRelease(run.run, func(a ...string) (string, error) { return runGit(append([]string{"-C", dir}, a...)...) }, "daily.yml", "minor", head)
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "Placeholder")
	merge("b0", "feat: first (#1)")
	git("tag", "v0.1.0")
	// Positive: every merge in the range is titled the platform's other way.
	merge("b1", "Merge pull request #2 from example/branch")
	merge("b2", "Merge pull request #3 from example/other")
	if _, err := plan(); err == nil || !strings.Contains(err.Error(), "lists no pull request") || !strings.Contains(err.Error(), "2 of its first-parent commits") || !strings.Contains(err.Error(), "merge-commit title setting") {
		t.Errorf("all unnumbered: %v", err)
	}
	// Near-miss: one numbered merge among them releases and lists it.
	merge("b3", "fix: third (#4)")
	p, err := plan()
	if err != nil || p.Notes != "## Fixes\n\n- fix: third (#4)\n" {
		t.Errorf("one numbered: %q, %v", p.Notes, err)
	}
	// Boundary: exactly one numbered and one unnumbered merge releases, listing only the numbered one.
	git("tag", "v0.2.0")
	merge("b4", "Merge pull request #5 from example/branch")
	merge("b5", "feat: fifth (#6)")
	p, err = plan()
	if err != nil || p.Notes != "## Features\n\n- feat: fifth (#6)\n" {
		t.Errorf("one numbered, one unnumbered: %q, %v", p.Notes, err)
	}
	// The first release over a history whose only first-parent commit is unnumbered has nothing to list.
	fresh := &releaseGit{tags: "", log: "Placeholder\n"}
	if _, err := PlanRelease(runs(runJSON("7", "success", "schedule", "main", "c5")).run, fresh.run, "daily.yml", "patch", "c5"); err == nil || !strings.Contains(err.Error(), "1 of its first-parent commits") {
		t.Errorf("first commit only: %v", err)
	}
}
