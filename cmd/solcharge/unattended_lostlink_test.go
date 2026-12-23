package main

import (
	"math"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	scn "github.com/Resident-X/solcharge/internal/scenario"
)

// The lost-link walk: a short single-load script on the unattended-day rig in
// which the charger's link is lost three times while a standing policy's
// minimum-power allowance is its guaranteed draw. The first three gaps differ
// only in the minute the allowance's window ends (the policy's times are to the
// minute): after the gap has settled, one minute before the link returns, and the
// minute the link returns. In the fourth no window is open at any decision of the
// gap; in the fifth a window opens inside the gap.

// lostLinkGuaranteeW is the allowance the walk's policy sets, in watts.
const lostLinkGuaranteeW = 1380.0

// The minutes of the walk's script at which each gap's link comes back and the
// allowance's window ends; the three windows are the walk's three cases.
const (
	lostHeldUntil    = 12 // case A: ends after the gap has settled
	lostLapsesUntil  = 26 // case B: ends one minute before the gap's link returns
	lostSettlesUntil = 45 // case C: ends the minute the gap's link returns
	lostOpensAt      = 80 // case E: the window opens inside the gap, after the link is judged lost
	// the window stays open past the gap's settle on purpose: the guarantee is in force at every decision after it
	lostOpensUntil = 91
)

// The walk's last two gaps run at low solar, so the charger draws its floor
// and nothing more: F under a guarantee a little above that draw (near-miss), G
// under one equal to it (boundary; the configuration refuses a guarantee below
// the floor). Each window spans its whole gap.
const (
	lostFFrom, lostFUntil = 92, 105
	lostGFrom, lostGUntil = 109, 125
	lostFGuaranteeW       = 1480.0
	lostGGuaranteeW       = 1380.0
)

func lostLinkPolicy(d daySpec) string {
	const all = "      days: [mon, tue, wed, thu, fri, sat, sun]\n"
	wW := func(name string, from, until int, watts string) string {
		return "    - name: " + name + "\n      load: charger\n" + all + "      from: \"" + d.clock(from) +
			"\"\n      until: \"" + d.clock(until) + "\"\n      minimum_power_w: " + watts + "\n"
	}
	w := func(name string, from, until int) string { return wW(name, from, until, "1380") }
	return "standing_policy:\n  demands:\n" + w("held", 0, lostHeldUntil) + w("lapses", 14, lostLapsesUntil) + w("settles", 32, lostSettlesUntil) +
		w("opens", lostOpensAt, lostOpensUntil) +
		wW("above", lostFFrom, lostFUntil, "1480") + wW("equal", lostGFrom, lostGUntil, "1380") +
		// a surplus-only demand (a target and no deadline), so the charger draws spare
		// surplus where no allowance is open and has no guaranteed draw of its own
		"    - name: spare\n      load: charger\n" + all + "      from: \"00:00\"\n      until: \"00:00\"\n      target_kwh: 50\n" +
		"  priority:\n    - {load: charger, demand: held}\n    - {load: charger, demand: lapses}\n    - {load: charger, demand: settles}\n    - {load: charger, demand: opens}\n    - {load: charger, demand: above}\n    - {load: charger, demand: equal}\n    - {load: charger, demand: spare}\n"
}

func lostLinkStretches(name string, rise, gap, back int) []dayStretch {
	return lostLinkStretchesAt(name, rise, gap, back, 4400)
}

func lostLinkStretchesAt(name string, rise, gap, back int, solar float64) []dayStretch {
	m := func(n int) time.Duration { return time.Duration(n) * dayMin }
	return []dayStretch{
		{name: "rise" + name, d: m(rise), solar: solar, house: 400},
		{name: "gap" + name, d: m(gap), solar: solar, house: 400, down: true},
		{name: "back" + name, d: m(back), solar: solar, house: 400},
	}
}

var lostLinkScript = func() []dayStretch {
	var s []dayStretch
	s = append(s, lostLinkStretches("A", 6, 3, 3)...)
	s = append(s, dayStretch{name: "idleA", d: 2 * dayMin, solar: 4400, house: 400})
	s = append(s, lostLinkStretches("B", 10, 3, 3)...)
	s = append(s, dayStretch{name: "idleB", d: 2 * dayMin, solar: 4400, house: 400})
	s = append(s, lostLinkStretches("C", 10, 3, 3)...)
	s = append(s, dayStretch{name: "idleC", d: 2 * dayMin, solar: 4400, house: 400})
	s = append(s, lostLinkStretches("D", 10, 3, 3)...)
	s = append(s, dayStretch{name: "idleD", d: 2 * dayMin, solar: 4400, house: 400})
	s = append(s, lostLinkStretches("E", 10, 3, 3)...)
	// F, G: no spare solar (it equals the house load), so the charger draws
	// its guarantee
	s = append(s, dayStretch{name: "idleE", d: 2 * dayMin, solar: 4400, house: 400})
	s = append(s, lostLinkStretchesAt("F", 10, 6, 3, 400)...)
	s = append(s, dayStretch{name: "idleF", d: 4 * dayMin, solar: 400, house: 400})
	s = append(s, lostLinkStretchesAt("G", 8, 3, 3, 400)...)
	return s
}()

var (
	lostOnce sync.Once
	lostPlay *unattendedPlay
)

// sharedLostLinkDay is the walk's one played script, played by the first test
// to ask and read by each.
func sharedLostLinkDay(t *testing.T) *unattendedPlay {
	t.Helper()
	if testing.Short() {
		t.Skip("slow: a whole day of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
	lostOnce.Do(func() {
		lostPlay = playUnattendedDay(t, daySpec{scale: 1, tuning: fastDay.tuning, script: lostLinkScript, policy: lostLinkPolicy,
			demands: func(daySpec) []scn.Demand { return nil }})
	})
	if lostPlay == nil {
		t.Fatal("the lost-link script was not played")
	}
	return lostPlay
}

// lostGap is one gap as the persisted ledger and the charger's meter show it
// from outside: the decision that settled it (the one that books the energy the
// meter showed while the load was unobserved, filed under the lost link), the
// instant the ledger last booked anything before it, and the energy the
// charger's own meter shows over the time between.
type lostGap struct {
	settle       decision
	lastObs      time.Time
	unobservedWh float64
}

func (p *unattendedPlay) lostGap(t *testing.T, stretch string) lostGap {
	t.Helper()
	return p.lostGapWhere(t, stretch, func(dc decision) bool { return dc.unint[core.BindingLost] >= 1 })
}

func (dc decision) imported() float64 { return dc.d.IntendedWh + dc.d.UnintendedWh }

// lostGapOfIntended is the gap whose import is intended in whole or nearly so,
// so nothing is filed under the lost link to find it by: the first decision of
// the stretch that books more than a few decisions' worth of import at once.
func (p *unattendedPlay) lostGapOfIntended(t *testing.T, stretch string) lostGap {
	t.Helper()
	return p.lostGapWhere(t, stretch, func(dc decision) bool { return dc.imported() > 10 })
}

func (p *unattendedPlay) lostGapWhere(t *testing.T, stretch string, settles func(decision) bool) lostGap {
	t.Helper()
	ds := p.decisions("charger")
	for i, dc := range ds {
		if dc.from.Before(p.begins[stretch]) || !settles(dc) {
			continue
		}
		g := lostGap{settle: dc}
		for j := i - 1; j >= 0; j-- {
			if ds[j].d.Sum() > 0 {
				g.lastObs = ds[j].to
				break
			}
		}
		if g.lastObs.IsZero() || !g.lastObs.Before(dc.from.Add(time.Second)) {
			t.Fatalf("%s: the ledger booked nothing before the gap settled", stretch)
		}
		g.unobservedWh = meterAt(p.samples, dc.from) - meterAt(p.samples, g.lastObs)
		return g
	}
	t.Fatalf("%s: no decision settled a lost-link gap", stretch)
	return lostGap{}
}

func (g lostGap) imported() float64 { return g.settle.imported() }

// checkLostGapIsImport is REQ-UNOBSERVED-ENERGY-001.C2 and
// JRN-UNATTENDED-DAY-001.C2 for any gap: the energy the meter showed while the
// load was unobserved is booked as import, none of it as solar, and every unit
// of it is intended or attributed to the lost link; the charger drew above
// its guarantee through it, so there is a rest to attribute.
func (p *unattendedPlay) checkLostGapIsImport(t *testing.T, name string, g lostGap) {
	t.Helper()
	span := g.settle.from.Sub(g.lastObs)
	if span < dayMin || g.unobservedWh/span.Hours() < lostLinkGuaranteeW+100 {
		t.Fatalf("%s: the charger drew %.1f Wh over the %s it was unobserved: not above its guarantee, so the gap shows nothing", name, g.unobservedWh, span)
	}
	// the meter's increase over the gap is booked as import, to the meter's
	// rounding and the draw over the decision bound: the measured power the
	// program counted before the gap may be that much older than its last
	// decision
	drawn := p.drawn("charger", dayWindow{a: g.settle.from, b: g.settle.to})
	peak := p.maxW(g.lastObs.Add(-dayMin), g.settle.to, chargerW)
	tol := accountingRoundingWh + peak*p.inst.Tuning().DecisionBound.Hours()
	if got := g.imported(); got < g.unobservedWh-tol || got > g.unobservedWh+drawn+tol {
		t.Errorf("%s: %.2f Wh imported at the settling decision, the meter showed %.2f Wh unobserved (and %.2f Wh over the decision)", name, got, g.unobservedWh, drawn)
	}
	// never solar: only what the charger drew over the settling decision's own
	// span, which it was observed for, is solar
	if g.settle.d.SolarWh > drawn+1 {
		t.Errorf("%s: %.2f Wh of solar booked at the settling decision, the charger drew %.2f Wh over it: unobserved energy was counted as solar", name, g.settle.d.SolarWh, drawn)
	}
	// every unit is intended or attributed: the unintended part is all filed
	// under the lost link
	if lost := g.settle.unint[core.BindingLost]; math.Abs(lost-g.settle.d.UnintendedWh) > 0.5 {
		t.Errorf("%s: %.2f Wh unintended, %.2f Wh of it attributed to the lost link (%v)", name, g.settle.d.UnintendedWh, lost, g.settle.unint)
	}
	if g.settle.d.UnintendedWh < 1 {
		t.Errorf("%s: no rest above the guarantee was attributed", name)
	}
}

// guaranteeWh is the guarantee over the time from a to b, in watt-hours.
func guaranteeWh(a, b time.Time) float64 { return lostLinkGuaranteeW * b.Sub(a).Hours() }

// lostSlackWh is how far the credit may differ from the guarantee over the time
// in force, in watt-hours. The program decides about every three and a half
// seconds and credits the stretch that ends at the first decision past the end
// of the guarantee, so the differences observed on this deterministic virtual
// day are under 0.4 Wh; the slack relies on that alignment, and one decision's
// full credit (about 1.3 Wh) would exceed it.
const lostSlackWh = 0.5

// REQ-UNOBSERVED-ENERGY-001.C2, JRN-UNATTENDED-DAY-001.C2: with the guarantee
// in force at every decision of the gap, the gap's import up to the guarantee
// over the gap is intended and the rest is attributed to the lost link.
func TestLostLinkUnderAGuaranteeHeldThroughoutIsIntendedUpToIt(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	p := sharedLostLinkDay(t)
	g := p.lostGap(t, "gapA")
	p.checkLostGapIsImport(t, "held", g)
	want := guaranteeWh(g.lastObs, g.settle.to)
	if math.Abs(g.settle.d.IntendedWh-want) > lostSlackWh {
		t.Errorf("held throughout: %.2f Wh intended, the guarantee over the gap is %.2f Wh", g.settle.d.IntendedWh, want)
	}
}

// REQ-UNOBSERVED-ENERGY-001.C2, JRN-UNATTENDED-DAY-001.C2: near-miss, the
// guarantee ends one minute before the gap settles and does not return: the
// intended import is the guarantee over the time it was in force, less than a
// guarantee held throughout would credit, and the rest is attributed.
func TestLostLinkWhereTheGuaranteeLapsesInsideTheGapIsIntendedOnlyWhileInForce(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	p := sharedLostLinkDay(t)
	g := p.lostGap(t, "gapB")
	p.checkLostGapIsImport(t, "lapses", g)
	lapse := dayStart.Add(time.Duration(lostLapsesUntil) * dayMin)
	if !g.lastObs.Before(lapse) || !lapse.Before(g.settle.from) {
		t.Fatalf("the guarantee ends at %s, outside the gap %s to %s", lapse, g.lastObs, g.settle.from)
	}
	inForce := guaranteeWh(g.lastObs, lapse)
	if got := g.settle.d.IntendedWh; math.Abs(got-inForce) > lostSlackWh {
		t.Errorf("lapses inside the gap: %.2f Wh intended, the guarantee over the time in force is %.2f Wh", got, inForce)
	}
	if throughout := guaranteeWh(g.lastObs, g.settle.to); g.settle.d.IntendedWh > throughout-lostSlackWh*3 {
		t.Errorf("lapses inside the gap: %.2f Wh intended, no less than the %.2f Wh a guarantee held throughout credits", g.settle.d.IntendedWh, throughout)
	}
}

// REQ-UNOBSERVED-ENERGY-001.C2, JRN-UNATTENDED-DAY-001.C2: boundary, the
// guarantee ends the minute the gap settles, after every decision inside it,
// so the gap counts as covered throughout and is credited in full.
func TestLostLinkWhereTheGuaranteeLapsesAtTheSettlingDecisionIsCreditedInFull(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	p := sharedLostLinkDay(t)
	g := p.lostGap(t, "gapC")
	p.checkLostGapIsImport(t, "settles", g)
	lapse := dayStart.Add(time.Duration(lostSettlesUntil) * dayMin)
	if !g.settle.to.After(lapse) || !g.settle.from.Before(lapse) {
		t.Fatalf("the settling decision %s to %s does not straddle the guarantee's end at %s", g.settle.from, g.settle.to, lapse)
	}
	want := guaranteeWh(g.lastObs, g.settle.to)
	if got := g.settle.d.IntendedWh; math.Abs(got-want) > lostSlackWh {
		t.Errorf("lapses at the settling decision: %.2f Wh intended, the guarantee over the whole gap is %.2f Wh", got, want)
	}
}

// REQ-UNOBSERVED-ENERGY-001.C2, JRN-UNATTENDED-DAY-001.C2: no guarantee in force
// at any decision of the gap (the last window ended before the link was lost and
// none returns): nothing is intended, every unit of the gap's import is
// unintended and attributed to the lost link.
func TestLostLinkWithNoGuaranteeInForceIsAllUnintended(t *testing.T) {
	p := sharedLostLinkDay(t)
	g := p.lostGap(t, "gapD")
	p.checkLostGapIsImport(t, "none", g)
	if !g.lastObs.After(dayStart.Add(time.Duration(lostSettlesUntil) * dayMin)) {
		t.Fatalf("the last window ends at minute %d, not before the gap's last observed decision %s", lostSettlesUntil, g.lastObs)
	}
	if got := g.settle.d.IntendedWh; got > lostSlackWh {
		t.Errorf("no guarantee in force: %.2f Wh intended, want none", got)
	}
}

// REQ-UNOBSERVED-ENERGY-001.C2, JRN-UNATTENDED-DAY-001.C2: the guarantee is
// absent at the start of the gap and begins inside it: the intended import is
// the guarantee over the time it was in force, which is less than the guarantee
// over the whole gap, and the rest is attributed.
func TestLostLinkWhereTheGuaranteeBeginsInsideTheGapIsIntendedOnlyWhileInForce(t *testing.T) {
	p := sharedLostLinkDay(t)
	g := p.lostGap(t, "gapE")
	p.checkLostGapIsImport(t, "begins", g)
	open := dayStart.Add(time.Duration(lostOpensAt) * dayMin)
	if !g.lastObs.Before(open) || !open.Before(g.settle.from) {
		t.Fatalf("the guarantee begins at %s, outside the gap %s to %s", open, g.lastObs, g.settle.from)
	}
	// The guarantee is in force from the minute it opens; the program learns it
	// at its first decision after that, so the credit is at most the guarantee
	// over the time in force and falls short of it by under one decision's worth.
	inForce := guaranteeWh(open, g.settle.to)
	late := lostLinkGuaranteeW * p.inst.Tuning().DecisionBound.Hours()
	got := g.settle.d.IntendedWh
	if got > inForce+lostSlackWh || got < inForce-late {
		t.Errorf("begins inside the gap: %.2f Wh intended, the guarantee over the time in force is %.2f Wh (at most %.2f Wh less)", got, inForce, late)
	}
	if whole := guaranteeWh(g.lastObs, g.settle.to); got > whole-lostLinkGuaranteeW*dayMin.Hours() {
		t.Errorf("begins inside the gap: %.2f Wh intended, not a minute less than the %.2f Wh a guarantee held throughout credits", got, whole)
	}
}

// checkLostGapUnderGuarantee is REQ-UNOBSERVED-ENERGY-001.C2 for a gap where
// the guarantee is in force throughout and the charger's draw is within a
// stated step of it: the gap's import is booked as import and never as solar,
// no more of it is intended than the meter showed, and the unintended part
// (the draw above the guarantee, if any) is filed under the lost link.
func (p *unattendedPlay) checkLostGapUnderGuarantee(t *testing.T, name string, g lostGap) (rateW float64) {
	t.Helper()
	span := g.settle.from.Sub(g.lastObs)
	if span < dayMin {
		t.Fatalf("%s: the gap spans only %s", name, span)
	}
	rateW = g.unobservedWh / span.Hours()
	drawn := p.drawn("charger", dayWindow{a: g.settle.from, b: g.settle.to})
	peak := p.maxW(g.lastObs.Add(-dayMin), g.settle.to, chargerW)
	tol := accountingRoundingWh + peak*p.inst.Tuning().DecisionBound.Hours()
	if got := g.imported(); got < g.unobservedWh-tol || got > g.unobservedWh+drawn+tol {
		t.Errorf("%s: %.2f Wh imported at the settling decision, the meter showed %.2f Wh unobserved (and %.2f Wh over the decision)", name, got, g.unobservedWh, drawn)
	}
	if g.settle.d.SolarWh > drawn+1 {
		t.Errorf("%s: %.2f Wh of solar booked at the settling decision, the charger drew %.2f Wh over it", name, g.settle.d.SolarWh, drawn)
	}
	if lost := g.settle.unint[core.BindingLost]; math.Abs(lost-g.settle.d.UnintendedWh) > 0.5 {
		t.Errorf("%s: %.2f Wh unintended, %.2f Wh of it attributed to the lost link (%v)", name, g.settle.d.UnintendedWh, lost, g.settle.unint)
	}
	return rateW
}

// REQ-UNOBSERVED-ENERGY-001.C2, JRN-UNATTENDED-DAY-001.C2: near-miss, the
// guarantee is in force throughout and the charger draws a little less than it
// (its draw steps in whole increments of current, so the guarantee falls
// between two): everything the meter showed is intended, none is attributed to
// the lost link, and no more is intended than the meter showed, though the
// guarantee over the gap is more.
func TestLostLinkWhereTheChargerDrawsJustBelowTheGuaranteeIsIntendedOnlyUpToWhatItDrew(t *testing.T) {
	p := sharedLostLinkDay(t)
	g := p.lostGapOfIntended(t, "gapF")
	rate := p.checkLostGapUnderGuarantee(t, "below", g)
	if rate >= lostFGuaranteeW || rate < lostFGuaranteeW-150 {
		t.Fatalf("the charger drew %.1f W, not just below its %.0f W guarantee", rate, lostFGuaranteeW)
	}
	intended := g.settle.d.IntendedWh
	if intended > g.unobservedWh+lostSlackWh {
		t.Errorf("below the guarantee: %.2f Wh intended, the meter showed %.2f Wh unobserved", intended, g.unobservedWh)
	}
	if over := guaranteeWh2(lostFGuaranteeW, g.lastObs, g.settle.to); intended > over-3 {
		t.Errorf("below the guarantee: %.2f Wh intended, within 3 Wh of the %.2f Wh the guarantee over the gap covers: credited past what the charger drew", intended, over)
	}
	if g.settle.d.UnintendedWh > 1 {
		t.Errorf("below the guarantee: %.2f Wh attributed, all of it was within the guarantee (%v)", g.settle.d.UnintendedWh, g.settle.unint)
	}
}

// REQ-UNOBSERVED-ENERGY-001.C2, JRN-UNATTENDED-DAY-001.C2: boundary, the
// charger draws exactly its guarantee (the least the load can be given): the
// whole import is intended and none is attributed.
func TestLostLinkWhereTheChargerDrawsExactlyTheGuaranteeIsAllIntended(t *testing.T) {
	p := sharedLostLinkDay(t)
	g := p.lostGapOfIntended(t, "gapG")
	rate := p.checkLostGapUnderGuarantee(t, "equal", g)
	if math.Abs(rate-lostGGuaranteeW) > 1 {
		t.Fatalf("the charger drew %.1f W, not exactly its %.0f W guarantee", rate, lostGGuaranteeW)
	}
	want := guaranteeWh2(lostGGuaranteeW, g.lastObs, g.settle.to)
	if got := g.settle.d.IntendedWh; math.Abs(got-want) > 1.5 {
		t.Errorf("equal to the guarantee: %.2f Wh intended, the guarantee over the gap is %.2f Wh", got, want)
	}
	if g.settle.d.UnintendedWh > 1 {
		t.Errorf("equal to the guarantee: %.2f Wh attributed, want none (%v)", g.settle.d.UnintendedWh, g.settle.unint)
	}
}

// guaranteeWh2 is a guarantee of w watts over the time from a to b, in watt-hours.
func guaranteeWh2(w float64, a, b time.Time) float64 { return w * b.Sub(a).Hours() }
