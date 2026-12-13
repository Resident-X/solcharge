package protect_test

import (
	"testing"
	"time"

	. "github.com/Resident-X/solcharge/internal/core/protect"
)

var (
	t0       = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	declared = Declared{MaxStops: 5, StopPeriod: time.Hour}
)

// step is one thing the record is told at a tick.
type step struct {
	name string
	do   func(s State, now time.Time) State
}

var (
	// seenStopped and seenRunning are a tick on which the load is seen so; a
	// tick that sees it stopped counts a pending stop, as the core does.
	seenStopped = step{"seen stopped", func(s State, now time.Time) State {
		return s.Observe(declared, Stopped, now).TookEffect(declared, now)
	}}
	seenRunning = step{"seen running", func(s State, now time.Time) State { return s.Observe(declared, Running, now) }}
	commandOff  = step{"commanded off", func(s State, now time.Time) State { return s.Stopped(now) }}
	started     = step{"started", func(s State, now time.Time) State { return s.Started(declared, now) }}
	left        = step{"left its running state", func(s State, now time.Time) State { return s.Left(declared, now) }}
	lost        = step{"lost", func(s State, _ time.Time) State { return s.Lost() }}
	unknown     = step{"returned unknown", func(s State, now time.Time) State { return s.Unknown(now) }}
)

// REQ-PROTECTION-STATE-UNKNOWN-001.C3, DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING:
// every path that marks a stop pending (a command to off, a self-stop seen,
// leaving the running state, a fail-safe stop while lost, a return with the
// run state unknown, being lost again while it is still unknown) counts it
// once when it takes effect, whatever caused it; a load that cannot be
// running makes no stop; one possible stop is counted once however many paths
// mark it; and re-ticking on unchanged evidence counts nothing more.
func TestEveryMarkedStopCountsOnce(t *testing.T) {
	for _, c := range []struct {
		name  string
		begin Found
		steps []step
		want  int
	}{
		{"commanded off", Running, []step{commandOff, seenStopped}, 1},
		{"a self-stop seen", Running, []step{seenRunning, seenStopped}, 1},
		{"left its running state while running", Running, []step{left}, 1},
		{"left its running state while stopped", Stopped, []step{left}, 0},
		{"left its running state while unknown", Unknown, []step{left}, 1},
		{"lost while running, seen stopped", Running, []step{lost, seenStopped}, 1},
		{"lost while running, seen running, then started again", Running,
			[]step{lost, seenRunning, commandOff, started}, 1},
		{"lost while stopped, seen stopped", Stopped, []step{lost, seenStopped}, 0},
		{"lost while unknown, seen stopped", Unknown, []step{lost, seenStopped}, 1},
		{"returned unknown, seen stopped", Stopped, []step{unknown, seenStopped}, 1},
		{"returned unknown, started", Stopped, []step{unknown, started}, 1},
		{"returned unknown, commanded off, seen stopped", Stopped, []step{unknown, commandOff, seenStopped}, 1},
		{"lost while running, returned unknown, seen stopped", Running, []step{lost, unknown, seenStopped}, 1},
		{"lost again while unknown, seen stopped", Running, []step{lost, unknown, lost, seenStopped}, 1},
		{"stopped by the record, lost, returned unknown, lost again, seen stopped", Stopped,
			[]step{lost, unknown, lost, seenStopped}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := Begin(t0, c.begin, c.begin)
			now := t0
			for _, st := range c.steps {
				now = now.Add(time.Minute)
				s = st.do(s, now)
				// A re-tick on the same evidence changes nothing.
				if again := st.do(s, now); len(again.Stops) != len(s.Stops) || again.StopPending != s.StopPending {
					t.Fatalf("re-ticking %q: stops %v pending %v, was %v pending %v", st.name, again.Stops,
						again.StopPending, s.Stops, s.StopPending)
				}
			}
			if len(s.Stops) != c.want || s.StopPending {
				t.Fatalf("stops counted %v (pending %v), want %d and none pending", s.Stops, s.StopPending, c.want)
			}
			for range 3 { // later ticks on which it is still seen as it ends
				now = now.Add(time.Minute)
				if s.Running {
					s = seenRunning.do(s, now)
				} else {
					s = seenStopped.do(s, now)
				}
			}
			if len(s.Stops) != c.want || s.StopPending {
				t.Fatalf("after later ticks: stops counted %v (pending %v), want %d", s.Stops, s.StopPending, c.want)
			}
		})
	}
}

// REQ-PROTECTION-STATE-UNKNOWN-001.C3: the load may run where its record holds
// it running or its run state is unknown, and only there.
func TestMayRun(t *testing.T) {
	for _, c := range []struct {
		f    Found
		want bool
	}{{Running, true}, {Stopped, false}, {Unknown, true}} {
		if got := Begin(t0, c.f, c.f).MayRun(); got != c.want {
			t.Errorf("begun %v: MayRun %v, want %v", c.f, got, c.want)
		}
	}
}
