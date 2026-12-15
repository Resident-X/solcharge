package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// underdrawn is a rig whose load, started on a large surplus, has been held
// to a draw of capW long enough to be offered less than it was; it returns
// the rig, the level it was offered before, and the level it is offered now.
func underdrawn(t *testing.T, capW float64) (r *rs.Rig, offered, now float64) {
	t.Helper()
	r = settled(t, rs.Setup{}, 4000)
	offered = r.LevelW()
	r.Cap(capW)
	r.Run(2 * r.Params().UnderdrawTime)
	now = r.LevelW()
	if now >= offered {
		t.Fatalf("a load held to %v W is still offered %v W", capW, now)
	}
	return r, offered, now
}

// REQ-UNDERDRAW-HEADROOM-001.C2: when the load again draws within the
// configured tolerance of its commanded level, raises resume under the
// normal rules.
func TestRaisesResumeWhenTheLoadDrawsWithinTolerance(t *testing.T) {
	const capW = 2000
	// resumes lifts the cap to draw, and reports whether the load is raised
	// again within a few minutes on the surplus that supports it.
	resumes := func(t *testing.T, draw func(now float64, p rs.Params) float64) bool {
		r, _, now := underdrawn(t, capW)
		r.Cap(draw(now, r.Params()))
		before := len(raises(r))
		r.Run(60 * time.Second)
		return len(raises(r)) > before
	}
	t.Run("positive", func(t *testing.T) {
		if !resumes(t, func(now float64, p rs.Params) float64 { return now }) {
			t.Errorf("a load drawing its whole commanded level was not raised again")
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		// One watt beyond the tolerance below the command: still under-drawing.
		if resumes(t, func(now float64, p rs.Params) float64 { return now - p.ToleranceW - 1 }) {
			t.Errorf("raised a load drawing more than the tolerance below its command")
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// Drawing exactly the tolerance below the command counts as within it.
		if !resumes(t, func(now float64, p rs.Params) float64 { return now - p.ToleranceW }) {
			t.Errorf("a load drawing exactly the tolerance below its command was not raised again")
		}
	})
	// The tolerance is two-sided: a load drawing above its command by up to
	// the tolerance is within it. Ignore makes the load draw w whatever its
	// command, so the high edge is reachable exactly.
	over := func(t *testing.T, extra func(p rs.Params) float64) bool {
		r, _, now := underdrawn(t, capW)
		r.Cap(0)
		r.Ignore(now + extra(r.Params()))
		before := len(raises(r))
		r.Run(60 * time.Second)
		return len(raises(r)) > before
	}
	t.Run("boundary-high", func(t *testing.T) {
		if !over(t, func(p rs.Params) float64 { return p.ToleranceW }) {
			t.Errorf("a load drawing exactly the tolerance above its command was not raised again")
		}
	})
	t.Run("near-miss-high", func(t *testing.T) {
		if over(t, func(p rs.Params) float64 { return p.ToleranceW + 1 }) {
			t.Errorf("raised a load drawing one watt beyond the tolerance above its command")
		}
	})
}

// JRN-SESSION-TARGET-001.C7: a load that draws less than it is offered while
// it can still take energy is kept at no less than its minimum draw, and is
// not switched off or restarted for drawing less.
func TestTaperingLoadIsNeverSwitchedOffForTakingLess(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	tapers := func(t *testing.T, capAt func(offered float64) float64) {
		t.Helper()
		r := settled(t, rs.Setup{}, 4000)
		began := len(r.Delivered())
		r.Cap(capAt(r.LevelW()))
		for i := 0; i < 90; i++ {
			r.Run(every)
			if r.LevelW() < p.FloorW {
				t.Fatalf("at %v the load is commanded %v W, under its floor (%v W)", r.Elapsed(), r.LevelW(), p.FloorW)
			}
		}
		for _, d := range r.Delivered()[began:] {
			if !d.Kept && d.W < p.FloorW {
				t.Errorf("at %v the load was sent %v W: switched off or restarted for drawing less", d.At.Sub(r.Epoch()), d.W)
			}
		}
	}
	t.Run("positive", func(t *testing.T) { tapers(t, func(float64) float64 { return p.FloorW + 400 }) })
	t.Run("near-miss", func(t *testing.T) {
		// Drawing just within the tolerance of what it is offered: nothing to do.
		tapers(t, func(offered float64) float64 { return offered - p.ToleranceW })
	})
	t.Run("boundary", func(t *testing.T) {
		// Drawing one watt less than its minimum draw, and nothing at all.
		tapers(t, func(float64) float64 { return p.FloorW - 1 })
		tapers(t, func(float64) float64 { return 1 })
	})
}

// JRN-SESSION-TARGET-001.C7 holds only for a load that can still take
// energy: where the load stops taking energy for a reason other than
// tapering towards its target, and nothing supports it, switching it off is
// allowed and happens. A producer that never switches a load off fails these
// cases; the tapering cases above fail one that does so for drawing less.
func TestALoadThatTakesNoEnergyAtAllIsSwitchedOffWhenNothingSupportsIt(t *testing.T) {
	off := func(t *testing.T, stop func(r *rs.Rig), surplusW float64) {
		t.Helper()
		r := settled(t, rs.Setup{}, 4000)
		stop(r)
		r.SetSurplus(surplusW)
		r.Run(10 * time.Minute)
		if r.LevelW() != 0 {
			t.Errorf("a load that takes no energy, on a surplus of %v W, is still commanded %v W", surplusW, r.LevelW())
		}
	}
	t.Run("positive", func(t *testing.T) {
		off(t, func(r *rs.Rig) { r.StopByItself() }, 0)
	})
	t.Run("near-miss", func(t *testing.T) {
		// Taking the least energy there is, a watt under its minimum draw, is
		// still taking energy and is kept: tapering, not stopped.
		p := rs.New(t, rs.Setup{}).Params()
		r := settled(t, rs.Setup{}, 4000)
		r.Cap(p.FloorW - 1)
		// The surplus keeps supporting the load: what is under test is that
		// drawing less alone does not switch it off. (With no surplus at all,
		// switching it off is allowed, as in the positive case.)
		r.Run(10 * time.Minute)
		for _, d := range r.Delivered() {
			if !d.Kept && d.W != 0 && d.W < p.FloorW {
				t.Errorf("sent %v W, under its minimum draw", d.W)
			}
		}
		// The criterion's outcome: it is kept at its minimum draw, not off.
		if r.LevelW() < p.FloorW {
			t.Errorf("a load taking a watt under its minimum draw is commanded %v W, want it kept at no less than its minimum draw (%v W)", r.LevelW(), p.FloorW)
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// Drawing nothing at all because it cannot take energy: unavailable.
		off(t, func(r *rs.Rig) { r.Plug(false) }, 0)
	})
}
