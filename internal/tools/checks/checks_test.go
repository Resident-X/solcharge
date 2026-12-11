package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

const mod = "example.com/m"

// pkgs is a small module: b imports a, c's tests import b, d's external
// tests import c, e is unrelated, and parity/oracle mirror the repository's.
var pkgs = []Package{
	{ImportPath: mod + "/internal/a", Dir: "internal/a"},
	{ImportPath: mod + "/internal/b", Dir: "internal/b", Imports: []string{mod + "/internal/a", "fmt"}, Deps: []string{mod + "/internal/a", "fmt"}},
	{ImportPath: mod + "/internal/c", Dir: "internal/c", TestImports: []string{mod + "/internal/b", "testing"}},
	{ImportPath: mod + "/internal/d", Dir: "internal/d", XTestImports: []string{mod + "/internal/c", mod + "/internal/d"}},
	{ImportPath: mod + "/internal/e", Dir: "internal/e", Imports: []string{"strings"}, Deps: []string{"strings"}},
	{ImportPath: mod + "/internal/parity", Dir: "internal/parity"},
	{ImportPath: mod + "/internal/oracle", Dir: "internal/oracle", TestImports: []string{mod + "/internal/parity"}},
	{ImportPath: mod + "/cmd/tool", Dir: "cmd/tool", Imports: []string{mod + "/internal/b"}, Deps: []string{mod + "/internal/a", mod + "/internal/b"}},
}

func short(paths []string) []string {
	var out []string
	for _, p := range paths {
		out = append(out, strings.TrimPrefix(p, mod+"/"))
	}
	return out
}

// SOL-CORE-FOUNDATION.C1: the affected packages are the changed packages and
// every package whose code or tests import one, directly or through others;
// a changed file belongs to the package whose directory holds it, test data
// included; module, task and workflow files select everything; the
// divergence decision selects the parity and oracle packages.
// PER-MAINTAINER-001.C5
func TestAffectedPackages(t *testing.T) {
	cases := []struct {
		name    string
		changed []string
		want    []string
		all     bool
	}{
		{"code of a", []string{"internal/a/a.go"}, []string{"cmd/tool", "internal/a", "internal/b", "internal/c"}, false},
		{"test data of a", []string{"internal/a/testdata/day.json"}, []string{"cmd/tool", "internal/a", "internal/b", "internal/c"}, false},
		{"test of c", []string{"internal/c/c_test.go"}, []string{"internal/c", "internal/d"}, false},
		{"unrelated package", []string{"internal/e/e.go"}, []string{"internal/e"}, false},
		{"docs only", []string{"README.md", "docs/x.md"}, nil, false},
		{"another graph file", []string{"specs/decisions/DEC-OTHER.req.yaml"}, nil, false},
		{"divergence decision", []string{"specs/decisions/DEC-PREDECESSOR-DIVERGENCES.req.yaml"}, []string{"internal/oracle", "internal/parity"}, false},
		{"go.mod", []string{"go.mod"}, nil, true},
		{"go.sum", []string{"internal/e/e.go", "go.sum"}, nil, true},
		{"task file", []string{"Taskfile.yml"}, nil, true},
		{"workflow", []string{".github/workflows/ci.yml"}, nil, true},
	}
	for _, c := range cases {
		got, all := Affected(pkgs, c.changed)
		if c.all {
			if !all || len(got) != len(pkgs) {
				t.Errorf("%s: all %v, %d packages; want every package", c.name, all, len(got))
			}
			continue
		}
		if all || !slices.Equal(short(got), c.want) {
			t.Errorf("%s: %v (all %v), want %v", c.name, short(got), all, c.want)
		}
	}
}

func jsonl(lines ...string) *strings.Reader { return strings.NewReader(strings.Join(lines, "\n")) }

// SOL-CORE-FOUNDATION.C1: a fast test over the per-test budget fails the
// checks, naming its package, its name and its time; subtests and tests
// within budget do not, and failing tests are named by package and test.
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
	if _, err := ParseResults(jsonl(`{"Action":`), mod, 0); err == nil {
		t.Error("a broken event was accepted")
	}
	noBudget, _ := ParseResults(jsonl(`{"Action":"pass","Package":"example.com/m/a","Test":"TestLong","Elapsed":90}`), mod, 0)
	if len(noBudget.OverBudget) != 0 {
		t.Error("a full run without a budget flagged a slow test")
	}
}

// SOL-CORE-FOUNDATION.C2: each failure is named with its platform on a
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

// SOL-CORE-FOUNDATION.C2: check:daily's first line is green, red, none or
// unknown for the latest completed scheduled run on main, skipping cancelled
// runs; on red it gives the run's link and one line per failing test naming
// its platform, package and test name.
// PER-MAINTAINER-001.C5
func TestDailyVerdict(t *testing.T) {
	url := "https://github.com/o/r/actions/runs/"
	failLog := "j\ts\t2026-12-12T16:00:00Z " + marker + "darwin/arm64 internal/core.TestStaleHolds\n" +
		"j\ts\t2026-12-12T16:00:00Z " + marker + "linux/amd64 internal/core.TestStaleHolds\n"
	cases := []struct {
		name string
		gh   fakeGh
		want []string
	}{
		{"gh unavailable", fakeGh{listErr: errors.New("exec: \"gh\": executable file not found\nmore")},
			[]string{"unknown", `cannot read the scheduled runs: exec: "gh": executable file not found`}},
		{"workflow not on main yet", fakeGh{listErr: errors.New("HTTP 404: workflow daily.yml not found on the default branch")}, []string{"none"}},
		{"unreadable answer", fakeGh{list: "<html>"}, []string{"unknown"}},
		{"no run yet", fakeGh{list: "[]"}, []string{"none"}},
		{"only cancelled runs", fakeGh{list: `[{"databaseId":3,"conclusion":"cancelled","url":"u3"}]`}, []string{"none"}},
		{"green", fakeGh{list: `[{"databaseId":7,"conclusion":"success","url":"` + url + `7"}]`}, []string{"green", url + "7"}},
		{"cancelled latest, green before", fakeGh{list: `[{"databaseId":8,"conclusion":"cancelled","url":"u8"},{"databaseId":7,"conclusion":"success","url":"u7"}]`},
			[]string{"green", "u7"}},
		{"red", fakeGh{list: `[{"databaseId":9,"conclusion":"failure","url":"u9"}]`, log: failLog},
			[]string{"red", "u9", "darwin/arm64 internal/core.TestStaleHolds", "linux/amd64 internal/core.TestStaleHolds"}},
		{"timed out", fakeGh{list: `[{"databaseId":9,"conclusion":"timed_out","url":"u9"}]`, log: failLog},
			[]string{"red", "u9", "darwin/arm64 internal/core.TestStaleHolds", "linux/amd64 internal/core.TestStaleHolds"}},
		{"red, log unreadable", fakeGh{list: `[{"databaseId":9,"conclusion":"failure","url":"u9"}]`, logErr: errors.New("HTTP 410")},
			[]string{"red", "u9", "cannot read the failing tests: HTTP 410"}},
		{"red, no test named", fakeGh{list: `[{"databaseId":9,"conclusion":"failure","url":"u9"}]`, log: "setup failed\n"},
			[]string{"red", "u9"}},
	}
	for _, c := range cases {
		got := Daily(c.gh.run, "daily.yml")
		if len(got) < len(c.want) || !slices.Equal(got[:len(c.want)], c.want) {
			t.Errorf("%s: %q, want it to start %q", c.name, got, c.want)
		}
		if first := got[0]; first != "green" && first != "red" && first != "none" && first != "unknown" {
			t.Errorf("%s: first line %q", c.name, first)
		}
		list := strings.Join(c.gh.asked[0], " ")
		for _, want := range []string{"--workflow daily.yml", "--branch main", "--event schedule", "--status completed"} {
			if !strings.Contains(list, want) {
				t.Errorf("%s: run list asked %q without %q", c.name, list, want)
			}
		}
	}
}
