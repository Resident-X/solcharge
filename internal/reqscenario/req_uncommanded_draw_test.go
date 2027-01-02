package reqscenario_test

import (
	"math"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// uncommandedSetup is two loads on a site limit clear of both.
var uncommandedSetup = rs.Setup{SecondLoad: true, SiteHardLimitA: "60"}

// quantised is the level the first load is offered from available watts: the
// available power less the export margin and the rise hysteresis, down to the
// load's step, never under its floor.
func quantised(available float64, p rs.Params) float64 {
	n := math.Floor((available - p.ExportMarginW - p.HysteresisW - p.FloorW) / p.StepW)
	return p.FloorW + math.Max(n, 0)*p.StepW
}

// REQ-UNCOMMANDED-DRAW-001.C1: when the second load draws by its own choice,
// commanded off, the surplus offered to the first falls by its measured draw.
// With no such draw the first is offered the whole surplus (near-miss); a draw
// of a whole step lowers its level by that step, and one short of a step still
// takes a whole step off (positive).
func TestASecondLoadDrawingBySelfLowersWhatTheFirstIsOffered(t *testing.T) {
	p := rs.New(t, uncommandedSetup).Params()
	surplus := p.FloorW + 10*p.StepW + p.ExportMarginW + p.HysteresisW
	for _, c := range []struct {
		name  string
		drawW float64
	}{
		{"near-miss: no draw, the first is offered the whole surplus", 0},
		{"positive: a draw of one step", p.StepW},
		{"positive: a draw a hair over a step", p.StepW + 1},
		{"positive: a draw of several steps", 6 * p.StepW},
		{"positive: a small draw takes off a whole step", p.StepW / 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := rs.New(t, uncommandedSetup)
			if c.drawW > 0 {
				r.Second().Ignore(c.drawW)
			}
			r.SetSurplus(surplus)
			r.Run(10 * time.Minute)
			if got := r.Second().LevelW(); got != 0 {
				t.Fatalf("the second load was commanded %v W, want it off", got)
			}
			if got, want := r.LevelW(), quantised(surplus-c.drawW, p); got != want {
				t.Errorf("with the second drawing %v W by itself the first was offered %v W, want %v W", c.drawW, got, want)
			}
		})
	}
}

// REQ-UNCOMMANDED-DRAW-001.C1: a draw the first load's level leaves room for
// in the surplus, with no margin term, leaves it where it is; a watt more
// puts the site in import and lowers it, once surplus has persisted past the
// give-way time. The case runs well past that time.
func TestASecondLoadsDrawEqualToTheGapLeavesTheFirstAndAWattMoreLowersIt(t *testing.T) {
	p := rs.New(t, uncommandedSetup).Params()
	surplus := p.FloorW + 10*p.StepW + p.ExportMarginW + p.HysteresisW + p.StepW/3
	settled := func(t *testing.T) (*rs.Rig, float64) {
		r := rs.New(t, uncommandedSetup)
		r.SetSurplus(surplus)
		r.Run(5 * time.Minute)
		first := r.LevelW()
		if first < p.FloorW || first >= p.MaxW || r.Second().LevelW() != 0 {
			t.Fatalf("the loads settled at %v W and %v W, want the first running below its maximum and the second off", first, r.Second().LevelW())
		}
		return r, first
	}
	_, first := settled(t)
	gap := surplus - first
	for _, c := range []struct {
		name  string
		drawW float64
		lower bool
	}{
		{"near-miss: a draw under the gap", gap / 2, false},
		{"boundary: a draw exactly the gap", gap, false},
		{"boundary: a draw a watt over the gap", gap + 1, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, first := settled(t)
			r.Second().Ignore(c.drawW)
			r.Run(p.StartTime + 8*time.Minute)
			got := r.LevelW()
			switch {
			case c.lower && got >= first:
				t.Errorf("first held at %v W with the second drawing %v W by itself, over the %v W gap, want it lowered", got, c.drawW, gap)
			case !c.lower && got != first:
				t.Errorf("first moved from %v W to %v W with the second drawing %v W by itself, within the %v W gap, want it left", first, got, c.drawW, gap)
			}
		})
	}
}

// REQ-UNCOMMANDED-DRAW-001.C2: a running load's share of surplus is its
// measured draw, not its command. With the second running at a command and
// drawing above or below it, the first, started after, is offered the surplus
// less the second's measured draw, so it is offered what the difference
// between measured and commanded draw adds or takes (positive); a draw exactly
// at its command changes nothing beside the command (near-miss). The surplus
// leaves the first levels under its maximum for every case, so each is told
// apart, and the level is read at its first command after it is plugged in,
// before any give-way.
func TestARunningLoadsMeasuredDrawNotItsCommandIsCountedAgainstSurplus(t *testing.T) {
	p := rs.New(t, uncommandedSetup).Params()
	// The surplus leaves the first six steps over its floor beside the second
	// drawing exactly its command, so draws a step or two off the command move
	// the first's level to distinct values below its maximum.
	surplus := p.MaxW + p.FloorW + p.ExportMarginW + p.HysteresisW + 6*p.StepW
	levelWith := func(t *testing.T, offW float64) (first, command float64) {
		t.Helper()
		r := rs.New(t, uncommandedSetup)
		r.Plug(false) // the second runs alone first
		r.SetSurplus(surplus)
		r.Run(5 * time.Minute)
		command = r.Second().LevelW()
		if command < p.FloorW {
			t.Fatalf("the second load alone was commanded %v W, want it running", command)
		}
		switch {
		case offW > 0:
			r.Second().Ignore(command + offW)
		case offW < 0:
			r.Second().Cap(command + offW)
		}
		r.Run(time.Minute)
		plugged := r.Elapsed()
		r.Plug(true)
		r.Run(time.Minute)
		// The first's level at its first command after it is plugged in, before
		// the allocation gives way: what it is offered beside the second's draw.
		for _, c := range r.Changes() {
			if c.At.Sub(r.Epoch()) >= plugged {
				return c.W, command
			}
		}
		t.Fatalf("the first load was never commanded after it was plugged in")
		return 0, command
	}
	for _, off := range []float64{-2 * p.StepW, -p.StepW, 0, p.StepW, 2 * p.StepW} {
		name := "positive: drawing off its command"
		if off == 0 {
			name = "near-miss: drawing exactly its command"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first, command := levelWith(t, off)
			if want := math.Min(quantised(surplus-command-off, p), p.MaxW); first != want || first >= p.MaxW {
				t.Errorf("with the second commanded %v W and drawing %v W the first was offered %v W, want %v W", command, command+off, first, want)
			}
		})
	}
}

// REQ-UNCOMMANDED-DRAW-001.C2, DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME:
// a forced run drawing less than it is offered claims its capped level, not the
// power it was asked for, so what it leaves is offered to the other load on
// surplus (positive). One drawing all it is offered, and one short of it by no
// more than the tolerance, keep their whole claim (near-miss, boundary).
func TestAForcedRunDrawingLessLeavesWhatItDoesNotDraw(t *testing.T) {
	p := rs.New(t, uncommandedSetup).Params()
	// Enough for the forced run at its most and the other part-way.
	surplus := p.MaxW + p.FloorW + 10*p.StepW
	whole := quantised(surplus-p.MaxW, p)
	for _, c := range []struct {
		name  string
		drawW float64
		freed bool
	}{
		{"near-miss: it draws all it is offered", 0, false},
		{"boundary: short by the tolerance", p.MaxW - p.ToleranceW, false},
		{"positive: it draws far less", 1000, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := rs.New(t, uncommandedSetup)
			if c.drawW > 0 {
				r.Cap(c.drawW)
			}
			if err := r.AskForced(p.MaxW, time.Hour); err != nil {
				t.Fatal(err)
			}
			r.SetSurplus(surplus)
			r.Run(15 * time.Minute)
			got := r.Second().LevelW()
			if !c.freed && got > whole+p.StepW {
				t.Errorf("the other load is offered %v W, want about %v W beside the whole claim", got, whole)
			}
			if c.freed && got < p.MaxW {
				t.Errorf("the other load is offered %v W, want its most %v W out of what the forced run leaves of %v W", got, p.MaxW, surplus)
			}
		})
	}
}
