package parity

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// deliveredInGraph reads the repository graph's delivered solutions and
// returns the check and every delivered solution, sorted.
func deliveredInGraph(t *testing.T) (func(string) bool, []string) {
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
		if delivered(id) {
			ids = append(ids, id)
		}
	}
	return delivered, ids
}

// SOL-MAINT-PARITY-REGISTRY-ONE-RULE.C1: no registry entry is pending on a
// solution the graph records as delivered.
func TestNoEntryPendingOnDeliveredSolution(t *testing.T) {
	delivered, ids := deliveredInGraph(t)
	if len(ids) == 0 {
		t.Fatal("the graph records no solution as delivered: the delivered rule reads nothing")
	}
	for _, msg := range PendingOnDelivered(Registry, delivered) {
		t.Error(msg)
	}
}

// SOL-MAINT-PARITY-REGISTRY-ONE-RULE.C1: an entry made pending on a delivered
// solution is refused, naming the predecessor test and the solution; entries
// pending on an undelivered solution or on a task criterion are not.
func TestEntryPendingOnDeliveredSolutionRefused(t *testing.T) {
	delivered, ids := deliveredInGraph(t)
	if len(ids) == 0 {
		t.Fatal("the graph records no solution as delivered")
	}
	reg := maps.Clone(Registry)
	reg["TestSeededPending"] = pending(ids[0])
	reg["TestSeededOnTask"] = pending(OwnerEnergy)
	reg["TestSeededOnOpen"] = pending("SOL-NOT-IN-THE-GRAPH")
	got := PendingOnDelivered(reg, delivered)
	if len(got) != 1 || !strings.Contains(got[0], "TestSeededPending") || !strings.Contains(got[0], ids[0]) {
		t.Fatalf("PendingOnDelivered = %q, want one finding naming TestSeededPending and %s", got, ids[0])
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

// SOL-MAINT-PARITY-REGISTRY-ONE-RULE.C1: a solution counts as delivered when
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
		// A task, every criterion passing, is not a solution.
		"deliverables/TSK-T.req.yaml":    "id: TSK-T\ntype: deliverable\ncategory: task\nstatus: active\n",
		"deliverables/TSK-T.C1.req.yaml": criterionFile("TSK-T.C1", "TSK-T", "active"),
		"evidence/EVD-T-C1.req.yaml":     evidenceFile("EVD-T-C1", "TSK-T.C1", "active", "pass"),
	})
	delivered, err := DeliveredSolutions(root)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{
		"SOL-DONE": true, "SOL-HALF": false, "SOL-FAILED": false, "SOL-STALE": false, "SOL-EMPTY": false,
		"TSK-T": false, "TSK-T.C1": false, "SOL-MISSING": false, "": false,
	} {
		if got := delivered(id); got != want {
			t.Errorf("delivered(%q) = %v, want %v", id, got, want)
		}
	}
	if _, err := DeliveredSolutions(t.TempDir()); err == nil {
		t.Error("DeliveredSolutions read an empty graph without error")
	}
	// The rule judges against the check: SOL-DONE refused, the rest not.
	got := PendingOnDelivered(map[string]Entry{
		"TestA": pending("SOL-DONE"), "TestB": pending("SOL-HALF"), "TestC": compared, "TestD": pending(OwnerSchedule),
	}, delivered)
	if len(got) != 1 || !strings.Contains(got[0], "TestA") || !strings.Contains(got[0], "SOL-DONE") {
		t.Errorf("PendingOnDelivered = %q, want one finding naming TestA and SOL-DONE", got)
	}
}
