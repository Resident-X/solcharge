package loop

import (
	"math"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/demand"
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

// giveWayTime is how long a load waits before another gives way to it: the
// longest start time among the loads.
func giveWayTime(ps []pending) time.Duration {
	var d time.Duration
	for _, p := range ps {
		d = max(d, p.cfg.Control.StartTime, p.cfg.OnOff.StartTime)
	}
	return d
}

// planningW records what every latest start reads of this decision, so that
// today's plan and the previews read the same: the room each load has, the
// level it can be given there, and the give-way time. The caller holds mu.
func (l *Loop) planningW(snap load.Snapshot, ps []pending, now time.Time) {
	mean := l.house.mean(now, l.houseOver)
	// A scheduled run is read as the last decision saw it; a one-off forced
	// request counts at once.
	forced := map[string]float64{}
	for _, p := range ps {
		forced[p.name] = l.forcedW[p.name]
		if p.in.Request.Kind == core.RequestForced {
			forced[p.name] = p.cfg.GuaranteedLevelW(p.in, p.prev, now)
		}
	}
	l.giveWay = giveWayTime(ps)
	for _, p := range ps {
		l.cmdW[p.name] = p.prev.Command.W()
		var room planRoom
		limitA, _, perW := snap.SiteCount(p.name)
		room.aW = perW
		otherW, otherA := 0.0, 0.0
		for n, w := range forced {
			if n != p.name {
				_, _, per := snap.SiteCount(n)
				otherW, otherA = otherW+w, otherA+w*per
			}
		}
		room.capW, room.leftA = p.cfg.CapRoomW(p.in, mean, otherW), math.Inf(1)
		roomW := room.capW
		if limitA > 0 && perW > 0 {
			room.leftA = limitA - otherA
			roomW = math.Min(roomW, room.leftA/perW)
		}
		l.rooms[p.name] = room
		l.planW[p.name] = p.cfg.PlanningW(roomW)
	}
}

// planRoom is what the site's limits leave one load for its latest start: the
// watts under an import cap and the amps under the site's hard limit, each
// +Inf for none, with the load's amps per watt as the hard limit counts it.
type planRoom struct {
	capW, leftA, aW float64
}

// fitsBeside reports whether the named load at its planning level and another,
// n, at w watts are within its room together. The hard limit is judged in
// amps, as each load is counted against it: a watt of one load need not be the
// same current as a watt of another.
func (l *Loop) fitsBeside(name, n string, w float64) bool {
	const roundW = 0.5
	r, own := l.rooms[name], l.planW[name]
	return own+w <= r.capW+roundW && own*r.aW+w*l.rooms[n].aW <= r.leftA+roundW*r.aW
}

// other is what one load's deadline is to another's latest start.
type otherDeadline struct {
	by, latest time.Time
	takes      time.Duration
	// keys name the demands it is ranked by ([rankOf]).
	keys []demand.Served
	w    float64
}

// noteDeadline keeps what another load's latest start reads of this one's
// plans. The caller holds mu.
func (l *Loop) noteDeadline(name string, served []demand.Served, plans map[string]deadline.Plan) {
	delete(l.others, name)
	var first deadline.Plan
	for _, p := range plans {
		if first.Deadline.IsZero() || p.Deadline.Before(first.Deadline) {
			first = p
		}
	}
	if !first.Deadline.IsZero() && first.RunTime < deadline.Forever {
		l.others[name] = otherDeadline{by: first.Deadline, latest: first.LatestStart, takes: first.RunTime, keys: served, w: l.planW[name]}
	}
}

// lead is how much earlier the named load's latest start for a deadline at by
// is due, for the other loads' deadlines that the site's limits do not let run
// beside it: the other's whole run where it is due no later, and the part
// before by of one that ranks higher (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
// Ranks are read from standing, the standing demands the look is taken under.
// The caller holds mu.
func (l *Loop) lead(name string, rank int, by time.Time, standing standingOf) time.Duration {
	if _, ok := l.rooms[name]; !ok {
		return 0
	}
	var lead time.Duration
	// Where another load holds the room now, it gives it up only after the
	// give-way time.
	for n, w := range l.cmdW {
		if n != name && w > 0 && !l.forced[n] && !l.fitsBeside(name, n, w) {
			lead = l.giveWay
		}
	}
	for n, o := range l.others {
		if n == name || l.fitsBeside(name, n, o.w) {
			continue
		}
		switch {
		case !o.by.After(by):
			lead += o.takes
		case rankOf(standing(n), o.keys) < rank && o.latest.Before(by):
			lead += min(o.takes, by.Sub(o.latest))
		}
	}
	return lead
}

// standingOf gives a load's standing demands: those in force, or those of a
// policy being previewed.
type standingOf func(load string) []demand.Entry

// inForceStanding is the standing demands in force. The caller holds mu.
func (l *Loop) inForceStanding(name string) []demand.Entry { return l.standing[name] }

// leadFor is [Loop.lead] for the named load serving served under standing, at
// the rank a decision under them uses, so a look ahead and the decision give
// one latest start. The caller holds mu.
func (l *Loop) leadFor(name string, served []demand.Served, standing standingOf) func(time.Time) time.Duration {
	rank := rankOf(standing(name), served)
	return func(by time.Time) time.Duration { return l.lead(name, rank, by, standing) }
}
