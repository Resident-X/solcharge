package core_test

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	. "github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// lossLeg is one load's part of a losses tick: its decision in force, its
// draw and what makes it ineligible.
type lossLeg struct {
	name    string
	drawW   float64
	cmdW    float64
	binding core.Binding
	rank    int
	group   string
	// mutate changes the inputs or the ledger load, for the exclusions.
	mutate func(*core.LedgerLoad)
}

func lossLoads(now time.Time, gridW float64, staleSite bool, legs ...lossLeg) (site.Config, site.Inputs, []core.LedgerLoad) {
	siteIn := site.Inputs{Grid: R(gridW, now)}
	if staleSite {
		siteIn.Grid = R(gridW, now.Add(-time.Hour))
	}
	var ls []core.LedgerLoad
	for _, l := range legs {
		in := Fresh(now)
		in.Site = siteIn
		in.LoadDraw = R(l.drawW, now)
		ll := core.LedgerLoad{
			Name: l.name, Cfg: Cfg, In: in, Next: core.State{DrawW: l.drawW, DrawSeen: true},
			Rank: l.rank, Group: l.group,
			Decision: core.Decision{Command: core.Command{W: l.cmdW}, Binding: l.binding},
		}
		if l.mutate != nil {
			l.mutate(&ll)
		}
		ls = append(ls, ll)
	}
	return Cfg.Site, siteIn, ls
}

// lossRun accounts a first decision (which records the decision in force)
// and then one 10 s interval in which the grid reads gridW.
func lossRun(prev core.Ledger, gridW float64, staleSite bool, legs ...lossLeg) core.Ledger {
	start, end := At(0), At(10*time.Second)
	sc, si, ls := lossLoads(start, 0, false, legs...)
	l := core.Account(prev, sc, si, ls, time.Minute, time.UTC, start)
	sc, si, ls = lossLoads(end, gridW, staleSite, legs...)
	return core.Account(l, sc, si, ls, time.Minute, time.UTC, end)
}

func missedOf(l core.Ledger, name string) float64 { return l.Loads[name].TotalLosses.MissedWh }

func sumMap(m map[core.Binding]float64) float64 {
	var s float64
	for _, v := range m {
		s += v
	}
	return s
}

var maxW = Cfg.MaxW()

// SOL-ACCT-LOSSES-AND-MISSED-SURPLUS.C1, REQ-MISSED-SURPLUS-001.C1: missed
// surplus is the export up to the summed room, never more than either, in
// priority order each load up to its room below its maximum.
func TestMissedSurplusIsBoundedByExportAndRoom(t *testing.T) {
	// REQ-MISSED-SURPLUS-001.C1: export smaller than the room: all of it is
	// missed, to the higher priority first.
	hi := lossLeg{name: "hi", drawW: 1000, cmdW: maxW - 1000, binding: core.BindingNoSustainedSurplus, rank: 0}
	lo := lossLeg{name: "lo", drawW: 500, cmdW: maxW - 4000, binding: core.BindingHysteresis, rank: 1}
	l := lossRun(core.Ledger{}, -1500, false, hi, lo)
	near(t, "hi", missedOf(l, "hi"), wh(1000)) // up to its room
	near(t, "lo", missedOf(l, "lo"), wh(500))  // the rest
	near(t, "site", l.Site.TotalLosses.MissedWh, wh(1500))

	// Export larger than the summed room: bounded by room.
	l = lossRun(core.Ledger{}, -20000, false, hi, lo)
	near(t, "hi", missedOf(l, "hi"), wh(1000))
	near(t, "lo", missedOf(l, "lo"), wh(4000))

	// Priority, not the order of the loads, decides who is served first.
	hi.rank, lo.rank = 1, 0
	l = lossRun(core.Ledger{}, -1500, false, hi, lo)
	near(t, "lo first", missedOf(l, "lo"), wh(1500))
	near(t, "hi second", missedOf(l, "hi"), 0)

	// Import or no export is nothing missed; battery charging is not export.
	for _, g := range []float64{2000, 0} {
		l = lossRun(core.Ledger{}, g, false, hi, lo)
		near(t, "no export", l.Site.TotalLosses.MissedWh, 0)
	}
}

// SOL-ACCT-LOSSES-AND-MISSED-SURPLUS.C1: the members of a share group take missed surplus
// in proportion to their room, never by weight.
func TestMissedSurplusSharedInProportionToRoom(t *testing.T) {
	a := lossLeg{name: "a", drawW: 0, cmdW: maxW - 3000, binding: core.BindingNoSustainedSurplus, rank: 0, group: "g"}
	b := lossLeg{name: "b", drawW: 0, cmdW: maxW - 1000, binding: core.BindingNoSustainedSurplus, rank: 5, group: "g"}
	c := lossLeg{name: "c", drawW: 0, cmdW: maxW - 5000, binding: core.BindingNoSustainedSurplus, rank: 2}
	l := lossRun(core.Ledger{}, -2000, false, a, b, c)
	// The group holds rank 0, ahead of c: 2000 W over rooms 3000 and 1000.
	near(t, "a", missedOf(l, "a"), wh(1500))
	near(t, "b", missedOf(l, "b"), wh(500))
	near(t, "c", missedOf(l, "c"), 0)
}

// SOL-ACCT-LOSSES-AND-MISSED-SURPLUS.C2, REQ-MISSED-SURPLUS-001.C2: a load that could not take surplus counts
// nothing, and nothing is counted while the site measurements are stale.
func TestIneligibleLoadsCountNoMissedSurplus(t *testing.T) {
	base := lossLeg{name: "x", drawW: 0, cmdW: 0, binding: core.BindingNoSustainedSurplus}
	cases := map[string]func(*core.LedgerLoad){
		"unavailable":        func(l *core.LedgerLoad) { l.In.Available = false },
		"faulted":            func(l *core.LedgerLoad) { l.In.Fault = true },
		"stopped by request": func(l *core.LedgerLoad) { l.In.Request = core.Request{Kind: core.RequestStop} },
		"forced run":         func(l *core.LedgerLoad) { l.In.Request = core.Request{Kind: core.RequestForced, W: 3000} },
		"at its target":      func(l *core.LedgerLoad) { l.In.Satisfied = true },
		"no surplus demand":  func(l *core.LedgerLoad) { l.NoSurplusDemand = true },
		"capped":             func(l *core.LedgerLoad) { l.Next.Control.Capped = true },
	}
	// The control: with nothing set the load counts.
	near(t, "control", missedOf(lossRun(core.Ledger{}, -3000, false, base), "x"), wh(3000))
	for name, f := range cases {
		leg := base
		leg.mutate = f
		near(t, name, missedOf(lossRun(core.Ledger{}, -3000, false, leg), "x"), 0)
	}

	// An ineligible load leaves its room to the next one.
	hi := base
	hi.mutate = cases["faulted"]
	lo := lossLeg{name: "lo", cmdW: 0, binding: core.BindingNoSustainedSurplus, rank: 1}
	l := lossRun(core.Ledger{}, -3000, false, hi, lo)
	near(t, "lo takes it", missedOf(l, "lo"), wh(3000))

	// A stale site counts nothing; a stale load reading alone does not exclude.
	near(t, "stale site", lossRun(core.Ledger{}, -3000, true, base).Site.TotalLosses.MissedWh, 0)
	staleLoad := base
	staleLoad.mutate = func(l *core.LedgerLoad) { l.In.LoadDraw = R(0, At(0).Add(-time.Hour)) }
	near(t, "stale load", missedOf(lossRun(core.Ledger{}, -3000, false, staleLoad), "x"), wh(3000))

	// A lost load is not integrated at all.
	lost := base
	lost.mutate = func(l *core.LedgerLoad) { l.In.LastReport = time.Time{} }
	near(t, "lost", missedOf(lossRun(core.Ledger{}, -3000, false, lost), "x"), 0)
}

// SOL-ACCT-LOSSES-AND-MISSED-SURPLUS.C1, DEC-MISSED-SURPLUS-UPPER-BOUND: the room is measured from the command in
// force, so export before the controller's capped state sets still counts,
// and room is the configured maximum less the command, not less the draw.
func TestMissedSurplusCountsTheUnderdrawWindow(t *testing.T) {
	// The load draws 1000 W of a 5000 W offer, but the controller has not yet
	// set its capped state: the whole room below its maximum is the bound.
	l := lossLeg{name: "ev", drawW: 1000, cmdW: 5000, binding: core.BindingHeadroom}
	got := lossRun(core.Ledger{}, -20000, false, l)
	near(t, "before capped", missedOf(got, "ev"), wh(maxW-5000))

	// Once capped at interval start it counts nothing.
	l.mutate = func(ll *core.LedgerLoad) { ll.Next.Control.Capped = true }
	near(t, "capped", missedOf(lossRun(core.Ledger{}, -20000, false, l), "ev"), 0)
}

// SOL-ACCT-LOSSES-AND-MISSED-SURPLUS.C3, REQ-LOSS-BY-CONSTRAINT-001.C2: each
// load's unintended import and missed surplus are attributed to the binding of
// the decision in force at the interval's start, and the per-binding totals
// equal the class totals with no remainder, today and in total, across local
// midnight.
func TestLossesClosePerBindingAcrossMidnight(t *testing.T) {
	a := lossLeg{name: "a", drawW: 2000, cmdW: 3000, binding: core.BindingNoSustainedSurplus, rank: 0}
	b := lossLeg{name: "b", drawW: 1000, cmdW: 1000, binding: core.BindingImportCut, rank: 1}
	var l core.Ledger
	day := At(0)
	steps := []struct {
		now   time.Time
		gridW float64
		a, b  core.Binding
	}{
		{day, 0, core.BindingNoSustainedSurplus, core.BindingImportCut},
		{day.Add(10 * time.Second), 1500, core.BindingNoSustainedSurplus, core.BindingImportCut}, // import: unintended
		{day.Add(20 * time.Second), -2500, core.BindingHysteresis, core.BindingLatest},           // export: missed
		{day.Add(30 * time.Second), 800, core.BindingHysteresis, core.BindingMaximum},
		{day.Add(40 * time.Second), -300, core.BindingStale, core.BindingStale},
	}
	for _, s := range steps {
		a.binding, b.binding = s.a, s.b
		sc, si, ls := lossLoads(s.now, s.gridW, false, a, b)
		l = core.Account(l, sc, si, ls, time.Minute, time.UTC, s.now)
	}
	set := core.Bindings()
	var sawMissed, sawUnintended bool
	for name, tot := range l.Loads {
		for what, p := range map[string]struct {
			c  core.Classes
			ls core.Losses
		}{"total": {tot.Total, tot.TotalLosses}, "today": {tot.Today, tot.TodayLosses}} {
			near(t, name+" "+what+" unintended", sumMap(p.ls.UnintendedByBinding), p.c.UnintendedWh)
			near(t, name+" "+what+" missed", sumMap(p.ls.MissedByBinding), p.ls.MissedWh)
			sawMissed = sawMissed || p.ls.MissedWh > 0
			sawUnintended = sawUnintended || p.c.UnintendedWh > 0
			for _, m := range []map[core.Binding]float64{p.ls.UnintendedByBinding, p.ls.MissedByBinding} {
				for k := range m {
					if !slices.Contains(set, k) {
						t.Errorf("%s: %q attributed energy but is not a documented binding", name, k)
					}
				}
			}
		}
	}
	if !sawMissed || !sawUnintended {
		t.Fatal("the scenario must produce both missed surplus and unintended import")
	}
	// The first interval was in force under the first decision's binding.
	if l.Loads["a"].TotalLosses.MissedByBinding[core.BindingHysteresis] <= 0 {
		t.Errorf("missed surplus of the export interval not attributed to the binding in force at its start: %+v", l.Loads["a"].TotalLosses)
	}
	if got := l.Loads["a"].TotalLosses.MissedByBinding[core.BindingStale]; got != 0 {
		t.Errorf("the last decision's binding %q took energy of an interval it did not start: %v", core.BindingStale, got)
	}
	// Site totals are the sum of the loads'.
	near(t, "site missed", l.Site.TotalLosses.MissedWh, missedOf(l, "a")+missedOf(l, "b"))
	near(t, "site missed by binding", sumMap(l.Site.TotalLosses.MissedByBinding), l.Site.TotalLosses.MissedWh)

	// An interval across local midnight splits today's share and keeps closing.
	mid := midnightLedger(t)
	for what, p := range map[string]struct {
		c  core.Classes
		ls core.Losses
	}{"total": {mid.Site.Total, mid.Site.TotalLosses}, "today": {mid.Site.Today, mid.Site.TodayLosses}} {
		near(t, "midnight "+what+" unintended", sumMap(p.ls.UnintendedByBinding), p.c.UnintendedWh)
		near(t, "midnight "+what+" missed", sumMap(p.ls.MissedByBinding), p.ls.MissedWh)
	}
	if !(mid.Site.TodayLosses.MissedWh > 0 && mid.Site.TodayLosses.MissedWh < mid.Site.TotalLosses.MissedWh) {
		t.Errorf("today's share of the midnight interval: today %v, total %v", mid.Site.TodayLosses.MissedWh, mid.Site.TotalLosses.MissedWh)
	}
	// And the next day starts from zero while the total keeps counting.
	if math.Abs(sumMap(mid.Site.TodayLosses.MissedByBinding)-mid.Site.TodayLosses.MissedWh) > tol {
		t.Error("today does not close")
	}
}

// midnightLedger runs one export interval that straddles local midnight.
func midnightLedger(t *testing.T) core.Ledger {
	t.Helper()
	a := lossLeg{name: "a", drawW: 0, cmdW: 0, binding: core.BindingNoSustainedSurplus}
	midnight := time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC)
	var l core.Ledger
	for _, now := range []time.Time{midnight.Add(-5 * time.Second), midnight.Add(5 * time.Second)} {
		sc, si, ls := lossLoads(now, -1000, false, a)
		l = core.Account(l, sc, si, ls, time.Minute, time.UTC, now)
	}
	return l
}

// SOL-ACCT-LOSSES-AND-MISSED-SURPLUS.C3, REQ-LOSS-BY-CONSTRAINT-001.C1: every decision the core takes names one
// binding from the documented set, so the breakdown never meets another key.
func TestLedgerKeysAreDecisionBindings(t *testing.T) {
	set := core.Bindings()
	var l core.Ledger
	c := safetycheck.New(t)
	var prev core.State
	stale := StaleInputs(At(0))
	for k := range 60 {
		now := At(time.Duration(k) * 5 * time.Second)
		in := Fresh(now)
		if k%4 == 0 {
			for _, v := range stale {
				in = v
				break
			}
			in.LastReport = now
		}
		d, next := c.Decide(Cfg, in, prev, now)
		prev = next
		if !slices.Contains(set, d.Binding) {
			t.Fatalf("decision %d names %q, not a documented binding", k, d.Binding)
		}
		l = core.Account(l, Cfg.Site, in.Site, []core.LedgerLoad{{Name: "x", Cfg: Cfg, In: in, Next: next, Decision: d}}, time.Minute, time.UTC, now)
	}
	for k := range l.Loads["x"].TotalLosses.UnintendedByBinding {
		if !slices.Contains(set, k) {
			t.Errorf("breakdown key %q is not a documented binding", k)
		}
	}
}

// SOL-ACCT-LOSSES-AND-MISSED-SURPLUS.C3, DEC-LOSSES-BY-BINDING-CONSTRAINT: a
// decision whose binding is empty or undocumented is filed under fail-safe, so
// the keys stay in the documented set and the per-binding sums close.
func TestUndocumentedBindingIsAttributedToFailSafe(t *testing.T) {
	set := core.Bindings()
	for _, b := range []core.Binding{"", "bogus"} {
		leg := lossLeg{name: "x", drawW: 1000, cmdW: 0, binding: b}
		for name, grid := range map[string]float64{"import": 2000, "export": -3000} {
			l := lossRun(core.Ledger{}, grid, false, leg)
			for scope, tot := range map[string]struct {
				c core.Classes
				l core.Losses
			}{"total": {l.Loads["x"].Total, l.Loads["x"].TotalLosses}, "today": {l.Loads["x"].Today, l.Loads["x"].TodayLosses}} {
				ls := tot.l
				for k := range ls.UnintendedByBinding {
					if !slices.Contains(set, k) {
						t.Errorf("%q/%s/%s: unintended key %q undocumented", b, name, scope, k)
					}
				}
				for k := range ls.MissedByBinding {
					if !slices.Contains(set, k) {
						t.Errorf("%q/%s/%s: missed key %q undocumented", b, name, scope, k)
					}
				}
				near(t, "unintended close", sumMap(ls.UnintendedByBinding), tot.c.UnintendedWh)
				near(t, "missed close", sumMap(ls.MissedByBinding), ls.MissedWh)
			}
		}
		l := lossRun(core.Ledger{}, -3000, false, leg)
		if got := l.Loads["x"].TotalLosses.MissedByBinding[core.BindingFailSafe]; got <= 0 {
			t.Errorf("%q: missed surplus not filed under fail-safe: %v", b, got)
		}
	}
}

// SOL-ACCT-LOSSES-AND-MISSED-SURPLUS.C2: a load lost at the interval's start
// that reports again at its end counts no missed surplus.
func TestLostAtIntervalStartCountsNoMissedSurplus(t *testing.T) {
	start, end := At(0), At(10*time.Second)
	leg := lossLeg{name: "x", cmdW: 0, binding: core.BindingLost}
	sc, si, ls := lossLoads(start, 0, false, leg)
	ls[0].In.LastReport = time.Time{}
	ls[0].Decision.Command.None = true
	l := core.Account(core.Ledger{}, sc, si, ls, time.Minute, time.UTC, start)
	sc, si, ls = lossLoads(end, -3000, false, leg)
	l = core.Account(l, sc, si, ls, time.Minute, time.UTC, end)
	near(t, "lost at start", missedOf(l, "x"), 0)
}
