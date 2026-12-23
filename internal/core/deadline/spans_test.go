package deadline_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/deadline"
)

// offeredMost is a meter whose load is offered its most, 3600 W, at the
// expected rate, with 300 W counting as not drawing.
func offeredMost(trueW float64) *meter {
	m := newMeter(trueW, 0)
	m.mostW, m.idleW = 3600, 300
	return m
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a load offered its most and
// drawing below what was sent beyond the tolerance gives pace and a Low sample,
// and accrues nothing to the overdue totals. Boundary: drawing exactly the
// tolerance below it is Full, a hair more is Low. Near-miss: at the draw that
// counts as none it gives neither, a hair above it is Low. A smaller offer
// drawn below gives neither.
func TestADrawBelowWhatWasSentAtTheMostIsLow(t *testing.T) {
	edge := 3600 * (1 - ccfg.Tolerance)
	for _, c := range []struct {
		name             string
		drawW, cmdW      float64
		headroom         bool
		full, low, taken bool
	}{
		{"at the tolerance", edge, 3600, false, true, false, true},
		{"a hair beyond it", edge - 0.001, 3600, false, false, true, true},
		{"just above the draw that counts as none", 300.001, 3600, false, false, true, true},
		{"at the draw that counts as none", 300, 3600, false, false, false, false},
		{"at a smaller offer", 2000, 3600, false, false, false, false},
		{"at an offer brought down by the headroom alone", 2000, 2400, true, false, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := offeredMost(2400)
			m.drawW, m.cmdW, m.sentW, m.headroom = c.drawW, c.cmdW, c.cmdW, c.headroom
			if c.name == "at a smaller offer" {
				m.mostW = 7200
			}
			m.run(30 * time.Minute)
			if full := m.l.FullFor > 0; full != c.full {
				t.Errorf("full %v, want %v: %+v", full, c.full, m.l)
			}
			if low := m.l.Low.For > 0; low != c.low {
				t.Errorf("low %v, want %v: %+v", low, c.low, m.l)
			}
			if taken := m.l.MovedFor > 0 && m.l.SampleFor > 0 && m.l.RunFor > 0; taken != c.taken {
				t.Errorf("pace and sample %v, want %v: %+v", taken, c.taken, m.l)
			}
			if c.low && (m.l.OverExpectedWh != 0 || m.l.OverWh != 0 || !m.l.CountedAt.IsZero()) {
				t.Errorf("a Low span reached the overdue totals: %+v", m.l)
			}
		})
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a span mixing kinds takes
// the one that can do least harm. A headroom that brings the offer down partway
// through a step leaves Low and Full time in it, which is Low; an offer brought
// down by surplus partway makes it Smaller, with or without Low time.
func TestASpanOfMixedKindsTakesTheSaferOne(t *testing.T) {
	for _, c := range []struct {
		name          string
		first, second func(*meter)
		low, smaller  bool
	}{
		{"low then headroom", func(m *meter) { m.drawW = 2400 }, func(m *meter) { m.drawW, m.cmdW, m.sentW, m.headroom = 2400, 2600, 2600, true }, true, false},
		{"full then surplus", func(*meter) {}, func(m *meter) { m.mostW = 7200 }, false, true},
		{"low then surplus", func(m *meter) { m.drawW = 2400 }, func(m *meter) { m.mostW, m.drawW = 7200, 3600 }, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := offeredMost(3600)
			m.run(5 * time.Second)
			m.toStep()
			m.toStep()
			c.first(m)
			m.run(100 * time.Second)
			c.second(m)
			before, low, smaller := m.l.SampleFor, m.l.Low.For, m.l.Smaller.For
			m.toStep()
			if m.l.SampleFor <= before || m.l.Low.For > low != c.low || m.l.Smaller.For > smaller != c.smaller {
				t.Errorf("after the mixed span: %+v", m.l)
			}
		})
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: each unbroken stretch of a
// kind adds the reading delay before it: the gap between register readings,
// which for Full and Low is at most a quarter of the 300 s a step takes, and
// for Smaller is whole. Boundary: at the quarter it is the gap, one decision
// more still the quarter. A span not measured breaks the stretch.
func TestEachStretchAddsTheReadingDelayBeforeIt(t *testing.T) {
	for _, c := range []struct {
		name  string
		every time.Duration
		kind  string
		want  time.Duration
	}{
		{"full, under the quarter", 70 * time.Second, "full", 70 * time.Second},
		{"full, at the quarter", 75 * time.Second, "full", 75 * time.Second},
		{"full, over the quarter", 100 * time.Second, "full", 75 * time.Second},
		{"low, over the quarter", 100 * time.Second, "low", 75 * time.Second},
		{"smaller, over the quarter", 100 * time.Second, "smaller", 100 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := offeredMost(3600)
			m.every = c.every
			switch c.kind {
			case "low":
				m.drawW = 2400
			case "smaller":
				m.mostW = 7200
			}
			unsure := func() time.Duration {
				return map[string]time.Duration{"full": m.l.FullUnsure, "low": m.l.Low.Unsure, "smaller": m.l.Smaller.Unsure}[c.kind]
			}
			m.run(30 * time.Minute)
			if got := unsure(); got != c.want {
				t.Errorf("one stretch adds %v, want %v: %+v", got, c.want, m.l)
			}
			// A span discarded for drawing below a smaller offer breaks it.
			draw, most := m.drawW, m.mostW
			m.drawW, m.mostW = 100, 7200
			m.tick()
			m.drawW, m.mostW = draw, most
			m.run(30 * time.Minute)
			if got := unsure(); got != 2*c.want {
				t.Errorf("two stretches add %v, want %v: %+v", got, 2*c.want, m.l)
			}
		})
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a run teaches from the first
// of its Full, Smaller and Low spans that lasted the minimum and whose timing
// uncertainty is at most the tolerance of the time measured. Smaller may only
// raise the rate, and where it is the first and slower nothing is taught.
func TestWhichSpansARunTeachesFrom(t *testing.T) {
	const hour = time.Hour
	short, within := ccfg.MinRun-step, time.Duration(float64(hour)*ccfg.Tolerance)
	// full, smaller and low are one hour's measurement at the rate given.
	full := func(w float64, run, unsure time.Duration) deadline.Learner {
		return deadline.Learner{InRun: true, FullFor: run, SampleWh: w, SampleFor: hour, FullUnsure: unsure}
	}
	other := func(w float64, run, unsure time.Duration, low bool) deadline.Learner {
		tally := deadline.Tally{RunFor: run, Wh: w, For: hour, Unsure: unsure}
		l := deadline.Learner{InRun: true, SampleWh: w, SampleFor: hour, Smaller: tally}
		if low {
			l.Smaller, l.Low = deadline.Tally{}, tally
		}
		return l
	}
	mixed := func(smallerW float64) deadline.Learner {
		return deadline.Learner{InRun: true, SampleWh: smallerW + 1800, SampleFor: 2 * hour,
			Smaller: deadline.Tally{RunFor: hour, Wh: smallerW, For: hour},
			Low:     deadline.Tally{RunFor: hour, Wh: 1800, For: hour}}
	}
	all := deadline.Learner{InRun: true, FullFor: hour, SampleWh: 3000 + 4000 + 1800, SampleFor: 3 * hour,
		Smaller: deadline.Tally{RunFor: hour, Wh: 4000, For: hour},
		Low:     deadline.Tally{RunFor: hour, Wh: 1800, For: hour}}
	for _, c := range []struct {
		name string
		l    deadline.Learner
		want float64
	}{
		{"full at the minimum", full(3000, ccfg.MinRun, 0), 3000},
		{"full a step short", full(3000, short, 0), 0},
		{"full, uncertainty at the tolerance", full(3000, hour, within), 3000},
		{"full, uncertainty over it", full(3000, hour, within+time.Millisecond), 0},
		{"smaller at the expected rate", other(3600, ccfg.MinRun, 0, false), 3600},
		{"smaller above it", other(4000, hour, within, false), 4000},
		{"smaller below it", other(3599, hour, 0, false), 0},
		{"smaller a step short", other(4000, short, 0, false), 0},
		{"smaller, uncertainty over", other(4000, hour, within+time.Millisecond, false), 0},
		{"low lowers", other(1800, ccfg.MinRun, within, true), 1800},
		{"low a step short", other(1800, short, 0, true), 0},
		{"low, uncertainty over", other(1800, hour, within+time.Millisecond, true), 0},
		{"full before smaller and low", all, 3000},
		{"smaller before low", mixed(4000), 4000},
		{"smaller slower stops there", mixed(3000), 0},
	} {
		l := c.l
		l.LastAt = t0
		l.Observe(ccfg, t0.Add(step), deadline.Register{}, 0, deadline.Sent{}, true, false, 2*step)
		var got float64
		if len(l.Samples) == 1 {
			got = l.Samples[0]
		}
		if got != c.want {
			t.Errorf("%s: taught %v, want %v", c.name, got, c.want)
		}
		if l.FullFor != 0 || l.FullUnsure != 0 || l.Smaller != (deadline.Tally{}) || l.Low != (deadline.Tally{}) || l.LastKind != "" {
			t.Errorf("%s: the run's end left %+v", c.name, l)
		}
	}
}
