package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// reportsWorkflow is the scheduled workflow that judges the repository's closed reports.
const reportsWorkflow = "reports.yml"

// releaseFromDaily is the release workflow's one source of verified code: the daily full run.
var releaseFromDaily = regexp.MustCompile(`-workflow\s+daily\.yml\b`)

// reportsGateProblems judges that the closed-report check gates nothing: its workflow exists, runs
// only on a schedule or by hand, none of its jobs is named, or composes to, the required check,
// and the release path reads only the daily full run and never the report check.
func reportsGateProblems(files map[string][]byte, want string) []string {
	data, ok := files[reportsWorkflow]
	if !ok {
		return []string{"the workflow " + reportsWorkflow + " does not exist"}
	}
	var w workflow
	if err := yaml.Unmarshal(data, &w); err != nil {
		return []string{reportsWorkflow + ": " + err.Error()}
	}
	var problems []string
	for _, e := range sortedKeys(triggerEvents(w.On)) {
		if e != "schedule" && e != "workflow_dispatch" {
			problems = append(problems, reportsWorkflow+" runs on "+e+", which could gate a change")
		}
	}
	problems = append(problems, otherWorkflowProblems(reportsWorkflow, data, want)...)
	release := string(files["release.yml"])
	if !releaseFromDaily.MatchString(release) {
		problems = append(problems, "release.yml does not take its verified commit from daily.yml alone")
	}
	for _, name := range []string{"release.yml", "daily.yml"} {
		if strings.Contains(string(files[name]), "reports") {
			problems = append(problems, name+" depends on the closed-report check")
		}
	}
	if !slices.Contains(sortedKeys(files), "daily.yml") {
		problems = append(problems, "daily.yml does not exist")
	}
	return problems
}

// REQ-USER-REPORT-001.C2: the closed-report check does not gate a release: it runs only on a
// schedule or by hand, is not the required check, and the release path depends only on the
// daily full run.
func TestClosedReportCheckGatesNothing(t *testing.T) {
	files := workflowFiles(t)
	for _, p := range reportsGateProblems(files, declaredSettings.RequiredCheck) {
		t.Error(p)
	}
}

// REQ-USER-REPORT-001.C2: each edit that would let the closed-report check gate a change or a
// release is refused.
func TestClosedReportGuardCatchesEachEdit(t *testing.T) {
	files := workflowFiles(t)
	edits := []workflowEdit{
		{"a pull_request trigger", reportsWorkflow, "on:\n", "on:\n  pull_request:\n"},
		{"a push trigger", reportsWorkflow, "on:\n", "on:\n  push:\n"},
		{"a job named the required check", reportsWorkflow, "  closed-reports:\n", "  closed-reports:\n    name: check-round / check:round (linux/amd64)\n"},
		{"the release reading the report check", "release.yml", "-workflow daily.yml", "-workflow reports.yml"},
		{"the daily run depending on the report check", "daily.yml", "jobs:\n", "# needs reports\njobs:\n"},
	}
	for _, e := range edits {
		withEdit(t, files, e, func() {
			if len(reportsGateProblems(files, declaredSettings.RequiredCheck)) == 0 {
				t.Errorf("%s: the guard passed", e.name)
			}
		})
	}
	data := files[reportsWorkflow]
	delete(files, reportsWorkflow)
	if len(reportsGateProblems(files, declaredSettings.RequiredCheck)) == 0 {
		t.Error("a missing reports workflow passed the guard")
	}
	files[reportsWorkflow] = data
}
