package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// REQ-LATE-DEADLINE-001.C2: after its deadline passes unmet a demand stays
// urgent until its target is reached or its window or session ends.
//   - Positive: the load keeps drawing the most it may from the deadline's step
//     on, and the demand is shown urgent and overdue.
//   - Near-miss: a step before the window ends it is still urgent and drawing;
//     a target reached a step before the window ends ends it there.
//   - Boundary: at the window's end the load is off and the demand is no longer
//     urgent; a one-off session that ends stops it, a load back within the
//     configured absence keeping it.
func TestAMissedDeadlineStaysUrgentUntilTargetOrWindowEnd(t *testing.T) {
	t.Parallel()
	const until, deadline = "13:00", "12:30"
	far := dlWindow(until, deadline, 100000)
	t1 := firstDrawAt(t, far)
	probe := dlRig(t, far)
	probe.Run(time.Minute)
	step := decisionStep(t, probe)
	epoch := probe.Epoch()
	dl, end := epoch.Add(30*time.Minute), epoch.Add(time.Hour)

	drawingUrgently := func(t *testing.T, r *rs.Rig, at time.Time) {
		t.Helper()
		p, ok := progressAt(r, at)
		if !ok || !p.Urgent || r.LevelW() <= r.Params().FloorW || !near(r.DrawW(), dlCapW, 1e-6) {
			t.Errorf("at %v: progress %+v (seen %v), commanded %v W, drawing %v W: want urgent and drawing the most it may", at.Sub(epoch), p, ok, r.LevelW(), r.DrawW())
		}
	}
	t.Run("positive: past an unmet deadline the load goes on drawing, urgent and overdue", func(t *testing.T) {
		r := dlRig(t, far)
		runTo(r, step, dl.Add(-step))
		if p := r.Progress(); !p.Urgent || p.Overdue {
			t.Fatalf("a step before the deadline: %+v, want urgent and not yet overdue", p)
		}
		for at := dl; at.Before(end.Add(-step)); at = at.Add(5 * time.Minute) {
			runTo(r, step, at)
			drawingUrgently(t, r, at)
			if p, _ := progressAt(r, at); !p.Overdue {
				t.Errorf("at %v after the deadline: %+v, want overdue", at.Sub(epoch), p)
			}
		}
	})
	t.Run("near-miss: a step before the window ends it is still urgent", func(t *testing.T) {
		r := dlRig(t, far)
		runTo(r, step, end.Add(-step))
		drawingUrgently(t, r, end.Add(-step))
		if len(r.Outcomes()) != 0 {
			t.Errorf("a record %+v before the window ended", r.Outcomes())
		}
	})
	t.Run("boundary: at the window's end the load stops and the demand is no longer urgent", func(t *testing.T) {
		r := dlRig(t, far)
		runTo(r, step, end)
		p, ok := progressAt(r, end)
		if !ok || p.Urgent || p.Demand != "" || r.LevelW() != 0 || r.DrawW() != 0 {
			t.Errorf("at the window's end: progress %+v (seen %v), commanded %v W, drawing %v W, want no demand and the load off", p, ok, r.LevelW(), r.DrawW())
		}
	})
	t.Run("positive: a target reached after the deadline ends urgency at once, one step earlier it is urgent", func(t *testing.T) {
		reachedAt := dl.Add(5 * time.Minute)
		target := deliveredBy(t1, reachedAt) - dlCapW*step.Hours()/2
		r := dlRig(t, dlWindow(until, deadline, target))
		runTo(r, step, reachedAt.Add(-step))
		drawingUrgently(t, r, reachedAt.Add(-step))
		runTo(r, step, reachedAt)
		if p, _ := progressAt(r, reachedAt); p.Urgent || r.LevelW() != 0 || len(r.Outcomes()) != 1 || r.Outcomes()[0].Met {
			t.Errorf("when the target was reached: progress %+v, commanded %v W, outcomes %+v, want not urgent, off and one missed record", p, r.LevelW(), r.Outcomes())
		}
		runTo(r, step, end.Add(-step))
		if r.LevelW() != 0 || r.Progress().Urgent {
			t.Errorf("after the target was reached the load is commanded %v W, urgent %v", r.LevelW(), r.Progress().Urgent)
		}
	})
	t.Run("boundary: a one-off session that ends stops its urgency, one back within the absence keeps it", func(t *testing.T) {
		absence := r0absence(t)
		for _, c := range []struct {
			name  string
			away  time.Duration
			ended bool
		}{{"back after the absence", absence, false}, {"back a step later", absence + step, true}} {
			r := rs.New(t, rs.Setup{Load: rs.LoadModel{EnergyMeter: true}})
			r.Cap(dlCapW)
			r.Run(time.Minute)
			// A deadline that has passed by the time the session ends: the demand
			// is overdue, which is when it must stay urgent.
			if err := r.RequestTarget(100000, r.Epoch().Add(r.Elapsed()+time.Minute)); err != nil {
				t.Fatal(err)
			}
			r.Run(2 * time.Minute)
			if p := r.Progress(); !p.Urgent || !p.Overdue {
				t.Fatalf("setup: progress %+v, want an urgent overdue demand", p)
			}
			r.Plug(false)
			runTo(r, step, r.Epoch().Add(r.Elapsed()+c.away))
			r.Plug(true)
			r.Run(time.Minute)
			if urgent := r.Progress().Urgent; urgent == c.ended {
				t.Errorf("%s: urgent %v, want %v", c.name, urgent, !c.ended)
			}
			if drawing := r.DrawW() > 0; drawing == c.ended {
				t.Errorf("%s: drawing %v W, want it to draw only when the session went on", c.name, r.DrawW())
			}
		}
	})
}
