package core

import (
	"math"
	"time"

	"github.com/Resident-X/solcharge/internal/core/calendar"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// DefaultUnaccounted is the length of [Ledger.Unaccounted] when none is
// configured.
const DefaultUnaccounted = 20

// Reasons an interval is reported as one the device meter could not cover
// (REQ-UNOBSERVED-ENERGY-001.C3).
const (
	ReasonNoReading = "no fresh cumulative reading on one side of the gap, or the device type has none"
	ReasonReset     = "the device's cumulative reading fell: it was replaced or reset"
)

// Meter is a load's record of its device's cumulative energy: the reading
// last taken as a baseline and what the ledger held then, so the energy the
// measured power did not explain can be told from the meter
// (DEC-LOAD-ENERGY-FOLLOWS-DEVICE-METER).
type Meter struct {
	// Valid is whether Wh and At are a baseline.
	Valid bool      `json:"valid"`
	Wh    float64   `json:"wh"`
	At    time.Time `json:"at"`
	// AccountedWh is the load's total in the ledger at the baseline reading's
	// own instant, ReadAt, taken from the ledger's own integration up to it, so
	// energy measured power put in since is not counted again when the next
	// reading settles (JRN-REVIEW-ENERGY-001.C2,
	// REQ-IMPORT-CONSERVATION-001.C1). A file written before ReadAt existed
	// holds zero there and the total at the decision, as it always had.
	AccountedWh float64   `json:"accounted_wh"`
	ReadAt      time.Time `json:"read_at"`
	// CreditWh is the energy the measured power explained beyond the
	// meter's increase, held against later positive residual so no class
	// goes down (REQ-RECORDS-PERSIST-001.C2).
	CreditWh float64 `json:"credit_wh"`
	// GuaranteedW is the load's guaranteed draw (DEF-GUARANTEED-DRAW) as of
	// its last observed decision.
	GuaranteedW float64 `json:"guaranteed_w"`
	// LastSeen is the load's last observed decision.
	LastSeen time.Time `json:"last_seen"`

	// The open gap's record of the decisions inside it, kept in the state
	// file so a restart in the middle of a gap still counts a lapse seen
	// before it (REQ-UNOBSERVED-ENERGY-001.C2). GapAt is the last decision
	// inside the gap (zero when none), GapGuaranteedW the guaranteed draw it
	// set, and GapCoveredWh the energy the guarantee in force at the start of
	// each earlier stretch covers, up to GapAt. A file written before these
	// existed holds zero, and the gap is judged by the lesser of the draw
	// before and after.
	GapAt          time.Time `json:"gap_at"`
	GapGuaranteedW float64   `json:"gap_guaranteed_w"`
	GapCoveredWh   float64   `json:"gap_covered_wh"`

	// The open gap: the load not observed since GapStart. A restart opens
	// one for every load ([Restore]); gapDowntime is that restart's downtime
	// not yet credited.
	gap, gapLost, gapRestart, gapDowntime bool
	gapStart                              time.Time
}

// gapStretch is the stretch of the open gap that ends at a decision: where it
// starts and the guarantee in force at its start. g is the guaranteed draw
// that decision sets. The stretch before the first decision inside the gap
// starts at the last observed decision with the last observed guarantee; one
// across a restart's downtime, or a whole gap with no decision inside it that
// ends at the settling decision (settling), takes the lesser of the guarantee
// before and after (REQ-UNOBSERVED-ENERGY-001.C2).
func (m Meter) gapStretch(g float64, settling bool) (time.Time, float64) {
	from, w := m.GapAt, m.GapGuaranteedW
	if m.GapAt.IsZero() {
		from, w = m.gapStart, m.GuaranteedW
	}
	if settling && m.GapAt.IsZero() || m.gapDowntime {
		w = math.Min(w, g)
	}
	return from, math.Max(0, w)
}

// recordStretch is the one place a decision inside an open gap is booked, for
// every path that handles one: an unobserved decision, an observed decision
// whose meter reading cannot settle the gap, and the decision that does settle
// it (settling). It adds the guarantee in force at the stretch's start times
// the stretch's length to GapCoveredWh, records the guarantee g this decision
// sets for the next stretch, and clears the restart's downtime flag. Across a
// restart's downtime nothing shows when the guarantee ended, so the lesser
// figure goes on until a decision sees more (REQ-UNOBSERVED-ENERGY-001.C2).
func (m *Meter) recordStretch(g float64, now time.Time, settling bool) {
	from, w := m.gapStretch(g, settling)
	m.GapCoveredWh += w * math.Max(0, now.Sub(from).Hours())
	next := g
	if m.gapDowntime {
		next = w
	}
	m.GapAt, m.GapGuaranteedW, m.gapDowntime = now, next, false
}

// Interval is a stretch of time the device meter could not account for.
type Interval struct {
	Load   string    `json:"load"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Reason string    `json:"reason"`
}

// Restore is the ledger a restart resumes from the saved one: its totals
// stand, and every load's meter has an open restart gap from when the load
// was last observed, so the first reading after the restart brings in the
// energy drawn while the system was down (REQ-UNOBSERVED-ENERGY-001.C1).
// maxUnaccounted is the configured length of the list of intervals no meter
// covered and maxSessions that of the ended sessions kept. A session in
// progress resumes as saved: it goes on if the load is available at the first
// decision, and ends at the first that sees it unavailable
// (REQ-SESSION-RECORD-001.C1). A file written before sessions existed holds
// none. sessionLoads are the configured loads: a session saved for any other
// load is dropped, since nothing would ever end it; one saved for a load now
// declared always available is dropped at its first decision, which reads the
// declaration (REQ-SESSION-RECORD-001.C1, DEF-SESSION).
func Restore(saved Ledger, maxUnaccounted, maxSessions int, sessionLoads []string) Ledger {
	l := saved
	l.MaxUnaccounted, l.MaxSessions = maxUnaccounted, maxSessions
	l.Open = map[string]Session{}
	for _, n := range sessionLoads {
		if s, ok := saved.Open[n]; ok {
			l.Open[n] = s
		}
	}
	l.start, l.seen = nil, nil
	l.Meters = map[string]Meter{}
	for n, m := range saved.Meters {
		if !m.LastSeen.IsZero() {
			m.gap, m.gapRestart, m.gapDowntime, m.gapStart = true, true, true, m.LastSeen
		}
		l.Meters[n] = m
	}
	return l
}

// usableEnergy is whether the load's cumulative reading is a fresh, finite,
// non-negative reading by the load's own freshness bound.
func (l LedgerLoad) usableEnergy(now time.Time) bool {
	return EnergyUsable(l.Energy, now, l.Cfg.Load.Draw.MaxAge)
}

// EnergyUsable is whether a cumulative energy reading is a finite,
// non-negative one, not replayed and younger than maxAge: a reading at its
// bound is stale (DEF-STALE-MEASUREMENT).
func EnergyUsable(r site.Reading, now time.Time, maxAge time.Duration) bool {
	if r.Received.IsZero() || r.Replayed || math.IsNaN(r.Value) || math.IsInf(r.Value, 0) || r.Value < 0 {
		return false
	}
	age := now.Sub(r.Received)
	return age >= 0 && age < maxAge
}

// settleMeters takes each load's device meter into the totals after the
// interval is integrated: the meter's increase since its baseline less what
// measured power already put in the ledger is import, never solar, intended
// only up to a guaranteed draw in force throughout a gap
// (REQ-UNOBSERVED-ENERGY-001.C1, .C2, DEC-LOAD-ENERGY-FOLLOWS-DEVICE-METER).
// Where the meter cannot cover a gap, or reads below its baseline, the
// interval is reported instead (REQ-UNOBSERVED-ENERGY-001.C3).
func (l *Ledger) settleMeters(prev Ledger, loads []LedgerLoad, now time.Time, loc *time.Location) {
	l.Meters = make(map[string]Meter, len(prev.Meters)+len(loads))
	for n, m := range prev.Meters {
		l.Meters[n] = m
	}
	l.Unaccounted = append([]Interval(nil), prev.Unaccounted...)
	if loc == nil {
		loc = time.UTC
	}
	dayStart, _ := calendar.Day(loc, now)
	for _, ld := range loads {
		l.settle(ld, prev.At, prev.Loads[ld.Name].Total.Sum(), now, dayStart)
	}
}

func (l *Ledger) settle(ld LedgerLoad, prevAt time.Time, prevTotal float64, now, dayStart time.Time) {
	name := ld.Name
	m := l.Meters[name]
	observed := l.seen[name]
	g := l.start[name].guaranteedW
	if !observed {
		if !m.gap && !m.LastSeen.IsZero() {
			m.gap, m.gapStart = true, m.LastSeen
		}
		if m.gap && ld.Cfg.lost(ld.In, now) {
			m.gapLost = true
		}
		if m.gap {
			m.recordStretch(g, now, false)
		}
		l.Meters[name] = m
		return
	}
	// A reading settles once, when a decision first sees it: one received
	// after the baseline's reading, or any usable one without a baseline. The
	// same reading at later decisions, and one received before the baseline's,
	// settle nothing and move nothing (JRN-REVIEW-ENERGY-001.C2,
	// REQ-IMPORT-CONSERVATION-001.C1).
	// A reading received before the interval just integrated (the previous
	// decision, or, with nothing integrated yet, now) has no exact place in the
	// ledger's own figures, and a clamp to the previous total would count the
	// draw since its receipt again, so it is passed over for the next reading
	// (JRN-REVIEW-ENERGY-001.C2, REQ-IMPORT-CONSERVATION-001.C1).
	integrated := !prevAt.IsZero() && now.After(prevAt)
	since := now
	if integrated {
		since = prevAt
	}
	// While the load was unobserved the ledger integrated none of that span for
	// the meter, so a reading received during the gap, before the previous
	// decision, double counts nothing: it closes the gap at the first observed
	// decision, anchored at the total the gap left, which the ledger held
	// throughout it (REQ-UNOBSERVED-ENERGY-001.C1, .C2).
	if m.gap && m.Valid && !ld.Energy.Received.Before(m.gapStart) {
		since = m.gapStart
	}
	usable := ld.usableEnergy(now) && (!m.Valid || ld.Energy.Received.After(m.ReadAt)) && !ld.Energy.Received.Before(since)
	from := m.At
	// The load's total at the reading's own instant, from the ledger's own
	// figures: the total at the previous decision plus the share of this
	// interval's integrated increment that lies before the reading. The driver
	// stamps a reading on receipt, so a reading first seen now was received in
	// [previous decision, now] (DEC-LOAD-ENERGY-FOLLOWS-DEVICE-METER). With no
	// interval integrated the increment is zero (JRN-REVIEW-ENERGY-001.C2,
	// REQ-IMPORT-CONSERVATION-001.C1).
	var anchor, totalBefore float64
	if usable {
		totalBefore = l.Loads[name].Total.Sum()
		anchor = totalBefore
		if integrated {
			anchor = prevTotal
			span := now.Sub(prevAt)
			frac := math.Min(1, math.Max(0, float64(ld.Energy.Received.Sub(prevAt))/float64(span)))
			anchor += (totalBefore - prevTotal) * frac
		}
	}
	// A gap lives exactly as long as the baseline it refers to: with a
	// baseline and no usable reading yet it stays open, flags, start and
	// guaranteed draw unchanged, so a stretch is either accounted from the
	// meter or reported, never both (REQ-UNOBSERVED-ENERGY-001.C1, .C3).
	if m.gap && m.Valid && !usable {
		m.recordStretch(g, now, false)
		l.Meters[name] = m
		return
	}
	m.LastSeen = now
	switch {
	case m.gap && !m.Valid:
		l.report(name, m.gapStart, now, ReasonNoReading)
	case !usable:
	case !m.Valid:
	case ld.Energy.Value < m.Wh:
		start := m.At
		if m.gap {
			start = m.gapStart
		}
		l.report(name, start, now, ReasonReset)
	default:
		l.settleResidual(ld, &m, g, now, dayStart, from, anchor)
	}
	if usable {
		// what settling booked is in the total at the reading's instant too
		m.Valid, m.Wh, m.At, m.AccountedWh, m.ReadAt = true, ld.Energy.Value, now, anchor+l.Loads[name].Total.Sum()-totalBefore, ld.Energy.Received
	}
	m.gap, m.gapLost, m.gapRestart, m.gapDowntime, m.gapStart = false, false, false, false, time.Time{}
	m.GapAt, m.GapGuaranteedW, m.GapCoveredWh = time.Time{}, 0, 0
	m.GuaranteedW = g
	l.Meters[name] = m
}

// settleResidual adds the meter's increase not explained by measured power as
// import. A gap's residual counts as intended only up to what the guarantee
// covered: each stretch of the gap at the guarantee in force at its start,
// the first at the last observed one, so a guarantee that lapsed inside the
// gap is credited only for the time it was in force; a gap with no decision
// inside it keeps the lesser of the guarantee before and after
// (REQ-UNOBSERVED-ENERGY-001.C2).
func (l *Ledger) settleResidual(ld LedgerLoad, m *Meter, g float64, now, dayStart, from time.Time, atReading float64) {
	residual := (ld.Energy.Value - m.Wh) - (atReading - m.AccountedWh)
	if residual < 0 {
		m.CreditWh -= residual
		return
	}
	use := math.Min(m.CreditWh, residual)
	m.CreditWh -= use
	residual -= use
	if residual <= 0 {
		return
	}
	binding, intended := BindingFailSafe, 0.0
	if m.gap {
		from = m.gapStart
		if m.gapLost && !m.gapRestart {
			binding = BindingLost
		}
		last, w := m.gapStretch(g, true)
		covered := m.GapCoveredWh + w*math.Max(0, now.Sub(last).Hours())
		intended = math.Min(residual, covered)
	}
	today := 1.0
	if span := now.Sub(from); span > 0 && from.Before(dayStart) {
		today = float64(now.Sub(dayStart)) / float64(span)
	}
	l.addImport(ld.Name, intended, residual-intended, binding, today)
}

// addImport adds import the meter found to a load's totals and the site's:
// never solar, the unintended part filed under binding.
func (l *Ledger) addImport(name string, intendedWh, unintendedWh float64, binding Binding, today float64) {
	e := Classes{IntendedWh: intendedWh, UnintendedWh: unintendedWh}
	loss := Losses{UnintendedByBinding: map[Binding]float64{binding: unintendedWh}, MissedByBinding: map[Binding]float64{}}
	l.add(name, e, loss, 0, today) // a gap has no paired battery reading, so no battery share
}

// report adds an interval no meter could cover, newest last, keeping the
// configured length.
func (l *Ledger) report(name string, start, end time.Time, why string) {
	l.Unaccounted = append(l.Unaccounted, Interval{Load: name, Start: start, End: end, Reason: why})
	n := l.MaxUnaccounted
	if n < 1 {
		n = DefaultUnaccounted
	}
	if len(l.Unaccounted) > n {
		l.Unaccounted = append([]Interval(nil), l.Unaccounted[len(l.Unaccounted)-n:]...)
	}
}
