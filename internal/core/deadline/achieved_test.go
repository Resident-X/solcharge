package deadline

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

const gap = 5 * time.Second

// REQ-HA-LOAD-PROGRESS-001.C2: the achieved rate is the energy delivered over
// the time spent drawing, and exists only once delivered energy has risen
// since drawing began.
func TestStretchRateNeedsDrawingAndProgress(t *testing.T) {
	var s Stretch
	s.Observe("d", t0, t0, 0, true, gap)
	s.Observe("d", t0, t0.Add(time.Second), 0, true, gap)
	if _, ok := s.RateW(); ok {
		t.Error("a load drawing with no progress has a rate")
	}
	s.Observe("d", t0, t0.Add(2*time.Second), 1, true, gap)
	if r, ok := s.RateW(); !ok || r != 1800 { // 1 Wh over 2 s
		t.Errorf("rate %v %v, want 1800 W", r, ok)
	}
}

// REQ-HA-LOAD-PROGRESS-001.C2: no draw, a gap past the bound, a changed demand
// or occurrence and a register that went down each restart the stretch, so
// the rate returns only once progress is seen again.
func TestStretchRestarts(t *testing.T) {
	for _, c := range []struct {
		name string
		obs  func(s *Stretch, at time.Time)
	}{
		{"no draw", func(s *Stretch, at time.Time) { s.Observe("d", t0, at, 2, false, gap) }},
		{"a gap past the bound", func(s *Stretch, at time.Time) { s.Observe("d", t0, at.Add(gap), 2, true, gap) }},
		{"another demand", func(s *Stretch, at time.Time) { s.Observe("e", t0, at, 2, true, gap) }},
		{"another occurrence", func(s *Stretch, at time.Time) { s.Observe("d", t0.Add(time.Hour), at, 2, true, gap) }},
		{"a lower register", func(s *Stretch, at time.Time) { s.Observe("d", t0, at, 0.5, true, gap) }},
	} {
		var s Stretch
		s.Observe("d", t0, t0, 0, true, gap)
		s.Observe("d", t0, t0.Add(time.Second), 1, true, gap)
		if _, ok := s.RateW(); !ok {
			t.Fatalf("%s: no rate before the restart", c.name)
		}
		c.obs(&s, t0.Add(2*time.Second))
		if _, ok := s.RateW(); ok {
			t.Errorf("%s: the rate survived", c.name)
		}
	}
	// Near-miss and boundary: the same demand, a gap exactly at the bound.
	var s Stretch
	s.Observe("d", t0, t0, 0, true, gap)
	s.Observe("d", t0, t0.Add(gap), 1, true, gap)
	if _, ok := s.RateW(); !ok {
		t.Error("a gap exactly at the bound restarted the stretch")
	}
}

// REQ-HA-LOAD-PROGRESS-001.C2: the time at a rate is never taken above the
// draw the load can achieve now; with nothing achievable the learned time stands.
func TestTimeAtRateIsCappedByWhatTheLoadCanDraw(t *testing.T) {
	const learned = 90 * time.Minute
	if got := TimeAtRate(1000, 2000, 4000, learned); got != 30*time.Minute {
		t.Errorf("uncapped %v, want 30m", got)
	}
	if got := TimeAtRate(1000, 8000, 2000, learned); got != 30*time.Minute {
		t.Errorf("capped %v, want 30m at the achievable 2000 W", got)
	}
	if got := TimeAtRate(1000, 2000, 0, learned); got != learned {
		t.Errorf("nothing achievable %v, want the learned %v", got, learned)
	}
	if got := TimeAtRate(1000, 2000, 0, Forever); got != Forever {
		t.Errorf("nothing achievable and no learned time %v, want Forever", got)
	}
	if got := TimeAtRate(0, 2000, 0, learned); got != 0 {
		t.Errorf("nothing remaining %v, want 0", got)
	}
}

// REQ-HA-LOAD-PROGRESS-001.C2: a decision that does not observe the stretch
// ends it, so progress is not credited across it; one that does keeps it.
func TestStretchBeginEndsAStretchTheLastDecisionDidNotObserve(t *testing.T) {
	for _, observed := range []bool{true, false} {
		var s Stretch
		s.Begin()
		s.Observe("d", t0, t0, 0, true, gap)
		s.Begin()
		s.Observe("d", t0, t0.Add(time.Second), 1, true, gap)
		s.Begin()
		if observed {
			s.Observe("d", t0, t0.Add(2*time.Second), 2, true, gap)
		}
		s.Begin() // the decision after the one that did or did not observe
		s.Observe("d", t0, t0.Add(3*time.Second), 3, true, gap)
		_, ok := s.RateW()
		if observed && !ok {
			t.Error("a stretch observed at every decision restarted")
		}
		if !observed {
			if r, ok := s.RateW(); ok {
				t.Errorf("progress credited across an unobserved decision: %v W", r)
			}
		}
	}
}
