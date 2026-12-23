package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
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
	// Suite is the sum of the top-level tests' times, passing, failing or
	// skipped. A cached result replays its test's original time, so the sum is the same
	// with a warm or a cold cache.
	Suite time.Duration
	// Times holds each top-level test's time, in the order reported: what it
	// reported itself, plus the time of the subtests it ran side by side,
	// which the runner leaves out of it. A subtest run in turn is already in
	// its parent's time.
	Times []TestTime
	// PackageTimes holds each package's elapsed time, in the order reported,
	// named relative to the module. A package with no test files is not named.
	PackageTimes []TestTime
}

// TestTime is one top-level test's or package's time.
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

// add appends another run's results to these.
func (r *Results) add(o Results) {
	r.Failed = append(r.Failed, o.Failed...)
	if r.Output == nil {
		r.Output = map[string]string{}
	}
	maps.Copy(r.Output, o.Output)
	r.Packages += o.Packages
	r.Cached += o.Cached
	r.Ran = append(r.Ran, o.Ran...)
	r.Suite += o.Suite
	r.Times = append(r.Times, o.Times...)
	r.PackageTimes = append(r.PackageTimes, o.PackageTimes...)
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
//
// Where the package's output holds the runner's own timeout panic, whichever
// test or subtest the runner attached it to, the failure says the test was cut
// off and names the subtests the runner listed as running, and its output
// opens with the panic and that list. A test the list does not hold (one
// paused, waiting to run beside others) is not named. A package cut off with
// no unfinished test to name is named itself, as cut off. A package stopped
// without that panic is reported by its unfinished tests alone.
func ParseResults(r io.Reader, module string) (Results, error) {
	return parsePart(r, module, "")
}

// parsePart is [ParseResults] for one part of a package's run: every package
// it names carries the part's label, so that no part's result replaces or
// merges with another's.
func parsePart(r io.Reader, module, label string) (Results, error) {
	p := &resultsReader{module: module, label: label, res: Results{Output: map[string]string{}},
		out: map[string]*strings.Builder{}, timesOf: map[string][]int{},
		unfinished: map[string][]string{}, subs: map[string]*subtests{}, cachedPkg: map[string]bool{},
		noTests: map[string]bool{}, cuts: map[string]*cutOff{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var e event
		if err := json.Unmarshal(line, &e); err != nil {
			return p.res, fmt.Errorf("go test -json: %v: %s", err, line)
		}
		p.event(e)
	}
	// A package that never reported its end (an aborted run) has no cache
	// marker either, so its results are fresh.
	for imp := range p.timesOf {
		p.settle(imp)
	}
	return p.res, sc.Err()
}

// resultsReader is the state of one [ParseResults] reading.
type resultsReader struct {
	module string
	label  string // the part's, empty for a whole run
	res    Results
	out    map[string]*strings.Builder
	// Each package's times (as indexes into res.Times) and unfinished
	// top-level tests wait for the package's terminal event: the cache marker
	// comes after the test events and before it.
	timesOf            map[string][]int
	unfinished         map[string][]string
	cachedPkg, noTests map[string]bool
	cuts               map[string]*cutOff
	subs               map[string]*subtests
}

// relative is the package path shown relative to the module, with the part's
// label.
func (p *resultsReader) relative(imp string) string {
	return strings.TrimPrefix(strings.TrimPrefix(imp, p.module), "/") + p.label
}

func (p *resultsReader) event(e event) {
	name := p.relative(e.Package)
	if e.Test != "" {
		name += "." + e.Test
	}
	d := time.Duration(e.Elapsed * float64(time.Second)).Round(time.Microsecond)
	if e.Test != "" && !strings.Contains(e.Test, "/") {
		p.topLevel(e, name, d)
	}
	if e.Test != "" {
		p.subtest(e, d)
	}
	switch {
	case e.Action == "output":
		p.output(e, name)
	case e.Test == "" && (e.Action == "pass" || e.Action == "fail" || e.Action == "skip"):
		p.packageEnd(e, d)
	case e.Action == "fail":
		p.fail(name, text(p.out[name]))
	}
}

// topLevel follows a top-level test from its start to its result.
func (p *resultsReader) topLevel(e event, name string, d time.Duration) {
	switch e.Action {
	case "run":
		p.unfinished[e.Package] = append(p.unfinished[e.Package], e.Test)
	case "pass", "fail", "skip":
		p.unfinished[e.Package] = slices.DeleteFunc(p.unfinished[e.Package], func(t string) bool { return t == e.Test })
		p.res.Suite += d
		p.timesOf[e.Package] = append(p.timesOf[e.Package], len(p.res.Times))
		p.res.Times = append(p.res.Times, TestTime{Name: name, Took: d})
	}
}

// subtest keeps what a package's tests report about their subtests.
func (p *resultsReader) subtest(e event, d time.Duration) {
	s := p.subs[e.Package]
	if s == nil {
		s = &subtests{ran: map[string]bool{}, took: map[string]time.Duration{}, beside: map[string][]string{}}
		p.subs[e.Package] = s
	}
	switch e.Action {
	case "run":
		s.ran[e.Test] = true
	case "pause":
		s.pause(e.Test)
	case "pass", "fail", "skip":
		s.took[e.Test] = d
	}
}

// subtests are one package's tests by the names the runner gives them: which
// ran, the time each reported, and each one's direct subtests that paused to
// run side by side.
type subtests struct {
	ran    map[string]bool
	took   map[string]time.Duration
	beside map[string][]string
}

// pause files a paused subtest under its parent, the nearest name above it
// that ran (a subtest's own name can hold a slash). A top-level test has none.
func (s *subtests) pause(test string) {
	for i := strings.LastIndex(test, "/"); i >= 0; i = strings.LastIndex(test[:i], "/") {
		if s.ran[test[:i]] {
			s.beside[test[:i]] = append(s.beside[test[:i]], test)
			return
		}
	}
}

// unreported is the time of the subtests the test ran side by side, and of
// those they ran so in turn: none of it is in the time the test reported.
func (s *subtests) unreported(test string) time.Duration {
	var sum time.Duration
	for _, sub := range s.beside[test] {
		sum += s.took[sub] + s.unreported(sub)
	}
	return sum
}

func (p *resultsReader) output(e event, name string) {
	if p.out[name] == nil {
		p.out[name] = &strings.Builder{}
	}
	p.out[name].WriteString(e.Output)
	if p.cuts[e.Package] == nil {
		p.cuts[e.Package] = &cutOff{}
	}
	p.cuts[e.Package].read(e.Output)
	if e.Test != "" {
		return
	}
	if cachedLine(e.Output) {
		p.res.Cached++
		p.cachedPkg[e.Package] = true
	}
	if strings.Contains(e.Output, "[no test files]") {
		p.noTests[e.Package] = true
	}
}

func (p *resultsReader) packageEnd(e event, d time.Duration) {
	p.settle(e.Package)
	p.res.Packages++
	pkg := p.relative(e.Package)
	shown := pkg
	if shown == "" {
		shown = "." // the module's root package
	}
	if !p.cachedPkg[e.Package] && !p.noTests[e.Package] {
		p.res.Ran = append(p.res.Ran, shown)
	}
	if e.Action != "skip" {
		p.res.PackageTimes = append(p.res.PackageTimes, TestTime{Name: shown, Took: d, Cached: p.cachedPkg[e.Package]})
	}
	if e.Action == "fail" {
		p.packageFailed(e.Package, pkg)
	}
}

// packageFailed names what a failed package left unreported: each unfinished
// test, or the package itself.
func (p *resultsReader) packageFailed(imp, pkg string) {
	c := p.cuts[imp]
	if c == nil || c.message == "" {
		c = nil
	}
	named := false
	for _, t := range p.unfinished[imp] {
		hung := pkg + "." + t
		label, output := hung, text(p.out[hung])
		if c != nil {
			subs, running := c.under(t)
			// With no list (a hung example is not in one) every unfinished
			// test is the cut-off one.
			if len(c.running) > 0 && !running {
				continue
			}
			label += " (cut off at the time limit"
			if len(subs) > 0 {
				label += " while running " + strings.Join(subs, ", ")
			}
			label += ")"
			output = c.report() + output
		}
		p.fail(label, output)
		named = true
	}
	delete(p.unfinished, imp)
	switch {
	case c != nil && !named:
		p.fail(pkg+" (package failed, cut off at the time limit)", c.report()+text(p.out[pkg]))
	case c == nil && !hasPrefix(p.res.Failed, pkg+"."):
		p.fail(pkg+" (package failed)", text(p.out[pkg]))
	}
}

func (p *resultsReader) fail(name, output string) {
	p.res.Failed = append(p.res.Failed, name)
	p.res.Output[name] = output
}

// settle completes the times of a package once all its events are read, a
// subtest's result being able to follow its parent's: it adds the subtests run
// side by side and marks each time as cached or not.
func (p *resultsReader) settle(imp string) {
	for _, i := range p.timesOf[imp] {
		t := &p.res.Times[i]
		more := p.subs[imp].unreported(strings.TrimPrefix(t.Name, p.relative(imp)+"."))
		t.Took += more
		p.res.Suite += more
		t.Cached = p.cachedPkg[imp]
	}
	delete(p.timesOf, imp)
}

// The runner's own report of a test binary it stopped at the hard time limit:
// the panic's line, then, where tests were running, this header and one
// indented line for each.
const (
	timeoutPanic  = "panic: test timed out after "
	runningHeader = "\trunning tests:"
)

// cutOff reads, from one package's output lines in order, the runner's timeout
// panic and its list of running tests. The runner's panic ends the package, so
// where more than one reads as it, the last is the one kept.
type cutOff struct {
	message string   // the panic's line, empty when there was none
	running []string // the list's lines, as printed
	// A line that reads as the panic's is the runner's only when what the
	// runner prints next follows it: the list's header, or a blank line and
	// the goroutines. A test can write such a line itself.
	found   string // the panic's text in a line, not yet followed
	atStart bool   // it began its line
	blank   bool   // a blank line has followed it
	inList  bool
}

func (c *cutOff) read(line string) {
	line = strings.TrimSuffix(line, "\n")
	if c.inList {
		if strings.HasPrefix(line, "\t\t") {
			c.running = append(c.running, line)
			return
		}
		c.inList = false
	}
	switch {
	case c.found == "":
	case line == runningHeader && !c.blank:
		c.confirm()
		c.inList = true
	case line == "" && c.atStart && !c.blank:
		c.blank = true
		return
	case c.blank && strings.HasPrefix(line, "goroutine "):
		c.confirm()
	}
	c.found, c.blank = "", false
	// A test's unfinished line of output can run into the panic's: that one
	// is the runner's only when the list's header follows it.
	if i := strings.Index(line, timeoutPanic); i >= 0 {
		c.found, c.atStart = line[i:], i == 0
	}
}

// confirm takes the panic found as the runner's, in place of any before it.
func (c *cutOff) confirm() { c.message, c.running = c.found, nil }

// under is the running subtests of the top-level test, and whether it or any
// of them was running.
func (c *cutOff) under(top string) (subs []string, running bool) {
	for _, l := range c.running {
		name := strings.TrimSpace(l)
		if i := strings.LastIndex(name, " ("); i >= 0 {
			name = name[:i] // the time it had run, which differs between runs
		}
		if strings.HasPrefix(name, top+"/") {
			subs, running = append(subs, name), true
		}
		if name == top {
			running = true
		}
	}
	return subs, running
}

// report is the runner's message and list, as printed.
func (c *cutOff) report() string {
	out := c.message + "\n"
	if len(c.running) > 0 {
		out += runningHeader + "\n" + strings.Join(c.running, "\n") + "\n"
	}
	return out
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
