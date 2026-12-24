package main

import (
	"bytes"
	"encoding/json"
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
	"unicode"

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

// event is one `go test -json` line of package a, for a test (empty for the
// package's own).
func ev(action, test, output string) string {
	b, _ := json.Marshal(event{Action: action, Package: "example.com/m/internal/a", Test: test, Output: output, Elapsed: 2})
	return string(b)
}

// printed is output events for a test, one for each line.
func printed(test string, lines ...string) []string {
	var out []string
	for _, l := range lines {
		out = append(out, ev("output", test, l+"\n"))
	}
	return out
}

// timedOut is the runner's timeout panic as it prints it, the running tests
// named.
func timedOut(running ...string) []string {
	out := []string{"panic: test timed out after 2s"}
	if len(running) > 0 {
		out = append(out, "\trunning tests:")
		for _, r := range running {
			out = append(out, "\t\t"+r+" (2s)")
		}
	}
	return append(out, "", "goroutine 5 [running]:")
}

func stream(parts ...[]string) *strings.Reader {
	var all []string
	for _, p := range parts {
		all = append(all, p...)
	}
	return jsonl(all...)
}

// PER-MAINTAINER-001.C5, DEC-BUILD-TIME-REPORTED-NOT-JUDGED: a run cut off at
// the hard time limit says so and names what was running, whichever test or
// subtest the runner attached its panic to, the message and list ahead of the
// unfinished test's own output; a paused test is not named; a package cut off
// with no unfinished test says cut off itself. Near-miss: an ordinary failure,
// and a package killed without the runner's panic, are reported as before.
func TestACutOffRunNamesWhatWasRunning(t *testing.T) {
	const at = " (cut off at the time limit"
	header := "panic: test timed out after 2s\n\trunning tests:\n"
	run := func(tests ...string) []string {
		var out []string
		for _, x := range tests {
			out = append(out, ev("run", x, ""))
		}
		return out
	}
	end := []string{ev("fail", "", "")}
	cases := []struct {
		name   string
		in     *strings.Reader
		failed []string
		// output is each failure's, in the order of failed: what it starts
		// with and what else it holds.
		starts []string
		holds  []string
	}{
		{"attached to the top-level test", stream(run("TestHang"),
			printed("TestHang", "own line"), printed("TestHang", timedOut("TestHang")...), end),
			[]string{"internal/a.TestHang" + at + ")"},
			[]string{header + "\t\tTestHang (2s)\n"}, []string{"own line"}},
		{"attached to a subtest", stream(run("TestHang", "TestHang/s", "TestHang/s/deep_one"),
			printed("TestHang", "own line"), printed("TestHang/s/deep_one", timedOut("TestHang", "TestHang/s", "TestHang/s/deep_one")...), end),
			[]string{"internal/a.TestHang" + at + " while running TestHang/s, TestHang/s/deep_one)"},
			[]string{header + "\t\tTestHang (2s)\n\t\tTestHang/s (2s)\n\t\tTestHang/s/deep_one (2s)\n"}, []string{"own line"}},
		{"with paused tests, one of them unfinished", stream(run("TestPaused", "TestHang", "TestHang/a", "TestHang/b"),
			[]string{ev("pause", "TestPaused", ""), ev("pause", "TestHang/b", "")},
			printed("TestHang/a", timedOut("TestHang/a")...), end),
			[]string{"internal/a.TestHang" + at + " while running TestHang/a)"},
			[]string{header + "\t\tTestHang/a (2s)\n"}, []string{""}},
		{"two running at once, the panic run into a test's unfinished line", stream(run("TestOne", "TestTwo"),
			printed("TestTwo", "partial"+timedOut("TestOne", "TestTwo")[0]),
			printed("TestTwo", timedOut("TestOne", "TestTwo")[1:]...), end),
			[]string{"internal/a.TestOne" + at + ")", "internal/a.TestTwo" + at + ")"},
			[]string{header, header}, []string{"", "partial"}},
		{"the panic's lines written by a test before the runner's own", stream(run("TestHang"),
			printed("TestHang", timedOut("TestHang", "TestHang/quoted")...), printed("TestHang", timedOut("TestHang", "TestHang/s")...), end),
			[]string{"internal/a.TestHang" + at + " while running TestHang/s)"},
			[]string{header + "\t\tTestHang (2s)\n\t\tTestHang/s (2s)\n"}, []string{""}},
		{"with no test in the runner's list, as a hung example has", stream(run("ExampleHang"),
			printed("ExampleHang", "own line"), printed("ExampleHang", timedOut()...), end),
			[]string{"internal/a.ExampleHang" + at + ")"},
			[]string{"panic: test timed out after 2s\n"}, []string{"own line"}},
		{"after the last test", stream(run("TestFine"), []string{ev("pass", "TestFine", "")},
			printed("TestFine", timedOut()...), end),
			[]string{"internal/a (package failed, cut off at the time limit)"},
			[]string{"panic: test timed out after 2s\n"}, []string{""}},
		{"with only a test that is not running unfinished", stream(run("TestPaused"),
			printed("", timedOut("FuzzSeed")...), end),
			[]string{"internal/a (package failed, cut off at the time limit)"},
			[]string{header}, []string{"goroutine 5"}},
		{"killed without the panic", stream(run("TestHang", "TestHang/s"),
			printed("TestHang", "own line"), printed("", "SIGQUIT: quit"), end),
			[]string{"internal/a.TestHang"}, []string{"own line\n"}, []string{""}},
		{"a failing test writing the panic's line alone", stream(run("TestBroken"),
			printed("TestBroken", timedOut()[0], "wrong", "", timedOut()[0], "", "wrong"), []string{ev("fail", "TestBroken", "")}, end),
			[]string{"internal/a.TestBroken"}, []string{"panic: test timed out after 2s\nwrong\n"}, []string{""}},
		{"an ordinary failure", stream(run("TestBroken"),
			printed("TestBroken", "wrong"), []string{ev("fail", "TestBroken", "")}, end),
			[]string{"internal/a.TestBroken"}, []string{"wrong\n"}, []string{""}},
		{"a failing test quoting a timeout, indented", stream(run("TestBroken"),
			printed("TestBroken", "        "+timedOut()[0], "        \trunning tests:", "        \t\tTestBroken (2s)"),
			[]string{ev("fail", "TestBroken", "")}, end),
			[]string{"internal/a.TestBroken"}, []string{"        panic:"}, []string{""}},
	}
	for _, c := range cases {
		res, err := ParseResults(c.in, mod)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(res.Failed, c.failed) {
			t.Errorf("%s: failed %q, want %q", c.name, res.Failed, c.failed)
			continue
		}
		for i, f := range res.Failed {
			if o := res.Output[f]; !strings.HasPrefix(o, c.starts[i]) || !strings.Contains(o, c.holds[i]) {
				t.Errorf("%s: %s output %q, want it to start %q and hold %q", c.name, f, o, c.starts[i], c.holds[i])
			}
		}
		// The daily result reads the same words off the marker line.
		var w bytes.Buffer
		for _, l := range FailureLines("linux/amd64", res.Failed) {
			w.WriteString(l + "\n")
		}
		if got := FailuresInLog(w.String()); len(got) != len(c.failed) || got[0] != "linux/amd64 "+c.failed[0] {
			t.Errorf("%s: the daily result reads %q", c.name, got)
		}
	}
}

// DEC-BUILD-TIME-REPORTED-NOT-JUDGED, PER-MAINTAINER-001.C5: a top-level
// test's time counts the subtests it ran side by side, at any depth through
// such subtests, whether their results come before or after its own; a subtest
// run in turn is in its parent's time already and is not counted again. The
// event shapes are those `go test -json` writes.
func TestATestsTimeCountsItsSubtestsRunSideBySide(t *testing.T) {
	line := func(action, test string, secs float64) string {
		b, err := json.Marshal(event{Action: action, Package: mod + "/internal/a", Test: test, Elapsed: secs})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	run := func(test string) string { return line("run", test, 0) }
	paused := func(test string) []string { return []string{run(test), line("pause", test, 0), line("cont", test, 0)} }
	pass := func(test string, secs float64) string { return line("pass", test, secs) }
	cases := []struct {
		name string
		in   [][]string
		want time.Duration
	}{
		{"a paused child", [][]string{{run("TestA")}, paused("TestA/p"), {pass("TestA/p", 2), pass("TestA", 0)}}, 2 * time.Second},
		{"paused children beside the test's own time", [][]string{{run("TestA")}, paused("TestA/p"), paused("TestA/q"),
			{line("fail", "TestA/p", 2), line("skip", "TestA/q", 1), pass("TestA", 3)}}, 6 * time.Second},
		{"a child run in turn", [][]string{{run("TestA"), run("TestA/s"), pass("TestA/s", 2), pass("TestA", 2)}}, 2 * time.Second},
		{"paused under paused", [][]string{{run("TestA")}, paused("TestA/p"), paused("TestA/p/q"),
			{pass("TestA/p/q", 4), pass("TestA/p", 1), pass("TestA", 0)}}, 5 * time.Second},
		{"run in turn under paused", [][]string{{run("TestA")}, paused("TestA/p"),
			{run("TestA/p/s"), pass("TestA/p/s", 1), pass("TestA/p", 1), pass("TestA", 0)}}, time.Second},
		{"paused under run in turn, already in the test's own time", [][]string{{run("TestA"), run("TestA/s")}, paused("TestA/s/p"),
			{pass("TestA/s/p", 2), pass("TestA/s", 0), pass("TestA", 2)}}, 2 * time.Second},
		{"a result after its parent's", [][]string{{run("TestA")}, paused("TestA/p"), paused("TestA/p/q"),
			{pass("TestA", 0), pass("TestA/p", 1), pass("TestA/p/q", 4)}}, 5 * time.Second},
		{"a paused child with a slash in its name", [][]string{{run("TestA")}, paused("TestA/in/out"),
			{pass("TestA/in/out", 2), pass("TestA", 0)}}, 2 * time.Second},
		{"a paused top-level test", [][]string{paused("TestA"), {pass("TestA", 2)}}, 2 * time.Second},
	}
	for _, c := range cases {
		// A package that reports its end and one whose run stops before it.
		for _, end := range [][]string{{pass("", 9)}, nil} {
			res, err := ParseResults(stream(append(c.in, end)...), mod)
			if err != nil {
				t.Fatal(err)
			}
			want := []TestTime{{Name: "internal/a.TestA", Took: c.want}}
			if !slices.Equal(res.Times, want) || res.Suite != c.want {
				t.Errorf("%s: times %v, suite %s, want %s", c.name, res.Times, res.Suite, c.want)
			}
		}
	}
}

// DEC-BUILD-TIME-REPORTED-NOT-JUDGED, DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY,
// PER-MAINTAINER-001.C5: the full run prints each test package's elapsed time
// beside the hard time limit and names its slowest tests, over passing and
// failing runner output; a package with no test files prints no time, and no
// line carries the failure marker, however long a package took.
func TestTheFullRunPrintsPackageTimes(t *testing.T) {
	pass := []string{
		`{"Action":"run","Package":"example.com/m/internal/a","Test":"TestA"}`,
		`{"Action":"pass","Package":"example.com/m/internal/a","Test":"TestA","Elapsed":61}`,
		`{"Action":"pass","Package":"example.com/m/internal/a","Elapsed":62.5}`,
		`{"Action":"output","Package":"example.com/m/internal/none","Output":"?   \texample.com/m/internal/none\t[no test files]\n"}`,
		`{"Action":"skip","Package":"example.com/m/internal/none","Elapsed":0}`,
		`{"Action":"pass","Package":"example.com/m","Elapsed":0.5}`,
	}
	failing := []string{
		`{"Action":"run","Package":"example.com/m/internal/b","Test":"TestB"}`,
		`{"Action":"fail","Package":"example.com/m/internal/b","Test":"TestB","Elapsed":2}`,
		`{"Action":"fail","Package":"example.com/m/internal/b","Elapsed":1201}`,
	}
	for _, c := range []struct {
		name string
		in   []string
		want []string
	}{
		{"passing", pass, []string{
			"time: package internal/a took 1m2.5s (hard limit 20m0s)",
			"time: package . took 500ms (hard limit 20m0s)",
			"time: slowest: internal/a.TestA 1m1s"}},
		{"failing", failing, []string{
			"time: package internal/b took 20m1s (hard limit 20m0s)",
			"time: slowest: internal/b.TestB 2s"}},
	} {
		res, err := ParseResults(jsonl(c.in...), mod)
		if err != nil {
			t.Fatal(err)
		}
		var w bytes.Buffer
		packageTimes(&w, res, 20*time.Minute)
		if got := lines(w.String()); !slices.Equal(got, c.want) {
			t.Errorf("%s: printed %q, want %q", c.name, got, c.want)
		}
		if strings.Contains(w.String(), marker) {
			t.Errorf("%s: a time carried the failure marker", c.name)
		}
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
	if l, c, _, err := fullFlags([]string{"-test-timeout", "20m", "-check-timeout", "5m"}, &bytes.Buffer{}); err != nil || l != 20*time.Minute || c != 5*time.Minute {
		t.Errorf("full -test-timeout 20m -check-timeout 5m: %v, %v, %v", l, c, err)
	}
	// The smallest positive limit is accepted: the refusal is at zero.
	if _, c, _, err := fullFlags([]string{"-test-timeout", "1ns", "-check-timeout", "1ns"}, &bytes.Buffer{}); err != nil || c != time.Nanosecond {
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
	fullCommand  = "go run ./internal/tools/checks full -test-timeout {{.FULL_TEST_TIMEOUT}} -check-timeout {{.CHECK_TIMEOUT}} -share \"{{.FULL_SHARE}}\""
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

// taskGraph is what the Taskfile's tasks start: the tasks each one calls
// (through deps or cmds), whether it runs the checks tool's round or full
// itself, and whether it calls a task by a name that cannot be resolved.
type taskGraph struct {
	calls      map[string][]string
	direct     map[string]bool
	unresolved map[string]string
	names      map[string]bool // every task name: the Taskfile's and the guarded two
	includes   bool            // the Taskfile has includes: tasks the graph cannot see
}

// guarded reports whether name is one of the two tasks allowed to start the
// round or the full run; their one command is already pinned by taskLimit.
func guarded(name string) bool {
	for _, r := range limitRows {
		if r.task == name {
			return true
		}
	}
	return false
}

// reaches reports whether running task name can start the round or the full
// run: it is a guarded task, runs the tool itself, or calls (transitively) a
// task that does.
func (g taskGraph) reaches(name string, visiting map[string]bool) bool {
	if guarded(name) || g.direct[name] {
		return true
	}
	if visiting[name] {
		return false
	}
	visiting[name] = true
	for _, c := range g.calls[name] {
		if g.reaches(c, visiting) {
			return true
		}
	}
	return false
}

var (
	// taskCall matches `task [flags] <name>` in a command line; it is read only to
	// refuse a name that is a variable or expression, never to find what is called.
	taskCall = regexp.MustCompile(`(?:^|[\s;&|(])task((?:\s+-{1,2}[\w-]+)*)\s+([^\s;&|)]+)`)
	// valueFlag matches a `task` invocation with a flag that takes a value (another
	// Taskfile or directory), whose tasks the graph cannot see.
	valueFlag = regexp.MustCompile(`(?:^|[\s;&|(])task(?:\s+-\S+)*?\s+(?:-t|--taskfile|-d|--dir)(?:[=\s]|$)`)
	// continuation is a shell line continuation, folded before scanning.
	continuation = regexp.MustCompile(`\\\r?\n`)
	// toolPath and toolArg together match the checks tool started with its round
	// or full subcommand in any spelling (run, or built and then run, even in
	// another step): the text names the tool and some command is given round or
	// full as an argument. Other subcommands (pin-times, lint-pin, daily) do not
	// match.
	toolPath = regexp.MustCompile(`internal/tools/checks`)
	toolArg  = regexp.MustCompile(`(?:^|[\s;&|(])[^\s;&|()\\]+(?:\s|\\\n)+(?:round|full)(?:\s|$)`)
	// localScript matches a step that runs a script file this guard does not
	// read.
	localScript = regexp.MustCompile(`(?:^|[\s;&|(])(?:\./[^\s;&|]*\.(?:sh|bash|py|js|rb|pl|ps1)\b|(?:(?:ba|z)?sh(?:\s+-[a-zA-Z-]+)*\s+[^\s"'$-][^\s;&|]*|source\s+\S+))`)
)

// nameChar reports whether r can be part of a task name; any other character
// (whitespace, quotes, ; | & ( ) \\ =) ends a word.
func nameChar(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_:.-", r)
}

// scanCommands judges command text by name presence, not by parsing calls: the
// task names it contains as whole words wherever they appear (an argument list,
// a pipe, xargs, echo, an env value), whether the checks tool's round or full is
// started, why a task name cannot be resolved ("" when every one can), and why
// a call takes a flag that points at tasks the graph cannot see ("" when none).
// A remote `uses: <owner>/<repo>@...` action is out of scope.
func scanCommands(text string, names map[string]bool) (tasks []string, direct bool, unresolved, flagged string) {
	text = continuation.ReplaceAllString(text, " ")
	for _, w := range strings.FieldsFunc(text, func(r rune) bool { return !nameChar(r) }) {
		if names[w] {
			tasks = append(tasks, w)
		}
	}
	for _, m := range taskCall.FindAllStringSubmatch(text, -1) {
		name := strings.Trim(m[2], `"'`)
		if strings.ContainsAny(name[:min(len(name), 1)], "$`{") || strings.Contains(name, "{{") {
			unresolved = "task " + strconv.Quote(name) + " is a variable or expression"
		}
	}
	if m := valueFlag.FindString(text); m != "" {
		flagged = "a task call with a flag that names another Taskfile or directory: " + strconv.Quote(strings.TrimSpace(m))
	}
	return tasks, toolPath.MatchString(text) && toolArg.MatchString(text), unresolved, flagged
}

// readTaskGraph reads the tasks and their calls from the Taskfile. The calls
// of the guarded tasks are not read: their one command is pinned elsewhere.
func readTaskGraph(taskfile []byte) (taskGraph, error) {
	var tf struct {
		Tasks map[string]struct {
			Deps []any `yaml:"deps"`
			Cmds []any `yaml:"cmds"`
		} `yaml:"tasks"`
		Includes map[string]any `yaml:"includes"`
	}
	g := taskGraph{calls: map[string][]string{}, direct: map[string]bool{}, unresolved: map[string]string{}, names: map[string]bool{}}
	if err := yaml.Unmarshal(taskfile, &tf); err != nil {
		return g, errors.New("Taskfile: " + err.Error())
	}
	g.includes = len(tf.Includes) > 0
	for _, r := range limitRows {
		g.names[r.task] = true
	}
	for name := range tf.Tasks {
		g.names[name] = true
	}
	for name, t := range tf.Tasks {
		if guarded(name) {
			continue
		}
		var visit func(e any, isDep bool)
		visit = func(e any, isDep bool) {
			switch v := e.(type) {
			case string:
				if isDep {
					v = "task " + v
				}
				tasks, direct, why, flagged := scanCommands(v, g.names)
				g.calls[name] = append(g.calls[name], tasks...)
				g.direct[name] = g.direct[name] || direct
				if why == "" {
					why = flagged
				}
				if why != "" {
					g.unresolved[name] = why
				}
			case map[string]any:
				for _, k := range []string{"task", "cmd", "defer"} {
					if s, ok := v[k].(string); ok {
						if k == "task" {
							s = "task " + s
						}
						visit(s, false)
					} else if k == "defer" && v[k] != nil {
						visit(v[k], false)
					}
				}
			}
		}
		for _, d := range t.Deps {
			visit(d, true)
		}
		for _, c := range t.Cmds {
			visit(c, false)
		}
	}
	return g, nil
}

// workflowJob is the part of a workflow job the discovery reads.
type workflowJob struct {
	Uses    string         `yaml:"uses"`
	With    map[string]any `yaml:"with"`
	Timeout any            `yaml:"timeout-minutes"`
	Steps   []struct {
		Uses string `yaml:"uses"`
		Run  string `yaml:"run"`
	} `yaml:"steps"`
}

// checkJob is one workflow job that reaches the round or the full run, or
// cannot be judged: the guarded tasks it names, the minutes of its job limit,
// and why it is refused outright ("" when it can be compared).
type checkJob struct {
	where   string
	ran     []string
	reaches bool
	minutes int
	why     string
}

var inputRef = regexp.MustCompile(`\$\{\{\s*inputs\.([\w-]+)\s*\}\}`)

// judgeJob judges one job as a whole: its steps' commands are scanned together,
// so a build step and a run step are one scan. A job is returned when it
// reaches the round or the full run, or has a step this guard cannot resolve;
// otherwise it is out of scope. A reaching job's limit must be a plain
// integer; the comparison with the hard time limit is the caller's.
func judgeJob(g taskGraph, where string, j workflowJob, timeout any, substitute func(string) string) (checkJob, bool) {
	cj := checkJob{where: where}
	var runs []string
	for _, st := range j.Steps {
		if strings.HasPrefix(st.Uses, "./") {
			cj.why = "a step uses the local action " + strconv.Quote(st.Uses) + ", which this guard does not read"
		}
		runs = append(runs, substitute(st.Run))
	}
	text := strings.Join(runs, "\n")
	tasks, direct, why, flagged := scanCommands(text, g.names)
	if why != "" {
		cj.why = why
	}
	if localScript.MatchString(text) {
		cj.why = "a step runs a local script this guard does not read"
	}
	for _, t := range tasks {
		if g.reaches(t, map[string]bool{}) {
			cj.reaches = true
			if guarded(t) {
				cj.ran = append(cj.ran, t)
			}
		}
	}
	if flagged != "" && (cj.reaches || direct) {
		cj.why = flagged
	}
	if direct {
		cj.reaches = true
		cj.why = "a step runs the checks tool's round or full outside the guarded tasks, with a limit this guard cannot compare; the only allowed path is task check:round or task check:full"
	}
	if cj.why == "" && cj.reaches {
		cj.minutes, cj.why = plainMinutes(substitute(fmt.Sprint(timeout)))
	}
	return cj, cj.reaches || cj.why != ""
}

// discoverCheckJobs judges every job of every workflow in dir against the
// Taskfile's task graph. A workflow another calls with `uses: ./.github/...` is
// judged through each of its callers, with the caller's inputs substituted in;
// a caller whose workflow cannot be read is returned with why set. A job it
// cannot resolve is returned with why set, never skipped.
func discoverCheckJobs(g taskGraph, dir string) ([]checkJob, error) {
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
	const local = "./.github/workflows/"
	callee := map[string]bool{}
	for _, jobs := range workflows {
		for _, j := range jobs {
			if j.Uses != "" {
				callee[strings.TrimPrefix(j.Uses, local)] = true
			}
		}
	}
	var out []checkJob
	for _, file := range slices.Sorted(maps.Keys(workflows)) {
		for _, name := range slices.Sorted(maps.Keys(workflows[file])) {
			j := workflows[file][name]
			where := file + " " + name
			switch {
			case j.Uses == "":
				if callee[file] {
					continue // judged through its callers
				}
				if cj, ok := judgeJob(g, where, j, j.Timeout, func(s string) string { return s }); ok {
					out = append(out, cj)
				}
			case !strings.HasPrefix(j.Uses, local) || workflows[strings.TrimPrefix(j.Uses, local)] == nil:
				out = append(out, checkJob{where: where, why: "its reusable workflow " + strconv.Quote(j.Uses) + " is not one of this directory"})
			default:
				with := func(s string) string {
					return inputRef.ReplaceAllStringFunc(s, func(m string) string {
						if v, ok := j.With[inputRef.FindStringSubmatch(m)[1]]; ok && v != nil {
							return fmt.Sprint(v)
						}
						return m
					})
				}
				for _, cn := range slices.Sorted(maps.Keys(workflows[strings.TrimPrefix(j.Uses, local)])) {
					cj, ok := judgeJob(g, where, workflows[strings.TrimPrefix(j.Uses, local)][cn], workflows[strings.TrimPrefix(j.Uses, local)][cn].Timeout, with)
					if ok {
						out = append(out, cj)
					}
				}
			}
		}
	}
	return out, nil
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
// below the job limit of every workflow job found in dir that can reach the
// round or the full run through the Taskfile; the only tasks that may start
// them are the guarded two, so any other task that reaches them is refused,
// and so is a job or task it cannot resolve. Finding no job that runs a
// guarded task is one too.
func checkTimeoutRefusals(taskfile []byte, dir string) []string {
	g, err := readTaskGraph(taskfile)
	if err != nil {
		return []string{err.Error()}
	}
	var refusals []string
	if g.includes {
		refusals = append(refusals, "the Taskfile has includes: the tasks they add cannot be seen, so none can be judged")
	}
	for _, name := range slices.Sorted(maps.Keys(maps.Collect(func(yield func(string, bool) bool) {
		for n := range g.calls {
			yield(n, true)
		}
		for n := range g.direct {
			yield(n, true)
		}
	}))) {
		if g.reaches(name, map[string]bool{}) {
			refusals = append(refusals, "task "+name+" starts the round or the full run; only check:round and check:full may")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(g.unresolved)) {
		refusals = append(refusals, "task "+name+" cannot be judged: "+g.unresolved[name])
	}
	jobs, err := discoverCheckJobs(g, dir)
	if err != nil {
		return append(refusals, err.Error())
	}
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
		for _, t := range j.ran {
			seen[t] = true
		}
		if j.why != "" {
			refusals = append(refusals, "the job "+j.where+" cannot be judged: "+j.why)
			continue
		}
		for _, t := range slices.Sorted(maps.Keys(limits)) {
			if why := belowJob(limits[t], j.minutes); limits[t] > 0 && why != "" {
				refusals = append(refusals, "the job "+j.where+" ("+t+"): "+why)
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

// PER-MAINTAINER-001.C5, DEC-BUILD-TIME-REPORTED-NOT-JUDGED: the guard judges
// reachability, not spellings. The only tasks that may start the round or the
// full run are the two guarded ones; a task that wraps them (through deps, a
// command or another wrapper) is refused, and a job is judged as a whole: one
// that reaches them has its limit compared, one with a step the guard cannot
// resolve is refused, and one that does neither is out of scope.
func TestCheckTimeoutGuardJudgesReachability(t *testing.T) {
	job := func(minutes string, steps ...string) map[string]string {
		body := "jobs:\n  mine:\n"
		if minutes != "" {
			body += "    timeout-minutes: " + minutes + "\n"
		}
		body += "    steps:\n"
		for _, st := range steps {
			body += st
		}
		return map[string]string{"mine.yml": body}
	}
	run := func(cmd string) string {
		return "      - run: |\n          " + strings.ReplaceAll(cmd, "\n", "\n          ") + "\n"
	}
	ciCmd := "  ci:\n    cmds:\n      - task check:round\n"
	ciDep := "  ci:\n    deps: [check:round]\n"
	ciTask := "  ci:\n    cmds:\n      - task: check:round\n"
	ciTool := "  ci:\n    cmds:\n      - go run ./internal/tools/checks round -check-timeout 99h\n"
	outer := "  all:\n    deps: [ci]\n"
	for _, c := range []struct {
		name  string
		tasks string // appended to the Taskfile
		extra map[string]string
		want  string // "" holds
	}{
		{"a wrapper task with a command, run by a workflow", ciCmd, job("10", run("task ci")), "task ci starts"},
		{"a wrapper task with a dep", ciDep, job("10", run("task ci")), "task ci starts"},
		{"a wrapper task with a task command", ciTask, job("10", run("task ci")), "task ci starts"},
		{"a wrapper task that runs the tool itself", ciTool, job("10", run("task ci")), "task ci starts"},
		{"a wrapper of a wrapper", ciCmd + outer, job("10", run("task all")), "task all starts"},
		{"a wrapper no workflow runs", ciCmd, nil, "task ci starts"},
		{"a wrapper job at the limit is also judged", ciCmd, job("9", run("task ci")), "mine.yml mine"},
		{"a task that reaches nothing", "  other:\n    cmds:\n      - echo hi\n", job("1", run("task other")), ""},
		{"a reaching job one minute above the limit", "", job("10", run("task check:round")), ""},
		{"a reaching job at the limit", "", job("9", run("task check:round")), "mine.yml mine (check:"},
		{"a reaching job below the limit", "", job("8", run("task check:full")), "is not below the job limit 8m0s"},
		{"a reaching job well above the limit", "", job("60", run("task check:full")), ""},
		{"a reaching job with no limit", "", job("", run("task check:round")), "cannot be judged"},
		{"a reaching job with an expression limit", "", job("${{ vars.M }}", run("task check:round")), "cannot be judged"},
		{"the tool built in one step and run in another", "", job("1000", run("go build -o c ./internal/tools/checks"), run("./c round -check-timeout 99h")), "mine.yml mine"},
		{"the tool run directly", "", job("1000", run("go run ./internal/tools/checks full")), "mine.yml mine"},
		{"the tool's pin-times", "", job("1000", run("go run ./internal/tools/checks pin-times .")), ""},
		{"a local script", "", job("1", run("./scripts/go.sh")), "local script"},
		{"a script run by bash", "", job("1", run("bash go.sh")), "local script"},
		{"a script run by sh", "", job("1", run("sh -e go.sh")), "local script"},
		{"an inline shell command", "", job("1", run("bash -c 'echo hi'")), ""},
		{"a local action", "", job("1", "      - uses: ./.github/actions/mine\n"), "local action"},
		{"a task named by an expression", "", job("1000", run("task ${{ matrix.t }}")), "cannot be judged"},
		{"a task named by a variable", "", job("1000", run("task \"$T\"")), "cannot be judged"},
		{"a job that reaches nothing and has nothing unresolvable", "", job("", run("go vet ./...")), ""},
		{"several task names in one call", "  lint:install:\n    cmds:\n      - echo hi\n", job("9", run("task lint:install check:round")), "mine.yml mine"},
		{"several task names with a flag", "  lint:install:\n    cmds:\n      - echo hi\n", job("9", run("task -p lint:install check:full")), "mine.yml mine"},
		{"a name on a continuation line", "", job("9", run("task \\\ncheck:round")), "mine.yml mine"},
		{"a name after another Taskfile flag", "", job("9", run("task -t other.yml check:round")), "names another Taskfile"},
		{"a name after a directory flag", "", job("9", run("task --dir . check:round")), "names another Taskfile"},
		{"a name after a directory flag with a value", "", job("9", run("task -d=sub check:round")), "names another Taskfile"},
		{"a name piped to xargs", "", job("9", run("echo check:round | xargs task")), "mine.yml mine"},
		{"a quoted name in an env value", "", job("9", run("T='check:full' sh -c \"task $T\"")), "mine.yml mine"},
		{"a name followed by a semicolon", "", job("9", run("(task check:round;echo ok)")), "mine.yml mine"},
		{"a longer name does not count", "", job("1", run("task check:round-foo")), ""},
		{"a name with a prefix does not count", "", job("1", run("task xcheck:round")), ""},
		{"a value flag in a job that reaches nothing", "", job("1", run("task -t other.yml hello")), ""},
		{"a Taskfile with includes", "includes:\n  sub: ./sub\n", job("1", run("go vet ./...")), "has includes"},
		{"a Taskfile task with a value flag", "  ci:\n    cmds:\n      - task -d sub hello\n", job("1", run("go vet ./...")), "task ci cannot be judged"},
	} {
		tf, dir := checkTimeoutFixture(t, "9m", c.extra)
		tf = append(tf, c.tasks...)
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
		_, _, _, err := fullFlags([]string{"-test-timeout", "3m", "-check-timeout", limit}, &bytes.Buffer{})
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
