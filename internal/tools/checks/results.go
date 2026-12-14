package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

// event is one line of `go test -json`.
type event struct {
	Action  string
	Package string
	Test    string
	Elapsed float64
	Output  string
}

// Results are the failures one `go test -json` run reports.
type Results struct {
	// Failed names each failing test as package.TestName, or a package that
	// failed outside any test (for example to build) as "package (package
	// failed)", in order.
	Failed []string
	// OverBudget describes each passing fast test that ran longer than the
	// per-test budget in this run, naming its package, its name and its time.
	// A test whose result came from the test cache is never listed: its time
	// is a replay, not a measurement (PER-MAINTAINER-001.C5).
	OverBudget []string
	// Candidates are the tests in OverBudget as data, for the solo re-run
	// that judges them (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY).
	Candidates []Candidate
	// CachedOver describes each test over the budget whose package took its
	// results from the cache: reported, not judged.
	CachedOver []string
	// Output holds the output of each failing test or package, by name.
	Output map[string]string
	// Packages is how many packages reported a result.
	Packages int
	// Cached is how many of them took their results from the test cache,
	// read from go test's own per-package marker, the package's output line
	// "ok  \t<pkg>\t(cached)" (PER-MAINTAINER-001.C5).
	Cached int
	// Suite is the sum of the times the top-level tests reported, passing,
	// failing or skipped; a subtest's time is already in its parent's. A
	// cached result replays its test's original time, so the sum is the same
	// with a warm or a cold cache.
	Suite time.Duration
	// Times holds each top-level test's reported time, in the order reported.
	Times []TestTime
}

// Candidate is a passing top-level test that ran over the per-test budget.
type Candidate struct {
	Import string // the package's import path, as go test names it
	Pkg    string // the package relative to the module
	Test   string
	Took   time.Duration
}

// TestTime is one top-level test's reported time.
type TestTime struct {
	Name string // package.TestName, the package relative to the module
	Took time.Duration
}

// Slowest names the n top-level tests that took longest, slowest first, each
// with its time.
func (r Results) Slowest(n int) []string {
	times := append([]TestTime(nil), r.Times...)
	sort.SliceStable(times, func(i, j int) bool { return times[i].Took > times[j].Took })
	var out []string
	for i := 0; i < n && i < len(times); i++ {
		out = append(out, fmt.Sprintf("%s %s", times[i].Name, times[i].Took))
	}
	return out
}

// ParseResults reads `go test -json` output. Package paths are shown relative
// to module; budget is the per-test budget (zero: none). Only top-level tests
// are held to the budget, since a test's time includes its subtests'.
func ParseResults(r io.Reader, module string, budget time.Duration) (Results, error) {
	res := Results{Output: map[string]string{}}
	out := map[string]*strings.Builder{}
	// Over-budget tests wait, per package, for the package's terminal event:
	// the cache marker comes after the test events and before it.
	pending := map[string][]Candidate{}
	cachedPkg := map[string]bool{}
	settle := func(imp string) {
		for _, c := range pending[imp] {
			if cachedPkg[imp] {
				res.CachedOver = append(res.CachedOver, fmt.Sprintf("%s %s took %s, over the per-test budget of %s, from the test cache: reported, not judged", c.Pkg, c.Test, c.Took, budget))
				continue
			}
			res.Candidates = append(res.Candidates, c)
			res.OverBudget = append(res.OverBudget, fmt.Sprintf("%s %s took %s, over the per-test budget of %s (mark it slow if it cannot fit)", c.Pkg, c.Test, c.Took, budget))
		}
		delete(pending, imp)
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var e event
		if err := json.Unmarshal(line, &e); err != nil {
			return res, fmt.Errorf("go test -json: %v: %s", err, line)
		}
		pkg := strings.TrimPrefix(strings.TrimPrefix(e.Package, module), "/")
		name := pkg
		if e.Test != "" {
			name = pkg + "." + e.Test
		}
		d := time.Duration(e.Elapsed * float64(time.Second))
		if top := e.Test != "" && !strings.Contains(e.Test, "/"); top && (e.Action == "pass" || e.Action == "fail" || e.Action == "skip") {
			res.Suite += d
			res.Times = append(res.Times, TestTime{Name: name, Took: d})
		}
		switch e.Action {
		case "output":
			if out[name] == nil {
				out[name] = &strings.Builder{}
			}
			out[name].WriteString(e.Output)
			if e.Test == "" && cachedLine(e.Output) {
				res.Cached++
				cachedPkg[e.Package] = true
			}
		case "fail":
			if e.Test == "" {
				settle(e.Package)
				res.Packages++
				if !hasPrefix(res.Failed, pkg+".") {
					name = pkg + " (package failed)"
					res.Failed = append(res.Failed, name)
					res.Output[name] = text(out[pkg])
				}
				continue
			}
			res.Failed = append(res.Failed, name)
			res.Output[name] = text(out[name])
		case "pass":
			if e.Test == "" {
				settle(e.Package)
				res.Packages++
				continue
			}
			if budget > 0 && !strings.Contains(e.Test, "/") && d > budget {
				pending[e.Package] = append(pending[e.Package], Candidate{Import: e.Package, Pkg: pkg, Test: e.Test, Took: d})
			}
		case "skip":
			if e.Test == "" {
				settle(e.Package)
				res.Packages++
			}
		}
	}
	// A package that never reported its end (an aborted run) has no cache
	// marker either, so its results are fresh.
	for imp := range pending {
		settle(imp)
	}
	sort.Strings(res.OverBudget)
	sort.Strings(res.CachedOver)
	sort.SliceStable(res.Candidates, func(i, j int) bool {
		a, b := res.Candidates[i], res.Candidates[j]
		return a.Pkg+"."+a.Test < b.Pkg+"."+b.Test
	})
	return res, sc.Err()
}

// cachedLine reports whether a package's output line is go test's marker
// for results taken from the test cache: "ok", the package, then a field
// that starts with "(cached)", tab-separated ("(cached) [no tests to run]" for
// a package with no test to run).
func cachedLine(line string) bool {
	f := strings.Split(strings.TrimRight(line, "\n"), "\t")
	return len(f) >= 3 && strings.TrimSpace(f[0]) == "ok" && strings.HasPrefix(strings.TrimSpace(f[2]), "(cached)")
}

func hasPrefix(list []string, prefix string) bool {
	for _, s := range list {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

func text(b *strings.Builder) string {
	if b == nil {
		return ""
	}
	return b.String()
}

// marker opens the log line that names one failure, so the daily verdict can
// find failing tests in a run's log.
const marker = "solcharge-failed: "

// FailureLines are the lines that report failures for the platform, one per
// failure: the marker, the platform, and the failing test or check.
func FailureLines(platform string, failed []string) []string {
	var out []string
	for _, f := range failed {
		out = append(out, marker+platform+" "+f)
	}
	return out
}

// Summary is the markdown a CI job adds to its run summary.
func Summary(title, platform string, failed []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## %s on %s\n\n", title, platform)
	if len(failed) == 0 {
		b.WriteString("All checks passed.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "%d failing:\n\n", len(failed))
	for _, f := range failed {
		fmt.Fprintf(&b, "- `%s` `%s`\n", platform, f)
	}
	return b.String()
}
