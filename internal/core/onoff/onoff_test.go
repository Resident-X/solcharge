package onoff

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/site"
)

var t0 = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

func testConfig() Config {
	return Config{Site: site.Config{MaxGap: 12 * time.Second, Smooth: 30 * time.Second}, OnW: 2000, DeclaredW: 2000,
		StartTime: 2 * time.Minute, ExportMarginW: 100, ToleranceW: 300, ResponseTime: 10 * time.Second,
		LearnRuns: 3, LearnTolerance: 0.1, HardLimitW: 3000}
}

// run is one run of the load at drawW: commanded on from `from` for d, its
// meter read every 10 s, then commanded off at the end. It returns the state
// after the first observation that sees the command off.
func run(cfg Config, s State, from time.Time, d time.Duration, drawW float64) State {
	for at := time.Duration(0); at <= d; at += 10 * time.Second {
		now := from.Add(at)
		s = s.Observe(cfg, cfg.OnW, site.Reading{Value: drawW, Received: now}, true, true, now)
	}
	end := from.Add(d + 10*time.Second)
	return s.Observe(cfg, 0, site.Reading{Value: 0, Received: end}, true, false, end)
}

// REQ-DISCRETE-ON-DRAW-001.C2: the expected on draw converges on the real one
// once the configured number of runs agree within the tolerance: one run short
// leaves the declared draw (near-miss), the run at the count learns it
// (boundary), and it is learned below and above the declared draw alike.
func TestLearnsOnlyOnceTheConfiguredRunsAgree(t *testing.T) {
	cfg := testConfig()
	for _, drawW := range []float64{1500, 2600} {
		var s State
		at := t0
		for i := 1; i <= cfg.LearnRuns; i++ {
			s = run(cfg, s, at, 2*time.Minute, drawW)
			at = at.Add(10 * time.Minute)
			if want := i == cfg.LearnRuns; (s.Learned > 0) != want {
				t.Fatalf("draw %v W: after %d runs the learned draw is %v, learned = %v, want %v", drawW, i, s.Learned, s.Learned > 0, want)
			}
		}
		if math.Abs(s.Learned-drawW) > 1e-9 || cfg.Expected(s) != drawW {
			t.Errorf("draw %v W: learned %v, expected %v", drawW, s.Learned, cfg.Expected(s))
		}
	}
	if got := cfg.Expected(State{}); got != cfg.DeclaredW {
		t.Errorf("a load that has not run is judged at %v W, want the declared %v W", got, cfg.DeclaredW)
	}
}

// REQ-DISCRETE-ON-DRAW-001.C2: runs that do not agree within the tolerance
// learn nothing: the runs the tolerance just admits do, a watt further apart
// do not (boundary and near-miss).
func TestRunsLearnOnlyWithinTheTolerance(t *testing.T) {
	cfg := testConfig()
	cfg.LearnRuns = 2
	// Two runs a and b agree when b-a <= tolerance * their mean.
	// 1900 W and 2100 W differ by 200 W, a tenth of their mean of 2000 W.
	a, b := 1900.0, 2100.0
	for _, c := range []struct {
		name  string
		b     float64
		learn bool
	}{{"boundary: exactly the tolerance", b, true}, {"near-miss: a watt further", b + 1, false}, {"positive: equal", a, true}} {
		s := run(cfg, State{}, t0, 2*time.Minute, a)
		s = run(cfg, s, t0.Add(10*time.Minute), 2*time.Minute, c.b)
		if (s.Learned > 0) != c.learn {
			t.Errorf("%s: runs %v and %v W learned %v, want learned = %v", c.name, a, c.b, s.Learned, c.learn)
		}
	}
}

// REQ-DISCRETE-ON-DRAW-001.C2: a stretch of the load running with no settled
// measurement of its draw, or showing it not drawing, is no run, and a learned
// draw stays once learned while later runs disagree.
func TestARunNeedsASettledMeasurementOfItsDraw(t *testing.T) {
	cfg := testConfig()
	cfg.LearnRuns = 1
	// Short of the response time: nothing settled.
	if s := run(cfg, State{}, t0, cfg.ResponseTime, 1500); s.Learned != 0 {
		t.Errorf("a run that ended inside the response time learned %v W", s.Learned)
	}
	// Not drawing (at or under the tolerance).
	if s := run(cfg, State{}, t0, time.Minute, cfg.ToleranceW); s.Learned != 0 {
		t.Errorf("a run showing no more than the tolerance learned %v W", s.Learned)
	}
	if s := run(cfg, State{}, t0, time.Minute, cfg.ToleranceW+1); s.Learned == 0 {
		t.Errorf("a run showing a watt over the tolerance learned nothing")
	}
	s := run(cfg, State{}, t0, time.Minute, 1500)
	s = run(cfg, s, t0.Add(10*time.Minute), time.Minute, 1900)
	if s.Learned != 1900 {
		t.Errorf("with one run to agree, the latest run's draw is learned: got %v W, want 1900 W", s.Learned)
	}
}

// REQ-DISCRETE-ON-DRAW-001.C2, DEC-STATE-IN-ONE-ATOMIC-FILE: the learned draw
// and the runs it is judged from survive a restart; what is not a positive
// number is dropped, and no more runs than the configured number are kept.
func TestLearnedDrawSurvivesARestart(t *testing.T) {
	cfg := testConfig()
	var s State
	for i := 0; i < cfg.LearnRuns; i++ {
		s = run(cfg, s, t0.Add(time.Duration(i)*10*time.Minute), 2*time.Minute, 1500)
	}
	back := Restore(s.Save(), cfg)
	if back.Learned != s.Learned || cfg.Expected(back) != 1500 || len(back.Runs) != len(s.Runs) {
		t.Errorf("restored %+v from %+v", back, s)
	}
	bad := Restore(Saved{Learned: math.NaN(), Runs: []float64{-1, 0, 1500, 1600, 1700, 1800, 1900}}, cfg)
	if bad.Learned != 0 || len(bad.Runs) != cfg.LearnRuns {
		t.Errorf("restored %+v from a record with no usable learned draw and more runs than counted", bad)
	}
}

// DEC-LEARNED-ON-DRAW-JUDGES-START-BOTH-WAYS: the start judgement reads the
// state's learned draw, else the one the configuration knows of, else the
// declared one.
func TestExpectedDrawPrecedence(t *testing.T) {
	cfg := testConfig()
	if got := cfg.Expected(State{}); got != 2000 {
		t.Errorf("nothing learned: %v", got)
	}
	cfg.LearnedW = 1700
	if got := cfg.Expected(State{}); got != 1700 {
		t.Errorf("the configuration's learned draw: %v", got)
	}
	if got := cfg.Expected(State{Learned: 1600}); got != 1600 {
		t.Errorf("the state's learned draw: %v", got)
	}
}

func limitedConfig() Config {
	cfg := testConfig()
	cfg.HardLimitW = 2500
	return cfg
}

// DEF-HARD-LIMIT, DEC-LEARNED-ON-DRAW-JUDGES-START-BOTH-WAYS: a saved learned
// draw above the configured hard limit is dropped on restore, so the start
// threshold is the declared draw and the next save heals the record; one
// under the limit (near-miss) and one at it (boundary) are kept.
func TestRestoreDropsASavedLearnedDrawAboveTheHardLimit(t *testing.T) {
	cfg := limitedConfig()
	for _, c := range []struct {
		name string
		w    float64
		want float64
	}{
		{"above the limit", 2501, 2000},
		{"just under the limit", 2499, 2499},
		{"at the limit", 2500, 2500},
	} {
		s := Restore(Saved{Learned: c.w, Runs: []float64{c.w}}, cfg)
		if got := cfg.Expected(s); got != c.want {
			t.Errorf("%s: start threshold %v W, want %v W", c.name, got, c.want)
		}
		if healed := c.w > 2500; healed && (s.Learned != 0 || s.Save().Learned != 0) {
			t.Errorf("%s: restored learned %v, the record is not healed", c.name, s.Learned)
		}
	}
	// The expected draw also passes over a learned draw the limit does not
	// admit, whatever way it reached the state or the configuration.
	cfg.LearnedW = 2600
	if got := cfg.Expected(State{Learned: 2700}); got != 2000 {
		t.Errorf("learned draws above the limit: expected %v W, want the declared 2000 W", got)
	}
}

// DEF-HARD-LIMIT, REQ-DISCRETE-ON-DRAW-001.C2: runs that agree on a draw above
// the configured hard limit learn nothing; at the limit and just under it the
// draw is learned.
func TestLearnedRunAverageAboveTheHardLimitIsNotAdopted(t *testing.T) {
	for _, c := range []struct {
		name string
		w    float64
		want float64
	}{
		{"above the limit", 2600, 0},
		{"just under the limit", 2499, 2499},
		{"at the limit", 2500, 2500},
	} {
		cfg := limitedConfig()
		var s State
		for i := 0; i < cfg.LearnRuns; i++ {
			s = run(cfg, s, t0.Add(time.Duration(i)*10*time.Minute), 2*time.Minute, c.w)
		}
		if s.Learned != c.want {
			t.Errorf("%s: learned %v W, want %v W", c.name, s.Learned, c.want)
		}
	}
}

// DEF-HARD-LIMIT: with no hard limit given, the declared on draw is the bound,
// so a learned draw above it is never admitted: one watt under and at the
// declared draw are (near-miss, boundary), one watt over is not.
func TestAdmitsBoundsAtTheDeclaredDrawWhereNoHardLimitIsGiven(t *testing.T) {
	cfg := testConfig()
	cfg.HardLimitW = 0
	for _, c := range []struct {
		w    float64
		want bool
	}{{cfg.DeclaredW - 1, true}, {cfg.DeclaredW, true}, {cfg.DeclaredW + 1, false}} {
		if got := cfg.Admits(c.w); got != c.want {
			t.Errorf("learned %v W against a declared %v W with no hard limit: admitted = %v, want %v", c.w, cfg.DeclaredW, got, c.want)
		}
	}
}

// OBL-OBJECTIVE-001.C5, DEC-LEARNED-ON-DRAW-JUDGES-START-BOTH-WAYS: the surplus
// an off on/off load is reserved is what its start judges, on the draw the
// controller expects, learned or declared, never the declared one alone:
// surplus at the need starts it and one watt less does not.
func TestStartNeedFollowsTheLearnedDrawNotTheDeclaredOne(t *testing.T) {
	cfg := testConfig()
	cfg.Site.Grid.MaxAge = time.Minute
	for _, learnedW := range []float64{0, 1500, 2600} {
		s := State{Learned: learnedW}
		want := cfg.Expected(s)
		need := cfg.StartNeedW(s, 0)
		if need != want+cfg.ExportMarginW {
			t.Errorf("learned %v W: need %v W, want the expected draw %v W and the margin", learnedW, need, want)
		}
		startsOn := func(surplusW float64) bool {
			var w site.Window
			for i := range 30 {
				w.Samples = append(w.Samples, site.Sample{At: t0.Add(time.Duration(i) * 5 * time.Second), W: surplusW, Mean: surplusW})
			}
			on, _, _ := s.Start(cfg, Inputs{Window: w, Draw: site.Reading{Received: t0.Add(150 * time.Second)}, DrawFresh: true}, 0)
			return on
		}
		if !startsOn(need) {
			t.Errorf("learned %v W: surplus %v W, the need, does not start it", learnedW, need)
		}
		if startsOn(need - 1) {
			t.Errorf("learned %v W: surplus %v W, one watt short, starts it", learnedW, need-1)
		}
	}
}

// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY, REQ-NO-OVERSTATED-SURPLUS-001.C2: a site
// measurement received at the on/off load's last change predates it; one a
// nanosecond later does not.
func TestChangedSinceHoldsAtTheChangeInstantOnly(t *testing.T) {
	cfg := testConfig()
	changed := State{}.Changed(cfg, t0, 0, cfg.OnW)
	for _, c := range []struct {
		name string
		s    State
		at   time.Duration
		want bool
	}{
		{"never commanded", State{}, 0, false},
		{"at the change", changed, 0, true},
		{"1ns after the change", changed, time.Nanosecond, false},
	} {
		if got := c.s.ChangedSince(t0.Add(c.at)); got != c.want {
			t.Errorf("%s: changed since %v, want %v", c.name, got, c.want)
		}
	}
}
