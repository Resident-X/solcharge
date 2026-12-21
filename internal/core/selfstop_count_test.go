package core_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
)

// flapRig is a load with a declared minimum off time of one minute, a retry
// count that never runs out here, three self-stops within an hour counted as a
// load that keeps stopping, and a guaranteed draw entitling it. It runs, stops
// by itself and is restarted, each at its own time.
type flapRig struct {
	t     *testing.T
	cfg   core.Config
	chk   *safetycheck.Check
	st    core.State
	d     core.Decision
	at    time.Duration
	stops []time.Duration // when each self-stop was first found
	// satisfied makes each stop one the load reports as a finished cycle.
	satisfied bool
}

func newFlap(t *testing.T, reportsSatisfied bool) *flapRig {
	cfg := retrying()
	cfg.RetryCount = 10
	cfg.SelfStopCount, cfg.SelfStopPeriod, cfg.ReportsSatisfied = 3, time.Hour, reportsSatisfied
	cfg.Load.Protections = protect.Declared{MinOff: time.Minute}
	c, st := running(t, cfg.Load.FloorW)
	r := &flapRig{t: t, cfg: cfg, chk: c, st: st}
	for range 8 {
		r.tick(true) // seen running
	}
	return r
}

// tick takes one decision five seconds on, the load running or stopped.
func (r *flapRig) tick(runs bool) core.Decision {
	r.at += 5 * time.Second
	now := coretest.At(r.at)
	w := 0.0
	if runs {
		w = r.cfg.Load.FloorW
	}
	in := entitled(now, w)
	in.RunState = protect.Stopped
	if runs {
		in.RunState = protect.Running
	} else if r.satisfied {
		in.Satisfied = true
	}
	r.d, r.st = r.chk.Decide(r.cfg, in, r.st, now)
	return r.d
}

// selfStop stops the load by itself and runs time on until it is restarted,
// then has it follow the restart; it returns the decision on which the
// self-stop was found.
func (r *flapRig) selfStop() core.Decision {
	found := r.tick(false)
	r.stops = append(r.stops, r.at)
	for i := 0; i < 400 && !r.d.Resume; i++ {
		r.tick(false)
	}
	if !r.d.Resume {
		r.t.Fatalf("the load stopped by itself at %v was not restarted", r.stops[len(r.stops)-1])
	}
	for range 8 {
		r.tick(true)
	}
	return found
}

// REQ-SELF-STOPPED-LOAD-001.C3: a load that stops by itself the configured
// number of times within the configured period, and whose own report tells a
// finished cycle from a trip, is a load that keeps stopping, raised at the last
// self-stop that reaches the number and not one before. The decision that finds
// the last self-stop names it; the earlier ones do not.
func TestALoadThatKeepsStoppingIsFoundAtTheSelfStopThatReachesTheNumber(t *testing.T) {
	r := newFlap(t, true)
	for i := 1; i <= 3; i++ {
		d := r.selfStop()
		if want := i == 3; d.Conditions.KeepsStopping != want {
			t.Fatalf("on finding self-stop %d: keeps stopping %v, want %v", i, d.Conditions.KeepsStopping, want)
		}
		if !d.StoppedByItself {
			t.Errorf("self-stop %d: %+v, want it shown as stopped by itself", i, d)
		}
	}
}

// REQ-SELF-STOPPED-LOAD-001.C3: a load that reports itself satisfied as it stops
// is a finished cycle, never a self-stop counted, and a load whose own report
// cannot tell a finished cycle from a trip raises no alert condition, however
// often it stops; it is still shown as having stopped by itself, with when it
// is restarted.
func TestSatisfiedAndUntellableLoadsRaiseNoKeepsStopping(t *testing.T) {
	t.Run("satisfied", func(t *testing.T) {
		r := newFlap(t, true)
		r.satisfied = true
		for range 4 {
			r.tick(false)
			if r.d.Conditions.KeepsStopping || r.d.StoppedByItself || len(r.st.SelfStops) != 0 {
				t.Fatalf("a satisfied load: %+v, self-stops %v, want none", r.d, r.st.SelfStops)
			}
		}
	})
	t.Run("no satisfied report", func(t *testing.T) {
		r := newFlap(t, false)
		for i := 1; i <= 4; i++ {
			d := r.selfStop()
			if d.Conditions.KeepsStopping {
				t.Fatalf("self-stop %d: keeps stopping raised for a load that cannot tell a finished cycle from a trip", i)
			}
			if !d.StoppedByItself || !strings.HasPrefix(d.Reason, "The load stopped by itself. ") {
				t.Fatalf("self-stop %d: reason %q, want it said the load stopped by itself", i, d.Reason)
			}
			if !strings.Contains(d.Reason, "restarted no earlier than") && !strings.Contains(d.Reason, "minimum off time") {
				t.Errorf("self-stop %d: reason %q, want when it is restarted", i, d.Reason)
			}
		}
	})
}

// REQ-SELF-STOPPED-LOAD-001.C3: a self-stop is counted for the configured
// period, exactly: at the period's end it falls outside, and the condition
// clears at the decision where it does, not one before. The step under the
// period still counts it.
func TestASelfStopFallsOutOfTheCountAtTheEndOfThePeriod(t *testing.T) {
	r := newFlap(t, true)
	for range 3 {
		r.selfStop()
	}
	first := r.stops[0]
	if !r.d.Conditions.KeepsStopping {
		t.Fatalf("setup: %+v", r.d)
	}
	for r.at < first+time.Hour-5*time.Second {
		r.tick(true)
	}
	if !r.d.Conditions.KeepsStopping {
		t.Errorf("at %v, one step under the period after the first self-stop: cleared", r.at-first)
	}
	if r.tick(true); r.at != first+time.Hour || r.d.Conditions.KeepsStopping {
		t.Errorf("at %v, the period after the first self-stop: %+v, want it outside the count", r.at-first, r.d.Conditions)
	}
}
