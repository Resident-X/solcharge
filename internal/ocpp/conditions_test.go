package ocpp_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/simcp"
)

// has reports whether the report carries a condition of kind.
func has(r load.Report, kind load.ConditionKind) bool {
	for _, c := range r.Conditions {
		if c.Kind == kind {
			return true
		}
	}
	return false
}

// REQ-LINK-ESTABLISHMENT-001.C1, DEC-CHARGER-ADMISSION-AND-PAUSE: a charger
// whose own draw cannot be read is reported and sent no command; the control
// mode's log names the load and the cause; the report clears, and commands
// flow, once its first reading arrives on the same link. A later stale draw
// is the core's freshness rule, which holds the floor, not this condition.
func TestUnreadableChargerReportedAndNotCommanded(t *testing.T) {
	r := newRig(t)
	told := func(want string) {
		t.Helper()
		for _, c := range r.d.Report().Conditions {
			if c.Kind == load.Unreadable && c.Words != want {
				t.Errorf("the person is told %q, want %q", c.Words, want)
			}
		}
	}
	if rep := r.d.Report(); !has(rep, load.Unreadable) {
		t.Fatalf("before it connects: %+v, want it reported unreadable", rep.Conditions)
	}
	told("Its charger is not connected")
	r.cp.SetImplausible(simcp.NonNumeric)
	l, _ := r.newLoop()
	l.Start()
	defer l.Stop()
	r.connect(r.cp)
	r.advance(10*time.Second, 2500*time.Millisecond)
	if rep := r.d.Report(); !has(rep, load.Unreadable) {
		t.Fatalf("with no draw read on its link: %+v, want it reported unreadable", rep.Conditions)
	}
	told("Its charger has not yet sent its power reading")
	if got := limits(t, r.cp, 0); len(got) != 0 {
		t.Errorf("an unreadable charger was commanded: limits %v", got)
	}
	if err := r.d.Send(r.pass(amps(16), core.BindingLatest)); err == nil {
		t.Error("a command to an unreadable charger was accepted for sending")
	}
	r.cp.SetImplausible(simcp.Plausible)
	r.advance(15*time.Second, 2500*time.Millisecond)
	if rep := r.d.Report(); has(rep, load.Unreadable) {
		t.Errorf("after a fresh reading: %+v, want the report cleared", rep.Conditions)
	}
	if got := limits(t, r.cp, 0); len(got) == 0 {
		t.Error("no command reached the charger once it could be read")
	}
	l.Stop()
	log := r.log.String()
	for _, want := range []string{"load charger cannot be read: no reading of its own draw has arrived on its current connection",
		"load charger can be read again"} {
		if !strings.Contains(log, want) {
			t.Errorf("the log does not say %q:\n%s", want, log)
		}
	}
}

// REQ-LINK-ESTABLISHMENT-001.C1: a charger lacking a capability its
// declaration relies on (smart charging) is reported and never commanded; the
// report, in the control mode's log as in the load's report, ends only with a
// new link establishment, not with a fresh reading.
func TestMissingCapabilityReportedUntilNewLink(t *testing.T) {
	r := newRig(t)
	r.cp.NoSmartCharging(true)
	l, _ := r.newLoop()
	l.Start()
	defer l.Stop()
	r.connect(r.cp)
	r.advance(10*time.Second, 2500*time.Millisecond)
	rep := r.d.Report()
	if !has(rep, load.MissingCapability) || rep.FailSafeConfirmed() {
		t.Fatalf("without smart charging: %+v", rep)
	}
	// OBL-USABILITY-001.C1: the person is told what the charger cannot do,
	// never the protocol's error or setting key.
	for _, c := range rep.Conditions {
		if c.Kind == load.MissingCapability && c.Words != "charger cannot have its power set, so it cannot be controlled" {
			t.Errorf("the person is told %q", c.Words)
		}
	}
	if err := r.d.Send(r.pass(amps(16), core.BindingLatest)); err == nil {
		t.Error("a command to a charger lacking a capability was accepted for sending")
	}
	if got := limits(t, r.cp, 0); len(got) != 0 {
		t.Errorf("a charger lacking smart charging was sent limits %v", got)
	}
	r.cp.NoSmartCharging(false)
	r.advance(20*time.Second, 2500*time.Millisecond)
	if rep := r.d.Report(); !has(rep, load.MissingCapability) {
		t.Error("the missing capability cleared without a new link establishment")
	}
	r.cp.DropLink()
	eventually(t, "the driver sees the link dropped", func() bool { return r.d.Report().Link.IsZero() })
	r.connect(r.cp)
	r.advance(10*time.Second, 2500*time.Millisecond)
	if rep := r.d.Report(); has(rep, load.MissingCapability) || !rep.FailSafeConfirmed() {
		t.Errorf("on a new link with smart charging: %+v", rep)
	}
	l.Stop()
	log := r.log.String()
	for _, want := range []string{"load charger lacks a capability its device type relies on: it does not support smart charging",
		"load charger no longer lacks a capability: its link was established again"} {
		if !strings.Contains(log, want) {
			t.Errorf("the log does not say %q:\n%s", want, log)
		}
	}
}
