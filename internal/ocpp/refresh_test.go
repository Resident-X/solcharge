package ocpp_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
)

// DEC-DEVICES-OWN-THEIR-FAIL-SAFE, REQ-COMMISSIONING-CHECK-001.C2: while the
// commissioning check has refreshing stopped, the driver does not repeat the
// limit it last sent, however often the same command is passed, so the
// charger's own fail-safe can be seen to engage; a limit of another level is
// still sent, and repeating resumes when the check turns it back on.
func TestStoppedRefreshRepeatsNothing(t *testing.T) {
	r := newRig(t)
	r.running(10)
	sent := func() int { return len(limits(t, r.cp, 0)) }
	repeat := func() {
		for i := 0; i < 8; i++ {
			r.advance(60*time.Second, 5*time.Second)
			r.pass(amps(10), core.BindingLatest)
		}
	}
	if err := r.paths.Commissioning.StopRefresh("charger", true); err != nil {
		t.Fatal(err)
	}
	before := sent()
	repeat()
	if got := sent(); got != before {
		t.Errorf("%d limits were repeated while refreshing was stopped", got-before)
	}
	r.pass(amps(11), core.BindingLatest)
	if got := sent(); got != before+1 {
		t.Errorf("a limit of another level was not sent while refreshing was stopped: %d new", got-before)
	}
	if err := r.paths.Commissioning.StopRefresh("charger", false); err != nil {
		t.Fatal(err)
	}
	r.advance(130*time.Second, 5*time.Second)
	r.pass(amps(11), core.BindingLatest)
	if got := sent(); got <= before+1 {
		t.Error("the limit was not repeated once refreshing resumed")
	}
	if id := r.d.Report().Identity; id == "" {
		t.Error("the driver reports no identity of its charger once it has booted")
	}
}
