package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// REQ-LATE-DEADLINE-001.C3: urgency the measured slow pace raises was raised
// otherwise than by the overdue register, even with the register overdue to
// move at that moment, so movements on track leave it held.
//   - Positive: a load at half its rate, whose register then stops, reaches
//     the latest start its pace gives while the register is overdue.
//   - Near-miss: the same day at the full rate is urgent by the overdue
//     register alone, and drops.
func TestUrgencyRaisedByASlowPaceWithTheRegisterOverdueIsHeld(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		pace     float64 // the load's rate, as a share of the cautious one
		deadline string
		urgent   bool
	}{
		{"positive: a slow pace", 0.748, "13:44", true},
		{"near-miss: the full rate", 1, "13:30", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := latestStartSetup{hours: 1, deadline: c.deadline}
			r := s.rig(t, c.pace*coarseYield, rs.Setup{CautiousRateW: coarseRateW, LoadHardLimitA: "16",
				Load: rs.LoadModel{RegisterStepWh: coarseStepWh}})
			r.SetSurplus(coarseSurplus)
			r.Run(decisionEvery)
			first := toMovement(t, r, 1)
			moved := toMovement(t, r, 2)
			r.StickRegister(true)
			for !r.Progress().Urgent {
				if r.Elapsed() > 2*time.Hour {
					t.Fatal("never urgent")
				}
				r.Run(decisionEvery)
			}
			raised := r.Progress()
			if unmoved := raised.At.Sub(moved.At); unmoved <= expectedMove {
				t.Fatalf("premise: the register is overdue at the raise, unmoved %v", unmoved)
			}
			// The pace is what the register showed between its movements.
			paceW := (moved.DeliveredWh - first.DeliveredWh) / moved.At.Sub(first.At).Hours()
			paced := raised.Deadline.Add(-r.Params().DeadlineMargin - time.Duration((raised.TargetWh-raised.DeliveredWh)/paceW*float64(time.Hour)))
			if late := raised.At.Sub(paced); c.pace < 1 {
				if late < 0 || late >= decisionEvery || !raised.At.Before(predictedStart(r, raised)) {
					t.Fatalf("premise: raised at the latest start the pace gives, %v after it, ahead of the predicted one: %+v", late, raised)
				}
			}
			r.SetYield(coarseYield)
			p := release(t, r)
			for range 2 {
				if p.Urgent != c.urgent {
					t.Errorf("urgent %v, want %v: %+v", p.Urgent, c.urgent, p)
				}
				p = toMovement(t, r, 1)
			}
			if !predictedStart(r, p).After(p.At) {
				t.Fatalf("premise: the last movement shows the load on track: %+v", p)
			}
			if p.Urgent != c.urgent {
				t.Errorf("on track, urgent %v, want %v: %+v", p.Urgent, c.urgent, p)
			}
		})
	}
}
