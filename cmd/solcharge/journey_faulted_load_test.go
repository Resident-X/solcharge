package main

import (
	"regexp"
	"strconv"
	"testing"
	"time"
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

// JRN-CONFIGURE-SITE-001.C3, OBL-SAFETY-001.C13 (positive and boundary): the whole
// program with two loads: when the continuous load reports a fault while its link
// stays up it receives no command other than off while faulted and is left
// uncontrolled, while the on/off load keeps being commanded and follows a command
// that needs a change. Boundary: it is stopped at the decision after the fault is
// reported and not the one before, and once the fault clears it restarts at no
// more than its floor, with the other load's control the same on both sides.
func TestWalkOneFaultedLoadIsStoppedAndLeftWhileTheOtherIsControlled(t *testing.T) {
	runUnreachableWalk(t, func(w *unreachableWalk) {
		faulty, other := w.fleet.Device("device"), w.fleet.Device("onoff-device")
		w.advance(20 * time.Minute)
		if got := faulty.DrawW(w.vclk.Now()); got != 3000 {
			t.Fatalf("the continuous load draws %.0f W before the fault, want 3000 W", got)
		}
		otherBefore := other.DrawW(w.vclk.Now())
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
		w.advance(2 * time.Minute)
		for _, p := range w.commandsAfter("device", atFault) {
			if payloadW(t, p) != 0 {
				t.Errorf("the faulted load was given %q while faulted, want only off", p)
			}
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
	})
}

// JRN-CONFIGURE-SITE-001.C3, OBL-SAFETY-001.C13 (near-miss): a fault reading that
// is clear stops nothing: with the fault set off from the start, both loads keep
// being commanded to run and the continuous load is never commanded off.
func TestWalkAClearFaultReadingStopsNothing(t *testing.T) {
	runUnreachableWalk(t, func(w *unreachableWalk) {
		faulty, other := w.fleet.Device("device"), w.fleet.Device("onoff-device")
		w.advance(20 * time.Minute)
		faulty.SetFault(false)
		faulty.Report()
		w.a.Quiesce()
		n, m := len(faulty.Commands()), len(other.Commands())
		otherDraw := other.DrawW(w.vclk.Now())
		w.advance(5 * time.Minute)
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
