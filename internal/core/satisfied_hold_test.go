package core_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/coretest"
)

// REQ-FLOOR-HOLD-BOUND-001.C2,
// DEC-SATISFIED-LOAD-HOLDS-MINIMUM-OFFER-AND-PASSES-SPARE-DOWN: an offer a
// satisfied load is not drawing is no spell. At the tolerance the offer is kept
// past the time bound; once the load draws above it, the time bound runs from
// that moment.
func TestASatisfiedLoadsOfferIsBoundedOnlyOnceItDraws(t *testing.T) {
	cfg := coretest.Cfg
	cfg.Control.FloorHoldImportWh = 0 // the time bound alone
	hold, floor := cfg.Control.FloorHoldTime, cfg.Load.FloorW
	l := coretest.NewLoop(t, cfg)
	l.SurplusW = 2200
	l.Run(3 * time.Minute)
	l.In.Satisfied, l.IgnoreW, l.SurplusW = true, cfg.Control.ToleranceW, 0
	l.Run(2 * hold)
	if got := l.D.Command.W(); got != floor {
		t.Fatalf("drawing at the tolerance: %+v, want the offer kept at the floor %v W past %s", l.D, floor, hold)
	}
	l.IgnoreW = cfg.Control.ToleranceW + 1
	if after := l.StopsAt(l.Now, 2*hold, ""); after < hold || after > hold+10*time.Second {
		t.Errorf("drawing above the tolerance: stopped %s after it drew, want after %s", after, hold)
	}
}
