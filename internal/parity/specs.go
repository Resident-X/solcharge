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
