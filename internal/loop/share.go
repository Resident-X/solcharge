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
	kept := make([]float64, len(ps))
	for i, p := range ps {
		if p.claimed {
			continue // the check commands it: it counts for nothing
		}
		peers[i], known[i] = p.cfg.Sheddable(p.in, p.prev, now)
		peers[i].Held = known[i] && l.heldBy(p, now) != ""
		peers[i].Weight = p.in.Standing.Weight
		given[i] = p.cfg.PendingW(p.in, p.prev, now)
	}
	decided := make([]bool, len(ps))
	for _, i := range giveWay {
		p := &ps[i]
		if known[i] {
			s := continuous.Share{Set: true, Self: peers[i]}
			for j, o := range ps {
				if j == i {
					continue
				}
				s.GivenW += given[j]
				// A load that has not followed is counted on for nothing.
				if !known[j] || peers[j].Missed {
					continue
				}
				q := peers[j]
				equal := o.in.Alloc.Rank == p.in.Alloc.Rank && o.in.Standing.Urgent == p.in.Standing.Urgent
				if decided[j] {
					// What it gave is counted; only what it still has is left.
					q = continuous.Peer{HoldW: q.HoldW, KeptW: kept[j]}
					if !equal && !peers[j].Held {
						q.KeptW += math.Min(peers[j].FloorW, o.d.Command.W())
					}
				}
				q.Equal = equal
				s.Others = append(s.Others, q)
			}
			p.in.Shed = s
		}
		decide(i)
		decided[i] = true
		if p.claimed || p.d.Command.Keep() {
			continue
		}
		if known[i] {
			kept[i] = math.Max(math.Min(peers[i].SpareW, peers[i].SpareW-(peers[i].LevelW-p.d.Command.W())), 0)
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
