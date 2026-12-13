package protect_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/coretest"
	. "github.com/Resident-X/solcharge/internal/core/protect"
)

var declared = Declared{MaxStops: 5, StopPeriod: time.Hour}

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
	enforced    = step{"alternative enforces", func(s State, now time.Time) State { return s.Enforced(declared, now) }}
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
		{"commanded off, still seen running, lost, seen running on its return", Running,
			[]step{seenRunning, commandOff, seenRunning, lost, seenRunning}, 1},
		{"commanded off, alternative enforces, seen stopped", Running, []step{commandOff, enforced, seenStopped}, 1},
		{"lost while running, seen running, alternative engaged, commanded off, seen stopped", Running,
			[]step{lost, seenRunning, enforced, commandOff, seenStopped}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := Begin(coretest.T0, c.begin, c.begin)
			now := coretest.T0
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
		if got := Begin(coretest.T0, c.f, c.f).MayRun(); got != c.want {
			t.Errorf("begun %v: MayRun %v, want %v", c.f, got, c.want)
		}
	}
}

// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING: the alternative reduction
// enforces only the core's own commanded stop. A possible stop of a load that
// may run (lost while running, or its run state unknown) stays pending and
// uncounted; a commanded stop counts once, and again changes nothing.
func TestEnforcedCountsOnlyTheCommandedStop(t *testing.T) {
	now := coretest.At(time.Minute)
	for _, c := range []struct {
		name        string
		s           State
		want        int
		wantPending bool
	}{
		{"possible stop, lost while running", Begin(coretest.T0, Running, Running).Lost(), 0, true},
		{"possible stop, run state unknown", Begin(coretest.T0, Running, Running).Unknown(coretest.T0), 0, true},
		{"commanded stop", Begin(coretest.T0, Running, Running).Stopped(coretest.T0), 1, false},
		{"nothing pending", Begin(coretest.T0, Stopped, Stopped), 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := c.s
			for range 3 {
				s = s.Enforced(declared, now)
				if len(s.Stops) != c.want || s.StopPending != c.wantPending {
					t.Fatalf("stops %v pending %v, want %d pending %v", s.Stops, s.StopPending, c.want, c.wantPending)
				}
			}
		})
	}
}

// DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING, OBL-SAFETY-001.C6: a load seen
// running on its return from a lost link while the record holds it stopped
// has started then, so its minimum on time runs from the return.
func TestSeenRunningOnReturnWhileHeldStoppedHasStarted(t *testing.T) {
	d := Declared{MinOn: 10 * time.Minute, StopPeriod: time.Hour}
	s := Begin(coretest.T0, Running, Running).Stopped(coretest.At(time.Minute)).Lost()
	back := coretest.At(5 * time.Minute)
	s = s.Observe(d, Running, back)
	if !s.Known || !s.Running || !s.StartedAt.Equal(back) || s.StopPending || len(s.Stops) != 1 {
		t.Fatalf("got known %v running %v started %v pending %v stops %v; want started at the return, the stop counted",
			s.Known, s.Running, s.StartedAt, s.StopPending, s.Stops)
	}
	if d.MayStop(s, back.Add(d.MinOn-time.Second)) || !d.MayStop(s, back.Add(d.MinOn)) {
		t.Fatal("the minimum on time does not run from the return")
	}
}
