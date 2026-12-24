package ocpp

import (
	"math"
	"time"
)

// What the charger's own reports show of the resolution it applies a current
// limit at (DEC-RUNTIME-RESOLUTION-FROM-WHAT-THE-DEVICE-REPORTS). The driver
// only observes: the commands are coarsened by the load interface, before its
// gate. Everything here is kept by the driver, across links, and is held in
// amps.

const (
	// offeredGapA bounds the gap between the limit sent and the current
	// offered that is read as resolution; a wider one is a local cap or derate.
	offeredGapA = 2.0
	// ampEpsA absorbs the error of floating-point arithmetic on currents.
	ampEpsA = 1e-6
)

// resolution is the observed step, in amps: kept is the one the charger has
// shown, zero for none; whole is the trial of whole amps after it rejected a
// fraction, and noWhole that it rejected a whole number too.
type resolution struct {
	kept           float64
	whole, noWhole bool
}

// multiple is the smallest whole multiple of the configured step a that ok
// accepts, looking no higher than most; zero for none.
func multiple(a, most float64, ok func(s float64) bool) float64 {
	if !(a > 0) {
		return 0
	}
	for k := 1; float64(k)*a <= most+ampEpsA; k++ {
		if s := math.Round(float64(k)*a*1e9) / 1e9; ok(s) {
			return s
		}
	}
	return 0
}

func wholeNumber(v float64) bool { return math.Abs(v-math.Round(v)) <= ampEpsA }

// wholeStepLocked is the step a trial of whole amps commands at: the smallest
// multiple of the configured step that is a whole number of amps, no finer than
// what was already observed.
func (d *Driver) wholeStepLocked() float64 {
	return multiple(d.cfg.StepA, 64, func(s float64) bool { return wholeNumber(s) && s >= d.res.kept-ampEpsA })
}

// ObservedStepA is the step in amps the charger has been observed to apply, to
// be kept across restarts, and the one it is commanded at now, which a trial of
// whole amps may make coarser; zero for none
// (REQ-OBSERVED-ONLY-TIGHTENS-001.C1).
func (d *Driver) ObservedStepA() (kept, inForce float64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	kept, inForce = d.res.kept, d.res.kept
	if d.res.whole {
		inForce = math.Max(inForce, d.wholeStepLocked())
	}
	return kept, inForce
}

// SetObservedStepA restores the observed step kept before a restart, or, at
// zero, clears the observation after a new passed commissioning check.
func (d *Driver) SetObservedStepA(a float64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.res = resolution{kept: a}
	if d.cur != nil {
		d.cur.pairA = 0
	}
}

// observedLocked records the step s, where it is coarser than the one held, and
// says it once.
func (d *Driver) observedLocked(s float64) {
	if !(s > d.res.kept+ampEpsA) {
		return
	}
	d.res.kept = s
	if s > d.cfg.StepA+ampEpsA {
		d.c.say("load %s: its charger applies current in steps of %g A, coarser than the configured %g A, so it is commanded in steps of %g A; the configuration can state this as step_a: %g",
			d.name, s, d.cfg.StepA, s, s)
	}
}

// offered judges one reading of the current the charger offers, received at
// now: only while charging, under an accepted limit that no commissioning check
// sent (its probes are finer than the device on purpose), later than the load's
// response time after that limit was first sent, and two in a row agreeing.
// Each reading counts in one pair only. The caller holds the driver's mutex.
func (l *link) offered(a float64, now time.Time) {
	d := l.d
	if l.probe || d.unrefreshed || !l.sent || l.refused || l.status != "Charging" {
		l.pairA = 0
		return
	}
	if !now.After(l.changedAt.Add(d.cfg.ResponseTime)) {
		return
	}
	gap := math.Abs(a - l.sentA)
	if !(a > 0) || gap <= ampEpsA || gap >= offeredGapA-ampEpsA {
		l.pairA = 0
		return
	}
	if math.Abs(a-l.pairA) > ampEpsA {
		l.pairA = a
		return
	}
	l.pairA = 0
	d.observedLocked(multiple(d.cfg.StepA, a, func(s float64) bool {
		return s > gap+ampEpsA && s > d.res.kept+ampEpsA && wholeNumber(a/s)
	}))
}

// rejectedLocked is the charger rejecting a limit of a amps: a fraction of an
// amp starts a trial of whole amps, and a whole number ends one.
func (d *Driver) rejectedLocked(a float64) {
	switch {
	case !wholeNumber(a):
		d.res.whole = !d.res.noWhole && d.wholeStepLocked() > d.cfg.StepA+ampEpsA
	case d.res.whole:
		d.res.whole, d.res.noWhole = false, true
	}
}

// acceptedLocked is the charger accepting a limit of a amps: whole amps on
// trial are kept once it accepts them.
func (d *Driver) acceptedLocked(a float64) {
	d.res.noWhole = false
	if d.res.whole && a > 0 && wholeNumber(a) {
		d.res.whole = false
		d.observedLocked(d.wholeStepLocked())
	}
}
