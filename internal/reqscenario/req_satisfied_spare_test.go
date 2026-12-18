package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// spareSettle is long enough for the give-way, the starts and the changes of
// two loads to settle.
func spareSettle(r *rs.Rig) time.Duration {
	p, q := r.Params(), r.Second().Params()
	return giveWayTime(p, q) + p.StartTime + q.StartTime + 20*time.Minute
}

// satisfiedFirst is two loads on surplus that serves one, the first ranked
// above the second, the first running on all of it and the second off.
func satisfiedFirst(t *testing.T) *rs.Rig {
	t.Helper()
	r := rs.New(t, twoDemandSetup(false))
	p := r.Params()
	r.SetSurplus(p.MaxW)
	r.Run(spareSettle(r))
	if r.LevelW() < p.FloorW+2*p.StepW || r.Second().LevelW() != 0 {
		t.Fatalf("before the first is satisfied it is at %v W and the second at %v W, want the first on the surplus alone", r.LevelW(), r.Second().LevelW())
	}
	return r
}

// REQ-SELF-STOPPED-LOAD-001.C1, DEC-SATISFIED-LOAD-HOLDS-MINIMUM-OFFER-AND-PASSES-SPARE-DOWN:
// a satisfied load keeps its floor as its offer, never more, and the spare it
// is not taking passes to the next load in order. Positive: the second load
// receives the spare while the first is satisfied. Near-miss: the first is
// held at its floor, never commanded above it, and not withdrawn. Boundary:
// at the decision the first stops being satisfied it is offered spare again in
// its own order and the second gives way.
func TestASatisfiedLoadKeepsItsFloorAndPassesItsSpareDown(t *testing.T) {
	r := satisfiedFirst(t)
	p, q := r.Params(), r.Second().Params()
	before := r.LevelW()
	r.Satisfy(true)
	at := r.Elapsed()
	r.Run(2 * decisionEvery * 4) // the next site measurements, long before any underdraw time
	t.Run("positive: held at its floor from the first decisions it is satisfied", func(t *testing.T) {
		if got := r.LevelW(); got != p.FloorW {
			t.Errorf("the first is commanded %v W soon after it became satisfied, want exactly its floor %v W", got, p.FloorW)
		}
	})
	r.Run(spareSettle(r))
	t.Run("positive: the next load receives the spare", func(t *testing.T) {
		if got := r.Second().LevelW(); got < q.FloorW {
			t.Errorf("the second is at %v W while the first is satisfied, want the spare, at least its floor %v W", got, q.FloorW)
		}
	})
	t.Run("near-miss: the satisfied load is held at its floor, never above or withdrawn", func(t *testing.T) {
		if got := r.LevelW(); got != p.FloorW {
			t.Errorf("the satisfied first is commanded %v W, want exactly its floor %v W", got, p.FloorW)
		}
		for _, c := range r.Changes() {
			if d := c.At.Sub(r.Epoch()); d > at && c.W != p.FloorW {
				t.Errorf("at %v the satisfied first was commanded %v W, want only its floor %v W", d-at, c.W, p.FloorW)
			}
		}
	})
	t.Run("boundary: no longer satisfied, it is offered spare again in its own order", func(t *testing.T) {
		r.Satisfy(false)
		r.Run(spareSettle(r))
		if got := r.LevelW(); got < before-p.StepW {
			t.Errorf("the first is at %v W after it stopped being satisfied, want it back on the spare, near the %v W it had", got, before)
		}
		if got := r.Second().LevelW(); got != 0 {
			t.Errorf("the second is at %v W, want it to have given way to the higher-ranked first", got)
		}
	})
}

// REQ-SELF-STOPPED-LOAD-001.C1: the near-miss of the spare passing down is a
// first load that is not satisfied, which keeps the spare it can use and
// passes nothing to the second.
func TestALoadThatIsNotSatisfiedKeepsItsSpare(t *testing.T) {
	r := satisfiedFirst(t)
	before := r.LevelW()
	r.Run(spareSettle(r))
	if r.Second().LevelW() != 0 || r.LevelW() < before-r.Params().StepW {
		t.Errorf("without being satisfied the first is at %v W and the second at %v W, want the first holding the spare", r.LevelW(), r.Second().LevelW())
	}
}
