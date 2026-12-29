package deadline_test

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/plain"
)

var t0 = time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)

const step = 5 * time.Second

var cfg = deadline.Config{
	Margin: 15 * time.Minute, Runs: 3, MinRun: 5 * time.Minute, Tolerance: 0.1,
	DefaultRateW: 2000, MaxRecords: 5,
}

// run drives the learner as the loop does, in virtual time: the load draws
// drawW for d while delivering deliveredW of energy, its register kept in wh,
// then stands idle for a gap longer than the bound so the run ends.
type sim struct {
	l   *deadline.Learner
	now time.Time
	wh  float64
}

func newSim() *sim { return &sim{l: &deadline.Learner{}, now: t0} }

func (s *sim) observe(drawW, deliveredW float64, ran bool) {
	s.now = s.now.Add(step)
	if ran {
		s.wh += deliveredW * step.Hours()
	}
	s.l.Observe(cfg, s.now, deadline.Register{Wh: s.wh, At: s.now, Fresh: true}, drawW, deadline.Sent{W: drawW, CmdW: drawW, MostW: drawW, StepW: 230}, true, ran, 2*step)
}

// runFor is one run: the load runs for d, then stops for a minute.
func (s *sim) runFor(d time.Duration, drawW, deliveredW float64) {
	s.observe(0, 0, false)
	for t := time.Duration(0); t < d; t += step {
		s.observe(drawW, deliveredW, true)
	}
	for range 12 {
		s.observe(0, 0, false)
	}
}

func hoursFor(wh, w float64) time.Duration { return time.Duration(wh / w * float64(time.Hour)) }

// REQ-TIME-TO-TARGET-001.C1: until a load has run the configured number of
// times its prediction is no shorter than the cautious default's. Positive:
// one run short of the count the prediction is still the default's, though
// the load is far faster; boundary: at the count it follows the load.
func TestPredictionIsCautiousUntilTheConfiguredRuns(t *testing.T) {
	s := newSim()
	const remaining = 6000.0
	cautious := hoursFor(remaining, cfg.DefaultRateW)
	for run := 1; run <= cfg.Runs; run++ {
		s.runFor(10*time.Minute, 7000, 7000)
		got := s.l.TimeToTarget(cfg, remaining, 7400)
		if run < cfg.Runs && got < cautious {
			t.Errorf("after %d of %d runs the prediction is %v, shorter than the cautious %v", run, cfg.Runs, got, cautious)
		}
		if run == cfg.Runs && got >= cautious {
			t.Errorf("after %d runs the prediction is still %v, the cautious %v: the load is known", run, got, cautious)
		}
	}
	// Near-miss: a run too short to count teaches nothing, so a load that has
	// only ever run briefly stays at the default.
	b := newSim()
	for range cfg.Runs + 2 {
		b.runFor(cfg.MinRun-step*2, 7000, 7000)
	}
	if got := b.l.TimeToTarget(cfg, remaining, 7400); got < cautious {
		t.Errorf("runs shorter than %v taught the load: prediction %v, want at least %v", cfg.MinRun, got, cautious)
	}
}

// REQ-TIME-TO-TARGET-001.C2: for a simulated load whose true rate differs from
// the default, the prediction comes within the tolerance of the true time after
// the configured number of runs, whether the load is faster or slower than
// the default's guess.
func TestPredictionConvergesOnTheRealLoad(t *testing.T) {
	for _, c := range []struct {
		name         string
		drawW, trueW float64
	}{
		{"faster than the default", 7000, 7000},
		{"slower than the default", 6000, 1500},
		{"draws more than it delivers", 7000, 3500},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSim()
			for range cfg.Runs {
				s.runFor(12*time.Minute, c.drawW, c.trueW)
			}
			const remaining = 9000.0
			want := hoursFor(remaining, c.trueW)
			got := s.l.TimeToTarget(cfg, remaining, 7400)
			if diff := math.Abs(float64(got-want)) / float64(want); diff > cfg.Tolerance {
				t.Errorf("predicted %v for a true %v: %.1f%% out, tolerance %.0f%%", got, want, diff*100, cfg.Tolerance*100)
			}
		})
	}
}

// REQ-TIME-TO-TARGET-001.C3: what is known about a load survives a restart:
// the learner, written and read back, predicts the same, mid-run included.
func TestPredictionIsTheSameAfterARestart(t *testing.T) {
	s := newSim()
	for range cfg.Runs {
		s.runFor(10*time.Minute, 6000, 4000)
	}
	for range 100 { // a run in progress, slower than the rate learned
		s.observe(6000, 3000, true)
	}
	b, err := json.Marshal(s.l)
	if err != nil {
		t.Fatal(err)
	}
	var back deadline.Learner
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	for _, rem := range []float64{500, 4000, 12000} {
		if a, c := s.l.TimeToTarget(cfg, rem, 7400), back.TimeToTarget(cfg, rem, 7400); a != c {
			t.Errorf("for %v Wh the prediction was %v before the restart and %v after", rem, a, c)
		}
	}
	// A learner with no record is the unknown load: cautious again.
	var fresh deadline.Learner
	if fresh.TimeToTarget(cfg, 4000, 7400) == s.l.TimeToTarget(cfg, 4000, 7400) {
		t.Error("a load with no record predicts as the known one does")
	}
}

// facts is a decision of a load that can draw 4600 W.
func facts(now time.Time) deadline.Facts {
	return deadline.Facts{Now: now, AchievableW: 4600, Binding: "latest-measurement", MaxGap: time.Minute,
		Words: func(b string) string { return "the " + strings.ReplaceAll(b, "-", " ") + " held it" }, Zone: time.UTC}
}

var (
	deadlineAt = t0.Add(8 * time.Hour) // 16:00
	oneRun     = deadline.Learner{Samples: []float64{4600, 4600, 4600}}
)

func demandOf(delivered float64) []deadline.Demand {
	return []deadline.Demand{{Key: "by evening", Start: t0, Deadline: deadlineAt, TargetWh: 9200, DeliveredWh: delivered}}
}

func planAt(t *testing.T, b *deadline.Book, l deadline.Learner, f deadline.Facts, delivered float64) deadline.Plan {
	t.Helper()
	p, ok := b.Step(cfg, &l, f, demandOf(delivered))["by evening"]
	if !ok {
		t.Fatalf("no plan for the demand at %v: %+v", f.Now, b)
	}
	return p
}

// REQ-LATEST-START-001.C1: energy delivered from surplus before the latest
// start moves it later by the time it saves; and
// REQ-LATEST-START-001.C3: the latest start allows for what can be drawn and
// the declared minimum off time still to pass.
func TestLatestStartMovesLaterWithProgressAndAllowsForWhatCanBeDrawn(t *testing.T) {
	var b deadline.Book
	f := facts(t0)
	none := planAt(t, &b, oneRun, f, 0)
	// 9200 Wh at 4600 W is two hours; the deadline less that and the margin.
	if want := deadlineAt.Add(-2*time.Hour - cfg.Margin); !none.LatestStart.Equal(want) {
		t.Fatalf("latest start %v, want %v", none.LatestStart, want)
	}
	f.Now = t0.Add(step)
	some := planAt(t, &b, oneRun, f, 4600)
	if saved := some.LatestStart.Sub(none.LatestStart); saved != time.Hour {
		t.Errorf("4600 Wh from surplus moved the latest start by %v, want the hour it saves", saved)
	}
	// A cap on import holds the achievable draw down: the start is earlier.
	f.AchievableW = 2300
	capped := planAt(t, &b, oneRun, f, 4600)
	if !capped.LatestStart.Before(some.LatestStart) || capped.LatestStart.Sub(some.LatestStart) != -time.Hour {
		t.Errorf("a draw limited to half moved the latest start to %v from %v, want an hour earlier", capped.LatestStart, some.LatestStart)
	}
	// The minimum off time still to pass brings it forward by that much.
	f.AchievableW, f.OffLeft = 4600, 20*time.Minute
	off := planAt(t, &b, oneRun, f, 4600)
	if got := some.LatestStart.Sub(off.LatestStart); got != 20*time.Minute {
		t.Errorf("20 minutes of minimum off time moved the latest start by %v", got)
	}
}

// REQ-LATEST-START-001.C2: a load progressing more slowly than predicted moves
// the latest start earlier, and the demand is urgent no later than the new one.
func TestSlowProgressMovesTheLatestStartEarlier(t *testing.T) {
	var b deadline.Book
	f := facts(t0)
	base := planAt(t, &b, oneRun, f, 0)
	slow := oneRun
	slow.Samples = []float64{4600, 4600, 4600}
	s := &sim{l: &slow, now: f.Now}
	for range 100 { // a run delivering half what was predicted while drawing at it
		s.observe(4600, 2300, true)
	}
	f.Now = s.now
	got := planAt(t, &b, slow, f, 0)
	if !got.LatestStart.Before(base.LatestStart) {
		t.Errorf("slow progress left the latest start at %v, was %v", got.LatestStart, base.LatestStart)
	}
	// Urgent no later than the new latest start: one step before it is not,
	// at it is, and it stays so.
	var c deadline.Book
	before := facts(got.LatestStart.Add(-step))
	if p := planAt(t, &c, slow, before, 0); p.Urgent {
		t.Errorf("urgent one step before its latest start %v", got.LatestStart)
	}
	at := facts(got.LatestStart)
	if p := planAt(t, &c, slow, at, 0); !p.Urgent {
		t.Errorf("not urgent at its latest start %v", got.LatestStart)
	}
}

// REQ-LATE-DEADLINE-001: a demand that is first seen after its latest start is
// urgent at once; one urgent never drops back, though the latest start would
// move later; and a missed deadline stays urgent until the target is reached.
func TestLateAndMissedDemandsStayUrgent(t *testing.T) {
	var b deadline.Book
	late := t0.Add(7 * time.Hour) // an hour before the deadline: two hours are needed
	if p := planAt(t, &b, oneRun, facts(late), 0); !p.Urgent || !p.UrgentAt.Equal(late) {
		t.Errorf("a demand first seen after its latest start: %+v, want urgent at once", p)
	}
	// Progress that would have moved the latest start later does not clear it.
	if p := planAt(t, &b, oneRun, facts(late.Add(step)), 8000); !p.Urgent {
		t.Errorf("urgent dropped back with progress: %+v", p)
	}
	// After the deadline, with the target unmet, it stays urgent.
	if p := planAt(t, &b, oneRun, facts(deadlineAt.Add(time.Minute)), 8000); !p.Urgent || !p.Passed {
		t.Errorf("after the deadline passed unmet: %+v, want urgent and passed", p)
	}
	// Near-miss: a demand with plenty of time before its latest start is not.
	var c deadline.Book
	if p := planAt(t, &c, oneRun, facts(t0), 0); p.Urgent {
		t.Errorf("urgent with hours to spare: %+v", p)
	}
}

// REQ-DEADLINE-OUTCOME-001.C1: an occurrence that ends has a record of met or
// missed, judged at its deadline: met with when the target was reached, missed
// with how far short it fell; a target reached in the step the deadline falls
// in is met, and one a step later is missed.
func TestEachOccurrenceIsRecordedAsMetOrMissed(t *testing.T) {
	// Met well before the deadline.
	var b deadline.Book
	planAt(t, &b, oneRun, facts(t0), 0)
	reached := t0.Add(time.Hour)
	b.Step(cfg, &oneRun, facts(reached), demandOf(9200))
	if len(b.Records) != 1 || !b.Records[0].Met || !b.Records[0].ReachedAt.Equal(reached) {
		t.Fatalf("a target reached early: %+v, want met at %v", b.Records, reached)
	}
	// Boundary: reached in the same step as the deadline is met.
	var same deadline.Book
	planAt(t, &same, oneRun, facts(deadlineAt.Add(-step)), 9000)
	same.Step(cfg, &oneRun, facts(deadlineAt), demandOf(9200))
	if len(same.Records) != 1 || !same.Records[0].Met {
		t.Errorf("a target reached in the step of the deadline: %+v, want met", same.Records)
	}
	// Near-miss: a step later it is missed, with the shortfall at the deadline
	// and, later, when the target was reached.
	var late deadline.Book
	planAt(t, &late, oneRun, facts(deadlineAt.Add(-step)), 9000)
	planAt(t, &late, oneRun, facts(deadlineAt), 9100)
	if len(late.Records) != 0 {
		t.Fatalf("a record was written before the occurrence ended: %+v", late.Records)
	}
	done := deadlineAt.Add(10 * time.Minute)
	late.Step(cfg, &oneRun, facts(done), demandOf(9200))
	if len(late.Records) != 1 {
		t.Fatalf("records %+v, want one", late.Records)
	}
	r := late.Records[0]
	if r.Met || math.Abs(r.ShortfallWh-100) > 1e-9 || !r.ReachedAt.Equal(done) || r.Cause == "" {
		t.Errorf("a miss: %+v, want missed 100 Wh short, reached later, with a cause", r)
	}
	// An occurrence whose window ends before the target is reached is missed,
	// and says what ended it.
	var gone deadline.Book
	planAt(t, &gone, oneRun, facts(t0), 0)
	gone.Step(cfg, &oneRun, facts(t0.Add(time.Hour)), nil)
	if len(gone.Records) != 1 || gone.Records[0].Met || gone.Records[0].EndedBy == "" {
		t.Errorf("an occurrence that ended unmet: %+v", gone.Records)
	}
	// The records are bounded, the oldest dropped first.
	var many deadline.Book
	for i := range cfg.MaxRecords + 3 {
		d := demandOf(0)
		d[0].Start = t0.Add(time.Duration(i) * 24 * time.Hour)
		d[0].Deadline = d[0].Start.Add(8 * time.Hour)
		many.Step(cfg, &oneRun, facts(d[0].Start.Add(step)), d)
	}
	if len(many.Records) != cfg.MaxRecords {
		t.Errorf("%d records kept, want the latest %d", len(many.Records), cfg.MaxRecords)
	}
}

// REQ-DEADLINE-OUTCOME-001.C2: a miss names the binding constraint that held
// the load below the draw it needed for the longest time after the latest
// start, and says it in plain words.
func TestAMissNamesWhatHeldTheLoadBelowTheDrawItNeeded(t *testing.T) {
	var b deadline.Book
	f := facts(t0.Add(7 * time.Hour)) // urgent at once
	now := f.Now
	for i := range 240 { // a stretch held by the cap, then a longer one by the maximum
		now = now.Add(step)
		f.Now = now
		f.DrawW, f.DrawFresh = 1000, true
		f.Binding = "import-cap"
		if i >= 60 {
			f.Binding = "load-maximum"
		}
		planAt(t, &b, oneRun, f, 0)
	}
	f.Now = deadlineAt.Add(time.Minute)
	b.Step(cfg, &oneRun, f, nil)
	if len(b.Records) != 1 {
		t.Fatalf("records %+v", b.Records)
	}
	r := b.Records[0]
	if r.Cause != "load-maximum" || !strings.Contains(r.CauseWords, "load maximum held it") {
		t.Errorf("the cause %q (%q), want the binding that held the load longest, in words", r.Cause, r.CauseWords)
	}
	for _, f := range plain.Faults(r.Words) {
		t.Errorf("the record %q has %s", r.Words, f)
	}
	if strings.Contains(r.Words, "load-maximum") || !strings.HasPrefix(r.Words, "Missed.") {
		t.Errorf("the record reads %q, want plain words with no identifier", r.Words)
	}
	// Near-miss: time the load drew what it needed names nothing.
	var ok deadline.Book
	g := facts(t0.Add(7 * time.Hour))
	for range 60 {
		g.Now = g.Now.Add(step)
		g.DrawW, g.DrawFresh = 4600, true
		planAt(t, &ok, oneRun, g, 0)
	}
	if len(ok.Records) != 0 {
		t.Errorf("a record before the occurrence ended: %+v", ok.Records)
	}
}

// REQ-DEADLINE-OUTCOME-001:
// The occurrences and records survive a restart: the book, written and read
// back, keeps a demand urgent and its records.
func TestBookSurvivesARestart(t *testing.T) {
	var b deadline.Book
	late := t0.Add(7 * time.Hour)
	planAt(t, &b, oneRun, facts(late), 0)
	b.Step(cfg, &oneRun, facts(late.Add(time.Hour)), demandOf(9200))
	raw, err := json.Marshal(&b)
	if err != nil {
		t.Fatal(err)
	}
	var back deadline.Book
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Records) != 1 || !back.Records[0].Met {
		t.Errorf("records after a restart: %+v", back.Records)
	}
	// An urgent occurrence restored stays urgent though the latest start,
	// worked out afresh on near-complete progress, is hours away.
	var u deadline.Book
	planAt(t, &u, oneRun, facts(late), 0)
	raw, _ = json.Marshal(&u)
	var restored deadline.Book
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if p := planAt(t, &restored, oneRun, facts(late.Add(time.Minute)), 9100); !p.Urgent {
		t.Errorf("an urgent demand restored from the record is %+v, want urgent", p)
	}
	var fresh deadline.Book
	if p := planAt(t, &fresh, oneRun, facts(late.Add(time.Minute)), 9100); p.Urgent {
		t.Errorf("with no record the same demand is urgent: %+v", p)
	}
}

// A target or deadline changed within an occurrence keeps its open overdue
// mark and first look (REQ-LATE-DEADLINE-001.C3).
func TestAChangedTargetOrDeadlineKeepsTheOverdueMarkAndFirstLook(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*deadline.Demand)
	}{
		{"target", func(d *deadline.Demand) { d.TargetWh += 1000 }},
		{"deadline", func(d *deadline.Demand) { d.Deadline = d.Deadline.Add(time.Hour) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			looked := t0.Add(-time.Minute)
			b := deadline.Book{Pending: map[string]*deadline.Occurrence{"by evening": {Start: t0, LastAt: t0,
				Deadline: demandOf(0)[0].Deadline, TargetWh: demandOf(0)[0].TargetWh,
				Urgent: true, UrgentAt: t0.Add(-time.Hour), LatestStart: t0, ByOverdue: true, LookedAt: looked}}}
			ds := demandOf(0)
			c.change(&ds[0])
			p := b.Step(cfg, &oneRun, facts(t0), ds)["by evening"]
			if !p.ByOverdue || !p.LookedAt.Equal(looked) {
				t.Errorf("overdue mark %v, first look %v; want both kept", p.ByOverdue, p.LookedAt)
			}
			if o := b.Pending["by evening"]; !o.ByOverdue || !o.LookedAt.Equal(looked) {
				t.Errorf("kept mark %v, first look %v; want both", o.ByOverdue, o.LookedAt)
			}
		})
	}
}
