package continuous_test

import (
	"testing"
	"time"

	. "github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// OBL-OBJECTIVE-001.C5, REQ-SURPLUS-PASSES-ON-001.C2: the surplus a load that is
// off is reserved is exactly what its start test asks, whatever the floor sits
// on or the resolution the load applies. Positive and boundary: samples showing
// StartNeedW start it; near-miss: one watt less starts nothing.
func TestStartNeedIsTheSurplusTheStartTestAsks(t *testing.T) {
	for _, c := range []struct {
		name                           string
		floorW, stepW, appliedW, hystW float64
		marginW, allowanceW            float64
	}{
		{"floor on the lattice", 1400, 100, 0, 50, 100, 0},
		{"floor off the lattice", 1400, 115, 0, 92, 100, 0},
		{"coarser applied resolution", 1400, 115, 230, 92, 100, 0},
		{"with an allowance", 1400, 115, 0, 92, 100, 300},
		{"no margin, no hysteresis", 1380, 100, 0, 0, 0, 0},
		{"fractional floor", 1333.3, 7, 0, 11, 40, 5},
	} {
		cfg := Config{Site: site.Config{Grid: site.Bounds{MaxAge: time.Minute}, MaxGap: 12 * time.Second, Smooth: 30 * time.Second},
			FloorW: c.floorW, MaxW: 7400, StepW: c.stepW, AppliedStepW: c.appliedW, ResponseTime: 10 * time.Second,
			ExportMarginW: c.marginW, HysteresisW: c.hystW, StartTime: time.Minute}
		need := cfg.StartNeedW(c.allowanceW)
		startsOn := func(surplusW float64) bool {
			var w site.Window
			for i := range 13 {
				w.Samples = append(w.Samples, site.Sample{At: coretest.T0.Add(time.Duration(i) * 5 * time.Second), W: surplusW, Mean: surplusW})
			}
			in := Inputs{Window: w, AllowanceW: c.allowanceW}
			got, _, _ := Command(cfg, in, 0, State{})
			return got > 0
		}
		if !startsOn(need) {
			t.Errorf("%s: surplus %v W, the start need, does not start the load", c.name, need)
		}
		if startsOn(need - 1) {
			t.Errorf("%s: surplus %v W, one watt under the start need %v W, starts the load", c.name, need-1, need)
		}
	}
}
