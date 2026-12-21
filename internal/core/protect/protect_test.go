package protect_test

import (
	"reflect"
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
	// seenStopped and seenRunning are a tick on which the load is judged so,
	// settled past the response time of any start commanded.
	seenStopped = step{"seen stopped", func(s State, now time.Time) State {
		return s.Reconcile(declared, Stopped, true, now)
	}}
	seenRunning = step{"seen running", func(s State, now time.Time) State {
		return s.Reconcile(declared, Running, true, now)
	}}
	commandOff = step{"commanded off", func(s State, now time.Time) State { return s.Stopped(now) }}
	started    = step{"started", func(s State, now time.Time) State { return s.Started(declared, now) }}
	lost       = step{"lost", func(s State, _ time.Time) State { return s.Lost() }}
	unknown    = step{"returned unknown", func(s State, now time.Time) State { return s.Unknown(now) }}
	enforced   = step{"alternative enforces", func(s State, now time.Time) State { return s.Enforced(declared, now) }}
)

// REQ-PROTECTION-STATE-UNKNOWN-001.C3, DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING:
// every path that marks a stop pending (a command to off, a self-stop judged
// level-wise, a fail-safe stop while lost, a return with the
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
		{"a self-stop judged without a change of what was seen", Running, []step{seenStopped}, 1},
		{"a self-stop, then a self-resume, then a self-stop", Running,
			[]step{seenStopped, seenRunning, seenStopped}, 2},
		{"seen stopped while stopped", Stopped, []step{seenStopped}, 0},
		{"started, then seen stopped", Stopped, []step{started, seenStopped}, 1},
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
	s = s.Reconcile(d, Running, true, back)
	if !s.Known || !s.Running || !s.StartedAt.Equal(back) || s.StopPending || len(s.Stops) != 1 {
		t.Fatalf("got known %v running %v started %v pending %v stops %v; want started at the return, the stop counted",
			s.Known, s.Running, s.StartedAt, s.StopPending, s.Stops)
	}
	if d.MayStop(s, back.Add(d.MinOn-time.Second)) || !d.MayStop(s, back.Add(d.MinOn)) {
		t.Fatal("the minimum on time does not run from the return")
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE, DEC-LAYERED-PURE-DECISION-CORE:
// the record follows the run state judged from the data level-wise. A load
// judged running while the record holds it stopped, with no commanded stop it
// has yet to follow, has started by itself; a commanded start not yet past its
// response time is not undone by a judgement of stopped; a commanded stop the
// load still ignores is no new start; and every judgement is a fixed point.
func TestReconcileIsLevelWise(t *testing.T) {
	d := Declared{MinOn: 10 * time.Minute, MinOff: 10 * time.Minute, MaxStops: 5, StopPeriod: time.Hour}
	at := func(m int) time.Time { return coretest.At(time.Duration(m) * time.Minute) }
	type tick struct {
		f       Found
		settled bool
	}
	for _, c := range []struct {
		name        string
		s           State
		ticks       []tick
		running     bool
		started     time.Time
		stops       int
		stopPending bool
	}{
		{"self-resume of a load held stopped", Begin(at(0), Stopped, Stopped),
			[]tick{{Running, true}}, true, at(1), 0, false},
		{"self-stop of a load held running, seen stopped from the start", Begin(at(0), Running, Stopped),
			[]tick{{Stopped, true}}, false, at(0), 1, false},
		{"a commanded start not yet past its response time", Begin(at(0), Stopped, Stopped).Started(d, at(0)),
			[]tick{{Stopped, false}}, true, at(0), 0, false},
		{"a commanded start past its response time, not followed", Begin(at(0), Stopped, Stopped).Started(d, at(0)),
			[]tick{{Stopped, false}, {Stopped, true}}, false, at(0), 1, false},
		{"a commanded stop the load still ignores", Begin(at(0), Running, Running).Stopped(at(0)),
			[]tick{{Running, true}}, false, at(0), 0, true},
		{"a commanded stop, followed, then a self-resume", Begin(at(0), Running, Running).Stopped(at(0)),
			[]tick{{Stopped, true}, {Running, true}}, true, at(2), 1, false},
		{"lost while running, back running", Begin(at(0), Running, Running).Lost(),
			[]tick{{Running, true}}, true, at(0), 0, true},
		{"lost while running, back stopped", Begin(at(0), Running, Running).Lost(),
			[]tick{{Stopped, true}}, false, at(0), 1, false},
		{"an unknown judgement", Begin(at(0), Running, Running), []tick{{Unknown, true}}, true, at(0), 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := c.s
			for i, k := range c.ticks {
				now := at(i + 1)
				s = s.Reconcile(d, k.f, k.settled, now)
				if again := s.Reconcile(d, k.f, k.settled, now); !sameState(again, s) {
					t.Fatalf("tick %d not a fixed point: %+v then %+v", i, s, again)
				}
			}
			if s.Running != c.running || !s.StartedAt.Equal(c.started) || len(s.Stops) != c.stops ||
				s.StopPending != c.stopPending {
				t.Fatalf("got %+v; want running %v started %s, %d stops, pending %v", s, c.running, c.started,
					c.stops, c.stopPending)
			}
		})
	}
}

func sameState(a, b State) bool { return reflect.DeepEqual(a, b) }

// OBL-SAFETY-001.C6: the hold the protections put on a stop or a start ends
// exactly where [Declared.MayStop] and [Declared.MayStart] let it through: held
// one instant before it ends, free at it, and the protection named is the one
// that ends last.
func TestHoldsEndWhereTheProtectionsLetTheChangeThrough(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	const tick = time.Nanosecond
	check := func(t *testing.T, name string, hold func(now time.Time) (Hold, bool), may func(now time.Time) bool, now time.Time, what string, ends time.Time) {
		t.Helper()
		h, ok := hold(now)
		if !ok || h.What != what || !h.Ends.Equal(ends) {
			t.Fatalf("%s: hold %+v (%v), want %q until %v", name, h, ok, what, ends)
		}
		if may(ends.Add(-tick)) {
			t.Errorf("%s: the protections let the change through before the hold ends", name)
		}
		if !may(ends) {
			t.Errorf("%s: the protections still hold at the end the hold reports", name)
		}
		if _, ok := hold(ends); ok {
			t.Errorf("%s: a hold is reported at its end", name)
		}
	}
	t.Run("minimum on time", func(t *testing.T) {
		d := Declared{MinOn: 5 * time.Minute}
		s := State{Begun: t0, Known: true, Running: true, StartedAt: t0}
		check(t, "stop", func(n time.Time) (Hold, bool) { return d.StopHold(s, n) }, func(n time.Time) bool { return d.MayStop(s, n) },
			t0.Add(time.Minute), HoldMinOn, t0.Add(5*time.Minute))
	})
	t.Run("minimum off time", func(t *testing.T) {
		d := Declared{MinOff: 3 * time.Minute}
		s := State{Begun: t0, Known: true, StoppedAt: t0}
		check(t, "start", func(n time.Time) (Hold, bool) { return d.StartHold(s, n) }, func(n time.Time) bool { return d.MayStart(s, n) },
			t0.Add(time.Minute), HoldMinOff, t0.Add(3*time.Minute))
	})
	t.Run("limit on stops, the earliest counted stop leaving the period", func(t *testing.T) {
		d := Declared{MaxStops: 2, StopPeriod: time.Hour}
		begun := t0.Add(-2 * time.Hour) // stops before the core began no longer count
		s := State{Begun: begun, Known: true, Running: true, StartedAt: begun,
			Stops: []time.Time{t0.Add(-10 * time.Minute), t0.Add(-5 * time.Minute)}}
		check(t, "stop", func(n time.Time) (Hold, bool) { return d.StopHold(s, n) }, func(n time.Time) bool { return d.MayStop(s, n) },
			t0, HoldMaxStops, t0.Add(50*time.Minute))
	})
	t.Run("limit on stops, the stops before the core began taken as reaching it", func(t *testing.T) {
		d := Declared{MaxStops: 2, StopPeriod: time.Hour}
		s := State{Begun: t0, Known: true, Running: true, StartedAt: t0}
		check(t, "stop", func(n time.Time) (Hold, bool) { return d.StopHold(s, n) }, func(n time.Time) bool { return d.MayStop(s, n) },
			t0.Add(time.Minute), HoldMaxStops, t0.Add(time.Hour))
	})
	t.Run("both: the one that ends last is named", func(t *testing.T) {
		d := Declared{MinOn: 90 * time.Minute, MaxStops: 1, StopPeriod: time.Hour}
		s := State{Begun: t0, Known: true, Running: true, StartedAt: t0}
		check(t, "stop", func(n time.Time) (Hold, bool) { return d.StopHold(s, n) }, func(n time.Time) bool { return d.MayStop(s, n) },
			t0.Add(time.Minute), HoldMinOn, t0.Add(90*time.Minute))
		d = Declared{MinOn: 30 * time.Minute, MaxStops: 1, StopPeriod: time.Hour}
		check(t, "stop", func(n time.Time) (Hold, bool) { return d.StopHold(s, n) }, func(n time.Time) bool { return d.MayStop(s, n) },
			t0.Add(time.Minute), HoldMaxStops, t0.Add(time.Hour))
	})
	t.Run("a change nothing holds", func(t *testing.T) {
		d := Declared{MinOn: time.Minute, MinOff: time.Minute}
		s := State{Begun: t0, Known: true, StartedAt: t0, StoppedAt: t0}
		if _, ok := d.StopHold(s, t0.Add(time.Minute)); ok {
			t.Errorf("a stop after the minimum on time is held")
		}
		if _, ok := d.StartHold(s, t0.Add(time.Minute)); ok {
			t.Errorf("a start after the minimum off time is held")
		}
	})
}

// REQ-SELF-STOPPED-LOAD-001.C1, REQ-PROTECTION-STATE-UNKNOWN-001.C3: whether the
// load has been seen running since the last start was commanded is set where it
// is judged running and kept through a stop it makes by itself, and cleared by
// a commanded start or stop, a lost link and an unknown run state.
func TestSeenRunningSinceTheLastCommandedStart(t *testing.T) {
	now := coretest.T0
	s := Begin(now, Stopped, Stopped)
	if s.SeenRunning {
		t.Fatal("a load found stopped is not seen running")
	}
	s = s.Started(declared, now)
	if s.SeenRunning {
		t.Fatal("a start commanded to a load not yet seen running")
	}
	s = s.Reconcile(declared, Running, true, now.Add(time.Minute))
	if !s.SeenRunning {
		t.Fatal("a load commanded to start and judged running is seen running")
	}
	s = s.Reconcile(declared, Stopped, true, now.Add(2*time.Minute))
	if !s.SeenRunning || s.Running {
		t.Fatalf("a stop by itself: %+v, want it still seen running under the command it stopped under", s)
	}
	if got := s.Started(declared, now.Add(9*time.Minute)); got.SeenRunning {
		t.Error("a commanded start is a new command not yet followed")
	}
	if got := s.Lost(); got.SeenRunning {
		t.Error("a lost link ends the command it was seen running under")
	}
	if got := s.Unknown(now.Add(3 * time.Minute)); got.SeenRunning {
		t.Error("an unknown run state is not seen running")
	}
	run := Begin(now, Running, Running).Stopped(now.Add(time.Minute))
	if run.SeenRunning {
		t.Error("a stop commanded to the load ends the command it was seen running under")
	}
	if b := Begin(now, Running, Unknown); b.SeenRunning {
		t.Error("a load taken as running on a command alone, not seen, is not seen running")
	}
	if b := Begin(now, Running, Running); !b.SeenRunning {
		t.Error("a load found running is seen running")
	}
	itself := Begin(now, Stopped, Stopped).Reconcile(declared, Running, true, now.Add(time.Minute))
	if !itself.SeenRunning || !itself.Running {
		t.Errorf("a load that starts by itself: %+v, want it seen running", itself)
	}
}
