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
type Outlook struct {
	loads   map[string]*Outlooked
	giveWay time.Duration
	items   []item
	// found is what the schedule has already given, by demand and run.
	found map[sought]time.Duration
}

type sought struct {
	item int
	run  time.Duration
}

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
	in      *OutlookLoad // as shown, not copied: every decision builds an outlook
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
	o := Outlook{loads: make(map[string]*Outlooked, len(loads)), giveWay: giveWay, found: map[sought]time.Duration{}}
	for i := range loads {
		ld := &loads[i]
		x := &Outlooked{in: ld, AmpsPerW: ld.AmpsPerW}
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
	after := o.place(urgent)
	return o, after
}

// item is one deadline demand as it is placed in time: its window, less the
// margin, and how long its run takes, all counted from now.
type item struct {
	x             *Outlooked
	d             OpenDemand
	from, to, run time.Duration
	open, urgent  bool
}

// items are the demands of every load that can be delivered, in priority
// order, then deadline order.
func (o Outlook) demands(urgent map[string]map[string]bool) []item {
	// A window that opens after every deadline it could hold up is left out.
	var horizon time.Time
	for _, x := range o.loads {
		for _, d := range x.in.Demands {
			if d.Deadline.After(horizon) {
				horizon = d.Deadline
			}
		}
	}
	for more := true; more; {
		more = false
		for _, x := range o.loads {
			for _, d := range x.in.Ahead {
				if d.Start.Before(horizon) && d.Deadline.After(horizon) {
					horizon, more = d.Deadline, true
				}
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
			out = append(out, item{x: x, d: d, from: max(d.Start.Sub(now), 0),
				to:  d.Deadline.Sub(now) - x.in.Cfg.Margin - max(x.in.Facts.OffLeft, 0),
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
			strings.Compare(a.x.in.Name, b.x.in.Name), strings.Compare(a.d.Key, b.d.Key), cmp.Compare(a.from, b.from))
	})
	return out
}

// startStep is the least a start is moved back by at a time.
const startStep = 5 * time.Minute

// schedule is the one joint schedule of the demands of every load: when each is
// to start, counted from now, aiming to have each in by its deadline.
type schedule struct {
	o     Outlook
	items []item
}

// clash is whether the site's limits keep the two demands' loads from running
// beside each other.
func (s schedule) clash(i, j int) bool {
	return s.clashes(s.items[i].x, s.items[j].x)
}

func (s schedule) clashes(a, b *Outlooked) bool {
	return a != b && !s.o.fits(a.in.Name, b.in.Name, b.StartW)
}

// takes adds i's load to the running ones, unless one of them keeps it out.
func (s schedule) takes(running []int, i int) []int {
	for _, j := range running {
		if s.items[j].x == s.items[i].x || s.clash(i, j) {
			return running
		}
	}
	return append(running, i)
}

// backward walks back from the last deadline and gives each instant to a demand
// that still needs time and whose window holds it, the one whose window opens
// latest first, which is the best choice where runs may be interrupted. A load's
// run counts for every demand of its own whose window holds it, so what a demand
// will have from the run for an earlier one is left to that one. Each demand's start is the earliest instant counted
// for it.
func (s schedule) backward() []time.Duration {
	n := len(s.items)
	left, start, order := make([]time.Duration, n), make([]time.Duration, n), make([]int, n)
	var t time.Duration
	for i, it := range s.items {
		left[i], start[i], order[i] = it.run, it.to-it.run, i
		t = max(t, it.to)
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(s.items[b].from, s.items[a].from) })
	// A start is the earliest instant a demand was picked for, or, for one never
	// picked, the earliest counted for it: a run for an earlier demand does not
	// have a later one start, which would hold the room for all of it.
	picked := make([]bool, n)
	var running []int
	for t > 0 {
		var next []int
		var edge time.Duration
		own := slices.Clone(left)
		for _, i := range order {
			it := s.items[i]
			for j, e := range s.items {
				if e.x == it.x && e.to < it.to {
					own[i] = min(own[i], left[i]-max(min(left[j], e.to-it.from), 0))
				}
			}
			switch {
			case left[i] <= 0:
			case it.to < t:
				edge = max(edge, it.to)
			// Next to nothing beside another of its load's demands is none.
			case it.from < t && (own[i] >= time.Minute || own[i] == left[i]):
				next = s.takes(next, i)
			}
		}
		if len(next) == 0 {
			t, running = edge, nil
			continue
		}
		// Changing loads costs the give-way time, and the margin too before a
		// run that cuts this one off, since one cut off short waits out the
		// whole of that run.
		var gap time.Duration
		for _, i := range next {
			for _, j := range running {
				if s.clash(i, j) {
					gap = max(gap, s.o.giveWay)
					// Only the last of a run needs it: one with time after goes on.
					if j < i && left[i] == s.items[i].run {
						gap = max(gap, s.o.giveWay+s.items[i].x.in.Cfg.Margin)
					}
				}
			}
		}
		if gap > 0 {
			t, running = t-gap, nil
			continue
		}
		lo := edge
		for _, i := range next {
			// Never less than a step at once: what is left of one demand beside
			// another of the same load can be next to nothing.
			lo = max(lo, s.items[i].from, t-max(own[i], startStep))
		}
		for _, i := range next {
			for j, it := range s.items {
				if it.x == s.items[i].x && left[j] > 0 && it.to >= t && it.from < t {
					used := min(left[j], t-max(lo, it.from))
					left[j] -= used
					if j == i || !picked[j] {
						start[j] = t - used
					}
					picked[j] = picked[j] || j == i
				}
			}
		}
		t, running = lo, next
	}
	return start
}

// forward runs the demands as the decision does: each urgent from its start
// until it is in, the room held by the best ranked, and the give-way time lost
// where it passes to another load. It gives when each is in.
func (s schedule) forward(start []time.Duration) []time.Duration {
	n := len(s.items)
	left, done := make([]time.Duration, n), make([]time.Duration, n)
	for i, it := range s.items {
		left[i], done[i] = it.run, Forever
	}
	var t time.Duration
	var running []int
	for {
		var next []int
		step := Forever
		// The items are in priority order, so the first of a load is its best.
		for i, it := range s.items {
			if left[i] <= 0 {
				continue
			}
			if from := max(start[i], it.from); from > t {
				step = min(step, from-t)
			} else {
				next = s.takes(next, i)
			}
		}
		if slices.ContainsFunc(next, func(i int) bool {
			return slices.ContainsFunc(running, func(j int) bool { return s.clash(i, j) })
		}) {
			t, running = t+s.o.giveWay, nil
			continue
		}
		for _, i := range next {
			for j, it := range s.items {
				if it.x == s.items[i].x && left[j] > 0 {
					if it.from > t {
						step = min(step, it.from-t)
					} else {
						step = min(step, left[j])
					}
				}
			}
		}
		if step == Forever {
			return done
		}
		for _, i := range next {
			for j, it := range s.items {
				if it.x == s.items[i].x && left[j] > 0 && it.from <= t {
					if left[j] -= step; left[j] <= 0 {
						done[j] = t + step
					}
				}
			}
		}
		t, running = t+step, next
	}
}

// starts are the backward schedule's starts, checked against what the decision
// does with them and moved back, where that helps, towards every demand being
// in with its margin to spare. A demand that is late starts earlier by what it is late, and where it
// can start no earlier, the one ranked higher that cuts in on it first moves out
// of its window: to after it where that one is still in, else earlier. What was
// moved for a demand that is then in by its deadline alone is kept.
func (s schedule) starts() (start []time.Duration) {
	start = s.backward()
	lost := make([]bool, len(s.items))
	due := make([]time.Duration, len(s.items))
	for i, it := range s.items {
		due[i] = it.to
		if it.urgent {
			start[i] = 0
		}
	}
	// before are, by demand, the starts as they were when work on it began.
	before := make([][]time.Duration, len(s.items))
	after := map[[2]int]bool{}
	for {
		done := s.forward(start)
		late := -1
		for i := range s.items {
			if !lost[i] && done[i] > due[i] {
				late = i
				break
			}
		}
		if late < 0 {
			return start
		}
		if before[late] == nil {
			before[late] = slices.Clone(start)
		}
		move := late
		if start[late] <= s.items[late].from {
			move = -1
			for j := range late {
				if s.clash(late, j) && start[j] > s.items[j].from && start[j] < s.items[late].to && done[j] > s.items[late].from &&
					(move < 0 || start[j] < start[move]) {
					move = j
				}
			}
		}
		// Another's start is moved only for a deadline that would be missed: a
		// few minutes of the margin are not worth holding the room earlier.
		if move >= 0 && move != late && done[late] <= due[late]+s.items[late].x.in.Cfg.Margin/2 {
			lost[late] = true
			continue
		}
		if move < 0 {
			lost[late] = true
			// Where even its margin does not get it in, nothing moved for it
			// is kept.
			if done[late] > due[late]+s.items[late].x.in.Cfg.Margin {
				start = slices.Clone(before[late])
				start[late] = s.items[late].from
			}
			continue
		}
		later := s.items[late].from + s.items[late].run + s.o.giveWay + s.items[late].x.in.Cfg.Margin
		if k := [2]int{late, move}; move != late && !after[k] && later > start[move] && later+s.items[move].run <= due[move] {
			after[k], start[move] = true, later
			continue
		}
		start[move] = max(s.items[move].from, start[move]-max(done[late]-due[late], startStep))
	}
}

// place lays the demands of every load out in one schedule and gives the
// urgency the open demands' plans come to
// (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
func (o *Outlook) place(urgent map[string]map[string]bool) map[string]map[string]bool {
	o.items = o.demands(urgent)
	after := make(map[string]map[string]bool, len(o.loads))
	for _, it := range o.items {
		name := it.x.in.Name
		if !it.open {
			continue
		}
		if after[name] == nil {
			after[name] = map[string]bool{}
		}
		after[name][it.d.Key] = it.x.plan(it.d, o.Lead(name, it.d.Key)).Urgent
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
// due than its run alone would put it, for the other loads' deadline demands
// the site's limits do not let run beside it, and the give-way time where
// another holds the room now (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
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
				lead = o.giveWay
			}
		}
		// A window yet to open is scheduled for its key only where none is open.
		at := -1
		for i, it := range o.items {
			if it.x == x && it.d.Key == key && (at < 0 || it.open) {
				at = i
			}
		}
		// A demand no other load's keeps out is delayed by none.
		if at >= 0 && slices.ContainsFunc(o.items, func(it item) bool { return (schedule{o, o.items}).clashes(x, it.x) }) {
			k := sought{at, run}
			more, ok := o.found[k]
			if !ok {
				s := schedule{o, slices.Clone(o.items)}
				// Its start is sought as if it were not yet urgent.
				s.items[at].run, s.items[at].urgent = run, false
				more = s.items[at].to - s.starts()[at] - run
				o.found[k] = more
			}
			lead += max(more, 0)
		}
		return lead
	}
}
