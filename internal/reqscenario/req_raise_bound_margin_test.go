package reqscenario_test

import (
	"fmt"
	"math"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// stepsDown is w rounded down to a whole number of steps.
func stepsDown(w, step float64) float64 { return math.Floor(w/step+1e-9) * step }

// REQ-RAISE-BOUND-001.C1, OBL-OBJECTIVE-001.C3: a load started beside a
// higher-ranked load at its maximum settles at the surplus beyond that maximum
// less the export margin, counted once: exactly at the margin's edge
// (boundary), and one step under it when the surplus is one step less
// (near-miss) or one step over it when the surplus is one step more
// (boundary the other way), each granted as asked.
func TestALoadStartedBesideAHigherRankedLoadSettlesAtTheExportMargin(t *testing.T) {
	for _, off := range []int{-1, 0, 1} {
		t.Run(fmt.Sprintf("surplus %+d steps from the margin's edge", off), func(t *testing.T) {
			t.Parallel()
			r := rs.New(t, passOnSetup)
			p, q := r.Params(), r.Second().Params()
			surplus := p.MaxW + p.ExportMarginW + 14*q.StepW + float64(off)*q.StepW
			r.SetSurplus(surplus)
			r.Run(15 * time.Minute)
			want := stepsDown(surplus-p.MaxW-p.ExportMarginW, q.StepW)
			if r.LevelW() != p.MaxW || r.Second().LevelW() != want {
				t.Errorf("with %v W the first is at %v W and the second at %v W (%q), want %v W and %v W", surplus, r.LevelW(), r.Second().LevelW(), r.Second().Reason(), p.MaxW, want)
			}
		})
	}
}

// REQ-RAISE-BOUND-001.C1, OBL-OBJECTIVE-001.C3: loads of one rank share the
// surplus less the export margin, counted once for the pair: with no weights
// each settles at half of it, rounded down to a step, and at the surplus one
// step either way of the margin's edge the level follows it.
func TestLoadsOfOneRankShareTheSurplusLessTheExportMarginOnce(t *testing.T) {
	for _, off := range []int{-1, 0, 1} {
		t.Run(fmt.Sprintf("surplus %+d steps from the margin's edge", off), func(t *testing.T) {
			t.Parallel()
			r := rs.New(t, shareSetup(0, 0))
			p := r.Params()
			surplus := p.ExportMarginW + 2*20*p.StepW + float64(off)*p.StepW
			r.SetSurplus(surplus)
			r.Run(20 * time.Minute)
			want := stepsDown((surplus-p.ExportMarginW)/2, p.StepW)
			if a, b := r.LevelW(), r.Second().LevelW(); a != want || b != want {
				t.Errorf("with %v W the levels are %v W and %v W, want each %v W", surplus, a, b, want)
			}
		})
	}
}
