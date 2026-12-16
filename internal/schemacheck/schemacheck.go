// Package schemacheck judges a decoded document against the subset of JSON
// Schema the release's schemas use (DEC-INSTALLATION-CONFIG-STRICT-YAML): type,
// properties, additionalProperties, required, items, enum, bounds, pattern and
// local $defs references. It exists so a test can hold the published schema in
// step with what the system accepts without a dependency; nothing in the
// artefact runs it.
package schemacheck

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
)

// Schema is a decoded schema document.
type Schema map[string]any

// Parse decodes a schema document.
func Parse(b []byte) (Schema, error) {
	var s Schema
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	return s, nil
}

// Validate returns each way doc, as the YAML or JSON decoders give it (maps
// with string keys, slices, strings, numbers, booleans), departs from the
// schema, each with the path of the item.
func (s Schema) Validate(doc any) []string {
	var out []string
	s.check(map[string]any(s), doc, "", &out)
	return out
}

// Properties are the names a schema node at path admits as properties; path
// is a list of property names, with "[]" for an array's items.
func (s Schema) Properties(path ...string) ([]string, error) {
	n, err := s.at(path)
	if err != nil {
		return nil, err
	}
	props, _ := n["properties"].(map[string]any)
	names := make([]string, 0, len(props))
	for k := range props {
		names = append(names, k)
	}
	slices.Sort(names)
	return names, nil
}

func (s Schema) at(path []string) (map[string]any, error) {
	n := map[string]any(s)
	for _, p := range path {
		n = s.resolve(n)
		if p == "[]" {
			items, ok := n["items"].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("schema has no items at %q", strings.Join(path, "."))
			}
			n = items
			continue
		}
		props, _ := n["properties"].(map[string]any)
		next, ok := props[p].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("schema has no property %q on the way to %q", p, strings.Join(path, "."))
		}
		n = next
	}
	return s.resolve(n), nil
}

func (s Schema) resolve(n map[string]any) map[string]any {
	ref, ok := n["$ref"].(string)
	if !ok {
		return n
	}
	name := strings.TrimPrefix(ref, "#/$defs/")
	defs, _ := s["$defs"].(map[string]any)
	if d, ok := defs[name].(map[string]any); ok {
		return d
	}
	return n
}

func number(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint64:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

func (s Schema) check(n map[string]any, v any, path string, out *[]string) {
	n = s.resolve(n)
	bad := func(format string, a ...any) { *out = append(*out, path+": "+fmt.Sprintf(format, a...)) }
	if enum, ok := n["enum"].([]any); ok {
		if !slices.ContainsFunc(enum, func(e any) bool { return e == v }) {
			bad("%v is not one of %v", v, enum)
		}
		return
	}
	switch t, _ := n["type"].(string); t {
	case "object":
		s.checkObject(n, v, path, out, bad)
	case "array":
		s.checkArray(n, v, path, out, bad)
	case "string":
		checkString(n, v, bad)
	case "boolean":
		if _, ok := v.(bool); !ok {
			bad("must be true or false")
		}
	case "integer", "number":
		checkNumber(n, t, v, bad)
	}
}

func (s Schema) checkObject(n map[string]any, v any, path string, out *[]string, bad func(string, ...any)) {
	m, ok := v.(map[string]any)
	if !ok {
		bad("must be an object")
		return
	}
	props, _ := n["properties"].(map[string]any)
	for _, r := range anyStrings(n["required"]) {
		if _, ok := m[r]; !ok {
			bad("%s is required", r)
		}
	}
	if min, ok := number(n["minProperties"]); ok && float64(len(m)) < min {
		bad("needs at least %v properties", min)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		sub, known := props[k].(map[string]any)
		if !known {
			switch ap := n["additionalProperties"].(type) {
			case map[string]any:
				sub, known = ap, true
			case bool:
				if !ap {
					bad("%s is not an item the schema admits", k)
				}
			}
		}
		if known {
			s.check(sub, m[k], path+"."+k, out)
		}
	}
}

func (s Schema) checkArray(n map[string]any, v any, path string, out *[]string, bad func(string, ...any)) {
	a, ok := v.([]any)
	if !ok {
		bad("must be a list")
		return
	}
	if min, ok := number(n["minItems"]); ok && float64(len(a)) < min {
		bad("needs at least %v items", min)
	}
	if items, ok := n["items"].(map[string]any); ok {
		for i, e := range a {
			s.check(items, e, fmt.Sprintf("%s[%d]", path, i), out)
		}
	}
}

func checkString(n map[string]any, v any, bad func(string, ...any)) {
	str, ok := v.(string)
	if !ok {
		bad("must be text")
		return
	}
	if min, ok := number(n["minLength"]); ok && float64(len(str)) < min {
		bad("is too short")
	}
	if p, ok := n["pattern"].(string); ok && !regexp.MustCompile(p).MatchString(str) {
		bad("%q does not match %s", str, p)
	}
}

func checkNumber(n map[string]any, t string, v any, bad func(string, ...any)) {
	x, ok := number(v)
	if !ok || math.IsNaN(x) {
		bad("must be a number")
		return
	}
	if t == "integer" && x != math.Trunc(x) {
		bad("must be a whole number")
	}
	if lo, ok := number(n["minimum"]); ok && x < lo {
		bad("%v is below %v", x, lo)
	}
	if lo, ok := number(n["exclusiveMinimum"]); ok && x <= lo {
		bad("%v is not above %v", x, lo)
	}
	if hi, ok := number(n["maximum"]); ok && x > hi {
		bad("%v is above %v", x, hi)
	}
}

func anyStrings(v any) []string {
	a, _ := v.([]any)
	out := make([]string, 0, len(a))
	for _, e := range a {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
