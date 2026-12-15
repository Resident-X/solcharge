package core_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// otherLoad is another controlled load seen through its own controller's view:
// commanded to w at changeAt, with the same response time as the first load.
func otherLoad(w float64, changeAt time.Time) core.OtherLoad {
	st := continuous.State{Commands: []continuous.Commanded{{W: 0}, {At: changeAt, W: w}}}
	return func(at time.Time) site.Commands { return st.Commanded(coretest.Cfg.Control, at) }
}

// settledOther is another load whose last change was long before the run.
func settledOther(w float64) core.OtherLoad { return otherLoad(w, coretest.At(-time.Hour)) }

// steadyRise settles the first load at 2000 W, gives it others, lets the
// site's surplus be surplusW (what the site would export with the first load
// off, the other loads' draw already taken off it), and returns the command
// it reaches after a minute, through the decision boundary in virtual time.
func steadyRise(t *testing.T, surplusW float64, others ...core.OtherLoad) float64 {
	t.Helper()
	l := coretest.Steady(t, coretest.Cfg)
	l.In.Others = others
	l.SurplusW = surplusW
	l.Run(2 * time.Minute)
	return l.D.Command.W()
}

// REQ-UNCOMMANDED-DRAW-001.C1, SOL-MULTI-LOAD-SURPLUS-NET-OF-LOADS.C1: a
// second load that starts to draw 1.5 kW by its own choice, uncommanded,
// lowers what the first is offered by 1.5 kW.
func TestUncommandedDrawOfAnotherLoadLowersTheOffer(t *testing.T) {
	const base = 5000
	alone := steadyRise(t, base)
	with := steadyRise(t, base-1500, settledOther(0))
	if alone != 4800 || with != 3300 || alone-with != 1500 {
		t.Fatalf("offered %v W alone and %v W beside a load drawing 1500 W on its own, want 4800 and 3300", alone, with)
	}
}

// REQ-UNCOMMANDED-DRAW-001.C2, REQ-NO-OVERSTATED-SURPLUS-001.C1,
// SOL-MULTI-LOAD-SURPLUS-NET-OF-LOADS.C1: another load commanded to 2 kW and
// measured at 1.2 kW or at 2.8 kW moves the offer by what the site shows of
// its measured draw (1.6 kW apart), whatever it was commanded.
func TestAnotherLoadCountsAtItsMeasuredNotItsCommandedDraw(t *testing.T) {
	const base = 7000
	low := steadyRise(t, base-1200, settledOther(2000))
	high := steadyRise(t, base-2800, settledOther(2000))
	if low-high != 1600 || low != 5600 || high != 4000 {
		t.Fatalf("offered %v W beside a load measured at 1200 W and %v W at 2800 W, want 5600 and 4000", low, high)
	}
	// The other load's commanded level is not read: none, or a different one,
	// gives the same offer.
	if got := steadyRise(t, base-1200, settledOther(0)); got != low {
		t.Fatalf("offered %v W with the other load commanded off, %v W commanded to 2000 W", got, low)
	}
	if got := steadyRise(t, base-1200); got != low {
		t.Fatalf("offered %v W with no other load, %v W with one commanded to 2000 W", got, low)
	}
}

// firstRise is how long after the surplus steps to 2900 W the first load
// rises, with the other load commanded at change (relative to the reading the
// step first shows on), through the decision boundary.
func firstRise(t *testing.T, other func(first time.Time) core.OtherLoad) time.Duration {
	t.Helper()
	l := coretest.Steady(t, coretest.Cfg)
	first := l.Now.Add(5 * time.Second) // the first site measurement showing the step
	if other != nil {
		l.In.Others = []core.OtherLoad{other(first)}
	}
	l.SurplusW = 2900
	return l.Until(3*time.Minute, "")
}

// REQ-NO-OVERSTATED-SURPLUS-001.C2, SOL-MULTI-LOAD-SURPLUS-NET-OF-LOADS.C1:
// a site measurement taken while another load is mid-change justifies no
// raise of the first; it ends no earlier than the first instant past the end
// of the other's response time, which does count.
func TestAnotherLoadsMidChangeJustifiesNoRaise(t *testing.T) {
	resp := coretest.Cfg.Control.ResponseTime
	control := firstRise(t, nil)
	// The reading is taken at a moment into the other's response time, at its
	// end exactly, and just past it.
	for _, c := range []struct {
		name  string
		after time.Duration // how long after the other's change the reading is taken
		later bool          // the raise waits for the evidence after the reading
	}{
		{"mid-change", 5 * time.Second, true},
		{"at the end of the response time", resp, true},
		{"just past the response time", resp + time.Millisecond, false},
		{"long after", time.Hour, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := firstRise(t, func(first time.Time) core.OtherLoad { return otherLoad(2000, first.Add(-c.after)) })
			if c.later && got <= control {
				t.Fatalf("rose %s after the step beside a load mid-change, %s with none: rested on a mid-change reading", got, control)
			}
			if !c.later && got != control {
				t.Fatalf("rose %s after the step, %s with no other load: a settled reading was held back", got, control)
			}
		})
	}
}

// REQ-NO-OVERSTATED-SURPLUS-001.C2, SOL-MULTI-LOAD-SURPLUS-NET-OF-LOADS.C1:
// another load's mid-change marks the site reading only, never the first
// load's own range of draw, so the first load's cut is the same.
func TestAnotherLoadsMidChangeLeavesTheFirstLoadsCutAlone(t *testing.T) {
	cut := func(others ...core.OtherLoad) core.Decision {
		l := coretest.Steady(t, coretest.Cfg)
		l.In.Others = others
		// The first load is commanded 2000 W but draws 1000 W; the site shows
		// 300 W of import. Counted at its highest the cut is sized from its
		// measured draw, not its command.
		l.CapW, l.SurplusW = 1000, 700
		l.Tick()
		return l.D
	}
	alone := cut()
	if alone.Command.W() >= 2000 {
		t.Fatalf("setup: no cut on import: %+v", alone)
	}
	mid := cut(otherLoad(2000, coretest.At(3*time.Minute+3*time.Second)))
	if mid.Command != alone.Command || mid.Binding != alone.Binding {
		t.Fatalf("cut to %+v naming %s beside a load mid-change, %+v naming %s alone", mid.Command, mid.Binding, alone.Command, alone.Binding)
	}
}
