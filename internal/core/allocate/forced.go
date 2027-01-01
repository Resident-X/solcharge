package allocate

import (
	"math"
	"slices"
	"strings"
)

// A forced run turns down or stops other loads' surplus-drawn power at once,
// lowest rank first, as far as it needs for the highest level the site's limits
// allow it. It lowers no other forced run and no guaranteed draw, and stops no
// load against its device protections; nothing is raised until a reading shows
// the room (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).

// forcedSide is one site limit: what it leaves the loads in all, and what a
// watt of load i takes of it.
type forcedSide struct {
	total  float64
	per    func(i int) float64
	counts func(i int) float64
}

func forcedSides(room Room, loads []Load) []forcedSide {
	var out []forcedSide
	if room.HardA > 0 {
		out = append(out, forcedSide{total: room.HardA, per: func(i int) float64 { return loads[i].AmpsPerW },
			counts: func(i int) float64 { return loads[i].CountA }})
	}
	if room.Capped {
		out = append(out, forcedSide{total: room.CapW, per: func(int) float64 { return 1 },
			counts: func(i int) float64 { return loads[i].DrawW }})
	}
	return out
}

// makeRoomForForced lowers the grants of the loads a forced run takes room
// from, and tells a forced run that is kept down what holds the room and what
// ends the wait. No other load is given back what the run is to have.
func makeRoomForForced(room Room, loads []Load, order []int, grants []Grant) {
	sides := forcedSides(room, loads)
	var forced []int
	for _, i := range order {
		if l := loads[i]; l.Forced && l.AmpsPerW > 0 && l.ForcedW > 0 {
			forced = append(forced, i)
		}
	}
	if len(sides) == 0 || len(forced) == 0 {
		return
	}
	// plan is what each load is counted at once what it is told is done: a load
	// that can be reduced at its command, any other at what it draws.
	plan := make([]float64, len(loads))
	lowest := make([]float64, len(loads))
	for i, l := range loads {
		plan[i] = l.CmdW
		switch {
		case l.Forced || l.CannotReduce || l.holdsFloor():
			lowest[i] = l.CmdW
		case l.Protected:
			lowest[i] = math.Min(math.Max(l.FloorW, l.GuaranteedW), l.CmdW)
		default:
			lowest[i] = math.Min(l.GuaranteedW, l.CmdW)
		}
	}
	used := func(s forcedSide, i int) float64 {
		l := loads[i]
		switch {
		case l.AmpsPerW <= 0:
			return 0
		case l.Forced || l.CannotReduce:
			return math.Max(s.counts(i), plan[i]*s.per(i))
		}
		return plan[i] * s.per(i)
	}
	// over is what the side is short of for load f to draw w.
	over := func(s forcedSide, f int, w float64) float64 {
		sum := math.Max(w*s.per(f), used(s, f)) - s.total
		for i := range loads {
			if i != f {
				sum += used(s, i)
			}
		}
		return sum
	}
	lowestFirst := slices.Clone(order)
	slices.Reverse(lowestFirst)
	var first string
	for _, f := range forced {
		l := loads[f]
		// The most it could be given with every other load at its lowest.
		most := l.ForcedW
		for _, s := range sides {
			left := s.total
			for i := range loads {
				switch {
				case i == f:
				case loads[i].Forced || loads[i].CannotReduce:
					left -= used(s, i)
				case loads[i].AmpsPerW > 0:
					left -= lowest[i] * s.per(i)
				}
			}
			most = math.Min(most, left/s.per(f))
		}
		level := floorOrOff(l, most+roomEps)
		if level > l.CmdW {
			// Turned down above their floors first, then stopped.
			for _, stop := range []bool{false, true} {
				for _, i := range lowestFirst {
					o := loads[i]
					if i == f || o.AmpsPerW <= 0 || !(plan[i] > lowest[i]) {
						continue
					}
					need := 0.0
					for _, s := range sides {
						need = math.Max(need, over(s, f, level)/s.per(i))
					}
					if !(need > roomEps) {
						break
					}
					to := plan[i] - need
					if o.StepW > 0 {
						to = math.Floor((to+roomEps)/o.StepW) * o.StepW
					}
					switch {
					case !stop:
						to = math.Max(to, math.Max(o.FloorW, lowest[i]))
					case to < o.FloorW-roomEps:
						to = lowest[i]
					}
					plan[i] = math.Max(math.Min(to, plan[i]), lowest[i])
				}
			}
		}
		// Kept down: what holds the room, and what ends the wait.
		if level < l.ForcedW-math.Max(l.StepW, 1)/2 || level > l.CmdW {
			grants[f].Holder = holderWords(loads, f, plan, level)
		}
		plan[f] = math.Max(level, l.CmdW)
		if first == "" && level > 0 {
			first = l.Name
		}
	}
	if first == "" {
		return
	}
	// What is left beside the runs and what the others keep is all that any of
	// them may be raised or started into, in raise order.
	free := make([]float64, len(sides))
	for k, s := range sides {
		free[k] = s.total
		for i := range loads {
			free[k] -= used(s, i)
		}
	}
	for _, i := range order {
		l, g := loads[i], &grants[i]
		if l.Forced || l.AmpsPerW <= 0 || l.CannotReduce || l.holdsFloor() || !(l.ClaimW > 0) {
			continue
		}
		bound := math.Inf(1)
		for k, s := range sides {
			bound = math.Min(bound, plan[i]+math.Max(free[k], 0)/s.per(i))
		}
		cut := plan[i] < l.CmdW
		if !cut && !(bound < l.ClaimW-math.Max(l.StepW, 1)/2) {
			continue
		}
		most := math.Max(floorOrOff(l, bound+roomEps), plan[i])
		// Where something else keeps it lower still, that is what it is told.
		if !cut && g.CeilW < most-roomEps {
			continue
		}
		g.CeilW = math.Min(g.CeilW, most)
		for k, s := range sides {
			free[k] -= math.Max(g.CeilW-plan[i], 0) * s.per(i)
		}
		if g.Wait == WaitProtection {
			continue
		}
		// A share of a site limit, as any other: a bar on the load is told
		// ahead of it.
		if g.Wait != WaitRoom && g.Wait != WaitCapRoom {
			g.Wait = WaitRoom
			if !(room.HardA > 0) {
				g.Wait = WaitCapRoom
			}
		}
		switch {
		case g.CeilW > 0:
			g.Why = "turned down to make room for " + first + "'s forced run"
		case l.CmdW > 0:
			g.Why = "turned off to make room for " + first + "'s forced run"
		default:
			g.Why = "waiting: " + first + "'s forced run is using the power the site allows"
		}
	}
}

// holderWords says what holds the room forced run f, given level watts, waits
// for, and what ends the wait, in the household's words; empty where no other
// load holds it.
func holderWords(loads []Load, f int, plan []float64, level float64) string {
	l := loads[f]
	then := "It can start"
	if level > 0 || l.CmdW > 0 {
		then = "It can draw more"
	}
	var out []string
	if level < l.ForcedW-math.Max(l.StepW, 1)/2 {
		for i, o := range loads {
			if i == f || o.AmpsPerW <= 0 || !(plan[i] > 0 || o.DrawW > 0) {
				continue
			}
			switch {
			case o.Forced:
				out = append(out, o.Name+"'s forced run is using it. "+then+" when that run ends.")
			case o.CannotReduce:
				out = append(out, o.Name+" is drawing power and cannot be turned down. "+then+" when it draws less.")
			case o.Protected && o.HeldBy != "":
				out = append(out, o.Name+" "+o.HeldBy+". "+then+" after that.")
			case o.GuaranteedW > 0:
				out = append(out, o.Name+" is drawing power its schedule guarantees. "+then+" when that ends.")
			}
		}
	}
	if len(out) == 0 {
		var turning []string
		for i, o := range loads {
			if i != f && !o.Forced && o.AmpsPerW > 0 && o.CountA > plan[i]*o.AmpsPerW+math.Max(o.StepW, 1)*o.AmpsPerW {
				turning = append(turning, o.Name)
			}
		}
		if len(turning) > 0 && level > l.CmdW {
			out = append(out, strings.Join(turning, " and ")+" is being turned down for it. "+then+" once the meter shows the room.")
		}
	}
	return strings.Join(out, " ")
}
