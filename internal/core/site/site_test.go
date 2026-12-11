package site

import (
	"math"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

var grid = Bounds{MaxAge: 60 * time.Second, Min: -30000, Max: 30000}

func at(d time.Duration) time.Time { return t0.Add(d) }

func reading(w float64, received time.Time) Reading {
	return Reading{Value: w, Received: received, SourceTime: received, SourceAvailable: true}
}

// SOL-CORE-FOUNDATION.C4: a source's clock offset, of any size and either
// sign, gives the same fresh or stale verdict at the same moments as a
// correct clock, for a single reading, for the site and for the run.
// REQ-FRESHNESS-001.C1
func TestFreshnessIgnoresSourceClock(t *testing.T) {
	offsets := []time.Duration{0, -time.Nanosecond, 5 * time.Second, -5 * time.Second, time.Hour, -24 * time.Hour,
		100 * 365 * 24 * time.Hour, time.Duration(math.MinInt64)}
	moments := []time.Duration{-time.Second, 0, time.Second, 59 * time.Second, 60*time.Second - 1, 60 * time.Second, 61 * time.Second, time.Hour}
	for _, off := range offsets {
		for _, m := range moments {
			right := reading(-2000, t0)
			wrong := right
			wrong.SourceTime = t0.Add(off)
			if got, want := grid.Fresh(wrong, at(m)), grid.Fresh(right, at(m)); got != want {
				t.Errorf("offset %s at +%s: verdict %v, correct clock gives %v", off, m, got, want)
			}
		}
		zero := reading(-2000, t0)
		zero.SourceTime = time.Time{}
		if !grid.Fresh(zero, t0) {
			t.Error("a reading with no source time is judged by its receive time")
		}
	}
	// Over a sequence of ticks the run and surplus see no difference either.
	cfg := Config{Grid: grid, MaxGap: 12 * time.Second}
	var rightRun, wrongRun Run
	for i := range 40 {
		now := at(time.Duration(i) * 5 * time.Second)
		received := now
		if i >= 20 && i < 30 {
			received = at(19 * 5 * time.Second) // silent for a while
		}
		right := Inputs{Grid: reading(-1500, received)}
		wrong := right
		wrong.Grid.SourceTime = received.Add(-37 * time.Minute)
		rightRun, wrongRun = NextRun(cfg, rightRun, right, now), NextRun(cfg, wrongRun, wrong, now)
		if rightRun != wrongRun {
			t.Fatalf("tick %d: run %+v with a wrong source clock, %+v with a right one", i, wrongRun, rightRun)
		}
		draw := reading(800, now)
		if a, b := NetSurplus(cfg, wrong, draw, grid, now), NetSurplus(cfg, right, draw, grid, now); a != b {
			t.Fatalf("tick %d: surplus %+v with a wrong source clock, %+v with a right one", i, a, b)
		}
	}
}

// SOL-CORE-FOUNDATION.C4: a reading marked buffered, retained or replayed is
// never fresh, whenever it arrives and whatever its value or source time, and
// it neither validates surplus nor starts or extends a run.
// REQ-FRESHNESS-001.C2
func TestReplayedReadingNeverFresh(t *testing.T) {
	for _, d := range []time.Duration{0, time.Nanosecond, time.Second, 59 * time.Second} {
		r := reading(-2000, t0)
		r.Replayed = true
		if grid.Fresh(r, at(d)) {
			t.Errorf("replayed reading fresh %s after arrival", d)
		}
		r.SourceTime = at(d) // claims to be current
		if grid.Fresh(r, at(d)) {
			t.Errorf("replayed reading with a current source time fresh %s after arrival", d)
		}
	}
	cfg := Config{Grid: grid, MaxGap: 12 * time.Second}
	in := Inputs{Grid: reading(-2000, t0)}
	in.Grid.Replayed = true
	if s := NetSurplus(cfg, in, reading(500, t0), grid, t0); s.Valid || s.GridFresh {
		t.Errorf("replayed grid reading gives surplus %+v", s)
	}
	if r := NextRun(cfg, Run{}, in, t0); r.Active() {
		t.Errorf("replayed grid reading starts a run %+v", r)
	}
	run := NextRun(cfg, Run{}, Inputs{Grid: reading(-2000, t0)}, t0)
	in.Grid.Received = at(5 * time.Second)
	if r := NextRun(cfg, run, in, at(5*time.Second)); r.Active() {
		t.Errorf("replayed grid reading extends the run: %+v", r)
	}
	draw := reading(500, t0)
	draw.Replayed = true
	if s := NetSurplus(cfg, Inputs{Grid: reading(-2000, t0)}, draw, grid, t0); s.Valid || s.DrawFresh {
		t.Errorf("replayed draw reading gives surplus %+v", s)
	}
}

// SOL-CORE-FOUNDATION.C4: a source that reports itself available but sends
// no readings is stale once the freshness bound has passed since its last
// reading, and staleness ends at the first fresh reading.
// REQ-FRESHNESS-001.C3
func TestSilentSourceGoesStale(t *testing.T) {
	r := reading(-2000, t0)
	r.SourceAvailable = true
	if !grid.Fresh(r, at(60*time.Second-1)) {
		t.Error("stale before the bound has passed")
	}
	for _, d := range []time.Duration{60 * time.Second, 61 * time.Second, time.Hour} {
		if grid.Fresh(r, at(d)) {
			t.Errorf("a silent source that reports itself available is fresh %s after its last reading", d)
		}
	}
	never := Reading{SourceAvailable: true}
	if grid.Fresh(never, t0) {
		t.Error("an available source that has sent nothing is fresh")
	}
	next := reading(-1900, at(2*time.Minute))
	if !grid.Fresh(next, at(2*time.Minute)) {
		t.Error("staleness did not end at the first fresh reading")
	}
}

// SOL-CORE-FOUNDATION.C4: a missing or non-numeric reading, or one outside
// the configured plausible range, is stale; the range bounds themselves are
// plausible. A reading received after the tick has not been received yet.
func TestImplausibleReadingsAreStale(t *testing.T) {
	cases := []struct {
		name  string
		r     Reading
		now   time.Time
		fresh bool
	}{
		{"plausible", reading(-2000, t0), t0, true},
		{"at the lower bound", reading(-30000, t0), t0, true},
		{"at the upper bound", reading(30000, t0), t0, true},
		{"missing", Reading{}, t0, false},
		{"missing with a value", Reading{Value: -2000}, t0, false},
		{"NaN", reading(math.NaN(), t0), t0, false},
		{"+Inf", reading(math.Inf(1), t0), t0, false},
		{"-Inf", reading(math.Inf(-1), t0), t0, false},
		{"below the range", reading(-30000.5, t0), t0, false},
		{"above the range", reading(30001, t0), t0, false},
		{"received after the tick", reading(-2000, at(time.Second)), t0, false},
	}
	for _, c := range cases {
		if got := grid.Fresh(c.r, c.now); got != c.fresh {
			t.Errorf("%s: fresh %v, want %v", c.name, got, c.fresh)
		}
	}
	if (Bounds{Min: -1, Max: 1}).Fresh(reading(0, t0), t0) {
		t.Error("a zero freshness bound leaves a reading fresh")
	}
}

// SOL-CORE-FOUNDATION.C5: surplus is the grid reading with the load's own
// fresh measured draw taken out, positive grid meaning import, whatever the
// load was commanded.
func TestSurplusIsGridNetOfMeasuredDraw(t *testing.T) {
	cfg := Config{Grid: grid}
	draw := Bounds{MaxAge: 30 * time.Second, Min: -50, Max: 10800}
	cases := []struct{ gridW, drawW, want float64 }{
		{-2000, 0, 2000},    // exporting, load off
		{-2000, 1500, 3500}, // exporting with the load drawing
		{500, 1500, 1000},   // importing, but the load's own draw more than covers it
		{3000, 1000, -2000}, // importing beyond the load's draw
	}
	for _, c := range cases {
		s := NetSurplus(cfg, Inputs{Grid: reading(c.gridW, t0)}, reading(c.drawW, t0), draw, t0)
		if !s.Valid || s.W != c.want || s.GridW != c.gridW {
			t.Errorf("grid %v W, draw %v W: surplus %+v, want %v W valid", c.gridW, c.drawW, s, c.want)
		}
	}
}

// SOL-CORE-FOUNDATION.C5: surplus is not valid while the grid reading or the
// load's own draw is stale; while only the draw is unknown the fresh grid
// reading stays available beside it.
func TestSurplusValidity(t *testing.T) {
	cfg := Config{Grid: grid}
	drawB := Bounds{MaxAge: 30 * time.Second, Min: -50, Max: 10800}
	now := at(40 * time.Second)
	freshGrid := Inputs{Grid: reading(-2000, now)}
	staleGrid := Inputs{Grid: reading(-2000, t0.Add(-30*time.Second))}
	freshDraw, staleDraw := reading(1000, now), reading(1000, t0) // 40 s old against a 30 s bound

	s := NetSurplus(cfg, freshGrid, staleDraw, drawB, now)
	if s.Valid || !s.GridFresh || s.DrawFresh || s.GridW != -2000 {
		t.Errorf("stale draw: %+v; want invalid surplus beside the fresh grid reading", s)
	}
	s = NetSurplus(cfg, freshGrid, Reading{}, drawB, now)
	if s.Valid || !s.GridFresh || s.GridW != -2000 {
		t.Errorf("missing draw: %+v; want invalid surplus beside the fresh grid reading", s)
	}
	s = NetSurplus(cfg, staleGrid, freshDraw, drawB, now)
	if s.Valid || s.GridFresh || s.GridW != 0 {
		t.Errorf("stale grid: %+v; want no surplus and no grid reading", s)
	}
	s = NetSurplus(cfg, Inputs{Grid: reading(math.NaN(), now)}, freshDraw, drawB, now)
	if s.Valid || s.GridFresh {
		t.Errorf("non-numeric grid: %+v", s)
	}
}

// SOL-CORE-FOUNDATION.C5: a measurement surplus does not depend on, such as
// PV, never makes surplus invalid or zero, or breaks the run, by being stale,
// absent or implausible.
func TestPVNeverAffectsSurplusOrRun(t *testing.T) {
	cfg := Config{Grid: grid, MaxGap: 12 * time.Second}
	drawB := Bounds{MaxAge: 30 * time.Second, Min: -50, Max: 10800}
	pvs := []Reading{
		reading(4000, t0),                 // fresh
		{},                                // absent
		reading(4000, t0.Add(-time.Hour)), // stale
		reading(math.NaN(), t0),           // non-numeric
		{Value: 4000, Received: t0, Replayed: true},
	}
	var base Surplus
	var baseRun Run
	for i, pv := range pvs {
		var run Run
		for k := range 10 {
			now := at(time.Duration(k) * 5 * time.Second)
			in := Inputs{Grid: reading(-2500, now), PV: pv}
			run = NextRun(cfg, run, in, now)
		}
		now := at(45 * time.Second)
		s := NetSurplus(cfg, Inputs{Grid: reading(-2500, now), PV: pv}, reading(500, now), drawB, now)
		if i == 0 {
			base, baseRun = s, run
			if !s.Valid || s.W != 3000 || run.Duration() != 45*time.Second {
				t.Fatalf("baseline surplus %+v run %+v", s, run)
			}
			continue
		}
		if s != base || run != baseRun {
			t.Errorf("PV %+v: surplus %+v run %+v, want %+v %+v as with fresh PV", pv, s, run, base, baseRun)
		}
	}
}

// SOL-CORE-FOUNDATION.C5: surplus seen before site measurements went stale
// counts toward nothing after fresh ones return: the run restarts at the
// first fresh measurement after the staleness.
// REQ-SUSTAINED-SURPLUS-001.C1
func TestStalenessRestartsTheRun(t *testing.T) {
	cfg := Config{Grid: grid, MaxGap: 12 * time.Second}
	var run Run
	for k := range 13 { // fresh every 5 s for a minute
		now := at(time.Duration(k) * 5 * time.Second)
		run = NextRun(cfg, run, Inputs{Grid: reading(-3000, now)}, now)
	}
	if !run.Active() || run.Start != t0 || run.Duration() != time.Minute {
		t.Fatalf("run after a minute of fresh readings: %+v", run)
	}
	for _, stale := range []struct {
		name string
		in   func(now time.Time) Inputs
	}{
		{"a non-numeric reading", func(now time.Time) Inputs { return Inputs{Grid: reading(math.NaN(), now)} }},
		{"an implausible reading", func(now time.Time) Inputs { return Inputs{Grid: reading(-90000, now)} }},
		{"a replayed reading", func(now time.Time) Inputs {
			r := reading(-3000, now)
			r.Replayed = true
			return Inputs{Grid: r}
		}},
		{"a missing reading", func(time.Time) Inputs { return Inputs{} }},
	} {
		r := NextRun(cfg, run, stale.in(at(65*time.Second)), at(65*time.Second))
		if r.Active() || r.Duration() != 0 {
			t.Errorf("%s: run continues %+v", stale.name, r)
		}
		r = NextRun(cfg, r, Inputs{Grid: reading(-3000, at(70*time.Second))}, at(70*time.Second))
		if !r.Active() || r.Start != at(70*time.Second) || r.Duration() != 0 {
			t.Errorf("after %s: run %+v, want a new run from the first fresh reading", stale.name, r)
		}
	}
	// Staleness by age, with a gap bound wider than the freshness bound: the
	// run ends when the last reading goes stale, and a new one starts only at
	// the next fresh reading.
	wide := Config{Grid: grid, MaxGap: 2 * time.Minute}
	r := NextRun(wide, run, Inputs{Grid: reading(-3000, at(time.Minute))}, at(2*time.Minute))
	if r.Active() {
		t.Errorf("run survives a stale grid reading: %+v", r)
	}
	r = NextRun(wide, r, Inputs{Grid: reading(-3000, at(2*time.Minute+time.Second))}, at(2*time.Minute+time.Second))
	if r.Start != at(2*time.Minute+time.Second) {
		t.Errorf("run after staleness by age starts at %s, want the first fresh reading", r.Start)
	}
}

// SOL-CORE-FOUNDATION.C5: a gap between consecutive fresh site measurements
// longer than the configured bound ends the run; a gap of exactly the bound
// does not, and an unchanged reading does not extend it.
// REQ-SUSTAINED-SURPLUS-001.C2
func TestGapEndsTheRun(t *testing.T) {
	cfg := Config{Grid: grid, MaxGap: 12 * time.Second}
	step := func(run Run, received, now time.Duration) Run {
		return NextRun(cfg, run, Inputs{Grid: reading(-3000, at(received))}, at(now))
	}
	run := step(Run{}, 0, 0)
	run = step(run, 5*time.Second, 5*time.Second)
	run = step(run, 17*time.Second, 17*time.Second) // a gap of exactly the bound
	if run.Start != t0 || run.Last != at(17*time.Second) {
		t.Fatalf("a gap of exactly the bound ended the run: %+v", run)
	}
	same := step(run, 17*time.Second, 25*time.Second) // no new reading, 8 s on
	if same != run {
		t.Errorf("an unchanged reading altered the run: %+v", same)
	}
	ended := step(run, 17*time.Second, 29*time.Second+1) // 12 s and a bit since the last fresh reading
	if ended.Active() {
		t.Errorf("run still active once the gap exceeds the bound: %+v", ended)
	}
	if again := step(ended, 17*time.Second, 30*time.Second); again.Active() {
		t.Errorf("the reading before the gap restarted the run: %+v", again)
	}
	restarted := step(ended, 31*time.Second, 31*time.Second)
	if restarted.Start != at(31*time.Second) || restarted.Duration() != 0 {
		t.Errorf("run after the gap %+v, want a new run from the next fresh reading", restarted)
	}
	// The gap is judged by the readings themselves, even when no tick fell
	// inside it.
	jumped := step(run, 30*time.Second, 30*time.Second)
	if jumped.Start != at(30*time.Second) {
		t.Errorf("a 13 s gap seen only on arrival kept the run: %+v", jumped)
	}
}

// SOL-CORE-FOUNDATION.C5: a gap bound longer than the grid's freshness bound
// never lets a run survive a window in which its last measurement went
// stale, even when no tick fell inside that window.
// REQ-SUSTAINED-SURPLUS-001.C2
func TestGapBoundNeverExceedsFreshness(t *testing.T) {
	cfg := Config{Grid: grid, MaxGap: 2 * time.Minute} // grid.MaxAge is 60 s
	run := NextRun(cfg, Run{}, Inputs{Grid: reading(-3000, t0)}, t0)
	// The next reading arrives 90 s later and is sampled only at its own
	// tick: the run must restart there, not carry on from t0.
	run = NextRun(cfg, run, Inputs{Grid: reading(-3000, at(90*time.Second))}, at(90*time.Second))
	if run.Start != at(90*time.Second) || run.Duration() != 0 {
		t.Errorf("run across a 90 s gap with a 60 s freshness bound: %+v, want a new run from the second reading", run)
	}
	// Within the freshness bound the wider gap bound still holds the run.
	run = NextRun(cfg, run, Inputs{Grid: reading(-3000, at(140*time.Second))}, at(140*time.Second))
	if run.Start != at(90*time.Second) {
		t.Errorf("a 50 s gap within both bounds ended the run: %+v", run)
	}
}

// SOL-CORE-FOUNDATION.C5: a gap of exactly the grid's freshness bound is a
// stale instant, so it restarts the run even when MaxGap is wider; a gap of
// exactly MaxGap, below the freshness bound, is survived.
// REQ-SUSTAINED-SURPLUS-001.C2
func TestGapOfExactlyFreshnessBoundRestartsRun(t *testing.T) {
	cfg := Config{Grid: grid, MaxGap: 2 * time.Minute} // grid.MaxAge is 60 s
	run := NextRun(cfg, Run{}, Inputs{Grid: reading(-3000, t0)}, t0)
	run = NextRun(cfg, run, Inputs{Grid: reading(-3000, at(time.Minute))}, at(time.Minute))
	if run.Start != at(time.Minute) || run.Duration() != 0 {
		t.Errorf("run across a gap of exactly MaxAge: %+v, want a new run from the second reading", run)
	}
	// With no new reading, the tick exactly MaxAge after the last one ends
	// the run (the reading is also stale there, so either test ends it).
	run = NextRun(cfg, Run{}, Inputs{Grid: reading(-3000, t0)}, t0)
	if run = NextRun(cfg, run, Inputs{Grid: reading(-3000, t0)}, at(time.Minute)); run.Active() {
		t.Errorf("tick exactly MaxAge after the last reading: %+v, want no run", run)
	}
	inclusive := Config{Grid: grid, MaxGap: 12 * time.Second}
	run = NextRun(inclusive, Run{}, Inputs{Grid: reading(-3000, t0)}, t0)
	run = NextRun(inclusive, run, Inputs{Grid: reading(-3000, at(12*time.Second))}, at(12*time.Second))
	if run.Start != t0 || run.Duration() != 12*time.Second {
		t.Errorf("a gap of exactly MaxGap ended the run: %+v", run)
	}
}
