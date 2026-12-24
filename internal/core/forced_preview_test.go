package core_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/onoff"
)

// What a forced run is said to settle at where the site's readings cannot all
// be judged, and at a resolution seen to be coarser than configured. The load's
// floor is 1400 W and its step 100 W.

// said is what a forced run is previewed as drawing, the import limit named for
// it and the holds on it.
func said(got core.ForcedRun) (level float64, by string, stale, failSafe bool) {
	level = got.PowerW
	if got.Limit.Holds() {
		level, by = got.Limit.LevelW, got.Limit.By
	}
	if got.Hold.Holds() {
		level = got.Hold.LevelW
	}
	return level, by, got.Hold.Stale, got.Hold.FailSafe
}

// OBL-USABILITY-001.C3, DEF-STALE-MEASUREMENT, OBL-OBJECTIVE-001.C7: an import
// limit is judged, and named, only on a fresh site reading, and for a load in
// command only with a fresh reading of its draw. A stale reading holds the run:
// off where the load is off, at the lower of its present level and the asked
// power on a stale site reading, and at no more than the floor on a stale
// reading of its own draw. A reading exactly at its freshness bound is stale,
// and one just inside it is not.
func TestAForcedRunIsSaidAsTheStaleReadingsAndImportLimitLeaveIt(t *testing.T) {
	cfg := coretest.Cfg
	cfg.ImportLimitW = 8000
	now := coretest.T0
	stale := now.Add(-61 * time.Second)
	siteBound := now.Add(-cfg.Site.Grid.MaxAge)
	siteInside := siteBound.Add(time.Nanosecond)
	drawBound := now.Add(-cfg.Load.Draw.MaxAge)
	drawInside := drawBound.Add(time.Nanosecond)
	off := core.State{}
	running := core.State{Command: core.Level(2000)}
	for _, c := range []struct {
		what         string
		prev         core.State
		gridAt, draw time.Time
		wantW        float64
		held         bool
	}{
		{"off, fresh", off, now, now, 2000, false},
		{"off, stale draw", off, now, stale, 0, true},
		{"off, stale site", off, stale, now, 0, true},
		{"running, fresh", running, now, now, 2000, false},
		{"running, stale draw", running, now, stale, 1400, true},
		{"running, stale site", running, stale, now, 2000, true},
		{"off, site just inside", off, siteInside, now, 2000, false},
		{"off, site at the bound", off, siteBound, now, 0, true},
		{"running, site just inside", running, siteInside, now, 2000, false},
		{"running, site at the bound", running, siteBound, now, 2000, true},
		{"off, draw just inside", off, now, drawInside, 2000, false},
		{"off, draw at the bound", off, now, drawBound, 0, true},
		{"running, draw just inside", running, now, drawInside, 2000, false},
		{"running, draw at the bound", running, now, drawBound, 1400, true},
	} {
		in := forced(now, c.prev, 3000, 0)
		in.SiteRoom = core.Room{}
		// The house takes 6000 W, so the limit leaves the load 2000 W.
		in.Site.Grid = coretest.R(6000+c.prev.Command.W(), c.gridAt)
		in.LoadDraw = coretest.R(c.prev.Command.W(), c.draw)
		level, by, isStale, failSafe := said(cfg.ForcedRunNow(in, c.prev, now))
		wantBy := ""
		if !c.held {
			wantBy = "the site's import limit"
		}
		if level != c.wantW || by != wantBy || isStale != c.held || failSafe {
			t.Errorf("%s: said %g W by %q, stale %t, fail-safe %t; want %g W by %q, stale %t",
				c.what, level, by, isStale, failSafe, c.wantW, wantBy, c.held)
		}
	}
}

// OBL-USABILITY-001.C3, DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR,
// DEC-LIMITED-FORCED-RUN-RUNS-AT-WHAT-FITS: what a held run is said to draw is
// what the decision then commands: the floor under an unconfirmed fail-safe, or
// off where the site's hard limit leaves no room for it, and the lower of the
// hold and the room where both keep it down.
func TestAHeldForcedRunIsSaidAsTheDecisionThenCommandsIt(t *testing.T) {
	cfg := coretest.Cfg
	now := coretest.T0
	onOff := cfg
	onOff.Kind, onOff.Load.OnW, onOff.Load.FloorW = core.KindOnOff, 2000, 2000
	onOff.Control = continuous.Config{}
	onOff.OnOff = onoff.Config{Site: cfg.Site, OnW: 2000, DeclaredW: 2000, StartTime: time.Minute,
		ResponseTime: 10 * time.Second, ExportMarginW: 100, ToleranceW: 300}
	old := now.Add(-2 * time.Minute)
	for _, c := range []struct {
		what                  string
		cfg                   core.Config
		cmdW, askW, roomW     float64
		gridAt, draw          time.Time
		unconfirmed           bool
		wantW                 float64
		stale, failSafe, room bool
	}{
		{"unconfirmed, off", cfg, 0, 3000, 8000, now, now, true, 1400, false, true, false},
		{"unconfirmed, running above the floor", cfg, 2500, 3000, 8000, now, now, true, 1400, false, true, false},
		{"unconfirmed, the floor asked", cfg, 0, 1400, 8000, now, now, true, 1400, false, false, false},
		{"unconfirmed, a step over the floor asked", cfg, 0, 1500, 8000, now, now, true, 1400, false, true, false},
		{"unconfirmed, room for the floor alone", cfg, 0, 3000, 1400, now, now, true, 1400, false, true, true},
		{"unconfirmed, room short of the floor", cfg, 0, 3000, 1399, now, now, true, 0, false, true, true},
		{"unconfirmed on/off", onOff, 0, 2000, 8000, now, now, true, 2000, false, false, false},
		{"stale site, running below a room", cfg, 2000, 3000, 2500, old, now, false, 2000, true, false, false},
		{"stale site, running a step below the room", cfg, 2400, 3000, 2500, old, now, false, 2400, true, false, false},
		{"stale site, running at the room", cfg, 2500, 3000, 2500, old, now, false, 2500, true, false, true},
		{"stale site, running above the room", cfg, 2900, 3000, 2500, old, now, false, 2500, true, false, true},
		{"stale site, running a step below the power", cfg, 2900, 3000, 8000, old, now, false, 2900, true, false, false},
		{"stale site, running at the power", cfg, 3000, 3000, 8000, old, now, false, 3000, false, false, false},
		{"stale site, off, room short", cfg, 0, 3000, 1399, old, now, false, 0, true, false, true},
		{"both, off", cfg, 0, 3000, 8000, old, now, true, 0, true, true, false},
		{"both, running", cfg, 2500, 3000, 8000, old, now, true, 1400, true, true, false},
		{"both, running at the power", cfg, 3000, 3000, 8000, old, now, true, 1400, true, true, false},
		{"stale site on/off, running", onOff, 2000, 2000, 8000, old, now, false, 2000, false, false, false},
		{"stale site on/off, off", onOff, 0, 2000, 8000, old, now, false, 0, true, false, false},
	} {
		prev := core.State{}
		if c.cmdW > 0 {
			prev.Command = core.Level(c.cmdW)
			if c.cfg.Kind == core.KindOnOff {
				prev.Command = (core.Levels{Kind: core.KindOnOff, OnW: c.cfg.Load.OnW}).OnOff(true)
			}
		}
		in := forced(now, prev, c.askW, c.roomW)
		in.Site.Grid.Received, in.LoadDraw.Received = c.gridAt, c.draw
		in.FailSafeConfirmed = !c.unconfirmed
		got := c.cfg.ForcedRunNow(in, prev, now)
		level, _, isStale, failSafe := said(got)
		if level != c.wantW || isStale != c.stale || failSafe != c.failSafe || got.Hold.Room != c.room {
			t.Errorf("%s: said %g W, stale %t, fail-safe %t, room %t; want %g W, %t, %t, %t",
				c.what, level, isStale, failSafe, got.Hold.Room, c.wantW, c.stale, c.failSafe, c.room)
		}
		// The decisions that follow, the load drawing what it is commanded and
		// each reading as old as it was.
		var d core.Decision
		state := prev
		for at := now; at.Before(now.Add(2 * time.Minute)); at = at.Add(5 * time.Second) {
			next := forced(at, state, c.askW, c.roomW)
			next.Site.Grid.Received, next.LoadDraw.Received = at.Add(c.gridAt.Sub(now)), at.Add(c.draw.Sub(now))
			next.FailSafeConfirmed = !c.unconfirmed
			d, state = core.Decide(c.cfg, next, state, at)
		}
		if d.Command.W() != c.wantW {
			t.Errorf("%s: the decisions then command %g W (%q), want %g W", c.what, d.Command.W(), d.Reason, c.wantW)
		}
	}
}

// OBL-USABILITY-001.C3, DEF-HARD-LIMIT: a load already at its own maximum is
// held by that and not by a stale reading, and one below it by the reading. A
// load that is lost, unavailable or faulted is not said to be held at a level.
func TestAForcedRunsHoldIsNotSaidWhereSomethingElseHasTheLoad(t *testing.T) {
	cfg := coretest.Cfg
	now := coretest.T0
	old := now.Add(-2 * time.Minute)
	for _, c := range []struct {
		what string
		cmdW float64
		edit func(*core.Inputs)
		held bool
	}{
		{"at the maximum", 7400, func(in *core.Inputs) { in.Site.Grid.Received = old }, false},
		{"below the maximum", 7300, func(in *core.Inputs) { in.Site.Grid.Received = old }, true},
		{"lost", 0, func(in *core.Inputs) { in.LastReport, in.FailSafeConfirmed = now.Add(-cfg.LossBound), false }, false},
		{"unavailable", 0, func(in *core.Inputs) { in.Available, in.FailSafeConfirmed = false, false }, false},
		{"faulted", 0, func(in *core.Inputs) { in.Fault, in.FailSafeConfirmed = true, false }, false},
	} {
		prev := core.State{}
		if c.cmdW > 0 {
			prev.Command = core.Level(c.cmdW)
		}
		in := forced(now, prev, 7500, 0)
		in.SiteRoom = core.Room{}
		c.edit(&in)
		if got := cfg.ForcedRunNow(in, prev, now); got.Hold.Holds() != c.held {
			t.Errorf("%s: held %t (%+v), want %t", c.what, got.Hold.Holds(), got.Hold, c.held)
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
