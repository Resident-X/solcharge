package reqscenario_test

import (
	"math"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// supportedLevel is the level a surplus of at least w + export margin +
// hysteresis supports for a load commanded in steps.
func supportedLevel(p rs.Params, level int) float64 { return float64(level) * p.StepW }

// OBL-OBJECTIVE-001.C3: a surplus step up that persists for the full evidence
// period is taken up whole, in one change, to the highest level it supports (a
// level is supported when the surplus covers it plus the export margin plus
// the hysteresis, DEC-CONTINUOUS-RAISE-ON-PROPORTIONAL-EVIDENCE): a surplus
// clear of that sum settles at the level (positive), one watt short of the
// sum settles one step lower (near-miss), and exactly the sum settles at the
// level (boundary).
func TestPersistingSurplusIsTakenUpWhole(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	target := supportedLevel(p, int(math.Floor(3450/p.StepW)))
	need := target + p.ExportMarginW + p.HysteresisW
	for _, c := range []struct {
		name    string
		surplus float64
		want    float64
	}{
		{"positive", need + p.StepW/2, target},
		{"near-miss one watt short", need - 1, target - p.StepW},
		{"boundary exactly the sum", need, target},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := settled(t, rs.Setup{}, 3000)
			base := r.LevelW()
			if base > c.want-p.StepW {
				t.Fatalf("the load starts at %v W, want it at least a step under %v W", base, c.want)
			}
			from := r.Elapsed()
			r.SetSurplus(c.surplus)
			// The step is held for its full evidence period, and the one change
			// is taken within it.
			r.Run(p.RiseEvidence(c.want-base) + 2*time.Minute)
			if got := r.LevelW(); got != c.want {
				t.Errorf("a step to %v W of surplus settles at %v W, want %v W", c.surplus, got, c.want)
			}
			n := 0
			for _, ch := range r.Changes() {
				if ch.At.Sub(r.Epoch()) >= from {
					n++
				}
			}
			if n != 1 {
				t.Errorf("the step up was taken in %d changes, want 1", n)
			}
		})
	}
}

// cycles puts the rig through n import-prompted cuts of one size, each
// followed by a fall in house load back to the surplus it was at, and each
// within the configured cycling interval of the one before; it returns the
// level before the first cut. The last fall is not run past its first
// measurement, so the caller observes the return.
func cycles(t *testing.T, r *rs.Rig, n int, cutW float64) float64 {
	t.Helper()
	p := r.Params()
	pre := r.LevelW()
	surplus := pre + p.ExportMarginW + p.HysteresisW
	var last time.Duration
	for i := 0; i < n; i++ {
		// The cuts are "at short intervals" by the configured interval, so a
		// count short of the configured one is the only reason no hold follows.
		if at := r.Elapsed(); i > 0 && at-last >= p.CycleInterval {
			t.Fatalf("cut %d comes %v after the one before, want it within the configured %v", i+1, at-last, p.CycleInterval)
		} else {
			last = at
		}
		r.SetSurplus(surplus - cutW)
		r.Run(40 * time.Second)
		if r.LevelW() >= pre-cutW/2 {
			t.Fatalf("cut %d: the load is at %v W after house load took %v W, want a cut", i+1, r.LevelW(), cutW)
		}
		r.SetSurplus(surplus)
		if i < n-1 {
			r.Run(p.RiseEvidence(cutW) + 60*time.Second)
			if r.LevelW() != pre {
				t.Fatalf("after cut %d the load is at %v W, want it back at %v W", i+1, r.LevelW(), pre)
			}
		}
	}
	return pre
}

// OBL-OBJECTIVE-001.C3: no headroom is held for house load that has not
// occurred. After a single import-prompted cut, a fall in house load is
// followed back up to the full level under the normal rise rule (positive);
// the same after one fewer similar cuts than recognise a cycling house load
// (near-miss); and at exactly that count the load is held below the level
// before the step during the off phase, the one sanctioned exception
// (boundary, DEC-HOLD-THROUGH-CYCLING-HOUSE-LOAD).
func TestNoHeadroomHeldForHouseLoadThatHasNotOccurred(t *testing.T) {
	const cutW = 800
	for _, c := range []struct {
		name string
		cuts func(p rs.Params) int
		held bool
	}{
		{"positive one cut", func(p rs.Params) int { return 1 }, false},
		{"near-miss one fewer than the cycling count", func(p rs.Params) int { return p.CycleCuts - 1 }, false},
		{"boundary the cycling count", func(p rs.Params) int { return p.CycleCuts }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := settled(t, rs.Setup{}, 4000)
			p := r.Params()
			n := c.cuts(p)
			if n < 1 || p.CycleCuts < 2 {
				t.Fatalf("configured cycling count %d, want at least 2", p.CycleCuts)
			}
			pre := cycles(t, r, n, cutW)
			r.Run(p.RiseEvidence(cutW) + 60*time.Second)
			if got := r.LevelW(); c.held {
				if got >= pre {
					t.Errorf("after %d similar cuts the load is back at %v W, want it held below the %v W it had before the step", n, got, pre)
				}
			} else if got != pre {
				t.Errorf("after %d cut(s) the load is at %v W, want it back at the full %v W with no headroom held", n, got, pre)
			}
		})
	}
}
