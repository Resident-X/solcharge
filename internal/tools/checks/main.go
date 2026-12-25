// Command checks runs the repository's build checks, the full run and the
// daily verdict. The task file's check tasks call it with its tuning values,
// which it takes as required flags with no defaults of its own; CI runs the
// same tasks.
//
//	checks round -build-target <duration> -suite-target <duration> -test-target <duration> -test-timeout <duration> -check-timeout <duration>
//	checks full -test-timeout <duration> -check-timeout <duration> [-share <share>]
//	checks daily -workflow <workflow file>
//	checks release -workflow <workflow file> -step patch|minor|major -start <commit> -notes <file>
//	checks release-card -release <dir> -card <repository card>
//	checks release-contents -release <dir> -card <repository card>
//	checks repo-settings apply -confirm <owner/name> -recency <duration>
//	checks repo-settings check
//
// round and full run from the module root. The static-analysis gate's inputs
// (the linter, its configuration, the exceptions list and the main branch's
// ref) are fixed in this tool, not flags, so a change cannot loosen the gate
// by pointing it elsewhere.
//
// round is a build's checks: go vet over every package (which compiles every
// test, slow ones included), the static-analysis gate (golangci-lint over the
// whole module, failing on every finding the exceptions list does not name, on
// a stale or exceeded exception, on an exception the main branch's list
// lacks or records lower, on a configuration looser than main's, on a nolint
// directive or generated-code header, and on a second module), a static linux/amd64 build with cgo disabled, a pass that
// builds every package's test binary without running any (go test -exec true,
// so a hung build of the test binaries is stopped at the check limit and named),
// and the whole fast suite (go test -short ./...) through the toolchain's test
// cache, which re-runs only the tests whose code, imports, or files,
// directory listings and environment variables read have changed, and reuses
// every other result. The round passes or fails on results alone: a failing
// check or test fails it, and a time over its target never does
// (DEC-BUILD-TIME-REPORTED-NOT-JUDGED, PER-MAINTAINER-001.C5). Every round
// reports the checks' time, the fast suite's time (the cache replays each
// test's original time, so it is measured the same warm or cold) and its
// slowest tests against their targets, marks a time from the test cache, and
// names each fast test over the per-test target as a candidate to mark slow.
// A test still running at the hard time limit (-test-timeout) is stopped and
// fails the round, named as a failure; so is every other command the round
// starts (vet, the linter and its fetch of the main branch's ref, the build,
// the test binaries' build pass)
// at its own hard time limit (-check-timeout), stopped with every process it
// started.
//
// full runs the same compile checks (the test binaries' build pass included) and static-analysis gate, and every test, slow ones included, with
// the cache's results never reused (-count=1), so anything the cache would
// hide is caught there. It runs side by side, each under -test-timeout: the
// parts of the program package and everything else (parts.go). -share runs one
// share of it, so a platform's full run can be split over runners; an empty one
// is the whole run. The share without the compile checks and the gate still
// builds every test binary first.
//
// repo-settings applies the public repository's declared settings, once the
// owner confirms by naming the repository and the required check's latest
// hosted run has executed, or reads them back (reposettings.go).
//
// Both name each failing test with its platform on a marker line in the log
// and in the CI run summary (GITHUB_STEP_SUMMARY), where daily reads them.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// Targets are the check round's tuning values.
type Targets struct {
	// Build is the time the whole round aims to take by the wall clock.
	Build time.Duration
	// Suite is the time the fast suite's top-level tests aim to take
	// together, by the times they report.
	Suite time.Duration
	// Test is the time one fast test aims to take.
	Test time.Duration
	// Timeout is the hard time limit: a test binary still running at it is
	// stopped and the round fails. Unlike the targets, it is judged.
	Timeout time.Duration
	// CheckTimeout is the hard time limit of each non-test command: one still
	// running at it is stopped and the round fails.
	CheckTimeout time.Duration
}

// run dispatches one check; a missing or invalid tuning flag refuses to run
// with exit code 2 before any check starts.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		sayln(stderr, "usage: checks round|full|daily|release|release-card|release-contents|maintainer-walk|repo-settings|reports|lint-pin|pin-times|publicclean [flags]")
		return 2
	}
	switch args[0] {
	case "round":
		t, err := roundFlags(args[1:], stderr)
		if err != nil {
			sayln(stderr, "checks round:", err)
			return 2
		}
		ctx, stop := interruptContext()
		defer stop()
		return round(stdout, limited{ctx, t.CheckTimeout}, t)
	case "full":
		limit, checkLimit, share, err := fullFlags(args[1:], stderr)
		if err != nil {
			sayln(stderr, "checks full:", err)
			return 2
		}
		ctx, stop := interruptContext()
		defer stop()
		return full(stdout, limited{ctx, checkLimit}, limit, share)
	case "daily":
		workflow, err := dailyFlags(args[1:], stderr)
		if err != nil {
			sayln(stderr, "checks daily:", err)
			return 2
		}
		for _, l := range Daily(gh, workflow) {
			sayln(stdout, l)
		}
		return 0
	case "release":
		return releaseCmd(args[1:], gh, runGit, stdout, stderr)
	case "maintainer-walk":
		return maintainerWalkCmd(args[1:], runGit, runCmd, stdout, stderr)
	case "release-card":
		return releaseCardCmd(args[1:], stdout, stderr)
	case "release-contents":
		return releaseContentsCmd(args[1:], stdout, stderr)
	case "repo-settings":
		return repoSettings(args[1:], gh, time.Now(), stdout, stderr)
	case "reports":
		return reportsCmd(args[1:], gh, stdout, stderr)
	case "publicclean":
		return publicClean(args[1:], os.Stdin, stdout, stderr, os.Getenv)
	case "pin-times":
		if len(args) != 2 {
			sayln(stderr, "usage: checks pin-times <dir>")
			return 2
		}
		if err := pinTimes(stdout, args[1]); err != nil {
			sayln(stderr, err)
			return 1
		}
		return 0
	case "lint-pin":
		// lint:install reads the pinned linter's SHA-256 here, the gate's own
		// pin, so the install and the gate check one source.
		if len(args) > 1 {
			sayf(stderr, "checks lint-pin: unexpected argument %q\n", args[1])
			return 2
		}
		pin, err := LintPin(runtime.GOOS, runtime.GOARCH)
		if err != nil {
			sayln(stderr, "checks lint-pin:", err)
			return 1
		}
		sayln(stdout, pin)
		return 0
	default:
		sayf(stderr, "unknown check %q\n", args[0])
		return 2
	}
}

// interruptContext is cancelled by the first interrupt or termination signal,
// which stops the run's commands and the run; the default handling is restored
// at once, so a second signal ends the process outright.
func interruptContext() (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ctx.Done()
		stop()
	}()
	return ctx, stop
}

// roundFlags reads the round's targets and hard time limits, each required and
// above zero.
func roundFlags(args []string, stderr io.Writer) (Targets, error) {
	fs := flag.NewFlagSet("round", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var t Targets
	fs.DurationVar(&t.Build, "build-target", 0, "the time the checks aim to take by the wall clock (required)")
	fs.DurationVar(&t.Suite, "suite-target", 0, "the time the fast suite's top-level tests aim to take together (required)")
	fs.DurationVar(&t.Test, "test-target", 0, "the time one fast test aims to take (required)")
	fs.DurationVar(&t.Timeout, "test-timeout", 0, "the hard time limit a test binary may run before it is stopped and the round fails (required)")
	fs.DurationVar(&t.CheckTimeout, "check-timeout", 0, "the hard time limit each non-test command (vet, lint, build) may run before it is stopped and the round fails (required)")
	if err := fs.Parse(args); err != nil {
		return t, err
	}
	if err := noArgs(fs); err != nil {
		return t, err
	}
	if err := required(fs, "build-target", "suite-target", "test-target", "test-timeout", "check-timeout"); err != nil {
		return t, err
	}
	for name, d := range map[string]time.Duration{"build-target": t.Build, "suite-target": t.Suite, "test-target": t.Test, "test-timeout": t.Timeout, "check-timeout": t.CheckTimeout} {
		if d <= 0 {
			return t, fmt.Errorf("-%s must be above zero, got %s", name, d)
		}
	}
	return t, nil
}

// fullFlags reads the full run's hard time limits, each required and above
// zero, and the optional share; any other flag, share or argument is refused.
func fullFlags(args []string, stderr io.Writer) (testLimit, checkLimit time.Duration, share string, err error) {
	fs := flag.NewFlagSet("full", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.DurationVar(&testLimit, "test-timeout", 0, "the hard time limit a test binary may run before it is stopped and the full run fails (required)")
	fs.DurationVar(&checkLimit, "check-timeout", 0, "the hard time limit each non-test command (vet, lint, build) may run before it is stopped and the full run fails (required)")
	fs.StringVar(&share, "share", "", "the share of the full run to run, "+strings.Join(shares, " or ")+"; empty for all of it")
	if err := fs.Parse(args); err != nil {
		return 0, 0, "", err
	}
	if err := noArgs(fs); err != nil {
		return 0, 0, "", err
	}
	if err := required(fs, "test-timeout", "check-timeout"); err != nil {
		return 0, 0, "", err
	}
	if share != "" && !slices.Contains(shares, share) {
		return 0, 0, "", fmt.Errorf("-share %q: want %s, or empty for all of it", share, strings.Join(shares, " or "))
	}
	for name, d := range map[string]time.Duration{"test-timeout": testLimit, "check-timeout": checkLimit} {
		if d <= 0 {
			return 0, 0, "", fmt.Errorf("-%s must be above zero, got %s", name, d)
		}
	}
	return testLimit, checkLimit, share, nil
}

// noArgs refuses arguments left after the flags.
func noArgs(fs *flag.FlagSet) error {
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return nil
}

// dailyFlags reads the full run's workflow file name, required.
func dailyFlags(args []string, stderr io.Writer) (string, error) {
	fs := flag.NewFlagSet("daily", flag.ContinueOnError)
	fs.SetOutput(stderr)
	workflow := fs.String("workflow", "", "the full run's workflow file name (required)")
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if err := required(fs, "workflow"); err != nil {
		return "", err
	}
	if *workflow == "" {
		return "", errors.New("-workflow must name a workflow file")
	}
	return *workflow, nil
}

// required reports every named flag that was not given.
func required(fs *flag.FlagSet, names ...string) error {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	var missing []string
	for _, n := range names {
		if !set[n] {
			missing = append(missing, "-"+n)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required flag %s (the task file defines its value)", strings.Join(missing, ", "))
	}
	return nil
}

// sayf and sayln write the checks' log. A log that cannot be written leaves
// nowhere to report it, so its write error is dropped here, once.
func sayf(w io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }

func sayln(w io.Writer, a ...any) { _, _ = fmt.Fprintln(w, a...) }

func platform() string { return runtime.GOOS + "/" + runtime.GOARCH }

// gh and runGit below run unbounded: daily, release and repo-settings
// are outside round and full, whose commands all go through limited.
func gh(args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("gh", args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("gh %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String(), nil
}

// runGit is the production git runner: it runs git and returns its
// standard output.
func runGit(args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("git", args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// step runs one compile check under the hard time limit, streaming its
// output, and returns a failure name when it fails or is stopped.
func step(w io.Writer, b limited, env []string, name string, args ...string) []string {
	label := strings.Join(append(append([]string{}, env...), append([]string{name}, args...)...), " ")
	sayf(w, "== %s\n", label)
	if err := b.run(label, env, w, w, name, args...); err != nil {
		return []string{stoppedFailure(label, err)}
	}
	return nil
}

// compileChecks vets every package, which compiles every test including slow
// ones, runs the static-analysis gate, and builds the release target
// statically.
func compileChecks(w io.Writer, b limited) []string {
	failed := step(w, b, nil, "go", "vet", "./...")
	if b.ctx.Err() != nil {
		return failed
	}
	failed = append(failed, lint(w, b)...)
	if b.ctx.Err() != nil {
		return failed
	}
	failed = append(failed, step(w, b, []string{"CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64"}, "go", compileBuildArgs...)...)
	if b.ctx.Err() != nil {
		return failed
	}
	return append(failed, step(w, b, nil, "go", testBuildArgs...)...)
}

// testBuildArgs is the compile pass of the test binaries: go test builds and
// links every package's test binary and hands each to a no-op program, so no
// test starts and the pass's own time is the build phase the test run's -timeout
// does not count. Its result is cached under its own key, so the real run is
// not served from it and the test cache is not spoiled, and it runs no git
// command, so .git's time holds (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY,
// PER-MAINTAINER-001.C5). The no-op is found on the path: true is on both
// linux and macOS, though not at the same absolute path. go test -c is not
// used, as it refuses several packages that share a test binary name.
var testBuildArgs = []string{"test", "-exec", "true", "./..."}

// compileBuildArgs is the compile check's build. It leaves version stamping
// off: stamping runs git status, which rewrites git's index and moves .git's
// time, and the check only needs to know the code builds, so a pinned .git
// time holds until the tests run (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY).
var compileBuildArgs = []string{"build", "-buildvcs=false", "./..."}

// roundTestArgs is the check round's test invocation: the whole fast suite,
// with no -count, so the toolchain's test cache reuses every result whose
// inputs have not changed, under the hard time limit: go stops a test binary
// that runs past it, counted from the binary's start.
func roundTestArgs(limit time.Duration) []string {
	return []string{"test", "-json", "-short", "-timeout", limit.String(), "./..."}
}

// fullTestArgs is the full run's test invocation: every test, slow ones
// included, with -count=1, so no cached result is reused even where a cache
// was restored, under the hard time limit: go stops a test binary that runs
// past it and names the test.
func fullTestArgs(limit time.Duration) []string {
	return []string{"test", "-json", "-count=1", "-timeout", limit.String(), "./..."}
}

// goTest runs go with args (a go test -json invocation) and reports its
// results.
func goTest(ctx context.Context, w io.Writer, module string, args []string) (Results, error) {
	sayf(w, "== go %s\n", strings.Join(args, " "))
	res, err := runTests(ctx, w, module, testRun{args: args})
	if err == nil {
		ranCount(w, "", res)
	}
	return res, err
}

// runTests runs one go test -json invocation, its standard error written to
// stderr, and reads its results.
func runTests(ctx context.Context, stderr io.Writer, module string, r testRun) (Results, error) {
	var stdout bytes.Buffer
	runErr := runGroup(ctx, nil, &stdout, stderr, "go", r.args...)
	if ctx.Err() != nil {
		return Results{}, &stoppedError{label: "go test", interrupted: true}
	}
	res, err := parsePart(&stdout, module, r.label)
	if err != nil {
		return res, err
	}
	var exit *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exit) {
		return res, runErr
	}
	if runErr != nil && len(res.Failed) == 0 {
		res.Failed = append(res.Failed, runFailure(r.label))
	}
	return res, nil
}

// ranCount says how many packages a run tested.
func ranCount(w io.Writer, label string, res Results) {
	if label != "" {
		label = splitPackage + label + ": "
	}
	sayf(w, "%s%d packages tested, %d from the test cache\n", label, res.Packages, res.Cached)
}

// stoppedFailure is the failure name of a command's error: the stop's own text
// for a stopped command, otherwise the label failed.
func stoppedFailure(label string, err error) string {
	var stopped *stoppedError
	if errors.As(err, &stopped) {
		return "(" + stopped.Error() + ")"
	}
	return "(" + label + " failed)"
}

func modulePath(b limited) (string, error) {
	out, err := b.output("go", "list", "-m")
	return strings.TrimSpace(out), err
}

// round passes or fails on results alone (PER-MAINTAINER-001.C5): timeReport
// has no result, so no time can fail it.
func round(w io.Writer, b limited, t Targets) int {
	start := time.Now()
	module, err := modulePath(b)
	if err != nil {
		sayln(w, err)
		return finish(w, "Build checks", []string{stoppedFailure("go list -m", err)})
	}
	failed := compileChecks(w, b)
	if b.ctx.Err() != nil {
		return finish(w, "Build checks", failed)
	}
	res, err := goTest(b.ctx, w, module, roundTestArgs(t.Timeout))
	if err != nil {
		sayln(w, err)
		return finish(w, "Build checks", append(failed, stoppedFailure("go test", err)))
	}
	report(w, res)
	ranReport(w, res)
	failed = append(failed, res.Failed...)
	timeReport(w, res, time.Since(start), t)
	return finish(w, "Build checks", failed)
}

// timeReport reports the checks' time, the fast suite's time and its slowest
// tests against their targets, marking a time from the test cache as cached,
// and warns of each time over its target, naming each fast test over the
// per-test target as a candidate to mark slow. A time exactly at its target
// is not over it. It returns nothing and its lines never carry the failure
// marker, so what it reports never fails the round
// (DEC-BUILD-TIME-REPORTED-NOT-JUDGED, PER-MAINTAINER-001.C5).
func timeReport(w io.Writer, res Results, took time.Duration, t Targets) {
	var cached time.Duration
	var over []TestTime
	for _, tt := range res.Times {
		if tt.Cached {
			cached += tt.Took
		}
		if tt.Took > t.Test {
			over = append(over, tt)
		}
	}
	sayf(w, "time: build checks took %s (target %s)\n", took.Round(time.Millisecond), t.Build)
	sayf(w, "time: the fast suite took %s (target %s), %s of it from the test cache\n", res.Suite.Round(time.Millisecond), t.Suite, cached.Round(time.Millisecond))
	if s := res.Slowest(slowestNamed); len(s) > 0 {
		sayf(w, "time: slowest: %s\n", strings.Join(s, ", "))
	}
	if took > t.Build {
		sayf(w, "warning: the build checks took %s, over the build target of %s\n", took.Round(time.Millisecond), t.Build)
	}
	if res.Suite > t.Suite {
		sayf(w, "warning: the fast suite took %s, over the suite target of %s\n", res.Suite.Round(time.Millisecond), t.Suite)
	}
	slices.SortStableFunc(over, func(a, b TestTime) int { return strings.Compare(a.Name, b.Name) })
	for _, tt := range over {
		sayf(w, "warning: %s took %s%s, over the per-test target of %s: a candidate to mark slow\n", tt.Name, tt.Took, cachedMark(tt.Cached), t.Test)
	}
}

// slowestNamed is how many of the slowest tests every round and full run name.
const slowestNamed = 5

func full(w io.Writer, b limited, limit time.Duration, share string) int {
	module, err := modulePath(b)
	if err != nil {
		sayln(w, err)
		return finish(w, "Full run", []string{stoppedFailure("go list -m", err)})
	}
	var failed []string
	if share == shareProgram {
		failed = step(w, b, nil, "go", testBuildArgs...)
	} else {
		failed = compileChecks(w, b)
	}
	if b.ctx.Err() != nil {
		return finish(w, "Full run", failed)
	}
	res, broken := fullTests(w, b, module, limit, share)
	report(w, res)
	packageTimes(w, res, limit)
	return finish(w, "Full run", append(append(failed, broken...), res.Failed...))
}

// packageTimes prints each test package's elapsed time, and each part's, beside the full run's
// hard time limit, and the run's slowest tests. It only reports: its lines
// never carry the failure marker (DEC-BUILD-TIME-REPORTED-NOT-JUDGED).
func packageTimes(w io.Writer, res Results, limit time.Duration) {
	for _, p := range res.PackageTimes {
		sayf(w, "time: package %s took %s (hard limit %s)\n", p.Name, p.Took, limit)
	}
	if s := res.Slowest(slowestNamed); len(s) > 0 {
		sayf(w, "time: slowest: %s\n", strings.Join(s, ", "))
	}
}

// ranReport names each package that ran rather than took its results from
// the test cache, in one explanatory line, so which packages missed the cache
// can be read from the log (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY). It prints
// nothing when every package was cached, and its line carries neither the
// failure marker nor the final pass or fail wording.
func ranReport(w io.Writer, res Results) {
	if len(res.Ran) > 0 {
		sayf(w, "ran, not from the test cache: %s\n", strings.Join(res.Ran, ", "))
	}
}

// report prints each failure's output.
func report(w io.Writer, res Results) {
	for _, f := range res.Failed {
		sayf(w, "--- FAIL %s\n%s", f, res.Output[f])
	}
}

// finish names each failure on a marker line and in the CI run summary.
func finish(w io.Writer, title string, failed []string) int {
	for _, l := range FailureLines(platform(), failed) {
		sayln(w, l)
	}
	if p := os.Getenv("GITHUB_STEP_SUMMARY"); p != "" {
		f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			_, err = io.WriteString(f, Summary(title, platform(), failed))
			err = errors.Join(err, f.Close())
		}
		if err != nil {
			sayln(w, "cannot write the run summary:", err)
		}
	}
	if len(failed) > 0 {
		sayf(w, "%s: %d failing on %s\n", title, len(failed), platform())
		return 1
	}
	sayf(w, "%s: all passed on %s\n", title, platform())
	return 0
}
