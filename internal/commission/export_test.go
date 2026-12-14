package commission

import "time"

// SetWaitBound replaces the bound on the wait for a start and gives the call
// that restores it, so a test can reach the end of the wait in the time a
// test run has.
func SetWaitBound(f func(minOff, report time.Duration) time.Duration) (restore func()) {
	old := waitBound
	waitBound = f
	return func() { waitBound = old }
}
