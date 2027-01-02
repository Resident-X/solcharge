package loop

import (
	"math"
	"time"

	"github.com/Resident-X/solcharge/internal/core/continuous"
)

// decideShared runs each load's decision step, in give-way order, each told
// the other loads' part in the site reading's excess so that it is shared and
// never taken twice (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME). It is
// the one place that part is set. A site with one load has nothing to share.
// The caller holds mu.
func (l *Loop) decideShared(ps []pending, giveWay []int, now time.Time) {
	decide := func(i int) {
		p := &ps[i]
		p.d, p.next = l.steps[p.name].Decide(p.cfg, p.in, p.prev, now)
		l.lastD[p.name] = p.d
	}
	if len(ps) < 2 {
		for i := range ps {
			decide(i)
		}
		return
	}
	sh := l.newSharing(ps, giveWay, now)
	for _, i := range giveWay {
		p := &ps[i]
		if sh.known[i] {
			p.in.Shed = sh.shareOf(i)
		}
		decide(i)
		sh.record(i, *p)
	}
}

// sharing is what the loads' decisions tell each other about one excess.
type sharing struct {
	ps    []pending
	peers []continuous.Peer
	known []bool
	given []float64
	// yield is what gives way before each load.
	yield   []float64
	decided []bool
}

func (l *Loop) newSharing(ps []pending, giveWay []int, now time.Time) *sharing {
	sh := &sharing{ps: ps, peers: make([]continuous.Peer, len(ps)), known: make([]bool, len(ps)),
		given: make([]float64, len(ps)), yield: make([]float64, len(ps)), decided: make([]bool, len(ps))}
	for i, p := range ps {
		if p.claimed {
			continue // the check commands it: it counts for nothing
		}
		sh.peers[i], sh.known[i] = p.cfg.Sheddable(p.in, p.prev, now)
		sh.peers[i].Held = sh.known[i] && l.heldBy(p, now) != ""
		sh.peers[i].Weight = p.in.Standing.Weight
		sh.given[i] = p.cfg.PendingW(p.in, p.prev, now)
	}
	sh.sumYield(giveWay)
	return sh
}

// equal is whether loads i and j give way together.
func (sh *sharing) equal(i, j int) bool {
	return sh.ps[j].in.Alloc.Rank == sh.ps[i].in.Alloc.Rank && sh.ps[j].in.Standing.Urgent == sh.ps[i].in.Standing.Urgent
}

// sumYield sums what gives way before each load, from the reading and the
// command record before anything is decided, so that it does not depend on what
// this decision goes on to command.
func (sh *sharing) sumYield(giveWay []int) {
	place := make([]int, len(sh.ps))
	for n, i := range giveWay {
		place[i] = n
	}
	for i := range sh.ps {
		for j := range sh.ps {
			if j == i {
				continue
			}
			sh.yield[i] += sh.given[j]
			if !sh.known[j] || sh.peers[j].Missed {
				continue
			}
			sh.yield[i] += sh.peers[j].SpareW
			if place[j] < place[i] && !sh.equal(i, j) && !sh.peers[j].Held {
				sh.yield[i] += sh.peers[j].FloorW
			}
		}
	}
}

// shareOf is what load i is told of the other loads' part in the excess.
func (sh *sharing) shareOf(i int) continuous.Share {
	s := continuous.Share{Set: true, Self: sh.peers[i], YieldW: sh.yield[i]}
	for j := range sh.ps {
		if j == i {
			continue
		}
		s.GivenW += sh.given[j]
		// A load that has not followed is counted on for nothing.
		if !sh.known[j] || sh.peers[j].Missed {
			continue
		}
		q := sh.peers[j]
		if sh.decided[j] {
			// What it gave is counted; only what its hold stops is left,
			// and the guaranteed draw it holds.
			q = continuous.Peer{HoldW: q.HoldW, LevelW: max(q.LevelW-q.SpareW-q.FloorW, 0)}
		}
		q.Equal = sh.equal(i, j)
		s.Others = append(s.Others, q)
	}
	return s
}

// record takes up what load i's decision, p, gave, for the loads decided after
// it.
func (sh *sharing) record(i int, p pending) {
	sh.decided[i] = true
	if p.claimed || p.d.Command.Keep() {
		return
	}
	cmdW, w := p.prev.Command.W(), p.d.Command.W()
	switch {
	case w > cmdW:
		sh.given[i] = 0
	case w < cmdW && sh.known[i] && !sh.peers[i].Missed:
		sh.given[i] = math.Max(sh.given[i], sh.peers[i].LevelW-w)
	}
	if sh.known[i] && p.cfg.HeldAtFloor(p.next) {
		sh.peers[i].HoldW = math.Min(sh.peers[i].FloorW, w)
	}
}
