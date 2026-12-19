package ha

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/plain"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/loop"
)

// missedDeadlineWords is what happens to a deadline demand still short of its
// target at its deadline, said wherever one is presented or previewed
// (DEC-MISSED-DEADLINE-STAYS-URGENT, JRN-SET-POLICY-001.C7).
const missedDeadlineWords = "if it is still short of its target at its deadline it keeps drawing, from the grid if needed, until its target is reached or its window or session ends"

// at is a time as the owner reads it: the local clock, and the day too when it
// is not the day of now.
func at(t, now time.Time) string {
	t = t.In(now.Location())
	s := t.Format("15:04")
	if y, m, d := t.Date(); y != now.Year() || m != now.Month() || d != now.Day() {
		s += t.Format(" on Mon 2 Jan")
	}
	return s
}

func kwh(wh float64) string { return plain.Energy(wh) }

// watt is a power in the unit the card shows (OBL-USABILITY-001.C2).
func watt(w float64) string { return plain.Power(w) }

// demandView is one standing demand in the entity's attributes, in the
// installation's and the policy's own names and the site's local time.
type demandView struct {
	Load     string   `json:"load"`
	Demand   string   `json:"demand"`
	Kind     string   `json:"kind"`
	Place    int      `json:"place"`
	Group    string   `json:"share_group,omitempty"`
	Weight   float64  `json:"weight,omitempty"`
	Days     []string `json:"days"`
	Window   string   `json:"window"`
	Deadline string   `json:"deadline,omitempty"`
	Target   string   `json:"target,omitempty"`
	Grid     string   `json:"grid,omitempty"`
	Today    string   `json:"today"`
	Verdict  string   `json:"verdict,omitempty"`
	IfMissed string   `json:"if_deadline_missed,omitempty"`
	Outcome  string   `json:"outcome,omitempty"`
}

var dayLong = map[time.Weekday]string{time.Sunday: "sun", time.Monday: "mon", time.Tuesday: "tue", time.Wednesday: "wed",
	time.Thursday: "thu", time.Friday: "fri", time.Saturday: "sat"}

// gridWords is the demand's grid allowance in words.
func gridWords(e demand.Entry) string {
	switch {
	case e.Kind == demand.KindRun:
		return "held at its set power whatever the surplus"
	case e.HasDeadline && e.MinW > 0:
		return fmt.Sprintf("at least %s from the grid as needed, and from its latest start the most it can draw", watt(e.MinW))
	case e.HasDeadline:
		return "surplus only until its latest start, then the grid as needed to reach its target by its deadline"
	case e.MinW > 0:
		return fmt.Sprintf("at least %s from the grid as needed, with surplus above it", watt(e.MinW))
	}
	return "surplus only, never the grid"
}

// viewOf is the demand as the entity and a policy preview show it.
func viewOf(t loop.TodayDemand, now time.Time) demandView {
	e := t.Entry
	v := demandView{Load: t.Load, Demand: e.Name, Kind: "demand", Place: e.Rank, Group: e.Group, Grid: gridWords(e),
		Window: fmt.Sprintf("%s to %s", e.Schedule.Start, e.Schedule.End)}
	if e.Group != "" {
		v.Weight = e.Weight
		if v.Weight == 0 {
			v.Weight = 1
		}
	}
	for _, d := range e.Schedule.Days {
		v.Days = append(v.Days, dayLong[d])
	}
	if e.Kind == demand.KindRun {
		v.Kind = "scheduled forced run"
	}
	if e.TargetWh > 0 {
		v.Target = kwh(e.TargetWh)
	}
	if e.HasDeadline {
		v.Deadline = e.Deadline.String()
		v.IfMissed = missedDeadlineWords
	}
	v.Today, v.Verdict = todayWords(t, now)
	if t.HasOutcome {
		v.Outcome = t.OutcomeWords
		if t.OutcomeMet {
			v.Verdict = "met"
		} else {
			v.Verdict = "missed"
		}
	}
	return v
}

// todayWords says what the demand does today and, where it is judged, its
// verdict.
func todayWords(t loop.TodayDemand, now time.Time) (words, verdict string) {
	e := t.Entry
	if !t.Applies {
		return "does not apply today", ""
	}
	if e.Kind == demand.KindRun {
		p := watt(e.PowerW)
		switch t.State {
		case loop.TodayEnded:
			return fmt.Sprintf("ran at %s until it ended at %s", p, at(t.End, now)), ""
		case loop.TodayActive:
			return fmt.Sprintf("runs at %s until %s", p, at(t.End, now)), ""
		}
		return fmt.Sprintf("runs at %s from %s until %s", p, at(t.Start, now), at(t.End, now)), ""
	}
	if t.State == loop.TodayEnded {
		if t.HasOutcome {
			return "ended: " + t.OutcomeWords, ""
		}
		return fmt.Sprintf("ended at %s", at(t.End, now)), ""
	}
	window := fmt.Sprintf("from %s until %s", at(t.Start, now), at(t.End, now))
	switch {
	case t.Reached:
		return "its target is reached", "met"
	case t.DependsOnSurplus:
		return fmt.Sprintf("may run %s; whether it is met depends on surplus", window), ""
	case t.AtLeast:
		return fmt.Sprintf("runs at least %s %s; it has no target to judge", watt(e.MinW), window), ""
	case !t.HasVerdict:
		return "", ""
	}
	var by, grid string
	if !t.Deadline.IsZero() {
		by = fmt.Sprintf("its %s deadline", at(t.Deadline, now))
		switch {
		case t.NeedsGrid:
			grid = fmt.Sprintf("needs grid from %s", at(t.RunFrom, now))
		default:
			grid = fmt.Sprintf("no grid needed now; from %s if still short", at(t.GridFrom, now))
		}
	} else {
		by = fmt.Sprintf("the end of its window at %s", at(t.End, now))
	}
	switch {
	case t.Met:
		return fmt.Sprintf("expected to run from %s and reach %s by %s, in time for %s", at(t.RunFrom, now), kwh(e.TargetWh), at(t.Expected, now), by) + suffix(grid), "met"
	case t.Expected.IsZero():
		return fmt.Sprintf("expected to miss %s: its target is not expected to be reached", by) + suffix(grid), "expected to miss"
	}
	return fmt.Sprintf("expected to miss %s: its target is expected at %s", by, at(t.Expected, now)) + suffix(grid), "expected to miss"
}

func suffix(s string) string {
	if s == "" {
		return ""
	}
	return "; " + s
}

// planSummary is the one line the entity's state shows: how many of the
// demands judged today are expected to miss.
func planSummary(today []loop.TodayDemand) string {
	judged, miss := 0, 0
	for _, t := range today {
		if t.Applies && t.State != loop.TodayEnded && t.HasVerdict {
			judged++
			if !t.Met {
				miss++
			}
		}
	}
	switch {
	case judged == 0:
		return "no demand to judge today"
	case miss == 0:
		return fmt.Sprintf("none of %d expected to miss", judged)
	}
	return fmt.Sprintf("%d of %d expected to miss", miss, judged)
}

// planDoc is the entity's attributes and a policy preview's detail: every
// demand in priority order, with what it does today.
type planDoc struct {
	Summary string       `json:"summary"`
	Demands []demandView `json:"demands"`
}

func planOf(today []loop.TodayDemand, now time.Time) planDoc {
	for _, t := range today {
		if t.Applies {
			now = now.In(t.Start.Location())
			break
		}
	}
	d := planDoc{Summary: planSummary(today), Demands: []demandView{}}
	for _, t := range today {
		d.Demands = append(d.Demands, viewOf(t, now))
	}
	return d
}

// sitePlan is the standing policy and what it does today, in one entity on the
// site's device: its state is one line, and its attributes list each demand in
// priority order. The editable policy document is the policy entity's, and is
// not changed by this one.
func (p *Publisher) sitePlan(o loop.Observation, now time.Time, site1 string, dev map[string]any, status map[string]string) (announce, state []msg) {
	if p.o.Policy == nil {
		return nil, nil
	}
	announce = append(announce, p.config("sensor", site1, "plan", map[string]any{
		"name": "Standing policy and today's plan", "unique_id": site1 + "_plan", "state_topic": p.siteTopic("plan/summary"),
		"json_attributes_topic": p.siteTopic("plan"),
		"availability":          []map[string]string{status}, "payload_available": Online, "payload_not_available": Offline, "device": dev,
	}))
	d := planOf(o.Today, now)
	b, _ := json.Marshal(d) // text, numbers and lists: cannot fail
	return announce, []msg{{p.siteTopic("plan"), string(b)}, {p.siteTopic("plan/summary"), StateWords(d.Summary)}}
}

// policyPreview is the answer to a policy change sent as a preview: today's
// plan under the candidate policy.
func policyPreview(today []loop.TodayDemand, now time.Time) (string, any) {
	d := planOf(today, now)
	return "Under this standing policy today: " + d.Summary + ".", map[string]any{"today": d}
}

// detail is a request preview's expected detail.
type detail struct {
	Outcome  string  `json:"outcome"`
	TargetKW float64 `json:"target_kwh,omitempty"`
	Deadline string  `json:"deadline,omitempty"`
	Reaches  string  `json:"expected_at,omitempty"`
	Met      *bool   `json:"met,omitempty"`
	GridNow  *bool   `json:"grid_needed_now,omitempty"`
	GridFrom string  `json:"grid_from,omitempty"`
	PowerW   float64 `json:"power_w,omitempty"`
	Until    string  `json:"until,omitempty"`
	EnergyKW float64 `json:"energy_kwh,omitempty"`
	After    string  `json:"after,omitempty"`
	IfMissed string  `json:"if_deadline_missed,omitempty"`
}

// expectation is a request preview in a plain sentence and the expected
// detail.
func (i *Intake) expectation(p loop.RequestPreview) (string, any) { return previewWords(p) }

func previewWords(p loop.RequestPreview) (string, any) {
	stamp := func(t time.Time) string { return t.Format(time.RFC3339) }
	yes := func(b bool) *bool { return &b }
	now := p.Now
	kind := p.Kind.Words()
	d := detail{}
	switch {
	case p.NoChange && p.Withdrawn:
		d.Outcome = "no change"
		return fmt.Sprintf("There is no %s in force to withdraw, so nothing would change.", kind), d
	case p.NoChange:
		d.Outcome = "no change"
		return fmt.Sprintf("This would change nothing: the same %s is already in force.", kind), d
	case p.Withdrawn:
		d.Outcome = "withdrawn"
		d.After = afterWords(p.After)
		return fmt.Sprintf("Withdrawing the %s: %s.", kind, d.After), d
	case p.Kind == request.Stop:
		d.Outcome = "stops now"
		return "The load stops now.", d
	case p.Kind == request.Forced:
		d.Outcome, d.PowerW = "runs", p.PowerW
		var ends string
		switch {
		case !p.Until.IsZero() && p.EnergyWh > 0:
			d.Until, d.EnergyKW = stamp(p.Until), p.EnergyWh/1000
			ends = fmt.Sprintf("until %s or %s have been delivered, whichever comes first", at(p.Until, now), kwh(p.EnergyWh))
		case !p.Until.IsZero():
			d.Until = stamp(p.Until)
			ends = "until " + at(p.Until, now)
		default:
			d.EnergyKW = p.EnergyWh / 1000
			ends = fmt.Sprintf("until %s have been delivered", kwh(p.EnergyWh))
		}
		return fmt.Sprintf("The load runs at %s %s.", watt(p.PowerW), ends), d
	}
	d.TargetKW = p.TargetWh / 1000
	if !p.Expected.IsZero() {
		d.Reaches = stamp(p.Expected)
	}
	switch {
	case p.Reached:
		d.Outcome = "reached"
		return fmt.Sprintf("The target of %s is already reached.", kwh(p.TargetWh)), d
	case p.Deadline.IsZero() && p.CannotDeliver:
		d.Outcome = "not expected"
		return fmt.Sprintf("The target of %s is not expected to be reached: the load can deliver nothing.", kwh(p.TargetWh)), d
	case p.Deadline.IsZero():
		d.Outcome = "expected"
		return fmt.Sprintf("Expected to reach %s by %s.", kwh(p.TargetWh), at(p.Expected, now)), d
	}
	d.Deadline, d.Met, d.GridNow, d.IfMissed = stamp(p.Deadline), yes(p.Met), yes(p.NeedsGrid), missedDeadlineWords
	grid := "needs grid import now"
	if !p.NeedsGrid {
		d.GridFrom = stamp(p.GridFrom)
		grid = fmt.Sprintf("no grid needed now, and from %s if still short", at(p.GridFrom, now))
	}
	var head string
	switch {
	case p.Met:
		d.Outcome = "met"
		head = fmt.Sprintf("Expected to reach %s by %s", kwh(p.TargetWh), at(p.Deadline, now))
	case p.CannotDeliver:
		d.Outcome = "expected to miss"
		head = fmt.Sprintf("Expected to miss its deadline of %s: the target of %s is not expected to be reached", at(p.Deadline, now), kwh(p.TargetWh))
	default:
		d.Outcome = "expected to miss"
		head = fmt.Sprintf("Expected to miss its deadline of %s: the target of %s is expected at %s", at(p.Deadline, now), kwh(p.TargetWh), at(p.Expected, now))
	}
	return fmt.Sprintf("%s; %s; %s.", head, grid, missedDeadlineWords), d
}

// afterWords says what the load does once a withdrawal has taken effect: the
// one-off requests that remain, then the standing policy.
func afterWords(a loop.After) string {
	var parts []string
	if a.Stop {
		parts = append(parts, "the load stays stopped by the one-off stop")
	}
	if a.Forced {
		parts = append(parts, fmt.Sprintf("the forced run at %s goes on %s", watt(a.ForcedW), a.ForcedEnds))
	}
	if a.Target {
		parts = append(parts, "the one-off target ("+a.TargetText+") stays in force")
	}
	switch {
	case a.Standing != "":
		parts = append(parts, fmt.Sprintf("the standing demand %q governs the load", a.Standing))
	case a.Governed:
		parts = append(parts, "no standing demand covers now, so the load is off")
	default:
		parts = append(parts, "no standing demand governs it, so it runs as the installation's own settings say")
	}
	return strings.Join(parts, "; ")
}
