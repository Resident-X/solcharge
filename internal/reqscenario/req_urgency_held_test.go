package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// REQ-LATE-DEADLINE-001.C3: urgency raised by an overdue register that neither
// of the first two counted movements shows on track is held, including when a
// third movement shows the load on track.
func TestUrgencyIsHeldWhenNeitherOfTheFirstTwoMovementsShowsTheLoadOnTrack(t *testing.T) {
	t.Parallel()
	r, _ := urgentByOverdueFor(t, 3600, "14:15", false, func(r *rs.Rig) { r.SetYield(0) })
	r.SetYield(coarseYield / 4)
	for n := 1; n <= 2; n++ {
		if p := toMovement(t, r, 1); !p.Urgent {
			t.Fatalf("movement %d, at a quarter of the rate, dropped the urgency: %+v", n, p)
		}
	}
	// The run ends and a later one starts, so the slow run's pace is no longer
	// held against the load and only the first two looks can hold the urgency.
	r.SilenceLoadMeter()
	r.Run(time.Minute)
	r.RestoreLoadMeter()
	r.SetYield(coarseYield)
	ahead := 0
	for n := 3; n <= 4; n++ {
		p := toMovement(t, r, 1)
		if predictedStart(r, p).After(p.At) {
			ahead++
		}
		if !p.Urgent {
			t.Errorf("movement %d, on track, dropped the urgency held after two: %+v", n, p)
		}
	}
	if ahead == 0 {
		t.Fatal("premise: no later movement shows the load on track")
	}
}

// REQ-LATE-DEADLINE-001.C3: urgency raised at the predicted latest start,
// rather than by an overdue register, stays when the load then proves faster
// than predicted and its movements put the latest start ahead again.
func TestUrgencyRaisedAtThePredictedLatestStartStaysWhenTheLoadProvesFaster(t *testing.T) {
	t.Parallel()
	// An hour's energy by 13:30 from surplus of nothing: urgent at its latest
	// start, not before.
	s := latestStartSetup{hours: 1, deadline: "13:30"}
	r := s.rig(t, coarseYield, rs.Setup{CautiousRateW: coarseRateW, LoadHardLimitA: "16",
		Load: rs.LoadModel{RegisterStepWh: coarseStepWh}})
	r.SetSurplus(0)
	for !r.Progress().Urgent {
		if r.Elapsed() > 2*expectedMove*6 {
			t.Fatal("never urgent")
		}
		r.Run(decisionEvery)
	}
	raised := r.Progress()
	if raised.At.Before(predictedStart(r, raised)) {
		t.Fatalf("premise: raised at the predicted latest start, not before: %+v", raised)
	}
	r.SetYield(2 * coarseYield)
	ahead := 0
	for range 4 {
		p := toMovement(t, r, 1)
		if predictedStart(r, p).After(p.At) {
			ahead++
		}
		if !p.Urgent {
			t.Errorf("a load proving faster dropped the urgency raised at the latest start: %+v", p)
		}
	}
	if ahead == 0 {
		t.Fatal("premise: no movement put the predicted latest start ahead")
	}
}
