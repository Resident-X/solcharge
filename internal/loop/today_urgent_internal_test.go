package loop

import (
	"testing"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/demand"
)

// REQ-LATE-DEADLINE-001.C1, DEF-GUARANTEED-DRAW: the look ahead gives an
// urgent demand the load's most as its guaranteed draw under any import limit,
// which bounds the import and not the draw.
func TestTheLookAheadGivesAnUrgentDemandTheLoadsMostUnderAnImportLimit(t *testing.T) {
	var cfg core.Config
	cfg.Load.FloorW, cfg.Control.MaxW = 1400, 4600
	for _, limitW := range []float64{1000, 1399, 1400, 0} {
		cfg.ImportLimitW = limitW
		if got := governedBy(core.Inputs{}, demand.Outcome{Urgent: true}, cfg).AllowanceW; got != cfg.CeilingW() {
			t.Errorf("limit %v W: the urgent guaranteed draw is %v W, want %v W", limitW, got, cfg.CeilingW())
		}
		if got := governedBy(core.Inputs{}, demand.Outcome{}, cfg).AllowanceW; got != 0 {
			t.Errorf("limit %v W: a demand not urgent has %v W guaranteed, want none", limitW, got)
		}
	}
}
