package deadline

import (
	"maps"
	"math"
	"slices"
	"time"
)

// OutlookLoad is one load as an outlook is shown it: what the site's limits
// and the forced runs leave it, and its open deadline demands.
type OutlookLoad struct {
	Name string
	// Rank is the best rank of the load's deadline demands, lower first
	// (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
	Rank int
	// CapW is what an import cap leaves before other loads' forced runs, and
	// LimitA what the site's hard limit does in amps, each +Inf for none (a
	// zero LimitA is none too); AmpsPerW is the load's current per watt as the
	// hard limit counts it.
	CapW, LimitA, AmpsPerW float64
	// Level is the level the load can be given in roomW watts.
	Level func(roomW float64) float64
	// CmdW is the command the load holds now.
	CmdW    float64
	Cfg     Config
	Learner Learner
	// Facts are what a plan reads of the load; StartW and Lead are the
	// outlook's own to give.
	Facts   Facts
	Demands []OpenDemand
	// Forced is whether a forced run is in force on the load while the demands
	// named are urgent, and the level it takes.
	Forced func(urgent map[string]bool) (w float64, forced bool)
}

// OpenDemand is a deadline demand not yet finished or reached, with the
// urgency its occurrence already holds.
type OpenDemand struct {
	Demand
	Prior Standing
}

// Outlook is what every latest start reads of the site and of the other loads,
// derived from what it is shown and nothing an earlier call left
// (DEC-LAYERED-PURE-DECISION-CORE).
type Outlook struct{ loads map[string]*Outlooked }

// Outlooked is what an outlook gives one load.
type Outlooked struct {
	// CapW and LeftA are the room left it under an import cap and, in amps,
	// under the hard limit, each +Inf for none; StartW the level a latest start
	// assumes it can be given there.
	CapW, LeftA, StartW float64
	// AmpsPerW is the load's current per watt as the hard limit counts it.
	AmpsPerW float64
	// Forced says a forced run is in force on it, at ForcedW.
	Forced  bool
	ForcedW float64
	// By and RunTime are its earliest open deadline and how long that run
	// takes, zero where it has none or cannot be delivered.
	By      time.Time
	RunTime time.Duration

	in      *OutlookLoad // as shown, not copied: every decision builds an outlook
	latest  time.Time    // the latest start of that deadline
	giveWay time.Duration
}

// NewOutlook works out the outlook of the loads shown. giveWay is how long a
// load that holds the room keeps it from another. A forced run is judged with
// the urgency the occurrences carry and, where the plans so worked out change
// that, once more with theirs, since an urgent demand governs ahead of a
// scheduled run.
func NewOutlook(giveWay time.Duration, loads []OutlookLoad) Outlook {
	urgent := make(map[string]map[string]bool, len(loads))
	for i := range loads {
		ld := &loads[i]
		if len(ld.Demands) == 0 {
			continue
		}
		urgent[ld.Name] = make(map[string]bool, len(ld.Demands))
		for _, d := range ld.Demands {
			urgent[ld.Name][d.Key] = d.Prior.Urgent
		}
	}
	o, after := outlookUnder(giveWay, loads, urgent)
	for i := range loads {
		ld := &loads[i]
		// The same urgencies give the same forced run, so it is not asked again.
		if maps.Equal(after[ld.Name], urgent[ld.Name]) {
			continue
		}
		if w, forced := ld.Forced(after[ld.Name]); forced != o.loads[ld.Name].Forced || w != o.loads[ld.Name].ForcedW {
			o, _ = outlookUnder(giveWay, loads, after)
			break
		}
	}
	return o
}

// outlookUnder is the outlook with the urgency given deciding the forced runs,
// and the urgency its plans come to.
func outlookUnder(giveWay time.Duration, loads []OutlookLoad, urgent map[string]map[string]bool) (Outlook, map[string]map[string]bool) {
	o := Outlook{loads: make(map[string]*Outlooked, len(loads))}
	ranked := make([]*Outlooked, len(loads))
	for i := range loads {
		ld := &loads[i]
		x := &Outlooked{in: ld, AmpsPerW: ld.AmpsPerW, giveWay: giveWay}
		x.ForcedW, x.Forced = ld.Forced(urgent[ld.Name])
		o.loads[ld.Name], ranked[i] = x, x
	}
	for _, x := range o.loads {
		otherW, otherA := 0.0, 0.0
		for n, m := range o.loads {
			if n != x.in.Name {
				otherW, otherA = otherW+m.ForcedW, otherA+m.ForcedW*m.in.AmpsPerW
			}
		}
		x.CapW, x.LeftA = x.in.CapW-otherW, math.Inf(1)
		roomW := x.CapW
		if x.in.LimitA > 0 && x.in.AmpsPerW > 0 {
			x.LeftA = x.in.LimitA - otherA
			roomW = math.Min(roomW, x.LeftA/x.in.AmpsPerW)
		}
		x.StartW = x.in.Level(roomW)
	}
	// Run times need no lead, so each load's is known before any lead is.
	for _, x := range o.loads {
		if d, ok := x.first(); ok {
			if run := x.plan(d, nil).RunTime; run < Forever {
				x.By, x.RunTime = d.Deadline, run
			}
		}
	}
	// A lead reads the latest start only of a load ranked higher, so in rank
	// order each is there when it is read.
	slices.SortStableFunc(ranked, func(a, b *Outlooked) int { return a.in.Rank - b.in.Rank })
	after := make(map[string]map[string]bool, len(loads))
	for _, x := range ranked {
		first, ok := x.first()
		if !ok {
			continue
		}
		name := x.in.Name
		lead := o.Lead(name)
		after[name] = make(map[string]bool, len(x.in.Demands))
		var latest time.Time
		for _, d := range x.in.Demands {
			p := x.plan(d, lead)
			after[name][d.Key] = p.Urgent
			if d == first {
				latest = p.LatestStart
			}
		}
		x.latest = latest
	}
	return o, after
}

// first is the load's earliest open deadline.
func (x *Outlooked) first() (first OpenDemand, ok bool) {
	for _, d := range x.in.Demands {
		if !ok || d.Deadline.Before(first.Deadline) {
			first, ok = d, true
		}
	}
	return first, ok
}

func (x *Outlooked) plan(d OpenDemand, lead func(time.Time) time.Duration) Plan {
	f := x.in.Facts
	f.StartW, f.Lead, f.TakenWh = x.StartW, lead, d.DeliveredWh
	return PlanDemand(x.in.Cfg, x.in.Learner, f, d.Deadline, max(d.TargetWh-d.DeliveredWh, 0), d.Prior, nil).Plan
}

// Load is what the outlook gives the named load.
func (o Outlook) Load(name string) Outlooked {
	if x := o.loads[name]; x != nil {
		return *x
	}
	return Outlooked{}
}

// fits reports whether the named load at its level and another, n, at w watts
// are within its room together. The hard limit is judged in amps, as each load
// is counted against it: a watt of one load need not be the same current as a
// watt of another.
func (o Outlook) fits(name, n string, w float64) bool {
	const roundW = 0.5
	r := o.loads[name]
	return r.StartW+w <= r.CapW+roundW && r.StartW*r.in.AmpsPerW+w*o.loads[n].in.AmpsPerW <= r.LeftA+roundW*r.in.AmpsPerW
}

// Lead is how much earlier the named load's latest start for a deadline is
// due, for the other loads' deadlines that the site's limits do not let run
// beside it: the other's whole run where it is due no later, and the part
// before the deadline of one that ranks higher
// (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
func (o Outlook) Lead(name string) func(time.Time) time.Duration {
	return func(by time.Time) time.Duration {
		x := o.loads[name]
		if x == nil {
			return 0
		}
		var lead time.Duration
		// Where another load holds the room now, it gives it up only after the
		// give-way time.
		for n, m := range o.loads {
			if n != name && m.in.CmdW > 0 && !m.Forced && !o.fits(name, n, m.in.CmdW) {
				lead = x.giveWay
			}
		}
		for n, m := range o.loads {
			if n == name || m.RunTime == 0 || o.fits(name, n, m.StartW) {
				continue
			}
			switch {
			case !m.By.After(by):
				lead += m.RunTime
			case m.in.Rank < x.in.Rank && m.latest.Before(by):
				lead += min(m.RunTime, by.Sub(m.latest))
			}
		}
		return lead
	}
}
