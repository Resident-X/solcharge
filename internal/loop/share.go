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
	peers := make([]continuous.Peer, len(ps))
	known := make([]bool, len(ps))
	given := make([]float64, len(ps))
	for i, p := range ps {
		if p.claimed {
			continue // the check commands it: it counts for nothing
		}
		peers[i], known[i] = p.cfg.Sheddable(p.in, p.prev, now)
		peers[i].Held = known[i] && l.heldBy(p, now) != ""
		peers[i].Weight = p.in.Standing.Weight
		given[i] = p.cfg.PendingW(p.in, p.prev, now)
	}
	equal := func(i, j int) bool {
		return ps[j].in.Alloc.Rank == ps[i].in.Alloc.Rank && ps[j].in.Standing.Urgent == ps[i].in.Standing.Urgent
	}
	// What gives way before each load, from the reading and the command
	// record before anything is decided, so that it does not depend on what
	// this decision goes on to command.
	place := make([]int, len(ps))
	for n, i := range giveWay {
		place[i] = n
	}
	yield := make([]float64, len(ps))
	for i := range ps {
		for j := range ps {
			if j == i {
				continue
			}
			yield[i] += given[j]
			if !known[j] || peers[j].Missed {
				continue
			}
			yield[i] += peers[j].SpareW
			if place[j] < place[i] && !equal(i, j) && !peers[j].Held {
				yield[i] += peers[j].FloorW
			}
		}
	}
	decided := make([]bool, len(ps))
	for _, i := range giveWay {
		p := &ps[i]
		if known[i] {
			s := continuous.Share{Set: true, Self: peers[i], YieldW: yield[i]}
			for j := range ps {
				if j == i {
					continue
				}
				s.GivenW += given[j]
				// A load that has not followed is counted on for nothing.
				if !known[j] || peers[j].Missed {
					continue
				}
				q := peers[j]
				if decided[j] {
					// What it gave is counted; only what its hold stops is left,
					// and the guaranteed draw it holds.
					q = continuous.Peer{HoldW: q.HoldW, LevelW: max(q.LevelW-q.SpareW-q.FloorW, 0)}
				}
				q.Equal = equal(i, j)
				s.Others = append(s.Others, q)
			}
			p.in.Shed = s
		}
		decide(i)
		decided[i] = true
		if p.claimed || p.d.Command.Keep() {
			continue
		}
		cmdW, w := p.prev.Command.W(), p.d.Command.W()
		switch {
		case w > cmdW:
			given[i] = 0
		case w < cmdW && known[i] && !peers[i].Missed:
			given[i] = math.Max(given[i], peers[i].LevelW-w)
		}
		if known[i] && p.cfg.HeldAtFloor(p.next) {
			peers[i].HoldW = math.Min(peers[i].FloorW, w)
		}
	}
}
