package site_test

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/coretest"
	. "github.com/Resident-X/solcharge/internal/core/site"
)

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
			right := coretest.Sourced(-2000, coretest.T0)
			wrong := right
			wrong.SourceTime = coretest.T0.Add(off)
			if got, want := coretest.Cfg.Site.Grid.Fresh(wrong, coretest.At(m)), coretest.Cfg.Site.Grid.Fresh(right, coretest.At(m)); got != want {
				t.Errorf("offset %s at +%s: verdict %v, correct clock gives %v", off, m, got, want)
			}
		}
		zero := coretest.Sourced(-2000, coretest.T0)
		zero.SourceTime = time.Time{}
		if !coretest.Cfg.Site.Grid.Fresh(zero, coretest.T0) {
			t.Error("a reading with no source time is judged by its receive time")
		}
	}
	// Over a sequence of ticks the run and surplus see no difference either.
	cfg := Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second}
	var rightRun, wrongRun Run
	for i := range 40 {
		now := coretest.At(time.Duration(i) * 5 * time.Second)
		received := now
		if i >= 20 && i < 30 {
			received = coretest.At(19 * 5 * time.Second) // silent for a while
		}
		right := Inputs{Grid: coretest.Sourced(-1500, received)}
		wrong := right
		wrong.Grid.SourceTime = received.Add(-37 * time.Minute)
		rightRun, wrongRun = NextRun(cfg, rightRun, right, now), NextRun(cfg, wrongRun, wrong, now)
		if rightRun != wrongRun {
			t.Fatalf("tick %d: run %+v with a wrong source clock, %+v with a right one", i, wrongRun, rightRun)
		}
		draw := coretest.Sourced(800, now)
		if a, b := netSurplus(cfg, wrong, draw, coretest.Cfg.Site.Grid, now), netSurplus(cfg, right, draw, coretest.Cfg.Site.Grid, now); a != b {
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
		r := coretest.Sourced(-2000, coretest.T0)
		r.Replayed = true
		if coretest.Cfg.Site.Grid.Fresh(r, coretest.At(d)) {
			t.Errorf("replayed reading fresh %s after arrival", d)
		}
		r.SourceTime = coretest.At(d) // claims to be current
		if coretest.Cfg.Site.Grid.Fresh(r, coretest.At(d)) {
			t.Errorf("replayed reading with a current source time fresh %s after arrival", d)
		}
	}
	cfg := Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second}
	in := Inputs{Grid: coretest.Sourced(-2000, coretest.T0)}
	in.Grid.Replayed = true
	if s := netSurplus(cfg, in, coretest.Sourced(500, coretest.T0), coretest.Cfg.Site.Grid, coretest.T0); s.Valid || s.GridFresh {
		t.Errorf("replayed grid reading gives surplus %+v", s)
	}
	if r := NextRun(cfg, Run{}, in, coretest.T0); r.Active() {
		t.Errorf("replayed grid reading starts a run %+v", r)
	}
	run := NextRun(cfg, Run{}, Inputs{Grid: coretest.Sourced(-2000, coretest.T0)}, coretest.T0)
	in.Grid.Received = coretest.At(5 * time.Second)
	if r := NextRun(cfg, run, in, coretest.At(5*time.Second)); r.Active() {
		t.Errorf("replayed grid reading extends the run: %+v", r)
	}
	draw := coretest.Sourced(500, coretest.T0)
	draw.Replayed = true
	if s := netSurplus(cfg, Inputs{Grid: coretest.Sourced(-2000, coretest.T0)}, draw, coretest.Cfg.Site.Grid, coretest.T0); s.Valid || s.DrawFresh {
		t.Errorf("replayed draw reading gives surplus %+v", s)
	}
}

// SOL-CORE-FOUNDATION.C4: a source that reports itself available but sends
// no readings is stale once the freshness bound has passed since its last
// reading, and staleness ends at the first fresh reading.
// REQ-FRESHNESS-001.C3
func TestSilentSourceGoesStale(t *testing.T) {
	r := coretest.Sourced(-2000, coretest.T0)
	r.SourceAvailable = true
	if !coretest.Cfg.Site.Grid.Fresh(r, coretest.At(60*time.Second-1)) {
		t.Error("stale before the bound has passed")
	}
	for _, d := range []time.Duration{60 * time.Second, 61 * time.Second, time.Hour} {
		if coretest.Cfg.Site.Grid.Fresh(r, coretest.At(d)) {
			t.Errorf("a silent source that reports itself available is fresh %s after its last reading", d)
		}
	}
	never := Reading{SourceAvailable: true}
	if coretest.Cfg.Site.Grid.Fresh(never, coretest.T0) {
		t.Error("an available source that has sent nothing is fresh")
	}
	next := coretest.Sourced(-1900, coretest.At(2*time.Minute))
	if !coretest.Cfg.Site.Grid.Fresh(next, coretest.At(2*time.Minute)) {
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
		{"plausible", coretest.Sourced(-2000, coretest.T0), coretest.T0, true},
		{"at the lower bound", coretest.Sourced(-30000, coretest.T0), coretest.T0, true},
		{"at the upper bound", coretest.Sourced(30000, coretest.T0), coretest.T0, true},
		{"missing", Reading{}, coretest.T0, false},
		{"missing with a value", Reading{Value: -2000}, coretest.T0, false},
		{"NaN", coretest.Sourced(math.NaN(), coretest.T0), coretest.T0, false},
		{"+Inf", coretest.Sourced(math.Inf(1), coretest.T0), coretest.T0, false},
		{"-Inf", coretest.Sourced(math.Inf(-1), coretest.T0), coretest.T0, false},
		{"below the range", coretest.Sourced(-30000.5, coretest.T0), coretest.T0, false},
		{"above the range", coretest.Sourced(30001, coretest.T0), coretest.T0, false},
		{"received after the tick", coretest.Sourced(-2000, coretest.At(time.Second)), coretest.T0, false},
	}
	for _, c := range cases {
		if got := coretest.Cfg.Site.Grid.Fresh(c.r, c.now); got != c.fresh {
			t.Errorf("%s: fresh %v, want %v", c.name, got, c.fresh)
		}
	}
	if (Bounds{Min: -1, Max: 1}).Fresh(coretest.Sourced(0, coretest.T0), coretest.T0) {
		t.Error("a zero freshness bound leaves a reading fresh")
	}
}

// SOL-CORE-FOUNDATION.C5: surplus is the grid reading with the load's own
// fresh measured draw taken out, positive grid meaning import, whatever the
// load was commanded.
func TestSurplusIsGridNetOfMeasuredDraw(t *testing.T) {
	cfg := Config{Grid: coretest.Cfg.Site.Grid}
	draw := coretest.Cfg.Load.Draw
	cases := []struct{ gridW, drawW, want float64 }{
		{-2000, 0, 2000},    // exporting, load off
		{-2000, 1500, 3500}, // exporting with the load drawing
		{500, 1500, 1000},   // importing, but the load's own draw more than covers it
		{3000, 1000, -2000}, // importing beyond the load's draw
	}
	for _, c := range cases {
		s := netSurplus(cfg, Inputs{Grid: coretest.Sourced(c.gridW, coretest.T0)}, coretest.Sourced(c.drawW, coretest.T0), draw, coretest.T0)
		if !s.Valid || s.W != c.want || s.GridW != c.gridW {
			t.Errorf("grid %v W, draw %v W: surplus %+v, want %v W valid", c.gridW, c.drawW, s, c.want)
		}
	}
}

// SOL-CORE-FOUNDATION.C5: surplus is not valid while the grid reading or the
// load's own draw is stale; while only the draw is unknown the fresh grid
// reading stays available beside it.
func TestSurplusValidity(t *testing.T) {
	cfg := Config{Grid: coretest.Cfg.Site.Grid}
	drawB := coretest.Cfg.Load.Draw
	now := coretest.At(40 * time.Second)
	freshGrid := Inputs{Grid: coretest.Sourced(-2000, now)}
	staleGrid := Inputs{Grid: coretest.Sourced(-2000, coretest.T0.Add(-30*time.Second))}
	freshDraw, staleDraw := coretest.Sourced(1000, now), coretest.Sourced(1000, coretest.T0) // 40 s old against a 30 s bound

	s := netSurplus(cfg, freshGrid, staleDraw, drawB, now)
	if s.Valid || !s.GridFresh || s.DrawFresh || s.GridW != -2000 {
		t.Errorf("stale draw: %+v; want invalid surplus beside the fresh grid reading", s)
	}
	s = netSurplus(cfg, freshGrid, Reading{}, drawB, now)
	if s.Valid || !s.GridFresh || s.GridW != -2000 {
		t.Errorf("missing draw: %+v; want invalid surplus beside the fresh grid reading", s)
	}
	s = netSurplus(cfg, staleGrid, freshDraw, drawB, now)
	if s.Valid || s.GridFresh || s.GridW != 0 {
		t.Errorf("stale grid: %+v; want no surplus and no grid reading", s)
	}
	s = netSurplus(cfg, Inputs{Grid: coretest.Sourced(math.NaN(), now)}, freshDraw, drawB, now)
	if s.Valid || s.GridFresh {
		t.Errorf("non-numeric grid: %+v", s)
	}
}

// SOL-CORE-FOUNDATION.C5: a measurement surplus does not depend on, such as
// PV, never makes surplus invalid or zero, or breaks the run, by being stale,
// absent or implausible.
func TestPVNeverAffectsSurplusOrRun(t *testing.T) {
	cfg := Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second}
	drawB := coretest.Cfg.Load.Draw
	pvs := []Reading{
		coretest.Sourced(4000, coretest.T0), // fresh
		{},                                  // absent
		coretest.Sourced(4000, coretest.T0.Add(-time.Hour)), // stale
		coretest.Sourced(math.NaN(), coretest.T0),           // non-numeric
		{Value: 4000, Received: coretest.T0, Replayed: true},
	}
	var base surplus
	var baseRun Run
	for i, pv := range pvs {
		var run Run
		for k := range 10 {
			now := coretest.At(time.Duration(k) * 5 * time.Second)
			in := Inputs{Grid: coretest.Sourced(-2500, now), PV: pv}
			run = NextRun(cfg, run, in, now)
		}
		now := coretest.At(45 * time.Second)
		s := netSurplus(cfg, Inputs{Grid: coretest.Sourced(-2500, now), PV: pv}, coretest.Sourced(500, now), drawB, now)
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
	cfg := Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second}
	var run Run
	for k := range 13 { // fresh every 5 s for a minute
		now := coretest.At(time.Duration(k) * 5 * time.Second)
		run = NextRun(cfg, run, Inputs{Grid: coretest.Sourced(-3000, now)}, now)
	}
	if !run.Active() || run.Start != coretest.T0 || run.Duration() != time.Minute {
		t.Fatalf("run after a minute of fresh readings: %+v", run)
	}
	for _, stale := range []struct {
		name string
		in   func(now time.Time) Inputs
	}{
		{"a non-numeric reading", func(now time.Time) Inputs { return Inputs{Grid: coretest.Sourced(math.NaN(), now)} }},
		{"an implausible reading", func(now time.Time) Inputs { return Inputs{Grid: coretest.Sourced(-90000, now)} }},
		{"a replayed reading", func(now time.Time) Inputs {
			r := coretest.Sourced(-3000, now)
			r.Replayed = true
			return Inputs{Grid: r}
		}},
		{"a missing reading", func(time.Time) Inputs { return Inputs{} }},
	} {
		r := NextRun(cfg, run, stale.in(coretest.At(65*time.Second)), coretest.At(65*time.Second))
		if r.Active() || r.Duration() != 0 {
			t.Errorf("%s: run continues %+v", stale.name, r)
		}
		r = NextRun(cfg, r, Inputs{Grid: coretest.Sourced(-3000, coretest.At(70*time.Second))}, coretest.At(70*time.Second))
		if !r.Active() || r.Start != coretest.At(70*time.Second) || r.Duration() != 0 {
			t.Errorf("after %s: run %+v, want a new run from the first fresh reading", stale.name, r)
		}
	}
	// Staleness by age, with a gap bound wider than the freshness bound: the
	// run ends when the last reading goes stale, and a new one starts only at
	// the next fresh reading.
	wide := Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 2 * time.Minute}
	r := NextRun(wide, run, Inputs{Grid: coretest.Sourced(-3000, coretest.At(time.Minute))}, coretest.At(2*time.Minute))
	if r.Active() {
		t.Errorf("run survives a stale grid reading: %+v", r)
	}
	r = NextRun(wide, r, Inputs{Grid: coretest.Sourced(-3000, coretest.At(2*time.Minute+time.Second))}, coretest.At(2*time.Minute+time.Second))
	if r.Start != coretest.At(2*time.Minute+time.Second) {
		t.Errorf("run after staleness by age starts at %s, want the first fresh reading", r.Start)
	}
}

// SOL-CORE-FOUNDATION.C5: a gap between consecutive fresh site measurements
// longer than the configured bound ends the run; a gap of exactly the bound
// does not, and an unchanged reading does not extend it.
// REQ-SUSTAINED-SURPLUS-001.C2
func TestGapEndsTheRun(t *testing.T) {
	cfg := Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second}
	step := func(run Run, received, now time.Duration) Run {
		return NextRun(cfg, run, Inputs{Grid: coretest.Sourced(-3000, coretest.At(received))}, coretest.At(now))
	}
	run := step(Run{}, 0, 0)
	run = step(run, 5*time.Second, 5*time.Second)
	run = step(run, 17*time.Second, 17*time.Second) // a gap of exactly the bound
	if run.Start != coretest.T0 || run.Last != coretest.At(17*time.Second) {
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
	if restarted.Start != coretest.At(31*time.Second) || restarted.Duration() != 0 {
		t.Errorf("run after the gap %+v, want a new run from the next fresh reading", restarted)
	}
	// The gap is judged by the readings themselves, even when no tick fell
	// inside it.
	jumped := step(run, 30*time.Second, 30*time.Second)
	if jumped.Start != coretest.At(30*time.Second) {
		t.Errorf("a 13 s gap seen only on arrival kept the run: %+v", jumped)
	}
}

// SOL-CORE-FOUNDATION.C5: a gap bound longer than the grid's freshness bound
// never lets a run survive a window in which its last measurement went
// stale, even when no tick fell inside that window.
// REQ-SUSTAINED-SURPLUS-001.C2
func TestGapBoundNeverExceedsFreshness(t *testing.T) {
	cfg := Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 2 * time.Minute} // grid.MaxAge is 60 s
	run := NextRun(cfg, Run{}, Inputs{Grid: coretest.Sourced(-3000, coretest.T0)}, coretest.T0)
	// The next reading arrives 90 s later and is sampled only at its own
	// tick: the run must restart there, not carry on from t0.
	run = NextRun(cfg, run, Inputs{Grid: coretest.Sourced(-3000, coretest.At(90*time.Second))}, coretest.At(90*time.Second))
	if run.Start != coretest.At(90*time.Second) || run.Duration() != 0 {
		t.Errorf("run across a 90 s gap with a 60 s freshness bound: %+v, want a new run from the second reading", run)
	}
	// Within the freshness bound the wider gap bound still holds the run.
	run = NextRun(cfg, run, Inputs{Grid: coretest.Sourced(-3000, coretest.At(140*time.Second))}, coretest.At(140*time.Second))
	if run.Start != coretest.At(90*time.Second) {
		t.Errorf("a 50 s gap within both bounds ended the run: %+v", run)
	}
}

// SOL-CORE-FOUNDATION.C5: a gap of exactly the grid's freshness bound is a
// stale instant, so it restarts the run even when MaxGap is wider; a gap of
// exactly MaxGap, below the freshness bound, is survived.
// REQ-SUSTAINED-SURPLUS-001.C2
func TestGapOfExactlyFreshnessBoundRestartsRun(t *testing.T) {
	cfg := Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 2 * time.Minute} // grid.MaxAge is 60 s
	run := NextRun(cfg, Run{}, Inputs{Grid: coretest.Sourced(-3000, coretest.T0)}, coretest.T0)
	run = NextRun(cfg, run, Inputs{Grid: coretest.Sourced(-3000, coretest.At(time.Minute))}, coretest.At(time.Minute))
	if run.Start != coretest.At(time.Minute) || run.Duration() != 0 {
		t.Errorf("run across a gap of exactly MaxAge: %+v, want a new run from the second reading", run)
	}
	// With no new reading, the tick exactly MaxAge after the last one ends
	// the run (the reading is also stale there, so either test ends it).
	run = NextRun(cfg, Run{}, Inputs{Grid: coretest.Sourced(-3000, coretest.T0)}, coretest.T0)
	if run = NextRun(cfg, run, Inputs{Grid: coretest.Sourced(-3000, coretest.T0)}, coretest.At(time.Minute)); run.Active() {
		t.Errorf("tick exactly MaxAge after the last reading: %+v, want no run", run)
	}
	inclusive := Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second}
	run = NextRun(inclusive, Run{}, Inputs{Grid: coretest.Sourced(-3000, coretest.T0)}, coretest.T0)
	run = NextRun(inclusive, run, Inputs{Grid: coretest.Sourced(-3000, coretest.At(12*time.Second))}, coretest.At(12*time.Second))
	if run.Start != coretest.T0 || run.Duration() != 12*time.Second {
		t.Errorf("a gap of exactly MaxGap ended the run: %+v", run)
	}
}

// lowW is where an unmeasured load draw counts: the lowest plausible draw,
// the lower bound of the base configuration's draw range.
const lowW = -50.0

// windowStep feeds one tick to the run and the window: a grid reading
// received at received with the load's draw of 0 W measured at now, giving
// the surplus surplusW.
func windowStep(cfg Config, run *Run, w Window, surplusW float64, received, now time.Duration, mid bool, keep time.Duration) Window {
	in := Inputs{Grid: coretest.Sourced(-surplusW, coretest.At(received))}
	*run = NextRun(cfg, *run, in, coretest.At(now))
	return NextWindow(cfg, w, *run, in, coretest.Sourced(0, coretest.At(now)), coretest.Cfg.Load.Draw, midChange(mid), keep, coretest.At(now))
}

// SOL-CORE-RAISE-AND-START.C1, .C2, .C3: the window answers how long surplus
// has been sustained at a level: from the oldest to the newest sample of the
// newest stretch that keeps the level. A dip anywhere in the stretch cuts it
// there; a mid-change sample ends it, and the recent mean, whatever it
// shows; and time passing with no new sample adds nothing.
// REQ-START-SUSTAINED-001.C1, REQ-RAISE-BOUND-001.C2, REQ-NO-OVERSTATED-SURPLUS-001.C2
func TestWindowSustainedFor(t *testing.T) {
	cfg := Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second, Smooth: 30 * time.Second}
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
		cfg := Config{Grid: coretest.Cfg.Site.Grid, MaxGap: maxGap, Smooth: 30 * time.Second}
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
// reading gridW received at received, with the load's draw last measured at
// drawAt drawing drawW.
func unmeasuredStep(cfg Config, run *Run, w Window, gridW, drawW float64, received, drawAt, now time.Duration) Window {
	in := Inputs{Grid: coretest.Sourced(gridW, coretest.At(received))}
	*run = NextRun(cfg, *run, in, coretest.At(now))
	return NextWindow(cfg, w, *run, in, coretest.Sourced(drawW, coretest.At(drawAt)), coretest.Cfg.Load.Draw, midChange(false),
		5*time.Minute, coretest.At(now))
}

// SOL-CORE-RAISE-AND-START.C3: a site measurement taken while the load's own
// draw is not freshly measured is a sample at once, counting the draw at the
// lowest it can plausibly be, the lower bound of its plausible range: it
// understates surplus by whatever the load was drawing above that and never
// overstates it, however low a meter that reads slightly negative goes. It does not end the stretch, so the
// span stays one stretch within the gap bound, and a dip it shows is never
// bridged: evidence at a level it fails restarts after it. A tick that brings
// no new site measurement adds nothing.
// REQ-NO-OVERSTATED-SURPLUS-001.C4, REQ-START-SUSTAINED-001.C2, REQ-RAISE-BOUND-001.C2
func TestUnmeasuredDrawCountsAtItsLowest(t *testing.T) {
	above := func(l float64) func(Sample) bool { return func(s Sample) bool { return s.W >= l } }
	for _, maxGap := range gaps {
		t.Run(fmt.Sprintf("gap bound %s", maxGap), func(t *testing.T) {
			cfg := Config{Grid: coretest.Cfg.Site.Grid, MaxGap: maxGap, Smooth: 30 * time.Second}
			var w Window
			var run Run
			for i := range 5 { // 0..20 s: the load draws 1000 W, measured, on 3000 W of surplus
				d := time.Duration(i) * 5 * time.Second
				w = unmeasuredStep(cfg, &run, w, -2000, 1000, d, d, d)
			}
			// The draw goes stale at 50 s; a tick then with no new site
			// measurement adds nothing.
			w = unmeasuredStep(cfg, &run, w, -2000, 1000, 20*time.Second, 20*time.Second, 50*time.Second)
			if want := map[bool]int{true: 0, false: 5}[maxGap < 30*time.Second]; len(w.Evidence().Samples) != want {
				t.Fatalf("no new site measurement, draw stale: %d samples of evidence, want %d", len(w.Evidence().Samples), want)
			}
			// Site measurements at 50 and 55 s, the draw unmeasured: the first
			// shows the same export, the second a dip into import.
			for _, c := range []struct {
				d            time.Duration
				gridW, wantW float64
			}{{50 * time.Second, -2000, 2000 + lowW}, {55 * time.Second, 1000, -1000 + lowW}} {
				w = unmeasuredStep(cfg, &run, w, c.gridW, 1000, c.d, 20*time.Second, c.d)
				if n := len(w.Samples); n == 0 || w.Samples[n-1].At != coretest.At(c.d) || w.Samples[n-1].W != c.wantW || len(w.Awaiting) != 0 {
					t.Fatalf("at %s with the draw unmeasured: %+v, awaiting %+v; want a sample at once of %v W, the draw at its lowest",
						c.d, w.Samples, w.Awaiting, c.wantW)
				}
			}
			for i := range 4 { // the draw measured again from 60 s
				d := time.Duration(60+5*i) * time.Second
				w = unmeasuredStep(cfg, &run, w, -2000, 1000, d, d, d)
			}
			if got := w.SustainedFor(cfg, above(2000)); got != 15*time.Second {
				t.Errorf("sustained at 2 kW for %s, want 15 s: from 60 s, never across the dip", got)
			}
			want := 75 * time.Second // from 0 s: the 30 s with no site measurement is bridged
			if maxGap < 30*time.Second {
				want = 25 * time.Second // from 50 s: the unmeasured samples start the stretch
			}
			if got := w.SustainedFor(cfg, above(-2000)); got != want {
				t.Errorf("sustained at all for %s, want %s: unmeasured samples never end the stretch", got, want)
			}
		})
	}
}

// SOL-CORE-RAISE-AND-START.C3, REQ-START-SUSTAINED-001.C2: a site
// measurement with no fresh measurement of the load's draw before it is a
// sample at once, counting the draw at its lowest, with samples before it and with
// an empty window, as when the load's first meter reading arrives after a
// site measurement. The load's next reading does not pair it again: it is
// evidence already, and evidence goes on through it.
// REQ-NO-OVERSTATED-SURPLUS-001.C4, REQ-NO-OVERSTATED-SURPLUS-001.C5
func TestUnmeasuredSiteMeasurementIsASampleAtOnce(t *testing.T) {
	for _, maxGap := range gaps {
		for _, c := range []struct {
			name       string
			before     bool          // samples were taken before the unmeasured one
			unmeasured time.Duration // its receive time
			drawBefore time.Duration // the load's last draw reading before it
		}{
			{"after samples", true, 50 * time.Second, 20 * time.Second},
			{"empty window", false, 0, -time.Minute},
		} {
			t.Run(fmt.Sprintf("%s/gap bound %s", c.name, maxGap), func(t *testing.T) {
				cfg := Config{Grid: coretest.Cfg.Site.Grid, MaxGap: maxGap, Smooth: 30 * time.Second}
				var w Window
				var run Run
				for i := range 5 {
					if !c.before {
						break
					}
					d := time.Duration(i) * 5 * time.Second
					w = unmeasuredStep(cfg, &run, w, -2000, 1000, d, d, d)
				}
				u := c.unmeasured
				w = unmeasuredStep(cfg, &run, w, -2000, 1000, u, c.drawBefore, u)
				n := len(w.Samples)
				if n == 0 || w.Samples[n-1].At != coretest.At(u) || w.Samples[n-1].W != 2000+lowW || len(w.Awaiting) != 0 {
					t.Fatalf("setup: %+v, awaiting %+v; want a sample at %s of %v W", w.Samples, w.Awaiting, u, 2000+lowW)
				}
				// The draw is measured again 5 s on; the unmeasured site
				// measurement is still the newest, and stays as it was.
				if w = unmeasuredStep(cfg, &run, w, -2000, 1000, u, u+5*time.Second, u+5*time.Second); len(w.Samples) != n ||
					w.Samples[n-1].W != 2000+lowW {
					t.Fatalf("the load measured again after the site measurement at %s: %+v", u, w.Samples)
				}
				for i := range 3 {
					d := u + time.Duration(10+5*i)*time.Second
					w = unmeasuredStep(cfg, &run, w, -2000, 1000, d, d, d)
				}
				if got := w.SustainedFor(cfg, func(Sample) bool { return true }); got < 20*time.Second {
					t.Errorf("sustained %s, want at least 20 s: from the unmeasured site measurement at %s on", got, u)
				}
			})
		}
	}
}

// pairer feeds ticks to the run and the window with the grid and the load's
// meter on their own schedules.
type pairer struct {
	t    *testing.T
	cfg  Config
	run  Run
	w    Window
	grid Reading
	draw Reading
	mid  func(time.Time) Commands
}

func newPairer(t *testing.T) *pairer {
	return &pairer{t: t, cfg: Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second, Smooth: 30 * time.Second},
		mid: midChange(false)}
}

// tick advances to now with the latest grid and draw readings.
func (p *pairer) tick(now time.Duration) {
	in := Inputs{Grid: p.grid}
	p.run = NextRun(p.cfg, p.run, in, coretest.At(now))
	p.w = NextWindow(p.cfg, p.w, p.run, in, p.draw, coretest.Cfg.Load.Draw, p.mid, 5*time.Minute, coretest.At(now))
}

// sample returns the sample whose site measurement was received at d.
func (p *pairer) sample(d time.Duration) (Sample, bool) {
	for _, s := range p.w.Samples {
		if s.At.Equal(coretest.At(d)) {
			return s, true
		}
	}
	return Sample{}, false
}

// SOL-CORE-RAISE-AND-START.C3: a site measurement becomes a sample only once
// the load's own draw has been measured after it (or at the same instant), and
// the sample counts the load's draw at the lower of its measurements just
// before and just after it. Until then it awaits that measurement: no sample,
// bounding a decision at the most it can show once paired (the load at its
// measurement before). A load that starts or stops drawing on its own between the two measurements never makes surplus
// look larger than it was, and one load measurement after several site
// measurements pairs them all.
// REQ-NO-OVERSTATED-SURPLUS-001.C4, REQ-NO-OVERSTATED-SURPLUS-001.C5
func TestSiteMeasurementPairedWithTheLoadsDrawEitherSide(t *testing.T) {
	p := newPairer(t)
	// The site exports 3000 W at 10 s; the load was last measured at 5 s
	// drawing 3000 W.
	p.draw, p.grid = coretest.Sourced(3000, coretest.At(5*time.Second)), coretest.Sourced(-3000, coretest.At(10*time.Second))
	p.tick(10 * time.Second)
	if c, ok := p.w.Ceiling(); len(p.w.Samples) != 0 || !ok || c != 6000 {
		t.Fatalf("at 10 s, the load last measured before the site: samples %+v, ceiling %v %v; want none, awaiting at 6000 W",
			p.w.Samples, c, ok)
	}
	// It stopped on its own just after its reading: its reading at 15 s
	// shows 0 W, so the site's 3000 W of export was all the surplus.
	p.draw = coretest.Sourced(0, coretest.At(15*time.Second))
	p.tick(15 * time.Second)
	if s, ok := p.sample(10 * time.Second); !ok || s.W != 3000 || len(p.w.Awaiting) != 0 {
		t.Fatalf("the load stopped between its reading and the site's: %+v, awaiting %+v; want 3000 W", p.w.Samples, p.w.Awaiting)
	}
	// It starts drawing 3000 W on its own just after the site measurement at
	// 20 s: net of that later reading the site's export would look like
	// 6000 W of surplus, where there are 3000 W.
	p.grid = coretest.Sourced(-3000, coretest.At(20*time.Second))
	p.tick(20 * time.Second)
	p.draw = coretest.Sourced(3000, coretest.At(25*time.Second))
	p.tick(25 * time.Second)
	if s, ok := p.sample(20 * time.Second); !ok || s.W != 3000 {
		t.Fatalf("the load started between the site's reading and its own: %+v; want 3000 W", p.w.Samples)
	}
	// Measured at the same instant, they pair at once.
	p.grid, p.draw = coretest.Sourced(-1000, coretest.At(30*time.Second)), coretest.Sourced(3000, coretest.At(30*time.Second))
	p.tick(30 * time.Second)
	if s, ok := p.sample(30 * time.Second); !ok || s.W != 4000 {
		t.Fatalf("measured together: %+v; want 4000 W at once", p.w.Samples)
	}
	// The load's reading arrives after the site's but before the tick: the
	// draw just before is the one an earlier tick saw, 3000 W at 30 s.
	p.grid, p.draw = coretest.Sourced(-1000, coretest.At(40*time.Second)), coretest.Sourced(500, coretest.At(42*time.Second))
	p.tick(45 * time.Second)
	if s, ok := p.sample(40 * time.Second); !ok || s.W != 1500 {
		t.Fatalf("the load's reading newer than the site's at the tick: %+v; want 1500 W, net of the lower 500 W", p.w.Samples)
	}
	// A slower load meter: site measurements at 50, 55 and 60 s, the load
	// measured at 42 and then at 63 s. They wait, past the 12 s gap bound
	// since the last sample, and its reading at 63 s pairs them all.
	for _, d := range []time.Duration{50, 55, 60} {
		p.grid = coretest.Sourced(-1000, coretest.At(d*time.Second))
		p.tick(d * time.Second)
	}
	if len(p.w.Awaiting) != 3 || len(p.w.Samples) == 0 {
		t.Fatalf("a slow load meter: %d awaiting, %d samples; want 3 awaiting, earlier samples kept", len(p.w.Awaiting), len(p.w.Samples))
	}
	p.draw = coretest.Sourced(2000, coretest.At(63*time.Second))
	p.tick(65 * time.Second)
	for _, d := range []time.Duration{50, 55, 60} {
		if s, ok := p.sample(d * time.Second); !ok || s.W != 1500 {
			t.Errorf("site measurement at %d s once the load was measured at 63 s: %+v, ok %v; want 1500 W", d, s, ok)
		}
	}
	if got := p.w.SustainedFor(p.cfg, func(Sample) bool { return true }); got != 50*time.Second {
		t.Errorf("sustained %s, want 50 s: the samples at 10 s to 60 s, unbroken by the wait", got)
	}
}

// SOL-CORE-RAISE-AND-START.C3: a site measurement first seen on the same
// tick as a newer load reading pairs at once with the load at the lower of
// that reading and the one an earlier tick saw, here the earlier one. The
// load draws nothing at 30 s; the site exports 1000 W at 40 s; the load
// starts on its own and reads 3000 W at 42 s, before the tick at 45 s. The
// surplus at 40 s was 1000 W: net of the newer reading alone it would look
// like 4000 W.
// REQ-NO-OVERSTATED-SURPLUS-001.C4
func TestSiteMeasurementPairedOnTheTickOfAHigherLoadReading(t *testing.T) {
	p := newPairer(t)
	p.grid, p.draw = coretest.Sourced(0, coretest.At(30*time.Second)), coretest.Sourced(0, coretest.At(30*time.Second))
	p.tick(30 * time.Second)
	p.grid, p.draw = coretest.Sourced(-1000, coretest.At(40*time.Second)), coretest.Sourced(3000, coretest.At(42*time.Second))
	p.tick(45 * time.Second)
	if s, ok := p.sample(40 * time.Second); !ok || s.W != 1000 || len(p.w.Awaiting) != 0 {
		t.Fatalf("the load started between the site's reading and its own, both seen at the tick: %+v, awaiting %+v; "+
			"want 1000 W, net of the lower 0 W", p.w.Samples, p.w.Awaiting)
	}
}

// SOL-CORE-RAISE-AND-START.C3: where the load's draw just before or just
// after a site measurement is missing, the sample counts the draw at its
// lowest, the lower bound of its plausible range: one still awaiting when the load's draw goes stale
// becomes a sample so counted, and so does one whose load was first measured
// after it, or whose load reading before it had gone stale by then. A load
// reading that arrives later pairs none of them again. A site measurement
// first seen mid-change stays mid-change when paired, whatever the load's
// state says by then.
// REQ-NO-OVERSTATED-SURPLUS-001.C2, REQ-NO-OVERSTATED-SURPLUS-001.C4
func TestMissingDrawCountsAtItsLowest(t *testing.T) {
	p := newPairer(t)
	p.cfg.MaxGap = time.Minute
	for d := time.Duration(0); d <= 20; d += 5 {
		p.grid, p.draw = coretest.Sourced(-3000, coretest.At(d*time.Second)), coretest.Sourced(1000, coretest.At(d*time.Second))
		p.tick(d * time.Second)
	}
	p.grid = coretest.Sourced(-3000, coretest.At(25*time.Second)) // the load's meter falls silent
	p.tick(25 * time.Second)
	if c, ok := p.w.Ceiling(); len(p.w.Awaiting) != 1 || len(p.w.Samples) != 5 || !ok || c != 4000 {
		t.Fatalf("setup: %d awaiting (ceiling %v), %d samples", len(p.w.Awaiting), c, len(p.w.Samples))
	}
	p.tick(50 * time.Second) // the reading at 20 s is stale
	if s, ok := p.sample(25 * time.Second); !ok || s.W != 3000+lowW || len(p.w.Awaiting) != 0 || len(p.w.Samples) != 6 {
		t.Fatalf("the draw stale while a site measurement awaited it: %+v, awaiting %+v; want it a sample of %v W, the draw at its lowest",
			p.w.Samples, p.w.Awaiting, 3000+lowW)
	}
	p.draw = coretest.Sourced(1000, coretest.At(55*time.Second))
	p.tick(55 * time.Second)
	if s, _ := p.sample(25 * time.Second); s.W != 3000+lowW || len(p.w.Samples) != 6 {
		t.Fatalf("the draw measured again: %+v; want the site measurement at 25 s unchanged", p.w.Samples)
	}

	// The load's first reading ever arrives after the site measurement, and
	// the first tick sees both.
	p = newPairer(t)
	p.grid, p.draw = coretest.Sourced(-3000, coretest.At(0)), coretest.Sourced(1000, coretest.At(3*time.Second))
	p.tick(5 * time.Second)
	if s, ok := p.sample(0); !ok || s.W != 3000+lowW || len(p.w.Awaiting) != 0 {
		t.Fatalf("no load reading before the site measurement: %+v, awaiting %+v; want a sample of %v W", p.w.Samples, p.w.Awaiting, 3000+lowW)
	}
	// The load's reading before the site measurement had gone stale by then,
	// though a tick saw it fresh and the reading after it is fresh. The site
	// measurement before, at 25 s, is paired at the lower of its readings.
	p = newPairer(t)
	p.draw, p.grid = coretest.Sourced(1000, coretest.At(0)), coretest.Sourced(-3000, coretest.At(25*time.Second))
	p.tick(25 * time.Second)
	p.grid, p.draw = coretest.Sourced(-3000, coretest.At(32*time.Second)), coretest.Sourced(2000, coretest.At(33*time.Second))
	p.tick(35 * time.Second)
	s25, ok25 := p.sample(25 * time.Second)
	s32, ok32 := p.sample(32 * time.Second)
	if !ok25 || s25.W != 4000 || !ok32 || s32.W != 3000+lowW || len(p.w.Awaiting) != 0 {
		t.Fatalf("the load's reading before the site measurement stale at it: %+v; want 4000 W at 25 s and %v W at 32 s", p.w.Samples, 3000+lowW)
	}

	// First seen mid-change, paired once the load has responded.
	p = newPairer(t)
	p.draw, p.grid = coretest.Sourced(0, coretest.At(5*time.Second)), coretest.Sourced(-3000, coretest.At(10*time.Second))
	p.mid = midChange(true)
	p.tick(10 * time.Second)
	p.mid = midChange(false)
	p.draw = coretest.Sourced(0, coretest.At(15*time.Second))
	p.tick(15 * time.Second)
	if s, ok := p.sample(10 * time.Second); !ok || !s.MidChange || s.Mean != s.W {
		t.Errorf("paired after the load responded: %+v; want it mid-change", p.w.Samples)
	}
}

// SOL-CORE-RAISE-AND-START.C1, .C2, .C3: the window's evidence holds one
// unbroken run: stale site data empties the window, a gap longer than the
// bound between samples (or since the last) leaves everything before it out
// of the evidence, and a site measurement with the draw unmeasured adds a
// sample, counting the draw at its lowest, and keeps everything before it.
// Samples older than the keep time go, except the newest of them, and the
// window never shares storage with the one it came from.
// SOL-CORE-CUTS-CAPS-HOLDS.C1: past such a gap, while the site measurement
// is still fresh, the window still holds its entry, the load's draw at it.
// REQ-SUSTAINED-SURPLUS-001.C1, REQ-SUSTAINED-SURPLUS-001.C2
func TestWindowFollowsTheRun(t *testing.T) {
	cfg := Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second, Smooth: 30 * time.Second}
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
	if ev := gap.Evidence(); len(ev.Samples) != 1 || ev.Samples[0].At != coretest.At(28*time.Second) {
		t.Errorf("after a 13 s gap: evidence %+v, want only the new sample", ev.Samples)
	}
	r = at15
	quiet := windowStep(cfg, &r, w, 3000, 15*time.Second, 28*time.Second, false, time.Minute) // no new reading, 13 s on
	if quiet = windowStep(cfg, &r, quiet, 3000, 15*time.Second, 30*time.Second, false, time.Minute); len(quiet.Evidence().Samples) != 0 {
		t.Errorf("13 s with no new reading kept %d samples as evidence, or the old reading came back", len(quiet.Evidence().Samples))
	}
	if x, ok := quiet.At(coretest.At(15 * time.Second)); !ok || x.W != 3000 || len(quiet.Samples) != 4 {
		t.Errorf("13 s with no new reading, the 15 s site measurement still fresh: entry %+v (found %v), %d samples; want it held",
			x, ok, len(quiet.Samples))
	}
	// The load's draw unmeasured: a new site measurement is a sample at once,
	// the draw counted at its lowest, and the earlier ones stay
	// (SOL-CORE-RAISE-AND-START.C3).
	r = at15
	in := Inputs{Grid: coretest.Sourced(-3000, coretest.At(20*time.Second))}
	r = NextRun(cfg, r, in, coretest.At(20*time.Second))
	unmeasured := NextWindow(cfg, w, r, in, Reading{}, coretest.Cfg.Load.Draw, midChange(false), time.Minute, coretest.At(20*time.Second))
	if n := len(unmeasured.Samples); n != 5 || unmeasured.Samples[n-1].W != 3000+lowW || !r.Active() {
		t.Errorf("a site measurement with the draw unmeasured: %+v (run %+v), want 5 samples, the last of %v W", unmeasured.Samples, r, 3000+lowW)
	}
	var long Window
	run = Run{}
	for i := range 40 {
		d := time.Duration(i) * 5 * time.Second
		long = windowStep(cfg, &run, long, 3000, d, d, false, time.Minute)
	}
	if first := long.Samples[0].At; first != coretest.At(135*time.Second) || len(long.Samples) != 13 {
		t.Errorf("keep 1 min at 195 s: %d samples from %s, want 13 from 135 s", len(long.Samples), first.Sub(coretest.T0))
	}
	next := windowStep(cfg, &run, long, 1000, 200*time.Second, 200*time.Second, false, time.Minute)
	if long.Samples[len(long.Samples)-1].At == next.Samples[len(next.Samples)-1].At ||
		&long.Samples[0] == &next.Samples[0] {
		t.Error("the next window shares storage with the previous one")
	}
}

// SOL-CORE-RAISE-AND-START.C3: an unmeasured load draw counts at the lower
// bound of the draw's plausible range, and never above zero: a range whose
// lower bound is zero or above (or not a number) counts it at zero, so no
// configuration makes an unmeasured load add to surplus.
// REQ-NO-OVERSTATED-SURPLUS-001.C4
func TestUnmeasuredDrawNeverCountsAboveZero(t *testing.T) {
	cfg := Config{Grid: coretest.Cfg.Site.Grid, MaxGap: 12 * time.Second, Smooth: 30 * time.Second}
	for _, c := range []struct {
		min, wantW float64
	}{{-50, 2950}, {-200, 2800}, {0, 3000}, {100, 3000}, {math.NaN(), 3000}} {
		b := coretest.Cfg.Load.Draw
		b.Min = c.min
		in := Inputs{Grid: coretest.Sourced(-3000, coretest.At(0))}
		run := NextRun(cfg, Run{}, in, coretest.At(0))
		w := NextWindow(cfg, Window{}, run, in, Reading{}, b, midChange(false), time.Minute, coretest.At(0))
		if len(w.Samples) != 1 || w.Samples[0].W != c.wantW {
			t.Errorf("draw range from %v W: %+v, want one sample of %v W", c.min, w.Samples, c.wantW)
		}
	}
}

// SOL-CORE-CUTS-CAPS-HOLDS.C4: the import a load caused is the import up to
// its draw; the part its guaranteed draw needed beyond the surplus is
// intended, and the rest unintended, over the span given.
// DEF-LOAD-CAUSED-IMPORT
func TestLoadCausedImportSplitsIntendedFromUnintended(t *testing.T) {
	for _, c := range []struct {
		name                         string
		gridW, drawW, guaranteedW    float64
		span                         time.Duration
		wantIntended, wantUnintended float64
	}{
		{"surplus only, importing 400 W", 400, 1400, 0, time.Hour, 0, 400},
		{"house load importing more than the load draws", 3000, 1400, 0, time.Hour, 0, 1400},
		{"exporting", -200, 1400, 0, time.Hour, 0, 0},
		{"guaranteed draw below the draw", 900, 1400, 800, time.Hour, 300, 600},
		{"guaranteed draw covering the draw", 900, 1400, 2000, time.Hour, 900, 0},
		{"guaranteed draw covered by surplus", 200, 1400, 800, time.Hour, 0, 200},
		{"over 5 s", 400, 1400, 0, 5 * time.Second, 0, 400 * 5.0 / 3600},
		{"no span", 400, 1400, 0, 0, 0, 0},
		{"non-numeric", math.NaN(), 1400, 0, time.Hour, 0, 0},
	} {
		in, un := LoadCausedImport(c.gridW, c.drawW, c.guaranteedW, c.span)
		if math.Abs(in-c.wantIntended) > 1e-9 || math.Abs(un-c.wantUnintended) > 1e-9 {
			t.Errorf("%s: intended %v Wh, unintended %v Wh; want %v, %v", c.name, in, un, c.wantIntended, c.wantUnintended)
		}
	}
}

// midChange is the load's commands as a window built with no command record
// sees them: every site measurement mid-change, or none.
func midChange(mid bool) func(time.Time) Commands {
	return func(time.Time) Commands { return Commands{MidChange: mid} }
}

// surplus is what the window makes of one site measurement and a measurement
// of the load's draw taken with it: the sample's W, valid while both are
// fresh, beside the fresh grid reading.
type surplus struct {
	W                           float64
	Valid, GridFresh, DrawFresh bool
	GridW                       float64
}

// netSurplus pairs a grid reading with a reading of the load's draw through
// the run and the window alone, the one place they are combined, with no
// command record: the sample for that site measurement on a fresh window.
func netSurplus(cfg Config, in Inputs, draw Reading, drawB Bounds, now time.Time) surplus {
	s := surplus{GridFresh: cfg.Fresh(in, now), DrawFresh: drawB.Fresh(draw, now)}
	if !s.GridFresh {
		return s
	}
	s.GridW = in.Grid.Value
	w := NextWindow(cfg, Window{}, NextRun(cfg, Run{}, in, now), in, draw, drawB, midChange(false), time.Minute, now)
	if x, ok := w.At(in.Grid.Received); ok && s.DrawFresh {
		s.W, s.Valid = x.W, true
	}
	return s
}

// SOL-CORE-CUTS-CAPS-HOLDS.C1, .C4: the range a sample holds spans the load's
// measurements either side of the site measurement. Outside any change they
// are taken as they are: a load measured at 1700 W either side on a 2000 W
// command is counted at 1700 W at both ends, so a load that steadily draws
// less than its command is counted at what it draws. The commands in force
// over the response time before the site measurement raise the high end only
// where no fresh measurement follows it, or it was taken mid-change, since
// the load may still be drawing a command it has not finished following:
// mid-change, the same load spans 1700 W to 2000 W, and a site measurement
// awaiting the load's next measurement spans its measurement before and the
// commands; with the draw gone stale before that measurement came, the low
// end is the lowest plausible draw and the high end still the commands. The
// low end, the surplus a start or rise reads, never comes from a command.
// Commands that bound nothing leave the measurements alone.
// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY
func TestRangeSpansTheMeasurementsAndTheCommands(t *testing.T) {
	for _, c := range []struct {
		name   string
		cmd    Commands
		awaitW float64
		want   Range
	}{
		{"no change, its 2000 W command in force", Commands{HighW: 2000}, 2000, Range{LowW: 1700, HighW: 1700}},
		{"mid-change, its 2000 W command in force", Commands{MidChange: true, HighW: 2000}, 2000, Range{LowW: 1700, HighW: 2000}},
		{"mid-change, a command below its draw", Commands{MidChange: true, HighW: 1500}, 1700, Range{LowW: 1700, HighW: 1700}},
		{"no command in force", Commands{}, 1700, Range{LowW: 1700, HighW: 1700}},
	} {
		p := newPairer(t)
		p.mid = func(time.Time) Commands { return c.cmd }
		p.grid, p.draw = coretest.Sourced(-1000, coretest.At(10*time.Second)), coretest.Sourced(1700, coretest.At(5*time.Second))
		p.tick(10 * time.Second)
		if a, ok := p.w.At(coretest.At(10 * time.Second)); !ok || a.Draw != (Range{LowW: 1700, HighW: c.awaitW}) || a.W != 2700 {
			t.Errorf("%s, awaiting: %+v, ok %v; want %v W to %v W, 2700 W", c.name, a, ok, 1700, c.awaitW)
		}
		p.draw = coretest.Sourced(1700, coretest.At(15*time.Second))
		p.tick(15 * time.Second)
		if s, ok := p.sample(10 * time.Second); !ok || s.Draw != c.want || s.W != 2700 {
			t.Errorf("%s, paired: %+v, ok %v; want %+v, 2700 W", c.name, s, ok, c.want)
		}
	}
	t.Run("no measurement after it", func(t *testing.T) {
		p := newPairer(t)
		p.mid = func(time.Time) Commands { return Commands{HighW: 2000} }
		p.draw = coretest.Sourced(1700, coretest.At(5*time.Second))
		for _, d := range []time.Duration{10 * time.Second, 20 * time.Second, 30 * time.Second, 35 * time.Second} {
			p.grid = coretest.Sourced(-1000, coretest.At(d))
			p.tick(d)
		}
		if s, ok := p.sample(10 * time.Second); !ok || s.Draw != (Range{LowW: lowW, HighW: 2000}) {
			t.Errorf("the draw stale before its next measurement: %+v, ok %v; want %v W to 2000 W", s, ok, lowW)
		}
	})
}

// SOL-CORE-CUTS-CAPS-HOLDS.C1: a load draws at most its command, so a
// measurement of its draw taken after a reduction made after the site
// measurement narrows the range's high end only where it is below the
// reduced command by more than the tolerance; otherwise the high end keeps
// the commands, as if no measurement followed. A measurement taken before
// the reduction, or after a raise, narrows it as any other. The low end is
// the lower of the measurements either way.
// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY
func TestMeasurementAfterAReductionNarrowsOnlyBelowIt(t *testing.T) {
	for _, c := range []struct {
		name  string
		later []Command
		drawW float64
		want  Range
	}{
		{"at the 2900 W reduced command", []Command{{coretest.At(12 * time.Second), 2900}}, 2900, Range{LowW: 2800, HighW: 3500}},
		{"within the tolerance below it", []Command{{coretest.At(12 * time.Second), 2900}}, 2700, Range{LowW: 2700, HighW: 3500}},
		{"below it by more than the tolerance", []Command{{coretest.At(12 * time.Second), 2900}}, 2500, Range{LowW: 2500, HighW: 2800}},
		{"taken before the reduction", []Command{{coretest.At(16 * time.Second), 2900}}, 2900, Range{LowW: 2800, HighW: 2900}},
		{"after a raise", []Command{{coretest.At(12 * time.Second), 4000}}, 3000, Range{LowW: 2800, HighW: 3000}},
		{"after a raise, then a reduction", []Command{{coretest.At(11 * time.Second), 4000}, {coretest.At(12 * time.Second), 3000}}, 3000,
			Range{LowW: 2800, HighW: 3500}},
	} {
		p := newPairer(t)
		p.mid = func(time.Time) Commands { return Commands{HighW: 3500, Later: c.later, ToleranceW: 300} }
		p.grid, p.draw = coretest.Sourced(500, coretest.At(10*time.Second)), coretest.Sourced(2800, coretest.At(5*time.Second))
		p.tick(10 * time.Second)
		p.draw = coretest.Sourced(c.drawW, coretest.At(15*time.Second))
		p.tick(15 * time.Second)
		if s, ok := p.sample(10 * time.Second); !ok || s.Draw != c.want || s.GridW != 500 {
			t.Errorf("%s: %+v, ok %v; want %+v from the 500 W grid reading", c.name, s, ok, c.want)
		}
	}
}

// SOL-MAINT-CUT-SEES-REDUCED-DRAW.C1: a load cut from 4485 W to 3335 W at
// 0 s, its response time ending at 10 s, still reads 4485 W at 5 s. For the
// site measurement at 10.8 s that reading counts at the high end at no more
// than the 3335 W command plus its usual excess (none here), whether the
// site measurement awaits the load's next measurement, is paired with one at
// the same tick, or is left unpaired when the draw goes stale. A measurement
// after the site measurement is counted as before: a load that ignored the
// cut and still reads 4485 W at 15 s is counted at 4485 W.
// SOL-MAINT-CUT-SEES-REDUCED-DRAW.C2: the low end is unchanged, the
// measurement as read (4485 W while awaiting, so its surplus too); a reading
// taken after the response time ended, or with the excess not known (no
// Settled), counts as it is; and a reading taken while a rise takes effect
// is never counted lower at the low end than the measurements allow.
// SOL-CORE-CUTS-CAPS-HOLDS.C1
// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY
func TestPreChangeMeasurementCappedOnceTheResponseTimeHasPassed(t *testing.T) {
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	cut := Commands{HighW: 3335, Settled: coretest.At(10 * time.Second), CapW: 3335}
	for _, c := range []struct {
		name            string
		cmd             Commands
		beforeW         float64
		beforeAt        time.Duration
		await           Range
		afterW          float64 // the load's next reading at 15 s; NaN: the draw goes stale
		paired          Range
		pairedLowIsLowW bool
	}{
		{"followed the cut", cut, 4485, 5 * time.Second, Range{LowW: 4485, HighW: 3335}, 3335, Range{LowW: 3335, HighW: 3335}, false},
		{"ignored the cut", cut, 4485, 5 * time.Second, Range{LowW: 4485, HighW: 3335}, 4485, Range{LowW: 4485, HighW: 4485}, false},
		{"the draw went stale", cut, 4485, 5 * time.Second, Range{LowW: 4485, HighW: 3335}, math.NaN(), Range{HighW: 3335}, true},
		{"read just before the change", cut, 4485, -ms(500), Range{LowW: 4485, HighW: 3335}, 3335, Range{LowW: 3335, HighW: 3335}, false},
		{"read at the end of the response time", cut, 4485, 10 * time.Second, Range{LowW: 4485, HighW: 3335}, 3335, Range{LowW: 3335, HighW: 3335}, false},
		{"read after the response time", cut, 4485, ms(10500), Range{LowW: 4485, HighW: 4485}, 3335, Range{LowW: 3335, HighW: 4485}, false},
		{"excess not known", Commands{HighW: 3335}, 4485, 5 * time.Second, Range{LowW: 4485, HighW: 4485}, 3335, Range{LowW: 3335, HighW: 4485}, false},
		{"a usual 200 W excess", Commands{HighW: 3335, Settled: coretest.At(10 * time.Second), CapW: 3535}, 4485, 5 * time.Second,
			Range{LowW: 4485, HighW: 3535}, 3535, Range{LowW: 3535, HighW: 3535}, false},
		{"a rise taking effect", Commands{HighW: 3000, Settled: coretest.At(10 * time.Second), CapW: 3000}, 2000, 5 * time.Second,
			Range{LowW: 2000, HighW: 3000}, 3000, Range{LowW: 2000, HighW: 3000}, false},
	} {
		p := newPairer(t)
		p.mid = func(time.Time) Commands { return c.cmd }
		p.grid, p.draw = coretest.Sourced(1000, coretest.At(ms(10800))), coretest.Sourced(c.beforeW, coretest.At(c.beforeAt))
		p.tick(ms(10800))
		if a, ok := p.w.At(coretest.At(ms(10800))); !ok || a.Draw != c.await || a.W != c.beforeW-1000 {
			t.Errorf("%s, awaiting: %+v, ok %v; want %+v, %v W", c.name, a, ok, c.await, c.beforeW-1000)
		}
		if math.IsNaN(c.afterW) {
			p.tick(40 * time.Second)
		} else {
			p.draw = coretest.Sourced(c.afterW, coretest.At(15*time.Second))
			p.tick(15 * time.Second)
		}
		want := c.paired
		if c.pairedLowIsLowW {
			want.LowW = lowW
		}
		if s, ok := p.sample(ms(10800)); !ok || s.Draw != want {
			t.Errorf("%s, paired: %+v, ok %v; want %+v", c.name, s, ok, want)
		}
	}
	t.Run("paired on the tick it is first seen", func(t *testing.T) {
		p := newPairer(t)
		p.mid = func(time.Time) Commands { return cut }
		p.grid, p.draw = coretest.Sourced(-500, coretest.At(5*time.Second)), coretest.Sourced(4485, coretest.At(5*time.Second))
		p.tick(5 * time.Second)
		p.grid, p.draw = coretest.Sourced(1000, coretest.At(ms(10800))), coretest.Sourced(3335, coretest.At(12*time.Second))
		p.tick(12 * time.Second)
		if s, ok := p.sample(ms(10800)); !ok || s.Draw != (Range{LowW: 3335, HighW: 3335}) {
			t.Errorf("%+v, ok %v; want 3335 W at both ends", s, ok)
		}
	})
}
