package loop_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/plain"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// stoppedPolicy is a demand to reach 8.28 kWh by 18:00 on Mondays, which the
// load cannot reach from the deadline's decision on (t0 is 11:00 local).
const stoppedPolicy = `  demands:
    - name: by evening
      load: car
      days: [mon]
      from: "09:00"
      until: "20:00"
      target_kwh: 8.28
      deadline: "18:00"
`

const deadlineOffset = 7 * time.Hour // 18:00 local

func stoppedDeadlineRig(t *testing.T, start time.Time) (*rig, *views) {
	t.Helper()
	v := &views{}
	r := newRigAt(t, start, windowText(stoppedPolicy), load.Passes{"car": true}, nil, func(o *loop.Options) {
		o.StateDir, o.WriteInterval, o.MaxUnaccounted, o.MaxSessions = t.TempDir(), time.Minute, 4, 3
		o.Observe, o.MaxAlerts = v.set, 5
	})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(0))
	t.Cleanup(r.loop.Stop)
	return r, v
}

// REQ-HA-ALERTS-001.C1, OBL-USABILITY-001.C1: the alert for a deadline demand
// short of its target reads that the deadline will be missed before the
// deadline and that it was missed from the deadline on, in plain words naming
// the load.
//   - Near-miss: one second before the deadline, the same shortfall reads as
//     expected to be missed.
//   - Boundary: at the deadline's own decision and one second after, it reads
//     missed.
func TestTheAlertForAPassedDeadlineReadsThatItWasMissed(t *testing.T) {
	for _, c := range []struct {
		name   string
		offset time.Duration
		want   string
	}{
		{"one second before the deadline", deadlineOffset - time.Second, "car will miss its 18:00 deadline today."},
		{"at the deadline", deadlineOffset, "car missed its 18:00 deadline today."},
		{"one second after the deadline", deadlineOffset + time.Second, "car missed its 18:00 deadline today."},
	} {
		t.Run(c.name, func(t *testing.T) {
			start := t0.Add(c.offset)
			r, v := stoppedDeadlineRig(t, start)
			r.start()
			l, ok := v.car(start)
			if !ok {
				t.Fatal("no first decision")
			}
			if len(l.Alerts) != 1 || l.Alerts[0].Kind != loop.AlertDeadline || l.Alerts[0].Words != c.want {
				t.Fatalf("alerts %+v, want one deadline alert reading %q", l.Alerts, c.want)
			}
			for _, f := range plain.Faults(l.Alerts[0].Words) {
				t.Errorf("the alert %q has %s", l.Alerts[0].Words, f)
			}
		})
	}
}

// JRN-UNATTENDED-DAY-001.C4, REQ-DEADLINE-OUTCOME-001.C1: a load the household
// stopped, and whose stop still holds at and after the deadline with the target
// short, is not shown as overdue and raises no alert that the deadline was
// missed. A stop withdrawn before the deadline is the near-miss: the same load
// is overdue and alerted as an ordinary miss.
func TestAStoppedLoadPastItsDeadlineIsNotOverdueAndNotAlerted(t *testing.T) {
	start := t0.Add(deadlineOffset - 30*time.Second)
	t.Run("stop in force at and after the deadline", func(t *testing.T) {
		r, v := stoppedDeadlineRig(t, start)
		r.start()
		if err := r.loop.Request("car", request.Request{Kind: request.Stop}); err != nil {
			t.Fatal(err)
		}
		for _, d := range []time.Duration{time.Minute, 9 * time.Minute} {
			r.tick(d)
			l, ok := v.car(v.last().At)
			if !ok || !l.Progress.Stopped || l.Progress.Overdue || slices.Contains(kinds(l.Alerts), loop.AlertDeadline) {
				t.Fatalf("past the deadline with the stop held: overdue %v, stopped %v, alerts %+v, want stopped, not overdue and no deadline alert",
					l.Progress.Overdue, l.Progress.Stopped, l.Alerts)
			}
		}
	})
	t.Run("stop taken up after the deadline, then withdrawn", func(t *testing.T) {
		r, v := stoppedDeadlineRig(t, start)
		r.start()
		r.tick(time.Minute) // the deadline is judged missed
		l, ok := v.car(v.last().At)
		if !ok || !l.Progress.Overdue || !slices.Contains(kinds(l.Alerts), loop.AlertDeadline) {
			t.Fatalf("before the stop: overdue %v, alerts %+v, want overdue and alerted", l.Progress.Overdue, l.Alerts)
		}
		if err := r.loop.Request("car", request.Request{Kind: request.Stop}); err != nil {
			t.Fatal(err)
		}
		r.tick(time.Minute)
		l, ok = v.car(v.last().At)
		if !ok || !l.Progress.Stopped || l.Progress.Overdue || slices.Contains(kinds(l.Alerts), loop.AlertDeadline) {
			t.Fatalf("stop after the deadline: overdue %v, stopped %v, alerts %+v, want stopped, not overdue, no deadline alert",
				l.Progress.Overdue, l.Progress.Stopped, l.Alerts)
		}
		if err := r.loop.Withdraw("car", request.Stop); err != nil {
			t.Fatal(err)
		}
		r.tick(time.Minute)
		l, ok = v.car(v.last().At)
		if !ok || l.Progress.Stopped || !l.Progress.Overdue || !slices.Contains(kinds(l.Alerts), loop.AlertDeadline) {
			t.Fatalf("stop withdrawn: overdue %v, stopped %v, alerts %+v, want overdue and alerted again", l.Progress.Overdue, l.Progress.Stopped, l.Alerts)
		}
	})
	t.Run("near-miss: stop withdrawn before the deadline", func(t *testing.T) {
		r, v := stoppedDeadlineRig(t, start)
		r.start()
		if err := r.loop.Request("car", request.Request{Kind: request.Stop}); err != nil {
			t.Fatal(err)
		}
		if err := r.loop.Withdraw("car", request.Stop); err != nil {
			t.Fatal(err)
		}
		r.tick(time.Minute)
		l, ok := v.car(v.last().At)
		if !ok || l.Progress.Stopped || !l.Progress.Overdue || len(l.Alerts) == 0 ||
			!strings.Contains(l.Alerts[0].Words, "missed its 18:00 deadline") {
			t.Fatalf("overdue %v, stopped %v, alerts %+v, want an ordinary miss: overdue and alerted that the deadline was missed", l.Progress.Overdue, l.Progress.Stopped, l.Alerts)
		}
	})
}

// REQ-HA-ALERTS-001.C1: the near-miss of the missed wording is a target reached
// by the deadline: at the deadline's own decision the load is neither overdue
// nor alerted.
func TestNoDeadlineAlertAtTheDeadlineWithTheTargetReached(t *testing.T) {
	start := t0.Add(deadlineOffset - 30*time.Second)
	r, v := stoppedDeadlineRig(t, start)
	registerAt(r, 0)
	r.start()
	registerAt(r, 8300)
	r.tick(time.Minute)
	l, ok := v.car(v.last().At)
	if !ok || l.Progress.Overdue || slices.Contains(kinds(l.Alerts), loop.AlertDeadline) {
		t.Fatalf("target reached at the deadline: overdue %v, alerts %+v, want neither", l.Progress.Overdue, l.Alerts)
	}
}
