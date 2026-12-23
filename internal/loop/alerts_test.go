package loop_test

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/plain"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// alertRig is a rig whose loop keeps a history of at most keep cleared alerts
// and hands every observation to views, with the site metered every second.
func alertRig(t *testing.T, keep int, passes load.Passes, tweak func(*loop.Options)) (*rig, *views) {
	t.Helper()
	v := &views{}
	r := newRigAt(t, t0, fixture, passes, nil, func(o *loop.Options) {
		o.Observe, o.MaxAlerts = v.set, keep
		if tweak != nil {
			tweak(o)
		}
	})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(4000))
	t.Cleanup(r.loop.Stop)
	// Every alert the test raised, as a load showed it and as the site's
	// record and history hold it, is short sentences of one fact each
	// (OBL-USABILITY-001.C1).
	t.Cleanup(func() {
		v.mu.Lock()
		seen := map[string]bool{}
		for _, o := range v.list {
			for _, l := range o.Loads {
				for _, a := range l.Alerts {
					seen[a.Words] = true
				}
			}
		}
		v.mu.Unlock()
		rec := r.loop.Alerts()
		for _, a := range append(rec.Site, rec.History...) {
			seen[a.Words] = true
		}
		for w := range seen {
			for _, f := range plain.Faults(w) {
				t.Errorf("the alert %q has %s", w, f)
			}
		}
	})
	return r, v
}

// carAlerts is the car's active alerts as of the newest decision.
func carAlerts(t *testing.T, v *views) []loop.Alert {
	t.Helper()
	l, ok := v.car(v.last().At)
	if !ok {
		t.Fatal("no decision of the car")
	}
	return l.Alerts
}

func kinds(as []loop.Alert) []loop.AlertKind {
	var out []loop.AlertKind
	for _, a := range as {
		out = append(out, a.Kind)
	}
	return out
}

// start gives the loop a first site measurement and starts it, so it begins
// with fresh measurements.
func (r *rig) start() {
	r.site.Measure()
	r.loop.Start()
}

// tick meters the site every second for d on a started loop.
func (r *rig) tick(d time.Duration) {
	stop := r.meter(time.Second)
	r.clock.Advance(d)
	stop()
}

func faulted(on bool) func(*load.Report) { return func(rp *load.Report) { rp.Fault = on } }

// REQ-HA-ALERTS-001.C1: a load that reports a fault has an alert of that kind on
// its own view, in words naming the load, raised at the decision that sees the
// fault. Near-miss: a fault reading that is clear raises none.
func TestAFaultingLoadHasAnAlertAndAClearReadingNone(t *testing.T) {
	r, v := alertRig(t, 5, load.Passes{"car": true}, nil)
	r.start()
	r.tick(10 * time.Second)
	if as := carAlerts(t, v); len(as) != 0 {
		t.Fatalf("a load with a clear fault reading has alerts %+v", as)
	}
	r.car.Set(faulted(true))
	at := r.clock.Now()
	r.tick(2 * time.Second)
	as := carAlerts(t, v)
	if len(as) != 1 || as[0].Kind != loop.AlertFault || as[0].Load != "car" || !strings.Contains(as[0].Words, "car reports a fault.") {
		t.Fatalf("a faulting load has alerts %+v, want one fault alert naming it", as)
	}
	if as[0].Raised.Before(at) || as[0].Raised.After(at.Add(time.Second)) || !as[0].Cleared.IsZero() {
		t.Errorf("the alert was raised at %s and cleared at %s, want raised at the first decision after %s and not cleared", as[0].Raised, as[0].Cleared, at)
	}
}

// REQ-HA-ALERTS-001.C2: a cause that persists is one alert, not raised again at
// each decision, and a cause that clears is moved to the history with its raised
// and cleared times; one that clears and returns raises a new alert.
func TestAnAlertHoldsOnceClearsIntoTheHistoryAndRaisesAgain(t *testing.T) {
	r, v := alertRig(t, 5, load.Passes{"car": true}, nil)
	r.start()
	r.car.Set(faulted(true))
	r.tick(10 * time.Second)
	first := carAlerts(t, v)
	r.tick(30 * time.Second)
	again := carAlerts(t, v)
	if len(first) != 1 || len(again) != 1 || !again[0].Raised.Equal(first[0].Raised) {
		t.Fatalf("a persisting fault is %+v then %+v, want one alert with one raised time", first, again)
	}
	if h := r.loop.Alerts().History; len(h) != 0 {
		t.Fatalf("a persisting alert is in the history: %+v", h)
	}
	r.car.Set(faulted(false))
	r.tick(5 * time.Second)
	if as := carAlerts(t, v); len(as) != 0 {
		t.Fatalf("a cleared fault still has alerts %+v", as)
	}
	h := r.loop.Alerts().History
	if len(h) != 1 || h[0].Kind != loop.AlertFault || h[0].Load != "car" || !h[0].Raised.Equal(first[0].Raised) || h[0].Cleared.IsZero() || !h[0].Cleared.After(h[0].Raised) {
		t.Fatalf("the history holds %+v, want the fault with both times", h)
	}
	if h[0].Raised.Location().String() != "Europe/London" || h[0].Cleared.Location().String() != "Europe/London" {
		t.Errorf("the history's times are in %s and %s, want the site's zone", h[0].Raised.Location(), h[0].Cleared.Location())
	}
	r.car.Set(faulted(true))
	r.tick(5 * time.Second)
	back := carAlerts(t, v)
	if len(back) != 1 || !back[0].Raised.After(h[0].Cleared.Add(-time.Nanosecond)) {
		t.Fatalf("a fault that returns has %+v, want a new alert raised after the first cleared", back)
	}
}

// REQ-HA-ALERTS-001.C2 (near-miss): two conditions on one load at once are two
// alerts, each clearing with its own cause: one that clears leaves the other
// active.
func TestTwoConditionsAreTwoAlertsEachClearingOnItsOwn(t *testing.T) {
	r, v := alertRig(t, 5, load.Passes{"car": true}, nil)
	r.start()
	r.car.Set(func(rp *load.Report) {
		rp.Fault = true
		rp.Conditions = []load.Condition{{Kind: load.MissingCapability, Cause: "no remote start"}}
	})
	r.tick(5 * time.Second)
	if got := kinds(carAlerts(t, v)); !slices.Equal(got, []loop.AlertKind{loop.AlertFault, loop.AlertMissingCapability}) {
		t.Fatalf("two conditions give alerts %v, want a fault and a missing capability", got)
	}
	r.car.Set(func(rp *load.Report) { rp.Conditions = nil })
	r.tick(5 * time.Second)
	if got := kinds(carAlerts(t, v)); !slices.Equal(got, []loop.AlertKind{loop.AlertFault}) {
		t.Fatalf("after the capability returned the alerts are %v, want the fault alone, still active", got)
	}
	if h := r.loop.Alerts().History; len(h) != 1 || h[0].Kind != loop.AlertMissingCapability {
		t.Fatalf("the history holds %+v, want only the cleared capability alert", h)
	}
}

// REQ-HA-ALERTS-001.C1: each condition a driver reports raises its own alert in
// plain words naming the cause, a value reported as missing counts as the load
// being unreadable, and while the cause's wording changes the alert's words
// update in place and it stays one alert.
func TestDriverConditionsRaiseAlertsAndNewWordsUpdateInPlace(t *testing.T) {
	for _, c := range []struct {
		name string
		kind load.ConditionKind
		want loop.AlertKind
	}{
		{"unreadable", load.Unreadable, loop.AlertUnreadable},
		{"a missing value", load.MissingValue, loop.AlertUnreadable},
		{"a missing capability", load.MissingCapability, loop.AlertMissingCapability},
		{"an unconfirmed fail-safe", load.FailSafeUnconfirmed, loop.AlertFailSafeUnconfirmed},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, v := alertRig(t, 5, load.Passes{"car": true}, nil)
			r.start()
			r.car.Set(func(rp *load.Report) {
				rp.Conditions = []load.Condition{{Kind: c.kind, Cause: "first cause", Words: "First words"}}
			})
			r.tick(5 * time.Second)
			first := carAlerts(t, v)
			if len(first) != 1 || first[0].Kind != c.want || !strings.Contains(first[0].Words, "First words.") || strings.Contains(first[0].Words, "cause") {
				t.Fatalf("the alerts are %+v, want one %s alert naming its cause", first, c.want)
			}
			r.car.Set(func(rp *load.Report) {
				rp.Conditions = []load.Condition{{Kind: c.kind, Cause: "second cause", Words: "Second words"}}
			})
			r.tick(5 * time.Second)
			second := carAlerts(t, v)
			if len(second) != 1 || !strings.Contains(second[0].Words, "Second words.") || !second[0].Raised.Equal(first[0].Raised) {
				t.Fatalf("after the cause changed the alerts are %+v, want the same alert with the new words", second)
			}
			if len(r.loop.Alerts().History) != 0 {
				t.Errorf("a change of wording moved the alert to the history")
			}
		})
	}
}

// conditionStep is the decision step with the decision's conditions changed.
type conditionStep struct {
	inner func() loop.Step
	set   func(*core.Conditions)
}

func (s conditionStep) Decide(cfg core.Config, in core.Inputs, prev core.State, now time.Time) (core.Decision, core.State) {
	d, next := s.inner().Decide(cfg, in, prev, now)
	s.set(&d.Conditions)
	return d, next
}
func (s conditionStep) Passed(cfg core.Config, in core.Inputs, now time.Time, c core.Command, resume bool) {
	s.inner().Passed(cfg, in, now, c, resume)
}
func (s conditionStep) Dropped() { s.inner().Dropped() }

// OBL-SAFETY-001.C10 (positive, near-miss): the fail-safe-unconfirmed alert
// comes from the load's report, whose condition carries the confirmation time
// the alert waits for; a decision that holds the load at its floor for an
// unconfirmed fail-safe, with no such condition reported, raises none, and with
// the report's condition present raises it.
func TestAnUnconfirmedFailSafeAlertComesFromTheLoadsReportNotTheDecisionAlone(t *testing.T) {
	var rg atomic.Pointer[rig]
	r, v := alertRig(t, 5, load.Passes{"car": true}, func(o *loop.Options) {
		o.Steps = func(string) loop.Step {
			return conditionStep{inner: func() loop.Step { return rg.Load().rec },
				set: func(c *core.Conditions) { c.FailSafeUnconfirmed = true }}
		}
	})
	rg.Store(r)
	r.start()
	r.tick(30 * time.Second)
	if as := carAlerts(t, v); len(as) != 0 {
		t.Fatalf("with the decision's condition alone the alerts are %+v, want none until the load's report carries the condition", as)
	}
	r.car.Set(func(rp *load.Report) {
		rp.Conditions = []load.Condition{{Kind: load.FailSafeUnconfirmed, Cause: "its clock is far off"}}
	})
	r.tick(5 * time.Second)
	if got := kinds(carAlerts(t, v)); !slices.Equal(got, []loop.AlertKind{loop.AlertFailSafeUnconfirmed}) {
		t.Fatalf("with the report's condition present the alerts are %v, want the fail-safe-unconfirmed alert", got)
	}
}

// REQ-HA-ALERTS-001.C1, .C2: a load that should be drawing but does not respond
// (the decision's own condition) has an alert while it holds and not after.
func TestANotRespondingLoadHasAnAlertWhileTheDecisionSaysSo(t *testing.T) {
	var silent atomic.Bool
	var rg atomic.Pointer[rig]
	r, v := alertRig(t, 5, load.Passes{"car": true}, func(o *loop.Options) {
		o.Steps = func(string) loop.Step {
			return conditionStep{inner: func() loop.Step { return rg.Load().rec },
				set: func(c *core.Conditions) { c.NotResponding = silent.Load() }}
		}
	})
	rg.Store(r)
	r.start()
	r.tick(5 * time.Second)
	if as := carAlerts(t, v); len(as) != 0 {
		t.Fatalf("a responding load has alerts %+v", as)
	}
	silent.Store(true)
	r.tick(5 * time.Second)
	if got := kinds(carAlerts(t, v)); !slices.Equal(got, []loop.AlertKind{loop.AlertNotResponding}) {
		t.Fatalf("a load that does not respond has alerts %v", got)
	}
	silent.Store(false)
	r.tick(5 * time.Second)
	if as := carAlerts(t, v); len(as) != 0 {
		t.Fatalf("a load that responds again still has alerts %+v", as)
	}
}

// REQ-HA-ALERTS-001.C1, .C2: a load without a covering commissioning pass has an
// alert that names the command to commission it, and has none with one.
func TestAnUncommissionedLoadHasAnAlert(t *testing.T) {
	r, v := alertRig(t, 5, load.Passes{}, nil)
	r.start()
	r.tick(5 * time.Second)
	as := carAlerts(t, v)
	if len(as) != 1 || as[0].Kind != loop.AlertUncommissioned || !strings.Contains(as[0].Words, "solcharge commission") {
		t.Fatalf("an uncommissioned load has alerts %+v", as)
	}
	r2, v2 := alertRig(t, 5, load.Passes{"car": true}, nil)
	r2.start()
	r2.tick(5 * time.Second)
	if as := carAlerts(t, v2); len(as) != 0 {
		t.Fatalf("a commissioned load has alerts %+v", as)
	}
}

// REQ-HA-ALERTS-001.C1, .C2: a lost link is not itself an alert: a load that has
// gone quiet and is lost has no alert of its own, and does not lose the fault
// alert it had, whose cause it cannot be judged to have cleared.
func TestALostLinkIsNoAlertAndKeepsAnAlertItCannotJudge(t *testing.T) {
	r, v := alertRig(t, 5, load.Passes{"car": true}, nil)
	r.start()
	r.tick(5 * time.Second)
	r.car.Silence()
	r.tick(2 * time.Minute)
	l, _ := v.car(v.last().At)
	if !l.Lost {
		t.Fatal("the quiet load is not lost")
	}
	if len(l.Alerts) != 0 {
		t.Fatalf("a lost link made alerts %+v", l.Alerts)
	}
	r2, v2 := alertRig(t, 5, load.Passes{"car": true}, nil)
	r2.start()
	r2.car.Set(faulted(true))
	r2.tick(5 * time.Second)
	r2.car.Silence()
	r2.tick(2 * time.Minute)
	if l, _ := v2.car(v2.last().At); !l.Lost || !slices.Equal(kinds(l.Alerts), []loop.AlertKind{loop.AlertFault}) {
		t.Fatalf("a lost faulted load has alerts %+v (lost %v), want its fault alert kept", l.Alerts, l.Lost)
	}
}

// REQ-HA-ALERTS-001.C1, .C2: stale site measurements are an alert of the site,
// raised while they are stale and cleared by the first fresh reading.
func TestStaleSiteMeasurementsAreASiteAlert(t *testing.T) {
	r, _ := alertRig(t, 5, load.Passes{"car": true}, nil)
	r.start()
	stop := r.meter(time.Second)
	r.clock.Advance(10 * time.Second)
	if as := r.loop.Alerts().Site; len(as) != 0 {
		t.Fatalf("fresh measurements raise alerts %+v", as)
	}
	stop()
	r.clock.Advance(2 * time.Minute) // the grid reading is fresh for 50 s
	as := r.loop.Alerts().Site
	if len(as) != 1 || as[0].Kind != loop.AlertStaleSite || as[0].Load != "" {
		t.Fatalf("stale measurements give site alerts %+v", as)
	}
	r.tick(5 * time.Second)
	if as := r.loop.Alerts().Site; len(as) != 0 {
		t.Fatalf("fresh measurements again leave alerts %+v", as)
	}
	if h := r.loop.Alerts().History; len(h) != 1 || h[0].Kind != loop.AlertStaleSite {
		t.Fatalf("the history holds %+v, want the stale-site alert", h)
	}
}

// REQ-HA-ALERTS-001.C3: the history holds at most the configured length, newest
// first, and one more cleared alert drops exactly the oldest. Boundary: a history
// at its bound with no further clearing loses nothing.
func TestTheHistoryDropsExactlyTheOldestAtItsBound(t *testing.T) {
	const keep = 3
	r, _ := alertRig(t, keep, load.Passes{"car": true}, nil)
	r.start()
	conds := []load.ConditionKind{load.Unreadable, load.MissingCapability, load.FailSafeUnconfirmed, load.MissingValue}
	want := []loop.AlertKind{loop.AlertUnreadable, loop.AlertMissingCapability, loop.AlertFailSafeUnconfirmed}
	for i, k := range conds {
		r.car.Set(func(rp *load.Report) { rp.Conditions = []load.Condition{{Kind: k, Cause: "x"}} })
		r.tick(5 * time.Second)
		r.car.Set(func(rp *load.Report) { rp.Conditions = nil })
		r.tick(5 * time.Second)
		h := r.loop.Alerts().History
		switch {
		case i < keep:
			if len(h) != i+1 {
				t.Fatalf("after %d cleared alerts the history holds %d", i+1, len(h))
			}
		default:
			if len(h) != keep {
				t.Fatalf("at the bound of %d the history holds %d", keep, len(h))
			}
			// the oldest, the unreadable alert, is gone: newest first, the three after it
			if got := kinds(h); !slices.Equal(got, []loop.AlertKind{loop.AlertUnreadable, loop.AlertFailSafeUnconfirmed, loop.AlertMissingCapability}) {
				t.Fatalf("the history holds %v, want the newest first without the oldest", got)
			}
		}
		if i == keep-1 {
			if got := kinds(h); !slices.Equal(got, []loop.AlertKind{want[2], want[1], want[0]}) {
				t.Fatalf("a history at its bound holds %v, want all three newest first", got)
			}
		}
	}
	r.tick(30 * time.Second)
	if n := len(r.loop.Alerts().History); n != keep {
		t.Errorf("a history at its bound with nothing clearing holds %d", n)
	}
}

// REQ-HA-ALERTS-001.C1, .C2, .C3: a stall in deciding is an alert of the site
// that the loop's record holds with no decision to observe, and that clears at
// the first decision taken within the bound again.
func TestAStallIsASiteAlertClearedWhenDecidingResumes(t *testing.T) {
	r, _ := alertRig(t, 5, load.Passes{"car": true}, nil)
	r.start()
	if as := r.loop.Alerts().Site; len(as) != 0 {
		t.Fatalf("a loop deciding in time has site alerts %+v", as)
	}
	r.clock.Skip(40 * time.Second)
	r.clock.Advance(0) // the watchdog, due in the gap, runs late
	r.rec.slow = 0
	as := r.loop.Alerts().Site
	if len(as) != 1 || as[0].Kind != loop.AlertStall {
		// the overdue decision may have resumed deciding already: the stall is then in the history
		h := r.loop.Alerts().History
		if len(h) != 1 || h[0].Kind != loop.AlertStall {
			t.Fatalf("a stall gives site alerts %+v and history %+v", as, h)
		}
	}
	r.tick(10 * time.Second)
	if as := r.loop.Alerts().Site; len(as) != 0 {
		t.Fatalf("deciding resumed and the site still has alerts %+v", as)
	}
	h := r.loop.Alerts().History
	if len(h) != 1 || h[0].Kind != loop.AlertStall || h[0].Cleared.Before(h[0].Raised) || h[0].Raised.IsZero() {
		t.Fatalf("the history holds %+v, want the stall with its times", h)
	}
}

// REQ-HA-ALERTS-001.C2 (boundary): a stall's alert is active while the stall
// lasts, shown as a site alert before deciding resumes, and clears at the first
// decision within the bound.
func TestAStallAlertIsActiveWhileTheStallLasts(t *testing.T) {
	r, _ := alertRig(t, 5, load.Passes{"car": true}, nil)
	r.start()
	r.rec.slow = 12 * time.Second
	r.clock.Advance(2500 * time.Millisecond) // a decision 12 s late: a stall
	as := r.loop.Alerts().Site
	if len(as) != 1 || as[0].Kind != loop.AlertStall || !strings.Contains(as[0].Words, "stalled") {
		t.Fatalf("a stall gives site alerts %+v", as)
	}
	r.rec.slow = 0
	r.clock.Advance(5 * time.Second)
	if as := r.loop.Alerts().Site; len(as) != 0 {
		t.Fatalf("deciding resumed and the alert stays: %+v", as)
	}
}

// REQ-HA-ALERTS-001.C1, .C2: a state file that cannot be written is an alert of
// the site while writes fail, and clears with the first write that succeeds.
func TestAStateFileThatCannotBeWrittenIsASiteAlert(t *testing.T) {
	var fail atomic.Bool
	var mu sync.Mutex
	r, _ := alertRig(t, 5, load.Passes{"car": true}, func(o *loop.Options) {
		o.StateDir, o.WriteInterval, o.MaxUnaccounted, o.MaxSessions = t.TempDir(), time.Minute, 4, 3
		o.Write = func(dir string, f state.File) error {
			mu.Lock()
			defer mu.Unlock()
			if fail.Load() {
				return errors.New("disk full")
			}
			return state.Write(dir, f)
		}
	})
	r.start()
	fail.Store(true)
	r.tick(3 * time.Minute)
	waitFor(t, "the state file alert", func() bool {
		as := r.loop.Alerts().Site
		return len(as) == 1 && as[0].Kind == loop.AlertStateFile &&
			as[0].Words == "Energy totals cannot be saved. Those since the last save would be lost on a restart. The system's log gives the cause."
	})
	fail.Store(false)
	r.tick(3 * time.Minute)
	waitFor(t, "the state file alert to clear", func() bool { return len(r.loop.Alerts().Site) == 0 })
	if h := r.loop.Alerts().History; len(h) != 1 || h[0].Kind != loop.AlertStateFile {
		t.Fatalf("the history holds %+v", h)
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("never: %s", what)
}

// REQ-HA-ALERTS-001.C1, JRN-UNATTENDED-DAY-001.C3: a deadline demand whose target
// is expected after its deadline has an alert, and one expected at its deadline
// has none: the same boundary the load's progress shows.
func TestADeadlineExpectedToBeMissedIsAnAlert(t *testing.T) {
	const policy = `  demands:
    - name: by evening
      load: car
      days: [mon]
      from: "09:00"
      until: "20:00"
      target_kwh: 8.28
      deadline: "18:00"
`
	for _, c := range []struct {
		name   string
		offset time.Duration
		alert  bool
	}{
		{"expected time at the deadline", time.Hour, false},
		{"expected time a second after it", time.Hour + time.Second, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			start := t0.Add(c.offset)
			v := &views{}
			r := newRigAt(t, start, windowText(policy), load.Passes{"car": true}, nil, func(o *loop.Options) {
				o.StateDir, o.WriteInterval, o.MaxUnaccounted, o.MaxSessions = knownRateDir(t, 1380), time.Minute, 4, 3
				o.Observe, o.MaxAlerts = v.set, 5
			})
			r.site.SetHouse(simsite.Constant(500))
			r.site.SetSolar(simsite.Constant(0))
			t.Cleanup(r.loop.Stop)
			r.start()
			l, ok := v.car(start)
			if !ok {
				t.Fatal("no first decision")
			}
			got := slices.Contains(kinds(l.Alerts), loop.AlertDeadline)
			if got != c.alert {
				t.Fatalf("alerts %+v, want a deadline alert: %v", l.Alerts, c.alert)
			}
			// The deadline's day as a person says it, and no year or ISO date
			// (OBL-USABILITY-001.C1).
			if c.alert && l.Alerts[0].Words != "car will miss its 18:00 deadline today." {
				t.Errorf("the words are %q, want the load, its deadline and the day", l.Alerts[0].Words)
			}
			for _, a := range l.Alerts {
				for _, f := range plain.Faults(a.Words) {
					t.Errorf("the alert %q has %s", a.Words, f)
				}
			}
		})
	}
}

// REQ-HA-ALERTS-001.C2 (boundary): a load whose cause the decision cannot judge
// because its link is lost keeps every alert it had, of each kind, neither
// cleared from absent data nor raised, until it reports again. The cause's
// absence at the lost decision is the near-miss: it must not clear the alert.
func TestALostLoadKeepsEveryAlertItCannotJudge(t *testing.T) {
	cond := func(k load.ConditionKind) func(*load.Report) {
		return func(rp *load.Report) { rp.Conditions = []load.Condition{{Kind: k, Cause: "the cause"}} }
	}
	for _, c := range []struct {
		name string
		kind loop.AlertKind
		set  func(*load.Report)
	}{
		{"unreadable", loop.AlertUnreadable, cond(load.Unreadable)},
		{"missing capability", loop.AlertMissingCapability, cond(load.MissingCapability)},
		{"fail-safe unconfirmed", loop.AlertFailSafeUnconfirmed, cond(load.FailSafeUnconfirmed)},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, v := alertRig(t, 5, load.Passes{"car": true}, nil)
			r.start()
			r.car.Set(c.set)
			r.tick(5 * time.Second)
			if got := kinds(carAlerts(t, v)); !slices.Equal(got, []loop.AlertKind{c.kind}) {
				t.Fatalf("before the loss the alerts are %v, want %s", got, c.kind)
			}
			r.car.Silence()
			r.tick(2 * time.Minute)
			// The cause is absent from what a lost load's last report now shows.
			r.car.Set(func(rp *load.Report) { rp.Conditions = nil })
			r.tick(5 * time.Second)
			l, _ := v.car(v.last().At)
			if !l.Lost || !slices.Equal(kinds(l.Alerts), []loop.AlertKind{c.kind}) {
				t.Fatalf("a lost load has alerts %+v (lost %v), want %s kept", l.Alerts, l.Lost, c.kind)
			}
			if h := r.loop.Alerts().History; len(h) != 0 {
				t.Errorf("the history holds %+v: an alert cleared from absent data", h)
			}
		})
	}
	t.Run("not responding", func(t *testing.T) {
		var silent atomic.Bool
		var rg atomic.Pointer[rig]
		r, v := alertRig(t, 5, load.Passes{"car": true}, func(o *loop.Options) {
			o.Steps = func(string) loop.Step {
				return conditionStep{inner: func() loop.Step { return rg.Load().rec },
					set: func(c *core.Conditions) { c.NotResponding = silent.Load() }}
			}
		})
		rg.Store(r)
		r.start()
		silent.Store(true)
		r.tick(5 * time.Second)
		r.car.Silence()
		r.tick(2 * time.Minute)
		silent.Store(false) // the decision no longer says so while the load is lost
		r.tick(5 * time.Second)
		l, _ := v.car(v.last().At)
		if !l.Lost || !slices.Equal(kinds(l.Alerts), []loop.AlertKind{loop.AlertNotResponding}) {
			t.Fatalf("a lost load has alerts %+v (lost %v), want not-responding kept", l.Alerts, l.Lost)
		}
	})
	t.Run("uncommissioned", func(t *testing.T) {
		r, v := alertRig(t, 5, load.Passes{}, nil)
		r.start()
		r.tick(5 * time.Second)
		r.car.Silence()
		r.tick(2 * time.Minute)
		l, _ := v.car(v.last().At)
		if !l.Lost || !slices.Equal(kinds(l.Alerts), []loop.AlertKind{loop.AlertUncommissioned}) {
			t.Fatalf("a lost load has alerts %+v (lost %v), want uncommissioned kept", l.Alerts, l.Lost)
		}
	})
	t.Run("deadline", func(t *testing.T) {
		const policy = `  demands:
    - name: by evening
      load: car
      days: [mon]
      from: "09:00"
      until: "20:00"
      target_kwh: 8.28
      deadline: "18:00"
`
		start := t0.Add(time.Hour + time.Second)
		v := &views{}
		r := newRigAt(t, start, windowText(policy), load.Passes{"car": true}, nil, func(o *loop.Options) {
			o.StateDir, o.WriteInterval, o.MaxUnaccounted, o.MaxSessions = knownRateDir(t, 1380), time.Minute, 4, 3
			o.Observe, o.MaxAlerts = v.set, 5
		})
		r.site.SetHouse(simsite.Constant(500))
		r.site.SetSolar(simsite.Constant(0))
		t.Cleanup(r.loop.Stop)
		r.start()
		r.tick(5 * time.Second)
		r.car.Silence()
		r.tick(2 * time.Minute)
		l, _ := v.car(v.last().At)
		if !l.Lost || !slices.Contains(kinds(l.Alerts), loop.AlertDeadline) {
			t.Fatalf("a lost load has alerts %+v (lost %v), want the deadline alert kept", l.Alerts, l.Lost)
		}
	})
}

// REQ-HA-ALERTS-001.C1 (near-miss and boundary): the site's measurements are
// stale once the grid reading's age reaches its freshness bound (50 s: fresh
// while younger than the bound, as the program counts the interval). A decision
// at 49 s of age raises no alert; one at exactly 50 s does.
func TestStaleSiteAlertAtTheFreshnessBound(t *testing.T) {
	r, _ := alertRig(t, 5, load.Passes{"car": true}, nil)
	r.start() // the only grid reading, received now
	r.clock.Advance(49 * time.Second)
	r.loop.Measured()
	if as := r.loop.Alerts().Site; len(as) != 0 {
		t.Fatalf("a grid reading 49 s old raises alerts %+v", as)
	}
	r.clock.Advance(time.Second)
	r.loop.Measured()
	if as := r.loop.Alerts().Site; len(as) != 1 || as[0].Kind != loop.AlertStaleSite {
		t.Fatalf("a grid reading exactly 50 s old gives site alerts %+v, want the stale-site alert", as)
	}
}

// REQ-HA-ALERTS-001.C2: a load a commissioning check holds is not judged, so it
// keeps the alerts it has while claimed, and once released is judged afresh from
// its report: a fault that ended meanwhile clears then, into the history.
func TestAClaimedLoadKeepsItsAlertsAndIsJudgedAgainWhenReleased(t *testing.T) {
	r, v := alertRig(t, 5, load.Passes{"car": true}, nil)
	r.start()
	r.car.Set(faulted(true))
	r.tick(5 * time.Second)
	if got := kinds(carAlerts(t, v)); !slices.Equal(got, []loop.AlertKind{loop.AlertFault}) {
		t.Fatalf("the alerts are %v, want the fault", got)
	}
	release, err := r.loads.Commissioning.Claim("car")
	if err != nil {
		t.Fatal(err)
	}
	r.car.Set(faulted(false)) // the cause ends while the check holds the load
	r.tick(10 * time.Second)
	if got := kinds(carAlerts(t, v)); !slices.Equal(got, []loop.AlertKind{loop.AlertFault}) {
		t.Fatalf("a claimed load has alerts %v, want its fault kept", got)
	}
	if h := r.loop.Alerts().History; len(h) != 0 {
		t.Fatalf("the history holds %+v: an alert cleared while the load was claimed", h)
	}
	release()
	r.tick(10 * time.Second)
	if got := carAlerts(t, v); len(got) != 0 {
		t.Fatalf("a released load whose fault ended has alerts %+v", got)
	}
	if h := r.loop.Alerts().History; len(h) != 1 || h[0].Kind != loop.AlertFault {
		t.Fatalf("the history holds %+v, want the fault", h)
	}
}

// REQ-HA-ALERTS-001.C2: a load that recovers from being lost is judged again
// from its fresh report: a cause that ended during the loss clears then, and one
// that persists stays one alert.
func TestALostThenRecoveredLoadIsJudgedFromItsFreshReport(t *testing.T) {
	r, v := alertRig(t, 5, load.Passes{"car": true}, nil)
	r.start()
	r.car.Set(faulted(true))
	r.tick(5 * time.Second)
	r.car.Silence()
	r.tick(2 * time.Minute)
	if l, _ := v.car(v.last().At); !l.Lost || !slices.Equal(kinds(l.Alerts), []loop.AlertKind{loop.AlertFault}) {
		t.Fatalf("lost: alerts %+v (lost %v), want the fault kept", l.Alerts, l.Lost)
	}
	r.car.Set(faulted(false))
	r.car.Resume() // the load speaks again, the fault gone
	r.tick(10 * time.Second)
	l, _ := v.car(v.last().At)
	if l.Lost || len(l.Alerts) != 0 {
		t.Fatalf("recovered: alerts %+v (lost %v), want none", l.Alerts, l.Lost)
	}
	if h := r.loop.Alerts().History; len(h) != 1 || h[0].Kind != loop.AlertFault {
		t.Fatalf("the history holds %+v, want the fault", h)
	}
}

// REQ-DEVICE-PROFILE-001.C5, OBL-USABILITY-001.C1: a load missing a value it is
// controlled without is said to be still controlled; one also missing a value it
// needs reads as unreadable, whichever condition is reported first.
func TestAMissingReportedOnlyValueNeverReadsAsUnreadable(t *testing.T) {
	need := load.Condition{Kind: load.Unreadable, Words: "Its power reading is missing or makes no sense"}
	spare := load.Condition{Kind: load.MissingValue, Words: "voltage reading is missing or makes no sense"}
	const unreadable = "car cannot be read. Its power reading is missing or makes no sense. No command is sent to it until it can."
	for _, c := range []struct {
		name  string
		conds []load.Condition
		want  string
	}{
		{"reported-only alone", []load.Condition{spare}, "car's voltage reading is missing or makes no sense. It is still controlled."},
		{"needed alone", []load.Condition{need}, unreadable},
		{"both, needed first", []load.Condition{need, spare}, unreadable},
		{"both, needed last", []load.Condition{spare, need}, unreadable},
	} {
		r, v := alertRig(t, 5, load.Passes{"car": true}, nil)
		r.start()
		r.car.Set(func(rp *load.Report) { rp.Conditions = c.conds })
		r.tick(5 * time.Second)
		if as := carAlerts(t, v); len(as) != 1 || as[0].Words != c.want {
			t.Errorf("%s: the alerts are %+v, want %q", c.name, as, c.want)
		}
	}
}

// OBL-USABILITY-001.C1: the wait for a fail-safe is said from the time it began
// on the site's clock, with its day when that is not today there.
func TestAnUnconfirmedFailSafeAlertSaysSinceWhenInTheSitesTime(t *testing.T) {
	const head = "car has not confirmed that it will fall back to a safe level if contact is lost. It has been waiting since "
	const tail = " It is held at its lowest running level or off until it does."
	// The rig's clock starts at 11:00 on 1 June in a zone an hour ahead of UTC.
	for _, c := range []struct {
		name  string
		since time.Time
		want  string
	}{
		{"today", time.Date(2026, 6, 1, 9, 5, 0, 0, time.UTC), "10:05."},
		{"the first minute of today", time.Date(2026, 5, 31, 23, 0, 0, 0, time.UTC), "00:00."},
		{"the last minute of yesterday", time.Date(2026, 5, 31, 22, 59, 0, 0, time.UTC), "23:59 yesterday."},
	} {
		r, v := alertRig(t, 5, load.Passes{"car": true}, nil)
		r.start()
		r.car.Set(func(rp *load.Report) {
			rp.Conditions = []load.Condition{{Kind: load.FailSafeUnconfirmed, Since: c.since, Cause: "installing its fail-safe failed: raw"}}
		})
		r.tick(5 * time.Second)
		if as := carAlerts(t, v); len(as) != 1 || as[0].Words != head+c.want+tail {
			t.Errorf("%s: the alerts are %+v, want %q", c.name, as, head+c.want+tail)
		}
	}
}
