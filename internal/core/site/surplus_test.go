package site_test

import (
	"testing"
	"time"

	. "github.com/Resident-X/solcharge/internal/core/site"
)

// REQ-HA-SITE-VIEW-001.C1 (DEF-SURPLUS, DEF-STALE-MEASUREMENT): the site's
// surplus is the controlled loads' fresh draw less the grid reading, with a
// declared battery's charging counted in and its discharge taken off; it has no
// figure while the grid reading, or a declared battery's power, is stale, and a
// load whose draw is stale is left out, never counted at its last value.
func TestSurplusOfTheSite(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	b := Bounds{MaxAge: 30 * time.Second, Min: -20000, Max: 20000}
	cfg := Config{Grid: b, Battery: b}
	rd := func(v float64, age time.Duration) Reading { return Reading{Value: v, Received: now.Add(-age)} }
	draw := func(v float64, age time.Duration) LoadDraw { return LoadDraw{Reading: rd(v, age), Bounds: b} }
	bat := cfg
	bat.BatteryDeclared = true
	for _, c := range []struct {
		name  string
		cfg   Config
		in    Inputs
		loads []LoadDraw
		want  float64
		ok    bool
	}{
		{"export alone", cfg, Inputs{Grid: rd(-3000, time.Second)}, nil, 3000, true},
		{"a load's draw is surplus it already takes", cfg, Inputs{Grid: rd(-1000, time.Second)}, []LoadDraw{draw(2000, time.Second), draw(500, 2*time.Second)}, 3500, true},
		{"import is no surplus", cfg, Inputs{Grid: rd(800, time.Second)}, nil, -800, true},
		{"a stale load's draw is left out", cfg, Inputs{Grid: rd(-1000, time.Second)}, []LoadDraw{draw(2000, time.Minute), draw(500, time.Second)}, 1500, true},
		{"a replayed load's draw is left out", cfg, Inputs{Grid: rd(-1000, time.Second)}, []LoadDraw{{Reading: Reading{Value: 2000, Received: now, Replayed: true}, Bounds: b}}, 1000, true},
		{"a stale grid has no surplus", cfg, Inputs{Grid: rd(-3000, time.Minute)}, []LoadDraw{draw(500, time.Second)}, 0, false},
		{"a missing grid has no surplus", cfg, Inputs{}, nil, 0, false},
		{"battery charging counts in", bat, Inputs{Grid: rd(-1000, time.Second), Battery: rd(-1500, time.Second)}, nil, 2500, true},
		{"battery discharge is taken off", bat, Inputs{Grid: rd(-1000, time.Second), Battery: rd(400, time.Second)}, nil, 600, true},
		{"a stale battery has no surplus", bat, Inputs{Grid: rd(-1000, time.Second), Battery: rd(400, time.Minute)}, nil, 0, false},
		{"a battery not declared is ignored", cfg, Inputs{Grid: rd(-1000, time.Second), Battery: rd(400, time.Minute)}, nil, 1000, true},
	} {
		if got, ok := c.cfg.Surplus(c.in, c.loads, now); got != c.want || ok != c.ok {
			t.Errorf("%s: surplus %v, %v; want %v, %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

// REQ-NO-OVERSTATED-SURPLUS-001.C4 (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY):
// the surplus the loads share counts each load at its draw when the site
// measurement was taken, the lower of its measurements either side, so a load
// that started drawing just after the site measurement never counts, and a
// site measurement no load's draw has been measured after waits.
func TestPairedSurplusCountsALoadAtItsDrawWhenTheSiteWasMeasured(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	b := Bounds{MaxAge: 30 * time.Second, Min: 0, Max: 20000}
	cfg := Config{Grid: Bounds{MaxAge: 30 * time.Second, Min: -20000, Max: 20000}}
	at := now.Add(-4 * time.Second)
	grid := Reading{Value: -2000, Received: at}
	rd := func(v float64, age time.Duration) Reading { return Reading{Value: v, Received: now.Add(-age)} }
	for _, c := range []struct {
		name   string
		d      PairedDraw
		want   float64
		paired bool
	}{
		{"a load that began drawing after the site measurement counts at what it drew before", PairedDraw{Window: Window{Draw: rd(0, 6*time.Second)}, Reading: rd(2300, 2*time.Second), Bounds: b}, 2000, true},
		{"a steady load counts at its draw", PairedDraw{Window: Window{Draw: rd(2300, 6*time.Second)}, Reading: rd(2300, 2*time.Second), Bounds: b}, 4300, true},
		{"a load not yet measured after the site measurement waits", PairedDraw{Window: Window{Draw: rd(2300, 6*time.Second)}, Reading: rd(2300, 6*time.Second), Bounds: b}, 4300, false},
		{"a load with no fresh measurement counts at its lowest", PairedDraw{Reading: rd(2300, time.Minute), Bounds: b}, 2000, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, paired, ok := cfg.PairedSurplus(Inputs{Grid: grid}, []PairedDraw{c.d}, now)
			if !ok || paired != c.paired || w != c.want {
				t.Errorf("surplus %v paired %v ok %v, want %v paired %v", w, paired, ok, c.want, c.paired)
			}
		})
	}
}

// REQ-NO-OVERSTATED-SURPLUS-001.C4 (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY):
// the branches of a load's draw at the site measurement, each with the case
// one step either side. A site measurement already waiting counts at what the
// load drew just before it until the load is measured at or after it (paired
// at that very instant, not one before); a site measurement first seen counts
// the load unmeasured, at its lowest, once the draw before it is a freshness
// bound old (at exactly the bound, not one step inside).
func TestPairedSurplusBranchesOfALoadsDrawAtTheSiteMeasurement(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	b := Bounds{MaxAge: 30 * time.Second, Min: 0, Max: 20000}
	cfg := Config{Grid: Bounds{MaxAge: 30 * time.Second, Min: -20000, Max: 20000}}
	at := now.Add(-4 * time.Second)
	grid := Reading{Value: -2000, Received: at}
	rd := func(v float64, received time.Time) Reading { return Reading{Value: v, Received: received} }
	waiting := func(drawn bool, lowW float64) Window {
		return Window{Awaiting: []Awaiting{{Sample: Sample{At: at, Draw: Range{LowW: lowW}}, BeforeW: 1800, Drawn: drawn}}}
	}
	other := Window{Awaiting: []Awaiting{{Sample: Sample{At: at.Add(-time.Second)}, BeforeW: 1800}}}
	for _, c := range []struct {
		name   string
		d      PairedDraw
		want   float64
		paired bool
	}{
		{"awaiting, its draw already settled: counted at the settled low end", PairedDraw{Window: waiting(true, 1500), Reading: rd(2300, now.Add(-time.Second)), Bounds: b}, 3500, true},
		{"awaiting, the load's meter stale: counted at its lowest and paired", PairedDraw{Window: waiting(false, 0), Reading: rd(2300, now.Add(-30*time.Second)), Bounds: b}, 2000, true},
		{"awaiting, the load's meter one step inside the freshness bound: still counted at what it drew before, waiting", PairedDraw{Window: waiting(false, 0), Reading: rd(2300, now.Add(-30*time.Second+time.Nanosecond)), Bounds: b}, 3800, false},
		{"awaiting, measured exactly at the site measurement: paired at the lower of the two", PairedDraw{Window: waiting(false, 0), Reading: rd(1600, at), Bounds: b}, 3600, true},
		{"awaiting, measured one step before the site measurement: still waiting", PairedDraw{Window: waiting(false, 0), Reading: rd(1600, at.Add(-time.Nanosecond)), Bounds: b}, 3800, false},
		{"awaiting, measured after at a higher draw: counted at the lower, the one before", PairedDraw{Window: waiting(false, 0), Reading: rd(2900, now.Add(-time.Second)), Bounds: b}, 3800, true},
		{"waiting for another site measurement only: this one is first seen", PairedDraw{Window: other, Reading: rd(2300, now.Add(-time.Second)), Bounds: b}, 2000 + 0, true},
		{"first seen, the draw before it exactly a freshness bound old: unmeasured, at its lowest", PairedDraw{Window: Window{Draw: rd(2300, at.Add(-30*time.Second))}, Reading: rd(2300, now.Add(-time.Second)), Bounds: b}, 2000, true},
		{"first seen, the draw before it one step inside the bound: counted at the lower of its measurements", PairedDraw{Window: Window{Draw: rd(2300, at.Add(-30*time.Second+time.Nanosecond))}, Reading: rd(2300, now.Add(-time.Second)), Bounds: b}, 4300, true},
		{"first seen, no measurement of the draw yet before it: unmeasured, at its lowest", PairedDraw{Reading: rd(2300, now.Add(-time.Second)), Bounds: b}, 2000, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, paired, ok := cfg.PairedSurplus(Inputs{Grid: grid}, []PairedDraw{c.d}, now)
			if !ok || paired != c.paired || w != c.want {
				t.Errorf("surplus %v paired %v ok %v, want %v paired %v", w, paired, ok, c.want, c.paired)
			}
		})
	}
}
