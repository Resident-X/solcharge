package loop_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// clockCalls are the standard library's ways of reading the real clock.
var clockCalls = map[string]bool{"Now": true, "Since": true, "Until": true, "Sleep": true, "After": true,
	"AfterFunc": true, "Tick": true, "NewTimer": true, "NewTicker": true}

// DEC-LAYERED-PURE-DECISION-CORE: the control loop is the only place the
// clock is read: it reads it through the clock it is given, and no
// production file of the system reads the real clock but the real clock's
// own (the checks tool aside, which runs no control).
func TestOnlyTheLoopReadsTheClock(t *testing.T) {
	var found []string
	for _, root := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel := filepath.ToSlash(p)
			if d.IsDir() && (strings.HasSuffix(rel, "internal/tools") || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") ||
				strings.HasSuffix(rel, "internal/clock/clock.go") {
				return nil
			}
			f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
			if err != nil {
				return err
			}
			names := map[string]bool{}
			for _, im := range f.Imports {
				if path, _ := strconv.Unquote(im.Path.Value); path == "time" {
					n := "time"
					if im.Name != nil {
						n = im.Name.Name
					}
					names[n] = true
				}
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok {
					if x, ok := sel.X.(*ast.Ident); ok && names[x.Name] && clockCalls[sel.Sel.Name] {
						found = append(found, rel+": time."+sel.Sel.Name)
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range found {
		t.Errorf("%s reads the real clock outside the clock the loop is given", f)
	}
}
