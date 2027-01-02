package continuous

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/site"
)

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: the one place a reduction
// reads a reading's excess. A load at its floor is stopped only for what no
// load's power above its floor covers, and guaranteed draw is lowered only
// for what stopping cannot.
func TestALoadIsStoppedOnlyForWhatNothingAboveAFloorCovers(t *testing.T) {
	s := Share{Set: true, Self: Peer{LevelW: 1400, FloorW: 1400}, Others: []Peer{{LevelW: 2400, SpareW: 1000, FloorW: 1400}}}
	held := s
	held.Self.Held = true
	busy := s
	busy.Others = []Peer{{LevelW: 2400, SpareW: 1000, FloorW: 1400, Busy: true}}
	for _, c := range []struct {
		name   string
		s      Share
		excess float64
		p      path
		want   float64
	}{
		{"covered by the other's spare", s, 999, pathLimit, 0},
		{"boundary: exactly its spare", s, 1000, pathLimit, 0},
		{"one watt beyond it stops this one", s, 1001, pathLimit, 1},
		{"a cap leaves a protected load running", held, 1001, pathCap, 0},
		{"the import limit does not", held, 1001, pathLimit, 1},
		{"a load inside its interval cannot give now", busy, 500, pathCap, 500},
		{"it can still be turned down by a cut", busy, 500, pathCut, 0},
		{"already given", Share{Set: true, GivenW: 500, Self: s.Self}, 500, pathLimit, 0},
		{"unshared: the whole excess", Share{}, 500, pathLimit, 500},
	} {
		if got := c.s.owed(c.excess, c.p); got != c.want {
			t.Errorf("%s: owed %v W, want %v W", c.name, got, c.want)
		}
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a floor hold counts no
// import another's stop will meet; members of one rank both count it where one
// stop would not cover it.
func TestAFloorHoldCountsOnlyImportNoOtherIsGivingUp(t *testing.T) {
	for _, c := range []struct {
		name          string
		equal         bool
		importW, want float64
	}{
		{"lower rank: its claim comes off", false, 1600, 200},
		{"lower rank: its claim covers it", false, 1400, 0},
		{"equal rank: one stop covers it", true, 1399, 0},
		{"equal rank, boundary: exactly covered", true, 1400, 0},
		{"equal rank, one watt beyond: both count it all", true, 1401, 1401},
	} {
		s := Share{Set: true, Others: []Peer{{HoldW: 1400, Equal: c.equal}}}
		if got := s.holdImport(c.importW); got != c.want {
			t.Errorf("%s: counts %v W of %v W, want %v W", c.name, got, c.importW, c.want)
		}
	}
}

// REQ-CAP-REDUCTION-001.C3, DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a
// lowest-ranked load a protection forbids a stop gives nothing from its floor
// under a cap, so the rank above takes the whole excess (boundary: at its
// floor); one watt above its floor it gives that watt first, and no more
// (near-miss).
func TestAProtectedLoadGivesOnlyWhatIsAboveItsFloor(t *testing.T) {
	const floorW, excessW = 1400.0, 500.0
	for _, aboveW := range []float64{0, 1} {
		higher := Peer{LevelW: 3000, SpareW: 1600, FloorW: floorW}
		low := Peer{LevelW: floorW + aboveW, SpareW: aboveW, FloorW: floorW, Held: true}
		first := Share{Set: true, Self: low, Others: []Peer{higher}}.owed(excessW, pathCap)
		next := Share{Set: true, Self: higher, GivenW: first}.owed(excessW, pathCap)
		if first != aboveW || next != excessW-aboveW {
			t.Errorf("%v W above the held load's floor: it owes %v W and the rank above %v W, want %v and %v", aboveW, first, next, aboveW, excessW-aboveW)
		}
	}
}

// REQ-CAP-REDUCTION-001.C3: a load holding guaranteed draw, decided before a
// busy one, leaves it the surplus it will still give; a load drawing surplus
// takes what the busy one cannot.
func TestAGuaranteedLoadLeavesABusyLoadItsSurplus(t *testing.T) {
	busy := Peer{LevelW: 2400, SpareW: 1000, FloorW: 1400, Busy: true}
	for _, c := range []struct {
		name string
		self Peer
		want float64
	}{
		{"positive: guaranteed draw", Peer{LevelW: 2000}, 0},
		{"near-miss: surplus only", Peer{LevelW: 2000, SpareW: 600, FloorW: 1400}, 500},
	} {
		s := Share{Set: true, Self: c.self, Others: []Peer{busy}}
		if got := s.owed(500, pathCap); got != c.want {
			t.Errorf("%s: owed %v W of 500, want %v", c.name, got, c.want)
		}
	}
}

// REQ-CAP-REDUCTION-001.C3: inside its interval between reductions a load
// still gives its surplus-drawn power, on a reading that shows its last cut,
// where a load still to be decided holds guaranteed draw; with none such, or
// a reading the cut may not be in, it waits.
func TestTheIntervalDoesNotPutGuaranteedDrawBeforeSurplus(t *testing.T) {
	cfg := Config{FloorW: 1400, MaxW: 4000, StepW: 100, CapTime: 10 * time.Second,
		CapInterval: 30 * time.Second, ResponseTime: 5 * time.Second}
	at := time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC)
	stretch := CapStretch{OverSince: at.Add(-time.Minute), CutAt: at}
	for _, c := range []struct {
		name  string
		after time.Duration
		other Peer
		cut   bool
	}{
		{"positive: the other holds guaranteed draw", 10 * time.Second, Peer{LevelW: 3000}, true},
		{"near-miss: the other draws spare sun only", 10 * time.Second, Peer{LevelW: 3000, SpareW: 1600, FloorW: 1400}, false},
		{"boundary: a reading at the response time", cfg.ResponseTime, Peer{LevelW: 3000}, false},
	} {
		now := at.Add(c.after)
		in := Inputs{CapW: 3000, ImportLimit: true, GridFresh: true, Grid: site.Reading{Value: 5000, Received: now},
			Shed: Share{Set: true, Self: Peer{LevelW: 1400, FloorW: 1400}, Others: []Peer{c.other}}}
		got, cut, _ := cfg.ReduceFor(in, 1400, stretch, now)
		if cut != c.cut || c.cut && got != 0 {
			t.Errorf("%s: %v W, cut %v, want cut %v", c.name, got, cut, c.cut)
		}
	}
}
