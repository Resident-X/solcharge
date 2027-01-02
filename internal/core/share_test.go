package core_test

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
)

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a reduction not yet visible
// in the reading counts only while the load can be relied on, and only for a
// reading taken before its response time had passed. A lost, faulted,
// unavailable or refusing load, or one whose draw is stale, counts for
// nothing, now or later.
func TestOnlyAReliedLoadsReductionCounts(t *testing.T) {
	cfg := coretest.Cfg
	at := coretest.At(time.Minute)
	prev := core.State{Command: core.Level(2000), Given: []core.Reduction{{At: at, W: 3000}}}
	read := func(d time.Duration, alter func(*core.Inputs)) (pending float64, counts bool) {
		in := coretest.Fresh(at.Add(d))
		in.LoadDraw.Value = 3000
		alter(&in)
		_, counts = cfg.Sheddable(in, prev, at.Add(d))
		return cfg.PendingW(in, prev, at.Add(d)), counts
	}
	response := cfg.Control.ResponseTime
	for _, c := range []struct {
		name   string
		after  time.Duration
		alter  func(*core.Inputs)
		want   float64
		counts bool
	}{
		{"positive: not yet visible", time.Second, func(*core.Inputs) {}, 1000, true},
		{"boundary: a reading at the response time", response, func(*core.Inputs) {}, 1000, true},
		{"boundary: a reading just after it", response + time.Millisecond, func(*core.Inputs) {}, 0, true},
		{"a stale draw", time.Second, func(in *core.Inputs) { in.LoadDraw.Received = at.Add(-time.Hour) }, 0, false},
		{"a fault", time.Second, func(in *core.Inputs) { in.Fault = true }, 0, false},
		{"unavailable", time.Second, func(in *core.Inputs) { in.Available = false }, 0, false},
		{"a refusal", time.Second, func(in *core.Inputs) { in.Refused = true }, 0, false},
		{"lost", time.Second, func(in *core.Inputs) { in.LastReport = time.Time{} }, 0, false},
	} {
		if got, counts := read(c.after, c.alter); got != c.want || counts != c.counts {
			t.Errorf("%s: pending %v W, counted %v; want %v W, %v", c.name, got, counts, c.want, c.counts)
		}
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a load has followed where
// its draw, measured after its response time, is down at what it was asked,
// within the tolerance or half the reduction. One that has not stays so, and
// counts for nothing, until a measurement shows it down at the command then in
// force.
func TestFollowingIsJudgedFromTheDrawAfterTheResponseTime(t *testing.T) {
	cfg := coretest.Cfg
	at := coretest.At(time.Minute)
	after := cfg.Control.ResponseTime + time.Second
	// A cut too small for half of it to reach the tolerance, and a large one.
	for _, cut := range []float64{cfg.ToleranceW(), 1000} {
		margin := math.Min(cfg.ToleranceW(), cut/2)
		asked := 3000 - cut
		prev := core.State{Command: core.Level(asked), Given: []core.Reduction{{At: at, W: 3000, ToW: asked}}}
		for _, c := range []struct {
			name   string
			when   time.Duration
			draw   float64
			missed bool
		}{
			{"positive: down at what it was asked", after, asked, false},
			{"near-miss: not before the response time", cfg.Control.ResponseTime, 3000, false},
			{"boundary: at the margin", after, asked + margin, false},
			{"boundary: one watt above it", after, asked + margin + 1, true},
		} {
			in := coretest.Fresh(at.Add(c.when))
			in.LoadDraw.Value = c.draw
			if got := cfg.NotFollowing(in, prev, at.Add(c.when)); got != c.missed {
				t.Errorf("cut %v W, %s: missed %v, want %v", cut, c.name, got, c.missed)
			}
		}
		missed := core.State{Command: core.Level(asked - 100), Missed: true, MissedMarginW: margin}
		for _, c := range []struct {
			draw   float64
			missed bool
		}{{asked - 100 + margin, false}, {asked - 100 + margin + 1, true}} {
			in := coretest.Fresh(at.Add(after))
			in.LoadDraw.Value = c.draw
			if got := cfg.NotFollowing(in, missed, at.Add(after)); got != c.missed {
				t.Errorf("cut %v W: a load drawing %v W under %v W is missed %v, want %v", cut, c.draw, asked-100, got, c.missed)
			}
		}
	}
}
