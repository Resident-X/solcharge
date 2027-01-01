package main

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// acceptSelectors are, by import path, the names that accept or listen for a
// connection. A name ending in * is a prefix. The list is closed
// (DEC-OFFSITE-GATES-REFUSE-UNLISTED), and kept apart from dialSelectors, whose
// guard passes the program's own listeners.
var acceptSelectors = map[string][]string{
	"net":                        {"Listen*"},
	"net/http":                   {"ListenAndServe*", "Serve*", "Server"},
	"github.com/coder/websocket": {"Accept"},
}

// acceptingPackages is those of the graph's packages with a non-test file,
// under root, that uses one of acceptSelectors.
func acceptingPackages(t *testing.T, root string, graph map[string][]string) []string {
	t.Helper()
	var out []string
	for pkg := range graph {
		for _, rel := range sourceFiles(t, root, pkg) {
			src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
			if err != nil {
				t.Fatal(err)
			}
			use, err := selectedName(src, acceptSelectors)
			if err != nil {
				t.Fatalf("%s: %v", rel, err)
			}
			if use.name != "" {
				out = append(out, pkg)
				break
			}
		}
	}
	slices.Sort(out)
	return out
}

// coreDialViolations judges an import graph (package -> packages it imports,
// module-relative): the control loop and the decision core, its subpackages
// included, may not reach a package that dials, or one that accepts a
// connection, by any chain of imports. It returns one finding per loop or core
// package and such package it can reach, with the chain. No package is an exception, the bounded entry for
// off-site features included: that is a way into the core, not out of it.
func coreDialViolations(graph map[string][]string, dialing, accepting []string) []string {
	var starts []string
	for p := range graph {
		if p == "internal/loop" || p == "internal/core" || strings.HasPrefix(p, "internal/core/") {
			starts = append(starts, p)
		}
	}
	sort.Strings(starts)
	var out []string
	for _, start := range starts {
		prev := map[string]string{start: ""}
		queue := []string{start}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			does := ""
			switch {
			case slices.Contains(dialing, cur):
				does = "dials"
			case slices.Contains(accepting, cur):
				does = "accepts a connection"
			}
			if does != "" {
				chain := []string{cur}
				for p := prev[cur]; p != ""; p = prev[p] {
					chain = append([]string{p}, chain...)
				}
				out = append(out, start+" reaches "+cur+", which "+does+": "+strings.Join(chain, " -> "))
			}
			next := slices.Clone(graph[cur])
			sort.Strings(next)
			for _, n := range next {
				if _, seen := prev[n]; !seen {
					prev[n] = cur
					queue = append(queue, n)
				}
			}
		}
	}
	return out
}

// OBL-LOCAL-CORE-001.C3: an off-site feature never blocks the core. Neither the
// control loop nor the decision core reaches, by any chain of the module's own
// imports, a package the dial guard finds dialling, so neither can come to wait
// on one.
func TestTheLoopAndTheCoreReachNoPackageThatDials(t *testing.T) {
	dialing := offSitePackages(dialingFiles(t, "../.."))
	graph := importGraph(t, dialing...)
	if len(dialing) < 3 || len(graph["internal/loop"]) == 0 || len(graph["internal/core"]) == 0 {
		t.Fatalf("the walk is not finding the program: dialling %v, graph of %d packages", dialing, len(graph))
	}
	accepting := acceptingPackages(t, "../..", graph)
	if !slices.Contains(accepting, "internal/ocpp") {
		t.Fatalf("the charger link is not found accepting: %v", accepting)
	}
	for _, v := range coreDialViolations(graph, dialing, accepting) {
		t.Error(v)
	}
}

// OBL-LOCAL-CORE-001.C3: the rule refuses a direct and an indirect chain from
// the loop or the core to a package that dials, and accepts a graph in which
// the dialling package is only reached from elsewhere.
func TestTheCoreDialRuleRefusesDirectAndIndirectChains(t *testing.T) {
	dialing := []string{"internal/broker"}
	for _, c := range []struct {
		name  string
		graph map[string][]string
		want  int
	}{
		{"near miss: only the command and the entry reach the dialling package",
			map[string][]string{"cmd/solcharge": {"internal/broker", "internal/loop"}, "internal/ha": {"internal/broker", "internal/loop"},
				"internal/loop": {"internal/core"}, "internal/core": {}, "internal/broker": {}}, 0},
		{"the loop imports it", map[string][]string{"internal/loop": {"internal/broker"}}, 1},
		{"the core imports it", map[string][]string{"internal/core": {"internal/broker"}}, 1},
		{"a core subpackage imports it", map[string][]string{"internal/core/demand": {"internal/broker"}}, 1},
		{"the loop reaches it through others",
			map[string][]string{"internal/loop": {"internal/mid"}, "internal/mid": {"internal/deeper"}, "internal/deeper": {"internal/broker"}}, 1},
		{"the core reaches it through the bounded entry",
			map[string][]string{"internal/core": {"internal/ha"}, "internal/ha": {"internal/broker"}}, 1},
		{"an import cycle terminates", map[string][]string{"internal/loop": {"internal/a"}, "internal/a": {"internal/loop"}}, 0},
	} {
		if got := coreDialViolations(c.graph, dialing, nil); len(got) != c.want {
			t.Errorf("%s: %d findings %v, want %d", c.name, len(got), got, c.want)
		}
	}
}

// OBL-LOCAL-CORE-001.C3: the core never waits on an outside peer, so the build
// refuses a loop or core that reaches the program's charger link, directly or
// through a second package, and passes the configuration package, which uses
// the network library only to split an address.
func TestTheLoopAndTheCoreReachNoPackageThatAccepts(t *testing.T) {
	graph := importGraph(t)
	accepting := acceptingPackages(t, "../..", graph)
	for _, c := range []struct {
		name  string
		graph map[string][]string
		want  []string
	}{
		{"the loop imports the charger link", map[string][]string{"internal/loop": {"internal/ocpp"}},
			[]string{"internal/loop reaches internal/ocpp, which accepts a connection: internal/loop -> internal/ocpp"}},
		{"the core reaches it through a second package",
			map[string][]string{"internal/core": {"internal/mid"}, "internal/mid": {"internal/ocpp"}},
			[]string{"internal/core reaches internal/ocpp, which accepts a connection: internal/core -> internal/mid -> internal/ocpp"}},
		{"near miss: the configuration only splits an address",
			map[string][]string{"internal/loop": {"internal/config"}}, nil},
	} {
		if got := coreDialViolations(c.graph, nil, accepting); !slices.Equal(got, c.want) {
			t.Errorf("%s: findings %q, want %q", c.name, got, c.want)
		}
	}
	if _, shipped := graph["internal/config"]; !shipped {
		t.Error("the near miss judges nothing: internal/config is not in the graph")
	}
}

// OBL-LOCAL-CORE-001.C3: each listed way of accepting or listening for a
// connection is found, under the package's own name, an alias or a dot import,
// and the network library's other uses are not.
func TestTheAcceptRuleJudgesByItsListOfNames(t *testing.T) {
	found := func(imports, expr string) bool {
		t.Helper()
		got, err := selectedName([]byte("package p\n\nimport "+imports+"\n\nvar x = "+expr+"\n"), acceptSelectors)
		if err != nil {
			t.Fatalf("%s with %s: %v", expr, imports, err)
		}
		return got.name != ""
	}
	for _, c := range []struct{ pkg, local, name string }{
		{"net", "net", "Listen"},
		{"net", "net", "ListenTCP"},
		{"net", "net", "ListenConfig"},
		{"net/http", "http", "ListenAndServe"},
		{"net/http", "http", "ListenAndServeTLS"},
		{"net/http", "http", "Serve"},
		{"net/http", "http", "ServeTLS"},
		{"net/http", "http", "Server"},
		{"github.com/coder/websocket", "websocket", "Accept"},
	} {
		for imports, local := range map[string]string{`"` + c.pkg + `"`: c.local, `other "` + c.pkg + `"`: "other"} {
			if !found(imports, local+"."+c.name) {
				t.Errorf("%s.%s with import %s is not found", local, c.name, imports)
			}
		}
		if !found(`. "`+c.pkg+`"`, c.name) {
			t.Errorf("a dot import of %s is not found", c.pkg)
		}
	}
	for _, c := range []struct{ imports, expr string }{
		{`"net"`, "net.SplitHostPort"},
		{`"net"`, "net.JoinHostPort"},
		{`"net/http"`, "http.Header{}"},
		{`"github.com/coder/websocket"`, "websocket.AcceptOptions{}"},
		{`"example.org/other/net"`, "net.Listen"},
	} {
		if found(c.imports, c.expr) {
			t.Errorf("%s with %s accepts nothing, but is found", c.expr, c.imports)
		}
	}
}
