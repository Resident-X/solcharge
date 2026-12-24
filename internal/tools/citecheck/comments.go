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
	return readScript(src).out
}

// readScript reads the whole of src, keeping its comments and its code apart
// (DEC-CODE-CITES-LIVING-NODES).
func readScript(src string) *scriptReader {
	r := &scriptReader{src: src, line: 1, lastLine: -2, bare: []byte(src)}
	for r.i < len(r.src) {
		if !r.comment() {
			r.code()
		}
	}
	return r
}

// scriptReader is scriptComments' place in the source.
type scriptReader struct {
	src string
	i   int
	// line is the line at i, lastLine the line the last comment ended on.
	line, lastLine int
	// before is the last character of code, which tells a regular expression
	// from a division; braces holds, for each open substitution of a template
	// literal, how many braces are open inside it.
	before byte
	braces []int
	out    [][]commentText
	// bare is src with its comments and literals overwritten by spaces, line
	// breaks kept, so that every bracket left in it is one of the code's; notes
	// are where the comments stand.
	bare  []byte
	notes []span
}

// span is the bytes of a source from from up to, not including, to.
type span struct{ from, to int }

// blank overwrites src's bytes from from up to to in bare.
func (r *scriptReader) blank(from, to int) {
	for i := from; i < to && i < len(r.bare); i++ {
		if r.bare[i] != '\n' {
			r.bare[i] = ' '
		}
	}
}

// comment reads the comment that starts at i, and reports whether one did.
func (r *scriptReader) comment() bool {
	rest := r.src[r.i:]
	var n int
	switch {
	case strings.HasPrefix(rest, "//"):
		if n = strings.IndexByte(rest, '\n'); n < 0 {
			n = len(rest)
		}
	case strings.HasPrefix(rest, "/*"):
		if n = strings.Index(rest[2:], "*/"); n < 0 {
			n = len(rest)
		} else {
			n += 4
		}
	default:
		return false
	}
	r.add(rest[:n])
	r.notes = append(r.notes, span{r.i, r.i + n})
	r.blank(r.i, r.i+n)
	r.line += strings.Count(rest[:n], "\n")
	r.i += n
	return true
}

// add records a comment starting on the current line, in a new group unless it
// adjoins the last one.
func (r *scriptReader) add(text string) {
	if r.line > r.lastLine+1 {
		r.out = append(r.out, nil)
	}
	r.out[len(r.out)-1] = append(r.out[len(r.out)-1], commentText{r.line, text})
	r.lastLine = r.line + strings.Count(text, "\n")
}

// code reads the next character of code, and the whole of any literal it opens.
func (r *scriptReader) code() {
	c := r.src[r.i]
	r.i++
	switch c {
	case '\n':
		r.line++
	case ' ', '\t', '\r':
	case '"', '\'':
		r.skip(c)
		r.before = c
	case '`':
		r.template()
	case '/':
		r.slash()
	case '{':
		r.openBrace()
	case '}':
		r.closeBrace()
	default:
		r.before = c
	}
}

// skip moves past a literal closed by end, and reports whether it opened a
// template substitution instead.
func (r *scriptReader) skip(end byte) bool {
	from, class := r.i, false
	defer func() { r.blank(from, r.i) }()
	for ; r.i < len(r.src); r.i++ {
		switch c := r.src[r.i]; {
		case c == '\\':
			r.i++
		case c == '\n':
			r.line++
		case end == '/' && c == '[':
			class = true
		case end == '/' && c == ']':
			class = false
		case end == '`' && strings.HasPrefix(r.src[r.i:], "${"):
			r.i += 2
			return true
		case c == end && !class:
			r.i++
			return false
		}
	}
	return false
}

// template reads template literal text up to its end or its next substitution.
func (r *scriptReader) template() {
	if r.skip('`') {
		r.braces = append(r.braces, 0)
		r.before = '{'
	} else {
		r.before = '`'
	}
}

// slash reads what follows a `/` that opens no comment: a regular expression
// literal, or nothing after a division.
func (r *scriptReader) slash() {
	code := strings.TrimRight(r.src[:r.i-1], " \t")
	if r.before == 0 || strings.IndexByte("(,=:[!&|?{};+-*%<>~^", r.before) >= 0 || strings.HasSuffix(code, "return") {
		r.skip('/')
	}
	r.before = '/'
}

// openBrace counts a brace opened inside a template substitution.
func (r *scriptReader) openBrace() {
	if n := len(r.braces); n > 0 {
		r.braces[n-1]++
	}
	r.before = '{'
}

// closeBrace closes a brace, going back to the template literal when it ends a
// substitution.
func (r *scriptReader) closeBrace() {
	if n := len(r.braces); n > 0 {
		if r.braces[n-1] == 0 {
			r.braces = r.braces[:n-1]
			r.blank(r.i-1, r.i)
			r.template()
			return
		}
		r.braces[n-1]--
	}
	r.before = '}'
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
