package commission

import (
	"testing"
	"time"
)

// SOL-MAINT-COMMISSION-WAITS-FOR-MIN-OFF.C1, REQ-COMMISSIONING-CHECK-001.C1: the wait for a device protection to
// allow a start is bounded at the minimum off time and two report intervals:
// at the bound it goes on, one nanosecond past it the check ends as not
// ready.
func TestWaitForAStartIsBoundedAtMinOffAndTwoReportIntervals(t *testing.T) {
	const minOff, report = time.Minute, 10 * time.Second
	bound := minOff + 2*report
	for _, c := range []struct {
		name   string
		waited time.Duration
		want   bool
	}{
		{"at the minimum off time", minOff, false},
		{"one report interval past it", minOff + report, false},
		{"at the bound", bound, false},
		{"just past the bound", bound + time.Nanosecond, true},
	} {
		if got := waitExpired(c.waited, minOff, report); got != c.want {
			t.Errorf("%s: expired %v, want %v", c.name, got, c.want)
		}
	}
}

// SOL-MAINT-COMMISSION-WAITS-FOR-MIN-OFF.C1, REQ-COMMISSIONING-CHECK-001.C1: the range not reached starts at the
// highest level the check commanded, not at the level it holds the load at,
// which is zero while a restart after the fail-safe stop is held off.
func TestUnreachedStartsAtTheReachedLevelNotTheHeldLevel(t *testing.T) {
	c := &check{cur: 0, reached: 3000}
	c.unreached("the site's import limit")
	if c.rec.Unreached == nil || c.rec.Unreached.FromW != 3000 {
		t.Fatalf("unreached %+v, want it from the reached level of 3000 W", c.rec.Unreached)
	}
}
