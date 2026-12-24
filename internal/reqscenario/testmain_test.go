package reqscenario_test

import (
	"flag"
	"os"
	"runtime/debug"
	"testing"
)

// This package's scenarios spend much of their processor time collecting a very
// small heap. A higher collection target, set for this test process alone so
// that nothing a test starts inherits it, and its heavy tests run side by side
// keep it within the check's time limit on a busy machine
// (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY). The full run is left as it was: the
// tests run one at a time, at the default target.
func TestMain(m *testing.M) {
	flag.Parse()
	if testing.Short() {
		debug.SetGCPercent(200)
	} else if err := flag.Set("test.parallel", "1"); err != nil {
		// The full run's long days hold too much to run side by side.
		panic(err)
	}
	os.Exit(m.Run())
}
