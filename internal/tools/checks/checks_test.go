package main

import (
	"bytes"
	"errors"
	"os"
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

// limitGuard is one hard time limit the Taskfile defines, the task that must
// pass it, the one command that task must run, and the workflow job that runs
// that task.
type limitGuard struct {
	variable, task, command, workflowFile, job string
}

// limitGuards holds every hard time limit held below the job limit of each
// workflow job that runs it: the full run's test limit, and the non-test
// commands' limit of the round and of the full run.
var limitGuards = []limitGuard{
	{"FULL_TEST_TIMEOUT", "check:full", "go run ./internal/tools/checks full -test-timeout {{.FULL_TEST_TIMEOUT}} -check-timeout {{.CHECK_TIMEOUT}}", "daily.yml", "check-full"},
	{"CHECK_TIMEOUT", "check:full", "go run ./internal/tools/checks full -test-timeout {{.FULL_TEST_TIMEOUT}} -check-timeout {{.CHECK_TIMEOUT}}", "daily.yml", "check-full"},
	{"CHECK_TIMEOUT", "check:round", "go run ./internal/tools/checks round -build-target {{.BUILD_TARGET}} -suite-target {{.SUITE_TARGET}} -test-target {{.TEST_TARGET}} -test-timeout {{.TEST_TIMEOUT}} -check-timeout {{.CHECK_TIMEOUT}}", "ci.yml", "check-round"},
}

// limitRefusal is the guard that a hard time limit sits strictly below the job
// limit of the workflow job that runs its task: it reads the Taskfile and the
// workflow and returns why they break that, or "" when they hold. The limit
// counts only when the task's one command is exactly the wanted command, which
// passes the variable, no task-level var or env shadows it, and the workflow's
// job runs that task.
func limitRefusal(g limitGuard, taskfile, workflow []byte) string {
	var tf struct {
		Vars  map[string]string `yaml:"vars"`
		Tasks map[string]struct {
			Cmds []any          `yaml:"cmds"`
			Vars map[string]any `yaml:"vars"`
			Env  map[string]any `yaml:"env"`
		} `yaml:"tasks"`
	}
	if err := yaml.Unmarshal(taskfile, &tf); err != nil {
		return "Taskfile: " + err.Error()
	}
	limit, err := time.ParseDuration(tf.Vars[g.variable])
	if err != nil || limit <= 0 {
		return g.variable + " " + strconv.Quote(tf.Vars[g.variable]) + " is not a positive duration"
	}
	task := tf.Tasks[g.task]
	if _, shadowed := task.Vars[g.variable]; shadowed {
		return g.task + " overrides " + g.variable + " in its own vars"
	}
	if _, shadowed := task.Env[g.variable]; shadowed {
		return g.task + " overrides " + g.variable + " in its own env"
	}
	if len(task.Cmds) != 1 {
		return "the " + g.task + " command does not pass {{." + g.variable + "}}: it must be exactly one command"
	}
	if cmd, ok := task.Cmds[0].(string); !ok || strings.TrimSpace(cmd) != g.command {
		return "the " + g.task + " command does not pass {{." + g.variable + "}}: it must be exactly " + strconv.Quote(g.command)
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
	job := d.Jobs[g.job].With
	if job.Task != g.task {
		return "the " + g.workflowFile + " " + g.job + " job runs task " + strconv.Quote(job.Task) + ", not " + g.task
	}
	if job.Minutes <= 0 {
		return "the " + g.workflowFile + " " + g.job + " job has no timeout-minutes"
	}
	if jl := time.Duration(job.Minutes) * time.Minute; limit >= jl {
		return "hard time limit " + limit.String() + " is not below the job limit " + jl.String()
	}
	return ""
}

// limitFiles writes a Taskfile and workflow for g with the variable's value,
// the task's one command and the job's limit.
func limitFiles(g limitGuard, limit, command string, minutes int) (taskfile, workflow []byte) {
	taskfile = []byte("vars:\n  " + g.variable + ": " + limit + "\ntasks:\n  " + g.task + ":\n    cmds:\n      - " + command + "\n")
	workflow = []byte("jobs:\n  " + g.job + ":\n    with:\n      task: " + g.task + "\n      timeout-minutes: " + strconv.Itoa(minutes) + "\n")
	return
}

// PER-MAINTAINER-001.C5, DEC-BUILD-TIME-REPORTED-NOT-JUDGED: the real Taskfile and workflows hold each hard time limit
// strictly below the job limit that runs it.
func TestHardTimeLimitsAreBelowTheJobLimits(t *testing.T) {
	task, err := os.ReadFile("../../../Taskfile.yml")
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range limitGuards {
		wf, err := os.ReadFile("../../../.github/workflows/" + g.workflowFile)
		if err != nil {
			t.Fatal(err)
		}
		if why := limitRefusal(g, task, wf); why != "" {
			t.Errorf("%s for %s: %s", g.variable, g.task, why)
		}
	}
}

// PER-MAINTAINER-001.C5, DEC-BUILD-TIME-REPORTED-NOT-JUDGED: against each
// guarded job, a limit one minute below the job limit holds, the job limit
// itself (equal) and one minute above it are refused, a hardcoded limit is
// refused whatever the variable says, and a job that runs another task is
// refused.
func TestHardTimeLimitGuardBoundaryAndBypass(t *testing.T) {
	for _, g := range limitGuards {
		for _, jobMinutes := range []int{10, 30} {
			below, equal, above := strconv.Itoa(jobMinutes-1)+"m", strconv.Itoa(jobMinutes)+"m", strconv.Itoa(jobMinutes+1)+"m"
			for _, c := range []struct{ name, limit, command, want string }{
				{"one minute below", below, g.command, ""},
				{"equal", equal, g.command, "is not below the job limit"},
				{"above", above, g.command, "is not below the job limit"},
				{"hardcoded", below, strings.Replace(g.command, "{{."+g.variable+"}}", "45m", 1), "does not pass"},
			} {
				tf, wf := limitFiles(g, c.limit, c.command, jobMinutes)
				got := limitRefusal(g, tf, wf)
				if c.want == "" && got != "" || !strings.Contains(got, c.want) {
					t.Errorf("%s %s job %dm, %s: refusal %q, want %q", g.variable, g.task, jobMinutes, c.name, got, c.want)
				}
			}
		}
		// The command in force is judged, not any command that mentions the variable.
		base, wf := limitFiles(g, "9m", g.command, 10)
		for _, c := range []struct{ name, old, new, want string }{
			{"second hardcoded command", "      - " + g.command + "\n", "      - " + g.command + "\n      - go run ./internal/tools/checks full -test-timeout 45m\n", "exactly one command"},
			{"leading echo naming the variable", "      - " + g.command + "\n", "      - echo \"{{." + g.variable + "}}\"\n      - go run ./internal/tools/checks full -test-timeout 45m\n", "exactly one command"},
			{"task-level var override", "    cmds:\n", "    vars:\n      " + g.variable + ": 45m\n    cmds:\n", "overrides " + g.variable},
			{"task-level env override", "    cmds:\n", "    env:\n      " + g.variable + ": 45m\n    cmds:\n", "overrides " + g.variable},
		} {
			tf := bytes.Replace(base, []byte(c.old), []byte(c.new), 1)
			if got := limitRefusal(g, tf, wf); !strings.Contains(got, c.want) {
				t.Errorf("%s %s %s: refusal %q, want %q", g.variable, g.task, c.name, got, c.want)
			}
		}
		tf, wf := limitFiles(g, "9m", g.command, 10)
		wf = bytes.Replace(wf, []byte("task: "+g.task), []byte("task: other"), 1)
		if got := limitRefusal(g, tf, wf); !strings.Contains(got, "not "+g.task) {
			t.Errorf("%s %s wrong task: refusal %q", g.variable, g.task, got)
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
