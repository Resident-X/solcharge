package reqscenario_test

import (
	"fmt"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// foundRunning runs a rig whose charger is found drawing at its floor with
// ample surplus on its first decision, and whose own meter then reads nothing
// drawn from dipAfter for dipFor after the start, as a charger does that
// pauses at the first command it receives.
func foundRunning(t *testing.T, siteEvery time.Duration, load rs.LoadModel, dipAfter, dipFor time.Duration) (*rs.Rig, rs.Params) {
	t.Helper()
	floor := rs.New(t, rs.Setup{}).Params().FloorW
	load.SelfW, load.DipAfter, load.DipFor = floor, dipAfter, dipFor
	r := rs.New(t, rs.Setup{MeterEvery: siteEvery, Load: load})
	r.SetSurplus(4400)
	p := r.Params()
	r.Run(3*p.ResponseTime + 60*time.Second)
	return r, p
}

// REQ-PROTECTION-STATE-UNKNOWN-001.C1: a charger found drawing at its floor
// with ample fresh surplus is taken as just started, the takeover being the
// start its response time runs from, so a stop read within that time is no
// stop by itself: it is never commanded to 0 A on the first decisions,
// whatever the offsets of the site and load readings, and each decision
// carries a reason (JRN-REVIEW-ENERGY-001.C1).
func TestAChargerFoundRunningIsKeptAtItsFloorOnTheFirstDecisions(t *testing.T) {
	loads := []rs.LoadModel{{}, {MeterEvery: 5 * time.Second}, {MeterEvery: 5 * time.Second, MeterOffset: 2 * time.Second},
		{MeterEvery: 7 * time.Second, MeterOffset: 3 * time.Second}}
	for _, siteEvery := range []time.Duration{0, 7 * time.Second, 13 * time.Second} {
		for _, load := range loads {
			t.Run(fmt.Sprintf("site %v load %v+%v", siteEvery, load.MeterEvery, load.MeterOffset), func(t *testing.T) {
				// The dip lies wholly inside the response time from the takeover.
				r, p := foundRunning(t, siteEvery, load, 1*time.Second, p0(t).ResponseTime-2*time.Second)
				for _, c := range r.Changes() {
					if at := c.At.Sub(r.Epoch()); at <= p.ResponseTime+decisionEvery && c.W < p.FloorW {
						t.Errorf("commanded %v W at %v, below its floor %v W", c.W, at, p.FloorW)
					}
				}
				for _, d := range r.Decisions() {
					if d.Reason == "" {
						t.Errorf("no reason at %v", d.At.Sub(r.Epoch()))
					}
				}
			})
		}
	}
}

func p0(t *testing.T) rs.Params { t.Helper(); return rs.New(t, rs.Setup{}).Params() }

// REQ-PROTECTION-STATE-UNKNOWN-001.C1: a stop read of a found charger more
// than its response time after the takeover is a stop by itself; one read at
// exactly the response time is not counted, one control step later it is.
func TestAFoundChargersStopIsJudgedFromTheTakeover(t *testing.T) {
	rt := p0(t).ResponseTime
	offAfter := func(t *testing.T, dip time.Duration) bool {
		t.Helper()
		r, _ := foundRunning(t, 0, rs.LoadModel{}, dip, decisionEvery)
		_, off := firstChange(r, 0, isOff)
		return off
	}
	t.Run("boundary at the response time is not counted", func(t *testing.T) {
		if offAfter(t, rt) {
			t.Errorf("a stop read exactly %v after the takeover was counted", rt)
		}
	})
	t.Run("boundary one step later is counted", func(t *testing.T) {
		if !offAfter(t, rt+decisionEvery) {
			t.Errorf("a stop read %v after the takeover was not counted", rt+decisionEvery)
		}
	})
	t.Run("near-miss well after is a self-stop", func(t *testing.T) {
		if !offAfter(t, 2*rt) {
			t.Error("a stop read well after the takeover was not counted")
		}
	})
	t.Run("one step inside is not counted", func(t *testing.T) {
		if offAfter(t, rt-decisionEvery) {
			t.Errorf("a stop read %v after the takeover was counted", rt-decisionEvery)
		}
	})
}
