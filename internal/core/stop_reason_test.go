package core_test

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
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
