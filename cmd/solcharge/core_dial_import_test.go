package main

import (
	"slices"
	"sort"
	"strings"
	"testing"
)

// coreDialViolations judges an import graph (package -> packages it imports,
// module-relative): the control loop and the decision core, its subpackages
// included, may not reach a package that dials by any chain of imports. It
// returns one finding per loop or core package and dialling package it can
// reach, with the chain. No package is an exception, the bounded entry for
// off-site features included: that is a way into the core, not out of it.
func coreDialViolations(graph map[string][]string, dialing []string) []string {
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
			if slices.Contains(dialing, cur) {
				chain := []string{cur}
				for p := prev[cur]; p != ""; p = prev[p] {
					chain = append([]string{p}, chain...)
				}
				out = append(out, start+" reaches "+cur+", which dials: "+strings.Join(chain, " -> "))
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
	for _, v := range coreDialViolations(graph, dialing) {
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
		if got := coreDialViolations(c.graph, dialing); len(got) != c.want {
			t.Errorf("%s: %d findings %v, want %d", c.name, len(got), got, c.want)
		}
	}
}
