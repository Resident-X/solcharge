package core_test

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	. "github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// pairSite is one interval of a load drawing 2000 W under cfg, 10 s long, whose
// closing decision sees the site inputs mk gives; the opening decision sees
// the same kind of inputs, fresh.
func pairSite(cfg core.Config, forcedW float64, mk func(now time.Time) site.Inputs) core.Totals {
	acct := func(now time.Time, prev core.Ledger) core.Ledger {
		in := Fresh(now)
		in.Site = mk(now)
		in.LoadDraw = R(2000, now)
		if forcedW > 0 {
			in.Request = core.Request{Kind: core.RequestForced, W: forcedW}
		}
		ll := core.LedgerLoad{Name: "car", Cfg: cfg, In: in, Next: core.State{DrawW: 2000, DrawSeen: true}}
		return core.Account(prev, cfg.Site, in.Site, []core.LedgerLoad{ll}, time.Minute, time.UTC, now)
	}
	return acct(At(10*time.Second), acct(At(0), core.Ledger{})).Loads["car"]
}

// JRN-REVIEW-ENERGY-001.C3, OBL-SAFETY-001.C1: energy drawn while any site
// measurement the ledger relies on is unusable is import and never solar,
// whichever way the grid reading is unusable (not a number, outside its
// plausible range, missing, replayed) and when a declared battery's reading
// is stale at exactly its freshness bound, while a battery reading a
// nanosecond inside the bound leaves the energy solar. Removing any one of
// the checks in the freshness rule leaves solar energy booked for its case.
func TestLedgerStaleSiteEnergyIsImportWhateverMakesTheMeasurementUnusable(t *testing.T) {
	bcfg := BatteryCfg(Cfg)
	bMax := bcfg.Site.Battery.MaxAge
	exporting := func(now time.Time) site.Inputs { return site.Inputs{Grid: R(-5000, now), Battery: R(0, now)} }
	for _, tc := range []struct {
		name      string
		cfg       core.Config
		edit      func(in *site.Inputs, now time.Time)
		wantSolar bool
	}{
		{"fresh and plausible", Cfg, func(*site.Inputs, time.Time) {}, true},
		{"grid not a number", Cfg, func(in *site.Inputs, _ time.Time) { in.Grid.Value = math.NaN() }, false},
		{"grid infinite", Cfg, func(in *site.Inputs, _ time.Time) { in.Grid.Value = math.Inf(-1) }, false},
		{"grid exporting beyond its plausible range", Cfg, func(in *site.Inputs, _ time.Time) { in.Grid.Value = Cfg.Site.Grid.Min - 1 }, false},
		{"grid at the edge of its plausible range", Cfg, func(in *site.Inputs, _ time.Time) { in.Grid.Value = Cfg.Site.Grid.Min }, true},
		{"grid missing", Cfg, func(in *site.Inputs, _ time.Time) { in.Grid = site.Reading{} }, false},
		{"grid replayed", Cfg, func(in *site.Inputs, _ time.Time) { in.Grid.Replayed = true }, false},
		{"battery a nanosecond inside its bound", bcfg, func(in *site.Inputs, now time.Time) { in.Battery = R(0, now.Add(-bMax+time.Nanosecond)) }, true},
		{"battery exactly at its bound", bcfg, func(in *site.Inputs, now time.Time) { in.Battery = R(0, now.Add(-bMax)) }, false},
		{"battery a nanosecond past its bound", bcfg, func(in *site.Inputs, now time.Time) { in.Battery = R(0, now.Add(-bMax-time.Nanosecond)) }, false},
		{"battery not a number", bcfg, func(in *site.Inputs, _ time.Time) { in.Battery.Value = math.NaN() }, false},
		{"battery missing", bcfg, func(in *site.Inputs, _ time.Time) { in.Battery = site.Reading{} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// JRN-REVIEW-ENERGY-001.C3:
			got := pairSite(tc.cfg, 0, func(now time.Time) site.Inputs {
				in := exporting(now)
				if now.Equal(At(10 * time.Second)) { // only the closing decision's readings are spoiled
					tc.edit(&in, now)
				}
				return in
			})
			if tc.wantSolar {
				near(t, "solar", got.Total.SolarWh, wh(2000))
				near(t, "import", got.Total.IntendedWh+got.Total.UnintendedWh, 0)
				return
			}
			near(t, "solar", got.Total.SolarWh, 0)
			near(t, "unintended import", got.Total.UnintendedWh, wh(2000))
			near(t, "energy", got.Total.Sum(), wh(2000))
		})
	}
}

// JRN-UNATTENDED-DAY-001.C2, REQ-INTENDED-IMPORT-001.C5: import is intended up
// to the guaranteed draw and no further: a draw exactly the guaranteed draw
// has no unintended import, a draw a watt over has exactly that watt
// unintended, and a draw a watt under is all intended. Changing the split
// from the lesser of the two to anything else fails the exact figures.
func TestImportSplitsAtExactlyTheGuaranteedDraw(t *testing.T) {
	const guaranteedW = 1500.0
	for _, tc := range []struct {
		name         string
		drawW        float64
		wantIntended float64
		wantUnint    float64
	}{
		{"a watt under the guaranteed draw", guaranteedW - 1, guaranteedW - 1, 0},
		{"exactly the guaranteed draw", guaranteedW, guaranteedW, 0},
		{"a watt over the guaranteed draw", guaranteedW + 1, guaranteedW, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// JRN-UNATTENDED-DAY-001.C2: no export, so the whole draw is import
			got := pair(t, tc.drawW, tc.drawW+500, 0, guaranteedW).Loads["car"].Total
			near(t, "intended import", got.IntendedWh, wh(tc.wantIntended))
			near(t, "unintended import", got.UnintendedWh, wh(tc.wantUnint))
			near(t, "solar", got.SolarWh, 0)
		})
	}
}

// JRN-UNATTENDED-DAY-001.C2, REQ-LOSS-BY-CONSTRAINT-001.C2: an interval's
// import is filed under the constraint the decision that opened it named, the
// one in force when it occurred, not the one the decision that closed it
// names. Reading the closing decision's binding fails the first two
// assertions.
func TestImportIsFiledUnderTheBindingInForceAtTheIntervalStart(t *testing.T) {
	acct := func(prev core.Ledger, at time.Duration, bind core.Binding) core.Ledger {
		now := At(at)
		in := Fresh(now)
		in.Site.Grid = R(2000, now) // importing exactly the draw, nothing guaranteed
		in.LoadDraw = R(2000, now)
		ll := core.LedgerLoad{Name: "car", Cfg: Cfg, In: in, Next: core.State{DrawW: 2000, DrawSeen: true}, Decision: core.Decision{Binding: bind}}
		return core.Account(prev, Cfg.Site, in.Site, []core.LedgerLoad{ll}, time.Minute, time.UTC, now)
	}
	l := acct(core.Ledger{}, 0, core.BindingImportCut)
	l = acct(l, 10*time.Second, core.BindingStale) // the binding changes at the end of the first interval
	by := l.Loads["car"].TotalLosses.UnintendedByBinding
	near(t, "first interval under the binding that opened it", by[core.BindingImportCut], wh(2000))
	near(t, "first interval under the binding that closed it", by[core.BindingStale], 0)
	l = acct(l, 20*time.Second, core.BindingMaximum)
	by = l.Loads["car"].TotalLosses.UnintendedByBinding
	near(t, "second interval under its opening binding", by[core.BindingStale], wh(2000))
	near(t, "the first interval is not re-filed", by[core.BindingImportCut], wh(2000))
	near(t, "filed total", by[core.BindingImportCut]+by[core.BindingStale]+by[core.BindingMaximum], l.Loads["car"].Total.UnintendedWh)
}

// JRN-UNATTENDED-DAY-001.C2: the bindings import is filed under are those of
// real decisions, interval by interval: a load run through the decision step
// by a surplus that then disappears has each 5 s interval's import filed under
// the binding of the decision that opened it. The scripted day is exact: the
// first interval (2000 W, drawn before the cut) under the steady load's
// rise-hysteresis binding, the second (1400 W, the floor) under the import cut
// that opened it, and each of the 58 after under no-sustained-surplus. The
// binding changes exactly at a tick twice, so reading the closing decision's
// binding, filing everything under one constraint or under none, or filing
// under the fail-safe binding, fails the exact figures.
func TestImportFromRealDecisionsIsFiledUnderTheBindingsTheyNamed(t *testing.T) {
	l := Steady(t, Cfg)
	var led core.Ledger
	var opened []core.Binding // the binding of the decision that opened each interval
	account := func() {
		ll := core.LedgerLoad{Name: "car", Cfg: Cfg, In: l.In, Next: l.St, Decision: l.D}
		led = core.Account(led, Cfg.Site, l.In.Site, []core.LedgerLoad{ll}, time.Minute, time.UTC, l.Now)
	}
	account()
	l.SurplusW = -1500 // the house now needs power: the load's draw is import until it is cut
	for range 60 {
		opened = append(opened, l.D.Binding)
		l.Tick()
		account()
	}
	if opened[0] != core.BindingHysteresis || opened[1] != core.BindingImportCut || opened[2] != core.BindingNoSustainedSurplus {
		t.Fatalf("setup: the decisions opening the first intervals named %v, want the hysteresis, import cut and no-sustained-surplus bindings", opened[:3])
	}
	car := led.Loads["car"]
	w5 := func(w float64) float64 { return w * 5 / 3600 }
	want := map[core.Binding]float64{
		core.BindingHysteresis:         w5(2000),
		core.BindingImportCut:          w5(1400),
		core.BindingNoSustainedSurplus: 58 * w5(1400),
	}
	got := car.TotalLosses.UnintendedByBinding
	for b, w := range got {
		if _, ok := want[b]; !ok && w > 0 {
			t.Errorf("%.3f Wh of import filed under %q, which the scripted decisions never opened an interval with", w, b)
		}
	}
	for b, w := range want {
		near(t, "import filed under "+string(b), got[b], w)
	}
	near(t, "unintended import over the interval", car.Total.UnintendedWh, w5(2000)+w5(1400)+58*w5(1400))
}
