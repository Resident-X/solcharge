package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// alwaysAvailable is a load without sessions whose system keeps its state
// across a restart.
var alwaysAvailable = rs.Setup{Sessionless: true, Persist: true}

// drawing is a rig of the always-available load drawing on plenty of surplus.
func drawing(t *testing.T) (*rs.Rig, rs.Params) {
	t.Helper()
	r := rs.New(t, alwaysAvailable)
	p := r.Params()
	r.SetSurplus(p.MaxW + p.ExportMarginW + p.HysteresisW)
	r.Run(5 * time.Minute)
	if r.LevelW() == 0 {
		t.Fatal("the load is not drawing on plenty of surplus")
	}
	return r, p
}

// REQ-ONE-OFF-LIFETIME-001.C2: on a load without sessions, a stop with no
// stated end is still in force after a restart, and a withdrawn one is not.
func TestAStopWithNoEndOutlastsARestartAndAWithdrawnOneDoesNot(t *testing.T) {
	t.Parallel()
	ask := func(t *testing.T, withdraw bool) *rs.Rig {
		r, _ := drawing(t)
		if err := r.AskStop(); err != nil {
			t.Fatal(err)
		}
		r.Run(5 * time.Minute)
		if r.LevelW() != 0 {
			t.Fatalf("after the stop the load is at %v W, want it off", r.LevelW())
		}
		if withdraw {
			if err := r.WithdrawStop(); err != nil {
				t.Fatal(err)
			}
		}
		r.Restart()
		r.Run(2 * time.Hour)
		return r
	}
	t.Run("positive", func(t *testing.T) {
		if r := ask(t, false); r.LevelW() != 0 {
			t.Errorf("after a restart the stopped load is at %v W (%s), want it still off", r.LevelW(), r.Reason())
		}
	})
	t.Run("near-miss withdrawn", func(t *testing.T) {
		if r := ask(t, true); r.LevelW() == 0 {
			t.Errorf("after a restart the withdrawn stop still holds the load off (%s)", r.Reason())
		}
	})
}

// REQ-ONE-OFF-LIFETIME-001.C2: a target with a deadline is still in force
// after a restart: with no surplus the load draws for it from its latest start
// and reaches it, and a withdrawn one draws nothing.
func TestATargetWithADeadlineOutlastsARestartAndAWithdrawnOneDoesNot(t *testing.T) {
	t.Parallel()
	ask := func(t *testing.T, withdraw bool) (*rs.Rig, time.Time) {
		r := rs.New(t, alwaysAvailable)
		r.SetSurplus(0)
		r.Run(time.Minute)
		by := r.Epoch().Add(6 * time.Hour)
		if err := r.RequestTarget(4000, by); err != nil {
			t.Fatal(err)
		}
		if withdraw {
			if err := r.WithdrawTarget(); err != nil {
				t.Fatal(err)
			}
		}
		r.Run(time.Minute)
		r.Restart()
		return r, by
	}
	t.Run("positive", func(t *testing.T) {
		r, by := ask(t, false)
		r.Run(time.Minute)
		if r.LevelW() != 0 {
			t.Fatalf("long before its latest start the load is at %v W, want it off", r.LevelW())
		}
		if pr := r.Progress(); !pr.HasTarget || pr.TargetWh != 4000 || !pr.Deadline.Equal(by) {
			t.Errorf("after the restart the progress is %+v, want the 4 kWh target by %v", pr, by)
		}
		runAt(r, by.Add(-5*time.Minute))
		if r.RegisterWh() < 3000 {
			t.Errorf("five minutes before the deadline %v Wh are delivered, want the target drawn for", r.RegisterWh())
		}
		runAt(r, by)
		if r.RegisterWh() < 4000 {
			t.Errorf("at the deadline %v Wh are delivered, want the 4 kWh", r.RegisterWh())
		}
	})
	t.Run("near-miss withdrawn", func(t *testing.T) {
		r, by := ask(t, true)
		runAt(r, by)
		if got := r.RegisterWh(); got != 0 || len(r.Changes()) != 0 {
			t.Errorf("a withdrawn target drew %v Wh after the restart (%v), want nothing", got, r.Changes())
		}
	})
}

// REQ-ONE-OFF-LIFETIME-001.C2: a forced run for a stated number of minutes is
// kept by a restart just before its end and runs to its own end time, and one
// restarted at its end is gone. With no surplus only the forced run can take
// the load above its floor, where it is held on a restart until it confirms
// its command; the floor-hold bound then takes it off.
func TestAForcedRunsStatedTimeHoldsAcrossARestart(t *testing.T) {
	t.Parallel()
	const length = 30 * time.Minute
	forced := func(t *testing.T, stopAt, down time.Duration) (*rs.Rig, rs.Params, time.Time) {
		r := rs.New(t, alwaysAvailable)
		p := r.Params()
		r.SetSurplus(0)
		r.Run(time.Minute)
		end := r.Epoch().Add(time.Minute + length)
		if err := r.AskForced(3000, length); err != nil {
			t.Fatal(err)
		}
		runAt(r, end.Add(-stopAt))
		if r.LevelW() < 3000 {
			t.Fatalf("before the restart the load is at %v W, want the forced 3000 W", r.LevelW())
		}
		r.RestartAfter(down, "", "")
		return r, p, end
	}
	offAfterTheHold := func(t *testing.T, r *rs.Rig, p rs.Params) {
		t.Helper()
		r.Run(p.FloorHoldTime + 5*time.Minute)
		if r.LevelW() != 0 {
			t.Errorf("long after the run's end the load is at %v W (%s), want it off", r.LevelW(), r.Reason())
		}
	}
	t.Run("boundary just before", func(t *testing.T) {
		r, p, end := forced(t, time.Minute, 30*time.Second)
		runAt(r, end.Add(-time.Second))
		if r.LevelW() < 3000 {
			t.Errorf("back before the end, a second before it, the load is at %v W (%s), want the forced run kept", r.LevelW(), r.Reason())
		}
		runAt(r, end)
		if r.LevelW() > p.FloorW {
			t.Errorf("at the run's end the load is at %v W, want the run over", r.LevelW())
		}
		offAfterTheHold(t, r, p)
	})
	t.Run("boundary at the end", func(t *testing.T) {
		r, p, end := forced(t, 10*time.Second, 10*time.Second)
		runAt(r, end.Add(2*time.Minute))
		for _, d := range r.Delivered() {
			if !d.At.Before(end) && !d.Kept && d.W > p.FloorW {
				t.Errorf("back at the run's end the load is commanded %v W at %v, want the forced run gone", d.W, d.At)
			}
		}
		if got := r.Progress().Demand; got != "" {
			t.Errorf("back at the run's end the load serves %q, want the forced run gone", got)
		}
		offAfterTheHold(t, r, p)
	})
}
