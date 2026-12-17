package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// RawDigest is the digest of the raw bytes of the configuration file the
// installation was read from and of each profile file it names, credentials
// included, so an edit to any value changes it. It is for comparison in
// memory only and is never kept (DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH,
// DEC-STATE-HOLDS-NO-CREDENTIALS). It is empty for an installation not read
// from a file's bytes.
func (in *Installation) RawDigest() string { return in.rawDigest }

// rawDigestOf is the digest of the configuration bytes b and of the profile
// files' bytes by profile name.
func rawDigestOf(b []byte, profiles map[string][]byte) string {
	h := sha256.New()
	sum := sha256.Sum256(b)
	h.Write(sum[:])
	names := make([]string, 0, len(profiles))
	for n := range profiles {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		s := sha256.Sum256(profiles[n])
		h.Write([]byte("\x00profile\x00" + n + "\x00"))
		h.Write(s[:])
	}
	return "raw:" + hex.EncodeToString(h.Sum(nil))
}

// ReadRaw reads the configuration file at path and each profile file it names
// as bytes, whether or not they are valid, and gives the configuration's bytes
// with the digest [Installation.RawDigest] would give for them. A file that
// cannot be read, or a profile it names that cannot, is an error.
func ReadRaw(path string) ([]byte, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, "", fmt.Errorf("cannot read the configuration file: %w", err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return b, "", fmt.Errorf("the configuration file is not readable as YAML: %w", err)
	}
	profiles := map[string][]byte{}
	if len(doc.Content) > 0 && doc.Content[0].Kind == yaml.MappingNode {
		top := doc.Content[0]
		for i := 0; i+1 < len(top.Content); i += 2 {
			if top.Content[i].Value != "profiles" || top.Content[i+1].Kind != yaml.MappingNode {
				continue
			}
			ps := top.Content[i+1]
			for j := 0; j+1 < len(ps.Content); j += 2 {
				name, v := ps.Content[j].Value, ps.Content[j+1]
				full, problem := resolveProfilePath(filepath.Dir(path), v.Value)
				if problem != "" {
					return b, "", errors.New(problem)
				}
				pb, err := os.ReadFile(full)
				if err != nil {
					return b, "", fmt.Errorf("cannot read the profile file %s: %w", v.Value, errors.Unwrap(err))
				}
				profiles[name] = pb
			}
		}
	}
	return b, rawDigestOf(b, profiles), nil
}

// Edit sets one key of a load's entry to a value written as the file writes it.
type Edit struct {
	Key, Value string
}

// RewriteLoadEntry gives b with the named load's entry changed by the edits
// and every other byte as it was, comments included: the value of a key the
// entry states is replaced where it stands, and a key it does not state is
// added as one line at the entry's indentation. An entry written in a form
// that cannot be rewritten that way (flow style, an anchor or alias, a value
// that is quoted or spans lines) is refused, naming why
// (DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH).
func RewriteLoadEntry(b []byte, load string, edits []Edit) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("the configuration is not readable as YAML: %w", err)
	}
	entry := findEntry(&doc, load)
	if entry == nil {
		return nil, fmt.Errorf("the configuration has no load %s", load)
	}
	switch {
	case entry.Style&yaml.FlowStyle != 0:
		return nil, fmt.Errorf("the entry of load %s is written in flow style ({...}), which cannot be rewritten line by line", load)
	case entry.Anchor != "" || entry.Kind == yaml.AliasNode:
		return nil, fmt.Errorf("the entry of load %s is an anchor or alias, which cannot be rewritten without changing what shares it", load)
	}
	starts := lineStarts(b)
	var splices []splice
	insertAfterLine := -1
	for _, e := range edits {
		sp, replaced, err := planEdit(b, starts, entry, load, e, &insertAfterLine)
		if err != nil {
			return nil, err
		}
		if replaced {
			splices = append(splices, sp)
		}
	}
	if insertAfterLine > 0 {
		splices = append(splices, insertSplice(b, starts, entry, edits, insertAfterLine))
	}
	out := applySplices(b, splices)
	if err := verifyRewrite(out, load, edits); err != nil {
		return nil, err
	}
	return out, nil
}

// splice replaces b[at:end] with text.
type splice struct {
	at, end int
	text    string
}

// planEdit is the in-place replacement for one edit of a key the entry states
// (replaced true), or notes in insertAfterLine where a key it does not state
// is to be added.
func planEdit(b []byte, starts []int, entry *yaml.Node, load string, e Edit, insertAfterLine *int) (sp splice, replaced bool, err error) {
	var kn, vn *yaml.Node
	for i := 0; i+1 < len(entry.Content); i += 2 {
		if entry.Content[i].Value == e.Key {
			kn, vn = entry.Content[i], entry.Content[i+1]
			break
		}
	}
	if kn == nil {
		if *insertAfterLine < 0 {
			first, v := entry.Content[0], entry.Content[1]
			if v.Kind != yaml.ScalarNode || v.Line != first.Line || strings.Contains(v.Value, "\n") || v.Anchor != "" {
				return sp, false, fmt.Errorf("%s is not in the entry of load %s, and its first item is not a one-line value after which a line can be added", e.Key, load)
			}
			*insertAfterLine = first.Line
		}
		return sp, false, nil
	}
	if vn.Kind != yaml.ScalarNode || vn.Anchor != "" || vn.Style != 0 || strings.Contains(vn.Value, "\n") {
		return sp, false, fmt.Errorf("%s in the entry of load %s is not a plain one-line value (it is quoted, shared by an anchor or spans lines), which cannot be rewritten in place", e.Key, load)
	}
	at, ok := offsetOf(b, starts, vn.Line, vn.Column)
	if !ok || !bytes.HasPrefix(b[at:], []byte(vn.Value)) {
		return sp, false, fmt.Errorf("%s in the entry of load %s cannot be located in the file to rewrite", e.Key, load)
	}
	return splice{at: at, end: at + len(vn.Value), text: e.Value}, true, nil
}

// insertSplice adds, after the entry's first line, one line for each edited
// key the entry does not state, at the entry's indentation.
func insertSplice(b []byte, starts []int, entry *yaml.Node, edits []Edit, insertAfterLine int) splice {
	indent := strings.Repeat(" ", entry.Content[0].Column-1)
	lineEnd := len(b)
	if insertAfterLine < len(starts) {
		lineEnd = starts[insertAfterLine] // the start of the next line
	}
	var sb strings.Builder
	nl := "\n"
	if lineEnd > 1 && b[lineEnd-1] == '\n' && b[lineEnd-2] == '\r' {
		nl = "\r\n"
	}
	hasNL := lineEnd > 0 && b[lineEnd-1] == '\n'
	if !hasNL {
		sb.WriteString(nl)
	}
	for _, e := range edits {
		if keyAbsent(entry, e.Key) {
			sb.WriteString(indent + e.Key + ": " + e.Value)
			sb.WriteString(nl)
		}
	}
	out := sb.String()
	if !hasNL {
		out = strings.TrimSuffix(out, nl)
	}
	return splice{at: lineEnd, end: lineEnd, text: out}
}

// applySplices is b with the splices applied, last position first.
func applySplices(b []byte, splices []splice) []byte {
	slices.SortFunc(splices, func(a, b splice) int { return b.at - a.at })
	out := slices.Clone(b)
	for _, s := range splices {
		out = append(out[:s.at], append([]byte(s.text), out[s.end:]...)...)
	}
	return out
}

// verifyRewrite checks the result says what was asked: each key reads back as
// its value.
func verifyRewrite(out []byte, load string, edits []Edit) error {
	var back yaml.Node
	if err := yaml.Unmarshal(out, &back); err != nil {
		return fmt.Errorf("the rewritten entry of load %s is not readable as YAML: %w", load, err)
	}
	e2 := findEntry(&back, load)
	for _, e := range edits {
		if keyAbsent(e2, e.Key) || scalarOf(e2, e.Key) != e.Value {
			return fmt.Errorf("the rewritten entry of load %s does not read back %s as %s", load, e.Key, e.Value)
		}
	}
	return nil
}

func keyAbsent(entry *yaml.Node, key string) bool {
	if entry == nil {
		return true
	}
	for i := 0; i+1 < len(entry.Content); i += 2 {
		if entry.Content[i].Value == key {
			return false
		}
	}
	return true
}

func scalarOf(entry *yaml.Node, key string) string {
	for i := 0; i+1 < len(entry.Content); i += 2 {
		if entry.Content[i].Value == key {
			return entry.Content[i+1].Value
		}
	}
	return ""
}

// findEntry is the mapping of the named load in the document's loads list.
func findEntry(doc *yaml.Node, load string) *yaml.Node {
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	top := doc.Content[0]
	for i := 0; i+1 < len(top.Content); i += 2 {
		if top.Content[i].Value != "loads" || top.Content[i+1].Kind != yaml.SequenceNode {
			continue
		}
		for _, item := range top.Content[i+1].Content {
			if item.Kind == yaml.AliasNode && item.Alias != nil {
				item = item.Alias
			}
			if item.Kind != yaml.MappingNode {
				continue
			}
			for j := 0; j+1 < len(item.Content); j += 2 {
				if item.Content[j].Value == "name" && item.Content[j+1].Value == load {
					return item
				}
			}
		}
	}
	return nil
}

// lineStarts are the byte offsets at which each line of b starts, line 1
// first.
func lineStarts(b []byte) []int {
	starts := []int{0}
	for i, c := range b {
		if c == '\n' && i+1 < len(b) {
			starts = append(starts, i+1)
		}
	}
	return starts
}

// offsetOf is the byte offset of the 1-based line and column (counted in
// characters) of b.
func offsetOf(b []byte, starts []int, line, col int) (int, bool) {
	if line < 1 || line > len(starts) || col < 1 {
		return 0, false
	}
	at := starts[line-1]
	for i := 1; i < col; i++ {
		if at >= len(b) {
			return 0, false
		}
		_, n := utf8.DecodeRune(b[at:])
		at += n
	}
	return at, true
}
