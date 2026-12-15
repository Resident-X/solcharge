package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// REQ-NO-OVERSTATED-SURPLUS-001.C3: a reduction prompted by import goes ahead
// while the load's draw is uncertain: its own meter has fallen silent, so what
// it draws is not known, and import that comes meanwhile is cut as it is for a
// load that is measured (positive: the same cut, at the same time). Without
// import there is no reduction on account of the unknown draw (near-miss), and
// one watt of import is cut (boundary). The same holds once the load's last
// reading has gone stale, its meter silent for longer than the load freshness,
// with the import coming after that: positive at and past the bound, and the
// bound itself pinned from both sides.
func TestACutGoesAheadWhileTheLoadsDrawIsUncertain(t *testing.T) {
	// cutAfter has the import come once the load's meter has been silent for
	// quiet.
	cutAfter := func(silent bool, quiet time.Duration, importW float64) (time.Duration, float64, bool) {
		r, level, _ := onSurplus(t, rs.Setup{})
		if silent {
			r.SilenceLoadMeter()
			r.Run(quiet)
		}
		from := r.Elapsed()
		r.SetSurplus(level - importW)
		r.Run(15 * time.Second) // inside the freshness of the load's last reading
		at, ok := firstChange(r, from, func(w float64) bool { return w < level })
		return at - from, levelAt(r, at), ok
	}
	cutOf := func(silent bool, importW float64) (time.Duration, float64, bool) {
		return cutAfter(silent, 0, importW)
	}
	t.Run("positive", func(t *testing.T) {
		heardAt, heard, ok := cutOf(false, 345)
		if !ok {
			t.Fatal("import over a measured load was not cut")
		}
		at, lvl, ok := cutOf(true, 345)
		if !ok || at != heardAt || lvl != heard {
			t.Errorf("with the load's meter silent the cut was to %v W at %v (%v), want what it is for a measured load: %v W at %v", lvl, at, ok, heard, heardAt)
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		if _, _, ok := cutOf(true, 0); ok {
			t.Errorf("a load with a silent meter was cut with no import")
		}
	})
	t.Run("boundary", func(t *testing.T) {
		if _, _, ok := cutOf(true, 1); !ok {
			t.Errorf("one watt of import was not cut while the load's meter was silent")
		}
	})
	// Once the load's own reading is stale the load is held at its floor
	// whatever the import, so the cut is not later than a measured load's and
	// goes no less far, and the load is never above it afterwards.
	t.Run("stale reading", func(t *testing.T) {
		p := rs.New(t, rs.Setup{}).Params()
		heardAt, heard, ok := cutAfter(false, 0, 345)
		if !ok {
			t.Fatal("import over a measured load was not cut")
		}
		for name, quiet := range map[string]time.Duration{
			"import arriving as the reading is about to go stale": p.LoadFreshness - 5*time.Second,
			"import one second inside the freshness bound":        p.LoadFreshness - time.Second,
			"import at the freshness bound":                       p.LoadFreshness,
			"import one second past the bound":                    p.LoadFreshness + time.Second,
			"import well past the bound":                          3 * p.LoadFreshness,
		} {
			r, level, _ := onSurplus(t, rs.Setup{})
			r.SilenceLoadMeter()
			r.Run(quiet)
			from := r.Elapsed()
			r.SetSurplus(level - 345)
			r.Run(15 * time.Second)
			if got := levelAt(r, from+heardAt); got > heard {
				t.Errorf("%s: %v after the import the load is at %v W, want no more than the measured load's cut to %v W", name, heardAt, got, heard)
			}
			if r.LevelW() > heard || maxLevelSince(r, from) > level {
				t.Errorf("%s: the load ended at %v W (highest %v W since), want no more than %v W and never above its %v W", name, r.LevelW(), maxLevelSince(r, from), heard, level)
			}
		}
	})
}

// maxLevelSince is the highest level the load was set to at or after from.
func maxLevelSince(r *rs.Rig, from time.Duration) float64 {
	m := 0.0
	for _, c := range r.Changes() {
		if c.At.Sub(r.Epoch()) >= from {
			m = max(m, c.W)
		}
	}
	return m
}
