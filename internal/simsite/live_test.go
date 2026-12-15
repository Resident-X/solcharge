package simsite_test

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// real is a real site's measurements as the site link would deliver them.
type real struct{ grid site.Reading }

func (r *real) Grid() site.Reading               { return r.grid }
func (r *real) PV() site.Reading                 { return site.Reading{Value: 1234, Received: r.grid.Received} }
func (r *real) Battery() site.Reading            { return site.Reading{} }
func (r *real) SoC() site.Reading                { return site.Reading{} }
func (r *real) BatteryThreshold() site.Threshold { return site.Threshold{Set: true, Percent: 40} }

var liveBounds = site.Bounds{MaxAge: 30 * time.Second, Min: -20000, Max: 20000}

// REQ-LIVE-SIMULATION-001.C1: on a live base the grid reading control decides on
// is the real grid power plus each simulated device's draw, carrying the real
// reading's arrival, source time and replay mark, and the real reading is still
// available apart.
func TestLiveGridIsRealPlusSimulatedDraw(t *testing.T) {
	clk := simsite.NewVirtual(t0)
	s := simsite.New(clk)
	s.SetHouse(simsite.Constant(9999)) // scripted inputs are not used on a live base
	s.SetSolar(simsite.Constant(7777))
	rl := &real{}
	s.SetLive(rl, liveBounds)
	car, heater := &device{w: 3000}, &device{w: 500}
	s.Register(car)
	s.Register(heater)
	src := t0.Add(-2 * time.Second)
	rl.grid = site.Reading{Value: -1000, Received: t0.Add(-time.Second), SourceTime: src, SourceAvailable: true}
	got := s.Grid()
	if got.Value != 2500 || !got.Received.Equal(rl.grid.Received) || !got.SourceTime.Equal(src) || got.Replayed {
		t.Errorf("combined reading %+v, want 2500 W with the real reading's arrival and source time", got)
	}
	if !liveBounds.Fresh(got, clk.Now()) {
		t.Error("a combined reading of a fresh real one is stale")
	}
	// the draw is counted as it is at the read, with no cache between reads
	car.w = 0
	if got := s.Grid().Value; got != -500 {
		t.Errorf("after the car stops the figure is %v W, want -500", got)
	}
	clk.Advance(time.Second)
	rl.grid.Received = clk.Now()
	if r := s.RealGrid(); r != rl.grid {
		t.Errorf("the real reading %+v changed from %+v", r, rl.grid)
	}
	if s.PV().Value != 1234 || s.BatteryThreshold().Percent != 40 {
		t.Error("solar and the battery threshold are not the real site's")
	}
	if !s.Live() {
		t.Error("the site does not say it is live")
	}
}

// REQ-LIVE-SIMULATION-001.C5: the combined figure is stale whenever the real
// reading is, in each way it goes stale, even where adding the simulated draw
// would bring a value back into range, and it recovers with the real reading.
func TestLiveGridIsStaleWheneverTheRealOneIs(t *testing.T) {
	clk := simsite.NewVirtual(t0)
	s := simsite.New(clk)
	rl := &real{}
	s.SetLive(rl, liveBounds)
	s.Register(&device{w: 7360})
	fresh := func() site.Reading {
		return site.Reading{Value: 100, Received: clk.Now(), SourceTime: clk.Now(), SourceAvailable: true}
	}
	for _, c := range []struct {
		name string
		real func() site.Reading
	}{
		{"missing", func() site.Reading { return site.Reading{} }},
		{"old", func() site.Reading { r := fresh(); r.Received = clk.Now().Add(-liveBounds.MaxAge); return r }},
		{"non-numeric", func() site.Reading { r := fresh(); r.Value = math.NaN(); return r }},
		{"replayed", func() site.Reading { r := fresh(); r.Replayed = true; return r }},
		// just below the minimum: the draw would bring it back into range
		{"out of range", func() site.Reading { r := fresh(); r.Value = liveBounds.Min - 100; return r }},
		{"out of range above", func() site.Reading { r := fresh(); r.Value = liveBounds.Max + 1; return r }},
	} {
		rl.grid = c.real()
		got := s.Grid()
		if liveBounds.Fresh(got, clk.Now()) {
			t.Errorf("%s real reading: the combined %+v is fresh", c.name, got)
		}
		if got.SourceAvailable && !math.IsNaN(got.Value) {
			t.Errorf("%s real reading: the combined %+v is not marked unusable", c.name, got)
		}
		if !got.Received.Equal(rl.grid.Received) {
			t.Errorf("%s real reading: arrival %v, want the real one's %v", c.name, got.Received, rl.grid.Received)
		}
	}
	rl.grid = fresh()
	if got := s.Grid(); !liveBounds.Fresh(got, clk.Now()) || got.Value != 7460 {
		t.Errorf("a fresh real reading again: %+v, want fresh 7460 W", got)
	}
	// and it ages with the real one
	clk.Advance(liveBounds.MaxAge)
	if liveBounds.Fresh(s.Grid(), clk.Now()) {
		t.Error("the combined figure is fresh after the real reading aged out")
	}
}

// REQ-LIVE-SIMULATION-001.C1: the draw is counted as it is at the read, so a draw
// that moves after the real reading arrives and before the first read is followed.
func TestLiveGridFollowsDrawMovedAfterArrival(t *testing.T) {
	clk := simsite.NewVirtual(t0)
	s := simsite.New(clk)
	rl := &real{}
	s.SetLive(rl, liveBounds)
	car := &device{w: 0}
	s.Register(car)
	rl.grid = site.Reading{Value: 200, Received: clk.Now(), SourceTime: clk.Now(), SourceAvailable: true}
	car.w = 1380 // the charger ramps after the reading arrived
	if got := s.Grid().Value; got != 1580 {
		t.Errorf("combined %v W, want 1580 following the draw", got)
	}
	car.w = 0
	if got := s.Grid().Value; got != 200 {
		t.Errorf("combined %v W, want 200 after the draw stops", got)
	}
}

// REQ-LIVE-SIMULATION-001.C5: a combined figure above the grid's range is stale
// and falls safe, even though the real reading alone is in range.
func TestLiveCombinedAboveGridRangeIsStale(t *testing.T) {
	clk := simsite.NewVirtual(t0)
	s := simsite.New(clk)
	rl := &real{}
	s.SetLive(rl, liveBounds)
	s.Register(&device{w: 7360})
	rl.grid = site.Reading{Value: liveBounds.Max - 1000, Received: clk.Now(), SourceTime: clk.Now(), SourceAvailable: true}
	if got := s.Grid(); liveBounds.Fresh(got, clk.Now()) {
		t.Errorf("combined %+v above the grid range is fresh", got)
	}
}
