package deadline_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/deadline"
)

// REQ-HA-LOAD-PROGRESS-001.C2, JRN-UNATTENDED-DAY-001.C3: a deadline is judged
// met, missed or not yet known, and missed only on a known prediction past the
// deadline or a target out of reach at full draw.
func TestDetermineJudgesMetMissedOrNotYetKnown(t *testing.T) {
	by := t0.Add(10 * time.Hour)
	slow := deadline.Learner{Samples: []float64{500, 500, 500}}    // known: 20 kWh takes 40 h
	fewer := deadline.Learner{Samples: []float64{500, 500}}        // one run short of the count: cautious 2000 W
	fast := deadline.Learner{Samples: []float64{4000, 4000, 4000}} // known and quick
	const remaining, full = 20000.0, 4000.0                        // full draw: 5 h; cautious 2000 W: 10 h + 1 s is late
	for _, c := range []struct {
		name     string
		l        deadline.Learner
		now      time.Time
		remain   float64
		achieved float64
		measured bool
		declared bool
		want     deadline.Answer
		shown    bool
	}{
		{"a known rate past the deadline is missed", slow, t0, remaining, 0, false, false, deadline.AnswerMissed, true},
		{"a measured rate past the deadline is missed", deadline.Learner{}, t0, remaining, 1000, true, false, deadline.AnswerMissed, true},
		{"a known rate that meets it is met", fast, t0, remaining, 0, false, false, deadline.AnswerMet, true},
		{"a measured rate that meets it is met", deadline.Learner{}, t0, remaining, 4000, true, false, deadline.AnswerMet, true},
		{"the cautious default late but full draw reaching it is not yet known", fewer, t0, 20001, 0, false, false, deadline.AnswerNotYetKnown, false},
		{"the cautious default meeting it is met", deadline.Learner{}, t0, 19999, 0, false, false, deadline.AnswerMet, true},
		{"the cautious default exactly at the deadline is met", deadline.Learner{}, t0, 20000, 0, false, false, deadline.AnswerMet, true},
		// The run count: the configured three make the load known, two do not.
		{"the configured count of slow runs is missed", slow, t0, remaining, 0, false, false, deadline.AnswerMissed, true},
		{"one run fewer is only a guess", fewer, t0, 30000, 0, false, false, deadline.AnswerNotYetKnown, false},
		// Full draw: completing exactly at the deadline is not missed, a second past it is.
		{"full draw completing at the deadline is not missed", deadline.Learner{}, t0.Add(5 * time.Hour), 20000, 0, false, false, deadline.AnswerNotYetKnown, false},
		{"full draw completing a second past it is missed", deadline.Learner{}, t0.Add(5*time.Hour + time.Second), 20000, 0, false, false, deadline.AnswerMissed, false},
		// A declared miss stands on a guess and clears on a known prediction that meets the deadline.
		{"a declared miss stands while only the default is in force", fewer, t0, 10000, 0, false, true, deadline.AnswerMissed, false},
		{"a declared miss clears on a known prediction that meets it", fast, t0, remaining, 0, false, true, deadline.AnswerMet, true},
		{"a declared miss clears on a measured rate that meets it", deadline.Learner{}, t0, remaining, 4000, true, true, deadline.AnswerMet, true},
		{"a declared miss stands on a measured rate that does not", deadline.Learner{}, t0, remaining, 1000, true, true, deadline.AnswerMissed, true},
	} {
		d := deadline.Determine(cfg, c.l, c.now, by, c.remain, full, c.achieved, c.measured, c.declared)
		if d.Answer != c.want {
			t.Errorf("%s: answer %v, want %v", c.name, d.Answer, c.want)
		}
		if c.want == deadline.AnswerNotYetKnown && !d.Expected.IsZero() {
			t.Errorf("%s: shows the time %s, want none while not yet known", c.name, d.Expected)
		}
		if c.shown && d.Expected.IsZero() {
			t.Errorf("%s: shows no expected time", c.name)
		}
	}
}

// DEC-DEADLINE-MISS-DECLARED-ONLY-WHEN-DETERMINED: a target that full draw
// cannot reach is missed with no draw at all (a cap or ceiling of nothing).
func TestDetermineMissesATargetNothingCanDeliver(t *testing.T) {
	by := t0.Add(10 * time.Hour)
	if d := deadline.Determine(cfg, deadline.Learner{}, t0, by, 1000, 0, 0, false, false); d.Answer != deadline.AnswerMissed {
		t.Errorf("a load that can draw nothing is %v, want missed", d.Answer)
	}
}

// DEC-STATE-IN-ONE-ATOMIC-FILE, DEC-DEADLINE-MISS-DECLARED-ONLY-WHEN-DETERMINED:
// a declared miss is kept in the occurrence's record and a record kept before
// it existed reads as not declared.
func TestADeclaredMissIsPartOfTheOccurrenceRecord(t *testing.T) {
	b, err := json.Marshal(deadline.Occurrence{MissDeclared: true})
	if err != nil {
		t.Fatal(err)
	}
	var o deadline.Occurrence
	if err := json.Unmarshal(b, &o); err != nil || !o.MissDeclared {
		t.Errorf("a declared occurrence round-trips as %+v (%v)", o, err)
	}
	var old deadline.Occurrence
	if err := json.Unmarshal([]byte(`{"start":"2026-06-01T08:00:00Z","deadline":"2026-06-01T18:00:00Z","target_wh":8000}`), &old); err != nil || old.MissDeclared {
		t.Errorf("a record kept before it existed reads as %+v (%v)", old, err)
	}
}
