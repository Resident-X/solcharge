// Package realdays gives tests the recorded site days. They are private and
// never kept in this repository: a test reads them only from the directory
// SOLCHARGE_REAL_DAYS names, and skips when it is unset, as it always is in
// CI and in the scheduled full run.
package realdays

import (
	"os"
	"testing"
)

// Env names the directory that holds the recorded days.
const Env = "SOLCHARGE_REAL_DAYS"

// Dir returns the recorded days' directory, or skips the test when Env is
// unset or empty.
func Dir(tb testing.TB) string {
	tb.Helper()
	dir := os.Getenv(Env)
	if dir == "" {
		tb.Skipf("recorded days not available: %s is unset", Env)
	}
	return dir
}
