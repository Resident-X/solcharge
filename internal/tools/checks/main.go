// Command checks runs the repository's build checks, the full run and the
// daily verdict. The task file's check tasks call it with its tuning values,
// which it takes as required flags with no defaults of its own; CI runs the
// same tasks.
//
//	checks round -build-budget <duration> -suite-budget <duration> -test-budget <duration>
//	checks full
//	checks daily -workflow <workflow file>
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
// directive or generated-code header, and on a second module), a static linux/amd64 build with cgo disabled, and
// the whole fast suite (go test -short ./...) through the toolchain's test
// cache, which re-runs only the tests whose code, imports, or files,
// directory listings and environment variables read have changed, and reuses
// every other result. A fast test the round ran over the per-test budget is run
// again alone and fails only if it is over the budget again (a result from the
// cache is reported, not judged); a fast suite whose
// top-level tests' reported times add up to more than the suite budget, or
// checks over the wall-clock build budget fail it. The cache replays each
// test's original time, so the suite is measured the same warm or cold.
//
// full runs the same compile checks and static-analysis gate, and every test, slow ones included, with
// the cache's results never reused (-count=1), so anything the cache would
// hide is caught there.
//
// Both name each failing test with its platform on a marker line in the log
// and in the CI run summary (GITHUB_STEP_SUMMARY), where daily reads them.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// Budgets are the check round's tuning values.
type Budgets struct {
	// Build is the most the whole round may take by the wall clock.
	Build time.Duration
	// Suite is the most the fast suite's top-level tests may take together,
	// by the times they report.
	Suite time.Duration
	// Test is the most one fast test may take.
	Test time.Duration
}

// run dispatches one check; a missing or invalid tuning flag refuses to run
// with exit code 2 before any check starts.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		sayln(stderr, "usage: checks round|full|daily|lint-pin|publicclean [flags]")
		return 2
	}
	switch args[0] {
	case "round":
		b, err := roundFlags(args[1:], stderr)
		if err != nil {
			sayln(stderr, "checks round:", err)
			return 2
		}
		return round(stdout, b)
	case "full":
		if err := fullFlags(args[1:], stderr); err != nil {
			sayln(stderr, "checks full:", err)
			return 2
		}
		return full(stdout)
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
	case "publicclean":
		return publicClean(args[1:], stdout, stderr, os.Getenv)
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

// roundFlags reads the round's budgets, each required and above zero.
func roundFlags(args []string, stderr io.Writer) (Budgets, error) {
	fs := flag.NewFlagSet("round", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var b Budgets
	fs.DurationVar(&b.Build, "build-budget", 0, "the most the checks may take by the wall clock (required)")
	fs.DurationVar(&b.Suite, "suite-budget", 0, "the most the fast suite's top-level tests may take together (required)")
	fs.DurationVar(&b.Test, "test-budget", 0, "the most one fast test may take (required)")
	if err := fs.Parse(args); err != nil {
		return b, err
	}
	if err := noArgs(fs); err != nil {
		return b, err
	}
	if err := required(fs, "build-budget", "suite-budget", "test-budget"); err != nil {
		return b, err
	}
	for name, d := range map[string]time.Duration{"build-budget": b.Build, "suite-budget": b.Suite, "test-budget": b.Test} {
		if d <= 0 {
			return b, fmt.Errorf("-%s must be above zero, got %s", name, d)
		}
	}
	return b, nil
}

// fullFlags refuses any flag or argument: the full run takes none.
func fullFlags(args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("full", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	return noArgs(fs)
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

func gh(args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("gh", args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("gh %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String(), nil
}

// output runs a command and returns its standard output.
func output(name string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// step runs one compile check, streaming its output, and returns a failure
// name when it fails.
func step(w io.Writer, env []string, name string, args ...string) []string {
	label := strings.Join(append(append([]string{}, env...), append([]string{name}, args...)...), " ")
	sayf(w, "== %s\n", label)
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = w, w
	cmd.Env = append(os.Environ(), env...)
	if err := cmd.Run(); err != nil {
		return []string{"(" + label + " failed)"}
	}
	return nil
}

// compileChecks vets every package, which compiles every test including slow
// ones, runs the static-analysis gate, and builds the release target
// statically.
func compileChecks(w io.Writer) []string {
	failed := step(w, nil, "go", "vet", "./...")
	failed = append(failed, lint(w)...)
	return append(failed, step(w, []string{"CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64"}, "go", "build", "./...")...)
}

// roundTestArgs is the check round's test invocation: the whole fast suite,
// with no -count, so the toolchain's test cache reuses every result whose
// inputs have not changed.
var roundTestArgs = []string{"test", "-json", "-short", "./..."}

// fullTestArgs is the full run's test invocation: every test, slow ones
// included, with -count=1, so no cached result is reused even where a cache
// was restored.
var fullTestArgs = []string{"test", "-json", "-count=1", "./..."}

// goTest runs go with args (a go test -json invocation) and reports its
// results, holding each top-level test to the per-test budget (zero: none).
func goTest(w io.Writer, module string, budget time.Duration, args []string) (Results, error) {
	sayf(w, "== go %s\n", strings.Join(args, " "))
	cmd := exec.Command("go", args...)
	var stdout bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, w
	runErr := cmd.Run()
	res, err := ParseResults(&stdout, module, budget)
	if err != nil {
		return res, err
	}
	var exit *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exit) {
		return res, runErr
	}
	if runErr != nil && len(res.Failed) == 0 {
		res.Failed = append(res.Failed, "(go test failed)")
	}
	sayf(w, "%d packages tested, %d from the test cache\n", res.Packages, res.Cached)
	return res, nil
}

func modulePath() (string, error) {
	out, err := output("go", "list", "-m")
	return strings.TrimSpace(out), err
}

func round(w io.Writer, b Budgets) int {
	start := time.Now()
	module, err := modulePath()
	if err != nil {
		sayln(w, err)
		return 1
	}
	failed := compileChecks(w)
	res, err := goTest(w, module, b.Test, roundTestArgs)
	if err != nil {
		sayln(w, err)
		return 1
	}
	report(w, res)
	failed = append(failed, res.Failed...)
	failed = append(failed, budgetFailures(w, res, func(c Candidate) (time.Duration, error) {
		return soloRun(w, module, c)
	}, func() time.Duration { return time.Since(start) }, b)...)
	return finish(w, "Build checks", failed)
}

// soloRun runs one test again, alone with nothing else running, and returns
// its own time. -count=1 keeps the result out of the cache in both
// directions; an error means the run failed or could not be built or started.
func soloRun(w io.Writer, module string, c Candidate) (time.Duration, error) {
	args := slices.Clone(roundTestArgs)
	args[len(args)-1] = c.Import
	args = append(args, "-count=1", "-run", "^"+regexp.QuoteMeta(c.Test)+"$")
	sayf(w, "== go %s\n", strings.Join(args, " "))
	cmd := exec.Command("go", args...)
	var stdout bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, w
	runErr := cmd.Run()
	res, err := ParseResults(&stdout, module, 0)
	if err != nil {
		return 0, err
	}
	if runErr != nil || len(res.Failed) > 0 {
		return 0, fmt.Errorf("the run failed")
	}
	for _, t := range res.Times {
		if t.Name == c.Pkg+"."+c.Test {
			return t.Took, nil
		}
	}
	return 0, fmt.Errorf("the run reported no result for it")
}

// budgetFailures reports, as failures, each fast test that is over the
// per-test budget in a run of its own, a fast suite over the suite budget
// (naming its total and its slowest tests) and checks that took longer than
// the build budget. A test over the budget in the round is run again alone
// through solo before it fails (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY,
// PER-MAINTAINER-001.C5); a test whose result came from the cache is
// reported, not judged. A test under the budget alone counts at its solo
// time in the suite total.
func budgetFailures(w io.Writer, res Results, solo func(Candidate) (time.Duration, error), elapsed func() time.Duration, b Budgets) []string {
	var failed []string
	for _, o := range res.CachedOver {
		sayln(w, "not judged:", o)
	}
	res.Times = slices.Clone(res.Times)
	for _, c := range res.Candidates {
		name := c.Pkg + "." + c.Test
		d, err := solo(c)
		switch {
		case err != nil:
			msg := fmt.Sprintf("%s %s failed alone (%v), so it cannot be shown under the per-test budget of %s", c.Pkg, c.Test, err, b.Test)
			sayln(w, "over budget:", msg)
			failed = append(failed, "("+msg+")")
			continue
		case d > b.Test:
			msg := fmt.Sprintf("%s %s took %s alone (%s in the suite), over the per-test budget of %s (mark it slow if it cannot fit)", c.Pkg, c.Test, d, c.Took, b.Test)
			sayln(w, "over budget:", msg)
			failed = append(failed, "("+msg+")")
		default:
			sayf(w, "under budget alone: %s %s took %s alone (%s in the suite), within the per-test budget of %s\n", c.Pkg, c.Test, d, c.Took, b.Test)
		}
		res.Suite += d - c.Took
		for i := range res.Times {
			if res.Times[i].Name == name {
				res.Times[i].Took = d
			}
		}
	}
	took := elapsed()
	if res.Suite > b.Suite {
		msg := fmt.Sprintf("the fast suite took %s, over the suite budget of %s; slowest: %s", res.Suite.Round(time.Millisecond), b.Suite, strings.Join(res.Slowest(slowestNamed), ", "))
		sayln(w, msg)
		failed = append(failed, "("+msg+")")
	} else {
		sayf(w, "the fast suite took %s (budget %s)\n", res.Suite.Round(time.Millisecond), b.Suite)
	}
	if took > b.Build {
		msg := fmt.Sprintf("the build checks took %s, over the build budget of %s", took.Round(time.Millisecond), b.Build)
		sayln(w, msg)
		failed = append(failed, "("+msg+")")
	} else {
		sayf(w, "build checks took %s (budget %s)\n", took.Round(time.Millisecond), b.Build)
	}
	return failed
}

// slowestNamed is how many of the slowest tests a suite over its budget names.
const slowestNamed = 5

func full(w io.Writer) int {
	module, err := modulePath()
	if err != nil {
		sayln(w, err)
		return 1
	}
	failed := compileChecks(w)
	res, err := goTest(w, module, 0, fullTestArgs)
	if err != nil {
		sayln(w, err)
		return 1
	}
	report(w, res)
	return finish(w, "Full run", append(failed, res.Failed...))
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
