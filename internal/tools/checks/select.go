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

// readers maps files that tests read without importing them to the package
// directories whose tests read them.
var readers = map[string][]string{
	"specs/decisions/DEC-PREDECESSOR-DIVERGENCES.req.yaml": {"internal/parity", "internal/oracle"},
}

// Affected works out the packages a change affects: each changed package
// (the package whose directory holds a changed file, test data included)
// plus every package whose code or tests import one, directly or through
// other packages. all reports that a changed file selects every package.
func Affected(pkgs []Package, changed []string) (selected []string, all bool) {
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
		for _, dir := range readers[f] {
			if p, ok := byDir[dir]; ok {
				direct[p.ImportPath] = true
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
