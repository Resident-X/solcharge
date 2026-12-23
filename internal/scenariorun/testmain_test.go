package scenariorun_test

import (
	"os"
	"runtime/debug"
	"testing"
)

// This package's tests play whole days, which spend most of their processor
// time collecting a very small heap. A higher collection target, set for this
// test process alone so that nothing a test starts inherits it, keeps them
// within the full run's time limit (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY).
func TestMain(m *testing.M) {
	debug.SetGCPercent(400)
	os.Exit(m.Run())
}
