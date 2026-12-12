package continuous

import (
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
			w.Awaiting = append(w.Awaiting, site.Awaiting{Sample: site.Sample{At: at, W: c, Mean: c}})
		}
		return w
	}
	draw := site.Reading{Value: 0, Received: t0.Add(time.Minute)}
	running := State{Change: t0.Add(-time.Minute), Responded: t0.Add(-40 * time.Second)}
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
	} {
		in := Inputs{Draw: draw, Window: c.w}
		in.Draw.Value = c.cmdW
		if got, why, _ := Command(cfg, in, c.cmdW, c.s); got != c.wantW || why != c.wantLm {
			t.Errorf("%s: %v W naming %d, want %v W naming %d", c.name, got, why, c.wantW, c.wantLm)
		}
	}
}
