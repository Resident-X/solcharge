package deadline_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/deadline"
)

// stoppedFacts is a decision at which the household's stop does, or does not,
// hold the load.
func stoppedFacts(now time.Time, stopped bool) deadline.Facts {
	f := facts(now)
	f.Stopped = stopped
	return f
}

// endWindow ends the occurrence the way its window ending does: the demand is
// no longer given.
func endWindow(b *deadline.Book, at time.Time) {
	b.Step(cfg, &oneRun, stoppedFacts(at, false), nil)
}

// REQ-DEADLINE-OUTCOME-001.C1: an occurrence the household stopped before its
// deadline is recorded as stopped, with the shortfall at the stop in the unit the
// view shows, the stop named, no constraint as its cause, and never as missed.
//   - Positive: a stop in force at the deadline decision, target short, leaves a
//     stopped record.
//   - Boundary: the shortfall is the one at the stop, not at the deadline, and
//     is rounded to one decimal of a kilowatt-hour.
func TestAStoppedOccurrenceIsRecordedAsStoppedWithTheShortfallAtTheStop(t *testing.T) {
	stopAt := deadlineAt.Add(-10 * time.Minute)
	var b deadline.Book
	b.Step(cfg, &oneRun, stoppedFacts(stopAt, true), demandOf(8030)) // 1170 Wh short at the stop
	b.Step(cfg, &oneRun, stoppedFacts(deadlineAt, true), demandOf(9000))
	if len(b.Records) != 0 {
		t.Fatalf("a record before the occurrence ended: %+v", b.Records)
	}
	endWindow(&b, deadlineAt.Add(time.Hour))
	if len(b.Records) != 1 {
		t.Fatalf("records %+v, want one", b.Records)
	}
	r := b.Records[0]
	if !r.Stopped || r.Met || r.Cause != "" || r.CauseWords != "" || r.ShortfallWh != 1200 || !r.StoppedAt.Equal(stopAt) {
		t.Errorf("the record %+v, want stopped, not met, no cause, 1200 Wh short (1170 rounded) at the stop", r)
	}
	if !strings.HasPrefix(r.Words, "Stopped.") || !strings.Contains(r.Words, "1.2 kWh") ||
		strings.Contains(r.Words, "Missed") || strings.Contains(r.Words, "at its deadline") {
		t.Errorf("the words %q, want Stopped, the stop's shortfall of 1.2 kWh, and never missed or ended at the deadline", r.Words)
	}
	if !strings.Contains(r.EndedBy, "stop") {
		t.Errorf("ended by %q, want the stop named", r.EndedBy)
	}
	// The shortfall rounds to the tenth of a kilowatt-hour: 449 Wh down, 450 up.
	for _, c := range []struct{ delivered, want float64 }{{8751, 400}, {8750, 500}} {
		var x deadline.Book
		x.Step(cfg, &oneRun, stoppedFacts(deadlineAt.Add(-step), true), demandOf(c.delivered))
		endWindow(&x, deadlineAt.Add(time.Hour))
		if got := x.Records[0].ShortfallWh; got != c.want {
			t.Errorf("delivered %v Wh at the stop: shortfall %v Wh, want %v", c.delivered, got, c.want)
		}
	}
}

// REQ-DEADLINE-OUTCOME-001.C1 near-miss and boundaries: a stop withdrawn before
// the deadline leaves the ordinary judgement; a target reached at the stop is
// met; a stop that lasts until the session ends still leaves a stopped record.
func TestAStopWithdrawnBeforeTheDeadlineIsAnOrdinaryMissAndOtherBoundaries(t *testing.T) {
	t.Run("near-miss: withdrawn one step before the deadline is missed with its constraint", func(t *testing.T) {
		var b deadline.Book
		b.Step(cfg, &oneRun, stoppedFacts(deadlineAt.Add(-time.Minute), true), demandOf(8000))
		b.Step(cfg, &oneRun, stoppedFacts(deadlineAt.Add(-step), false), demandOf(8100))
		b.Step(cfg, &oneRun, stoppedFacts(deadlineAt, false), demandOf(9000))
		endWindow(&b, deadlineAt.Add(time.Hour))
		r := b.Records[0]
		if r.Stopped || r.Met || r.Cause == "" || r.ShortfallWh != 200 || !strings.HasPrefix(r.Words, "Missed.") {
			t.Errorf("the record %+v, want an ordinary miss, 200 Wh short at the deadline, with its cause", r)
		}
	})
	t.Run("boundary: a stop withdrawn and asked again takes the shortfall at the new stop", func(t *testing.T) {
		var b deadline.Book
		b.Step(cfg, &oneRun, stoppedFacts(deadlineAt.Add(-time.Hour), true), demandOf(5000))
		b.Step(cfg, &oneRun, stoppedFacts(deadlineAt.Add(-30*time.Minute), false), demandOf(7000))
		b.Step(cfg, &oneRun, stoppedFacts(deadlineAt.Add(-20*time.Minute), true), demandOf(8000))
		endWindow(&b, deadlineAt.Add(-10*time.Minute))
		if r := b.Records[0]; !r.Stopped || r.ShortfallWh != 1200 {
			t.Errorf("the record %+v, want stopped, 1200 Wh short at the second stop", r)
		}
	})
	t.Run("boundary: a target reached at the stop is met", func(t *testing.T) {
		var b deadline.Book
		b.Step(cfg, &oneRun, stoppedFacts(deadlineAt.Add(-step), true), demandOf(9200))
		if r := b.Records; len(r) != 1 || !r[0].Met || r[0].Stopped {
			t.Errorf("records %+v, want one met, not stopped", r)
		}
		var at deadline.Book
		at.Step(cfg, &oneRun, stoppedFacts(deadlineAt, true), demandOf(9200))
		if r := at.Records; len(r) != 1 || !r[0].Met || r[0].Stopped {
			t.Errorf("a target reached at the deadline with a stop in force: %+v, want met", r)
		}
	})
	t.Run("boundary: a stop that lasts until the session ends still leaves a stopped record", func(t *testing.T) {
		var b deadline.Book
		b.Step(cfg, &oneRun, stoppedFacts(deadlineAt.Add(-time.Hour), true), demandOf(8000))
		// The decision the session ends in no longer carries the stop.
		endWindow(&b, deadlineAt.Add(-30*time.Minute))
		if r := b.Records; len(r) != 1 || !r[0].Stopped || r[0].ShortfallWh != 1200 || r[0].Cause != "" {
			t.Errorf("records %+v, want one stopped, 1200 Wh short at the stop", r)
		}
	})
	t.Run("boundary: a stop that ends the occurrence in the decision it first holds leaves a stopped record", func(t *testing.T) {
		var b deadline.Book
		b.Step(cfg, &oneRun, stoppedFacts(deadlineAt.Add(-time.Hour), false), demandOf(8000))
		b.Step(cfg, &oneRun, stoppedFacts(deadlineAt.Add(-30*time.Minute), true), nil)
		if r := b.Records; len(r) != 1 || !r[0].Stopped || r[0].Cause != "" || r[0].ShortfallWh != 1200 {
			t.Errorf("records %+v, want one stopped, 1200 Wh short", r)
		}
	})
	t.Run("a session ending before any stop is a miss as before", func(t *testing.T) {
		var b deadline.Book
		b.Step(cfg, &oneRun, stoppedFacts(deadlineAt.Add(-time.Hour), false), demandOf(8000))
		endWindow(&b, deadlineAt.Add(-30*time.Minute))
		if r := b.Records; len(r) != 1 || r[0].Stopped || r[0].Met {
			t.Errorf("records %+v, want one missed", r)
		}
	})
}

// REQ-DEADLINE-OUTCOME-001.C1, JRN-UNATTENDED-DAY-001.C4: after the deadline a
// load the household still holds stopped is judged stopped, not missed, and so
// is never overdue; once the stop is withdrawn with the target short it is a
// miss.
func TestAStoppedOccurrencePastItsDeadlineStaysStoppedWhileTheStopHolds(t *testing.T) {
	var b deadline.Book
	b.Step(cfg, &oneRun, stoppedFacts(deadlineAt.Add(-time.Minute), true), demandOf(8000))
	b.Step(cfg, &oneRun, stoppedFacts(deadlineAt, true), demandOf(8000))
	b.Step(cfg, &oneRun, stoppedFacts(deadlineAt.Add(time.Hour), true), demandOf(8000))
	if o := b.Pending["by evening"]; !o.Judged || o.Missed || !o.Stopped {
		t.Fatalf("an hour past the deadline with the stop held: %+v, want judged stopped and not missed", o)
	}
	b.Step(cfg, &oneRun, stoppedFacts(deadlineAt.Add(time.Hour+step), false), demandOf(8000))
	if o := b.Pending["by evening"]; !o.Missed || o.Stopped || o.ShortfallWh != 1200 {
		t.Errorf("the stop withdrawn past the deadline: %+v, want a miss, 1200 Wh short", o)
	}
}

// REQ-DEADLINE-OUTCOME-001.C1: an occurrence judged stopped at its deadline whose
// stop is withdrawn in the same step the target is reached is no longer a stopped
// record: it is recorded as a target reached past the deadline, never "stopped it
// at" a zero time.
func TestAStopWithdrawnWithTheTargetReachedPastTheDeadlineIsNotRecordedAsStopped(t *testing.T) {
	var b deadline.Book
	b.Step(cfg, &oneRun, stoppedFacts(deadlineAt.Add(-time.Minute), true), demandOf(8000))
	b.Step(cfg, &oneRun, stoppedFacts(deadlineAt, true), demandOf(8000))
	b.Step(cfg, &oneRun, stoppedFacts(deadlineAt.Add(time.Hour), false), demandOf(9200))
	if len(b.Records) != 1 {
		t.Fatalf("records %+v, want one", b.Records)
	}
	r := b.Records[0]
	if r.Stopped || !r.StoppedAt.IsZero() || strings.Contains(r.Words, "stopped it") || strings.HasPrefix(r.Words, "Stopped.") {
		t.Errorf("the record %+v (%q), want no stopped judgement and no stop time", r, r.Words)
	}
	if r.ReachedAt.IsZero() {
		t.Errorf("the record %+v, want the time the target was reached", r)
	}
}

// REQ-DEADLINE-OUTCOME-001.C1: records already kept still read unchanged, and a
// stopped record survives a restart.
func TestRecordsKeptBeforeTheStoppedOutcomeStillReadAndAStoppedOneSurvives(t *testing.T) {
	old := `{"records":[{"name":"by evening","start":"2026-06-01T08:00:00Z","deadline":"2026-06-01T16:00:00Z","met":false,"shortfall_wh":300,"cause":"load-maximum","ended_at":"2026-06-01T17:00:00Z","ended_by":"x","words":"Missed."}],"pending":{"by evening":{"start":"2026-06-01T08:00:00Z","deadline":"2026-06-01T16:00:00Z","target_wh":9200,"judged":true,"missed":true,"shortfall_wh":300}}}`
	var b deadline.Book
	if err := json.Unmarshal([]byte(old), &b); err != nil {
		t.Fatal(err)
	}
	if r := b.Records[0]; r.Stopped || r.Met || r.ShortfallWh != 300 || r.Cause != "load-maximum" {
		t.Errorf("an old record reads %+v, want it unchanged", r)
	}
	if o := b.Pending["by evening"]; o.Stopped || !o.Missed || !o.StoppedAt.IsZero() {
		t.Errorf("an old pending occurrence reads %+v, want it unchanged", o)
	}
	var s deadline.Book
	s.Step(cfg, &oneRun, stoppedFacts(deadlineAt.Add(-time.Minute), true), demandOf(8000))
	raw, _ := json.Marshal(&s)
	var back deadline.Book
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	endWindow(&back, deadlineAt.Add(time.Hour))
	if r := back.Records; len(r) != 1 || !r[0].Stopped || r[0].ShortfallWh != 1200 {
		t.Errorf("after a restart: %+v, want one stopped, 1200 Wh short at the stop", r)
	}
}
