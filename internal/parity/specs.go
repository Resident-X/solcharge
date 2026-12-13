package parity

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// DivergencesFile is the decision that lists the intentional divergences,
// relative to the repository root. The parity checks read it directly, never
// through the graph tool.
const DivergencesFile = "specs/decisions/DEC-PREDECESSOR-DIVERGENCES.req.yaml"

// RepoRoot finds the repository root: the nearest directory, from the working
// directory up, that holds go.mod.
func RepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod above the working directory")
		}
		dir = parent
	}
}

// A listed divergence is a list item in the decision's text that opens with
// its key in backquotes, for example "- `grid-budget-dropped`: ...".
var divergenceKey = regexp.MustCompile("(?m)^\\s*- `([a-z0-9][a-z0-9-]*)`:")

// topLevelKey opens a top-level field of a graph file, such as "rationale:".
var topLevelKey = regexp.MustCompile(`^[a-z_]+:`)

// decisionText returns the decision's text field: the lines after "text:" up
// to the next top-level field. Keys elsewhere in the file (its rationale or
// options) are not listed divergences.
func decisionText(file string) string {
	var b strings.Builder
	in := false
	for _, line := range strings.Split(file, "\n") {
		if topLevelKey.MatchString(line) {
			in = strings.HasPrefix(line, "text:")
		}
		if in {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// ParseDivergences returns the keys a DEC-PREDECESSOR-DIVERGENCES file lists
// in its text.
func ParseDivergences(file string) map[string]bool {
	keys := map[string]bool{}
	for _, m := range divergenceKey.FindAllStringSubmatch(decisionText(file), -1) {
		keys[m[1]] = true
	}
	return keys
}

// ListedDivergences reads the keys DEC-PREDECESSOR-DIVERGENCES lists from the
// repository's graph files.
func ListedDivergences() (map[string]bool, error) {
	root, err := RepoRoot()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(root, DivergencesFile)
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if _, err := parseGraphFile(path, string(b)); err != nil {
		return nil, err
	}
	keys := ParseDivergences(string(b))
	if len(keys) == 0 {
		return nil, fmt.Errorf("%s lists no divergence keys", DivergencesFile)
	}
	return keys, nil
}

// NodeExists reports whether the graph holds a node with the given id: a file
// specs/<kind>/<id>.req.yaml whose id field is that id. A file in a layout the
// reader does not recognise is an error naming it, never a missing node.
func NodeExists(root, id string) (bool, error) {
	matches, err := filepath.Glob(filepath.Join(root, "specs", "*", id+".req.yaml"))
	if err != nil {
		return false, err
	}
	for _, m := range matches {
		b, err := os.ReadFile(m)
		if err != nil {
			return false, err
		}
		g, err := parseGraphFile(m, string(b))
		if err != nil {
			return false, err
		}
		if g.id == id {
			return true, nil
		}
	}
	return false, nil
}

// graphFile holds the fields of a graph file that the delivered rule reads.
type graphFile struct {
	id, typ, category, status, result string
	links                             []graphLink
}

type graphLink struct{ target, typ string }

// GraphFileLayout is the layout of a graph file the parity readers recognise,
// as named in the error for a file in any other layout. The parity checks
// read the graph's files directly, never through the graph tool
// (DEC-REBUILD-WITH-PREDECESSOR-PARITY), so a change in how the files are
// written fails by name rather than yielding an empty or partial list
// (PER-MAINTAINER-001.C2).
const GraphFileLayout = "a block-style YAML mapping: every non-blank line either a top-level \"key:\" " +
	"at the start of the line or indented with spaces; a top-level \"id:\" first that equals the file name " +
	"without .req.yaml; a top-level \"type:\"; a \"links:\" block, where present, that is a block sequence whose " +
	"items each carry \"target:\" and \"type:\"; a decision's \"text:\" a \"|\" block scalar; " +
	"no flow style, document separator or tab indentation"

// layoutError names the file, what in it the readers do not recognise, and
// the layout they expect.
func layoutError(path string, line int, what string) error {
	at := path
	if line > 0 {
		at = fmt.Sprintf("%s:%d", path, line)
	}
	return fmt.Errorf("%s: unrecognised graph-file layout: %s; expected %s", at, what, GraphFileLayout)
}

// parseGraphFile reads the graph file at path, whose content is file: its
// top-level id, type, category, status and result, and the target and type
// of each item of its links list. A file in any layout but [GraphFileLayout]
// is an error naming the file and that layout.
func parseGraphFile(path, file string) (graphFile, error) {
	var g graphFile
	stem := strings.TrimSuffix(filepath.Base(path), ".req.yaml")
	inLinks, sawID, text := false, false, ""
	// closeLink checks the links item that ends before line n.
	closeLink := func(n int) error {
		if l := len(g.links) - 1; inLinks && l >= 0 && (g.links[l].target == "" || g.links[l].typ == "") {
			return layoutError(path, n, "a links item without both target and type")
		}
		return nil
	}
	lines := strings.Split(file, "\n")
	for i, line := range lines {
		n := i + 1
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "":
			continue
		case strings.HasPrefix(line, "---") || strings.HasPrefix(line, "..."):
			return g, layoutError(path, n, "a document separator")
		case strings.ContainsRune(line[:len(line)-len(strings.TrimLeft(line, " \t"))], '\t'):
			return g, layoutError(path, n, "tab indentation")
		case line[0] != ' ' && !topLevelKey.MatchString(line):
			return g, layoutError(path, n, fmt.Sprintf("a line %q that is neither a top-level key nor indented", trimmed))
		}
		if topLevelKey.MatchString(line) {
			if err := closeLink(n); err != nil {
				return g, err
			}
			key, raw, _ := strings.Cut(line, ":")
			raw = strings.TrimSpace(raw)
			if strings.HasPrefix(raw, "[") || strings.HasPrefix(raw, "{") {
				return g, layoutError(path, n, fmt.Sprintf("flow style in %q", key))
			}
			if key == "links" && raw != "" {
				return g, layoutError(path, n, "a links value on its own line, not a block sequence")
			}
			if key == "id" && !sawID {
				sawID = true
				if v := strings.Trim(raw, `"'`); v != stem {
					return g, layoutError(path, n, fmt.Sprintf("its first id %q is not its file name %q", v, stem))
				}
			}
			val := strings.Trim(raw, `"'`)
			inLinks = key == "links"
			switch key {
			case "id":
				g.id = val
			case "type":
				g.typ = val
			case "category":
				g.category = val
			case "status":
				g.status = val
			case "result":
				g.result = val
			case "text":
				text = raw
			}
			continue
		}
		if !inLinks {
			continue
		}
		field := trimmed
		if item, ok := strings.CutPrefix(field, "- "); ok {
			if err := closeLink(n); err != nil {
				return g, err
			}
			if strings.HasPrefix(item, "{") || strings.HasPrefix(item, "[") {
				return g, layoutError(path, n, "flow style in a links item")
			}
			g.links = append(g.links, graphLink{})
			field = item
		}
		if len(g.links) == 0 {
			return g, layoutError(path, n, "a links block that is not a block sequence")
		}
		key, raw, ok := strings.Cut(field, ":")
		if !ok {
			return g, layoutError(path, n, fmt.Sprintf("a links line %q that is not a key", trimmed))
		}
		raw = strings.TrimSpace(raw)
		if strings.HasPrefix(raw, "[") || strings.HasPrefix(raw, "{") {
			return g, layoutError(path, n, "flow style in a links item")
		}
		val := strings.Trim(raw, `"'`)
		switch strings.TrimSpace(key) {
		case "target":
			g.links[len(g.links)-1].target = val
		case "type":
			g.links[len(g.links)-1].typ = val
		}
	}
	if err := closeLink(len(lines)); err != nil {
		return g, err
	}
	switch {
	case !sawID:
		return g, layoutError(path, 0, "no top-level id")
	case g.typ == "":
		return g, layoutError(path, 0, "no top-level type")
	case g.typ == "decision" && !strings.HasPrefix(text, "|"):
		return g, layoutError(path, 0, "a decision whose text is not a \"|\" block scalar")
	}
	return g, nil
}

// DeliveredSolutions reads the graph's files under root/specs once and
// returns a check that resolves an owner to the solution it names and
// reports whether the graph records that solution as delivered: it is an
// active solution with at least one active criterion, and every one of its
// active criteria is satisfied by an active evidence file whose result is
// pass. A file in a layout the reader does not recognise is an error naming
// it, never a node left out. An owner that is a criterion node resolves to
// its parent through that criterion file's own criterion-of link, never
// through its id. Any other owner, a task or a task criterion among them,
// names no delivered solution.
func DeliveredSolutions(root string) (func(owner string) (solution string, delivered bool), error) {
	files, err := filepath.Glob(filepath.Join(root, "specs", "*", "*.req.yaml"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no graph files under %s", filepath.Join(root, "specs"))
	}
	solutions := map[string]bool{}
	parent := map[string]string{}     // criterion -> the node its criterion-of link names, whatever its status
	criteria := map[string][]string{} // solution -> its active criteria
	satisfied := map[string]bool{}    // criteria an active, passing evidence file satisfies
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		g, err := parseGraphFile(f, string(b))
		if err != nil {
			return nil, err
		}
		if g.typ == "criterion" {
			for _, l := range g.links {
				if l.typ == "criterion-of" {
					parent[g.id] = l.target
				}
			}
		}
		if g.status != "active" {
			continue
		}
		switch {
		case g.typ == "deliverable" && g.category == "solution":
			solutions[g.id] = true
		case g.typ == "criterion":
			if of, ok := parent[g.id]; ok {
				criteria[of] = append(criteria[of], g.id)
			}
		case g.typ == "evidence" && g.result == "pass":
			for _, l := range g.links {
				if l.typ == "satisfies" {
					satisfied[l.target] = true
				}
			}
		}
	}
	return func(owner string) (string, bool) {
		id := owner
		if of, ok := parent[owner]; ok {
			id = of
		}
		if !solutions[id] || len(criteria[id]) == 0 {
			return "", false
		}
		for _, c := range criteria[id] {
			if !satisfied[c] {
				return "", false
			}
		}
		return id, true
	}, nil
}
