package reqscenario_test

import (
	"os"
	"runtime/debug"
	"testing"
)

// This package's scenarios spend much of their processor time collecting a very
// small heap. A higher collection target, set for this test process alone so
// that nothing a test starts inherits it, and its heavy tests run side by side
// keep it within the check's time limit on a busy machine
// (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY).
func TestMain(m *testing.M) {
	debug.SetGCPercent(200)
	os.Exit(m.Run())
}
