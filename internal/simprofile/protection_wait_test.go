package simprofile_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/load"
)

// watched is the on/off load's driver as the check's waits are observed at it:
// when its control stopped being refreshed, and, once set, a draw reading
// that stops arriving or a link that is lost.
type watched struct {
	load.Driver
	now func() time.Time

	mu       sync.Mutex
	stopped  []time.Time // each time refreshing was stopped
	frozen   *load.Report
	freeze   bool
	linkless bool
}

func (w *watched) SetRefreshing(on bool) {
	w.mu.Lock()
	if !on {
		w.stopped = append(w.stopped, w.now())
	}
	w.mu.Unlock()
	w.Driver.(load.Refresher).SetRefreshing(on)
}

func (w *watched) Report() load.Report {
	r := w.Driver.Report()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.freeze {
		if w.frozen == nil {
			w.frozen = &r
		}
		r.Draw = w.frozen.Draw
	}
	if w.linkless {
		r.Link = time.Time{}
	}
	return r
}

func (w *watched) set(f func(*watched)) { w.mu.Lock(); defer w.mu.Unlock(); f(w) }

// refreshStops are the times refreshing was stopped.
func (w *watched) refreshStops() []time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.stopped)
}

type said struct {
	at   time.Time
	line string
}

type sent struct {
	at      time.Time
	command string
}

// waitRun is one check of the on/off load and what was seen at the device.
type waitRun struct {
	r     *rig
	w     *watched
	seen  int // the device's commands read so far
	sent  []sent
	lines []said
	// on and line are given each poll and each waiting line.
	on     func(x *waitRun)
	line   func(x *waitRun, l string)
	cancel context.CancelFunc
	rec    commission.Record
}

// noProgress takes the on/off load's progress away, so the check does not hold
// the load at the top of its range to watch it move.
var noProgress = [][3]string{
	{"sw.yaml", "  progress_unit: kWh\n", ""},
	{"sw.yaml", "  progress:\n    topic: progress\n    field: kwh\n", ""},
	{"site.yaml", "    progress_rate:\n      min_per_hour: 2\n      max_per_hour: 6\n", ""},
}

// protected is a rig whose on/off device type declares the protections given,
// with any more edits of the fixture made.
func protected(t *testing.T, protections string, more ...[3]string) *waitRun {
	t.Helper()
	x := &waitRun{}
	var clk func() time.Time
	edits := append([][3]string{{"sw.yaml", "    min_on: 1s\n    min_off: 1s\n", protections}}, noProgress...)
	edits = append(edits, more...)
	x.r = newRigWrapping(t, func(n string, d load.Driver) load.Driver {
		if n != "sw" {
			return d
		}
		x.w = &watched{Driver: d, now: func() time.Time { return clk() }}
		return x.w
	}, edits...)
	clk = x.r.clk.Now
	x.r.sleep(30 * time.Second)
	return x
}

// begin makes the gate see the loads, so what it knows of them dates from now.
func (x *waitRun) begin() time.Time {
	x.r.paths.Commissioning.Pass(nil, x.r.paths.Commissioning.Snapshot(), nil)
	return x.r.clk.Now()
}

// startLoad waits out the start protection of a load found stopped, and starts
// it through the gate, giving the time of the start.
func (x *waitRun) startLoad(t *testing.T) time.Time {
	t.Helper()
	x.begin()
	x.r.sleep(10 * time.Second)
	p := x.r.paths.Commissioning.Pass([]load.Issued{{Load: "sw", Command: load.Command{Kind: load.OnOff, W: 2000}}},
		x.r.paths.Commissioning.Snapshot(), nil)[0]
	if p.Held() || p.Reason() != "" {
		t.Fatalf("the setup start was not passed: %v %q", p.Command(), p.Reason())
	}
	x.r.a.Quiesce()
	return x.r.clk.Now()
}

// read takes the commands the device has been given since the last read.
func (x *waitRun) read() {
	x.r.a.Quiesce()
	got := x.r.fleet.Device("sw").Commands()
	for ; x.seen < len(got); x.seen++ {
		x.sent = append(x.sent, sent{x.r.clk.Now(), got[x.seen]})
	}
}

// check runs the commissioning check on the on/off load.
func (x *waitRun) check() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	x.cancel = cancel
	x.seen = len(x.r.fleet.Device("sw").Commands())
	x.rec = commission.Run(ctx, commission.Env{Path: x.r.paths.Commissioning, Load: "sw",
		Sleep: func(d time.Duration) {
			x.read()
			if x.on != nil {
				x.on(x)
			}
			x.r.sleep(d)
		},
		Notify: func(l string) {
			x.lines = append(x.lines, said{x.r.clk.Now(), l})
			if x.line != nil {
				x.line(x, l)
			}
		}})
	x.read()
}

// times are when the device was given command, each run of repeats counted
// once.
func (x *waitRun) times(command string) []time.Time {
	var out []time.Time
	last := ""
	for _, s := range x.sent {
		if s.command == command && last != command {
			out = append(out, s.at)
		}
		last = s.command
	}
	return out
}

// waiting are the lines said of a wait before the change named.
func (x *waitRun) waiting(before string) []said {
	var out []said
	for _, l := range x.lines {
		if strings.Contains(l.line, " before "+before+";") {
			out = append(out, l)
		}
	}
	return out
}

func (x *waitRun) drawW() float64 { return x.r.fleet.Device("sw").DrawW(x.r.clk.Now()) }

// JRN-CONFIGURE-SITE-001.C9, REQ-COMMISSIONING-CHECK-001.C3,
// OBL-SAFETY-001.C6: a load found running inside its minimum on time is not
// stopped until it has passed: the stop that opens the check is sent on the
// poll on which it ends, and at once where it has ended.
func TestTheOpeningStopWaitsOutTheMinimumOnTime(t *testing.T) {
	const minOn = 2 * time.Minute
	for _, c := range []struct {
		name string
		age  time.Duration // how long the load has run when the check begins
		left string        // the time the line says is left; empty for no wait
	}{
		{"well inside the minimum on time", 30 * time.Second, "2 minutes"},
		{"over a minute left", minOn - 61*time.Second, "2 minutes"},
		{"a minute left", minOn - time.Minute, "1 minute"},
		{"just under a minute left", minOn - 59*time.Second, "59 seconds"},
		{"a second short of the minimum on time", minOn - time.Second, "1 second"},
		{"at the minimum on time", minOn, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := protected(t, "    min_on: 2m\n    min_off: 1s\n")
			started := x.startLoad(t)
			x.r.sleep(c.age)
			begun := x.r.clk.Now()
			x.check()
			if !x.rec.Passed {
				t.Fatalf("the check did not pass: %v\n%s", kinds(x.rec), commission.Report("sw", x.rec, "site.yaml"))
			}
			offs := x.times("OFF")
			if len(offs) == 0 {
				t.Fatal("the check never stopped the load")
			}
			want := started.Add(minOn)
			if begun.After(want) {
				want = begun
			}
			if !offs[0].Equal(want) {
				t.Errorf("the load was stopped %s after its start, want %s", offs[0].Sub(started), want.Sub(started))
			}
			var opening []said
			for _, l := range x.waiting("switching it off") {
				if !l.at.After(offs[0]) {
					opening = append(opening, l)
				}
			}
			if c.left == "" {
				if len(opening) != 0 {
					t.Errorf("a wait was announced with nothing held: %+v", opening)
				}
				return
			}
			want1 := "load sw: waiting " + c.left + " for its minimum on time of 2 minutes before switching it off; interrupting the command cancels the check and leaves the load running"
			if len(opening) != 1 || opening[0].line != want1 {
				t.Errorf("the waiting lines were %+v, want only %q", opening, want1)
			}
		})
	}
}

// JRN-CONFIGURE-SITE-001.C9, REQ-COMMISSIONING-CHECK-001.C3,
// OBL-SAFETY-001.C6: the check ceases to refresh the load for its device
// fail-safe only once the minimum on time has passed since it started it, and
// switches it off at its end only once it has passed since it started it
// again; it then passes with the load off.
func TestTheFailSafeStopAndTheFinalSwitchOffWaitOutTheMinimumOnTime(t *testing.T) {
	const minOn = 10 * time.Minute
	x := protected(t, "    min_on: 10m\n    min_off: 1s\n")
	x.check()
	if !x.rec.Passed || !x.rec.FailSafe.Observed {
		t.Fatalf("the check did not pass: %v\n%s", kinds(x.rec), commission.Report("sw", x.rec, "site.yaml"))
	}
	ons, offs, ceased := x.times("ON"), x.times("OFF"), x.w.refreshStops()
	if len(ons) != 2 || len(ceased) != 1 || len(offs) < 2 {
		t.Fatalf("starts %v, refresh stops %v, stops %v", ons, ceased, offs)
	}
	if got := ceased[0].Sub(ons[0]); got != minOn {
		t.Errorf("refreshing stopped %s after the start, want %s", got, minOn)
	}
	if got := offs[len(offs)-1].Sub(ons[1]); got != minOn {
		t.Errorf("the load was switched off %s after its restart, want %s", got, minOn)
	}
	for _, before := range []string{"letting its device fail-safe stop it", "switching it off"} {
		l := x.waiting(before)
		if len(l) != 1 || !strings.HasPrefix(l[0].line, "load sw: waiting 10 minutes for its minimum on time of 10 minutes before ") {
			t.Errorf("the lines of the wait before %s were %+v", before, l)
		}
	}
	x.r.sleep(30 * time.Second)
	if w := x.drawW(); w != 0 {
		t.Errorf("the load was left drawing %.0f W", w)
	}
}

// JRN-CONFIGURE-SITE-001.C9: a protection that has passed before each stop
// holds nothing, so nothing is announced.
func TestAShortMinimumOnTimeHoldsNoStop(t *testing.T) {
	x := protected(t, "    min_on: 5s\n    min_off: 1s\n")
	x.check()
	if !x.rec.Passed {
		t.Fatalf("the check did not pass: %v", kinds(x.rec))
	}
	if got := append(x.waiting("switching it off"), x.waiting("letting its device fail-safe stop it")...); len(got) != 0 {
		t.Errorf("waits were announced: %+v", got)
	}
}

// JRN-CONFIGURE-SITE-001.C9, OBL-SAFETY-001.C6: a limit on stops holds the
// fail-safe stop until the stops before the system began, taken as reaching
// the limit, have left the period.
func TestTheLimitOnStopsHoldsTheFailSafeStop(t *testing.T) {
	x := protected(t, "    min_on: 1s\n    min_off: 1s\n    max_stops: 3\n    stop_period: 20m\n")
	begun := x.begin()
	x.check()
	if !x.rec.Passed {
		t.Fatalf("the check did not pass: %v\n%s", kinds(x.rec), commission.Report("sw", x.rec, "site.yaml"))
	}
	ceased := x.w.refreshStops()
	if len(ceased) != 1 || !ceased[0].Equal(begun.Add(20*time.Minute)) {
		t.Errorf("refreshing stopped at %v, want only once, 20 minutes after %v", ceased, begun)
	}
	// The load found stopped is not waited for to be stopped.
	if got := x.waiting("switching it off"); len(got) != 0 {
		t.Errorf("a stopped load was waited for: %+v", got)
	}
	l := x.waiting("letting its device fail-safe stop it")
	if len(l) != 1 || !strings.Contains(l[0].line, " for its limit on stops (3 in 20 minutes) before ") {
		t.Errorf("the waiting lines were %+v", l)
	}
}

// JRN-CONFIGURE-SITE-001.C9, REQ-COMMISSIONING-CHECK-001.C3: cancelling
// during a wait makes no held change: a running load is left running, a
// stopped one stays stopped, and the check is recorded as ended by its caller.
// Cancelled while no stop is held, the load is switched off.
func TestCancellingAWaitMakesNoHeldChange(t *testing.T) {
	cancelAt := func(before string) func(*waitRun, string) {
		return func(x *waitRun, l string) {
			if strings.Contains(l, " before "+before+";") {
				x.cancel()
			}
		}
	}
	for _, c := range []struct {
		name        string
		protections string
		running     bool // the load is running when the check begins
		line        func(*waitRun, string)
		on          func(*waitRun)
		starts      int // the starts the check made
		offs        bool
		endsW       float64
	}{
		{name: "the opening stop", protections: "    min_on: 10m\n    min_off: 1s\n", running: true,
			line: cancelAt("switching it off"), endsW: 2000},
		{name: "the fail-safe stop", protections: "    min_on: 10m\n    min_off: 1s\n",
			line: cancelAt("letting its device fail-safe stop it"), starts: 1, offs: true, endsW: 2000},
		{name: "the final switch-off", protections: "    min_on: 10m\n    min_off: 1s\n",
			line: cancelAt("switching it off"), starts: 2, offs: true, endsW: 2000},
		{name: "the start", protections: "    min_on: 1s\n    min_off: 10m\n",
			line: cancelAt("starting it"), offs: true, endsW: 0},
		{name: "no stop held", protections: "    min_on: 1s\n    min_off: 1s\n",
			on: func(x *waitRun) {
				if len(x.w.refreshStops()) > 0 {
					x.cancel()
				}
			}, starts: 1, offs: true, endsW: 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := protected(t, c.protections)
			if c.running {
				x.startLoad(t)
				x.r.sleep(time.Minute)
			}
			x.line, x.on = c.line, c.on
			x.check()
			if x.rec.Passed || len(x.rec.Findings) != 1 || x.rec.Findings[0].Kind != commission.KindInterrupted ||
				!strings.Contains(x.rec.Findings[0].Message, "the check was stopped") {
				t.Errorf("want the one finding that the check was stopped, got passed=%v %+v", x.rec.Passed, x.rec.Findings)
			}
			if got := len(x.times("ON")); got != c.starts {
				t.Errorf("%d starts, want %d", got, c.starts)
			}
			// The final switch-off is the one stop after the restart.
			last := ""
			if n := len(x.sent); n > 0 {
				last = x.sent[n-1].command
			}
			switch {
			case c.endsW > 0 && last == "OFF":
				t.Errorf("a stop was the last command sent: %v", x.sent)
			case c.endsW == 0 && c.offs && last != "OFF":
				t.Errorf("the last command was %q, want OFF", last)
			case !c.offs && len(x.times("OFF")) > 0:
				t.Errorf("a stop was sent: %v", x.sent)
			}
			x.r.sleep(30 * time.Second)
			if w := x.drawW(); w != c.endsW {
				t.Errorf("the load was left drawing %.0f W, want %.0f W", w, c.endsW)
			}
		})
	}
}

// JRN-CONFIGURE-SITE-001.C9: a cancel that arrives during the last poll of a
// wait, on which the protection ends, still makes no held change. The poll is
// found from a run left uncancelled.
func TestCancellingInTheLastPollOfAWaitMakesNoHeldChange(t *testing.T) {
	for _, c := range []struct {
		name        string
		protections string
		running     bool
		before      string                     // the change the wait's line names
		change      func(*waitRun) []time.Time // when that change was made
		nth, lines  int                        // the wait's line, among those naming the change
		starts      int
		endsW       float64
	}{
		{"the opening stop", "    min_on: 10m\n    min_off: 1s\n", true, "switching it off",
			func(x *waitRun) []time.Time { return x.times("OFF") }, 0, 2, 0, 2000},
		{"the fail-safe stop", "    min_on: 10m\n    min_off: 1s\n", false, "letting its device fail-safe stop it",
			func(x *waitRun) []time.Time { return x.w.refreshStops() }, 0, 1, 1, 2000},
		{"the final switch-off", "    min_on: 10m\n    min_off: 1s\n", false, "switching it off",
			func(x *waitRun) []time.Time { o := x.times("OFF"); return o[len(o)-1:] }, 0, 1, 2, 2000},
		{"the start", "    min_on: 1s\n    min_off: 10m\n", false, "starting it",
			func(x *waitRun) []time.Time { return x.times("ON") }, 0, 2, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := func(on func(*waitRun)) *waitRun {
				x := protected(t, c.protections)
				if c.running {
					x.startLoad(t)
					x.r.sleep(time.Minute)
				}
				x.on = on
				x.check()
				return x
			}
			whole := run(nil)
			l, changed := whole.waiting(c.before), c.change(whole)
			if !whole.rec.Passed || len(l) != c.lines || len(changed) == 0 {
				t.Fatalf("the uncancelled run: passed=%v lines %+v changes %v", whole.rec.Passed, l, changed)
			}
			last := changed[0].Sub(l[c.nth].at) - time.Second
			cancelled, said := false, 0
			x := run(func(x *waitRun) {
				if w := x.waiting(c.before); !cancelled && len(w) == c.nth+1 && x.r.clk.Now().Sub(w[c.nth].at) == last {
					cancelled, said = true, len(x.lines)
					x.cancel()
				}
			})
			if !cancelled {
				t.Fatal("the check was never cancelled")
			}
			if x.rec.Passed || len(x.rec.Findings) != 1 || x.rec.Findings[0].Kind != commission.KindInterrupted ||
				!strings.Contains(x.rec.Findings[0].Message, "the check was stopped") {
				t.Errorf("want the one finding that the check was stopped, got passed=%v %+v", x.rec.Passed, x.rec.Findings)
			}
			if got := len(x.times("ON")); got != c.starts {
				t.Errorf("%d starts, want %d", got, c.starts)
			}
			if n := len(x.sent); c.endsW > 0 && n > 0 && x.sent[n-1].command == "OFF" {
				t.Errorf("a stop was the last command sent: %v", x.sent)
			}
			if len(x.lines) != said {
				t.Errorf("lines were said after the cancel: %+v", x.lines[said:])
			}
			x.r.sleep(30 * time.Second)
			if w := x.drawW(); w != c.endsW {
				t.Errorf("the load was left drawing %.0f W, want %.0f W", w, c.endsW)
			}
		})
	}
}

// JRN-CONFIGURE-SITE-001.C9: cancelled during the wait before the fail-safe,
// no further wait is announced.
func TestNoWaitIsAnnouncedAfterACancel(t *testing.T) {
	x := protected(t, "    min_on: 10m\n    min_off: 1s\n")
	x.line = func(x *waitRun, _ string) { x.cancel() }
	x.check()
	if len(x.lines) != 1 {
		t.Errorf("want only the line during which the check was cancelled, got %+v", x.lines)
	}
}

// DEC-COMMISSIONING-WAITS-OUT-PROTECTIONS, JRN-CONFIGURE-SITE-001.C9: a wait
// for a limit on stops that the load's own stops keep renewing ends the check
// past its bound, naming the limit, with the load left running.
func TestAWaitForALimitOnStopsEndsAtItsBound(t *testing.T) {
	x := protected(t, "    min_on: 1s\n    min_off: 1s\n    max_stops: 1\n    stop_period: 2m\n")
	done := false
	x.on = func(x *waitRun) {
		l := x.waiting("switching it off")
		if done || len(l) == 0 || x.r.clk.Now().Sub(l[0].at) < time.Minute {
			return
		}
		done = true
		dev := x.r.fleet.Device("sw")
		for _, running := range []bool{false, true} {
			dev.ChangeByItself(running)
			dev.Report()
			x.begin()
			x.r.sleep(time.Second)
		}
	}
	x.check()
	if !done {
		t.Fatal("the check never waited")
	}
	if x.rec.Passed || len(x.rec.Findings) != 1 || x.rec.Findings[0].Kind != commission.KindNotReady {
		t.Fatalf("want the one not-ready finding, got passed=%v %+v", x.rec.Passed, x.rec.Findings)
	}
	for _, part := range []string{"device protection", "limit on stops (1 in 2 minutes)", "it is left running"} {
		if !strings.Contains(x.rec.Findings[0].Message, part) {
			t.Errorf("the finding %q does not say %q", x.rec.Findings[0].Message, part)
		}
	}
	x.r.sleep(30 * time.Second)
	if w := x.drawW(); w != 2000 {
		t.Errorf("the load was left drawing %.0f W, want 2000 W", w)
	}
}

// REQ-COMMISSIONING-CHECK-001.C2, JRN-CONFIGURE-SITE-001.C9: a load that stops
// by itself, or reports it has all it needs, while the check waits to observe
// its fail-safe ends the check as not ready: its idle draw is not taken as the
// fail-safe engaging, and it is neither a fault nor a pass.
func TestALoadThatStopsDuringTheWaitIsNotAFailSafeObserved(t *testing.T) {
	stop := func(x *waitRun) { x.r.fleet.Device("sw").ChangeByItself(false) }
	// A device that reports no run state shows a stop only in its draw.
	noRunState := [][3]string{
		{"sw.yaml", "    run_state: true\n", "    run_state: false\n"},
		{"sw.yaml", "  run_state:\n    topic: state\n    states: {\"on\": running, \"off\": stopped}\n", ""},
	}
	for _, c := range []struct {
		name  string
		do    func(x *waitRun)
		says  string
		edits [][3]string
	}{
		{"stops by itself", stop, "stopped by itself", nil},
		{"stops by itself, seen only in its draw", stop, "stopped by itself", noRunState},
		{"has all it needs", func(x *waitRun) { x.r.fleet.Device("sw").Satisfy(true) }, "has all it needs", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := protected(t, "    min_on: 10m\n    min_off: 1s\n", c.edits...)
			done := false
			x.on = func(x *waitRun) {
				l := x.waiting("letting its device fail-safe stop it")
				if !done && len(l) == 1 && x.r.clk.Now().Sub(l[0].at) >= time.Minute {
					done = true
					c.do(x)
					x.r.fleet.Device("sw").Report()
				}
			}
			x.check()
			if !done {
				t.Fatal("the check never waited")
			}
			if x.rec.Passed || x.rec.FailSafe.Observed || len(x.rec.Findings) != 1 || x.rec.Findings[0].Kind != commission.KindNotReady ||
				!strings.Contains(x.rec.Findings[0].Message, c.says) {
				t.Errorf("want the one not-ready finding saying it %s, got passed=%v observed=%v %+v", c.says, x.rec.Passed, x.rec.FailSafe.Observed, x.rec.Findings)
			}
			if x.rec.Proposal != nil || len(x.rec.Faults) != 0 {
				t.Errorf("a proposal %+v or faults %v", x.rec.Proposal, x.rec.Faults)
			}
			if got := x.w.refreshStops(); len(got) != 0 {
				t.Errorf("refreshing was stopped at %v", got)
			}
		})
	}
}

// JRN-CONFIGURE-SITE-001.C9, DEC-COMMISSIONING-WAITS-OUT-PROTECTIONS: a wait
// lasts at most the protection's declared duration and two report intervals.
// The load stops and starts by itself during the final wait, which renews its
// minimum on time: a hold that ends within the bound, counted in polls of a
// second, is waited out; one a second longer ends the check, naming the
// protection, with the load left running.
func TestAWaitThatOutlastsItsBoundEndsTheCheck(t *testing.T) {
	const minOn, bound = 2 * time.Minute, 2*time.Minute + 20*time.Second
	for _, c := range []struct {
		name string
		ends time.Duration // when the renewed hold ends, from the start of the wait
		out  bool
	}{
		{"the last poll of the bound releases it", bound + time.Second, false},
		{"still held at the last poll of the bound", bound + 2*time.Second, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := protected(t, "    min_on: 2m\n    min_off: 1s\n")
			var from time.Time
			done := false
			x.on = func(x *waitRun) {
				l := x.waiting("switching it off")
				if done || len(l) == 0 {
					return
				}
				from = l[0].at
				if x.r.clk.Now().Sub(from) != c.ends-minOn-time.Second {
					return
				}
				done = true
				dev := x.r.fleet.Device("sw")
				dev.ChangeByItself(false)
				dev.Report()
				x.begin()
				x.r.sleep(time.Second)
				dev.ChangeByItself(true)
				dev.Report()
				x.begin()
			}
			x.check()
			if !done {
				t.Fatal("the check never waited")
			}
			offAfter := false
			for _, at := range x.times("OFF") {
				offAfter = offAfter || at.After(from)
			}
			if !c.out {
				if !x.rec.Passed || !offAfter || x.times("OFF")[len(x.times("OFF"))-1].Sub(from) != c.ends {
					t.Errorf("want a pass with the load switched off %s into the wait, got passed=%v %v %+v", c.ends, x.rec.Passed, x.times("OFF"), x.rec.Findings)
				}
				return
			}
			if x.rec.Passed || len(x.rec.Findings) != 1 || x.rec.Findings[0].Kind != commission.KindNotReady {
				t.Fatalf("want the one not-ready finding, got passed=%v %+v", x.rec.Passed, x.rec.Findings)
			}
			for _, part := range []string{"device protection", "minimum on time of 2 minutes", "it is left running"} {
				if !strings.Contains(x.rec.Findings[0].Message, part) {
					t.Errorf("the finding %q does not say %q", x.rec.Findings[0].Message, part)
				}
			}
			if offAfter {
				t.Errorf("the load was stopped though the wait ended: %v", x.sent)
			}
			x.r.sleep(30 * time.Second)
			if w := x.drawW(); w != 2000 {
				t.Errorf("the load was left drawing %.0f W, want 2000 W", w)
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C3, OBL-SAFETY-001.C6: a check that failed, or
// ended because a reading could not be relied on, still waits out the minimum
// on time before it switches the load off; a load whose link is lost is not
// waited for.
func TestACheckThatDidNotPassStillWaitsToSwitchTheLoadOff(t *testing.T) {
	const minOn = 10 * time.Minute
	restarted := func(x *waitRun) bool { return len(x.times("ON")) == 2 }
	for _, c := range []struct {
		name  string
		on    func(x *waitRun)
		kind  string
		waits bool
	}{
		{"failed", func(x *waitRun) { x.r.fleet.Device("sw").SetDrawAtSite(0.5) }, commission.KindSiteDisagrees, true},
		{"a stale draw reading", func(x *waitRun) {
			if restarted(x) {
				x.w.set(func(w *watched) { w.freeze = true })
			}
		}, commission.KindInterrupted, true},
		{"a lost link", func(x *waitRun) {
			if restarted(x) {
				x.w.set(func(w *watched) { w.linkless = true })
			}
		}, commission.KindInterrupted, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := protected(t, "    min_on: 10m\n    min_off: 1s\n")
			x.on = c.on
			x.check()
			if x.rec.Passed || !has(x.rec, c.kind) {
				t.Fatalf("want a failed check with %s, got passed=%v %v", c.kind, x.rec.Passed, kinds(x.rec))
			}
			ons := x.times("ON")
			if len(ons) != 2 {
				t.Fatalf("starts %v", ons)
			}
			took := x.r.clk.Now().Sub(ons[1])
			if c.waits {
				offs := x.times("OFF")
				if got := offs[len(offs)-1].Sub(ons[1]); got != minOn {
					t.Errorf("the load was switched off %s after its restart, want %s", got, minOn)
				}
			} else if took >= minOn || len(x.waiting("switching it off")) != 0 {
				t.Errorf("a lost load was waited for: the check ended %s after the restart, %+v", took, x.lines)
			}
		})
	}
}

// JRN-CONFIGURE-SITE-001.C9, REQ-COMMISSIONING-CHECK-001.C3: a device
// fail-safe below a continuous load's floor stops the load, so the check waits
// out its minimum on time before it ceases to refresh it; one at the floor
// stops nothing and is not waited for.
func TestAContinuousLoadWaitsOnlyWhereItsFailSafeStopsIt(t *testing.T) {
	const minOn = 10 * time.Minute
	for _, c := range []struct {
		name  string
		level string
		waits bool
	}{
		{"below the floor", "max_level: 800", true},
		{"at the floor", "max_level: 1000", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var w *watched
			var r *rig
			r = newRigWrapping(t, func(n string, d load.Driver) load.Driver {
				if n != "wa" {
					return d
				}
				w = &watched{Driver: d, now: func() time.Time { return r.clk.Now() }}
				return w
			}, [3]string{"cont.yaml", "min_on: 0s", "min_on: 10m"}, [3]string{"cont.yaml", "max_level: 1000", c.level})
			r.sleep(30 * time.Second)
			var lines []string
			var started time.Time
			dev := r.fleet.Device("wa")
			rec := commission.Run(context.Background(), commission.Env{Path: r.paths.Commissioning, Load: "wa",
				Sleep: func(d time.Duration) {
					r.a.Quiesce()
					if started.IsZero() && len(dev.Commands()) > 0 {
						started = r.clk.Now()
					}
					r.sleep(d)
				},
				Notify: func(l string) { lines = append(lines, l) }})
			if !rec.Passed {
				t.Fatalf("the check did not pass: %v\n%s", kinds(rec), commission.Report("wa", rec, "site.yaml"))
			}
			ceased := w.refreshStops()
			if len(ceased) != 1 || started.IsZero() {
				t.Fatalf("started %v, refresh stops %v", started, ceased)
			}
			waited := len(lines) == 1 && strings.Contains(lines[0], "minimum on time of 10 minutes before letting its device fail-safe stop it")
			if got := ceased[0].Sub(started); c.waits && (got != minOn || !waited) {
				t.Errorf("refreshing stopped %s after the start, want %s; lines %+v", got, minOn, lines)
			} else if !c.waits && (got >= minOn || len(lines) != 0) {
				t.Errorf("refreshing stopped %s after the start with lines %+v, want no wait", got, lines)
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C3, JRN-CONFIGURE-SITE-001.C9: on a continuous
// load too, a cancel in the last poll of a wait makes no held change: after a
// wait before the fail-safe stop the load is still brought down to its floor,
// and after a wait for a start it is left stopped.
func TestCancellingInTheLastPollOfAContinuousLoadsWait(t *testing.T) {
	for _, c := range []struct {
		name, level, min, to string
		before               string // the change the wait's line names
		endsW                float64
	}{
		{"the fail-safe stop", "max_level: 800", "min_on: 0s", "min_on: 10m", "letting its device fail-safe stop it", 1000},
		{"the start after the fail-safe stop", "max_level: 0", "min_off: 0s", "min_off: 10m", "starting it", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			type line struct {
				at   time.Time
				text string
			}
			// run checks the load, calling on at each poll, and gives the
			// rig, the lines of the waits named and the record.
			run := func(on func(r *rig, waits []line, cancel context.CancelFunc)) (*rig, []line, commission.Record) {
				r := newRig(t, [3]string{"cont.yaml", c.min, c.to}, [3]string{"cont.yaml", "max_level: 1000", c.level})
				r.sleep(30 * time.Second)
				ctx, cancel := context.WithCancel(context.Background())
				t.Cleanup(cancel)
				var waits []line
				rec := commission.Run(ctx, commission.Env{Path: r.paths.Commissioning, Load: "wa",
					Sleep: func(d time.Duration) {
						r.a.Quiesce()
						if on != nil {
							on(r, waits, cancel)
						}
						r.sleep(d)
					},
					Notify: func(l string) {
						if strings.Contains(l, " before "+c.before+";") {
							waits = append(waits, line{r.clk.Now(), l})
						}
					}})
				return r, waits, rec
			}
			// The minimum on time runs from the first command to run; the start
			// waited for ends where the device is next given a command to run.
			running := func(r *rig) bool {
				cmds := r.fleet.Device("wa").Commands()
				return len(cmds) > 0 && cmds[len(cmds)-1] != `{"level":0}`
			}
			var started, over time.Time
			_, waits, whole := run(func(r *rig, waits []line, _ context.CancelFunc) {
				if started.IsZero() && running(r) {
					started = r.clk.Now()
				}
				if c.endsW == 0 && len(waits) == 2 && over.IsZero() && running(r) {
					over = r.clk.Now()
				}
			})
			if !whole.Passed || len(waits) == 0 || started.IsZero() {
				t.Fatalf("the uncancelled run: %v, waits %+v", kinds(whole), waits)
			}
			n := len(waits)
			// The last poll of the wait is the one before the change it holds.
			at := started.Add(10*time.Minute - time.Second)
			if c.endsW == 0 {
				if over.IsZero() {
					t.Fatal("the start waited for was never made")
				}
				at = over.Add(-time.Second)
			}
			cancelled := false
			r, _, rec := run(func(r *rig, waits []line, cancel context.CancelFunc) {
				if !cancelled && len(waits) == n && !r.clk.Now().Before(at) {
					cancelled = true
					cancel()
				}
			})
			if !cancelled {
				t.Fatal("the check was never cancelled")
			}
			if rec.Passed || len(rec.Findings) != 1 || rec.Findings[0].Kind != commission.KindInterrupted {
				t.Errorf("want the one finding that the check was stopped, got passed=%v %+v", rec.Passed, rec.Findings)
			}
			r.sleep(30 * time.Second)
			if w := r.fleet.Device("wa").DrawW(r.clk.Now()); w != c.endsW {
				t.Errorf("the load was left drawing %.0f W, want %.0f W", w, c.endsW)
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C3: a load that starts by itself while the check
// waits to start it is still brought down to its floor when the check is
// cancelled.
func TestACancelInAStartWaitLowersALoadThatStartedItself(t *testing.T) {
	r := newRig(t, [3]string{"cont.yaml", "min_off: 0s", "min_off: 10m"},
		[3]string{"cont.yaml", "max_level: 1000", "max_level: 0"})
	r.sleep(30 * time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	dev := r.fleet.Device("wa")
	var started time.Time
	before := 0
	rec := commission.Run(ctx, commission.Env{Path: r.paths.Commissioning, Load: "wa",
		Sleep: func(d time.Duration) {
			r.a.Quiesce()
			if !started.IsZero() && ctx.Err() == nil {
				before = len(dev.Commands())
				cancel()
			}
			r.sleep(d)
		},
		Notify: func(l string) {
			if started.IsZero() && strings.Contains(l, " before starting it;") {
				dev.ChangeByItself(true)
				dev.Report()
				r.a.Quiesce()
				started = r.clk.Now()
			}
		}})
	if started.IsZero() || before == 0 {
		t.Fatalf("the check was not cancelled in a wait for a start: %v", kinds(rec))
	}
	r.sleep(5 * time.Second)
	if w := dev.DrawW(r.clk.Now()); w > 1000 {
		t.Errorf("the load was left drawing %.0f W, want no more than 1000 W", w)
	}
	if got := dev.Commands()[before:]; len(got) == 0 || got[0] != `{"level":1000}` {
		t.Errorf("the floor was not commanded: %v", got)
	}
}

// REQ-COMMISSIONING-CHECK-001.C3: a check ended before it commanded anything
// still leaves a continuous load at no more than its floor: one found drawing
// above it is brought down to it, and one at its floor or stopped is commanded
// nothing.
func TestACheckStoppedBeforeItsFirstCommandEndsAtTheFloor(t *testing.T) {
	for _, c := range []struct {
		name            string
		runsAt, endsAt  float64
		commandedByStop bool
		// silent stops a readable draw arriving, so it is stale when the
		// check ends; stopping commands the load to stop just before it.
		silent, stopping bool
		// raising commands the load higher just before the check ends, so the
		// command in force is above the floor and the draw is not yet.
		raising bool
		// alone has the load go to its top draw with no command.
		alone bool
	}{
		{"well above the floor", 3000, 1000, true, false, false, false, false},
		{"one step above the floor", 1100, 1000, true, false, false, false, false},
		{"at the floor", 1000, 1000, false, false, false, false, false},
		{"stopped", 0, 0, false, false, false, false, false},
		{"running with a stale draw reading", 3000, 1000, true, true, false, false, false},
		{"just commanded to stop, its draw not yet fallen", 3000, 0, false, false, true, false, false},
		{"just commanded higher, its draw not yet risen", 1000, 1000, true, false, false, true, false},
		{"drawing by itself, commanded its floor", 1000, 1000, true, false, false, false, true},
		{"drawing by itself, its draw reading stale", 1000, 1000, true, true, false, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.sleep(30 * time.Second)
			r.paths.Commissioning.Pass(nil, r.paths.Commissioning.Snapshot(), nil)
			r.sleep(10 * time.Second)
			if c.runsAt > 0 {
				p := r.paths.Commissioning.Pass([]load.Issued{{Load: "wa", Command: load.Command{Kind: load.Level, W: c.runsAt}}},
					r.paths.Commissioning.Snapshot(), nil)[0]
				if p.Held() || p.Reason() != "" {
					t.Fatalf("the setup command was not passed: %v %q", p.Command(), p.Reason())
				}
				r.sleep(30 * time.Second)
			}
			dev := r.fleet.Device("wa")
			if w := dev.DrawW(r.clk.Now()); w != c.runsAt {
				t.Fatalf("the load draws %.0f W before the check, want %.0f W", w, c.runsAt)
			}
			if c.stopping {
				p := r.paths.Commissioning.Pass([]load.Issued{{Load: "wa", Command: load.Command{Kind: load.Level}}},
					r.paths.Commissioning.Snapshot(), nil)[0]
				if p.Held() || p.Command().W != 0 {
					t.Fatalf("the setup stop was not passed: %v %q", p.Command(), p.Reason())
				}
				r.a.Quiesce()
			}
			if c.silent {
				dev.Garble("draw", true)
				r.sleep(5 * time.Minute)
			}
			if c.alone {
				dev.ChangeByItself(true)
				r.sleep(30 * time.Second)
				if w := dev.DrawW(r.clk.Now()); w <= c.runsAt {
					t.Fatalf("the load draws %.0f W by itself, want more than %.0f W", w, c.runsAt)
				}
			}
			if c.raising {
				p := r.paths.Commissioning.Pass([]load.Issued{{Load: "wa", Command: load.Command{Kind: load.Level, W: 3000}}},
					r.paths.Commissioning.Snapshot(), nil)[0]
				if p.Held() || p.Command().W != 3000 {
					t.Fatalf("the setup raise was not passed: %v %q", p.Command(), p.Reason())
				}
				r.a.Quiesce()
			}
			before := len(dev.Commands())
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			rec := commission.Run(ctx, commission.Env{Path: r.paths.Commissioning, Load: "wa",
				Sleep: func(d time.Duration) { r.a.Quiesce(); r.sleep(d) }})
			r.sleep(30 * time.Second)
			if rec.Passed || len(rec.Findings) != 1 || rec.Findings[0].Kind != commission.KindInterrupted {
				t.Errorf("want the one finding that the check was stopped, got passed=%v %+v", rec.Passed, rec.Findings)
			}
			if w := dev.DrawW(r.clk.Now()); w != c.endsAt {
				t.Errorf("the load was left drawing %.0f W, want %.0f W", w, c.endsAt)
			}
			lowered := false
			for _, s := range dev.Commands()[before:] {
				lowered = lowered || s == `{"level":1000}`
			}
			if c.endsAt == 0 && lowered {
				t.Errorf("a stopped load was started: %v", dev.Commands()[before:])
			}
			if c.commandedByStop && !lowered {
				t.Errorf("the floor was not commanded: %v", dev.Commands()[before:])
			}
		})
	}
}

// JRN-CONFIGURE-SITE-001.C9: cancelled in the middle of a wait to stop a
// running load, the load is left running even though the protection ends
// before the check has wound up.
func TestACancelInTheMiddleOfAWaitLeavesTheLoadRunning(t *testing.T) {
	x := protected(t, "    min_on: 2m\n    min_off: 1s\n")
	cancelled := false
	// Cancelled as the wait is said, before its first poll, with the time the
	// protection runs for then gone by before the check winds up.
	x.line = func(x *waitRun, l string) {
		if !strings.Contains(l, " before letting its device fail-safe stop it;") {
			return
		}
		cancelled = true
		x.cancel()
		x.r.sleep(3 * time.Minute)
	}
	x.check()
	// The one stop is the check's opening one, to the load while stopped.
	if off := x.times("OFF"); !cancelled || len(off) != 1 {
		t.Errorf("cancelled %v, stops sent %v, want none after the cancel", cancelled, off)
	}
	x.r.sleep(30 * time.Second)
	if w := x.drawW(); w != 2000 {
		t.Errorf("the load was left drawing %.0f W, want it left running", w)
	}
}
