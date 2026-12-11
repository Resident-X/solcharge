package continuous

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/site"
)

// SOL-CORE-RAISE-AND-START.C3: a start or rise rests on the newest sample
// only when that sample is net of a load measurement no older than its site
// measurement, even when the load's current reading is no older than the site
// measurement in use: the controller does not lean on the window having
// re-taken the sample. Sixty seconds of 6000 W whose newest sample is net of
// a reading older than its site measurement start nothing and raise nothing,
// naming the unconfirmed reading; the same window with that sample net of a
// current reading starts the load.
// REQ-CHANGE-CONFIRMATION-001.C2
func TestNewestSampleNetOfOlderLoadReadingNeverRaises(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cfg := Config{Site: site.Config{Grid: site.Bounds{MaxAge: time.Minute}, MaxGap: 12 * time.Second, Smooth: 30 * time.Second},
		FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100, HysteresisW: 50,
		StartTime: time.Minute, EvidencePerW: 20 * time.Millisecond, EvidenceMin: 10 * time.Second, EvidenceFull: time.Minute,
		ToleranceW: 300}
	var w site.Window
	for i := range 13 {
		at := t0.Add(time.Duration(i) * 5 * time.Second)
		w.Samples = append(w.Samples, site.Sample{At: at, W: 6000, Mean: 6000, DrawAt: at})
	}
	last := &w.Samples[len(w.Samples)-1]
	in := Inputs{Grid: site.Reading{Value: -3000, Received: last.At}, Window: w}
	for _, c := range []struct {
		name  string
		cmdW  float64
		drawW float64
		s     State
	}{
		{"start", 0, 0, State{}},
		{"rise", 2000, 2000, State{Change: t0.Add(-time.Minute), Responded: t0.Add(-40 * time.Second)}},
	} {
		in.Draw = site.Reading{Value: c.drawW, Received: last.At.Add(time.Second)}
		last.DrawAt = last.At.Add(-time.Second)
		if got, why, _ := Command(cfg, in, c.cmdW, c.s); got != c.cmdW || why != Unconfirmed {
			t.Errorf("%s on a newest sample net of an older load reading: %v W naming %d, want %v W naming the unconfirmed reading",
				c.name, got, why, c.cmdW)
		}
		last.DrawAt = last.At
		if got, _, _ := Command(cfg, in, c.cmdW, c.s); got <= c.cmdW {
			t.Errorf("%s on the same window net of a current reading: %v W, want a rise", c.name, got)
		}
	}
}
