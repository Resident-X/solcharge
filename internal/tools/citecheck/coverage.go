package citecheck

import (
	"go/ast"
	"sort"
	"strings"
)

// controlObligations are the obligations whose derived requirements are the
// control behaviour: what the system may command and why. The usability and
// local-core obligations are not control behaviour (PER-MAINTAINER-001.C2).
var controlObligations = []string{"OBL-SAFETY-001", "OBL-OBJECTIVE-001"}

// derivesFromControl reports whether the node reaches a control obligation, or
// one of its criteria, through derives-from links, followed transitively.
func (g graph) derivesFromControl(id string, seen map[string]bool) bool {
	for _, root := range controlObligations {
		if id == root || strings.HasPrefix(id, root+".C") {
			return true
		}
	}
	if seen[id] {
		return false
	}
	seen[id] = true
	n, ok := g[id]
	if !ok {
		return false
	}
	for _, t := range n.derivesFrom {
		if g.derivesFromControl(t, seen) {
			return true
		}
	}
	return false
}

// controlCriteria are the active criteria of the active requirement nodes
// that derive, transitively, from a control obligation, sorted. A criterion
// counts when its own node or its parent's derives-from chain reaches one.
func (g graph) controlCriteria() []string {
	var out []string
	for id, n := range g {
		if n.typ != "criterion" || n.status != "active" || g.notInForce(id) != "" {
			continue
		}
		parent := g[n.parent]
		if parent == nil || parent.typ != "requirement" || strings.HasPrefix(n.parent, "OBL-") {
			continue
		}
		if g.derivesFromControl(n.parent, map[string]bool{}) || g.derivesFromControl(id, map[string]bool{}) {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// citedCriteria are the full criterion IDs cited in the doc comments of the
// top-level `func Test...` declarations of f: a scenario is a test whose
// comment cites the criterion, so a citation in a helper's comment or a
// free-floating comment does not count. A bare suffix continues the full ID
// before it in the same comment group.
func citedCriteria(f *ast.File) map[string]bool {
	out := map[string]bool{}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Doc == nil || !strings.HasPrefix(fn.Name.Name, "Test") {
			continue
		}
		prev := ""
		for _, c := range fn.Doc.List {
			for _, loc := range livingCitation.FindAllStringIndex(c.Text, -1) {
				id := c.Text[loc[0]:loc[1]]
				if strings.HasPrefix(id, ".") {
					if prev == "" || (loc[0] > 0 && isIDByte(c.Text[loc[0]-1])) {
						continue
					}
					id = criterionSuffix.ReplaceAllString(prev, "") + id
				} else {
					prev = id
				}
				out[id] = true
			}
		}
	}
	return out
}

// uncovered lists the criteria of want that are not in cited and not named in
// exceptions (the gap), and the exceptions that are now cited or are not a
// control criterion at all (stale: they must be deleted, so the list only
// shrinks).
func uncovered(want []string, cited map[string]bool, exceptions []string) (gap, stale []string) {
	ex := map[string]bool{}
	for _, e := range exceptions {
		ex[e] = true
	}
	in := map[string]bool{}
	for _, w := range want {
		in[w] = true
		if !cited[w] && !ex[w] {
			gap = append(gap, w)
		}
	}
	for _, e := range exceptions {
		if cited[e] || !in[e] {
			stale = append(stale, e)
		}
	}
	return gap, stale
}

// grown lists the entries of now that the main branch's list lacks: an
// exception list may only shrink.
func grown(main, now []string) []string {
	m := map[string]bool{}
	for _, e := range main {
		m[e] = true
	}
	var out []string
	for _, e := range now {
		if !m[e] {
			out = append(out, e)
		}
	}
	return out
}
