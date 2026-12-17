package load_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// arriving is a site source whose grid measurement arrives while the snapshot
// is being read: reading it moves the clock on by lag and gives a reading
// received at that moment.
type arriving struct {
	meter
	clk *simsite.Virtual
	lag time.Duration
}

func (a *arriving) Grid() site.Reading {
	a.clk.Skip(a.lag)
	return site.Reading{Value: -4000, Received: a.clk.Now()}
}

// REQ-FRESHNESS-001, OBL-SAFETY-001: a grid reading that
// arrives while a snapshot is being read is part of that snapshot and is fresh
// at its time, never stale for having arrived after it; a grid silent for
// the freshness bound is still stale at the snapshot's time.
func TestSnapshotHoldsAReadingThatArrivedWhileItWasRead(t *testing.T) {
	in := installation(t, "ocpp-charger", "40", "5000")
	bounds := site.Bounds{MaxAge: 5 * time.Second, Min: -1e6, Max: 1e6}
	for _, c := range []struct {
		name  string
		lag   time.Duration
		fresh bool
	}{
		{"arrives mid-snapshot", time.Millisecond, true},
		{"already there", 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			clk := simsite.NewVirtual(t0)
			src := &arriving{clk: clk, lag: c.lag}
			f, err := load.New(in, clk, src, map[string]load.Driver{"car": loadtest.New(report(0, t0))})
			if err != nil {
				t.Fatal(err)
			}
			snap := f.Control.Snapshot()
			if got := bounds.Fresh(snap.Site().Grid, snap.Time()); got != c.fresh {
				t.Errorf("a grid reading received at %v is fresh=%v at the snapshot time %v, want %v",
					snap.Site().Grid.Received, got, snap.Time(), c.fresh)
			}
		})
	}
	t.Run("silent past the bound", func(t *testing.T) {
		clk := simsite.NewVirtual(t0)
		f, err := load.New(in, clk, &meter{}, map[string]load.Driver{"car": loadtest.New(report(0, t0))})
		if err != nil {
			t.Fatal(err)
		}
		measure(t, f, grid(-4000, t0))
		clockAt(t, f, t0.Add(bounds.MaxAge))
		snap := f.Control.Snapshot()
		if bounds.Fresh(snap.Site().Grid, snap.Time()) {
			t.Error("a grid reading as old as the bound is fresh")
		}
	})
}
