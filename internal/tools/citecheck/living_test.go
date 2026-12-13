package citecheck

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// PER-MAINTAINER-001.C7: every living ID a Go comment of the module cites,
// test files included, is an active node of the graph under specs. The graph
// files are read in process, so this test re-runs in the next build after any
// of them changes (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY).
func TestCommentsCiteActiveNodes(t *testing.T) {
	root, files := moduleFiles(t)
	g, err := readGraph(filepath.Join(root, "specs"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	cited := 0
	for _, rel := range files {
		f, err := parser.ParseFile(fset, filepath.Join(root, rel), nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for _, cg := range f.Comments {
			cited += len(livingCitation.FindAllString(cg.Text(), -1))
		}
		for _, v := range staleCitations(fset, rel, f, g) {
			t.Error(v)
		}
	}
	if cited == 0 {
		t.Error("no comment in the module cites a living ID: the check is not reading comments")
	}
}

// writeGraph seeds a graph directory with the given node files.
func writeGraph(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func node(id, typ, status string, links ...string) string {
	s := "id: " + id + "\ntype: " + typ + "\nstatus: " + status + "\ntext: |\n  status: active\n  id: NOT-AN-ID\n"
	if len(links) > 0 {
		s += "links:\n"
		for i := 0; i+1 < len(links); i += 2 {
			s += "  - target: " + links[i] + "\n    type: " + links[i+1] + "\n"
		}
	}
	return s + "version: 1\n"
}

// PER-MAINTAINER-001.C7: on a seeded graph, a comment citing a missing node, a
// deprecated node with and without a recorded replacement, or a criterion of a
// deprecated parent fails, naming the file and line, the ID, why it is not in
// force and the hint; a bare criterion suffix is checked against the full ID
// before it; active citations, string data and delivery-chain IDs pass.
func TestStaleCitationsNameWhyAndReplacement(t *testing.T) {
	dir := writeGraph(t, map[string]string{
		"_document.yaml":                       "title: not a node\n",
		"requirements/REQ-A-001.req.yaml":      node("REQ-A-001", "requirement", "active"),
		"requirements/REQ-A-001.C1.req.yaml":   node("REQ-A-001.C1", "criterion", "active", "REQ-A-001", "criterion-of"),
		"requirements/REQ-A-001.C2.req.yaml":   node("REQ-A-001.C2", "criterion", "deprecated", "REQ-A-001", "criterion-of"),
		"requirements/REQ-A-001.C3.req.yaml":   node("REQ-A-001.C3", "criterion", "active", "REQ-A-001", "criterion-of", "REQ-A-001.C2", "supersedes"),
		"requirements/REQ-OLD-001.req.yaml":    node("REQ-OLD-001", "requirement", "deprecated"),
		"requirements/REQ-OLD-001.C1.req.yaml": node("REQ-OLD-001.C1", "criterion", "active", "REQ-OLD-001", "criterion-of"),
		"decisions/DEC-OLD.req.yaml":           node("DEC-OLD", "decision", "deprecated"),
		"decisions/DEC-NEW.req.yaml":           node("DEC-NEW", "decision", "active", "DEC-OLD", "supersedes", "REQ-A-001.C1", "addresses"),
		"decisions/DEC-GONE.req.yaml":          node("DEC-GONE", "decision", "deprecated"),
		"decisions/DEC-DRAFT.req.yaml":         node("DEC-DRAFT", "decision", "deprecated", "DEC-GONE", "supersedes"),
	})
	g, err := readGraph(dir)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, src string
		want      []string
	}{
		{"active requirement, criterion and decision", "package p\n\n// REQ-A-001, REQ-A-001.C1 and DEC-NEW.\nvar x = 1\n", nil},
		{"missing node", "package p\n\n// DEF-NONE: a term.\nvar x = 1\n",
			[]string{"x.go:3: comment cites DEF-NONE: missing from the graph; "}},
		{"missing criterion of an active requirement", "package p\n\nvar x = 1 // REQ-A-001.C9\n",
			[]string{"x.go:3: comment cites REQ-A-001.C9: missing from the graph; "}},
		{"deprecated with a replacement", "package p\n\n/*\nsee\nDEC-OLD\n*/\nvar x = 1\n",
			[]string{"x.go:5: comment cites DEC-OLD: deprecated, replaced by DEC-NEW; "}},
		{"deprecated criterion with a replacement", "package p\n\n// REQ-A-001.C2: a rule.\nvar x = 1\n",
			[]string{"x.go:3: comment cites REQ-A-001.C2: deprecated, replaced by REQ-A-001.C3; "}},
		{"deprecated replacement does not count", "package p\n\n// DEC-GONE.\nvar x = 1\n",
			[]string{"x.go:3: comment cites DEC-GONE: deprecated, no replacement recorded; "}},
		{"active criterion of a deprecated parent", "package p\n\n// OK\n// REQ-OLD-001.C1: a rule.\nvar x = 1\n",
			[]string{"x.go:4: comment cites REQ-OLD-001.C1: its parent REQ-OLD-001 is deprecated, no replacement recorded; "}},
		{"shorthand after a full ID", "package p\n\n// REQ-A-001.C1, .C2: a rule.\nvar x = 1\n",
			[]string{"x.go:3: comment cites REQ-A-001.C2: deprecated, replaced by REQ-A-001.C3; "}},
		{"shorthand across lines of one comment group", "package p\n\n// REQ-A-001.C3 and\n// .C9 too.\nvar x = 1\n",
			[]string{"x.go:4: comment cites REQ-A-001.C9: missing from the graph; "}},
		{"shorthand with no full ID before it", "package p\n\n// .C2 alone, and file.C2 is not one.\nvar x = 1\n", nil},
		{"shorthand does not reach into another comment group", "package p\n\n// REQ-A-001.C1\nvar x = 1\n\n// .C2 here.\nvar y = 2\n", nil},
		{"stale ID in a string literal", "package p\n\nvar s = \"DEC-OLD and DEF-NONE\"\n", nil},
		{"delivery-chain ID is the other check's", "package p\n\n// SOL-X.C2 and TSK-Y.\nvar x = 1\n", nil},
		{"lower-case and prefixed words are not IDs", "package p\n\n// dec-old, XDEC-OLD and PREQ-A are not IDs.\nvar x = 1\n", nil},
	}
	for _, c := range cases {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "x.go", c.src, parser.ParseComments)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got := staleCitations(fset, "x.go", f, g)
		if len(got) != len(c.want) {
			t.Errorf("%s: %d findings, want %d: %q", c.name, len(got), len(c.want), got)
			continue
		}
		for i, v := range got {
			if !strings.HasPrefix(v, c.want[i]) {
				t.Errorf("%s: finding %q, want it to start %q", c.name, v, c.want[i])
			}
			if !strings.HasSuffix(v, citeLiving) || !strings.Contains(citeLiving, "replacement") || !strings.Contains(citeLiving, "gap in the graph") {
				t.Errorf("%s: finding %q does not end with the hint to cite the replacement or raise the gap", c.name, v)
			}
		}
	}
}

// PER-MAINTAINER-001.C7: the graph reader fails with a named message on a node
// file with no id or no status, a criterion with no criterion-of link, an id
// held by two files, or a graph with no active node, so the check can never
// pass on a graph it did not read; non-node files are skipped.
func TestReadGraphRefusesMalformedOrVacuousGraph(t *testing.T) {
	active := node("DEC-A", "decision", "active")
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"no id", map[string]string{"a.req.yaml": active, "b.req.yaml": "type: decision\nstatus: active\n"}, "b.req.yaml: node file has no id"},
		{"no status", map[string]string{"a.req.yaml": active, "b.req.yaml": "id: DEC-B\ntype: decision\n"}, "b.req.yaml: node file DEC-B has no status"},
		{"criterion with no parent", map[string]string{"a.req.yaml": active, "b.req.yaml": node("DEC-A.C1", "criterion", "active")}, "criterion DEC-A.C1 has no criterion-of link"},
		{"duplicate id", map[string]string{"a.req.yaml": active, "b.req.yaml": active}, "id DEC-A is already held by another node file"},
		{"no active node", map[string]string{"a.req.yaml": node("DEC-A", "decision", "deprecated")}, "no active node found: the graph read is vacuous"},
		{"no node files at all", map[string]string{"_document.yaml": "id: DEC-A\nstatus: active\n"}, "no active node found"},
	}
	for _, c := range cases {
		_, err := readGraph(writeGraph(t, c.files))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want it to contain %q", c.name, err, c.want)
		}
	}
	g, err := readGraph(writeGraph(t, map[string]string{"a.req.yaml": active, "_document.yaml": "title: x\n"}))
	if err != nil || len(g) != 1 || g["DEC-A"] == nil {
		t.Errorf("a graph with one active node read as %v, %v", g, err)
	}
}
