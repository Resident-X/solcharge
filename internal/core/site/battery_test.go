package site_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	. "github.com/Resident-X/solcharge/internal/core/site"
)

// batteryTicks feeds the window a grid reading of gridW received at 10 s and
// the load's draw of drawW measured with it, while the battery's readings
// arrive at the given times with the given values, one per tick, each tick
// at the battery reading's time (no earlier than 10 s). It returns the window
// after each tick.
func batteryTicks(t *testing.T, offer Offer, gridW, drawW float64, batAt []time.Duration, batW []float64) []Window {
	t.Helper()
	cfg := coretest.BatteryCfg(coretest.Cfg).Site
	grid := coretest.R(gridW, coretest.At(10*time.Second))
	var w Window
	var run Run
	var out []Window
	for i := range batAt {
		now := max(batAt[i], 10*time.Second)
		in := Inputs{Grid: grid, Battery: coretest.R(batW[i], coretest.At(batAt[i])), Offer: offer}
		run = NextRun(cfg, run, in, coretest.At(now))
		w = NextWindow(cfg, w, run, in, coretest.R(drawW, coretest.At(10*time.Second)), coretest.Cfg.Load.Draw,
			midChange(false), time.Minute, coretest.At(now))
		out = append(out, w)
	}
	return out
}

// SOL-RUN-SITE-MEASUREMENT-LINK.C5, DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY:
// a grid reading and a battery's, arriving apart, are paired conservatively.
// The grid reading waits for the battery's next reading, counted meanwhile at
// the one before it, as the most surplus it can show, and is no evidence;
// once paired it counts the battery at the higher of its readings either side
// (positive while it discharges), so a start or rise counts its charging at
// the lowest, and a cut its discharge at the highest, they allow. A battery
// reading taken at the grid reading's own moment pairs it at once; one a
// moment before it does not.
func TestBatteryPairedEitherSideOfTheGridReading(t *testing.T) {
	offered := Offer{Charging: true}
	for _, c := range []struct {
		name            string
		batAt           []time.Duration
		batW            []float64
		waitW, pairedW  float64 // the battery counted while waiting, and once paired
		pairedImportW   float64
		pairedOnFirstAt bool
	}{
		{"charging falls", []time.Duration{5 * time.Second, 15 * time.Second}, []float64{-3000, -1000}, -3000, -1000, -1000, false},
		{"charging rises", []time.Duration{5 * time.Second, 15 * time.Second}, []float64{-1000, -3000}, -1000, -1000, -1000, false},
		{"discharge rises", []time.Duration{5 * time.Second, 15 * time.Second}, []float64{200, 800}, 200, 800, 800, false},
		{"discharge falls", []time.Duration{5 * time.Second, 15 * time.Second}, []float64{800, 200}, 800, 800, 800, false},
		{"charging then discharging", []time.Duration{5 * time.Second, 15 * time.Second}, []float64{-3000, 300}, -3000, 300, 300, false},
		{"at the same moment", []time.Duration{10 * time.Second}, []float64{-2000}, 0, -2000, -2000, true},
		{"a moment before", []time.Duration{10*time.Second - time.Nanosecond, 15 * time.Second}, []float64{-2000, -2000}, -2000, -2000, -2000, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			ws := batteryTicks(t, offered, 0, 1400, c.batAt, c.batW)
			if !c.pairedOnFirstAt {
				w := ws[0]
				if len(w.Samples) != 0 || len(w.Awaiting) != 1 || w.Awaiting[0].BatteryW != c.waitW || w.Awaiting[0].W != 1400-c.waitW {
					t.Fatalf("before the battery's next reading: %+v, want the grid reading awaiting it, counted at %v W", w, c.waitW)
				}
			}
			w := ws[len(ws)-1]
			if len(w.Awaiting) != 0 || len(w.Samples) != 1 {
				t.Fatalf("once paired: %+v, want one sample", w)
			}
			x := w.Samples[0]
			if x.BatteryW != c.pairedW || x.ImportW() != c.pairedImportW {
				t.Errorf("paired: battery %v W, import %v W; want %v W and %v W", x.BatteryW, x.ImportW(), c.pairedW, c.pairedImportW)
			}
		})
	}
}

// SOL-RUN-SITE-MEASUREMENT-LINK.C5, DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED:
// the window counts the battery as the tick's offer says, every sample
// counted again on each tick, so no sample rests on charging the offer no
// longer makes (the threshold reached or lost, the state of charge unknown,
// the guaranteed draw changed). Charging not offered is not counted, nor is
// charging beside grid import beyond the guaranteed draw, while charging
// beside import within it is; discharge is counted whatever the offer.
func TestWindowCountsTheBatteryAsOfferedNow(t *testing.T) {
	cfg := coretest.BatteryCfg(coretest.Cfg).Site
	var w Window
	var run Run
	tick := func(at time.Duration, gridW, batW float64, o Offer) Window {
		in := Inputs{Grid: coretest.R(gridW, coretest.At(at)), Battery: coretest.R(batW, coretest.At(at)), Offer: o}
		run = NextRun(cfg, run, in, coretest.At(at))
		w = NextWindow(cfg, w, run, in, coretest.R(2000, coretest.At(at)), coretest.Cfg.Load.Draw, midChange(false),
			time.Minute, coretest.At(at))
		return w
	}
	tick(5*time.Second, 0, -1500, Offer{Charging: true})
	tick(10*time.Second, 300, -1500, Offer{Charging: true})
	for _, c := range []struct {
		name  string
		offer Offer
		wantW []float64 // each sample's surplus
	}{
		{"offered", Offer{Charging: true}, []float64{3500, 1700, 3500}},
		{"not offered", Offer{}, []float64{2000, 1700, 2000}},
		{"offered, import within the guaranteed draw", Offer{Charging: true, GuaranteedW: 2000}, []float64{3500, 3200, 3500}},
		{"offered, import at the entitlement", Offer{Charging: true, GuaranteedW: 300}, []float64{3500, 3200, 3500}},
		{"offered, import one watt beyond the entitlement", Offer{Charging: true, GuaranteedW: 299}, []float64{3500, 1700, 3500}},
	} {
		t.Run(c.name, func(t *testing.T) {
			saved, savedRun := w, run
			defer func() { w, run = saved, savedRun }()
			got := tick(15*time.Second, 0, -1500, c.offer)
			if len(got.Samples) != len(c.wantW) {
				t.Fatalf("%d samples, want %d", len(got.Samples), len(c.wantW))
			}
			for i, x := range got.Samples {
				if x.W != c.wantW[i] {
					t.Errorf("sample %d: surplus %v W, want %v W", i, x.W, c.wantW[i])
				}
			}
		})
	}
	// Discharge counts whatever the offer.
	for _, o := range []Offer{{}, {Charging: true}} {
		got := tick(20*time.Second, -400, 300, o)
		if x, _ := got.Latest(); x.ImportW() != -100 || x.W != 1700 {
			t.Errorf("discharging 300 W beside 400 W of export, offer %+v: import %v W, surplus %v W; want -100 W and 1700 W", o, x.ImportW(), x.W)
		}
	}
}

// SOL-RUN-SITE-MEASUREMENT-LINK.C5, REQ-BATTERY-SURPLUS-001.C3: a declared
// battery's power is a measurement the site's freshness requires, judged as
// any other (DEF-STALE-MEASUREMENT); its state of charge is not. Where no
// battery is declared, its readings are never read.
func TestDeclaredBatteryIsRequiredFresh(t *testing.T) {
	now := coretest.At(time.Minute)
	grid := coretest.R(0, now)
	declared, plain := coretest.BatteryCfg(coretest.Cfg).Site, coretest.Cfg.Site
	for _, c := range []struct {
		name       string
		battery    Reading
		cfg        Config
		wantFresh  bool
		staleOnSoC bool
	}{
		{"fresh", coretest.R(-500, now), declared, true, false},
		{"just short of its bound", coretest.R(-500, now.Add(-60*time.Second+time.Nanosecond)), declared, true, false},
		{"at its bound", coretest.R(-500, now.Add(-60*time.Second)), declared, false, false},
		{"missing", Reading{}, declared, false, false},
		{"implausible", coretest.R(20000, now), declared, false, false},
		{"replayed", Reading{Value: -500, Received: now, Replayed: true}, declared, false, false},
		{"stale state of charge", coretest.R(-500, now), declared, true, true},
		{"not declared, missing", Reading{}, plain, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := Inputs{Grid: grid, Battery: c.battery, SoC: coretest.R(50, now)}
			if c.staleOnSoC {
				in.SoC = coretest.R(50, now.Add(-time.Hour))
			}
			if got := c.cfg.Fresh(in, now); got != c.wantFresh {
				t.Errorf("fresh: %v, want %v", got, c.wantFresh)
			}
			if got := (core.Config{Site: c.cfg}).SiteFresh(in, now); got != c.wantFresh {
				t.Errorf("the gate's freshness: %v, want %v, as the core's", got, c.wantFresh)
			}
		})
	}
}

// REQ-BATTERY-SURPLUS-001.C1, DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED: the
// import a guaranteed draw entitles is limited by what the load draws, the
// lowest its range allows: a load drawing 2000 W of a 3000 W guaranteed draw
// entitles 2000 W of import, so charging counts beside 2000 W and not beside
// 2001 W; with no guaranteed draw it counts only while the grid imports
// nothing, whatever the load draws. Fed the same readings again, a window
// counts them the same.
func TestBatteryChargingCountsOnlyWithinTheDrawnEntitlement(t *testing.T) {
	for _, c := range []struct {
		name         string
		drawW, gridW float64
		guaranteedW  float64
		counts       bool
	}{
		{"import at the load's draw, below its guaranteed draw", 2000, 2000, 3000, true},
		{"import between the load's draw and its guaranteed draw", 2000, 2001, 3000, false},
		{"idle, no guaranteed draw, grid importing", 0, 2500, 0, false},
		{"idle, no guaranteed draw, grid importing one watt", 0, 1, 0, false},
		{"idle, no guaranteed draw, grid balanced", 0, 0, 0, true},
		{"idle, guaranteed draw not yet drawn, grid importing", 0, 1, 3000, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := Offer{Charging: true, GuaranteedW: c.guaranteedW}
			ws := batteryTicks(t, o, c.gridW, c.drawW, []time.Duration{10 * time.Second, 11 * time.Second, 12 * time.Second},
				[]float64{-6000, -6000, -6000})
			want := c.drawW - c.gridW
			if c.counts {
				want += 6000
			}
			for i, w := range ws[1:] {
				x, ok := w.Latest()
				if !ok || x.W != want {
					t.Fatalf("tick %d: surplus %v W (%v), want %v W", i+1, x.W, ok, want)
				}
			}
		})
	}
}
