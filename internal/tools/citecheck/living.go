package citecheck

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// livingCitation matches, in a comment, an ID of the living categories a
// comment may cite (requirement, obligation, persona, journey, decision and
// definition, with or without a criterion suffix), or a bare criterion suffix
// that continues the full ID before it (DEC-CODE-CITES-LIVING-NODES).
// Its prefixes are disjoint from the delivery-chain ones, so no citation is
// reported by both checks.
var livingCitation = regexp.MustCompile(`\b(?:REQ|OBL|PER|JRN|DEC|DEF)-[A-Z0-9]+(?:[-_.][A-Z0-9]+)*|\.C[0-9]+\b`)

// criterionSuffix is the trailing criterion part of a full ID.
var criterionSuffix = regexp.MustCompile(`\.C[0-9]+$`)

// citeLiving is the hint each finding gives (PER-MAINTAINER-001.C7).
const citeLiving = "cite the replacement, or raise the gap in the graph"

// graphNode is the part of a graph node file the citation check reads: its
// status, the parent a criterion names through its criterion-of link, and the
// nodes it supersedes.
type graphNode struct {
	id, typ, status string
	parent          string
	supersedes      []string
	derivesFrom     []string
}

// graph holds every node of the requirement graph by ID.
type graph map[string]*graphNode

// readGraph reads every node file (*.req.yaml) under specs, in process, so the
// toolchain's test cache re-runs a test that calls it whenever a graph file
// changes (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY). Other files, such as the
// document file, are not nodes and are skipped. A node file with no id or no
// status, two files with one id, or a graph with no active node is an error.
func readGraph(specs string) (graph, error) {
	g := graph{}
	err := filepath.WalkDir(specs, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".req.yaml") {
			return nil
		}
		n, err := readNode(p)
		if err != nil {
			return err
		}
		if _, ok := g[n.id]; ok {
			return fmt.Errorf("%s: id %s is already held by another node file", p, n.id)
		}
		g[n.id] = n
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, n := range g {
		if n.status == "active" {
			return g, nil
		}
	}
	return nil, fmt.Errorf("%s: no active node found: the graph read is vacuous", specs)
}

// readNode reads the top-level id, type and status of one node file and the
// target and type of each entry of its top-level links list.
func readNode(p string) (*graphNode, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read only: a close cannot lose what was read
	n := &graphNode{}
	inLinks := false
	var target, kind string
	flush := func() {
		switch kind {
		case "criterion-of":
			n.parent = target
		case "supersedes":
			n.supersedes = append(n.supersedes, target)
		case "derives-from":
			n.derivesFrom = append(n.derivesFrom, target)
		}
		target, kind = "", ""
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if line[0] != ' ' && line[0] != '-' {
			if inLinks {
				flush()
			}
			key, val, _ := strings.Cut(line, ":")
			val = unquote(val)
			inLinks = key == "links"
			switch key {
			case "id":
				n.id = val
			case "type":
				n.typ = val
			case "status":
				n.status = val
			}
			continue
		}
		if !inLinks {
			continue
		}
		field := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(field, "- "); ok {
			flush()
			field = rest
		}
		key, val, _ := strings.Cut(field, ":")
		switch key {
		case "target":
			target = unquote(val)
		case "type":
			kind = unquote(val)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	if inLinks {
		flush()
	}
	if n.id == "" {
		return nil, fmt.Errorf("%s: node file has no id", p)
	}
	if n.status == "" {
		return nil, fmt.Errorf("%s: node file %s has no status", p, n.id)
	}
	if n.typ == "criterion" && n.parent == "" {
		return nil, fmt.Errorf("%s: criterion %s has no criterion-of link", p, n.id)
	}
	return n, nil
}

func unquote(v string) string {
	return strings.Trim(strings.TrimSpace(v), `"'`)
}

// replacements lists the active nodes that hold a supersedes link to id.
func (g graph) replacements(id string) []string {
	var out []string
	for _, n := range g {
		if n.status != "active" {
			continue
		}
		for _, s := range n.supersedes {
			if s == id {
				out = append(out, n.id)
			}
		}
	}
	sort.Strings(out)
	return out
}

// notInForce says why id is not an active node of the graph, or returns ""
// when it is. A criterion is in force only when its parent, found through its
// own criterion-of link, is in force too.
func (g graph) notInForce(id string) string {
	n, ok := g[id]
	if !ok {
		return "missing from the graph"
	}
	if n.status != "active" {
		why := n.status
		if r := g.replacements(id); len(r) > 0 {
			return why + ", replaced by " + strings.Join(r, ", ")
		}
		return why + ", no replacement recorded"
	}
	if n.typ == "criterion" {
		if why := g.notInForce(n.parent); why != "" {
			return "its parent " + n.parent + " is " + why
		}
	}
	return ""
}

// staleCitations reports every living ID cited in a comment of the parsed file
// that is not an active node of g, as file:line, the ID, why it is not in
// force and the hint (PER-MAINTAINER-001.C7). A bare criterion suffix is
// checked as a criterion of the full ID before it in the same comment group;
// one with no full ID before it is not a citation.
func staleCitations(fset *token.FileSet, rel string, f *ast.File, g graph) []string {
	return staleIn(rel, goComments(fset, f), g)
}

// staleIn is staleCitations over comments from any language.
func staleIn(rel string, groups [][]commentText, g graph) []string {
	var out []string
	for _, cg := range groups {
		prev := ""
		for _, c := range cg {
			for _, loc := range livingCitation.FindAllStringIndex(c.text, -1) {
				id := c.text[loc[0]:loc[1]]
				if strings.HasPrefix(id, ".") {
					if prev == "" || (loc[0] > 0 && isIDByte(c.text[loc[0]-1])) {
						continue
					}
					id = criterionSuffix.ReplaceAllString(prev, "") + id
				} else {
					prev = id
				}
				if why := g.notInForce(id); why != "" {
					line := c.line + strings.Count(c.text[:loc[0]], "\n")
					out = append(out, fmt.Sprintf("%s:%d: comment cites %s: %s; %s", rel, line, id, why, citeLiving))
				}
			}
		}
	}
	return out
}

func isIDByte(b byte) bool {
	return b == '-' || b == '_' || b == '.' || b >= '0' && b <= '9' || b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z'
}
