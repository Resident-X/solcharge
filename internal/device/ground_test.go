package device

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// bounded are the fields of a declaration that bound what a device of the type
// can be commanded or relied on to do.
var bounded = []string{"Min", "Max", "Resolution", "ResponseTime", "FailSafe"}

// bullet is one line of a declaration's doc comment that states a ground: a
// list item, whose head names the fields it grounds, then a colon, then the
// ground.
var bullet = regexp.MustCompile(`^-\s+([^:]+):\s*(.*)$`)

// ungrounded reads the Go source and gives, for each declaration the file
// holds that sets a bounded field, each such field whose doc comment states no
// ground beside it: a list item naming the field, with a ground of at least
// a short sentence.
func ungrounded(t *testing.T, name, src string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.VAR {
			continue
		}
		for _, spec := range g.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, v := range vs.Values {
				lit, ok := v.(*ast.CompositeLit)
				if !ok || !strings.HasSuffix(types(lit.Type), "Declaration") {
					continue
				}
				grounds := groundsOf(g.Doc)
				for _, e := range lit.Elts {
					kv, ok := e.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					key, _ := kv.Key.(*ast.Ident)
					if key == nil || !contains(bounded, key.Name) {
						continue
					}
					if len(grounds[key.Name]) < 20 {
						out = append(out, vs.Names[i].Name+"."+key.Name)
					}
				}
			}
		}
	}
	return out
}

func types(e ast.Expr) string {
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func contains(s []string, x string) bool {
	for _, v := range s {
		if v == x {
			return true
		}
	}
	return false
}

// groundsOf is, for each field a list item of the doc comment names in its
// head, the text of that item: its ground, with its continuation lines.
func groundsOf(doc *ast.CommentGroup) map[string]string {
	out := map[string]string{}
	if doc == nil {
		return out
	}
	var heads []string
	var text string
	flush := func() {
		for _, h := range heads {
			out[h] += text
		}
		heads, text = nil, ""
	}
	for _, l := range strings.Split(doc.Text(), "\n") {
		l = strings.TrimSpace(l)
		if m := bullet.FindStringSubmatch(l); m != nil {
			flush()
			for _, f := range bounded {
				if regexp.MustCompile(`\b` + f + `\b`).MatchString(m[1]) {
					heads = append(heads, f)
				}
			}
			text = m[2]
			continue
		}
		if l == "" {
			flush()
			continue
		}
		text += " " + l
	}
	flush()
	return out
}

// REQ-DEVICE-DECLARATION-001.C3: every bound a compiled declaration sets
// (its floor, ceiling, resolution, response time and fail-safe) carries its
// ground recorded beside it, as a list item of the declaration's doc comment
// that names the field; a declaration whose bound has none fails naming it,
// and one that grounds every bound it sets does not.
func TestCompiledDeclarationBoundsCarryTheirGround(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no source files read: %v", err)
	}
	found := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		found++
		for _, u := range ungrounded(t, name, string(b)) {
			t.Errorf("%s: the bound %s has no ground recorded beside it in the declaration's doc comment", name, u)
		}
	}
	if found == 0 {
		t.Fatal("no source files judged")
	}
	b, err := os.ReadFile("charger.go")
	if err != nil {
		t.Fatal(err)
	}
	// The reading finds the grounds the charger records: removing the ground of
	// its ceiling is found, so the check is not vacuous.
	src := string(b)
	if got := ungrounded(t, "charger.go", src); len(got) != 0 {
		t.Fatalf("the charger's bounds are reported ungrounded: %v", got)
	}
	cut := strings.Replace(src, "//   - Max: 80 A, the highest current that signalling can express, so no charger\n//     of the type is refused for its size; the load's required hard limit bounds\n//     it to its circuit.\n", "", 1)
	if cut == src {
		t.Fatal("the charger's ground for Max is not where the test expects it")
	}
	if got := ungrounded(t, "charger.go", cut); len(got) != 1 || got[0] != "Charger.Max" {
		t.Errorf("a ceiling with no ground is reported as %v, want Charger.Max", got)
	}
}
