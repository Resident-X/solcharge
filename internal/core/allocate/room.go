package allocate

import "math"

// Room is what the site's limits leave the loads to share
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME): the site's hard limit in
// amps, zero for none, against which each load is counted at its CountA; and
// the lowest import cap in force as the watts the loads may draw in total,
// under which guaranteed draw and forced runs alone have a claim, Capped false
// for none.
type Room struct {
	HardA  float64
	Capped bool
	CapW   float64
}

func (r Room) any() bool { return r.HardA > 0 || r.Capped }

const roomEps = 1e-6

// budget is the room of the hard limit left for surplus-drawn power.
type budget struct {
	// leftA is the room no load has taken or had reserved for it.
	leftA float64
	// heldA is, per load, what is still reserved of the floor its protection
	// keeps it at. What the load takes comes out of this first, so its floor is
	// counted once however it takes it, and no other load can take it.
	heldA []float64
	// extraW is, per load, how much above its guaranteed entitlement it claims.
	extraW []float64
}

// useA is the amps load i's share of v watts takes of the room: no more than
// it claims.
func (b *budget) useA(loads []Load, i int, v float64) float64 {
	if b == nil {
		return 0
	}
	return math.Max(math.Min(v, b.extraW[i]), 0) * loads[i].AmpsPerW
}

// costA is what load i taking a amps takes of the room left: what is above
// what is still reserved for it.
func (b *budget) costA(i int, a float64) float64 {
	return math.Max(a-b.heldA[i], 0)
}

// take counts a amps of the room as load i's, its reservation used first.
func (b *budget) take(i int, a float64) {
	b.leftA -= b.costA(i, a)
	b.heldA[i] = math.Max(b.heldA[i]-a, 0)
}

// fitsW is the most of the room left load i could be given, in watts.
func (b *budget) fitsW(loads []Load, i int) float64 {
	if b == nil || !(loads[i].AmpsPerW > 0) || math.IsInf(b.leftA, 1) {
		return math.Inf(1)
	}
	return math.Max(b.leftA+b.heldA[i], 0) / loads[i].AmpsPerW
}

// floorOrOff is w in whole steps rounded down, nothing where that is below the
// floor.
func floorOrOff(l Load, w float64) float64 {
	w = roundDown(w, l.StepW)
	if w < l.FloorW-roomEps || w < 0 {
		return 0
	}
	return w
}

// entitleGuaranteed gives the room to forced runs, then to the other
// guaranteed draws in rank order, urgent first, from the whole room whatever
// the loads now occupy. It is what each is entitled to under the limits, in
// watts, with the room of the hard limit left for surplus-drawn power. What a
// claim below the guaranteed draw cuts is the room taken, not the draw.
func entitleGuaranteed(room Room, loads []Load, order []int) ([]float64, *budget) {
	n := len(loads)
	g := make([]float64, n)
	b := &budget{leftA: math.Inf(1), heldA: make([]float64, n), extraW: make([]float64, n)}
	capLeft := math.Inf(1)
	if room.Capped {
		capLeft = room.CapW
	}
	if room.HardA > 0 {
		b.leftA = room.HardA
	}
	for _, l := range loads {
		countedW := 0.0
		if l.AmpsPerW > 0 {
			countedW = l.CountA / l.AmpsPerW
		}
		switch {
		case !(l.ClaimW > 0):
			// It claims nothing: what it is counted at comes off first.
			b.leftA -= l.CountA
			capLeft -= l.DrawW
		case countedW > l.CmdW+math.Max(l.StepW, 1):
			// It draws above its command: that costs what it draws.
			b.leftA -= l.CountA - l.CmdW*l.AmpsPerW
		}
	}
	forcedFirst := make([]int, 0, n)
	for _, i := range order {
		if loads[i].Forced {
			forcedFirst = append(forcedFirst, i)
		}
	}
	for _, i := range order {
		if !loads[i].Forced {
			forcedFirst = append(forcedFirst, i)
		}
	}
	// A load its protection forbids a stop keeps its floor.
	for i, l := range loads {
		if l.Protected && l.ClaimW > 0 && !l.Forced {
			b.heldA[i] = l.FloorW * l.AmpsPerW
			b.leftA -= b.heldA[i]
		}
	}
	for _, i := range forcedFirst {
		l := loads[i]
		want := math.Min(l.GuaranteedW, l.ClaimW)
		if !(want > 0) || l.Satisfied && l.CmdW > 0 {
			g[i] = math.Max(l.GuaranteedW, 0)
			if !(l.ClaimW > 0) {
				g[i] = 0
			}
			continue
		}
		want = math.Min(want, capLeft)
		want = math.Min(want, b.fitsW(loads, i)+roomEps)
		// Held to the room only where the room cuts it: what its own bounds
		// keep it to leaves its guaranteed draw as it is.
		if asked := math.Min(l.GuaranteedW, l.ClaimW); want < asked-roomEps {
			g[i] = floorOrOff(l, want)
		} else {
			g[i] = asked
		}
		capLeft -= g[i]
		b.take(i, g[i]*l.AmpsPerW)
	}
	// A load held at its floor by being satisfied claims its floor.
	for i, l := range loads {
		if l.holdsFloor() && l.ClaimW > 0 {
			b.take(i, math.Min(l.FloorW, l.ClaimW)*l.AmpsPerW)
		}
	}
	for i, l := range loads {
		b.extraW[i] = math.Max(l.ClaimW-g[i], 0)
	}
	return g, b
}

// fitNow holds each load to what fits beside the others as they are counted
// now, forced runs asking first and then the others in raise order, each taking
// from the same free room. A load that may draw no more than it does is left.
func fitNow(room Room, loads []Load, raise []int, grants []Grant) {
	if !(room.HardA > 0) {
		return
	}
	free := room.HardA
	for _, l := range loads {
		free -= l.CountA
	}
	ask := make([]int, 0, len(raise))
	for _, i := range raise {
		if loads[i].Forced {
			ask = append(ask, i)
		}
	}
	for _, i := range raise {
		if !loads[i].Forced {
			ask = append(ask, i)
		}
	}
	for _, i := range ask {
		l, g := loads[i], &grants[i]
		if !(l.AmpsPerW > 0) || !(l.ClaimW > 0) || l.unwaited {
			continue
		}
		most := math.Min(g.CeilW, l.ClaimW)
		now := math.Max(l.CountA, l.CmdW*l.AmpsPerW)
		if !(most > l.CmdW) {
			continue
		}
		fits := (now + math.Max(free, 0)) / l.AmpsPerW
		if most > fits+roomEps {
			low := math.Max(floorOrOff(l, fits+roomEps), l.CmdW)
			g.CeilW = low
			if g.Wait != WaitRoom && g.Wait != WaitGiveWay {
				g.Wait, g.Why = WaitGiveWay, "waiting for room under the site's hard limit"
			}
			most = low
		}
		free -= math.Max(most*l.AmpsPerW-now, 0)
	}
}
