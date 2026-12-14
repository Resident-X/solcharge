package loop_test

import (
	"bytes"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// REQ-DECISION-TIMING-001.C3, OBL-SAFETY-001.C4: a gap in deciding longer
// than the bound is a stall of the system: one line is logged as it begins,
// naming when the gap began, and one as it ends, naming how long it lasted,
// and the loop holds it for later readers. While it lasts no command is sent
// or re-sent from a decision older than the bound, a measurement arriving
// meanwhile included, so each load's own fail-safe takes over; the first
// decision taken within the bound again ends it.
func TestStallReportedAndCleared(t *testing.T) {
	r := newRig(t, load.Passes{"car": true})
	r.loop.Start()
	before := len(r.car.Sent())
	r.rec.slow = 12 * time.Second
	r.clock.Advance(2500 * time.Millisecond) // the periodic decision, 12 s late
	if s := r.loop.Stall(); !s.Active || !s.Began.Equal(t0) {
		t.Errorf("after a decision 12 s late the loop holds %+v, want an active stall begun at the start", s)
	}
	r.measure() // a measurement during the stall, decided on as late
	if n := len(r.car.Sent()); n != before {
		t.Errorf("%d commands sent from decisions older than the bound", n-before)
	}
	r.rec.slow = 0
	r.clock.Advance(5 * time.Second)
	s := r.loop.Stall()
	if s.Active || !s.Began.Equal(t0) || !s.Ended.Equal(t0.Add(29*time.Second)) || s.Lasted != 29*time.Second {
		t.Errorf("after deciding resumed the loop holds %+v, want a stall from the start lasting 29s", s)
	}
	if len(r.car.Sent()) == before {
		t.Error("no command was sent once deciding resumed")
	}
	lines := r.lines()
	if len(lines) != 2 || !strings.Contains(lines[0], "stalled") || !strings.Contains(lines[1], "resumed") {
		t.Fatalf("the log holds %q, want one line as the stall began and one as it ended", lines)
	}
	if !strings.Contains(lines[0], "since 2026-06-01 11:00:00 BST") || !strings.Contains(lines[1], "began at 2026-06-01 11:00:00 BST and lasted 29s") {
		t.Errorf("the lines do not name, in local time, when the stall began and how long it lasted: %q", lines)
	}
}

// REQ-DECISION-TIMING-001.C3: two overlapping causes of delay, a host that
// ran nothing for 40 s and a decision then taken late, report one stall.
func TestOverlappingCausesReportOneStall(t *testing.T) {
	r := newRig(t, load.Passes{"car": true})
	r.loop.Start()
	r.clock.Skip(40 * time.Second)
	r.rec.slow = 8 * time.Second
	r.clock.Advance(0) // the overdue decision runs, late, and itself takes 8 s
	r.rec.slow = 0
	r.clock.Advance(10 * time.Second)
	if s := r.loop.Stall(); s.Active || s.Lasted != 50500*time.Millisecond {
		t.Errorf("the loop holds %+v, want one stall of 50.5s, ended", s)
	}
	if lines := r.lines(); len(lines) != 2 {
		t.Errorf("the log holds %q, want one stall's two lines", lines)
	}
}

// REQ-DECISION-TIMING-001.C3: a gap with nothing run at all, as on a
// suspended host, is reported once deciding resumes, with how long it
// lasted.
func TestSuspendedHostReportsStall(t *testing.T) {
	r := newRig(t, load.Passes{"car": true})
	r.loop.Start()
	r.clock.Advance(time.Minute)
	r.clock.Skip(40 * time.Second)
	r.clock.Advance(time.Second)
	if s := r.loop.Stall(); s.Active || s.Lasted < 40*time.Second {
		t.Errorf("the loop holds %+v, want an ended stall of over 40s", s)
	}
	if lines := r.lines(); len(lines) != 2 {
		t.Errorf("the log holds %q, want the stall's two lines", lines)
	}
}

// blockingWriter blocks every write until it is released.
type blockingWriter struct {
	release chan struct{}
	mu      sync.Mutex
	buf     bytes.Buffer
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	<-w.release
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *blockingWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// rigOn is a loop over one in-memory load on the given clock and log, with
// the decision bound configured at b.
func rigOn(t *testing.T, c clock.Clock, b time.Duration, w interface{ Write([]byte) (int, error) }, rec *recorder) *loop.Loop {
	t.Helper()
	inst, rep := config.Parse([]byte(fixture+"tuning:\n  decision_bound: "+b.String()+"\n"), device.Compiled())
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	car := loadtest.Following(c.Now, t0.Add(-time.Hour))
	loads, err := load.New(inst, c, simsite.New(c), map[string]load.Driver{"car": car})
	if err != nil {
		t.Fatal(err)
	}
	return loop.New(loop.Options{Clock: c, Loads: loads.Control, Log: w, Passes: load.Passes{"car": true}, Steps: func(string) loop.Step { return rec }})
}

// REQ-DECISION-TIMING-001.C3: reporting never makes deciding wait: with the
// log blocked, a stall begins and ends and deciding carries on.
func TestReportingNeverMakesDecidingWait(t *testing.T) {
	c := simsite.NewVirtual(t0)
	check := safetycheck.New(t)
	check.Gated()
	rec := &recorder{check: check, clock: c}
	w := &blockingWriter{release: make(chan struct{})}
	l := rigOn(t, c, bound, w, rec)
	l.Start()
	c.Skip(40 * time.Second)
	c.Advance(time.Minute)
	if s := l.Stall(); s.Active || s.Lasted < 40*time.Second {
		t.Errorf("with the log blocked the loop holds %+v, want the stall ended", s)
	}
	if n := len(rec.decisions()); n < 20 {
		t.Errorf("with the log blocked %d decisions were taken in a minute", n)
	}
	close(w.release)
	l.Stop()
	if got := strings.Count(w.String(), "\n"); got != 2 {
		t.Errorf("the log holds %q once released, want the stall's two lines", w.String())
	}
}

// syncBuffer is a log safe to read while the loop writes it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// REQ-DECISION-TIMING-001.C3: on the real clock, a decision that hangs is
// reported as a stall while it hangs, without waiting for deciding to
// resume, and the stall ends once a decision is taken within the bound
// again.
func TestHungDecisionReportedWhileItHangs(t *testing.T) {
	check := safetycheck.New(t)
	check.Gated()
	block := make(chan struct{})
	rec := &recorder{check: check, block: block}
	log := &syncBuffer{}
	l := rigOn(t, clock.Real{}, 100*time.Millisecond, log, rec)
	go l.Start()
	waitFor := func(what string) {
		t.Helper()
		for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if strings.Contains(log.String(), what) {
				return
			}
		}
		t.Fatalf("no %q line within 3 s; the log holds %q", what, log.String())
	}
	waitFor("stalled")
	if !l.Stall().Active {
		t.Error("the loop does not hold the stall while the decision hangs")
	}
	rec.mu.Lock()
	rec.block = nil
	rec.mu.Unlock()
	close(block)
	waitFor("resumed")
	l.Stop()
}

// REQ-DECISION-TIMING-001.C3: the stall lines are for the installer on the
// host: plain words they can act on, one line each, with no graph
// identifiers or source names.
func TestStallLinesInPlainWords(t *testing.T) {
	r := newRig(t, load.Passes{"car": true})
	r.loop.Start()
	r.rec.slow = 12 * time.Second
	r.clock.Advance(2500 * time.Millisecond)
	r.rec.slow = 0
	r.clock.Advance(10 * time.Second)
	lines := r.lines()
	if len(lines) != 2 {
		t.Fatalf("the log holds %q, want two lines", lines)
	}
	internal := regexp.MustCompile(`\b(REQ|OBL|JRN|PER|DEC|DEF|SOL|TSK|DEL|RM)-|\.go\b|internal/|loop\.|core\.|[A-Z][a-z]+[A-Z]\w*|\bnil\b|%!|\{|\}`)
	for _, l := range lines {
		if m := internal.FindString(l); m != "" {
			t.Errorf("%q names %q, which an installer cannot act on", l, m)
		}
	}
	for _, want := range []string{"no decision has been taken since", "fail-safe", "deciding has resumed", "lasted"} {
		if !strings.Contains(strings.Join(lines, "\n"), want) {
			t.Errorf("the lines do not say %q: %q", want, lines)
		}
	}
}

// slowSend is a driver whose send, once armed, takes the given time on the
// virtual clock before it reaches the device: time spent inside the gate's
// pass, after the loop checked the decision's age.
type slowSend struct {
	*loadtest.Memory
	clock *simsite.Virtual
	mu    sync.Mutex
	slow  time.Duration
}

func (d *slowSend) Send(p load.Passed) error {
	d.mu.Lock()
	slow := d.slow
	d.slow = 0
	d.mu.Unlock()
	if slow > 0 {
		d.clock.Skip(slow)
	}
	return d.Memory.Send(p)
}

// OBL-SAFETY-001.C4, REQ-DECISION-TIMING-001.C3: no command is sent from a
// decision older than the bound, time spent passing and sending included. A
// decision taken in time whose pass runs past the bound sends nothing: the
// decision is dropped, the core's state is not written back, so the next
// decision starts from the same state, and a stall begins.
func TestLateSendInsideThePassIsDropped(t *testing.T) {
	var slow *slowSend
	r := newRigWith(t, load.Passes{"car": true}, func(m *loadtest.Memory) load.Driver {
		slow = &slowSend{Memory: m}
		return slow
	})
	slow.clock = r.clock
	r.loop.Start()
	r.clock.Advance(5 * time.Second) // decisions in time
	before, n := len(r.car.Sent()), len(r.rec.decisions())
	if s := r.loop.Stall(); s.Active || before == 0 {
		t.Fatalf("setup: stall %+v, %d commands sent", s, before)
	}
	// Arm the slow send from the decision step, so the loop's own check of
	// the decision's age passes and only the send inside the pass runs late:
	// the driver refuses the command as past its deadline.
	r.rec.mu.Lock()
	r.rec.arm = func() { slow.mu.Lock(); slow.slow = 2 * bound; slow.mu.Unlock() }
	r.rec.mu.Unlock()
	r.measure()
	ds := r.rec.decisions()
	if len(ds) != n+1 || ds[n].sent {
		t.Fatalf("the late decision was written back as sent: %+v", ds[n:])
	}
	if got := len(r.car.Sent()); got != before {
		t.Errorf("%d commands sent from a decision whose pass ran past the bound", got-before)
	}
	if s := r.loop.Stall(); !s.Active {
		t.Errorf("the loop holds %+v after a send past the bound, want an active stall", s)
	}
	r.clock.Advance(5 * time.Second) // the next decision, in time again
	ds = r.rec.decisions()
	if len(ds) < n+2 || !reflect.DeepEqual(ds[n+1].prev, ds[n].prev) {
		t.Errorf("the next decision starts from %+v, want the state before the dropped one, %+v", ds[n+1].prev, ds[n].prev)
	}
	if len(r.car.Sent()) == before {
		t.Error("no command was sent once deciding was in time again")
	}
	r.lines()
}

// REQ-DECISION-TIMING-001.C3: a gap between decisions equal to the configured
// bound is not a stall, and one nanosecond more is: the stall is reported,
// naming when the gap began, and ends with the decision that follows it.
func TestGapBetweenDecisionsOfExactlyTheBoundIsNotAStall(t *testing.T) {
	for _, c := range []struct {
		name  string
		gap   time.Duration
		stall bool
	}{
		{"a gap a nanosecond inside the bound", bound - time.Nanosecond, false},
		{"a gap of exactly the bound", bound, false},
		{"a gap a nanosecond over the bound", bound + time.Nanosecond, true},
		{"a gap of twice the bound", 2 * bound, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, load.Passes{"car": true})
			r.loop.Start()
			r.clock.Skip(c.gap)
			r.clock.Advance(0) // the overdue decision runs, taken c.gap after the last
			s := r.loop.Stall()
			if s.Active {
				t.Errorf("the loop holds %+v, want no stall left active", s)
			}
			lines := r.lines()
			if !c.stall {
				if !s.Began.IsZero() || s.Lasted != 0 || len(lines) != 0 {
					t.Errorf("a gap of %s holds %+v and logged %q, want no stall", c.gap, s, lines)
				}
				return
			}
			if !s.Began.Equal(t0) || s.Lasted != c.gap || len(lines) != 2 || !strings.Contains(lines[0], "stalled") || !strings.Contains(lines[1], "resumed") {
				t.Errorf("a gap of %s holds %+v and logged %q, want a stall from the start lasting %s with its two lines", c.gap, s, lines, c.gap)
			}
		})
	}
}

// REQ-DECISION-TIMING-001.C3, OBL-SAFETY-001.C4: a decision that takes
// exactly the bound sends its command and is not a stall; one that takes a
// nanosecond more is dropped, sends nothing and is a stall.
func TestSlowDecisionOfExactlyTheBoundIsNotAStall(t *testing.T) {
	for _, c := range []struct {
		name  string
		slow  time.Duration
		stall bool
	}{
		{"a decision a nanosecond inside the bound", bound - time.Nanosecond, false},
		{"a decision of exactly the bound", bound, false},
		{"a decision a nanosecond over the bound", bound + time.Nanosecond, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, load.Passes{"car": true})
			r.loop.Start()
			r.clock.Advance(time.Second) // decisions in time
			n := len(r.rec.decisions())
			r.rec.slow = c.slow
			r.measure() // a decision, c.slow long
			r.rec.slow = 0
			ds := r.rec.decisions()
			if len(ds) != n+1 {
				t.Fatalf("%d decisions after the slow one, want %d", len(ds), n+1)
			}
			if ds[n].sent == c.stall {
				t.Errorf("a decision of %s: sent %v, want %v", c.slow, ds[n].sent, !c.stall)
			}
			if s := r.loop.Stall(); s.Active != c.stall {
				t.Errorf("a decision of %s: the loop holds %+v, want active %v", c.slow, s, c.stall)
			}
			if lines := r.lines(); c.stall != (len(lines) > 0) {
				t.Errorf("a decision of %s logged %q, want a stall's line: %v", c.slow, lines, c.stall)
			}
		})
	}
}

// REQ-DECISION-TIMING-001.C3: a decision that is still being taken when the
// bound has passed since the last one began, but began within the bound of it
// and finishes within the bound of its own start, is no stall: the watchdog
// judges from the start of the decision in progress, so nothing is reported
// for a command no older than the bound.
func TestDecisionInProgressIsNotAStallWithinItsOwnBound(t *testing.T) {
	r := newRig(t, load.Passes{"car": true})
	r.loop.Start()
	r.rec.slow, r.rec.timed = bound-100*time.Millisecond, true
	r.clock.Advance(bound / 2) // the periodic decision, begun half a bound after the last, runs for nearly a bound
	r.rec.slow = 0
	ds := r.rec.decisions()
	if last := ds[len(ds)-1]; !last.sent {
		t.Fatalf("the decision begun within the bound and finished within its own was dropped: %+v", last)
	}
	if s := r.loop.Stall(); s.Active || !s.Began.IsZero() {
		t.Errorf("the loop holds %+v, want no stall: no decision was older than the bound", s)
	}
	if lines := r.lines(); len(lines) != 0 {
		t.Errorf("the log holds %q, want no stall reported", lines)
	}
}

// REQ-DECISION-TIMING-001.C3: a decision that begins part-way through the gap
// since the last one and never returns is no stall until a bound has passed
// since it began, and is reported then, not later: the watchdog looks again
// from the start of the decision in progress. The stall is held as begun at
// the last decision taken.
func TestHungDecisionBegunMidGapIsReportedAtItsOwnBound(t *testing.T) {
	r := newRig(t, load.Passes{"car": true})
	r.loop.Start() // the last decision taken: at t0
	block := make(chan struct{})
	r.rec.mu.Lock()
	r.rec.block = block
	r.rec.mu.Unlock()
	done := make(chan struct{})
	go func() { // the periodic decision, begun half a bound after the last, never returns
		defer close(done)
		r.clock.Advance(bound / 2)
	}()
	for end := time.Now().Add(3 * time.Second); len(r.rec.decisions()) < 2; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the periodic decision did not begin")
		}
	}
	began := t0.Add(bound / 2)
	r.clock.Advance(bound/2 + time.Millisecond) // a bound and a millisecond after the last decision
	if s := r.loop.Stall(); s.Active {
		t.Errorf("at the last decision plus the bound the loop holds %+v, want no stall: the hung decision began only half a bound ago", s)
	}
	r.clock.Advance(bound/2 - time.Millisecond) // a bound since the hung decision began
	if s := r.loop.Stall(); s.Active {
		t.Errorf("a bound after the hung decision began the loop holds %+v, want no stall yet", s)
	}
	r.clock.Advance(time.Millisecond)
	if now := r.clock.Now(); !now.Equal(began.Add(bound + time.Millisecond)) {
		t.Fatalf("the clock reads %s, want a bound and a millisecond after the hung decision began", now)
	}
	if s := r.loop.Stall(); !s.Active || !s.Began.Equal(t0) {
		t.Errorf("a bound and a millisecond after the hung decision began the loop holds %+v, want an active stall begun at the last good decision", s)
	}
	r.rec.mu.Lock()
	r.rec.block = nil
	r.rec.mu.Unlock()
	close(block)
	<-done
	r.loop.Stop()
}
