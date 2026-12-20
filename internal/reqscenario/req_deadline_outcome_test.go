package reqscenario_test

import (
	"math"
	"strings"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// REQ-DEADLINE-OUTCOME-001.C1: every deadline occurrence that ends leaves a
// record, met or missed, with when the target was reached or how far short it
// fell.
//   - Positive: a target reached in the step the deadline falls in is met, with
//     the time it was reached.
//   - Near-miss: a target reached one step later is missed, with the shortfall
//     at the deadline and the time it was reached.
//   - Boundary: a target reached a step before the deadline is met at that
//     step; a window that ends with the target not reached closes its record at
//     the window's end, missed, with the shortfall and no reached time, and not
//     a step before; a one-off session that ends mid-occurrence leaves a record
//     too, once the session has ended and not before.
func TestEveryEndedDeadlineOccurrenceLeavesAMetOrMissedRecord(t *testing.T) {
	const until, deadline = "13:00", "12:30"
	far := dlWindow(until, deadline, 100000)
	t1 := firstDrawAt(t, far)
	probe := dlRig(t, far)
	probe.Run(time.Minute)
	step := decisionStep(t, probe)
	dl := rs.New(t, rs.Setup{}).Epoch().Add(30 * time.Minute)
	stepWh := dlCapW * step.Hours()
	atDeadline := deliveredBy(t1, dl)
	// The program counts the energy of a decision step at the decision that
	// ends it: the energy at the deadline's decision is what the load drew
	// since it began.
	runTo(probe, step, dl)
	if p, ok := progressAt(probe, dl); !ok || !wi(p.DeliveredWh, atDeadline, 1e-6) {
		t.Fatalf("the program counts %+v delivered at the deadline, the load drew %v Wh by then", p, atDeadline)
	}

	t.Run("positive: reached in the step the deadline falls in is met, with when", func(t *testing.T) {
		r := dlRig(t, dlWindow(until, deadline, atDeadline-stepWh/2))
		runTo(r, step, dl.Add(2*step))
		got := r.Outcomes()
		if len(got) != 1 || !got[0].Met || !got[0].ReachedAt.Equal(dl) || got[0].ShortfallWh != 0 {
			t.Fatalf("outcomes %+v, want one met, reached at the deadline %v", got, dl)
		}
	})
	t.Run("near-miss: reached one step later is missed, with the shortfall and when", func(t *testing.T) {
		target := atDeadline + stepWh/2
		r := dlRig(t, dlWindow(until, deadline, target))
		runTo(r, step, dl.Add(2*step))
		got := r.Outcomes()
		if len(got) != 1 || got[0].Met || !got[0].ReachedAt.Equal(dl.Add(step)) || !wi(got[0].ShortfallWh, target-atDeadline, 1e-6) {
			t.Fatalf("outcomes %+v, want one missed, short %v Wh at the deadline, reached a step later at %v", got, target-atDeadline, dl.Add(step))
		}
	})
	t.Run("boundary: reached a step before the deadline is met at that step", func(t *testing.T) {
		r := dlRig(t, dlWindow(until, deadline, atDeadline-stepWh-stepWh/2))
		runTo(r, step, dl.Add(2*step))
		got := r.Outcomes()
		if len(got) != 1 || !got[0].Met || !got[0].ReachedAt.Equal(dl.Add(-step)) {
			t.Fatalf("outcomes %+v, want one met, reached at %v", got, dl.Add(-step))
		}
	})
	t.Run("boundary: a window ending with the target not reached closes a missed record at its end", func(t *testing.T) {
		r := dlRig(t, far)
		end := r.Epoch().Add(time.Hour)
		runTo(r, step, end.Add(-step))
		if got := r.Outcomes(); len(got) != 0 {
			t.Fatalf("a step before the window ends there are outcomes %+v, want none", got)
		}
		runTo(r, step, end)
		got := r.Outcomes()
		if len(got) != 1 || got[0].Met || !got[0].ReachedAt.IsZero() || !got[0].EndedAt.Equal(end) || !wi(got[0].ShortfallWh, 100000-atDeadline, 1e-6) {
			t.Fatalf("outcomes %+v, want one missed at the window's end %v, short %v Wh at the deadline, never reached", got, end, 100000-atDeadline)
		}
	})
	t.Run("near-miss: a one-off load away for the configured absence keeps its session and leaves no record, a step more ends it", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			away  time.Duration
			ended bool
		}{{"the absence", r0absence(t), false}, {"a step more than the absence", r0absence(t) + step, true}} {
			r := rs.New(t, rs.Setup{Load: rs.LoadModel{EnergyMeter: true}})
			r.Cap(dlCapW)
			r.Run(time.Minute)
			if err := r.RequestTarget(100000, r.Epoch().Add(2*time.Hour)); err != nil {
				t.Fatal(err)
			}
			r.Run(time.Minute)
			r.Plug(false)
			runTo(r, step, r.Epoch().Add(r.Elapsed()+c.away))
			r.Plug(true)
			r.Run(30 * time.Second)
			if got := len(r.Outcomes()) == 1; got != c.ended {
				t.Errorf("away for %s (%v): a record %v, want %v", c.name, c.away, got, c.ended)
			}
		}
	})
	t.Run("boundary: a one-off session ending mid-occurrence leaves a record", func(t *testing.T) {
		r := rs.New(t, rs.Setup{Load: rs.LoadModel{EnergyMeter: true}})
		r.Cap(dlCapW)
		r.Run(time.Minute)
		by := r.Epoch().Add(2 * time.Hour)
		if err := r.RequestTarget(100000, by); err != nil {
			t.Fatal(err)
		}
		r.Run(5 * time.Minute)
		if got := r.Outcomes(); len(got) != 0 || r.Progress().Demand == "" {
			t.Fatalf("while the session lasts: outcomes %+v, demand %q, want none and the one-off target served", got, r.Progress().Demand)
		}
		drawn := r.RegisterWh()
		r.Plug(false)
		r.Run(r.Params().SessionAbsence + 2*every)
		got := r.Outcomes()
		if len(got) != 1 || got[0].Met || !got[0].ReachedAt.IsZero() || !got[0].Deadline.Equal(by) || got[0].ShortfallWh < 100000-drawn-stepWh-1e-6 || got[0].ShortfallWh > 100000-drawn+stepWh+1e-6 {
			t.Fatalf("outcomes %+v after the session ended, want one missed, never reached, short by what was not delivered (drawn %v Wh, within a step's %v Wh)", got, drawn, stepWh)
		}
	})
	t.Run("boundary: a one-off request withdrawn with its session still open leaves a record", func(t *testing.T) {
		r := rs.New(t, rs.Setup{Load: rs.LoadModel{EnergyMeter: true}})
		r.Cap(dlCapW)
		r.Run(time.Minute)
		by := r.Epoch().Add(2 * time.Hour)
		if err := r.RequestTarget(100000, by); err != nil {
			t.Fatal(err)
		}
		r.Run(5 * time.Minute)
		if got := r.Outcomes(); len(got) != 0 {
			t.Fatalf("while the request stands: outcomes %+v, want none", got)
		}
		drawn := r.RegisterWh()
		if err := r.WithdrawTarget(); err != nil {
			t.Fatal(err)
		}
		r.Run(2 * every)
		got := r.Outcomes()
		if len(got) != 1 || got[0].Met || !got[0].Deadline.Equal(by) || r.Accounts().Open == nil ||
			got[0].ShortfallWh < 100000-drawn-stepWh-1e-6 || got[0].ShortfallWh > 100000-drawn+stepWh+1e-6 {
			t.Fatalf("outcomes %+v after the withdrawal, want one missed record with the session still open, short by what was not delivered (drawn %v Wh, within a step's %v Wh)", got, drawn, stepWh)
		}
	})
}

// r0absence is how long a load must be unavailable for its session to have ended.
func r0absence(t *testing.T) time.Duration {
	t.Helper()
	return rs.New(t, rs.Setup{}).Params().SessionAbsence
}

// REQ-DEADLINE-OUTCOME-001.C1: an occurrence the household stops before its
// deadline is recorded as stopped, never as missed, in the closed loop.
//   - Positive: a stop one decision before the deadline, target short, leaves a
//     stopped record naming the stop, with no cause.
//   - Near-miss: a stop withdrawn before the deadline leaves an ordinary miss
//     with its constraint.
//   - Boundary: a stop that ends a one-off target before its deadline still
//     leaves a stopped record.
func TestAnOccurrenceTheHouseholdStopsIsRecordedAsStoppedNotMissed(t *testing.T) {
	const until, deadline = "13:00", "12:30"
	far := dlWindow(until, deadline, 100000)
	t1 := firstDrawAt(t, far)
	probe := dlRig(t, far)
	probe.Run(time.Minute)
	step := decisionStep(t, probe)
	dl := rs.New(t, rs.Setup{}).Epoch().Add(30 * time.Minute)
	end := rs.New(t, rs.Setup{}).Epoch().Add(time.Hour)
	stopped := func(t *testing.T, r *rs.Rig) rs.Outcome {
		t.Helper()
		got := r.Outcomes()
		if len(got) != 1 {
			t.Fatalf("outcomes %+v, want one", got)
		}
		return got[0]
	}
	t.Run("positive: stopped one decision before the deadline", func(t *testing.T) {
		r := dlRig(t, far)
		runTo(r, step, dl.Add(-step))
		if err := r.AskStop(); err != nil {
			t.Fatal(err)
		}
		runTo(r, step, end.Add(step))
		o := stopped(t, r)
		if o.Met || !o.Stopped || o.Cause != "" || !strings.HasPrefix(o.Words, "Stopped.") || strings.Contains(o.Words, "Missed") {
			t.Fatalf("outcome %+v, want stopped, not met, no cause, words naming the stop", o)
		}
		if want := math.Round((100000-deliveredBy(t1, dl.Add(-step)))/100) * 100; !wi(o.ShortfallWh, want, 100.5) {
			t.Errorf("shortfall %v Wh, want about %v Wh (at the stop, to 0.1 kWh)", o.ShortfallWh, want)
		}
		if p := r.Progress(); p.Overdue {
			t.Errorf("a stopped load shows as overdue: %+v", p)
		}
	})
	t.Run("near-miss: a stop withdrawn before the deadline is an ordinary miss", func(t *testing.T) {
		r := dlRig(t, far)
		runTo(r, step, dl.Add(-3*step))
		if err := r.AskStop(); err != nil {
			t.Fatal(err)
		}
		runTo(r, step, dl.Add(-2*step))
		if err := r.WithdrawStop(); err != nil {
			t.Fatal(err)
		}
		runTo(r, step, end.Add(step))
		if o := stopped(t, r); o.Stopped || o.Met || o.Cause == "" || !strings.HasPrefix(o.Words, "Missed.") {
			t.Fatalf("outcome %+v, want an ordinary miss with its constraint", o)
		}
	})
	t.Run("boundary: a stop that ends a one-off target before its deadline leaves a stopped record", func(t *testing.T) {
		r := rs.New(t, rs.Setup{Load: rs.LoadModel{EnergyMeter: true}})
		r.Cap(dlCapW)
		r.Run(time.Minute)
		if err := r.RequestTarget(100000, r.Epoch().Add(2*time.Hour)); err != nil {
			t.Fatal(err)
		}
		r.Run(5 * time.Minute)
		if got := r.Outcomes(); len(got) != 0 {
			t.Fatalf("before the stop: outcomes %+v, want none", got)
		}
		if err := r.AskStop(); err != nil {
			t.Fatal(err)
		}
		r.Run(time.Minute)
		if o := stopped(t, r); !o.Stopped || o.Met || o.Cause != "" || !strings.HasPrefix(o.Words, "Stopped.") {
			t.Fatalf("outcome %+v, want stopped when the stop ended the target", o)
		}
	})
}
