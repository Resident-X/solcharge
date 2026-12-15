// harness-internal test
package reqscenario_test

import (
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// every is the site meter's cadence the scenarios use.
const every = 10 * time.Second

// startedAt is when the load was first commanded above off, counted from the
// rig's epoch, and whether it ever was.
func startedAt(r *rs.Rig) (time.Duration, bool) {
	for _, c := range r.Changes() {
		if c.W > 0 {
			return c.At.Sub(r.Epoch()), true
		}
	}
	return 0, false
}

// raises are the changes that took the level above the one before them, with
// the time of the change before.
type raise struct {
	At, Prev time.Time
	W, From  float64
}

func raises(r *rs.Rig) []raise {
	var out []raise
	cs := r.Changes()
	for i := 1; i < len(cs); i++ {
		if cs[i].W > cs[i-1].W {
			out = append(out, raise{At: cs[i].At, Prev: cs[i-1].At, W: cs[i].W, From: cs[i-1].W})
		}
	}
	return out
}

// gap makes the site meter send nothing for long enough that the next
// measurement arrives g after the last one, then resumes it. It is called at
// an instant the meter has just delivered.
func gap(r *rs.Rig, g time.Duration) {
	r.SiteSilent(true)
	r.Run(g - every)
	r.SiteSilent(false)
}

// decidedStale reports whether any decision after the first measurement was
// set by stale measurements.
func decidedStale(r *rs.Rig) bool {
	for _, d := range r.Decisions() {
		if d.At.After(r.Epoch().Add(every)) && d.Binding == "stale-measurements" {
			return true
		}
	}
	return false
}

// firstStaleAfter is the time of the first decision after t set by stale
// measurements.
func firstStaleAfter(r *rs.Rig, t time.Time) (time.Time, bool) {
	for _, d := range r.Decisions() {
		if d.At.After(t) && d.Binding == "stale-measurements" {
			return d.At, true
		}
	}
	return time.Time{}, false
}
