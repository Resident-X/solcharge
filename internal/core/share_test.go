package core_test

import (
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
