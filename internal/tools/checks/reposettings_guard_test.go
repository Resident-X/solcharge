package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// requiredCheckProblems judges the pull-request workflow (ci) and the reusable workflow
// it calls (checks), which together compose the required check's name: it reports when
// the declared name is not one they produce, when either filters the pull-request run,
// when either puts a condition or a needs on the producing job, when the matrix can drop a platform, when the pull-request workflow does
// not run on every pull request, and when the producing job runs anywhere but the
// platform's own hosted runner labels. A skipped job can satisfy a required check as well as
// leave it pending, so each of these would let a merge through or hold every pull request.
func requiredCheckProblems(ci, checks []byte, reusable, want string) []string {
	var cw, kw struct {
		On   any                       `yaml:"on"`
		Jobs map[string]map[string]any `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(ci, &cw); err != nil {
		return []string{"the pull-request workflow: " + err.Error()}
	}
	if err := yaml.Unmarshal(checks, &kw); err != nil {
		return []string{"the reusable workflow: " + err.Error()}
	}
	problems := pullRequestTriggerProblems(cw.On)
	problems = append(problems, filterProblems("the reusable workflow", kw.On)...)
	produced := map[string]bool{}
	for id, job := range cw.Jobs {
		if job["uses"] != reusable {
			continue
		}
		prefix := id
		if n, ok := job["name"].(string); ok {
			prefix = n
		}
		names, ps := composedNames(prefix, job, kw.Jobs)
		for _, n := range names {
			produced[n] = true
		}
		if names = slices.DeleteFunc(names, func(n string) bool { return n != want }); len(names) > 0 {
			for _, k := range []string{"if", "needs"} {
				if _, ok := job[k]; ok {
					problems = append(problems, "the pull-request workflow's job "+id+" has "+k)
				}
			}
			problems = append(problems, ps...)
		}
	}
	if !produced[want] {
		problems = append(problems, fmt.Sprintf("the declared required check %q is not a name the workflows produce: %q", want, slices.Sorted(func(yield func(string) bool) {
			for n := range produced {
				if !yield(n) {
					return
				}
			}
		})))
	}
	return problems
}

// pullRequestTriggerProblems reports a pull-request workflow that does not run on every
// pull request: no pull_request trigger, a path or branch filter, or activity types that
// leave out a push to the pull request.
func pullRequestTriggerProblems(on any) []string {
	problems := filterProblems("the pull-request workflow", on)
	switch v := on.(type) {
	case string:
		if v == "pull_request" {
			return problems
		}
	case []any:
		if slices.Contains(v, any("pull_request")) {
			return problems
		}
	case map[string]any:
		pr, ok := v["pull_request"]
		if !ok {
			break
		}
		m, _ := pr.(map[string]any)
		if types, ok := m["types"].([]any); ok {
			for _, t := range []string{"opened", "synchronize", "reopened"} {
				if !slices.Contains(types, any(t)) {
					problems = append(problems, "the pull-request workflow does not run on a pull request's "+t+" activity")
				}
			}
		}
		return problems
	}
	return append(problems, "the pull-request workflow does not run on pull requests")
}

// filterProblems reports every path or branch filter on any trigger of a workflow.
func filterProblems(which string, on any) []string {
	m, _ := on.(map[string]any)
	var problems []string
	for _, event := range sortedKeys(m) {
		f, _ := m[event].(map[string]any)
		for _, k := range []string{"paths", "paths-ignore", "branches", "branches-ignore"} {
			if _, ok := f[k]; ok && event != "push" {
				problems = append(problems, which+" filters its "+event+" trigger by "+k)
			}
		}
	}
	return problems
}

// hostedRunner allows only the labels of the platform's own hosted runners; any other label
// or a runner group can reach a machine the project does not control.
var hostedRunner = regexp.MustCompile(`^(ubuntu|macos|windows)-[\w.-]+$`)

// matrixProblems reports a job strategy that can drop a platform: the matrix may hold only
// include, so an exclude or any other key refuses.
func matrixProblems(id string, job map[string]any) []string {
	strategy, _ := job["strategy"].(map[string]any)
	matrix, _ := strategy["matrix"].(map[string]any)
	var problems []string
	for _, k := range sortedKeys(matrix) {
		if k != "include" {
			problems = append(problems, "the reusable workflow's job "+id+" matrix has "+k)
		}
	}
	return problems
}

var expression = regexp.MustCompile(`\$\{\{\s*(inputs|matrix)\.([\w-]+)\s*\}\}`)

// composedNames gives each check name the caller job produces through the reusable
// workflow's jobs, "<caller> / <job name>" with the job name's inputs and matrix values
// filled in, and the problems of the jobs that produce them.
func composedNames(prefix string, caller map[string]any, jobs map[string]map[string]any) ([]string, []string) {
	with, _ := caller["with"].(map[string]any)
	var platforms []map[string]any
	if s, ok := with["platforms"].(string); ok {
		_ = json.Unmarshal([]byte(s), &platforms)
	}
	var names, problems []string
	for _, id := range sortedKeys(jobs) {
		job := jobs[id]
		tmpl, ok := job["name"].(string)
		if !ok {
			tmpl = id
		}
		for _, entry := range platforms {
			fill := func(kind, key string) string {
				if kind == "inputs" {
					return fmt.Sprint(with[key])
				}
				return fmt.Sprint(entry[key])
			}
			name := expression.ReplaceAllStringFunc(tmpl, func(e string) string {
				m := expression.FindStringSubmatch(e)
				return fill(m[1], m[2])
			})
			names = append(names, prefix+" / "+name)
			runner := fmt.Sprint(job["runs-on"])
			if runner == "${{ matrix.runner }}" {
				runner = fmt.Sprint(entry["runner"])
			}
			if !hostedRunner.MatchString(runner) {
				problems = append(problems, "the reusable workflow's job "+id+" runs on "+runner+", not a GitHub-hosted runner label")
			}
		}
		for _, k := range []string{"if", "needs"} {
			if _, ok := job[k]; ok {
				problems = append(problems, "the reusable workflow's job "+id+" has "+k)
			}
		}
		problems = append(problems, matrixProblems(id, job)...)
	}
	return names, problems
}

func workflowFiles(t *testing.T) (ci, checks []byte) {
	t.Helper()
	dir := filepath.Join("..", "..", "..", ".github", "workflows")
	ci, err := os.ReadFile(filepath.Join(dir, declaredSettings.CheckWorkflow))
	if err != nil {
		t.Fatal(err)
	}
	checks, err = os.ReadFile(filepath.Join(dir, "checks.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return ci, checks
}

// PER-MAINTAINER-001.C6, DEC-BRANCH-PROTECTION-WAITS-FOR-PUBLIC, DEC-CI-GITHUB-HOSTED-RUNNERS:
// the required check's declared name is the name the pull-request workflow and the reusable
// workflow it calls compose, and both run it on every pull request with no filter or
// condition, on the platform's hosted runner, so a rename or a filter fails a build instead
// of leaving every pull request waiting or letting a skipped check through.
func TestRequiredCheckNameMatchesWorkflows(t *testing.T) {
	ci, checks := workflowFiles(t)
	for _, p := range requiredCheckProblems(ci, checks, "./.github/workflows/checks.yml", declaredSettings.RequiredCheck) {
		t.Error(p)
	}
}

// PER-MAINTAINER-001.C6, DEC-BRANCH-PROTECTION-WAITS-FOR-PUBLIC: each way a workflow edit
// could strand or skip the required check fails the guard: a renamed job, task or platform,
// a path or branch filter on either workflow, a condition on either producing job, activity
// types that leave out a push, no pull-request trigger, a needs on either producing job, a matrix exclude, and a runner that is not a hosted label.
func TestRequiredCheckGuardCatchesEachEdit(t *testing.T) {
	ci, checks := workflowFiles(t)
	const reusable = "./.github/workflows/checks.yml"
	edits := []struct {
		name     string
		file     *[]byte
		old, new string
	}{
		{"the caller job renamed", &ci, "  check-round:\n", "  check-round-2:\n"},
		{"the task renamed", &ci, "task: check:round", "task: check:round2"},
		{"the platform renamed", &ci, `"platform":"linux/amd64"`, `"platform":"linux/x86_64"`},
		{"the job name template changed", &checks, "name: ${{ inputs.task }} (${{ matrix.platform }})", "name: ${{ inputs.task }} on ${{ matrix.platform }}"},
		{"a path filter on pull requests", &ci, "  pull_request:\n", "  pull_request:\n    paths: ['cmd/**']\n"},
		{"a paths-ignore filter on pull requests", &ci, "  pull_request:\n", "  pull_request:\n    paths-ignore: ['docs/**']\n"},
		{"a branch filter on pull requests", &ci, "  pull_request:\n", "  pull_request:\n    branches: [main]\n"},
		{"activity types without a push", &ci, "  pull_request:\n", "  pull_request:\n    types: [opened, reopened]\n"},
		{"no pull-request trigger", &ci, "  pull_request:\n", ""},
		{"a condition on the caller job", &ci, "    uses: ./.github/workflows/checks.yml\n", "    if: github.actor != 'x'\n    uses: ./.github/workflows/checks.yml\n"},
		{"a condition on the reusable job", &checks, "    runs-on: ${{ matrix.runner }}\n", "    if: inputs.task != 'x'\n    runs-on: ${{ matrix.runner }}\n"},
		{"a path filter on the reusable workflow", &checks, "  workflow_call:\n", "  pull_request:\n    paths: ['cmd/**']\n  workflow_call:\n"},
		{"a self-hosted runner", &ci, `"runner":"ubuntu-24.04"`, `"runner":"self-hosted"`},
		{"a custom runner label", &ci, `"runner":"ubuntu-24.04"`, `"runner":"my-runner"`},
		{"a hosted-looking label on a self-hosted pool", &ci, `"runner":"ubuntu-24.04"`, `"runner":"x ubuntu-24.04"`},
		{"a runner group", &checks, "    runs-on: ${{ matrix.runner }}\n", "    runs-on:\n      group: pool\n"},
		{"a needs on the caller job", &ci, "    uses: ./.github/workflows/checks.yml\n", "    needs: other\n    uses: ./.github/workflows/checks.yml\n"},
		{"a needs on the reusable job", &checks, "    runs-on: ${{ matrix.runner }}\n", "    needs: other\n    runs-on: ${{ matrix.runner }}\n"},
		{"a matrix exclude of linux/amd64", &checks, "        include: ${{ fromJSON(inputs.platforms) }}\n", "        include: ${{ fromJSON(inputs.platforms) }}\n        exclude:\n          - platform: linux/amd64\n"},
	}
	for _, e := range edits {
		orig := *e.file
		if !strings.Contains(string(orig), e.old) {
			t.Fatalf("%s: the workflow no longer holds %q", e.name, e.old)
		}
		*e.file = []byte(strings.Replace(string(orig), e.old, e.new, 1))
		if p := requiredCheckProblems(ci, checks, reusable, declaredSettings.RequiredCheck); len(p) == 0 {
			t.Errorf("%s: the guard passed", e.name)
		}
		*e.file = orig
	}
	if p := requiredCheckProblems(ci, checks, reusable, "check-round / check:round (darwin/arm64)"); len(p) == 0 {
		t.Error("a declared name the workflows do not produce passed the guard")
	}
}
