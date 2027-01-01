package core

import (
	"math"
	"sort"
	"time"

	"github.com/Resident-X/solcharge/internal/core/calendar"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// Classes is energy in watt-hours split into the three classes load-caused
// import is reported in (DEF-LOAD-CAUSED-IMPORT): drawn from solar surplus,
// intended import and unintended import.
type Classes struct {
	SolarWh, IntendedWh, UnintendedWh float64
}

// Sum is the energy of all three classes.
func (c Classes) Sum() float64 { return c.SolarWh + c.IntendedWh + c.UnintendedWh }

func (c Classes) plus(o Classes, scale float64) Classes {
	return Classes{c.SolarWh + o.SolarWh*scale, c.IntendedWh + o.IntendedWh*scale, c.UnintendedWh + o.UnintendedWh*scale}
}

// Cost is money in the site's configured currency, in the components it is
// reported in: a load's intended and unintended import each valued at the
// site's configured import value, and its solar at the configured export
// value (REQ-COST-COMPONENTS-001.C1). It accumulates interval by interval at
// the values in force for each interval, so a later change of a value never
// revalues past energy (REQ-COST-COMPONENTS-001.C2).
type Cost struct {
	IntendedImport, UnintendedImport, Solar float64
}

// Sum is the cost of all three components.
func (c Cost) Sum() float64 { return c.IntendedImport + c.UnintendedImport + c.Solar }

func (c Cost) plus(o Cost, scale float64) Cost {
	return Cost{c.IntendedImport + o.IntendedImport*scale, c.UnintendedImport + o.UnintendedImport*scale, c.Solar + o.Solar*scale}
}

// priced is the cost of e at the given values per kilowatt-hour.
func priced(e Classes, importValue, exportValue float64) Cost {
	return Cost{
		IntendedImport:   e.IntendedWh / 1000 * importValue,
		UnintendedImport: e.UnintendedWh / 1000 * importValue,
		Solar:            e.SolarWh / 1000 * exportValue,
	}
}

// Session is the energy of one session of a load (DEF-SESSION), in the three
// classes and as cost; the classes add up to the session's energy
// (REQ-SESSION-RECORD-001.C1). End is zero while the session is open.
type Session struct {
	Load       string
	Start, End time.Time
	Energy     Classes
	Cost       Cost
	// AbsentSince is, while the session is open, when the load was first seen
	// unavailable in the current stretch, zero while it is available: the
	// session ends once the load has been unavailable for the configured
	// absence, and End is then that moment.
	AbsentSince time.Time `json:",omitzero"`
	// Target is the one-off target set for the session, if any, and whether
	// it was reached and when (REQ-SESSION-RECORD-001.C2); nil for none, as a
	// record from a file written before it reads.
	Target *SessionTarget `json:",omitempty"`
}

// SessionTarget is the outcome of the target set for a session: the energy
// that reaches it, in watt-hours, what it says in plain words, and whether the
// session's energy reached it and at which decision. A later request that
// replaces the target starts the outcome again; the outcome follows the
// target's value, not the act of setting it, so setting an identical target
// again changes nothing, and a target the energy already covers is reached
// from the decision the energy first covered it.
type SessionTarget struct {
	Wh        float64
	Text      string
	Reached   bool
	ReachedAt time.Time `json:",omitzero"`
}

// EnergyWh is the session's energy in watt-hours, the sum of its classes.
func (s Session) EnergyWh() float64 { return s.Energy.Sum() }

// DefaultSessions is the length of [Ledger.Sessions] when none is configured.
const DefaultSessions = 20

// Losses are unintended import and missed surplus in watt-hours, each broken
// down by the binding constraint of the decision in force when the energy was
// drawn or exported (REQ-LOSS-BY-CONSTRAINT-001, DEC-LOSSES-BY-BINDING-CONSTRAINT).
// The breakdowns add up to the class totals with no remainder
// (REQ-LOSS-BY-CONSTRAINT-001.C2): UnintendedByBinding to the unintended
// class and MissedByBinding to MissedWh.
type Losses struct {
	MissedWh            float64
	UnintendedByBinding map[Binding]float64
	MissedByBinding     map[Binding]float64
}

// plus is l with o, scaled, added; l's maps are not changed.
func (l Losses) plus(o Losses, scale float64) Losses {
	out := Losses{MissedWh: l.MissedWh + o.MissedWh*scale, UnintendedByBinding: map[Binding]float64{}, MissedByBinding: map[Binding]float64{}}
	for b, w := range l.UnintendedByBinding {
		out.UnintendedByBinding[b] = w
	}
	for b, w := range l.MissedByBinding {
		out.MissedByBinding[b] = w
	}
	for b, w := range o.UnintendedByBinding {
		out.UnintendedByBinding[b] += w * scale
	}
	for b, w := range o.MissedByBinding {
		out.MissedByBinding[b] += w * scale
	}
	return out
}

// Totals are a load's or the site's energy for the local day so far and in
// total, with its losses by binding constraint.
type Totals struct {
	Today, Total Classes
	// TodayCost and TotalCost are the cost of Today and Total
	// (REQ-COST-COMPONENTS-001.C1).
	TodayCost, TotalCost Cost
	// TodayLosses and TotalLosses are the unintended import and missed
	// surplus of Today and Total, by binding constraint.
	TodayLosses, TotalLosses Losses
	// BatteryImportWh is the part of the attributed import that a site
	// battery's discharge supplied, for today and in total. It is a part of
	// the intended and unintended import, reported alongside the classes and
	// not a class of its own, so the classes still sum to the energy; it is
	// never part of the solar class (REQ-BATTERY-ACCOUNTING-001.C1, .C2). The
	// site's is the sum of the loads' (DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED).
	BatteryImportWh struct{ Today, Total float64 }
}

// SiteTotals are the site-level class totals, each the sum of that class over
// the controlled loads (REQ-IMPORT-CONSERVATION-001.C3), and the part of the
// import attributed to them that came from a site battery's discharge, which
// is separable (DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED).
type SiteTotals struct {
	Totals
}

// documentedBinding is the set of Bindings(), built once, against which the
// ledger validates the binding it records (DEC-LOSSES-BY-BINDING-CONSTRAINT).
var documentedBinding = func() map[Binding]bool {
	m := map[Binding]bool{}
	for _, b := range Bindings() {
		m[b] = true
	}
	return m
}()

// ledgerBinding is the binding a decision's losses are filed under: the
// decision's own when it is documented, otherwise BindingFailSafe, the
// documented binding of an uncertain path, so every key stays in the
// documented set and the per-binding sums still close
// (DEC-LOSSES-BY-BINDING-CONSTRAINT).
func ledgerBinding(b Binding) Binding {
	if documentedBinding[b] {
		return b
	}
	return BindingFailSafe
}

// entitlement is what an interval is classed with: what a load's demand
// entitled it to, and its rank and share group, at the interval's start.
type entitlement struct {
	guaranteedW float64
	rank        int
	group       string
	// binding is the binding constraint of the decision in force; roomW the
	// load's room below its maximum draw (its configured maximum less the
	// command in force); eligible whether the load could have taken surplus
	// (DEF-MISSED-SURPLUS).
	binding  Binding
	roomW    float64
	eligible bool
}

// Ledger is the accounting phase's memory between decisions and its result:
// the per-load and site totals. The zero value is a ledger that has seen no
// decision.
type Ledger struct {
	// At is the time of the last decision accounted; Day the start of the
	// local day Today counts.
	At, Day time.Time
	Loads   map[string]Totals
	Site    SiteTotals
	// Meters is each load's record of its device's cumulative energy and
	// the guaranteed draw in force (REQ-UNOBSERVED-ENERGY-001); it is kept
	// with the totals so a restart can follow the meter across its gap.
	Meters map[string]Meter
	// Unaccounted are the intervals the device meter could not cover, the
	// newest last, at most MaxUnaccounted of them (REQ-UNOBSERVED-ENERGY-001.C3).
	Unaccounted []Interval
	// MaxUnaccounted is the configured length of Unaccounted; a value
	// below one gives [DefaultUnaccounted].
	MaxUnaccounted int `json:"-"`
	// Open is each load's session in progress and Sessions the ended ones,
	// the newest last, at most MaxSessions of them (REQ-SESSION-RECORD-001.C1).
	// They are kept with the totals, so a session survives a restart.
	Open     map[string]Session
	Sessions []Session
	// MaxSessions is the configured length of Sessions; a value below one
	// gives [DefaultSessions].
	MaxSessions int `json:"-"`
	// RestartedAt is when counting restarted from zero because the stored
	// record was missing or unreadable, zero otherwise
	// (REQ-RECORDS-PERSIST-001.C2). It is set by the caller that read the
	// record, never by [Account].
	RestartedAt time.Time `json:"-"`

	start map[string]entitlement
	seen  map[string]bool
	// importValue and exportValue are the site's values per kilowatt-hour in
	// force at the decision last accounted (REQ-COST-COMPONENTS-001.C2).
	importValue, exportValue float64
}

// LedgerLoad is one controlled load's part of an accounting step.
type LedgerLoad struct {
	Name string
	Cfg  Config
	// In are the inputs of this decision and Next the state it gave, whose
	// DrawW is the latest plausible draw.
	In   Inputs
	Next State
	// Rank orders the loads' guaranteed draws on surplus, the lowest first;
	// Group, where not empty, makes the loads of one group hold the rank of
	// the group's first. Weights play no part.
	Rank  int
	Group string
	// Decision is the decision in force for the load: its binding constraint
	// and command, which the interval that follows is attributed to.
	Decision Decision
	// NoSurplusDemand is set when the load has no unmet demand that permits
	// surplus draw. The core has no demand model yet, so its caller supplies
	// this; the zero value is a load that could take surplus. A load that
	// reports itself satisfied is also not eligible.
	NoSurplusDemand bool
	// Energy is the load's cumulative energy in watt-hours as its device
	// reports it; the zero reading is a device type with no cumulative
	// reading (REQ-UNOBSERVED-ENERGY-001).
	Energy site.Reading
}

// eligible is whether the load could have taken surplus over the interval its
// decision starts (REQ-MISSED-SURPLUS-001.C2): it is available, not faulted,
// not stopped or forced by a request, not at its target, has a demand
// permitting surplus, and is not drawing less than offered by its own
// choice (the controller's capped state).
func (l LedgerLoad) eligible() bool {
	in := l.In
	return in.Available && !in.Fault && !in.Satisfied && !l.NoSurplusDemand &&
		in.Request.Kind != RequestStop && in.Request.Kind != RequestForced && !(in.Standing.RunW > 0) && !in.Standing.None() &&
		!l.Next.Control.Capped && !l.Decision.Command.None()
}

// meterWh is the energy of w watts held for d.
func meterWh(w float64, d time.Duration) float64 { return w * d.Hours() }

// Account is the accounting phase of the decision, run once per decision over
// all loads (DEC-ONE-SCHEDULER-FOR-ALL-SITE-LOADS). It integrates the interval
// since the previous decision into the ledger and returns the new one; prev is
// not changed.
//
// The interval is classed by the entitlement, rank and share group the
// previous decision left, while each load's draw and the site's readings are
// those of this decision. An interval longer than bound is a gap and is not
// integrated; a load that is lost is not integrated. The import the controlled
// loads are blamed for is the site's metered grid import and a declared
// battery's discharge, each never below zero, from the raw readings, capped
// at the loads' total draw (REQ-IMPORT-CONSERVATION-001.C1). It is attributed
// by DEC-GUARANTEED-DRAW-TAKES-SURPLUS-FIRST: guaranteed draws claim the
// surplus in rank order and the part left uncovered is intended import
// (REQ-INTENDED-IMPORT-001.C5); the rest is unintended, blamed to
// surplus-drawn power before guaranteed draw, lowest rank first, no load
// beyond its own draw (REQ-IMPORT-CONSERVATION-001.C2). While the site's
// measurements are stale, or a load's own draw is, that energy is import
// whole, its guaranteed part intended and never solar
// (REQ-INTENDED-IMPORT-001.C4). The guaranteed part of a draw is the lesser of
// the load's guaranteed draw (DEF-GUARANTEED-DRAW) and its draw.
func Account(prev Ledger, sc site.Config, si site.Inputs, loads []LedgerLoad, bound time.Duration, loc *time.Location, now time.Time) Ledger {
	if !prev.At.IsZero() && !now.After(prev.At) {
		return prev
	}
	next := account(prev, sc, si, loads, bound, loc, now)
	next.settleMeters(prev, loads, now, loc)
	next.updateSessions(loads, now)
	return next
}

// account integrates the interval from measured power; the device meters are
// settled after it ([Ledger.settleMeters]).
func account(prev Ledger, sc site.Config, si site.Inputs, loads []LedgerLoad, bound time.Duration, loc *time.Location, now time.Time) Ledger {
	if loc == nil {
		loc = time.UTC
	}
	next := Ledger{At: now, Day: prev.Day, Loads: map[string]Totals{}, Site: prev.Site, start: map[string]entitlement{},
		seen: map[string]bool{}, MaxUnaccounted: prev.MaxUnaccounted,
		Open: map[string]Session{}, Sessions: prev.Sessions, MaxSessions: prev.MaxSessions,
		importValue: sc.ImportValue, exportValue: sc.ExportValue}
	for n, o := range prev.Open {
		next.Open[n] = o
	}
	for n, t := range prev.Loads {
		next.Loads[n] = t
	}
	for n, e := range prev.start {
		next.start[n] = e
	}
	dayStart, _ := calendar.Day(loc, now)
	if !next.Day.Equal(dayStart) {
		next.Day = dayStart
		for n, t := range next.Loads {
			t.Today, t.TodayCost, t.TodayLosses = Classes{}, Cost{}, Losses{}
			t.BatteryImportWh.Today = 0
			next.Loads[n] = t
		}
		next.Site.Today, next.Site.TodayCost, next.Site.TodayLosses = Classes{}, Cost{}, Losses{}
		next.Site.BatteryImportWh.Today = 0
	}

	var dt time.Duration
	if !prev.At.IsZero() && now.Sub(prev.At) <= bound {
		dt = now.Sub(prev.At)
	}
	// The share of the interval on today's side of local midnight.
	today := 1.0
	if dt > 0 && prev.At.Before(dayStart) {
		today = float64(now.Sub(dayStart)) / float64(dt)
	}

	var acc []accounted
	for _, l := range loads {
		start, known := prev.start[l.Name]
		if _, ok := next.Loads[l.Name]; !ok {
			next.Loads[l.Name] = Totals{}
		}
		next.start[l.Name] = entitlement{
			guaranteedW: l.Cfg.guaranteedDraw(l.In, now), rank: l.Rank, group: l.Group,
			binding: ledgerBinding(l.Decision.Binding), roomW: math.Max(0, l.Cfg.couldTakeW(l.Decision.Binding)-l.Decision.Command.W()), eligible: l.eligible(),
		}
		if !known || dt == 0 || l.Cfg.lost(l.In, now) {
			continue
		}
		a := accounted{name: l.Name, ent: start}
		if l.Cfg.Load.Draw.Fresh(l.In.LoadDraw, now) {
			a.drawW, a.fresh = math.Max(0, l.In.LoadDraw.Value), true
		} else if l.Next.DrawSeen {
			a.drawW = math.Max(0, l.Next.DrawW) // the latest plausible draw, counted as import
		}
		a.guaranteedW = math.Min(math.Max(0, start.guaranteedW), a.drawW)
		acc = append(acc, a)
		next.seen[l.Name] = true
	}
	if dt == 0 || len(acc) == 0 {
		return next
	}

	siteFresh := sc.Fresh(si, now)
	var importW, batteryW float64
	if siteFresh {
		importW = math.Max(0, si.Grid.Value)
		if sc.BatteryDeclared {
			batteryW = math.Max(0, si.Battery.Value)
		}
	}
	split(acc, siteFresh, importW+batteryW)
	var exportW float64
	if siteFresh {
		exportW = math.Max(0, -si.Grid.Value)
	}
	missed(acc, exportW)

	// The battery's share of the site's import is shared among the loads in
	// proportion to their attributed import; a load whose draw is stale is
	// not drawn against it (REQ-INTENDED-IMPORT-001.C4).
	var share float64
	if siteFresh && importW+batteryW > 0 {
		share = batteryW / (importW + batteryW)
	}
	for _, a := range acc {
		if a.fresh {
			a.batteryW = (a.intendedW + a.unintendedW) * share
		}
		next.record(a, dt, today)
	}
	return next
}

// record adds one load's attributed interval to its totals and the site's;
// today is the share of the interval on today's side of local midnight.
func (l *Ledger) record(a accounted, dt time.Duration, today float64) {
	e := Classes{
		IntendedWh:   meterWh(a.intendedW, dt),
		UnintendedWh: meterWh(a.unintendedW, dt),
	}
	e.SolarWh = meterWh(a.drawW, dt) - e.IntendedWh - e.UnintendedWh // the three sum to the energy by construction
	loss := Losses{
		MissedWh:            meterWh(a.missedW, dt),
		UnintendedByBinding: map[Binding]float64{a.ent.binding: e.UnintendedWh},
		MissedByBinding:     map[Binding]float64{a.ent.binding: meterWh(a.missedW, dt)},
	}
	l.add(a.name, e, loss, meterWh(a.batteryW, dt), today)
}

// add adds energy e, its losses and the part of its import a battery's
// discharge supplied (batteryWh) to a load's totals, the site's and the load's
// open session, and its cost at the values in force
// (REQ-COST-COMPONENTS-001.C2). today is the share of it on today's side of
// local midnight; a session is one record, whole.
func (l *Ledger) add(name string, e Classes, loss Losses, batteryWh, today float64) {
	c := priced(e, l.importValue, l.exportValue)
	t := l.Loads[name]
	t.Total, t.TotalCost, t.TotalLosses = t.Total.plus(e, 1), t.TotalCost.plus(c, 1), t.TotalLosses.plus(loss, 1)
	t.Today, t.TodayCost, t.TodayLosses = t.Today.plus(e, today), t.TodayCost.plus(c, today), t.TodayLosses.plus(loss, today)
	t.BatteryImportWh.Total += batteryWh
	t.BatteryImportWh.Today += batteryWh * today
	l.Loads[name] = t
	l.Site.BatteryImportWh.Total += batteryWh
	l.Site.BatteryImportWh.Today += batteryWh * today
	l.Site.Total, l.Site.TotalCost, l.Site.TotalLosses = l.Site.Total.plus(e, 1), l.Site.TotalCost.plus(c, 1), l.Site.TotalLosses.plus(loss, 1)
	l.Site.Today, l.Site.TodayCost, l.Site.TodayLosses = l.Site.Today.plus(e, today), l.Site.TodayCost.plus(c, today), l.Site.TodayLosses.plus(loss, today)
	if s, ok := l.Open[name]; ok {
		s.Energy, s.Cost = s.Energy.plus(e, 1), s.Cost.plus(c, 1)
		l.Open[name] = s
	}
}

// updateSessions opens a session for a load that is available and has none,
// and ends the session of one that has been unavailable for the configured
// absence, at the moment it was first seen unavailable, so a brief absence
// keeps the session, its target and its energy. A load that is lost keeps its
// session as it is, and one declared always available has none
// (REQ-SESSION-RECORD-001.C1, DEF-SESSION). A session states the one-off
// target set for it and whether it was reached (REQ-SESSION-RECORD-001.C2).
// Ended sessions are kept newest last, at most the configured length.
func (l *Ledger) updateSessions(loads []LedgerLoad, now time.Time) {
	for _, ld := range loads {
		if ld.Cfg.Load.AlwaysAvailable {
			delete(l.Open, ld.Name) // a saved session of a load since declared always available
			continue
		}
		if ld.Cfg.lost(ld.In, now) {
			continue
		}
		s, open := l.Open[ld.Name]
		if !open {
			if !ld.In.Available {
				continue
			}
			s = Session{Load: ld.Name, Start: now}
		}
		next, ended := request.Session{Start: s.Start, AbsentSince: s.AbsentSince}.Step(ld.In.Available, ld.Cfg.SessionAbsence, now)
		if ended {
			s.End = s.AbsentSince
			if s.End.IsZero() {
				s.End = now
			}
			s.AbsentSince = time.Time{}
			delete(l.Open, ld.Name)
			l.Sessions = append(append([]Session(nil), l.Sessions...), s)
			n := l.MaxSessions
			if n < 1 {
				n = DefaultSessions
			}
			if len(l.Sessions) > n {
				l.Sessions = append([]Session(nil), l.Sessions[len(l.Sessions)-n:]...)
			}
			continue
		}
		s.AbsentSince = next.AbsentSince
		s.Target = s.targetAt(ld.In.OneOff, now)
		l.Open[ld.Name] = s
	}
}

// targetAt is the session's target outcome at now, given the one-off target
// in force: a new or changed target starts its outcome, and one whose energy
// the session has delivered is reached, from the decision it first was. An
// identical target set again is not a new one (the outcome follows the value,
// not the act of setting it), and session energy never decreases, so its
// "reached at" stays true.
func (s Session) targetAt(t request.Target, now time.Time) *SessionTarget {
	cur := s.Target
	if t.Set() && (cur == nil || cur.Wh != t.Wh || cur.Text != t.Text) {
		cur = &SessionTarget{Wh: t.Wh, Text: t.Text}
	}
	if cur != nil && !cur.Reached && s.EnergyWh() >= cur.Wh {
		r := *cur
		r.Reached, r.ReachedAt = true, now
		cur = &r
	}
	return cur
}

// accounted is one load's draw in the interval and its attribution in watts.
type accounted struct {
	name                   string
	ent                    entitlement
	drawW, guaranteedW     float64
	fresh                  bool
	intendedW, unintendedW float64
	missedW                float64
	batteryW               float64 // the part of the attributed import a battery's discharge supplied
}

// split attributes the interval's import to the loads, in watts, by
// DEC-GUARANTEED-DRAW-TAKES-SURPLUS-FIRST.
func split(acc []accounted, siteFresh bool, importW float64) {
	var pool []*accounted
	for i := range acc {
		a := &acc[i]
		if !siteFresh || !a.fresh {
			// Import whole, never solar: the guaranteed part intended.
			a.intendedW, a.unintendedW = a.guaranteedW, a.drawW-a.guaranteedW
			continue
		}
		pool = append(pool, a)
	}
	var totalW float64
	for _, a := range pool {
		totalW += a.drawW
	}
	attributed := math.Min(importW, totalW)
	surplus := totalW - attributed

	// Slots are the loads holding one rank; a share group holds the rank of
	// its first member.
	groupRank := map[string]int{}
	for _, a := range pool {
		if g := a.ent.group; g != "" {
			if r, ok := groupRank[g]; !ok || a.ent.rank < r {
				groupRank[g] = a.ent.rank
			}
		}
	}
	// A group slots at the rank of its first integrated member (the lowest
	// rank number among the members present in acc), not at each member's own.
	bySlot := map[int][]*accounted{}
	var ranks []int
	for _, a := range pool {
		r := a.ent.rank
		if g := a.ent.group; g != "" {
			r = groupRank[g]
		}
		if _, ok := bySlot[r]; !ok {
			ranks = append(ranks, r)
		}
		bySlot[r] = append(bySlot[r], a)
	}
	sort.Ints(ranks)

	// Guaranteed draws claim the surplus in rank order; the uncovered part is
	// intended, shared in proportion to each member's guaranteed draw.
	var intended float64
	for _, r := range ranks {
		var g float64
		for _, a := range bySlot[r] {
			g += a.guaranteedW
		}
		covered := math.Min(g, surplus)
		surplus -= covered
		if g > 0 {
			for _, a := range bySlot[r] {
				a.intendedW = (g - covered) * a.guaranteedW / g
			}
		}
		intended += g - covered
	}

	// The rest is unintended: blamed to surplus-drawn power first, then to
	// guaranteed draw surplus covered, lowest rank first, each up to its own
	// draw and shared in proportion within a rank.
	rest := attributed - intended
	rest = blame(rest, ranks, bySlot, func(a *accounted) float64 { return a.drawW - a.guaranteedW })
	blame(rest, ranks, bySlot, func(a *accounted) float64 { return a.guaranteedW - a.intendedW })
}

// blame spreads rest watts of unintended import over the capacity room gives
// each load, lowest rank (the last slot) first, and returns what is left.
func blame(rest float64, ranks []int, bySlot map[int][]*accounted, room func(*accounted) float64) float64 {
	for i := len(ranks) - 1; i >= 0 && rest > 0; i-- {
		var capW float64
		for _, a := range bySlot[ranks[i]] {
			capW += room(a)
		}
		if capW <= 0 {
			continue
		}
		take := math.Min(rest, capW)
		for _, a := range bySlot[ranks[i]] {
			a.unintendedW += take * room(a) / capW
		}
		rest -= take
	}
	return rest
}

// missed attributes the interval's missed surplus to the eligible loads, in
// watts (DEF-MISSED-SURPLUS, DEC-MISSED-SURPLUS-UPPER-BOUND). It is the
// export, up to the summed room of the eligible loads, assigned in priority
// order, each load up to its room below its maximum, whatever held it back
// (REQ-MISSED-SURPLUS-001.C1). A share group holds the rank of its first
// member and its members take their part in proportion to their room, never
// by weight. A load's own draw plays no part: the room is measured from the
// command in force, so export before the controller's capped state sets
// still counts.
func missed(acc []accounted, exportW float64) {
	if exportW <= 0 {
		return
	}
	groupRank := map[string]int{}
	for i := range acc {
		if g := acc[i].ent.group; g != "" {
			if r, ok := groupRank[g]; !ok || acc[i].ent.rank < r {
				groupRank[g] = acc[i].ent.rank
			}
		}
	}
	bySlot := map[int][]*accounted{}
	var ranks []int
	for i := range acc {
		a := &acc[i]
		if !a.ent.eligible || a.ent.roomW <= 0 {
			continue
		}
		r := a.ent.rank
		if g := a.ent.group; g != "" {
			r = groupRank[g]
		}
		if _, ok := bySlot[r]; !ok {
			ranks = append(ranks, r)
		}
		bySlot[r] = append(bySlot[r], a)
	}
	sort.Ints(ranks)
	rest := exportW
	for _, r := range ranks {
		var room float64
		for _, a := range bySlot[r] {
			room += a.ent.roomW
		}
		take := math.Min(rest, room)
		for _, a := range bySlot[r] {
			a.missedW += take * a.ent.roomW / room
		}
		rest -= take
	}
}

// couldTakeW is the most the load could have taken of surplus it missed under
// binding b: its own maximum where the site's hard limit sets its maximum
// below that.
func (cfg Config) couldTakeW(b Binding) float64 {
	if b == BindingSiteHardLimit && cfg.siteSetsMax() {
		return cfg.Load.OwnMaxW
	}
	return cfg.CeilingW()
}
