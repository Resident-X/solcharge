package parity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// wellFormed is a graph file in the layout the parity readers recognise.
const wellFormed = `id: SOL-X
type: deliverable
category: solution
status: active
text: |
  a block scalar - with: colons
links:
  - target: TSK-Y
    type: derives-from
  - target: DEC-Z
    type: justified-by
`

// PER-MAINTAINER-001.C2, DEC-REBUILD-WITH-PREDECESSOR-PARITY
// (SOL-MAINT-PARITY-REGISTRY-ONE-RULE.C5): a graph file in a layout the
// parity readers do not recognise is an error naming the file, what in it is
// not recognised and the layout expected, never an empty or partial result;
// a file in the recognised layout is read in full.
func TestGraphFileLayoutRecognised(t *testing.T) {
	path := filepath.Join("specs", "solutions", "SOL-X.req.yaml")
	g, err := parseGraphFile(path, wellFormed)
	if err != nil {
		t.Fatalf("a well-formed file is refused: %v", err)
	}
	if g.id != "SOL-X" || g.typ != "deliverable" || g.category != "solution" || len(g.links) != 2 ||
		g.links[1] != (graphLink{target: "DEC-Z", typ: "justified-by"}) {
		t.Errorf("a well-formed file read as %+v", g)
	}
	links := "links:\n  - target: TSK-Y\n    type: derives-from\n"
	head := "id: SOL-X\ntype: deliverable\nstatus: active\n"
	for _, c := range []struct {
		name, path, file, what string
	}{
		{"flow-style links", path, head + "links: [{target: TSK-Y, type: derives-from}]\n", `flow style in "links"`},
		{"flow-style top-level value", path, head + "tags: [a, b]\n" + links, `flow style in "tags"`},
		{"flow-style links item", path, head + "links:\n  - {target: TSK-Y, type: derives-from}\n", "flow style in a links item"},
		{"flow-style links field", path, head + "links:\n  - target: [TSK-Y]\n    type: derives-from\n", "flow style in a links item"},
		{"links item without a type", path, head + "links:\n  - target: TSK-Y\n  - target: DEC-Z\n    type: justified-by\n", "a links item without both target and type"},
		{"last links item without a target", path, head + "links:\n  - type: derives-from\n", "a links item without both target and type"},
		{"links not a sequence", path, head + "links:\n  target: TSK-Y\n  type: derives-from\n", "not a block sequence"},
		{"document separator", path, "---\n" + head + links, "a document separator"},
		{"tab indentation", path, head + "links:\n\t- target: TSK-Y\n\t  type: derives-from\n", "tab indentation"},
		{"unindented line that is no key", path, head + "Text Without A Key\n" + links, "neither a top-level key nor indented"},
		{"id not the file name", path, "id: SOL-OTHER\ntype: deliverable\n" + links, `its first id "SOL-OTHER" is not its file name "SOL-X"`},
		{"no id", path, "type: deliverable\n" + links, "no top-level id"},
		{"no type", path, "id: SOL-X\n" + links, "no top-level type"},
		{"decision text not a block scalar", filepath.Join("specs", "decisions", "DEC-X.req.yaml"), "id: DEC-X\ntype: decision\ntext: a plain scalar\n", `"|" block scalar`},
		{"decision without text", filepath.Join("specs", "decisions", "DEC-X.req.yaml"), "id: DEC-X\ntype: decision\n", `"|" block scalar`},
	} {
		_, err := parseGraphFile(c.path, c.file)
		if err == nil {
			t.Errorf("%s: recognised", c.name)
			continue
		}
		for _, want := range []string{c.path, c.what, "expected " + GraphFileLayout} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error lacks %q:\n%v", c.name, want, err)
			}
		}
	}
}

// PER-MAINTAINER-001.C2, DEC-REBUILD-WITH-PREDECESSOR-PARITY
// (SOL-MAINT-PARITY-REGISTRY-ONE-RULE.C5): every parity graph-file reader
// fails on a file in an unrecognised layout with an error naming the file and
// the layout expected, rather than yielding an empty or partial list or a
// missing node; and every file of the repository's graph today is in the
// recognised layout.
func TestGraphReadersFailOnUnrecognisedLayout(t *testing.T) {
	real, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	flowLinks := "id: SOL-X\ntype: deliverable\ncategory: solution\nstatus: active\nlinks: [{target: TSK-Y, type: derives-from}]\n"
	bad := filepath.Join("specs", "solutions", "SOL-X.req.yaml")
	named := func(what string, err error) {
		t.Helper()
		if err == nil {
			t.Errorf("%s: an unrecognised layout is read without error", what)
			return
		}
		if !strings.Contains(err.Error(), bad) && !strings.Contains(err.Error(), DivergencesFile) ||
			!strings.Contains(err.Error(), "expected "+GraphFileLayout) {
			t.Errorf("%s: error does not name the file and the layout expected: %v", what, err)
		}
	}

	root := writeGraph(t, map[string]string{"solutions/SOL-X.req.yaml": flowLinks, "solutions/SOL-W.req.yaml": strings.ReplaceAll(wellFormed, "SOL-X", "SOL-W")})
	_, err = DeliveredSolutions(root)
	named("DeliveredSolutions", err)
	ok, err := NodeExists(root, "SOL-X")
	named("NodeExists", err)
	if ok {
		t.Error("NodeExists: a file in an unrecognised layout counts as a node")
	}
	if ok, err := NodeExists(root, "SOL-W"); !ok || err != nil {
		t.Errorf("NodeExists of a well-formed file: %v, %v", ok, err)
	}

	// The divergences decision with its text in flow style: refused by name,
	// not read as listing no keys.
	dec := writeGraph(t, map[string]string{"decisions/DEC-PREDECESSOR-DIVERGENCES.req.yaml": "id: DEC-PREDECESSOR-DIVERGENCES\ntype: decision\ntext: \"- `a-key`: why\"\n"})
	if err := os.WriteFile(filepath.Join(dec, "go.mod"), []byte("module x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dec)
	_, err = ListedDivergences()
	named("ListedDivergences", err)
	if err != nil && !strings.Contains(err.Error(), `"|" block scalar`) {
		t.Errorf("ListedDivergences: %v", err)
	}

	// Today's graph is in the recognised layout, read in full.
	if _, err := DeliveredSolutions(real); err != nil {
		t.Errorf("the repository's graph: %v", err)
	}
}
