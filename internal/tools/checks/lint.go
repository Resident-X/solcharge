package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Lint is where the static-analysis gate finds the linter, its configuration,
// the exceptions list and the main branch's copy of that list
// (DEC-STATIC-ANALYSIS-GATE). The task file defines each value.
type Lint struct {
	// Bin is the pinned linter binary.
	Bin string
	// Config is the linter's configuration file; the paths it reports are
	// relative to that file's directory.
	Config string
	// Exceptions is the exceptions list, relative to the module root.
	Exceptions string
	// MainRef is the git ref of the main branch whose list this one may only
	// shrink from.
	MainRef string
}

// lintFlags registers the gate's flags on fs.
func lintFlags(fs *flag.FlagSet) *Lint {
	l := &Lint{}
	fs.StringVar(&l.Bin, "lint", "", "the pinned golangci-lint binary (required)")
	fs.StringVar(&l.Config, "lint-config", "", "the linter's configuration file (required)")
	fs.StringVar(&l.Exceptions, "lint-exceptions", "", "the exceptions list (required)")
	fs.StringVar(&l.MainRef, "lint-main-ref", "", "the main branch's git ref, whose exceptions list this one may only shrink from (required)")
	return l
}

// lintFlagNames are the gate's flags, each required and non-empty.
var lintFlagNames = []string{"lint", "lint-config", "lint-exceptions", "lint-main-ref"}

// check refuses a blank value.
func (l *Lint) check() error {
	for name, v := range map[string]string{"lint": l.Bin, "lint-config": l.Config, "lint-exceptions": l.Exceptions, "lint-main-ref": l.MainRef} {
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("-%s must not be blank", name)
		}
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
	var rep lintReport
	if err := json.NewDecoder(r).Decode(&rep); err != nil {
		return nil, fmt.Errorf("reading the linter's JSON output: %w", err)
	}
	var out []Finding
	for _, is := range rep.Issues {
		if is.FromLinter == "" || is.Pos.Filename == "" {
			return nil, fmt.Errorf("the linter reported a finding with no linter or file: %+v", is)
		}
		out = append(out, Finding{File: filepath.ToSlash(is.Pos.Filename), Line: is.Pos.Line, Linter: is.FromLinter, Text: is.Text})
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
		return fset.Position(from).Line <= line && line <= fset.Position(to).Line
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

// ownerID is the shape of a graph node ID.
var ownerID = regexp.MustCompile(`^[A-Z]+(-[A-Z0-9]+)+$`)

// ParseExceptions reads an exceptions list, refusing an entry that does not
// name its file, declaration, linter and owning node, a bound linter's entry
// without its measured value, another linter's entry with one, and two
// entries for one file, declaration and linter.
func ParseExceptions(b []byte) ([]Exception, error) {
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
// the exceptions list and the main branch's copy of it, returning one failure
// per problem.
func lint(w io.Writer, l Lint) []string {
	current, err := os.ReadFile(l.Exceptions)
	if err != nil {
		return []string{"(lint: cannot read the exceptions list: " + err.Error() + ")"}
	}
	exceptions, err := ParseExceptions(current)
	if err != nil {
		return []string{"(lint: " + l.Exceptions + ": " + err.Error() + ")"}
	}
	mainList, onMain, err := mainExceptions(w, l)
	if err != nil {
		return []string{"(lint: " + err.Error() + ")"}
	}
	findings, err := runLinter(w, l)
	if err != nil {
		return []string{"(lint: " + err.Error() + ")"}
	}
	Place(filepath.Dir(l.Config), findings)
	sort.SliceStable(findings, func(i, j int) bool {
		if findings[i].File != findings[j].File {
			return findings[i].File < findings[j].File
		}
		return findings[i].Line < findings[j].Line
	})
	failed := Judge(findings, exceptions, mainList, onMain, l.Exceptions)
	for _, f := range failed {
		sayln(w, f)
	}
	sayf(w, "lint: %d findings, %d listed exceptions, %d failing\n", len(findings), len(exceptions), len(failed))
	return failed
}

// runLinter runs the linter over every package and reads its findings.
func runLinter(w io.Writer, l Lint) ([]Finding, error) {
	dir, err := os.MkdirTemp("", "checks-lint")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	report := filepath.Join(dir, "lint.json")
	args := []string{"run", "--config", l.Config, "--issues-exit-code", "0", "--show-stats=false", "--output.json.path", report, "./..."}
	sayf(w, "== %s %s\n", l.Bin, strings.Join(args, " "))
	cmd := exec.Command(l.Bin, args...)
	cmd.Stdout, cmd.Stderr = w, w
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s run failed: %v", l.Bin, err)
	}
	f, err := os.Open(report)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read only
	return ParseLint(f)
}

// mainExceptions reads the exceptions list on the main branch's ref, fetching
// the ref from its remote when it is not present. onMain is false only when
// the ref holds no list, which is the baseline landing; a ref that cannot be
// read fails the checks.
func mainExceptions(w io.Writer, l Lint) (list []Exception, onMain bool, err error) {
	commit := l.MainRef + "^{commit}"
	if _, err := output("git", "rev-parse", "--verify", "--quiet", commit); err != nil {
		remote, branch, ok := strings.Cut(l.MainRef, "/")
		if !ok {
			return nil, false, fmt.Errorf("cannot read %s to compare the exceptions list with the main branch's", l.MainRef)
		}
		sayf(w, "== git fetch %s %s\n", remote, branch)
		if _, err := output("git", "fetch", "--quiet", "--no-tags", "--depth=1", remote, "+refs/heads/"+branch+":refs/remotes/"+l.MainRef); err != nil {
			return nil, false, fmt.Errorf("cannot read %s to compare the exceptions list with the main branch's: %v", l.MainRef, err)
		}
		if _, err := output("git", "rev-parse", "--verify", "--quiet", commit); err != nil {
			return nil, false, fmt.Errorf("cannot read %s to compare the exceptions list with the main branch's", l.MainRef)
		}
	}
	path := l.MainRef + ":./" + filepath.ToSlash(filepath.Clean(l.Exceptions))
	if _, err := output("git", "cat-file", "-e", path); err != nil {
		sayf(w, "%s holds no %s: this list lands as the baseline\n", l.MainRef, l.Exceptions)
		return nil, false, nil
	}
	b, err := output("git", "show", path)
	if err != nil {
		return nil, false, err
	}
	list, err = ParseExceptions([]byte(b))
	if err != nil {
		return nil, false, errors.New("the main branch's " + l.Exceptions + ": " + err.Error())
	}
	return list, true, nil
}
