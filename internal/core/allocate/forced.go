package allocate

import (
	"math"
	"slices"
	"strings"

	"github.com/Resident-X/solcharge/internal/core/continuous"
)

// A forced run turns down or stops other loads' surplus-drawn power at once,
// lowest rank first, as far as it needs for the highest level the site's limits
// allow it. It lowers no other forced run and no guaranteed draw, and stops no
// load against its device protections; nothing is raised until a reading shows
// the room (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).

// stuck is a load a forced run cannot take room from: one that cannot be
// lowered, or has not followed being lowered. It is counted at what it draws.
func (l Load) stuck() bool { return l.CannotReduce || l.NotFollowing }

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
// ends the wait. No other load is given back what the run is to have. turned is
// the loads already turned down for a run, and now is filled with those that
// still are.
func makeRoomForForced(room Room, loads []Load, order []int, grants []Grant, turned, now map[string]bool) {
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
	p := newForcedPlan(sides, loads)
	lowestFirst := slices.Clone(order)
	slices.Reverse(lowestFirst)
	var first string
	for _, f := range forced {
		l := loads[f]
		level := floorOrOff(l, p.mostFor(f)+roomEps)
		if level > l.CmdW {
			p.turnDownTogether(f, level, lowestFirst)
			p.turnDownInTurn(f, level, lowestFirst)
		}
		// Kept down: what holds the room, and what ends the wait.
		if level < l.ForcedW-math.Max(l.StepW, 1)/2 || level > l.CmdW {
			grants[f].Holder = holderWords(loads, f, p.plan, level, turned)
		}
		p.plan[f] = math.Max(level, l.CmdW)
		if first == "" && level > 0 {
			first = l.Name
		}
	}
	if first == "" {
		return
	}
	p.holdToRoom(room, order, forced, first, grants, turned, now)
}

// forcedPlan is the site's limits, the loads, and what each is counted at
// while room is made for the forced runs.
type forcedPlan struct {
	sides []forcedSide
	loads []Load
	// plan is what each load is counted at once what it is told is done: a load
	// that can be reduced at its command, any other at what it draws.
	plan   []float64
	lowest []float64
}

func newForcedPlan(sides []forcedSide, loads []Load) *forcedPlan {
	p := &forcedPlan{sides: sides, loads: loads, plan: make([]float64, len(loads)), lowest: make([]float64, len(loads))}
	for i, l := range loads {
		p.plan[i] = l.CmdW
		p.lowest[i] = lowestForRun(l)
	}
	return p
}

// lowestForRun is the least a forced run can leave load l commanded at.
func lowestForRun(l Load) float64 {
	switch {
	case l.Forced || l.stuck() || l.holdsFloor():
		return l.CmdW
	case l.Protected:
		return math.Min(math.Max(l.FloorW, l.GuaranteedW), l.CmdW)
	}
	return math.Min(l.GuaranteedW, l.CmdW)
}

// used is what load i takes of side s as planned.
func (p *forcedPlan) used(s forcedSide, i int) float64 {
	l := p.loads[i]
	switch {
	case l.AmpsPerW <= 0:
		return 0
	case l.Forced || l.stuck():
		return math.Max(s.counts(i), p.plan[i]*s.per(i))
	}
	return p.plan[i] * s.per(i)
}

// over is what the side is short of for load f to draw w.
func (p *forcedPlan) over(s forcedSide, f int, w float64) float64 {
	sum := math.Max(w*s.per(f), p.used(s, f)) - s.total
	for i := range p.loads {
		if i != f {
			sum += p.used(s, i)
		}
	}
	return sum
}

// mostFor is the most forced run f could be given with every other load at its
// lowest.
func (p *forcedPlan) mostFor(f int) float64 {
	most := p.loads[f].ForcedW
	for _, s := range p.sides {
		left := s.total
		for i := range p.loads {
			switch {
			case i == f:
			case p.loads[i].Forced || p.loads[i].stuck():
				left -= p.used(s, i)
			case p.loads[i].AmpsPerW > 0:
				left -= p.lowest[i] * s.per(i)
			}
		}
		most = math.Min(most, left/s.per(f))
	}
	return most
}

// need is what load i would have to give up for forced run f to draw level.
func (p *forcedPlan) need(f int, level float64, i int) float64 {
	n := 0.0
	for _, s := range p.sides {
		n = math.Max(n, p.over(s, f, level)/s.per(i))
	}
	return n
}

// gives is whether forced run f can take room from load i.
func (p *forcedPlan) gives(f, i int) bool {
	return i != f && p.loads[i].AmpsPerW > 0 && p.plan[i] > p.lowest[i]
}

// stepped is w watts rounded down to a whole step of load i.
func (p *forcedPlan) stepped(i int, w float64) float64 {
	if step := p.loads[i].StepW; step > 0 {
		return math.Floor((w+roomEps)/step) * step
	}
	return w
}

// turnDownTogether turns loads down above their floors for forced run f:
// members of one rank are turned down together, by their weights.
func (p *forcedPlan) turnDownTogether(f int, level float64, lowestFirst []int) {
	for k := 0; k < len(lowestFirst); {
		var rank []int
		first := p.loads[lowestFirst[k]]
		for ; k < len(lowestFirst) && p.loads[lowestFirst[k]].Rank == first.Rank && p.loads[lowestFirst[k]].Urgent == first.Urgent; k++ {
			if i := lowestFirst[k]; p.gives(f, i) {
				rank = append(rank, i)
			}
		}
		if len(rank) == 0 || !(p.need(f, level, rank[0]) > roomEps) {
			continue
		}
		p.share(rank, p.need(f, level, rank[0]))
	}
}

// share takes want watts from the members of one rank, by their weights.
func (p *forcedPlan) share(rank []int, want float64) {
	loads, plan, lowest := p.loads, p.plan, p.lowest
	peers := make([]continuous.Peer, len(rank))
	for x, i := range rank {
		peers[x] = continuous.Peer{LevelW: plan[i], Weight: loads[i].Weight,
			SpareW: math.Max(plan[i]-math.Max(loads[i].FloorW, lowest[i]), 0)}
	}
	for x, i := range rank {
		part := continuous.Together(peers[x], slices.Delete(slices.Clone(peers), x, x+1), want)
		if part > 0 {
			to := math.Max(p.stepped(i, plan[i]-part), math.Max(loads[i].FloorW, lowest[i]))
			plan[i] = math.Max(math.Min(to, plan[i]), lowest[i])
		}
	}
}

// turnDownInTurn takes what forced run f still needs from one load after
// another, stopping a load that cannot give it above its floor.
func (p *forcedPlan) turnDownInTurn(f int, level float64, lowestFirst []int) {
	for _, i := range lowestFirst {
		if !p.gives(f, i) || !(p.need(f, level, i) > roomEps) {
			continue
		}
		to := p.stepped(i, p.plan[i]-p.need(f, level, i))
		if to < p.loads[i].FloorW-roomEps {
			to = p.lowest[i]
		}
		p.plan[i] = math.Max(math.Min(to, p.plan[i]), p.lowest[i])
	}
}

// holdToRoom keeps every other load to what is left beside the forced runs,
// and tells each one it holds; first names the run it is held for.
func (p *forcedPlan) holdToRoom(room Room, order, forced []int, first string, grants []Grant, turned, now map[string]bool) {
	sides, loads, plan := p.sides, p.loads, p.plan
	// What is left beside the runs and what the others keep is all that any of
	// them may be raised or started into, in raise order.
	free := make([]float64, len(sides))
	for k, s := range sides {
		free[k] = s.total
		for i := range loads {
			free[k] -= p.used(s, i)
		}
	}
	// What the runs themselves hold of each side.
	runs := make([]float64, len(sides))
	for k, s := range sides {
		for _, f := range forced {
			runs[k] += p.used(s, f)
		}
	}
	for _, i := range order {
		l, g := loads[i], &grants[i]
		if l.Forced || l.AmpsPerW <= 0 || l.CannotReduce || l.holdsFloor() || !(l.ClaimW > 0) {
			continue
		}
		// The most it can have beside the runs, and were they to hold nothing.
		bound, without := math.Inf(1), math.Inf(1)
		for k, s := range sides {
			bound = math.Min(bound, plan[i]+math.Max(free[k], 0)/s.per(i))
			without = math.Min(without, plan[i]+math.Max(free[k]+runs[k], 0)/s.per(i))
		}
		cut := plan[i] < l.CmdW
		if !cut && !(bound < l.ClaimW-math.Max(l.StepW, 1)/2) {
			continue
		}
		// A load says it was turned down only where it was, for as long as it
		// is held there.
		down := cut || turned[l.Name]
		most := math.Max(floorOrOff(l, bound+roomEps), plan[i])
		// Where something else keeps it lower still, that is what it is told.
		if !cut && g.CeilW < most-roomEps {
			continue
		}
		if down {
			now[l.Name] = true
		}
		// A run is told as the reason only where it is what lowers the load.
		byRun := cut || floorOrOff(l, without+roomEps) > most
		g.CeilW = math.Min(g.CeilW, most)
		for k, s := range sides {
			free[k] -= math.Max(g.CeilW-plan[i], 0) * s.per(i)
		}
		if g.Wait == WaitProtection || !byRun {
			continue
		}
		// A share of a site limit, as any other: a bar on the load is told
		// ahead of it.
		g.Wait = roomWait(g.Wait, room)
		g.Why = heldForRun(l, g.CeilW, down, first)
	}
}

// heldForRun says why load l, left ceil watts, is kept down for first's run.
func heldForRun(l Load, ceil float64, down bool, first string) string {
	switch {
	case ceil > 0 && l.NotFollowing:
		return "held while " + first + "'s forced run needs the room: it was asked to turn down and has not"
	case ceil > 0 && down:
		return "turned down to make room for " + first + "'s forced run"
	case ceil > 0:
		return "held lower because of " + first + "'s forced run"
	case down:
		return "turned off to make room for " + first + "'s forced run"
	}
	return "waiting: " + first + "'s forced run is using the power the site allows"
}

// roomWait is the wait of a load kept down by a site limit.
func roomWait(w Wait, room Room) Wait {
	switch {
	case w == WaitRoom || w == WaitCapRoom:
		return w
	case room.HardA > 0:
		return WaitRoom
	}
	return WaitCapRoom
}

// holderWords says what holds the room forced run f, given level watts, waits
// for, and what ends the wait, in the household's words; empty where no other
// load holds it.
func holderWords(loads []Load, f int, plan []float64, level float64, turned map[string]bool) string {
	l := loads[f]
	then := "It can start"
	if level > 0 || l.CmdW > 0 {
		then = "It can draw more"
	}
	var out []string
	if level < l.ForcedW-math.Max(l.StepW, 1)/2 {
		for i, o := range loads {
			// A load is named for the room its command or its draw is counted
			// at, whether or not it draws.
			if i == f || o.AmpsPerW <= 0 || !(o.CmdW > 0 || o.DrawW > 0 || o.CountA > 0) {
				continue
			}
			if w := holds(o, then); w != "" {
				out = append(out, w)
			}
		}
	}
	if len(out) == 0 {
		turning := turningDown(loads, f, plan, turned)
		if len(turning) > 0 && level > l.CmdW {
			out = append(out, strings.Join(turning, " and ")+" is being turned down for it. "+then+" once the meter shows the room.")
		}
	}
	return strings.Join(out, " ")
}

// holds says how load o holds the room a forced run waits for, and what ends
// the wait; then is what the run can do after it. Empty where o does not.
func holds(o Load, then string) string {
	switch {
	case o.Forced:
		return o.Name + "'s forced run is using it. " + then + " when that run ends."
	case o.CannotReduce && o.DrawW > 0:
		return o.Name + " is drawing power and cannot be turned down. " + then + " when it draws less."
	case o.CannotReduce:
		return o.Name + " may be drawing power and cannot be turned down. " + then + " when it draws less."
	case o.NotFollowing:
		return o.Name + " was asked to turn down and has not. " + then + " when it does."
	// The run does not withdraw a satisfied load's offer
	// (DEC-SATISFIED-LOAD-HOLDS-MINIMUM-OFFER-AND-PASSES-SPARE-DOWN).
	case o.holdsFloor():
		return o.Name + " is not taking power and is still offered some so it can resume. " + then + " when " + o.Name + " is stopped or unplugged."
	case o.Protected && o.HeldBy != "":
		return o.Name + " " + o.HeldBy + ". " + then + " after that."
	case o.GuaranteedW > 0:
		return "Power promised to " + o.Name + " is holding it. " + then + " when that ends."
	}
	return ""
}

// turningDown names the loads being turned down for forced run f.
func turningDown(loads []Load, f int, plan []float64, turned map[string]bool) []string {
	var turning []string
	for i, o := range loads {
		// Only a load this run has lowered, now or before, is being turned
		// down for it.
		if i != f && !o.Forced && !o.stuck() && (plan[i] < o.CmdW || turned[o.Name]) && o.DrawW > 0 && o.AmpsPerW > 0 && o.CountA > plan[i]*o.AmpsPerW+math.Max(o.StepW, 1)*o.AmpsPerW {
			turning = append(turning, o.Name)
		}
	}
	return turning
}
