package loop

import (
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/load"
)

// HouseLoadSection is the section of the state file the mean house load is
// kept in, beside the time-to-target records
// (DEC-STATE-IN-ONE-ATOMIC-FILE, DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
const HouseLoadSection = "house-load"

// houseMinute is the house load's readings of one minute.
type houseMinute struct {
	At   time.Time `json:"at"`
	SumW float64   `json:"sum_w"`
	N    int       `json:"n"`
}

// houseLoad is the site's house load over the recent time.
type houseLoad struct {
	Minutes []houseMinute `json:"minutes,omitempty"`
	// Read is when the latest grid reading counted was received.
	Read time.Time `json:"read,omitzero"`
}

// add counts one reading of w watts received at at, and drops what is older
// than over.
func (h *houseLoad) add(at time.Time, w float64, over time.Duration) {
	if at.After(h.Read) {
		h.Read = at
		m := at.Truncate(time.Minute)
		if n := len(h.Minutes); n == 0 || !h.Minutes[n-1].At.Equal(m) {
			h.Minutes = append(h.Minutes, houseMinute{At: m})
		}
		h.Minutes[len(h.Minutes)-1].SumW += w
		h.Minutes[len(h.Minutes)-1].N++
	}
}

// mean is the mean of the readings no older than over at now, zero with none.
func (h *houseLoad) mean(now time.Time, over time.Duration) float64 {
	i := 0
	for i < len(h.Minutes) && now.Sub(h.Minutes[i].At) > over {
		i++
	}
	h.Minutes = h.Minutes[i:]
	sum, n := 0.0, 0
	for _, m := range h.Minutes {
		sum, n = sum+m.SumW, n+m.N
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

// observeHouse counts the snapshot's house load: the grid's import with the
// solar and any battery discharge, less what the controlled loads draw, never
// below nothing; with no solar reading it is the net import
// (DEF-HOUSE-LOAD). The caller holds mu.
func (l *Loop) observeHouse(snap load.Snapshot, ps []pending, now time.Time) {
	if len(ps) == 0 {
		return
	}
	cfg, in := ps[0].cfg, snap.Site()
	if !cfg.Site.Grid.Fresh(in.Grid, now) {
		return
	}
	w := in.Grid.Value
	if !in.PV.Received.IsZero() && now.Sub(in.PV.Received) <= cfg.Site.Grid.MaxAge {
		w += in.PV.Value
	}
	if cfg.Site.BatteryDeclared {
		w += in.Battery.Value
	}
	for _, p := range ps {
		if r, ok := snap.Report(p.name); ok && p.cfg.DrawFresh(r.Draw, now) {
			w -= max(r.Draw.Value, 0)
		}
	}
	l.house.add(in.Grid.Received, max(w, 0), l.houseOver)
}

// planningW is the level each load's latest start assumes on this decision.
// The caller holds mu.
func (l *Loop) planningW(snap load.Snapshot, ps []pending, now time.Time) {
	mean := l.house.mean(now, l.houseOver)
	forced := map[string]float64{}
	for _, p := range ps {
		if p.in.Request.Kind == core.RequestForced || l.forced[p.name] {
			forced[p.name] = p.cfg.GuaranteedLevelW(p.in, p.prev, now)
		}
	}
	for _, p := range ps {
		l.cmdW[p.name] = p.prev.Command.W()
		other := 0.0
		for n, w := range forced {
			if n != p.name {
				other += w
			}
		}
		siteW := 0.0
		if limitA, _, perW := snap.SiteCount(p.name); perW > 0 {
			siteW = limitA / perW
		}
		l.planW[p.name] = p.cfg.PlanningW(p.in, siteW, mean, other)
	}
}

// other is what one load's deadline is to another's latest start.
type otherDeadline struct {
	by, latest time.Time
	takes      time.Duration
	rank       int
	w          float64
}

// noteDeadline keeps what another load's latest start reads of this one's
// plans. The caller holds mu.
func (l *Loop) noteDeadline(name string, rank int, plans map[string]deadline.Plan) {
	delete(l.others, name)
	var first deadline.Plan
	for _, p := range plans {
		if first.Deadline.IsZero() || p.Deadline.Before(first.Deadline) {
			first = p
		}
	}
	if !first.Deadline.IsZero() && first.TimeToTarget < deadline.Forever {
		l.others[name] = otherDeadline{by: first.Deadline, latest: first.LatestStart, takes: first.TimeToTarget, rank: rank, w: l.planW[name]}
	}
}

// lead is how much earlier the named load's latest start for a deadline at by
// is due, for the other loads' deadlines that the site's limits do not let run
// beside it: the other's whole run where it is due no later, and the part
// before by of one that ranks higher (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
// The caller holds mu.
func (l *Loop) lead(name string, rank int, snapshot load.Snapshot, peakCapW float64, cfg core.Config, by time.Time) time.Duration {
	var roomW float64
	if limitA, _, perW := snapshot.SiteCount(name); perW > 0 {
		roomW = limitA / perW
	}
	if c := cfg.LowestCap(peakCapW); c > 0 {
		c = max(c-l.house.mean(snapshot.Time(), l.houseOver), 0)
		if roomW == 0 || c < roomW {
			roomW = c
		}
	}
	var lead time.Duration
	// Where another load holds the room now, it gives it up only after the
	// give-way time.
	for n, w := range l.cmdW {
		if n != name && roomW > 0 && w > 0 && !l.forced[n] && l.planW[name]+w > roomW+0.5 {
			lead = max(cfg.Control.StartTime, cfg.OnOff.StartTime)
		}
	}
	for n, o := range l.others {
		if n == name || roomW == 0 || l.planW[name]+o.w <= roomW+0.5 {
			continue
		}
		switch {
		case !o.by.After(by):
			lead += o.takes
		case o.rank < rank && o.latest.Before(by):
			lead += min(o.takes, by.Sub(o.latest))
		}
	}
	return lead
}

// leadFor is [Loop.lead] for the named load on the latest snapshot. The caller
// holds mu.
func (l *Loop) leadFor(name string, cfg core.Config, in core.Inputs) func(time.Time) time.Duration {
	rank := l.rankOf(name, nil)
	for _, e := range l.standing[name] {
		if e.Rank > 0 {
			rank = min(rank, e.Rank)
		}
	}
	snap := l.snap
	return func(by time.Time) time.Duration { return l.lead(name, rank, snap, in.PeakCapW, cfg, by) }
}
