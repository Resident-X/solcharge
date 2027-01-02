package continuous

import "math"

// Share is how one reading's excess is shared with the site's other loads, as
// one load's decision reads it (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
// Loads are decided in give-way order, lowest rank first and urgent demands
// last. The zero value shares nothing: the load takes the whole excess, as a
// site's only load does.
type Share struct {
	Set bool
	// GivenW is what the other loads are already giving up of this reading:
	// reductions commanded that the reading cannot yet show, and those
	// decided earlier in this decision.
	GivenW float64
	// YieldW is the surplus-drawn power the other loads give up before this
	// load is stopped, as the reading and the command record show it before
	// anything is decided: reductions the reading cannot yet show, every
	// load's power above its floor and guaranteed draw, and the floor of a
	// load ranked below this one that may be stopped. Only loads that can be
	// relied on and follow count. An equal's floor does not: neither goes
	// before the other.
	YieldW float64
	// Self is what this load can still give, and Others what each load still
	// to be decided can.
	Self   Peer
	Others []Peer
}

// Peer is what one load can still give of an excess, in watts.
type Peer struct {
	// LevelW is what the load is drawing under its command; SpareW the part
	// above both its floor and its guaranteed draw, and FloorW the surplus
	// part of its floor, given only by stopping it.
	LevelW, SpareW, FloorW float64
	// Held is a load a device protection forbids a stop: only the site's
	// import limit stops it. Busy is one still inside the interval between
	// reductions for an import cap.
	Held, Busy bool
	// Equal is a load of the same rank as the one being decided, and Weight
	// its weight in the rank.
	Equal  bool
	Weight float64
	// Missed is a load that has not followed a reduction: it is still asked,
	// and is counted on for nothing by any other.
	Missed bool
	// HoldW is what a load already held at its floor by the floor hold will
	// give up when that hold stops it.
	HoldW float64
}

// path is which reduction is taking the excess.
type path int

const (
	// pathCut is the cut on real import: it turns loads down and stops none.
	pathCut path = iota
	// pathCap is the reduction under a peak-import cap, and pathLimit under
	// the site's import limit, which stops a protected load too.
	pathCap
	pathLimit
)

// owed is this load's part of an excess of excessW: surplus-drawn power above
// the floor goes first, lowest rank first, members of a rank together by
// weight; then loads at their floor stop; guaranteed draw is lowered only
// where that is not enough. It is the one place a reduction reads the excess.
func (s Share) owed(excessW float64, p path) float64 {
	if !s.Set {
		return excessW
	}
	rem := excessW - s.GivenW
	if !(rem > 0) {
		return 0
	}
	floor := func(x Peer) float64 {
		if x.Held && p != pathLimit {
			return 0
		}
		return x.FloorW
	}
	var spare, floors float64
	var equals []Peer
	for _, o := range s.Others {
		// A busy load cannot give now, so the rest take what it would; but it
		// still gives its surplus before guaranteed draw is lowered
		// ([Share.beforeGuaranteed]).
		if p != pathCut && o.Busy && !(s.Self.guaranteedW() > 0) {
			continue
		}
		spare += o.SpareW
		floors += floor(o)
		if o.Equal && o.SpareW > 0 {
			equals = append(equals, o)
		}
	}
	x1 := math.Min(rem, s.Self.SpareW)
	if len(equals) > 0 && s.Self.SpareW > 0 {
		x1 = together(s.Self, equals, rem)
	}
	left := rem - s.Self.SpareW - spare
	x2 := math.Max(math.Min(left, floor(s.Self)), 0)
	x3 := math.Max(left-floor(s.Self)-floors, 0)
	return x1 + x2 + x3
}

// Together is self's part of rem given up with the equal loads of its rank
// (see together).
func Together(self Peer, equals []Peer, rem float64) float64 { return together(self, equals, rem) }

// together is self's part of rem given up with the equal loads: the levels
// left are in proportion to the weights, none below its floor while another is
// above its own.
func together(self Peer, equals []Peer, rem float64) float64 {
	group := append([]Peer{self}, equals...)
	var total, spare, hi float64
	for _, g := range group {
		total += g.LevelW
		spare += g.SpareW
		hi = math.Max(hi, g.LevelW/weightOf(g))
	}
	want := total - math.Min(rem, spare)
	at := func(g Peer, l float64) float64 {
		return math.Min(math.Max(l*weightOf(g), g.LevelW-g.SpareW), g.LevelW)
	}
	lo := 0.0
	for range 60 {
		mid, sum := (lo+hi)/2, 0.0
		for _, g := range group {
			sum += at(g, mid)
		}
		if sum > want {
			hi = mid
		} else {
			lo = mid
		}
	}
	// To a thousandth of a watt, so the search's residue rounds no step up.
	return math.Round((self.LevelW-at(self, lo))*1000) / 1000
}

func weightOf(p Peer) float64 {
	if p.Weight > 0 {
		return p.Weight
	}
	return 1
}

// guaranteedW is the part of what the load draws that is guaranteed draw.
func (p Peer) guaranteedW() float64 { return p.LevelW - p.SpareW - p.FloorW }

// beforeGuaranteed reports whether another load holds
// guaranteed draw, which what this one leaves of an excess would pass to:
// surplus-drawn power goes first, so this load's interval between reductions
// does not hold it back (REQ-CAP-REDUCTION-001.C3).
func (s Share) beforeGuaranteed() bool {
	for _, o := range s.Others {
		if o.guaranteedW() > 0 {
			return s.Set
		}
	}
	return false
}

// holdImport is the import the floor hold counts against this load: what no
// other load is giving up, can turn down first, or will give up when its own
// hold stops it, so one import does not stop two loads.
func (s Share) holdImport(importW float64) float64 {
	if !s.Set {
		return importW
	}
	importW -= s.GivenW
	for _, o := range s.Others {
		importW -= o.SpareW
		// Members of a rank stop together where one's stop would not cover
		// the import.
		if !o.Equal || o.HoldW >= importW {
			importW -= o.HoldW
		}
	}
	return math.Max(importW, 0)
}
