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
	t.Parallel()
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
	// JRN-SESSION-TARGET-001.C2: a load away for the configured absence keeps its session and its one-off target, a step more ends both.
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

// REQ-DEADLINE-OUTCOME-001.C1: an occurrence the household stops is recorded as
// stopped, never as missed, in the closed loop, judged at the decision the
// program counts the deadline in.
//   - Positive: a stop taken several steps before the deadline and held through
//     the deadline's decision to the window's end, target short, leaves a
//     stopped record naming the stop, with the shortfall at the stop and no
//     cause.
//   - Near-miss: a stop taken at the deadline's instant or a step after it
//     comes after the decision that judged the deadline and leaves an ordinary
//     miss; a stop withdrawn before the deadline, or at its own decision, leaves
//     an ordinary miss with its constraint; a target one step beyond what the
//     stop holds is stopped.
//   - Boundary: a target reached at the decision the stop first holds is met; a
//     stop one decision before the deadline is stopped; a stop withdrawn one
//     step after the deadline, target short, is missed, naming the time the
//     target was later reached when the load then reached it; a stop that ends a
//     one-off target before its deadline still leaves a stopped record.
func TestAnOccurrenceTheHouseholdStopsIsRecordedAsStoppedNotMissed(t *testing.T) {
	t.Parallel()
	const until, deadline = "13:00", "12:30"
	far := dlWindow(until, deadline, 100000)
	t1 := firstDrawAt(t, far)
	probe := dlRig(t, far)
	probe.Run(time.Minute)
	step := decisionStep(t, probe)
	dl := rs.New(t, rs.Setup{}).Epoch().Add(30 * time.Minute)
	end := rs.New(t, rs.Setup{}).Epoch().Add(time.Hour)
	stepWh := dlCapW * step.Hours()
	// several is far enough that the energy a load drawing in the time between
	// the stop and the deadline would deliver is more than the unit the
	// shortfall is rounded to: about five minutes.
	several := 5 * time.Minute
	if dlCapW*several.Hours() <= 100 {
		t.Fatalf("%v is no more than the 0.1 kWh rounding unit at %d W", several, dlCapW)
	}
	one := func(t *testing.T, r *rs.Rig) rs.Outcome {
		t.Helper()
		got := r.Outcomes()
		if len(got) != 1 {
			t.Fatalf("outcomes %+v, want one", got)
		}
		return got[0]
	}
	// stopAt runs a rig on the given window to the stop's time, asks the stop
	// and holds it to the window's end.
	stopAt := func(t *testing.T, w rs.Window, at time.Time) *rs.Rig {
		t.Helper()
		r := dlRig(t, w)
		runTo(r, step, at)
		if err := r.AskStop(); err != nil {
			t.Fatal(err)
		}
		runTo(r, step, end.Add(step))
		return r
	}
	wantStopped := func(t *testing.T, o rs.Outcome, at time.Time) {
		t.Helper()
		if o.Met || !o.Stopped || o.Cause != "" || !strings.HasPrefix(o.Words, "Stopped.") || strings.Contains(o.Words, "Missed") {
			t.Fatalf("outcome %+v, want stopped, not met, no cause, words naming the stop", o)
		}
		if !o.StoppedAt.Equal(at) || o.EndedBy != "the household's stop" || !o.EndedAt.Equal(end) {
			t.Errorf("outcome %+v, want the stop at %v, ended by the household's stop at the window's end %v", o, at, end)
		}
		if want := math.Round((100000-deliveredBy(t1, at))/100) * 100; !wi(o.ShortfallWh, want, 1e-6) {
			t.Errorf("shortfall %v Wh, want %v Wh (at the stop, to 0.1 kWh)", o.ShortfallWh, want)
		}
	}
	wantMissed := func(t *testing.T, o rs.Outcome) {
		t.Helper()
		if o.Stopped || o.Met || !strings.HasPrefix(o.Words, "Missed.") || !o.StoppedAt.IsZero() {
			t.Fatalf("outcome %+v, want missed, not stopped", o)
		}
	}
	t.Run("positive: stopped several steps before the deadline and held to the window's end", func(t *testing.T) {
		at := dl.Add(-several)
		r := stopAt(t, far, at)
		wantStopped(t, one(t, r), at)
		if p := r.Progress(); p.Overdue {
			t.Errorf("a stopped load shows as overdue: %+v", p)
		}
	})
	t.Run("boundary: stopped one decision before the deadline, held through the deadline's own decision", func(t *testing.T) {
		at := dl.Add(-step)
		wantStopped(t, one(t, stopAt(t, far, at)), at)
	})
	t.Run("near-miss: a stop taken after the deadline's own decision is an ordinary miss", func(t *testing.T) {
		// A stop is in force from the decision its request brings, so a request
		// at the deadline's instant comes after the decision that judged it.
		for _, at := range []time.Time{dl, dl.Add(step)} {
			o := one(t, stopAt(t, far, at))
			wantMissed(t, o)
			if o.Cause == "" || !wi(o.ShortfallWh, 100000-deliveredBy(t1, dl), 1e-6) {
				t.Errorf("stopped at %v: outcome %+v, want an ordinary miss with its constraint, short %v Wh at the deadline", at, o, 100000-deliveredBy(t1, dl))
			}
		}
	})
	atStop := dl.Add(-several)
	heldWh := deliveredBy(t1, atStop)
	t.Run("boundary: a target reached at the decision the stop first holds is met", func(t *testing.T) {
		o := one(t, stopAt(t, dlWindow(until, deadline, heldWh-stepWh/2), atStop))
		if !o.Met || o.Stopped || !o.ReachedAt.Equal(atStop) || o.ShortfallWh != 0 || !strings.HasPrefix(o.Words, "Met.") {
			t.Fatalf("outcome %+v, want met, reached at the stop %v", o, atStop)
		}
	})
	t.Run("near-miss: a target one step beyond what the stop holds is stopped", func(t *testing.T) {
		o := one(t, stopAt(t, dlWindow(until, deadline, heldWh+stepWh/2), atStop))
		if o.Met || !o.Stopped || !o.ReachedAt.IsZero() || !o.StoppedAt.Equal(atStop) || !strings.HasPrefix(o.Words, "Stopped.") {
			t.Fatalf("outcome %+v, want stopped at %v, the target never reached", o, atStop)
		}
	})
	t.Run("near-miss: a stop withdrawn before the deadline is an ordinary miss", func(t *testing.T) {
		for _, c := range []struct {
			name     string
			withdraw time.Time
		}{{"several steps before", atStop.Add(2 * step)}, {"one step before", dl.Add(-step)}, {"at the deadline's own decision", dl}} {
			r := dlRig(t, far)
			runTo(r, step, atStop)
			if err := r.AskStop(); err != nil {
				t.Fatal(err)
			}
			runTo(r, step, c.withdraw)
			if err := r.WithdrawStop(); err != nil {
				t.Fatal(err)
			}
			runTo(r, step, end.Add(step))
			o := one(t, r)
			wantMissed(t, o)
			if o.Cause == "" {
				t.Errorf("withdrawn %s: outcome %+v, want an ordinary miss with its constraint", c.name, o)
			}
		}
	})
	t.Run("boundary: a stop withdrawn one step after the deadline, target short, is missed", func(t *testing.T) {
		r := dlRig(t, far)
		runTo(r, step, atStop)
		if err := r.AskStop(); err != nil {
			t.Fatal(err)
		}
		runTo(r, step, dl)
		atDeadlineWh := r.RegisterWh()
		runTo(r, step, dl.Add(step))
		if err := r.WithdrawStop(); err != nil {
			t.Fatal(err)
		}
		runTo(r, step, end.Add(step))
		o := one(t, r)
		wantMissed(t, o)
		if !o.ReachedAt.IsZero() || !wi(o.ShortfallWh, 100000-atDeadlineWh, 1e-6) {
			t.Errorf("outcome %+v, want the target never reached, short %v Wh as delivered at the deadline", o, 100000-atDeadlineWh)
		}
	})
	t.Run("boundary: a stop withdrawn one step after the deadline is missed, naming when the target was later reached", func(t *testing.T) {
		target := heldWh + 1500
		r := dlRig(t, dlWindow(until, deadline, target))
		runTo(r, step, atStop)
		if err := r.AskStop(); err != nil {
			t.Fatal(err)
		}
		runTo(r, step, dl)
		atDeadlineWh := r.RegisterWh()
		runTo(r, step, dl.Add(step))
		if err := r.WithdrawStop(); err != nil {
			t.Fatal(err)
		}
		// the first decision after the withdrawal at which the load's own register
		// holds the target.
		var reached time.Time
		for at := dl.Add(step); !at.After(end.Add(step)); at = at.Add(step) {
			runTo(r, step, at)
			if reached.IsZero() && r.RegisterWh() >= target {
				reached = at
			}
		}
		if reached.IsZero() {
			t.Fatalf("the load never delivered the target %v Wh by %v", target, end)
		}
		o := one(t, r)
		wantMissed(t, o)
		if !o.ReachedAt.Equal(reached) || !wi(o.ShortfallWh, target-atDeadlineWh, 1e-6) || !strings.Contains(o.Words, "reached") {
			t.Fatalf("outcome %+v, want missed, short %v Wh as delivered at the deadline, the target reached at %v", o, target-atDeadlineWh, reached)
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
		asked := r.Epoch().Add(6 * time.Minute)
		if err := r.AskStop(); err != nil {
			t.Fatal(err)
		}
		r.Run(time.Minute)
		o := one(t, r)
		if !o.Stopped || o.Met || o.Cause != "" || !strings.HasPrefix(o.Words, "Stopped.") {
			t.Fatalf("outcome %+v, want stopped when the stop ended the target", o)
		}
		// A stopped load draws nothing, so the energy it holds at the stop is
		// what the register reads after the stop.
		if want := math.Round((100000-r.RegisterWh())/100) * 100; !wi(o.ShortfallWh, want, 1e-6) {
			t.Errorf("shortfall %v Wh, want %v Wh (at the stop, to 0.1 kWh)", o.ShortfallWh, want)
		}
		if o.StoppedAt.Before(asked) || o.StoppedAt.After(asked.Add(step)) || o.EndedBy != "the household's stop" || !o.EndedAt.Equal(o.StoppedAt) {
			t.Errorf("outcome %+v, want the stop taken within a decision of the request at %v and the occurrence ended by it", o, asked)
		}
	})
}

// REQ-DEADLINE-OUTCOME-001.C1: a one-off target's occurrence is recorded met,
// missed or stopped in the closed loop, judged at the decision the program
// counts the deadline in. A one-off is not closed by its deadline: it stays
// live until it is reached, withdrawn, stopped or its session ends, and the
// household's stop ends it at the stop's own decision.
//   - Positive: a target reached before its deadline is met with when it was
//     reached; a target still short several steps after its deadline and then
//     withdrawn is missed with the shortfall at the deadline; a stop several
//     steps before the deadline is stopped, naming the stop and ended by it.
//   - Near-miss: a target reached one step after the deadline is missed with the
//     shortfall at the deadline and when it was then reached; a target withdrawn
//     a step before the deadline is missed with the shortfall at that step; a
//     stop at the deadline's instant or a step after it is an ordinary miss; a
//     target one step beyond what the stop holds is stopped.
//   - Boundary: a target reached at the deadline's own decision is met, and one
//     reached a step before is met at that step; a stop one decision before the
//     deadline is stopped with the shortfall at the stop; a target withdrawn at
//     the deadline's own decision is missed with the shortfall there; a target
//     reached at the decision the stop is asked at is met.
func TestAOneOffTargetsRecordIsJudgedThroughTheLoopAtItsMetMissedAndStopCases(t *testing.T) {
	t.Parallel()
	const target = 100000.0
	// newRig is a rig whose load has begun, and is then asked for wh by the
	// deadline, half an hour after the rig's epoch.
	deadlineOf := func(r *rs.Rig) time.Time { return r.Epoch().Add(30 * time.Minute) }
	newRig := func(t *testing.T, wh float64) *rs.Rig {
		t.Helper()
		r := rs.New(t, rs.Setup{Load: rs.LoadModel{EnergyMeter: true}})
		r.Cap(dlCapW)
		r.Run(5 * time.Minute)
		if err := r.RequestTarget(wh, deadlineOf(r)); err != nil {
			t.Fatal(err)
		}
		return r
	}
	probe := newRig(t, target)
	step := decisionStep(t, probe)
	dl := deadlineOf(probe)
	runTo(probe, step, dl.Add(4*step))
	// deliveredAt is the energy the program counts delivered at the decision at t
	// while the load draws without a break.
	deliveredAt := func(at time.Time) float64 {
		p, ok := progressAt(probe, at)
		if !ok {
			t.Fatalf("the probe took no decision at %v", at)
		}
		return p.DeliveredWh
	}
	stepWh := dlCapW * step.Hours()
	if d := deliveredAt(dl) - deliveredAt(dl.Add(-step)); !wi(d, stepWh, 1e-6) {
		t.Fatalf("the load delivers %v Wh a step, want %v Wh", d, stepWh)
	}
	atDl := deliveredAt(dl)
	one := func(t *testing.T, r *rs.Rig) rs.Outcome {
		t.Helper()
		got := r.Outcomes()
		if len(got) != 1 {
			t.Fatalf("outcomes %+v, want one", got)
		}
		return got[0]
	}
	wantMet := func(t *testing.T, o rs.Outcome, reached time.Time) {
		t.Helper()
		if !o.Met || o.Stopped || o.ShortfallWh != 0 || !o.ReachedAt.Equal(reached) || !strings.HasPrefix(o.Words, "Met.") {
			t.Fatalf("outcome %+v, want met, reached at %v", o, reached)
		}
	}
	wantMissed := func(t *testing.T, o rs.Outcome, short float64) {
		t.Helper()
		if o.Met || o.Stopped || !o.StoppedAt.IsZero() || !strings.HasPrefix(o.Words, "Missed.") || !wi(o.ShortfallWh, short, 1e-6) {
			t.Fatalf("outcome %+v, want missed, not stopped, short %v Wh", o, short)
		}
	}
	wantStopped := func(t *testing.T, o rs.Outcome, wh float64, at time.Time) {
		t.Helper()
		want := math.Round((wh-deliveredAt(at))/100) * 100
		if o.Met || !o.Stopped || o.Cause != "" || !strings.HasPrefix(o.Words, "Stopped.") || strings.Contains(o.Words, "Missed") ||
			!wi(o.ShortfallWh, want, 1e-6) || !o.ReachedAt.IsZero() ||
			!o.StoppedAt.Equal(at) || !o.EndedAt.Equal(o.StoppedAt) || o.EndedBy != "the household's stop" {
			t.Fatalf("outcome %+v, want stopped at %v, ended there by the household's stop, short %v Wh at the stop (0.1 kWh)", o, at, want)
		}
	}
	// withdrawnAt runs a rig asked for wh to the time at, withdraws its target
	// and lets the decisions after it pass.
	withdrawnAt := func(t *testing.T, wh float64, at time.Time) *rs.Rig {
		t.Helper()
		r := newRig(t, wh)
		runTo(r, step, at)
		if err := r.WithdrawTarget(); err != nil {
			t.Fatal(err)
		}
		runTo(r, step, at.Add(3*step))
		return r
	}
	// stoppedAt runs a rig asked for wh to the time at and asks the stop, held on.
	stoppedAt := func(t *testing.T, wh float64, at time.Time) *rs.Rig {
		t.Helper()
		r := newRig(t, wh)
		runTo(r, step, at)
		if err := r.AskStop(); err != nil {
			t.Fatal(err)
		}
		runTo(r, step, at.Add(3*step))
		return r
	}
	// reached runs a rig asked for wh to the deadline's decision and past it.
	reached := func(t *testing.T, wh float64) *rs.Rig {
		t.Helper()
		r := newRig(t, wh)
		runTo(r, step, dl.Add(3*step))
		return r
	}

	t.Run("positive: reached before the deadline is met, with when", func(t *testing.T) {
		at := dl.Add(-5 * step)
		wantMet(t, one(t, reached(t, deliveredAt(at)-stepWh/2)), at)
	})
	t.Run("boundary: reached at the deadline's own decision is met", func(t *testing.T) {
		wantMet(t, one(t, reached(t, atDl-stepWh/2)), dl)
	})
	t.Run("boundary: reached a step before the deadline is met at that step", func(t *testing.T) {
		wantMet(t, one(t, reached(t, atDl-stepWh-stepWh/2)), dl.Add(-step))
	})
	t.Run("near-miss: reached one step after the deadline is missed, with the shortfall and when", func(t *testing.T) {
		wh := atDl + stepWh/2
		o := one(t, reached(t, wh))
		wantMissed(t, o, wh-atDl)
		if !o.ReachedAt.Equal(dl.Add(step)) {
			t.Errorf("outcome %+v, want the target reached a step after the deadline at %v", o, dl.Add(step))
		}
	})
	t.Run("positive: short several steps after the deadline and then withdrawn is missed, with the shortfall at the deadline", func(t *testing.T) {
		r := withdrawnAt(t, target, dl.Add(3*step))
		o := one(t, r)
		wantMissed(t, o, target-atDl)
		if !o.ReachedAt.IsZero() {
			t.Errorf("outcome %+v, want the target never reached", o)
		}
	})
	t.Run("boundary: withdrawn at the deadline's own decision is missed, with the shortfall there", func(t *testing.T) {
		o := one(t, withdrawnAt(t, target, dl))
		wantMissed(t, o, target-atDl)
	})
	t.Run("near-miss: withdrawn a step before the deadline is missed, with the shortfall at that step", func(t *testing.T) {
		o := one(t, withdrawnAt(t, target, dl.Add(-step)))
		wantMissed(t, o, target-deliveredAt(dl.Add(-step)))
	})
	t.Run("near-miss: short with the deadline not yet passed leaves no record", func(t *testing.T) {
		r := newRig(t, target)
		runTo(r, step, dl.Add(-step))
		if got := r.Outcomes(); len(got) != 0 {
			t.Fatalf("outcomes %+v a step before the deadline, want none", got)
		}
		runTo(r, step, dl.Add(3*step))
		if got := r.Outcomes(); len(got) != 0 {
			t.Fatalf("outcomes %+v after the deadline with the target live, want none: a one-off is not closed by its deadline", got)
		}
	})
	t.Run("positive: a stop several steps before the deadline is stopped, naming the stop", func(t *testing.T) {
		at := dl.Add(-5 * step)
		wantStopped(t, one(t, stoppedAt(t, target, at)), target, at)
	})
	t.Run("boundary: a stop one decision before the deadline is stopped, with the shortfall at the stop", func(t *testing.T) {
		at := dl.Add(-step)
		wantStopped(t, one(t, stoppedAt(t, target, at)), target, at)
	})
	t.Run("near-miss: a stop at the deadline's instant or a step after it is an ordinary miss", func(t *testing.T) {
		for _, at := range []time.Time{dl, dl.Add(step)} {
			wantMissed(t, one(t, stoppedAt(t, target, at)), target-atDl)
		}
	})
	t.Run("boundary: a target reached at the decision the stop is asked at is met", func(t *testing.T) {
		at := dl.Add(-5 * step)
		wantMet(t, one(t, stoppedAt(t, deliveredAt(at)-stepWh/2, at)), at)
	})
	t.Run("near-miss: a target one step beyond what the stop holds is stopped", func(t *testing.T) {
		at := dl.Add(-5 * step)
		wh := deliveredAt(at) + stepWh/2
		wantStopped(t, one(t, stoppedAt(t, wh, at)), wh, at)
	})
	t.Run("positive: a target reached before the stop arrives stays met", func(t *testing.T) {
		reachedAt := dl.Add(-8 * step)
		r := newRig(t, deliveredAt(reachedAt)-stepWh/2)
		runTo(r, step, dl.Add(-3*step))
		if err := r.AskStop(); err != nil {
			t.Fatal(err)
		}
		runTo(r, step, dl.Add(3*step))
		wantMet(t, one(t, r), reachedAt)
	})
}

// OBL-OBJECTIVE-001.C4: a deadline target reached by its deadline when
// achievable. The draw is bounded by the load's configured hard limit alone:
// the simulated load takes whatever it is commanded, and the one-off target is
// asked from zero surplus, so the load draws from the grid at the limit from
// the decision after the request. One step is one decision step's energy at
// that limit.
//   - Positive: a target the limit lets the load reach several steps before the
//     deadline is met at that step.
//   - Near-miss: a target one step beyond what the limit allows by the deadline
//     is missed, reached a step after it.
//   - Boundary: a target exactly what the limit allows by the deadline's own
//     decision is met there, and one a step before it is met at that step.
func TestADeadlineTargetExactlyReachableWithinTheLimitIsMetAndAStepBeyondIsMissed(t *testing.T) {
	setup := rs.Setup{LoadHardLimitA: "16", Load: rs.LoadModel{EnergyMeter: true}}
	newRig := func(t *testing.T, wh float64) *rs.Rig {
		t.Helper()
		r := rs.New(t, setup)
		r.Run(5 * time.Minute)
		if err := r.RequestTarget(wh, r.Epoch().Add(30*time.Minute)); err != nil {
			t.Fatal(err)
		}
		return r
	}
	probe := newRig(t, 1e6)
	limitW := probe.Params().MaxW
	if limitW >= rs.New(t, rs.Setup{}).Params().MaxW {
		t.Fatalf("the load's limit %v W is not below the template's: the scenario's premise is the configured limit, not the simulator's", limitW)
	}
	dl := probe.Epoch().Add(30 * time.Minute)
	probe.Run(time.Minute)
	step := decisionStep(t, probe)
	runTo(probe, step, dl.Add(2*step))
	stepWh := limitW * step.Hours()
	at := func(when time.Time) float64 {
		p, ok := progressAt(probe, when)
		if !ok {
			t.Fatalf("the probe took no decision at %v", when)
		}
		return p.DeliveredWh
	}
	if d := at(dl) - at(dl.Add(-step)); !wi(d, stepWh, 1e-6) {
		t.Fatalf("the load delivers %v Wh a step, want %v Wh at its limit of %v W", d, stepWh, limitW)
	}
	judge := func(t *testing.T, wh float64) rs.Outcome {
		t.Helper()
		r := newRig(t, wh)
		runTo(r, step, dl.Add(3*step))
		got := r.Outcomes()
		if len(got) != 1 {
			t.Fatalf("outcomes %+v, want one", got)
		}
		return got[0]
	}
	t.Run("positive: a target the limit allows several steps early is met at that step", func(t *testing.T) {
		when := dl.Add(-5 * step)
		o := judge(t, at(when))
		if !o.Met || !o.ReachedAt.Equal(when) || o.ShortfallWh != 0 {
			t.Errorf("outcome %+v, want met, reached at %v", o, when)
		}
	})
	t.Run("boundary: a target exactly what the limit allows by the deadline's own decision is met there", func(t *testing.T) {
		o := judge(t, at(dl))
		if !o.Met || !o.ReachedAt.Equal(dl) || o.ShortfallWh != 0 {
			t.Errorf("outcome %+v, want met, reached at the deadline %v", o, dl)
		}
	})
	t.Run("boundary: a target one step less is met a step before", func(t *testing.T) {
		o := judge(t, at(dl.Add(-step)))
		if !o.Met || !o.ReachedAt.Equal(dl.Add(-step)) {
			t.Errorf("outcome %+v, want met, reached at %v", o, dl.Add(-step))
		}
	})
	t.Run("near-miss: a target one step beyond what the limit allows by the deadline is missed", func(t *testing.T) {
		o := judge(t, at(dl)+stepWh)
		if o.Met || !o.ReachedAt.Equal(dl.Add(step)) || !wi(o.ShortfallWh, stepWh, 1e-6) {
			t.Errorf("outcome %+v, want missed by a step's %v Wh, reached a step after the deadline at %v", o, stepWh, dl.Add(step))
		}
	})
}
