// Command checks runs the repository's build checks, the full run and the
// daily verdict. The task file's check tasks call it; CI runs the same tasks.
//
//	checks round -base origin/main -build-budget 60s -test-budget 1s
//	checks full
//	checks daily -workflow daily.yml
//
// round is a build's checks: go vet over every package (which compiles every
// test, slow ones included), a static linux/amd64 build with cgo disabled, and
// the fast tests (go test -short) of the packages the change affects, worked
// out from `go list` against the merge-base with the base branch, counting a
// change to a file a package reads by path, as the hand-declared table of
// path readers (Readers) records, as a change to that package. A read by path
// the table does not declare is not caught here but by the scheduled full run.
// A fast test over the per-test budget, or checks over the build budget, fail
// it.
//
// full runs the same compile checks and every test, slow ones included.
//
// Both name each failing test with its platform on a marker line in the log
// and in the CI run summary (GITHUB_STEP_SUMMARY), where daily reads them.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: checks round|full|daily [flags]")
		os.Exit(2)
	}
	var code int
	switch os.Args[1] {
	case "round":
		fs := flag.NewFlagSet("round", flag.ExitOnError)
		base := fs.String("base", "origin/main", "the branch a change is measured against")
		buildBudget := fs.Duration("build-budget", 60*time.Second, "the most the checks may take")
		testBudget := fs.Duration("test-budget", time.Second, "the most one fast test may take")
		fs.Parse(os.Args[2:])
		code = round(os.Stdout, *base, *buildBudget, *testBudget)
	case "full":
		code = full(os.Stdout)
	case "daily":
		fs := flag.NewFlagSet("daily", flag.ExitOnError)
		workflow := fs.String("workflow", "daily.yml", "the scheduled workflow's file name")
		fs.Parse(os.Args[2:])
		for _, l := range Daily(gh, *workflow) {
			fmt.Println(l)
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown check %q\n", os.Args[1])
		code = 2
	}
	os.Exit(code)
}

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
	fmt.Fprintf(w, "== %s\n", label)
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = w, w
	cmd.Env = append(os.Environ(), env...)
	if err := cmd.Run(); err != nil {
		return []string{"(" + label + " failed)"}
	}
	return nil
}

// compileChecks vets every package, which compiles every test including slow
// ones, and builds the release target statically.
func compileChecks(w io.Writer) []string {
	failed := step(w, nil, "go", "vet", "./...")
	return append(failed, step(w, []string{"CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64"}, "go", "build", "./...")...)
}

// goTest runs go test -json over pkgs and reports its results.
func goTest(w io.Writer, module string, budget time.Duration, args ...string) (Results, error) {
	full := append([]string{"test", "-json", "-count=1"}, args...)
	fmt.Fprintf(w, "== go %s\n", strings.Join(full, " "))
	cmd := exec.Command("go", full...)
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
	fmt.Fprintf(w, "%d packages tested\n", res.Packages)
	return res, nil
}

func modulePath() (string, error) {
	out, err := output("go", "list", "-m")
	return strings.TrimSpace(out), err
}

// moduleRoot is the main module's directory.
func moduleRoot() (string, error) {
	root, err := output("go", "list", "-m", "-f", "{{.Dir}}")
	return strings.TrimSpace(root), err
}

// listPackages returns every package of the module, with directories
// relative to the module root.
func listPackages(module string) ([]Package, error) {
	root, err := moduleRoot()
	if err != nil {
		return nil, err
	}
	out, err := output("go", "list", "-json", "./...")
	if err != nil {
		return nil, err
	}
	var pkgs []Package
	dec := json.NewDecoder(strings.NewReader(out))
	for dec.More() {
		var p Package
		if err := dec.Decode(&p); err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(root, p.Dir)
		if err != nil {
			return nil, err
		}
		p.Dir = filepath.ToSlash(rel)
		pkgs = append(pkgs, p)
	}
	return pkgs, nil
}

// changedFiles lists the files changed since the merge-base with base,
// committed or not, including new untracked files, every path relative to the
// repository root. A rename lists both its source and its destination
// (--no-renames), so the package that lost the file is changed too.
func changedFiles(base string) ([]string, error) {
	mb, err := output("git", "merge-base", "HEAD", base)
	if err != nil {
		return nil, err
	}
	// SOL-CORE-FOUNDATION.C1: every path list read from git goes through
	// gitPaths, so no path is quoted or cut at a space.
	diff, err := gitPaths("diff", "--name-only", "--no-renames", strings.TrimSpace(mb))
	if err != nil {
		return nil, err
	}
	untracked, err := gitPaths("ls-files", "--others", "--exclude-standard", "--full-name")
	if err != nil {
		return nil, err
	}
	return append(diff, untracked...), nil
}

// gitPaths runs the git subcommand sub with args and returns the paths it
// lists. Every path list read from git goes through here: core.quotePath=false
// stops git quoting paths with non-ASCII bytes, and -z makes it print each
// path verbatim (quotes, spaces and control characters included), ended by a
// NUL rather than a newline.
func gitPaths(sub string, args ...string) ([]string, error) {
	out, err := output("git", append([]string{"-c", "core.quotePath=false", sub, "-z"}, args...)...)
	if err != nil {
		return nil, err
	}
	return splitNUL(out), nil
}

// splitNUL splits git's -z output into its paths: each ends with a NUL, and
// an empty field (no output, or the end after the last NUL) is no path.
func splitNUL(out string) []string {
	var paths []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths
}

func round(w io.Writer, base string, buildBudget, testBudget time.Duration) int {
	start := time.Now()
	module, err := modulePath()
	if err != nil {
		fmt.Fprintln(w, err)
		return 1
	}
	pkgs, err := listPackages(module)
	if err != nil {
		fmt.Fprintln(w, err)
		return 1
	}
	var failed []string
	var selected []string
	changed, err := changedFiles(base)
	if err != nil {
		fmt.Fprintf(w, "cannot work out the change against %s, so every package is affected: %v\n", base, err)
		selected = importPaths(pkgs)
	} else {
		var all bool
		selected, all = Affected(pkgs, Readers, changed)
		if all {
			fmt.Fprintln(w, "the change touches the module, task or CI files, so every package is affected")
		}
	}
	fmt.Fprintf(w, "affected packages (%d of %d): %s\n", len(selected), len(pkgs), strings.Join(selected, " "))

	failed = append(failed, compileChecks(w)...)
	var over []string
	if len(selected) > 0 {
		res, err := goTest(w, module, testBudget, append([]string{"-short"}, selected...)...)
		if err != nil {
			fmt.Fprintln(w, err)
			return 1
		}
		report(w, res)
		failed, over = append(failed, res.Failed...), res.OverBudget
	}
	for _, o := range over {
		fmt.Fprintln(w, "over budget:", o)
		failed = append(failed, "("+o+")")
	}
	if took := time.Since(start); took > buildBudget {
		msg := fmt.Sprintf("the build checks took %s, over the build budget of %s", took.Round(time.Millisecond), buildBudget)
		fmt.Fprintln(w, msg)
		failed = append(failed, "("+msg+")")
	} else {
		fmt.Fprintf(w, "build checks took %s (budget %s)\n", took.Round(time.Millisecond), buildBudget)
	}
	return finish(w, "Build checks", failed)
}

func full(w io.Writer) int {
	module, err := modulePath()
	if err != nil {
		fmt.Fprintln(w, err)
		return 1
	}
	failed := compileChecks(w)
	res, err := goTest(w, module, 0, "./...")
	if err != nil {
		fmt.Fprintln(w, err)
		return 1
	}
	report(w, res)
	return finish(w, "Full run", append(failed, res.Failed...))
}

// report prints each failure's output.
func report(w io.Writer, res Results) {
	for _, f := range res.Failed {
		fmt.Fprintf(w, "--- FAIL %s\n%s", f, res.Output[f])
	}
}

// finish names each failure on a marker line and in the CI run summary.
func finish(w io.Writer, title string, failed []string) int {
	for _, l := range FailureLines(platform(), failed) {
		fmt.Fprintln(w, l)
	}
	if p := os.Getenv("GITHUB_STEP_SUMMARY"); p != "" {
		f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			_, err = io.WriteString(f, Summary(title, platform(), failed))
			err = errors.Join(err, f.Close())
		}
		if err != nil {
			fmt.Fprintln(w, "cannot write the run summary:", err)
		}
	}
	if len(failed) > 0 {
		fmt.Fprintf(w, "%s: %d failing on %s\n", title, len(failed), platform())
		return 1
	}
	fmt.Fprintf(w, "%s: all passed on %s\n", title, platform())
	return 0
}
