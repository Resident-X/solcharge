package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// afterGap runs a site with surplus from the start, a gap of g between the
// measurement at the given moment and the next, and then on for the rest.
func afterGap(t *testing.T, tuning map[string]string, at, g time.Duration) *rs.Rig {
	t.Helper()
	r := rs.New(t, rs.Setup{Tuning: tuning})
	r.SetSurplus(3000)
	r.Run(at)
	gap(r, g)
	r.Run(500 * time.Second)
	return r
}

// REQ-SUSTAINED-SURPLUS-001.C1: surplus seen before site measurements went
// stale counts toward no raise or start after fresh measurements return.
func TestStalenessRestartsTheRun(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	// at is part-way through the run that would start the load.
	at := p.StartTime - 30*time.Second
	original := every + p.StartTime // first measurement, and a whole start time on
	t.Run("positive", func(t *testing.T) {
		// Silent well past the bound: the load starts only a whole start
		// time after the measurements return.
		g := 2 * p.SiteFreshness
		r := afterGap(t, nil, at, g)
		resumed := at + g
		got, ok := startedAt(r)
		if !ok || got < resumed+p.StartTime || got > resumed+p.StartTime+every {
			t.Errorf("started at %v (%v), want a start time (%s) after the measurements returned at %v", got, ok, p.StartTime, resumed)
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		// A gap one measurement short of staleness bridges the run: the load
		// starts when it would have, with no gap.
		r := afterGap(t, nil, at, p.SiteFreshness-every)
		got, ok := startedAt(r)
		if !ok || got < original || got > original+every {
			t.Errorf("started at %v (%v), want about %v: the surplus before the gap counts", got, ok, original)
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// The next reading arriving when the last is as old as the freshness
		// bound is the first stale: the run restarts.
		r := afterGap(t, nil, at, p.SiteFreshness)
		resumed := at + p.SiteFreshness
		got, ok := startedAt(r)
		if !ok || got < resumed+p.StartTime {
			t.Errorf("started at %v (%v), want not before %v, a start time after the measurements returned", got, ok, resumed+p.StartTime)
		}
	})
}

// REQ-SUSTAINED-SURPLUS-001.C2: a gap between consecutive fresh site
// measurements longer than the configured bound ends the run.
func TestGapEndsTheRun(t *testing.T) {
	// A bound below the freshness bound, so a gap past it is never stale.
	tuning := map[string]string{"max_gap": "30s"}
	p := rs.New(t, rs.Setup{Tuning: tuning}).Params()
	if p.GapBound >= p.SiteFreshness {
		t.Fatalf("gap bound %s is not below the freshness bound %s", p.GapBound, p.SiteFreshness)
	}
	at := p.StartTime - 30*time.Second
	original := every + p.StartTime
	t.Run("positive", func(t *testing.T) {
		g := p.GapBound + every
		r := afterGap(t, tuning, at, g)
		resumed := at + g
		got, ok := startedAt(r)
		if !ok || got < resumed+p.StartTime {
			t.Errorf("started at %v (%v), want not before %v: the gap ended the run", got, ok, resumed+p.StartTime)
		}
		if decidedStale(r) {
			t.Errorf("a gap within the freshness bound was judged stale")
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		g := p.GapBound - every
		r := afterGap(t, tuning, at, g)
		got, ok := startedAt(r)
		if !ok || got < original || got > original+every {
			t.Errorf("started at %v (%v), want about %v: a gap under the bound keeps the run", got, ok, original)
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// A gap as long as the bound keeps the run; one measurement longer ends it.
		r := afterGap(t, tuning, at, p.GapBound)
		if got, ok := startedAt(r); !ok || got < original || got > original+every {
			t.Errorf("gap equal to the bound: started at %v (%v), want about %v: the bound itself does not end the run", got, ok, original)
		}
		r = afterGap(t, tuning, at, p.GapBound+every)
		if got, ok := startedAt(r); !ok || got < at+p.GapBound+every+p.StartTime {
			t.Errorf("gap one measurement over the bound: started at %v (%v), want the run ended", got, ok)
		}
	})
}
