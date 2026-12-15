package core_test

import (
	"testing"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
)

// DEF-HARD-LIMIT, DEC-LEARNED-ON-DRAW-JUDGES-START-BOTH-WAYS: an on/off load's
// maximum is the configured hard limit, and a learned draw above it is never
// applied (a positive above it, a near-miss under it and the boundary at it),
// while one within it raises the on draw but not the maximum.
func TestLearnedOnDrawNeverRaisesTheOnOffHardLimit(t *testing.T) {
	cfg := coretest.Cfg
	cfg.Kind, cfg.Load.OnW, cfg.Load.FloorW = core.KindOnOff, 2000, 2000
	cfg.OnOff.DeclaredW, cfg.OnOff.OnW, cfg.OnOff.HardLimitW = 2000, 2000, 2500
	for _, c := range []struct {
		name     string
		learned  float64
		wantOnW  float64
		wantLrnW float64
	}{
		{"above the limit", 2501, 2000, 0},
		{"just under the limit", 2499, 2499, 2499},
		{"at the limit", 2500, 2500, 2500},
	} {
		got := cfg.WithLearned(c.learned)
		if got.MaxW() != 2500 {
			t.Errorf("%s: maximum %v W, want the configured 2500 W", c.name, got.MaxW())
		}
		if got.Load.OnW != c.wantOnW || got.Load.FloorW != c.wantOnW || got.OnOff.LearnedW != c.wantLrnW {
			t.Errorf("%s: on draw %v, floor %v, learned %v; want %v, %v, %v", c.name,
				got.Load.OnW, got.Load.FloorW, got.OnOff.LearnedW, c.wantOnW, c.wantOnW, c.wantLrnW)
		}
	}
}
