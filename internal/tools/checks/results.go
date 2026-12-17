package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"slices"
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
	// Output holds the output of each failing test or package, by name.
	Output map[string]string
	// Packages is how many packages reported a result.
	Packages int
	// Cached is how many of them took their results from the test cache,
	// read from go test's own per-package marker, the package's output line
	// "ok  \t<pkg>\t(cached)" (PER-MAINTAINER-001.C5).
	Cached int
	// Ran names, in the order reported, each package that ran its tests rather
	// than took its results from the test cache, relative to the module. A
	// package with no test files ran nothing and is not named.
	Ran []string
	// Suite is the sum of the times the top-level tests reported, passing,
	// failing or skipped; a subtest's time is already in its parent's. A
	// cached result replays its test's original time, so the sum is the same
	// with a warm or a cold cache.
	Suite time.Duration
	// Times holds each top-level test's reported time, in the order reported.
	Times []TestTime
}

// TestTime is one top-level test's reported time.
type TestTime struct {
	Name string // package.TestName, the package relative to the module
	Took time.Duration
	// Cached is whether the test's result came from the test cache: its time
	// is then a replay of an earlier run's (PER-MAINTAINER-001.C5).
	Cached bool
}

// cachedMark marks a time served from the test cache.
func cachedMark(cached bool) string {
	if cached {
		return " (cached)"
	}
	return ""
}

// Slowest names the n top-level tests that took longest, slowest first, each
// with its time.
func (r Results) Slowest(n int) []string {
	times := append([]TestTime(nil), r.Times...)
	sort.SliceStable(times, func(i, j int) bool { return times[i].Took > times[j].Took })
	var out []string
	for i := 0; i < n && i < len(times); i++ {
		out = append(out, fmt.Sprintf("%s %s%s", times[i].Name, times[i].Took, cachedMark(times[i].Cached)))
	}
	return out
}

// ParseResults reads `go test -json` output. Package paths are shown relative
// to module. A top-level test that started but never reported a result when
// its package failed (one stopped at the hard time limit, which go reports
// only as the package failing) is named as a failing test, with its own
// output (DEC-BUILD-TIME-REPORTED-NOT-JUDGED, PER-MAINTAINER-001.C5).
func ParseResults(r io.Reader, module string) (Results, error) {
	res := Results{Output: map[string]string{}}
	out := map[string]*strings.Builder{}
	// Each package's times (as indexes into res.Times) and unfinished
	// top-level tests wait for the package's terminal event: the cache marker
	// comes after the test events and before it.
	timesOf := map[string][]int{}
	unfinished := map[string][]string{}
	cachedPkg := map[string]bool{}
	noTests := map[string]bool{}
	ran := func(imp string) {
		if !cachedPkg[imp] && !noTests[imp] {
			name := strings.TrimPrefix(strings.TrimPrefix(imp, module), "/")
			if name == "" {
				name = "." // the module's root package
			}
			res.Ran = append(res.Ran, name)
		}
	}
	settle := func(imp string) {
		for _, i := range timesOf[imp] {
			res.Times[i].Cached = cachedPkg[imp]
		}
		delete(timesOf, imp)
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
		d := time.Duration(e.Elapsed * float64(time.Second)).Round(time.Microsecond)
		if top := e.Test != "" && !strings.Contains(e.Test, "/"); top {
			switch e.Action {
			case "run":
				unfinished[e.Package] = append(unfinished[e.Package], e.Test)
			case "pass", "fail", "skip":
				unfinished[e.Package] = slices.DeleteFunc(unfinished[e.Package], func(t string) bool { return t == e.Test })
				res.Suite += d
				timesOf[e.Package] = append(timesOf[e.Package], len(res.Times))
				res.Times = append(res.Times, TestTime{Name: name, Took: d})
			}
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
			if e.Test == "" && strings.Contains(e.Output, "[no test files]") {
				noTests[e.Package] = true
			}
		case "fail":
			if e.Test == "" {
				settle(e.Package)
				res.Packages++
				ran(e.Package)
				for _, t := range unfinished[e.Package] {
					hung := pkg + "." + t
					res.Failed = append(res.Failed, hung)
					res.Output[hung] = text(out[hung])
				}
				delete(unfinished, e.Package)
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
				ran(e.Package)
				continue
			}
		case "skip":
			if e.Test == "" {
				settle(e.Package)
				res.Packages++
				ran(e.Package)
			}
		}
	}
	// A package that never reported its end (an aborted run) has no cache
	// marker either, so its results are fresh.
	for imp := range timesOf {
		settle(imp)
	}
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
