package parity

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// deliveredInGraph reads the repository graph's delivered solutions and
// returns the check, every delivered solution, sorted, and the root.
func deliveredInGraph(t *testing.T) (func(string) (string, bool), []string, string) {
	t.Helper()
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	delivered, err := DeliveredSolutions(root)
	if err != nil {
		t.Fatal(err)
	}
	matches, err := filepath.Glob(filepath.Join(root, "specs", "solutions", "SOL-*.req.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range matches {
		id := strings.TrimSuffix(filepath.Base(m), ".req.yaml")
		if sol, ok := delivered(id); ok && sol == id { // a criterion resolves to its solution: list solutions only
			ids = append(ids, id)
		}
	}
	return delivered, ids, root
}

// criterionOf returns a criterion the repository graph's files record, through
// their own criterion-of link, as a criterion of solution.
func criterionOf(t *testing.T, root, solution string) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(root, "specs", "*", "*.req.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range matches {
		b, err := os.ReadFile(m)
		if err != nil {
			t.Fatal(err)
		}
		g, err := parseGraphFile(m, string(b))
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range g.links {
			if g.typ == "criterion" && l.typ == "criterion-of" && l.target == solution {
				return g.id
			}
		}
	}
	t.Fatalf("the graph records no criterion of %s", solution)
	return ""
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: no registry entry is pending on a
// solution the graph records as delivered.
func TestNoEntryPendingOnDeliveredSolution(t *testing.T) {
	delivered, ids, _ := deliveredInGraph(t)
	if len(ids) == 0 {
		t.Fatal("the graph records no solution as delivered: the delivered rule reads nothing")
	}
	for _, msg := range PendingOnDelivered(Registry, delivered) {
		t.Error(msg)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: an entry made pending on a delivered
// solution, or on a criterion of one, is refused, naming the predecessor test,
// the owner as written and the delivered solution; entries pending on an
// undelivered solution or on a task criterion are not.
func TestEntryPendingOnDeliveredSolutionRefused(t *testing.T) {
	delivered, ids, root := deliveredInGraph(t)
	if len(ids) == 0 {
		t.Fatal("the graph records no solution as delivered")
	}
	crit := criterionOf(t, root, ids[0])
	reg := maps.Clone(Registry)
	reg["TestSeededPending"] = pending(ids[0])
	reg["TestSeededOnCriterion"] = pending(crit)
	reg["TestSeededOnTask"] = pending(OwnerEnergy)
	reg["TestSeededOnOpen"] = pending("SOL-NOT-IN-THE-GRAPH")
	got := PendingOnDelivered(reg, delivered)
	if len(got) != 2 {
		t.Fatalf("PendingOnDelivered = %q, want two findings: TestSeededOnCriterion and TestSeededPending", got)
	}
	if !strings.Contains(got[0], "TestSeededOnCriterion") || !strings.Contains(got[0], crit+", a criterion of "+ids[0]) {
		t.Errorf("PendingOnDelivered[0] = %q, want it to name TestSeededOnCriterion, %s and %s", got[0], crit, ids[0])
	}
	if !strings.Contains(got[1], "TestSeededPending") || !strings.Contains(got[1], ids[0]) {
		t.Errorf("PendingOnDelivered[1] = %q, want it to name TestSeededPending and %s", got[1], ids[0])
	}
}

// writeGraph writes graph files under a fresh root's specs directory.
func writeGraph(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		path := filepath.Join(root, "specs", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func solutionFile(id, status string) string {
	return "id: " + id + "\ntype: deliverable\ncategory: solution\nstatus: " + status + "\ntext: |\n  status: active\nlinks:\n  - target: DEL-X.C1\n    type: derives-from\n"
}

func criterionFile(id, of, status string) string {
	return "id: " + id + "\ntype: criterion\nstatus: " + status + "\nlinks:\n  - target: " + of + "\n    type: criterion-of\n"
}

func evidenceFile(id, satisfies, status, result string) string {
	return "id: " + id + "\ntype: evidence\nstatus: " + status + "\nresult: " + result +
		"\nlinks:\n  - type: satisfies\n    target: " + satisfies + "\n"
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: a solution counts as delivered when
// it has at least one active criterion and every active criterion is
// satisfied by active, passing evidence, read from the graph's files.
func TestDeliveredSolutions(t *testing.T) {
	root := writeGraph(t, map[string]string{
		// Delivered: both criteria pass; a deprecated criterion with no evidence does not count.
		"solutions/SOL-DONE.req.yaml":    solutionFile("SOL-DONE", "active"),
		"solutions/SOL-DONE.C1.req.yaml": criterionFile("SOL-DONE.C1", "SOL-DONE", "active"),
		"solutions/SOL-DONE.C2.req.yaml": criterionFile("SOL-DONE.C2", "SOL-DONE", "active"),
		"solutions/SOL-DONE.C3.req.yaml": criterionFile("SOL-DONE.C3", "SOL-DONE", "deprecated"),
		"evidence/EVD-DONE-C1.req.yaml":  evidenceFile("EVD-DONE-C1", "SOL-DONE.C1", "active", "pass"),
		"evidence/EVD-DONE-C2.req.yaml":  evidenceFile("EVD-DONE-C2", "SOL-DONE.C2", "active", "pass"),
		// One criterion lacks evidence.
		"solutions/SOL-HALF.req.yaml":    solutionFile("SOL-HALF", "active"),
		"solutions/SOL-HALF.C1.req.yaml": criterionFile("SOL-HALF.C1", "SOL-HALF", "active"),
		"solutions/SOL-HALF.C2.req.yaml": criterionFile("SOL-HALF.C2", "SOL-HALF", "active"),
		"evidence/EVD-HALF-C1.req.yaml":  evidenceFile("EVD-HALF-C1", "SOL-HALF.C1", "active", "pass"),
		// Its only evidence failed.
		"solutions/SOL-FAILED.req.yaml":    solutionFile("SOL-FAILED", "active"),
		"solutions/SOL-FAILED.C1.req.yaml": criterionFile("SOL-FAILED.C1", "SOL-FAILED", "active"),
		"evidence/EVD-FAILED-C1.req.yaml":  evidenceFile("EVD-FAILED-C1", "SOL-FAILED.C1", "active", "fail"),
		// Its only passing evidence is superseded.
		"solutions/SOL-STALE.req.yaml":    solutionFile("SOL-STALE", "active"),
		"solutions/SOL-STALE.C1.req.yaml": criterionFile("SOL-STALE.C1", "SOL-STALE", "active"),
		"evidence/EVD-STALE-C1.req.yaml":  evidenceFile("EVD-STALE-C1", "SOL-STALE.C1", "superseded", "pass"),
		// No active criterion.
		"solutions/SOL-EMPTY.req.yaml":    solutionFile("SOL-EMPTY", "active"),
		"solutions/SOL-EMPTY.C1.req.yaml": criterionFile("SOL-EMPTY.C1", "SOL-EMPTY", "deprecated"),
		// A criterion id that only looks like one of the done fixture's: its own link names the half fixture.
		"solutions/SOL-DONE.C9.req.yaml": criterionFile("SOL-DONE.C9", "SOL-HALF", "deprecated"),
		// A task, every criterion passing, is not a solution.
		"deliverables/TSK-T.req.yaml":    "id: TSK-T\ntype: deliverable\ncategory: task\nstatus: active\n",
		"deliverables/TSK-T.C1.req.yaml": criterionFile("TSK-T.C1", "TSK-T", "active"),
		"evidence/EVD-T-C1.req.yaml":     evidenceFile("EVD-T-C1", "TSK-T.C1", "active", "pass"),
	})
	delivered, err := DeliveredSolutions(root)
	if err != nil {
		t.Fatal(err)
	}
	// An owner resolves to the solution it names: a criterion through its
	// own criterion-of link, so a criterion of a delivered solution (active or
	// deprecated) answers for that solution and one of an undelivered solution
	// does not; an id that is no node is not resolved by trimming it.
	for id, want := range map[string]string{
		"SOL-DONE": "SOL-DONE", "SOL-DONE.C1": "SOL-DONE", "SOL-DONE.C3": "SOL-DONE",
		"SOL-HALF": "", "SOL-HALF.C1": "", "SOL-DONE.C9": "", "SOL-DONE.C7": "",
		"SOL-FAILED": "", "SOL-STALE": "", "SOL-EMPTY": "",
		"TSK-T": "", "TSK-T.C1": "", "SOL-MISSING": "", "": "",
	} {
		got, ok := delivered(id)
		if got != want || ok != (want != "") {
			t.Errorf("delivered(%q) = %q, %v; want %q, %v", id, got, ok, want, want != "")
		}
	}
	if _, err := DeliveredSolutions(t.TempDir()); err == nil {
		t.Error("DeliveredSolutions read an empty graph without error")
	}
	// The rule judges against the check: the done fixture refused, the rest not.
	got := PendingOnDelivered(map[string]Entry{
		"TestA": pending("SOL-DONE"), "TestB": pending("SOL-HALF"), "TestC": compared, "TestD": pending(OwnerSchedule),
		"TestE": pending("SOL-DONE.C2"), "TestF": pending("SOL-HALF.C1"),
	}, delivered)
	if len(got) != 2 || !strings.Contains(got[0], "TestA") || !strings.Contains(got[0], "pending on SOL-DONE,") ||
		!strings.Contains(got[1], "TestE") || !strings.Contains(got[1], "SOL-DONE.C2, a criterion of SOL-DONE,") {
		t.Errorf("PendingOnDelivered = %q, want findings naming TestA on SOL-DONE and TestE on SOL-DONE.C2 of SOL-DONE", got)
	}
}
