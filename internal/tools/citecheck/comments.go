package citecheck

// This file reads the comments the citation gate judges, the card's included
// (DEC-CODE-CITES-LIVING-NODES, PER-MAINTAINER-001.C7).

import (
	"go/ast"
	"go/token"
	"strings"
)

// commentText is one comment, with the line it starts on.
type commentText struct {
	line int
	text string
}

// goComments are the comments of a parsed Go file, grouped as Go groups them.
func goComments(fset *token.FileSet, f *ast.File) [][]commentText {
	var out [][]commentText
	for _, cg := range f.Comments {
		var g []commentText
		for _, c := range cg.List {
			g = append(g, commentText{fset.Position(c.Slash).Line, c.Text})
		}
		out = append(out, g)
	}
	return out
}

// scriptComments are the `//` and `/* */` comments of JavaScript source, grouped
// where they stand on adjoining lines. Strings, template literals (their
// substitutions read as code) and regular expression literals are not comments.
func scriptComments(src string) [][]commentText {
	var out [][]commentText
	line, lastLine := 1, -2
	add := func(start int, text string) {
		if start > lastLine+1 {
			out = append(out, nil)
		}
		out[len(out)-1] = append(out[len(out)-1], commentText{start, text})
		lastLine = start + strings.Count(text, "\n")
	}
	// before is the last character of code, which tells a regular expression
	// from a division; braces holds, for each open substitution of a template
	// literal, how many braces are open inside it.
	before := byte(0)
	var braces []int
	i := 0
	// skip moves past a literal closed by end, and reports whether it opened a
	// template substitution instead.
	skip := func(end byte) bool {
		class := false
		for ; i < len(src); i++ {
			switch c := src[i]; {
			case c == '\\':
				i++
			case c == '\n':
				line++
			case end == '/' && c == '[':
				class = true
			case end == '/' && c == ']':
				class = false
			case end == '`' && c == '$' && i+1 < len(src) && src[i+1] == '{':
				i += 2
				return true
			case c == end && !class:
				i++
				return false
			}
		}
		return false
	}
	template := func() {
		if skip('`') {
			braces = append(braces, 0)
			before = '{'
		} else {
			before = '`'
		}
	}
	for i < len(src) {
		c := src[i]
		switch {
		case strings.HasPrefix(src[i:], "//"):
			n := strings.IndexByte(src[i:], '\n')
			if n < 0 {
				n = len(src) - i
			}
			add(line, src[i:i+n])
			i += n
			continue
		case strings.HasPrefix(src[i:], "/*"):
			n := strings.Index(src[i+2:], "*/")
			if n < 0 {
				n = len(src) - i
			} else {
				n += 4
			}
			add(line, src[i:i+n])
			line += strings.Count(src[i:i+n], "\n")
			i += n
			continue
		}
		i++
		switch c {
		case '\n':
			line++
		case ' ', '\t', '\r':
		case '"', '\'':
			skip(c)
			before = c
		case '`':
			template()
		case '/':
			code := strings.TrimRight(src[:i-1], " \t")
			if before == 0 || strings.IndexByte("(,=:[!&|?{};+-*%<>~^", before) >= 0 || strings.HasSuffix(code, "return") {
				skip('/')
			}
			before = '/'
		case '{':
			if n := len(braces); n > 0 {
				braces[n-1]++
			}
			before = c
		case '}':
			if n := len(braces); n > 0 {
				if braces[n-1] == 0 {
					braces = braces[:n-1]
					template()
					continue
				}
				braces[n-1]--
			}
			before = c
		default:
			before = c
		}
	}
	return out
}

// testsCitingNothing are the top-level test and fuzz functions of f whose doc
// comment holds no full ID of a living node, as their names and lines.
func testsCitingNothing(fset *token.FileSet, f *ast.File) map[string]int {
	out := map[string]int{}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || !isTest(fn) {
			continue
		}
		cites := false
		if fn.Doc != nil {
			for _, c := range fn.Doc.List {
				for _, id := range livingCitation.FindAllString(c.Text, -1) {
					cites = cites || !strings.HasPrefix(id, ".")
				}
			}
		}
		if !cites {
			out[fn.Name.Name] = fset.Position(fn.Pos()).Line
		}
	}
	return out
}

// isTest reports whether the go tool runs fn as a test: its name says so and it
// takes a testing.T or testing.F, so TestMain is not one.
func isTest(fn *ast.FuncDecl) bool {
	name := fn.Name.Name
	if !strings.HasPrefix(name, "Test") && !strings.HasPrefix(name, "Fuzz") {
		return false
	}
	params := fn.Type.Params.List
	if len(params) != 1 {
		return false
	}
	star, ok := params[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	return ok && (sel.Sel.Name == "T" || sel.Sel.Name == "F")
}
