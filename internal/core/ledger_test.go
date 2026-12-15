package core_test

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	. "github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/site"
)

const tol = 1e-6

// leg is one load's part of a ledger tick: what it draws and what it is
// entitled to, its rank and group.
type leg struct {
	name       string
	drawW      float64
	forcedW    float64 // a forced run's set power, the guaranteed draw
	allowanceW float64 // a minimum-power allowance, the guaranteed draw
	rank       int
	group      string
	staleDraw  bool
	lost       bool
	lastDrawW  float64 // the latest plausible draw a stale draw counts
}

// tickOf is one decision's accounting inputs at now.
func tickOf(now time.Time, gridW, batteryW float64, staleSite bool, legs ...leg) (site.Config, site.Inputs, []core.LedgerLoad) {
	cfg := Cfg
	cfg.Site.BatteryDeclared = true
	cfg.Site.Battery = site.Bounds{MaxAge: time.Minute, Min: -10000, Max: 10000}
	siteIn := site.Inputs{Grid: R(gridW, now), Battery: R(batteryW, now)}
	if staleSite {
		siteIn.Grid = R(gridW, now.Add(-time.Hour))
	}
	var ls []core.LedgerLoad
	for _, l := range legs {
		in := Fresh(now)
		in.Site = siteIn
		in.LoadDraw = R(l.drawW, now)
		in.AllowanceW = l.allowanceW
		if l.forcedW > 0 {
			in.Request = core.Request{Kind: core.RequestForced, W: l.forcedW}
		}
		next := core.State{DrawW: l.drawW, DrawSeen: true}
		if l.staleDraw {
			in.LoadDraw = R(l.drawW, now.Add(-time.Hour))
			next.DrawW = l.lastDrawW
		}
		if l.lost {
			in.LastReport = time.Time{}
		}
		ls = append(ls, core.LedgerLoad{Name: l.name, Cfg: cfg, In: in, Next: next, Rank: l.rank, Group: l.group})
	}
	return cfg.Site, siteIn, ls
}

// run accounts a first decision, which only records entitlements, and then
// one interval of dt in which the legs draw as given.
func run(prev core.Ledger, now time.Time, dt time.Duration, gridW, batteryW float64, staleSite bool, legs ...leg) core.Ledger {
	if prev.At.IsZero() {
		sc, si, ls := tickOf(now.Add(-dt), 0, 0, false, legs...)
		prev = core.Account(prev, sc, si, ls, time.Minute, time.UTC, now.Add(-dt))
	}
	sc, si, ls := tickOf(now, gridW, batteryW, staleSite, legs...)
	return core.Account(prev, sc, si, ls, time.Minute, time.UTC, now)
}

func near(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s = %.6f Wh, want %.6f", what, got, want)
	}
}

// wh is the energy of w watts over 10 s of the helper's interval, in Wh.
func wh(w float64) float64 { return w * 10 / 3600 }

func classesIs(t *testing.T, what string, c core.Classes, solarW, intendedW, unintendedW float64) {
	t.Helper()
	near(t, what+" solar", c.SolarWh, wh(solarW))
	near(t, what+" intended", c.IntendedWh, wh(intendedW))
	near(t, what+" unintended", c.UnintendedWh, wh(unintendedW))
}

var t1 = At(10 * time.Second)

// REQ-INTENDED-IMPORT-001.C5: guaranteed draws claim
// surplus in rank order and only the uncovered part is intended import.
func TestLedgerGuaranteedDrawTakesSurplusInRankOrder(t *testing.T) {
	car := leg{name: "car", drawW: 2000, forcedW: 2000, rank: 0}
	hw := leg{name: "hw", drawW: 1000, allowanceW: 1000, rank: 1}
	l := run(core.Ledger{}, t1, 10*time.Second, 500, 0, false, car, hw) // surplus 2.5 kW
	classesIs(t, "car", l.Loads["car"].Total, 2000, 0, 0)
	classesIs(t, "hw", l.Loads["hw"].Total, 500, 500, 0)

	l = run(core.Ledger{}, t1, 10*time.Second, 1500, 0, false, car, hw) // surplus 1.5 kW
	classesIs(t, "car", l.Loads["car"].Total, 1500, 500, 0)
	classesIs(t, "hw", l.Loads["hw"].Total, 0, 1000, 0)

	// Rank, not the order of the loads, decides who is covered first.
	hw.rank, car.rank = 0, 1
	l = run(core.Ledger{}, t1, 10*time.Second, 1500, 0, false, car, hw)
	classesIs(t, "hw", l.Loads["hw"].Total, 1000, 0, 0)
	classesIs(t, "car", l.Loads["car"].Total, 500, 1500, 0)
}

// REQ-INTENDED-IMPORT-001.C5: a share group shares its uncovered guaranteed draw
// and its unintended import in proportion, and the guaranteed part is no more
// than the draw.
func TestLedgerShareGroupsShareInProportion(t *testing.T) {
	a := leg{name: "a", drawW: 2000, forcedW: 2000, rank: 0, group: "g"}
	b := leg{name: "b", drawW: 2000, forcedW: 2000, rank: 5, group: "g"}
	l := run(core.Ledger{}, t1, 10*time.Second, 2000, 0, false, a, b)
	classesIs(t, "a", l.Loads["a"].Total, 1000, 1000, 0)
	classesIs(t, "b", l.Loads["b"].Total, 1000, 1000, 0)

	a = leg{name: "a", drawW: 3000, rank: 0, group: "g"}
	b = leg{name: "b", drawW: 1000, rank: 0, group: "g"}
	l = run(core.Ledger{}, t1, 10*time.Second, 1000, 0, false, a, b)
	classesIs(t, "a", l.Loads["a"].Total, 2250, 0, 750)
	classesIs(t, "b", l.Loads["b"].Total, 750, 0, 250)

	// A load drawing less than its guarantee has intended import no larger
	// than its draw.
	c := leg{name: "c", drawW: 400, allowanceW: 1000}
	l = run(core.Ledger{}, t1, 10*time.Second, 400, 0, false, c)
	classesIs(t, "c", l.Loads["c"].Total, 0, 400, 0)
}

// DEC-GUARANTEED-DRAW-TAKES-SURPLUS-FIRST: unintended
// import is blamed to surplus-drawn power before guaranteed draw, lowest rank
// first.
func TestLedgerBlamesSurplusDrawnPowerLowestRankFirst(t *testing.T) {
	hi := leg{name: "hi", drawW: 2000, rank: 0}
	lo := leg{name: "lo", drawW: 2000, rank: 1}
	l := run(core.Ledger{}, t1, 10*time.Second, 1000, 0, false, hi, lo)
	classesIs(t, "hi", l.Loads["hi"].Total, 2000, 0, 0)
	classesIs(t, "lo", l.Loads["lo"].Total, 1000, 0, 1000)

	// Import beyond the low rank's draw reaches the higher rank.
	l = run(core.Ledger{}, t1, 10*time.Second, 3000, 0, false, hi, lo)
	classesIs(t, "lo", l.Loads["lo"].Total, 0, 0, 2000)
	classesIs(t, "hi", l.Loads["hi"].Total, 1000, 0, 1000)

	// Surplus-drawn power is blamed before a covered guaranteed draw, even of
	// a lower rank.
	g := leg{name: "g", drawW: 1000, allowanceW: 1000, rank: 1}
	s := leg{name: "s", drawW: 1000, rank: 0}
	l = run(core.Ledger{}, t1, 10*time.Second, 500, 0, false, s, g)
	classesIs(t, "s", l.Loads["s"].Total, 500, 0, 500)
	classesIs(t, "g", l.Loads["g"].Total, 1000, 0, 0)

	// Import beyond what the loads draw is house load's, not blamed.
	l = run(core.Ledger{}, t1, 10*time.Second, 9000, 0, false, hi)
	classesIs(t, "hi", l.Loads["hi"].Total, 0, 0, 2000)
}

// REQ-INTENDED-IMPORT-001.C4: while site
// measurements are stale every load's energy is import, never solar, its
// guaranteed draw intended.
func TestLedgerStaleSiteDataIsImportWithGuaranteeIntended(t *testing.T) {
	car := leg{name: "car", drawW: 2000, forcedW: 1500, rank: 0}
	hw := leg{name: "hw", drawW: 1000, rank: 1}
	l := run(core.Ledger{}, t1, 10*time.Second, -5000, 0, true, car, hw)
	classesIs(t, "car", l.Loads["car"].Total, 0, 1500, 500)
	classesIs(t, "hw", l.Loads["hw"].Total, 0, 0, 1000)
}

// REQ-INTENDED-IMPORT-001.C4: stale site data changes the source, not the
// entitlement: with the grid fresh but a declared battery's reading stale, every
// load's energy is still import whole, its guaranteed part intended, never solar.
func TestLedgerStaleBatteryIsImportWithGuaranteeIntended(t *testing.T) {
	car := leg{name: "car", drawW: 2000, forcedW: 1500, rank: 0}
	hw := leg{name: "hw", drawW: 1000, rank: 1}
	sc, si, ls := tickOf(t1.Add(-10*time.Second), 0, 0, false, car, hw)
	l := core.Account(core.Ledger{}, sc, si, ls, time.Minute, time.UTC, t1.Add(-10*time.Second))

	// The grid exports, which a fresh site would class as all solar.
	sc, si, ls = tickOf(t1, -5000, 0, false, car, hw)
	si.Battery = R(0, t1.Add(-time.Hour))
	for i := range ls {
		ls[i].In.Site = si
	}
	l = core.Account(l, sc, si, ls, time.Minute, time.UTC, t1)
	classesIs(t, "car", l.Loads["car"].Total, 0, 1500, 500)
	classesIs(t, "hw", l.Loads["hw"].Total, 0, 0, 1000)
	near(t, "battery import", l.Site.BatteryImportWh.Total, 0)
}

// REQ-INTENDED-IMPORT-001.C4, REQ-IMPORT-CONSERVATION-001.C2: on a fresh site a
// load whose own draw is stale is counted at its latest plausible draw as import
// whole, and is neither blamed on nor credited with the fresh load's draw; the
// battery's share of the import is taken over fresh loads only.
func TestLedgerMixedFreshnessBlamesOnlyTheFreshLoad(t *testing.T) {
	fresh := leg{name: "fresh", drawW: 2000, rank: 0}
	stale := leg{name: "stale", drawW: 9999, lastDrawW: 1000, allowanceW: 400, staleDraw: true, rank: 1}
	// Grid 1000 W and battery 500 W: 1500 W of import against the fresh load's 2000 W.
	l := run(core.Ledger{}, t1, 10*time.Second, 1000, 500, false, fresh, stale)
	classesIs(t, "fresh", l.Loads["fresh"].Total, 500, 0, 1500)
	classesIs(t, "stale", l.Loads["stale"].Total, 0, 400, 600)
	// Of the fresh load's 1500 W of import a third was the battery's.
	near(t, "battery import", l.Site.BatteryImportWh.Total, wh(500))
}

// REQ-INTENDED-IMPORT-001.C4: a load whose own draw
// is stale but not lost is counted at its latest plausible draw, all as import.
func TestLedgerStaleOwnDrawCountsLatestDrawAsImport(t *testing.T) {
	car := leg{name: "car", drawW: 9999, lastDrawW: 1800, allowanceW: 1400, staleDraw: true}
	l := run(core.Ledger{}, t1, 10*time.Second, -5000, 0, false, car)
	classesIs(t, "car", l.Loads["car"].Total, 0, 1400, 400)
}

// REQ-IMPORT-CONSERVATION-001.C1: an interval longer than the decision bound is a gap
// and a lost load is not integrated.
func TestLedgerGapAndLostLoadAreNotIntegrated(t *testing.T) {
	car := leg{name: "car", drawW: 2000, rank: 0}
	l := run(core.Ledger{}, t1, 10*time.Second, 0, 0, false, car)
	long := t1.Add(2 * time.Minute)
	sc, si, ls := tickOf(long, 0, 0, false, car)
	g := core.Account(l, sc, si, ls, time.Minute, time.UTC, long)
	near(t, "energy over a gap", g.Loads["car"].Total.Sum(), l.Loads["car"].Total.Sum())
	if !g.At.Equal(long) {
		t.Errorf("the gap did not move the ledger to its end: %s", g.At)
	}
	// The interval after the gap is integrated again.
	g = run(g, long.Add(10*time.Second), 10*time.Second, 0, 0, false, car)
	near(t, "energy after the gap", g.Loads["car"].Total.Sum(), l.Loads["car"].Total.Sum()+wh(2000))

	lost := car
	lost.lost = true
	l = run(core.Ledger{}, t1, 10*time.Second, 0, 0, false, lost)
	near(t, "energy while lost", l.Loads["car"].Total.Sum(), 0)
}

// DEF-GUARANTEED-DRAW: an interval is classed by the entitlement at its
// start, while the draw and site readings are the end's.
func TestLedgerClassesByEntitlementAtIntervalStart(t *testing.T) {
	start := leg{name: "car", drawW: 0, allowanceW: 1000}
	l := run(core.Ledger{}, t1, 10*time.Second, 0, 0, false, start)
	end := leg{name: "car", drawW: 1000, allowanceW: 0}
	t2 := t1.Add(10 * time.Second)
	sc, si, ls := tickOf(t2, 1000, 0, false, end)
	l = core.Account(l, sc, si, ls, time.Minute, time.UTC, t2)
	classesIs(t, "car", l.Loads["car"].Total, 0, 1000, 0)
}

// DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED: a declared battery's discharge is import beside
// the grid's, never below zero, and is separable in the output; a charging
// battery nets nothing off.
func TestLedgerCountsBatteryDischargeAsImport(t *testing.T) {
	car := leg{name: "car", drawW: 3000, rank: 0}
	l := run(core.Ledger{}, t1, 10*time.Second, 500, 1500, false, car)
	classesIs(t, "car", l.Loads["car"].Total, 1000, 0, 2000)
	near(t, "battery import", l.Site.BatteryImportWh.Total, wh(1500))

	// Charging with the grid exporting is no import at all.
	l = run(core.Ledger{}, t1, 10*time.Second, -1000, -2000, false, car)
	classesIs(t, "car", l.Loads["car"].Total, 3000, 0, 0)
	near(t, "battery import", l.Site.BatteryImportWh.Total, 0)
}

// REQ-IMPORT-CONSERVATION-001.C1, .C2, .C3: over a
// simulated day with house load, cloud and a battery, attributed import equals
// the lesser of the site's import and the loads' draw, no load is blamed
// beyond its draw, the classes sum to the energy and the site totals are the
// sums of the loads'.
func TestLedgerConservesImportOverASimulatedDay(t *testing.T) {
	var l core.Ledger
	now := T0
	car := leg{name: "car", rank: 0, forcedW: 2000}
	hw := leg{name: "hw", rank: 1, allowanceW: 1000}
	ev2 := leg{name: "ev2", rank: 2}
	step := 30 * time.Second
	var sumDraw, sumImport float64
	for i := 0; i < 24*3600/30; i++ {
		prev := l
		now = now.Add(step)
		sec := float64(i) * 30
		pv := math.Max(0, 6000*math.Sin(sec/86400*math.Pi)) * (0.6 + 0.4*math.Sin(sec/700))
		house := 400 + 300*math.Abs(math.Sin(sec/5000))
		car.drawW = 2000 * float64(i%7) / 6
		hw.drawW = 1000 * float64((i/3)%2)
		ev2.drawW = 3000 * float64((i/11)%2)
		battW := 0.0
		if i%5 < 2 {
			battW = 800 // discharging
		} else if pv > house {
			battW = -300 // charging
		}
		draws := car.drawW + hw.drawW + ev2.drawW
		gridW := house + draws - pv + battW
		if i == 0 {
			l = run(core.Ledger{}, now, step, gridW, battW, false, car, hw, ev2)
			continue
		}
		l = run(l, now, step, gridW, battW, false, car, hw, ev2)
		imp := math.Max(0, gridW) + math.Max(0, battW)
		wantAttr := math.Min(imp, draws) * step.Hours()
		var gotAttr float64
		for _, n := range []string{"car", "hw", "ev2"} {
			d := diff(l.Loads[n].Total, prev.Loads[n].Total)
			drawn := map[string]float64{"car": car.drawW, "hw": hw.drawW, "ev2": ev2.drawW}[n] * step.Hours()
			near(t, fmt.Sprintf("%s classes at step %d", n, i), d.Sum(), drawn)
			if d.IntendedWh+d.UnintendedWh > drawn+tol || d.SolarWh < -tol || d.IntendedWh < -tol || d.UnintendedWh < -tol {
				t.Fatalf("step %d: %s classes %+v beyond its draw %.4f", i, n, d, drawn)
			}
			gotAttr += d.IntendedWh + d.UnintendedWh
		}
		near(t, fmt.Sprintf("attributed import at step %d", i), gotAttr, wantAttr)
		sumDraw += draws * step.Hours()
		sumImport += wantAttr
	}
	var sum core.Classes
	for _, n := range []string{"car", "hw", "ev2"} {
		c := l.Loads[n].Total
		sum.SolarWh += c.SolarWh
		sum.IntendedWh += c.IntendedWh
		sum.UnintendedWh += c.UnintendedWh
	}
	near(t, "site solar", l.Site.Total.SolarWh, sum.SolarWh)
	near(t, "site intended", l.Site.Total.IntendedWh, sum.IntendedWh)
	near(t, "site unintended", l.Site.Total.UnintendedWh, sum.UnintendedWh)
	near(t, "site total import", l.Site.Total.IntendedWh+l.Site.Total.UnintendedWh, sumImport)
	near(t, "site total energy", l.Site.Total.Sum(), sumDraw)
	if l.Site.BatteryImportWh.Total <= 0 || l.Site.BatteryImportWh.Total > sumImport+tol {
		t.Errorf("battery import %.3f Wh is not part of the %.3f Wh attributed", l.Site.BatteryImportWh.Total, sumImport)
	}
	if l.Site.Today != l.Site.Total && l.Site.Today.Sum() > l.Site.Total.Sum()+tol {
		t.Errorf("today's energy exceeds the total")
	}
}

func diff(a, b core.Classes) core.Classes {
	return core.Classes{SolarWh: a.SolarWh - b.SolarWh, IntendedWh: a.IntendedWh - b.IntendedWh, UnintendedWh: a.UnintendedWh - b.UnintendedWh}
}

// REQ-LOCAL-TIME-001.C2: today's totals follow the site's local day and an
// interval across local midnight is split between the days.
func TestLedgerTodayFollowsTheLocalDay(t *testing.T) {
	zone := time.FixedZone("test", 10*3600)
	midnight := time.Date(2026, 12, 11, 0, 0, 0, 0, zone)
	car := leg{name: "car", drawW: 3600}
	account := func(prev core.Ledger, now time.Time) core.Ledger {
		sc, si, ls := tickOf(now, -5000, 0, false, car)
		return core.Account(prev, sc, si, ls, time.Minute, zone, now)
	}
	l := account(core.Ledger{}, midnight.Add(-20*time.Second))
	l = account(l, midnight.Add(-10*time.Second))
	near(t, "before midnight", l.Loads["car"].Today.Sum(), 10)
	l = account(l, midnight.Add(10*time.Second)) // 10 s either side
	near(t, "across midnight, today", l.Loads["car"].Today.Sum(), 10)
	near(t, "across midnight, total", l.Loads["car"].Total.Sum(), 30)
	near(t, "site today", l.Site.Today.Sum(), 10)
	l = account(l, midnight.Add(20*time.Second))
	near(t, "after midnight, today", l.Loads["car"].Today.Sum(), 20)
	near(t, "after midnight, total", l.Loads["car"].Total.Sum(), 40)
}

// REQ-INTENDED-IMPORT-001.C2: surplus-drawn power taken while another load's
// guaranteed draw imports is unintended import, attributed to the load drawing
// on surplus: positive an uncovered guaranteed draw beside a surplus-drawing
// load, near-miss the same with surplus covering both, boundary surplus exactly
// the guaranteed draw.
func TestLedgerSurplusDrawnPowerBesideImportingGuaranteedDrawIsUnintended(t *testing.T) {
	g := leg{name: "g", drawW: 2000, allowanceW: 2000, rank: 0}
	s := leg{name: "s", drawW: 1000, rank: 1}
	// Surplus 1.5 kW covers 1.5 of g's 2 kW; 1 kW of the 1.5 kW import is
	// beyond g's uncovered 0.5 kW and is blamed to s.
	l := run(core.Ledger{}, t1, 10*time.Second, 1500, 0, false, g, s)
	classesIs(t, "g", l.Loads["g"].Total, 1500, 500, 0)
	classesIs(t, "s", l.Loads["s"].Total, 0, 0, 1000)
	// Near-miss: surplus 3 kW covers g and s; neither imports.
	l = run(core.Ledger{}, t1, 10*time.Second, 0, 0, false, g, s)
	classesIs(t, "g", l.Loads["g"].Total, 2000, 0, 0)
	classesIs(t, "s", l.Loads["s"].Total, 1000, 0, 0)
	// Boundary: surplus exactly g's 2 kW; g is wholly covered and the 1 kW
	// import is s's, unintended, with none of g's intended.
	l = run(core.Ledger{}, t1, 10*time.Second, 1000, 0, false, g, s)
	classesIs(t, "g", l.Loads["g"].Total, 2000, 0, 0)
	classesIs(t, "s", l.Loads["s"].Total, 0, 0, 1000)
	// The same with s the higher rank: it is still the one blamed.
	g.rank, s.rank = 1, 0
	l = run(core.Ledger{}, t1, 10*time.Second, 1500, 0, false, g, s)
	classesIs(t, "s", l.Loads["s"].Total, 0, 0, 1000)
}

// REQ-INTENDED-IMPORT-001.C3: energy drawn while an entitlement was in force is
// classed under it although the import is measured at the decision after the
// entitlement ended: positive the forced run ends between decisions, near-miss
// the same load never entitled, boundary the entitlement ending at the very
// decision that measures the interval.
func TestLedgerClassesEnergyByTheEntitlementItWasDrawnUnder(t *testing.T) {
	at := func(now time.Time, forcedW float64) (site.Config, site.Inputs, []core.LedgerLoad) {
		return tickOf(now, 2000, 0, false, leg{name: "car", drawW: 2000, forcedW: forcedW, rank: 0})
	}
	account := func(forcedBefore, forcedAfter float64) core.Ledger {
		sc, si, ls := at(t1.Add(-10*time.Second), forcedBefore)
		l := core.Account(core.Ledger{}, sc, si, ls, time.Minute, time.UTC, t1.Add(-10*time.Second))
		sc, si, ls = at(t1, forcedAfter)
		return core.Account(l, sc, si, ls, time.Minute, time.UTC, t1)
	}
	// The run ended at this decision (no forced power now); the interval it
	// measures was drawn under the run, all 2 kW of it imported on no surplus.
	classesIs(t, "entitled then", account(2000, 0).Loads["car"].Total, 0, 2000, 0)
	// Near-miss: never entitled, the same import is unintended.
	classesIs(t, "never entitled", account(0, 0).Loads["car"].Total, 0, 0, 2000)
	// Boundary: the entitlement starting at this decision does not reach back.
	classesIs(t, "entitled only now", account(0, 2000).Loads["car"].Total, 0, 0, 2000)
}
