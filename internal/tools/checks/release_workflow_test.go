package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const (
	releaseWorkflow = "release.yml"
	releaseBuild    = "release-build.yml"
	planRun         = `go run ./internal/tools/checks release -workflow daily.yml -step "$STEP" -start "$GITHUB_SHA" -notes "$RUNNER_TEMP/notes.md" | tee "$RUNNER_TEMP/plan.txt"`
)

// parsed is a workflow file's one document as the values it parses to.
func parsed(data []byte) (any, error) {
	d := yaml.NewDecoder(bytes.NewReader(data))
	var v, more any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if err := d.Decode(&more); !errors.Is(err, io.EOF) {
		return nil, errors.New("holds more than one document")
	}
	return v, nil
}

// unversioned drops the version from every third-party action v uses, so a
// dependency update passes; that each version is locked to a commit is the lock
// test's to check.
func unversioned(v any) {
	switch v := v.(type) {
	case map[string]any:
		if uses, ok := v["uses"].(string); ok && !strings.HasPrefix(uses, "./") {
			v["uses"], _, _ = strings.Cut(uses, "@")
		}
		for _, x := range v {
			unversioned(x)
		}
	case []any:
		for _, x := range v {
			unversioned(x)
		}
	}
}

// difference is the first path at which got is not want, or "" when they are equal.
func difference(path string, want, got any) string {
	if reflect.DeepEqual(want, got) {
		return ""
	}
	w, g := children(want), children(got)
	both := maps.Clone(w)
	maps.Copy(both, g)
	for _, k := range sortedKeys(both) {
		_, inW := w[k]
		_, inG := g[k]
		if inW != inG {
			return path + k
		}
		if d := difference(path+k, w[k], g[k]); d != "" {
			return d
		}
	}
	return path
}

// children are a mapping's or a list's values by their path step.
func children(v any) map[string]any {
	out := map[string]any{}
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			out["."+k] = x
		}
	case []any:
		for i, x := range v {
			out[fmt.Sprintf("[%02d]", i)] = x
		}
	}
	return out
}

// releaseProblems reports a release workflow that is not its reviewed copy in
// testdata, and any other workflow that calls the reusable one.
func releaseProblems(files map[string][]byte) []string {
	var problems []string
	report := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }
	for _, name := range []string{releaseWorkflow, releaseBuild} {
		golden, err := os.ReadFile(filepath.Join("testdata", name+".golden"))
		if err != nil {
			report("%v", err)
			continue
		}
		want, err := parsed(golden)
		if err != nil {
			report("%s.golden: %v", name, err)
			continue
		}
		got, err := parsed(files[name])
		if err != nil {
			report("%s: %v", name, err)
			continue
		}
		unversioned(got)
		if d := difference(name+": ", want, got); d != "" {
			report("%s differs from its reviewed copy testdata/%s.golden", d, name)
		}
	}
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

// REQ-RELEASE-001.C3, REQ-RELEASE-001.C4, DEC-RELEASE-PROVENANCE-FROM-ISOLATED-BUILDER,
// DEC-RELEASE-ON-DEMAND-FROM-MAIN: the committed workflows are the reviewed
// copies, which keep the hand start, the refusals, and building, signing and
// publishing in separate jobs.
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
		{"a checkout ref under a capitalised key", b, "          persist-credentials: false\n", "          persist-credentials: false\n          Ref: main\n"},
		{"a self-hosted label that looks hosted", b, "    runs-on: ubuntu-24.04\n", "    runs-on: ubuntu-own-box\n"},
		{"a shell that skips the release task", b, "        run: task release\n", "        run: task release\n        shell: \"true {0}\"\n"},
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

// DEC-RELEASE-PROVENANCE-FROM-ISOLATED-BUILDER: a third-party action's version
// alone may change from the reviewed copy.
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
	if err := errors.Join(yaml.Unmarshal(release, &w), yaml.Unmarshal(taskfile, &tf)); err != nil {
		return []string{err.Error()}
	}
	var problems []string
	passes := false
	for _, s := range steps(asMap(w.Jobs["plan"])) {
		run, _ := s["run"].(string)
		for _, l := range strings.Split(run, "\n") {
			passes = passes || strings.TrimSpace(l) == planRun
		}
	}
	if !passes {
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
