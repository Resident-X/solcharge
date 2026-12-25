package main

import (
	"go/version"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// patchedGo is the oldest Go release with no known vulnerability this code
// reaches when the check was added.
const patchedGo = "go1.26.12"

// vulnCondition runs the check for the check round and the full run only.
const vulnCondition = "inputs.task == 'check:round' || inputs.task == 'check:full'"

var pinnedGovulncheck = regexp.MustCompile(`^golang\.org/x/vuln/cmd/govulncheck@v\d+\.\d+\.\d+$`)

// vulnProblems judges that the module names a patched Go, that task vuln runs a
// pinned govulncheck over every package, and that the shared checks run it, for
// the round and the full run, under its own five-minute limit.
func vulnProblems(gomod, taskfile, checks []byte) []string {
	var problems []string
	m := regexp.MustCompile(`(?m)^go (\S+)$`).FindSubmatch(gomod)
	if m == nil || version.Compare("go"+string(m[1]), patchedGo) < 0 {
		problems = append(problems, "go.mod does not name "+patchedGo+" or later")
	}
	var tf struct {
		Vars  map[string]string `yaml:"vars"`
		Tasks map[string]map[string]any
	}
	if err := yaml.Unmarshal(taskfile, &tf); err != nil {
		return append(problems, err.Error())
	}
	if !pinnedGovulncheck.MatchString(tf.Vars["GOVULNCHECK"]) {
		problems = append(problems, "govulncheck is not pinned to a release")
	}
	task := tf.Tasks["vuln"]
	delete(task, "desc")
	if !reflect.DeepEqual(task, map[string]any{"cmds": []any{"go run {{.GOVULNCHECK}} ./..."}}) {
		problems = append(problems, "task vuln does not just run govulncheck over every package and fail with it")
	}
	var w workflow
	if err := yaml.Unmarshal(checks, &w); err != nil {
		return append(problems, err.Error())
	}
	job := asMap(w.Jobs["check"])
	ran := false
	for _, s := range steps(job) {
		if s["run"] != "task vuln" {
			continue
		}
		_, forgiven := s["continue-on-error"]
		ran = ran || s["if"] == vulnCondition && s["timeout-minutes"] == 5 && !forgiven
	}
	if !ran {
		problems = append(problems, "the shared checks do not run task vuln for the round and the full run within five minutes")
	}
	return problems
}

// DEC-RELEASE-PROVENANCE-FROM-ISOLATED-BUILDER, PER-MAINTAINER-001.C5: the
// pull-request check and the full run fail on a known vulnerability the code can
// reach, within a hard time limit, on a patched Go; removing any part fails.
func TestKnownVulnerabilitiesFailTheChecks(t *testing.T) {
	read := func(path string) []byte {
		b, err := os.ReadFile("../../../" + path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	gomod, taskfile, checks := read("go.mod"), read("Taskfile.yml"), []byte(readWorkflow(t, checksWorkflow))
	for _, p := range vulnProblems(gomod, taskfile, checks) {
		t.Error(p)
	}
	edit := func(b []byte, old, new string) []byte {
		if !strings.Contains(string(b), old) {
			t.Fatalf("no longer holds %q", old)
		}
		return []byte(strings.Replace(string(b), old, new, 1))
	}
	goLine := regexp.MustCompile(`(?m)^go \S+$`)
	for v, ok := range map[string]bool{"1.26.11": false, "1.26.12": true, "1.26.13": true, "1.26": false, "1.27.0": true} {
		got := len(vulnProblems(goLine.ReplaceAll(gomod, []byte("go "+v)), taskfile, checks)) == 0
		if got != ok {
			t.Errorf("go %s: accepted %v, want %v", v, got, ok)
		}
	}
	for name, tf := range map[string][]byte{
		"an unpinned tool":  edit(taskfile, "cmd/govulncheck@v1.11.0", "cmd/govulncheck@latest"),
		"one package":       edit(taskfile, "go run {{.GOVULNCHECK}} ./...", "go run {{.GOVULNCHECK}} ./cmd/solcharge"),
		"a forgiven result": edit(taskfile, "go run {{.GOVULNCHECK}} ./...", "go run {{.GOVULNCHECK}} ./... || true"),
		"an ignored error":  edit(taskfile, "  vuln:\n", "  vuln:\n    ignore_error: true\n"),
	} {
		if len(vulnProblems(gomod, tf, checks)) == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
	condition := "        if: " + vulnCondition + "\n"
	for name, c := range map[string][]byte{
		"no step":             edit(checks, "        run: task vuln\n", "        run: \"true\"\n"),
		"no condition":        edit(checks, condition, ""),
		"the round only":      edit(checks, condition, "        if: inputs.task == 'check:round'\n"),
		"no time limit":       edit(checks, "        timeout-minutes: 5\n        run: task vuln\n", "        run: task vuln\n"),
		"a longer time limit": edit(checks, "        timeout-minutes: 5\n        run: task vuln\n", "        timeout-minutes: 6\n        run: task vuln\n"),
		"a forgiven step":     edit(checks, "        run: task vuln\n", "        continue-on-error: true\n        run: task vuln\n"),
	} {
		if len(vulnProblems(gomod, taskfile, c)) == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
}
