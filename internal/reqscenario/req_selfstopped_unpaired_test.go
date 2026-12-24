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
	t.Parallel()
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
// after it, at the first decision strictly after the stall once the last
// command's response time has ended (positive), and not before it (near-miss).
func TestASecondStopInASessionIsAlertedAtTheBoundSinceTheLastResume(t *testing.T) {
	t.Parallel()
	for _, k := range loadKinds {
		for _, off := range append([]time.Duration{-1}, unpairedOffsets...) {
			for _, inside := range []bool{true, false} {
				for _, lowered := range []bool{false, true} {
					if lowered && (inside || k.name != "continuous") {
						continue // a changed command is shown after the interval, on a load with levels
					}
					name := fmt.Sprintf("%s/offset-%v", k.name, off)
					if off < 0 {
						name = k.name + "/paired"
					}
					if inside {
						name += "/inside-the-interval"
					} else {
						name += "/after-the-interval"
					}
					if lowered {
						name += "/command-lowered-just-before"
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
						if lowered {
							// the response time of the lowered command is still running when
							// the load stalls, so the alert waits for it
							n := len(r.Changes())
							r.SetSurplus(1500)
							for len(r.Changes()) == n {
								if r.Elapsed() > last+p.RetryInterval+10*time.Minute {
									t.Fatal("the command was never lowered")
								}
								r.Run(100 * time.Millisecond)
							}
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
						} else {
							// the retry is spent and its spacing long over, so the alert falls
							// at the first decision strictly after the stall, once the response
							// time of the last command has ended (REQ-CHANGE-CONFIRMATION-001.C1:
							// a reading taken at exactly the response time does not yet count),
							// no earlier, no later
							ready := again
							for _, c := range r.Changes() {
								if at := c.At.Sub(r.Epoch()); at <= again && at+p.ResponseTime > ready {
									ready = at + p.ResponseTime
								}
							}
							// the load's own meter, where it has a cadence of its own, counts
							// only on a reading strictly after that time
							if every := s.Load.MeterEvery; every > 0 {
								phase := r.LoadMeterPhase()
								if x := ready - phase; x < 0 {
									ready = phase
								} else {
									ready = phase + (x/every+1)*every
								}
							}
							want := time.Duration(-1)
							for _, d := range r.Decisions() {
								if at := d.At.Sub(r.Epoch()); at >= ready && (s.Load.MeterEvery > 0 || at > ready) {
									want = at
									break
								}
							}
							if want < 0 {
								t.Fatalf("no decision after the load was judged to have left")
							}
							if alert != want {
								t.Errorf("alerted at %v, want exactly the first decision after the stall at %v and the last command's response time, %v", alert, again, want)
							}
							notShownBefore(t, r, again, want)
						}
					})
				}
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
	t.Parallel()
	for _, k := range loadKinds {
		t.Run(k.name, func(t *testing.T) {
			// the contrast: the same load measured in step with the site, run to
			// the same last resume, is alerted at the bound the unpaired ones are
			pr := runningOnSurplus(t, k.setup)
			pp := pr.Params()
			pat := leaves(pr)
			pr.Run(4 * pp.RetryInterval)
			presumes := since(pr, pr.Resumes())
			if len(presumes) != pp.RetryCount {
				t.Fatalf("paired: resumes at %v, want %d", presumes, pp.RetryCount)
			}
			paired, ok := shownAt(pr, pat, "not-responding")
			if !ok {
				t.Fatal("paired: never alerted")
			}
			first := paired - presumes[len(presumes)-1]
			for _, off := range unpairedOffsets {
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
				if span != first || span != p.RetryInterval {
					t.Errorf("offset %v: alert %v after the last resume, want %v as with the paired measurement (%v after its)", off, span, p.RetryInterval, first)
				}
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2: a changed command restarts the response time
// only, and the retry spacing stays timed from the last resume: a load whose
// command was lowered shortly before the alert falls due, and which stalls
// then, is alerted exactly at the last resume plus the retry interval when the
// response time of the change has ended by then (positive), and at the first
// decision after that response time otherwise; never one decision before
// (near-miss), with a change whose response time ends a decision before, at
// and after the bound (boundary). The load of the continuous kind is the one
// with levels to change.
func TestAChangedCommandRestartsTheResponseTimeOnce(t *testing.T) {
	t.Parallel()
	// the load measured at every report as well, where a reading is taken at
	// exactly the response time after the change and does not yet count
	t.Run("paired", func(t *testing.T) { changedCommandRestartsTheResponseTime(t, rs.Setup{}) })
	t.Run("unpaired", func(t *testing.T) {
		changedCommandRestartsTheResponseTime(t, unpairedSetup(rs.Setup{}, 500*time.Millisecond))
	})
}

// changeRun is one run of a lowered command followed by a stall: where the
// bound, the change and the end of the change's response time fell, and when
// the load was alerted.
type changeRun struct {
	r                     *rs.Rig
	bound, changed, ready time.Duration
	again, alert          time.Duration
	want                  time.Duration
}

// lowerThenStall lowers the command of a load that has spent its retry, about
// the given number of decisions plus lag before the retry spacing ends, and
// stalls it once the lowered command is delivered.
func lowerThenStall(t *testing.T, setup rs.Setup, steps int, lag time.Duration) changeRun {
	t.Helper()
	r, last := stalledThenResumed(t, setup)
	p := r.Params()
	bound := last + p.RetryInterval
	r.Run(bound - time.Duration(steps)*decisionEvery - lag - r.Elapsed())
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
	ready := changed + p.ResponseTime // a reading taken strictly after this shows the response
	// the retry spacing runs from the last resume, so the alert falls at the
	// bound, unless the response time of the change ends at or after it: then
	// at the first decision after that
	want := bound
	if ready >= bound {
		want = -1
		for _, d := range r.Decisions() {
			if at := d.At.Sub(r.Epoch()); at > ready && at >= bound {
				want = at
				break
			}
		}
	}
	return changeRun{r, bound, changed, ready, again, alert, want}
}

func lagOf(t *testing.T, setup rs.Setup) time.Duration {
	t.Helper()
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
	return probe.Changes()[n].At.Sub(probe.Epoch()) - set
}

func changedCommandRestartsTheResponseTime(t *testing.T, setup rs.Setup) {
	lag := lagOf(t, setup)
	check := func(t *testing.T, c changeRun) {
		t.Helper()
		if c.alert != c.want {
			t.Errorf("alerted at %v, want exactly %v (bound %v, change at %v, its response time ends %v)", c.alert, c.want, c.bound, c.changed, c.ready)
		}
		notShownBefore(t, c.r, c.again, c.want)
	}
	// the change is made at each decision from well before the bound to its
	// last decisions, so that the change's response time ends well before the
	// bound, a decision before it, at it and after it
	for steps := 10; steps >= 0; steps-- {
		t.Run(fmt.Sprintf("change-%d-decisions-before-the-bound", steps), func(t *testing.T) {
			check(t, lowerThenStall(t, setup, steps, lag))
		})
	}
	// the change's response time ends exactly at the bound, and a tenth of a
	// second either side of it: the installation's response time is set from
	// where the change and the bound fell, which a decision's pitch cannot do.
	// Ending at the bound, a reading taken at the bound does not yet show the
	// response, so the alert waits for the first decision after the bound; a
	// tenth of a second before, the reading at the bound shows it, and the alert
	// is at the bound.
	hit := map[time.Duration]bool{}
	for _, steps := range []int{1, 2, 3} {
		probe := lowerThenStall(t, setup, steps, lag)
		for _, off := range []time.Duration{-100 * time.Millisecond, 0, 100 * time.Millisecond} {
			t.Run(fmt.Sprintf("change-%d-decisions-before-the-bound/response-ends-%v-from-the-bound", steps, off), func(t *testing.T) {
				// the response time moves the bound, as the stall is resumed at its
				// own pace: settle on the response time that ends at the offset
				rt := probe.bound - probe.changed + off
				var c changeRun
				for try := 0; ; try++ {
					s := setup
					s.ResponseTime = rt.String()
					c = lowerThenStall(t, s, steps, lag)
					if c.ready-c.bound == off {
						break
					}
					if try == 8 {
						t.Fatalf("no response time ends %v from the bound: %v from it at response time %v", off, c.ready-c.bound, rt)
					}
					rt = c.bound - c.changed + off
				}
				hit[off] = true
				if off <= 0 && c.want != c.bound && off < 0 {
					t.Fatalf("a response ending %v before the bound should be alerted at it, expected %v", -off, c.want)
				}
				if off >= 0 && c.want <= c.bound {
					t.Fatalf("a response ending %v from the bound should be alerted after it, expected %v", off, c.want)
				}
				check(t, c)
			})
		}
	}
	for _, off := range []time.Duration{-100 * time.Millisecond, 0, 100 * time.Millisecond} {
		if !hit[off] {
			t.Errorf("no change had its response time end %v from the bound", off)
		}
	}
}
