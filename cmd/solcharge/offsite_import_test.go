package main

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const offSiteModule = "github.com/Resident-X/solcharge/"

// The bounded entry through which an off-site feature may act on the program:
// the standing policy and one-off requests, bounded by their caller.
const offSiteEntry = "internal/ha"

// commandPath is the decision-to-device path, by exact package: the gate, the
// binding and the drivers. Exact, not a prefix, so the shared wire framing
// under internal/ocpp is not swept in.
var commandPath = []string{"internal/load", "internal/binding", "internal/device", "internal/ocpp", "internal/profiledev"}

// protectedPackage reports whether a package is the decision core (and its
// subpackages), the control loop or the command path.
func protectedPackage(p string) bool {
	return p == "internal/core" || strings.HasPrefix(p, "internal/core/") ||
		p == "internal/loop" || slices.Contains(commandPath, p)
}

// offSiteViolations judges an import graph (package -> packages it imports,
// module-relative). Each off-site package may reach the decision core, the loop
// or the command path only through the bounded entry; the entry itself is never
// expanded, and may not itself be off-site. It returns one finding per off-site
// package and protected package it can reach, with the chain.
func offSiteViolations(graph map[string][]string, offSite []string) []string {
	var out []string
	for _, start := range offSite {
		if start == offSiteEntry {
			out = append(out, start+" is off-site: the bounded entry must be on the host")
			continue
		}
		prev := map[string]string{start: ""}
		queue := []string{start}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			if protectedPackage(cur) {
				chain := []string{cur}
				for p := prev[cur]; p != ""; p = prev[p] {
					chain = append([]string{p}, chain...)
				}
				out = append(out, "off-site "+start+" reaches "+cur+" without the bounded entry: "+strings.Join(chain, " -> "))
				continue // what lies beyond is already reached
			}
			next := slices.Clone(graph[cur])
			sort.Strings(next)
			for _, n := range next {
				if n == offSiteEntry {
					continue
				}
				if _, seen := prev[n]; !seen {
					prev[n] = cur
					queue = append(queue, n)
				}
			}
		}
	}
	return out
}

// moduleDir is the directory of one of the module's own packages, "." for the
// one at its root, or false for any other import path.
func moduleDir(importPath string) (string, bool) {
	if importPath+"/" == offSiteModule {
		return ".", true
	}
	return strings.CutPrefix(importPath, offSiteModule)
}

// importGraph reads the module's non-test packages under internal and the
// commands, and the packages each imports within the module.
func importGraph(t *testing.T) map[string][]string {
	t.Helper()
	return importGraphUnder(t, "../..")
}

// importGraphUnder is importGraph of the tree under root.
func importGraphUnder(t *testing.T, root string) map[string][]string {
	t.Helper()
	graph := map[string][]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() && (rel == "engine" || rel == ".git" || rel == "dist" || rel == ".tools" || d.Name() == "testdata") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		pkg := path.Dir(rel)
		if _, ok := graph[pkg]; !ok {
			graph[pkg] = nil
		}
		for _, im := range f.Imports {
			ip, _ := strconv.Unquote(im.Path.Value)
			if r, ok := moduleDir(ip); ok && !slices.Contains(graph[pkg], r) {
				graph[pkg] = append(graph[pkg], r)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return graph
}

// OBL-LOCAL-CORE-001.C3: an off-site feature never overrides the core. No
// package that dials off the host (found by the walk the dial guard uses, so a
// newly permitted dial is covered, the permitted ones included) reaches the
// decision core, the control loop or the command path by any chain of imports
// that does not pass through the bounded entry for standing policy and
// one-off requests.
func TestOffSitePackagesReachTheCoreOnlyThroughTheBoundedEntry(t *testing.T) {
	var offSite []string
	for rel := range dialingFiles(t, "../..") {
		if pkg := path.Dir(rel); (pkg == "." || strings.HasPrefix(pkg, "internal/")) && !slices.Contains(offSite, pkg) {
			offSite = append(offSite, pkg)
		}
	}
	sort.Strings(offSite)
	graph := importGraph(t)
	if len(offSite) < 3 || len(graph[offSiteEntry]) == 0 || len(graph["internal/loop"]) == 0 {
		t.Fatalf("the walk is not finding the program: off-site %v, graph of %d packages", offSite, len(graph))
	}
	for _, v := range offSiteViolations(graph, offSite) {
		t.Error(v)
	}
}

// OBL-LOCAL-CORE-001.C3: the import rule fails on each way round the bounded
// entry and passes otherwise, so it can neither pass vacuously nor refuse the
// entry itself.
func TestOffSiteImportRuleCatchesViolations(t *testing.T) {
	cases := []struct {
		name  string
		graph map[string][]string
		off   []string
		want  int
	}{
		{"near miss: reaches the core only through the entry",
			map[string][]string{"internal/feature": {"internal/ha", "internal/broker", "internal/config"}, "internal/ha": {"internal/loop", "internal/core"}, "internal/loop": {"internal/core"}},
			[]string{"internal/feature"}, 0},
		{"direct import of the core",
			map[string][]string{"internal/feature": {"internal/core"}},
			[]string{"internal/feature"}, 1},
		{"direct import of a core subpackage",
			map[string][]string{"internal/feature": {"internal/core/plan"}},
			[]string{"internal/feature"}, 1},
		{"direct import of the loop",
			map[string][]string{"internal/feature": {"internal/loop"}},
			[]string{"internal/feature"}, 1},
		{"direct import of each command-path package",
			map[string][]string{"internal/feature": {"internal/load", "internal/binding", "internal/device", "internal/ocpp", "internal/profiledev"}},
			[]string{"internal/feature"}, 5},
		{"through an intermediate package",
			map[string][]string{"internal/feature": {"internal/mid"}, "internal/mid": {"internal/deeper"}, "internal/deeper": {"internal/loop"}},
			[]string{"internal/feature"}, 1},
		{"through the entry on one path and around it on another",
			map[string][]string{"internal/feature": {"internal/ha", "internal/mid"}, "internal/mid": {"internal/core"}},
			[]string{"internal/feature"}, 1},
		{"boundary: a package on the permitted-dial list is judged like any other",
			map[string][]string{"internal/broker": {"internal/recorder"}, "internal/recorder": {"internal/loop"}},
			[]string{"internal/broker"}, 1},
		{"boundary: a permitted dial that imports nothing of the program passes",
			map[string][]string{"internal/broker": {}},
			[]string{"internal/broker"}, 0},
		{"a dialing package that is itself on the command path",
			map[string][]string{"internal/ocpp": {}},
			[]string{"internal/ocpp"}, 1},
		{"shared wire framing under a command-path package is not the command path",
			map[string][]string{"internal/simcp": {"internal/clock", "internal/ocpp/ocppj"}, "internal/ocpp/ocppj": {}},
			[]string{"internal/simcp"}, 0},
		{"the entry itself dialing off the host",
			map[string][]string{"internal/ha": {"internal/loop"}},
			[]string{"internal/ha"}, 1},
		{"an import cycle terminates",
			map[string][]string{"internal/a": {"internal/b"}, "internal/b": {"internal/a"}},
			[]string{"internal/a"}, 0},
	}
	for _, c := range cases {
		if got := offSiteViolations(c.graph, c.off); len(got) != c.want {
			t.Errorf("%s: %d findings %v, want %d", c.name, len(got), got, c.want)
		}
	}
}
