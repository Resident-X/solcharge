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
	b, err := os.ReadFile(filepath.Join(root, DivergencesFile))
	if err != nil {
		return nil, err
	}
	keys := ParseDivergences(string(b))
	if len(keys) == 0 {
		return nil, fmt.Errorf("%s lists no divergence keys", DivergencesFile)
	}
	return keys, nil
}

// NodeExists reports whether the graph holds a node with the given id: a file
// specs/<kind>/<id>.req.yaml whose id field is that id.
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
		for _, line := range strings.Split(string(b), "\n") {
			if strings.TrimSpace(line) == "id: "+id {
				return true, nil
			}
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

// parseGraphFile reads a graph file's top-level id, type, category, status
// and result, and the target and type of each item of its links list.
func parseGraphFile(file string) graphFile {
	var g graphFile
	inLinks := false
	for _, line := range strings.Split(file, "\n") {
		if topLevelKey.MatchString(line) {
			key, val, _ := strings.Cut(line, ":")
			val = strings.Trim(strings.TrimSpace(val), `"'`)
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
			}
			continue
		}
		if !inLinks {
			continue
		}
		field := strings.TrimSpace(line)
		if item, ok := strings.CutPrefix(field, "- "); ok {
			g.links = append(g.links, graphLink{})
			field = item
		}
		if len(g.links) == 0 {
			continue
		}
		key, val, ok := strings.Cut(field, ":")
		if !ok {
			continue
		}
		val = strings.Trim(strings.TrimSpace(val), `"'`)
		switch strings.TrimSpace(key) {
		case "target":
			g.links[len(g.links)-1].target = val
		case "type":
			g.links[len(g.links)-1].typ = val
		}
	}
	return g
}

// DeliveredSolutions reads the graph's files under root/specs once and
// returns a check that resolves an owner to the solution it names and
// reports whether the graph records that solution as delivered: it is an
// active solution with at least one active criterion, and every one of its
// active criteria is satisfied by an active evidence file whose result is
// pass. An owner that is a criterion node resolves to its parent through
// that criterion file's own criterion-of link, never through its id. Any
// other owner, a task or a task criterion among them, names no delivered
// solution.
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
		g := parseGraphFile(string(b))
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
