// Package citecheck holds the fast tests that keep code comments citing the
// living nodes a rule implements or a test verifies (DEC-CODE-CITES-LIVING-NODES):
// never the delivery-chain work items that first built it, and never a node
// that is missing from the graph or no longer active (PER-MAINTAINER-001.C7).
// It also holds the floor that every control requirement criterion is cited in the doc
// comment of a test in some package, with no exceptions
// (PER-MAINTAINER-001.C2, DEC-COVERAGE-GATE-IS-A-FLOOR). The dashboard card's
// comments are held to the same citations as Go's, the card cites at least one
// living node, and so does the doc comment of every test outside the frozen
// oracle (DEC-CODE-CITES-LIVING-NODES). Its only code is the small reader of
// the graph's node files and of comments, and the checks over comments that the
// tests run.
package citecheck
