package main

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
)

var payloadNum = regexp.MustCompile(`-?[0-9]+(\.[0-9]+)?`)

// payloadW is the power a continuous load's command payload asks for, in watts.
func payloadW(t *testing.T, p string) float64 {
	t.Helper()
	m := payloadNum.FindString(p)
	if m == "" {
		t.Fatalf("command payload %q holds no number", p)
	}
	v, err := strconv.ParseFloat(m, 64)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// faultFloorW is the floor of the walk's continuous load (the shipped profile
// example's declared minimum).
const faultFloorW = 500

// commandsAfter returns the commands the named load was given after the first n.
func (w *unreachableWalk) commandsAfter(name string, n int) []string {
	return w.fleet.Device(name).Commands()[n:]
}

const (
	faultAlerts     = "solcharge/load/device/alerts"
	otherLoadAlerts = "solcharge/load/onoff-device/alerts"
	// walkFaultedAvail is the availability topic of the faulted load. The shared
	// unreachable-load walk names its topics by role in that walk (walkOther is the
	// load that is not made unreachable, here the faulted one; walkLost is the
	// on/off load), so this alias gives the faulted-load walk its own reading.
	walkFaultedAvail = walkOther
)

// alertKinds is the count and the kinds of the alerts a load's alerts entity shows.
func (w *unreachableWalk) alertKinds(topic string) (count string, kinds []string) {
	count = w.get(topic)
	var a alertsPayload
	if err := json.Unmarshal([]byte(w.get(topic+"/attributes")), &a); err == nil {
		for _, e := range a.Alerts {
			kinds = append(kinds, e["kind"])
		}
	}
	return count, kinds
}

func hasKind(kinds []string, k string) bool {
	for _, x := range kinds {
		if x == k {
			return true
		}
	}
	return false
}

// alertTime is the walk's configured alert time.
func (w *unreachableWalk) alertTime() time.Duration {
	inst, err := config.ReadFileEnv(w.path, device.Compiled(), getenv)
	if err != nil {
		w.t.Fatal(err)
	}
	return inst.Tuning().AlertTime
}

// JRN-CONFIGURE-SITE-001.C3, OBL-SAFETY-001.C13 (positive and boundary): the whole
// program with two loads: when the continuous load reports a fault while its link
// stays up it receives no command other than off while faulted and is left
// uncontrolled, while the on/off load keeps being commanded and follows a command
// that needs a change. Boundary: it is stopped at the decision after the fault is
// reported and not the one before, and once the fault clears it restarts at no
// more than its floor, with the other load's control the same on both sides.
// JRN-CONFIGURE-SITE-001.C3, REQ-HA-ALERTS-001.C1, .C2, REQ-HA-UNAVAILABLE-001.C2:
// the fault is reported as an alert on that load's own device from the decision
// that takes the report, within the configured alert time and not before it, the
// load is not shown unavailable, the other load shows no alert, and the alert is
// gone once the fault clears.
func TestWalkOneFaultedLoadIsStoppedAndLeftWhileTheOtherIsControlled(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	runUnreachableWalk(t, func(w *unreachableWalk) {
		faulty, other := w.fleet.Device("device"), w.fleet.Device("onoff-device")
		w.advance(20 * time.Minute)
		if got := faulty.DrawW(w.vclk.Now()); got != 3000 {
			t.Fatalf("the continuous load draws %.0f W before the fault, want 3000 W", got)
		}
		otherBefore := other.DrawW(w.vclk.Now())
		w.waitFor("no alert on either load before the fault", func() bool {
			c1, _ := w.alertKinds(faultAlerts)
			c2, _ := w.alertKinds(otherLoadAlerts)
			return c1 == "0" && c2 == "0"
		})
		// the step before the report: the faulted-to-be load is still commanded to run
		before := len(faulty.Commands())
		w.advance(5 * time.Second)
		if len(faulty.Commands()) <= before {
			t.Fatalf("the continuous load is not being commanded before its fault")
		}
		for _, p := range w.commandsAfter("device", before) {
			if payloadW(t, p) <= 0 {
				t.Errorf("the load was commanded off %q before any fault", p)
			}
		}

		// the step before the report: the cause is not detected yet, so no alert
		w.waitFor("no fault alert at the step before the fault is reported", func() bool {
			c, kinds := w.alertKinds(faultAlerts)
			return c == "0" && !hasKind(kinds, "fault")
		})

		// the fault is reported; the decision that follows stops it
		faulty.SetFault(true)
		faulty.Report()
		w.a.Quiesce()
		atFault := len(faulty.Commands())
		w.advance(time.Second)
		stopCmds := w.commandsAfter("device", atFault)
		if len(stopCmds) == 0 {
			t.Fatalf("the faulted load was given no command at the decision after the fault")
		}
		for _, p := range stopCmds {
			if payloadW(t, p) != 0 {
				t.Errorf("the faulted load was given %q, want off", p)
			}
		}
		// the bound: REQ-HA-ALERTS-001.C1 states only "within the configured time of
		// detection", so the alert is judged present at the alert time after the
		// report (the step at the bound), with virtual time held there while the
		// view is read; it does not state that the alert is absent before it
		w.advance(w.alertTime() - time.Second)
		w.waitFor("the fault alert on the faulted load's device by the alert time after the report", func() bool {
			_, kinds := w.alertKinds(faultAlerts)
			return hasKind(kinds, "fault")
		})
		var fa alertsPayload
		_ = json.Unmarshal([]byte(w.get(faultAlerts+"/attributes")), &fa)
		for _, e := range fa.Alerts {
			if e["kind"] == "fault" && (!strings.Contains(e["words"], "device") || e["since"] == "") {
				t.Errorf("the fault alert is %+v, want words naming the load and a since time", e)
			}
		}
		w.advance(2 * time.Minute)
		for _, p := range w.commandsAfter("device", atFault) {
			if payloadW(t, p) != 0 {
				t.Errorf("the faulted load was given %q while faulted, want only off", p)
			}
		}
		if _, kinds := w.alertKinds(faultAlerts); !hasKind(kinds, "fault") {
			t.Errorf("the fault alert did not hold while the fault did: %v", kinds)
		}
		if c, kinds := w.alertKinds(otherLoadAlerts); c != "0" || len(kinds) != 0 {
			t.Errorf("the other load shows alerts %q %v while only the first is faulted", c, kinds)
		}
		w.get(walkFaultedAvail)
		if av := w.avail[walkFaultedAvail]; len(av) == 0 || av[len(av)-1] != "online" || hasKind(av, "offline") {
			t.Errorf("the faulted load's availability was %v, want online throughout", av)
		}
		if got := faulty.DrawW(w.vclk.Now()); got != 0 {
			t.Errorf("the faulted load draws %.0f W", got)
		}

		// left uncontrolled while the other load keeps being commanded and follows a
		// command that needs a change
		given := len(other.Commands())
		w.advance(5 * time.Minute)
		if len(other.Commands()) <= given {
			t.Errorf("the other load was given no command while the first was faulted")
		}
		if got := other.DrawW(w.vclk.Now()); got <= otherBefore {
			t.Errorf("the other load draws %.0f W while the first is faulted, want more than the %.0f W it drew before", got, otherBefore)
		}
		other.SetUnavailable(true)
		other.Report()
		w.advance(2 * time.Minute)
		if got := other.DrawW(w.vclk.Now()); got != 0 {
			t.Errorf("the other load, reporting itself unavailable, draws %.0f W", got)
		}
		other.SetUnavailable(false)
		other.Report()
		given = len(other.Commands())
		w.advance(20 * time.Minute)
		if len(other.Commands()) <= given {
			t.Errorf("the other load, back in service, was given no command")
		}
		if other.DrawW(w.vclk.Now()) <= 0 {
			t.Errorf("the other load, back in service, draws nothing")
		}
		for _, p := range w.commandsAfter("device", atFault) {
			if payloadW(t, p) != 0 {
				t.Errorf("the faulted load was given %q while the other was controlled", p)
			}
		}

		// the alert holds right up to the moment the fault clears
		w.waitFor("the fault alert still present at the step before the fault clears", func() bool {
			_, kinds := w.alertKinds(faultAlerts)
			return hasKind(kinds, "fault")
		})

		// the fault clears: it restarts at no more than its floor
		clearedAt := len(faulty.Commands())
		faulty.SetFault(false)
		faulty.Report()
		w.a.Quiesce()
		w.advance(time.Second)
		w.a.Quiesce()
		first := w.commandsAfter("device", clearedAt)
		restart := -1.0
		for _, p := range first {
			if v := payloadW(t, p); v > 0 {
				restart = v
				break
			}
		}
		if restart < 0 {
			w.advance(time.Minute)
			for _, p := range w.commandsAfter("device", clearedAt) {
				if v := payloadW(t, p); v > 0 {
					restart = v
					break
				}
			}
		}
		if restart < 0 {
			t.Fatalf("the load was never restarted after its fault cleared")
		}
		if restart > faultFloorW {
			t.Errorf("the load restarted at %.0f W after its fault, want no more than its floor %d W", restart, faultFloorW)
		}
		// REQ-HA-ALERTS-001.C2 gives no time for the clear; the alert is judged gone
		// by the configured alert time after the clear (the longest the view lags a
		// decision), well after the restart steps above
		w.advance(w.alertTime())
		w.waitFor("the fault alert gone once the fault cleared", func() bool {
			_, kinds := w.alertKinds(faultAlerts)
			return !hasKind(kinds, "fault")
		})
	})
}

// JRN-CONFIGURE-SITE-001.C3, OBL-SAFETY-001.C13 (near-miss): a fault reading that
// is clear stops nothing: with the fault set off from the start, both loads keep
// being commanded to run and the continuous load is never commanded off.
func TestWalkAClearFaultReadingStopsNothing(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	runUnreachableWalk(t, func(w *unreachableWalk) {
		faulty, other := w.fleet.Device("device"), w.fleet.Device("onoff-device")
		w.advance(20 * time.Minute)
		faulty.SetFault(false)
		faulty.Report()
		w.a.Quiesce()
		n, m := len(faulty.Commands()), len(other.Commands())
		otherDraw := other.DrawW(w.vclk.Now())
		w.advance(5 * time.Minute)
		if c, kinds := w.alertKinds(faultAlerts); hasKind(kinds, "fault") || c != "0" {
			t.Errorf("a clear fault reading raised alerts %q %v", c, kinds)
		}
		if len(faulty.Commands()) <= n || len(other.Commands()) <= m {
			t.Errorf("a clear fault reading left a load uncommanded")
		}
		for _, p := range w.commandsAfter("device", n) {
			if payloadW(t, p) <= 0 {
				t.Errorf("a clear fault reading stopped the load: command %q", p)
			}
		}
		if faulty.DrawW(w.vclk.Now()) != 3000 || other.DrawW(w.vclk.Now()) != otherDraw {
			t.Errorf("a clear fault reading changed a load's draw")
		}
	})
}

// JRN-CONFIGURE-SITE-001.C3, REQ-HA-ALERTS-001.C1, .C2 (near-miss): a fault that is
// reported and clears again inside the configured alert time leaves no alert
// behind: the load is stopped at the decision that took the report, and once the
// alert time has passed since the clear its device shows no alert.
func TestWalkAFaultClearedWithinTheAlertTimeLeavesNoAlert(t *testing.T) {
	runUnreachableWalk(t, func(w *unreachableWalk) {
		faulty := w.fleet.Device("device")
		w.advance(20 * time.Minute)
		atFault := len(faulty.Commands())
		faulty.SetFault(true)
		faulty.Report()
		w.a.Quiesce()
		w.advance(2 * time.Second)
		stopped := false
		for _, p := range w.commandsAfter("device", atFault) {
			stopped = stopped || payloadW(t, p) == 0
		}
		if !stopped {
			t.Fatalf("the fault was never taken: the load was not stopped")
		}
		faulty.SetFault(false)
		faulty.Report()
		w.a.Quiesce()
		w.advance(w.alertTime())
		w.waitFor("no fault alert once a fault that cleared inside the alert time", func() bool {
			c, kinds := w.alertKinds(faultAlerts)
			return c == "0" && !hasKind(kinds, "fault")
		})
	})
}
