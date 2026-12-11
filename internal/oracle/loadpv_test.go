package oracle

import (
	"testing"
	"time"
)

// The cycling-load rule with load_aware_pv (§5.2): repeated drops of the
// same size are a cycling load only when PV stayed put (the house load
// changed); the same drops caused by PV (clouds) are not.
func TestLoadAwarePVTellsLoadFromCloud(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cloud   bool
		usePV   bool
		cycling bool
	}{
		{"load", false, true, true},
		{"cloud", true, true, false},
		{"cloud without PV rule", true, false, true}, // the default: any similar repeat
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := tierSite(t)
			s.p.EvidenceSPerA = 2
			s.p.LoadAware, s.p.LoadAwareCycleOnly, s.p.LoadAwarePV = true, true, tc.usePV
			s.pvW = 400 + 5000
			s.run(10 * time.Minute)
			everCycling := false
			for i := 0; i < 4; i++ {
				if tc.cloud {
					s.pvW -= 2000
				} else {
					s.houseW += 2000
				}
				for j := 0; j < 8; j++ {
					s.run(5 * time.Second)
					everCycling = everCycling || s.st.Cycling
				}
				if tc.cloud {
					s.pvW += 2000
				} else {
					s.houseW -= 2000
				}
				for j := 0; j < 12; j++ {
					s.run(5 * time.Second)
					everCycling = everCycling || s.st.Cycling
				}
			}
			t.Logf("steps load/cloud/unknown %v, cycling %v", s.st.Steps, everCycling)
			if everCycling != tc.cycling {
				t.Errorf("cycling %v, want %v (steps %v)", everCycling, tc.cycling, s.st.Steps)
			}
			if tc.usePV && tc.cloud && s.st.Steps[1] < 3 {
				t.Errorf("clouds classified %v", s.st.Steps)
			}
		})
	}
}
