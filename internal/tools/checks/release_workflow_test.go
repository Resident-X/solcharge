package main

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const (
	releaseWorkflow = "release.yml"
	releaseBuild    = "release-build.yml"
)

// The jobs that plan, sign and publish a release, each as the whole value it
// parses to, action versions apart. Judging what their shell text does is not
// attempted: any edit to them fails until it is made here too.
const (
	planRun = `go run ./internal/tools/checks release -workflow daily.yml -step "$STEP" -start "$GITHUB_SHA" -notes "$RUNNER_TEMP/notes.md" | tee "$RUNNER_TEMP/plan.txt"`

	planJob = `
runs-on: ubuntu-24.04
timeout-minutes: 10
permissions:
  contents: read
  actions: read
outputs:
  version: ${{ steps.plan.outputs.version }}
steps:
  - name: Refuse unless started from main
    env:
      REF: ${{ github.ref }}
    run: |
      if [ "$REF" != "refs/heads/main" ]; then
        echo "a release starts only from main, not $REF; nothing was published" >&2
        exit 1
      fi
  - uses: actions/checkout
    with:
      fetch-depth: 0
      persist-credentials: false
  - uses: actions/setup-go
    with:
      go-version-file: go.mod
      cache: false
  - name: Plan the release
    id: plan
    env:
      GH_TOKEN: ${{ github.token }}
      GH_REPO: ${{ github.repository }}
      STEP: ${{ inputs.step }}
    run: |
      set -uo pipefail
      go run ./internal/tools/checks release -workflow daily.yml -step "$STEP" -start "$GITHUB_SHA" -notes "$RUNNER_TEMP/notes.md" | tee "$RUNNER_TEMP/plan.txt"
      [ "$(head -n 1 "$RUNNER_TEMP/plan.txt")" = ok ] || exit 1
      grep -E '^version=' "$RUNNER_TEMP/plan.txt" >> "$GITHUB_OUTPUT"
  - name: Hand on the release notes
    uses: actions/upload-artifact
    with:
      name: release-notes
      path: ${{ runner.temp }}/notes.md
      if-no-files-found: error
`
	attestJob = `
needs: build
runs-on: ubuntu-24.04
timeout-minutes: 10
permissions:
  id-token: write
  attestations: write
outputs:
  archive-sha256: ${{ steps.check.outputs.archive-sha256 }}
  sums-sha256: ${{ steps.check.outputs.sums-sha256 }}
steps:
  - uses: actions/download-artifact
    with:
      name: release-files
      path: ${{ runner.temp }}/out
  - name: Check the files and take the program from the archive
    id: check
    env:
      VERSION: ${{ inputs.version }}
      ARCHIVE_SHA256: ${{ needs.build.outputs.archive-sha256 }}
      SUMS_SHA256: ${{ needs.build.outputs.sums-sha256 }}
    run: |
      set -euo pipefail
      archive="solcharge-$VERSION-linux-amd64.tar.gz"
      cd "$RUNNER_TEMP/out"
      echo "$ARCHIVE_SHA256  $archive" | sha256sum -c --strict -
      echo "$SUMS_SHA256  SHA256SUMS" | sha256sum -c --strict -
      mkdir -p "$RUNNER_TEMP/program"
      tar -xzf "$archive" -C "$RUNNER_TEMP/program" release/solcharge
      echo "archive-sha256=$(sha256sum "$archive" | cut -d ' ' -f 1)" >> "$GITHUB_OUTPUT"
      echo "sums-sha256=$(sha256sum SHA256SUMS | cut -d ' ' -f 1)" >> "$GITHUB_OUTPUT"
  - name: Attest the provenance
    uses: actions/attest
    with:
      subject-path: |
        ${{ runner.temp }}/out/solcharge-${{ inputs.version }}-linux-amd64.tar.gz
        ${{ runner.temp }}/out/SHA256SUMS
        ${{ runner.temp }}/program/release/solcharge
`
	publishJob = `
needs: attest
runs-on: ubuntu-24.04
timeout-minutes: 10
permissions:
  contents: write
steps:
  - uses: actions/download-artifact
    with:
      name: release-files
      path: ${{ runner.temp }}/out
  - uses: actions/download-artifact
    with:
      name: release-notes
      path: ${{ runner.temp }}/notes
  - name: Check the files against what was attested
    env:
      VERSION: ${{ inputs.version }}
      ARCHIVE_SHA256: ${{ needs.attest.outputs.archive-sha256 }}
      SUMS_SHA256: ${{ needs.attest.outputs.sums-sha256 }}
    run: |
      set -euo pipefail
      cd "$RUNNER_TEMP/out"
      echo "$ARCHIVE_SHA256  solcharge-$VERSION-linux-amd64.tar.gz" | sha256sum -c --strict -
      echo "$SUMS_SHA256  SHA256SUMS" | sha256sum -c --strict -
  - name: Publish the release
    env:
      GH_TOKEN: ${{ github.token }}
      GH_REPO: ${{ github.repository }}
      VERSION: ${{ inputs.version }}
    run: |
      gh release create "$VERSION" "$RUNNER_TEMP/out/solcharge-$VERSION-linux-amd64.tar.gz" "$RUNNER_TEMP/out/SHA256SUMS" \
        --target "$GITHUB_SHA" --title "$VERSION" --notes-file "$RUNNER_TEMP/notes/notes.md"
`
)

// exactly reports a job that is not the value written for it. A step's action is
// compared without its version, so a dependency update passes; that each version
// is locked to a commit is the lock test's to check.
func exactly(which string, job map[string]any, want string, report func(string, ...any)) {
	var expected map[string]any
	if err := yaml.Unmarshal([]byte(want), &expected); err != nil {
		report("the expected %s: %v", which, err)
	}
	for _, s := range steps(job) {
		if uses, ok := s["uses"].(string); ok {
			s["uses"], _, _ = strings.Cut(uses, "@")
		}
	}
	for _, k := range sortedKeys(expected) {
		if !reflect.DeepEqual(job[k], expected[k]) {
			report("%s's %s is not exactly what this test holds", which, k)
		}
	}
	for _, p := range keyProblems(which, job, sortedKeys(expected)...) {
		report("%s", p)
	}
}

// releaseProblems judges the release workflow and the reusable workflow it
// calls: the hand start, the refusals, and building, signing and publishing kept
// in separate jobs with separate authority.
func releaseProblems(files map[string][]byte) []string {
	var problems []string
	report := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }
	parse := func(name string) (workflow, map[string]any) {
		var w workflow
		var top map[string]any
		if err := yaml.Unmarshal(files[name], &w); err != nil {
			report("%s: %v", name, err)
		}
		if err := yaml.Unmarshal(files[name], &top); err != nil {
			report("%s: %v", name, err)
		}
		return w, top
	}
	caller, callerTop := parse(releaseWorkflow)
	planProblems(caller, callerTop, report)
	called, calledTop := parse(releaseBuild)
	buildProblems(called, calledTop, report)
	for _, name := range sortedKeys(files) {
		var w workflow
		if name == releaseWorkflow || yaml.Unmarshal(files[name], &w) != nil {
			continue
		}
		for id, j := range w.Jobs {
			if uses, _ := asMap(j)["uses"].(string); strings.Contains(uses, releaseBuild) {
				report("%s's job %s calls %s, which only %s may", name, id, releaseBuild, releaseWorkflow)
			}
		}
	}
	return problems
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func steps(job map[string]any) []map[string]any {
	list, _ := job["steps"].([]any)
	var out []map[string]any
	for _, s := range list {
		out = append(out, asMap(s))
	}
	return out
}

// action is the owner and repository (and path) a step uses, without the version,
// in lower case because the platform resolves it in any case.
func action(step map[string]any) string {
	uses, _ := step["uses"].(string)
	name, _, _ := strings.Cut(uses, "@")
	return strings.ToLower(name)
}

// runLines are the lines of a step's run text, trimmed.
func runLines(step map[string]any) []string {
	run, _ := step["run"].(string)
	var out []string
	for _, l := range strings.Split(run, "\n") {
		out = append(out, strings.TrimSpace(l))
	}
	return out
}

func conditional(m map[string]any) bool {
	_, ifs := m["if"]
	_, continues := m["continue-on-error"]
	return ifs || continues
}

func planProblems(w workflow, top map[string]any, report func(string, ...any)) {
	for _, p := range keyProblems("the release workflow", top, "name", "on", "concurrency", "permissions", "jobs") {
		report("%s", p)
	}
	events := triggerEvents(w.On)
	if !slices.Equal(sortedKeys(events), []string{"workflow_dispatch"}) {
		report("the release workflow starts on %q, not by hand alone", sortedKeys(events))
	}
	step := asMap(asMap(asMap(events["workflow_dispatch"])["inputs"])["step"])
	if step["type"] != "choice" || !reflect.DeepEqual(step["options"], []any{"patch", "minor", "major"}) {
		report("the step input is not the choice patch, minor, major")
	}
	if !reflect.DeepEqual(top["concurrency"], map[string]any{"group": "release", "cancel-in-progress": false}) {
		report("the concurrency group is %v: two releases could run at once or one be cancelled", top["concurrency"])
	}
	if g, err := parseGrant(w.Permissions); err != nil || g.all > 1 || slices.ContainsFunc(sortedKeys(g.scopes), func(s string) bool { return g.scopes[s] > 1 }) {
		report("the release workflow grants a write permission at its top")
	}
	if !slices.Equal(sortedKeys(w.Jobs), []string{"plan", "release"}) {
		report("the release workflow's jobs are %q, not plan and release", sortedKeys(w.Jobs))
	}

	exactly("the plan job", asMap(w.Jobs["plan"]), planJob, report)

	release := asMap(w.Jobs["release"])
	for _, p := range keyProblems("the calling job", release, "name", "needs", "permissions", "uses", "with") {
		report("%s", p)
	}
	if release["needs"] != "plan" {
		report("the calling job does not need the plan job")
	}
	if release["uses"] != "./"+workflowDir+"/"+releaseBuild {
		report("the calling job does not call %s", releaseBuild)
	}
	if !reflect.DeepEqual(release["with"], map[string]any{"version": "${{ needs.plan.outputs.version }}"}) {
		report("the calling job does not pass the planned version alone")
	}
	grantWithin("the calling job", release["permissions"], map[string]int{"contents": 2, "id-token": 2, "attestations": 2}, report)
}

// grantWithin reports a job whose permissions are not stated or go beyond most.
func grantWithin(which string, permissions any, most map[string]int, report func(string, ...any)) {
	if _, ok := permissions.(map[string]any); !ok {
		report("%s does not state its permissions scope by scope", which)
		return
	}
	g, err := parseGrant(permissions)
	if err != nil {
		report("%s's permissions: %v", which, err)
		return
	}
	for _, p := range g.beyond(grant{scopes: most}, which) {
		report("%s", p)
	}
}

func buildProblems(w workflow, top map[string]any, report func(string, ...any)) {
	events := triggerEvents(w.On)
	if !slices.Equal(sortedKeys(events), []string{"workflow_call"}) {
		report("the reusable release workflow runs on %q, not only when called", sortedKeys(events))
	}
	call := asMap(events["workflow_call"])
	if !slices.Equal(sortedKeys(call), []string{"inputs"}) || !slices.Equal(sortedKeys(asMap(call["inputs"])), []string{"version"}) {
		report("the reusable release workflow takes something other than the version")
	}
	for _, p := range keyProblems("the reusable release workflow", top, "name", "on", "jobs") {
		report("%s", p)
	}
	if !slices.Equal(sortedKeys(w.Jobs), []string{"attest", "build", "publish"}) {
		report("the reusable release workflow's jobs are %q, not build, attest and publish", sortedKeys(w.Jobs))
	}
	builtProblems(asMap(w.Jobs["build"]), report)
	exactly("the attest job", asMap(w.Jobs["attest"]), attestJob, report)
	exactly("the publish job", asMap(w.Jobs["publish"]), publishJob, report)
}

// builtProblems judges the build, which runs the repository's code by design: it
// only reads, on a hosted runner, builds the run's own commit with the release
// task, and restores and saves no cache.
func builtProblems(job map[string]any, report func(string, ...any)) {
	if !reflect.DeepEqual(job["permissions"], map[string]any{"contents": "read"}) {
		report("the build job's permissions are %v, not contents: read", job["permissions"])
	}
	if conditional(job) {
		report("the build job carries an if or continue-on-error")
	}
	if r, _ := job["runs-on"].(string); !hostedRunner.MatchString(r) {
		report("the build job runs on %v, not a GitHub-hosted runner", job["runs-on"])
	}
	released := false
	for _, s := range steps(job) {
		released = released || slices.Contains(runLines(s), "task release") && !conditional(s)
		if action(s) == "actions/checkout" {
			for _, k := range []string{"ref", "repository"} {
				if _, ok := asMap(s["with"])[k]; ok {
					report("the build job's checkout names a %s", k)
				}
			}
		}
		if strings.Contains(action(s), "cache") {
			report("the build job uses a cache action")
		}
		if action(s) == "actions/setup-go" && asMap(s["with"])["cache"] != false {
			report("the build job's Go setup does not state cache: false")
		}
	}
	if !released {
		report("the build job does not run task release")
	}
}

// REQ-RELEASE-001.C3, REQ-RELEASE-001.C4, DEC-RELEASE-PROVENANCE-FROM-ISOLATED-BUILDER,
// DEC-RELEASE-ON-DEMAND-FROM-MAIN: the committed workflows keep the hand start,
// the refusals, and building, signing and publishing in separate jobs.
func TestReleaseWorkflowsKeepBuildingSigningAndPublishingApart(t *testing.T) {
	for _, p := range releaseProblems(workflowFiles(t)) {
		t.Error(p)
	}
}

// REQ-RELEASE-001.C3, REQ-RELEASE-001.C4, DEC-RELEASE-PROVENANCE-FROM-ISOLATED-BUILDER:
// each change that would let the built code reach signing or publishing, release
// another commit or leave a file unattested is refused.
func TestReleaseWorkflowGuardCatchesEachEdit(t *testing.T) {
	files := workflowFiles(t)
	const a, b = releaseWorkflow, releaseBuild
	const planExit = `[ "$(head -n 1 "$RUNNER_TEMP/plan.txt")" = ok ] || exit 1`
	const attestRun = "          mkdir -p \"$RUNNER_TEMP/program\"\n"
	const publishRun = "          gh release create \"$VERSION\""
	buildSetup := "          go-version-file: go.mod\n          cache: false\n      - name: Install task\n"
	// The end of the check step and the publish step, so that one edit can make
	// them a single step that releases first.
	const checkLines = "          echo \"$ARCHIVE_SHA256  solcharge-$VERSION-linux-amd64.tar.gz\" | sha256sum -c --strict -\n          echo \"$SUMS_SHA256  SHA256SUMS\" | sha256sum -c --strict -\n"
	const checkStepEnd = checkLines + "      - name: Publish the release\n        env:\n          GH_TOKEN: ${{ github.token }}\n          GH_REPO: ${{ github.repository }}\n          VERSION: ${{ inputs.version }}\n        run: |\n"
	const publishStep = "          gh release create \"$VERSION\" \"$RUNNER_TEMP/out/solcharge-$VERSION-linux-amd64.tar.gz\" \"$RUNNER_TEMP/out/SHA256SUMS\" \\\n            --target \"$GITHUB_SHA\" --title \"$VERSION\" --notes-file \"$RUNNER_TEMP/notes/notes.md\"\n"
	edits := []workflowEdit{
		{"a push trigger", a, "on:\n", "on:\n  push:\n"},
		{"no hand start", a, "  workflow_dispatch:\n", "  schedule:\n"},
		{"another step choice", a, "options: [patch, minor, major]", "options: [patch, minor, major, none]"},
		{"a step that is free text", a, "        type: choice\n", "        type: string\n"},
		{"no concurrency group", a, "concurrency:\n  group: release\n  cancel-in-progress: false\n", ""},
		{"a cancelling concurrency group", a, "cancel-in-progress: false", "cancel-in-progress: true"},
		{"a step before the main-only refusal", a, "    steps:\n", "    steps:\n      - run: \"true\"\n"},
		{"a main-only refusal that passes", a, "            exit 1\n", "            exit 0\n"},
		{"a main-only refusal of another ref", a, "\"refs/heads/main\"", "\"$REF\""},
		{"no exit on a refusal", a, "          " + planExit + "\n", ""},
		{"an ok written over the plan", a, "          " + planExit, "          echo ok > \"$RUNNER_TEMP/plan.txt\"\n          " + planExit},
		{"a forgiven exit", a, planExit + "\n", planExit + " || true\n"},
		{"a plan step that carries on", a, "        id: plan\n", "        id: plan\n        continue-on-error: true\n"},
		{"a plan job that carries on", a, "  plan:\n", "  plan:\n    continue-on-error: true\n"},
		{"the calling job without the plan", a, "    needs: plan\n", ""},
		{"a condition on the calling job", a, "    needs: plan\n", "    needs: plan\n    if: always()\n"},
		{"a calling job that carries on", a, "    needs: plan\n", "    needs: plan\n    continue-on-error: true\n"},
		{"a write permission at the top", a, "permissions:\n  contents: read\n", "permissions:\n  contents: write\n"},
		{"every permission at the top", a, "permissions:\n  contents: read\n", "permissions: write-all\n"},
		{"a plan job that writes contents", a, "      contents: read\n      actions: read\n", "      contents: write\n      actions: read\n"},
		{"a plan job with another scope", a, "      contents: read\n      actions: read\n", "      contents: read\n      actions: read\n      issues: read\n"},
		{"a plan job that states no permissions", a, "    permissions:\n      contents: read\n      actions: read\n", ""},
		{"a calling job granted more", a, "      id-token: write\n", "      id-token: write\n      packages: write\n"},
		{"a calling job granted everything", a, "    permissions:\n      contents: write\n      attestations: write\n      id-token: write\n", "    permissions: write-all\n"},
		{"another job in the release workflow", a, "jobs:\n", "jobs:\n  other:\n    runs-on: ubuntu-24.04\n    permissions:\n      contents: write\n    steps:\n      - run: \"true\"\n"},
		{"a second caller of the reusable workflow", "other.yml", "", "on: push\njobs:\n  x:\n    uses: ./.github/workflows/release-build.yml\n"},

		{"another trigger", b, "on:\n", "on:\n  workflow_dispatch:\n"},
		{"a commit input", b, "    inputs:\n", "    inputs:\n      commit:\n        required: true\n        type: string\n"},
		{"a permission at the top", b, "jobs:\n", "permissions:\n  contents: read\n\njobs:\n"},
		{"build that writes contents", b, "      contents: read\n    outputs:\n", "      contents: write\n    outputs:\n"},
		{"build that can sign", b, "      contents: read\n    outputs:\n", "      contents: read\n      id-token: write\n    outputs:\n"},
		{"attest that can publish", b, "      attestations: write\n", "      attestations: write\n      contents: write\n"},
		{"publish that can sign", b, "      contents: write\n    steps:\n", "      contents: write\n      id-token: write\n    steps:\n"},
		{"attest without build", b, "    needs: build\n", ""},
		{"publish without attest", b, "    needs: attest\n", "    needs: build\n"},
		{"a condition on attest", b, "    needs: build\n", "    needs: build\n    if: always()\n"},
		{"a publish that carries on", b, "    needs: attest\n", "    needs: attest\n    continue-on-error: true\n"},
		{"a self-hosted builder", b, "    runs-on: ubuntu-24.04\n", "    runs-on: self-hosted\n"},
		{"a checkout of a ref", b, "          persist-credentials: false\n", "          persist-credentials: false\n          ref: main\n"},
		{"a checkout of another repository", b, "          persist-credentials: false\n", "          persist-credentials: false\n          repository: example/other\n"},
		{"build without the release task", b, "        run: task release\n", "        run: task build\n"},
		{"a release at another commit", b, "--target \"$GITHUB_SHA\"", "--target main"},
		{"platform notes", b, "--notes-file \"$RUNNER_TEMP/notes/notes.md\"", "--generate-notes"},
		{"other notes", b, "          name: release-notes\n", "          name: release-files\n"},
		{"attest checking out", b, "    steps:\n      - uses: actions/download-artifact@", "    steps:\n      - uses: actions/checkout@v7.0.1\n      - uses: actions/download-artifact@"},
		{"publish using another action", b, "    needs: attest\n    runs-on: ubuntu-24.04\n    timeout-minutes: 10\n    permissions:\n      contents: write\n    steps:\n", "    needs: attest\n    runs-on: ubuntu-24.04\n    timeout-minutes: 10\n    permissions:\n      contents: write\n    steps:\n      - uses: actions/setup-go@v7.1.0\n"},
		{"an expression in attest's run text", b, attestRun, attestRun + "          echo \"${{ inputs.version }}\"\n"},
		{"go in attest", b, attestRun, attestRun + "          go version\n"},
		{"task in attest", b, attestRun, attestRun + "          task release\n"},
		{"git in publish", b, publishRun, "          git log\n" + publishRun},
		{"a script path in publish", b, publishRun, "          ./release/clean-host.sh\n" + publishRun},
		{"a cache in build", b, "      - name: Install task\n", "      - uses: actions/cache/restore@v6.1.0\n      - name: Install task\n"},
		{"a Go setup caching by default", b, buildSetup, "          go-version-file: go.mod\n      - name: Install task\n"},
		{"a Go setup that caches", b, buildSetup, "          go-version-file: go.mod\n          cache: true\n      - name: Install task\n"},
		{"the archive unattested", b, "            ${{ runner.temp }}/out/solcharge-${{ inputs.version }}-linux-amd64.tar.gz\n", ""},
		{"the checksum file unattested", b, "            ${{ runner.temp }}/out/SHA256SUMS\n", ""},
		{"the program unattested", b, "            ${{ runner.temp }}/program/release/solcharge\n", ""},
		{"a program not taken from the archive", b, "tar -xzf \"$archive\" -C \"$RUNNER_TEMP/program\" release/solcharge", "cp \"$RUNNER_TEMP/out/solcharge\" \"$RUNNER_TEMP/program/release/solcharge\""},
		{"publish without the archive's digest", b, "          echo \"$ARCHIVE_SHA256  solcharge-$VERSION-linux-amd64.tar.gz\" | sha256sum -c --strict -\n          echo \"$SUMS_SHA256  SHA256SUMS\" | sha256sum -c --strict -\n      - name: Publish", "          echo \"$SUMS_SHA256  SHA256SUMS\" | sha256sum -c --strict -\n      - name: Publish"},
		{"publish against the build's digests", b, "needs.attest.outputs.archive-sha256", "needs.build.outputs.archive-sha256"},
		{"a release before the check in one step", b, checkStepEnd + publishStep, publishStep + checkLines},
		{"a forgiven digest check", b, "      - name: Check the files against what was attested\n", "      - name: Check the files against what was attested\n        continue-on-error: true\n"},
		{"a release made after a failed check", b, "      - name: Publish the release\n", "      - name: Publish the release\n        if: always()\n"},
		{"attest handing on the build's digests", b, "      archive-sha256: ${{ steps.check.outputs.archive-sha256 }}\n      sums-sha256: ${{ steps.check.outputs.sums-sha256 }}\n", "      archive-sha256: ${{ needs.build.outputs.archive-sha256 }}\n      sums-sha256: ${{ needs.build.outputs.sums-sha256 }}\n"},
		{"attest not checking the build's digest", b, "          echo \"$ARCHIVE_SHA256  $archive\" | sha256sum -c --strict -\n", ""},
		{"a digest check whose failure is ignored", b, checkLines, "          set +e\n" + checkLines + "          true\n"},
		{"a checkout of a ref in other capitals", b, "      - uses: actions/setup-go@", "      - uses: actions/Checkout@v7.0.1\n        with:\n          ref: main\n      - uses: actions/setup-go@"},
		{"an environment for every job", b, "jobs:\n", "env:\n  BASH_ENV: ./env.sh\n\njobs:\n"},
	}
	for _, e := range edits {
		withEdit(t, files, e, func() {
			// An edit that only broke the file would be refused for the wrong reason.
			var doc map[string]any
			if err := yaml.Unmarshal(files[e.file], &doc); err != nil {
				t.Errorf("%s: the edited file does not parse: %v", e.name, err)
			}
			if len(releaseProblems(files)) == 0 {
				t.Errorf("%s: accepted", e.name)
			}
		})
	}
}

// DEC-RELEASE-PROVENANCE-FROM-ISOLATED-BUILDER: an action's version alone may
// change in a job held exactly.
func TestReleaseWorkflowGuardAcceptsAnActionUpdate(t *testing.T) {
	files := workflowFiles(t)
	withEdit(t, files, workflowEdit{"an attest update", releaseBuild, "actions/attest@v", "actions/attest@v9"}, func() {
		for _, p := range releaseProblems(files) {
			t.Error(p)
		}
	})
}

// startCommitProblems judges that both callers of the release tool give it the
// commit a release starts from: the workflow the run's own, the local plan
// origin/main's, freshly fetched.
func startCommitProblems(release, taskfile []byte) []string {
	var w workflow
	var tf struct {
		Tasks map[string]struct {
			Cmds []any `yaml:"cmds"`
		} `yaml:"tasks"`
	}
	if err := yaml.Unmarshal(release, &w); err != nil {
		return []string{err.Error()}
	}
	if err := yaml.Unmarshal(taskfile, &tf); err != nil {
		return []string{err.Error()}
	}
	var problems []string
	if !slices.ContainsFunc(steps(asMap(w.Jobs["plan"])), func(s map[string]any) bool { return slices.Contains(runLines(s), planRun) }) {
		problems = append(problems, "the release workflow does not pass the run's own commit")
	}
	want := []any{
		"mkdir -p dist",
		"git fetch --quiet origin main",
		`go run ./internal/tools/checks release -workflow {{.DAILY_WORKFLOW}} -step {{.STEP | default "patch"}} -start "$(git rev-parse origin/main)" -notes dist/release-notes.md`,
	}
	if !reflect.DeepEqual(tf.Tasks["release:plan"].Cmds, want) {
		problems = append(problems, "task release:plan does not pass origin/main's commit")
	}
	return problems
}

// REQ-RELEASE-001.C3, DEC-RELEASE-ON-DEMAND-FROM-MAIN: the workflow and the local
// plan both pass the start commit, so a local plan refuses where the workflow would.
func TestBothReleaseCallersPassTheStartCommit(t *testing.T) {
	release := []byte(readWorkflow(t, releaseWorkflow))
	taskfile, err := os.ReadFile("../../../Taskfile.yml")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range startCommitProblems(release, taskfile) {
		t.Error(p)
	}
	edit := func(b []byte, old, new string) []byte {
		if !strings.Contains(string(b), old) {
			t.Fatalf("no longer holds %q", old)
		}
		return []byte(strings.Replace(string(b), old, new, 1))
	}
	if len(startCommitProblems(edit(release, `-start "$GITHUB_SHA" `, ""), taskfile)) == 0 {
		t.Error("a workflow passing no start commit was accepted")
	}
	for _, e := range [][2]string{
		{`-start "$(git rev-parse origin/main)" `, ""},
		{`-start "$(git rev-parse origin/main)"`, `-start "$(git rev-parse HEAD)"`},
		{"      - git fetch --quiet origin main\n", ""},
	} {
		if len(startCommitProblems(release, edit(taskfile, e[0], e[1]))) == 0 {
			t.Errorf("a local plan with %q for %q was accepted", e[1], e[0])
		}
	}
}
