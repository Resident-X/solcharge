package main

import (
	"bytes"
	"io"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/simcp"
)

// The journey walks play a journey through the released program on the one
// release rig: the entry point its binary runs, over real links, in virtual
// time (DEC-ONE-SIMULATED-SITE). Each walk states its load's entry and its
// simulated device through relOpt.

// walkStated walks one installer's stated characteristics from commissioning
// into control: the load entry states stated, the simulated charger behaves as
// sim sets it, the commissioning check runs through the entry point, and the
// control mode then plays day. It gives the commissioning output and exit
// code, what the control mode sent and the simulated site's record of it.
func walkStated(t *testing.T, stated string, sim func(*simcp.ChargePoint), day []relSeg) (commOut string, commCode int, sent []relEvent, played []relSample) {
	t.Helper()
	r := newRelRig(t, shortDay().tuning, time.Time{}, relOpt{load: stated, sim: sim})
	r.pubOn = true
	r.solar = func(time.Time) float64 { return 9000 }
	r.step = time.Second
	// the link's own lines are written as it closes, after the run returns
	out, errOut := &safeBuf{}, &safeBuf{}
	commCode = run([]string{"commission", r.path}, out, errOut)
	commOut = out.String() + errOut.String()
	from := len(r.sample)
	code, log, tap := r.control(func() { r.play(day) })
	if code != exitOK {
		t.Fatalf("the control mode exited %d:\n%s", code, log)
	}
	return commOut, commCode, sendsOf(tap.events()), r.sample[from:]
}

func sendsOf(ev []relEvent) []relEvent {
	var out []relEvent
	for _, e := range ev {
		if e.kind == "send" {
			out = append(out, e)
		}
	}
	return out
}

// checkPaced asserts what control must keep to on the stated values: every
// level sent is a whole multiple of the stated resolution, and no raise
// follows a change sooner than the stated response time. It gives how many
// raises above the floor it saw.
func checkPaced(t *testing.T, sent []relEvent, resolution float64, response time.Duration) (raises int) {
	t.Helper()
	var level float64
	var lastChange time.Time
	for _, e := range sent {
		l := e.p.Level()
		if q := l / resolution; math.Abs(q-math.Round(q)) > 1e-9 {
			t.Errorf("at %s a level of %v A was sent, not a whole multiple of the stated %v A", e.at, l, resolution)
		}
		if l != level {
			if l > level && !lastChange.IsZero() && e.at.Sub(lastChange) < response {
				t.Errorf("at %s the level was raised to %v A only %s after the change at %s, inside the stated %s", e.at, l, e.at.Sub(lastChange), lastChange, response)
			}
			if l > level && l > 6 {
				raises++
			}
			level, lastChange = l, e.at
		}
	}
	return raises
}

// steps is a day whose surplus rises in steps, each lasting d, so a load that
// may be raised is raised more than once.
func steps(d time.Duration) []relSeg {
	var out []relSeg
	for _, w := range []float64{1500, 2500, 3500, 4500, 5500, 6500, 6500, 6500} {
		out = append(out, relSeg{d: d, solar: w})
	}
	return out
}

// climb is steps followed by a raise at a surplus above the earlier ones and a
// fall to the floor's worth just after it: the reduction that follows is a
// cut, which no response time holds back.
func climb(d time.Duration) []relSeg {
	return append(steps(d), relSeg{d: 0, solar: 9500, do: untilRaised}, relSeg{d: 30 * time.Second, solar: 1800})
}

// untilRaised plays on, in the rig's own steps, until the control mode has
// raised the load once more.
func untilRaised(r *relRig) {
	raises := func() (n int) {
		var last float64
		for _, e := range sendsOf(r.tap.events()) {
			if e.p.Level() > last {
				n++
			}
			last = e.p.Level()
		}
		return n
	}
	n := raises()
	for end := r.vclk.Now().Add(15 * time.Minute); r.vclk.Now().Before(end); {
		r.advance(time.Second)
		if raises() > n {
			return
		}
	}
	r.t.Error("the load was never raised again")
}

// cutAfterRaise is the time from the last raise to the first lower level sent
// after it, and whether there was one.
func cutAfterRaise(sent []relEvent) (time.Duration, bool) {
	var raiseAt, cutAt time.Time
	var level float64
	for _, e := range sent {
		l := e.p.Level()
		switch {
		case l > level:
			raiseAt, cutAt = e.at, time.Time{}
		case l < level && cutAt.IsZero():
			cutAt = e.at
		}
		level = l
	}
	if raiseAt.IsZero() || cutAt.IsZero() {
		return 0, false
	}
	return cutAt.Sub(raiseAt), true
}

// JRN-CONFIGURE-SITE-001.C8: a device slower and coarser than its type
// declares, stated as such, passes commissioning and is then controlled on the
// stated values: every level a whole multiple of the stated resolution, no
// raise sooner than the stated response time after a change, and a cut not
// held back by it.
func TestWalkStatedSlowerAndCoarserDeviceIsControlledOnStatedValues(t *testing.T) {
	out, code, sent, _ := walkStated(t, "    response_time: 40s\n    resolution_a: 2\n    step_a: 2\n",
		func(cp *simcp.ChargePoint) { cp.SetSlowResponse(25 * time.Second); cp.SetCoarserResolution(2) }, climb(90*time.Second))
	if code != exitOK || !strings.Contains(out, "load charger: commissioning check PASSED") {
		t.Fatalf("a device within its stated values failed commissioning: exit %d\n%s", code, out)
	}
	if n := checkPaced(t, sent, 2, 40*time.Second); n < 2 {
		t.Errorf("the load was raised %d times above its floor, want at least 2 for the pacing to be shown", n)
	}
	if d, ok := cutAfterRaise(sent); !ok || d >= 40*time.Second {
		t.Errorf("the cut after the last raise came %v later (found %v), want it sooner than the stated 40s: a cut is not held back", d, ok)
	}
}

// JRN-CONFIGURE-SITE-001.C8: a device quicker and finer than its type
// declares, stated as such, is controlled on the stated values: levels in
// whole multiples of the finer resolution, raises paced by the shorter time.
func TestWalkStatedQuickerAndFinerDeviceIsControlledOnStatedValues(t *testing.T) {
	out, code, sent, _ := walkStated(t, "    response_time: 4s\n    resolution_a: 0.25\n    step_a: 0.25\n",
		nil, climb(30*time.Second))
	if code != exitOK || !strings.Contains(out, "load charger: commissioning check PASSED") {
		t.Fatalf("a device within its stated values failed commissioning: exit %d\n%s", code, out)
	}
	if n := checkPaced(t, sent, 0.25, 4*time.Second); n < 2 {
		t.Errorf("the load was raised %d times above its floor, want at least 2", n)
	}
	if d, ok := cutAfterRaise(sent); !ok || d > 10*time.Second {
		t.Errorf("the cut after the last raise came %v later (found %v), want it within a site measurement or two", d, ok)
	}
	// the finer resolution is used: some level is not a multiple of the
	// device type's 0.5 A
	fine := false
	for _, e := range sent {
		fine = fine || math.Mod(e.p.Level()*2, 1) != 0
	}
	if !fine {
		t.Error("no level finer than the device type's 0.5 A was sent")
	}
}

// JRN-CONFIGURE-SITE-001.C8: a device slower than its stated response time
// fails the commissioning check naming the key to state, and the load is not
// controlled on the stated values: it is never raised above its floor.
func TestWalkDeviceSlowerThanStatedFailsAndIsNeverRaised(t *testing.T) {
	out, code, sent, played := walkStated(t, "    response_time: 20s\n",
		func(cp *simcp.ChargePoint) { cp.SetSlowResponse(25 * time.Second) }, steps(90*time.Second))
	if code != exitRefused || !strings.Contains(out, "load charger: commissioning check FAILED") || !strings.Contains(out, "response_time") {
		t.Fatalf("a device slower than its stated 20s: exit %d\n%s", code, out)
	}
	if len(sent) == 0 {
		t.Fatal("the control mode never decided")
	}
	for _, e := range sent {
		if e.p.Level() > 6 {
			t.Errorf("at %s the uncommissioned load was sent %v A, above its floor", e.at, e.p.Level())
		}
	}
	for _, s := range played {
		if s.drawW > relFloorW+1 {
			t.Errorf("at %s the simulated charger drew %v W, above the floor", s.at, s.drawW)
		}
	}
}

// JRN-CONFIGURE-SITE-001.C8: a device that responds exactly at the stated
// response time passes the check and is controlled on the stated values.
func TestWalkDeviceRespondingExactlyAtStatedTimePassesAndIsControlled(t *testing.T) {
	out, code, sent, _ := walkStated(t, "    response_time: 40s\n    resolution_a: 2\n    step_a: 2\n",
		func(cp *simcp.ChargePoint) { cp.SetSlowResponse(40 * time.Second); cp.SetCoarserResolution(2) }, climb(90*time.Second))
	if code != exitOK || !strings.Contains(out, "load charger: commissioning check PASSED") {
		t.Fatalf("a device responding exactly at its stated 40s: exit %d\n%s", code, out)
	}
	if n := checkPaced(t, sent, 2, 40*time.Second); n < 2 {
		t.Errorf("the load was raised %d times above its floor, want at least 2", n)
	}
}

// staleWalk is one played stretch where the site's measurements go stale
// while the load draws, through the released program: the load draws at a
// high level on a steady surplus, the site's last reading before the stretch
// is received at last, the next one resumeAfter later, and the energy ledger
// the program persists is read as the stretch begins and after the run.
type staleWalk struct {
	r             *relRig
	fresh         time.Duration
	last          time.Time
	before, after core.Ledger
	decided       map[time.Time]bool
}

func walkSiteStale(t *testing.T, resumeAfter time.Duration) *staleWalk {
	t.Helper()
	r := newRelRig(t, shortDay().tuning+"\nstate_write_interval: 1s", time.Time{})
	r.pubOn = true
	r.solar = func(time.Time) float64 { return 9000 }
	r.step = time.Second
	var out, errOut bytes.Buffer
	if code := run([]string{"commission", r.path}, &out, &errOut); code != exitOK {
		t.Fatalf("the commissioning check did not pass: exit %d\n%s%s", code, out.String(), errOut.String())
	}
	inst, c := read(r.path, io.Discard, io.Discard)
	if inst == nil {
		t.Fatalf("the file is refused: %d", c)
	}
	w := &staleWalk{r: r, fresh: inst.Site().Grid.Freshness, decided: map[time.Time]bool{}}
	code, log, tap := r.control(func() {
		// the surplus lifts the load well above its floor
		r.advance(2 * time.Minute)
		// the last reading before the stretch is received at an instant the
		// walk names, on half-second steps, so the stretch's own instants are exact
		r.step = 500 * time.Millisecond
		r.every = 5 * time.Second
		r.last = r.vclk.Now()
		r.advance(5 * time.Second)
		w.last = r.last
		r.pubOn = false
		// the ledger as persisted when the stretch begins: the rig has held the
		// clock until every write handed to the state file is on it
		w.before = readLedgerIfAny(r.dir)
		r.advance(w.last.Add(resumeAfter).Sub(r.vclk.Now()) - r.step)
		r.pubOn, r.last = true, time.Time{}
		r.advance(8 * time.Second)
	})
	if code != exitOK {
		t.Fatalf("the control mode exited %d:\n%s", code, log)
	}
	for _, e := range sendsOf(tap.events()) {
		w.decided[e.at] = true
	}
	w.after = readLedgerIfAny(r.dir)
	// The ledger read as the stretch begins is the one persisted on the last
	// fresh reading: one persisted earlier would count part of the fresh
	// interval as stale, one persisted later part of the stale stretch as
	// fresh (PER-MAINTAINER-001.C2).
	if w.before.At.Before(w.last) {
		t.Fatalf("the ledger read as the stretch began was persisted at %s, before the last fresh reading at %s", w.before.At, w.last)
	}
	if w.before.At.IsZero() || w.before.At.After(w.last.Add(time.Second)) || !w.after.At.After(w.last.Add(resumeAfter)) {
		t.Fatalf("the ledger was persisted at %s as the stretch began (last reading %s) and %s after it", w.before.At, w.last, w.after.At)
	}
	return w
}

// wh is the energy the simulated charger's meter counted from a to b.
func (w *staleWalk) wh(a, b time.Time) float64 {
	return meterAt(w.r.sample, b) - meterAt(w.r.sample, a)
}

// deltas are the solar and import energy the program persisted for the load
// between the two ledger reads.
func (w *staleWalk) deltas() (solar, imp float64) {
	b, a := w.before.Loads[accountingLoadName].Total, w.after.Loads[accountingLoadName].Total
	return a.SolarWh - b.SolarWh, a.IntendedWh + a.UnintendedWh - b.IntendedWh - b.UnintendedWh
}

const staleTolWh = 2.0

// JRN-REVIEW-ENERGY-001.C3: a reading just inside the freshness bound still
// counts, so the load's energy while the last reading ages is counted from the
// measurements as usual: solar, and none of it import.
func TestWalkReadingJustInsideTheBoundIsCountedFromMeasurements(t *testing.T) {
	w := walkSiteStale(t, 58*time.Second) // the newest reading is 57.5 s old at the last decision before the next
	solar, imp := w.deltas()
	span := w.wh(w.before.At, w.after.At)
	if span < 20 {
		t.Fatalf("the load drew only %.2f Wh over the stretch; the walk shows nothing", span)
	}
	if imp > staleTolWh {
		t.Errorf("%.2f Wh of the load's energy was counted as import on readings inside the bound", imp)
	}
	if solar < span-staleTolWh {
		t.Errorf("solar is %.2f Wh, the load drew %.2f Wh: energy on a reading inside the bound was not counted from the measurements", solar, span)
	}
}

// staleAt asserts what the persisted energy holds when the readings are stale
// at every decision from the one at first to the one at lastStale (offsets
// from the last reading): the energy drawn over the intervals those decisions
// end is import, and none of it solar.
func (w *staleWalk) staleAt(t *testing.T, first, lastStale time.Duration) {
	t.Helper()
	for _, off := range []time.Duration{first, lastStale} {
		if !w.decided[w.last.Add(off)] {
			t.Fatalf("no decision was taken %s after the last reading, so the walk does not reach its instant", off)
		}
	}
	from, to := w.last.Add(first-2500*time.Millisecond), w.last.Add(lastStale)
	stale := w.wh(from, to)
	if stale < 5 {
		t.Fatalf("the load drew only %.2f Wh over the stale stretch; the walk shows nothing", stale)
	}
	solar, imp := w.deltas()
	all := w.wh(w.before.At, w.after.At)
	if imp < stale-staleTolWh {
		t.Errorf("import is %.2f Wh, the load drew %.2f Wh while readings were stale (from %s to %s)", imp, stale, from, to)
	}
	if limit := all - stale + staleTolWh; solar > limit {
		t.Errorf("solar is %.2f Wh, more than the %.2f Wh the load drew while readings were fresh: stale energy was counted as solar", solar, limit)
	}
}

// JRN-REVIEW-ENERGY-001.C3: a reading exactly at the freshness bound is
// stale, and the interval it covers is import and none of it solar.
func TestWalkReadingExactlyAtTheBoundIsStaleAndItsIntervalIsImport(t *testing.T) {
	w := walkSiteStale(t, 63*time.Second) // decisions at 60 s and 62.5 s are stale; the next reading arrives at 63 s
	w.staleAt(t, w.fresh, w.fresh+2500*time.Millisecond)
}

// JRN-REVIEW-ENERGY-001.C3: energy drawn while the site's measurements stay
// stale is counted as import and none of it as solar.
func TestWalkEnergyDrawnWhileSiteMeasurementsStaleIsImportNotSolar(t *testing.T) {
	w := walkSiteStale(t, 90*time.Second)
	w.staleAt(t, w.fresh, 87500*time.Millisecond)
}

// JRN-CONFIGURE-SITE-001.C8 near-miss: a device whose steps are coarser than
// the resolution stated for it fails the check naming the key to state, and
// the load is not controlled on the stated values: it is never raised above
// its floor.
func TestWalkDeviceCoarserThanStatedResolutionFailsAndIsNeverRaised(t *testing.T) {
	out, code, sent, played := walkStated(t, "    resolution_a: 0.5\n    step_a: 0.5\n",
		func(cp *simcp.ChargePoint) { cp.SetCoarserResolution(2) }, steps(90*time.Second))
	if code != exitRefused || !strings.Contains(out, "load charger: commissioning check FAILED") || !strings.Contains(out, "resolution") {
		t.Fatalf("a device coarser than its stated 0.5 A: exit %d\n%s", code, out)
	}
	if len(sent) == 0 {
		t.Fatal("the control mode never decided")
	}
	for _, e := range sent {
		if e.p.Level() > 6 {
			t.Errorf("at %s the uncommissioned load was sent %v A, above its floor", e.at, e.p.Level())
		}
	}
	for _, s := range played {
		if s.drawW > relFloorW+1 {
			t.Errorf("at %s the simulated charger drew %v W, above the floor", s.at, s.drawW)
		}
	}
}

// JRN-CONFIGURE-SITE-001.C8 boundary: a device whose steps are exactly the
// stated resolution passes the check and is controlled on the stated value.
func TestWalkDeviceStepsExactlyAtStatedResolutionPassesAndIsControlled(t *testing.T) {
	out, code, sent, _ := walkStated(t, "    resolution_a: 2\n    step_a: 2\n",
		func(cp *simcp.ChargePoint) { cp.SetCoarserResolution(2) }, steps(60*time.Second))
	if code != exitOK || !strings.Contains(out, "load charger: commissioning check PASSED") {
		t.Fatalf("a device whose steps are exactly its stated 2 A: exit %d\n%s", code, out)
	}
	if n := checkPaced(t, sent, 2, 0); n < 2 {
		t.Errorf("the load was raised %d times above its floor, want at least 2", n)
	}
}
