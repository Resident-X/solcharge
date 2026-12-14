package oracle

import (
	"testing"
	"time"
)

// REQ-UNOBSERVED-ENERGY-001.C2: the replay's accounted totals do not depend on
// the predecessor parameters that shape its commands.
func TestReplayTotalsIgnoreCommandParameters(t *testing.T) {
	run := func(mutate func(*Params)) (e, s, i float64) {
		r := NewReplay(time.UTC)
		mutate(&r.p)
		at := time.Date(2027, 6, 1, 10, 0, 0, 0, time.UTC)
		for k := 0; k < 120; k++ {
			grid := -1500.0 // surplus, then import
			if k >= 60 {
				grid = 800
			}
			r.Feed(ReplayReading{At: at, Observed: true, DrawW: 3000, DrawAt: at, GridW: grid, GridAt: at,
				GridFresh: time.Minute, DrawFresh: 30 * time.Second})
			at = at.Add(10 * time.Second)
		}
		return r.Totals()
	}
	e0, s0, i0 := run(func(*Params) {})
	e1, s1, i1 := run(func(p *Params) {
		p.StepA, p.RampUpA, p.StartDelay, p.StopDelay, p.StopImportWh = 2, 6, time.Second, time.Second, 1
		p.MinOn, p.MinOff, p.ExportMarginW, p.SmoothWindow = 0, 0, 900, time.Second
	})
	if e0 != e1 || s0 != s1 || i0 != i1 || e0 <= 0 {
		t.Errorf("totals changed with command parameters: %v %v %v, then %v %v %v", e0, s0, i0, e1, s1, i1)
	}
}
