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
// one watt of import is cut (boundary).
func TestACutGoesAheadWhileTheLoadsDrawIsUncertain(t *testing.T) {
	cutOf := func(silent bool, importW float64) (time.Duration, float64, bool) {
		r, level, _ := onSurplus(t, rs.Setup{})
		if silent {
			r.SilenceLoadMeter()
		}
		from := r.Elapsed()
		r.SetSurplus(level - importW)
		r.Run(15 * time.Second) // inside the freshness of the load's last reading
		at, ok := firstChange(r, from, func(w float64) bool { return w < level })
		return at - from, levelAt(r, at), ok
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
}
