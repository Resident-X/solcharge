package config

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Problem is one problem found in a configuration file, named by its place in
// the file: the line and column, and the dotted path of the item.
type Problem struct {
	// File is the profile file the problem is in; empty for the
	// configuration file itself.
	File         string
	Line, Column int
	Path         string
	Message      string
	// Owner is the problem as an owner changing the standing policy is told
	// it, where Message names a configuration key; empty where Message serves
	// (OBL-USABILITY-001.C1).
	Owner string
}

// String is the problem as one line of the report: its place in the file and
// the problem in plain words.
func (p Problem) String() string {
	place := fmt.Sprintf("line %d, column %d", p.Line, p.Column)
	if p.Path == "" {
		return place + ": " + p.Message
	}
	return place + ": " + p.Path + ": " + p.Message
}

// Report is every problem found in one read of a file, in file order. A file
// with any problem is refused whole (DEC-INSTALLATION-CONFIG-STRICT-YAML).
type Report []Problem

// Error is the report, one problem per line.
func (r Report) Error() string {
	lines := make([]string, len(r))
	for i, p := range r {
		lines[i] = p.String()
		if p.File != "" {
			lines[i] = p.File + ": " + lines[i]
		}
	}
	return strings.Join(lines, "\n")
}

// reader collects problems while it walks the parsed node tree. Walking the
// tree, rather than decoding into types, lets one read find every unknown and
// repeated key together with every other problem (REQ-CONFIG-REFUSED-001.C1).
type reader struct {
	problems Report
}

func (r *reader) add(n *yaml.Node, path, format string, a ...any) {
	p := Problem{Path: path, Message: fmt.Sprintf(format, a...)}
	if n != nil {
		p.Line, p.Column = n.Line, n.Column
	}
	r.problems = append(r.problems, p)
}

// owner gives the problem just added its words for an owner changing the
// standing policy, whose document has no keys they need to know.
func (r *reader) owner(format string, a ...any) {
	r.problems[len(r.problems)-1].Owner = fmt.Sprintf(format, a...)
}

// clean reports whether no problem was found at any of the given paths or
// beneath them.
func (r *reader) clean(paths ...string) bool {
	for _, p := range r.problems {
		for _, q := range paths {
			if p.Path == q || strings.HasPrefix(p.Path, q+".") {
				return false
			}
		}
	}
	return true
}

func (r *reader) sorted() Report {
	sort.SliceStable(r.problems, func(i, j int) bool {
		a, b := r.problems[i], r.problems[j]
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Column != b.Column {
			return a.Column < b.Column
		}
		return a.Path < b.Path
	})
	return r.problems
}

// section is one mapping of the file whose keys are known. A section the file
// leaves out is read as empty, located at its parent, so every value it must
// set is still named.
type section struct {
	r    *reader
	at   *yaml.Node // where problems with the section itself are reported
	path string
	vals map[string]*yaml.Node
	keys map[string]*yaml.Node
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// section reads n as a mapping with the given keys. Every key it does not
// know and every repeated key is a problem; a repeated key's first value is
// kept so the rest of the file is still checked.
func (r *reader) section(n, parent *yaml.Node, path string, known []string) *section {
	s := &section{r: r, at: parent, path: path, vals: map[string]*yaml.Node{}, keys: map[string]*yaml.Node{}}
	if n == nil || n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
		return s
	}
	s.at = n
	if n.Kind != yaml.MappingNode {
		r.add(n, path, "must be a set of named items (key: value lines), not %s", describe(n))
		r.owner("must be a group of named values, not %s", describe(n))
		return s
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		name := k.Value
		switch {
		case !slices.Contains(known, name):
			r.add(k, join(path, name), "unknown item. The items allowed here are %s", strings.Join(known, ", "))
			r.owner("%q is not something that can be set here", name)
		case s.keys[name] != nil:
			r.add(k, join(path, name), "repeated. It is already set at line %d", s.keys[name].Line)
			r.owner("is given more than once")
		default:
			s.keys[name], s.vals[name] = k, v
		}
	}
	return s
}

// sub is the section under key.
func (s *section) sub(key string, known []string) *section {
	return s.r.section(s.vals[key], s.at, join(s.path, key), known)
}

func (s *section) has(key string) bool { return s.vals[key] != nil }

// missing reports a value the file must set.
func (s *section) missing(key, why string) {
	s.r.add(s.at, join(s.path, key), "missing: %s", why)
}

func describe(n *yaml.Node) string {
	switch n.Kind {
	case yaml.MappingNode:
		return "a set of named items"
	case yaml.SequenceNode:
		return "a list"
	default:
		return fmt.Sprintf("%q", n.Value)
	}
}

// number reads key as a finite number. ok is false when it is absent or
// unusable; an unusable one is reported.
func (s *section) number(key string) (float64, bool) {
	n := s.vals[key]
	if n == nil {
		return 0, false
	}
	if n.Kind != yaml.ScalarNode || n.Tag != "!!int" && n.Tag != "!!float" {
		s.r.add(n, join(s.path, key), "must be a number, not %s", describe(n))
		return 0, false
	}
	x, err := strconv.ParseFloat(strings.ReplaceAll(n.Value, "_", ""), 64)
	if err != nil || math.IsNaN(x) || math.IsInf(x, 0) {
		s.r.add(n, join(s.path, key), "must be a finite number, not %q", n.Value)
		return 0, false
	}
	return x, true
}

// atLeast reads key as a number no lower than lo (above lo when strict).
func (s *section) atLeast(key string, lo float64, strict bool) (float64, bool) {
	x, ok := s.number(key)
	if !ok {
		return 0, false
	}
	if x < lo || strict && x == lo {
		word := "at least"
		if strict {
			word = "above"
		}
		s.r.add(s.vals[key], join(s.path, key), "%v is out of range: it must be %s %v", x, word, lo)
		return 0, false
	}
	return x, true
}

// count reads key as a whole number above zero, or at least zero when zeroOK.
func (s *section) count(key string, zeroOK bool) (int, bool) {
	n := s.vals[key]
	if n == nil {
		return 0, false
	}
	if n.Kind != yaml.ScalarNode || n.Tag != "!!int" {
		s.r.add(n, join(s.path, key), "must be a whole number, not %s", describe(n))
		return 0, false
	}
	x, err := strconv.Atoi(strings.ReplaceAll(n.Value, "_", ""))
	if err != nil || x < 0 || x == 0 && !zeroOK {
		lo := "above 0"
		if zeroOK {
			lo = "of at least 0"
		}
		s.r.add(n, join(s.path, key), "%s is out of range: it must be a whole number %s", n.Value, lo)
		return 0, false
	}
	return x, true
}

// duration reads key as a length of time such as 90s or 5m, above zero, or
// at least zero when zeroOK.
func (s *section) duration(key string, zeroOK bool) (time.Duration, bool) {
	n := s.vals[key]
	if n == nil {
		return 0, false
	}
	d, err := time.ParseDuration(n.Value)
	if n.Kind != yaml.ScalarNode || n.Tag != "!!str" || err != nil {
		s.r.add(n, join(s.path, key), "must be a length of time with its unit, such as 90s or 5m, not %s", describe(n))
		return 0, false
	}
	if d < 0 || d == 0 && !zeroOK {
		want := "longer than 0s"
		if zeroOK {
			want = "0s or longer"
		}
		s.r.add(n, join(s.path, key), "%s is out of range: it must be %s", n.Value, want)
		return 0, false
	}
	return d, true
}

// text reads key as a non-empty piece of text.
func (s *section) text(key string) (string, bool) {
	n := s.vals[key]
	if n == nil {
		return "", false
	}
	if n.Kind != yaml.ScalarNode || n.Tag != "!!str" || strings.TrimSpace(n.Value) == "" {
		s.r.add(n, join(s.path, key), "must be a non-empty piece of text, not %s", describe(n))
		return "", false
	}
	return n.Value, true
}

// flag reads key as true or false.
func (s *section) flag(key string) (v, ok bool) {
	n := s.vals[key]
	if n == nil {
		return false, false
	}
	if n.Kind != yaml.ScalarNode || n.Tag != "!!bool" {
		s.r.add(n, join(s.path, key), "must be true or false, not %s", describe(n))
		return false, false
	}
	return strings.EqualFold(n.Value, "true"), true
}

// oneOf reads key as one of the given words.
func (s *section) oneOf(key string, words ...string) (string, bool) {
	v, ok := s.text(key)
	if !ok {
		return "", false
	}
	if !slices.Contains(words, v) {
		s.r.add(s.vals[key], join(s.path, key), "%q is not allowed. It must be one of %s", v, strings.Join(words, ", "))
		return "", false
	}
	return v, true
}
