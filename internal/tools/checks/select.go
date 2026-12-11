package main

import (
	"path"
	"sort"
	"strings"
)

// Package is what the checks need of one package from `go list -json`.
type Package struct {
	ImportPath   string
	Dir          string // relative to the module root, slash-separated
	Deps         []string
	Imports      []string
	TestImports  []string
	XTestImports []string

	// The package's Go files, by name within Dir, for every build
	// configuration (IgnoredGoFiles holds those the current one excludes).
	GoFiles, CgoFiles, TestGoFiles, XTestGoFiles, IgnoredGoFiles []string
}

// selectAll lists the files whose change selects every package: the module's
// dependency files, the task file and the CI workflows.
func selectAll(file string) bool {
	switch file {
	case "go.mod", "go.sum", "Taskfile.yml":
		return true
	}
	return strings.HasPrefix(file, ".github/workflows/")
}

// Readers declares every package whose code or tests read repository files
// by path rather than through an import, keyed by the package's directory,
// with what it reads: a path prefix relative to the module root, or "*.go"
// for every Go file of the module. A change to a file a package reads selects
// that package, as if the package itself had changed. A package declared with
// nothing reads only outside the repository. Entries are declared by hand and
// are not detected: a package that adds a read by path adds its entry here,
// and a test that checks a rule across all of the module's code declares
// "*.go", so it runs on every change to Go code. A read a package does not
// declare is caught by the scheduled full run (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY).
var Readers = map[string][]string{
	// The purity and layering guard walks the core's packages.
	"internal/core": {"internal/core/"},
	// The core's half of the decision-step guard walks every Go file.
	"internal/core/safetycheck": {"*.go"},
	// The oracle's half of the decision-step guard walks every Go file; the
	// provenance and registry tests read the oracle's own files.
	"internal/oracle": {"*.go", "internal/oracle/"},
	// The divergence decision and the pending owners' nodes are read from
	// the graph's files.
	"internal/parity": {"specs/"},
	// Recorded days are read from $SOLCHARGE_REAL_DAYS, outside the
	// repository.
	"internal/realdays": nil,
	// The checks run git and go on the repository they are run in; their
	// tests build their own repositories in temporary directories.
	"internal/tools/checks": nil,
}

// reads reports whether a declared pattern covers the file.
func reads(pattern, file string) bool {
	if pattern == "*.go" {
		return strings.HasSuffix(file, ".go")
	}
	return strings.HasPrefix(file, pattern)
}

// Affected works out the packages a change affects: each changed package
// (the package whose directory holds a changed file, test data included, or
// whose declared reads in readers cover a changed file) plus every package
// whose code or tests import one, directly or through other packages. all
// reports that a changed file selects every package.
func Affected(pkgs []Package, readers map[string][]string, changed []string) (selected []string, all bool) {
	byDir := map[string]Package{}
	for _, p := range pkgs {
		byDir[p.Dir] = p
	}
	direct := map[string]bool{}
	for _, f := range changed {
		f = path.Clean(strings.TrimPrefix(f, "./"))
		if selectAll(f) {
			return importPaths(pkgs), true
		}
		for dir, patterns := range readers {
			p, ok := byDir[dir]
			for _, pat := range patterns {
				if ok && reads(pat, f) {
					direct[p.ImportPath] = true
				}
			}
		}
		for dir := path.Dir(f); ; dir = path.Dir(dir) {
			if p, ok := byDir[dir]; ok {
				direct[p.ImportPath] = true
				break
			}
			if dir == "." || dir == "/" {
				break
			}
		}
	}
	deps := map[string][]string{}
	for _, p := range pkgs {
		deps[p.ImportPath] = p.Deps
	}
	reaches := func(imp string) bool { // imp is changed or depends on a changed package
		if direct[imp] {
			return true
		}
		for _, d := range deps[imp] {
			if direct[d] {
				return true
			}
		}
		return false
	}
	for _, p := range pkgs {
		hit := reaches(p.ImportPath)
		for _, lists := range [][]string{p.Imports, p.TestImports, p.XTestImports} {
			for _, imp := range lists {
				hit = hit || reaches(imp)
			}
		}
		if hit {
			selected = append(selected, p.ImportPath)
		}
	}
	sort.Strings(selected)
	return selected, false
}

func importPaths(pkgs []Package) []string {
	var out []string
	for _, p := range pkgs {
		out = append(out, p.ImportPath)
	}
	sort.Strings(out)
	return out
}
