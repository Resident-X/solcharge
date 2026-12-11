package oracle

import (
	"math"
	"testing"
	"time"
)

func near(t *testing.T, name string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s = %.1f, want %.1f ± %.1f", name, got, want, tol)
	}
}

// Night: no grid data at all. Fast is intended import, min_solar holds the
// floor; never solar.
func TestLedgerNightNoGridData(t *testing.T) {
	for _, tc := range []struct {
		mode  Mode
		field func(EnergyCounters) float64
	}{
		{ModeFast, func(c EnergyCounters) float64 { return c.IntendedWh }},
		{ModeMinSolar, func(c EnergyCounters) float64 { return c.FloorWh }},
	} {
		s := newSite(t, tc.mode)
		s.frozen = true                 // no grid samples at all
		s.in.Solar.GridAt = time.Time{} // never received
		s.run(time.Hour)
		l := s.st.Ledger.Total
		ev := l.SolarWh + l.LagWh + l.FloorWh + l.IntendedWh
		if l.SolarWh != 0 || l.LagWh != 0 || l.MissedWh != 0 {
			t.Errorf("%s at night: solar %.0f lag %.0f missed %.0f Wh, want 0", tc.mode, l.SolarWh, l.LagWh, l.MissedWh)
		}
		if ev < 1000 || math.Abs(tc.field(l)-ev) > 1 {
			t.Errorf("%s at night: %.0f Wh in the wrong bucket (%+v)", tc.mode, ev, l)
		}
	}
}

// Day: solar into the car, a floor hold under a cloud, and a lag event when
// a load appears above the floor.
func TestLedgerCauses(t *testing.T) {
	s := newSite(t, ModeSolar)
	s.houseW, s.pvW = 400, 400+5000
	s.run(10 * time.Minute) // charging from surplus (~21 A)
	l0 := s.st.Ledger.Total
	if l0.SolarWh < 200 || l0.LagWh+l0.FloorWh > 5 {
		t.Fatalf("surplus charging: %+v", l0)
	}
	s.houseW += 2000 // a load: one sample of lag import, then cut
	s.run(time.Minute)
	l1 := s.st.Ledger.Total
	if l1.LagWh <= l0.LagWh || l1.LagEvents != 1 || s.st.Ledger.Worst == nil {
		t.Fatalf("load: lag %.1f → %.1f Wh, events %d", l0.LagWh, l1.LagWh, l1.LagEvents)
	}
	s.houseW = 400
	s.pvW = 400 + 1000 // cloud: below the floor's draw → hold 6 A, import
	s.run(5 * time.Minute)
	l2 := s.st.Ledger.Total
	if l2.FloorWh <= l1.FloorWh {
		t.Fatalf("floor hold not counted: %+v", l2)
	}
	if s.st.Ledger.Today != l2 {
		t.Errorf("today %+v != total %+v on day one", s.st.Ledger.Today, l2)
	}
}

func TestLedgerDayRollover(t *testing.T) {
	s := newSite(t, ModeFast)
	s.now = time.Date(2026, 12, 7, 23, 50, 0, 0, sydney)
	s.t0 = s.now
	s.run(20 * time.Minute)
	l := s.st.Ledger
	if l.Day != "2026-12-08" || l.Today.IntendedWh >= l.Total.IntendedWh || l.Today.IntendedWh <= 0 {
		t.Fatalf("rollover: day %s today %.0f total %.0f", l.Day, l.Today.IntendedWh, l.Total.IntendedWh)
	}
	near(t, "today ≈ 10 min of fast", l.Today.IntendedWh, l.Total.IntendedWh/2, l.Total.IntendedWh/5)
}

// Live run 4: a 0 Wh, 1 s "lag event" around fast mode. Import measured
// under a fast limit is intended even on the first tick after switching
// back to solar, and lag events under LagEventMinWh are not listed or
// counted (their energy still is).
func TestLedgerFastSwitchAndTinyEvents(t *testing.T) {
	s := newSite(t, ModeFast)
	s.houseW, s.pvW = 400, 400+2000 // 32 A from 2 kW of surplus: ~5.4 kW import
	s.run(5 * time.Minute)
	if l := s.st.Ledger.Total; l.IntendedWh < 100 || l.LagWh != 0 {
		t.Fatalf("fast: %+v", l)
	}
	s.s.Mode = ModeSolar // back to solar: the first tick still measures the 32 A draw
	s.run(time.Minute)
	if l := s.st.Ledger.Total; l.LagWh > 0.5 || l.LagEvents != 0 {
		t.Fatalf("after fast → solar: lag %.2f Wh, %d events (want intended)", l.LagWh, l.LagEvents)
	}

	s = newSite(t, ModeSolar)
	s.houseW, s.pvW = 400, 400+5000
	s.run(10 * time.Minute)
	l0 := s.st.Ledger.Total
	s.houseW += 450 // one tick of a few hundred watts of import, then cut
	s.run(5 * time.Second)
	s.houseW -= 450
	s.run(time.Minute)
	l1 := s.st.Ledger.Total
	if l1.LagWh <= l0.LagWh || l1.LagWh-l0.LagWh >= LagEventMinWh {
		t.Fatalf("tiny load: lag %.2f → %.2f Wh", l0.LagWh, l1.LagWh)
	}
	if l1.LagEvents != l0.LagEvents || len(s.st.Ledger.Recent) != 0 {
		t.Fatalf("a %.2f Wh event was counted (%d → %d)", l1.LagWh-l0.LagWh, l0.LagEvents, l1.LagEvents)
	}
}
