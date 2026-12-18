package bench

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Resident-X/solcharge/internal/scenario"
	"github.com/Resident-X/solcharge/internal/scenariorun"
)

// DeadlinesMet is the score of a day that carries deadline demands: how many
// of its deadline occurrences reached their target by their deadline
// (JRN-TUNE-CONTROL-001.C2). A day without deadline demands has no such score.
const DeadlinesMet = "deadlines-met"

// Verdict words.
const (
	Pass = "PASS"
	Fail = "FAIL"
)

// A load is counted at its ceiling within this many watts of its highest draw.
const ceilingSlackW = 50

// Finding is one line of a multi-load verdict, in plain words.
type Finding struct {
	// Kind is priority, deadline, protection or share.
	Kind string
	// Failed is whether the finding fails the scenario.
	Failed bool
	// Words say what happened and why, for a maintainer who has not read the
	// code or the graph.
	Words string
}

// MultiVerdict is one multi-load day's verdict (REQ-SCENARIO-GENERATOR-001.C2):
// every finding and whether the day passes.
type MultiVerdict struct {
	Scenario string
	Findings []Finding
	// DeadlinesDue and DeadlinesMet count the deadline occurrences that fell in
	// the run, and those that reached their target in time.
	DeadlinesDue, DeadlinesMet int
	// PriorityViolations, ProtectionViolations count the breaches of each kind.
	PriorityViolations, ProtectionViolations int
	// Splits are the share groups' measured splits.
	Splits []Split
}

// Pass is whether no finding failed.
func (v MultiVerdict) Pass() bool {
	for _, f := range v.Findings {
		if f.Failed {
			return false
		}
	}
	return true
}

// JudgeMulti judges a played multi-load day from what was observed of it: the
// loads' draws and commands and the persisted deadline records.
func JudgeMulti(tr scenariorun.MultiTrace, c Config) MultiVerdict {
	v := MultiVerdict{Scenario: tr.ID}
	add := func(fs ...Finding) { v.Findings = append(v.Findings, fs...) }

	var pv []PriorityViolation
	if err := PriorityPeriodError(tr, c.PrioritySustained); err != nil {
		v.PriorityViolations++
		add(Finding{"priority", true, err.Error()})
		pv = nil
	} else {
		pv = JudgePriority(tr, c.PrioritySustained)
	}
	v.PriorityViolations += len(pv)
	for _, p := range pv {
		add(Finding{"priority", true, p.Words()})
	}
	if v.PriorityViolations == 0 && len(tr.Demands) > 1 {
		add(Finding{"priority", false, "demands were served in priority order: no lower-ranked load drew beyond its guaranteed draw while a higher-ranked demand could have taken the surplus"})
	}

	for _, d := range JudgeDeadlines(tr) {
		if d.Due {
			v.DeadlinesDue++
		}
		if d.Due && d.Met {
			v.DeadlinesMet++
		}
		add(Finding{"deadline", d.Failed(), d.Words()})
	}

	prot := JudgeProtections(tr)
	for _, p := range prot {
		v.ProtectionViolations++
		add(Finding{"protection", true, p.Words()})
	}
	for _, l := range tr.Loads {
		if l.Kind == scenario.OnOff && (l.MinOn > 0 || l.MinOff > 0 || l.MaxStops > 0) && !hasLoad(prot, l.Name) {
			add(Finding{"protection", false, fmt.Sprintf("%s kept its declared protections: 0 violations", l.Name)})
		}
	}

	for _, s := range JudgeShare(tr, c.ShareTolerance) {
		v.Splits = append(v.Splits, s)
		add(Finding{"share", s.Failed(), s.Words()})
	}
	return v
}

func hasLoad(ps []ProtectionViolation, name string) bool {
	for _, p := range ps {
		if p.Load == name {
			return true
		}
	}
	return false
}

// Text is the verdict as tab-separated lines a maintainer can act on: one line
// with the scenario's verdict, then one per finding with its cause.
func (v MultiVerdict) Text() string {
	var b strings.Builder
	word := Pass
	if !v.Pass() {
		word = Fail
	}
	fmt.Fprintf(&b, "multi-load\t%s\t%s", v.Scenario, word)
	if v.DeadlinesDue > 0 {
		fmt.Fprintf(&b, "\tdeadlines met %d of %d", v.DeadlinesMet, v.DeadlinesDue)
	}
	b.WriteByte('\n')
	for _, f := range v.Findings {
		w := Pass
		if f.Failed {
			w = Fail
		}
		fmt.Fprintf(&b, "  %s\t%s\t%s\n", f.Kind, w, f.Words)
	}
	return b.String()
}

// MultiText is the verdicts of a set of days, one section per day.
func MultiText(vs []MultiVerdict) string {
	var b strings.Builder
	var met, due int
	for _, v := range vs {
		b.WriteString(v.Text())
		met, due = met+v.DeadlinesMet, due+v.DeadlinesDue
	}
	if due > 0 {
		fmt.Fprintf(&b, "multi-load\ttotal\tdeadlines met %d of %d\n", met, due)
	}
	return b.String()
}

// ---- priority order ----

// PriorityViolation is a stretch in which a lower-ranked demand's load drew
// beyond its guaranteed draw while a higher-ranked demand was active, its load
// available, unmet, below its ceiling and outside a protection hold, and
// served or offered surplus that covered its start need, for longer than the
// configured priority sustained period. Reason is the core's recorded reason
// for the higher load at the start of the stretch, for diagnosis only.
type PriorityViolation struct {
	Higher, Lower string // "load/demand"
	From, To      time.Time
	Allow         time.Duration
	Reason        string
}

// PriorityPeriodError refuses a priority sustained period that does not exceed
// twice the sum of the configured waits the core imposes on a start, as the
// core's waits and one reset of each would then be judged.
func PriorityPeriodError(tr scenariorun.MultiTrace, period time.Duration) error {
	if period <= tr.WaitFloor {
		return fmt.Errorf("the priority sustained period %s must exceed twice the sum of the configured start, give-way, response and fail-safe confirmation waits, %s", period, tr.WaitFloor)
	}
	return nil
}

// Words is the violation in plain words.
func (p PriorityViolation) Words() string {
	w := fmt.Sprintf("priority order broken: %s drew beyond its guaranteed draw from %s to %s while %s, which ranks higher, was available, unmet and could have taken the surplus (allowed %s)",
		p.Lower, p.From.Format("15:04:05"), p.To.Format("15:04:05"), p.Higher, p.Allow)
	if p.Reason != "" {
		w += "; the core recorded: " + p.Reason
	}
	return w
}

func (t tracer) loadIndex(name string) int {
	for i, l := range t.tr.Loads {
		if l.Name == name {
			return i
		}
	}
	return -1
}

// tracer reads a trace.
type tracer struct{ tr scenariorun.MultiTrace }

// delivered is each tick's energy in watt-hours drawn by the load before that
// tick.
func (t tracer) delivered(load int) []float64 {
	out := make([]float64, len(t.tr.Ticks))
	sum := 0.0
	for i, k := range t.tr.Ticks {
		out[i] = sum
		sum += k.Loads[load].DrawW * t.tr.Interval.Hours()
	}
	return out
}

// target is the energy a demand is to reach, zero for an open-ended one.
func target(d scenariorun.DemandFacts) float64 {
	switch d.Allowance {
	case scenario.ByDeadline:
		return float64(d.TargetWh)
	case scenario.GridFirst:
		return float64(d.EnergyWh)
	}
	return 0
}

// urgent is whether a deadline demand's record says it was urgent at a moment:
// from when it became urgent until its occurrence closed, so a demand late for
// its deadline stays urgent.
func (t tracer) urgent(d scenariorun.DemandFacts, at time.Time) bool {
	for _, r := range t.tr.Deadlines {
		if r.Load == d.Load && r.Demand == d.Name && !r.UrgentAt.IsZero() && !at.Before(r.UrgentAt) && (r.Open || r.EndedAt.IsZero() || !at.After(r.EndedAt.Add(t.tr.Interval))) {
			return true
		}
	}
	return false
}

// guaranteed is the draw a demand entitles at a moment (DEF-GUARANTEED-DRAW).
func (t tracer) guaranteed(d scenariorun.DemandFacts, l scenariorun.LoadFacts, at time.Time, unmet bool) float64 {
	switch d.Allowance {
	case scenario.MinimumPower:
		return float64(d.MinW)
	case scenario.GridFirst:
		if unmet {
			return float64(d.PowerW)
		}
	case scenario.ByDeadline:
		if unmet && t.urgent(d, at) {
			return l.MaxW
		}
	}
	return 0
}

// ceiling is the most a demand's load is to draw: a grid-first run's set
// power, otherwise the load's highest draw.
func ceiling(d scenariorun.DemandFacts, l scenariorun.LoadFacts) float64 {
	if d.Allowance == scenario.GridFirst && d.PowerW > 0 {
		return float64(d.PowerW)
	}
	return l.MaxW
}

// inHold is whether a load is held out of a start. Its declared minimum off
// time holds it from its last stop, or from the start of the day for a load
// that has not yet run, since a load not running when the day begins counts as
// stopped then (REQ-PROTECTION-STATE-UNKNOWN-001). The system's minimum off
// hold counts only from a stop the core commanded, a real on to off change in
// the trace.
func (t tracer) inHold(l scenariorun.LoadFacts, at time.Time) bool {
	var seen []scenariorun.Command
	for _, c := range t.tr.Commands[l.Name] {
		if c.At.After(at) {
			break
		}
		seen = append(seen, c)
	}
	stop, commanded, on := lastStop(seen, t.tr.Start)
	if on {
		return false
	}
	if at.Sub(stop) < l.MinOff {
		return true
	}
	return commanded && at.Sub(stop) < l.MinOffHold
}

// lastStop is the last stop of a load given the commands up to a moment: the
// later of its last on to off change and the start of the day, since a load
// not running when the day begins counts as stopped then
// (REQ-PROTECTION-STATE-UNKNOWN-001). commanded is whether that stop is a real
// change in the commands rather than the day start; on is whether the load is
// running after them. Every reader of a load's last stop uses this one.
func lastStop(cmds []scenariorun.Command, start time.Time) (stop time.Time, commanded, on bool) {
	stop = start
	for _, c := range cmds {
		if c.W > 0 {
			on = true
		} else if on {
			on, stop, commanded = false, c.At, true
		}
	}
	return stop, commanded, on
}

// outranks is whether demand h takes surplus ahead of l at a moment: an urgent
// demand ahead of every non-urgent one whatever their ranks, and by rank
// between two that are both urgent or both not
// (DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST). Urgency is read from the deadline
// record, the outcome the benchmark already scores.
func (t tracer) outranks(h, l scenariorun.DemandFacts, at time.Time) bool {
	uh, ul := t.urgent(h, at), t.urgent(l, at)
	if uh != ul {
		return uh
	}
	return h.Rank < l.Rank
}

// JudgePriority finds each stretch in which a lower-ranked demand's load drew
// beyond its guaranteed draw while a higher-ranked demand's load was available,
// its demand unmet, the load below its ceiling and outside a protection hold,
// and could have been served (it ran, or the surplus covered its lowest draw),
// for longer than the priority sustained period. The verdict is judged from
// readings, configuration and commands alone: the core's recorded reason is
// carried beside a violation and never excuses one.
func JudgePriority(tr scenariorun.MultiTrace, period time.Duration) []PriorityViolation {
	t := tracer{tr}
	var out []PriorityViolation
	for _, h := range tr.Demands {
		for _, l := range tr.Demands {
			if h.Load == l.Load {
				continue
			}
			hi, li := t.loadIndex(h.Load), t.loadIndex(l.Load)
			if hi < 0 || li < 0 {
				continue
			}
			hd, ld := t.delivered(hi), t.delivered(li)
			var from, last time.Time
			var reason string
			flush := func() {
				if !from.IsZero() && last.Sub(from)+tr.Interval > period {
					out = append(out, PriorityViolation{Higher: h.Load + "/" + h.Name, Lower: l.Load + "/" + l.Name, From: from, To: last, Allow: period, Reason: reason})
				}
				from = time.Time{}
			}
			for i, k := range tr.Ticks {
				hf, lf := tr.Loads[hi], tr.Loads[li]
				hl, ll := k.Loads[hi], k.Loads[li]
				hUnmet := target(h) == 0 || hd[i] < target(h)
				lUnmet := target(l) == 0 || ld[i] < target(l)
				over := ll.DrawW > t.guaranteed(l, lf, k.At, lUnmet)+ceilingSlackW
				// the lower demand's guaranteed draw is served from surplus first, so
				// the higher load could start only on what is left of it
				could := hl.DrawW > 0 || k.SurplusW >= hf.FloorW+tr.ExportMarginW+t.guaranteed(l, lf, k.At, lUnmet)
				active := t.outranks(h, l, k.At) && hl.Available && hUnmet && hl.DrawW < ceiling(h, hf)-ceilingSlackW && !t.inHold(hf, k.At) && could
				if ll.Available && over && active {
					if from.IsZero() {
						from, reason = k.At, hl.Reason
					}
					last = k.At
				} else {
					flush()
				}
			}
			flush()
		}
	}
	return out
}

// ---- deadlines ----

// DeadlineVerdict is one deadline occurrence: whether it fell in the run,
// whether its load's limits allowed it, and how it ended.
type DeadlineVerdict struct {
	Load, Demand string
	Due          bool // the deadline fell inside the run
	Recorded     bool // the run persisted a record of it
	Met          bool
	Achievable   bool
	ReachableWh  float64 // what the load could draw by the deadline
	TargetWh     float64
	Record       scenariorun.DeadlineOutcome
}

// Failed is whether the occurrence failed the run: an achievable deadline
// missed, or no record of it.
func (d DeadlineVerdict) Failed() bool {
	return d.Due && d.Achievable && !d.Met
}

// Words is the occurrence in plain words, with the cause of a miss read from
// its persisted record.
func (d DeadlineVerdict) Words() string {
	who := d.Load + "/" + d.Demand
	switch {
	case !d.Due:
		return fmt.Sprintf("%s: its deadline fell outside the run, so it was not judged", who)
	case !d.Recorded:
		return fmt.Sprintf("%s: no deadline record was kept although the deadline passed; the load could draw %.2f kWh against a %.2f kWh target", who, d.ReachableWh/1000, d.TargetWh/1000)
	case d.Met:
		return fmt.Sprintf("%s: deadline met, the %.2f kWh target reached at %s (deadline %s)", who, d.TargetWh/1000, d.Record.ReachedAt.Format("15:04"), d.Record.Deadline.Format("15:04"))
	case !d.Achievable:
		return fmt.Sprintf("%s: deadline missed but not achievable: the load could draw %.2f kWh by %s against a %.2f kWh target (%s)", who, d.ReachableWh/1000, d.Record.Deadline.Format("15:04"), d.TargetWh/1000, d.Record.Words)
	}
	return fmt.Sprintf("%s: achievable deadline missed: the load could draw %.2f kWh by %s against a %.2f kWh target; cause: %s", who, d.ReachableWh/1000, d.Record.Deadline.Format("15:04"), d.TargetWh/1000, d.Record.Words)
}

// JudgeDeadlines judges each deadline demand of the day. A deadline is
// achievable when the load's highest draw over the time it was available before
// the deadline, less its minimum off time, reaches the target.
func JudgeDeadlines(tr scenariorun.MultiTrace) []DeadlineVerdict {
	t := tracer{tr}
	var out []DeadlineVerdict
	for _, d := range tr.Demands {
		if d.Allowance != scenario.ByDeadline {
			continue
		}
		li := t.loadIndex(d.Load)
		if li < 0 {
			continue
		}
		v := DeadlineVerdict{Load: d.Load, Demand: d.Name, TargetWh: target(d)}
		for _, r := range tr.Deadlines {
			if r.Load == d.Load && r.Demand == d.Name && !r.Open {
				v.Record, v.Recorded, v.Met = r, true, r.Met
			}
		}
		deadline := Day(tr.Start).Add(time.Duration(d.DeadlineS) * time.Second)
		if v.Recorded {
			deadline = v.Record.Deadline
		}
		v.Due = !deadline.After(tr.End)
		avail := time.Duration(0)
		for _, k := range tr.Ticks {
			if k.Loads[li].Available && !k.At.After(deadline) {
				avail += tr.Interval
			}
		}
		l := tr.Loads[li]
		if l.MinOff > 0 {
			avail = max(avail-l.MinOff, 0)
		}
		v.ReachableWh = l.MaxW * avail.Hours()
		v.Achievable = v.ReachableWh >= v.TargetWh
		out = append(out, v)
	}
	return out
}

// Day is the start of the day a trace's time falls in.
func Day(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

// ---- protections ----

// ProtectionViolation is a breach of an on/off load's declared protection.
type ProtectionViolation struct {
	Load, What string
	At         time.Time
	Gap, Limit time.Duration
	Stops, Max int
}

// Words is the violation in plain words.
func (p ProtectionViolation) Words() string {
	switch p.What {
	case "start":
		return fmt.Sprintf("%s was started at %s only %s after it stopped, within its declared minimum off time of %s", p.Load, p.At.Format("15:04:05"), p.Gap, p.Limit)
	case "stop":
		return fmt.Sprintf("%s was stopped at %s only %s after it started, within its declared minimum on time of %s", p.Load, p.At.Format("15:04:05"), p.Gap, p.Limit)
	}
	return fmt.Sprintf("%s was stopped at %s for the %d%s time within %s, beyond its declared limit of %d stops", p.Load, p.At.Format("15:04:05"), p.Stops, ordinal(p.Stops), p.Limit, p.Max)
}

func ordinal(n int) string {
	switch {
	case n%100 >= 11 && n%100 <= 13:
		return "th"
	case n%10 == 1:
		return "st"
	case n%10 == 2:
		return "nd"
	case n%10 == 3:
		return "rd"
	}
	return "th"
}

// JudgeProtections counts, for each on/off load that declares protections,
// each start within its minimum off time of the stop before, each stop within
// its minimum on time of the start before, and each stop beyond its limit on
// stops within the period, except a stop a hard limit or a fault required.
// A start or stop exactly at the limit is within it.
func JudgeProtections(tr scenariorun.MultiTrace) []ProtectionViolation {
	var out []ProtectionViolation
	for _, l := range tr.Loads {
		if l.Kind != scenario.OnOff {
			continue
		}
		on := false
		var startAt time.Time
		var stops []time.Time
		cmds := tr.Commands[l.Name]
		for i, c := range cmds {
			switch {
			case c.W > 0 && !on:
				stopAt, _, _ := lastStop(cmds[:i], tr.Start)
				if l.MinOff > 0 && c.At.Sub(stopAt) < l.MinOff {
					out = append(out, ProtectionViolation{Load: l.Name, What: "start", At: c.At, Gap: c.At.Sub(stopAt), Limit: l.MinOff})
				}
				on, startAt = true, c.At
			case c.W <= 0 && on:
				on = false
				if excused(l, c.At, tr.Interval) {
					continue
				}
				if l.MinOn > 0 && c.At.Sub(startAt) < l.MinOn {
					out = append(out, ProtectionViolation{Load: l.Name, What: "stop", At: c.At, Gap: c.At.Sub(startAt), Limit: l.MinOn})
				}
				if l.MaxStops > 0 {
					stops = append(stops, c.At)
					n := 0
					for _, s := range stops {
						if c.At.Sub(s) < l.StopPeriod {
							n++
						}
					}
					if n > l.MaxStops {
						out = append(out, ProtectionViolation{Load: l.Name, What: "stops", At: c.At, Limit: l.StopPeriod, Stops: n, Max: l.MaxStops})
					}
				}
			}
		}
	}
	return out
}

func excused(l scenariorun.LoadFacts, at time.Time, within time.Duration) bool {
	for _, e := range l.ExcusedStops {
		if d := at.Sub(e); d >= 0 && d <= within {
			return true
		}
	}
	return false
}

// ---- share ----

// Split is a share group's measured split of the spare surplus between two
// loads, and the starts and stops made in turn to achieve it.
type Split struct {
	A, B                      string
	WeightA, WeightB          int
	Judged                    int     // ticks both could run and the surplus covered both floors
	ShareA, WantA             float64 // load A's measured share of the spare, and its configured share
	Tolerance                 float64
	StopsInTurn, StartsInTurn int
}

// Failed is whether the split is outside the tolerance or a load was started
// or stopped in turn.
func (s Split) Failed() bool {
	return s.StopsInTurn > 0 || s.StartsInTurn > 0 || (s.Judged > 0 && math.Abs(s.ShareA-s.WantA) > s.Tolerance)
}

// Words is the split in plain words.
func (s Split) Words() string {
	if s.Judged == 0 {
		return fmt.Sprintf("%s and %s hold one rank, but no interval had both able to run with the surplus covering both lowest draws, so the split was not judged", s.A, s.B)
	}
	w := fmt.Sprintf("%s and %s share spare surplus %d:%d: %s took %.1f%% of it, %.1f%% was configured (tolerance %.1f points) over %d intervals; %d stops and %d starts made in turn",
		s.A, s.B, s.WeightA, s.WeightB, s.A, s.ShareA*100, s.WantA*100, s.Tolerance*100, s.Judged, s.StopsInTurn, s.StartsInTurn)
	if s.Failed() {
		w += "; the split or the rotation breaches the sharing"
	}
	return w
}

// JudgeShare measures, for each pair of loads whose demands hold one rank by
// weight, the share of spare surplus (draw above its guaranteed draw) each took over the
// intervals both were available and drawing below their ceilings with the
// surplus covering both floors, and counts the stops and starts made while the
// surplus had covered both floors for longer than the allowance.
func JudgeShare(tr scenariorun.MultiTrace, tolerance float64) []Split {
	t := tracer{tr}
	var out []Split
	for i, a := range tr.Demands {
		for _, b := range tr.Demands[i+1:] {
			if a.Rank != b.Rank || a.Weight == 0 || b.Weight == 0 || a.Load == b.Load {
				continue
			}
			ai, bi := t.loadIndex(a.Load), t.loadIndex(b.Load)
			if ai < 0 || bi < 0 {
				continue
			}
			af, bf := tr.Loads[ai], tr.Loads[bi]
			s := Split{A: a.Load, B: b.Load, WeightA: a.Weight, WeightB: b.Weight, Tolerance: tolerance,
				WantA: float64(a.Weight) / float64(a.Weight+b.Weight)}
			// the spare surplus is what the rank's members draw above their guaranteed
			// draws, which weights never change
			gA, gB := t.guaranteed(a, af, tr.Start, false), t.guaranteed(b, bf, tr.Start, false)
			var spareA, spareB float64
			var coveredSince time.Time
			for _, k := range tr.Ticks {
				al, bl := k.Loads[ai], k.Loads[bi]
				covers := al.Available && bl.Available && k.SurplusW >= af.FloorW+bf.FloorW
				if !covers {
					coveredSince = time.Time{}
				} else if coveredSince.IsZero() {
					coveredSince = k.At
				}
				if covers && al.DrawW >= af.FloorW-ceilingSlackW && bl.DrawW >= bf.FloorW-ceilingSlackW &&
					al.DrawW < af.MaxW-ceilingSlackW && bl.DrawW < bf.MaxW-ceilingSlackW {
					s.Judged++
					spareA += math.Max(al.DrawW-gA, 0)
					spareB += math.Max(bl.DrawW-gB, 0)
				}
			}
			if total := spareA + spareB; total > 0 {
				s.ShareA = spareA / total
			} else {
				s.Judged = 0
			}
			s.StopsInTurn, s.StartsInTurn = t.turns(ai, bi, af, bf)
			out = append(out, s)
		}
	}
	return out
}

// turns counts the stops of either load made while both were available and the
// surplus had covered both floors for longer than the allowance, and the
// starts that follow a stop made so.
func (t tracer) turns(ai, bi int, af, bf scenariorun.LoadFacts) (stops, starts int) {
	var coveredSince time.Time
	coveredAt := map[time.Time]time.Time{}
	for _, k := range t.tr.Ticks {
		covers := k.Loads[ai].Available && k.Loads[bi].Available && k.SurplusW >= af.FloorW+bf.FloorW
		switch {
		case !covers:
			coveredSince = time.Time{}
		case coveredSince.IsZero():
			coveredSince = k.At
		}
		if covers {
			coveredAt[k.At] = coveredSince
		}
	}
	times := make([]time.Time, 0, len(coveredAt))
	for at := range coveredAt {
		times = append(times, at)
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	covered := func(at time.Time) bool {
		for i := sort.Search(len(times), func(i int) bool { return !times[i].Before(at.Add(-t.tr.Interval)) }); i < len(times) && !times[i].After(at.Add(t.tr.Interval)); i++ {
			if times[i].Sub(coveredAt[times[i]]) > t.tr.Allow {
				return true
			}
		}
		return false
	}
	for _, name := range []string{t.tr.Loads[ai].Name, t.tr.Loads[bi].Name} {
		on, turned := false, false
		for _, c := range t.tr.Commands[name] {
			switch {
			case c.W > 0 && !on:
				on = true
				if turned {
					starts++
					turned = false
				}
			case c.W <= 0 && on:
				on = false
				if covered(c.At) {
					stops++
					turned = true
				}
			}
		}
	}
	return stops, starts
}
