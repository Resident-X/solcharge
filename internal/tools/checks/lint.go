package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// The gate's inputs are fixed here, not given by the task file, so a change
// cannot point the gate at a stand-in linter, a laxer configuration, a list
// the main branch does not hold, or a main ref that is the change itself
// (DEC-STATIC-ANALYSIS-GATE). Every path is relative to the module root, the
// directory the checks run in.
const (
	// lintBin is the pinned linter, where lint:install puts it.
	lintBin = ".tools/golangci-lint"
	// lintConfig is the linter's configuration, in a form the standard
	// library parses so it can be compared with the main branch's.
	lintConfig = ".golangci.json"
	// exceptionsFile is the exceptions list.
	exceptionsFile = "lint-exceptions.json"
	// mainRef is the main branch's ref, whose list and configuration these
	// may only tighten.
	mainRef = "origin/main"
)

// The SHA-256 of the pinned linter binary as its release archive holds it,
// for each platform the checks run on (DEC-SUPPORTED-PLATFORMS). The gate
// hashes the file at lintBin and runs it only on a match, so what it runs is
// the pinned release whatever the change put there; lint:install reads these
// through the lint-pin subcommand, so they are the one source of the pins
// (DEC-STATIC-ANALYSIS-GATE).
const (
	lintBinSHA256DarwinARM64 = "71b89744ef6dd92dad9026b70489d1ad660da79ef90dfb5aabe995d916bec8a9"
	lintBinSHA256LinuxAMD64  = "d9af4564c05beb2f5e130119aec45e5e89d28e5017d558d3ca382659f2427894"
)

// LintPin returns the pinned SHA-256 of the linter binary for goos/goarch,
// or an error for a platform with no pin.
func LintPin(goos, goarch string) (string, error) {
	switch goos + "/" + goarch {
	case "darwin/arm64":
		return lintBinSHA256DarwinARM64, nil
	case "linux/amd64":
		return lintBinSHA256LinuxAMD64, nil
	}
	return "", fmt.Errorf("no pinned %s binary for %s/%s", lintBin, goos, goarch)
}

// VerifyLinter hashes the file at bin, without running it, and returns an
// error naming bin, the pinned and the actual SHA-256 unless it is the pinned
// binary for goos/goarch.
func VerifyLinter(bin, goos, goarch string) error {
	pin, err := LintPin(goos, goarch)
	if err != nil {
		return fmt.Errorf("%s not run: %v", bin, err)
	}
	f, err := os.Open(bin)
	if err != nil {
		return fmt.Errorf("%s not run (task lint:install installs it): %v", bin, err)
	}
	defer func() { _ = f.Close() }() // read only
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("%s not run: cannot hash it: %v", bin, err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != pin {
		return fmt.Errorf("%s not run: its SHA-256 is %s, not the pinned %s for %s/%s (task lint:install puts the pinned release there)", bin, got, pin, goos, goarch)
	}
	return nil
}

// Finding is one linter finding, placed in the declaration that holds it.
type Finding struct {
	// File is the file's path relative to the module root.
	File string
	Line int
	// Declaration is the enclosing function, or the package-level
	// declaration, or fileDeclaration for a finding outside any declaration.
	Declaration string
	Linter      string
	Text        string
}

// fileDeclaration names a finding outside any declaration (an import, the
// package clause, or a file that does not parse).
const fileDeclaration = "(file)"

// lintReport is the part of the linter's JSON output the gate reads.
type lintReport struct {
	Issues []struct {
		FromLinter string
		Text       string
		Pos        struct {
			Filename string
			Line     int
		}
	}
}

// ParseLint reads the linter's JSON output: each finding's file, line,
// linter and message, its declaration not yet placed.
func ParseLint(r io.Reader) ([]Finding, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("reading the linter's JSON output: %w", err)
	}
	// The output's keys are Go field names, matched ignoring case; one
	// repeated would be merged by the decoder, so it is refused.
	if err := CheckKeys(b, false); err != nil {
		return nil, fmt.Errorf("reading the linter's JSON output: %w", err)
	}
	var rep lintReport
	if err := json.Unmarshal(b, &rep); err != nil {
		return nil, fmt.Errorf("reading the linter's JSON output: %w", err)
	}
	var out []Finding
	for _, is := range rep.Issues {
		if is.FromLinter == "" || is.Pos.Filename == "" {
			return nil, fmt.Errorf("the linter reported a finding with no linter or file: %+v", is)
		}
		file := path.Clean(filepath.ToSlash(is.Pos.Filename))
		// A finding is placed by reading its file under the module root;
		// one outside it would be judged against code the gate never read.
		if path.IsAbs(file) || filepath.IsAbs(is.Pos.Filename) || file == ".." || strings.HasPrefix(file, "../") {
			return nil, fmt.Errorf("the linter reported a finding outside the module: %s", is.Pos.Filename)
		}
		out = append(out, Finding{File: file, Line: is.Pos.Line, Linter: is.FromLinter, Text: is.Text})
	}
	return out, nil
}

// Place names each finding's declaration, reading each Go file once from
// root, the directory the linter's paths are relative to.
func Place(root string, findings []Finding) {
	files := map[string]*ast.File{}
	fsets := map[string]*token.FileSet{}
	for i, f := range findings {
		af, seen := files[f.File]
		if !seen {
			fset := token.NewFileSet()
			src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f.File)))
			if err == nil {
				af, _ = parser.ParseFile(fset, f.File, src, parser.ParseComments|parser.SkipObjectResolution)
			}
			files[f.File], fsets[f.File] = af, fset
		}
		findings[i].Declaration = DeclarationAt(fsets[f.File], af, f.Line)
	}
}

// DeclarationAt names the top-level declaration of file that holds line: a
// function as Name, a method as Type.Name or (*Type).Name, a type, variable
// or constant by its name; fileDeclaration outside any, or for a file that
// did not parse.
func DeclarationAt(fset *token.FileSet, file *ast.File, line int) string {
	if file == nil {
		return fileDeclaration
	}
	within := func(from, to token.Pos) bool {
		// Lines as written in the file, not as a line directive remaps them.
		return fset.PositionFor(from, false).Line <= line && line <= fset.PositionFor(to, false).Line
	}
	for _, d := range file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			from := d.Pos()
			if d.Doc != nil {
				from = d.Doc.Pos()
			}
			if within(from, d.End()) {
				return funcName(d)
			}
		case *ast.GenDecl:
			if !within(d.Pos(), d.End()) {
				continue
			}
			for _, s := range d.Specs {
				if !within(s.Pos(), s.End()) {
					continue
				}
				switch s := s.(type) {
				case *ast.TypeSpec:
					return s.Name.Name
				case *ast.ValueSpec:
					return s.Names[0].Name
				}
			}
			if d.Tok != token.IMPORT && len(d.Specs) > 0 {
				switch s := d.Specs[0].(type) {
				case *ast.TypeSpec:
					return s.Name.Name
				case *ast.ValueSpec:
					return s.Names[0].Name
				}
			}
			return fileDeclaration
		}
	}
	return fileDeclaration
}

// funcName names a function, or a method by its receiver's type.
func funcName(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return d.Name.Name
	}
	t := d.Recv.List[0].Type
	ptr := false
	if s, ok := t.(*ast.StarExpr); ok {
		t, ptr = s.X, true
	}
	switch x := t.(type) {
	case *ast.IndexExpr:
		t = x.X
	case *ast.IndexListExpr:
		t = x.X
	}
	name := "?"
	if id, ok := t.(*ast.Ident); ok {
		name = id.Name
	}
	if ptr {
		return "(*" + name + ")." + d.Name.Name
	}
	return name + "." + d.Name.Name
}

// Exception is one entry of the exceptions list: findings of one linter in
// one declaration of one file are excepted until the owning node's work
// removes them (PER-MAINTAINER-001.C6).
type Exception struct {
	File        string `json:"file"`
	Declaration string `json:"declaration"`
	Linter      string `json:"linter"`
	// Value is the measured value a size or complexity finding had when it
	// was excepted; a finding above it is not excepted. Zero for any other
	// linter.
	Value int `json:"value,omitempty"`
	// Owner is the graph node whose work removes the finding.
	Owner string `json:"owner"`
}

// key is what an exception and a finding are matched on.
type key struct{ file, declaration, linter string }

func (e Exception) key() key { return key{e.File, e.Declaration, e.Linter} }

// String names the entry as it is written in the list, so a maintainer can
// find and delete it.
func (e Exception) String() string {
	b, _ := json.Marshal(struct {
		File        string `json:"file"`
		Declaration string `json:"declaration"`
		Linter      string `json:"linter"`
	}{e.File, e.Declaration, e.Linter})
	return string(b)
}

// measuredBy reads the measured value from the message of each linter that
// holds a function to a size or complexity bound. An exception for one of
// these linters records that value.
var measuredBy = map[string]*regexp.Regexp{
	"gocyclo": regexp.MustCompile(`cyclomatic complexity (\d+) of`),
	"funlen":  regexp.MustCompile(`is too long \((\d+) >`),
}

// measured is the value a bound finding's message reports.
func measured(f Finding) (int, bool) {
	re := measuredBy[f.Linter]
	if re == nil {
		return 0, false
	}
	m := re.FindStringSubmatch(f.Text)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

// namedBy reads the function named in the message of each linter that
// judges one function, and says whether the linter names a method by its
// name alone (bare) or as (Type).Name or (*Type).Name.
var namedBy = map[string]struct {
	re   *regexp.Regexp
	bare bool
}{
	"gocyclo":  {regexp.MustCompile("of func `([^`]+)`"), false},
	"gocognit": {regexp.MustCompile("of func `([^`]+)`"), false},
	"funlen":   {regexp.MustCompile(`^Function '([^']+)'`), true},
	"cyclop":   {regexp.MustCompile(`for function (\S+) is`), true},
}

// Misplaced says why a function-scoped finding cannot be judged where it
// was placed: its message names no function, or names another function than
// the declaration at its file and line. The linter's position is then not
// the function it measured, and an exception recorded for the declaration
// there must not cover it (DEC-STATIC-ANALYSIS-GATE). Empty when it can.
func Misplaced(f Finding) string {
	n, ok := namedBy[f.Linter]
	if !ok {
		return ""
	}
	m := n.re.FindStringSubmatch(f.Text)
	if m == nil {
		return "its message names no function, so it cannot be matched to the declaration at its position"
	}
	want := f.Declaration
	if n.bare {
		if i := strings.LastIndex(want, "."); i >= 0 {
			want = want[i+1:]
		}
	} else if i := strings.LastIndex(want, "."); i >= 0 && !strings.HasPrefix(want, "(") {
		want = "(" + want[:i] + ")" + want[i:]
	}
	if m[1] != want {
		return fmt.Sprintf("it measures function %s but its position is in %s, so no exception for %s covers it", m[1], f.Declaration, f.Declaration)
	}
	return ""
}

// ownerID is the shape of a graph node ID.
var ownerID = regexp.MustCompile(`^[A-Z]+(-[A-Z0-9]+)+$`)

// ParseExceptions reads an exceptions list, refusing an entry that does not
// name its file, declaration, linter and owning node, a bound linter's entry
// without its measured value, another linter's entry with one, and two
// entries for one file, declaration and linter.
func ParseExceptions(b []byte) ([]Exception, error) {
	// A key repeated or spelled in another case would be read by the decoder
	// one way and by a reviewer of the diff another (DEC-STATIC-ANALYSIS-GATE).
	if err := CheckKeys(b, true); err != nil {
		return nil, fmt.Errorf("not a JSON list of exceptions: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var list []Exception
	if err := dec.Decode(&list); err != nil {
		return nil, fmt.Errorf("not a JSON list of exceptions: %w", err)
	}
	seen := map[key]bool{}
	for i, e := range list {
		at := fmt.Sprintf("entry %d %s", i+1, e)
		switch {
		case strings.TrimSpace(e.File) == "" || strings.TrimSpace(e.Declaration) == "" || strings.TrimSpace(e.Linter) == "":
			return nil, fmt.Errorf("%s: must name its file, declaration and linter", at)
		case !ownerID.MatchString(e.Owner):
			return nil, fmt.Errorf("%s: owner %q is not a graph node ID naming the work that removes it", at, e.Owner)
		case measuredBy[e.Linter] != nil && e.Value <= 0:
			return nil, fmt.Errorf("%s: a %s exception must record the measured value", at, e.Linter)
		case measuredBy[e.Linter] == nil && e.Value != 0:
			return nil, fmt.Errorf("%s: %s measures no value, so the entry records none", at, e.Linter)
		case seen[e.key()]:
			return nil, fmt.Errorf("%s: listed twice", at)
		}
		seen[e.key()] = true
	}
	return list, nil
}

// Judge returns a failure line for each finding no exception covers, each
// bound finding above its recorded value, and each stale exception; and, when
// the main branch has a list (onMain), each exception that main's list lacks
// or records lower. Every line names what to change; list is the list's path.
func Judge(findings []Finding, exceptions, mainList []Exception, onMain bool, list string) []string {
	byKey := map[key]Exception{}
	for _, e := range exceptions {
		byKey[e.key()] = e
	}
	used := map[key]bool{}
	var failed []string
	for _, f := range findings {
		at := fmt.Sprintf("lint %s:%d %s: %s: %s", f.File, f.Line, f.Declaration, f.Linter, f.Text)
		if why := Misplaced(f); why != "" {
			failed = append(failed, at+" ("+why+")")
			continue
		}
		e, ok := byKey[key{f.File, f.Declaration, f.Linter}]
		if !ok {
			failed = append(failed, at+" (fix it: no exception in "+list+" covers it, and the list only shrinks)")
			continue
		}
		used[e.key()] = true
		if e.Value == 0 {
			continue
		}
		v, ok := measured(f)
		if !ok {
			failed = append(failed, at+" (its measured value cannot be read, so "+e.String()+" cannot cover it)")
			continue
		}
		if v > e.Value {
			failed = append(failed, fmt.Sprintf("%s (measured %d, above the %d %s records for %s: bring it back to %d or below)", at, v, e.Value, list, e.Owner, e.Value))
		}
	}
	for _, e := range exceptions {
		if !used[e.key()] {
			failed = append(failed, fmt.Sprintf("lint stale exception: delete %s (owner %s) from %s: it matches no finding", e, e.Owner, list))
		}
	}
	if !onMain {
		return failed
	}
	main := map[key]Exception{}
	for _, e := range mainList {
		main[e.key()] = e
	}
	for _, e := range exceptions {
		m, ok := main[e.key()]
		switch {
		case !ok:
			failed = append(failed, fmt.Sprintf("lint exception added: %s (owner %s) is not in the main branch's %s: remove it and fix the finding, the list only shrinks", e, e.Owner, list))
		case e.Value > m.Value:
			failed = append(failed, fmt.Sprintf("lint exception raised: %s records %d where the main branch's %s records %d: restore %d and bring the finding back within it", e, e.Value, list, m.Value, m.Value))
		}
	}
	return failed
}

// lint runs the linter over the whole module and judges its findings against
// the exceptions list, and the list and the linter's configuration against
// the main branch's copies, returning one failure per problem.
func lint(w io.Writer) []string {
	if _, err := os.Stat("go.mod"); err != nil {
		return []string{"(lint: the checks run from the module root, which holds go.mod: " + err.Error() + ")"}
	}
	git := func(args ...string) (string, error) { return output("git", args...) }
	exceptions, mainList, onMain, err := readExceptions(w, git)
	if err != nil {
		return []string{"(lint: " + err.Error() + ")"}
	}
	failed, err := judgeConfig(w, git)
	if err != nil {
		return []string{"(lint: " + err.Error() + ")"}
	}
	scanned, err := ScanModule(".")
	if err != nil {
		return []string{"(lint: scanning the module for suppressions: " + err.Error() + ")"}
	}
	failed = append(failed, scanned...)
	// The linter runs only when the tools directory is known to hold no
	// tracked file: otherwise the binary at lintBin may be the change's own,
	// and its report whatever the change wrote.
	var findings []Finding
	tracked, err := TrackedTools(git)
	failed = append(failed, tracked...)
	if err != nil {
		failed = append(failed, "(lint: "+err.Error()+")")
	} else if len(tracked) > 0 {
		failed = append(failed, "(lint: "+lintBin+" not run: the tools directory holds tracked files)")
	} else if findings, err = runLinter(w, lintBin); err != nil {
		// The configuration's and the scan's failures still stand: they may
		// be why the linter could not run.
		failed = append(failed, "(lint: "+err.Error()+")")
	} else {
		Place(".", findings)
		sort.SliceStable(findings, func(i, j int) bool {
			if findings[i].File != findings[j].File {
				return findings[i].File < findings[j].File
			}
			return findings[i].Line < findings[j].Line
		})
		failed = append(failed, Judge(findings, exceptions, mainList, onMain, exceptionsFile)...)
	}
	for _, f := range failed {
		sayln(w, f)
	}
	sayf(w, "lint: %d findings, %d listed exceptions, %d failing\n", len(findings), len(exceptions), len(failed))
	return failed
}

// readExceptions reads the exceptions list and, when the main branch holds
// one (onMain), main's copy.
func readExceptions(w io.Writer, git gitRunner) (list, mainList []Exception, onMain bool, err error) {
	current, err := os.ReadFile(exceptionsFile)
	if err != nil {
		return nil, nil, false, fmt.Errorf("cannot read the exceptions list: %w", err)
	}
	if list, err = ParseExceptions(current); err != nil {
		return nil, nil, false, fmt.Errorf("%s: %w", exceptionsFile, err)
	}
	b, onMain, err := mainFile(w, git, exceptionsFile)
	if err != nil || !onMain {
		return list, nil, false, err
	}
	if mainList, err = ParseExceptions(b); err != nil {
		return nil, nil, false, fmt.Errorf("the main branch's %s: %w", exceptionsFile, err)
	}
	return list, mainList, true, nil
}

// judgeConfig reads the linter's configuration and, when the main branch
// holds one, main's copy, and returns a failure line for each way the
// configuration is looser than it may be.
func judgeConfig(w io.Writer, git gitRunner) ([]string, error) {
	b, err := os.ReadFile(lintConfig)
	if err != nil {
		return nil, fmt.Errorf("cannot read the linter's configuration: %w", err)
	}
	cfg, err := ParseConfig(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", lintConfig, err)
	}
	mb, onMain, err := mainFile(w, git, lintConfig)
	if err != nil {
		return nil, err
	}
	var main *LintConfig
	if onMain {
		if main, err = ParseConfig(mb); err != nil {
			return nil, fmt.Errorf("the main branch's %s: %w", lintConfig, err)
		}
	}
	return JudgeConfig(cfg, main), nil
}

// runLinter runs the linter at bin over every package and reads its
// findings, once bin is known to be the pinned release: a file that is not is
// never run, so a stand-in cannot write the report the gate trusts.
func runLinter(w io.Writer, bin string) ([]Finding, error) {
	if err := VerifyLinter(bin, runtime.GOOS, runtime.GOARCH); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "checks-lint")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	report := filepath.Join(dir, "lint.json")
	args := []string{"run", "--config", lintConfig, "--issues-exit-code", "0", "--show-stats=false", "--output.json.path", report, "./..."}
	sayf(w, "== %s %s\n", bin, strings.Join(args, " "))
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = w, w
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s run failed: %v", bin, err)
	}
	f, err := os.Open(report)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read only
	return ParseLint(f)
}

// toolsDir is the repo-local tools directory lint:install fills, which git
// ignores.
var toolsDir = path.Dir(lintBin)

// TrackedTools returns a failure line for each file git tracks under the
// tools directory, which holds only what lint:install puts there at its
// pinned release, never a file the change supplies. The gate runs lintBin
// only when it has the pinned SHA-256 (VerifyLinter); this names a committed
// stand-in to the maintainer as the cause. A git error fails closed
// (PER-MAINTAINER-001.C6, DEC-STATIC-ANALYSIS-GATE).
func TrackedTools(git gitRunner) ([]string, error) {
	out, err := git("ls-files", "-z", "--", toolsDir)
	if err != nil {
		return nil, fmt.Errorf("cannot list the tracked files under %s: %v", toolsDir, err)
	}
	var failed []string
	for _, f := range strings.Split(strings.TrimRight(out, "\x00"), "\x00") {
		if f != "" {
			failed = append(failed, fmt.Sprintf("lint %s:1 %s: tracked: %s", f, fileDeclaration, trackedTool))
		}
	}
	return failed, nil
}

// trackedTool is the tracked rule's message for a file git tracks under the
// tools directory.
const trackedTool = "a tracked file in the tools directory could stand in for the pinned linter, whose report the gate trusts (remove it from git: git rm --cached; lint:install puts the linter there)"

// gitRunner runs git with args and returns its standard output, or an error
// carrying its standard error.
type gitRunner func(args ...string) (string, error)

// mainFile reads the file name (a path from the module root) on the main
// branch's ref, fetching the ref from its remote when it is not present.
// onMain is false only when no file anywhere on the ref has name's base name,
// which is the baseline landing. When the ref holds one, it must be at the
// same path, so a moved module cannot skip the comparison; every git error
// fails closed (PER-MAINTAINER-001.C6).
func mainFile(w io.Writer, git gitRunner, name string) (b []byte, onMain bool, err error) {
	unreadable := "cannot read " + mainRef + " to compare " + name + " with the main branch's"
	commit := mainRef + "^{commit}"
	if _, err := git("rev-parse", "--verify", "--quiet", commit); err != nil {
		remote, branch, _ := strings.Cut(mainRef, "/")
		sayf(w, "== git fetch %s %s\n", remote, branch)
		if _, err := git("fetch", "--quiet", "--no-tags", "--depth=1", remote, "+refs/heads/"+branch+":refs/remotes/"+mainRef); err != nil {
			return nil, false, fmt.Errorf("%s: %v", unreadable, err)
		}
		if _, err := git("rev-parse", "--verify", "--quiet", commit); err != nil {
			return nil, false, fmt.Errorf("%s: %v", unreadable, err)
		}
	}
	prefix, err := git("rev-parse", "--show-prefix")
	if err != nil {
		return nil, false, fmt.Errorf("%s: %v", unreadable, err)
	}
	configured := path.Clean(strings.TrimSpace(prefix) + name)
	names, err := git("ls-tree", "-r", "-z", "--full-tree", "--name-only", commit)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %v", unreadable, err)
	}
	onMain, err = MainFileAt(strings.Split(strings.TrimRight(names, "\x00"), "\x00"), configured)
	if err != nil {
		return nil, false, err
	}
	if !onMain {
		sayf(w, "%s holds no %s: this one lands as the baseline\n", mainRef, path.Base(name))
		return nil, false, nil
	}
	out, err := git("show", mainRef+":"+configured)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %v", unreadable, err)
	}
	return []byte(out), true, nil
}

// MainFileAt decides, from every file path on the main branch's ref (names)
// and a gate input's path from the repository root, whether the input is
// compared with main's: false when no file on main has its base name (the
// baseline landing), true when main holds the same path, and an error naming
// both when main's copy is elsewhere.
func MainFileAt(names []string, configured string) (bool, error) {
	var elsewhere []string
	for _, n := range names {
		if path.Base(n) == path.Base(configured) {
			if n == configured {
				return true, nil
			}
			elsewhere = append(elsewhere, n)
		}
	}
	if len(elsewhere) == 0 {
		return false, nil
	}
	return false, fmt.Errorf("the checks read %s but %s holds it at %s: keep it where the main branch has it, so it is compared with main's", configured, mainRef, strings.Join(elsewhere, ", "))
}

// skippedDir is the one directory the module scan does not enter: git's own
// store. Every other directory is scanned, the repo-local tools directory and
// any vendor directory included, since a Go file there builds but is never
// linted.
const skippedDir = ".git"

// nolintDirective is a comment the linter reads as a suppression directive,
// once the comment markers and leading space are trimmed; generatedHeader is
// the header that marks a file as generated code, which linters skip;
// lineDirective is a comment the compiler reads as a line directive (its body
// directly after the comment marker), which moves where the linter places
// the code after it, so a finding could land in an excepted declaration.
var (
	nolintDirective = regexp.MustCompile(`^nolint(\b|$)`)
	generatedHeader = regexp.MustCompile(`^// Code generated .* DO NOT EDIT\.$`)
	lineDirective   = regexp.MustCompile(`^line(\s|$)`)
)

// ScanModule returns a failure line for each file under root that would hide
// code from the gate: in a Go file, a nolint directive, a generated-code
// header (this module holds no generated code) or a line directive, which
// moves the linter's findings to another file and line; a Go file in a
// directory the ./... pattern skips (testdata, vendor, or a name starting
// with _ or ., the repo-local tools directory included), which a linted
// package can import and build but the linter never reads;
// and a go.mod below root, which makes a second module that the module's
// checks neither lint nor test. None can be excepted: an exception is an owned entry in the list,
// never a comment in the code (PER-MAINTAINER-001.C6, DEC-STATIC-ANALYSIS-GATE).
func ScanModule(root string) ([]string, error) {
	var failed []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && d.Name() == skippedDir {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case d.Name() == "go.mod" && rel != "go.mod":
			failed = append(failed, fmt.Sprintf("lint %s:1 %s: module: %s", rel, fileDeclaration, suppressionRules["module"]))
		case strings.HasSuffix(d.Name(), ".go"):
			if why := unlintedDir(rel); why != "" {
				failed = append(failed, fmt.Sprintf("lint %s:1 %s: unlinted: %s", rel, fileDeclaration, why))
			}
			src, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			failed = append(failed, SuppressionsIn(rel, src)...)
		}
		return nil
	})
	return failed, err
}

// unlintedDir returns why the slash-separated path rel lies in a directory
// the go tool's ./... pattern skips, or "" when it does not: one named vendor
// (the project takes no vendored code), one named testdata, or one whose name
// starts with _ or . (the repo-local tools directory among them).
func unlintedDir(rel string) string {
	dirs := strings.Split(rel, "/")
	for _, d := range dirs[:len(dirs)-1] {
		if d == "vendor" {
			return vendoredCode
		}
	}
	for _, d := range dirs[:len(dirs)-1] {
		if d == "testdata" || strings.HasPrefix(d, "_") || strings.HasPrefix(d, ".") {
			return suppressionRules["unlinted"]
		}
	}
	return ""
}

// vendoredCode is the unlinted rule's message for a Go file in a vendor
// directory.
const vendoredCode = "a Go file in a vendor directory is never linted, and the project takes no vendored code (remove it: depend on the module through go.mod, or move the code to a linted directory)"

// suppressionRules name each kind of suppression and what to do about it.
var suppressionRules = map[string]string{
	"nolint":    "a nolint directive hides findings from the gate (remove it: fix the finding, or record an owned exception in " + exceptionsFile + ")",
	"generated": "a generated-code header hides the file from the gate (remove it: this module holds no generated code)",
	"line":      "a line directive moves where the linter places findings, so the gate could judge them in another declaration (remove it)",
	"unlinted":  "a Go file in a directory ./... skips (testdata, or a name starting with _ or .) can be imported and built but is never linted (move it to a linted directory)",
	"module":    "a second module is outside the module's checks, which neither lint nor test it (remove it: the repository is one module)",
}

// SuppressionsIn returns the failure lines for one Go file named name, each
// naming its file, line, declaration and rule. A file that does not parse is
// scanned line by line, so a suppression in it still fails.
func SuppressionsIn(name string, src []byte) []string {
	var failed []string
	report := func(line int, decl, rule string) {
		failed = append(failed, fmt.Sprintf("lint %s:%d %s: %s: %s", name, line, decl, rule, suppressionRules[rule]))
	}
	judge := func(line int, decl, comment string) {
		body, block := strings.CutPrefix(comment, "/*")
		if block {
			body = strings.TrimSuffix(body, "*/")
		} else {
			body = strings.TrimPrefix(body, "//")
		}
		for i, l := range strings.Split(body, "\n") {
			if nolintDirective.MatchString(strings.TrimLeft(l, " \t*")) {
				report(line+i, decl, "nolint")
			}
		}
		if !block && generatedHeader.MatchString(comment) {
			report(line, decl, "generated")
		}
		if lineDirective.MatchString(body) {
			report(line, decl, "line")
		}
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		for n, l := range strings.Split(string(src), "\n") {
			l = strings.TrimRight(l, "\r")
			if i := strings.Index(l, "//"); i >= 0 {
				judge(n+1, fileDeclaration, l[i:])
			}
			if i := strings.Index(l, "/*"); i >= 0 {
				judge(n+1, fileDeclaration, l[i:])
			}
		}
		return failed
	}
	for _, g := range file.Comments {
		for _, c := range g.List {
			line := fset.PositionFor(c.Pos(), false).Line
			judge(line, DeclarationAt(fset, file, line), c.Text)
		}
	}
	return failed
}
