package deadline_test

import (
	"bytes"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/deadline"
)

// ccfg predicts 3600 W, one watt-hour a second, so a 300 Wh step is expected
// every 300 s.
var ccfg = func() deadline.Config {
	c := cfg
	c.DefaultRateW = 3600
	return c
}()

// meter drives a learner on a register that moves in 300 Wh steps: the load
// draws drawW and delivers trueW, and phase is how far into a step the
// register already is.
type meter struct {
	l            deadline.Learner
	now          time.Time
	wh, phaseWh  float64
	drawW, trueW float64
	sentW, mostW float64
	// cmdW and stepW are the command of the sending decision and its step.
	cmdW, stepW float64
	// age is how long before the decision each reading was received.
	age   time.Duration
	stuck bool
	shown float64
}

func newMeter(trueW, phaseWh float64) *meter {
	return &meter{now: t0, drawW: 3600, trueW: trueW, phaseWh: phaseWh, sentW: 3600, mostW: 3600, cmdW: 3600, stepW: 230}
}

func (m *meter) value() float64 {
	if !m.stuck {
		m.shown = math.Floor((m.wh+m.phaseWh)/300) * 300
	}
	return m.shown
}

// tick is one decision while the load runs, with a newly received reading.
func (m *meter) tick() {
	m.now = m.now.Add(step)
	m.wh += m.trueW * step.Hours()
	m.read(deadline.Register{Wh: m.value(), At: m.now.Add(-m.age), Fresh: true})
}

// read is the decision at m.now with the reading given, or the latest taken.
func (m *meter) read(reg deadline.Register) {
	reg.MaxAge = time.Minute
	m.l.Observe(ccfg, m.now, reg, m.drawW, deadline.Sent{W: m.sentW, CmdW: m.cmdW, MostW: m.mostW, StepW: m.stepW}, true, true, 2*step)
}

func (m *meter) run(d time.Duration) {
	for range int(d / step) {
		m.tick()
	}
}

// stop ends the run.
func (m *meter) stop() {
	m.now = m.now.Add(step)
	m.l.Observe(ccfg, m.now, deadline.Register{Wh: m.value(), At: m.now, Fresh: true}, 0, deadline.Sent{}, true, false, 2*step)
}

// toStep runs until the register moves.
func (m *meter) toStep() {
	for was := m.l.LastWh; m.l.LastWh == was; {
		m.tick()
	}
}

// REQ-LATEST-START-001.C4: an unmoved register leaves the expected rate until
// it should have moved at that rate. Boundary: after exactly the time of a step
// it is not overdue, one decision later it is, and the rate is then the energy
// measured plus one step over the time counted, falling gradually. Near-miss: a
// reading not newly received, or not fresh, is no evidence; with no step seen
// the expected rate stands.
func TestTheRegisterIsOverdueOnlyAfterTheExpectedStep(t *testing.T) {
	m := newMeter(3600, 0)
	m.run(5 * time.Second)
	m.toStep()
	m.toStep()
	m.toStep()
	m.stuck = true
	overWh, expWh := m.l.OverWh, m.l.OverExpectedWh
	if m.l.StepWh != 300 || expWh <= 0 {
		t.Fatalf("premise: a step learned and a span counted: %+v", m.l)
	}
	for at := step; at <= 300*time.Second; at += step {
		m.tick()
		if got := m.l.Effective(ccfg); got != 3600 {
			t.Fatalf("%v after the movement the rate is %v, want the expected 3600 W", at, got)
		}
	}
	// A reading that is the same one again, or stale, says nothing.
	for _, c := range []struct {
		name string
		reg  deadline.Register
	}{
		{"not newly received", deadline.Register{Wh: m.shown, At: m.now, Fresh: true}},
		{"not fresh", deadline.Register{Wh: m.shown, At: m.now.Add(step)}},
	} {
		l := m.l
		l.Observe(ccfg, m.now.Add(step), c.reg, 3600, deadline.Sent{W: 3600, CmdW: 3600, MostW: 7200, StepW: 230}, true, true, 2*step)
		if got := l.Effective(ccfg); got != 3600 {
			t.Errorf("%s: the rate is %v, want the expected 3600 W", c.name, got)
		}
	}
	m.tick()
	want := 3600 * (overWh + 300) / (expWh + 305)
	if got := m.l.Effective(ccfg); got >= 3600 || math.Abs(got-want) > 1e-6 {
		t.Errorf("one decision overdue the rate is %v, want %v", got, want)
	}
	before := m.l.Effective(ccfg)
	m.run(time.Hour)
	if got := m.l.Effective(ccfg); !(got > 0 && got < before) {
		t.Errorf("an hour on the rate is %v, want it still falling and above zero", got)
	}
	// Boundary, where the pace so far is already below the expected rate but
	// the run is short of the minimum: at exactly the time of a step the
	// expected rate still stands, and one decision later it does not.
	for unmoved, want := range map[time.Duration]float64{
		300 * time.Second:      3600,
		300*time.Second + step: 400 / (505 * time.Second).Hours(),
	} {
		l := deadline.Learner{InRun: true, RunFor: time.Minute, StepWh: 300, OverWh: 100, OverExpectedWh: 200, UnmovedWh: unmoved.Seconds()}
		if got := l.Effective(ccfg); math.Abs(got-want) > 1e-6 {
			t.Errorf("%v unmoved: rate %v, want %v", unmoved, got, want)
		}
	}
	never := newMeter(3600, 0)
	never.stuck = true
	never.run(time.Hour)
	if got := never.l.Effective(ccfg); got != 3600 {
		t.Errorf("a register that never moved gives %v W, want the expected rate", got)
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: rate samples come from one
// register movement to a later one. A coarse register's samples match the true
// rate wherever in a step the run begins, time the register did not move is in
// none, and a run short of the minimum is not saved.
func TestSamplesAreMeasuredBetweenRegisterMovements(t *testing.T) {
	const trueW = 3000.0
	within := func(t *testing.T, l deadline.Learner) {
		t.Helper()
		if len(l.Samples) != 1 || math.Abs(l.Samples[0]-trueW)/trueW > ccfg.Tolerance {
			t.Errorf("samples %v, want one within %v of %v W", l.Samples, ccfg.Tolerance, trueW)
		}
	}
	for _, phase := range []float64{0, 1, 75, 150, 299} {
		m := newMeter(trueW, phase)
		m.run(20 * time.Minute)
		m.stop()
		within(t, m.l)
	}
	// The register stuck to the end of the run adds nothing to the sample.
	m := newMeter(trueW, 0)
	m.run(20 * time.Minute)
	m.stuck = true
	m.run(time.Hour)
	m.stop()
	within(t, m.l)
	// A run that never saw the register move twice saves nothing.
	never := newMeter(trueW, 0)
	never.stuck = true
	never.run(time.Hour)
	never.stop()
	short := newMeter(36000, 0) // moves every 30 s
	short.run(ccfg.MinRun)      // the first decision counts no time: a step short
	short.stop()
	if len(never.l.Samples) != 0 || len(short.l.Samples) != 0 {
		t.Errorf("samples %v and %v, want none", never.l.Samples, short.l.Samples)
	}
	enough := newMeter(36000, 0)
	enough.drawW, enough.sentW, enough.cmdW, enough.mostW = 36000, 36000, 36000, 36000
	enough.run(ccfg.MinRun + step)
	enough.stop()
	if len(enough.l.Samples) != 1 {
		t.Errorf("a run of the minimum saved %v", enough.l.Samples)
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a span with a decision gap,
// a register restart or draw below the expected rate is discarded: what was
// counted before stays, and the next count starts at the next movement.
func TestASpanWithAGapRestartOrLowDrawIsDiscarded(t *testing.T) {
	for name, disturb := range map[string]func(*meter){
		"register restart": func(m *meter) { m.wh, m.phaseWh = 0, 0; m.tick() },
		"low draw":         func(m *meter) { m.drawW = 3000; m.tick(); m.drawW = 3600 },
		"decision gap":     func(m *meter) { m.now = m.now.Add(time.Minute); m.tick() },
	} {
		t.Run(name, func(t *testing.T) {
			m := newMeter(3600, 0)
			m.run(5 * time.Second)
			m.toStep()
			m.toStep()
			m.run(time.Minute)
			counted := m.l.CountedAt
			disturb(m)
			m.toStep() // ends the discarded span
			if !m.l.CountedAt.Equal(counted) {
				t.Errorf("the disturbed span was counted: %+v", m.l)
			}
			m.toStep()
			if m.l.CountedAt.Equal(counted) || math.Abs(m.l.CountedWh/m.l.CountedExpectedWh-1) > 0.03 {
				t.Errorf("the next whole span was not counted at the true rate: %+v", m.l)
			}
		})
	}
}

// stuckLearner is a load running at a known 4600 W whose register is an hour
// past its step.
func stuckLearner() deadline.Learner {
	return deadline.Learner{Samples: []float64{4600, 4600, 4600}, InRun: true, StepWh: 300, UnmovedWh: 4600}
}

// movedLearner is stuckLearner after a movement at the given time, its span at
// spanW.
func movedLearner(at time.Time, spanW float64) deadline.Learner {
	l := stuckLearner()
	l.UnmovedWh, l.CountedAt, l.CountedExpectedWh, l.CountedWh = 0, at, 4600, spanW
	return l
}

// overdueBook is a demand made urgent by stuckLearner at t0, with time booked
// against a miss.
func overdueBook(t *testing.T) deadline.Book {
	t.Helper()
	var b deadline.Book
	f := facts(t0)
	if p := planAt(t, &b, stuckLearner(), f, 0); !p.Urgent || !p.ByOverdue {
		t.Fatalf("premise: urgent by the overdue register: %+v", p)
	}
	f.Now = t0.Add(step)
	planAt(t, &b, stuckLearner(), f, 0)
	if len(b.Pending["by evening"].Held) == 0 {
		t.Fatal("premise: time booked to a miss cause")
	}
	return b
}

// REQ-LATE-DEADLINE-001.C3: urgency raised only by an overdue register is
// judged on a counted movement: it drops, clearing the urgent time, the
// held latest start and the time booked to miss causes, when the latest start
// is then still ahead, and a preview from the same standing says the same.
// Boundary: a latest start at that very instant holds it, one second ahead
// drops it. Near-miss: a movement after the deadline and urgency saved without
// the mark are held; a slow first movement leaves it to a second.
func TestOverdueUrgencyIsJudgedOnAMeasuredMovement(t *testing.T) {
	// 9200 Wh at 4600 W is two hours; the latest start is that and the margin
	// before the deadline.
	latest := deadlineAt.Add(-2*time.Hour - cfg.Margin)
	for _, c := range []struct {
		name  string
		now   time.Time
		spanW float64
		drops bool
	}{
		{"on track", t0.Add(time.Minute), 4600, true},
		{"a second before the latest start", latest.Add(-time.Second), 4600, true},
		{"at the latest start", latest, 4600, false},
		{"slow movement", t0.Add(time.Minute), 300, false},
		{"a decision before the deadline", deadlineAt.Add(-step), 4600, false},
		{"at the deadline", deadlineAt, 4600, false},
		{"after the deadline", deadlineAt.Add(time.Second), 4600, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := overdueBook(t)
			l := movedLearner(c.now, c.spanW)
			o := b.Pending["by evening"]
			preview := deadline.PlanDemand(cfg, l, facts(c.now), deadlineAt, 9200, o.Standing(), nil).Plan
			p := planAt(t, &b, l, facts(c.now), 0)
			if p.Urgent == c.drops || preview.Urgent != p.Urgent || !preview.LatestStart.Equal(p.LatestStart) {
				t.Fatalf("plan %+v, preview %+v, want dropped %v", p, preview, c.drops)
			}
			o = b.Pending["by evening"]
			if c.drops && (!p.UrgentAt.IsZero() || !o.UrgentAt.IsZero() || !o.LatestStart.Equal(latest) || len(o.Held) != 0) {
				t.Errorf("a drop left %+v", o)
			}
			if !c.drops && !p.UrgentAt.Equal(t0) {
				t.Errorf("held urgency moved its time: %+v", p)
			}
			if !c.now.Before(deadlineAt) && (!p.ByOverdue || p.LookFailed) {
				t.Errorf("a look was taken at or after the deadline: %+v", p)
			}
		})
	}
	t.Run("saved without the mark", func(t *testing.T) {
		b := overdueBook(t)
		b.Pending["by evening"].ByOverdue = false
		data, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		var old deadline.Book
		if err := json.Unmarshal(data, &old); err != nil {
			t.Fatal(err)
		}
		now := t0.Add(time.Minute)
		if p := planAt(t, &old, movedLearner(now, 4600), facts(now), 0); !p.Urgent {
			t.Errorf("urgency saved without the mark dropped: %+v", p)
		}
	})
	t.Run("every raise is judged afresh, and each drop clears the booked time", func(t *testing.T) {
		b := overdueBook(t)
		now := t0
		for round := range 3 {
			now = now.Add(time.Minute)
			p := planAt(t, &b, movedLearner(now, 4600), facts(now), 0)
			if o := b.Pending["by evening"]; p.Urgent || !p.Dropped || len(o.Held) != 0 || !o.LookedAt.IsZero() {
				t.Fatalf("round %d: plan %+v, occurrence %+v, want dropped and nothing booked", round, p, o)
			}
			now = now.Add(time.Minute)
			if p := planAt(t, &b, stuckLearner(), facts(now), 0); !p.Urgent || !p.ByOverdue {
				t.Fatalf("round %d: plan %+v, want urgent again and marked", round, p)
			}
			planAt(t, &b, stuckLearner(), facts(now.Add(step)), 0)
		}
	})
	t.Run("a second movement decides on its own span", func(t *testing.T) {
		for _, c := range []struct {
			name   string
			second float64
			drops  bool
		}{{"on track", 4600, true}, {"behind", 300, false}} {
			b := overdueBook(t)
			first := t0.Add(time.Minute)
			slow := movedLearner(first, 300)
			p := planAt(t, &b, slow, facts(first), 0)
			if !p.Urgent || !p.ByOverdue || !p.LookFailed || !p.LookedAt.Equal(first) {
				t.Fatalf("%s: the first look left %+v", c.name, p)
			}
			// The same movement is not read as the second, after a restart too.
			data, err := json.Marshal(b)
			if err != nil {
				t.Fatal(err)
			}
			var kept deadline.Book
			if err := json.Unmarshal(data, &kept); err != nil {
				t.Fatal(err)
			}
			if p := planAt(t, &kept, movedLearner(first, 4600), facts(first.Add(step)), 0); !p.Urgent || !p.ByOverdue || p.LookFailed {
				t.Fatalf("%s: the first look's movement was judged again: %+v", c.name, p)
			}
			second := first.Add(time.Minute)
			p = planAt(t, &kept, movedLearner(second, c.second), facts(second), 0)
			if p.Urgent == c.drops || p.ByOverdue || p.LookFailed {
				t.Errorf("%s: the second look left %+v", c.name, p)
			}
			third := second.Add(time.Minute)
			if p := planAt(t, &kept, movedLearner(third, 4600), facts(third), 0); p.Urgent == c.drops {
				t.Errorf("%s: a third movement was judged: %+v", c.name, p)
			}
		}
	})
	t.Run("a load held below its rate is judged at what it can receive", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			spanW float64
			drops bool
		}{{"on track", 4600, true}, {"behind", 2000, false}} {
			b := overdueBook(t)
			// 9200 Wh at a capped 2000 W is 4.6 hours of the 8.
			now := t0.Add(time.Minute)
			f := facts(now)
			f.AchievableW = 2000
			l := movedLearner(now, c.spanW)
			if c.name == "behind" {
				// Half the energy expected at the cap: 1000 W, 9.2 hours.
				l.CountedExpectedWh = 4000
			}
			p := planAt(t, &b, l, f, 0)
			if p.Urgent == c.drops {
				t.Errorf("%s: %+v", c.name, p)
			}
		}
	})
	t.Run("the look allows for the minimum off time still to pass", func(t *testing.T) {
		b := overdueBook(t)
		now := t0.Add(time.Minute)
		f := facts(now)
		f.OffLeft = 6 * time.Hour
		if p := planAt(t, &b, movedLearner(now, 4600), f, 0); !p.Urgent || !p.LookFailed {
			t.Errorf("%+v, want held for the off time", p)
		}
	})
	t.Run("no look on a span that expected nothing", func(t *testing.T) {
		b := overdueBook(t)
		now := t0.Add(time.Minute)
		l := movedLearner(now, 4600)
		l.CountedExpectedWh = 0
		if p := planAt(t, &b, l, facts(now), 0); !p.Urgent || p.LookFailed || !p.ByOverdue {
			t.Errorf("%+v, want the look still open", p)
		}
	})
	// With no margin and a watt-hour to go, under a second at the rate: the
	// latest start is ahead at the decision before the deadline, and not at it.
	t.Run("boundary: the deadline", func(t *testing.T) {
		bare := cfg
		bare.Margin = 0
		for _, c := range []struct {
			name  string
			at    time.Duration
			drops bool
		}{{"a decision before", -step, true}, {"at it", 0, false}, {"a decision after", step, false}} {
			b := overdueBook(t)
			now := deadlineAt.Add(c.at)
			p := deadline.PlanDemand(bare, movedLearner(now, 4600), facts(now), deadlineAt, 1, b.Pending["by evening"].Standing(), nil).Plan
			if p.Urgent == c.drops || p.Dropped != c.drops || p.LookFailed || p.ByOverdue == c.drops {
				t.Errorf("%s: %+v, want dropped %v", c.name, p, c.drops)
			}
		}
	})
	t.Run("boundary: only a movement counted after the raise is looked at", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			at    time.Duration
			drops bool
		}{{"before the raise", -step, false}, {"at the raise", 0, false}, {"after it", step, true}} {
			b := overdueBook(t)
			p := planAt(t, &b, movedLearner(t0.Add(c.at), 4600), facts(t0.Add(time.Minute)), 0)
			if p.Urgent == c.drops || p.LookFailed {
				t.Errorf("%s: %+v", c.name, p)
			}
		}
	})
	t.Run("boundary: a movement above the expected energy counts at the expected rate", func(t *testing.T) {
		b := overdueBook(t)
		f := facts(deadlineAt.Add(-90 * time.Minute)) // 9200 Wh is two hours at 4600 W
		f.AchievableW = 9200
		if p := planAt(t, &b, movedLearner(f.Now, 9200), f, 0); !p.Urgent || !p.LookFailed {
			t.Errorf("%+v, want held", p)
		}
	})
	t.Run("boundary: a raise at the latest start the shown rate gives is not marked", func(t *testing.T) {
		shown := deadlineAt.Add(-2*time.Hour - cfg.Margin)
		for at, marked := range map[time.Duration]bool{-time.Second: true, 0: false, time.Second: false} {
			var b deadline.Book
			if p := planAt(t, &b, stuckLearner(), facts(shown.Add(at)), 0); !p.Urgent || p.ByOverdue != marked {
				t.Errorf("%v from it: %+v, want marked %v", at, p, marked)
			}
		}
	})
	t.Run("measured slow progress is not marked", func(t *testing.T) {
		var b deadline.Book
		l := deadline.Learner{Samples: []float64{4600, 4600, 4600}, InRun: true, RunFor: time.Hour, MovedWh: 300, MovedFor: time.Hour}
		if p := planAt(t, &b, l, facts(t0), 0); !p.Urgent || p.ByOverdue {
			t.Errorf("plan %+v, want urgent and not marked", p)
		}
	})
}

// REQ-LATEST-START-001.C4: nothing before the run's first reading counts, and a
// reading's age comes off the unmoved time. Readings arrive every 50 s, the
// first 60 s into the run; a 300 Wh step is expected 300 s after it. Boundary:
// exactly a step is not overdue, the next reading is.
func TestExpectedEnergyRunsFromReadingToReading(t *testing.T) {
	for name, age := range map[string]time.Duration{"received at the decision": 0, "received 30 s before it": 30 * time.Second} {
		t.Run(name, func(t *testing.T) {
			m := newMeter(3600, 0)
			// A reading taken before the run: the run's first is still only what
			// later ones are compared with.
			m.l.StepWh, m.l.HaveWh, m.l.RegAt = 300, true, t0.Add(-time.Hour)
			m.stuck = true
			var first deadline.Register
			reg := func() deadline.Register {
				return deadline.Register{Wh: 0, At: m.now.Add(-age), Fresh: true}
			}
			// Decisions every step; a reading only at 60 s and then every 50 s.
			for at := step; at <= 500*time.Second; at += step {
				m.now = m.now.Add(step)
				r := first
				if at >= time.Minute && (at-time.Minute)%(50*time.Second) == 0 {
					r = reg()
					if first.At.IsZero() {
						first = r
					}
					since := r.At.Sub(first.At)
					m.read(r)
					if slow := m.l.Effective(ccfg) < 3600; slow != (since > 300*time.Second) {
						t.Fatalf("at %v, %v after the first reading's receipt: slow %v", at, since, slow)
					}
					first.Fresh = true
					continue
				}
				if r.At.IsZero() {
					r = deadline.Register{}
				}
				m.read(r)
			}
			if !(m.l.Effective(ccfg) < 3600) {
				t.Fatalf("premise: judged slow by the end: %+v", m.l)
			}
		})
	}
}

// REQ-LATEST-START-001.C4: what the register should have shown is what was sent
// to the load, never above its expected rate: a load sent less is overdue only
// once that much more time has passed, one sent nothing never, and one sent
// more than its rate no sooner. Boundary: exactly the step is not overdue.
func TestExpectedEnergyAccruesAtWhatWasSent(t *testing.T) {
	for _, c := range []struct {
		name  string
		sentW float64
		due   time.Duration
	}{
		{"its rate", 3600, 300 * time.Second},
		{"below the command, as rounded down to a step", 3400, 300 * time.Second * 3600 / 3400},
		{"half its rate", 1800, 600 * time.Second},
		{"more than its rate", 7200, 300 * time.Second},
		{"nothing", 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMeter(3600, 0)
			m.run(5 * time.Second)
			m.toStep()
			m.toStep()
			m.stuck = true
			m.sentW, m.drawW = c.sentW, c.sentW
			for at := step; at <= 900*time.Second; at += step {
				m.tick()
				if slow := m.l.Effective(ccfg) < 3600; slow != (c.due > 0 && at > c.due) {
					t.Fatalf("%v after the movement: slow %v", at, slow)
				}
			}
		})
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a span commanded below the
// load's own rate still judges urgency but teaches no pace or sample.
func TestASpanBelowTheExpectedRateTeachesNothing(t *testing.T) {
	m := newMeter(1800, 0)
	m.sentW, m.cmdW, m.drawW = 1800, 1800, 1800
	m.run(30 * time.Minute)
	if !(m.l.CountedExpectedWh > 0) || m.l.OverExpectedWh <= 0 || m.l.MovedFor != 0 || m.l.SampleFor != 0 {
		t.Fatalf("%+v, want spans counted for urgency and none for pace or sample", m.l)
	}
	m.stop()
	if len(m.l.Samples) != 0 {
		t.Errorf("samples %v, want none", m.l.Samples)
	}
}

// REQ-LATE-DEADLINE-001.C3: after a failed first look the run's pace and
// overdue totals start again, the minimum run and the learned sample do not.
func TestRestartingTheTotalsKeepsTheSampleAndTheRun(t *testing.T) {
	m := newMeter(3000, 0)
	m.run(20 * time.Minute)
	run, sample := m.l.RunFor, m.l.SampleFor
	m.l.RestartTotals()
	if m.l.MovedFor != 0 || m.l.MovedWh != 0 || m.l.OverWh != 0 || m.l.OverExpectedWh != 0 || m.l.RunFor != run || m.l.SampleFor != sample {
		t.Fatalf("%+v", m.l)
	}
	m.stop()
	if len(m.l.Samples) != 1 || math.Abs(m.l.Samples[0]-3000)/3000 > ccfg.Tolerance {
		t.Errorf("samples %v, want one of the whole run", m.l.Samples)
	}
}

// REQ-LATEST-START-001.C4: the interval a run starts in accrues nothing, a
// reading received inside it included.
func TestNothingBeforeARunIsExpected(t *testing.T) {
	m := newMeter(3600, 0)
	m.l.LastAt = t0
	m.age = 4 * time.Second
	m.tick()
	if m.l.SpanWh != 0 || m.l.UnmovedWh != 0 {
		t.Errorf("%+v, want nothing accrued", m.l)
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a movement over a span that
// expected nothing is not counted, so no urgency is judged on it.
func TestASpanThatExpectedNothingIsNotCounted(t *testing.T) {
	m := newMeter(3600, 0)
	m.run(5 * time.Second)
	m.toStep()
	m.toStep()
	m.sentW = 0
	m.toStep() // part of this span was still sent something
	counted := m.l.CountedAt
	m.toStep()
	if !m.l.CountedAt.Equal(counted) {
		t.Errorf("counted: %+v", m.l)
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a load is held back where it
// is commanded below its expected rate and also a whole step or more below the
// most it can be commanded. Such a span still judges urgency and teaches no
// pace or sample. A command that reaches the rate, or is less than a step short
// of the most, is not held back, whatever was sent once rounded down, and only
// float error is allowed for.
func TestOnlyASpanNotHeldBackTeaches(t *testing.T) {
	for _, c := range []struct {
		name                       string
		learned, cmdW, sentW, most float64
		teaches                    bool
	}{
		{"a watt below the rate", 0, 3599, 3599, 7200, false},
		{"at the rate", 0, 3600, 3600, 7200, true},
		{"above it", 0, 3601, 3601, 7200, true},
		{"below the rate within float error", 0, 3600 * (1 - 1e-12), 3599, 7200, true},
		{"below the rate beyond float error", 0, 3600 * (1 - 2e-9), 3599, 7200, false},
		{"the rate reached, sent rounded down a step", 0, 3600, 3400, 7200, true},
		{"less than a step short of the most", 4000, 3451, 3451, 3680, true},
		{"a step short of the most", 4000, 3450, 3450, 3680, false},
		{"more than a step short of the most", 4000, 3449, 3449, 3680, false},
		{"a step short of the most within float error", 4000, 3450, 3450, 3680 * (1 - 1e-12), false},
		{"a step short of the most beyond float error", 4000, 3450, 3450, 3680 * (1 - 2e-9), true},
		{"a rate below the most, commanded the rate", 3000, 3000, 3000, 3680, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMeter(c.sentW, 0)
			if c.learned > 0 {
				m.l.Samples = []float64{c.learned, c.learned, c.learned}
			}
			m.cmdW, m.sentW, m.mostW, m.drawW = c.cmdW, c.sentW, c.most, c.sentW
			m.run(20 * time.Minute)
			if !(m.l.OverExpectedWh > 0) {
				t.Fatalf("premise: spans counted for urgency: %+v", m.l)
			}
			if teaches := m.l.MovedFor > 0 && m.l.SampleFor > 0 && m.l.RunFor > 0; teaches != c.teaches {
				t.Errorf("teaches %v, want %v: %+v", teaches, c.teaches, m.l)
			}
		})
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a load sent nothing is held
// back whatever was commanded, so a span with such time in it teaches nothing
// and still judges urgency.
func TestASpanWithNothingSentTeachesNothing(t *testing.T) {
	m := newMeter(3600, 0)
	m.run(5 * time.Second)
	m.toStep()
	m.toStep()
	moved, counted := m.l.MovedFor, m.l.CountedAt
	m.sentW = 0
	m.tick()
	m.sentW = 3600
	m.toStep()
	if m.l.MovedFor != moved || !m.l.CountedAt.After(counted) {
		t.Errorf("want the span counted for urgency and not for pace: %+v", m.l)
	}
}

// REQ-LATEST-START-001.C4: the configured tolerance is the measured draw's. A
// draw below the level accrued at by no more than it still counts; beyond it the
// span is discarded.
func TestTheDrawToleranceBoundary(t *testing.T) {
	sent, tol := 3600.0, ccfg.Tolerance
	for name, c := range map[string]struct {
		drawW   float64
		counted bool
	}{
		"just inside": {sent*(1-tol) + 1, true},
		"at it":       {sent * (1 - tol), true},
		"just beyond": {sent*(1-tol) - 1, false},
	} {
		m := newMeter(3600, 0)
		m.drawW = c.drawW
		m.run(20 * time.Minute)
		if counted := !m.l.CountedAt.IsZero(); counted != c.counted {
			t.Errorf("%s: counted %v, want %v: %+v", name, counted, c.counted, m.l)
		}
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: decisions no further apart
// than the bound keep the run, further apart end it; a second decision at the
// same instant counts nothing, a low draw included.
func TestTheDecisionGapBoundary(t *testing.T) {
	for gap, kept := range map[time.Duration]bool{2*step - time.Second: true, 2 * step: true, 2*step + time.Second: false} {
		m := newMeter(3600, 0)
		m.run(time.Minute)
		m.now = m.now.Add(gap)
		m.read(deadline.Register{})
		if got := m.l.SpanFor > 0; got != kept {
			t.Errorf("decisions %v apart: run kept %v, want %v", gap, got, kept)
		}
	}
	m := newMeter(3600, 0)
	m.run(time.Minute)
	m.drawW = 0.5
	m.read(deadline.Register{})
	if m.l.Discarded {
		t.Errorf("a decision at the same instant discarded the span: %+v", m.l)
	}
}

// REQ-LATEST-START-001.C4: a reading received at the very end of an interval
// takes nothing of it into the next span, one received inside it does.
func TestAReadingsReceiptSplitsTheSpan(t *testing.T) {
	for age, spoiled := range map[time.Duration]bool{0: false, time.Second: true} {
		m := newMeter(3600, 0)
		m.run(5 * time.Second)
		m.toStep()
		m.drawW = 1000 // the interval of the next movement's decision is spoiled
		m.wh += 300
		m.age = age
		m.tick()
		if m.l.Discarded != spoiled {
			t.Errorf("received %v before the decision: next span discarded %v, want %v", age, m.l.Discarded, spoiled)
		}
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: the step is the largest
// increase seen, so a smaller one does not lower it.
func TestTheStepIsTheLargestIncrease(t *testing.T) {
	for _, c := range []struct{ next, want float64 }{{200, 300}, {300, 300}, {400, 400}} {
		l := deadline.Learner{InRun: true, RunRead: true, HaveWh: true, StepWh: 300, LastAt: t0, RegAt: t0}
		l.Observe(ccfg, t0.Add(step), deadline.Register{Wh: c.next, At: t0.Add(step), Fresh: true, MaxAge: time.Minute},
			3600, deadline.Sent{W: 3600, CmdW: 3600, MostW: 7200, StepW: 230}, true, true, 2*step)
		if l.StepWh != c.want {
			t.Errorf("after an increase of %v the step is %v, want %v", c.next, l.StepWh, c.want)
		}
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a run's pace slows the load,
// and its sample is saved, from the configured minimum run on.
func TestTheMinimumRunBoundary(t *testing.T) {
	for short, counts := range map[time.Duration]bool{step: false, 0: true, -step: true} {
		l := deadline.Learner{InRun: true, RunFor: ccfg.MinRun - short, MovedWh: 100, MovedFor: time.Hour,
			SampleWh: 100, SampleFor: time.Hour, LastAt: t0}
		if slow := l.Effective(ccfg) < 3600; slow != counts {
			t.Errorf("%v short of the minimum: paced %v, want %v", short, slow, counts)
		}
		l.Observe(ccfg, t0.Add(step), deadline.Register{}, 0, deadline.Sent{}, true, false, 2*step)
		if saved := len(l.Samples) == 1; saved != counts {
			t.Errorf("%v short of the minimum: saved %v, want %v", short, saved, counts)
		}
	}
}

// floatBound is w less the float error allowed, worked out at run time.
func floatBound(w float64) float64 {
	e := 1e-9
	return w * (1 - e)
}

// REQ-LATEST-START-001.C4: a reading taken before the run, seen again during
// it, is not the run's first: the next newly received one is, so nothing before
// that one counts.
func TestAReadingSeenAgainIsNotTheRunsFirst(t *testing.T) {
	m := newMeter(3600, 0)
	m.l.StepWh, m.l.HaveWh, m.l.RegAt = 1, true, t0
	for range 8 {
		m.now = m.now.Add(step)
		m.read(deadline.Register{Wh: 0, At: t0, Fresh: true})
	}
	m.now = m.now.Add(step)
	m.read(deadline.Register{Wh: 0, At: m.now, Fresh: true})
	if m.l.UnmovedWh != 0 {
		t.Errorf("%+v, want no evidence from the run's first reading", m.l)
	}
}

// REQ-LATEST-START-001.C2, .C4: a pace measured below the rate an overdue
// register allows is the one predicted at, and one above it is not.
func TestTheSlowerOfThePaceAndTheOverdueRateStands(t *testing.T) {
	for pace, want := range map[float64]float64{2000: 2000, 3500: 3600 * 600.0 / 900} {
		l := deadline.Learner{InRun: true, RunFor: time.Hour, MovedWh: pace, MovedFor: time.Hour,
			StepWh: 300, OverWh: 300, OverExpectedWh: 300, UnmovedWh: 600}
		if got := l.Effective(ccfg); math.Abs(got-want) > 1e-6 {
			t.Errorf("pace %v: rate %v, want %v", pace, got, want)
		}
	}
}

// restarted is the learner as it comes back from the state file.
func restarted(t *testing.T, l deadline.Learner) deadline.Learner {
	t.Helper()
	data, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	var kept deadline.Learner
	if err := json.Unmarshal(data, &kept); err != nil {
		t.Fatal(err)
	}
	return kept
}

// offer is one stretch of a run: the command, sent as it is, what the load then
// draws and what it delivers.
func (m *meter) offer(cmdW, drawW, trueW float64, d time.Duration) {
	m.cmdW, m.sentW, m.drawW, m.trueW = cmdW, cmdW, drawW, trueW
	m.run(d)
}

// taught is the learner after its configured number of runs at the most offer,
// the load delivering share of it.
func taught(t *testing.T, mostW, stepW, share float64) (*meter, float64) {
	t.Helper()
	m := newMeter(0, 0)
	m.mostW, m.stepW = mostW, stepW
	for range ccfg.Runs {
		m.offer(mostW, max(share, 0.95)*mostW, share*mostW, 30*time.Minute)
		m.stop()
	}
	r, learned := m.l.Rate(ccfg)
	if !learned {
		t.Fatalf("premise: the full runs taught a rate: %v", m.l.Samples)
	}
	return m, r
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a load that draws a little
// less than a smaller offer leaves the learned rate unlowered over many runs,
// each commanded the lowest whole step that still reaches it, with a restart
// between runs.
func TestRunsAtTheLowestStepReachingTheRateNeverLowerIt(t *testing.T) {
	for _, c := range []struct {
		name                string
		mostW, stepW, share float64
	}{
		{"16 A in half amps, drawing 95%", 3680, 115, 0.95},
		{"32 A in amps, drawing 95%", 7360, 230, 0.95},
		{"16 A in amps, drawing 92%", 3680, 230, 0.92},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, full := taught(t, c.mostW, c.stepW, c.share)
			rate := full
			for i := range 60 {
				cmd := math.Ceil(rate/c.stepW) * c.stepW
				if cmd+c.stepW > c.mostW {
					t.Fatalf("premise: %v W is a smaller offer than %v W", cmd, c.mostW)
				}
				m.l = restarted(t, m.l)
				m.offer(cmd, c.share*cmd, c.share*cmd, 30*time.Minute)
				m.stop()
				if rate, _ = m.l.Rate(ccfg); rate < full {
					t.Fatalf("after %d runs the rate fell from %v W to %v W", i+1, full, rate)
				}
			}
		})
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: the same slower draw lowers
// the learned rate and the run's pace where the command is less than a step
// short of the most. Boundary: a command exactly a step short is a smaller
// offer. A restart at every decision changes neither.
func TestOnlyARunUnderTheMostOfferTeachesSlower(t *testing.T) {
	for name, c := range map[string]struct {
		cmdW   float64
		lowers bool
	}{
		"the most":                      {3680, true},
		"a watt less than a step short": {3451, true},
		"exactly a step short":          {3450, false},
		"a watt more than a step short": {3449, false},
	} {
		t.Run(name, func(t *testing.T) {
			m, full := taught(t, 3680, 230, 0.8)
			m.cmdW, m.sentW, m.drawW, m.trueW = c.cmdW, c.cmdW, c.cmdW, 2700
			for range 360 {
				m.tick()
				m.l = restarted(t, m.l)
			}
			if slow := m.l.Effective(ccfg) < full; slow != c.lowers {
				t.Errorf("pace slows %v, want %v: %v of %v W", slow, c.lowers, m.l.Effective(ccfg), full)
			}
			m.stop()
			if r, _ := m.l.Rate(ccfg); (r < full) != c.lowers {
				t.Errorf("rate %v W after %v W, want lowered %v", r, full, c.lowers)
			}
		})
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a smaller offer that
// measures faster raises the learned rate, and a run is not lowered by its
// smaller offer where part of it was offered the most.
func TestASmallerOfferMayOnlyRaise(t *testing.T) {
	t.Run("faster", func(t *testing.T) {
		m, full := taught(t, 7360, 230, 0.4)
		for range ccfg.Runs {
			m.offer(3450, 3450, 3450, 30*time.Minute)
			m.stop()
		}
		if r, _ := m.l.Rate(ccfg); math.Abs(r-3450)/3450 > ccfg.Tolerance || r <= full {
			t.Errorf("rate %v W, want raised from %v W to 3450 W", r, full)
		}
	})
	t.Run("part of the run slower under a smaller offer", func(t *testing.T) {
		m, _ := taught(t, 3680, 230, 0.8)
		m.offer(3680, 3680, 3000, 20*time.Minute)
		m.offer(3220, 3220, 2000, time.Hour)
		m.stop()
		if s := m.l.Samples[len(m.l.Samples)-1]; math.Abs(s-3000)/3000 > ccfg.Tolerance/2 {
			t.Errorf("sample %v W, want the most offer's 3000 W", s)
		}
	})
	t.Run("the pace is the most offer's, not slowed by the smaller offer's", func(t *testing.T) {
		l := deadline.Learner{InRun: true, RunFor: time.Hour, MovedWh: 5000, MovedFor: 2 * time.Hour, ShortWh: 2000, ShortFor: time.Hour}
		if got := l.Effective(ccfg); got != 3000 {
			t.Errorf("pace gives %v W, want the most offer's 3000 W", got)
		}
		l.ShortWh, l.ShortFor = 5000, 2*time.Hour
		if got := l.Effective(ccfg); got != 3600 {
			t.Errorf("a run all under a smaller offer paces %v W, want the rate", got)
		}
	})
	t.Run("slower counts as no run", func(t *testing.T) {
		m := newMeter(0, 0)
		m.mostW = 7360
		m.offer(3680, 3680, 2300, 30*time.Minute)
		m.stop()
		if len(m.l.Samples) != 0 {
			t.Errorf("samples %v, want none", m.l.Samples)
		}
	})
	t.Run("faster than the rate but slower than the run it pushes out", func(t *testing.T) {
		l := deadline.Learner{Samples: []float64{4000, 3000, 3000}, InRun: true, RunFor: time.Hour,
			SampleWh: 3400, SampleFor: time.Hour, SampleShortWh: 3400, SampleShortFor: time.Hour, OfferW: 3680}
		before, _ := l.Rate(ccfg)
		l.Observe(ccfg, t0, deadline.Register{}, 0, deadline.Sent{}, true, false, 2*step)
		if after, _ := l.Rate(ccfg); after < before {
			t.Errorf("rate fell from %v W to %v W: %v", before, after, l.Samples)
		}
	})
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: what a run holds of its
// smaller offer is kept apart from the rest and survives a restart; a smaller
// offer measuring faster raises a run also offered the most; the pace's part
// starts again after a failed first look, and all of it ends with the run.
func TestWhatARunHoldsOfASmallerOffer(t *testing.T) {
	m, _ := taught(t, 7360, 230, 0.4)
	m.offer(7360, 7360, 3000, 30*time.Minute)
	m.offer(3450, 3450, 3450, 30*time.Minute)
	if got := m.l.ShortWh / m.l.ShortFor.Hours(); math.Abs(got-3450)/3450 > ccfg.Tolerance/2 || m.l.SampleShortWh != m.l.ShortWh || m.l.OfferW != 7360 {
		t.Errorf("the smaller offer's part is at %v W: %+v", got, m.l)
	}
	was, errWas := json.Marshal(m.l)
	kept, errKept := json.Marshal(restarted(t, m.l))
	if errWas != nil || errKept != nil || string(kept) != string(was) || !bytes.Contains(was, []byte(`"offer_w"`)) {
		t.Errorf("a restart changed %s to %s", was, kept)
	}
	sample := m.l.SampleShortFor
	m.l.RestartTotals()
	if m.l.ShortWh != 0 || m.l.ShortFor != 0 || m.l.SampleShortFor != sample {
		t.Errorf("after the totals started again: %+v", m.l)
	}
	m.stop()
	if m.l.SampleShortWh != 0 || m.l.SampleShortFor != 0 || m.l.OfferW != 0 || m.l.Short {
		t.Errorf("the run ended holding %+v", m.l)
	}
	// Half at the most and 3000 W, half under a smaller offer at 3450 W.
	if s := m.l.Samples[len(m.l.Samples)-1]; math.Abs(s-3225)/3225 > ccfg.Tolerance/4 {
		t.Errorf("sample %v W, want the whole run's 3225 W", s)
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a coarsely stepped register
// with a steady true rate under a smaller offer does not walk the learned rate
// above the offer, or above the true rate by more than the configured tolerance,
// over many runs of differing length and start within a step.
func TestACoarseRegisterDoesNotWalkTheRateUp(t *testing.T) {
	const cmdW = 3680.0
	for _, trueW := range []float64{3601, 3650, 3680} {
		m := newMeter(0, 0)
		m.mostW = 7360
		for i := range 200 {
			m.phaseWh = float64(i*37%300) - math.Mod(m.wh, 300)
			m.offer(cmdW, cmdW, trueW, ccfg.MinRun+time.Duration(i%7+1)*time.Minute)
			m.stop()
			if r, _ := m.l.Rate(ccfg); r > cmdW || r > trueW*(1+ccfg.Tolerance) {
				t.Fatalf("run %d: rate %v W of a true %v W offered %v W", i, r, trueW, cmdW)
			}
		}
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a smaller offer in the part
// of an interval after a reading's receipt is in the span that follows it.
func TestASmallerOfferSplitByAReadingIsCarried(t *testing.T) {
	for age, short := range map[time.Duration]bool{0: false, time.Second: true} {
		m := newMeter(3600, 0)
		m.mostW = 7200
		m.cmdW = 7200
		m.run(5 * time.Second)
		m.toStep()
		m.cmdW = 3600
		m.wh += 300
		m.age = age
		m.tick()
		m.cmdW = 7200
		m.tick()
		m.l = restarted(t, m.l)
		if m.l.Short != short {
			t.Errorf("received %v before the decision: next span short %v, want %v", age, m.l.Short, short)
		}
	}
}

// A smaller offer's sample that would complete the window never brings the
// rate in force under what it was, from samples kept across a restart too
// (REQ-TIME-TO-TARGET-001.C1).
func TestASmallerOfferCannotLowerTheRateByFillingTheWindow(t *testing.T) {
	// The cautious rate is 3600 W over 3 runs: beside two of 3500 W, a third
	// of 3800 W brings the mean exactly to it.
	for _, c := range []struct {
		name  string
		saved []float64
		w     float64
		saves bool
	}{
		{"just under", []float64{3500, 3500}, 3799, false},
		{"exactly", []float64{3500, 3500}, 3800, true},
		{"over", []float64{3500, 3500}, 3900, true},
		{"far slower saved", []float64{1000, 1000}, 3700, false},
		{"not yet filling", []float64{1000}, 3700, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			kept, err := json.Marshal(deadline.Learner{Samples: c.saved, InRun: true, RunFor: time.Hour,
				SampleWh: c.w, SampleFor: time.Hour, SampleShortWh: c.w, SampleShortFor: time.Hour, OfferW: 4000})
			if err != nil {
				t.Fatal(err)
			}
			var l deadline.Learner
			if err := json.Unmarshal(kept, &l); err != nil {
				t.Fatal(err)
			}
			before, _ := l.Rate(ccfg)
			l.Observe(ccfg, t0, deadline.Register{}, 0, deadline.Sent{}, true, false, 2*step)
			if saved := len(l.Samples) == len(c.saved)+1; saved != c.saves {
				t.Errorf("samples %v, want saved = %v", l.Samples, c.saves)
			}
			if after, _ := l.Rate(ccfg); after < before {
				t.Errorf("rate fell from %v W to %v W: %v", before, after, l.Samples)
			}
		})
	}
}
