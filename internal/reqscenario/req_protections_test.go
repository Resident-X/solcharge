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
