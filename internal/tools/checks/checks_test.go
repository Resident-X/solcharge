package main

import (
	"bytes"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const mod = "example.com/m"

func jsonl(lines ...string) *strings.Reader { return strings.NewReader(strings.Join(lines, "\n")) }

// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: a fast test over the per-test budget fails the
// checks, naming its package, its name and its time; subtests and tests
// within budget do not, and failing tests are named by package and test.
// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: the suite's time is the sum of its
// top-level tests' reported times, failing and skipped ones included,
// subtests and package times not.
// PER-MAINTAINER-001.C5
func TestResultsEnforceTheTestBudget(t *testing.T) {
	res, err := ParseResults(jsonl(
		`{"Action":"pass","Package":"example.com/m/internal/a","Test":"TestQuick","Elapsed":0.2}`,
		`{"Action":"pass","Package":"example.com/m/internal/a","Test":"TestSlowish","Elapsed":1.25}`,
		`{"Action":"pass","Package":"example.com/m/internal/a","Test":"TestParent/sub","Elapsed":3}`,
		`{"Action":"pass","Package":"example.com/m/internal/a","Test":"TestBudgetExactly","Elapsed":1}`,
		`{"Action":"skip","Package":"example.com/m/internal/a","Test":"TestMarkedSlow","Elapsed":0}`,
		`{"Action":"pass","Package":"example.com/m/internal/a","Elapsed":4.5}`,
		`not json: go: downloading`,
		`{"Action":"output","Package":"example.com/m/internal/b","Test":"TestBroken","Output":"b_test.go:9: wrong\n"}`,
		`{"Action":"fail","Package":"example.com/m/internal/b","Test":"TestBroken","Elapsed":0.01}`,
		`{"Action":"fail","Package":"example.com/m/internal/b","Elapsed":0.02}`,
		`{"Action":"output","Package":"example.com/m/internal/c","Output":"c.go:3: undefined: x\n"}`,
		`{"Action":"fail","Package":"example.com/m/internal/c","Elapsed":0}`,
		`{"Action":"skip","Package":"example.com/m/internal/d","Elapsed":0}`,
	), mod, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.OverBudget) != 1 || !strings.Contains(res.OverBudget[0], "internal/a TestSlowish took 1.25s, over the per-test budget of 1s") {
		t.Errorf("over budget: %v", res.OverBudget)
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
	// The suite is the sum of the top-level tests' times, failing and skipped
	// ones included, subtests and package times not.
	if want := 2460 * time.Millisecond; res.Suite != want {
		t.Errorf("suite %s, want %s", res.Suite, want)
	}
	if _, err := ParseResults(jsonl(`{"Action":`), mod, 0); err == nil {
		t.Error("a broken event was accepted")
	}
	noBudget, _ := ParseResults(jsonl(`{"Action":"pass","Package":"example.com/m/a","Test":"TestLong","Elapsed":90}`), mod, 0)
	if len(noBudget.OverBudget) != 0 {
		t.Error("a full run without a budget flagged a slow test")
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

// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: a check round fails when the fast suite's
// top-level tests together take longer than the suite budget, naming the total
// and the slowest tests, still fails on one test over the per-test budget and
// on checks over the build budget, and passes within all three, at each
// budget exactly included.
// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: every budget failure is reported through
// the round's marker lines and its final failing line, in their current form.
// PER-MAINTAINER-001.C5
func TestRoundFailsOverItsBudgets(t *testing.T) {
	t.Setenv("GITHUB_STEP_SUMMARY", "")
	b := Budgets{Build: time.Minute, Suite: 3 * time.Second, Test: time.Second}
	p := platform()
	cases := []struct {
		name    string
		seconds []float64
		took    time.Duration
		fail    []string // the failure each marker line names, in order
		detail  []string // explanatory text the output also holds
	}{
		{"within every budget", []float64{1, 1, 0.5, 0.5}, time.Minute, nil, []string{"the fast suite took 3s (budget 3s)"}},
		{"suite over its budget", []float64{0.9, 0.7, 0.8, 0.4, 0.3, 0.2, 0.1}, 10 * time.Second,
			[]string{"(the fast suite took 3.4s, over the suite budget of 3s; slowest: internal/p.TestA 900ms, internal/p.TestC 800ms, internal/p.TestB 700ms, internal/p.TestD 400ms, internal/p.TestE 300ms)"}, nil},
		{"one test over the per-test budget", []float64{1.25, 0.2}, 10 * time.Second,
			[]string{"(internal/p TestA took 1.25s alone (1.25s in the suite), over the per-test budget of 1s (mark it slow if it cannot fit))"}, []string{"the fast suite took 1.45s (budget 3s)"}},
		{"checks over the build budget", []float64{0.2}, time.Minute + time.Millisecond,
			[]string{"(the build checks took 1m0.001s, over the build budget of 1m0s)"}, nil},
	}
	for _, c := range cases {
		res, err := ParseResults(tests(c.seconds...), mod, b.Test)
		if err != nil {
			t.Fatal(err)
		}
		var w bytes.Buffer
		same := func(c Candidate) (time.Duration, error) { return c.Took, nil }
		code := finish(&w, "Build checks", budgetFailures(&w, res, same, func() time.Duration { return c.took }, b))
		out := lines(w.String())
		var markers []string
		for _, l := range out {
			if f, ok := strings.CutPrefix(l, marker+p+" "); ok {
				markers = append(markers, f)
			}
		}
		if !slices.Equal(markers, c.fail) {
			t.Errorf("%s: marker lines %q, want %q\n%s", c.name, markers, c.fail, w.String())
		}
		last := out[len(out)-1]
		if c.fail == nil && (code != 0 || last != "Build checks: all passed on "+p) {
			t.Errorf("%s: exit %d, last line %q", c.name, code, last)
		}
		if c.fail != nil && (code != 1 || last != "Build checks: "+strconv.Itoa(len(c.fail))+" failing on "+p) {
			t.Errorf("%s: exit %d, last line %q", c.name, code, last)
		}
		for _, d := range c.detail {
			if !strings.Contains(w.String(), d) {
				t.Errorf("%s: output lacks %q\n%s", c.name, d, w.String())
			}
		}
	}
}

// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: the checks tool has no tuning values of
// its own: it refuses to run, before any check starts, when a budget or the
// full run's workflow file is not given, or a budget is not above zero.
// DEC-STATIC-ANALYSIS-GATE: the gate's inputs are not flags, so neither round
// nor full takes one that names a linter, a configuration, an exceptions list
// or a main ref, and full takes no flag or argument at all.
// PER-MAINTAINER-001.C5, PER-MAINTAINER-001.C6
func TestChecksRefuseAMissingTuningFlag(t *testing.T) {
	budgets := []string{"round", "-build-budget", "60s", "-suite-budget", "30s", "-test-budget", "1s"}
	with := func(args ...string) []string { return append(slices.Clone(budgets), args...) }
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"round", "-suite-budget", "30s", "-test-budget", "1s"}, "missing required flag -build-budget"},
		{[]string{"round", "-build-budget", "60s", "-test-budget", "1s"}, "missing required flag -suite-budget"},
		{[]string{"round", "-build-budget", "60s", "-suite-budget", "30s"}, "missing required flag -test-budget"},
		{[]string{"round"}, "missing required flag -build-budget, -suite-budget, -test-budget"},
		{[]string{"round", "-build-budget", "60s", "-suite-budget", "0s", "-test-budget", "1s"}, "-suite-budget must be above zero"},
		{with("-base", "main"), "flag provided but not defined: -base"},
		{with("-lint-config", "lax.json"), "flag provided but not defined: -lint-config"},
		{with("-lint-exceptions", "other/lint-exceptions.json"), "flag provided but not defined: -lint-exceptions"},
		{with("-lint-main-ref", "HEAD"), "flag provided but not defined: -lint-main-ref"},
		{with("-lint", "/bin/true"), "flag provided but not defined: -lint"},
		{with("extra"), `unexpected argument "extra"`},
		{[]string{"full", "-lint-main-ref", "HEAD"}, "flag provided but not defined: -lint-main-ref"},
		{[]string{"full", "extra"}, `unexpected argument "extra"`},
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
	if b, err := roundFlags(budgets[1:], &bytes.Buffer{}); err != nil || b != (Budgets{time.Minute, 30 * time.Second, time.Second}) {
		t.Errorf("%q: %+v, %v", budgets, b, err)
	}
	if err := fullFlags(nil, &bytes.Buffer{}); err != nil {
		t.Errorf("full: %v", err)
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
	if !slices.Contains(fullTestArgs, "-count=1") || slices.Contains(fullTestArgs, "-short") || fullTestArgs[len(fullTestArgs)-1] != "./..." {
		t.Errorf("full run: go %v, want every test with -count=1", fullTestArgs)
	}
	for _, a := range roundTestArgs {
		if strings.HasPrefix(a, "-count") {
			t.Errorf("check round: go %v forces re-runs with %s", roundTestArgs, a)
		}
	}
	if !slices.Contains(roundTestArgs, "-short") || roundTestArgs[len(roundTestArgs)-1] != "./..." || roundTestArgs[0] != "test" {
		t.Errorf("check round: go %v, want the whole fast suite", roundTestArgs)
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

// fakeGh answers gh with canned output and records what it was asked.
type fakeGh struct {
	list    string
	listErr error
	log     string
	logErr  error
	asked   [][]string
}

func (f *fakeGh) run(args ...string) (string, error) {
	f.asked = append(f.asked, args)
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
	), mod, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Packages != 7 || res.Cached != 3 {
		t.Errorf("%d packages tested, %d from the test cache; want 7 and 3", res.Packages, res.Cached)
	}
	cold, err := ParseResults(jsonl(
		`{"Action":"output","Package":"example.com/m/internal/b","Output":"ok  \texample.com/m/internal/b\t0.012s\n"}`,
		`{"Action":"pass","Package":"example.com/m/internal/b","Elapsed":0.012}`,
	), mod, 0)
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

// PER-MAINTAINER-001.C5: a test over the per-test budget whose package took
// its results from the test cache is reported, not judged, whatever time it
// recorded; the same time from a run the round made is a candidate.
func TestCachedOverBudgetIsNotJudged(t *testing.T) {
	cached, err := ParseResults(slowPkg(true, 1.35), mod, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(cached.Candidates) != 0 || len(cached.OverBudget) != 0 || len(cached.CachedOver) != 1 || !strings.Contains(cached.CachedOver[0], "reported, not judged") {
		t.Errorf("cached: %+v", cached)
	}
	var w bytes.Buffer
	solo := func(Candidate) (time.Duration, error) { t.Error("a cached result was re-run"); return 0, nil }
	if f := budgetFailures(&w, cached, solo, func() time.Duration { return 0 }, Budgets{Build: time.Minute, Suite: time.Minute, Test: 100 * time.Millisecond}); len(f) != 0 {
		t.Errorf("failures %v", f)
	}
	if !strings.Contains(w.String(), "not judged: p TestSlow took 1.35s") {
		t.Errorf("output:\n%s", w.String())
	}
	fresh, _ := ParseResults(slowPkg(false, 1.35), mod, 100*time.Millisecond)
	if len(fresh.Candidates) != 1 || len(fresh.CachedOver) != 0 {
		t.Errorf("fresh: %+v", fresh)
	}
}

// PER-MAINTAINER-001.C5: a fresh test over the per-test budget is run again
// alone; it fails only when over the budget again (at the budget exactly it
// passes), or when that run fails or cannot be built or started; one under
// the budget alone counts at its solo time in the suite total.
func TestFreshOverBudgetIsJudgedAlone(t *testing.T) {
	b := Budgets{Build: time.Minute, Suite: time.Minute, Test: 100 * time.Millisecond}
	cases := []struct {
		name  string
		solo  func(Candidate) (time.Duration, error)
		fail  string
		suite time.Duration
	}{
		{"under alone", func(Candidate) (time.Duration, error) { return 20 * time.Millisecond, nil }, "", 20 * time.Millisecond},
		{"exactly at the budget alone", func(Candidate) (time.Duration, error) { return b.Test, nil }, "", b.Test},
		{"over alone", func(Candidate) (time.Duration, error) { return 300 * time.Millisecond, nil },
			"(p TestSlow took 300ms alone (1.35s in the suite), over the per-test budget of 100ms (mark it slow if it cannot fit))", 300 * time.Millisecond},
		{"the solo run fails", func(Candidate) (time.Duration, error) { return 0, errors.New("the run failed") },
			"(p TestSlow failed alone (the run failed), so it cannot be shown under the per-test budget of 100ms)", 1350 * time.Millisecond},
	}
	for _, c := range cases {
		res, _ := ParseResults(slowPkg(false, 1.35), mod, b.Test)
		var w bytes.Buffer
		f := budgetFailures(&w, res, c.solo, func() time.Duration { return 0 }, b)
		var over []string
		for _, x := range f {
			if strings.HasPrefix(x, "(p TestSlow") {
				over = append(over, x)
			}
		}
		if c.fail == "" && len(over) != 0 || c.fail != "" && !slices.Equal(over, []string{c.fail}) {
			t.Errorf("%s: failures %q\n%s", c.name, f, w.String())
		}
		if want := "the fast suite took " + c.suite.String(); c.fail != "" && c.name == "the solo run fails" || strings.Contains(w.String(), want) {
			continue
		}
		t.Errorf("%s: suite line missing %q\n%s", c.name, c.suite, w.String())
	}
}
