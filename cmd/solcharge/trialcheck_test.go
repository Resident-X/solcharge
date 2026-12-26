package main

import (
	"bytes"
	"context"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/simcp"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// retryEvery is the retry interval of a test's trial: unlike any other wait of
// the run, so the retry's own timer is told from the rest.
const retryEvery = 47*time.Minute + 13*time.Second

// retryClock is the virtual clock, telling when the retry's wait is set and
// when it falls due. A charger's own check takes less than the slack.
type retryClock struct {
	*simsite.Virtual
	armed chan time.Time // when each wait set falls due
	fired atomic.Int32
}

func (c *retryClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	if d <= retryEvery-10*time.Minute || d > retryEvery+time.Minute {
		return c.Virtual.AfterFunc(d, f)
	}
	due := c.Now().Add(d)
	t := c.Virtual.AfterFunc(d, func() { c.fired.Add(1); f() })
	c.armed <- due
	return t
}

// trialRig is a simulation run in virtual time with simulated chargers. Only
// one goroutine moves the clock at a time: the run while it checks, and the
// test's script while the retry waits.
type trialRig struct {
	t    *testing.T
	clk  *retryClock
	view *view
	site *simsite.Site
	cps  []*simcp.ChargePoint
	path string
	dir  string
	log  *safeBuf
}

// secondCharger is the example's charger entry followed by another.
const secondCharger = `        max_w: 10800
  - name: second
    type: ocpp-charger
    variant: single-phase
    hard_limit_a: 32
    fail_safe_confirm_time: 2m
    charge_point_id: wallbox2
    pause_method: zero-limit
    draw:
      freshness: 30s
      plausible:
        min_w: -50
        max_w: 10800
`

func newTrialRig(t *testing.T, two bool) *trialRig {
	t.Helper()
	b := brokertest.Start(t)
	r := &trialRig{t: t, view: watchBroker(t, b), log: &safeBuf{},
		clk: &retryClock{Virtual: simsite.NewVirtual(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)), armed: make(chan time.Time, 64)}}
	r.dir = t.TempDir()
	path := writeEdited(t, `  listen: ":8887"`, `  listen: ":`+freePort(t)+`"`+"\n\ntuning:\n  retry_interval: "+retryEvery.String())
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Replace(string(body), "tcp://broker.example:1883", b.URL, 1)
	s = strings.Replace(s, "state_dir: /var/lib/solcharge", "state_dir: "+r.dir, 1)
	if two {
		s = strings.Replace(s, "        max_w: 10800\n", secondCharger, 1)
	}
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	r.path = path
	passwordSet(t)
	wasSim, wasClock, wasStop, wasCheck, wasStart := simulated, runClock, stopped, checkLoad, startSimulators
	t.Cleanup(func() {
		simulated, runClock, stopped, checkLoad, startSimulators = wasSim, wasClock, wasStop, wasCheck, wasStart
	})
	runClock = func() (clock.Clock, func(time.Duration)) { return r.clk, r.advance }
	simulated = func(c *simcp.ChargePoint) { r.cps = append(r.cps, c) }
	startSimulators = func(inst *config.Installation, clk clock.Clock, site *simsite.Site, addr string, fl *fleet) (func(), error) {
		r.site = site
		return wasStart(inst, clk, site, addr, fl)
	}
	return r
}

// advance moves virtual time on in steps short enough that a charger's link
// stays up, letting its frames be handled before the next.
func (r *trialRig) advance(d time.Duration) {
	for done := time.Duration(0); done < d; done += 10 * time.Second {
		r.clk.Advance(min(d-done, 10*time.Second))
		for _, cp := range r.cps {
			last, stable := [2]int{-1, -1}, 0
			for end := time.Now().Add(5 * time.Second); stable < 3 && time.Now().Before(end); {
				time.Sleep(50 * time.Microsecond)
				sent, recv := cp.Frames()
				if cp.Awaiting() == 0 && [2]int{sent, recv} == last {
					stable++
				} else {
					stable = 0
				}
				last = [2]int{sent, recv}
			}
		}
		// the central system answers a call before its driver has updated the
		// load's report
		time.Sleep(time.Millisecond)
	}
}

// shown moves time on until the view shows what ok looks for, the retry
// waiting.
func (r *trialRig) shown(what string, ok func() bool) {
	r.t.Helper()
	for i := 0; i < 120; i++ {
		r.advance(time.Second)
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.t.Fatalf("never: %s\n%s", what, r.log.String())
}

// waiting returns, once the retry waits, the time its next check is due.
func (r *trialRig) waiting() time.Time {
	r.t.Helper()
	select {
	case due := <-r.clk.armed:
		return due
	case <-time.After(20 * time.Second):
		r.t.Fatalf("the retry never waited for its next check:\n%s", r.log.String())
		return time.Time{}
	}
}

// fallDue moves time on to the waiting retry's due time. It goes in steps, so a
// charger's link is still up when the check starts, and reaches the due time
// with one last step that waits for nothing, so the check alone moves the clock
// once it runs.
func (r *trialRig) fallDue(due time.Time) {
	r.advance(due.Sub(r.clk.Now()) - time.Second)
	r.clk.Advance(time.Second)
}

func (r *trialRig) run() {
	r.t.Helper()
	var out bytes.Buffer
	if code := run([]string{"simulate", r.path}, &out, r.log); code != exitOK {
		r.t.Fatalf("exit %d: %s", code, r.log.String())
	}
}

// failed is a check that did not pass with one finding of the kind, carrying a
// proposal and a fault a real device's report would act on.
func failed(kind, message string) commission.Record {
	return commission.Record{
		Findings: []commission.Finding{{Kind: kind, Message: message}},
		Proposal: &commission.Proposal{ID: "p-1", Load: "charger"},
		Faults:   []commission.Fault{{Kind: kind, Statement: "the device or its wiring must be fixed"}},
	}
}

// REQ-LIVE-SIMULATION-001.C10, DEC-SIMULATE-COMMISSIONS-EACH-SIMULATED-DEVICE:
// a failed trial check is made again no sooner than the retry interval after it
// ended, until it passes and then no more; the log, the alert and the load's
// reason say it has not passed and will be tried again, and name no command;
// the full report is printed first, on a change of finding kinds and on a
// pass, and a repeat is one line.
func TestTrialRetriesAFailedCheckUntilItPasses(t *testing.T) {
	r := newTrialRig(t, false)
	const took = 3 * time.Minute
	results := []commission.Record{
		failed(commission.KindSiteDisagrees, "step 1: the grid moved 900 W"),
		failed(commission.KindSiteDisagrees, "step 1: the grid moved 800 W"),
		failed(commission.KindNoReading, "step 2: no grid measurement arrived after the change"),
		{Passed: true},
	}
	var calls atomic.Int32
	done := make(chan struct{}, 8)
	checkLoad = func(context.Context, commission.Env) commission.Record {
		n := int(calls.Add(1))
		r.advance(took)
		done <- struct{}{}
		if n > len(results) {
			return commission.Record{Passed: true}
		}
		return results[n-1]
	}
	reason := func() string { return r.view.get("solcharge/load/charger/reason/attributes") }
	alerts := func() string { return r.view.get("solcharge/load/charger/alerts/attributes") }
	stopped = func() {
		<-done
		r.waiting()
		due := r.clk.Now().Add(retryEvery)
		r.shown("the reason and the alert say the check will be tried again", func() bool {
			return strings.Contains(reason(), "its latest commissioning check failed: site-draw-disagrees: step 1: the grid moved 900 W; it will be tried again") &&
				strings.Contains(alerts(), "charger has not passed its commissioning check. It is not started or raised until it passes. The check will be tried again.")
		})
		if strings.Contains(alerts(), "solcharge ") {
			t.Errorf("the alert names a command: %s", alerts())
		}
		for i := 2; i <= len(results); i++ {
			// The retry is not due a second before the interval has passed since
			// the last check ended, and is due once it has.
			r.advance(due.Sub(r.clk.Now()) - time.Second)
			if got := r.clk.fired.Load(); got != int32(i-2) {
				t.Fatalf("check %d was due within the retry interval", i)
			}
			r.clk.Advance(time.Second)
			if got := r.clk.fired.Load(); got != int32(i-1) {
				t.Fatalf("check %d was not due once the retry interval had passed", i)
			}
			select {
			case <-done:
			case <-time.After(20 * time.Second):
				t.Fatalf("check %d never ran:\n%s", i, r.log.String())
			}
			if i < len(results) {
				r.waiting()
				due = r.clk.Now().Add(retryEvery)
			}
		}
		until(t, "the pass is logged", func() bool { return strings.Contains(r.log.String(), "commissioning check PASSED") })
		// The stub's pass records no device, so the load stays uncovered for
		// that cause, and is not said to have failed a check.
		r.shown("a load uncovered for another cause is said to be uncommissioned", func() bool {
			return strings.Contains(alerts(), "charger is not commissioned. It is not started or raised until it is.") &&
				!strings.Contains(reason(), "failed")
		})
		if strings.Contains(alerts(), "solcharge ") || strings.Contains(alerts(), "has not passed") {
			t.Errorf("the alert of a load that passed: %s", alerts())
		}
		r.advance(2 * retryEvery)
		if n := calls.Load(); n != int32(len(results)) {
			t.Errorf("%d checks, want %d: a passed load is not checked again", n, len(results))
		}
	}
	r.run()
	log := r.log.String()
	for want, n := range map[string]int{
		"load charger: commissioning check FAILED\n": 2,
		"load charger: commissioning check PASSED\n": 1,
		"finding [site-draw-disagrees]":              1,
		"finding [no-reading]":                       1,
		"FAILED again with the same finding: site-draw-disagrees: step 1: the grid moved 800 W; it will be tried again\n":                         1,
		"load charger has not passed its commissioning check; it will be tried again\n":                                                           2,
		"load charger has not passed its commissioning check: it is neither started nor raised until it passes; the check will be tried again\n":  1,
		"a simulated device has not passed its commissioning check: it is held at its floor, not controlled, and the check will be tried again\n": 1,
	} {
		if got := strings.Count(log, want); got != n {
			t.Errorf("the log says %q %d times, want %d:\n%s", want, got, n, log)
		}
	}
	for _, not := range []string{"solcharge commission", "solcharge adopt", "proposal", "fault [", "must be fixed"} {
		if strings.Contains(log, not) {
			t.Errorf("the log says %q:\n%s", not, log)
		}
	}
	if _, err := os.Stat(r.dir + "/state.json"); err == nil {
		t.Error("the simulation wrote the site's state file")
	}
}

// DEC-SIMULATE-COMMISSIONS-EACH-SIMULATED-DEVICE: the log of a load uncovered
// for a cause other than a failed check says it is uncommissioned, names no
// command and does not say it has not passed.
func TestTrialLogsALoadUncoveredForAnotherCauseAsUncommissioned(t *testing.T) {
	r := newTrialRig(t, false)
	// The stub's pass records no device, so the load stays uncovered.
	checkLoad = func(context.Context, commission.Env) commission.Record {
		return commission.Record{Passed: true}
	}
	stopped = func() {
		r.shown("the log says the load is uncommissioned", func() bool {
			return strings.Contains(r.log.String(), "load charger is uncommissioned (")
		})
	}
	r.run()
	log := r.log.String()
	_, line, _ := strings.Cut(log, "load charger is uncommissioned (")
	line, _, _ = strings.Cut(line, "\n")
	if !strings.HasSuffix(line, "): it is neither started nor raised until it is commissioned") {
		t.Errorf("the line reads %q", line)
	}
	for _, not := range []string{"solcharge commission", "has not passed"} {
		if strings.Contains(log, not) {
			t.Errorf("the log says %q:\n%s", not, log)
		}
	}
}

// REQ-LIVE-SIMULATION-001.C10: a run on the real check, whose first check and
// first retry fail on a disturbed site measurement and whose measurement is
// steady afterwards, comes to control the load without a restart, with no
// further check before the retry interval has passed and none after the pass.
func TestTrialIsControlledOnceADisturbedCheckIsRepeated(t *testing.T) {
	r := newTrialRig(t, false)
	var disturbed atomic.Bool
	disturbed.Store(true)
	done := make(chan commission.Record, 4)
	var calls atomic.Int32
	checkLoad = func(ctx context.Context, e commission.Env) commission.Record {
		if calls.Add(1) == 1 {
			r.site.SetHouse(func(at time.Time) float64 {
				if disturbed.Load() {
					return 400 + 1500*float64(at.Unix()/7%2)
				}
				return 400
			})
		}
		rec := commission.Run(ctx, e)
		if calls.Load() == 2 {
			disturbed.Store(false)
		}
		done <- rec
		return rec
	}
	stopped = func() {
		if rec := <-done; rec.Passed {
			t.Fatal("the disturbed check passed")
		}
		for n := 2; n <= 3; n++ {
			r.waiting()
			r.advance(retryEvery - time.Second)
			if got := calls.Load(); got != int32(n-1) || r.clk.fired.Load() != int32(n-2) {
				t.Fatalf("%d checks before the retry interval had passed, want %d", got, n-1)
			}
			r.clk.Advance(time.Second)
			select {
			case rec := <-done:
				if rec.Passed != (n == 3) {
					t.Fatalf("check %d passed=%v:\n%s", n, rec.Passed, r.log.String())
				}
			case <-time.After(60 * time.Second):
				t.Fatalf("no check %d:\n%s", n, r.log.String())
			}
		}
		until(t, "the pass is logged", func() bool { return strings.Contains(r.log.String(), "commissioning check PASSED") })
		r.advance(2 * time.Minute)
		if a := r.cps[0].LimitA(); a <= 6 {
			t.Errorf("the passed charger was left at %v A on surplus, want it raised:\n%s", a, r.log.String())
		}
		r.advance(retryEvery + time.Minute)
		if n := calls.Load(); n != 3 {
			t.Errorf("%d checks, want 3: a passed load is not checked again", n)
		}
	}
	r.run()
	if _, err := os.Stat(r.dir + "/state.json"); err == nil {
		t.Error("the simulation wrote the site's state file for a pass")
	}
}

// DEC-SIMULATE-COMMISSIONS-EACH-SIMULATED-DEVICE,
// DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM: two loads that have not
// passed are checked again one at a time in the order they fall due, and a
// passed load stays controlled while another waits and while it is rechecked.
func TestTrialRechecksOneLoadAtATimeBesideAControlledOne(t *testing.T) {
	r := newTrialRig(t, true)
	var mu sync.Mutex
	var order []string
	var running atomic.Int32
	done := make(chan struct{}, 8)
	controlled := func(when string) {
		r.advance(2 * time.Minute)
		if a := r.cps[0].LimitA(); a <= 6 {
			t.Errorf("%s: the passed charger is at %v A on surplus", when, a)
		}
		r.site.SetHouse(simsite.Constant(9000))
		r.advance(2 * time.Minute)
		if a := r.cps[0].LimitA(); a > 6 {
			t.Errorf("%s: the passed charger is at %v A with no surplus", when, a)
		}
		r.site.SetHouse(simsite.Constant(400))
	}
	checkLoad = func(ctx context.Context, e commission.Env) commission.Record {
		if running.Add(1) != 1 {
			t.Error("two checks ran at once")
		}
		defer func() { running.Add(-1); done <- struct{}{} }()
		mu.Lock()
		order = append(order, e.Load)
		n := len(order)
		mu.Unlock()
		if e.Load == "charger" {
			return commission.Run(ctx, e)
		}
		if n > 2 {
			controlled("while the other load is rechecked")
		}
		return commission.Record{}
	}
	stopped = func() {
		<-done
		<-done
		due := r.waiting()
		controlled("while the other load waits")
		r.fallDue(due)
		<-done
		r.waiting()
	}
	r.run()
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(order, " "); got != "charger second second" {
		t.Errorf("checks ran for %q", got)
	}
	// A check with no finding repeated is one line too.
	if log := r.log.String(); !strings.Contains(log, "load second: commissioning check FAILED again with the same finding: the check did not pass; it will be tried again\n") {
		t.Errorf("the repeat is not one line:\n%s", log)
	}
}

// REQ-COMMISSIONING-CHECK-001.C3,
// DEC-SIMULATE-COMMISSIONS-EACH-SIMULATED-DEVICE: stopping the run during a
// real retry returns the load to its floor before the run ends.
func TestTrialStopDuringARealRetryLeavesTheLoadAtItsFloor(t *testing.T) {
	r := newTrialRig(t, false)
	var calls atomic.Int32
	var atEnd atomic.Uint64
	raised := make(chan struct{})
	checkLoad = func(ctx context.Context, e commission.Env) commission.Record {
		if calls.Add(1) == 1 {
			return commission.Record{}
		}
		sleep, once := e.Sleep, false
		e.Sleep = func(d time.Duration) {
			sleep(d)
			// hold the check above the floor until the run is stopping
			if !once && r.cps[0].LimitA() > 6 {
				once = true
				close(raised)
				<-ctx.Done()
			}
		}
		rec := commission.Run(ctx, e)
		until(t, "the charger is back at its floor", func() bool { return r.cps[0].LimitA() <= 6 })
		atEnd.Store(1)
		return rec
	}
	stopped = func() {
		r.fallDue(r.waiting())
		select {
		case <-raised:
		case <-time.After(60 * time.Second):
			t.Fatalf("the retry never raised the charger:\n%s", r.log.String())
		}
	}
	r.run()
	if atEnd.Load() != 1 {
		t.Error("the run returned before the retry had returned the load to its floor")
	}
}

// REQ-COMMISSIONING-CHECK-001.C3,
// DEC-SIMULATE-COMMISSIONS-EACH-SIMULATED-DEVICE: stopping the run cancels a
// retry in flight and waits for it, and the cancelled retry is not said to be
// tried again.
func TestTrialStopCancelsARetryAndWaitsForIt(t *testing.T) {
	r := newTrialRig(t, false)
	var calls atomic.Int32
	var ended atomic.Bool
	inFlight := make(chan struct{})
	checkLoad = func(ctx context.Context, _ commission.Env) commission.Record {
		if calls.Add(1) == 1 {
			return failed(commission.KindNoReading, "step 1: nothing arrived")
		}
		close(inFlight)
		select {
		case <-ctx.Done():
		case <-time.After(20 * time.Second):
			t.Error("stopping the run did not cancel the retry")
		}
		time.Sleep(50 * time.Millisecond)
		ended.Store(true)
		return failed(commission.KindInterrupted, "the check was cancelled")
	}
	stopped = func() {
		r.fallDue(r.waiting())
		<-inFlight
	}
	r.run()
	if !ended.Load() {
		t.Error("the run returned before the retry had ended")
	}
	_, after, _ := strings.Cut(r.log.String(), "commissioning the simulated device of load charger again")
	if !strings.Contains(after, "finding [interrupted]") || strings.Contains(after, "tried again") {
		t.Errorf("after stopping, the cancelled retry reads:\n%s", after)
	}
}

// DEC-SIMULATE-COMMISSIONS-EACH-SIMULATED-DEVICE: stopping the run while a
// retry waits ends it at once, with no check.
func TestTrialStopWhileARetryWaits(t *testing.T) {
	r := newTrialRig(t, false)
	var calls atomic.Int32
	checkLoad = func(context.Context, commission.Env) commission.Record {
		calls.Add(1)
		return commission.Record{}
	}
	stopped = func() { r.waiting() }
	r.run()
	if calls.Load() != 1 {
		t.Errorf("%d checks, want the first alone", calls.Load())
	}
}

// DEC-SIMULATE-LIVE-IS-EXPLICIT: a run says it controls from the simulated site
// only where the site is simulated.
func TestTrialSaysTheSiteItControlsFrom(t *testing.T) {
	for live, want := range map[bool]string{false: "from the simulated site\n", true: "from the real site's measurements\n"} {
		var b bytes.Buffer
		sayControlled(&b, live, true)
		if !strings.HasSuffix(b.String(), want) || live && strings.Contains(b.String(), "simulated site") {
			t.Errorf("live=%v: %q", live, b.String())
		}
	}
}

// DEC-SIMULATE-COMMISSIONS-EACH-SIMULATED-DEVICE: the control mode starts no
// check by itself, however long it runs with a load uncommissioned.
func TestControlModeStartsNoCheck(t *testing.T) {
	r := newTrialRig(t, false)
	var calls atomic.Int32
	checkLoad = func(context.Context, commission.Env) commission.Record {
		calls.Add(1)
		return commission.Record{}
	}
	stopped = func() {
		for range 3 {
			r.clk.Advance(retryEvery)
		}
	}
	var out bytes.Buffer
	if code := run([]string{"run", r.path}, &out, r.log); code != exitOK {
		t.Fatalf("exit %d: %s", code, r.log.String())
	}
	if calls.Load() != 0 {
		t.Errorf("the control mode ran %d checks", calls.Load())
	}
	if !strings.Contains(r.log.String(), "run: solcharge commission") {
		t.Errorf("the control mode no longer names the command:\n%s", r.log.String())
	}
}

// DEC-SIMULATE-COMMISSIONS-EACH-SIMULATED-DEVICE: the setup guide's trial
// section and its simulate reference describe the retry and its pace and a
// vehicle above the taper point, and no longer say to restart to retry or that
// the trial's alert names the commission command.
func TestSetupGuideDescribesTheTrialsRetry(t *testing.T) {
	b, err := os.ReadFile("../../docs/SETUP.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := string(b)
	section := func(from, to string) string {
		_, s, found := strings.Cut(guide, from)
		s, _, ended := strings.Cut(s, to)
		if !found || !ended {
			t.Fatalf("the guide has no part from %q to %q", from, to)
		}
		return strings.Join(strings.Fields(s), " ")
	}
	for name, part := range map[string]struct {
		text string
		says []string
	}{
		"trial": {section("**Then try it on your real grid power**", "## Step 5"), []string{"checks it again by itself",
			"`tuning.retry_interval` (5 minutes unless set)", "until it passes", "nothing to restart", "above 80% keeps failing, with retries", "**Vehicle state of charge** from Home Assistant"}},
		"reference": {section("## Reference: `simulate`", "**Recording.**"), []string{"checked again by the run itself",
			"`tuning.retry_interval` (default 5m)", "until it passes", "keeps failing until its state of charge is lowered from home automation"}},
	} {
		for _, want := range part.says {
			if !strings.Contains(part.text, want) {
				t.Errorf("the %s part does not say %q", name, want)
			}
		}
		for _, not := range []string{"not checked again until you stop", "Its alert says to run", "does not work in a trial", "is checked once"} {
			if strings.Contains(part.text, not) {
				t.Errorf("the %s part still says %q", name, not)
			}
		}
	}
}
