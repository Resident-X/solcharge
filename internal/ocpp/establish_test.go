package ocpp_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/ocpp/ocppj"
	"github.com/Resident-X/solcharge/internal/simcp"
)

// actions are the actions of the calls from k on.
func actions(cp *simcp.ChargePoint, k int) []string {
	var out []string
	for _, c := range cp.Calls()[k:] {
		out = append(out, c.Action)
	}
	return out
}

// failSafeFirst reports whether got, the calls of an establishment, begin
// with the fail-safe's install, then the read of the charger's configuration,
// then clears of the profiles it kept. The charger's own boot on connecting
// may arrive once the establishment has begun, which renews it
// (REQ-LINK-ESTABLISHMENT-001.C3): the establishment is then run again from
// the fail-safe's install, so every establishment in got is judged, and no
// clear may come before the fail-safe of the establishment it belongs to.
func failSafeFirst(got []string) bool {
	if len(got) == 0 || got[0] != ocppj.SetChargingProfile {
		return false
	}
	installed, cleared := false, false
	for i, a := range got {
		switch a {
		case ocppj.GetConfiguration:
			installed = i > 0 && got[i-1] == ocppj.SetChargingProfile
		case ocppj.ClearChargingProfile:
			if !installed {
				return false
			}
			cleared = true
		}
	}
	return cleared
}

// REQ-LINK-ESTABLISHMENT-001.C2, DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM,
// DEC-CHARGER-ADMISSION-AND-PAUSE: on a new connection the driver first
// installs the charger's own default limit, at no more than its floor, as its
// fail-safe, then clears any other profile the charger kept, before any
// command; the fail-safe is confirmed only by the charger accepting it.
func TestFailSafeInstalledFirst(t *testing.T) {
	r := newRig(t)
	r.connect(r.cp)
	calls := r.cp.Calls()
	if !failSafeFirst(actions(r.cp, 0)) {
		t.Fatalf("the first calls: %v, want the fail-safe, then the kept profiles cleared", actions(r.cp, 0))
	}
	fs := profileOf(t, calls[0]).CsChargingProfiles
	if fs.ChargingProfilePurpose != ocppj.TxDefaultProfile || fs.StackLevel != 0 || firstLimit(t, calls[0]) > floorA ||
		len(fs.ChargingSchedule.ChargingSchedulePeriod) != 1 || fs.ChargingSchedule.Duration != nil {
		t.Errorf("the fail-safe installed: %+v, want a lasting default limit at no more than the %v A floor", fs, floorA)
	}
	if rep := r.d.Report(); !rep.FailSafeConfirmed() {
		t.Errorf("after the charger accepted it: %+v, want the fail-safe confirmed", rep)
	}
	if r.cp.LimitA() > floorA {
		t.Errorf("the charger's limit under its fail-safe is %v A", r.cp.LimitA())
	}
}

// REQ-LINK-ESTABLISHMENT-001.C2, DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR: until
// the fail-safe is confirmed on the current link the load is commanded at no
// more than its floor, and reported unconfirmed once the configured time to
// confirm it passes; only the charger accepting it on this link ends the hold.
func TestUnconfirmedFailSafeHoldsFloor(t *testing.T) {
	r := newRig(t)
	r.cp.RefuseProfiles(true)
	l, _ := r.newLoop()
	l.Start()
	defer l.Stop()
	r.connect(r.cp)
	r.advance(10*time.Second, 2500*time.Millisecond)
	if p := r.pass(amps(16), core.BindingLatest); p.Command().W > floorA*volts || p.Reason() != load.ReasonFailSafe {
		t.Fatalf("with the fail-safe refused: passed %+v (%s), want the floor", p.Command(), p.Reason())
	}
	if has(r.d.Report(), load.FailSafeUnconfirmed) {
		t.Error("reported unconfirmed before the configured time to confirm it passed")
	}
	confirm := r.inst.Loads()[0].FailSafeConfirmTime
	r.advance(confirm, 2500*time.Millisecond)
	if !has(r.d.Report(), load.FailSafeUnconfirmed) {
		t.Errorf("not reported unconfirmed %s after its link was established", confirm)
	}
	// OBL-USABILITY-001.C1: an alert is given no cause but the time the wait
	// began; the charger's own refusal stays in the cause.
	for _, c := range r.d.Report().Conditions {
		if c.Kind == load.FailSafeUnconfirmed && (c.Words != "" || c.Since.IsZero() || !strings.Contains(c.Cause, "Rejected")) {
			t.Errorf("the condition is %+v", c)
		}
	}
	r.cp.RefuseProfiles(false)
	r.advance(r.inst.Tuning().CallTimeout+5*time.Second, 2500*time.Millisecond)
	rep := r.d.Report()
	if !rep.FailSafeConfirmed() || has(rep, load.FailSafeUnconfirmed) {
		t.Fatalf("once the charger accepted it: %+v", rep)
	}
	if p := r.pass(amps(16), core.BindingLatest); p.Command().W != 16*volts {
		t.Errorf("confirmed: passed %+v (%s), want 16 A", p.Command(), p.Reason())
	}
	l.Stop()
	for _, want := range []string{"load charger: its device fail-safe is not confirmed armed", "load charger: its device fail-safe is confirmed armed"} {
		if !strings.Contains(r.log.String(), want) {
			t.Errorf("the log does not say %q:\n%s", want, r.log.String())
		}
	}

	// A confirmation from an earlier connection never ends the hold.
	r.cp.DropLink()
	eventually(t, "the driver sees the link dropped", func() bool { return r.d.Report().Link.IsZero() })
	r.cp.RefuseProfiles(true)
	r.connect(r.cp)
	r.advance(10*time.Second, 5*time.Second)
	if rep := r.d.Report(); rep.FailSafeConfirmed() || rep.FailSafeArmed.Equal(rep.Link) {
		t.Errorf("on a new link refusing it: %+v, want it unconfirmed", rep)
	}
	if p := r.pass(amps(16), core.BindingLatest); p.Command().W > floorA*volts {
		t.Errorf("on a new link refusing it: passed %+v, want no more than the floor", p.Command())
	}
}

// DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM: a charger whose clock is further
// from the system's than the tolerated skew leaves its fail-safe unconfirmed,
// since when its limits lapse cannot be bounded.
func TestUnboundedClockSkewLeavesFailSafeUnconfirmed(t *testing.T) {
	r := newRig(t)
	r.cp.SetClockSkew(-3 * time.Minute)
	r.connect(r.cp)
	r.advance(r.inst.Loads()[0].FailSafeConfirmTime+5*time.Second, 5*time.Second)
	rep := r.d.Report()
	if rep.FailSafeConfirmed() || !has(rep, load.FailSafeUnconfirmed) {
		t.Fatalf("with a skewed clock: %+v", rep)
	}
	for _, c := range rep.Conditions {
		if c.Kind == load.FailSafeUnconfirmed && !strings.Contains(c.Cause, "clock") {
			t.Errorf("the cause %q does not name the clock", c.Cause)
		}
		// OBL-USABILITY-001.C1: the person is told of the clock and no more.
		if c.Kind == load.FailSafeUnconfirmed && (c.Words != "Its clock does not match the system's" || c.Since.IsZero()) {
			t.Errorf("the person is told %q, since %v", c.Words, c.Since)
		}
	}
}

// REQ-LINK-ESTABLISHMENT-001.C2: a re-send repeats only what the gate passed
// for the current decision, so once the charger's draw reading has gone stale
// nothing above the floor is sent, the refresh included.
func TestResendAfterStaleReadingNoHigherThanFloor(t *testing.T) {
	r := newRig(t)
	r.running(16)
	r.cp.SetImplausible(simcp.NonNumeric)
	freshness := r.inst.Loads()[0].Draw.Freshness
	r.advance(freshness, 5*time.Second)
	k := len(r.cp.Calls())
	for done := time.Duration(0); done < 3*time.Minute; done += 5 * time.Second {
		if p := r.pass(amps(16), core.BindingLatest); p.Command().W > floorA*volts {
			t.Fatalf("on a stale draw: passed %+v", p.Command())
		}
		r.advance(5*time.Second, 5*time.Second)
	}
	got := limits(t, r.cp, k)
	if len(got) < 2 {
		t.Fatalf("limits sent on the stale reading: %v, want the floor and its refresh", got)
	}
	for _, a := range got {
		if a > floorA {
			t.Errorf("sent %v A on a stale reading: %v", a, got)
		}
	}
}

// DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM, DEC-DEVICES-OWN-THEIR-FAIL-SAFE:
// every limit above the floor lapses to the fail-safe within the declared
// fail-safe time unless refreshed: a system gone silent leaves the simulated
// charger drawing no more than its floor within that time.
func TestSilencedSystemLapsesToFloor(t *testing.T) {
	r := newRig(t)
	r.running(16)
	after := r.inst.Loads()[0].FailSafeAfter
	// The last command was sent 10 s before running returned.
	r.advance(after/2, 5*time.Second)
	if got := r.cp.DrawW(time.Time{}); got != 16*volts {
		t.Fatalf("before the lapse it draws %v W, want 16 A", got)
	}
	r.advance(after-after/2-10*time.Second, 5*time.Second)
	if got := r.cp.DrawW(time.Time{}); got > floorA*volts {
		t.Errorf("%s after the system went silent it draws %v W, above its %v A floor", after, got, floorA)
	}
}

// REQ-LINK-ESTABLISHMENT-001.C3, .C4: a reconnect is a new establishment: a
// profile above the floor the charger kept from before the break is cleared
// once the fail-safe is installed, before any command, the new link has its own establishment time, and the
// fail-safe is confirmed again only by the charger accepting it on the new
// link. The charger's identity is kept.
func TestReconnectIsNewEstablishment(t *testing.T) {
	r := newRig(t)
	r.running(16)
	before := r.d.Report()
	r.cp.DropLink()
	eventually(t, "the driver sees the link dropped", func() bool { return r.d.Report().Link.IsZero() })
	if rep := r.d.Report(); rep.Device != before.Device || rep.FailSafeConfirmed() || !has(rep, load.Unreadable) {
		t.Errorf("with no link: %+v", rep)
	}
	if r.cp.LimitA() != 16 {
		t.Fatalf("the charger kept a limit of %v A, want the 16 A from before the break", r.cp.LimitA())
	}
	k := len(r.cp.Calls())
	r.connect(r.cp)
	if got := actions(r.cp, k); !failSafeFirst(got) {
		t.Fatalf("the first calls on the new link: %v, want the fail-safe, then the kept profiles cleared", got)
	}
	if r.cp.LimitA() > floorA {
		t.Errorf("after the new establishment the charger's limit is %v A, above its floor", r.cp.LimitA())
	}
	after := r.d.Report()
	if !after.Link.After(before.Link) || !after.FailSafeConfirmed() || after.Device != before.Device {
		t.Errorf("on the new link: %+v, before %+v", after, before)
	}
}

// REQ-LINK-ESTABLISHMENT-001.C3: a boot notification on a link that has
// booted already is the charger restarting, whether or not its connection was
// seen to drop: a new establishment.
func TestRebootIsNewEstablishment(t *testing.T) {
	r := newRig(t)
	r.running(16)
	before := r.d.Report()
	k := len(r.cp.Calls())
	r.cp.Reboot()
	r.settle()
	r.advance(10*time.Second, 5*time.Second)
	after := r.d.Report()
	if !after.Link.After(before.Link) || !after.FailSafeConfirmed() {
		t.Errorf("after a boot on the same link: %+v, before %+v", after, before)
	}
	if got := actions(r.cp, k); !failSafeFirst(got) {
		t.Errorf("calls after the boot: %v, want the establishment again", got)
	}
}

// REQ-LINK-ESTABLISHMENT-001.C3: a second connection under the same charge
// point id replaces the first, and the replaced link is never read or
// commanded again, though its socket was not seen to close.
func TestReplacedLinkNeverCommanded(t *testing.T) {
	r := newRig(t)
	old := r.cp
	r.connect(old)
	r.advance(10*time.Second, 5*time.Second)
	oldCalls := len(old.Calls())
	oldLink := r.d.Report().Link
	r.use(r.newCP("wallbox", ""))
	r.connect(r.cp)
	r.advance(10*time.Second, 5*time.Second)
	if p := r.pass(amps(16), core.BindingLatest); p.Command().W != 16*volts {
		t.Fatalf("on the new link: passed %+v (%s)", p.Command(), p.Reason())
	}
	if got := limits(t, r.cp, 0); len(got) != 1 || got[0] != 16 {
		t.Errorf("the new link was sent %v, want 16 A", got)
	}
	if n := len(old.Calls()); n != oldCalls {
		t.Errorf("the replaced link received %v after the new one was up", actions(old, oldCalls))
	}
	if rep := r.d.Report(); !rep.Link.After(oldLink) {
		t.Errorf("the link time %s did not move on from %s", rep.Link, oldLink)
	}
	eventually(t, "the replaced socket is closed", func() bool { return !old.Connected() })
}

// REQ-LINK-ESTABLISHMENT-001.C3, .C4: in the control mode, a charger running
// above its floor that reconnects, however briefly, resumes at no more than
// its floor: the decision on its new link is fed to the core's loss rule.
func TestLoopResumesAtFloorAfterReconnect(t *testing.T) {
	r := newRig(t)
	l, ds := r.newLoop()
	l.Start()
	defer l.Stop()
	r.connect(r.cp)
	r.advance(6*time.Minute, 2500*time.Millisecond)
	if a := r.cp.LimitA(); a <= floorA {
		t.Fatalf("on ample surplus the loop runs the charger at %v A; want it above its floor first", a)
	}
	r.cp.DropLink()
	eventually(t, "the driver sees the link dropped", func() bool { return r.d.Report().Link.IsZero() })
	k := len(r.cp.Calls())
	r.connect(r.cp)
	sawLost := false
	for done := time.Duration(0); done < 20*time.Second; done += 2500 * time.Millisecond {
		r.advance(2500*time.Millisecond, 2500*time.Millisecond)
		sawLost = sawLost || ds.last().Binding == core.BindingLost
	}
	if !sawLost {
		t.Error("the decision on the new link was not fed to the loss rule")
	}
	got := limits(t, r.cp, k)
	if len(got) == 0 {
		t.Fatal("the charger was not commanded after its return")
	}
	if got[0] > floorA {
		t.Errorf("after the reconnect the charger was first sent %v A, above its floor: %v", got[0], got)
	}
}
