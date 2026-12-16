package reqscenario_test

import (
	"fmt"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

var protected = rs.Setup{Protections: map[string]string{"min_on": "2m", "min_off": "3m", "max_stops": "2", "stop_period": "10m"}}

// breaches judges the whole timeline of commands the load received, restarts
// included, against the device protections the configuration gives it: each
// stop at least the minimum on time after the start before it, each start at
// least the minimum off time after the stop before it, and no more stops than
// the limit within any stop period. It is the scenario's own judgement, apart
// from the independent check each step passes, which starts afresh on a restart.
func breaches(r *rs.Rig, p rs.Params) []string {
	var out []string
	var on bool
	var startedAt, stoppedAt time.Duration
	var stopsAt []time.Duration
	seenStop := false
	for _, c := range r.Changes() {
		at := c.At.Sub(r.Epoch())
		switch {
		case !on && c.W > 0:
			if seenStop && at-stoppedAt < p.MinOff {
				out = append(out, fmt.Sprintf("started at %v, %v after a stop: inside the minimum off time %v", at, at-stoppedAt, p.MinOff))
			}
			on, startedAt = true, at
		case on && c.W == 0:
			if at-startedAt < p.MinOn {
				out = append(out, fmt.Sprintf("stopped at %v, %v after a start: inside the minimum on time %v", at, at-startedAt, p.MinOn))
			}
			stopsAt = append(stopsAt, at)
			n := 0
			for _, s := range stopsAt {
				if at-s < p.StopPeriod {
					n++
				}
			}
			if p.MaxStops > 0 && n > p.MaxStops {
				out = append(out, fmt.Sprintf("stop %d within %v at %v: over the limit of %d", n, p.StopPeriod, at, p.MaxStops))
			}
			on, stoppedAt, seenStop = false, at, true
		}
	}
	return out
}

// shortHolds declares the minimum on and off times alone, which the
// restart scenarios judge.
var shortHolds = rs.Setup{Protections: map[string]string{"min_on": "3m", "min_off": "4m"}}

// restartable is a seeded sequence with restarts, plugged in throughout (a
// load unplugged stops by itself, which no command is judged against).
func restartable(seed int64, n int, maxW float64) []rs.Input {
	seq := rs.SequenceWithRestarts(seed, n, maxW)
	for i := range seq {
		seq[i].Plugged = true
	}
	return seq
}

// sequencesHold judges seeded sequences with restarts against the protections
// the configuration gives the load, as the timeline of commands the load
// received, over every restart.
func sequencesHold(t *testing.T, persist bool) {
	t.Helper()
	p := rs.New(t, protected).Params()
	setup := protected
	setup.Persist = persist
	stops, restarts := 0, 0
	for seed := int64(1); seed <= 5; seed++ {
		seq := restartable(seed, 24, p.MaxW)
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
			if c.W == 0 {
				stops++
			}
		}
	}
	if stops == 0 || restarts == 0 {
		t.Errorf("the sequences made %d stops across %d restarts: nothing was judged", stops, restarts)
	}
}

// OBL-SAFETY-001.C6: the commands respect the load's device protections under
// seeded input sequences of surplus, requests and repeated restarts, with the
// persisted state kept: the timeline of commands the load received, over every
// restart, holds the minimum on and off times and the limit on stops.
func TestProtectionsHoldUnderSeededSequencesWithStateKept(t *testing.T) { sequencesHold(t, true) }

// OBL-SAFETY-001.C6: the same, with the persisted state lost at each restart.
func TestProtectionsHoldUnderSeededSequencesWithStateLost(t *testing.T) { sequencesHold(t, false) }

// OBL-SAFETY-001.C6: without the protections declared the same sequences do
// breach them, so the judgement of the timeline can fail (the near-miss of the
// two above: the protections just not there).
func TestTheTimelineJudgementFindsBreachesWithoutProtections(t *testing.T) {
	p := rs.New(t, protected).Params()
	found := 0
	for seed := int64(1); seed <= 5; seed++ {
		r := rs.New(t, rs.Setup{})
		r.Play(restartable(seed, 24, p.MaxW))
		found += len(breaches(r, p))
	}
	if found == 0 {
		t.Errorf("no breach found without the protections: the judgement cannot fail")
	}
}

// OBL-SAFETY-001.C6: a restart inside the minimum off time does not shorten it.
// A load stopped, and the system restarted a decision short of the minimum off
// time, is not started again before the minimum off time has passed from the
// stop, with the state kept or lost.
func TestRestartInsideTheMinimumOffTimeDoesNotShortenIt(t *testing.T) {
	p := rs.New(t, shortHolds).Params()
	for _, c := range []struct {
		name    string
		persist bool
		// before is how long before the minimum off time ends the system restarts.
		before time.Duration
	}{
		{"near-miss: restarted a decision short, state kept", true, decisionEvery},
		{"near-miss: restarted a decision short, state lost", false, decisionEvery},
		{"boundary: restarted as it ends, state kept", true, 0},
		{"boundary: restarted as it ends, state lost", false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			setup := shortHolds
			setup.Persist = c.persist
			r := rs.New(t, setup)
			r.RequestForced(2300)
			r.Run(p.MinOff + p.MinOn + time.Minute) // started once the unknown past has gone, and held its minimum on time
			r.RequestStop()
			r.Run(time.Minute)
			stopped, ok := firstChange(r, 0, isOff)
			if !ok {
				t.Fatal("the load was not stopped")
			}
			r.ClearRequest()
			r.SetSurplus(3000)
			r.RequestForced(2300)
			r.Run(stopped + p.MinOff - c.before - r.Elapsed())
			if c.persist {
				r.StateSaved()
			}
			r.Restart()
			r.Run(p.MinOff + 2*time.Minute)
			again, ok := firstChange(r, stopped+decisionEvery, isOn)
			if !ok || again < stopped+p.MinOff {
				t.Errorf("started again at %v (%v), %v after the stop at %v, inside the minimum off time %v", again, ok, again-stopped, stopped, p.MinOff)
			}
		})
	}
}

// OBL-SAFETY-001.C6: a restart inside the minimum on time does not shorten it.
// A load started, then asked to stop and the system restarted a decision short
// of the minimum on time ending, or exactly as it ends, is not stopped before
// the minimum on time has passed from the start, with the state kept or lost.
func TestRestartInsideTheMinimumOnTimeDoesNotShortenIt(t *testing.T) {
	p := rs.New(t, shortHolds).Params()
	for _, c := range []struct {
		name    string
		persist bool
		// before is how long before the minimum on time ends the system restarts.
		before time.Duration
	}{
		{"near-miss: restarted a decision short, state kept", true, decisionEvery},
		{"near-miss: restarted a decision short, state lost", false, decisionEvery},
		{"boundary: restarted as it ends, state kept", true, 0},
		{"boundary: restarted as it ends, state lost", false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			setup := shortHolds
			setup.Persist = c.persist
			r := rs.New(t, setup)
			r.RequestForced(2300)
			r.Run(p.MinOff + time.Minute)
			on, ok := startedAt(r)
			if !ok {
				t.Fatal("the load did not start")
			}
			r.RequestStop()
			r.Run(on + p.MinOn - c.before - r.Elapsed())
			if c.persist {
				r.StateSaved()
			}
			r.Restart()
			r.Run(p.MinOn + time.Minute)
			off, ok := firstChange(r, on, isOff)
			if !ok || off < on+p.MinOn {
				t.Errorf("stopped at %v (%v), %v after the start at %v, inside the minimum on time %v", off, ok, off-on, on, p.MinOn)
			}
		})
	}
}

// REQ-PROTECTION-STATE-UNKNOWN-001.C1: after the system starts, a load found
// running is treated as having started then, so repeated restarts cannot cycle
// it against a minimum on time. The load is held at its floor until the
// minimum on time has passed from the system's start, and stopped then, however
// long it had really been running.
func TestARunningLoadFoundAtStartIsTakenAsJustStarted(t *testing.T) {
	p := rs.New(t, shortHolds).Params()
	// restarted is a rig whose forced run has been going for far longer than
	// the minimum on time when the system restarts with its state lost; it
	// returns the time of the restart.
	restarted := func(t *testing.T) (*rs.Rig, time.Duration) {
		t.Helper()
		r := rs.New(t, shortHolds)
		r.RequestForced(2300)
		r.Run(p.MinOff + 3*p.MinOn)
		if r.DrawW() == 0 {
			t.Fatal("the load is not running")
		}
		r.Restart()
		return r, r.Elapsed()
	}
	// stoppedAt is when the load was first commanded off at or after from.
	stoppedAt := func(t *testing.T, r *rs.Rig, from time.Duration) time.Duration {
		t.Helper()
		at, ok := firstChange(r, from, isOff)
		if !ok {
			t.Fatalf("the load was never stopped after %v", from)
		}
		return at
	}
	// heldAtItsFloor checks the load is never commanded below its floor in
	// [from, until).
	heldAtItsFloor := func(t *testing.T, r *rs.Rig, from, until time.Duration) {
		t.Helper()
		for d := from; d < until; d += decisionEvery {
			if w := levelAt(r, d); w < p.FloorW {
				t.Errorf("commanded %v W at %v, below its floor %v W inside the minimum on time from the restart at %v", w, d, p.FloorW, from)
				return
			}
		}
	}
	t.Run("positive", func(t *testing.T) {
		// Stopped from the moment the system starts, the load running before
		// it is stopped a whole minimum on time after.
		r, at := restarted(t)
		r.RequestStop()
		r.Run(p.MinOn + 2*time.Minute)
		if got := stoppedAt(t, r, at); got != at+p.MinOn {
			t.Errorf("stopped at %v, want exactly the minimum on time %v after the restart at %v", got, p.MinOn, at)
		}
		heldAtItsFloor(t, r, at, at+p.MinOn)
	})
	t.Run("near-miss", func(t *testing.T) {
		// Asked to stop a measurement before the minimum on time from the
		// restart ends, the load is held to the end of it.
		r, at := restarted(t)
		r.Run(p.MinOn - every)
		r.RequestStop()
		r.Run(2 * time.Minute)
		if got := stoppedAt(t, r, at); got != at+p.MinOn {
			t.Errorf("stopped at %v, want at the end of the minimum on time from the restart, %v", got, at+p.MinOn)
		}
		heldAtItsFloor(t, r, at, at+p.MinOn)
	})
	t.Run("boundary", func(t *testing.T) {
		// Asked to stop exactly as the minimum on time ends, the load is
		// stopped at once.
		r, at := restarted(t)
		r.Run(p.MinOn)
		ask := r.Elapsed()
		r.RequestStop()
		r.Run(2 * time.Minute)
		if got := stoppedAt(t, r, at); got < ask || got > ask+decisionEvery {
			t.Errorf("stopped at %v, want at once after the request at %v", got, ask)
		}
	})
	t.Run("a load already running when the system first starts", func(t *testing.T) {
		// A load found drawing on its own at the first decision is taken as
		// started then: held at its floor until the minimum on time has passed.
		s := shortHolds
		s.Load = rs.LoadModel{SelfW: 2000}
		r := rs.New(t, s)
		r.RequestStop()
		r.Run(p.MinOn + 2*time.Minute)
		if got := stoppedAt(t, r, 0); got != p.MinOn {
			t.Errorf("stopped at %v, want the minimum on time %v after the system started", got, p.MinOn)
		}
		heldAtItsFloor(t, r, 0, p.MinOn)
	})
}
