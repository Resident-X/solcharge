package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// pathReaders are the functions, by import path, that read files by path (or
// run a program that may). A package that calls one reads by path.
var pathReaders = map[string]map[string]bool{
	"os":            set("ReadFile", "Open", "OpenFile", "ReadDir", "Stat", "Lstat", "Readlink", "DirFS"),
	"path/filepath": set("Walk", "WalkDir", "Glob", "EvalSymlinks"),
	"io/fs":         set("WalkDir", "ReadFile", "ReadDir", "Glob", "Stat"),
	"io/ioutil":     set("ReadFile", "ReadDir"),
	"go/parser":     set("ParseFile", "ParseDir"),
	"os/exec":       set("Command", "CommandContext"),
}

func set(names ...string) map[string]bool {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	return m
}

// pathReads lists where a file reads files by path: each use of a path-reading
// function (parser.ParseFile only when it is given no source, so it reads the
// file), and each dot import of a package that has one.
func pathReads(fset *token.FileSet, f *ast.File) []string {
	var out []string
	names := map[string]string{} // import name → import path
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		if pathReaders[p] == nil {
			continue
		}
		name := path.Base(p)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		if name == "." {
			out = append(out, fmt.Sprintf("dot import of %s at %s", p, fset.Position(imp.Pos())))
		}
		names[name] = p
	}
	given := map[*ast.SelectorExpr]bool{} // parser.ParseFile given its source
	ast.Inspect(f, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "ParseFile" && len(call.Args) >= 3 {
				if id, ok := call.Args[2].(*ast.Ident); !ok || id.Name != "nil" {
					given[sel] = true
				}
			}
			return true
		}
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || given[sel] {
			return true
		}
		x, ok := sel.X.(*ast.Ident)
		if !ok || x.Obj != nil {
			return true
		}
		if p, ok := names[x.Name]; ok && pathReaders[p][sel.Sel.Name] {
			out = append(out, fmt.Sprintf("%s.%s at %s", x.Name, sel.Sel.Name, fset.Position(sel.Pos())))
		}
		return true
	})
	return out
}

// UndeclaredReaders parses every Go file of every package, for every build
// configuration, and names each package that reads files by path but is not
// declared in readers, with the first place it does.
func UndeclaredReaders(root string, pkgs []Package, readers map[string][]string) ([]string, error) {
	var out []string
	fset := token.NewFileSet()
	for _, p := range pkgs {
		if _, ok := readers[p.Dir]; ok {
			continue
		}
		var files []string
		for _, l := range [][]string{p.GoFiles, p.CgoFiles, p.TestGoFiles, p.XTestGoFiles, p.IgnoredGoFiles} {
			files = append(files, l...)
		}
		sort.Strings(files)
		for _, name := range files {
			rel := path.Join(p.Dir, name)
			f, err := parser.ParseFile(fset, filepath.Join(root, filepath.FromSlash(rel)), nil, 0)
			if err != nil {
				return nil, err
			}
			if r := pathReads(fset, f); len(r) > 0 {
				out = append(out, fmt.Sprintf("undeclared path reader: package %s reads files by path (%s) but does not declare what it reads in the checks' reader table (internal/tools/checks/select.go)",
					p.ImportPath, filepath.ToSlash(strings.ReplaceAll(r[0], root+string(filepath.Separator), ""))))
				break
			}
		}
	}
	return out, nil
}
