package main

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

const mod = "example.com/m"

func jsonl(lines ...string) *strings.Reader { return strings.NewReader(strings.Join(lines, "\n")) }

// PER-MAINTAINER-001.C5: failing tests are named by package and test, a
// package that failed outside any test is named as such, and the suite's time
// is the sum of its top-level tests' reported times, failing and skipped ones
// included, subtests and package times not.
func TestResultsNameFailuresAndSumTimes(t *testing.T) {
	res, err := ParseResults(jsonl(
		`{"Action":"pass","Package":"example.com/m/internal/a","Test":"TestQuick","Elapsed":0.2}`,
		`{"Action":"pass","Package":"example.com/m/internal/a","Test":"TestSlowish","Elapsed":1.25}`,
		`{"Action":"pass","Package":"example.com/m/internal/a","Test":"TestParent/sub","Elapsed":3}`,
		`{"Action":"skip","Package":"example.com/m/internal/a","Test":"TestMarkedSlow","Elapsed":0}`,
		`{"Action":"pass","Package":"example.com/m/internal/a","Elapsed":4.5}`,
		`not json: go: downloading`,
		`{"Action":"output","Package":"example.com/m/internal/b","Test":"TestBroken","Output":"b_test.go:9: wrong\n"}`,
		`{"Action":"fail","Package":"example.com/m/internal/b","Test":"TestBroken","Elapsed":0.01}`,
		`{"Action":"fail","Package":"example.com/m/internal/b","Elapsed":0.02}`,
		`{"Action":"output","Package":"example.com/m/internal/c","Output":"c.go:3: undefined: x\n"}`,
		`{"Action":"fail","Package":"example.com/m/internal/c","Elapsed":0}`,
		`{"Action":"skip","Package":"example.com/m/internal/d","Elapsed":0}`,
	), mod)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"internal/b.TestBroken", "internal/c (package failed)"}
	if !slices.Equal(res.Failed, want) {
		t.Errorf("failed %v, want %v", res.Failed, want)
	}
	if !strings.Contains(res.Output["internal/b.TestBroken"], "wrong") || !strings.Contains(res.Output["internal/c (package failed)"], "undefined") {
		t.Errorf("failure output %v", res.Output)
	}
	if res.Packages != 4 {
		t.Errorf("packages %d, want 4", res.Packages)
	}
	if want := 1460 * time.Millisecond; res.Suite != want {
		t.Errorf("suite %s, want %s", res.Suite, want)
	}
	if _, err := ParseResults(jsonl(`{"Action":`), mod); err == nil {
		t.Error("a broken event was accepted")
	}
}

// DEC-BUILD-TIME-REPORTED-NOT-JUDGED, PER-MAINTAINER-001.C5: go
// reports a test stopped at the hard time limit only as its package failing,
// the test having a run event and no result; it is named as a failing test,
// with its own output, never as a package failure and never as a time.
func TestAHungTestIsNamedAsAFailure(t *testing.T) {
	res, err := ParseResults(jsonl(
		`{"Action":"run","Package":"example.com/m/internal/a","Test":"TestFine"}`,
		`{"Action":"pass","Package":"example.com/m/internal/a","Test":"TestFine","Elapsed":0.1}`,
		`{"Action":"run","Package":"example.com/m/internal/a","Test":"TestHang"}`,
		`{"Action":"run","Package":"example.com/m/internal/a","Test":"TestHang/sub"}`,
		`{"Action":"output","Package":"example.com/m/internal/a","Test":"TestHang","Output":"panic: test timed out after 2s\n"}`,
		`{"Action":"fail","Package":"example.com/m/internal/a","Elapsed":2.01}`,
		`{"Action":"run","Package":"example.com/m/internal/b","Test":"TestOk"}`,
		`{"Action":"pass","Package":"example.com/m/internal/b","Test":"TestOk","Elapsed":0.1}`,
		`{"Action":"pass","Package":"example.com/m/internal/b","Elapsed":0.1}`,
	), mod)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"internal/a.TestHang"}; !slices.Equal(res.Failed, want) {
		t.Errorf("failed %v, want %v", res.Failed, want)
	}
	if !strings.Contains(res.Output["internal/a.TestHang"], "test timed out after 2s") {
		t.Errorf("output %v", res.Output)
	}
	if res.Suite != 200*time.Millisecond || len(res.Times) != 2 {
		t.Errorf("a hung test counted a time: suite %s, times %v", res.Suite, res.Times)
	}
	// A package that fails with every test finished (it did not build) keeps
	// the package failure.
	res, _ = ParseResults(jsonl(
		`{"Action":"run","Package":"example.com/m/internal/c","Test":"TestX"}`,
		`{"Action":"pass","Package":"example.com/m/internal/c","Test":"TestX","Elapsed":0.1}`,
		`{"Action":"fail","Package":"example.com/m/internal/c","Elapsed":0.2}`), mod)
	if want := []string{"internal/c (package failed)"}; !slices.Equal(res.Failed, want) {
		t.Errorf("failed %v, want %v", res.Failed, want)
	}
}

func lines(s string) []string { return strings.Split(strings.TrimRight(s, "\n"), "\n") }

// tests is go test -json output of top-level tests that took the given
// seconds each, plus a subtest whose time is already in its parent's.
func tests(seconds ...float64) *strings.Reader {
	var ev []string
	for i, s := range seconds {
		ev = append(ev, `{"Action":"pass","Package":"example.com/m/internal/p","Test":"Test`+string(rune('A'+i))+`","Elapsed":`+strconv.FormatFloat(s, 'f', -1, 64)+`}`)
	}
	ev = append(ev, `{"Action":"pass","Package":"example.com/m/internal/p","Test":"TestA/sub","Elapsed":9}`,
		`{"Action":"pass","Package":"example.com/m/internal/p","Elapsed":30}`)
	return jsonl(ev...)
}

// DEC-BUILD-TIME-REPORTED-NOT-JUDGED, PER-MAINTAINER-001.C5: the round's result never
// depends on measured time. Every time over its target with all tests passing
// passes, with a warning naming the time and the target; a failing test with
// every time under its target fails; a time exactly at its target passes with
// no warning. Every round reports the checks' time, the suite's time and its
// slowest tests, and a warning never carries the failure marker.
// PER-MAINTAINER-001.C5
func TestRoundResultNeverDependsOnTime(t *testing.T) {
	t.Setenv("GITHUB_STEP_SUMMARY", "")
	tg := Targets{Build: time.Minute, Suite: 3 * time.Second, Test: time.Second, Timeout: time.Minute}
	p := platform()
	cases := []struct {
		name    string
		seconds []float64
		took    time.Duration
		failing bool
		warn    []string // the warnings, in order
	}{
		{"every time over its target, all passing", []float64{0.9, 0.7, 1.8, 0.4}, tg.Build + time.Second, false, []string{
			"warning: the build checks took 1m1s, over the build target of 1m0s",
			"warning: the fast suite took 3.8s, over the suite target of 3s",
			"warning: internal/p.TestC took 1.8s, over the per-test target of 1s: a candidate to mark slow"}},
		{"a failing test, every time under its target", []float64{0.5, 0.5}, time.Second, true, nil},
		{"every time exactly at its target", []float64{1, 1, 1}, tg.Build, false, nil},
		{"just over each target by a millisecond", []float64{1.001, 1, 1}, tg.Build + time.Millisecond, false, []string{
			"warning: the build checks took 1m0.001s, over the build target of 1m0s",
			"warning: the fast suite took 3.001s, over the suite target of 3s",
			"warning: internal/p.TestA took 1.001s, over the per-test target of 1s: a candidate to mark slow"}},
	}
	for _, c := range cases {
		res, err := ParseResults(tests(c.seconds...), mod)
		if err != nil {
			t.Fatal(err)
		}
		failed := res.Failed
		if c.failing {
			failed = append(slices.Clone(failed), "internal/p.TestFails")
		}
		var w bytes.Buffer
		timeReport(&w, res, c.took, tg)
		code := finish(&w, "Build checks", failed)
		out := lines(w.String())
		var warnings, markers []string
		for _, l := range out {
			if strings.HasPrefix(l, "warning: ") {
				warnings = append(warnings, l)
			}
			if f, ok := strings.CutPrefix(l, marker+p+" "); ok {
				markers = append(markers, f)
			}
		}
		if !slices.Equal(warnings, c.warn) {
			t.Errorf("%s: warnings %q, want %q", c.name, warnings, c.warn)
		}
		if c.failing && (code != 1 || !slices.Equal(markers, []string{"internal/p.TestFails"})) {
			t.Errorf("%s: exit %d, markers %q", c.name, code, markers)
		}
		if !c.failing && (code != 0 || len(markers) != 0 || out[len(out)-1] != "Build checks: all passed on "+p) {
			t.Errorf("%s: exit %d, markers %q\n%s", c.name, code, markers, w.String())
		}
		// Every round reports the three times, against their targets.
		for _, want := range []string{"time: build checks took ", " (target 1m0s)", "time: the fast suite took ", " (target 3s)", "time: slowest: internal/p.Test"} {
			if !strings.Contains(w.String(), want) {
				t.Errorf("%s: report lacks %q\n%s", c.name, want, w.String())
			}
		}
	}
}

// DEC-BUILD-TIME-REPORTED-NOT-JUDGED, PER-MAINTAINER-001.C5: a time
// served from the test cache is marked cached, in the suite line, among the
// slowest tests and in a test's candidate warning, and a test over the
// per-test target is named a candidate to mark slow whether cached or not.
func TestTimeReportMarksCachedTimes(t *testing.T) {
	tg := Targets{Build: time.Minute, Suite: time.Minute, Test: 100 * time.Millisecond, Timeout: time.Minute}
	cached, err := ParseResults(slowPkg(true, 1.35), mod)
	if err != nil {
		t.Fatal(err)
	}
	var w bytes.Buffer
	timeReport(&w, cached, 0, tg)
	for _, want := range []string{
		"time: the fast suite took 1.35s (target 1m0s), 1.35s of it from the test cache",
		"time: slowest: p.TestSlow 1.35s (cached)",
		"warning: p.TestSlow took 1.35s (cached), over the per-test target of 100ms: a candidate to mark slow",
	} {
		if !strings.Contains(w.String(), want) {
			t.Errorf("cached: report lacks %q\n%s", want, w.String())
		}
	}
	fresh, _ := ParseResults(slowPkg(false, 1.35), mod)
	w.Reset()
	timeReport(&w, fresh, 0, tg)
	for _, want := range []string{"1.35s (target 1m0s), 0s of it from the test cache", "warning: p.TestSlow took 1.35s, over the per-test target of 100ms: a candidate to mark slow"} {
		if !strings.Contains(w.String(), want) {
			t.Errorf("fresh: report lacks %q\n%s", want, w.String())
		}
	}
	if strings.Contains(w.String(), "(cached)") {
		t.Errorf("fresh: a fresh time was marked cached\n%s", w.String())
	}
}

// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: the checks tool has no tuning values of
// its own: it refuses to run, before any check starts, when a target, the hard
// limit or the
// full run's workflow file is not given, or a value is not above zero.
// DEC-STATIC-ANALYSIS-GATE: the gate's inputs are not flags, so neither round
// nor full takes one that names a linter, a configuration, an exceptions list
// or a main ref, and full takes no flag or argument at all.
// PER-MAINTAINER-001.C5, PER-MAINTAINER-001.C6
func TestChecksRefuseAMissingTuningFlag(t *testing.T) {
	targets := []string{"round", "-build-target", "60s", "-suite-target", "30s", "-test-target", "1s", "-test-timeout", "3m", "-check-timeout", "5m"}
	with := func(args ...string) []string { return append(slices.Clone(targets), args...) }
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"round", "-suite-target", "30s", "-test-target", "1s", "-test-timeout", "3m", "-check-timeout", "5m"}, "missing required flag -build-target"},
		{[]string{"round", "-build-target", "60s", "-test-target", "1s", "-test-timeout", "3m", "-check-timeout", "5m"}, "missing required flag -suite-target"},
		{[]string{"round", "-build-target", "60s", "-suite-target", "30s", "-test-timeout", "3m", "-check-timeout", "5m"}, "missing required flag -test-target"},
		{[]string{"round", "-build-target", "60s", "-suite-target", "30s", "-test-target", "1s", "-check-timeout", "5m"}, "missing required flag -test-timeout"},
		{[]string{"round", "-build-target", "60s", "-suite-target", "30s", "-test-target", "1s", "-test-timeout", "3m"}, "missing required flag -check-timeout"},
		{[]string{"round", "-build-target", "60s", "-suite-target", "30s", "-test-target", "1s", "-test-timeout", "3m", "-check-timeout", "0s"}, "-check-timeout must be above zero"},
		{[]string{"round", "-build-target", "60s", "-suite-target", "30s", "-test-target", "1s", "-test-timeout", "3m", "-check-timeout", "-1s"}, "-check-timeout must be above zero"},
		{[]string{"round"}, "missing required flag -build-target, -suite-target, -test-target, -test-timeout, -check-timeout"},
		{[]string{"round", "-build-target", "60s", "-suite-target", "0s", "-test-target", "1s", "-test-timeout", "3m", "-check-timeout", "5m"}, "-suite-target must be above zero"},
		{[]string{"round", "-build-target", "60s", "-suite-target", "30s", "-test-target", "1s", "-test-timeout", "0s", "-check-timeout", "5m"}, "-test-timeout must be above zero"},
		{with("-base", "main"), "flag provided but not defined: -base"},
		{with("-lint-config", "lax.json"), "flag provided but not defined: -lint-config"},
		{with("-lint-exceptions", "other/lint-exceptions.json"), "flag provided but not defined: -lint-exceptions"},
		{with("-lint-main-ref", "HEAD"), "flag provided but not defined: -lint-main-ref"},
		{with("-lint", "/bin/true"), "flag provided but not defined: -lint"},
		{with("extra"), `unexpected argument "extra"`},
		{[]string{"full"}, "missing required flag -test-timeout, -check-timeout"},
		{[]string{"full", "-check-timeout", "5m"}, "missing required flag -test-timeout"},
		{[]string{"full", "-test-timeout", "20m"}, "missing required flag -check-timeout"},
		{[]string{"full", "-test-timeout", "0s", "-check-timeout", "5m"}, "-test-timeout must be above zero"},
		{[]string{"full", "-test-timeout", "20m", "-check-timeout", "0s"}, "-check-timeout must be above zero"},
		{[]string{"full", "-test-timeout", "20m", "-check-timeout", "5m", "-lint-main-ref", "HEAD"}, "flag provided but not defined: -lint-main-ref"},
		{[]string{"full", "-test-timeout", "20m", "-check-timeout", "5m", "extra"}, `unexpected argument "extra"`},
		{[]string{"daily"}, "missing required flag -workflow"},
		{[]string{"daily", "-workflow", ""}, "-workflow must name a workflow file"},
	}
	for _, c := range cases {
		var stdout, stderr bytes.Buffer
		code := run(c.args, &stdout, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), c.want) || stdout.Len() != 0 {
			t.Errorf("%q: exit %d, stdout %q, stderr %q; want exit 2 and %q", c.args, code, stdout.String(), stderr.String(), c.want)
		}
	}
	if b, err := roundFlags(targets[1:], &bytes.Buffer{}); err != nil || b != (Targets{time.Minute, 30 * time.Second, time.Second, 3 * time.Minute, 5 * time.Minute}) {
		t.Errorf("%q: %+v, %v", targets, b, err)
	}
	if l, c, err := fullFlags([]string{"-test-timeout", "20m", "-check-timeout", "5m"}, &bytes.Buffer{}); err != nil || l != 20*time.Minute || c != 5*time.Minute {
		t.Errorf("full -test-timeout 20m -check-timeout 5m: %v, %v, %v", l, c, err)
	}
	// The smallest positive limit is accepted: the refusal is at zero.
	if _, c, err := fullFlags([]string{"-test-timeout", "1ns", "-check-timeout", "1ns"}, &bytes.Buffer{}); err != nil || c != time.Nanosecond {
		t.Errorf("full -check-timeout 1ns: %v, %v", c, err)
	}
	if w, err := dailyFlags([]string{"-workflow", "daily.yml"}, &bytes.Buffer{}); err != nil || w != "daily.yml" {
		t.Errorf("daily -workflow daily.yml: %q, %v", w, err)
	}
}

// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: the full run's test invocation forces
// every test, slow ones included, to re-run (-count=1, no -short), so no cached
// result is reused even where a cache was restored; the check round's runs the
// whole fast suite with no -count, so the test cache reuses what has not
// changed.
// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: the round runs the whole fast suite, never
// a selection of packages.
// PER-MAINTAINER-001.C5
func TestFullRunForcesReRunsAndTheRoundDoesNot(t *testing.T) {
	full := fullTestArgs(20 * time.Minute)
	if !slices.Contains(full, "-count=1") || slices.Contains(full, "-short") || full[len(full)-1] != "./..." {
		t.Errorf("full run: go %v, want every test with -count=1", full)
	}
	round := roundTestArgs(3 * time.Minute)
	for _, a := range round {
		if strings.HasPrefix(a, "-count") {
			t.Errorf("check round: go %v forces re-runs with %s", round, a)
		}
	}
	if !slices.Contains(round, "-short") || round[len(round)-1] != "./..." || round[0] != "test" {
		t.Errorf("check round: go %v, want the whole fast suite", round)
	}
}

// DEC-BUILD-TIME-REPORTED-NOT-JUDGED, PER-MAINTAINER-001.C5: the round runs the tests under
// the configured hard time limit.
// PER-MAINTAINER-001.C5
func TestRoundRunsTestsUnderTheHardLimit(t *testing.T) {
	if got := roundTestArgs(3 * time.Minute); !slices.Contains(got, "-timeout") || got[slices.Index(got, "-timeout")+1] != "3m0s" {
		t.Errorf("check round: go %v, want -timeout 3m0s", got)
	}
}

// DEC-BUILD-TIME-REPORTED-NOT-JUDGED, PER-MAINTAINER-001.C5: the full run runs every
// test under the configured hard time limit.
// PER-MAINTAINER-001.C5
func TestFullRunRunsTestsUnderTheHardLimit(t *testing.T) {
	got := fullTestArgs(20 * time.Minute)
	if i := slices.Index(got, "-timeout"); i < 0 || got[i+1] != "20m0s" {
		t.Errorf("full run: go %v, want -timeout 20m0s", got)
	}
}

// limitRow is one hard time limit the Taskfile defines and the task that must
// pass it as the one command of the task.
type limitRow struct {
	variable, task, command string
}

// fullCommand and roundCommand are the one command each check task must run,
// which passes its hard time limits from the Taskfile's variables.
const (
	fullCommand  = "go run ./internal/tools/checks full -test-timeout {{.FULL_TEST_TIMEOUT}} -check-timeout {{.CHECK_TIMEOUT}}"
	roundCommand = "go run ./internal/tools/checks round -build-target {{.BUILD_TARGET}} -suite-target {{.SUITE_TARGET}} -test-target {{.TEST_TARGET}} -test-timeout {{.TEST_TIMEOUT}} -check-timeout {{.CHECK_TIMEOUT}}"
)

// limitRows is every hard time limit held below a job limit: the full run's
// test limit (against the daily job), and the non-test commands' limit of the
// round and of the full run (against every workflow job discovered running
// them).
var limitRows = []limitRow{
	{"FULL_TEST_TIMEOUT", "check:full", fullCommand},
	{"CHECK_TIMEOUT", "check:full", fullCommand},
	{"CHECK_TIMEOUT", "check:round", roundCommand},
}

// dailyJob is the one job the daily full run's test limit is held below.
const dailyWorkflow, dailyJob = "daily.yml", "check-full"

// taskLimit reads the hard time limit variable from the Taskfile and returns
// it, or why it cannot count. The limit counts only when the task's one command
// is exactly the wanted command, which passes the variable, and no task-level
// var or env shadows it.
func taskLimit(r limitRow, taskfile []byte) (time.Duration, string) {
	var tf struct {
		Vars  map[string]string `yaml:"vars"`
		Tasks map[string]struct {
			Cmds []any          `yaml:"cmds"`
			Vars map[string]any `yaml:"vars"`
			Env  map[string]any `yaml:"env"`
		} `yaml:"tasks"`
	}
	if err := yaml.Unmarshal(taskfile, &tf); err != nil {
		return 0, "Taskfile: " + err.Error()
	}
	limit, err := time.ParseDuration(tf.Vars[r.variable])
	if err != nil || limit <= 0 {
		return 0, r.variable + " " + strconv.Quote(tf.Vars[r.variable]) + " is not a positive duration"
	}
	task := tf.Tasks[r.task]
	if _, shadowed := task.Vars[r.variable]; shadowed {
		return 0, r.task + " overrides " + r.variable + " in its own vars"
	}
	if _, shadowed := task.Env[r.variable]; shadowed {
		return 0, r.task + " overrides " + r.variable + " in its own env"
	}
	if len(task.Cmds) != 1 {
		return 0, "the " + r.task + " command does not pass {{." + r.variable + "}}: it must be exactly one command"
	}
	if cmd, ok := task.Cmds[0].(string); !ok || strings.TrimSpace(cmd) != r.command {
		return 0, "the " + r.task + " command does not pass {{." + r.variable + "}}: it must be exactly " + strconv.Quote(r.command)
	}
	return limit, ""
}

// belowJob is why limit is not strictly below minutes, or "".
func belowJob(limit time.Duration, minutes int) string {
	if jl := time.Duration(minutes) * time.Minute; limit >= jl {
		return "hard time limit " + limit.String() + " is not below the job limit " + jl.String()
	}
	return ""
}

// dailyRefusal is the guard that the full run's test limit sits strictly below
// the daily job's limit: it reads the Taskfile and the workflow and returns why
// they break that, or "" when they hold.
func dailyRefusal(r limitRow, taskfile, workflow []byte) string {
	limit, why := taskLimit(r, taskfile)
	if why != "" {
		return why
	}
	var d struct {
		Jobs map[string]struct {
			With struct {
				Task    string `yaml:"task"`
				Minutes int    `yaml:"timeout-minutes"`
			} `yaml:"with"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(workflow, &d); err != nil {
		return "workflow: " + err.Error()
	}
	job := d.Jobs[dailyJob].With
	if job.Task != r.task {
		return "the " + dailyWorkflow + " " + dailyJob + " job runs task " + strconv.Quote(job.Task) + ", not " + r.task
	}
	if job.Minutes <= 0 {
		return "the " + dailyWorkflow + " " + dailyJob + " job has no timeout-minutes"
	}
	return belowJob(limit, job.Minutes)
}

// workflowJob is the part of a workflow job the discovery reads.
type workflowJob struct {
	Uses    string         `yaml:"uses"`
	With    map[string]any `yaml:"with"`
	Timeout any            `yaml:"timeout-minutes"`
	Steps   []struct {
		Run string `yaml:"run"`
	} `yaml:"steps"`
}

// runsTask matches a step that runs the check round or the full run by name,
// or the task a reusable workflow's input names.
var runsTask = regexp.MustCompile(`\btask\s+(check:(?:round|full)\b|\$\{\{\s*inputs\.([\w-]+)\s*\}\})`)

// runsChecksDirectly matches a step that starts the checks tool's round or full
// subcommand itself, in any spelling of the path and across line
// continuations, and not through the guarded task: the only allowed way to
// either is `task check:round` or `task check:full`. Other subcommands
// (pin-times, lint-pin, daily) do not match.
var runsChecksDirectly = regexp.MustCompile(`internal/tools/checks(?:[^\n\\]|\\\n)*?[\s"'](?:round|full)\b`)

// checkJob is one workflow job that runs the round or the full run, with the
// minutes of its job limit, or why that cannot be judged.
type checkJob struct {
	where, task string
	minutes     int
	why         string
}

// discoverCheckJobs scans every workflow in dir for the jobs that run
// `task check:round` or `task check:full`, directly or through a reusable
// workflow of the same directory, and reads each job's limit. A job whose task
// or limit cannot be read as a plain value is returned with why set, never
// skipped.
func discoverCheckJobs(dir string) ([]checkJob, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.y*ml"))
	if err != nil {
		return nil, err
	}
	workflows := map[string]map[string]workflowJob{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var w struct {
			Jobs map[string]workflowJob `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(raw, &w); err != nil {
			return nil, errors.New(filepath.Base(f) + ": " + err.Error())
		}
		workflows[filepath.Base(f)] = w.Jobs
	}
	// A reusable workflow's job that runs the task an input names, and the
	// input.
	type callee struct{ input, timeout string }
	reusable := map[string]callee{}
	var jobs []checkJob
	for _, file := range slices.Sorted(maps.Keys(workflows)) {
		for _, name := range slices.Sorted(maps.Keys(workflows[file])) {
			j := workflows[file][name]
			for _, st := range j.Steps {
				if runsChecksDirectly.MatchString(st.Run) {
					jobs = append(jobs, checkJob{where: file + " " + name, why: "a step runs the checks tool's round or full directly, with a limit this guard cannot compare; the only allowed path is task check:round or task check:full"})
					continue
				}
				m := runsTask.FindStringSubmatch(st.Run)
				if m == nil {
					continue
				}
				if m[2] != "" {
					reusable[file] = callee{input: m[2], timeout: fmt.Sprint(j.Timeout)}
					continue
				}
				cj := checkJob{where: file + " " + name, task: m[1]}
				cj.minutes, cj.why = plainMinutes(j.Timeout)
				jobs = append(jobs, cj)
			}
		}
	}
	for _, file := range slices.Sorted(maps.Keys(workflows)) {
		for _, name := range slices.Sorted(maps.Keys(workflows[file])) {
			j := workflows[file][name]
			c, ok := reusable[strings.TrimPrefix(j.Uses, "./.github/workflows/")]
			if !ok {
				continue
			}
			cj := checkJob{where: file + " " + name}
			task, _ := j.With[c.input].(string)
			if task == "" {
				cj.why = "it omits the input " + strconv.Quote(c.input) + " that names the task its workflow runs"
				jobs = append(jobs, cj)
				continue
			}
			if strings.Contains(task, "${{") {
				cj.why = "its task " + strconv.Quote(task) + " is an expression"
				jobs = append(jobs, cj)
				continue
			}
			if task != "check:round" && task != "check:full" {
				continue // another task, with its own limits
			}
			cj.task = task
			if m := regexp.MustCompile(`^\$\{\{\s*inputs\.([\w-]+)\s*\}\}$`).FindStringSubmatch(c.timeout); m != nil {
				cj.minutes, cj.why = plainMinutes(j.With[m[1]])
			} else {
				cj.minutes, cj.why = plainMinutes(c.timeout)
			}
			jobs = append(jobs, cj)
		}
	}
	return jobs, nil
}

// plainMinutes reads a job limit that is a plain positive integer.
func plainMinutes(v any) (int, string) {
	switch m := v.(type) {
	case int:
		if m > 0 {
			return m, ""
		}
	case string:
		if n, err := strconv.Atoi(m); err == nil && n > 0 {
			return n, ""
		}
	}
	return 0, "its timeout-minutes " + strconv.Quote(fmt.Sprint(v)) + " is not a plain positive integer"
}

// checkTimeoutRefusals holds the non-test commands' hard time limit strictly
// below the job limit of every workflow job found in dir that runs the round
// or the full run; a job it cannot judge is a refusal, and finding no such job
// at all is one too.
func checkTimeoutRefusals(taskfile []byte, dir string) []string {
	jobs, err := discoverCheckJobs(dir)
	if err != nil {
		return []string{err.Error()}
	}
	var refusals []string
	limits := map[string]time.Duration{}
	for _, r := range limitRows {
		if r.variable != "CHECK_TIMEOUT" {
			continue
		}
		limit, why := taskLimit(r, taskfile)
		if why != "" {
			refusals = append(refusals, why)
		}
		limits[r.task] = limit
	}
	seen := map[string]bool{}
	for _, j := range jobs {
		seen[j.task] = true
		switch {
		case j.why != "":
			refusals = append(refusals, "the job "+j.where+" cannot be judged: "+j.why)
		case limits[j.task] > 0:
			if why := belowJob(limits[j.task], j.minutes); why != "" {
				refusals = append(refusals, "the job "+j.where+" ("+j.task+"): "+why)
			}
		}
	}
	for task := range limits {
		if !seen[task] {
			refusals = append(refusals, "no workflow job runs "+task)
		}
	}
	return refusals
}

// limitFiles writes a Taskfile and the daily workflow for r with the
// variable's value, the task's one command and the job's limit.
func limitFiles(r limitRow, limit, command string, minutes int) (taskfile, workflow []byte) {
	taskfile = []byte("vars:\n  " + r.variable + ": " + limit + "\ntasks:\n  " + r.task + ":\n    cmds:\n      - " + command + "\n")
	workflow = []byte("jobs:\n  " + dailyJob + ":\n    with:\n      task: " + r.task + "\n      timeout-minutes: " + strconv.Itoa(minutes) + "\n")
	return
}

// PER-MAINTAINER-001.C5, DEC-BUILD-TIME-REPORTED-NOT-JUDGED: the real Taskfile and workflows hold the full run's test
// limit strictly below the daily job's limit, and the non-test commands' limit
// strictly below the job limit of every workflow job that runs the round or
// the full run, found by scanning the workflows.
func TestHardTimeLimitsAreBelowTheJobLimits(t *testing.T) {
	task, err := os.ReadFile("../../../Taskfile.yml")
	if err != nil {
		t.Fatal(err)
	}
	daily, err := os.ReadFile("../../../.github/workflows/" + dailyWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	if why := dailyRefusal(limitRows[0], task, daily); why != "" {
		t.Errorf("%s for %s: %s", limitRows[0].variable, limitRows[0].task, why)
	}
	for _, why := range checkTimeoutRefusals(task, "../../../.github/workflows") {
		t.Errorf("CHECK_TIMEOUT: %s", why)
	}
}

// PER-MAINTAINER-001.C5, DEC-BUILD-TIME-REPORTED-NOT-JUDGED: the daily job's
// guard of the full run's test limit: a limit one minute below the job limit
// holds, the job limit itself (equal) and one minute above it are refused, a
// hardcoded limit is refused whatever the variable says, and a job that runs
// another task is refused; the Taskfile bypasses (a second command, a task-level
// override) are refused for every hard time limit the Taskfile defines.
func TestHardTimeLimitGuardBoundaryAndBypass(t *testing.T) {
	r := limitRows[0]
	for _, jobMinutes := range []int{10, 30} {
		below, equal, above := strconv.Itoa(jobMinutes-1)+"m", strconv.Itoa(jobMinutes)+"m", strconv.Itoa(jobMinutes+1)+"m"
		for _, c := range []struct{ name, limit, command, want string }{
			{"one minute below", below, r.command, ""},
			{"equal", equal, r.command, "is not below the job limit"},
			{"above", above, r.command, "is not below the job limit"},
			{"hardcoded", below, strings.Replace(r.command, "{{."+r.variable+"}}", "45m", 1), "does not pass"},
		} {
			tf, wf := limitFiles(r, c.limit, c.command, jobMinutes)
			got := dailyRefusal(r, tf, wf)
			if c.want == "" && got != "" || !strings.Contains(got, c.want) {
				t.Errorf("job %dm, %s: refusal %q, want %q", jobMinutes, c.name, got, c.want)
			}
		}
	}
	tf, wf := limitFiles(r, "9m", r.command, 10)
	wf = bytes.Replace(wf, []byte("task: "+r.task), []byte("task: other"), 1)
	if got := dailyRefusal(r, tf, wf); !strings.Contains(got, "not "+r.task) {
		t.Errorf("wrong task: refusal %q", got)
	}
	for _, r := range limitRows {
		// The command in force is judged, not any command that mentions the variable.
		base, _ := limitFiles(r, "9m", r.command, 10)
		for _, c := range []struct{ name, old, new, want string }{
			{"hardcoded", "{{." + r.variable + "}}", "45m", "does not pass"},
			{"second hardcoded command", "      - " + r.command + "\n", "      - " + r.command + "\n      - go run ./internal/tools/checks full -test-timeout 45m\n", "exactly one command"},
			{"leading echo naming the variable", "      - " + r.command + "\n", "      - echo \"{{." + r.variable + "}}\"\n      - go run ./internal/tools/checks full -test-timeout 45m\n", "exactly one command"},
			{"task-level var override", "    cmds:\n", "    vars:\n      " + r.variable + ": 45m\n    cmds:\n", "overrides " + r.variable},
			{"task-level env override", "    cmds:\n", "    env:\n      " + r.variable + ": 45m\n    cmds:\n", "overrides " + r.variable},
		} {
			tf := bytes.Replace(base, []byte(c.old), []byte(c.new), 1)
			if _, got := taskLimit(r, tf); !strings.Contains(got, c.want) {
				t.Errorf("%s %s %s: refusal %q, want %q", r.variable, r.task, c.name, got, c.want)
			}
		}
	}
}

// reusableWorkflow is a synthetic reusable workflow that runs the task its
// caller names, with the job limit its caller gives.
const reusableWorkflow = `on:
  workflow_call:
jobs:
  check:
    timeout-minutes: ${{ inputs.timeout-minutes }}
    steps:
      - run: task ${{ inputs.task }}
`

// checkTimeoutFixture writes a Taskfile that holds both check tasks to their
// one command with CHECK_TIMEOUT at limit, and a workflow directory with a
// reusable workflow, a round caller at 10 minutes and a full caller at 30,
// plus the extra workflow files.
func checkTimeoutFixture(t *testing.T, limit string, extra map[string]string) (taskfile []byte, dir string) {
	t.Helper()
	taskfile = []byte("vars:\n  CHECK_TIMEOUT: " + limit + "\ntasks:\n  check:round:\n    cmds:\n      - " + roundCommand + "\n  check:full:\n    cmds:\n      - " + fullCommand + "\n")
	dir = t.TempDir()
	files := map[string]string{
		"checks.yml": reusableWorkflow,
		"ci.yml":     "jobs:\n  check-round:\n    uses: ./.github/workflows/checks.yml\n    with:\n      task: check:round\n      timeout-minutes: 10\n",
		"daily.yml":  "jobs:\n  check-full:\n    uses: ./.github/workflows/checks.yml\n    with:\n      task: check:full\n      timeout-minutes: 30\n",
	}
	for k, v := range extra {
		files[k] = v
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return taskfile, dir
}

// PER-MAINTAINER-001.C5, DEC-BUILD-TIME-REPORTED-NOT-JUDGED: the guard of the
// non-test commands' hard time limit finds every job that runs the round or the
// full run by scanning the workflows, so a job added later is held to the
// limit too: one minute below its limit passes, equal and above are refused,
// and a job it cannot judge is refused, never skipped.
func TestCheckTimeoutIsBelowEveryDiscoveredJob(t *testing.T) {
	newJob := func(minutes string) map[string]string {
		return map[string]string{"extra.yml": "jobs:\n  more:\n    uses: ./.github/workflows/checks.yml\n    with:\n      task: check:round\n      timeout-minutes: " + minutes + "\n"}
	}
	direct := func(minutes string) map[string]string {
		return map[string]string{"direct.yml": "jobs:\n  mine:\n    timeout-minutes: " + minutes + "\n    steps:\n      - run: task check:full\n"}
	}
	directStep := func(run string) map[string]string {
		return map[string]string{"direct.yml": "jobs:\n  mine:\n    timeout-minutes: 1000\n    steps:\n      - run: |\n          " + strings.ReplaceAll(run, "\n", "\n          ") + "\n"}
	}
	for _, c := range []struct {
		name, limit string
		extra       map[string]string
		want        string // "" holds
	}{
		{"the workflows as they are", "9m", nil, ""},
		{"the shortest job at its limit", "10m", nil, "ci.yml check-round"},
		{"a new job whose limit is one minute above the hard time limit", "9m", newJob("10"), ""},
		{"a new job whose limit is one minute below the hard time limit", "9m", newJob("8"), "extra.yml more"},
		{"a new job whose limit equals the hard time limit", "9m", newJob("9"), "is not below the job limit 9m0s"},
		{"a new job whose limit is below the hard time limit", "9m", newJob("7"), "extra.yml more"},
		{"a new job far above a short hard time limit", "5m", newJob("6"), ""},
		{"a new direct job one minute above the limit", "9m", direct("10"), ""},
		{"a new direct job equal to the limit", "9m", direct("9"), "direct.yml mine"},
		{"a new job with an expression limit", "9m", newJob("${{ vars.MINUTES }}"), "cannot be judged"},
		{"a new job with no limit", "9m", map[string]string{"extra.yml": "jobs:\n  more:\n    uses: ./.github/workflows/checks.yml\n    with:\n      task: check:round\n"}, "cannot be judged"},
		{"a new job whose task is an expression", "9m", map[string]string{"extra.yml": "jobs:\n  more:\n    uses: ./.github/workflows/checks.yml\n    with:\n      task: ${{ vars.T }}\n      timeout-minutes: 30\n"}, "cannot be judged"},
		{"a direct run of the round", "9m", directStep("go run ./internal/tools/checks round -check-timeout 99h"), "direct.yml mine"},
		{"a direct run of the full run", "9m", directStep("go run ./internal/tools/checks full -test-timeout 3m -check-timeout 99h"), "direct.yml mine"},
		{"a direct run across a line continuation", "9m", directStep("go run ./internal/tools/checks \\\n  round -check-timeout 99h"), "direct.yml mine"},
		{"a built tool run directly", "9m", directStep("go build -o c ./internal/tools/checks && ./c full -check-timeout 99h"), "direct.yml mine"},
		{"a direct pin-times", "9m", directStep("go run ./internal/tools/checks pin-times ."), ""},
		{"a caller without the task input", "9m", map[string]string{"extra.yml": "jobs:\n  more:\n    uses: ./.github/workflows/checks.yml\n    with:\n      timeout-minutes: 30\n"}, "extra.yml more"},
		{"a new job of another task", "9m", map[string]string{"extra.yml": "jobs:\n  more:\n    uses: ./.github/workflows/checks.yml\n    with:\n      task: release:clean-host\n      timeout-minutes: 1\n"}, ""},
	} {
		tf, dir := checkTimeoutFixture(t, c.limit, c.extra)
		got := strings.Join(checkTimeoutRefusals(tf, dir), "; ")
		if c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("%s: refusal %q, want %q", c.name, got, c.want)
		}
	}
}

// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: each failure is named with its platform on a
// marker line and in the run summary, and the daily verdict reads exactly
// those lines back from a run's log.
func TestFailuresAreNamedByPlatform(t *testing.T) {
	failed := []string{"internal/a.TestX", "internal/b (package failed)"}
	lines := FailureLines("linux/amd64", failed)
	sum := Summary("Full run", "linux/amd64", failed)
	for _, f := range failed {
		if !strings.Contains(sum, "`linux/amd64` `"+f+"`") {
			t.Errorf("summary lacks %s:\n%s", f, sum)
		}
	}
	if !strings.Contains(Summary("Full run", "darwin/arm64", nil), "All checks passed") {
		t.Error("a clean summary")
	}
	log := "check-full (macos-15)\tRun task check:full\t2026-12-12T16:03:00Z === RUN TestX\n" +
		"check-full (ubuntu-24.04)\tRun task check:full\t2026-12-12T16:03:01Z " + lines[0] + "\n" +
		"check-full (ubuntu-24.04)\tRun task check:full\t2026-12-12T16:03:01Z " + lines[1] + "\n" +
		"check-full (ubuntu-24.04)\tRun task check:full\t2026-12-12T16:03:01Z " + lines[0] + "\n"
	got := FailuresInLog(log)
	want := []string{"linux/amd64 internal/a.TestX", "linux/amd64 internal/b (package failed)"}
	if !slices.Equal(got, want) {
		t.Errorf("failures in log %v, want %v", got, want)
	}
}

// fakeGh answers gh with canned output and records what it was asked, with
// the body of each call that passes one in a file (--input). With a platform,
// the platform answers instead.
type fakeGh struct {
	list     string
	listErr  error
	log      string
	logErr   error
	asked    [][]string
	bodies   []string
	platform *fakePlatform
}

func (f *fakeGh) run(args ...string) (string, error) {
	f.asked = append(f.asked, args)
	body := ""
	if i := slices.Index(args, "--input"); i >= 0 && i+1 < len(args) {
		b, err := os.ReadFile(args[i+1])
		if err != nil {
			return "", err
		}
		body = string(b)
	}
	f.bodies = append(f.bodies, body)
	if f.platform != nil {
		return f.platform.answer(args, body)
	}
	if args[0] == "run" && args[1] == "list" {
		return f.list, f.listErr
	}
	return f.log, f.logErr
}

// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: the daily verdict is the latest completed
// full run on main, started by the schedule or by hand, so a run started by
// hand after a fix clears a red verdict; a run of another branch, or started
// by any other event, never counts.
// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: the first line is exactly one word, green,
// red, none or unknown; on red it gives the run's link and one line per
// failing test naming its platform, package and test name.
// PER-MAINTAINER-001.C5
func TestDailyVerdict(t *testing.T) {
	url := "https://github.com/o/r/actions/runs/"
	failLog := "j\ts\t2026-12-12T16:00:00Z " + marker + "darwin/arm64 internal/core.TestStaleHolds\n" +
		"j\ts\t2026-12-12T16:00:00Z " + marker + "linux/amd64 internal/core.TestStaleHolds\n"
	run := func(id, conclusion, event, branch string) string {
		return `{"databaseId":` + id + `,"conclusion":"` + conclusion + `","url":"u` + id + `","event":"` + event + `","headBranch":"` + branch + `"}`
	}
	list := func(runs ...string) string { return "[" + strings.Join(runs, ",") + "]" }
	cases := []struct {
		name string
		gh   fakeGh
		want []string
	}{
		{"gh unavailable", fakeGh{listErr: errors.New("exec: \"gh\": executable file not found\nmore")},
			[]string{"unknown", `cannot read the full runs: exec: "gh": executable file not found`}},
		{"workflow not on main yet", fakeGh{listErr: errors.New("HTTP 404: workflow daily.yml not found on the default branch")}, []string{"none"}},
		{"unreadable answer", fakeGh{list: "<html>"}, []string{"unknown"}},
		{"no run yet", fakeGh{list: "[]"}, []string{"none"}},
		{"only cancelled runs", fakeGh{list: list(run("3", "cancelled", "schedule", "main"))}, []string{"none"}},
		{"scheduled green", fakeGh{list: `[{"databaseId":7,"conclusion":"success","url":"` + url + `7","event":"schedule","headBranch":"main"}]`}, []string{"green", url + "7 (scheduled)"}},
		{"started by hand, green", fakeGh{list: list(run("7", "success", "workflow_dispatch", "main"))}, []string{"green", "u7 (started by hand)"}},
		{"started by hand after a scheduled red clears it", fakeGh{list: list(run("10", "success", "workflow_dispatch", "main"), run("9", "failure", "schedule", "main"))},
			[]string{"green", "u10 (started by hand)"}},
		{"started by hand and red after a scheduled green", fakeGh{list: list(run("10", "failure", "workflow_dispatch", "main"), run("9", "success", "schedule", "main")), log: failLog},
			[]string{"red", "u10 (started by hand)", "darwin/arm64 internal/core.TestStaleHolds", "linux/amd64 internal/core.TestStaleHolds"}},
		{"another branch never counts", fakeGh{list: list(run("11", "success", "workflow_dispatch", "fix"), run("9", "failure", "schedule", "main")), log: failLog},
			[]string{"red", "u9 (scheduled)"}},
		{"another event never counts", fakeGh{list: list(run("12", "success", "push", "main"), run("9", "failure", "schedule", "main")), log: failLog},
			[]string{"red", "u9 (scheduled)"}},
		{"only other branches", fakeGh{list: list(run("11", "success", "workflow_dispatch", "fix"))}, []string{"none"}},
		{"cancelled latest, green before", fakeGh{list: list(run("8", "cancelled", "workflow_dispatch", "main"), run("7", "success", "schedule", "main"))},
			[]string{"green", "u7 (scheduled)"}},
		{"red", fakeGh{list: list(run("9", "failure", "schedule", "main")), log: failLog},
			[]string{"red", "u9 (scheduled)", "darwin/arm64 internal/core.TestStaleHolds", "linux/amd64 internal/core.TestStaleHolds"}},
		{"timed out", fakeGh{list: list(run("9", "timed_out", "schedule", "main")), log: failLog},
			[]string{"red", "u9 (scheduled)", "darwin/arm64 internal/core.TestStaleHolds", "linux/amd64 internal/core.TestStaleHolds"}},
		{"red, log unreadable", fakeGh{list: list(run("9", "failure", "schedule", "main")), logErr: errors.New("HTTP 410")},
			[]string{"red", "u9 (scheduled)", "cannot read the failing tests: HTTP 410"}},
		{"red, no test named", fakeGh{list: list(run("9", "failure", "schedule", "main")), log: "setup failed\n"},
			[]string{"red", "u9 (scheduled)"}},
	}
	for _, c := range cases {
		got := Daily(c.gh.run, "daily.yml")
		if len(got) < len(c.want) || !slices.Equal(got[:len(c.want)], c.want) {
			t.Errorf("%s: %q, want it to start %q", c.name, got, c.want)
		}
		if first := got[0]; first != "green" && first != "red" && first != "none" && first != "unknown" {
			t.Errorf("%s: first line %q", c.name, first)
		}
		if c.gh.asked[0][1] == "view" {
			t.Errorf("%s: the run log was read before the run list", c.name)
		}
		asked := strings.Join(c.gh.asked[0], " ")
		for _, want := range []string{"--workflow daily.yml", "--branch main", "--status completed", "event", "headBranch"} {
			if !strings.Contains(asked, want) {
				t.Errorf("%s: run list asked %q without %q", c.name, asked, want)
			}
		}
		if strings.Contains(asked, "--event") {
			t.Errorf("%s: run list asked %q, limited to one event", c.name, asked)
		}
	}
	// The verdict reaches the operator through the daily task's standard
	// output, its first line the word alone.
	var stdout bytes.Buffer
	for _, l := range Daily((&fakeGh{list: list(run("7", "success", "workflow_dispatch", "main"))}).run, "daily.yml") {
		stdout.WriteString(l + "\n")
	}
	if first := lines(stdout.String())[0]; first != "green" {
		t.Errorf("first output line %q, want green", first)
	}
}

// The round counts the packages whose results
// came from the test cache, read from go test's own per-package marker line,
// next to the packages tested; a fresh run, a test's own output that looks
// like the marker, and a failing or skipped package are not counted.
// PER-MAINTAINER-001.C5
func TestResultsCountCachedPackages(t *testing.T) {
	res, err := ParseResults(jsonl(
		`{"Action":"start","Package":"example.com/m/internal/a"}`,
		`{"Action":"output","Package":"example.com/m/internal/a","Output":"ok  \texample.com/m/internal/a\t(cached)\n"}`,
		`{"Action":"pass","Package":"example.com/m/internal/a","Elapsed":0}`,
		`{"Action":"output","Package":"example.com/m/internal/b","Output":"ok  \texample.com/m/internal/b\t0.012s\n"}`,
		`{"Action":"pass","Package":"example.com/m/internal/b","Elapsed":0.012}`,
		`{"Action":"output","Package":"example.com/m/internal/c","Test":"TestC","Output":"ok  \texample.com/m/internal/c\t(cached)\n"}`,
		`{"Action":"pass","Package":"example.com/m/internal/c","Test":"TestC","Elapsed":0}`,
		`{"Action":"output","Package":"example.com/m/internal/c","Output":"ok  \texample.com/m/internal/c\t0.003s\n"}`,
		`{"Action":"pass","Package":"example.com/m/internal/c","Elapsed":0.003}`,
		`{"Action":"output","Package":"example.com/m/internal/d","Output":"ok  \texample.com/m/internal/d\t(cached)\n"}`,
		`{"Action":"pass","Package":"example.com/m/internal/d","Elapsed":0}`,
		`{"Action":"output","Package":"example.com/m/internal/e","Output":"FAIL\texample.com/m/internal/e\t0.004s\n"}`,
		`{"Action":"fail","Package":"example.com/m/internal/e","Elapsed":0.004}`,
		`{"Action":"output","Package":"example.com/m/internal/f","Output":"?   \texample.com/m/internal/f\t[no test files]\n"}`,
		`{"Action":"skip","Package":"example.com/m/internal/f","Elapsed":0}`,
		`{"Action":"output","Package":"example.com/m/internal/g","Output":"ok  \texample.com/m/internal/g\t(cached) [no tests to run]\n"}`,
		`{"Action":"pass","Package":"example.com/m/internal/g","Elapsed":0}`,
	), mod)
	if err != nil {
		t.Fatal(err)
	}
	if res.Packages != 7 || res.Cached != 3 {
		t.Errorf("%d packages tested, %d from the test cache; want 7 and 3", res.Packages, res.Cached)
	}
	cold, err := ParseResults(jsonl(
		`{"Action":"output","Package":"example.com/m/internal/b","Output":"ok  \texample.com/m/internal/b\t0.012s\n"}`,
		`{"Action":"pass","Package":"example.com/m/internal/b","Elapsed":0.012}`,
	), mod)
	if err != nil {
		t.Fatal(err)
	}
	if cold.Packages != 1 || cold.Cached != 0 {
		t.Errorf("cold run: %d packages tested, %d from the test cache; want 1 and 0", cold.Packages, cold.Cached)
	}
}

// After a green or a red first word, the
// verdict's second line names how the run it read was started, scheduled or
// started by hand; a run started by hand still counts, and the first line is
// the one word alone.
// PER-MAINTAINER-001.C5
func TestDailyVerdictNamesHowTheRunStarted(t *testing.T) {
	log := "j\ts\t2026-12-12T16:23:00Z " + marker + "linux/amd64 internal/core.TestStaleHolds\n"
	cases := []struct {
		event, conclusion string
		want              []string
	}{
		{"schedule", "success", []string{"green", "u7 (scheduled)"}},
		{"schedule", "failure", []string{"red", "u7 (scheduled)", "linux/amd64 internal/core.TestStaleHolds"}},
		{"workflow_dispatch", "success", []string{"green", "u7 (started by hand)"}},
		{"workflow_dispatch", "failure", []string{"red", "u7 (started by hand)", "linux/amd64 internal/core.TestStaleHolds"}},
	}
	for _, c := range cases {
		gh := fakeGh{list: `[{"databaseId":7,"conclusion":"` + c.conclusion + `","url":"u7","event":"` + c.event + `","headBranch":"main"}]`, log: log}
		if got := Daily(gh.run, "daily.yml"); !slices.Equal(got, c.want) {
			t.Errorf("%s %s: %q, want %q", c.event, c.conclusion, got, c.want)
		}
	}
}

func slowPkg(cached bool, secs float64) *strings.Reader {
	ev := []string{`{"Action":"pass","Package":"example.com/m/p","Test":"TestSlow","Elapsed":` + strconv.FormatFloat(secs, 'f', -1, 64) + `}`}
	if cached {
		ev = append(ev, `{"Action":"output","Package":"example.com/m/p","Output":"ok  \texample.com/m/p\t(cached)\n"}`)
	}
	return jsonl(append(ev, `{"Action":"pass","Package":"example.com/m/p","Elapsed":0.1}`)...)
}

// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: given a go test JSON stream in which
// some packages report their results from the test cache and others ran, the
// round names, in one explanatory line, each package that ran (a failing one
// included) and none that were cached or have no test files; a stream where
// every package is cached names none; and the line carries neither the failure
// marker nor the final pass or fail wording.
// PER-MAINTAINER-001.C5, DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY
func TestRoundNamesThePackagesThatRanNotCached(t *testing.T) {
	res, err := ParseResults(jsonl(
		`{"Action":"output","Package":"example.com/m/internal/a","Output":"ok  \texample.com/m/internal/a\t(cached)\n"}`,
		`{"Action":"pass","Package":"example.com/m/internal/a","Elapsed":0}`,
		`{"Action":"output","Package":"example.com/m/internal/b","Output":"ok  \texample.com/m/internal/b\t0.012s\n"}`,
		`{"Action":"pass","Package":"example.com/m/internal/b","Elapsed":0.012}`,
		`{"Action":"output","Package":"example.com/m/internal/c","Output":"FAIL\texample.com/m/internal/c\t0.004s\n"}`,
		`{"Action":"fail","Package":"example.com/m/internal/c","Elapsed":0.004}`,
		`{"Action":"output","Package":"example.com/m/internal/d","Output":"?   \texample.com/m/internal/d\t[no test files]\n"}`,
		`{"Action":"skip","Package":"example.com/m/internal/d","Elapsed":0}`,
		`{"Action":"output","Package":"example.com/m/e","Output":"ok  \texample.com/m/e\t(cached) [no tests to run]\n"}`,
		`{"Action":"pass","Package":"example.com/m/e","Elapsed":0}`,
		`{"Action":"output","Package":"example.com/m/f","Output":"ok  \texample.com/m/f\t0.1s\n"}`,
		`{"Action":"skip","Package":"example.com/m/f","Elapsed":0}`,
		// The module's root package is named, not left as an empty name.
		`{"Action":"output","Package":"example.com/m","Output":"ok  \texample.com/m\t0.1s\n"}`,
		`{"Action":"pass","Package":"example.com/m","Elapsed":0.1}`,
	), mod)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"internal/b", "internal/c", "f", "."}; !slices.Equal(res.Ran, want) {
		t.Fatalf("ran %q, want %q", res.Ran, want)
	}
	var w bytes.Buffer
	ranReport(&w, res)
	if got, want := w.String(), "ran, not from the test cache: internal/b, internal/c, f, .\n"; got != want {
		t.Errorf("report %q, want %q", got, want)
	}
	if strings.Contains(w.String(), marker) || strings.Contains(w.String(), "Build checks:") {
		t.Errorf("the line carries the failure marker or the final line's form: %q", w.String())
	}

	allCached, err := ParseResults(jsonl(
		`{"Action":"output","Package":"example.com/m/a","Output":"ok  \texample.com/m/a\t(cached)\n"}`,
		`{"Action":"pass","Package":"example.com/m/a","Elapsed":0}`,
		`{"Action":"output","Package":"example.com/m/b","Output":"ok  \texample.com/m/b\t(cached)\n"}`,
		`{"Action":"pass","Package":"example.com/m/b","Elapsed":0}`,
	), mod)
	if err != nil {
		t.Fatal(err)
	}
	w.Reset()
	ranReport(&w, allCached)
	if w.Len() != 0 {
		t.Errorf("every package cached, yet the round named packages: %q", w.String())
	}
}

// PER-MAINTAINER-001.C5: the hard time limit for the non-test checks is
// refused at zero and below, before any check runs, and accepted at the
// smallest positive step above it, in both the round and the full run.
func TestCheckTimeoutFlagBoundary(t *testing.T) {
	round := func(limit string) error {
		_, err := roundFlags([]string{"-build-target", "60s", "-suite-target", "30s", "-test-target", "1s", "-test-timeout", "3m", "-check-timeout", limit}, &bytes.Buffer{})
		return err
	}
	full := func(limit string) error {
		_, _, err := fullFlags([]string{"-test-timeout", "3m", "-check-timeout", limit}, &bytes.Buffer{})
		return err
	}
	for name, f := range map[string]func(string) error{"round": round, "full": full} {
		for _, limit := range []string{"0s", "-1ns"} {
			if err := f(limit); err == nil || !strings.Contains(err.Error(), "-check-timeout must be above zero") {
				t.Errorf("%s -check-timeout %s: %v, want a refusal", name, limit, err)
			}
		}
		if err := f("1ns"); err != nil {
			t.Errorf("%s -check-timeout 1ns: %v, want it accepted", name, err)
		}
	}
}
