package realdays

import (
	"fmt"
	"runtime"
	"testing"
)

// skipper stands in for a test so a skip can be observed.
type skipper struct {
	testing.TB
	skipped string
}

func (s *skipper) Helper() {}
func (s *skipper) Skipf(format string, args ...any) {
	s.skipped = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func dir(t *testing.T) (string, string) {
	s := &skipper{}
	got := make(chan string, 1)
	go func() {
		defer close(got)
		got <- Dir(s)
	}()
	return <-got, s.skipped
}

// SOL-CORE-FOUNDATION.C2: a test that needs recorded days reads them only
// from the directory SOLCHARGE_REAL_DAYS names, and skips when it is unset.
func TestRecordedDaysOnlyFromEnv(t *testing.T) {
	t.Setenv(Env, "")
	if d, skipped := dir(t); d != "" || skipped == "" {
		t.Errorf("unset: dir %q, skip %q", d, skipped)
	}
	t.Setenv(Env, "/private/days")
	if d, skipped := dir(t); d != "/private/days" || skipped != "" {
		t.Errorf("set: dir %q, skip %q", d, skipped)
	}
}
