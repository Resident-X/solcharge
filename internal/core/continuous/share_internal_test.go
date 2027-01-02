package continuous

import "testing"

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

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME,
// REQ-FLOOR-HOLD-BOUND-001.C1: a hold waits past its bounds only while what
// other loads can still turn down, with what is already being given up, covers
// all the import on the reading.
func TestAHoldWaitsOnlyWhileOthersCoverTheImport(t *testing.T) {
	for _, c := range []struct {
		name          string
		spare, given  float64
		import_, want float64
	}{
		{"positive: spare covers it", 500, 0, 400, 1},
		{"positive: with what is given", 300, 200, 500, 1},
		{"near-miss: exactly covered", 500, 0, 500, 1},
		{"boundary: one watt short", 500, 0, 501, 0},
		{"nothing left to turn down", 0, 900, 500, 0},
	} {
		s := Share{Set: true, GivenW: c.given, Others: []Peer{{SpareW: c.spare}}}
		if got := s.holdWaits(c.import_); got != (c.want == 1) {
			t.Errorf("%s: waits %v", c.name, got)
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
