package deadline_test

import (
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
	stuck        bool
	shown        float64
}

func newMeter(trueW, phaseWh float64) *meter {
	return &meter{now: t0, drawW: 3600, trueW: trueW, phaseWh: phaseWh}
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
	m.l.Observe(ccfg, m.now, deadline.Register{Wh: m.value(), At: m.now, Fresh: true}, m.drawW, true, true, 2*step)
}

func (m *meter) run(d time.Duration) {
	for range int(d / step) {
		m.tick()
	}
}

// stop ends the run.
func (m *meter) stop() {
	m.now = m.now.Add(step)
	m.l.Observe(ccfg, m.now, deadline.Register{Wh: m.value(), At: m.now, Fresh: true}, 0, true, false, 2*step)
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
	movedWh, movedFor := m.l.MovedWh, m.l.MovedFor
	if m.l.StepWh != 300 || movedFor <= 0 {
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
		l.Observe(ccfg, m.now.Add(step), c.reg, 3600, true, true, 2*step)
		if got := l.Effective(ccfg); got != 3600 {
			t.Errorf("%s: the rate is %v, want the expected 3600 W", c.name, got)
		}
	}
	m.tick()
	want := (movedWh + 300) / (movedFor + 305*time.Second).Hours()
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
		l := deadline.Learner{InRun: true, RunFor: time.Minute, StepWh: 300, MovedWh: 100, MovedFor: 200 * time.Second, UnmovedFor: unmoved}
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
	enough.drawW = 36000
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
			if m.l.CountedAt.Equal(counted) || math.Abs(m.l.CountedWh/m.l.CountedFor.Hours()-3600) > 100 {
				t.Errorf("the next whole span was not counted at the true rate: %+v", m.l)
			}
		})
	}
}

// stuckLearner is a load running at a known 4600 W whose register is an hour
// past its step.
func stuckLearner() deadline.Learner {
	return deadline.Learner{Samples: []float64{4600, 4600, 4600}, InRun: true, StepWh: 300, UnmovedFor: time.Hour}
}

// movedLearner is stuckLearner after a movement at the given time, its span at
// spanW.
func movedLearner(at time.Time, spanW float64) deadline.Learner {
	l := stuckLearner()
	l.UnmovedFor, l.CountedAt, l.CountedFor, l.CountedWh = 0, at, time.Hour, spanW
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
// judged once on a measured movement: it drops, clearing the urgent time, the
// held latest start and the time booked to miss causes, when the latest start
// is then still ahead, and a preview from the same standing says the same.
// Boundary: a latest start at that very instant holds it, one second ahead
// drops it. Near-miss: a slow movement, a movement after the deadline, and
// urgency saved without the mark are held.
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
			// Judged once: a later movement on track changes nothing held.
			if !c.drops && c.now.Before(latest) {
				again := c.now.Add(time.Minute)
				if p := planAt(t, &b, movedLearner(again, 4600), facts(again), 0); !p.Urgent {
					t.Errorf("urgency judged held dropped at a later movement: %+v", p)
				}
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
	t.Run("raised again after a drop is held", func(t *testing.T) {
		b := overdueBook(t)
		now := t0.Add(time.Minute)
		if p := planAt(t, &b, movedLearner(now, 4600), facts(now), 0); p.Urgent {
			t.Fatalf("premise: dropped: %+v", p)
		}
		now = now.Add(time.Minute)
		if p := planAt(t, &b, stuckLearner(), facts(now), 0); !p.Urgent || p.ByOverdue {
			t.Fatalf("plan %+v, want urgent again and not marked", p)
		}
		now = now.Add(time.Minute)
		if p := planAt(t, &b, movedLearner(now, 4600), facts(now), 0); !p.Urgent {
			t.Errorf("urgency raised a second time dropped: %+v", p)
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
