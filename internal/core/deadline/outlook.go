package deadline

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
)

// OutlookLoad is one load as an outlook is shown it: what the site's limits
// and the forced runs leave it, and its open deadline demands.
type OutlookLoad struct {
	Name string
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
	// Ahead are the deadline demands whose windows open after now: no plan
	// is made for them yet, but time is left for them.
	Ahead []OpenDemand
	// Forced is whether a forced run is in force on the load while the demands
	// named are urgent, and the level it takes.
	Forced func(urgent map[string]bool) (w float64, forced bool)
}

// OpenDemand is a deadline demand not yet finished or reached, with the
// urgency its occurrence already holds.
type OpenDemand struct {
	Demand
	Prior Standing
	// Rank is the demand's place in the priority list, lower first.
	Rank int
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
	// RunTime is how long the run of its earliest open deadline takes, zero
	// where it has none or cannot be delivered.
	RunTime time.Duration
	by      time.Time
	in      *OutlookLoad     // as shown, not copied: every decision builds an outlook
	rooms   map[string]*room // by demand, what its latest start is found in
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
	for i := range loads {
		ld := &loads[i]
		x := &Outlooked{in: ld, AmpsPerW: ld.AmpsPerW, giveWay: giveWay}
		x.ForcedW, x.Forced = ld.Forced(urgent[ld.Name])
		o.loads[ld.Name] = x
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
	return o, o.place(urgent)
}

// span is a stretch of time, its end not included.
type span struct{ from, to time.Time }

// spans are stretches in time order that do not touch.
type spans []span

// with is the spans and those given, merged.
func (s spans) with(more ...span) spans {
	if len(more) == 0 {
		return s // no spans are ever changed in place
	}
	all := append(append(make(spans, 0, len(s)+len(more)), s...), more...)
	slices.SortFunc(all, func(a, b span) int { return a.from.Compare(b.from) })
	out := all[:0]
	for _, x := range all {
		if n := len(out); n > 0 && !x.from.After(out[n-1].to) {
			if x.to.After(out[n-1].to) {
				out[n-1].to = x.to
			}
		} else {
			out = append(out, x)
		}
	}
	return out
}

// within is how much of the spans falls between from and to.
func (s spans) within(from, to time.Time) (d time.Duration) {
	for _, x := range s {
		a, b := x.from, x.to
		if a.Before(from) {
			a = from
		}
		if b.After(to) {
			b = to
		}
		if b.After(a) {
			d += b.Sub(a)
		}
	}
	return d
}

// latestFree is the latest run of free time, need in all, that ends by to and
// begins no earlier than from: its stretches, and what of need did not fit.
// A zero from sets no bound.
func (s spans) latestFree(from, to time.Time, need time.Duration) (got []span, left time.Duration) {
	for i := len(s) - 1; need > 0; i-- {
		lo := from
		if i >= 0 && s[i].to.After(lo) {
			lo = s[i].to
		}
		free := need
		if !lo.IsZero() {
			free = min(need, max(to.Sub(lo), 0))
		}
		if free > 0 {
			got, need = append(got, span{to.Add(-free), to}), need-free
		}
		if i < 0 || !from.IsZero() && !s[i].to.After(from) {
			break
		}
		if s[i].from.Before(to) {
			to = s[i].from
		}
	}
	return got, need
}

// earliestFree is the first free time, need in all, from from on.
func (s spans) earliestFree(from time.Time, need time.Duration) (got []span) {
	for _, x := range s {
		if need <= 0 {
			return got
		}
		if !x.to.After(from) {
			continue
		}
		if free := min(need, x.from.Sub(from)); free > 0 {
			got, need = append(got, span{from, from.Add(free)}), need-free
		}
		from = x.to
	}
	if need > 0 {
		got = append(got, span{from, from.Add(need)})
	}
	return got
}

// item is one deadline demand as it is placed in time: its window from now,
// less the margin, and how long its run takes.
type item struct {
	x        *Outlooked
	d        OpenDemand
	from, to time.Time
	run      time.Duration
	open     bool
	urgent   bool
}

// items are the demands of every load that can be delivered, in priority
// order, then deadline order.
func (o Outlook) items(urgent map[string]map[string]bool) []item {
	// A window that opens after every open deadline holds nothing up.
	var horizon time.Time
	for _, x := range o.loads {
		for _, d := range x.in.Demands {
			if d.Deadline.After(horizon) {
				horizon = d.Deadline
			}
		}
	}
	var out []item
	for _, x := range o.loads {
		add := func(d OpenDemand, open bool) {
			now := x.in.Facts.Now
			run := x.plan(d, nil).RunTime
			if run <= 0 || run >= Forever {
				return
			}
			if open && (x.by.IsZero() || d.Deadline.Before(x.by)) {
				x.by, x.RunTime = d.Deadline, run
			}
			from := now
			if d.Start.After(now) {
				from = d.Start
			}
			out = append(out, item{x: x, d: d, from: from, to: d.Deadline.Add(-x.in.Cfg.Margin - max(x.in.Facts.OffLeft, 0)),
				run: run, open: open, urgent: open && urgent[x.in.Name][d.Key]})
		}
		for _, d := range x.in.Demands {
			add(d, true)
		}
		for _, d := range x.in.Ahead {
			if d.Start.Before(horizon) {
				add(d, false)
			}
		}
	}
	slices.SortFunc(out, func(a, b item) int {
		return cmp.Or(cmp.Compare(a.d.Rank, b.d.Rank), a.d.Deadline.Compare(b.d.Deadline),
			strings.Compare(a.x.in.Name, b.x.in.Name), strings.Compare(a.d.Key, b.d.Key), a.from.Compare(b.from))
	})
	return out
}

// room is what one demand's latest start is found in: the runs that hold it
// off, its own load's runs ranked higher, and the other loads' demands ranked
// lower and due no later.
type room struct {
	now         time.Time
	higher, own spans
	lower       []lowerDemands
	// found are the latest starts already worked out, by end and run.
	found map[sought]time.Time
}

type sought struct {
	end  time.Time
	need time.Duration
}

// lowerDemands are one other load's demands ranked lower and due no later,
// with its runs ranked higher: the urgent ones first, run from now, the rest in
// deadline order, each as late as it can be.
type lowerDemands struct {
	runs  spans
	items []item
}

// place puts the demands in the time busy leaves: the time taken, and whether
// each is in by its deadline, the margin its own run is given to spare: a
// start must not move away the moment the other load's own start falls due.
func (l lowerDemands) place(busy spans) (held spans, ok bool) {
	held, ok = l.runs, true
	busy = busy.with(held...)
	for _, it := range l.items {
		need := it.run - held.within(it.from, it.to)
		if !it.urgent {
			var got []span
			got, need = busy.latestFree(it.from, it.to, need)
			held, busy = held.with(got...), busy.with(got...)
		}
		rest := busy.earliestFree(it.from, need)
		ok = ok && (len(rest) == 0 || !rest[len(rest)-1].to.After(it.to.Add(it.x.in.Cfg.Margin)))
		held, busy = held.with(rest...), busy.with(rest...)
	}
	return held, ok
}

// run is the time a run of the length given, started at start, takes of what
// the higher ranked and the load's own leave.
func (r *room) run(start, from, to time.Time, need time.Duration) []span {
	if start.After(from) {
		from = start
	}
	return r.higher.with(r.own...).earliestFree(from, need-r.own.within(from, to))
}

// startStep is how far a latest start is moved back at a time.
const startStep = 5 * time.Minute

// latest is the latest a run of the length given may start and end by end.
// Runs ranked higher that are over by then are counted by their time, wherever
// they sit, as are the other loads' lower demands due no later. A higher run
// that goes on past the end is kept where it is, with the margin before it,
// since being cut off short costs the whole of that run. Since a run once
// urgent keeps the room until its target is reached, the start is one the lower
// demands are all still in by their deadlines around: the latest no later than
// that, or else the latest the higher runs alone allow. Where no start does
// that, the first stands.
func (r *room) latest(from, end time.Time, margin, need time.Duration) time.Time {
	k := sought{end, need}
	at, ok := r.found[k]
	if !ok {
		at = r.search(from, end, margin, need)
		if r.found == nil {
			r.found = map[sought]time.Time{}
		}
		r.found[k] = at
	}
	return at
}

func (r *room) search(from, end time.Time, margin, need time.Duration) time.Time {
	var past spans
	var before time.Duration
	for _, x := range r.higher {
		if x.to.After(end) {
			past = past.with(span{x.from.Add(-margin), x.to})
		} else {
			before += spans{x}.within(r.now, end)
		}
	}
	startOf := func(need time.Duration) time.Time {
		if got, _ := past.latestFree(time.Time{}, end, need+before); len(got) > 0 {
			return got[len(got)-1].from
		}
		return end.Add(-need - before)
	}
	var others time.Duration
	for _, l := range r.lower {
		held, _ := l.place(r.higher.with(r.own...))
		others += held.within(r.now, held.end()) - l.runs.within(r.now, held.end())
	}
	first := startOf(need + others)
	if len(r.lower) == 0 {
		return first
	}
	taken := r.higher.with(r.own...)
	in := func(busy spans) bool {
		for _, l := range r.lower {
			if _, ok := l.place(busy); !ok {
				return false
			}
		}
		return true
	}
	// Lower demands that are not in even without this run are in around none.
	if !in(taken) {
		return first
	}
	fits := func(start time.Time) bool { return in(taken.with(r.run(start, from, end, need)...)) }
	for start := first; !start.Before(r.now); start = start.Add(-startStep) {
		if fits(start) {
			return start
		}
	}
	for start := startOf(need); start.After(first) && !start.Before(r.now); start = start.Add(-startStep) {
		if fits(start) {
			return start
		}
	}
	return first
}

// end is when the last of the spans ends.
func (s spans) end() time.Time {
	if len(s) == 0 {
		return time.Time{}
	}
	return s[len(s)-1].to
}

// place finds, for each demand in priority order, what keeps time from it
// where the site's limits do not let two loads run beside each other: the runs
// of the other loads' demands ranked higher, and their demands ranked lower and
// due no later. It then places the demand's own run from its latest start in
// what is left. It gives the urgency the open demands' plans come to
// (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
func (o Outlook) place(urgent map[string]map[string]bool) map[string]map[string]bool {
	items := o.items(urgent)
	runs := make(map[string]spans, len(o.loads))
	after := make(map[string]map[string]bool, len(o.loads))
	for i, it := range items {
		name := it.x.in.Name
		r := &room{now: it.x.in.Facts.Now, own: runs[name]}
		for n, m := range o.loads {
			if n == name || o.fits(name, n, m.StartW) {
				continue
			}
			r.higher = r.higher.with(runs[n]...)
			l := lowerDemands{runs: runs[n]}
			for _, x := range items[i+1:] {
				if x.x == m && !x.d.Deadline.After(it.d.Deadline) {
					l.items = append(l.items, x)
				}
			}
			slices.SortStableFunc(l.items, func(a, b item) int {
				if a.urgent != b.urgent {
					if a.urgent {
						return -1
					}
					return 1
				}
				return a.d.Deadline.Compare(b.d.Deadline)
			})
			if len(l.items) > 0 {
				r.lower = append(r.lower, l)
			}
		}
		// A window yet to open is kept under its key only where none is open.
		if it.x.rooms == nil {
			it.x.rooms = map[string]*room{}
		}
		if _, set := it.x.rooms[it.d.Key]; it.open || !set {
			it.x.rooms[it.d.Key] = r
		}
		start := it.from
		if !it.urgent {
			start = r.latest(it.from, it.to, it.x.in.Cfg.Margin, it.run)
		}
		runs[name] = runs[name].with(r.run(start, it.from, it.to, it.run)...)
		if it.open {
			if after[name] == nil {
				after[name] = map[string]bool{}
			}
			after[name][it.d.Key] = it.x.plan(it.d, o.Lead(name, it.d.Key)).Urgent
		}
	}
	return after
}

func (x *Outlooked) plan(d OpenDemand, lead func(time.Time, time.Duration) time.Duration) Plan {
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

// Lead is how much earlier the latest start of the named load's demand key is
// due than its run alone would put it, for the time the other loads' deadline
// demands keep from it, and the give-way time where another holds the room now
// (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
func (o Outlook) Lead(name, key string) func(time.Time, time.Duration) time.Duration {
	return func(by time.Time, run time.Duration) time.Duration {
		x := o.loads[name]
		if x == nil || run <= 0 || run >= Forever {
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
		if r := x.rooms[key]; r != nil {
			end := by.Add(-x.in.Cfg.Margin - max(x.in.Facts.OffLeft, 0))
			lead += end.Sub(r.latest(r.now, end, x.in.Cfg.Margin, run)) - run
		}
		return lead
	}
}
