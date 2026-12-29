package core_test

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	. "github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// A site's own measurements and a load's own draw are all the ledger and the
// decision need; these cases pin each requirement the accounting day proves,
// at the core boundary, with a positive, a near-miss and a boundary case for
// each clause.

// pair is one interval of a load drawing drawW against a grid reading of
// gridW received gridAge before the decision that ends it, 10 s after the
// decision that opens it, on the base configuration; forcedW is the
// guaranteed draw.
func pair(t *testing.T, drawW, gridW float64, gridAge time.Duration, forcedW float64) core.Ledger {
	t.Helper()
	acct := func(now time.Time, prev core.Ledger) core.Ledger {
		in := Fresh(now)
		in.Site = site.Inputs{Grid: R(gridW, now.Add(-gridAge))}
		in.LoadDraw = R(drawW, now)
		if forcedW > 0 {
			in.Request = core.Request{Kind: core.RequestForced, W: forcedW}
		}
		ll := core.LedgerLoad{Name: "car", Cfg: Cfg, In: in, Next: core.State{DrawW: drawW, DrawSeen: true}}
		return core.Account(prev, Cfg.Site, in.Site, []core.LedgerLoad{ll}, time.Minute, time.UTC, now)
	}
	l := acct(At(0), core.Ledger{})
	return acct(At(10*time.Second), l)
}

// JRN-REVIEW-ENERGY-001.C3, OBL-SAFETY-001.C1: energy drawn while the site's
// grid measurement is stale is import and never solar, and a measurement is
// stale exactly when it is as old as its configured freshness bound.
func TestLedgerStaleSiteEnergyIsImportAtTheFreshnessBoundary(t *testing.T) {
	maxAge := Cfg.Site.Grid.MaxAge
	for _, tc := range []struct {
		name      string
		age       time.Duration
		wantSolar bool
	}{
		{"one nanosecond inside the bound", maxAge - time.Nanosecond, true},
		{"exactly at the bound", maxAge, false},
		{"one nanosecond past the bound", maxAge + time.Nanosecond, false},
		{"long stale", time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// exporting 5 kW against a 2 kW draw: all solar while fresh
			got := pair(t, 2000, -5000, tc.age, 0).Loads["car"].Total
			if tc.wantSolar {
				near(t, "solar", got.SolarWh, wh(2000))
				near(t, "import", got.IntendedWh+got.UnintendedWh, 0)
				return
			}
			near(t, "solar", got.SolarWh, 0)
			near(t, "unintended import", got.UnintendedWh, wh(2000))
			near(t, "energy", got.Sum(), wh(2000))
		})
	}
	// a guarantee in force is the intended part of stale import
	got := pair(t, 2000, -5000, maxAge, 1500).Loads["car"].Total
	near(t, "intended import under a guarantee", got.IntendedWh, wh(1500))
	near(t, "unintended import beyond it", got.UnintendedWh, wh(500))
}

// OBL-SAFETY-001.C1: surplus is zero, and the load is not started, while the
// grid measurement it depends on is stale; the measurement is stale exactly as
// old as its freshness bound and fresh a nanosecond inside it.
func TestStaleGridAtTheFreshnessBoundNeverStartsALoad(t *testing.T) {
	maxAge := Cfg.Site.Grid.MaxAge
	started := func(age time.Duration) bool {
		var st core.State
		chk := safetycheck.New(t)
		for i := 1; i <= 60; i++ {
			now := At(time.Duration(i) * 5 * time.Second)
			in := Fresh(now)
			in.Site.Grid = R(-5000, now.Add(-age))
			in.LoadDraw = R(0, now)
			var d core.Decision
			d, st = chk.Decide(Cfg, in, st, now)
			if d.Command.W() > 0 {
				return true
			}
		}
		return false
	}
	if !started(maxAge - time.Nanosecond) {
		t.Fatal("a grid reading a nanosecond inside its freshness bound never started the load: the case proves nothing")
	}
	for _, age := range []time.Duration{maxAge, maxAge + time.Nanosecond, time.Hour} {
		if started(age) {
			t.Errorf("a grid reading %s old, against a bound of %s, started the load", age, maxAge)
		}
	}
}

// REQ-SITE-MEASUREMENTS-001.C1: the minimum set (the grid and the load's own
// draw) runs every control and accounting behaviour: leaving the generation,
// the battery and its state of charge invalid changes no decision and no
// total.
func TestMinimumMeasurementSetGivesTheSameDecisionsAndLedger(t *testing.T) {
	run := func(edit func(*core.Inputs)) ([]core.Command, core.Ledger) {
		var st core.State
		chk := safetycheck.New(t)
		var led core.Ledger
		var cmds []core.Command
		draw := 0.0
		for i := 1; i <= 80; i++ {
			now := At(time.Duration(i) * 5 * time.Second)
			in := Fresh(now)
			in.Site.Grid = R(-3000-draw, now) // surplus above what the load draws
			in.LoadDraw = R(draw, now)
			edit(&in)
			var d core.Decision
			d, st = chk.Decide(Cfg, in, st, now)
			ll := core.LedgerLoad{Name: "car", Cfg: Cfg, In: in, Next: st, Decision: d}
			led = core.Account(led, Cfg.Site, in.Site, []core.LedgerLoad{ll}, time.Minute, time.UTC, now)
			cmds = append(cmds, d.Command)
			draw = d.Command.W()
		}
		return cmds, led
	}
	with, ledWith := run(func(*core.Inputs) {})
	without, ledWithout := run(func(in *core.Inputs) {
		in.Site.PV, in.Site.Battery, in.Site.SoC = site.Reading{}, site.Reading{}, site.Reading{}
	})
	if len(with) != len(without) {
		t.Fatalf("%d decisions with the optional measurements, %d without", len(with), len(without))
	}
	ran := false
	for i := range with {
		if with[i] != without[i] {
			t.Errorf("decision %d differs without the optional measurements: %+v and %+v", i, with[i], without[i])
		}
		ran = ran || with[i].W() > 0
	}
	if !ran {
		t.Fatal("the load never ran: the case proves nothing")
	}
	if a, b := ledWith.Loads["car"].Total, ledWithout.Loads["car"].Total; a != b {
		t.Errorf("the ledger differs without the optional measurements: %+v and %+v", a, b)
	}

	// near miss: without the load's own draw measured the load is never
	// started, whatever the surplus
	var st core.State
	chk := safetycheck.New(t)
	for i := 1; i <= 80; i++ {
		now := At(time.Duration(i) * 5 * time.Second)
		in := Fresh(now)
		in.Site.Grid = R(-5000, now)
		in.LoadDraw = site.Reading{}
		var d core.Decision
		d, st = chk.Decide(Cfg, in, st, now)
		if d.Command.W() > 0 {
			t.Fatalf("with no measurement of its own draw the load was commanded %v W at %s", d.Command.W(), now.Sub(T0))
		}
	}

	// boundary: a battery's power with no state of charge is enough
	cfg := Cfg
	cfg.Site.BatteryDeclared = true
	cfg.Site.Battery = site.Bounds{MaxAge: time.Minute, Min: -10000, Max: 10000}
	st = core.State{}
	chk = safetycheck.New(t)
	var cmd core.Command
	for i := 1; i <= 80; i++ {
		now := At(time.Duration(i) * 5 * time.Second)
		in := Fresh(now)
		in.Site.Grid = R(-5000, now)
		in.Site.Battery = R(0, now)
		in.Site.SoC = site.Reading{}
		in.LoadDraw = R(cmd.W(), now)
		var d core.Decision
		d, st = chk.Decide(cfg, in, st, now)
		cmd = d.Command
	}
	if cmd.W() == 0 {
		t.Error("a site with a battery's power and no state of charge never started the load")
	}
}

// REQ-IMPORT-CONSERVATION-001.C3: each site class total, for today and in
// total, is the sum of that class over the loads, across a restart's gap, a
// stale interval and local midnight.
func TestSiteTotalsAreTheSumOfTheLoadsAcrossAGapAndMidnight(t *testing.T) {
	zone := time.FixedZone("test", 10*3600)
	midnight := time.Date(2026, 12, 12, 0, 0, 0, 0, zone)
	cfg := Cfg
	account := func(prev core.Ledger, now time.Time, gridW float64, stale bool, meter1, meter2 float64) core.Ledger {
		var ls []core.LedgerLoad
		var si site.Inputs
		for i, n := range []string{"a", "b"} {
			in := Fresh(now)
			in.Site.Grid = R(gridW, now)
			if stale {
				in.Site.Grid = R(gridW, now.Add(-time.Hour))
			}
			si = in.Site
			draw := 1000 + 500*float64(i)
			in.LoadDraw = R(draw, now)
			ls = append(ls, core.LedgerLoad{Name: n, Cfg: cfg, In: in, Next: core.State{DrawW: draw, DrawSeen: true}, Rank: i,
				Energy: R([]float64{meter1, meter2}[i], now)})
		}
		return core.Account(prev, cfg.Site, si, ls, time.Minute, zone, now)
	}
	sumIs := func(what string, l core.Ledger) {
		t.Helper()
		var tot, tod core.Classes
		var loss core.Losses
		for _, ld := range l.Loads {
			tot.SolarWh += ld.Total.SolarWh
			tot.IntendedWh += ld.Total.IntendedWh
			tot.UnintendedWh += ld.Total.UnintendedWh
			tod.SolarWh += ld.Today.SolarWh
			tod.IntendedWh += ld.Today.IntendedWh
			tod.UnintendedWh += ld.Today.UnintendedWh
			loss.MissedWh += ld.TotalLosses.MissedWh
		}
		near(t, what+": site solar total", l.Site.Total.SolarWh, tot.SolarWh)
		near(t, what+": site intended total", l.Site.Total.IntendedWh, tot.IntendedWh)
		near(t, what+": site unintended total", l.Site.Total.UnintendedWh, tot.UnintendedWh)
		near(t, what+": site solar today", l.Site.Today.SolarWh, tod.SolarWh)
		near(t, what+": site intended today", l.Site.Today.IntendedWh, tod.IntendedWh)
		near(t, what+": site unintended today", l.Site.Today.UnintendedWh, tod.UnintendedWh)
		near(t, what+": site missed total", l.Site.TotalLosses.MissedWh, loss.MissedWh)
	}
	at := midnight.Add(-3 * time.Minute)
	var l core.Ledger
	meter := [2]float64{0, 0}
	for i := 0; i < 6; i++ { // before midnight, fresh then stale
		meter[0] += wh(1000)
		meter[1] += wh(1500)
		l = account(l, at, 400, i%3 == 2, meter[0], meter[1])
		at = at.Add(10 * time.Second)
	}
	sumIs("before midnight", l)
	// a gap the meters cover, ending after local midnight: the interval across
	// midnight is split between the days for the loads and the site alike
	at = midnight.Add(2 * time.Minute)
	meter[0] += 400 // each load's meter shows more than the power did
	meter[1] += 700
	was := l
	l = account(l, at, -4000, false, meter[0], meter[1])
	l = account(l, at.Add(10*time.Second), -4000, false, meter[0]+wh(1000), meter[1]+wh(1500))
	sumIs("across midnight and the gap", l)
	if l.Site.Total.Sum() <= was.Site.Total.Sum()+1000 {
		t.Errorf("the gap's energy did not reach the site total: %.3f to %.3f Wh", was.Site.Total.Sum(), l.Site.Total.Sum())
	}
	for n, ld := range l.Loads {
		if ld.Total.Sum() <= was.Loads[n].Total.Sum()+300 {
			t.Errorf("the gap's energy did not reach %s: %.3f to %.3f Wh", n, was.Loads[n].Total.Sum(), ld.Total.Sum())
		}
	}
	if !l.Day.Equal(midnight) {
		t.Errorf("the day counted starts %s, want %s", l.Day, midnight)
	}
	// the day began at the one decision for the site and the loads: today's
	// energy is only what came after midnight
	if l.Site.Today.Sum() >= l.Site.Total.Sum() {
		t.Errorf("today's energy %.3f Wh is not less than the total %.3f Wh across midnight", l.Site.Today.Sum(), l.Site.Total.Sum())
	}
}

// JRN-UNATTENDED-DAY-001.C2: all load-caused import is intended or filed under
// a documented constraint, whichever way the interval came to be import: stale
// data, a lost link, a restart's gap, or a binding the ledger does not know.
func TestAllLoadCausedImportIsIntendedOrFiledUnderADocumentedConstraint(t *testing.T) {
	// the documented binding constraints, written out: a binding added to the
	// core without being documented here fails the check below
	documentedList := []core.Binding{"stale-measurements", "unavailable", "no-sustained-surplus", "latest-measurement",
		"rise-hysteresis", "load-maximum", "unconfirmed-change", "underdraw-headroom", "awaiting-load-reading", "import-cap",
		"import-cut", "cycling-house-load", "request", "scheduled-run", "no-demand", "device-protection", "alternative-reduction", "lost-link", "fault",
		"fail-safe-unconfirmed", "guaranteed-draw-first", "higher-ranked-demand", "shared-rank", "waiting-for-give-way",
		"one-change-per-step", "battery-covering-draw", "site-hard-limit",
		"not-commissioned", "stopped-by-itself", "idle"}
	documented := map[core.Binding]bool{}
	for _, b := range documentedList {
		documented[b] = true
	}
	if got := core.Bindings(); len(got) != len(documentedList) {
		t.Errorf("the core names %d binding constraints %v, the documented set has %d", len(got), got, len(documentedList))
	} else {
		for _, b := range got {
			if !documented[b] {
				t.Errorf("the core names the binding %q, which is not documented", b)
			}
		}
	}
	acct := func(prev core.Ledger, g gapTick, bind core.Binding, staleGrid bool) core.Ledger {
		now := At(g.at)
		in := Fresh(now)
		in.LoadDraw = R(g.drawW, now)
		if staleGrid {
			in.Site.Grid = R(0, now.Add(-time.Hour))
		}
		if g.lost {
			in.LastReport = time.Time{}
		}
		ll := core.LedgerLoad{Name: "car", Cfg: Cfg, In: in, Next: core.State{DrawW: g.drawW, DrawSeen: true},
			Decision: core.Decision{Binding: bind}, Energy: R(g.meterWh, now)}
		return core.Account(prev, Cfg.Site, in.Site, []core.LedgerLoad{ll}, time.Minute, time.UTC, now)
	}
	l := core.Ledger{}
	meter := 0.0
	for i, bind := range []core.Binding{core.BindingNoSustainedSurplus, "an-undocumented-constraint", core.BindingStale, core.BindingImportCut} {
		meter += wh(1000)
		l = acct(l, gapTick{at: time.Duration(i) * 10 * time.Second, drawW: 1000, meterWh: meter}, bind, i%2 == 0)
	}
	// a lost link, then a restart's gap
	for i := 0; i < 3; i++ {
		l = acct(l, gapTick{at: 40*time.Second + time.Duration(i)*time.Minute, drawW: 1000, lost: true}, core.BindingLost, false)
	}
	meter += 800
	l = acct(l, gapTick{at: 5 * time.Minute, drawW: 1000, meterWh: meter}, core.BindingNoSustainedSurplus, false)
	meter += wh(1000)
	l = acct(l, gapTick{at: 5*time.Minute + 10*time.Second, drawW: 1000, meterWh: meter}, core.BindingNoSustainedSurplus, false)
	r := restarted(t, l)
	meter += 600
	r = acct(r, gapTick{at: time.Hour, drawW: 1000, meterWh: meter}, core.BindingNoSustainedSurplus, false)
	r = acct(r, gapTick{at: time.Hour + 10*time.Second, drawW: 1000, meterWh: meter + wh(1000)}, core.BindingNoSustainedSurplus, false)

	car := r.Loads["car"].Total
	if car.UnintendedWh < 1400 {
		t.Fatalf("the day gave only %.2f Wh of unintended import: the case proves nothing", car.UnintendedWh)
	}
	var filed float64
	for b, w := range r.Loads["car"].TotalLosses.UnintendedByBinding {
		if !documented[b] {
			t.Errorf("%.3f Wh of unintended import is filed under %q, which is no documented constraint", w, b)
		}
		filed += w
	}
	near(t, "unintended import filed under a constraint", filed, car.UnintendedWh)
	near(t, "the undocumented binding's import is under the fail-safe constraint", r.Loads["car"].TotalLosses.UnintendedByBinding["an-undocumented-constraint"], 0)
	if r.Loads["car"].TotalLosses.UnintendedByBinding[core.BindingLost] < 800-1 {
		t.Errorf("the lost link's import is filed under %v, want at least 800 Wh under %q", r.Loads["car"].TotalLosses.UnintendedByBinding, core.BindingLost)
	}
}

// REQ-LOCAL-TIME-001.C2: on a day with a daylight-saving change, a daily total
// covers exactly local midnight to local midnight: the day is 23 hours, the
// decision a moment before the next midnight still counts the day, the
// decision exactly at it starts the next, and the interval across it is split.
func TestDailyTotalCoversExactlyOneLocalDayOnAClockChange(t *testing.T) {
	london, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Skipf("no zone database: %v", err)
	}
	start := time.Date(2027, 3, 28, 0, 0, 0, 0, london) // clocks go forward at 01:00 GMT
	end := time.Date(2027, 3, 29, 0, 0, 0, 0, london)
	if end.Sub(start) != 23*time.Hour {
		t.Fatalf("the day of the change lasts %s, want 23h", end.Sub(start))
	}
	const drawW = 1000
	account := func(prev core.Ledger, now time.Time) core.Ledger {
		in := Fresh(now)
		in.Site.Grid = R(-5000, now)
		in.LoadDraw = R(drawW, now)
		ll := core.LedgerLoad{Name: "car", Cfg: Cfg, In: in, Next: core.State{DrawW: drawW, DrawSeen: true}}
		return core.Account(prev, Cfg.Site, in.Site, []core.LedgerLoad{ll}, time.Hour, london, now)
	}
	// one decision every 20 minutes through the day, starting at midnight
	var l core.Ledger
	var before core.Ledger
	for at := start; !at.After(end); at = at.Add(20 * time.Minute) {
		if at.Equal(end) {
			before = l
		}
		l = account(l, at)
	}
	// until the decision before the day ends, today is the day's energy so far
	near(t, "today at the last decision of the day", before.Site.Today.Sum(), float64(drawW)*(23*time.Hour-20*time.Minute).Hours())
	if !before.Day.Equal(start) {
		t.Errorf("the day counted began %s, want %s", before.Day, start)
	}
	// the decision exactly at the next midnight starts the next day: nothing of
	// the interval it closes lies after midnight, so today is zero and the
	// total has the whole 23 hours
	if !l.Day.Equal(end) {
		t.Errorf("the day counted at midnight began %s, want %s", l.Day, end)
	}
	near(t, "today at the next midnight", l.Site.Today.Sum(), 0)
	near(t, "total over the 23-hour day", l.Site.Total.Sum(), float64(drawW)*23)

	// near miss: a decision a nanosecond before midnight is still the day
	l2 := account(before, end.Add(-time.Nanosecond))
	if !l2.Day.Equal(start) {
		t.Errorf("a decision a nanosecond before midnight counts the day beginning %s, want %s", l2.Day, start)
	}
	// boundary: the interval across midnight is split in the share on each side
	l3 := account(before, end.Add(10*time.Minute)) // 30 minutes after the last decision, 20 before midnight and 10 after
	near(t, "today after an interval across midnight", l3.Site.Today.Sum(), float64(drawW)*(10*time.Minute).Hours())
	near(t, "total after an interval across midnight", l3.Site.Total.Sum(), before.Site.Total.Sum()+float64(drawW)*(30*time.Minute).Hours())
	if got := math.Abs(l3.Loads["car"].Today.Sum() - l3.Site.Today.Sum()); got > tol {
		t.Errorf("the load's and the site's today differ by %.6f Wh across midnight", got)
	}
}

// REQ-UNOBSERVED-ENERGY-001.C2: a gap's energy is intended up to the
// guaranteed draw in force throughout it, times its length; where the
// guarantee is steady across the gap, intended is that product, and where the
// energy is less than the product, all of it is intended.
func TestGapEnergyIsIntendedUpToTheGuaranteeInForce(t *testing.T) {
	for _, tc := range []struct {
		name         string
		meterGap     float64 // the energy the meter shows over the gap
		wantIntended float64
	}{
		{"a guarantee steady across the gap", 3000, 2000 * (time.Hour + 20*time.Second).Hours()},
		{"the energy below the guarantee's share is all intended", 500, 500},
		{"the energy exactly the guarantee's share", 2000 * (time.Hour + 20*time.Second).Hours(), 2000 * (time.Hour + 20*time.Second).Hours()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, at, meter := steady(core.Ledger{}, 0, 0, 4, 1000, 2000)
			r := restarted(t, l)
			base := r.Loads["car"].Total
			meter += tc.meterGap
			r = account(r, gapTick{at: at + time.Hour, drawW: 1000, meterWh: meter, forcedW: 2000})
			meter += wh(1000)
			r = account(r, gapTick{at: at + time.Hour + 10*time.Second, drawW: 1000, meterWh: meter, forcedW: 2000})
			got := r.Loads["car"].Total
			near(t, "gap import, intended", got.IntendedWh-base.IntendedWh, tc.wantIntended)
			near(t, "gap import, unintended", got.UnintendedWh-base.UnintendedWh, tc.meterGap-tc.wantIntended)
			near(t, "gap solar", got.SolarWh-base.SolarWh, wh(1000))
		})
	}
}

// minimumSet is one tick's inputs on the minimum measurement set alone: the
// grid's net power and the load's own draw, with the generation, the battery
// and its state of charge invalid.
func minimumSet(now time.Time, gridW float64, gridAge time.Duration, drawW float64, drawAge time.Duration) core.Inputs {
	in := Fresh(now)
	in.Site = site.Inputs{Grid: R(gridW, now.Add(-gridAge))}
	in.LoadDraw = R(drawW, now.Add(-drawAge))
	return in
}

// REQ-SITE-MEASUREMENTS-001.C1, OBL-SAFETY-001.C1: on the minimum measurement
// set alone a stale grid reading gives zero surplus and never starts a load,
// as old as its freshness bound and a nanosecond past it, while a nanosecond
// inside the bound the same set does start it. Removing the staleness rule
// fails the "never started" assertions; removing the minimum-set support
// fails the positive case.
func TestStaleGridOnTheMinimumSetNeverStartsALoad(t *testing.T) {
	maxAge := Cfg.Site.Grid.MaxAge
	started := func(age time.Duration) bool {
		var st core.State
		chk := safetycheck.New(t)
		for i := 1; i <= 60; i++ {
			now := At(time.Duration(i) * 5 * time.Second)
			var d core.Decision
			d, st = chk.Decide(Cfg, minimumSet(now, -5000, age, 0, 0), st, now)
			if d.Command.W() > 0 {
				return true
			}
		}
		return false
	}
	if !started(maxAge - time.Nanosecond) {
		t.Fatal("a grid reading a nanosecond inside its bound never started the load on the minimum set: the case proves nothing")
	}
	for _, age := range []time.Duration{maxAge, maxAge + time.Nanosecond, time.Hour} {
		if started(age) {
			t.Errorf("a grid reading %s old, against a bound of %s, started the load on the minimum set", age, maxAge)
		}
	}
}

// REQ-SITE-MEASUREMENTS-001.C1, OBL-SAFETY-001.C1: the load's own-draw reading
// is usable just inside its configured age, and from exactly that age the load
// is held at its floor or off and never raised. Removing the draw's age check
// fails the at-and-past assertions; the positive case guards a check that
// refuses every reading.
func TestOwnDrawAsOldAsItsMaxAgeNeverRaisesTheLoad(t *testing.T) {
	maxAge := Cfg.Load.Draw.MaxAge
	// peak is the highest command over a long surplus, the draw reported at
	// the given age (the load obeying its last command).
	peak := func(age time.Duration) float64 {
		var st core.State
		chk := safetycheck.New(t)
		var cmd, peak float64
		for i := 1; i <= 120; i++ {
			now := At(time.Duration(i) * 5 * time.Second)
			var d core.Decision
			d, st = chk.Decide(Cfg, minimumSet(now, -5000-cmd, 0, cmd, age), st, now)
			cmd = d.Command.W()
			peak = math.Max(peak, cmd)
		}
		return peak
	}
	if got := peak(maxAge - time.Nanosecond); got < Cfg.Load.FloorW {
		t.Fatalf("a draw reading a nanosecond inside its age never commanded the load (peak %v W): the case proves nothing", got)
	}
	for _, age := range []time.Duration{maxAge, maxAge + time.Nanosecond, time.Hour} {
		if got := peak(age); got > Cfg.Load.FloorW {
			t.Errorf("a draw reading %s old, against an age of %s, let the load be raised to %v W (floor %v W)", age, maxAge, got, Cfg.Load.FloorW)
		}
	}
}

// REQ-SITE-MEASUREMENTS-001.C1, REQ-IMPORT-CONSERVATION-001.C3: a battery
// discharging with no generation reading and no state of charge, under an
// import interval, never starts the load from the discharge, and the ledger
// books the load's energy as import with none of it solar. Removing the
// discharge-is-import rule fails the solar and import assertions; counting
// the discharge as surplus fails the never-started assertion.
func TestBatteryDischargeWithNoGenerationIsImportAndStartsNothing(t *testing.T) {
	cfg := core.Config(Cfg)
	cfg.Site.BatteryDeclared = true
	cfg.Site.Battery = site.Bounds{MaxAge: time.Minute, Min: -10000, Max: 10000}
	const gridW, batteryW, drawW = 500.0, 3000.0, 2000.0 // import 500 W, battery discharging 3 kW

	// the load is not started from the battery's discharge
	var st core.State
	chk := safetycheck.New(t)
	for i := 1; i <= 80; i++ {
		now := At(time.Duration(i) * 5 * time.Second)
		in := minimumSet(now, gridW, 0, 0, 0)
		in.Site.Battery = R(batteryW, now)
		var d core.Decision
		d, st = chk.Decide(cfg, in, st, now)
		if d.Command.W() > 0 {
			t.Fatalf("the load was commanded %v W at %s from a battery's discharge", d.Command.W(), now.Sub(T0))
		}
	}

	// the energy the load draws across the interval is import, never solar
	acct := func(now time.Time, prev core.Ledger) core.Ledger {
		in := minimumSet(now, gridW, 0, drawW, 0)
		in.Site.Battery = R(batteryW, now)
		ll := core.LedgerLoad{Name: "car", Cfg: cfg, In: in, Next: core.State{DrawW: drawW, DrawSeen: true}}
		return core.Account(prev, cfg.Site, in.Site, []core.LedgerLoad{ll}, time.Minute, time.UTC, now)
	}
	l := acct(At(10*time.Second), acct(At(0), core.Ledger{}))
	got := l.Loads["car"].Total
	near(t, "solar", got.SolarWh, 0)
	near(t, "import", got.IntendedWh+got.UnintendedWh, wh(drawW))
	near(t, "energy", got.Sum(), wh(drawW))
	near(t, "battery share of the import", l.Site.BatteryImportWh.Total, wh(drawW*batteryW/(gridW+batteryW)))
}
