package loop

import (
	"math"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/request"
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
		h.Minutes = h.since(at, over)
		m := at.Truncate(time.Minute)
		if n := len(h.Minutes); n == 0 || !h.Minutes[n-1].At.Equal(m) {
			h.Minutes = append(h.Minutes, houseMinute{At: m})
		}
		h.Minutes[len(h.Minutes)-1].SumW += w
		h.Minutes[len(h.Minutes)-1].N++
	}
}

// since is the minutes no older than over at now.
func (h *houseLoad) since(now time.Time, over time.Duration) []houseMinute {
	i := 0
	for i < len(h.Minutes) && now.Sub(h.Minutes[i].At) > over {
		i++
	}
	return h.Minutes[i:]
}

// mean is the mean of the readings no older than over at now, zero with none.
// It changes nothing, so a look ahead reads it too.
func (h *houseLoad) mean(now time.Time, over time.Duration) float64 {
	sum, n := 0.0, 0
	for _, m := range h.since(now, over) {
		sum, n = sum+m.SumW, n+m.N
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

// observeHouse counts the snapshot's house load: the grid's import with the
// solar and any battery discharge, less what the controlled loads draw, never
// below nothing; with no solar reading it is the net import. A battery whose
// measurement is stale is not counted as charging. A stale one showing
// discharge leaves the whole sample out, as the house load would be
// understated, unless the recent time would then hold no reading at all: an
// understated house load is nearer than none
// (DEF-HOUSE-LOAD, DEF-STALE-MEASUREMENT). The caller holds mu.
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
		switch {
		case cfg.Site.Battery.Fresh(in.Battery, now):
			w += in.Battery.Value
		case in.Battery.Value > 0 && len(l.house.since(now, l.houseOver)) > 0:
			return
		}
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
	for i := range ps {
		d = max(d, startTime(&ps[i].cfg))
	}
	return d
}

// startTime is how long the load takes to start.
func startTime(cfg *core.Config) time.Duration {
	return max(cfg.Control.StartTime, cfg.OnOff.StartTime)
}

// shown is one load as a decision or a look ahead is shown it: its inputs, with
// the requests and the import cap being shown, its standing demands and its
// one-off target. They are large and every decision builds an outlook, so it
// points to them; the outlook only reads them.
type shown struct {
	name    string
	cfg     *core.Config
	in      *core.Inputs
	prev    *core.State
	ov      demand.Override
	entries []demand.Entry
}

// outlook is what every latest start reads of the loads shown, derived from
// them and from the records of what has happened, none of which it changes, so
// the decision, today's plan and the previews give one latest start
// (DEC-LAYERED-PURE-DECISION-CORE). The caller holds mu.
func (l *Loop) outlook(snap load.Snapshot, loads []shown, now time.Time) deadline.Outlook {
	mean, zone := l.house.mean(now, l.houseOver), l.o.Loads.Zone()
	var giveWay time.Duration
	out := make([]deadline.OutlookLoad, 0, len(loads))
	for i := range loads {
		s := &loads[i]
		giveWay = max(giveWay, startTime(s.cfg))
		limitA, _, perW := snap.SiteCount(s.name)
		occ := l.windowOcc(s.name)
		served := demand.ServedDemands(zone, s.entries, occ, now, s.ov)
		// A load barred from taking room, or whose floor is over a limit with
		// no other load, draws nothing, holds no room from another and is
		// kept time only for what follows the bar
		// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
		bar := s.cfg.Bar(*s.in, *s.prev, now)
		siteA := math.Inf(1)
		if limitA > 0 {
			siteA = limitA
		}
		_, never := s.cfg.NoRoom(*s.in, s.cfg.CapRoomW(*s.in, 0, 0), siteA, perW)
		barred, cmdW := never || bar.Shut() || bar.Idle, s.prev.Command.W()
		if barred {
			cmdW = 0
		}
		var open []deadline.OpenDemand
		f := todayFacts{book: l.books[s.name]}
		for _, d := range demand.DeadlinesOf(served) {
			p := f.pending(d.Key, d.Start)
			if p != nil && p.Done || d.DeliveredWh >= d.TargetWh || never || !bar.LeavesTime(d.Deadline) {
				continue
			}
			o := deadline.OpenDemand{Demand: d, Rank: rankOf(s.entries, d.Key)}
			if p != nil {
				o.Prior = p.Standing()
			}
			open = append(open, o)
		}
		var ahead []deadline.OpenDemand
		if !barred {
			for _, d := range demand.DeadlinesAhead(zone, s.entries, now) {
				if bar.LeavesTime(d.Deadline) {
					ahead = append(ahead, deadline.OpenDemand{Demand: d, Rank: rankOf(s.entries, d.Key)})
				}
			}
		}
		var lr deadline.Learner
		if x := l.learners[s.name]; x != nil {
			lr = *x
		}
		out = append(out, deadline.OutlookLoad{
			Name: s.name,
			CapW: s.cfg.CapRoomW(*s.in, mean, 0), LimitA: limitA, AmpsPerW: perW,
			Level: func(roomW float64) float64 { return s.cfg.PlanningW(roomW) }, CmdW: cmdW, Cfg: s.cfg.Deadline, Learner: lr,
			Facts:   deadline.Facts{Now: now, AchievableW: s.cfg.AchievableW(*s.in), OffLeft: s.cfg.OffLeft(*s.prev, now), MostW: s.cfg.CeilingW()},
			Demands: open,
			Ahead:   ahead,
			Forced: func(urgent map[string]bool) (float64, bool) {
				if barred {
					return 0, false
				}
				in := *s.in
				if in.Request.Kind != core.RequestForced {
					plans := map[string]deadline.Plan{}
					for k, u := range urgent {
						plans[k] = deadline.Plan{Urgent: u}
					}
					run := demand.ResolveWithPlans(zone, s.entries, occ, now, s.ov, plans)
					if !(run.RunW > 0) {
						return 0, false
					}
					in = governedBy(in, run, *s.cfg)
				}
				return s.cfg.GuaranteedLevelW(in, *s.prev, now), true
			},
		})
	}
	return deadline.NewOutlook(giveWay, out)
}

// shownAhead is every load as a look ahead is shown it: under the standing
// demands, request books and import cap given. The caller holds mu.
func (l *Loop) shownAhead(snap load.Snapshot, now time.Time, entries func(string) []demand.Entry, book func(string) request.Book, peakCapW float64) []shown {
	var out []shown
	for _, n := range l.o.Loads.Names() {
		cfg, in := snap.Config(n), l.judgedInputs(n, snap)
		in.PeakCapW = peakCapW
		sess, ended := l.sessionAt(n, cfg, in, now)
		_, v := book(n).At(now, l.o.Loads.Zone(), sess, ended, cfg.Load.Conversion())
		ov := l.overrideOf(n, v, sess, cfg, l.reportedLevel(n, snap, cfg, now))
		in, prev := requested(in, v), l.states[n]
		out = append(out, shown{name: n, cfg: &cfg, in: &in, prev: &prev, ov: ov, entries: entries(n)})
	}
	return out
}
