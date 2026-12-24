package reqscenario_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// onOffProtected is an on/off load whose installation tightens its declared
// protections to a limit of two stops within ten minutes.
func onOffProtected(extra map[string]string) rs.Setup {
	prot := map[string]string{"max_stops": "2", "stop_period": "10m"}
	for k, v := range extra {
		prot[k] = v
	}
	return rs.Setup{OnOff: true, Protections: prot}
}

// offAfter is when the load was first commanded off after the given time.
func offAfter(r *rs.Rig, after time.Duration) (time.Duration, bool) {
	for _, c := range r.Changes() {
		if at := c.At.Sub(r.Epoch()); at > after && c.W == 0 {
			return at, true
		}
	}
	return 0, false
}

// onAfter is when the load was first commanded above off after the given
// time.
func onAfter(r *rs.Rig, after time.Duration) (time.Duration, bool) {
	for _, c := range r.Changes() {
		if at := c.At.Sub(r.Epoch()); at > after && c.W > 0 {
			return at, true
		}
	}
	return 0, false
}

// startedOnOff is an on/off rig whose load has started on lasting surplus, and the
// time it started at.
func startedOnOff(t *testing.T, s rs.Setup) (*rs.Rig, time.Duration) {
	t.Helper()
	r := rs.New(t, s)
	r.SetSurplus(4000)
	p := r.Params()
	r.Run(p.StartTime + p.MinOff + time.Minute)
	at, ok := onAfter(r, -1)
	if !ok {
		t.Fatalf("the on/off load did not start on lasting surplus")
	}
	return r, at
}

// OBL-SAFETY-001.C6, REQ-FLOOR-HOLD-BOUND-001, DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING:
// an on/off load is never stopped before its declared minimum on time has
// elapsed, whatever asks for the stop: a stop request one step before it holds
// until it, one exactly at it is acted on at once, and one after it is.
func TestOnOffStopWaitsForTheMinimumOnTime(t *testing.T) {
	for _, c := range []struct {
		name string
		// ask is when the stop is asked for, relative to the minimum on time
		// after the start, and want the earliest and latest the stop may come.
		ask      func(p rs.Params) time.Duration
		earliest func(p rs.Params) time.Duration
	}{
		{"positive: a stop after the minimum on time is made at once",
			func(p rs.Params) time.Duration { return p.MinOn + time.Minute },
			func(p rs.Params) time.Duration { return p.MinOn + time.Minute }},
		{"near-miss: a stop one step before it waits for it",
			func(p rs.Params) time.Duration { return p.MinOn - every },
			func(p rs.Params) time.Duration { return p.MinOn }},
		{"boundary: a stop asked for exactly at it is made on the next decision",
			func(p rs.Params) time.Duration { return p.MinOn },
			func(p rs.Params) time.Duration { return p.MinOn }},
	} {
		t.Run(c.name, func(t *testing.T) {
			setup := rs.Setup{OnOff: true}
			p := rs.New(t, setup).Params()
			r := rs.New(t, setup)
			r.SetSurplus(4000)
			r.Run(p.MinOff + 2*every)
			started, ok := onAfter(r, -1)
			if !ok {
				t.Fatalf("the load did not start")
			}
			r.Run(started + c.ask(p) - r.Elapsed())
			r.RequestStop()
			r.Run(p.MinOn + 2*time.Minute)
			at, ok := offAfter(r, started)
			if !ok {
				t.Fatalf("the load was never stopped")
			}
			if at < started+c.earliest(p) {
				t.Errorf("stopped at %v, %v after its start: inside the minimum on time %v", at, at-started, p.MinOn)
			}
			if at > started+c.earliest(p)+every {
				t.Errorf("stopped at %v, %v after its start, later than the stop asked for or the end of the minimum on time", at, at-started)
			}
		})
	}
}

// OBL-SAFETY-001.C6: an on/off load is never started before its declared
// minimum off time has elapsed since it stopped, however long surplus has
// lasted: the start waits for the end of it and is made at once then.
func TestOnOffStartWaitsForTheMinimumOffTime(t *testing.T) {
	// The system's own minimum off hold is off, so only the declared minimum
	// off time holds the start.
	setup := rs.Setup{OnOff: true, Tuning: map[string]string{"start_time": "20s", "min_off_hold": "0s"}}
	p := rs.New(t, setup).Params()
	for _, c := range []struct {
		name string
		// stopFor is how long the stop request stays in force after the stop.
		stopFor time.Duration
		want    func(stopped time.Duration) time.Duration
	}{
		{"positive: a request lifted after the minimum off time starts it at once",
			p.MinOff + time.Minute, func(s time.Duration) time.Duration { return s + p.MinOff + time.Minute }},
		{"near-miss: a request lifted one step before it ends does not start it before it",
			p.MinOff - every, func(s time.Duration) time.Duration { return s + p.MinOff }},
		{"boundary: a request lifted exactly at it starts it on the next decision",
			p.MinOff, func(s time.Duration) time.Duration { return s + p.MinOff }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, setup)
			r.SetSurplus(4000)
			r.Run(p.MinOff + 2*every)
			started, ok := onAfter(r, -1)
			if !ok {
				t.Fatalf("the load did not start")
			}
			r.Run(started + p.MinOn + every - r.Elapsed())
			r.RequestStop()
			r.Run(2 * every)
			stopped, ok := offAfter(r, started)
			if !ok {
				t.Fatalf("the load was never stopped")
			}
			r.Run(stopped + c.stopFor - r.Elapsed())
			r.ClearRequest()
			r.Run(p.MinOff + 3*time.Minute)
			at, ok := onAfter(r, stopped)
			if !ok {
				t.Fatalf("the load was never started again")
			}
			if at < stopped+p.MinOff {
				t.Errorf("started again at %v, %v after its stop: inside the minimum off time %v", at, at-stopped, p.MinOff)
			}
			if want := c.want(stopped); at < want || at > want+every {
				t.Errorf("started again at %v, want from %v to %v", at, want, want+every)
			}
		})
	}
}

// OBL-SAFETY-001.C6, DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING: an on/off load
// makes no more stops than its declared limit within the stop period. Stops
// in the part of the period before the core began count as reaching the
// limit, so the first stop is held until the period has passed since the
// core began: a stop asked for one step before it is held to it, exactly at it
// is made, and one after it is made at once.
func TestOnOffStopWaitsForTheLimitOnStops(t *testing.T) {
	setup := onOffProtected(nil)
	p := rs.New(t, setup).Params()
	for _, c := range []struct {
		name string
		ask  time.Duration
		want time.Duration
	}{
		{"positive: a stop after the period is made at once", p.StopPeriod + time.Minute, p.StopPeriod + time.Minute},
		{"near-miss: a stop one step before the period has passed is held", p.StopPeriod - every, p.StopPeriod},
		{"boundary: a stop at the period is made", p.StopPeriod, p.StopPeriod},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, started := startedOnOff(t, setup)
			if started >= p.StopPeriod-every {
				t.Fatalf("the load started at %v, too late to judge the stop limit", started)
			}
			r.Run(c.ask - r.Elapsed())
			r.RequestStop()
			r.Run(p.StopPeriod + 2*time.Minute)
			at, ok := offAfter(r, started)
			if !ok {
				t.Fatalf("the load was never stopped")
			}
			if at < p.StopPeriod {
				t.Errorf("stopped at %v, inside the stop period %v after the core began, with the limit of %d stops", at, p.StopPeriod, p.MaxStops)
			}
			if at < c.want || at > c.want+every {
				t.Errorf("stopped at %v, want from %v to %v", at, c.want, c.want+every)
			}
		})
	}
}

// OBL-SAFETY-001.C6: the on/off load's device protections hold under seeded
// input sequences of flickering surplus, requests and repeated restarts, with
// the persisted state kept or lost: the timeline of commands the load
// received holds the minimum on and off times and the limit on stops, and
// every step passes the independent safety check.
func TestOnOffProtectionsHoldUnderFlickeringSurplusAndRestarts(t *testing.T) {
	t.Parallel()
	for _, persist := range []bool{true, false} {
		t.Run(fmt.Sprintf("state kept %v", persist), func(t *testing.T) {
			setup := onOffProtected(map[string]string{"min_on": "2m", "min_off": "3m"})
			setup.Persist = persist
			setup.Tuning = map[string]string{"start_time": "20s"}
			p := rs.New(t, setup).Params()
			starts, restarts := 0, 0
			for seed := int64(1); seed <= 6; seed++ {
				seq := restartable(seed, 30, 2*p.MaxW)
				r := rs.New(t, setup)
				r.Play(seq)
				for _, b := range breaches(r, p) {
					t.Errorf("seed %d: %s", seed, b)
				}
				for _, in := range seq {
					if in.Restart {
						restarts++
					}
				}
				for _, c := range r.Changes() {
					if c.W > 0 {
						starts++
					}
				}
			}
			if starts == 0 || restarts == 0 {
				t.Errorf("the sequences made %d starts across %d restarts: nothing was judged", starts, restarts)
			}
		})
	}
}

// REQ-FLOOR-HOLD-BOUND-001.C1, .C2, .C3, DEC-FLOOR-HOLD-ENDS-ON-IMPORT-OR-TIME:
// an on/off load whose demand entitles no grid draw is held on while the
// spell's unintended import stays below the configured amount and the spell is
// shorter than the configured time, then stopped once its protections allow,
// and a spell that ends before either bound leaves it running: the same
// positive, near-miss and boundary scenarios as the continuous load's, run on
// the on/off kind.
func TestOnOffFloorHoldBounds(t *testing.T) {
	t.Parallel()
	floorHoldSetup = rs.Setup{OnOff: true}
	defer func() { floorHoldSetup = rs.Setup{} }()
	t.Run("import bound", TestTheImportBoundStopsTheLoad)
	t.Run("time bound", TestTheTimeBoundStopsTheLoad)
	t.Run("inside the minimum on time", TestAFloorHoldBoundInsideTheMinimumOnTimeStopsWhenItEnds)
	t.Run("a spell that ends early", TestASpellThatEndsShortOfTheBoundsLeavesTheLoadRunning)
}

// REQ-PROTECTION-STATE-UNKNOWN-001.C3, OBL-SAFETY-001.C6: every stop of an
// on/off load counts toward its declared limit on stops, whatever caused it
// (a stop the system commands, a request, the load stopping by itself, the
// load unplugged): a stop request after a stop of each cause is held at the
// load's on draw until the first stop has left the period, and then made.
func TestOnOffEveryStopCounts(t *testing.T) {
	t.Parallel()
	for _, c := range causes()[:4] {
		c.setup.OnOff = true
		t.Run(c.name, func(t *testing.T) { stopCounts(t, c) })
	}
}

// startsAfterSurplus runs an on/off rig on surplus of w watts from the moment
// the site meter has run for the given time, with the start time given, and
// returns the rig and the time its first measurement of that surplus arrived.
func startsAfterSurplus(t *testing.T, tuning map[string]string, w float64, after time.Duration, run time.Duration) (*rs.Rig, time.Duration) {
	t.Helper()
	r := rs.New(t, rs.Setup{OnOff: true, Tuning: tuning})
	r.Run(after)
	r.SetSurplus(w)
	r.Run(run)
	return r, after + every
}

// REQ-START-SUSTAINED-001.C1, REQ-SUSTAINED-SURPLUS-001: an on/off load starts
// only when surplus has sustained its expected on draw over the configured
// time: a stretch of exactly that time starts it (boundary), one measurement
// short of it does not (near-miss), and a dip below the draw one step before
// the end restarts the time (near-miss), with the full time after it starting
// it (positive).
func TestOnOffStartsOnlyOnSustainedSurplus(t *testing.T) {
	tuning := map[string]string{"start_time": "5m"}
	p := rs.New(t, rs.Setup{OnOff: true, Tuning: tuning}).Params()
	t.Run("boundary: a stretch of exactly the start time starts it", func(t *testing.T) {
		r, first := startsAfterSurplus(t, tuning, 4000, 0, p.StartTime+time.Minute)
		if at, ok := onAfter(r, -1); !ok || at != first+p.StartTime {
			t.Errorf("started at %v (%v), want exactly %v: the stretch from the first measurement of surplus at %v lasted the start time", at, ok, first+p.StartTime, first)
		}
	})
	t.Run("near-miss: a stretch one measurement short of the start time does not", func(t *testing.T) {
		r, first := startsAfterSurplus(t, tuning, 4000, 0, p.StartTime-every)
		if at, ok := onAfter(r, -1); ok {
			t.Errorf("started at %v, before surplus had lasted the start time from %v", at, first)
		}
	})
	t.Run("near-miss: a dip one step before the end restarts the time", func(t *testing.T) {
		r, first := startsAfterSurplus(t, tuning, 4000, 0, p.StartTime-2*every)
		dip := r.Elapsed()
		r.SetSurplus(p.FloorW) // under the on draw with the export margin
		r.Run(every)
		r.SetSurplus(4000)
		r.Run(p.StartTime + time.Minute)
		at, ok := onAfter(r, -1)
		if !ok || at < dip+p.StartTime || at > dip+p.StartTime+4*every {
			t.Errorf("started at %v (%v), want the start time after the dip at %v, not the %v it would have without it", at, ok, dip, first+p.StartTime)
		}
	})
	t.Run("positive: the full start time after the dip starts it", func(t *testing.T) {
		r, _ := startsAfterSurplus(t, tuning, 4000, 0, p.StartTime+time.Minute)
		if r.LevelW() != p.FloorW {
			t.Errorf("the load is at %v W after surplus lasted the start time, want %v W", r.LevelW(), p.FloorW)
		}
	})
}

// REQ-START-SUSTAINED-001.C1: the surplus an on/off load starts on is its
// expected on draw with the export margin: a watt over starts it, the draw
// and the margin exactly starts it, and a watt short does not.
func TestOnOffStartsOnlyAtItsOnDrawAndTheMargin(t *testing.T) {
	tuning := map[string]string{"start_time": "20s", "min_off_hold": "0s"}
	p := rs.New(t, rs.Setup{OnOff: true, Tuning: tuning}).Params()
	need := p.FloorW + p.ExportMarginW
	for _, c := range []struct {
		name  string
		w     float64
		start bool
	}{{"positive: surplus well over", need + 500, true}, {"boundary: exactly the draw and the margin", need, true},
		{"near-miss: a watt short", need - 1, false}} {
		t.Run(c.name, func(t *testing.T) {
			r, _ := startsAfterSurplus(t, tuning, c.w, 4*time.Minute, 2*time.Minute)
			if _, ok := onAfter(r, -1); ok != c.start {
				t.Errorf("surplus of %v W against a draw of %v W and a margin of %v W: started %v, want %v", c.w, p.FloorW, p.ExportMarginW, ok, c.start)
			}
		})
	}
}

// DEC-CONTINUOUS-LOADS-ABSORB-TRANSIENTS: an on/off load never absorbs a
// transient a continuous load would: a burst of surplus shorter than the
// start time does not start it, and a short dip of surplus under a load that
// runs does not stop it.
func TestOnOffDoesNotChaseTransients(t *testing.T) {
	tuning := map[string]string{"start_time": "2m", "min_off_hold": "0s"}
	setup := rs.Setup{OnOff: true, Tuning: tuning}
	p := rs.New(t, setup).Params()
	t.Run("a burst shorter than the start time starts nothing", func(t *testing.T) {
		r := rs.New(t, setup)
		r.Run(4 * time.Minute)
		for i := 0; i < 5; i++ {
			r.SetSurplus(4000)
			r.Run(p.StartTime - 3*every)
			r.SetSurplus(0)
			r.Run(3 * every)
		}
		if _, ok := onAfter(r, -1); ok {
			t.Errorf("the load started on bursts each shorter than the start time %v", p.StartTime)
		}
	})
	t.Run("a short dip under a load that runs stops nothing", func(t *testing.T) {
		r, started := startedOnOff(t, setup)
		r.Run(p.MinOn + time.Minute)
		r.SetSurplus(0)
		r.Run(2 * every) // import of the load's draw for 20 s: under the import bound
		r.SetSurplus(4000)
		r.Run(p.FloorHoldTime)
		if at, ok := offAfter(r, started); ok {
			t.Errorf("the load was stopped at %v by a dip that ended inside the floor-hold bounds", at)
		}
	})
}

// learnSetup is an on/off load whose real draw is actualW: the start time
// and the system's own minimum off hold are short so a run follows the last
// at once, and the load's own device protections are the type's.
func learnSetup(onDrawW string, actualW float64, persist bool) rs.Setup {
	return rs.Setup{OnOff: true, OnDrawW: onDrawW, Persist: persist, Load: rs.LoadModel{ActualOnW: actualW},
		Tuning: map[string]string{"start_time": "20s", "min_off_hold": "0s"}}
}

// doRun is one run of the on/off load: surplus lasting well over what starts
// it, the load running for longer than its minimum on time with its own meter
// reading its draw, and then a stop request stopping it.
func doRun(t *testing.T, r *rs.Rig) {
	t.Helper()
	p := r.Params()
	from := r.Elapsed()
	r.ClearRequest()
	r.SetSurplus(4000)
	r.Run(p.MinOff + p.StartTime + 2*time.Minute)
	if _, ok := onAfter(r, from); !ok {
		t.Fatalf("the load did not start for a run")
	}
	r.Run(p.MinOn + 2*time.Minute)
	r.RequestStop()
	r.Run(time.Minute)
	if _, ok := offAfter(r, from); !ok {
		t.Fatalf("the load did not stop at the end of a run")
	}
}

// startsOn reports whether the load, off, is started by surplus of w watts
// holding for as long as the declared minimum off time, the start time and a
// minute more. A start it makes is a run of its own.
func startsOn(r *rs.Rig, w float64) bool {
	p := r.Params()
	from := r.Elapsed()
	r.ClearRequest()
	r.SetSurplus(w)
	r.Run(p.MinOff + p.StartTime + time.Minute)
	_, started := onAfter(r, from)
	return started
}

// REQ-DISCRETE-ON-DRAW-001.C1, .C2, DEC-LEARNED-ON-DRAW-JUDGES-START-BOTH-WAYS:
// the declared on draw judges a start until the load has run, and after the
// configured number of runs that agree the draw it really draws does, below
// the declared one. One run short still uses the declared draw (near-miss), and
// the run at the configured count changes it (boundary).
func TestOnOffLearnedDrawBelowTheDeclaredLetsItStartOnLess(t *testing.T) {
	const actual = 1500.0
	p := rs.New(t, learnSetup("", actual, false)).Params()
	if p.DeclaredOnW != 2000 || p.LearnRuns < 2 {
		t.Fatalf("declared on draw %v, learn runs %d: not the setup this scenario is written for", p.DeclaredOnW, p.LearnRuns)
	}
	r := rs.New(t, learnSetup("", actual, false))
	between := actual + p.ExportMarginW + 100 // covers the real draw, not the declared one
	if startsOn(r, between) {
		t.Errorf("a load that has not run was started on %v W, under its declared draw %v W and the margin", between, p.DeclaredOnW)
	}
	for i := 0; i < p.LearnRuns-1; i++ {
		doRun(t, r)
	}
	if startsOn(r, between) {
		t.Errorf("%d runs, one short of the %d it needs, started it on %v W: the declared draw still judges", p.LearnRuns-1, p.LearnRuns, between)
	}
	doRun(t, r)
	if !startsOn(r, between) {
		t.Errorf("after %d runs of %v W it was not started on %v W, which covers that draw and the margin", p.LearnRuns, actual, between)
	}
	if got := r.LevelW(); got != p.DeclaredOnW {
		t.Errorf("it was commanded at %v W, want the declared %v W, the higher of the declared and learned draw", got, p.DeclaredOnW)
	}
}

// REQ-DISCRETE-ON-DRAW-001.C2: the learned draw is the one the load really
// draws within the configured tolerance, so a start needs exactly it and the
// margin: a watt short does not start it.
func TestOnOffLearnedDrawJudgesStartExactly(t *testing.T) {
	const actual = 1500.0
	r := rs.New(t, learnSetup("", actual, false))
	p := r.Params()
	for i := 0; i < p.LearnRuns; i++ {
		doRun(t, r)
	}
	need := actual + p.ExportMarginW
	if startsOn(r, need-1) {
		t.Errorf("started on %v W, a watt short of the learned draw %v W and the margin", need-1, actual)
	}
	if !startsOn(r, need) {
		t.Errorf("not started on %v W, exactly the learned draw and the margin", need)
	}
}

// DEC-LEARNED-ON-DRAW-JUDGES-START-BOTH-WAYS: a draw above the declared one is
// learned too, so the load then needs more surplus than its declaration would,
// and every command and the limit accounting use the higher draw.
func TestOnOffLearnedDrawAboveTheDeclaredNeedsMoreSurplus(t *testing.T) {
	const declared, actual = "1500", 1800.0
	r := rs.New(t, learnSetup(declared, actual, false))
	p := r.Params()
	if p.DeclaredOnW != 1500 {
		t.Fatalf("declared on draw %v, want the installation's 1500 W", p.DeclaredOnW)
	}
	between := p.DeclaredOnW + p.ExportMarginW + 100 // covers the declared draw, not the real one
	for i := 0; i < p.LearnRuns-1; i++ {
		doRun(t, r)
	}
	if !startsOn(r, between) { // the run at the configured count
		t.Fatalf("one run short of learning, %v W did not start a load whose declared draw it covers", between)
	}
	r.RequestStop()
	r.Run(p.MinOn + time.Minute)
	if got := r.DrawW(); got != 0 {
		t.Fatalf("the load still draws %v W after its stop", got)
	}
	if startsOn(r, between) {
		t.Errorf("after %d runs of %v W it was started on %v W, which does not cover that draw and the margin", p.LearnRuns, actual, between)
	}
	if !startsOn(r, actual+p.ExportMarginW) {
		t.Errorf("it was not started on %v W, the learned draw and the margin", actual+p.ExportMarginW)
	}
	if got := r.LevelW(); got != actual {
		t.Errorf("it was commanded at %v W, want the learned %v W, the higher draw", got, actual)
	}
}

// REQ-DISCRETE-ON-DRAW-001.C2: the learned draw is kept across a restart: the
// same start judgement holds immediately after it with the state kept, and the
// declared draw judges again where the state is lost.
func TestOnOffLearnedDrawIsKeptAcrossARestart(t *testing.T) {
	const actual = 1500.0
	for _, c := range []struct {
		name    string
		persist bool
		starts  bool
	}{{"state kept", true, true}, {"state lost", false, false}} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, learnSetup("", actual, c.persist))
			p := r.Params()
			for i := 0; i < p.LearnRuns; i++ {
				doRun(t, r)
			}
			r.Restart()
			if got := startsOn(r, actual+p.ExportMarginW+100); got != c.starts {
				t.Errorf("after a restart started on the learned draw's surplus: %v, want %v", got, c.starts)
			}
		})
	}
}

// REQ-REQUEST-PROMPTNESS-001.C2, DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING: a
// forced run of an on/off load is not delayed by the system's own holds, the
// sustained-surplus start time included, but never starts it inside its
// declared minimum off time: it waits for the end of it and starts at once
// then, on no surplus at all.
func TestOnOffForcedRunWaitsOnlyForTheDeclaredMinimumOffTime(t *testing.T) {
	setup := rs.Setup{OnOff: true, Tuning: map[string]string{"start_time": "10m"}}
	p := rs.New(t, setup).Params()
	for _, c := range []struct {
		name string
		at   time.Duration // when the forced run is asked for
		want time.Duration // the earliest it may start
	}{
		{"positive: asked for after the minimum off time, started at once", p.MinOff + time.Minute, p.MinOff + time.Minute},
		{"near-miss: asked for one step before it ends, held to it", p.MinOff - every, p.MinOff},
		{"boundary: asked for exactly at it, started on the next decision", p.MinOff, p.MinOff},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, setup)
			r.Run(c.at)
			r.RequestForced(p.FloorW)
			r.Run(p.MinOff + 5*time.Minute)
			at, ok := onAfter(r, -1)
			if !ok || at < c.want || at > c.want+every {
				t.Errorf("a forced run asked for at %v started at %v (%v), want from %v to %v", c.at, at, ok, c.want, c.want+every)
			}
			if at >= p.StartTime {
				t.Errorf("started at %v, delayed by the sustained-surplus start time %v", at, p.StartTime)
			}
		})
	}
}

// OBL-SAFETY-001.C6, DEF-BINDING-CONSTRAINT: after a restart the hold the core
// assumes is reported as any hold is, running from the restart: a load found
// running is taken as just started, so a stop asked for after the restart is
// held for the minimum on time from it, with the reason naming that time and
// when it ends.
func TestOnOffReasonAfterARestartNamesTheHoldRunningFromIt(t *testing.T) {
	r, _ := startedOnOff(t, rs.Setup{OnOff: true})
	p := r.Params()
	r.Run(p.MinOn + time.Minute) // well past the minimum on time from the start
	r.Restart()
	restarted := r.Elapsed()
	r.RequestStop()
	r.Run(p.MinOn - 2*every)
	ends := r.Epoch().Add(restarted + p.MinOn).Format("15:04:05")
	got := r.Reason()
	if r.LevelW() != p.FloorW || !strings.Contains(got, "minimum on time") || !strings.Contains(got, ends) {
		t.Errorf("after a restart at %v the load is at %v W with the reason %q, want it held on, naming the minimum on time and %s", restarted, r.LevelW(), got, ends)
	}
	r.Run(2*every + decisionEvery)
	if r.LevelW() != 0 || strings.Contains(r.Reason(), "minimum on time") {
		t.Errorf("after the hold ended the load is at %v W with the reason %q", r.LevelW(), r.Reason())
	}
}

// DEF-BINDING-CONSTRAINT: every decision for an on/off load names a binding of
// the documented set with its reason in plain words, whatever the surplus,
// requests and restarts.
func TestEveryOnOffDecisionNamesItsBindingInPlainWords(t *testing.T) {
	setup := onOffProtected(nil)
	p := rs.New(t, setup).Params()
	n := 0
	for seed := int64(1); seed <= 4; seed++ {
		r := rs.New(t, setup)
		r.Play(restartable(seed, 20, 2*p.MaxW))
		for _, d := range r.Decisions() {
			n++
			if d.Binding == "" || d.Reason == "" || !strings.HasSuffix(d.Reason, ".") {
				t.Fatalf("a decision at %v names binding %q with the reason %q", d.At.Sub(r.Epoch()), d.Binding, d.Reason)
			}
			for _, bad := range []string{d.Binding, "_", "DEC-", "REQ-", "OBL-"} {
				if strings.Contains(strings.ToLower(d.Reason), strings.ToLower(bad)) && (bad != d.Binding || strings.Contains(bad, "-")) {
					t.Errorf("the reason %q for binding %q holds the identifier %q", d.Reason, d.Binding, bad)
				}
			}
		}
	}
	if n == 0 {
		t.Fatalf("no decision was judged")
	}
}

// DEF-GUARANTEED-DRAW, DEF-FLOOR: a demand whose minimum-power allowance is an
// on/off load's on draw is accepted by the installation, and the load is held at
// its on draw inside the demand's window with no surplus at all; the same
// allowance outside the window holds nothing.
func TestOnOffAllowanceAtTheOnDrawHoldsTheLoad(t *testing.T) {
	const onW = 2000 // the synthetic discrete device type's declared on draw
	for _, c := range []struct {
		name  string
		w     rs.Window
		wantW float64
	}{
		{"inside the window", allowanceAllDay(onW, 0), onW},
		{"outside the window", rs.Window{Days: allDaysList, From: "00:00", Until: "00:01", PowerW: onW}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, rs.Setup{OnOff: true, StandingDemands: []rs.Window{c.w}})
			p := r.Params()
			r.SetSurplus(0)
			r.Run(10*time.Minute + p.StartTime + p.MinOff)
			if r.LevelW() != c.wantW || r.DrawW() != c.wantW {
				t.Errorf("commanded %v W and drawing %v W, want %v W with no surplus", r.LevelW(), r.DrawW(), c.wantW)
			}
		})
	}
}
