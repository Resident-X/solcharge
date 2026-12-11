package site

import (
	"fmt"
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

// windowStep feeds one tick to the run and the window: a grid reading
// received at received with the load's draw measured at now, giving the
// surplus surplusW.
func windowStep(cfg Config, run *Run, w Window, surplusW float64, received, now time.Duration, mid bool, keep time.Duration) Window {
	in := Inputs{Grid: reading(-surplusW, at(received))}
	s := NetSurplus(cfg, in, reading(0, at(now)), Bounds{MaxAge: 30 * time.Second, Min: -50, Max: 10800}, at(now))
	*run = NextRun(cfg, *run, in, at(now))
	return NextWindow(cfg, w, *run, in, s, mid, keep, at(now))
}

// SOL-CORE-RAISE-AND-START.C1, .C2, .C3: the window answers how long surplus
// has been sustained at a level: from the oldest to the newest sample of the
// newest stretch that keeps the level. A dip anywhere in the stretch cuts it
// there; a mid-change sample ends it, and the recent mean, whatever it
// shows; and time passing with no new sample adds nothing.
// REQ-START-SUSTAINED-001.C1, REQ-RAISE-BOUND-001.C2, REQ-NO-OVERSTATED-SURPLUS-001.C2
func TestWindowSustainedFor(t *testing.T) {
	cfg := Config{Grid: grid, MaxGap: 12 * time.Second, Smooth: 30 * time.Second}
	var w Window
	var run Run
	values := []float64{3000, 3000, 900, 3000, 3000, 3000, 3000, 3000}
	for i, v := range values {
		d := time.Duration(i) * 5 * time.Second
		w = windowStep(cfg, &run, w, v, d, d, false, 5*time.Minute)
	}
	above := func(l float64) func(Sample) bool { return func(s Sample) bool { return s.W >= l } }
	if got := w.SustainedFor(cfg, above(2000)); got != 20*time.Second {
		t.Errorf("sustained at 2 kW for %s, want 20 s: the dip at 10 s cuts the stretch", got)
	}
	if got := w.SustainedFor(cfg, above(800)); got != 35*time.Second {
		t.Errorf("sustained at 0.8 kW for %s, want the whole 35 s", got)
	}
	if got := w.SustainedFor(cfg, above(4000)); got != 0 {
		t.Errorf("sustained at 4 kW for %s, want 0", got)
	}
	// Five seconds on with no new sample, the evidence still spans 20 s.
	w = windowStep(cfg, &run, w, 0, 35*time.Second, 40*time.Second, false, 5*time.Minute)
	if got := w.SustainedFor(cfg, above(2000)); got != 20*time.Second {
		t.Errorf("sustained at 2 kW for %s with no new sample, want 20 s: elapsed time is no evidence", got)
	}
	// The mean spans the smoothing time.
	latest, _ := w.Latest()
	if want := (3000.0*6 + 900) / 7; math.Abs(latest.Mean-want) > 1e-9 { // samples at 5..35 s
		t.Errorf("mean %v, want %v", latest.Mean, want)
	}
	// A mid-change sample at 40 s ends the stretch, and the mean, there.
	for i, v := range []float64{5000, 2000, 2000} {
		d := time.Duration(40+5*i) * time.Second
		w = windowStep(cfg, &run, w, v, d, d, i == 0, 5*time.Minute)
	}
	if got := w.SustainedFor(cfg, above(2000)); got != 5*time.Second {
		t.Errorf("sustained at 2 kW for %s past a mid-change sample, want 5 s: from 45 s", got)
	}
	if got := w.SustainedFor(cfg, above(4000)); got != 0 {
		t.Errorf("sustained at 4 kW for %s: only the mid-change sample showed it", got)
	}
	if latest, _ := w.Latest(); latest.Mean != 2000 {
		t.Errorf("mean %v past a mid-change sample, want 2000: the samples at 45 and 50 s only", latest.Mean)
	}
}

// gaps are gap bounds shorter and longer than a 10 s response time, up to
// the grid's 60 s freshness bound: the rules below hold whatever the gap
// bound, since only a span with no site measurement is bridged.
var gaps = []time.Duration{12 * time.Second, 30 * time.Second, 60 * time.Second}

// SOL-CORE-RAISE-AND-START.C1, .C2, .C3: a mid-change sample ends the
// stretch whatever it shows, however long the gap bound: evidence restarts
// at the first trusted sample after it, so a dip seen only mid-change is
// never bridged by the samples from before it. The rule is the same for a
// dip and a burst: a mid-change sample is net of the load's old draw, so its
// value is no evidence either way.
// REQ-NO-OVERSTATED-SURPLUS-001.C2, REQ-RAISE-BOUND-001.C2, REQ-START-SUSTAINED-001.C1
func TestMidChangeSampleEndsTheStretch(t *testing.T) {
	above := func(l float64) func(Sample) bool { return func(s Sample) bool { return s.W >= l } }
	for _, maxGap := range gaps {
		cfg := Config{Grid: grid, MaxGap: maxGap, Smooth: 30 * time.Second}
		for _, c := range []struct {
			name    string
			midW    float64 // what the mid-change samples show
			midFrom int     // the first mid-change sample, of samples every 5 s
			midN    int
			want    time.Duration
		}{
			{"no mid-change sample", 0, 0, 0, 40 * time.Second},
			{"a 15 s dip seen only mid-change", -2000, 4, 3, 5 * time.Second},
			{"a 15 s burst seen only mid-change", 9000, 4, 3, 5 * time.Second},
			{"one dip sample seen mid-change", -2000, 4, 1, 15 * time.Second},
			{"one burst sample seen mid-change", 9000, 4, 1, 15 * time.Second},
			{"trailing mid-change samples", 3000, 6, 3, 0},
		} {
			t.Run(fmt.Sprintf("%s/gap bound %s", c.name, maxGap), func(t *testing.T) {
				var w Window
				var run Run
				for i := range 9 {
					d := time.Duration(i) * 5 * time.Second
					mid := c.midN > 0 && i >= c.midFrom && i < c.midFrom+c.midN
					v := 3000.0
					if mid {
						v = c.midW
					}
					w = windowStep(cfg, &run, w, v, d, d, mid, 5*time.Minute)
				}
				if got := w.SustainedFor(cfg, above(2000)); got != c.want {
					t.Errorf("sustained at 2 kW for %s, want %s", got, c.want)
				}
			})
		}
	}
}

// unmeasuredStep advances run and window by one tick at now on a fresh grid
// reading of surplus surplusW, received at received, with the load's draw
// last measured at drawAt.
func unmeasuredStep(cfg Config, run *Run, w Window, surplusW float64, received, drawAt, now time.Duration) Window {
	in := Inputs{Grid: reading(-surplusW, at(received))}
	s := NetSurplus(cfg, in, reading(0, at(drawAt)), Bounds{MaxAge: 30 * time.Second, Min: -50, Max: 10800}, at(now))
	*run = NextRun(cfg, *run, in, at(now))
	return NextWindow(cfg, w, *run, in, s, false, 5*time.Minute, at(now))
}

// SOL-CORE-RAISE-AND-START.C3: a site measurement taken while the load's own
// draw is not freshly measured ends the stretch, however long the gap bound:
// the surplus it saw is unknown, so evidence restarts at the first sample
// after the draw is measured again. A tick that brings no new site
// measurement ends nothing.
// REQ-NO-OVERSTATED-SURPLUS-001.C2, REQ-START-SUSTAINED-001.C1, REQ-RAISE-BOUND-001.C2
func TestUnmeasuredDrawEndsTheStretch(t *testing.T) {
	above := func(l float64) func(Sample) bool { return func(s Sample) bool { return s.W >= l } }
	for _, maxGap := range gaps {
		t.Run(fmt.Sprintf("gap bound %s", maxGap), func(t *testing.T) {
			cfg := Config{Grid: grid, MaxGap: maxGap, Smooth: 30 * time.Second}
			var w Window
			var run Run
			for i := range 5 { // 0..20 s, the draw measured at every one
				d := time.Duration(i) * 5 * time.Second
				w = unmeasuredStep(cfg, &run, w, 3000, d, d, d)
			}
			// The draw goes stale at 50 s; a tick then with no new site
			// measurement ends nothing.
			w = unmeasuredStep(cfg, &run, w, 3000, 20*time.Second, 20*time.Second, 50*time.Second)
			if len(w.Samples) != 0 && maxGap < 30*time.Second {
				t.Fatalf("setup: %d samples", len(w.Samples))
			}
			if maxGap >= 30*time.Second && len(w.Samples) != 5 {
				t.Fatalf("no new site measurement, draw stale: %d samples, want the 5 kept", len(w.Samples))
			}
			// Site measurements at 50 and 55 s, the draw unmeasured, show a dip.
			for _, d := range []time.Duration{50 * time.Second, 55 * time.Second} {
				if w = unmeasuredStep(cfg, &run, w, -2000, d, 20*time.Second, d); len(w.Samples) != 0 || !run.Active() {
					t.Fatalf("at %s with the draw unmeasured: %d samples (run %+v), want none", d, len(w.Samples), run)
				}
			}
			for i := range 4 { // the draw measured again from 60 s
				d := time.Duration(60+5*i) * time.Second
				w = unmeasuredStep(cfg, &run, w, 3000, d, d, d)
			}
			if got := w.SustainedFor(cfg, above(2000)); got != 15*time.Second {
				t.Errorf("sustained at 2 kW for %s, want 15 s: from 60 s, never across the unmeasured span", got)
			}
		})
	}
}

// SOL-CORE-RAISE-AND-START.C3: a site measurement first seen while the
// load's own draw is not freshly measured never becomes a sample, even when
// the draw is measured again on a later tick while it is still the newest
// site measurement: it is the window's barrier, and evidence restarts at the
// first site measurement after it. This holds with samples before it and with
// an empty window, as when the load's first meter reading arrives after a
// site measurement.
// REQ-NO-OVERSTATED-SURPLUS-001.C2, REQ-START-SUSTAINED-001.C1
func TestUntrustedMeasurementNeverBecomesASample(t *testing.T) {
	for _, maxGap := range gaps {
		for _, c := range []struct {
			name       string
			before     bool          // samples were taken before the untrusted one
			untrusted  time.Duration // its receive time
			drawBefore time.Duration // the load's last draw reading before it
		}{
			{"after samples", true, 50 * time.Second, 20 * time.Second},
			{"empty window", false, 0, -time.Minute},
		} {
			t.Run(fmt.Sprintf("%s/gap bound %s", c.name, maxGap), func(t *testing.T) {
				cfg := Config{Grid: grid, MaxGap: maxGap, Smooth: 30 * time.Second}
				var w Window
				var run Run
				for i := range 5 {
					if !c.before {
						break
					}
					d := time.Duration(i) * 5 * time.Second
					w = unmeasuredStep(cfg, &run, w, 3000, d, d, d)
				}
				u := c.untrusted
				w = unmeasuredStep(cfg, &run, w, 3000, u, c.drawBefore, u)
				if len(w.Samples) != 0 || w.Barrier != at(u) {
					t.Fatalf("setup: %d samples, barrier %s", len(w.Samples), w.Barrier.Sub(t0))
				}
				// The draw is measured again 5 s on; the untrusted site
				// measurement is still the newest.
				if w = unmeasuredStep(cfg, &run, w, 3000, u, u+5*time.Second, u+5*time.Second); len(w.Samples) != 0 {
					t.Fatalf("the site measurement at %s became a sample once the draw was measured again: %+v", u, w.Samples)
				}
				for i := range 3 {
					d := u + time.Duration(10+5*i)*time.Second
					w = unmeasuredStep(cfg, &run, w, 3000, d, d, d)
				}
				if first := w.Samples[0].At; first != at(u+10*time.Second) || len(w.Samples) != 3 {
					t.Errorf("%d samples from %s, want 3 from %s: evidence restarts after the barrier",
						len(w.Samples), first.Sub(t0), u+10*time.Second)
				}
			})
		}
	}
}

// SOL-CORE-RAISE-AND-START.C3: while the latest sample's site measurement is
// still the newest, a load measurement received after it re-takes the sample
// net of that measurement when the sample was taken net of an older one, so
// the newest sample a start or rise rests on is net of a load measurement no
// older than its site measurement. A sample taken mid-change stays
// mid-change when re-taken, whatever the load's state says by then, and a
// sample already net of a load measurement no older than its site
// measurement is kept as it is.
// REQ-CHANGE-CONFIRMATION-001.C2, REQ-NO-OVERSTATED-SURPLUS-001.C2
func TestLatestSampleRetakenNetOfNewerDraw(t *testing.T) {
	cfg := Config{Grid: grid, MaxGap: 12 * time.Second, Smooth: 30 * time.Second}
	draw := Bounds{MaxAge: 30 * time.Second, Min: -50, Max: 10800}
	var run Run
	step := func(w Window, drawW float64, drawAt, now time.Duration, mid bool) Window {
		in := Inputs{Grid: reading(-3000, at(10*time.Second))} // one site measurement, at 10 s
		s := NetSurplus(cfg, in, reading(drawW, at(drawAt)), draw, at(now))
		run = NextRun(cfg, run, in, at(now))
		return NextWindow(cfg, w, run, in, s, mid, 5*time.Minute, at(now))
	}
	// At 10 s the load was last measured at 5 s drawing 3000 W: 6000 W.
	w := step(Window{}, 3000, 5*time.Second, 10*time.Second, true)
	if l, _ := w.Latest(); len(w.Samples) != 1 || l.W != 6000 || l.DrawAt != at(5*time.Second) {
		t.Fatalf("setup: %+v", w.Samples)
	}
	// At 15 s a reading shows it stopped: the sample is re-taken at 3000 W.
	w = step(w, 0, 15*time.Second, 15*time.Second, false)
	if l, _ := w.Latest(); len(w.Samples) != 1 || l.W != 3000 || l.Mean != 3000 || l.DrawAt != at(15*time.Second) || !l.MidChange {
		t.Errorf("after a newer load reading: %+v, want one mid-change sample of 3000 W net of the reading at 15 s", w.Samples)
	}
	// At 20 s another reading: the sample is already net of one no older
	// than its site measurement, and stays as it is.
	w = step(w, 500, 20*time.Second, 20*time.Second, false)
	if l, _ := w.Latest(); len(w.Samples) != 1 || l.W != 3000 || l.DrawAt != at(15*time.Second) {
		t.Errorf("after a further reading: %+v, want the sample kept", w.Samples)
	}
}

// SOL-CORE-RAISE-AND-START.C1, .C2, .C3: the window holds one unbroken run:
// stale site data empties it, a gap longer than the bound between samples
// (or since the last) drops everything before it, and a site measurement
// with the draw unmeasured adds no sample and drops everything before it. Samples older than the keep time go, except the newest of them,
// and the window never shares storage with the one it came from.
// REQ-SUSTAINED-SURPLUS-001.C1, REQ-SUSTAINED-SURPLUS-001.C2
func TestWindowFollowsTheRun(t *testing.T) {
	cfg := Config{Grid: grid, MaxGap: 12 * time.Second, Smooth: 30 * time.Second}
	var w Window
	var run Run
	for i := range 4 {
		d := time.Duration(i) * 5 * time.Second
		w = windowStep(cfg, &run, w, 3000, d, d, false, time.Minute)
	}
	if len(w.Samples) != 4 {
		t.Fatalf("samples %d", len(w.Samples))
	}
	at15 := run
	stale := w
	for _, d := range []time.Duration{80 * time.Second, 85 * time.Second} { // the last reading has gone stale
		r := at15
		stale = windowStep(cfg, &r, stale, 3000, 15*time.Second, d, false, time.Minute)
		if len(stale.Samples) != 0 {
			t.Errorf("at %s, %d samples from before stale site data", d, len(stale.Samples))
		}
	}
	r := at15
	gap := windowStep(cfg, &r, w, 3000, 28*time.Second, 28*time.Second, false, time.Minute) // 13 s after the last
	if len(gap.Samples) != 1 || gap.Samples[0].At != at(28*time.Second) {
		t.Errorf("after a 13 s gap: %+v, want only the new sample", gap.Samples)
	}
	r = at15
	quiet := windowStep(cfg, &r, w, 3000, 15*time.Second, 28*time.Second, false, time.Minute) // no new reading, 13 s on
	if quiet = windowStep(cfg, &r, quiet, 3000, 15*time.Second, 30*time.Second, false, time.Minute); len(quiet.Samples) != 0 {
		t.Errorf("13 s with no new reading kept %d samples, or the old reading came back", len(quiet.Samples))
	}
	// The load's draw unmeasured: a new site measurement adds no sample and
	// drops the earlier ones at once, though the run goes on
	// (SOL-CORE-RAISE-AND-START.C3).
	r = at15
	in := Inputs{Grid: reading(-3000, at(20*time.Second))}
	r = NextRun(cfg, r, in, at(20*time.Second))
	unmeasured := NextWindow(cfg, w, r, in, NetSurplus(cfg, in, Reading{}, grid, at(20*time.Second)), false, time.Minute, at(20*time.Second))
	if len(unmeasured.Samples) != 0 || !r.Active() {
		t.Errorf("a site measurement with the draw unmeasured kept %d samples (run %+v)", len(unmeasured.Samples), r)
	}
	var long Window
	run = Run{}
	for i := range 40 {
		d := time.Duration(i) * 5 * time.Second
		long = windowStep(cfg, &run, long, 3000, d, d, false, time.Minute)
	}
	if first := long.Samples[0].At; first != at(135*time.Second) || len(long.Samples) != 13 {
		t.Errorf("keep 1 min at 195 s: %d samples from %s, want 13 from 135 s", len(long.Samples), first.Sub(t0))
	}
	next := windowStep(cfg, &run, long, 1000, 200*time.Second, 200*time.Second, false, time.Minute)
	if long.Samples[len(long.Samples)-1].At == next.Samples[len(next.Samples)-1].At ||
		&long.Samples[0] == &next.Samples[0] {
		t.Error("the next window shares storage with the previous one")
	}
}
