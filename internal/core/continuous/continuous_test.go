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
			w.Awaiting = append(w.Awaiting, site.Awaiting{Sample: x, Low: x})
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
		{"rise: 60 s paired, awaiting at most 6000 W, at least 3000 W", 2000, waiting(window(13), 6000, 3000), running, 5800, Hysteresis},
	} {
		in := Inputs{Draw: draw, Window: c.w}
		in.Draw.Value = c.cmdW
		if got, why, _ := Command(cfg, in, c.cmdW, c.s); got != c.wantW || why != c.wantLm {
			t.Errorf("%s: %v W naming %d, want %v W naming %d", c.name, got, why, c.wantW, c.wantLm)
		}
	}
}

// SOL-CORE-RAISE-AND-START.C1, .C3: while a site measurement awaits the
// load's next measurement it bounds a start with the load counted at the
// lowest it can plausibly be. The load, off, measured drawing 3000 W on its
// own just before a site measurement exporting 3000 W, may have stopped
// between the two as house load rose as much: the site measurement shows at
// most 6000 W once paired, and at least 3000 W. The start goes no higher than
// that least supports, for the floor test (its value and recent mean, with
// the demand's allowance) and for the level, and the decision names the wait
// whenever the bound holds the start below what the window would give once
// paired. A rise is bounded at the most, as above.
// REQ-NO-OVERSTATED-SURPLUS-001.C4, REQ-RAISE-BOUND-001.C1
func TestAwaitingBoundsAStartAtTheLowestPlausibleDraw(t *testing.T) {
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
		name         string
		leastW, mean float64
		allowanceW   float64
		wantW        float64
		wantLm       Limit
	}{
		{"at least 3000 W", 3000, 5750, 0, 2800, Awaiting},
		{"at least 1000 W, below the floor", 1000, 5250, 0, 0, Awaiting},
		{"at least 1000 W, with a 500 W allowance covering the floor", 1000, 5250, 500, 1400, Awaiting},
		{"at least 1600 W, mean short of the floor's hysteresis", 1600, 1520, 0, 0, Awaiting},
		{"at least 1600 W, mean short, with a 100 W allowance", 1600, 1520, 100, 1400, Awaiting},
		{"at least 6000 W, an off load measured at 0 W", 6000, 6000, 0, 5800, Hysteresis},
	} {
		ww := w
		ww.Awaiting = []site.Awaiting{{
			Sample: site.Sample{At: at, W: 6000, Mean: 6000},
			Low:    site.Sample{At: at, W: c.leastW, Mean: c.mean},
		}}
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

// SOL-CORE-RAISE-AND-START.C3: a site measurement is mid-change only between
// a commanded change and the end of the declared response time, the earliest
// a measurement of the load's draw can show its response: whether or not the
// load has responded since, a later site measurement is not mid-change. A
// load never commanded has no change to be in the middle of.
func TestMidChangeEndsAtTheResponseTime(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cfg := Config{ResponseTime: 10 * time.Second}
	changed := State{}.Changed(t0)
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

// waiting adds to w a site measurement awaiting the load's next measurement,
// showing at most mostW once paired and at least leastW.
func waiting(w site.Window, mostW, leastW float64) site.Window {
	at := w.Samples[len(w.Samples)-1].At.Add(5 * time.Second)
	w.Awaiting = append(w.Awaiting, site.Awaiting{
		Sample: site.Sample{At: at, W: mostW, Mean: mostW},
		Low:    site.Sample{At: at, W: leastW, Mean: leastW},
	})
	return w
}
