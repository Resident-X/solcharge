package core_test

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/allocate"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/request"
)

const stopNamed = "Stopped at the household's request"

var clockTime = regexp.MustCompile(`\d\d:\d\d`)

// REQ-HA-LOAD-PROGRESS-001.C5: a stop with a stated end, in virtual time and
// through the decision boundary, is named as stopped with that end at the
// decision it takes effect, at the decision just before its end, and no
// longer at the end instant itself; a far-off end carries its year and an end
// on a whole minute no seconds.
func TestAStopWithAnEndIsNamedUntilThatEndExactly(t *testing.T) {
	p := newPlan(t, coretest.Cfg, 3000)
	p.run(3 * time.Minute)
	until := p.next().Add(time.Minute)
	p.set(request.Request{Kind: request.Stop, Until: until})
	d := p.tick() // the decision the stop takes effect
	want := stopNamed + " until " + until.Format("15:04:05") + " on " + until.Format("2 Jan") + ", or sooner if its session ends or it is withdrawn."
	if d.Reason != want {
		t.Fatalf("at the stop: reason %q, want %q", d.Reason, want)
	}
	for p.next().Add(5 * time.Second).Before(until) {
		p.tick()
	}
	if d := p.tick(); !p.l.Now.Add(5*time.Second).Equal(until) || !strings.HasPrefix(d.Reason, stopNamed) {
		t.Fatalf("one decision before the end (%s): %q", p.l.Now, d.Reason)
	}
	d = p.tick() // the end instant
	if !p.l.Now.Equal(until) || strings.Contains(d.Reason, stopNamed) || len(p.view.Lapsed) != 1 {
		t.Errorf("at the end instant %s: reason %q lapsed %+v, want the stop not named", p.l.Now, d.Reason, p.view.Lapsed)
	}
}

func TestAFarOffStopEndNamesItsYear(t *testing.T) {
	p := newPlan(t, coretest.Cfg, 3000)
	until := p.next().AddDate(1, 0, 0).Add(7 * time.Second)
	p.set(request.Request{Kind: request.Stop, Until: until})
	d := p.tick()
	if !strings.Contains(d.Reason, until.Format("15:04:05 on 2 Jan 2006")) {
		t.Errorf("reason %q lacks the end with its year", d.Reason)
	}
	// An end on a whole minute carries no seconds.
	q := newPlan(t, coretest.Cfg, 3000)
	whole := q.next().AddDate(1, 0, 0).Truncate(time.Minute).Add(time.Minute)
	q.set(request.Request{Kind: request.Stop, Until: whole})
	if d := q.tick(); !strings.Contains(d.Reason, whole.Format("15:04 on 2 Jan 2006")) || strings.Contains(d.Reason, whole.Format("15:04:00")) {
		t.Errorf("reason %q, want the end without seconds", d.Reason)
	}
}

// REQ-HA-LOAD-PROGRESS-001.C5: a stop with no end on a load with sessions is
// named as lasting until its session ends or it is withdrawn, never with a
// clock end; withdrawing it ends the naming at the next decision.
func TestAStopWithNoEndOnALoadWithSessionsNamesSessionAndWithdrawal(t *testing.T) {
	p := newPlan(t, coretest.Cfg, 3000)
	p.set(request.Request{Kind: request.Stop})
	d := p.run(10 * time.Second)
	if d.Reason != stopNamed+" until its session ends or it is withdrawn." || clockTime.MatchString(d.Reason) {
		t.Errorf("reason %q", d.Reason)
	}
	p.book = p.book.Withdraw(request.Stop)
	if d := p.tick(); strings.Contains(d.Reason, stopNamed) {
		t.Errorf("after the withdrawal the reason is %q", d.Reason)
	}
}

// REQ-HA-LOAD-PROGRESS-001.C5: on a load with no sessions a stop with no end
// says until withdrawn, with no session and no end.
func TestAStopWithNoEndOnALoadWithoutSessionsSaysUntilWithdrawn(t *testing.T) {
	cfg := coretest.Cfg
	cfg.Load.AlwaysAvailable = true
	now := coretest.T0
	b, err := request.Book{}.Set(request.Request{Kind: request.Stop}, now, request.Session{}, false, cfg.Load.Conversion())
	if err != nil {
		t.Fatal(err)
	}
	_, v := b.At(now.Add(time.Second), request.Session{}, false, cfg.Load.Conversion())
	l := coretest.NewLoop(t, cfg)
	l.SurplusW = 3000
	l.In.Request = core.Request{Kind: core.RequestStop, Ends: v.Ends}
	d := l.Tick()
	if d.Reason != stopNamed+" until withdrawn." {
		t.Errorf("reason %q, want a stop until withdrawn", d.Reason)
	}
	if strings.Contains(d.Reason, "session") || clockTime.MatchString(d.Reason) || strings.Contains(d.Reason, "later request") {
		t.Errorf("reason %q names an end it was not given", d.Reason)
	}
}

// REQ-HA-LOAD-PROGRESS-001.C5, DEC-STOP-WITHOUT-END-HOLDS-UNTIL-WITHDRAWN: the
// stop is named whatever else binds the command (a stale measurement, no
// demand covering the time), but not on a load that reports a fault.
func TestAStopIsNamedWhateverElseBindsButNotOverAFault(t *testing.T) {
	for name, f := range map[string]func(*coretest.Loop){
		"grid silent":  func(l *coretest.Loop) { l.GridOff = true },
		"meter silent": func(l *coretest.Loop) { l.MeterOff = true },
	} {
		p := newPlan(t, coretest.Cfg, 3000)
		p.run(3 * time.Minute)
		p.set(request.Request{Kind: request.Stop})
		f(p.l)
		d := p.run(5 * time.Minute) // past the stale grace
		if !strings.HasPrefix(d.Reason, stopNamed) {
			t.Errorf("%s: reason %q", name, d.Reason)
		}
	}
	p := newPlan(t, coretest.Cfg, 3000, allDay("car", 1, 0, 0))
	p.set(request.Request{Kind: request.Stop})
	if d := p.run(10 * time.Second); !strings.HasPrefix(d.Reason, stopNamed) {
		t.Errorf("with a standing demand: reason %q", d.Reason)
	}
	q := newPlan(t, coretest.Cfg, 3000)
	q.set(request.Request{Kind: request.Stop})
	q.l.In.Fault = true
	if d := q.run(10 * time.Second); strings.Contains(d.Reason, stopNamed) {
		t.Errorf("a faulted load's reason is %q, want the fault to win", d.Reason)
	}
}

// REQ-HA-LOAD-PROGRESS-001.C5, DEC-STOP-WITHOUT-END-HOLDS-UNTIL-WITHDRAWN: a
// stop in force on a load that has stopped reporting is not named: the load is
// lost, so the lost binding speaks and the stop's name does not, up to the
// decision before it reports again, and is named again from the decision it
// has reported.
func TestAStopOnALostLoadIsNotNamedUntilItReportsAgain(t *testing.T) {
	p := newPlan(t, coretest.Cfg, 3000)
	p.run(3 * time.Minute)
	p.set(request.Request{Kind: request.Stop})
	p.l.Silent = true
	lost := 0
	for range 20 {
		d := p.tick()
		if d.Binding == core.BindingLost {
			lost++
			if strings.Contains(d.Reason, stopNamed) {
				t.Errorf("%s: a lost load's reason is %q, want the stop not named", p.l.Now.Sub(coretest.T0), d.Reason)
			}
		} else if !strings.HasPrefix(d.Reason, stopNamed) {
			t.Errorf("%s: before the load is lost the reason is %q, want the stop named", p.l.Now.Sub(coretest.T0), d.Reason)
		}
	}
	if lost == 0 {
		t.Fatal("the load never became lost")
	}
	p.l.Silent = false
	if d := p.tick(); d.Binding == core.BindingLost || !strings.HasPrefix(d.Reason, stopNamed) {
		t.Errorf("at the first decision after it reports again: binding %q reason %q, want the stop named", d.Binding, d.Reason)
	}
}

// REQ-HA-LOAD-PROGRESS-001.C5: a stop is a command to draw nothing, so while
// a measurement it relies on goes stale the load is held off and the stop is
// named at every decision through the grace and past it, including the
// decision the binding turns to stale data and every one after it, never as a
// held command that leaves the stop unnamed. The command is 0 W throughout,
// never kept above 0 W through the grace, so a stop holds the load off at
// once and the name never lapses while stale data takes over the binding.
func TestAStopStaysNamedThroughTheStaleGraceAndAfter(t *testing.T) {
	p := newPlan(t, coretest.Cfg, 3000)
	p.run(3 * time.Minute)
	p.set(request.Request{Kind: request.Stop})
	p.l.GridOff = true
	lastFresh := p.l.Now // the last grid reading is the one received now
	var graceEnd time.Time
	for range 40 {
		d := p.tick()
		if d.Command.Keep() || d.Command.W() != 0 {
			t.Errorf("%s: the stop leaves the command %+v, want 0 W", p.l.Now.Sub(coretest.T0), d.Command)
		}
		if !strings.HasPrefix(d.Reason, stopNamed) {
			t.Errorf("%s (binding %s): reason %q, want the stop named", p.l.Now.Sub(coretest.T0), d.Binding, d.Reason)
		}
		if d.Binding == core.BindingStale && graceEnd.IsZero() {
			graceEnd = p.l.Now
		}
	}
	if age := graceEnd.Sub(lastFresh); graceEnd.IsZero() || age < coretest.Cfg.Site.Grid.MaxAge {
		t.Errorf("the binding turned to stale data %v after the last reading, want no sooner than its %v freshness", age, coretest.Cfg.Site.Grid.MaxAge)
	}
}

// REQ-HA-LOAD-PROGRESS-001.C5: the stop stays named, and never gives way to
// what the allocator says it waits on, whichever way the allocator holds the
// surplus, and while the site's import limit is over.
func TestAStopIsNamedOverAnAllocatorWaitAndTheImportCap(t *testing.T) {
	for name, w := range map[string]allocate.Wait{
		"guaranteed draw": allocate.WaitGuaranteed, "higher rank": allocate.WaitPriority, "shared rank": allocate.WaitShared,
		"give way": allocate.WaitGiveWay, "awaiting": allocate.WaitAwaiting,
	} {
		p := newPlanWith(t, coretest.Cfg, 3000, func(l *coretest.Loop) { l.In.Alloc = grant(0, w, "surplus serves the water", true) })
		p.set(request.Request{Kind: request.Stop})
		for range 3 {
			d := p.tick()
			if want := stopNamed + " until its session ends or it is withdrawn."; d.Reason != want {
				t.Errorf("%s: reason %q, want %q", name, d.Reason, want)
			}
		}
		// Near-miss: with no stop the same allocator wait is what the load shows.
		q := newPlanWith(t, coretest.Cfg, 3000, func(l *coretest.Loop) { l.In.Alloc = grant(0, w, "surplus serves the water", true) })
		if d := q.tick(); d.Reason != "surplus serves the water." {
			t.Errorf("%s without a stop: reason %q, want the allocator's wait", name, d.Reason)
		}
	}
	cfg := coretest.Cfg
	cfg.ImportLimitW, cfg.CapTime, cfg.CapInterval = 3000, 0, 0
	p := newPlan(t, cfg, 3000)
	p.run(3 * time.Minute)
	p.set(request.Request{Kind: request.Stop})
	p.l.SurplusW = -3500 // the site imports over its limit
	for range 3 {
		d := p.tick()
		if !strings.HasPrefix(d.Reason, stopNamed) || d.Command.W() != 0 {
			t.Errorf("over the import limit: command %+v reason %q, want 0 W with the stop named", d.Command, d.Reason)
		}
	}
}

// REQ-HA-LOAD-PROGRESS-001.C5: a stop that a device's minimum on time defers
// leaves the load running, so it is not named as stopped: the protection's own
// reason is kept and says the stop asked for takes effect when the protection
// ends, with that time; the stop is named from the first decision at or after
// the protection ends, and the one just before still says pending.
func TestAStopDeferredByMinimumOnTimeIsNamedWhenTheLoadIsStopped(t *testing.T) {
	cfg := coretest.Cfg
	cfg.Load.Protections = protect.Declared{MinOn: 5 * time.Minute}
	p := newPlan(t, cfg, 3000)
	p.run(2 * time.Minute)
	p.set(request.Request{Kind: request.Stop})
	var heldTo time.Time
	pending := 0
	for range 80 {
		d := p.tick()
		if d.Binding == core.BindingProtection {
			heldTo = d.Hold.Ends
			pending++
			end := heldTo.In(p.l.Now.Location()).Format("15:04:05 MST on 2 Jan")
			if d.Command.W() == 0 || strings.Contains(d.Reason, stopNamed) {
				t.Fatalf("%s: deferred stop gives command %+v reason %q", p.l.Now.Sub(coretest.T0), d.Command, d.Reason)
			}
			if !strings.Contains(d.Reason, "minimum on time") ||
				!strings.HasSuffix(d.Reason, "The stop asked for takes effect when the protection ends, at "+end+".") {
				t.Errorf("%s: deferred stop's reason %q does not keep the protection's words and name the stop's end %s", p.l.Now.Sub(coretest.T0), d.Reason, end)
			}
			continue
		}
		if heldTo.IsZero() {
			t.Fatalf("%s: the stop was not deferred: %+v", p.l.Now.Sub(coretest.T0), d)
		}
		if p.l.Now.Before(heldTo) || p.l.Now.Sub(heldTo) > 5*time.Second {
			t.Errorf("the load is stopped at %v, want the first decision at or after the hold ends %v", p.l.Now, heldTo)
		}
		if d.Command.W() != 0 || !strings.HasPrefix(d.Reason, stopNamed) || strings.Contains(d.Reason, "takes effect") {
			t.Errorf("after the hold: command %+v reason %q, want 0 W with the stop named, not pending", d.Command, d.Reason)
		}
		if pending == 0 {
			t.Error("no decision showed the stop as pending")
		}
		return
	}
	t.Fatal("the stop never took effect")
}

// REQ-HA-LOAD-PROGRESS-001.C5, near-miss: a protection hold with no stop
// request keeps the protection's reason unchanged, and a stop on a load with no
// protection stops at once with no pending wording.
func TestPendingStopWordingAppliesOnlyToAStopAProtectionDelays(t *testing.T) {
	cfg := coretest.Cfg
	cfg.Load.Protections = protect.Declared{MinOn: 30 * time.Minute}
	p := newPlan(t, cfg, 3000)
	p.run(2 * time.Minute)
	p.l.SurplusW = 0 // surplus ends: the controller wants to stop, no request
	held := false
	for range 80 {
		d := p.tick()
		if d.Binding == core.BindingProtection {
			held = true
			if strings.Contains(d.Reason, "takes effect") || strings.Contains(d.Reason, "stop asked for") {
				t.Fatalf("no stop request, reason %q says a stop is pending", d.Reason)
			}
		}
	}
	if !held {
		t.Fatal("the protection never held the load")
	}

	q := newPlan(t, coretest.Cfg, 3000)
	q.run(2 * time.Minute)
	q.set(request.Request{Kind: request.Stop})
	d := q.tick()
	if d.Command.W() != 0 || !strings.HasPrefix(d.Reason, stopNamed) || strings.Contains(d.Reason, "takes effect") {
		t.Errorf("no protection: command %+v reason %q, want 0 W stop named at once", d.Command, d.Reason)
	}
}
