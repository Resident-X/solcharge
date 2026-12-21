package core_test

import (
	"fmt"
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
	// mod, where set, changes each input after the standard ones; k counts the
	// ticks since the cycle began; alerted is whether any decision raised the
	// keeps-stopping condition.
	mod     func(k int, in *core.Inputs)
	k       int
	alerted bool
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
	if r.mod != nil {
		r.mod(r.k, &in)
	}
	r.k++
	r.d, r.st = r.chk.Decide(r.cfg, in, r.st, now)
	r.alerted = r.alerted || r.d.Conditions.KeepsStopping
	return r.d
}

// selfStop stops the load by itself and runs time on until it is restarted,
// then has it follow the restart; it returns the decision on which the
// self-stop was found.
func (r *flapRig) selfStop() core.Decision {
	r.tick(false)
	r.stops = append(r.stops, r.at)
	// A self-stop counts toward the alert once it has stood for one decision
	// (REQ-SELF-STOPPED-LOAD-001.C3): the decision after the finding names it.
	found := r.tick(false)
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
// self-stop that reaches the number and not one before. The decision after the one
// that finds the last self-stop names it; the earlier ones do not.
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

// excluded runs one cycle of a stop that is no self-stop: the cause is applied
// from tick one of running (runMod) and on the stopped ticks (stopMod), as k
// counts them, then lifted until the load is restarted and follows.
func (r *flapRig) excluded(mod func(k int, in *core.Inputs)) {
	r.k = 0
	r.mod = mod
	r.tick(true)
	for range 3 {
		r.tick(false)
	}
	r.mod = nil
	for i := 0; i < 400 && !r.d.Resume; i++ {
		r.tick(false)
	}
	if !r.d.Resume {
		r.t.Fatal("the load was not restarted after an excluded stop")
	}
	for range 8 {
		r.tick(true)
	}
}

// REQ-SELF-STOPPED-LOAD-001.C3: a stop the system commanded, a fault, an
// unplug, and a stop reported satisfied one decision late are not self-stops to
// count: the configured number less one of them and one genuine self-stop raise
// nothing, and only the genuine one is counted.
func TestStopsThatAreNoSelfStopAreNotCountedTowardTheAlert(t *testing.T) {
	causes := map[string]func(k int, in *core.Inputs){
		"commanded stop": func(k int, in *core.Inputs) {
			if k < 4 {
				in.Request = core.Request{Kind: core.RequestStop}
			}
		},
		"fault":  func(k int, in *core.Inputs) { in.Fault = k > 0 && k < 4 },
		"unplug": func(k int, in *core.Inputs) { in.Available = !(k > 0 && k < 4) },
		// reported satisfied a decision after the stop, then no longer
		"satisfied after a tick's lag": func(k int, in *core.Inputs) { in.Satisfied = k == 2 || k == 3 },
	}
	for name, mod := range causes {
		t.Run(name, func(t *testing.T) {
			r := newFlap(t, true)
			for range r.cfg.SelfStopCount - 1 {
				r.excluded(mod)
			}
			if len(r.st.SelfStops) != 0 {
				t.Fatalf("%v counted as self-stops: %v", name, r.st.SelfStops)
			}
			r.selfStop()
			for range 3 {
				r.tick(true)
			}
			if r.alerted {
				t.Errorf("keeps stopping raised with %d stops that are no self-stop and one genuine", r.cfg.SelfStopCount-1)
			}
			if got := len(r.st.SelfStops); got != 1 {
				t.Errorf("%d self-stops counted (%v), want only the genuine one", got, r.st.SelfStops)
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C3: a satisfied report that arrives a decision after
// the stop withdraws the stop it would have counted, and the alert is not raised
// for it even at the decision that found it.
func TestALateSatisfiedReportWithdrawsTheStopItFinished(t *testing.T) {
	r := newFlap(t, true)
	r.cfg.SelfStopCount = 1
	r.mod = func(k int, in *core.Inputs) { in.Satisfied = k >= 1 }
	r.k = 0
	for range 4 {
		r.tick(false)
	}
	if r.alerted || len(r.st.SelfStops) != 0 {
		t.Errorf("alerted %v, self-stops %v, want a stop later reported satisfied not counted", r.alerted, r.st.SelfStops)
	}
}

// REQ-SELF-STOPPED-LOAD-001.C3, DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING: a
// self-stop counted before the link to the load is lost stands when the load
// returns reporting itself satisfied: the count is not withdrawn and the alert is
// raised at the configured number.
func TestASelfStopCountedBeforeALossStandsWhenTheLoadReturnsSatisfied(t *testing.T) {
	r := newFlap(t, true)
	r.cfg.SelfStopCount = 1
	r.mod = func(k int, in *core.Inputs) {
		switch {
		case k >= 1 && k <= 5:
			in.LastReport = time.Time{} // the link is lost for several ticks
		case k > 5:
			in.Satisfied = true // back, reporting a finished cycle
		}
	}
	r.k = 0
	for range 9 {
		r.tick(false)
	}
	if len(r.st.SelfStops) != 1 || !r.alerted {
		t.Errorf("self-stops %v, alerted %v, want the self-stop counted before the loss to stand and the alert raised", r.st.SelfStops, r.alerted)
	}
}

// OBL-SAFETY-001.C2, REQ-SELF-STOPPED-LOAD-001.C1,
// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING: a load that stopped by itself and
// is then found running again by itself, while the grid measurement is missing,
// is found running like any load found running: commanded no higher than its
// floor, which raises no draw, with its stop judged; the safety check, which
// judges the same commands, finds nothing to refuse.
func TestSelfStartedLoadIsHeldRunningWhileTheGridMeasurementIsMissing(t *testing.T) {
	r := newFlap(t, false)
	r.tick(false) // stops by itself: found
	r.tick(false)
	r.mod = func(_ int, in *core.Inputs) { in.Site.Grid = coretest.R(0, time.Time{}) } // no grid measurement
	for range 6 {
		d := r.tick(true)
		if d.Command.W() > r.cfg.Load.FloorW {
			t.Fatalf("the load that started by itself with no grid measurement is commanded above its floor: %+v", d)
		}
		if d.Command.W() == 0 && !d.Command.Keep() {
			t.Fatalf("the load that started by itself with no grid measurement is switched off, unjudged: %+v", d)
		}
	}
}

// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING, OBL-SAFETY-001.C6: a load that
// started by itself keeps its declared minimum on time whatever the state of
// site and draw data: a stop asked inside it is held, one at it is acted on.
func TestSelfStartedLoadKeepsItsMinimumOnTimeOnStaleData(t *testing.T) {
	const minOn = 10 * time.Minute
	rows := map[string]func(in *core.Inputs){
		"fresh":        func(*core.Inputs) {},
		"grid missing": func(in *core.Inputs) { in.Site.Grid = coretest.R(0, time.Time{}) },
		"draw stale":   func(in *core.Inputs) { in.LoadDraw.Received = in.LoadDraw.Received.Add(-time.Hour) },
	}
	for name, mod := range rows {
		for _, c := range []struct {
			at      time.Duration // the stop request, after the self-start
			stopped bool
		}{{time.Minute, false}, {minOn - 5*time.Second, false}, {minOn, true}} {
			t.Run(fmt.Sprintf("%s/%v", name, c.at), func(t *testing.T) {
				r := newFlap(t, true)
				r.cfg.Load.Protections = protect.Declared{MinOff: time.Minute, MinOn: minOn}
				r.tick(false)
				r.tick(false)
				r.mod = func(_ int, in *core.Inputs) { mod(in) }
				r.tick(true) // seen running again
				began := r.at
				r.at = began + c.at - 5*time.Second
				r.mod = func(_ int, in *core.Inputs) {
					mod(in)
					in.Request = core.Request{Kind: core.RequestStop}
				}
				d := r.tick(true)
				if off := d.Command.W() == 0 && !d.Command.Keep(); off != c.stopped {
					t.Fatalf("stop asked %v after the self-start: command %+v, want stopped %v", c.at, d.Command, c.stopped)
				}
			})
		}
	}
}
