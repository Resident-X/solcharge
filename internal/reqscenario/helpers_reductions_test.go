package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// The scenarios of the reduction clauses drive a load that is forced to run
// (a forced request is the only way a guaranteed draw reaches the decision
// boundary today: a minimum-power allowance arrives with demands), so the
// guaranteed draw and the forced run of the clauses are one and the same here.

// capW is the cap the scenarios set, in watts of grid import.
const capW = 3000.0

// forcedW is the level the forced run asks for, below the cap.
const forcedW = 2300.0

// capKind is one of the two caps a load's import is held under: the site's
// import limit, set in the installation, and the standing policy's peak-import
// cap.
type capKind struct {
	name  string
	setup func(rs.Setup) rs.Setup
	arm   func(*rs.Rig)
}

var capKinds = []capKind{
	{"import limit", func(s rs.Setup) rs.Setup { s.ImportLimitW = "3000"; return s }, func(*rs.Rig) {}},
	{"peak cap", func(s rs.Setup) rs.Setup { return s }, func(r *rs.Rig) { r.PeakCap(capW) }},
}

// forcedUnder is a rig under the cap whose load has been running a forced run
// at forcedW for a minute.
func forcedUnder(t *testing.T, k capKind, s rs.Setup) *rs.Rig {
	t.Helper()
	r := rs.New(t, k.setup(s))
	k.arm(r)
	r.RequestForced(forcedW)
	r.Run(time.Minute)
	if r.LevelW() != forcedW || r.DrawW() != forcedW {
		t.Fatalf("the forced run is at %v W drawing %v W, want %v W", r.LevelW(), r.DrawW(), forcedW)
	}
	return r
}

// importAbove makes the house import so that the site's import is the cap and
// d watts more, with the load drawing level watts.
func importAbove(r *rs.Rig, level, d float64) { r.SetSurplus(level - (capW + d)) }
