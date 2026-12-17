package continuous_test

import (
	"math"
	"reflect"
	"testing"
	"time"

	. "github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// REQ-RAISE-BOUND-001, DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: a start or rise rests only on the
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
	cfg := Config{Site: site.Config{Grid: site.Bounds{MaxAge: time.Minute}, MaxGap: 12 * time.Second, Smooth: 30 * time.Second},
		FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100, HysteresisW: 50,
		StartTime: time.Minute, EvidencePerW: 20 * time.Millisecond, EvidenceMin: 10 * time.Second, EvidenceFull: time.Minute,
		ToleranceW: 300}
	window := func(samples int, ceilW ...float64) site.Window {
		var w site.Window
		for i := range samples {
			w.Samples = append(w.Samples, site.Sample{At: coretest.T0.Add(time.Duration(i) * 5 * time.Second), W: 6000, Mean: 6000})
		}
		for i, c := range ceilW {
			at := coretest.T0.Add(time.Duration(samples+i) * 5 * time.Second)
			x := site.Sample{At: at, W: c, Mean: c}
			w.Awaiting = append(w.Awaiting, site.Awaiting{Sample: x})
		}
		return w
	}
	draw := site.Reading{Value: 0, Received: coretest.T0.Add(time.Minute)}
	running := State{Commands: []Commanded{{At: coretest.T0.Add(-time.Minute), W: 2000}}}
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

// REQ-RAISE-BOUND-001, DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: while a site measurement awaits the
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
	cfg := Config{Site: site.Config{Grid: site.Bounds{MaxAge: time.Minute}, MaxGap: 12 * time.Second, Smooth: 30 * time.Second},
		FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100, HysteresisW: 50,
		StartTime: time.Minute, EvidencePerW: 20 * time.Millisecond, EvidenceMin: 10 * time.Second, EvidenceFull: time.Minute,
		ToleranceW: 300}
	var w site.Window
	for i := range 13 { // 60 s of paired samples at 6000 W
		w.Samples = append(w.Samples, site.Sample{At: coretest.T0.Add(time.Duration(i) * 5 * time.Second), W: 6000, Mean: 6000})
	}
	at := coretest.T0.Add(65 * time.Second)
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

// REQ-UNDERDRAW-HEADROOM-001: a load capped for drawing less than offered is
// offered at most its measured draw plus the headroom, rounded down to its
// resolution. With a fractional draw (16.3 A at 230 V, headroom 2 A) that is
// 18 A, where the predecessor rounded the draw up first and offered 19 A:
// divergence underdraw-cap-within-headroom (DEC-PREDECESSOR-DIVERGENCES).
// REQ-UNDERDRAW-HEADROOM-001.C1
func TestUnderdrawCapStaysWithinTheHeadroom(t *testing.T) {
	cfg := Config{FloorW: 6 * 230, MaxW: 32 * 230, StepW: 230, HeadroomW: 2 * 230, ToleranceW: 345, ResponseTime: 10 * time.Second}
	s := State{Commands: []Commanded{{At: coretest.T0.Add(-time.Minute), W: 24 * 230}}, Capped: true}
	in := Inputs{Draw: site.Reading{Value: 16.3 * 230, Received: coretest.T0}}
	got, why, _ := Command(cfg, in, 24*230, s)
	if want := 18.0 * 230; math.Abs(got-want) > 1e-6 || why != Headroom {
		t.Fatalf("capped at %v W naming %d, want %v W (18 A) naming %d", got, why, want, Headroom)
	}
	if got > in.Draw.Value+cfg.HeadroomW {
		t.Fatalf("offer %v W exceeds draw plus headroom %v W", got, in.Draw.Value+cfg.HeadroomW)
	}
}

// REQ-START-SUSTAINED-001: a configured start time of zero never lets a
// load start on a measurement that does not cover its floor: the newest
// sample must cover it whatever the start time. Found by the engine's review
// of the build: with a start time of zero the stretch's length alone let a
// load start at its floor on a measurement showing 2000 W of import.
// REQ-START-SUSTAINED-001.C1, REQ-RAISE-BOUND-001.C1
func TestZeroStartTimeNeverStartsOnImport(t *testing.T) {
	cfg := Config{Site: site.Config{Grid: site.Bounds{MaxAge: time.Minute}, MaxGap: 12 * time.Second, Smooth: 30 * time.Second},
		FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100, HysteresisW: 50,
		StartTime: 0, EvidencePerW: 20 * time.Millisecond, EvidenceMin: 10 * time.Second, EvidenceFull: time.Minute,
		ToleranceW: 300}
	draw := site.Reading{Value: 0, Received: coretest.T0.Add(time.Second)}
	for _, c := range []struct {
		name  string
		w, m  float64
		wantW float64
	}{
		{"one sample showing 2000 W of import", -2000, -2000, 0},
		{"one sample just short of the floor", 1400, 1400, 0},
		{"one sample covering the floor: starts at the floor, a rise above it needs its evidence time", 3000, 3000, 1400},
	} {
		w := site.Window{Samples: []site.Sample{{At: coretest.T0, W: c.w, Mean: c.m}}}
		if got, why, _ := Command(cfg, Inputs{Draw: draw, Window: w}, 0, State{}); got != c.wantW {
			t.Errorf("%s: %v W naming %d, want %v W", c.name, got, why, c.wantW)
		}
	}
}

// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: a site measurement is mid-change only between
// a commanded change and the end of the declared response time, the earliest
// a measurement of the load's draw can show its response: whether or not the
// load has responded since, a later site measurement is not mid-change. A
// load never commanded has no change to be in the middle of.
func TestMidChangeEndsAtTheResponseTime(t *testing.T) {
	cfg := Config{ResponseTime: 10 * time.Second}
	changed := State{}.Changed(cfg, coretest.T0, 0, 1400)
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
		if got := c.s.MidChange(cfg, coretest.T0.Add(c.at)); got != c.want {
			t.Errorf("%s: mid-change %v, want %v", c.name, got, c.want)
		}
	}
}

// REQ-IMPORT-CUT-001: a load cut from 6000 W to 3000 W on 2900 W of
// import is not cut again for that import by a site measurement taken within
// its response time that still shows it, even when its own meter already
// reads the new 3000 W: there it counts at no less than its 6000 W before the
// cut. Import beyond that, 1000 W more, is cut at once; after the response
// time the same reading is the import it shows.
// REQ-IMPORT-CUT-001.C3
func TestCutNotRepeatedForTheSameImport(t *testing.T) {
	cfg := Config{Site: site.Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second,
		Smooth: 30 * time.Second}, FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100}
	s := State{}.Changed(cfg, coretest.T0, 6000, 3000)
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
		at := coretest.T0.Add(c.at)
		g, draw := site.Reading{Value: c.gridW, Received: at}, site.Reading{Value: 3000, Received: at}
		in := Inputs{Grid: g, GridFresh: true, Draw: draw, DrawFresh: true,
			Window: cutWindow(t, cfg, s, at.Add(-time.Second), at, site.Reading{Value: 3000, Received: at.Add(-time.Second)}, g, draw)}
		if w, cut, _ := cfg.Cut(in, 3000, s, at); cut != c.cut || w != c.wantW {
			t.Errorf("%s: %v W, cut %v; want %v W, cut %v", c.name, w, cut, c.wantW, c.cut)
		}
	}
}

// cutWindow is the site window as the core pairs it for a cut judged at t2,
// with the load's commands as the record s holds them: a tick at t1 sees an
// earlier site measurement and the load's draw d1, and a tick at t2 sees the
// site measurement g and the load's draw d2, which is d1 again when the
// load's meter has not reported since.
func cutWindow(t *testing.T, cfg Config, s State, t1, t2 time.Time, d1, g, d2 site.Reading) site.Window {
	t.Helper()
	return pairedWindow(t, cfg, s, g, tick{t1, site.Reading{Value: -500, Received: t1}, d1}, tick{t2, g, d2})
}

// tick is one tick the site layer sees: the latest site measurement and
// measurement of the load's draw at now.
type tick struct {
	now        time.Time
	grid, draw site.Reading
}

// pairedWindow is the site window the core builds over the ticks, with the
// load's commands as the record s holds them; it must hold an entry for the
// site measurement g.
func pairedWindow(t *testing.T, cfg Config, s State, g site.Reading, ticks ...tick) site.Window {
	t.Helper()
	drawB := coretest.Cfg.Load.Draw
	var run site.Run
	var w site.Window
	for _, k := range ticks {
		in := site.Inputs{Grid: k.grid}
		run = site.NextRun(cfg.Site, run, in, k.now)
		w = site.NextWindow(cfg.Site, w, run, in, k.draw, drawB, func(x time.Time) site.Commands { return s.Commanded(cfg, x) },
			cfg.Keep(), k.now)
	}
	if _, ok := w.At(g.Received); !ok {
		t.Fatalf("setup: the window holds no entry for the site measurement at %s", g.Received)
	}
	return w
}

// REQ-IMPORT-CUT-001: a cut counts the load at the most it can have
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
	cfg := Config{Site: site.Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second,
		Smooth: 30 * time.Second}, FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100}
	at := func(sec int) time.Time { return coretest.T0.Add(time.Duration(sec) * time.Second) }
	rd := func(w float64, sec int) site.Reading { return site.Reading{Value: w, Received: at(sec)} }
	cut := func(s State, cmdW float64, w site.Window, g, draw site.Reading) (float64, bool) {
		in := Inputs{Grid: g, GridFresh: true, Draw: draw, DrawFresh: true, Window: w}
		got, did, _ := cfg.Cut(in, cmdW, s, g.Received)
		return got, did
	}

	t.Run("(a) the probe: mid-change after a rise, then after the response time", func(t *testing.T) {
		s := State{}.Changed(cfg, at(0), 3000, 4000)
		w := cutWindow(t, cfg, s, at(5), at(6), rd(4000, 5), rd(200, 6), rd(4000, 5))
		if got, did := cut(s, 4000, w, rd(200, 6), rd(4000, 5)); !did || got != 3700 {
			t.Fatalf("mid-change: %v W, cut %v; want 3700 W", got, did)
		}
		s = s.Changed(cfg, at(6), 4000, 3700)
		w = cutWindow(t, cfg, s, at(16), at(17), rd(3700, 16), rd(900, 17), rd(3700, 17))
		if got, did := cut(s, 3700, w, rd(900, 17), rd(3700, 17)); !did || got != 2700 {
			t.Fatalf("after the response time: %v W, cut %v; want 2700 W", got, did)
		}
	})
	t.Run("(b) a rise with the load's meter still at the old draw", func(t *testing.T) {
		s := State{}.Changed(cfg, at(0), 3000, 4000)
		w := cutWindow(t, cfg, s, at(5), at(7), rd(3000, 5), rd(200, 6), rd(3000, 7))
		if got, did := cut(s, 4000, w, rd(200, 6), rd(3000, 7)); !did || got != 3700 {
			t.Fatalf("%v W, cut %v; want 3700 W, never below it", got, did)
		}
	})
	t.Run("(c) two reductions within one response time", func(t *testing.T) {
		s := State{}.Changed(cfg, at(0), 5000, 4000).Changed(cfg, at(6), 4000, 3500)
		w := cutWindow(t, cfg, s, at(7), at(8), rd(3500, 7), rd(600, 8), rd(3500, 8))
		if got, did := cut(s, 3500, w, rd(600, 8), rd(3500, 8)); did {
			t.Fatalf("%v W, cut %v; want no cut: counted at 5000 W the margin level is 4300 W", got, did)
		}
	})
	t.Run("(d) the load drops its own draw after the site measurement", func(t *testing.T) {
		s := State{}.Changed(cfg, at(-60), 2000, 3000)
		w := cutWindow(t, cfg, s, at(5), at(7), rd(3000, 5), rd(200, 6), rd(1000, 7))
		if got, did := cut(s, 3000, w, rd(200, 6), rd(1000, 7)); !did || got != 2700 {
			t.Fatalf("%v W, cut %v; want 2700 W, never below it", got, did)
		}
	})
}

// REQ-IMPORT-CUT-001: a command is forgotten once it stopped being in
// force more than the response time before a site measurement. Cut from
// 6000 W to 3800 W at t0 and to 3000 W 10 s later (a 10 s response time), the
// load measured at 3000 W either side of a site measurement at +15 s showing
// 2100 W of import: only 3800 W and 3000 W were in force over the response
// time before it, so the load is counted at 3800 W and cut to the 1600 W
// margin level at once, not held off for 6 s more by the 6000 W that ended
// 15 s before.
// REQ-IMPORT-CUT-001.C2, REQ-IMPORT-CUT-001.C3
func TestCutForgetsACommandOnceTheResponseTimeHasPassed(t *testing.T) {
	cfg := Config{Site: site.Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second,
		Smooth: 30 * time.Second}, FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100}
	at := func(sec int) time.Time { return coretest.T0.Add(time.Duration(sec) * time.Second) }
	rd := func(w float64, sec int) site.Reading { return site.Reading{Value: w, Received: at(sec)} }
	s := State{}.Changed(cfg, at(0), 6000, 3800).Changed(cfg, at(10), 3800, 3000)
	g := rd(2100, 15)
	w := cutWindow(t, cfg, s, at(14), at(15), rd(3000, 14), g, rd(3000, 15))
	in := Inputs{Grid: g, GridFresh: true, Draw: rd(3000, 15), DrawFresh: true, Window: w}
	if got, did, _ := cfg.Cut(in, 3000, s, g.Received); !did || got != 1600 {
		t.Fatalf("%v W, cut %v; want 1600 W: the load counted at the 3800 W in force over the response time", got, did)
	}
}

// REQ-IMPORT-CUT-001: the cut follows the count the window holds for
// the site measurement that prompted it, as it stands. A load commanded
// 3500 W is read 1 s before a site measurement showing 500 W of import, so
// at first sight it is counted at its command and cut to 2900 W. 2 s later
// its next reading pairs that site measurement, beside a newer one taken
// mid-change:
//   - (a) a load following its command reads 3500 W before and 2900 W, the
//     cut's command, after: still counted at 3500 W, it is cut no further;
//   - (b) a load steadily drawing 2500 W reads 2500 W either side: the count
//     narrows to 2500 W and the cut deepens to its 1900 W margin level on
//     that tick, as the same cut, 1600 W from 3500 W, the first of its run.
//
// In both, working the cut out again on the same paired site measurement,
// with the command it left, changes nothing.
// REQ-IMPORT-CUT-001.C3
func TestCutFollowsThePairedCountOfItsSiteMeasurement(t *testing.T) {
	cfg := Config{Site: site.Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second,
		Smooth: 30 * time.Second}, FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100,
		CycleCuts: 3, CycleInterval: 10 * time.Minute, CycleTolerance: 0.35, CycleWindow: 3 * time.Minute, CycleSwingShare: 0.5}
	at := func(sec int) time.Time { return coretest.T0.Add(time.Duration(sec) * time.Second) }
	rd := func(w float64, sec int) site.Reading { return site.Reading{Value: w, Received: at(sec)} }
	for _, c := range []struct {
		name          string
		beforeW, nowW float64 // the load's reading before the site measurement, and 2 s after it
		cut           bool
		wantW         float64
	}{
		{"(a) the load follows its cut command", 3500, 2900, false, 2900},
		{"(b) the load steadily draws 2500 W", 2500, 2500, true, 1900},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := State{}.Changed(cfg, at(-60), 0, 3500)
			g, g2 := rd(500, 6), rd(500, 8)
			w := cutWindow(t, cfg, s, at(5), at(6), rd(c.beforeW, 5), g, rd(c.beforeW, 5))
			in := Inputs{Grid: g, GridFresh: true, Draw: rd(c.beforeW, 5), DrawFresh: true, Window: w}
			got, did, s := cfg.Cut(in, 3500, s, at(6))
			if !did || got != 2900 {
				t.Fatalf("at first sight: %v W, cut %v; want 2900 W, the load counted at its 3500 W command", got, did)
			}
			s = s.Changed(cfg, at(6), 3500, 2900)
			w = pairedWindow(t, cfg, s, g, tick{at(5), rd(-500, 5), rd(c.beforeW, 5)}, tick{at(6), g, rd(c.beforeW, 5)},
				tick{at(8), g2, rd(c.nowW, 8)})
			in = Inputs{Grid: g2, GridFresh: true, Draw: rd(c.nowW, 8), DrawFresh: true, Window: w}
			got, did, s2 := cfg.Cut(in, 2900, s, at(8))
			if did != c.cut || got != c.wantW {
				t.Fatalf("on pairing: %v W, cut %v; want %v W, cut %v", got, did, c.wantW, c.cut)
			}
			if s2.Similar != 1 || s2.CutW != 3500-c.wantW || !s2.CutAt.Equal(at(6)) {
				t.Fatalf("on pairing: run of %d cuts, the last %v W at %s; want one cut of %v W at %s",
					s2.Similar, s2.CutW, s2.CutAt, 3500-c.wantW, at(6))
			}
			if did {
				s2 = s2.Changed(cfg, at(8), 2900, got)
			}
			for _, now := range []time.Time{at(8), at(9)} {
				again, didAgain, s3 := cfg.Cut(in, got, s2, now)
				if didAgain || again != got || !reflect.DeepEqual(s3, s2) {
					t.Fatalf("worked out again at %s: %v W, cut %v, state changed %v; want %v W held and nothing changed",
						now, again, didAgain, !reflect.DeepEqual(s3, s2), got)
				}
			}
		})
	}
}

// REQ-IMPORT-CUT-001: a measurement of the load taken after the cut
// a site measurement prompted, at the cut's command, shows only that cut, so
// it never narrows the count the cut was made on. Raised from 2000 W to
// 3500 W at t0, the load reads 2800 W at +8 s while it ramps; a site
// measurement at +11 s shows 500 W of import, the load counted at its
// 3500 W command at first sight, so it is cut to the 2900 W margin level.
// The load follows and reads 2900 W at +13 s: that reading pairs the site
// measurement, but a load draws at most its command, so it says nothing of
// what the load drew at +11 s, and the cut stays at 2900 W rather than
// deepening to 2300 W, 600 W below the margin level.
// REQ-IMPORT-CUT-001.C3, DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY
func TestCutIsNotDeepenedByTheLoadFollowingIt(t *testing.T) {
	cfg := Config{Site: site.Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second,
		Smooth: 30 * time.Second}, FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100,
		ToleranceW: 300}
	at := func(sec int) time.Time { return coretest.T0.Add(time.Duration(sec) * time.Second) }
	rd := func(w float64, sec int) site.Reading { return site.Reading{Value: w, Received: at(sec)} }
	s := State{}.Changed(cfg, at(0), 2000, 3500)
	g := rd(500, 11)
	w := cutWindow(t, cfg, s, at(8), at(11), rd(2800, 8), g, rd(2800, 8))
	in := Inputs{Grid: g, GridFresh: true, Draw: rd(2800, 8), DrawFresh: true, Window: w}
	got, did, s := cfg.Cut(in, 3500, s, at(11))
	if !did || got != 2900 {
		t.Fatalf("at first sight: %v W, cut %v; want 2900 W, the load counted at its 3500 W command", got, did)
	}
	s = s.Changed(cfg, at(11), 3500, 2900)
	w = pairedWindow(t, cfg, s, g, tick{at(8), rd(-500, 8), rd(2800, 8)}, tick{at(11), g, rd(2800, 8)},
		tick{at(13), g, rd(2900, 13)})
	if x, _ := w.At(g.Received); x.Draw.HighW != 3500 {
		t.Fatalf("paired by the reading after the cut: %+v, want the high end kept at the 3500 W command", x.Draw)
	}
	in = Inputs{Grid: g, GridFresh: true, Draw: rd(2900, 13), DrawFresh: true, Window: w}
	if got, did, _ := cfg.Cut(in, 2900, s, at(13)); did || got != 2900 {
		t.Fatalf("on the load's reading after the cut: %v W, cut %v; want 2900 W held, the margin level", got, did)
	}
}

// chainedChange is a load cut from 6000 W to 3800 W at t0 and to 3000 W 10 s
// later, within one response time, whose meter reads 2600 W before a site
// measurement at +15 s showing 1500 W of import and 2900 W after it; with
// that site measurement paired, the controller's inputs at +16 s. The range
// the window holds for it is 2600 W to 3800 W: its measurements, and the
// commands in force over the response time before it. No other count of the
// load gives what the rules below give: its newest measurement (2900 W), its
// command (3000 W), or any earlier command (6000 W).
func chainedChange(t *testing.T) (Config, State, Inputs) {
	t.Helper()
	cfg := Config{Site: site.Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second,
		Smooth: 30 * time.Second}, FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100}
	at := func(sec int) time.Time { return coretest.T0.Add(time.Duration(sec) * time.Second) }
	rd := func(w float64, sec int) site.Reading { return site.Reading{Value: w, Received: at(sec)} }
	s := State{}.Changed(cfg, at(0), 6000, 3800).Changed(cfg, at(10), 3800, 3000)
	g := rd(1500, 15)
	w := pairedWindow(t, cfg, s, g, tick{at(14), rd(-500, 14), rd(2600, 14)}, tick{at(15), g, rd(2600, 14)},
		tick{at(16), g, rd(2900, 16)})
	if x, _ := w.At(g.Received); x.Draw != (site.Range{LowW: 2600, HighW: 3800}) {
		t.Fatalf("setup: the range for the site measurement is %+v, want 2600 W to 3800 W", x.Draw)
	}
	return cfg, s, Inputs{Grid: g, GridFresh: true, Draw: rd(2900, 16), DrawFresh: true, Window: w}
}

// REQ-IMPORT-CUT-001: a cut counts the load at the high end of the
// range the window holds for the site measurement, and at nothing else:
// after a chained change within one response time, 1500 W of import counted
// at 3800 W cuts to the 2200 W margin level. Counted at its newest
// measurement or its command it would cut to the 1400 W floor, below the
// margin had the grid seen 3800 W; counted at the 6000 W it no longer drew it
// would not cut at all.
// REQ-IMPORT-CUT-001.C3
func TestCutReadsTheHighEndOfTheRange(t *testing.T) {
	cfg, s, in := chainedChange(t)
	if got, did, _ := cfg.Cut(in, 3000, s, in.Draw.Received); !did || got != 2200 {
		t.Fatalf("%v W, cut %v; want 2200 W, the load counted at the range's 3800 W high end", got, did)
	}
}

// REQ-CAP-REDUCTION-001: a cap reduction counts the load at the low end
// of the range the window holds for the site measurement, and at no more
// than its command: after the same chained change, 1500 W of import over a
// 1000 W cap, counted at 2600 W, is reduced to 2100 W, which brings that
// import under the cap. Counted at its newest measurement (2900 W) the level
// would be 2400 W, and at any command in force the 2500 W the excess alone
// gives: import above the cap either way.
// REQ-RAISE-UNDER-CAP-001.C2, OBL-SAFETY-001.C9
func TestCapReductionReadsTheLowEndOfTheRange(t *testing.T) {
	cfg, s, in := chainedChange(t)
	in.CapW = 1000
	got, ok, _ := cfg.ReduceFor(in, 3000, s.Cap, in.Draw.Received)
	if !ok || got != 2100 {
		t.Fatalf("reduced to %v W (%v), want 2100 W, the load counted at the range's 2600 W low end", got, ok)
	}
	if after := in.Grid.Value - 2600 + got; after > in.CapW {
		t.Fatalf("import after the reduction %v W with the load at its lowest, over the %v W cap", after, in.CapW)
	}
}

// REQ-RAISE-UNDER-CAP-001: a rise of surplus-drawn power that the
// evidence supports to 5800 W goes no higher than the headroom between the
// latest measured import and the cap allows, and names the import cap; with
// the headroom gone, it holds the command, still naming it.
// REQ-RAISE-UNDER-CAP-001.C1
func TestRiseLimitedByTheCapHeadroom(t *testing.T) {
	cfg := Config{Site: site.Config{Grid: site.Bounds{MaxAge: time.Minute}, MaxGap: 12 * time.Second, Smooth: 30 * time.Second},
		FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100, HysteresisW: 50,
		StartTime: time.Minute, EvidencePerW: 20 * time.Millisecond, EvidenceMin: 10 * time.Second, EvidenceFull: time.Minute,
		ToleranceW: 300}
	var w site.Window
	for i := range 13 {
		w.Samples = append(w.Samples, site.Sample{At: coretest.T0.Add(time.Duration(i) * 5 * time.Second), W: 6000, Mean: 6000})
	}
	now := coretest.T0.Add(time.Minute)
	running := State{Commands: []Commanded{{At: coretest.T0.Add(-time.Minute), W: 2000}}}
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

// REQ-RAISE-UNDER-CAP-001: a raise of guaranteed draw under a 3000 W cap
// counts the load as the site measurement saw it. A grid reading of 2500 W
// taken just after a raise from 1500 to 2000 W, before the load's draw rose,
// pairs at the 1500 W draw before it: the import with the load at its 2000 W
// command is already 3000 W, so the raise is held at the command, naming the
// cap, not taken to 2500 W (3500 W of import). The same holds while that
// reading still awaits the load's next measurement.
// REQ-RAISE-UNDER-CAP-001.C1, OBL-SAFETY-001.C9
func TestCapHeadroomCountsALaggingGridReadingAtTheDrawItSaw(t *testing.T) {
	cfg := capCfg()
	gridAt := coretest.T0.Add(8 * time.Second)
	raised := State{}.Changed(cfg, coretest.T0, 1500, 2000)
	draw := site.Reading{Value: 2000, Received: coretest.T0.Add(9 * time.Second)}
	grid := site.Reading{Value: 2500, Received: gridAt}
	const houseW = 2500 - 1500 // import the grid reading shows less the load's draw then
	for _, c := range []struct {
		name string
		w    site.Window
	}{
		{"paired", site.Window{Samples: []site.Sample{{At: gridAt, W: 1500 - 2500, Mean: 1500 - 2500, MidChange: true}}}},
		{"awaiting", site.Window{Awaiting: []site.Awaiting{{Sample: site.Sample{At: gridAt, GridW: 2500, W: 1500 - 2500, Mean: 1500 - 2500}, BeforeW: 1500}}}},
	} {
		in := Inputs{Draw: draw, DrawFresh: true, Grid: grid, GridFresh: true, CapW: 3000, AllowanceW: 5000, Window: c.w}
		got, why, _ := Command(cfg, in, 2000, raised)
		if houseW+got > in.CapW || why != ImportCap {
			t.Errorf("%s: raised to %v W naming %d: import %v W over the %v W cap, want at most %v W naming %d",
				c.name, got, why, houseW+got, in.CapW, in.CapW-houseW, ImportCap)
		}
	}
}

// REQ-RAISE-UNDER-CAP-001: a load drawing below or above its 2000 W
// command within the tolerance is counted as its measurements show it and at
// no more than its command, so a raise under a 3000 W cap leaves import at or
// under the cap whether the load then draws its new command (drawing below)
// or keeps its offset above it (drawing above).
// REQ-RAISE-UNDER-CAP-001.C1, OBL-SAFETY-001.C9
func TestCapHeadroomCountsADrawOffItsCommand(t *testing.T) {
	cfg := capCfg()
	now := coretest.T0.Add(time.Minute)
	running := State{Commands: []Commanded{{At: coretest.T0, W: 2000}}}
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

// REQ-CAP-REDUCTION-001: a cap reduction of a load drawing 2000 W on a
// 3000 W command, with import 500 W over a 3000 W cap, is enough to bring that
// import under the cap with the load counted as its measurements show it:
// to 1500 W, not the 2500 W that taking the excess off the command would
// leave, which the load would not notice. With the load's draw stale, only
// the excess bounds it (the window then counts the load at nothing).
// REQ-RAISE-UNDER-CAP-001.C2, OBL-SAFETY-001.C9
func TestCapReductionCountsTheLoadAtItsMeasuredDraw(t *testing.T) {
	cfg := capCfg()
	now := coretest.T0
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
		got, ok, _ := cfg.ReduceFor(in, cmdW, State{}.Cap, now)
		if !ok || got != c.wantW {
			t.Errorf("%s: reduced to %v W (%v), want %v W", c.name, got, ok, c.wantW)
		}
		if c.fresh && gridW-drawW+math.Min(got, drawW) > in.CapW {
			t.Errorf("%s: import after the reduction %v W, over the %v W cap", c.name, gridW-drawW+math.Min(got, drawW), in.CapW)
		}
	}
}

// REQ-FLOOR-HOLD-BOUND-001: the import a floor hold accrues counts the
// load at the high end of the range the window holds for the grid reading,
// never at a draw reading paired with it any other way. A load commanded at
// its 1400 W floor has paused, drawing 0 W, while the site balances at 0 W,
// so surplus does not sustain the floor and a spell runs from +0 s with no
// import: the +0 s site measurement, still awaiting the load's next reading,
// counts the load at its 1400 W command, the high end of its range, 1300 W
// with the export margin taken off. It resumes just after its reading at +19 s; the site measurement
// at +20 s shows 1000 W of import. Its latest reading, 0 W, is still fresh,
// but the range for that site measurement reaches its 1400 W command, so the
// spell counts the 1000 W the load can have caused: 1.39 Wh over the 5 s,
// past the 1 Wh bound, and the load is stopped in that decision.
// REQ-FLOOR-HOLD-BOUND-001.C1
func TestFloorHoldCountsTheImportAtTheHighEndOfTheRange(t *testing.T) {
	cfg := Config{Site: site.Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second,
		Smooth: 30 * time.Second}, FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100,
		FloorHoldImportWh: 1, FloorHoldTime: 10 * time.Minute}
	drawB := coretest.Cfg.Load.Draw
	at := func(sec int) time.Time { return coretest.T0.Add(time.Duration(sec) * time.Second) }
	rd := func(w float64, sec int) site.Reading { return site.Reading{Value: w, Received: at(sec)} }
	s := State{}.Changed(cfg, at(-300), 0, cfg.FloorW)
	var run site.Run
	var w site.Window
	hold := func(sec int, grid, draw site.Reading) (float64, bool) {
		now := at(sec)
		sin := site.Inputs{Grid: grid}
		run = site.NextRun(cfg.Site, run, sin, now)
		w = site.NextWindow(cfg.Site, w, run, sin, draw, drawB, func(x time.Time) site.Commands { return s.Commanded(cfg, x) },
			cfg.Keep(), now)
		in := Inputs{Grid: grid, GridFresh: true, Draw: draw, DrawFresh: true, Window: w}
		var got float64
		var on bool
		got, on, s = cfg.FloorHold(in, cfg.FloorW, s, now)
		return got, on
	}
	for sec := 0; sec <= 15; sec += 5 {
		if got, on := hold(sec, rd(0, sec), rd(0, sec-1)); got != cfg.FloorW || !on {
			t.Fatalf("at +%d s, paused at 0 W with the site at 0 W: %v W, hold %v; want the floor, held from +0 s", sec, got, on)
		}
	}
	if s.SpellSince != at(0) || s.SpellImportWh != 0 {
		t.Fatalf("setup: spell from %s with %v Wh, want from +0 s with none", s.SpellSince.Sub(coretest.T0), s.SpellImportWh)
	}
	got, on := hold(20, rd(1000, 20), rd(0, 19))
	if want := 1000 * 5.0 / 3600; math.Abs(s.SpellImportWh-want) > 1e-9 {
		t.Errorf("spell import %v Wh, want %v Wh: the 1000 W of import with the load counted at its 1400 W command", s.SpellImportWh, want)
	}
	if got != 0 || !on {
		t.Fatalf("at +20 s, 1000 W of import with the load resumed: %v W, hold %v; want stopped at the 1 Wh bound", got, on)
	}
}

// REQ-RAISE-UNDER-CAP-001: with the window built by the site layer's
// pairing from the command record, a load drawing 2100 W on its 2000 W
// command, with 2500 W of import under a 3000 W cap, is counted at no more
// than its command: a raise of guaranteed draw goes to 2500 W, which leaves
// import at the cap if the load keeps its 100 W offset, never 2600 W.
// REQ-RAISE-UNDER-CAP-001.C1, OBL-SAFETY-001.C9
func TestCapHeadroomCountsADrawAboveItsCommandAsPaired(t *testing.T) {
	cfg := capCfg()
	cfg.Site.Grid = coretest.Cfg.Site.Grid
	at := func(sec int) time.Time { return coretest.T0.Add(time.Duration(sec) * time.Second) }
	rd := func(w float64, sec int) site.Reading { return site.Reading{Value: w, Received: at(sec)} }
	running := State{}.Changed(cfg, at(-60), 0, 2000)
	g := rd(2500, 60)
	w := pairedWindow(t, cfg, running, g, tick{at(55), rd(2500, 55), rd(2100, 55)}, tick{at(60), g, rd(2100, 60)})
	in := Inputs{Draw: rd(2100, 60), DrawFresh: true, CapW: 3000, AllowanceW: 5000, Grid: g, GridFresh: true, Window: w}
	got, why, _ := Command(cfg, in, 2000, running)
	if after := g.Value + got - 2000; got != 2500 || why != ImportCap || after > in.CapW {
		t.Fatalf("raised to %v W naming %d, import after %v W; want 2500 W naming %d, import at most %v W",
			got, why, after, ImportCap, in.CapW)
	}
}

// REQ-IMPORT-CUT-001: the cut follows its site measurement's count
// of the load even where the load's next measurement arrives later than the
// gap a run of evidence survives, while that site measurement is still
// fresh. A load commanded 3500 W steadily draws 2500 W; a site measurement
// at +6 s shows 500 W of import before the load's next measurement, so it
// counts the load at its command and cuts to 2900 W. The load's next
// measurement, 2500 W, arrives at +20 s, 14 s on, past the 12 s gap bound but
// inside the 60 s freshness bound, with no newer site measurement: it
// narrows the count to 2500 W, and the cut deepens, as the same cut, to the
// 1900 W margin level.
// REQ-FLOOR-HOLD-BOUND-001: the floor hold reads the same entry.
// REQ-IMPORT-CUT-001.C3, DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY
func TestCutDeepensOnPairingPastTheGapBound(t *testing.T) {
	cfg := Config{Site: site.Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second,
		Smooth: 30 * time.Second}, FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100,
		ToleranceW: 300, CycleCuts: 3, CycleInterval: 10 * time.Minute, CycleTolerance: 0.35, CycleWindow: 3 * time.Minute,
		CycleSwingShare: 0.5}
	at := func(sec int) time.Time { return coretest.T0.Add(time.Duration(sec) * time.Second) }
	rd := func(w float64, sec int) site.Reading { return site.Reading{Value: w, Received: at(sec)} }
	drawB := coretest.Cfg.Load.Draw
	s := State{}.Changed(cfg, at(-60), 0, 3500)
	g := rd(500, 6)
	var run site.Run
	var w site.Window
	step := func(now time.Time, grid, draw site.Reading) {
		in := site.Inputs{Grid: grid}
		run = site.NextRun(cfg.Site, run, in, now)
		w = site.NextWindow(cfg.Site, w, run, in, draw, drawB, func(x time.Time) site.Commands { return s.Commanded(cfg, x) },
			cfg.Keep(), now)
	}
	step(at(5), rd(-500, 5), rd(2500, 5))
	step(at(6), g, rd(2500, 5))
	in := Inputs{Grid: g, GridFresh: true, Draw: rd(2500, 5), DrawFresh: true, Window: w}
	got, did, s := cfg.Cut(in, 3500, s, at(6))
	if !did || got != 2900 {
		t.Fatalf("at first sight: %v W, cut %v; want 2900 W, the load counted at its 3500 W command", got, did)
	}
	s = s.Changed(cfg, at(6), 3500, 2900)
	for sec := 10; sec < 20; sec += 5 {
		step(at(sec), g, rd(2500, 5))
	}
	step(at(20), g, rd(2500, 20))
	if run.Active() {
		t.Fatalf("setup: the run survives the 14 s gap")
	}
	x, ok := w.At(g.Received)
	if !ok || x.Draw.HighW != 2500 {
		t.Fatalf("past the gap bound: entry %+v (found %v), want the site measurement paired at 2500 W", x, ok)
	}
	in = Inputs{Grid: g, GridFresh: true, Draw: rd(2500, 20), DrawFresh: true, Window: w}
	got, did, s2 := cfg.Cut(in, 2900, s, at(20))
	if !did || got != 1900 {
		t.Fatalf("on pairing past the gap bound: %v W, cut %v; want the cut deepened to 1900 W", got, did)
	}
	if s2.Similar != 1 || s2.CutW != 3500-1900 || !s2.CutAt.Equal(at(6)) {
		t.Fatalf("on pairing: run of %d cuts, the last %v W at %s; want one cut of 1600 W at %s", s2.Similar, s2.CutW, s2.CutAt, at(6))
	}
}

// DEC-HOLD-THROUGH-CYCLING-HOUSE-LOAD: the hold through a cycling house load ends
// only on positive evidence that the swing has subsided: trusted samples
// covering the whole 3 min cycle window, the oldest at or before its start,
// unbroken by a gap a run does not survive or a mid-change sample, swinging
// by less than half the 1000 W step. With no samples, with samples covering
// only part of the window, or with a gap or a mid-change sample inside it,
// the hold is kept; covered with a 400 W swing it ends, and covered with a
// 600 W swing it is kept.
func TestCyclingHoldEndsOnlyOnEvidenceCoveringTheWindow(t *testing.T) {
	cfg := Config{Site: site.Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second,
		Smooth: 30 * time.Second}, FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100,
		CycleCuts: 3, CycleInterval: 10 * time.Minute, CycleTolerance: 0.35, CycleWindow: 3 * time.Minute, CycleSwingShare: 0.5}
	now := coretest.T0.Add(10 * time.Minute)
	held := State{Cycling: true, Similar: 3, CutAt: coretest.T0, CutW: 1000, PreStepW: 4000}
	// samples every 5 s from span before now to now, swinging between 2000 W
	// and 2000 W + swing.
	samples := func(span time.Duration, swingW float64, edit func(i int, x *site.Sample)) site.Window {
		var w site.Window
		for i, d := 0, span; d >= 0; i, d = i+1, d-5*time.Second {
			x := site.Sample{At: now.Add(-d), W: 2000 + float64(i%2)*swingW}
			x.Mean = x.W
			if edit != nil {
				edit(i, &x)
			}
			w.Samples = append(w.Samples, x)
		}
		return w
	}
	gap := func(i int, x *site.Sample) { // 20 s with no site measurement, 1 min in
		if i < 12 {
			x.At = x.At.Add(-15 * time.Second)
		}
	}
	for _, c := range []struct {
		name string
		w    site.Window
		ends bool
	}{
		{"no samples", site.Window{}, false},
		{"samples covering 1 min of the 3", samples(time.Minute, 0, nil), false},
		{"samples from 5 s after the window's start", samples(3*time.Minute-5*time.Second, 0, nil), false},
		{"a gap the run does not survive inside the window", samples(3*time.Minute+5*time.Second, 0, gap), false},
		{"a mid-change sample inside the window", samples(3*time.Minute+5*time.Second, 0,
			func(i int, x *site.Sample) { x.MidChange = i == 20 }), false},
		{"covered, swinging by 600 W", samples(3*time.Minute+5*time.Second, 600, nil), false},
		{"covered, swinging by 400 W", samples(3*time.Minute+5*time.Second, 400, nil), true},
		{"covered from the window's start exactly", samples(3*time.Minute, 400, nil), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := held.Settle(cfg, c.w, now)
			if got.Cycling == c.ends {
				t.Fatalf("cycling %v after settling, want cycling %v", got.Cycling, !c.ends)
			}
		})
	}
}

// REQ-IMPORT-CUT-001.C2: for a site measurement taken once the
// response time of the last change in force at it has passed, the command
// record caps a load measurement taken before then at the command in force
// raised by the load's usual excess over its command: a load cut from 4485 W
// to 3335 W, measured at 4600 W outside any change before the cut (an
// excess of 115 W), is capped at 3450 W for a site measurement 10.8 s after
// the cut; for one inside the cut's response time only the start's response
// time has passed, so only a measurement taken before -50 s would be capped.
// The changes are those given before the site measurement, so a further cut made on it leaves
// the cap as it was when the measurement is read again; a site measurement
// taken at the cut is capped by the start before it, in force there.
// REQ-IMPORT-CUT-001.C3: the excess is never less than nothing,
// so a load drawing under its command by no more than the tolerance is capped
// at the command itself; a measurement under its command by more than the
// tolerance does not show the load following it, so it teaches nothing and
// the excess learned before stands; and where the excess is not known (never measured outside any change since the
// load was started, or forgotten when it stopped or its link was lost) the
// cap does not apply.
// REQ-IMPORT-CUT-001.C2, REQ-IMPORT-CUT-001.C3
func TestCommandedCapsAPreChangeMeasurementOnceTheExcessIsKnown(t *testing.T) {
	cfg := Config{ResponseTime: 10 * time.Second, ToleranceW: 300}
	sec := func(s float64) time.Time { return coretest.T0.Add(time.Duration(s * float64(time.Second))) }
	reading := func(w float64, at time.Time) site.Reading { return site.Reading{Value: w, Received: at} }
	// Started at -60 s, measured outside any change at -5 s, cut at 0 s.
	running := State{}.Changed(cfg, sec(-60), 0, 4485)
	running = running.Observe(cfg, 4485, reading(4600, sec(-5)), true, true, sec(-5))
	cut := running.Changed(cfg, sec(0), 4485, 3335)
	cut = cut.Observe(cfg, 3335, reading(4600, sec(5)), true, true, sec(5)) // inside the response time: no excess
	check := func(name string, s State, at time.Time, settled time.Time, capW float64) {
		t.Helper()
		c := s.Commanded(cfg, at)
		if !c.Settled.Equal(settled) || c.CapW != capW {
			t.Errorf("%s: settled %v, cap %v W; want %v, %v W", name, c.Settled, c.CapW, settled, capW)
		}
	}
	check("10.8 s after the cut", cut, sec(10.8), sec(10), 3450)
	// Inside the cut's response time only the start's has passed: a reading
	// taken during the cut, after -50 s, counts as it is.
	check("inside the cut's response time", cut, sec(10), sec(-50), 4600)
	check("at the cut, not yet in force there", cut, sec(0), sec(-50), 4600)
	// A second cut made on the site measurement at 10.8 s, as it was read.
	for _, made := range []float64{10.8, 11} {
		again := cut.Changed(cfg, sec(made), 3335, 2185)
		check("read again after a cut made on it", again, sec(10.8), sec(10), 3450)
	}
	// REQ-IMPORT-CUT-001.C2: a second cut at 5 s, inside the
	// first's response time, leaves the first's as the anchor for a site
	// measurement taken once it has passed: the cap is the highest command in
	// force over the response time before it, 3335 W, raised by the excess.
	// Once both have passed, only the second, 2185 W, was in force over it.
	twice := cut.Changed(cfg, sec(5), 3335, 2185)
	check("inside a second cut's response time, past the first's", twice, sec(10.8), sec(10), 3450)
	check("past both cuts' response times, only the second in force over it", twice, sec(15.8), sec(15), 2300)
	check("read again after a third cut made on it", twice.Changed(cfg, sec(11), 2185, 1380), sec(10.8), sec(10), 3450)
	under := running.Observe(cfg, 4485, reading(4300, sec(-4)), true, true, sec(-4)).Changed(cfg, sec(0), 4485, 3335)
	check("a load drawing under its command within the tolerance", under, sec(10.8), sec(10), 3335)
	// REQ-IMPORT-CUT-001.C3: drawing 4000 W, 485 W under its
	// command, is not following it: the 115 W excess learned before stands.
	beyond := running.Observe(cfg, 4485, reading(4000, sec(-4)), true, true, sec(-4)).Changed(cfg, sec(0), 4485, 3335)
	check("a load drawing under its command by more than the tolerance", beyond, sec(10.8), sec(10), 3450)
	started := State{}.Changed(cfg, sec(0), 0, 3335).Observe(cfg, 3335, reading(3335, sec(5)), true, true, sec(5))
	check("measured only inside the start's response time", started, sec(10.8), time.Time{}, 0)
	stopped := cut.Observe(cfg, 0, reading(0, sec(20)), true, false, sec(20)).Changed(cfg, sec(20), 0, 3335)
	check("started again after a stop", stopped, sec(30.8), time.Time{}, 0)
	check("its link lost", cut.LinkLost(), sec(10.8), time.Time{}, 0)
	measured := cut.LinkLost().Observe(cfg, 3335, reading(3335, sec(12)), true, true, sec(12))
	check("measured again outside any change", measured, sec(12.5), sec(10), 3335)
}

// REQ-FLOOR-HOLD-BOUND-001.C1: the floor hold's tally of a spell's
// unintended import counts the load at the same capped high end as the cut.
// A load running at 2000 W, measured at its command outside any change, is
// in a spell with 1000 W of house load over the solar; it is cut to its
// 1400 W floor at 0 s and follows at once, so the site imports 2400 W. Its
// meter reads its old 2000 W at +4 s, inside the cut's 10 s response time,
// then is silent. For the site measurements from +15 s, past that response
// time, the +4 s reading counts at no more than the 1400 W floor plus its
// usual excess (none), so each 5 s adds 1.94 Wh, not 2.78 Wh: the import the
// load can no longer have been drawing is not counted, and the hold still
// stops the load at the tick its 16 Wh bound is reached, +25 s. Where the cap
// does not apply, the load started 2 s before the spell and never measured
// outside a change, the tally is unchanged, counting 2000 W throughout, and
// stops it at +20 s.
// REQ-FLOOR-HOLD-BOUND-001.C1
func TestFloorHoldTallyCountsTheCappedDraw(t *testing.T) {
	cfg := Config{Site: site.Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second,
		Smooth: 30 * time.Second}, FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100,
		ToleranceW: 300, FloorHoldImportWh: 16, FloorHoldTime: 10 * time.Minute}
	drawB := coretest.Cfg.Load.Draw
	at := func(sec int) time.Time { return coretest.T0.Add(time.Duration(sec) * time.Second) }
	rd := func(w float64, sec int) site.Reading { return site.Reading{Value: w, Received: at(sec)} }
	perTick := func(w float64) float64 { return w * 5 / 3600 }
	for _, c := range []struct {
		name    string
		startAt int
		highW   float64 // the load's count from +15 s
		stopAt  int
	}{
		{"excess known", -300, 1400, 25},
		{"excess not known", -12, 2000, 20},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := State{}.Changed(cfg, at(c.startAt), 0, 2000)
			var run site.Run
			var w site.Window
			draw := rd(2000, -10)
			stopped, done := 0, false
			for sec := -10; sec <= 30 && !done; sec += 5 {
				now, cmdW := at(sec), 2000.0
				if sec >= 0 {
					cmdW = cfg.FloorW
				}
				gridW := cmdW + 1000
				switch {
				case sec == 0:
					s = s.Changed(cfg, now, 2000, cfg.FloorW)
				case sec < 0:
					draw = rd(2000, sec)
				case sec == 5:
					draw = rd(2000, 4) // still its old draw, inside the cut's response time
				}
				grid := rd(gridW, sec)
				s = s.Observe(cfg, cmdW, draw, drawB.Fresh(draw, now), cmdW > 0, now)
				sin := site.Inputs{Grid: grid}
				run = site.NextRun(cfg.Site, run, sin, now)
				w = site.NextWindow(cfg.Site, w, run, sin, draw, drawB, func(x time.Time) site.Commands { return s.Commanded(cfg, x) },
					cfg.Keep(), now)
				before := s.SpellImportWh
				var got float64
				got, _, s = cfg.FloorHold(Inputs{Grid: grid, GridFresh: true, Draw: draw, DrawFresh: drawB.Fresh(draw, now), Window: w}, cmdW, s, now)
				if sec >= 15 {
					if x, _ := w.At(now); x.Draw.HighW != c.highW {
						t.Errorf("at +%d s: the load counted at %v W, want %v W", sec, x.Draw.HighW, c.highW)
					}
					if added := s.SpellImportWh - before; math.Abs(added-perTick(c.highW)) > 1e-9 {
						t.Errorf("at +%d s: %v Wh added, want %v Wh", sec, added, perTick(c.highW))
					}
				}
				if got == 0 {
					stopped, done = sec, true
				}
			}
			if s.SpellSince != at(-10) {
				t.Fatalf("setup: spell from %s, want from -10 s", s.SpellSince.Sub(coretest.T0))
			}
			if !done || stopped != c.stopAt {
				t.Fatalf("stopped at +%d s with %v Wh, want +%d s, the tick the 16 Wh bound is reached", stopped, s.SpellImportWh, c.stopAt)
			}
		})
	}
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: every level is a whole number of steps,
// by the one rounding: down, or up, a level already a whole number of steps
// staying where it is despite floating-point error, and a step that is not
// positive rounding at one watt. The controller's rounding down at the coarser
// observed resolution and up at the configured step are that rounding.
func TestStepRoundingIsOneRule(t *testing.T) {
	for _, c := range []struct {
		w, st    float64
		up       bool
		want     float64
		describe string
	}{
		{1450, 100, false, 1400, "down"},
		{1450, 100, true, 1500, "up"},
		{0.1 * 3, 0.1, false, 0.1 * 3, "a whole number of steps, down"},
		{0.1 * 3, 0.1, true, 0.1 * 3, "a whole number of steps, up"},
		{1400.4, 0, false, 1400, "no step, down at one watt"},
		{1400.4, -5, true, 1401, "a negative step, up at one watt"},
	} {
		if got := RoundStep(c.w, c.st, c.up); math.Abs(got-c.want) > 1e-12 {
			t.Errorf("%s: %v W at %v W steps gives %v, want %v", c.describe, c.w, c.st, got, c.want)
		}
	}
	cfg := Config{FloorW: 1380, MaxW: 7360, StepW: 230, AppliedStepW: 460}
	if got, want := cfg.Applied(3000), RoundStep(3000, 460, false); got != want {
		t.Errorf("applied at the observed resolution: %v, want %v", got, want)
	}
	if got, want := cfg.GuaranteedLevel(2000), RoundStep(RoundStep(2000, 230, true), 460, false); got != want {
		t.Errorf("a guaranteed draw, up at the configured step then down at the observed one: %v, want %v", got, want)
	}
}

// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY, REQ-NO-OVERSTATED-SURPLUS-001.C2: a site
// measurement received at the instant of the load's last change predates it, so
// the load's change is "since" it; one received a nanosecond later does not.
// A load never commanded has no change.
func TestChangedSinceHoldsAtTheChangeInstantOnly(t *testing.T) {
	cfg := Config{ResponseTime: 10 * time.Second}
	changed := State{}.Changed(cfg, coretest.T0, 0, 1400)
	for _, c := range []struct {
		name string
		s    State
		at   time.Duration
		want bool
	}{
		{"never commanded", State{}, 0, false},
		{"before the change", changed, -time.Nanosecond, true},
		{"at the change", changed, 0, true},
		{"1ns after the change", changed, time.Nanosecond, false},
	} {
		if got := c.s.ChangedSince(coretest.T0.Add(c.at)); got != c.want {
			t.Errorf("%s: changed since %v, want %v", c.name, got, c.want)
		}
	}
}
