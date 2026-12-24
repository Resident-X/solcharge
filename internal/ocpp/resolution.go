package ocpp

import (
	"fmt"
	"math"
	"time"
)

// Whether the charger has disagreed with a current it was commanded
// (DEC-RUNTIME-RESOLUTION-FROM-WHAT-THE-DEVICE-REPORTS). The driver only
// observes: the commands are coarsened by the load interface, before its gate.
// The record is kept by the driver, across links.

const (
	// wholeA is the step a charger that disagrees is commanded in, in amps.
	wholeA = 1.0
	// ampEpsA absorbs the error of floating-point arithmetic on currents.
	ampEpsA = 1e-6
)

// ObservedStepA is the step in amps the charger is to be commanded in because
// it disagreed with a command, to be kept across restarts; zero for none
// (REQ-OBSERVED-ONLY-TIGHTENS-001.C1).
func (d *Driver) ObservedStepA() float64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.whole {
		return wholeA
	}
	return 0
}

// SetObservedStepA restores a record kept before a restart, any step above zero
// being whole amps, or, at zero, clears the observation after a new passed
// commissioning check. A configured step of 1 A or coarser is kept.
func (d *Driver) SetObservedStepA(a float64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.whole = a > 0 && d.cfg.StepA < wholeA-ampEpsA
	if d.cur != nil {
		d.cur.pairing = false
	}
}

// disagreedLocked records that the charger disagreed with a command, and says
// it once, naming what the installer can state: a floor that is not a whole amp
// is stated as the next one. Where the configuration would refuse that, nothing
// is advised, and the load is said to be off only where that floor is above what
// it may be commanded. The caller holds the driver's mutex.
func (d *Driver) disagreedLocked() {
	if d.whole || d.cfg.StepA >= wholeA-ampEpsA {
		return
	}
	d.whole = true
	floor := d.floorA()
	up := math.Ceil(floor - ampEpsA)
	state := ""
	switch {
	case d.statable(up):
		state = "; the configuration can state this as resolution_a: 1 and step_a: 1"
		if up > floor+ampEpsA {
			state += fmt.Sprintf(" with floor_a: %g", up)
		}
	case up > d.ceilingA+ampEpsA:
		state = "; no whole-amp floor fits its limits, so it is off"
	}
	d.c.say("load %s: its charger disagreed with a current it was commanded, so it is commanded in whole amps%s", d.name, state)
}

// offered judges one reading of the current the charger offers, sampled at
// now: only while charging, under an accepted limit that no commissioning check
// sent (its probes are finer than the device on purpose), with the fail-safe
// confirmed and before the limit lapses (otherwise the charger may be at its
// fail-safe, not at the limit),
// later than the load's response time after that limit was first sent or the
// fail-safe last became confirmed, and two in a row differing
// from it. An offered current of zero is the charger suspending, so it is not
// judged. The caller holds the driver's mutex.
func (l *link) offered(a float64, now time.Time) {
	d := l.d
	if !l.confirmed() || l.probe || d.unrefreshed || !l.sent || l.refused || l.status != "Charging" {
		l.pairing = false
		return
	}
	if !now.After(l.changedAt.Add(d.cfg.ResponseTime)) {
		return
	}
	if !(a > 0) || math.Abs(a-l.sentA) <= ampEpsA {
		l.pairing = false
		return
	}
	if !l.pairing {
		l.pairing = true
		return
	}
	l.pairing = false
	d.disagreedLocked()
}
