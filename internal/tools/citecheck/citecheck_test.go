package citecheck

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// deliveryID matches an ID of the four delivery-chain categories the graph
// declares: roadmap, epic, task and solution. Comments may not cite them
// (DEC-CODE-CITES-LIVING-NODES); the list changes only with the graph's schema.
var deliveryID = regexp.MustCompile(`\b(RM|DEL|TSK|SOL)-[A-Z0-9]+(?:[-_.][A-Z0-9]+)*`)

// citeInstead is what each finding asks the maintainer to cite in place of the
// delivery-chain ID (DEC-CODE-CITES-LIVING-NODES).
const citeInstead = "cite instead the requirement, obligation, journey criterion, decision or definition the rule implements or the test verifies; the commit message carries the work item"

// commentCitations reports every delivery-chain ID inside a comment of the
// parsed file, leading or trailing, as file:line, the ID and what to cite
// instead. String literals are not comments, so IDs in data the code reads
// pass by construction (DEC-CODE-CITES-LIVING-NODES).
func commentCitations(fset *token.FileSet, rel string, f *ast.File) []string {
	return deliveryIn(rel, goComments(fset, f))
}

// deliveryIn is commentCitations over comments from any language.
func deliveryIn(rel string, groups [][]commentText) []string {
	var out []string
	for _, cg := range groups {
		for _, c := range cg {
			for _, loc := range deliveryID.FindAllStringIndex(c.text, -1) {
				line := c.line + strings.Count(c.text[:loc[0]], "\n")
				out = append(out, fmt.Sprintf("%s:%d: comment cites delivery-chain ID %s: %s", rel, line, c.text[loc[0]:loc[1]], citeInstead))
			}
		}
	}
	return out
}

// moduleFiles lists every Go file of the module, relative to its root, with
// the root. Test data, vendored, hidden and underscore directories, the engine
// directory and nested modules are not part of the module's own source.
func moduleFiles(t *testing.T) (root string, files []string) {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for root = dir; ; root = filepath.Dir(root) {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) || filepath.Dir(root) == root {
			t.Fatalf("no module root above %s: %v", dir, err)
		}
	}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && p != root {
			n := d.Name()
			if n == "testdata" || n == "vendor" || strings.HasPrefix(n, ".") || strings.HasPrefix(n, "_") {
				return filepath.SkipDir
			}
			if p == filepath.Join(root, "engine") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
				return filepath.SkipDir
			}
		}
		if !d.IsDir() && strings.HasSuffix(p, ".go") {
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return root, files
}

// DEC-CODE-CITES-LIVING-NODES: no Go comment in the module cites a roadmap,
// epic, task or solution ID.
func TestCommentsCiteNoDeliveryChainID(t *testing.T) {
	root, files := moduleFiles(t)
	seen := map[string]bool{}
	fset := token.NewFileSet()
	for _, rel := range files {
		seen[rel] = true
		f, err := parser.ParseFile(fset, filepath.Join(root, rel), nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range commentCitations(fset, rel, f) {
			t.Error(v)
		}
	}
	for _, must := range []string{"internal/core/core.go", "internal/core/core_test.go", "internal/parity/registry_test.go", "internal/tools/citecheck/citecheck_test.go"} {
		if !seen[must] {
			t.Errorf("the walk did not find %s: it is not scanning the module", must)
		}
	}
}

// DEC-CODE-CITES-LIVING-NODES: the check fails on a delivery-chain ID in any
// comment, leading, trailing or block, and passes on the same ID in string
// data, so it can neither pass vacuously nor refuse data the code reads. Each
// finding names the file and line, the ID and what to cite instead.
func TestCommentCheckRefusesDeliveryIDsOnlyInComments(t *testing.T) {
	cases := []struct {
		name, src string
		want      []string
	}{
		{"solution criterion in a leading comment", "package p\n\n// SOL-X.C2: a rule.\nfunc f() {}\n", []string{"x.go:3: comment cites delivery-chain ID SOL-X.C2: "}},
		{"task in a trailing comment", "package p\n\nvar x = 1 // see TSK-Y\n", []string{"x.go:3: comment cites delivery-chain ID TSK-Y: "}},
		{"epic and roadmap in a block comment", "package p\n\n/*\nDEL-Z\nand RM-W.C1\n*/\nvar x = 1\n", []string{"x.go:4: comment cites delivery-chain ID DEL-Z: ", "x.go:5: comment cites delivery-chain ID RM-W.C1: "}},
		{"same ID in a string literal", "package p\n\nvar owner = \"SOL-X.C2\"\n", nil},
		{"same ID in a raw string holding source", "package p\n\nvar src = `// SOL-X.C2: embedded`\n", nil},
		{"living node in a comment", "package p\n\n// REQ-IMPORT-CUT-001.C3 and DEC-CODE-CITES-LIVING-NODES.\nvar x = 1\n", nil},
		{"lower-case and prefixed words are not IDs", "package p\n\n// sol-x, ISOL-X and MODEL-X are not delivery IDs.\nvar x = 1\n", nil},
	}
	for _, c := range cases {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "x.go", c.src, parser.ParseComments)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got := commentCitations(fset, "x.go", f)
		if len(got) != len(c.want) {
			t.Errorf("%s: %d findings, want %d: %q", c.name, len(got), len(c.want), got)
			continue
		}
		for i, g := range got {
			if !strings.HasPrefix(g, c.want[i]) {
				t.Errorf("%s: finding %q, want it to start %q", c.name, g, c.want[i])
			}
			for _, kind := range []string{"requirement", "obligation", "journey criterion", "decision", "definition"} {
				if !strings.Contains(g, kind) {
					t.Errorf("%s: finding %q does not say to cite the %s instead", c.name, g, kind)
				}
			}
		}
	}
}
