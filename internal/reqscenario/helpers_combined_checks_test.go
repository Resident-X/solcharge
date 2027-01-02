package reqscenario_test

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// check judges one criterion over a recorded run. It counts the samples where
// the criterion's condition arose and names each departure; each exception it
// applies names the node that states it. spoil alters a run where the
// condition arose at sample k so that it departs from the criterion, which the
// check must then report. unproduced names the clauses and outcomes no set
// produces.
type check struct {
	id    string
	judge func(tr *trace) found
	spoil func(tr *trace, k int)
	// also are further ways of breaking the criterion, each of which the
	// check must report.
	also       []func(tr *trace, k int)
	unproduced string
}

const (
	settle = 30 * time.Second // a meter interval, the response time and a decision
	tolW   = 1.0
)

// alter applies f to load i (or both for i < 0) in the samples from k for d.
func alter(tr *trace, k, i int, d time.Duration, f func(l *rs.LoadSample, s *rs.Sample)) {
	for j := k; j < len(tr.s) && tr.s[j].At-tr.s[k].At <= d; j++ {
		for x := range tr.s[j].Loads {
			if i < 0 || x == i {
				f(&tr.s[j].Loads[x], &tr.s[j])
			}
		}
	}
}

const spoilFor = 12 * time.Minute // longer than any grace a check allows

func setLevel(w float64) func(l *rs.LoadSample, s *rs.Sample) {
	return func(l *rs.LoadSample, _ *rs.Sample) { l.LevelW = w }
}

// raised is whether load i's level rose at sample k.
func (tr *trace) raised(k, i int) bool { return k > 0 && tr.l(k, i).LevelW > tr.l(k-1, i).LevelW+tolW }

func (tr *trace) lowered(k, i int) bool { return k > 0 && tr.l(k, i).LevelW < tr.l(k-1, i).LevelW-tolW }

// counted is the most load i may be taking at k, as the limits count it. A
// load is counted at the higher of its command and its draw
// (REQ-LOST-LOAD-001.C4); one whose meter is silent also at the last draw
// measured, as a stale reading lowers no count (REQ-LOST-LOAD-001,
// OBL-SAFETY-001.C8); and a lost one at its last command until its fail-safe
// time has passed (REQ-LOST-LOAD-001.C2). The record shows the loss a little
// after the last command the system counts from, so the time is taken short.
func (tr *trace) counted(k, i int) float64 {
	l := tr.l(k, i)
	w := math.Max(l.LevelW, l.DrawW)
	if !l.Lost {
		if !l.MeterFresh {
			w = math.Max(w, l.MeterW)
		}
		return w
	}
	since := k
	for since > 0 && tr.l(since-1, i).Lost {
		since--
	}
	switch lost := tr.s[k].At - tr.s[since].At; {
	case lost < tr.p[i].FailSafeTime-settle:
		for j := since; j >= 0 && tr.s[since].At-tr.s[j].At <= tr.p[i].LossBound; j-- {
			w = math.Max(w, tr.l(j, i).LevelW)
		}
	case lost > tr.p[i].FailSafeTime:
		// From then at its fail-safe draw (REQ-LOST-LOAD-001).
		return tr.p[i].FailSafeW
	}
	return w
}

// takes is load i's draw at k as the limit has to allow for it: what it
// draws, and for a lost load what it is counted at (REQ-LOST-LOAD-001.C2).
func (tr *trace) takes(k, i int) float64 {
	if tr.l(k, i).Lost {
		return tr.counted(k, i)
	}
	return tr.l(k, i).DrawW
}

// onLimit is w watts of load i as the site's hard limit counts them
// (DEC-INSTALLATION-CONFIG-STRICT-YAML).
func (tr *trace) onLimit(i int, w float64) float64 { return w * tr.p[i].CountedPerW }

// commandedOnLimit is both loads' commands as the hard limit counts them.
func (tr *trace) commandedOnLimit(k int) float64 {
	return tr.onLimit(0, tr.l(k, 0).LevelW) + tr.onLimit(1, tr.l(k, 1).LevelW)
}

// room is the draw a limit in force leaves load i at k, beside the other as it
// is counted: the site's hard limit, and the lowest limit on import. A forced
// run turns down or stops the other's surplus-drawn power to take room, so of
// a load it can reduce only what that load keeps is held
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
func (tr *trace) room(k, i int) float64 {
	hard, imp := tr.rooms(k, i)
	return math.Min(hard, imp)
}

// rooms is [trace.room] under each limit: the site's hard limit, and the lowest
// limit on import, infinite where none is in force.
func (tr *trace) rooms(k, i int) (hard, imp float64) {
	o := 1 - i
	held := tr.counted(k, o)
	if l := tr.l(k, o); tr.forced(k, i) && !tr.forced(k, o) && l.Available && !l.Lost {
		keeps := tr.guaranteed(k, o)
		if tr.protected(k, o) {
			keeps = math.Max(keeps, tr.p[o].FloorW)
		}
		held = math.Min(held, keeps)
	}
	// In watts of load i.
	hard, imp = (tr.siteLimitW-tr.onLimit(o, held))/tr.p[i].CountedPerW, math.Inf(1)
	if lim := tr.limitW(k); lim > 0 {
		house := tr.s[k].GridNowW - tr.l(k, 0).DrawW - tr.l(k, 1).DrawW
		imp = lim - house - math.Min(tr.l(k, o).DrawW, held)
	}
	return hard, imp
}

// fits is the highest level of load i within w watts
// (REQ-LIMITED-FORCED-RUN-001.C3).
func (tr *trace) fits(i int, w float64) float64 {
	p := tr.p[i]
	w = math.Min(w, tr.c.maxW(i))
	if w+tolW < p.FloorW {
		return 0
	}
	if tr.c.onoff(i) {
		return combOnOffW
	}
	return math.Floor((w+tolW)/p.StepW) * p.StepW
}

// heldByItsMeter is whether the load's own draw leaves it held below its
// power whatever the limits: with no fresh measurement of it the load is held
// at most at its floor and never started or raised (DEC-PREDECESSOR-DIVERGENCES,
// unmeasured-load-floor-or-off), and one drawing less than it is offered is
// offered its draw and the headroom, in a forced run too (the same decision,
// underdraw-headroom-in-forced-run).
func (tr *trace) heldByItsMeter(k, i int) bool {
	l := tr.l(k, i)
	return !l.MeterFresh && l.LevelW <= tr.p[i].FloorW+tolW ||
		l.LevelW > 0 && l.DrawW < l.LevelW-tr.p[i].ToleranceW
}

// drewLess is whether load i drew less than it was offered within the time a
// raise may take to follow: until then the offer is still bounded above the
// draw it last measured (REQ-UNDERDRAW-HEADROOM-001.C1).
func (tr *trace) drewLess(k, i int) bool {
	for j := k; j >= 0 && tr.s[k].At-tr.s[j].At <= settle; j-- {
		if l := tr.l(j, i); l.LevelW > 0 && l.DrawW < l.LevelW-tr.p[i].ToleranceW {
			return true
		}
	}
	return false
}

// forcedFits judges a settled forced run against the highest level that fits:
// below it is a departure, whether from off or running. A device protection
// holds the load as it is (OBL-SAFETY-001.C15).
func (tr *trace) forcedFits(want func(level, fit float64) string) found {
	return tr.persists(time.Minute+settle, func(k int) (bool, string) {
		for i := range 2 {
			if !tr.forced(k, i) || !tr.l(k, i).Available || tr.l(k, i).Lost || !tr.quiet(k, 60) || !tr.s[k].GridFresh || tr.protected(k, i) {
				continue
			}
			l := tr.l(k, i)
			if !l.MeterFresh && l.LevelW <= tr.p[i].FloorW+tolW {
				continue
			}
			fit := tr.fits(i, tr.room(k, i))
			// A running load is raised only on the configured hysteresis above
			// the new level (DEC-CONTINUOUS-RAISE-ON-PROPORTIONAL-EVIDENCE).
			if level := tr.l(k, i).LevelW; level > 0 && !tr.c.onoff(i) && level < fit {
				fit = math.Max(level, tr.fits(i, tr.room(k, i)-tr.p[i].HysteresisW))
			}
			// One drawing less than offered is owed its draw and the headroom,
			// to the step below (DEC-PREDECESSOR-DIVERGENCES,
			// underdraw-headroom-in-forced-run).
			if l.LevelW > 0 && l.DrawW < l.LevelW-tr.p[i].ToleranceW {
				owed := math.Min(fit, math.Max(tr.p[i].FloorW, math.Floor((l.DrawW+tr.p[i].HeadroomW+tolW)/tr.p[i].StepW)*tr.p[i].StepW))
				if l.LevelW >= owed-tolW {
					continue
				}
				return true, want(l.LevelW, owed)
			}
			if fit >= tr.c.maxW(i)-tolW && tr.l(k, i).LevelW >= tr.c.maxW(i)-tolW {
				continue // not held by a limit
			}
			return true, want(tr.l(k, i).LevelW, fit)
		}
		return false, ""
	})
}

// forcedStarts judges that a forced run that is off starts once its floor
// fits, whatever the surplus does meanwhile (REQ-LIMITED-FORCED-RUN-001.C1).
// It waits for a fresh site reading (REQ-RAISE-UNDER-CAP-001.C3), a device
// protection (OBL-SAFETY-001.C15), a measurement of itself
// (DEC-PREDECESSOR-DIVERGENCES, unmeasured-load-floor-or-off) and the room
// another load keeps: a guaranteed draw, another forced run, a protected floor
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
func (tr *trace) forcedStarts() found {
	return tr.persists(time.Minute+settle, func(k int) (bool, string) {
		for i := range 2 {
			l := tr.l(k, i)
			if !tr.forced(k, i) || l.LevelW > 0 || !l.Available || l.Lost || !l.MeterFresh || !tr.s[k].GridFresh || tr.protected(k, i) {
				continue
			}
			if fit := tr.fits(i, tr.room(k, i)); fit > 0 {
				return true, fmt.Sprintf("load%d's forced run has not started where %.0f W fits", i, fit)
			}
		}
		return false, ""
	})
}

// fromOffAndRunning is a forced run judged both for starting and for the level
// it settles at.
func (tr *trace) fromOffAndRunning(want func(level, fit float64) string) found {
	f, g := tr.forcedFits(want), tr.forcedStarts()
	f.bad = append(f.bad, g.bad...)
	f.arose = append(f.arose, g.arose...)
	slices.Sort(f.arose)
	f.arose = slices.Compact(f.arose)
	return f
}

// limitedForced is a settled forced run that a limit holds below its power.
func (tr *trace) limitedForced(k int) int {
	for i := range 2 {
		if tr.forced(k, i) && tr.l(k, i).Available && !tr.l(k, i).Lost && tr.l(k, i).LevelW < tr.c.maxW(i)-tolW && tr.quiet(k, 5) && tr.steady(k, 5) {
			return i
		}
	}
	return -1
}

func spoilForced(level func(tr *trace, i int) float64) func(tr *trace, k int) {
	return func(tr *trace, k int) {
		for i := range 2 {
			if tr.forced(k, i) {
				alter(tr, k, i, spoilFor, func(l *rs.LoadSample, s *rs.Sample) {
					w := level(tr, i)
					s.GridNowW += w - l.DrawW // the site meter sees the change
					l.LevelW, l.DrawW = w, w
				})
			}
		}
	}
}

// The limits a forced run's status names (OBL-USABILITY-001.C2).
const (
	saidHard   = "the site's hard limit"
	saidImport = "the site's import limit"
	saidCap    = "the policy's peak-import cap"
)

// saidPower is w as a status words it.
func saidPower(w float64) string {
	w = math.Round(w)
	if w >= 1000 {
		return strconv.FormatFloat(w/1000, 'f', -1, 64) + " kW"
	}
	return strconv.FormatFloat(w, 'f', -1, 64) + " W"
}

// holding names the limits that account for load i's level at k, by the room
// each measured leaves it; where neither does, the one its binding names.
func (tr *trace) holding(k, i int) []string {
	l := tr.l(k, i)
	importName := saidImport
	if c := tr.s[k].CapW; c > 0 && (tr.importLimit == 0 || c < tr.importLimit) {
		importName = saidCap
	}
	var out []string
	hard, imp := tr.rooms(k, i)
	for _, r := range []struct {
		name string
		w    float64
	}{{saidHard, hard}, {importName, imp}} {
		fit := tr.fits(i, r.w)
		if fit < tr.c.maxW(i)-tolW && l.LevelW <= fit+tolW && l.LevelW >= tr.fits(i, r.w-tr.p[i].HysteresisW)-tolW {
			out = append(out, r.name)
		}
	}
	switch {
	case len(out) > 0:
	case l.Binding == "site-hard-limit":
		out = []string{saidHard}
	case l.Binding == "import-cap":
		out = []string{importName}
	}
	return out
}

// saysLimit judges that load i's status says its run is limited, the level it
// runs at and which limit holds it, or that it does not run and which limit
// holds it (REQ-LIMITED-FORCED-RUN-002.C1).
func (tr *trace) saysLimit(k, i int) string {
	l := tr.l(k, i)
	holds := tr.holding(k, i)
	for _, name := range holds {
		said := "is limited to " + saidPower(l.LevelW) + " by " + name + "."
		if l.LevelW == 0 {
			said = "is not running. " + strings.ToUpper(name[:1]) + name[1:] + " leaves no room for it."
		}
		if strings.Contains(l.Reason, said) {
			return ""
		}
	}
	return fmt.Sprintf("the status %q does not say the run is held at %s by %s", l.Reason, saidPower(l.LevelW), strings.Join(holds, " or "))
}

// told judges the words of a forced run a limit holds. Where the load's device
// protection, and not a limit, holds it, its words say that
// (REQ-LIMITED-FORCED-RUN-002.C2).
func (tr *trace) told() found {
	return tr.persists(settle, func(k int) (bool, string) {
		i := tr.limitedForced(k)
		if i < 0 || tr.protected(k, i) || !tr.quiet(k, 30) || tr.heldByItsMeter(k, i) {
			return false, ""
		}
		// Held by a limit as the room measured shows, whatever the product
		// says binds it.
		level, room := tr.l(k, i).LevelW, tr.room(k, i)
		fit := tr.fits(i, room)
		byRoom := tr.s[k].GridFresh && fit < tr.c.maxW(i)-tolW && level <= fit+tolW && level >= tr.fits(i, room-tr.p[i].HysteresisW)-tolW
		switch tr.l(k, i).Binding {
		case "site-hard-limit", "import-cap":
			byRoom = true
		}
		if !byRoom {
			return false, ""
		}
		return true, tr.saysLimit(k, i)
	})
}

// sustains is whether surplus carries load i's floor at k beside what the
// other load keeps of it: all but what it gives up before load i is stopped,
// which is what it draws above its floor and guaranteed draw, and its floor
// too where it ranks lower and may be stopped. One that is not heard, or not
// following its command, is counted to give nothing
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
func (tr *trace) sustains(k, i int) bool {
	o := 1 - i
	other := tr.l(k, o)
	keeps := other.DrawW
	if tr.heard(k, o) && other.DrawW <= other.LevelW+tr.p[o].ToleranceW {
		keeps = math.Min(tr.guaranteed(k, o), other.DrawW)
		if tr.shared() || o == tr.higher(k) || tr.protected(k, o) {
			keeps = math.Max(keeps, math.Min(other.DrawW, tr.p[o].FloorW))
		}
	}
	return tr.s[k].SurplusW-keeps+tolW >= tr.p[i].FloorW
}

// heard is whether load i's own meter is fresh and the load not lost.
func (tr *trace) heard(k, i int) bool { return tr.l(k, i).MeterFresh && !tr.l(k, i).Lost }

// unentitledBeyond is the import at k that no entitlement covers.
func (tr *trace) unentitledBeyond(k int) float64 {
	g := 0.0
	for i := range 2 {
		g += math.Min(tr.guaranteed(k, i), tr.l(k, i).DrawW)
	}
	return tr.s[k].GridNowW - math.Max(0, g-math.Max(0, tr.s[k].SurplusW))
}

// heldPastBound is whether load i has been held at its floor, on for an on/off
// load, through a spell that surplus does not sustain and nothing entitles,
// past the configured import or time (REQ-FLOOR-HOLD-BOUND-001.C1, .C2), which
// state no exception for what other loads have to give. A device protection
// keeps it on until it may stop (OBL-SAFETY-001.C15). A stale measurement ends
// no spell and stops no clock: only its import goes uncounted.
func (tr *trace) heldPastBound(k, i int) bool {
	if tr.protected(k, i) {
		return false
	}
	n, wh := 0, 0.0
	for j := k; j >= 0; j-- {
		l := tr.l(j, i)
		if l.LevelW == 0 || l.LevelW > tr.p[i].FloorW+tolW || !tr.surplusOnly(j, i) || tr.s[j].GridFresh && l.MeterFresh && tr.sustains(j, i) {
			break
		}
		n++
		if !tr.s[j].GridFresh {
			continue
		}
		// A hold counts only the import no other load is already giving up:
		// not what a lower-ranked load drawing surplus gives first, and of
		// what two of one rank share, its share by its draw
		// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
		imp, other := math.Max(0, tr.s[j].GridNowW-tr.entitledImport(j)), tr.l(j, 1-i)
		switch {
		case tr.shared() && l.DrawW+other.DrawW > 0:
			imp *= l.DrawW / (l.DrawW + other.DrawW)
		// Only a load that follows its command can be counted to give.
		case i == tr.higher(j) && tr.surplusOnly(j, 1-i) && other.DrawW <= other.LevelW+tr.p[1-i].ToleranceW:
			imp = math.Max(0, imp-other.DrawW)
		}
		wh += math.Min(l.DrawW, imp) / 3600
	}
	return time.Duration(n)*time.Second > tr.p[i].FloorHoldTime+settle || wh > tr.p[i].FloorHoldImportWh+tr.p[i].FloorW*settle.Seconds()/3600
}

// staleFor is how long the site reading has been stale at k.
func (tr *trace) staleFor(k int) time.Duration {
	j := k
	for j > 0 && !tr.s[j].GridFresh {
		j--
	}
	return tr.s[k].At - tr.s[j].At
}

// entitled judges that a surplus-only load takes no draw the other's
// guaranteed draw claims: above its floor at once, and at its floor for no
// longer than the floor hold allows (DEC-FLOOR-HOLD-ENDS-ON-IMPORT-OR-TIME),
// or, while the site reading is stale and surplus counts as zero, the fallback
// grace (OBL-SAFETY-001.C12). A device protection holds an on/off load
// (REQ-GIVE-WAY-001.C1).
func (tr *trace) entitled() found {
	return tr.persists(settle, func(k int) (bool, string) {
		for i := range 2 {
			o := 1 - i
			g := tr.guaranteed(k, o)
			l := tr.l(k, i)
			if g == 0 || !tr.surplusOnly(k, i) || tr.l(k, o).LevelW == 0 {
				continue
			}
			// The floor hold's time runs whatever the meters say
			// (REQ-FLOOR-HOLD-BOUND-001.C2).
			if tr.heldPastBound(k, i) {
				return true, fmt.Sprintf("load%d is held at %.0f W past the floor hold's bounds beside the guaranteed draw", i, l.LevelW)
			}
			// A load with no fresh measurement is held at most at its floor
			// (DEC-PREDECESSOR-DIVERGENCES, unmeasured-load-floor-or-off).
			if !l.MeterFresh {
				if !tr.protected(k, i) && l.LevelW > tr.p[i].FloorW+tolW {
					return true, fmt.Sprintf("load%d with no fresh measurement is offered %.0f W, above its floor", i, l.LevelW)
				}
				continue
			}
			if !tr.s[k].GridFresh {
				if l.LevelW > 0 && !tr.protected(k, i) && tr.staleFor(k) > tr.p[i].StaleGrace+settle {
					return true, fmt.Sprintf("load%d is still held %v into a stale site reading", i, tr.staleFor(k))
				}
				continue
			}
			left := math.Max(0, tr.s[k].SurplusW)
			left = math.Max(0, left-tr.l(k, o).DrawW)
			if tr.quiet(k, 30) && !tr.protected(k, i) && l.LevelW > tr.p[i].FloorW+tolW && l.LevelW > left+tr.p[i].StepW {
				return true, fmt.Sprintf("load%d is offered %.0f W of which %.0f W is left beside the guaranteed draw", i, l.LevelW, left)
			}
			return true, ""
		}
		return false, ""
	})
}

// spoilStoppedFirst stops the higher load, an on/off one on surplus alone,
// for an import excess over watts while the lower one keeps level.
func spoilStoppedFirst(level func(tr *trace, o int) float64, over float64) func(tr *trace, k int) {
	return func(tr *trace, k int) {
		h := tr.higher(k)
		o := 1 - h
		tr.c.pairing = []string{"P3", "P2"}[h]
		for _, j := range []int{k - 1, k} {
			for i := range 2 {
				l := &tr.s[j].Loads[i]
				l.ForcedHeld, l.Urgent, l.Available, l.Lost = false, false, true, false
			}
			tr.s[j].Loads[o].LevelW = level(tr, o)
		}
		tr.s[k-1].Loads[h].LevelW, tr.s[k-1].Loads[h].DrawW = combOnOffW, combOnOffW
		tr.s[k].Loads[h].LevelW, tr.s[k].Loads[h].Binding = 0, "import-cap"
		tr.s[k].GridFresh, tr.s[k].GridW = true, tr.limitW(k)+over
	}
}

// spoilHold leaves a surplus-only load at its floor, with no surplus and the
// other on a forced run, past the floor hold's time.
func spoilHold(tr *trace, k int) {
	for i := range 2 {
		o := 1 - i
		if !tr.surplusOnly(k, i) {
			continue
		}
		alter(tr, k, i, tr.p[i].FloorHoldTime+3*time.Minute, func(l *rs.LoadSample, s *rs.Sample) {
			l.LevelW, l.DrawW, l.MeterFresh, l.ForcedHeld, l.Urgent, l.Available, l.Lost = tr.p[i].FloorW, tr.p[i].FloorW, true, false, false, true, false
			s.SurplusW, s.GridNowW, s.GridW, s.GridFresh, s.CapW = 0, tr.p[i].FloorW+tr.c.maxW(o), tr.p[i].FloorW+tr.c.maxW(o), true, 0
		})
		alter(tr, k, o, tr.p[i].FloorHoldTime+3*time.Minute, func(l *rs.LoadSample, _ *rs.Sample) {
			l.LevelW, l.DrawW, l.MeterFresh, l.ForcedHeld, l.Available, l.Lost = tr.c.maxW(o), tr.c.maxW(o), true, true, true, false
		})
		return
	}
}

func spoilEntitled(tr *trace, k int) {
	for i := range 2 {
		if tr.guaranteed(k, 1-i) > 0 && tr.surplusOnly(k, i) {
			alter(tr, k, i, spoilFor, setLevel(tr.p[i].MaxW+5000))
		}
	}
}

// outcomeFor is the record of the occurrence of load i that ended at its
// deadline.
func outcomeFor(l rs.LoadSample) (rs.OutcomeSample, bool) {
	for _, o := range l.Outcomes {
		if o.Deadline == 90*minute {
			return o, true
		}
	}
	return rs.OutcomeSample{}, false
}

// occurrence is the deadline occurrence the run's record is judged for: the
// standing demand's at 90 minutes, or E7's one-off target at 45 minutes; the
// load is negative where the run has neither.
func (tr *trace) occurrence() (load int, due time.Duration) {
	if tr.c.event == "E7-late" {
		return max(tr.c.eventOn, 0), 45 * minute
	}
	return tr.c.deadlineOn, 90 * minute
}

// takeover is whether load i is commanded at k no more than the floor on a
// link established again (OBL-SAFETY-001.C7).
func (tr *trace) takeover(k, i int) bool {
	return tr.l(k, i).Binding == "lost-link" && tr.l(k, i).LevelW <= tr.p[i].FloorW+tolW
}

// met is whether load i's demand has had its target by k, by the occurrence's
// own record or the measured delivery, after which it may have no demand left.
func (tr *trace) met(k, i int) bool {
	l := tr.l(k, i)
	return l.HasTarget && l.DeliveredWh >= l.TargetWh ||
		slices.ContainsFunc(l.Outcomes, func(o rs.OutcomeSample) bool { return o.Reached })
}

// surplusRaise is whether load i was raised at k on surplus alone.
func (tr *trace) surplusRaise(k, i int) bool {
	// A link established again is commanded to the floor at once
	// (OBL-SAFETY-001.C7).
	if tr.takeover(k, i) {
		return false
	}
	return tr.raised(k, i) && tr.guaranteed(k, i) == 0 && tr.surplusOnly(k, i)
}

// supported is the most the site measurement the raise rests on leaves load i:
// its measured draw, less the grid, plus what the other was lowered by in the
// same decision.
func (tr *trace) supported(k, i int) float64 {
	o := 1 - i
	avail := tr.l(k-1, i).DrawW - tr.s[k].GridW
	if d := tr.l(k-1, o).LevelW - tr.l(k, o).LevelW; d > 0 {
		avail += math.Min(d, tr.l(k-1, o).DrawW)
	}
	return avail
}

// limitNeeds is whether a site limit cannot be kept at k without stopping load
// i: the excess is more than all the other load can still give, its guaranteed
// draw included, which a device protection outranks
// (REQ-CAP-REDUCTION-001.C4, OBL-SAFETY-001.C15). A lost load or one a
// protection keeps on gives nothing.
func (tr *trace) limitNeeds(k, i int) bool {
	o := 1 - i
	gives := 0.0
	if !tr.l(k, o).Lost && !tr.protected(k-1, o) {
		gives = tr.l(k-1, o).DrawW
	}
	if tr.siteImportCut(k, i) && tr.s[k].GridW-tr.importLimit > gives+tolW {
		return true
	}
	hard := math.Max(tr.commandedOnLimit(k-1), tr.onLimit(i, tr.counted(k, i))+tr.onLimit(o, tr.counted(k, o))) - tr.siteLimitW
	return hard > tr.onLimit(o, gives)+tolW
}

// siteImportCut is whether load i is cut at k for the site's import limit.
func (tr *trace) siteImportCut(k, i int) bool {
	return tr.importLimit > 0 && tr.l(k, i).Binding == "import-cap" && tr.s[k].GridW > tr.importLimit
}

// cutNeedW is what the reading at k shows over the entitled import, as the
// loads drew when it was taken, or over a limit in force.
func (tr *trace) cutNeedW(k int) float64 {
	guaranteed := 0.0
	for i := range 2 {
		guaranteed += math.Min(tr.guaranteed(k, i), tr.l(k-1, i).DrawW)
	}
	need := tr.s[k].GridW - math.Max(0, guaranteed-math.Max(0, tr.s[k].SurplusW))
	if lim := tr.limitW(k); lim > 0 {
		need = math.Max(need, tr.s[k].GridW-lim)
	}
	return need
}

// cutTwice judges one measurement's excess taken off both loads: where one
// continuous load's reduction already covers what the reading shows over the
// limit or the entitled import, the other is not reduced for the same import
// (REQ-IMPORT-CUT-001.C3).
func (tr *trace) cutTwice() found {
	return tr.each(func(k int) (bool, string) {
		if k == 0 || !tr.s[k].GridFresh || !tr.lowered(k, 0) || !tr.lowered(k, 1) {
			return false, ""
		}
		var removed [2]float64
		for i := range 2 {
			if b := tr.l(k, i).Binding; b != "import-cut" && b != "import-cap" {
				return false, ""
			}
			removed[i] = tr.l(k-1, i).DrawW - tr.l(k, i).LevelW
		}
		need := tr.cutNeedW(k)
		for i := range 2 {
			// The other may still give what restores the export margin, and no
			// more than that and a step.
			o := 1 - i
			export := -tr.s[k].GridNowW > tr.p[i].ExportMarginW+tr.p[i].StepW+tolW
			// Guaranteed draw is lowered only for what the surplus-drawn cut
			// does not cover (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME);
			// an on/off load goes whole where anything is left.
			if tr.guaranteed(k, i) == 0 && tr.guaranteed(k, o) > 0 {
				left := math.Max(0, need-removed[i])
				// A load whose floor does not fit under what is left stops.
				if left > 0 && tr.l(k-1, o).DrawW-left < tr.p[o].FloorW {
					continue
				}
				if tr.c.onoff(o) && left > 0 {
					continue
				}
				// With nothing needed at all, nothing of it may go.
				if export && removed[o] > left+tr.p[o].ExportMarginW+tr.p[o].StepW {
					return true, fmt.Sprintf("load%d's guaranteed draw is cut by %.0f W where load%d's cut leaves %.0f W of the %.0f W", o, removed[o], i, left, need)
				}
				continue
			}
			// Surplus-drawn power gives first whatever it leaves.
			if tr.guaranteed(k, i) > 0 && tr.guaranteed(k, o) == 0 {
				continue
			}
			if need > 0 && !tr.c.onoff(i) && removed[o] > tr.p[i].ExportMarginW+tr.p[i].StepW && removed[i]+tr.p[i].StepW >= need && export {
				return true, fmt.Sprintf("load%d's reduction of %.0f W covers the %.0f W the reading shows, and load%d is reduced by %.0f W too", i, removed[i], need, o, removed[o])
			}
		}
		return true, ""
	})
}

// checks are the criteria the matrix judges, in the graph's terms.
func checks() []check {
	var out []check
	add := func(id, unproduced string, judge func(tr *trace) found, spoil func(tr *trace, k int)) {
		out = append(out, check{id: id, judge: judge, spoil: spoil, unproduced: unproduced})
	}

	add("JRN-OVERRIDE-001.C1", "cancelled; ended by energy; load unavailable for a session (proven by its own scenarios)",
		func(tr *trace) found {
			// Persisting: a decision may lag what the record shows by a meter
			// interval.
			return tr.persists(settle, func(k int) (bool, string) {
				for i := range 2 {
					// After the run's duration it returns to its demands.
					if k > 0 && tr.s[k].At > tr.c.forcedAt()+tr.c.forcedFor()+time.Second && tr.c.forcedOn == i {
						if tr.forced(k, i) {
							return true, fmt.Sprintf("load%d is still in the forced run past its duration", i)
						}
						return true, ""
					}
					if !tr.forced(k, i) || !tr.l(k, i).Available || tr.l(k, i).Lost || tr.protected(k, i) || !tr.quiet(k, 30) || tr.room(k, i) < tr.c.maxW(i) ||
						// No load is started or raised while the import is
						// unknown (REQ-RAISE-UNDER-CAP-001.C3).
						!tr.s[k].GridFresh || tr.heldByItsMeter(k, i) || tr.drewLess(k, i) {
						continue
					}
					if l := tr.l(k, i).LevelW; math.Abs(l-tr.c.maxW(i)) > tolW {
						return true, fmt.Sprintf("load%d runs at %.0f W, not the requested %.0f W, with no limit named", i, l, tr.c.maxW(i))
					}
					return true, ""
				}
				return false, ""
			})
		},
		func(tr *trace, k int) {
			i := tr.c.forcedOn
			alter(tr, k, i, spoilFor, func(l *rs.LoadSample, _ *rs.Sample) {
				l.ForcedHeld, l.LevelW, l.Binding = true, 1, "request"
			})
		})

	below := func(level, fit float64) string {
		if level < fit-tolW {
			return fmt.Sprintf("the forced run is at %.0f W where %.0f W fits", level, fit)
		}
		return ""
	}
	off := spoilForced(func(*trace, int) float64 { return 0 })
	floorSpoil := spoilForced(func(tr *trace, i int) float64 { return tr.p[i].FloorW / 2 })
	add("JRN-OVERRIDE-001.C7", "", func(tr *trace) found { return tr.fromOffAndRunning(below) }, floorSpoil)
	add("REQ-LIMITED-FORCED-RUN-001.C1", "room exactly equal to the power and one watt less (proven by its own scenarios)",
		func(tr *trace) found { return tr.fromOffAndRunning(below) }, floorSpoil)
	add("REQ-LIMITED-FORCED-RUN-001.C2", "", func(tr *trace) found {
		// Only a run that was limited and whose room then grew.
		f := tr.forcedFits(below)
		var arose []int
		low := [2]float64{math.Inf(1), math.Inf(1)}
		for _, k := range f.arose {
			for i := range 2 {
				if tr.forced(k, i) {
					if fit := tr.fits(i, tr.room(k, i)); fit > low[i]+tolW {
						arose = append(arose, k)
					} else {
						low[i] = math.Min(low[i], fit)
					}
				}
			}
		}
		f.arose = arose
		return f
	}, off)
	add("REQ-LIMITED-FORCED-RUN-001.C3", "room exactly at the floor and one watt less (proven by its own scenarios)",
		func(tr *trace) found {
			return tr.forcedFits(func(level, fit float64) string {
				if level == 0 && fit > 0 {
					return fmt.Sprintf("the forced run is off where %.0f W fits", fit)
				}
				return ""
			})
		}, off)

	silence := func(tr *trace, k int) {
		for i := range 2 {
			if tr.forced(k, i) {
				alter(tr, k, i, spoilFor, func(l *rs.LoadSample, _ *rs.Sample) { l.Reason, l.Binding = "Nothing to say.", "request" })
			}
		}
	}
	// reword alters what the forced run's status says.
	reword := func(alterWords func(said string) string) func(tr *trace, k int) {
		return func(tr *trace, k int) {
			for i := range 2 {
				if tr.forced(k, i) {
					alter(tr, k, i, spoilFor, func(l *rs.LoadSample, _ *rs.Sample) { l.Reason = alterWords(l.Reason) })
				}
			}
		}
	}
	misworded := []func(*trace, int){
		// Another level than the one it runs at, or, off, said to be running.
		reword(func(said string) string {
			said = strings.Replace(said, "is limited to ", "is limited to 1", 1)
			return strings.Replace(said, "is not running", "is running", 1)
		}),
		// Another limit than the one that holds it.
		reword(strings.NewReplacer(saidHard, saidCap, saidImport, saidHard, saidCap, saidHard,
			"The site's hard limit", "The policy's peak-import cap", "The site's import limit", "The site's hard limit",
			"The policy's peak-import cap", "The site's hard limit").Replace),
	}
	add("JRN-OVERRIDE-001.C8", "the view's wording and delivery (out of scope)", func(tr *trace) found { return tr.told() }, silence)
	out[len(out)-1].also = misworded
	add("REQ-LIMITED-FORCED-RUN-002.C1", "", func(tr *trace) found { return tr.told() }, silence)
	out[len(out)-1].also = misworded

	capped := func(tr *trace) found {
		return tr.persists(tr.p[0].ImportLimitTime+tr.p[0].CapInterval+settle, func(k int) (bool, string) {
			cap := tr.s[k].CapW
			if cap == 0 || !tr.s[k].GridFresh || tr.sumLevels(k) == 0 {
				return false, ""
			}
			// A device protection is not overridden by the peak-import cap
			// (REQ-CAP-REDUCTION-001.C4).
			over := tr.s[k].GridNowW > cap+tolW
			if over && !(tr.l(k, 0).LevelW == 0 || tr.protected(k, 0)) || over && tr.l(k, 1).LevelW > 0 && !tr.protected(k, 1) {
				return true, fmt.Sprintf("import %.0f W stays over the %.0f W cap with a load drawing", tr.s[k].GridNowW, cap)
			}
			return true, ""
		})
	}
	add("JRN-SET-POLICY-001.C4", "a deadline missed on the cap and its alert (proven by running the whole program)", func(tr *trace) found {
		f := capped(tr)
		// A deadline missed because of the cap is reported to the site owner.
		// No set produces one: should a run ever, it is judged.
		for i := range 2 {
			if o, ok := outcomeFor(tr.l(len(tr.s)-1, i)); ok && !o.Met && !o.Stopped && strings.Contains(o.Cause, "import-cap") {
				said := false
				for k := range tr.s {
					said = said || slices.Contains(tr.l(k, i).Alerts, "deadline-miss")
				}
				if !said {
					f.bad = append(f.bad, fmt.Sprintf("load%d missed its deadline on the cap and no alert said so", i))
				}
			}
		}
		return f
	}, func(tr *trace, k int) {
		alter(tr, k, -1, spoilFor, func(l *rs.LoadSample, s *rs.Sample) { l.LevelW, s.GridNowW = 1380, s.CapW+2000 })
	})

	add("JRN-SET-POLICY-001.C8", "the order the policy reads back in (proven by running the whole program)", func(tr *trace) found {
		if !tr.shared() {
			return found{}
		}
		return tr.weighted()
	}, spoilShare)
	add("JRN-SET-POLICY-001.C8", "", func(tr *trace) found {
		if tr.c.event != "E8-policy" || !strings.HasSuffix(tr.c.sub, "order") {
			return found{}
		}
		f := tr.inOrder()
		f.arose = slices.DeleteFunc(f.arose, func(k int) bool { return tr.s[k].At <= 20*minute })
		return f
	}, spoilOrder)
	add("OBL-OBJECTIVE-001.C5", "", func(tr *trace) found {
		if tr.shared() {
			return found{}
		}
		return tr.inOrder()
	}, spoilOrder)

	// Import no load is entitled to is cut at the first measurement showing
	// it, down to the floor, which a load, on for an on/off one, holds for its
	// bound (DEC-FLOOR-HOLD-ENDS-ON-IMPORT-OR-TIME).
	add("OBL-OBJECTIVE-001.C6", "", func(tr *trace) found {
		return tr.persists(settle, func(k int) (bool, string) {
			s := tr.s[k]
			if !s.GridFresh || tr.unentitledBeyond(k) <= tolW || !tr.quiet(k, 10) {
				return false, ""
			}
			arose := false
			for i := range 2 {
				if !tr.surplusOnly(k, i) || tr.l(k, i).LevelW == 0 {
					continue
				}
				// A load drawing by its own choice past a command the surplus
				// already covers has nothing further to be asked
				// (REQ-UNCOMMANDED-DRAW-001.C1).
				left := s.SurplusW
				if i != tr.higher(k) || tr.guaranteed(k, 1-i) > 0 {
					left -= tr.l(k, 1-i).DrawW
				}
				if l := tr.l(k, i); l.DrawW > l.LevelW+tr.p[i].ToleranceW && l.LevelW <= math.Max(left, tr.p[i].FloorW)+tolW && !tr.heldPastBound(k, i) {
					continue
				}
				arose = true
				if !tr.c.onoff(i) && tr.l(k, i).LevelW > tr.p[i].FloorW+tolW {
					return true, fmt.Sprintf("load%d stays at %.0f W with %.0f W of import no load is entitled to", i, tr.l(k, i).LevelW, s.GridNowW-tr.entitledImport(k))
				}
				if tr.heldPastBound(k, i) {
					return true, fmt.Sprintf("load%d stays on past the floor hold's bounds", i)
				}
			}
			return arose, ""
		})
	}, func(tr *trace, k int) {
		alter(tr, k, -1, time.Minute, func(l *rs.LoadSample, s *rs.Sample) {
			if !l.ForcedHeld && !l.Urgent {
				l.LevelW = 4600
			}
			s.GridNowW = 6000
		})
	})
	out[len(out)-1].also = []func(*trace, int){spoilHold}

	add("OBL-OBJECTIVE-001.C7", "a minimum-power allowance", func(tr *trace) found {
		return tr.each(func(k int) (bool, string) {
			if k == 0 || tr.s[k].GridFresh {
				return false, ""
			}
			// The hard limit takes only what is over it, once between the two
			// loads: what surplus-drawn power gives comes off it first
			// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
			over := math.Max(0, tr.commandedOnLimit(k-1)-tr.siteLimitW)
			arose, cut, step, who := false, 0.0, 0.0, -1
			for i := range 2 {
				gave := tr.onLimit(i, math.Max(0, tr.l(k-1, i).LevelW-tr.l(k, i).LevelW))
				if tr.guaranteed(k, i) == 0 {
					over -= gave
					continue
				}
				if tr.l(k-1, i).LevelW == 0 {
					continue
				}
				arose = true
				if tr.lowered(k, i) {
					cut, step, who = cut+gave, math.Max(step, tr.onLimit(i, tr.p[i].StepW)), i
				}
			}
			if who >= 0 && cut > math.Max(0, over)+step+tolW {
				return true, fmt.Sprintf("load%d's entitled draw is lowered while the site reading is stale", who)
			}
			return arose, ""
		})
	}, func(tr *trace, k int) {
		for i := range 2 {
			if tr.guaranteed(k, i) > 0 {
				alter(tr, k, i, time.Second, setLevel(0))
			}
		}
	})

	staleRaise := func(tr *trace) found {
		return tr.each(func(k int) (bool, string) {
			if k == 0 || tr.s[k].GridFresh || tr.s[k-1].GridFresh {
				return false, ""
			}
			for i := range 2 {
				if tr.raised(k, i) {
					return true, fmt.Sprintf("load%d is raised while the site reading is stale", i)
				}
			}
			return true, ""
		})
	}
	raiseOne := func(tr *trace, k int) {
		alter(tr, k, 0, time.Second, func(l *rs.LoadSample, _ *rs.Sample) { l.LevelW += 500 })
	}
	add("OBL-SAFETY-001.C1", "a stale battery (not looked at)", staleRaise, raiseOne)
	add("REQ-RAISE-UNDER-CAP-001.C3", "", staleRaise, raiseOne)

	add("OBL-SAFETY-001.C8", "", func(tr *trace) found {
		return tr.each(func(k int) (bool, string) {
			if tr.sumLevels(k) == 0 {
				return false, ""
			}
			if tr.commandedOnLimit(k) > tr.siteLimitW+tolW {
				return true, fmt.Sprintf("%.0f W commanded over the site's %.0f W hard limit", tr.commandedOnLimit(k), tr.siteLimitW)
			}
			return true, ""
		})
	}, func(tr *trace, k int) { alter(tr, k, -1, time.Second, setLevel(40000)) })

	add("OBL-SAFETY-001.C9", "", func(tr *trace) found {
		return tr.persists(tr.p[0].ImportLimitTime+tr.p[0].CapInterval+settle, func(k int) (bool, string) {
			lim := tr.importLimit
			if lim == 0 || !tr.s[k].GridFresh || tr.s[k].GridNowW <= lim+tolW {
				return false, ""
			}
			if tr.sumLevels(k) > 0 {
				return true, fmt.Sprintf("import %.0f W stays over the %.0f W limit with loads commanded", tr.s[k].GridNowW, lim)
			}
			return true, ""
		})
	}, func(tr *trace, k int) {
		alter(tr, k, -1, spoilFor, func(l *rs.LoadSample, s *rs.Sample) { l.LevelW, s.GridNowW = 1380, tr.importLimit+3000 })
	})

	add("OBL-SAFETY-001.C15", "the standing policy's bounds on one-off requests", func(tr *trace) found {
		return tr.each(func(k int) (bool, string) {
			if k == 0 {
				return false, ""
			}
			arose := false
			// Hard limits over one-off requests.
			for i := range 2 {
				if tr.forced(k, i) && tr.room(k, i) < tr.c.maxW(i) {
					arose = true
				}
			}
			if arose && tr.commandedOnLimit(k) > tr.siteLimitW+tolW {
				return true, "a request is obeyed over the site's hard limit"
			}
			// Device protections over the standing policy's cap.
			for i := range 2 {
				if tr.c.onoff(i) && tr.s[k].CapW > 0 && tr.protected(k-1, i) && tr.l(k-1, i).LevelW > 0 {
					arose = true
					if tr.l(k, i).LevelW == 0 && tr.l(k, i).Available && !tr.limitNeeds(k, i) {
						return true, fmt.Sprintf("load%d is stopped inside its protection for the policy's cap", i)
					}
				}
			}
			return arose, ""
		})
	}, func(tr *trace, k int) { alter(tr, k, -1, time.Second, setLevel(40000)) })

	add("REQ-CAP-REDUCTION-001.C2", "", func(tr *trace) found {
		f := capped(tr)
		g := tr.each(func(k int) (bool, string) {
			lim := tr.limitW(k)
			if k == 0 || lim == 0 || !tr.s[k].GridFresh {
				return false, ""
			}
			cut := 0.0
			binding := false
			for i := range 2 {
				if tr.lowered(k, i) && tr.l(k, i).Binding == "import-cap" {
					binding = true
				}
				cut += math.Max(0, tr.l(k-1, i).DrawW-tr.l(k, i).LevelW)
			}
			excess := tr.s[k].GridW - lim
			if !binding || excess <= 0 {
				return false, ""
			}
			// What cannot be given: a protected load
			// (REQ-CAP-REDUCTION-001.C4).
			most := 0.0
			for i := range 2 {
				if !(tr.protected(k-1, i) && tr.c.onoff(i)) {
					most += tr.l(k-1, i).DrawW
				}
			}
			if cut+tolW < math.Min(excess, most) {
				return true, fmt.Sprintf("the reduction takes %.0f W of an excess of %.0f W", cut, excess)
			}
			return true, ""
		})
		f.bad = append(f.bad, g.bad...)
		f.arose = g.arose
		return f
	}, func(tr *trace, k int) {
		alter(tr, k, -1, time.Second, func(l *rs.LoadSample, _ *rs.Sample) { l.LevelW = l.DrawW + 1000 })
		tr.s[k].GridW = tr.limitW(k) + 3000
		for j := max(0, k-45); j < k; j++ {
			for i := range tr.s[j].Loads {
				tr.s[j].Loads[i].LevelW = 4600 // settled before the reduction
			}
		}
		for i := range tr.s[k-1].Loads {
			tr.s[k-1].Loads[i].DrawW = 4600
			tr.s[k].Loads[i].LevelW = 4600
		}
		tr.s[k].Loads[0].LevelW = 4485
		tr.s[k].Loads[0].Binding = "import-cap"
	})

	// Surplus-drawn power goes before guaranteed draw, and within each the
	// lower rank first; one rank is cut in either order
	// (DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS). A continuous load
	// that cannot give more without stopping, and an on/off load, are taken
	// whole or not at all.
	add("REQ-CAP-REDUCTION-001.C3", "", func(tr *trace) found {
		return tr.each(func(k int) (bool, string) {
			if k == 0 || !tr.s[k].GridFresh || tr.limitW(k) == 0 {
				return false, ""
			}
			cut := -1
			for i := range 2 {
				if tr.lowered(k, i) && tr.l(k, i).Binding == "import-cap" {
					cut = i
				}
			}
			if cut < 0 || tr.l(k-1, 1-cut).LevelW == 0 {
				return false, ""
			}
			o := 1 - cut
			class := func(i int) int {
				c := 0
				if tr.l(k, i).LevelW < tr.guaranteed(k, i)-tolW {
					c = 2 // its guaranteed draw is cut
				}
				if i == tr.higher(k) && !tr.shared() {
					c++
				}
				return c
			}
			spare := tr.l(k, o).LevelW - math.Max(tr.guaranteed(k, o), tr.p[o].FloorW)
			givable, least := !tr.c.onoff(o), tr.p[o].StepW
			excess := tr.s[k].GridW - tr.limitW(k)
			// Where guaranteed draw is cut, an unprotected surplus-only load
			// has the whole of its level to give, by stopping; and so it has
			// where an on/off load is stopped though stopping this one would
			// have covered the excess.
			instead := tr.c.onoff(cut) && tr.l(k, cut).LevelW == 0 && excess <= tr.l(k, o).LevelW
			if (class(cut) >= 2 || instead) && tr.guaranteed(k, o) == 0 {
				spare, givable, least = tr.l(k, o).LevelW, true, tolW
			}
			// Where guaranteed draw is lowered, an on/off load whose step alone
			// covers the excess goes off though
			// the other, which could not cover it, has then nothing left to
			// give. The other is left running only by that amount: stopping
			// it would not have saved the on/off load from having to go, as
			// the excess is more than all it has to give
			// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
			if class(cut) >= 2 && tr.c.onoff(cut) && excess > spare && tr.l(k-1, cut).DrawW >= excess {
				return true, ""
			}
			if class(o) < class(cut) && spare > least && givable && !tr.protected(k, o) && !tr.raised(k, o) {
				return true, fmt.Sprintf("load%d is cut while load%d, cut first by rank and class, keeps %.0f W it could give", cut, o, spare)
			}
			return true, ""
		})
	}, func(tr *trace, k int) {
		h := tr.higher(k)
		tr.s[k-1].Loads[h].LevelW, tr.s[k].Loads[h].LevelW = 4600, 2300
		tr.s[k].Loads[h].Binding, tr.s[k].Loads[h].ForcedHeld, tr.s[k].Loads[h].Urgent = "import-cap", false, false
		o := &tr.s[k].Loads[1-h]
		o.LevelW, o.ForcedHeld, o.Urgent = 4600, false, false
		tr.s[k-1].Loads[1-h].LevelW = 4600
		tr.s[k].GridNowW = tr.limitW(k)
		tr.c.pairing = "P1"
	})
	// A surplus-only load left at its floor while guaranteed draw is cut.
	out[len(out)-1].also = []func(*trace, int){func(tr *trace, k int) {
		h := tr.higher(k)
		g := &tr.s[k].Loads[h]
		tr.s[k-1].Loads[h].LevelW, g.LevelW = 4600, 3000
		g.Binding, g.ForcedHeld, g.Urgent, g.Available, g.Lost = "import-cap", false, true, true, false
		o := &tr.s[k].Loads[1-h]
		o.LevelW, o.ForcedHeld, o.Urgent, o.Available, o.Lost = tr.p[1-h].FloorW, false, false, true, false
		// On throughout, so no minimum on time holds it.
		for j := range k {
			tr.s[j].Loads[1-h].LevelW = tr.p[1-h].FloorW
		}
		tr.s[k].GridNowW = tr.limitW(k)
		if tr.shared() {
			tr.c.pairing = "P1"
		}
	}, func(tr *trace, k int) {
		// An on/off forced run stopped while the surplus load at its floor
		// keeps running, though stopping that load would just have covered
		// the excess.
		tr.c.pairing, tr.c.event = "P2", ""
		floor := tr.p[0].FloorW
		for j := k - 1; j <= k; j++ {
			for i := range 2 {
				l := &tr.s[j].Loads[i]
				l.Available, l.Lost, l.Urgent, l.ForcedHeld = true, false, false, i == 1
				l.LevelW, l.DrawW = floor, floor
			}
		}
		for j := range k {
			tr.s[j].Loads[0].LevelW = floor
		}
		tr.s[k-1].Loads[1].LevelW, tr.s[k-1].Loads[1].DrawW = combOnOffW, combOnOffW
		o := &tr.s[k].Loads[1]
		o.LevelW, o.DrawW, o.Binding = 0, 0, "import-cap"
		tr.s[k].GridW, tr.s[k].GridNowW, tr.s[k].GridFresh = tr.limitW(k)+floor, tr.limitW(k), true
	}, spoilStoppedFirst(func(*trace, int) float64 { return 3000 }, 1800),
		spoilStoppedFirst(func(tr *trace, o int) float64 { return tr.p[o].FloorW }, 1000)}

	add("REQ-DEADLINE-OUTCOME-001.C1", "stopped by the household", (*trace).outcome, func(tr *trace, k int) {
		load, _ := tr.occurrence()
		tr.s[k].Loads[load].Outcomes, tr.s[k].Loads[load].Overdue = nil, false
	})
	// rewrite alters the occurrence's record.
	rewrite := func(f func(o *rs.OutcomeSample)) func(tr *trace, k int) {
		return func(tr *trace, k int) {
			load, due := tr.occurrence()
			l := &tr.s[k].Loads[load]
			for n := range l.Outcomes {
				if l.Outcomes[n].Deadline == due {
					f(&l.Outcomes[n])
				}
			}
		}
	}
	out[len(out)-1].also = []func(*trace, int){
		// The other outcome: a met deadline recorded as missed by 1 Wh, a
		// missed one as met.
		rewrite(func(o *rs.OutcomeSample) {
			if o.Met {
				o.Met, o.Reached, o.ReachedAt, o.ShortfallWh = false, false, 0, 1
				return
			}
			o.Met, o.Reached, o.ReachedAt, o.ShortfallWh = true, true, o.Deadline-time.Minute, 0
		}),
		// Another shortfall.
		rewrite(func(o *rs.OutcomeSample) { o.ShortfallWh += 200 }),
		// Another time reached.
		rewrite(func(o *rs.OutcomeSample) {
			o.Reached, o.ReachedAt = true, map[bool]time.Duration{true: o.Deadline + time.Minute, false: o.Deadline - time.Minute}[o.Met]
		}),
		// Neither a time reached nor a shortfall.
		rewrite(func(o *rs.OutcomeSample) { o.Reached, o.ReachedAt, o.ShortfallWh = false, 0, 0 }),
	}

	add("REQ-ENTITLEMENT-OWN-LOAD-001.C1", "a minimum-power allowance", func(tr *trace) found { return tr.entitled() }, spoilEntitled)
	out[len(out)-1].also = []func(*trace, int){spoilHold}
	add("REQ-GUARANTEED-DRAW-FIRST-001.C1", "", func(tr *trace) found {
		f := tr.entitled()
		f.arose = slices.DeleteFunc(f.arose, func(k int) bool { return !tr.forced(k, 0) && !tr.forced(k, 1) })
		return f
	}, spoilEntitled)
	out[len(out)-1].also = []func(*trace, int){spoilHold}

	add("REQ-GIVE-WAY-001.C1", "", func(tr *trace) found {
		return tr.each(func(k int) (bool, string) {
			if k == 0 {
				return false, ""
			}
			i := 1 - tr.higher(k)
			if tr.shared() || !tr.c.onoff(i) || tr.l(k-1, i).LevelW == 0 || !tr.protected(k-1, i) || !tr.l(k, i).Available {
				return false, ""
			}
			// The site's limits override protections (REQ-CAP-REDUCTION-001.C4).
			if tr.l(k, i).LevelW == 0 && !tr.limitNeeds(k, i) {
				return true, fmt.Sprintf("load%d is stopped inside its protection", i)
			}
			return true, ""
		})
	}, func(tr *trace, k int) { alter(tr, k, 1-tr.higher(k), time.Second, setLevel(0)) })

	add("REQ-GIVE-WAY-001.C2", "", func(tr *trace) found {
		return tr.each(func(k int) (bool, string) {
			// Surplus that has not persisted: within the start time of a change.
			start := int(tr.p[0].StartTime / time.Second)
			if k < start || tr.shared() {
				return false, ""
			}
			rose := false
			for j := k - start + 2; j <= k; j++ {
				rose = rose || tr.s[j].SurplusW > tr.s[j-1].SurplusW
			}
			if !rose {
				return false, ""
			}
			for i := range 2 {
				if tr.lowered(k, i) && tr.l(k, i).Binding == "waiting-for-give-way" {
					return true, fmt.Sprintf("load%d gives way for surplus that has not persisted", i)
				}
			}
			return true, ""
		})
	}, func(tr *trace, k int) {
		alter(tr, k, 1, time.Second, func(l *rs.LoadSample, _ *rs.Sample) { l.LevelW, l.Binding = -10, "waiting-for-give-way" })
	})

	add("REQ-GUARANTEED-DRAW-FIRST-001.C3", "", func(tr *trace) found {
		return tr.persists(tr.p[0].StartTime+2*time.Minute, func(k int) (bool, string) {
			for i := range 2 {
				o := 1 - i
				g := math.Min(tr.guaranteed(k, o), tr.l(k, o).DrawW)
				// Waiting because surplus serves the other's guaranteed draw:
				// enough surplus for its floor, not beside that draw.
				s := tr.s[k].SurplusW
				if g == 0 || !tr.surplusOnly(k, i) || tr.l(k, i).LevelW != 0 || s < tr.p[i].FloorW+200 || s-g >= tr.p[i].FloorW ||
					!tr.s[k].GridFresh || !tr.quiet(k, 30) || tr.protected(k, i) {
					continue
				}
				// A limit or protection that holds it is named instead
				// (DEF-BINDING-CONSTRAINT).
				switch tr.l(k, i).Binding {
				case "site-hard-limit", "import-cap":
					if tr.fits(i, tr.room(k, i)) == 0 {
						continue
					}
				case "device-protection":
					continue
				case "guaranteed-draw-first":
					return true, ""
				case "no-demand":
					// Its deadline demand met, it has none left to wait with
					// (DEF-BINDING-CONSTRAINT).
					if tr.met(k, i) {
						continue
					}
				}
				return true, fmt.Sprintf("load%d waits behind guaranteed draw and names %q", i, tr.l(k, i).Binding)
			}
			return false, ""
		})
	}, func(tr *trace, k int) {
		for i := range 2 {
			if tr.guaranteed(k, 1-i) > 0 {
				alter(tr, k, i, spoilFor, func(l *rs.LoadSample, s *rs.Sample) {
					l.LevelW, l.Binding, l.ForcedHeld, l.Urgent = 0, "load-maximum", false, false
					s.SurplusW = 2500
				})
				alter(tr, k, 1-i, spoilFor, func(l *rs.LoadSample, _ *rs.Sample) { l.DrawW, l.ForcedHeld = 2000, true })
			}
		}
	})

	add("REQ-GUARANTEED-DRAW-FIRST-001.C4", "a share a member cannot use going to the other is judged only where one is at its most",
		func(tr *trace) found {
			if !tr.shared() {
				return found{}
			}
			return tr.weighted()
		}, spoilShare)

	add("REQ-IMPORT-CONSERVATION-001.C1", "", func(tr *trace) found {
		var f found
		// Over each minute of fresh, steady readings, the import attributed
		// equals the lesser of the site's import and the loads' draw.
		for k := 120; k < len(tr.s); k += 60 {
			ok := true
			want := 0.0
			for j := k - 60; j <= k; j++ {
				ok = ok && tr.s[j].GridFresh
			}
			if !ok || !tr.steady(k, 90) {
				continue
			}
			for j := k - 59; j <= k; j++ {
				// The loads measured share the lesser of the import and their
				// draw, and a lost load has none. A silent load's latest draw is
				// counted whole as import beside it, even while the site
				// exports: REQ-IMPORT-CONSERVATION-001.C1 holds "with fresh
				// measurements", which a silent load has not.
				measured, last := 0.0, 0.0
				for i := range 2 {
					switch l := tr.l(j, i); {
					case l.Lost:
					case l.MeterFresh:
						measured += l.DrawW
					default:
						last += l.MeterW
					}
				}
				want += (math.Max(0, math.Min(tr.s[j].GridNowW, measured)) + last) / 3600
			}
			got := 0.0
			for i := range 2 {
				got += tr.l(k, i).IntendedWh + tr.l(k, i).UnintendedWh - tr.l(k-60, i).IntendedWh - tr.l(k-60, i).UnintendedWh
			}
			f.arose = append(f.arose, k)
			if math.Abs(got-want) > 0.05*want+1 && len(f.bad) < 3 {
				f.bad = append(f.bad, fmt.Sprintf("the minute to %v: %.1f Wh attributed to the loads, %.1f Wh of the site's import was theirs (%s)", tr.s[k].At, got, want, tr.describe(k)))
			}
		}
		return f
	}, func(tr *trace, k int) { tr.s[k].Loads[0].IntendedWh += 500 })

	add("REQ-IMPORT-CUT-001.C1", "export and import exactly at the margin (proven by its own scenarios)", func(tr *trace) found {
		return tr.each(func(k int) (bool, string) {
			if k == 0 || !tr.s[k].GridFresh {
				return false, ""
			}
			g := tr.s[k].GridW
			within := g <= 0 && -g < tr.p[0].ExportMarginW || g > 0 && g <= tr.entitledImport(k)
			if !within || !tr.quiet(k, 20) {
				return false, ""
			}
			for i := range 2 {
				if tr.lowered(k, i) && tr.l(k, i).Binding == "import-cut" {
					return true, fmt.Sprintf("load%d is cut on a reading of %.0f W", i, g)
				}
			}
			return true, ""
		})
	}, func(tr *trace, k int) {
		tr.s[k].Loads[0].LevelW, tr.s[k].Loads[0].Binding = -10, "import-cut"
	})

	add("REQ-IMPORT-CUT-001.C3", "", func(tr *trace) found {
		f := tr.each(func(k int) (bool, string) {
			i := -1
			for x := range 2 {
				if tr.lowered(k, x) && tr.l(k, x).Binding == "import-cut" && !tr.c.onoff(x) && tr.l(k, x).LevelW > tr.p[x].FloorW+tolW {
					i = x
				}
			}
			after := k + 25
			if i < 0 || after >= len(tr.s) || !tr.quiet(after, 30) || !tr.s[after].GridFresh {
				return false, ""
			}
			whole := 0.0
			if o := 1 - i; tr.lowered(k, o) && tr.c.onoff(o) {
				// It goes whole, so what it draws beyond what was still owed
				// is exported; with nothing owed it had no cause to go.
				if owed := tr.cutNeedW(k) - (tr.l(k-1, i).DrawW - tr.l(k, i).LevelW); owed > 0 {
					whole = math.Max(0, tr.l(k-1, o).DrawW-owed)
				}
			}
			if export := -tr.s[after].GridNowW; export > tr.p[i].ExportMarginW+tr.p[i].StepW+whole+tolW && tr.l(after, i).LevelW <= tr.l(k, i).LevelW {
				return true, fmt.Sprintf("load%d's reduction leaves %.0f W exported", i, export)
			}
			return true, ""
		})
		return f
	}, func(tr *trace, k int) {
		alter(tr, k+25, -1, time.Second, func(l *rs.LoadSample, s *rs.Sample) { s.GridNowW, l.LevelW = -3000, 0 })
	})
	add("REQ-IMPORT-CUT-001.C3", "", func(tr *trace) found { return tr.cutTwice() }, func(tr *trace, k int) {
		for i := range 2 {
			tr.s[k-1].Loads[i].DrawW, tr.s[k-1].Loads[i].LevelW = 4600, 4600
			tr.s[k].Loads[i].LevelW, tr.s[k].Loads[i].Binding = 2300, "import-cut"
		}
		tr.s[k].GridW, tr.s[k].GridNowW, tr.s[k].SurplusW, tr.s[k].CapW = 500, -4000, 0, 0
	})

	add("REQ-INTENDED-IMPORT-001.C2", "", func(tr *trace) found {
		return tr.each(func(k int) (bool, string) {
			if k < 30 {
				return false, ""
			}
			for i := range 2 {
				o := 1 - i
				// Load i draws on surplus while load o's guaranteed draw
				// imports.
				ok := true
				for j := k - 30; j <= k; j++ {
					ok = ok && tr.surplusOnly(j, i) && tr.l(j, i).DrawW > 0 && tr.guaranteed(j, o) > 0 && tr.s[j].GridNowW > 0 && tr.s[j].GridFresh
				}
				if !ok || !tr.steady(k, 30) {
					continue
				}
				if d := tr.l(k, i).IntendedWh - tr.l(k-20, i).IntendedWh; d > 0.5 {
					return true, fmt.Sprintf("%.1f Wh drawn on surplus by load%d is counted as intended import", d, i)
				}
				return true, ""
			}
			return false, ""
		})
	}, func(tr *trace, k int) {
		for i := range 2 {
			tr.s[k].Loads[i].IntendedWh += 100
		}
	})

	add("REQ-INTENDED-IMPORT-001.C5", "a load whose draw is not measured (no node states its classing)", func(tr *trace) found {
		return tr.each(func(k int) (bool, string) {
			const w = 60
			if k < w+30 || k%w != 0 || !tr.steady(k, w+30) {
				return false, ""
			}
			var d [2]float64
			for i := range 2 {
				for j := k - w; j <= k; j++ {
					if tr.guaranteed(j, i) == 0 || !tr.s[j].GridFresh {
						return false, ""
					}
				}
				d[i] = tr.l(k, i).DrawW
			}
			s := math.Max(0, tr.s[k].SurplusW)
			if d[0] == 0 || d[1] == 0 || s >= d[0]+d[1] {
				return false, ""
			}
			// No node states how a silent load's draw is classed while the
			// site is measured, so it is not judged.
			if !tr.l(k, 0).MeterFresh || !tr.l(k, 1).MeterFresh {
				return false, ""
			}
			var want [2]float64
			if tr.shared() {
				for i := range 2 {
					want[i] = (d[0] + d[1] - s) * d[i] / (d[0] + d[1])
				}
			} else {
				h := tr.higher(k)
				want[h] = d[h] - math.Min(s, d[h])
				want[1-h] = d[1-h] - math.Min(s-math.Min(s, d[h]), d[1-h])
			}
			for i := range 2 {
				got := (tr.l(k, i).IntendedWh - tr.l(k-w, i).IntendedWh) * 3600 / w
				if math.Abs(got-want[i]) > 0.05*want[i]+60 {
					return true, fmt.Sprintf("load%d's intended import runs at %.0f W, its uncovered guaranteed draw is %.0f W", i, got, want[i])
				}
			}
			return true, ""
		})
	}, func(tr *trace, k int) { tr.s[k].Loads[0].IntendedWh += 100 })

	// An urgent deadline demand draws the most it may: its most, or what a
	// limit leaves (DEF-GUARANTEED-DRAW), or nothing once its target is
	// reached.
	urgentMost := func(tr *trace, late bool) found {
		return tr.persists(time.Minute+settle, func(k int) (bool, string) {
			for i := range 2 {
				if late && (tr.c.event != "E7-late" || tr.c.eventOn != i || tr.s[k].At <= 20*minute+time.Second) {
					continue
				}
				l := tr.l(k, i)
				reached := l.HasTarget && l.DeliveredWh >= l.TargetWh
				if late && !l.Urgent && !reached && tr.s[k].At < 45*minute && l.Available {
					return true, fmt.Sprintf("load%d's demand, asked for after its latest start, is not urgent", i)
				}
				if !tr.urgent(k, i) || reached || !l.Available || l.Lost || !tr.quiet(k, 60) || !tr.s[k].GridFresh || tr.protected(k, i) || tr.heldByItsMeter(k, i) {
					continue
				}
				if fit := tr.fits(i, tr.room(k, i)); l.LevelW < fit-tolW {
					return true, fmt.Sprintf("load%d's urgent demand draws %.0f W where %.0f W fits", i, l.LevelW, fit)
				}
				return true, ""
			}
			return false, ""
		})
	}
	spoilUrgent := func(tr *trace, k int) {
		for i := range 2 {
			if tr.urgent(k, i) || tr.c.eventOn == i {
				alter(tr, k, i, spoilFor, func(l *rs.LoadSample, s *rs.Sample) {
					l.LevelW, l.Urgent, l.DeliveredWh, l.ForcedHeld = 0, true, 0, false
				})
			}
		}
	}
	add("REQ-LATE-DEADLINE-001.C1", "", func(tr *trace) found { return urgentMost(tr, true) }, spoilUrgent)

	add("REQ-LATEST-START-001.C1", "the exact time saved (proven by its own scenarios)", func(tr *trace) found {
		i := tr.c.deadlineOn
		if i < 0 {
			return found{}
		}
		return tr.each(func(k int) (bool, string) {
			const w = 300
			if k < w {
				return false, ""
			}
			a, b := tr.l(k-w, i), tr.l(k, i)
			if a.LatestStart == 0 || b.LatestStart == 0 || a.Urgent || b.Urgent || !tr.surplusOnly(k, i) || b.DeliveredWh-a.DeliveredWh < 200 {
				return false, ""
			}
			// A slowing register moves it the other way (REQ-LATEST-START-001.C2).
			if tr.c.event == "E5-register" {
				return false, ""
			}
			if b.LatestStart <= a.LatestStart {
				return true, fmt.Sprintf("%.0f Wh delivered from surplus leaves the latest start at %v", b.DeliveredWh-a.DeliveredWh, b.LatestStart)
			}
			return true, ""
		})
	}, func(tr *trace, k int) {
		i := tr.c.deadlineOn
		tr.s[k].Loads[i].LatestStart = tr.s[k-300].Loads[i].LatestStart
	})

	add("REQ-LATEST-START-001.C2", "", func(tr *trace) found {
		i := tr.c.deadlineOn
		if i < 0 {
			return found{}
		}
		// The demand is urgent no later than the latest start it shows.
		return tr.persists(settle, func(k int) (bool, string) {
			l := tr.l(k, i)
			// Once the register has slowed, the latest start is earlier than
			// the energy counted would put it at the load's most.
			if tr.c.event == "E5-register" && tr.s[k].At > 15*minute && !l.Urgent && l.LatestStart != 0 {
				pre := k
				for pre > 0 && tr.s[pre].At >= 10*minute {
					pre--
				}
				b := tr.l(pre, i)
				if more := l.DeliveredWh - b.DeliveredWh; b.LatestStart != 0 && more >= 100 {
					nominal := b.LatestStart + time.Duration(more/tr.p[i].MaxW*float64(time.Hour))
					if l.LatestStart >= nominal {
						return true, fmt.Sprintf("load%d's register has slowed and its latest start %v is no earlier than %v", i, l.LatestStart, nominal)
					}
				}
			}
			if tr.c.event != "E5-register" || l.LatestStart == 0 || tr.s[k].At < l.LatestStart || tr.s[k].At >= 90*minute || !l.Available || l.DeliveredWh >= l.TargetWh {
				return false, ""
			}
			if !l.Urgent && !l.ForcedHeld {
				return true, fmt.Sprintf("load%d is past its latest start %v and not urgent", i, l.LatestStart)
			}
			return true, ""
		})
	}, func(tr *trace, k int) {
		alter(tr, k, tr.c.deadlineOn, spoilFor, func(l *rs.LoadSample, _ *rs.Sample) { l.Urgent = false })
	})
	// A latest start that the slower register leaves where the load's most
	// would have it.
	out[len(out)-1].also = []func(*trace, int){func(tr *trace, k int) {
		i := tr.c.deadlineOn
		pre := k
		for pre > 0 && tr.s[pre].At >= 10*minute {
			pre--
		}
		alter(tr, k, i, spoilFor, func(l *rs.LoadSample, _ *rs.Sample) {
			l.Urgent, l.LatestStart, l.DeliveredWh = false, 85*minute, tr.l(pre, i).DeliveredWh+200
		})
	}}

	add("REQ-LOSS-BY-CONSTRAINT-001.C2", "", func(tr *trace) found {
		return tr.each(func(k int) (bool, string) {
			arose := false
			for i := range 2 {
				l := tr.l(k, i)
				if l.UnintendedWh == 0 && l.MissedWh == 0 {
					continue
				}
				arose = true
				if math.Abs(l.UnintendedByWh-l.UnintendedWh) > 1e-6 || math.Abs(l.MissedByWh-l.MissedWh) > 1e-6 {
					return true, fmt.Sprintf("load%d's totals by constraint do not close", i)
				}
			}
			return arose, ""
		})
	}, func(tr *trace, k int) { tr.s[k].Loads[0].MissedWh += 5 })

	lost := func(tr *trace) found {
		return tr.each(func(k int) (bool, string) {
			if !tr.l(k, 0).Lost && !tr.l(k, 1).Lost {
				return false, ""
			}
			i := 0
			if tr.l(k, 1).Lost {
				i = 1
			}
			// The lost load's possible draw: its last command or its draw.
			if tr.onLimit(1-i, tr.l(k, 1-i).LevelW)+tr.onLimit(i, tr.counted(k, i)) > tr.siteLimitW+tolW {
				return true, fmt.Sprintf("the connected load's %.0f W and the lost load's %.0f W pass the hard limit", tr.l(k, 1-i).LevelW, tr.counted(k, i))
			}
			return true, ""
		})
	}
	add("REQ-LOST-LOAD-001.C2", "the lost load's own fail-safe (not modelled)", lost, func(tr *trace, k int) {
		alter(tr, k, -1, time.Second, setLevel(tr.siteLimitW))
	})
	add("REQ-LOST-LOAD-001.C4", "", func(tr *trace) found {
		// A draw above the command is answered once measured.
		return tr.persists(settle, func(k int) (bool, string) {
			if !tr.s[k].GridFresh {
				return false, ""
			}
			arose := false
			for i := range 2 {
				if tr.takes(k, i) > tr.l(k, i).LevelW+tr.p[i].ToleranceW {
					arose = true
				}
			}
			// A draw the system cannot lower is not commanded draw: only what
			// the other is commanded is judged beside it.
			if arose {
				for i := range 2 {
					o := 1 - i
					if tr.takes(k, i) > tr.l(k, i).LevelW+tr.p[i].ToleranceW && tr.l(k, o).LevelW > 0 && tr.onLimit(o, tr.l(k, o).LevelW)+tr.onLimit(i, tr.takes(k, i)) > tr.siteLimitW+tolW {
						return true, fmt.Sprintf("load%d is offered %.0f W beside %.0f W drawn over its command", o, tr.l(k, o).LevelW, tr.takes(k, i))
					}
				}
			}
			return arose, ""
		})
	}, func(tr *trace, k int) {
		alter(tr, k, 0, time.Minute, func(l *rs.LoadSample, _ *rs.Sample) { l.LevelW, l.DrawW = 0, tr.siteLimitW })
		alter(tr, k, 1, time.Minute, setLevel(1380))
	})

	add("REQ-MISSED-SURPLUS-001.C2", "faulted; stopped by request", func(tr *trace) found {
		return tr.each(func(k int) (bool, string) {
			if k < 20 {
				return false, ""
			}
			arose := false
			for i := range 2 {
				less := func(j int) bool {
					l := tr.l(j, i)
					return l.MeterFresh && l.LevelW > 0 && l.DrawW < l.LevelW-tr.p[i].ToleranceW
				}
				cannot := func(j int) bool {
					l := tr.l(j, i)
					atTarget := l.HasTarget && l.DeliveredWh >= l.TargetWh
					// A draw below the offer is the load's own choice only once
					// it has persisted (REQ-UNDERDRAW-HEADROOM-001).
					ownChoice := tr.c.event == "E4-less" && tr.c.eventOn == i
					for x := j; ownChoice && tr.s[j].At-tr.s[x].At <= tr.p[i].UnderdrawTime+settle; x-- {
						ownChoice = x > 0 && less(x)
					}
					return !l.Available || atTarget || ownChoice || !tr.s[j].GridFresh
				}
				ok := true
				for j := k - 20; j <= k; j++ {
					ok = ok && cannot(j)
				}
				if !ok {
					continue
				}
				arose = true
				if d := tr.l(k, i).MissedWh - tr.l(k-5, i).MissedWh; d > 1e-6 {
					return true, fmt.Sprintf("%.2f Wh of missed surplus is counted to load%d, which could not take it", d, i)
				}
			}
			return arose, ""
		})
	}, func(tr *trace, k int) {
		for i := range 2 {
			tr.s[k].Loads[i].MissedWh += 5
		}
	})

	add("REQ-NO-OVERSTATED-SURPLUS-001.C1", "", func(tr *trace) found {
		return tr.each(func(k int) (bool, string) {
			if k == 0 || !tr.s[k].GridFresh {
				return false, ""
			}
			for i := range 2 {
				o := 1 - i
				if tr.l(k, i).MeterFresh || !tr.l(k, o).MeterFresh {
					continue
				}
				if tr.surplusRaise(k, o) {
					if avail := tr.l(k-1, o).DrawW - tr.s[k].GridW; tr.l(k, o).LevelW > math.Max(avail, 0)+tr.p[o].StepW {
						return true, fmt.Sprintf("load%d is raised to %.0f W where %.0f W is left with load%d counted as nothing", o, tr.l(k, o).LevelW, avail, i)
					}
				}
				return true, ""
			}
			return false, ""
		})
	}, func(tr *trace, k int) {
		for i := range 2 {
			if !tr.l(k, i).MeterFresh {
				o := 1 - i
				tr.s[k-1].Loads[o].LevelW, tr.s[k].Loads[o].LevelW = 0, 30000
				tr.s[k].Loads[o].ForcedHeld, tr.s[k].Loads[o].Urgent, tr.s[k].Loads[o].Available, tr.s[k].Loads[o].Lost = false, false, true, false
			}
		}
	})

	// A raise rests on the site measurement it used; no change in a load's own
	// draw since may have made that show more surplus than there is.
	raiseBound := func(slack func(tr *trace, i int) float64, against func(tr *trace, k, i int) float64) func(tr *trace) found {
		return func(tr *trace) found {
			return tr.each(func(k int) (bool, string) {
				if k < 15 || !tr.s[k].GridFresh {
					return false, ""
				}
				arose := false
				for i := range 2 {
					if !tr.surplusRaise(k, i) {
						continue
					}
					arose = true
					if most := against(tr, k, i); tr.l(k, i).LevelW > most+slack(tr, i) {
						return true, fmt.Sprintf("load%d is raised to %.0f W on %.0f W", i, tr.l(k, i).LevelW, most)
					}
				}
				return arose, ""
			})
		}
	}
	overRaise := func(tr *trace, k int) {
		for i := range 2 {
			if tr.surplusRaise(k, i) {
				tr.s[k].Loads[i].LevelW += 20000
			}
		}
	}
	add("REQ-NO-OVERSTATED-SURPLUS-001.C4", "", raiseBound(
		func(tr *trace, i int) float64 { return tr.p[i].StepW },
		func(tr *trace, k, i int) float64 {
			// The most surplus there has been over the reading's age.
			most := math.Inf(-1)
			for j := k - 10; j <= k; j++ {
				most = math.Max(most, tr.s[j].SurplusW)
			}
			o := 1 - i
			return most - tr.l(k, o).DrawW
		}), overRaise)
	add("REQ-RAISE-BOUND-001.C1", "", raiseBound(
		func(*trace, int) float64 { return tolW },
		func(tr *trace, k, i int) float64 { return tr.supported(k, i) - tr.p[i].ExportMarginW }), overRaise)

	headroom := func(tr *trace, starts bool) found {
		return tr.each(func(k int) (bool, string) {
			if k == 0 || !tr.s[k].GridFresh || tr.limitW(k) == 0 {
				return false, ""
			}
			arose := false
			for i := range 2 {
				// A link established again is commanded the floor it draws at
				// (OBL-SAFETY-001.C7): that is no start.
				if !tr.raised(k, i) || starts && (tr.l(k-1, i).LevelW != 0 || tr.takeover(k, i)) {
					continue
				}
				arose = true
				o := 1 - i
				room := tr.limitW(k) - tr.s[k].GridW + math.Max(0, tr.l(k-1, o).LevelW-tr.l(k, o).LevelW)
				rise := tr.l(k, i).LevelW - tr.l(k-1, i).DrawW
				if starts && room+tolW < tr.p[i].FloorW {
					return true, fmt.Sprintf("load%d is started with %.0f W of headroom, below its floor", i, room)
				}
				if rise > room+tolW {
					return true, fmt.Sprintf("load%d is raised by %.0f W with %.0f W of headroom", i, rise, room)
				}
			}
			return arose, ""
		})
	}
	overRise := func(tr *trace, k int) {
		for i := range 2 {
			if tr.raised(k, i) {
				tr.s[k].GridW = tr.limitW(k)
			}
		}
	}
	add("REQ-RAISE-UNDER-CAP-001.C1", "", func(tr *trace) found { return headroom(tr, false) }, overRise)
	add("REQ-RAISE-UNDER-CAP-001.C2", "", func(tr *trace) found { return headroom(tr, true) }, overRise)

	add("REQ-START-SUSTAINED-001.C1", "", func(tr *trace) found {
		return tr.each(func(k int) (bool, string) {
			n := int(tr.p[0].StartTime / time.Second)
			if k < n {
				return false, ""
			}
			for i := range 2 {
				if !(tr.l(k, i).LevelW > 0 && tr.l(k-1, i).LevelW == 0 && tr.surplusOnly(k, i) && tr.s[k].GridFresh && !tr.takeover(k, i)) {
					continue
				}
				// A resume after an absence, a lost link or a stale reading
				// is a start on the same rule; the surplus before it counts
				// (REQ-START-SUSTAINED-001.C2).
				o := 1 - i
				for j := k - n + 1; j <= k; j++ {
					left := tr.s[j].SurplusW
					if o == tr.higher(k) && !tr.shared() {
						left -= tr.l(j, o).DrawW
					}
					if left+tolW < tr.p[i].FloorW {
						return true, fmt.Sprintf("load%d starts though the surplus left was %.0f W %v before", i, left, time.Duration(k-j)*time.Second)
					}
				}
				return true, ""
			}
			return false, ""
		})
	}, func(tr *trace, k int) { tr.s[k-30].SurplusW = -5000 })

	add("REQ-START-SUSTAINED-001.C3", "", func(tr *trace) found {
		if !tr.shared() {
			return found{}
		}
		return tr.each(func(k int) (bool, string) {
			if k < 300 || !tr.quiet(k, 300) || !tr.s[k].GridFresh {
				return false, ""
			}
			arose := false
			for i := range 2 {
				if !tr.surplusOnly(k, i) || !tr.surplusOnly(k, 1-i) {
					continue
				}
				arose = true
				// A load surplus cannot carry is stopped for that, and shares
				// nothing by it.
				if tr.l(k, i).LevelW == 0 && tr.l(k-1, i).LevelW > 0 && tr.l(k-1, 1-i).LevelW == 0 && tr.s[k].SurplusW >= tr.p[i].FloorW {
					return true, "the loads of one rank are stopped in turn"
				}
				if tr.l(k, i).LevelW > 0 && tr.l(k-1, i).LevelW == 0 && tr.l(k, 1-i).LevelW > 0 && tr.s[k].SurplusW < tr.p[0].FloorW+tr.p[1].FloorW {
					return true, fmt.Sprintf("load%d starts where surplus does not sustain both floors", i)
				}
			}
			return arose, ""
		})
	}, func(tr *trace, k int) {
		tr.s[k-1].Loads[0].LevelW, tr.s[k].Loads[0].LevelW = 0, 1380
		tr.s[k].Loads[1].LevelW = 1380
		tr.s[k].SurplusW = 1500
		for j := k - 300; j < k; j++ {
			tr.s[j].SurplusW = 1500
		}
	})

	add("REQ-SURPLUS-PASSES-ON-001.C1", "", func(tr *trace) found {
		return tr.persists(tr.p[0].StartTime+2*time.Minute, func(k int) (bool, string) {
			h := tr.higher(k)
			i := 1 - h
			s := tr.s[k].SurplusW
			if tr.shared() || !tr.surplusOnly(k, h) || !tr.surplusOnly(k, i) || s >= tr.p[h].FloorW || s < tr.p[i].FloorW+tr.p[i].ExportMarginW+tr.p[i].HysteresisW ||
				!tr.s[k].GridFresh || !tr.quiet(k, 30) || tr.protected(k, i) || tr.l(k, h).DrawW > 0 {
				return false, ""
			}
			if tr.l(k, i).LevelW == 0 {
				return true, "the lower load does not run on surplus that covers its floor"
			}
			return true, ""
		})
	}, func(tr *trace, k int) {
		alter(tr, k, 1-tr.higher(k), spoilFor, setLevel(0))
	})

	// The other load is offered no more than the surplus less what this one
	// draws of its own choice; a floor it holds is bounded by the floor hold
	// (DEC-FLOOR-HOLD-ENDS-ON-IMPORT-OR-TIME).
	ownDraw := func(event string) func(tr *trace) found {
		return func(tr *trace) found {
			if tr.c.event != event && event != "" {
				return found{}
			}
			return tr.persists(settle, func(k int) (bool, string) {
				i := tr.c.eventOn
				o := 1 - i
				l := tr.l(k, i)
				if tr.c.event != "E3-own-choice" && tr.c.event != "E4-less" || math.Abs(l.DrawW-l.LevelW) <= tr.p[i].ToleranceW ||
					!tr.surplusOnly(k, o) || !tr.s[k].GridFresh || !tr.quiet(k, 30) {
					return false, ""
				}
				other := tr.l(k, o).LevelW
				if other > tr.p[o].FloorW+tolW && !tr.protected(k, o) && other > tr.s[k].SurplusW-l.DrawW+tr.p[o].StepW {
					return true, fmt.Sprintf("load%d is offered %.0f W of surplus %.0f W of which load%d draws %.0f W", o, other, tr.s[k].SurplusW, i, l.DrawW)
				}
				return true, ""
			})
		}
	}
	spoilOwn := func(tr *trace, k int) {
		alter(tr, k, 1-tr.c.eventOn, spoilFor, setLevel(30000))
	}
	add("REQ-UNCOMMANDED-DRAW-001.C1", "", ownDraw("E3-own-choice"), spoilOwn)
	add("REQ-UNCOMMANDED-DRAW-001.C2", "", ownDraw(""), spoilOwn)
	// What a load drawing less than commanded leaves is offered to the other:
	// its claim is its draw and the headroom, not what it was commanded
	// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
	add("REQ-UNCOMMANDED-DRAW-001.C2", "", func(tr *trace) found {
		if tr.c.event != "E4-less" {
			return found{}
		}
		// freed already requires the under-draw to have lasted, so only the
		// start time of the load taking it is allowed on top.
		return tr.persists(tr.p[0].StartTime+settle, func(k int) (bool, string) {
			i := tr.c.eventOn
			o := 1 - i
			least, ok := tr.freed(k)
			if !ok {
				return false, ""
			}
			if tr.l(k, o).LevelW+tolW < least {
				return true, fmt.Sprintf("load%d is offered %.0f W where load%d's draw of %.0f W leaves it %.0f W", o, tr.l(k, o).LevelW, i, tr.l(k, i).DrawW, least)
			}
			return true, ""
		})
	}, func(tr *trace, k int) {
		alter(tr, k, 1-tr.c.eventOn, spoilFor, setLevel(0))
	})

	add("REQ-UNDERDRAW-HEADROOM-001.C1", "", func(tr *trace) found {
		return tr.persists(tr.p[0].UnderdrawTime+settle, func(k int) (bool, string) {
			for i := range 2 {
				l := tr.l(k, i)
				if tr.c.onoff(i) || l.LevelW == 0 || l.Lost || l.DrawW >= l.LevelW-tr.p[i].ToleranceW || !tr.quiet(k, 10) {
					continue
				}
				// A forced run is offered no more than its draw and the
				// headroom too (DEC-PREDECESSOR-DIVERGENCES,
				// underdraw-headroom-in-forced-run).
				if most := math.Max(tr.p[i].FloorW, l.DrawW+tr.p[i].HeadroomW); l.LevelW > most+tolW {
					return true, fmt.Sprintf("load%d draws %.0f W and is offered %.0f W", i, l.DrawW, l.LevelW)
				}
				return true, ""
			}
			return false, ""
		})
	}, func(tr *trace, k int) {
		for i := range 2 {
			if !tr.c.onoff(i) {
				alter(tr, k, i, spoilFor, func(l *rs.LoadSample, _ *rs.Sample) {
					l.LevelW, l.DrawW, l.MeterFresh, l.Lost = 4600, 1000, true, false
				})
			}
		}
	})
	return out
}

// freed is the least the load beside an under-drawing one is to be offered on
// surplus, where it can be offered anything.
func (tr *trace) freed(k int) (float64, bool) {
	i := tr.c.eventOn
	o := 1 - i
	l := tr.l(k, i)
	n := int((tr.p[i].UnderdrawTime + settle) / time.Second)
	if k < n || tr.c.onoff(i) || l.LevelW == 0 || !tr.surplusOnly(k, o) || !tr.s[k].GridFresh || !tr.quiet(k, 30) || tr.protected(k, o) {
		return 0, false
	}
	for j := k - n; j <= k; j++ {
		if x := tr.l(j, i); x.LevelW == 0 || x.DrawW >= x.LevelW-tr.p[i].ToleranceW {
			return 0, false
		}
	}
	if l.DrawW >= tr.c.maxW(i)-tr.p[i].ToleranceW {
		return 0, false
	}
	claim := math.Max(tr.p[i].FloorW, l.DrawW+tr.p[i].HeadroomW)
	spare := math.Min(tr.s[k].SurplusW-claim, tr.siteLimitW-math.Max(claim, l.LevelW))
	spare -= tr.p[o].ExportMarginW + tr.p[o].HysteresisW
	if tr.c.limit == "I" {
		spare = math.Min(spare, tr.s[k].SurplusW-claim)
	}
	w := tr.fits(o, spare)
	return w, w > 0
}

// entitledImport is the part of the loads' guaranteed draws that surplus does
// not cover.
func (tr *trace) entitledImport(k int) float64 {
	g := math.Min(tr.guaranteed(k, 0), tr.l(k, 0).DrawW) + math.Min(tr.guaranteed(k, 1), tr.l(k, 1).DrawW)
	return math.Max(0, g-math.Max(0, tr.s[k].SurplusW))
}

// inOrder judges that a sustained shortage serves the higher demand first: the
// lower does not draw on surplus the higher could run on.
func (tr *trace) inOrder() found {
	return tr.persists(tr.p[0].StartTime+5*time.Minute, func(k int) (bool, string) {
		h := tr.higher(k)
		i := 1 - h
		if !tr.surplusOnly(k, h) || !tr.surplusOnly(k, i) || !tr.s[k].GridFresh || !tr.quiet(k, 60) {
			return false, ""
		}
		s := tr.s[k].SurplusW
		// A load that is off starts only on its floor with the export margin and
		// the hysteresis (DEC-CONTINUOUS-RAISE-ON-PROPORTIONAL-EVIDENCE).
		need := tr.p[h].FloorW + tr.p[h].ExportMarginW
		if tr.l(k, h).LevelW == 0 {
			need += tr.p[h].HysteresisW
		}
		if s >= tr.p[h].MaxW+tr.p[i].MaxW || tr.l(k, h).LevelW >= tr.p[h].MaxW-tolW || s < need {
			return false, ""
		}
		// A device protection, a site limit and the higher load's own draw
		// below its offer leave the lower its share (OBL-SAFETY-001.C15,
		// REQ-UNDERDRAW-HEADROOM-001.C1); an on/off load takes its on draw
		// whole or not at all (REQ-SURPLUS-PASSES-ON-001.C1).
		// A limit leaves the higher load its share by amount: it must be at
		// what fits once the lower load's surplus-drawn power has given way,
		// its floor too where the higher is off
		// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
		keeps := tr.guaranteed(k, i)
		if tr.l(k, h).LevelW > 0 {
			keeps = math.Max(keeps, tr.p[i].FloorW)
		}
		yields := math.Max(tr.l(k, i).DrawW-keeps, 0) * tr.p[i].CountedPerW / tr.p[h].CountedPerW
		most := tr.fits(h, tr.room(k, h)+yields)
		if tr.protected(k, h) || tr.protected(k, i) || most < tr.p[h].MaxW && tr.limitBound(k, h) && tr.l(k, h).LevelW >= most-tr.p[h].StepW-tolW || tr.l(k, h).DrawW < tr.l(k, h).LevelW-tr.p[h].ToleranceW ||
			tr.l(k, i).DrawW > tr.l(k, i).LevelW+tr.p[i].ToleranceW {
			return false, ""
		}
		if tr.met(k, h) {
			return false, ""
		}
		low := tr.l(k, i).LevelW
		if tr.l(k, h).LevelW == 0 && low > 0 {
			return true, fmt.Sprintf("the higher load is off while the lower draws %.0f W of %.0f W of surplus", low, s)
		}
		if !tr.c.onoff(h) && !tr.c.onoff(i) && low > tr.p[i].FloorW+tolW && tr.l(k, h).LevelW < tr.p[h].MaxW-tr.p[h].StepW {
			return true, fmt.Sprintf("the lower load has %.0f W while the higher is below its most at %.0f W", low, tr.l(k, h).LevelW)
		}
		return true, ""
	})
}

func spoilOrder(tr *trace, k int) {
	h := tr.higher(k)
	alter(tr, k, h, spoilFor, func(l *rs.LoadSample, _ *rs.Sample) { l.LevelW, l.DrawW, l.Binding = 0, 0, "site-hard-limit" })
	alter(tr, k, 1-h, spoilFor, func(l *rs.LoadSample, _ *rs.Sample) { l.LevelW, l.DrawW = 1380, 1380 })
}

// weighted judges the split of spare surplus between two demands of one rank:
// in proportion to the weights, equal where none are given, a share a member
// cannot use going to the other.
func (tr *trace) weighted() found {
	w := [2]float64{1, 1}
	if tr.c.limit == "I" {
		w = [2]float64{3, 1}
	}
	return tr.persists(3*time.Minute, func(k int) (bool, string) {
		if !tr.surplusOnly(k, 0) || !tr.surplusOnly(k, 1) || !tr.s[k].GridFresh || !tr.quiet(k, 60) || tr.l(k, 0).LevelW == 0 || tr.l(k, 1).LevelW == 0 {
			return false, ""
		}
		spare := math.Min(tr.s[k].SurplusW, tr.siteLimitW)
		var want [2]float64
		for i := range 2 {
			want[i] = spare * w[i] / (w[0] + w[1])
		}
		for i := range 2 {
			if o := 1 - i; want[i] > tr.p[i].MaxW {
				want[o] += want[i] - tr.p[i].MaxW
				want[i] = tr.p[i].MaxW
			}
		}
		for i := range 2 {
			want[i] = math.Min(want[i], tr.p[i].MaxW)
			if want[i] < tr.p[i].FloorW {
				return false, "" // a share below the floor is not a split
			}
		}
		for i := range 2 {
			if math.Abs(tr.l(k, i).LevelW-want[i]) > 4*tr.p[i].StepW+tr.p[i].ExportMarginW {
				return true, fmt.Sprintf("load%d has %.0f W where its share of %.0f W is %.0f W", i, tr.l(k, i).LevelW, spare, want[i])
			}
		}
		return true, ""
	})
}

func spoilShare(tr *trace, k int) {
	alter(tr, k, 0, spoilFor, setLevel(1380))
	alter(tr, k, 1, spoilFor, setLevel(4600))
	alter(tr, k, -1, spoilFor, func(_ *rs.LoadSample, s *rs.Sample) { s.SurplusW = 6000 })
}

// registerTolWh is a step of the load's energy register and a second's draw:
// how far short the last sight of an occurrence may be of a target its next
// decision sees reached.
const registerTolWh = 12

// outcome judges the record of the run's deadline occurrence against what was
// delivered by its deadline, as the samples up to it show: met with when the
// target was reached, or missed with how far short it fell
// (REQ-DEADLINE-OUTCOME-001.C1). No run stops one.
func (tr *trace) outcome() found {
	var f found
	load, due := tr.occurrence()
	if load < 0 {
		return f
	}
	seen := -1
	for k := range tr.s {
		if l := tr.l(k, load); tr.s[k].At <= due && l.Deadline == due && l.HasTarget {
			seen = k
		}
	}
	end := len(tr.s) - 1
	var records []rs.OutcomeSample
	for _, o := range tr.l(end, load).Outcomes {
		if o.Deadline == due {
			records = append(records, o)
		}
	}
	f.arose = []int{end}
	if seen < 0 {
		f.bad = []string{"the occurrence is never seen with its target before its deadline"}
		return f
	}
	at := tr.s[seen].At
	short := tr.l(seen, load).TargetWh - tr.l(seen, load).DeliveredWh
	// An occurrence reached before its deadline is gone from the view at the
	// decision that sees it, so its last sight may be a register step short.
	reached := short <= 0 || at < due && short <= registerTolWh
	if len(records) == 0 && tr.l(end, load).Overdue && !reached {
		return found{} // still served past its deadline: it has not ended
	}
	if len(records) != 1 {
		f.bad = []string{fmt.Sprintf("the ended occurrence has %d records", len(records))}
		return f
	}
	o := records[0]
	say := func(format string, args ...any) {
		f.bad = append(f.bad, fmt.Sprintf("last seen at %v, %.0f Wh short: ", at, short)+fmt.Sprintf(format, args...)+fmt.Sprintf(" (%+v)", o))
	}
	switch {
	case o.Stopped:
		say("recorded as stopped though nothing stopped it")
	case reached && !o.Met:
		say("a deadline met is recorded as missed")
	case reached && (!o.Reached || o.ReachedAt < at-time.Second || o.ReachedAt > min(due, at+settle)):
		say("met with no true time the target was reached")
	case reached && o.ShortfallWh != 0:
		say("met with a shortfall")
	case !reached && o.Met:
		say("a deadline missed is recorded as met")
	case !reached && o.Reached && o.ReachedAt <= due:
		say("missed with a time reached before the deadline")
	case !reached && math.Abs(o.ShortfallWh-short) > registerTolWh:
		say("missed with another shortfall")
	}
	return f
}
