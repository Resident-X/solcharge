package reqscenario_test

import (
	"fmt"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// unpairedOffsets are the offsets of the load's own meter against the site's,
// one of them the half second the failing walk showed.
var unpairedOffsets = []time.Duration{0, 500 * time.Millisecond, time.Second, 1500 * time.Millisecond}

// unpairedSetup is a setup whose site meter delivers every six seconds and
// whose load is measured every two seconds, offset from the site's, so that
// the site and load measurements pair only on some decisions.
func unpairedSetup(base rs.Setup, offset time.Duration) rs.Setup {
	base.MeterEvery = 6 * time.Second
	base.Load.MeterEvery = 2 * time.Second
	base.Load.MeterOffset = offset
	return base
}

// REQ-SELF-STOPPED-LOAD-001.C2, JRN-OUTAGE-001.C2: when the site and load
// measurements pair only on alternate decisions, a load that leaves and does
// not follow its resume is alerted exactly a retry interval after the resume:
// the decisions that hold for an unpaired measurement send nothing and leave
// the timing where the resume put it (positive and boundary: the alert is
// shown at the bound; near-miss: not at the decision before it).
func TestAnUnresponsiveLoadIsAlertedAtTheBoundOnUnpairedMeasurements(t *testing.T) {
	for _, k := range loadKinds {
		for _, off := range unpairedOffsets {
			t.Run(fmt.Sprintf("%s/offset-%v", k.name, off), func(t *testing.T) {
				r := runningOnSurplus(t, unpairedSetup(k.setup, off))
				p := r.Params()
				at := leaves(r)
				r.Run(4 * p.RetryInterval)
				resumes := since(r, r.Resumes())
				if len(resumes) != p.RetryCount || resumes[0] < at {
					t.Fatalf("resumes at %v after leaving at %v, want exactly %d", resumes, at, p.RetryCount)
				}
				want := resumes[len(resumes)-1] + p.RetryInterval
				alert, ok := shownAt(r, at, "not-responding")
				if !ok || alert != want {
					t.Errorf("alerted at %v (%v), want exactly the retry interval after the last resume, %v", alert, ok, want)
				}
				notShownBefore(t, r, at, want)
			})
		}
	}
}

// stalls makes a running load stop drawing while it goes on reporting running,
// the way a device that is on but not working does, and returns when.
func stalls(r *rs.Rig) time.Duration {
	at := r.Elapsed()
	r.Stall(true)
	return at
}

// stalledThenResumed returns a rig whose load stalled, was resumed once and followed that
// resume at once: its one retry is spent, its session goes on, and the time of
// its last resume is the second return.
func stalledThenResumed(t *testing.T, s rs.Setup) (*rs.Rig, time.Duration) {
	t.Helper()
	r := runningOnSurplus(t, s)
	p := r.Params()
	r.Stall(true)
	for i := 0; len(r.Resumes()) < p.RetryCount; i++ {
		if i > int(2*p.RetryInterval/decisionEvery) {
			t.Fatalf("the stalled load was never resumed")
		}
		r.Run(decisionEvery)
	}
	last := since(r, r.Resumes())[p.RetryCount-1]
	r.Stall(false)
	r.Run(decisionEvery * 4)
	if r.DrawW() == 0 {
		t.Fatal("the load did not follow its resume")
	}
	return r, last
}

// REQ-SELF-STOPPED-LOAD-001.C2: a load with sessions whose only retry was
// spent earlier in its session, and which later reports running without
// following its command, is alerted once it is judged to have left and a retry
// interval has passed since its last resume, and is sent no further resume.
// Inside the interval after the last resume the alert is shown exactly at the
// end of the interval (boundary), not at the decision before (near-miss);
// after it, at the first decision the load is judged to have left (positive).
func TestASecondStopInASessionIsAlertedAtTheBoundSinceTheLastResume(t *testing.T) {
	for _, k := range loadKinds {
		for _, off := range append([]time.Duration{-1}, unpairedOffsets...) {
			for _, inside := range []bool{true, false} {
				name := fmt.Sprintf("%s/offset-%v", k.name, off)
				if off < 0 {
					name = k.name + "/paired"
				}
				if inside {
					name += "/inside-the-interval"
				} else {
					name += "/after-the-interval"
				}
				t.Run(name, func(t *testing.T) {
					s := k.setup
					if off >= 0 {
						s = unpairedSetup(s, off)
					}
					r, last := stalledThenResumed(t, s)
					p := r.Params()
					if inside {
						r.Run(last + p.RetryInterval - time.Minute - r.Elapsed())
					} else {
						r.Run(last + p.RetryInterval + time.Minute - r.Elapsed())
					}
					again := stalls(r)
					r.Run(3 * p.RetryInterval)
					if got := len(r.Resumes()); got != p.RetryCount {
						t.Errorf("%d resumes after the second stop, want the %d it had", got, p.RetryCount)
					}
					alert, ok := shownAt(r, again, "not-responding")
					if !ok {
						t.Fatalf("a second stop in the session, its retry spent, was never alerted")
					}
					if inside {
						if want := last + p.RetryInterval; alert != want {
							t.Errorf("alerted at %v, want exactly the retry interval after the last resume %v, %v", alert, last, want)
						}
						notShownBefore(t, r, again, alert)
					} else if alert > again+p.ResponseTime+3*decisionEvery {
						t.Errorf("alerted at %v, long after the load stopped at %v and was judged to have left", alert, again)
					}
				})
			}
		}
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2: a new session restores the retry: a load that
// has spent its retry, then leaves the session (unavailable for longer than a
// session lasts) and returns, is resumed again when it stalls again, and is
// alerted a retry interval after that resume, not at once.
func TestANewSessionRestoresTheRetryOfAStalledLoad(t *testing.T) {
	for _, k := range loadKinds {
		t.Run(k.name, func(t *testing.T) {
			r, _ := stalledThenResumed(t, unpairedSetup(k.setup, 500*time.Millisecond))
			p := r.Params()
			r.Plug(false)
			r.Run(time.Minute)
			r.Plug(true)
			r.Run(10 * time.Minute)
			if r.DrawW() == 0 {
				t.Fatal("the load did not start again in its new session")
			}
			before := len(r.Resumes())
			again := stalls(r)
			r.Run(4 * p.RetryInterval)
			resumes := since(r, r.Resumes())
			if len(resumes) != before+p.RetryCount || resumes[len(resumes)-1] < again {
				t.Fatalf("resumes %v, want %d more in the new session after the stall at %v", resumes, p.RetryCount, again)
			}
			alert, ok := shownAt(r, again, "not-responding")
			if want := resumes[len(resumes)-1] + p.RetryInterval; !ok || alert != want {
				t.Errorf("alerted at %v (%v), want a retry interval after the new session's resume, %v", alert, ok, want)
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2: a decision that sends no new command leaves the
// timing where the last command or resume put it, however many decisions hold
// for an unpaired measurement in between: the alert falls due at the same
// distance from the last resume whatever the offset of the load's meter, and
// no command is sent in the last stretch before it.
func TestHoldsForAnUnpairedMeasurementDoNotMoveTheAlertBound(t *testing.T) {
	for _, k := range loadKinds {
		t.Run(k.name, func(t *testing.T) {
			var first time.Duration
			for i, off := range unpairedOffsets {
				r := runningOnSurplus(t, unpairedSetup(k.setup, off))
				p := r.Params()
				at := leaves(r)
				r.Run(4 * p.RetryInterval)
				resumes := since(r, r.Resumes())
				if len(resumes) != p.RetryCount {
					t.Fatalf("offset %v: resumes at %v, want %d", off, resumes, p.RetryCount)
				}
				alert, ok := shownAt(r, at, "not-responding")
				if !ok {
					t.Fatalf("offset %v: never alerted", off)
				}
				for _, c := range r.Changes() {
					if cat := c.At.Sub(r.Epoch()); cat > alert-p.RetryInterval/2 && cat < alert {
						t.Errorf("offset %v: a command %v W was sent at %v, in the half interval before the alert %v", off, c.W, cat, alert)
					}
				}
				span := alert - resumes[len(resumes)-1]
				if i == 0 {
					first = span
				}
				if span != first || span != p.RetryInterval {
					t.Errorf("offset %v: alert %v after the resume, want the retry interval %v at every offset (%v at offset %v)", off, span, p.RetryInterval, first, unpairedOffsets[0])
				}
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2: a changed command restarts the response time
// once: a load whose command was lowered shortly before the alert falls due,
// and which stalls then, is judged to have left only once a measurement of its
// draw taken after the response time of that change has arrived. A change made
// well before the bound leaves the alert at the bound (positive); one made
// less than the response time before it holds the alert until a reading taken
// after the response time has come, and not before (near-miss and boundary).
// The load of the continuous kind is the one with levels to change.
func TestAChangedCommandRestartsTheResponseTimeOnce(t *testing.T) {
	// the load measured at every report as well, where a reading is taken at
	// exactly the response time after the change and does not yet count
	t.Run("paired", func(t *testing.T) { changedCommandRestartsTheResponseTime(t, rs.Setup{}) })
	t.Run("unpaired", func(t *testing.T) {
		changedCommandRestartsTheResponseTime(t, unpairedSetup(rs.Setup{}, 500*time.Millisecond))
	})
}

func changedCommandRestartsTheResponseTime(t *testing.T, setup rs.Setup) {
	// probe: how long after the surplus falls the command is lowered
	probe, last := stalledThenResumed(t, setup)
	pp := probe.Params()
	probe.Run(last + pp.RetryInterval/2 - probe.Elapsed())
	n, set := len(probe.Changes()), probe.Elapsed()
	probe.SetSurplus(1500)
	for len(probe.Changes()) == n {
		if probe.Elapsed()-set > 5*time.Minute {
			t.Fatal("the command was never lowered for the lower surplus")
		}
		probe.Run(100 * time.Millisecond)
	}
	lag := probe.Changes()[n].At.Sub(probe.Epoch()) - set
	for _, c := range []struct {
		name   string
		before func(resp time.Duration) time.Duration // the change, this long before the bound
	}{
		{"change-well-before-the-bound", func(resp time.Duration) time.Duration { return 3 * resp }},
		{"change-within-the-response-time-before-the-bound", func(resp time.Duration) time.Duration { return resp / 2 }},
		{"change-one-response-time-before-the-bound", func(resp time.Duration) time.Duration { return resp }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, last := stalledThenResumed(t, setup)
			p := r.Params()
			bound := last + p.RetryInterval
			r.Run(bound - c.before(p.ResponseTime) - lag - r.Elapsed())
			n := len(r.Changes())
			r.SetSurplus(1500)
			for len(r.Changes()) == n {
				if r.Elapsed() > bound {
					t.Fatal("the command was not lowered before the bound")
				}
				r.Run(100 * time.Millisecond)
			}
			changed := r.Changes()[n].At.Sub(r.Epoch())
			again := stalls(r)
			r.Run(3 * p.RetryInterval)
			alert, ok := shownAt(r, again, "not-responding")
			if !ok {
				t.Fatalf("never alerted")
			}
			ready := changed + p.ResponseTime // a reading taken after this shows the response
			if alert <= ready {
				t.Errorf("alerted at %v, not after the response time of the change at %v (%v)", alert, changed, ready)
			}
			if alert < bound {
				t.Errorf("alerted at %v, before the bound %v", alert, bound)
			}
			if ready+3*decisionEvery < bound {
				if alert != bound {
					t.Errorf("alerted at %v, want exactly the bound %v for a change made well before it (at %v)", alert, bound, changed)
				}
			} else if alert > max(bound, ready)+3*decisionEvery {
				t.Errorf("alerted at %v, long after the bound %v and the response time of the change %v", alert, bound, ready)
			}
		})
	}
}
