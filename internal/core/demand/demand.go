// Package demand is the plan layer for standing demands: the demands and
// scheduled forced runs a load follows by day of week and time of day, the
// energy and running time of each window occurrence, and the one demand that
// governs the load at an instant (DEC-LAYERED-PURE-DECISION-CORE,
// DEC-DEMAND-ALLOWANCE-MINIMUM-POWER). It is pure: the zone, the clock and
// the occurrence record are passed in, and nothing is read or written here.
package demand

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Resident-X/solcharge/internal/core/calendar"
	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/plain"
)

// DefaultMaxTargetKWh is the bound on the target of a demand and the energy
// bound of a scheduled forced run where the configuration sets none
// (DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET).
const DefaultMaxTargetKWh = 100.0

// MaxNameLen bounds the length of a demand's name.
const MaxNameLen = 64

// Kind is whether an entry is a demand or a scheduled forced run.
type Kind int

// The kinds of entry.
const (
	// KindDemand is a demand: surplus only, or a minimum power with surplus
	// above it (DEF-DEMAND).
	KindDemand Kind = iota
	// KindRun is a scheduled forced run (DEF-FORCED-RUN): the load held at a
	// set power regardless of surplus until its bound.
	KindRun
)

// Bound is what ends a scheduled forced run before its window does.
type Bound int

// The bounds of a scheduled forced run.
const (
	// BoundWindow runs to the window's end.
	BoundWindow Bound = iota
	// BoundDuration runs for a time the load actually ran in the occurrence.
	BoundDuration
	// BoundEnergy runs until the occurrence's energy is reached.
	BoundEnergy
)

// Entry is one standing demand or scheduled forced run of one load.
type Entry struct {
	// Name identifies the entry; it is unique among the load's entries.
	Name string
	Kind Kind
	// Rank is the entry's place in the standing policy's one ordered priority
	// list, 1 the highest (DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS).
	// Equal ranks exist only among the members of one share group, and keep the
	// order they are listed in.
	Rank int
	// Group names the share group the entry belongs to, empty for none, and
	// Weight its share of the group's spare surplus, zero taken as one. Weights
	// affect only spare surplus, never guaranteed draw.
	Group  string
	Weight float64
	// Seat is the entry's position among the members of its share group, as
	// listed. It only keeps the saved order readable: no rank, share or start
	// order follows it (DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS).
	Seat int
	// Schedule is when the entry applies: its days (each the day the span
	// starts on) and its wall-clock window in the site's zone.
	Schedule calendar.Weekly

	// MinW is a demand's minimum power: zero for surplus only.
	MinW float64
	// TargetWh is a demand's target for one occurrence; zero for none.
	TargetWh float64
	// HasDeadline says the demand is a deadline demand, and Deadline the
	// wall-clock time in its window by which its target is to be reached: it
	// is served from surplus until its latest start and from the grid as
	// needed after it (DEF-DEMAND, DEF-LATEST-START). It needs a target.
	HasDeadline bool
	Deadline    calendar.Clock

	// BatterySet says the standing policy states whether the demand may draw
	// from a site battery, and FromBattery the answer: false keeps it off the
	// battery while the battery discharges (DEC-BATTERY-DRAW-PER-DEMAND). A
	// site with a battery needs it stated for each demand that entitles grid
	// draw.
	BatterySet, FromBattery bool

	// PowerW is a forced run's set power, Bound what ends it early,
	// Duration the running time of BoundDuration and EnergyWh the energy of
	// BoundEnergy.
	PowerW   float64
	Bound    Bound
	Duration time.Duration
	EnergyWh float64
}

// EntitlesGrid reports whether the demand's allowance entitles grid draw: a
// minimum power, or a deadline, from its latest start. A surplus-only demand
// and a forced run do not (DEC-BATTERY-DRAW-PER-DEMAND).
func (e Entry) EntitlesGrid() bool {
	return e.Kind == KindDemand && (e.MinW > 0 || e.HasDeadline)
}

// KeptOffBattery reports whether the standing policy keeps the demand off a
// site battery's discharge: it entitles grid draw and states it may not draw
// from the battery.
func (e Entry) KeptOffBattery() bool { return e.EntitlesGrid() && e.BatterySet && !e.FromBattery }

// Limits are what an entry's values are judged against: the load's lowest
// running power and the most it may be commanded to, and the configured most
// energy, in kWh, a target or an energy bound may be (zero: the default).
type Limits struct {
	FloorW, MaxW float64
	MaxTargetKWh float64
}

var dayNames = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

// ParseDays reads day names (mon..sun), refusing an empty list, an unknown
// day and a repeated one.
func ParseDays(names []string) ([]time.Weekday, error) {
	days, faults := DayFaults(names)
	if len(faults) > 0 {
		return nil, faults[0]
	}
	return days, nil
}

// DayFaults is [ParseDays] with every fault of the list, each named once
// (JRN-SET-POLICY-001.C2).
func DayFaults(names []string) (days []time.Weekday, faults []error) {
	if len(names) == 0 {
		return nil, []error{errors.New("no days: list the days it applies to")}
	}
	add := func(err error) {
		if !slices.ContainsFunc(faults, func(f error) bool { return f.Error() == err.Error() }) {
			faults = append(faults, err)
		}
	}
	for _, n := range names {
		d, ok := dayNames[n]
		switch {
		case !ok:
			add(fmt.Errorf("day %q, want mon, tue, wed, thu, fri, sat or sun", n))
		case slices.Contains(days, d):
			add(fmt.Errorf("day %q repeated", n))
		default:
			days = append(days, d)
		}
	}
	return days, faults
}

// ParseClock reads a time of day written hh:mm, from 00:00 to 23:59.
func ParseClock(s string) (calendar.Clock, error) {
	bad := fmt.Errorf("time %q: want hh:mm between 00:00 and 23:59", s)
	if len(s) != 5 || s[2] != ':' {
		return calendar.Clock{}, bad
	}
	for _, i := range []int{0, 1, 3, 4} {
		if s[i] < '0' || s[i] > '9' {
			return calendar.Clock{}, bad
		}
	}
	h, m := int(s[0]-'0')*10+int(s[1]-'0'), int(s[3]-'0')*10+int(s[4]-'0')
	if h > 23 || m > 59 {
		return calendar.Clock{}, bad
	}
	return calendar.Clock{Hour: h, Minute: m}, nil
}

// ErrDeadlineNeedsTarget is the refusal of a deadline with no target.
var ErrDeadlineNeedsTarget = errors.New("a deadline needs a target: give the target_kwh it is to be reached by")

// Fault is one thing wrong with an entry's values, with the configuration keys
// of the values it was judged from: a reader that refused one of them does not
// report the fault, which would be a second, false one (JRN-SET-POLICY-001.C2).
type Fault struct {
	Inputs []string
	Err    error
}

// Check is the first of the entry's [Entry.Faults].
func (e Entry) Check(lim Limits) error {
	if f := e.Faults(lim); len(f) > 0 {
		return f[0].Err
	}
	return nil
}

// Faults judges the entry's own values against the load's limits: a name, at
// least one day, a rank, a target above zero and within the bound, and a
// minimum or set power from the load's lowest running power to the most it may
// be commanded to (REQ-DEMAND-WINDOWS-001.C1). It gives every fault.
func (e Entry) Faults(lim Limits) (out []Fault) {
	add := func(err error, inputs ...string) { out = append(out, Fault{inputs, err}) }
	switch {
	case strings.TrimSpace(e.Name) == "":
		add(fmt.Errorf("no name"), "name")
	case len(e.Name) > MaxNameLen:
		add(fmt.Errorf("name longer than %d characters", MaxNameLen), "name")
	}
	if len(e.Schedule.Days) == 0 {
		add(fmt.Errorf("no days: list the days it applies to"), "days")
	}
	if e.Rank < 1 {
		add(fmt.Errorf("rank %d: it must be a whole number from 1 up, 1 the highest", e.Rank), "rank")
	}
	switch {
	case math.IsNaN(e.Weight) || math.IsInf(e.Weight, 0) || e.Weight < 0:
		add(fmt.Errorf("weight %v: it must be a number above zero", e.Weight), "weight")
	case e.Group == "" && e.Weight != 0:
		add(fmt.Errorf("weight %v: a weight is for a member of a share group", e.Weight), "weight")
	}
	inRange := func(what, key string, w float64) {
		if math.IsNaN(w) || w < lim.FloorW || w > lim.MaxW {
			add(fmt.Errorf("%s %v W is outside the load's limits, %v W to %v W", what, w, lim.FloorW, lim.MaxW), key, "load")
		}
	}
	maxKWh := lim.MaxTargetKWh
	if maxKWh == 0 {
		maxKWh = DefaultMaxTargetKWh
	}
	target := func(what, key string, wh float64) {
		if math.IsNaN(wh) || wh <= 0 || wh > maxKWh*1000 {
			add(fmt.Errorf("%s %v kWh is outside 0 to %v kWh, above zero", what, wh/1000, maxKWh), key)
		}
	}
	if e.HasDeadline {
		if e.Kind != KindDemand {
			add(fmt.Errorf("a deadline is for a demand: a forced run has none"), "deadline")
		} else {
			if e.TargetWh == 0 {
				add(ErrDeadlineNeedsTarget, "deadline", "target_kwh")
			}
			if !e.deadlineInWindow() {
				add(fmt.Errorf("the deadline %s is outside the window: it must be after the window's start %s and no later than its end %s",
					e.Deadline, e.Schedule.Start, e.Schedule.End), "deadline", "from", "until")
			}
		}
	}
	if e.Kind == KindDemand {
		if e.MinW != 0 {
			inRange("minimum power", "minimum_power_w", e.MinW)
		}
		if e.TargetWh != 0 {
			target("target", "target_kwh", e.TargetWh)
		}
		return out
	}
	inRange("power", "power_w", e.PowerW)
	switch e.Bound {
	case BoundDuration:
		if e.Duration <= 0 {
			add(fmt.Errorf("duration %v: it must be longer than zero", e.Duration), "duration")
		}
	case BoundEnergy:
		target("energy", "energy_kwh", e.EnergyWh)
	}
	return out
}

// deadlineInWindow reports whether the deadline falls after the window's start
// and no later than its end, the window running on to the next day where its
// end is at or before its start.
func (e Entry) deadlineInWindow() bool {
	mins := func(c calendar.Clock) int { return c.Hour*60 + c.Minute }
	const day = 24 * 60
	length := ((mins(e.Schedule.End)-mins(e.Schedule.Start))%day + day) % day
	if length == 0 {
		length = day
	}
	off := ((mins(e.Deadline)-mins(e.Schedule.Start))%day + day) % day
	return off > 0 && off <= length
}

// deadlineAt is the instant of the deadline in the occurrence that starts at
// start: the deadline's wall-clock time on the day the window starts, or the
// next day where it is no later than the window's start. A deadline is an
// end edge (REQ-LOCAL-TIME-001.C1, DEC-WINDOW-EDGE-IN-CHANGED-HOUR).
func (e Entry) deadlineAt(loc *time.Location, start time.Time) time.Time {
	y, m, d := start.In(loc).Date()
	if e.Deadline.Hour*60+e.Deadline.Minute <= e.Schedule.Start.Hour*60+e.Schedule.Start.Minute {
		d++
	}
	return e.Deadline.At(loc, y, m, d, calendar.EndEdge)
}

// DeadlineOn is the instant of the entry's deadline in the occurrence that
// starts at start, for a demand with a deadline.
func (e Entry) DeadlineOn(loc *time.Location, start time.Time) time.Time {
	return e.deadlineAt(loc, start)
}

// CheckSet judges a load's entries: each against the limits, and no name used
// twice, naming the entry at fault.
func CheckSet(entries []Entry, lim Limits) error {
	seen := map[string]bool{}
	for i, e := range entries {
		if err := e.Check(lim); err != nil {
			return fmt.Errorf("entry %d (%q): %w", i+1, e.Name, err)
		}
		if seen[e.Name] {
			return fmt.Errorf("entry %d: the name %q is used twice; each must be unique", i+1, e.Name)
		}
		seen[e.Name] = true
	}
	return nil
}

// Occurrence is the record of one entry's current window occurrence: when it
// started, the energy the load drew and the time it ran within it.
type Occurrence struct {
	Start    time.Time     `json:"start"`
	EnergyWh float64       `json:"energy_wh"`
	Ran      time.Duration `json:"ran"`
}

// Tracker is the record that survives a restart: each entry's occurrence and
// the last reading it was brought up to date by
// (REQ-WINDOW-ENERGY-001.C1, .C2).
type Tracker struct {
	// LastAt is when the tracker was last brought up to date; LastWh the load's
	// cumulative energy register then, valid when HaveWh.
	LastAt time.Time `json:"last_at"`
	LastWh float64   `json:"last_wh"`
	HaveWh bool      `json:"have_wh"`
	// Occ is each entry's occurrence, by the entry's name.
	Occ map[string]Occurrence `json:"occurrences,omitempty"`
}

// Observe brings the record up to date at now, on the load's cumulative
// energy register in watt-hours (whOK false when there is none) and whether
// the load ran since the last reading. The energy it drew since then counts
// toward each entry whose window holds now and held the last reading, so
// energy drawn across several sessions adds up within one occurrence; a
// register that went down is a new one, counted from zero. A window that has
// ended leaves no record, so its next occurrence starts from zero. Running
// time counts only a gap of at most maxGap, so time the system itself was not
// running is never counted as the load's.
func (t *Tracker) Observe(loc *time.Location, entries []Entry, now time.Time, wh float64, whOK, ran bool, maxGap time.Duration) {
	prev := t.LastAt
	var dWh float64
	if whOK {
		if t.HaveWh {
			dWh = wh - t.LastWh
			if dWh < 0 {
				dWh = wh
			}
		}
		t.LastWh, t.HaveWh = wh, true
	}
	var dRan time.Duration
	if ran && !prev.IsZero() && now.After(prev) && now.Sub(prev) <= maxGap {
		dRan = now.Sub(prev)
	}
	if t.Occ == nil {
		t.Occ = map[string]Occurrence{}
	}
	live := map[string]bool{}
	for _, e := range entries {
		start, end, ok := e.Schedule.Active(loc, now)
		if !ok {
			continue
		}
		live[e.Name] = true
		occ, had := t.Occ[e.Name]
		if !had || !occ.Start.Equal(start) {
			occ = Occurrence{Start: start}
			had = false
		}
		// The interval counts when the window already held the last reading.
		if had || !prev.IsZero() && !prev.Before(start) {
			occ.EnergyWh += dWh
			if dRan > 0 {
				// Never past the window's end.
				occ.Ran += min(dRan, max(end.Sub(prev), 0))
			}
		}
		t.Occ[e.Name] = occ
	}
	for name := range t.Occ {
		if !live[name] {
			delete(t.Occ, name)
		}
	}
	t.LastAt = now
}

// Outcome is what the load's standing demands say at an instant.
type Outcome struct {
	// Governed is whether the load has standing entries at all. A load with
	// none runs as it would with no standing policy
	// (DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET); one with
	// some is off whenever none covers the time.
	Governed bool
	// Entry is the name of the entry that governs, empty for none.
	Entry string
	// Kind is the governing entry's kind.
	Kind Kind
	// AllowanceW is the guaranteed draw a demand entitles: its minimum power,
	// zero for surplus only.
	AllowanceW float64
	// Rank, Group and Weight are the governing entry's place in the priority
	// list, its share group and its weight (one where unset): the load's rank
	// is that of the demand it currently serves
	// (DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS). Zero Rank for none.
	Rank   int
	Group  string
	Weight float64
	// RunW is a scheduled forced run's set power, zero when none governs.
	RunW float64
	// KeptOffBattery is whether the governing demand is one the standing
	// policy keeps off a discharging site battery (REQ-BATTERY-DRAW-001.C1).
	KeptOffBattery bool
	// EndsAt is when the governing entry's window ends, zero for none.
	EndsAt time.Time
	// Reason says in plain words what governs and what ends it.
	Reason string
	// OneOff is whether a one-off target was in force at the instant, which
	// replaced the target of each active standing demand or, with none active,
	// stood as a demand of its own (DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION).
	OneOff bool
	// Deadline is the governing demand's deadline, zero for none, and
	// LatestStart its latest start, as the plan of the deadline model gave
	// them; Urgent is whether it is urgent (REQ-LATE-DEADLINE-001). An urgent
	// demand takes surplus ahead of every non-urgent one, and its load draws
	// the most it may (DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST).
	Deadline, LatestStart time.Time
	Urgent                bool
	// Reached is whether no entry governs because every covering demand has
	// reached its target or bound, or a one-off target is reached
	// (REQ-HA-LOAD-PROGRESS-001.C3).
	Reached bool
}

// Override is a one-off target in force at an instant: the energy that
// reaches it, the energy delivered toward it in its session, and its words
// and what ends it, in plain words. The zero value is none.
type Override struct {
	TargetWh, DeliveredWh float64
	Text, Ends            string
	// By is the one-off deadline, zero for none, and Since when the target was
	// set, the start of its occurrence where it stands as a demand of its own
	// (DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION).
	By, Since time.Time
}

func (o Override) set() bool { return o.TargetWh > 0 }

// Reached is whether the energy delivered toward a target in force has
// reached it.
func (o Override) Reached() bool { return o.set() && o.DeliveredWh >= o.TargetWh }

// OwnEntry is the name a one-off target served as a demand of its own is
// reported under.
const OwnEntry = "one-off target"

// None reports whether the load is governed by standing entries and none of
// them covers the time or has an unmet bound: the load is off.
func (o Outcome) None() bool { return o.Governed && o.Entry == "" }

// BoundReached says a scheduled forced run's duration or energy bound is met
// by the occurrence, so the run is released before its window ends
// (REQ-WINDOW-ENERGY-001.C1); a run with no bound never is.
func BoundReached(e Entry, o Occurrence) bool { return e.Kind == KindRun && met(e, o) }

func met(e Entry, o Occurrence) bool {
	switch e.Kind {
	case KindDemand:
		return e.TargetWh > 0 && o.EnergyWh >= e.TargetWh
	default:
		switch e.Bound {
		case BoundEnergy:
			return o.EnergyWh >= e.EnergyWh
		case BoundDuration:
			return o.Ran >= e.Duration
		}
	}
	return false
}

// Resolve is the entry that governs the load at now: the highest-ranked one
// whose window holds now and whose target or bound is not yet met, the first
// listed among equal ranks. A window's end, and a bound reached, each
// withdraw the entry's justification, so in the same step the load takes what
// the next entry entitles, or is off, never more than either
// (REQ-DEMAND-WINDOWS-001.C1, .C2).
func Resolve(loc *time.Location, entries []Entry, occ map[string]Occurrence, now time.Time) Outcome {
	return ResolveWith(loc, entries, occ, now, Override{})
}

// ResolveWith is [Resolve] with a one-off target in force: it replaces, for
// the session, the target of each standing demand whose window holds now,
// each keeping its own rank and grid allowance, and is met by the energy
// delivered in the session, not the window's. A scheduled forced run ignores
// it. With no standing demand active the target is a demand of its own, from
// surplus only, below every standing entry
// (REQ-ONE-OFF-LIFETIME-001.C4, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION).
func ResolveWith(loc *time.Location, entries []Entry, occ map[string]Occurrence, now time.Time, ov Override) Outcome {
	return ResolveWithPlans(loc, entries, occ, now, ov, nil)
}

// Served is a demand live at now as the decision reads it: its target, the
// energy delivered toward it and its deadline, after a one-off target has
// replaced what it replaces. The deadline model's demands and the view of what a
// load serves are both made from it, so they never describe two targets.
type Served struct {
	Key                   string
	Kind                  Kind
	Start, By             time.Time
	TargetWh, DeliveredWh float64
	// OneOff says the target and the delivered energy are the one-off target's.
	OneOff bool
}

// live is a standing entry whose window holds now, with the judgement of what
// it is served against: the occurrence its energy counts from, whether a
// one-off target replaces its target (over), and whether it is done.
type live struct {
	e          Entry
	start, end time.Time
	o          Occurrence
	over, done bool
}

// liveEntries is the one place that judges which standing entries are live and
// what each is served against. replaced is whether a one-off target replaces
// an active standing demand; a forced run active, met or not, never replaces
// one. [ResolveWithPlans] and [ServedDemands] both read it, so the decision,
// the view and the deadline model cannot name different demands
// (REQ-HA-LOAD-PROGRESS-001.C1, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION).
func liveEntries(loc *time.Location, entries []Entry, occ map[string]Occurrence, now time.Time, ov Override, less func(a, b Entry) bool) (lives []live, replaced bool) {
	ranked := entries
	// Entries are read only, so those already in order are not copied.
	if !slices.IsSortedFunc(entries, func(a, b Entry) int {
		switch {
		case less(a, b):
			return -1
		case less(b, a):
			return 1
		}
		return 0
	}) {
		ranked = slices.Clone(entries)
		sort.SliceStable(ranked, func(i, j int) bool { return less(ranked[i], ranked[j]) })
	}
	for _, e := range ranked {
		start, end, ok := e.Schedule.Active(loc, now)
		if !ok {
			continue
		}
		o := occ[e.Name]
		if !o.Start.Equal(start) {
			o = Occurrence{Start: start}
		}
		l := live{e: e, start: start, end: end, o: o, over: ov.set() && e.Kind == KindDemand}
		if l.over {
			replaced = true
			l.done = ov.Reached()
		} else {
			l.done = met(e, o)
		}
		lives = append(lives, l)
	}
	return lives, replaced
}

func byRank(a, b Entry) bool { return a.Rank < b.Rank }

// ServedDemands are the demands live at now, ranked, with a one-off target
// replacing the target, the delivered energy and, for the highest-priority
// demand, the deadline of each active standing demand; with no standing demand
// active it is a demand of its own, under [OwnEntry]
// (DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION).
func ServedDemands(loc *time.Location, entries []Entry, occ map[string]Occurrence, now time.Time, ov Override) []Served {
	var out []Served
	lives, replaced := liveEntries(loc, entries, occ, now, ov, byRank)
	top := true // the highest-priority active demand is the first of them
	for _, l := range lives {
		e := l.e
		var by time.Time
		if e.HasDeadline {
			by = e.deadlineAt(loc, l.start)
		}
		s := Served{Key: e.Name, Kind: e.Kind, Start: l.start, TargetWh: e.TargetWh, DeliveredWh: l.o.EnergyWh}
		if l.over {
			s.TargetWh, s.DeliveredWh, s.OneOff = ov.TargetWh, ov.DeliveredWh, true
			if top && !ov.By.IsZero() {
				by = ov.By
			}
		}
		s.By = by
		if e.Kind == KindDemand {
			top = false
		}
		out = append(out, s)
	}
	if ov.set() && !replaced {
		out = append(out, Served{Key: OwnEntry, Kind: KindDemand, Start: ov.Since, By: ov.By,
			TargetWh: ov.TargetWh, DeliveredWh: ov.DeliveredWh, OneOff: true})
	}
	return out
}

// Deadlines are the deadline demands live at now, for the deadline model: each
// served demand with a deadline and a target to reach (a demand with no target
// has no deadline to keep).
func Deadlines(loc *time.Location, entries []Entry, occ map[string]Occurrence, now time.Time, ov Override) []deadline.Demand {
	return DeadlinesOf(ServedDemands(loc, entries, occ, now, ov))
}

// DeadlinesOf is [Deadlines] for demands already served.
func DeadlinesOf(served []Served) []deadline.Demand {
	var out []deadline.Demand
	for _, s := range served {
		if s.Kind == KindDemand && !s.By.IsZero() && s.TargetWh > 0 {
			out = append(out, deadline.Demand{Key: s.Key, Start: s.Start, Deadline: s.By, TargetWh: s.TargetWh, DeliveredWh: s.DeliveredWh})
		}
	}
	return out
}

// DeadlinesAhead are the next occurrence of each deadline demand whose window
// opens after now: what a latest start has to leave time for before it is
// served.
func DeadlinesAhead(loc *time.Location, entries []Entry, now time.Time) []deadline.Demand {
	var out []deadline.Demand
	for _, e := range entries {
		if e.Kind != KindDemand || !e.HasDeadline || e.TargetWh <= 0 {
			continue
		}
		for i := range 8 {
			day := now.In(loc).AddDate(0, 0, i)
			if !slices.Contains(e.Schedule.Days, day.Weekday()) {
				continue
			}
			if start, _ := e.Schedule.On(loc, day); start.After(now) {
				out = append(out, deadline.Demand{Key: e.Name, Start: start, Deadline: e.deadlineAt(loc, start), TargetWh: e.TargetWh})
				break
			}
		}
	}
	return out
}

// ResolveWithPlans is [ResolveWith] with the deadline model's plan for each
// deadline demand given by its name: an urgent demand governs ahead of every
// non-urgent one, then by rank, and says in its reason that it is urgent and
// what ends it (REQ-LATE-DEADLINE-001, DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST).
func ResolveWithPlans(loc *time.Location, entries []Entry, occ map[string]Occurrence, now time.Time, ov Override, plans map[string]deadline.Plan) Outcome {
	out := Outcome{Governed: len(entries) > 0 || ov.set(), OneOff: ov.set()}
	if !out.Governed {
		return out
	}
	lives, replaced := liveEntries(loc, entries, occ, now, ov, func(a, b Entry) bool {
		if ui, uj := plans[a.Name].Urgent, plans[b.Name].Urgent; ui != uj {
			return ui
		}
		return a.Rank < b.Rank
	})
	covered := len(lives) > 0
	for _, l := range lives {
		e, o, end, over := l.e, l.o, l.end, l.over
		if l.done {
			continue
		}
		out.Entry, out.Kind, out.EndsAt = e.Name, e.Kind, end
		out.Rank, out.Group, out.Weight = e.Rank, e.Group, e.Weight
		if out.Weight == 0 {
			out.Weight = 1
		}
		if e.Kind == KindRun {
			out.RunW = e.PowerW
		} else {
			out.AllowanceW = e.MinW
			out.KeptOffBattery = e.KeptOffBattery()
		}
		out.Reason = reason(loc, e, o, end, now)
		if over {
			out.Reason = plain.Sentences(fmt.Sprintf("%s: %s", e.Name, minWords(e)), "This holds until the window ends at "+end.In(loc).Format("15:04"),
				plain.Sentence(ov.Text+" replaces its target"), "It holds "+ov.Ends)
		}
		if p, ok := plans[e.Name]; ok {
			target := e.TargetWh
			ends := standingEnds(p, target, fmt.Sprintf("the window ends at %s", end.In(loc).Format("15:04")))
			if over {
				ends, target = strings.TrimPrefix(ov.Ends, "until "), ov.TargetWh
			}
			out.Deadline, out.LatestStart, out.Urgent = p.Deadline, p.LatestStart, p.Urgent
			out.Reason = deadlineReason(loc, e.Name, target, p, ends, out.Reason)
		}
		return out
	}
	if ov.set() && !replaced {
		if ov.Reached() {
			out.Reason = plain.Sentences(plain.Sentence(ov.Text+" has been reached"), "The load is off")
			out.Reached = true
			return out
		}
		out.Entry, out.Kind = OwnEntry, KindDemand
		out.Reason = plain.Sentences(plain.Sentence(ov.Text+" draws surplus only, below every standing demand"), "It holds "+ov.Ends)
		if p, ok := plans[OwnEntry]; ok {
			out.Deadline, out.LatestStart, out.Urgent = p.Deadline, p.LatestStart, p.Urgent
			out.Reason = deadlineReason(loc, OwnEntry, ov.TargetWh, p, strings.TrimPrefix(ov.Ends, "until "), out.Reason)
		}
		return out
	}
	if ov.set() && replaced && ov.Reached() {
		out.Reason = plain.Sentences(plain.Sentence(ov.Text+" has been reached"), "The load is off")
		out.Reached = true
		return out
	}
	if covered {
		out.Reached = true
		out.Reason = "Every standing demand in its window has reached its target or bound. The load is off."
	} else {
		out.Reason = "No standing demand covers this time. The load is off."
	}
	return out
}

// standingEnds is the complete ending clause of a standing deadline demand that
// is urgent: its target reached, or its window ending. The target is named by
// its amount until the deadline has passed, when the reason has already said it
// (REQ-LATE-DEADLINE-001).
func standingEnds(p deadline.Plan, targetWh float64, window string) string {
	if p.Passed {
		return "the target is reached or " + window
	}
	return "its " + plain.Energy(targetWh) + " target is reached or " + window
}

// deadlineReason says in plain words where a deadline demand stands and what
// ends it: surplus only until its latest start, then the grid as needed to
// reach the target by the deadline; urgent from the latest start, and still
// urgent when the deadline has passed, until what ends is given: the complete
// ending clause, the target's included, to which it adds none of its own
// (REQ-LATE-DEADLINE-001, DEF-LATEST-START).
func deadlineReason(loc *time.Location, name string, targetWh float64, p deadline.Plan, ends, base string) string {
	at := func(t time.Time) string { return t.In(loc).Format("15:04 on 2 Jan") }
	target := "its " + plain.Energy(targetWh) + " target"
	const draws = "The load draws as much as it may, surplus first, then the grid"
	switch {
	case p.Urgent && p.Passed:
		return plain.Sentences(fmt.Sprintf("%s: its %s deadline has passed with %s not reached", name, at(p.Deadline), target),
			"It stays urgent", draws, "This holds until "+ends)
	case p.Urgent:
		return plain.Sentences(fmt.Sprintf("%s: urgent, or it would miss its %s deadline", name, at(p.Deadline)),
			draws, "This holds until "+ends)
	}
	return plain.Sentences(base, "Its deadline is "+at(p.Deadline), fmt.Sprintf("Surplus only until %s, then the grid as needed", at(p.LatestStart)))
}

func reason(loc *time.Location, e Entry, o Occurrence, end, now time.Time) string {
	until := "the window ends at " + end.In(loc).Format("15:04")
	switch {
	case e.Kind == KindDemand && e.TargetWh > 0:
		until += " or its " + plain.Energy(e.TargetWh) + " target is reached"
	case e.Kind == KindRun && e.Bound == BoundEnergy:
		until += " or " + plain.Energy(e.EnergyWh) + " has been drawn"
	case e.Kind == KindRun && e.Bound == BoundDuration:
		left := max(e.Duration-o.Ran, 0).Round(time.Second)
		until += fmt.Sprintf(" or it has run for %s more", left)
	}
	switch {
	case e.Kind == KindRun:
		return fmt.Sprintf("%s: scheduled forced run at %s. This holds until %s.", e.Name, plain.Power(e.PowerW), until)
	case e.MinW > 0:
		return fmt.Sprintf("%s: at least %s, more from surplus. This holds until %s.", e.Name, plain.Power(e.MinW), until)
	}
	return fmt.Sprintf("%s: surplus only. This holds until %s.", e.Name, until)
}

func minWords(e Entry) string {
	if e.MinW > 0 {
		return fmt.Sprintf("at least %s, more from surplus", plain.Power(e.MinW))
	}
	return "surplus only"
}
