package main

import (
	"go/parser"
	"go/token"
	"maps"
	"os"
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

// sourceFiles is the non-test Go files of the module's package at pkg under
// root, whatever their build constraints, as module-relative paths.
func sourceFiles(t *testing.T, root, pkg string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(pkg)))
	if err != nil {
		t.Fatalf("a package the program imports cannot be read: %v", err)
	}
	var out []string
	for _, e := range entries {
		if n := e.Name(); !e.IsDir() && strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, "_test.go") {
			out = append(out, path.Join(pkg, n))
		}
	}
	return out
}

// importGraph is the module's own packages reached by following imports from
// the command, and from each of also, and what each imports within the module.
func importGraph(t *testing.T, also ...string) map[string][]string {
	t.Helper()
	return importGraphUnder(t, "../..", also...)
}

// importGraphUnder is importGraph of the tree under root. A package is reached
// by being imported, under any build constraint, and by nothing about what its
// directory is called (DEC-OFFSITE-GATES-REFUSE-UNLISTED): no tree is walked
// and no directory skipped.
func importGraphUnder(t *testing.T, root string, also ...string) map[string][]string {
	t.Helper()
	graph := map[string][]string{}
	queue := append([]string{"cmd/solcharge"}, also...)
	for i := 0; i < len(queue); i++ {
		pkg := queue[i]
		if _, done := graph[pkg]; done {
			continue
		}
		graph[pkg] = nil
		for _, rel := range sourceFiles(t, root, pkg) {
			f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, filepath.FromSlash(rel)), nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("%s: %v", rel, err)
			}
			for _, im := range f.Imports {
				ip, _ := strconv.Unquote(im.Path.Value)
				if r, _ := moduleDir(ip); ownPackage(ip) && !slices.Contains(graph[pkg], r) {
					graph[pkg] = append(graph[pkg], r)
					queue = append(queue, r)
				}
			}
		}
	}
	return graph
}

// shippedPackages is the module's packages the shipped program is built from
// under any build constraint: the command and all it imports, directly or not.
func shippedPackages(t *testing.T, root string) []string {
	t.Helper()
	return slices.Sorted(maps.Keys(importGraphUnder(t, root)))
}

// offSitePackages is the packages of the files that dial, wherever they are.
func offSitePackages(found map[string]dialCall) []string {
	var out []string
	for rel := range found {
		if pkg := path.Dir(rel); !slices.Contains(out, pkg) {
			out = append(out, pkg)
		}
	}
	slices.Sort(out)
	return out
}

// OBL-LOCAL-CORE-001.C3: an off-site feature never overrides the core. No
// package that dials off the host (found as the dial guard finds them, so a
// newly permitted dial is covered, the permitted ones included) reaches the
// decision core, the control loop or the command path by any chain of imports
// that does not pass through the bounded entry for standing policy and
// one-off requests.
func TestOffSitePackagesReachTheCoreOnlyThroughTheBoundedEntry(t *testing.T) {
	offSite := offSitePackages(dialingFiles(t, "../.."))
	graph := importGraph(t, offSite...)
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
