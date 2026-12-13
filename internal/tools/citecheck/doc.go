// Package citecheck holds the fast tests that keep code comments citing the
// living nodes a rule implements or a test verifies (DEC-CODE-CITES-LIVING-NODES):
// never the delivery-chain work items that first built it, and never a node
// that is missing from the graph or no longer active (PER-MAINTAINER-001.C7).
// Its only code is the small reader of the graph's node files and the check
// over comments that the tests run.
package citecheck
