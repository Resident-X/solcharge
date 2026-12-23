package core_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
)

// What a forced run is said to settle at where the site's readings cannot all
// be judged, and at a resolution seen to be coarser than configured. The load's
// floor is 1400 W and its step 100 W.

// OBL-USABILITY-001.C3, DEF-STALE-MEASUREMENT: an import limit is judged, and
// named, only on a fresh site reading, and for a load in command only with a
// fresh reading of its draw; a load that is off needs no draw. A reading exactly
// at its freshness bound is stale.
func TestAForcedRunIsSaidUnderAnImportLimitOnlyOnReadingsItCanJudge(t *testing.T) {
	cfg := coretest.Cfg
	cfg.ImportLimitW = 8000
	now := coretest.T0
	stale := now.Add(-61 * time.Second)
	siteBound := now.Add(-cfg.Site.Grid.MaxAge)
	drawBound := now.Add(-cfg.Load.Draw.MaxAge)
	off := core.State{}
	running := core.State{Command: core.Level(2000)}
	for _, c := range []struct {
		what         string
		prev         core.State
		gridAt, draw time.Time
		wantW        float64
	}{
		{"off, fresh", off, now, now, 2000},
		{"off, stale draw", off, now, stale, 2000},
		{"off, stale site", off, stale, now, 3000},
		{"running, fresh", running, now, now, 2000},
		{"running, stale draw", running, now, stale, 3000},
		{"running, stale site", running, stale, now, 3000},
		{"off, site at the bound", off, siteBound, now, 3000},
		{"running, site at the bound", running, siteBound, now, 3000},
		{"running, draw at the bound", running, now, drawBound, 3000},
	} {
		in := forced(now, c.prev, 3000, 0)
		in.SiteRoom = core.Room{}
		// The house takes 6000 W, so the limit leaves the load 2000 W.
		in.Site.Grid = coretest.R(6000+c.prev.Command.W(), c.gridAt)
		in.LoadDraw = coretest.R(c.prev.Command.W(), c.draw)
		got := cfg.ForcedRunNow(in, c.prev, now)
		level, by := got.PowerW, ""
		if got.Limit.Holds() {
			level, by = got.Limit.LevelW, got.Limit.By
		}
		want := ""
		if c.wantW < 3000 {
			want = "the site's import limit"
		}
		if level != c.wantW || by != want {
			t.Errorf("%s: said %g W by %q, want %g W by %q", c.what, level, by, c.wantW, want)
		}
	}
}

// OBL-USABILITY-001.C3, REQ-OBSERVED-ONLY-TIGHTENS-001.C1: a load seen to
// apply only coarser steps is said to run at whole steps of them.
func TestAForcedRunIsSaidAtTheCoarserStepTheLoadApplies(t *testing.T) {
	in := forced(coretest.T0, core.State{}, 2900, 2400)
	in.Observed.StepW = 500
	got := coretest.Cfg.ForcedRunNow(in, core.State{}, coretest.T0)
	if got.PowerW != 2500 || got.Limit.LevelW != 2000 {
		t.Errorf("said %g W held at %g W, want 2500 W held at 2000 W", got.PowerW, got.Limit.LevelW)
	}
}
