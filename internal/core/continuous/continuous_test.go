package continuous

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/site"
)

// SOL-CORE-RAISE-AND-START.C1, .C3: a start or rise rests only on the
// window's samples, the site measurements paired with the load's draw. A site
// measurement awaiting the load's next measurement is no evidence: with the
// samples spanning less than the start time it starts nothing, even though
// counted it would complete the start time, and the decision names the wait.
// Nor does any start or rise go above the most an awaiting measurement could
// show once paired: it bounds them as the newest site measurement, with the
// margin and the hysteresis as a paired one would, and a start is held back
// while it would fail the floor test a paired one must pass.
// REQ-NO-OVERSTATED-SURPLUS-001.C4, REQ-NO-OVERSTATED-SURPLUS-001.C5, REQ-RAISE-BOUND-001.C1
func TestStartAndRiseRestOnPairedSamplesOnly(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cfg := Config{Site: site.Config{Grid: site.Bounds{MaxAge: time.Minute}, MaxGap: 12 * time.Second, Smooth: 30 * time.Second},
		FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100, HysteresisW: 50,
		StartTime: time.Minute, EvidencePerW: 20 * time.Millisecond, EvidenceMin: 10 * time.Second, EvidenceFull: time.Minute,
		ToleranceW: 300}
	window := func(samples int, ceilW ...float64) site.Window {
		var w site.Window
		for i := range samples {
			w.Samples = append(w.Samples, site.Sample{At: t0.Add(time.Duration(i) * 5 * time.Second), W: 6000, Mean: 6000})
		}
		for i, c := range ceilW {
			at := t0.Add(time.Duration(samples+i) * 5 * time.Second)
			x := site.Sample{At: at, W: c, Mean: c}
			w.Awaiting = append(w.Awaiting, site.Awaiting{Sample: x})
		}
		return w
	}
	draw := site.Reading{Value: 0, Received: t0.Add(time.Minute)}
	running := State{Change: t0.Add(-time.Minute)}
	for _, c := range []struct {
		name   string
		cmdW   float64
		w      site.Window
		s      State
		wantW  float64
		wantLm Limit
	}{
		{"start: 55 s paired, one more awaiting", 0, window(12, 6000), State{}, 0, Awaiting},
		{"start: 60 s paired", 0, window(13), State{}, 5800, Hysteresis},
		{"start: 60 s paired, an awaiting measurement showing at most 2000 W", 0, window(13, 6000, 2000), State{}, 1800, Hysteresis},
		{"start: 60 s paired, an awaiting measurement whose mean is short of the floor's hysteresis", 0, window(13, 1520), State{}, 0, Hysteresis},
		{"start: 60 s paired, an awaiting measurement below the floor", 0, window(13, 1000), State{}, 0, Latest},
		{"rise: 60 s paired, an awaiting measurement showing at most 3000 W", 2000, window(13, 3000), running, 2800, Hysteresis},
		{"rise: 5 s paired, 15 s more awaiting", 2000, window(2, 2650, 2650, 2650), running, 2000, Awaiting},
		{"rise: 60 s paired, awaiting at most 6000 W", 2000, window(13, 6000), running, 5800, Hysteresis},
	} {
		in := Inputs{Draw: draw, Window: c.w}
		in.Draw.Value = c.cmdW
		if got, why, _ := Command(cfg, in, c.cmdW, c.s); got != c.wantW || why != c.wantLm {
			t.Errorf("%s: %v W naming %d, want %v W naming %d", c.name, got, why, c.wantW, c.wantLm)
		}
	}
}

// SOL-CORE-RAISE-AND-START.C1, .C3: while a site measurement awaits the
// load's next measurement it bounds a start as it bounds a rise, with the
// load counted at its measurement just before it: what it shows so counted,
// its value and its recent mean, with the demand's allowance, must pass the
// floor test the samples pass, and the start goes no higher than that
// measurement supports with the margin and the hysteresis. Such a bound
// holds the start no lower than the window would give once the measurement
// is paired at the most it can show, so the decision names the limit the
// waiting measurement set, not the wait.
// REQ-NO-OVERSTATED-SURPLUS-001.C4, REQ-RAISE-BOUND-001.C1
func TestAwaitingBoundsAStartAtTheLoadsDrawBefore(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cfg := Config{Site: site.Config{Grid: site.Bounds{MaxAge: time.Minute}, MaxGap: 12 * time.Second, Smooth: 30 * time.Second},
		FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100, HysteresisW: 50,
		StartTime: time.Minute, EvidencePerW: 20 * time.Millisecond, EvidenceMin: 10 * time.Second, EvidenceFull: time.Minute,
		ToleranceW: 300}
	var w site.Window
	for i := range 13 { // 60 s of paired samples at 6000 W
		w.Samples = append(w.Samples, site.Sample{At: t0.Add(time.Duration(i) * 5 * time.Second), W: 6000, Mean: 6000})
	}
	at := t0.Add(65 * time.Second)
	for _, c := range []struct {
		name       string
		mostW      float64
		mean       float64
		allowanceW float64
		wantW      float64
		wantLm     Limit
	}{
		{"at most 3000 W", 3000, 5750, 0, 2800, Hysteresis},
		{"at most 1000 W, below the floor", 1000, 5250, 0, 0, Latest},
		{"at most 1000 W, with a 500 W allowance covering the floor", 1000, 5250, 500, 1400, Latest},
		{"at most 1600 W, mean short of the floor's hysteresis", 1600, 1520, 0, 0, Hysteresis},
		{"at most 1600 W, mean short, with a 100 W allowance", 1600, 1520, 100, 1400, Hysteresis},
		{"at most 6000 W", 6000, 6000, 0, 5800, Hysteresis},
	} {
		ww := w
		ww.Awaiting = []site.Awaiting{{Sample: site.Sample{At: at, W: c.mostW, Mean: c.mean}}}
		in := Inputs{AllowanceW: c.allowanceW, Draw: site.Reading{Value: 0, Received: at.Add(-time.Second)}, Window: ww}
		if got, why, _ := Command(cfg, in, 0, State{}); got != c.wantW || why != c.wantLm {
			t.Errorf("%s: started at %v W naming %d, want %v W naming %d", c.name, got, why, c.wantW, c.wantLm)
		}
	}
}

// SOL-CORE-RAISE-AND-START.C4: a load capped for drawing less than offered is
// offered at most its measured draw plus the headroom, rounded down to its
// resolution. With a fractional draw (16.3 A at 230 V, headroom 2 A) that is
// 18 A, where the predecessor rounded the draw up first and offered 19 A:
// divergence underdraw-cap-within-headroom (DEC-PREDECESSOR-DIVERGENCES).
// REQ-UNDERDRAW-HEADROOM-001.C1
func TestUnderdrawCapStaysWithinTheHeadroom(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cfg := Config{FloorW: 6 * 230, MaxW: 32 * 230, StepW: 230, HeadroomW: 2 * 230, ToleranceW: 345, ResponseTime: 10 * time.Second}
	s := State{Change: t0.Add(-time.Minute), Capped: true}
	in := Inputs{Draw: site.Reading{Value: 16.3 * 230, Received: t0}}
	got, why, _ := Command(cfg, in, 24*230, s)
	if want := 18.0 * 230; math.Abs(got-want) > 1e-6 || why != Headroom {
		t.Fatalf("capped at %v W naming %d, want %v W (18 A) naming %d", got, why, want, Headroom)
	}
	if got > in.Draw.Value+cfg.HeadroomW {
		t.Fatalf("offer %v W exceeds draw plus headroom %v W", got, in.Draw.Value+cfg.HeadroomW)
	}
}

// SOL-CORE-RAISE-AND-START.C2: a configured start time of zero never lets a
// load start on a measurement that does not cover its floor: the newest
// sample must cover it whatever the start time. Found by the engine's review
// of the build: with a start time of zero the stretch's length alone let a
// load start at its floor on a measurement showing 2000 W of import.
// REQ-START-SUSTAINED-001.C1, REQ-RAISE-BOUND-001.C1
func TestZeroStartTimeNeverStartsOnImport(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cfg := Config{Site: site.Config{Grid: site.Bounds{MaxAge: time.Minute}, MaxGap: 12 * time.Second, Smooth: 30 * time.Second},
		FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100, HysteresisW: 50,
		StartTime: 0, EvidencePerW: 20 * time.Millisecond, EvidenceMin: 10 * time.Second, EvidenceFull: time.Minute,
		ToleranceW: 300}
	draw := site.Reading{Value: 0, Received: t0.Add(time.Second)}
	for _, c := range []struct {
		name  string
		w, m  float64
		wantW float64
	}{
		{"one sample showing 2000 W of import", -2000, -2000, 0},
		{"one sample just short of the floor", 1400, 1400, 0},
		{"one sample covering the floor: starts at the floor, a rise above it needs its evidence time", 3000, 3000, 1400},
	} {
		w := site.Window{Samples: []site.Sample{{At: t0, W: c.w, Mean: c.m}}}
		if got, why, _ := Command(cfg, Inputs{Draw: draw, Window: w}, 0, State{}); got != c.wantW {
			t.Errorf("%s: %v W naming %d, want %v W", c.name, got, why, c.wantW)
		}
	}
}

// SOL-CORE-RAISE-AND-START.C3: a site measurement is mid-change only between
// a commanded change and the end of the declared response time, the earliest
// a measurement of the load's draw can show its response: whether or not the
// load has responded since, a later site measurement is not mid-change. A
// load never commanded has no change to be in the middle of.
func TestMidChangeEndsAtTheResponseTime(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cfg := Config{ResponseTime: 10 * time.Second}
	changed := State{}.Changed(cfg, t0, 0)
	for _, c := range []struct {
		name string
		s    State
		at   time.Duration
		want bool
	}{
		{"never commanded", State{}, 5 * time.Second, false},
		{"at the change", changed, 0, false},
		{"inside the response time", changed, 5 * time.Second, true},
		{"at the end of the response time", changed, 10 * time.Second, true},
		{"just after it, no response measured", changed, 10*time.Second + time.Millisecond, false},
		{"10 min after it, the meter silent throughout", changed, 10 * time.Minute, false},
	} {
		if got := c.s.MidChange(cfg, t0.Add(c.at)); got != c.want {
			t.Errorf("%s: mid-change %v, want %v", c.name, got, c.want)
		}
	}
}

// SOL-CORE-CUTS-CAPS-HOLDS.C1: a load cut from 6000 W to 3000 W on 2900 W of
// import is not cut again for that import by a site measurement taken within
// its response time that still shows it, even when its own meter already
// reads the new 3000 W: there it counts at no less than its 6000 W before the
// cut. Import beyond that, 1000 W more, is cut at once; after the response
// time the same reading is the import it shows.
// REQ-IMPORT-CUT-001.C3
func TestCutNotRepeatedForTheSameImport(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cfg := Config{FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100}
	s := State{}.Changed(cfg, t0, 6000)
	for _, c := range []struct {
		name  string
		at    time.Duration
		gridW float64
		cut   bool
		wantW float64
	}{
		{"within the response time, the same import", 5 * time.Second, 2900, false, 3000},
		{"within the response time, 1000 W more", 5 * time.Second, 3900, true, 2000},
		{"after the response time", 15 * time.Second, 2900, true, 1400},
	} {
		at := t0.Add(c.at)
		in := Inputs{Grid: site.Reading{Value: c.gridW, Received: at}, GridFresh: true,
			Draw: site.Reading{Value: 3000, Received: at}, DrawFresh: true}
		if w, cut, _ := cfg.Cut(in, 3000, s, at); cut != c.cut || w != c.wantW {
			t.Errorf("%s: %v W, cut %v; want %v W, cut %v", c.name, w, cut, c.wantW, c.cut)
		}
	}
}

// cutWindow is the site window as the core pairs it for a cut judged at t2:
// a tick at t1 sees an earlier site measurement and the load's draw d1, and
// a tick at t2 sees the site measurement g and the load's draw d2, which is
// d1 again when the load's meter has not reported since.
func cutWindow(t *testing.T, cfg Config, t1, t2 time.Time, d1, g, d2 site.Reading, mid func(time.Time) bool) site.Window {
	drawB := site.Bounds{MaxAge: 30 * time.Second, Min: -50, Max: 10800}
	var run site.Run
	var w site.Window
	for _, tick := range []struct {
		now   time.Time
		in    site.Inputs
		drawR site.Reading
	}{
		{t1, site.Inputs{Grid: site.Reading{Value: -500, Received: t1}}, d1},
		{t2, site.Inputs{Grid: g}, d2},
	} {
		run = site.NextRun(cfg.Site, run, tick.in, tick.now)
		w = site.NextWindow(cfg.Site, w, run, tick.in, tick.drawR, drawB, mid, cfg.Keep(), tick.now)
	}
	if _, ok := w.At(g.Received); !ok {
		t.Fatalf("setup: the window holds no entry for the site measurement at %s", g.Received)
	}
	return w
}

// SOL-CORE-CUTS-CAPS-HOLDS.C1: a cut counts the load at the most it can have
// drawn when the site measurement was taken, so a measurement taken while the
// load's draw moved never makes a cut go below the export margin, and errs
// towards import until the next measurement, which cuts it:
//   - (a) raised from 3000 W to 4000 W, the load's meter reads 4000 W before a
//     site measurement showing 200 W of import mid-change and nothing after
//     it: counted at 4000 W, the cut goes to 3700 W. The first site
//     measurement after the cut's response time, 900 W of import with the
//     load at 3700 W, cuts to the 2700 W margin level;
//   - (b) the same rise with the load's meter still reading the old 3000 W
//     either side: still counted at the new 4000 W, 3700 W, never the 2700 W
//     that would be 1000 W below the margin had the grid seen the new draw;
//   - (c) cut from 5000 W to 4000 W, then to 3500 W 6 s later, within the
//     response time: a site measurement 2 s after that can still show the
//     load at 5000 W, so 600 W of import cuts nothing (5000 W counted gives
//     4300 W);
//   - (d) a load that drops its own draw from 3000 W before the site
//     measurement to 1000 W after it, 200 W of import, no change in progress:
//     counted at 3000 W, the cut goes to 2700 W, not to its floor.
//
// REQ-IMPORT-CUT-001.C3
func TestCutCountsTheLoadAtTheMostItCanHaveDrawn(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cfg := Config{Site: site.Config{Grid: site.Bounds{MaxAge: time.Minute, Min: -30000, Max: 30000}, MaxGap: 12 * time.Second,
		Smooth: 30 * time.Second}, FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100}
	at := func(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }
	rd := func(w float64, sec int) site.Reading { return site.Reading{Value: w, Received: at(sec)} }
	cut := func(s State, cmdW float64, w site.Window, g, draw site.Reading) (float64, bool) {
		in := Inputs{Grid: g, GridFresh: true, Draw: draw, DrawFresh: true, Window: w}
		got, did, _ := cfg.Cut(in, cmdW, s, g.Received)
		return got, did
	}

	t.Run("(a) the probe: mid-change after a rise, then after the response time", func(t *testing.T) {
		s := State{}.Changed(cfg, at(0), 3000)
		w := cutWindow(t, cfg, at(5), at(6), rd(4000, 5), rd(200, 6), rd(4000, 5), func(x time.Time) bool { return s.MidChange(cfg, x) })
		if got, did := cut(s, 4000, w, rd(200, 6), rd(4000, 5)); !did || got != 3700 {
			t.Fatalf("mid-change: %v W, cut %v; want 3700 W", got, did)
		}
		s = s.Changed(cfg, at(6), 4000)
		w = cutWindow(t, cfg, at(16), at(17), rd(3700, 16), rd(900, 17), rd(3700, 17), func(x time.Time) bool { return s.MidChange(cfg, x) })
		if got, did := cut(s, 3700, w, rd(900, 17), rd(3700, 17)); !did || got != 2700 {
			t.Fatalf("after the response time: %v W, cut %v; want 2700 W", got, did)
		}
	})
	t.Run("(b) a rise with the load's meter still at the old draw", func(t *testing.T) {
		s := State{}.Changed(cfg, at(0), 3000)
		w := cutWindow(t, cfg, at(5), at(7), rd(3000, 5), rd(200, 6), rd(3000, 7), func(x time.Time) bool { return s.MidChange(cfg, x) })
		if got, did := cut(s, 4000, w, rd(200, 6), rd(3000, 7)); !did || got != 3700 {
			t.Fatalf("%v W, cut %v; want 3700 W, never below it", got, did)
		}
	})
	t.Run("(c) two reductions within one response time", func(t *testing.T) {
		s := State{}.Changed(cfg, at(0), 5000).Changed(cfg, at(6), 4000)
		w := cutWindow(t, cfg, at(7), at(8), rd(3500, 7), rd(600, 8), rd(3500, 8), func(x time.Time) bool { return s.MidChange(cfg, x) })
		if got, did := cut(s, 3500, w, rd(600, 8), rd(3500, 8)); did {
			t.Fatalf("%v W, cut %v; want no cut: counted at 5000 W the margin level is 4300 W", got, did)
		}
	})
	t.Run("(d) the load drops its own draw after the site measurement", func(t *testing.T) {
		s := State{}.Changed(cfg, at(-60), 2000)
		w := cutWindow(t, cfg, at(5), at(7), rd(3000, 5), rd(200, 6), rd(1000, 7), func(x time.Time) bool { return s.MidChange(cfg, x) })
		if got, did := cut(s, 3000, w, rd(200, 6), rd(1000, 7)); !did || got != 2700 {
			t.Fatalf("%v W, cut %v; want 2700 W, never below it", got, did)
		}
	})
}

// SOL-CORE-CUTS-CAPS-HOLDS.C2: a rise of surplus-drawn power that the
// evidence supports to 5800 W goes no higher than the headroom between the
// latest measured import and the cap allows, and names the import cap; with
// the headroom gone, it holds the command, still naming it.
// REQ-RAISE-UNDER-CAP-001.C1
func TestRiseLimitedByTheCapHeadroom(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cfg := Config{Site: site.Config{Grid: site.Bounds{MaxAge: time.Minute}, MaxGap: 12 * time.Second, Smooth: 30 * time.Second},
		FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100, HysteresisW: 50,
		StartTime: time.Minute, EvidencePerW: 20 * time.Millisecond, EvidenceMin: 10 * time.Second, EvidenceFull: time.Minute,
		ToleranceW: 300}
	var w site.Window
	for i := range 13 {
		w.Samples = append(w.Samples, site.Sample{At: t0.Add(time.Duration(i) * 5 * time.Second), W: 6000, Mean: 6000})
	}
	now := t0.Add(time.Minute)
	running := State{Change: t0.Add(-time.Minute)}
	for _, c := range []struct {
		name        string
		capW, gridW float64
		wantW       float64
		want        Limit
	}{
		{"no cap", 0, 300, 5800, Hysteresis},
		{"1200 W of headroom", 1500, 300, 3200, ImportCap},
		{"none left", 1500, 1600, 2000, ImportCap},
	} {
		in := Inputs{Draw: site.Reading{Value: 2000, Received: now}, DrawFresh: true, Window: w, CapW: c.capW,
			Grid: site.Reading{Value: c.gridW, Received: now}, GridFresh: true}
		if got, why, _ := Command(cfg, in, 2000, running); got != c.wantW || why != c.want {
			t.Errorf("%s: %v W naming %d, want %v W naming %d", c.name, got, why, c.wantW, c.want)
		}
	}
}

// capCfg is a controller with a 5 s response time and a 300 W tolerance, for
// the cap headroom tests below.
func capCfg() Config {
	return Config{Site: site.Config{Grid: site.Bounds{MaxAge: time.Minute}, MaxGap: 12 * time.Second, Smooth: 30 * time.Second},
		FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 5 * time.Second, ExportMarginW: 100, HysteresisW: 50,
		StartTime: time.Minute, EvidencePerW: 20 * time.Millisecond, EvidenceMin: 10 * time.Second, EvidenceFull: time.Minute,
		ToleranceW: 300}
}

// SOL-CORE-CUTS-CAPS-HOLDS.C2: a raise of guaranteed draw under a 3000 W cap
// counts the load as the site measurement saw it. A grid reading of 2500 W
// taken just after a raise from 1500 to 2000 W, before the load's draw rose,
// pairs at the 1500 W draw before it: the import with the load at its 2000 W
// command is already 3000 W, so the raise is held at the command, naming the
// cap, not taken to 2500 W (3500 W of import). The same holds while that
// reading still awaits the load's next measurement.
// REQ-RAISE-UNDER-CAP-001.C1, OBL-SAFETY-001.C9
func TestCapHeadroomCountsALaggingGridReadingAtTheDrawItSaw(t *testing.T) {
	cfg := capCfg()
	t0 := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	gridAt := t0.Add(8 * time.Second)
	raised := State{Change: t0, FromW: 1500}
	draw := site.Reading{Value: 2000, Received: t0.Add(9 * time.Second)}
	grid := site.Reading{Value: 2500, Received: gridAt}
	const houseW = 2500 - 1500 // import the grid reading shows less the load's draw then
	for _, c := range []struct {
		name string
		w    site.Window
	}{
		{"paired", site.Window{Samples: []site.Sample{{At: gridAt, W: 1500 - 2500, Mean: 1500 - 2500, MidChange: true}}}},
		{"awaiting", site.Window{Awaiting: []site.Awaiting{{Sample: site.Sample{At: gridAt, W: 1500 - 2500, Mean: 1500 - 2500}, GridW: 2500, BeforeW: 1500}}}},
	} {
		in := Inputs{Draw: draw, DrawFresh: true, Grid: grid, GridFresh: true, CapW: 3000, AllowanceW: 5000, Window: c.w}
		got, why, _ := Command(cfg, in, 2000, raised)
		if houseW+got > in.CapW || why != ImportCap {
			t.Errorf("%s: raised to %v W naming %d: import %v W over the %v W cap, want at most %v W naming %d",
				c.name, got, why, houseW+got, in.CapW, in.CapW-houseW, ImportCap)
		}
	}
}

// SOL-CORE-CUTS-CAPS-HOLDS.C2: a load drawing below or above its 2000 W
// command within the tolerance is counted as its measurements show it and at
// no more than its command, so a raise under a 3000 W cap leaves import at or
// under the cap whether the load then draws its new command (drawing below)
// or keeps its offset above it (drawing above).
// REQ-RAISE-UNDER-CAP-001.C1, OBL-SAFETY-001.C9
func TestCapHeadroomCountsADrawOffItsCommand(t *testing.T) {
	cfg := capCfg()
	t0 := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	now := t0.Add(time.Minute)
	running := State{Change: t0}
	for _, c := range []struct {
		name         string
		drawW, wantW float64
	}{
		{"drawing below", 1700, 2200},
		{"drawing above", 2100, 2500},
	} {
		const gridW, cmdW = 2500, 2000
		w := site.Window{Samples: []site.Sample{{At: now, W: c.drawW - gridW, Mean: c.drawW - gridW}}}
		in := Inputs{Draw: site.Reading{Value: c.drawW, Received: now}, DrawFresh: true, CapW: 3000, AllowanceW: 5000,
			Grid: site.Reading{Value: gridW, Received: now}, GridFresh: true, Window: w}
		got, why, _ := Command(cfg, in, cmdW, running)
		after := gridW - c.drawW + math.Max(got, got+c.drawW-cmdW)
		if got != c.wantW || after > in.CapW || why != ImportCap {
			t.Errorf("%s: raised to %v W naming %d, import after %v W; want %v W naming %d, import at most %v W",
				c.name, got, why, after, c.wantW, ImportCap, in.CapW)
		}
	}
}

// SOL-CORE-CUTS-CAPS-HOLDS.C3: a cap reduction of a load drawing 2000 W on a
// 3000 W command, with import 500 W over a 3000 W cap, is enough to bring that
// import under the cap with the load counted as its measurements show it:
// to 1500 W, not the 2500 W that taking the excess off the command would
// leave, which the load would not notice. With the load's draw stale, only
// the excess bounds it (the window then counts the load at nothing).
// REQ-RAISE-UNDER-CAP-001.C2, OBL-SAFETY-001.C9
func TestCapReductionCountsTheLoadAtItsMeasuredDraw(t *testing.T) {
	cfg := capCfg()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	const gridW, drawW, cmdW = 3500, 2000, 3000
	w := site.Window{Samples: []site.Sample{{At: now, W: drawW - gridW, Mean: drawW - gridW}}}
	for _, c := range []struct {
		name  string
		fresh bool
		wantW float64
	}{
		{"draw fresh", true, 1500},
		{"draw stale", false, 2500},
	} {
		in := Inputs{Draw: site.Reading{Value: drawW, Received: now}, DrawFresh: c.fresh, CapW: 3000,
			Grid: site.Reading{Value: gridW, Received: now}, GridFresh: true, Window: w}
		got, ok, _ := cfg.CapReduce(in, cmdW, State{}, now)
		if !ok || got != c.wantW {
			t.Errorf("%s: reduced to %v W (%v), want %v W", c.name, got, ok, c.wantW)
		}
		if c.fresh && gridW-drawW+math.Min(got, drawW) > in.CapW {
			t.Errorf("%s: import after the reduction %v W, over the %v W cap", c.name, gridW-drawW+math.Min(got, drawW), in.CapW)
		}
	}
}
