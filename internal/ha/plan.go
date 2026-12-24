package ha

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/plain"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/loop"
)

// missedDeadlineWords is what happens to a deadline demand still short of its
// target at its deadline, said wherever one is presented
// (DEC-MISSED-DEADLINE-STAYS-URGENT, JRN-SET-POLICY-001.C7). A preview's own
// sentence leaves it out, as it changes nothing the person is choosing; it
// stays in the preview's detail (OBL-USABILITY-001.C1).
const missedDeadlineWords = "If short at its deadline, it keeps drawing, from the grid if needed. It stops when its target is reached or its window or session ends."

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

// deadlineAt is a deadline as a person says it: "the 07:00 deadline", with its
// day after it when that is not today's ("the 07:00 deadline on Sun 20 Dec").
func deadlineAt(owner string, t, now time.Time) string {
	s := owner + " " + t.In(now.Location()).Format("15:04") + " deadline"
	if day := at(t, now); len(day) > 5 {
		s += day[5:]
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

// gridWords is the demand's grid allowance in short sentences, one fact each
// (OBL-USABILITY-001.C1).
func gridWords(e demand.Entry) string {
	switch {
	case e.Kind == demand.KindRun:
		return "Held at its set power whatever the surplus."
	case e.HasDeadline && e.MinW > 0:
		return fmt.Sprintf("At least %s from the grid as needed. From its latest start, the most it can draw.", watt(e.MinW))
	case e.HasDeadline:
		return "Surplus only until its latest start. Then the grid as needed to reach its target by its deadline."
	case e.MinW > 0:
		return fmt.Sprintf("At least %s from the grid as needed. Surplus above it.", watt(e.MinW))
	}
	return "Surplus only, never the grid."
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
		switch {
		case t.OutcomeMet:
			v.Verdict = "met"
		case t.OutcomeStopped:
			v.Verdict = "stopped"
		default:
			v.Verdict = "missed"
		}
	}
	return v
}

// todayWords says what the demand does today and, where it is judged, its
// verdict, in short sentences of one fact each (OBL-USABILITY-001.C1).
func todayWords(t loop.TodayDemand, now time.Time) (words, verdict string) {
	e := t.Entry
	if !t.Applies {
		return "Does not apply today.", ""
	}
	if t.Held {
		return heldSays(t.Hold, t.Limit, false, t.End, now), ""
	}
	if e.Kind == demand.KindRun {
		return runWords(t, now), ""
	}
	if t.State == loop.TodayEnded {
		if t.HasOutcome {
			return t.OutcomeWords, ""
		}
		return fmt.Sprintf("Ended at %s.", at(t.End, now)), ""
	}
	window := fmt.Sprintf("from %s until %s", at(t.Start, now), at(t.End, now))
	switch {
	case t.Reached:
		return "Target reached.", "met"
	case t.DependsOnSurplus:
		return fmt.Sprintf("May run %s. Whether it is met depends on surplus.", window), ""
	case t.AtLeast:
		return fmt.Sprintf("Runs at least %s %s. It has no target to judge.", watt(e.MinW), window), ""
	case !t.HasVerdict:
		return "", ""
	}
	var by, grid string
	if !t.Deadline.IsZero() {
		by = deadlineAt("its", t.Deadline, now)
		switch {
		case t.NeedsGrid:
			grid = fmt.Sprintf("Needs grid from %s.", at(t.RunFrom, now))
		default:
			grid = fmt.Sprintf("No grid needed now. Grid from %s if still short.", at(t.GridFrom, now))
		}
	} else {
		by = fmt.Sprintf("the end of its window at %s", at(t.End, now))
	}
	switch {
	case t.NotYetKnown:
		return plain.Sentences("Not yet known if it will be done by "+by, grid), loop.ExpectedNotYetKnown
	case t.Met:
		return plain.Sentences(fmt.Sprintf("Runs from %s", at(t.RunFrom, now)), fmt.Sprintf("%s expected by %s", kwh(e.TargetWh), at(t.Expected, now)),
			"In time for "+by, grid), "met"
	case t.Expected.IsZero():
		return plain.Sentences("Will miss "+by, "Its target is not expected to be reached", grid), "expected to miss"
	}
	return plain.Sentences("Will miss "+by, fmt.Sprintf("%s expected by %s", kwh(e.TargetWh), at(t.Expected, now)), grid), "expected to miss"
}

// runWords says what a scheduled forced run does today. A bounded run reads by
// when it is expected to stop, as ran once its bound is met, and by the limit
// as set once its window has ended, since nothing records when it stopped
// (JRN-SET-POLICY-001.C6); an unbounded run reads its window's end.
func runWords(t loop.TodayDemand, now time.Time) string {
	e := t.Entry
	p := watt(e.PowerW)
	var limit string
	switch e.Bound {
	case demand.BoundDuration:
		limit = span(e.Duration)
	case demand.BoundEnergy:
		limit = kwh(e.EnergyWh)
	}
	if t.State == loop.TodayEnded {
		if limit == "" {
			return fmt.Sprintf("Ran at %s until %s.", p, at(t.End, now))
		}
		return fmt.Sprintf("Free power %s, limited to %s, between %s and %s.", p, limit, at(t.Start, now), at(t.End, now))
	}
	if t.BoundMet {
		if e.Bound == demand.BoundDuration {
			return fmt.Sprintf("Ran at %s for %s.", p, limit)
		}
		return fmt.Sprintf("Ran at %s until %s was drawn.", p, limit)
	}
	end := at(t.End, now)
	if t.Limit.Holds() {
		return heldRunWords(t, limit, now)
	}
	switch {
	case t.StopUnknown:
		end = fmt.Sprintf("%s is drawn or %s", limit, end)
	case !t.StopExpected.IsZero():
		end = at(t.StopExpected, now)
	}
	if t.State == loop.TodayActive {
		return fmt.Sprintf("Runs at %s until %s.", p, end)
	}
	return fmt.Sprintf("Runs at %s from %s until %s.", p, at(t.Start, now), end)
}

// heldRunWords says what a scheduled forced run in force does while a limit
// holds it below its power: the status's own sentence, then when it ends, by
// the energy and the window's end where an energy bound's end cannot be
// reckoned, as when it is off (REQ-LIMITED-FORCED-RUN-002.C1). A duration
// bound counts only time the load draws, so an off run's end moves and is
// said by the bound and the window's end.
func heldRunWords(t loop.TodayDemand, limit string, now time.Time) string {
	end, off := at(t.End, now), !(t.Limit.LevelW > 0)
	switch {
	case off && t.Entry.Bound == demand.BoundDuration:
		return fmt.Sprintf("%s It is due to end when it has run for %s or at %s.", t.Limit.Words(), limit, end)
	case !t.StopUnknown && !t.StopExpected.IsZero():
		end = at(t.StopExpected, now)
	case t.StopUnknown && off:
		return fmt.Sprintf("%s It is due to end when %s is drawn or at %s.", t.Limit.Words(), limit, end)
	case t.StopUnknown:
		end = fmt.Sprintf("%s is drawn or %s", limit, end)
	}
	if off {
		return fmt.Sprintf("%s It is due to end at %s.", t.Limit.Words(), end)
	}
	return fmt.Sprintf("%s It runs until %s.", t.Limit.Words(), end)
}

// noJudged is the plan's one line when no demand is judged today.
const noJudged = "no demand to judge today"

// planSummary is the one line the entity's state shows: how many of the
// demands judged today are expected to miss.
func planSummary(today []loop.TodayDemand) string {
	judged, miss, unknown := 0, 0, 0
	for _, t := range today {
		if t.Applies && t.State != loop.TodayEnded && t.HasVerdict {
			switch {
			case t.NotYetKnown:
				unknown++ // neither off track nor on track
			case !t.Met:
				judged++
				miss++
			default:
				judged++
			}
		}
	}
	var base string
	switch {
	case judged == 0 && unknown == 0:
		return noJudged
	case judged == 0:
	case miss == 0:
		base = fmt.Sprintf("none of %d expected to miss", judged)
	default:
		base = fmt.Sprintf("%d of %d expected to miss", miss, judged)
	}
	switch {
	case unknown == 0:
		return base
	case base == "":
		return fmt.Sprintf("finish of %d not yet known", unknown)
	}
	return fmt.Sprintf("%s, finish of %d not yet known", base, unknown)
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
	if d.Summary == noJudged {
		return "This is what the standing policy would do today.", map[string]any{"today": d}
	}
	return "With this standing policy, " + d.Summary + " today.", map[string]any{"today": d}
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
	// PowerW is the level a forced run is expected to run at, in whole watts,
	// zero where it does not run; absent for every other request.
	PowerW    *float64 `json:"power_w,omitempty"`
	LimitedBy string   `json:"limited_by,omitempty"`
	HeldBy    string   `json:"held_by,omitempty"`
	Until     string   `json:"until,omitempty"`
	EnergyKW  float64  `json:"energy_kwh,omitempty"`
	After     string   `json:"after,omitempty"`
	IfMissed  string   `json:"if_deadline_missed,omitempty"`
}

// expectation is a request preview in a plain sentence and the expected
// detail.
func (i *Intake) expectation(p loop.RequestPreview) (string, any) { return previewWords(p) }

// previewWords is a request preview in short sentences of one fact each:
// the outcome first, then what is expected, then what the person must act
// on, with no rule the person is not choosing (OBL-USABILITY-001.C1).
func previewWords(p loop.RequestPreview) (string, any) {
	stamp := func(t time.Time) string { return t.Format(time.RFC3339) }
	yes := func(b bool) *bool { return &b }
	now := p.Now
	kind := p.Kind.Words()
	d := detail{}
	switch {
	case p.NoChange && p.Withdrawn:
		d.Outcome = "no change"
		return fmt.Sprintf("No %s is in force to withdraw. Nothing would change.", kind), d
	case p.NoChange:
		d.Outcome = "no change"
		return fmt.Sprintf("No change. The same %s is already in force.", kind), d
	case p.Withdrawn:
		d.Outcome = "withdrawn"
		d.After = afterWords(p.After)
		h, by := p.After.ForcedHold, p.After.ForcedLimit.By
		if !h.Holds() {
			h, by = p.After.Held, p.After.HeldLimit.By
		}
		if h.Holds() || p.After.HeldLimit.Holds() {
			level := math.Round(h.LevelW)
			d.Outcome, d.PowerW, d.LimitedBy = outcomeAt(level), &level, by
			if h.Holds() {
				d.HeldBy = h.Reason()
			}
			if h.Lost && p.After.Off {
				d.Outcome = "does not reach the load"
			}
		}
		return fmt.Sprintf("Withdraws the %s. %s", kind, d.After), d
	case p.Kind == request.Stop:
		return stopWords(p, d)
	case p.Kind == request.Forced:
		return forcedWords(p, d)
	}
	d.TargetKW = p.TargetWh / 1000
	if !p.Expected.IsZero() {
		d.Reaches = stamp(p.Expected)
	}
	switch {
	case p.Reached:
		d.Outcome = "reached"
		return fmt.Sprintf("Target of %s already reached.", kwh(p.TargetWh)), d
	case p.Hold.Holds() || p.Limit.Holds():
		level := math.Round(p.Hold.LevelW)
		d.Outcome, d.PowerW, d.LimitedBy = outcomeAt(level), &level, p.Limit.By
		if p.Hold.Holds() {
			d.HeldBy = p.Hold.Reason()
		}
		if !p.Deadline.IsZero() {
			d.Deadline = stamp(p.Deadline)
		}
		return heldSays(p.Hold, p.Limit, p.EndsWithSession, time.Time{}, now), d
	case p.Deadline.IsZero() && p.CannotDeliver:
		d.Outcome = "not expected"
		return fmt.Sprintf("Target of %s not expected. The load can deliver nothing.", kwh(p.TargetWh)), d
	case p.Deadline.IsZero():
		d.Outcome = "expected"
		return fmt.Sprintf("%s expected by %s.", kwh(p.TargetWh), at(p.Expected, now)), d
	}
	d.Deadline, d.GridNow, d.IfMissed = stamp(p.Deadline), yes(p.NeedsGrid), missedDeadlineWords
	if !p.NotYetKnown {
		d.Met = yes(p.Met)
	}
	if !p.NeedsGrid {
		d.GridFrom = stamp(p.GridFrom)
	}
	deadline := deadlineAt("the", p.Deadline, now)
	if p.NotYetKnown {
		d.Outcome = loop.ExpectedNotYetKnown
		grid := "Needs grid import now."
		if !p.NeedsGrid {
			grid = fmt.Sprintf("Grid import from %s if still short.", at(p.GridFrom, now))
		}
		return fmt.Sprintf("Not yet known if it will be done by %s. %s", deadline, grid), d
	}
	if p.Met {
		// A met target says whether meeting it needs grid import, in the words
		// today's plan uses: none now and from when while the latest start is
		// ahead, needed now once it has passed (JRN-SESSION-TARGET-001.C5,
		// OBL-USABILITY-001.C1).
		d.Outcome = "met"
		grid := "Needs grid import now."
		if !p.NeedsGrid {
			grid = fmt.Sprintf("No grid needed now. Grid from %s if still short.", at(p.GridFrom, now))
		}
		return fmt.Sprintf("Will meet %s. %s expected by %s. %s", deadline, kwh(p.TargetWh), at(p.Expected, now), grid), d
	}
	d.Outcome = "expected to miss"
	expect := fmt.Sprintf("%s not expected.", kwh(p.TargetWh))
	if !p.CannotDeliver {
		expect = fmt.Sprintf("%s expected by %s.", kwh(p.TargetWh), at(p.Expected, now))
	}
	grid := "Needs grid import now."
	if !p.NeedsGrid {
		grid = fmt.Sprintf("Grid import from %s if still short.", at(p.GridFrom, now))
	}
	return fmt.Sprintf("Will miss %s. %s %s", deadline, expect, grid), d
}

// forcedWords is a forced run's preview: the level it is expected to run at
// and its end, then, where a limit holds it, which one and whether room
// returning changes it (OBL-USABILITY-001.C2, .C3).
func forcedWords(p loop.RequestPreview, d detail) (string, detail) {
	level := p.PowerW
	if p.Limit.Holds() {
		level, d.LimitedBy = p.Limit.LevelW, p.Limit.By
	}
	if p.Hold.Holds() {
		level, d.HeldBy, d.LimitedBy = p.Hold.LevelW, p.Hold.Reason(), p.Limit.By
	}
	level = math.Round(level)
	d.Outcome, d.PowerW, d.EnergyKW = outcomeAt(level), &level, p.EnergyWh/1000
	if !p.Until.IsZero() {
		d.Until = p.Until.Format(time.RFC3339)
	}
	if p.Hold.Stopping {
		words := fmt.Sprintf("Runs at %s, then stops no earlier than %s. %s", watt(level), notBefore(p.Hold.Outlook().NotBefore, p.Now), d.HeldBy)
		if why := p.Hold.ProtectionWords(); why != d.HeldBy {
			words = sentences(words, why, holdClears(p.Hold, p.EndsWithSession, p.Until, p.Now))
		}
		if p.Limit.Holds() {
			words += fmt.Sprintf(" %s leaves no room for it.", capitalised(p.Limit.By))
		}
		return words, d
	}
	if !(level > 0) && p.Hold.Holds() {
		not := "Does not run now."
		if p.Hold.Lost {
			not = "The run does not go ahead now."
		}
		return sentences(not, d.HeldBy, holdClears(p.Hold, p.EndsWithSession, p.Until, p.Now)), d
	}
	if p.Limit.Holds() && !(level > 0) {
		return noRoomSays(p.Hold, p.Limit, p.Until, p.Now), d
	}
	words := "Runs at " + watt(level)
	switch {
	case !p.Until.IsZero() && p.EnergyWh > 0:
		words = fmt.Sprintf("%s until %s or until %s is delivered, whichever is first.", words, at(p.Until, p.Now), kwh(p.EnergyWh))
	case !p.Until.IsZero():
		words = fmt.Sprintf("%s for %s, until %s.", words, span(p.Until.Sub(p.Now)), at(p.Until, p.Now))
	default:
		words = fmt.Sprintf("%s until %s is delivered.", words, kwh(p.EnergyWh))
	}
	switch {
	case p.Hold.Holds():
		words = sentences(words, d.HeldBy, holdClears(p.Hold, p.EndsWithSession, p.Until, p.Now))
	case p.Limit.Holds():
		words += fmt.Sprintf(" %s holds it below %s.", capitalised(p.Limit.By), watt(math.Round(p.PowerW)))
		if !p.OwnMaximum {
			words += " It goes up as room returns."
		}
	}
	return words, d
}

// outcomeAt is a forced run's outcome at the level.
func outcomeAt(level float64) string {
	if level > 0 {
		return "runs"
	}
	return "does not run"
}

// sentences joins the sentences there are.
func sentences(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" }), " ")
}

// notBefore is a time nothing happens before, as a preview writes a time:
// rounded up to the minute, so it never names one before the hold ends.
func notBefore(t, now time.Time) string { return at(t.Add(time.Minute-1).Truncate(time.Minute), now) }

// stopWords is a stop's preview: that it stops now, or what keeps it from
// that (OBL-USABILITY-001.C3).
func stopWords(p loop.RequestPreview, d detail) (string, any) {
	h := p.Hold
	switch {
	case h.Lost:
		level := 0.0
		d.Outcome, d.PowerW, d.HeldBy = "does not reach the load", &level, h.Reason()
		return sentences("The stop does not reach the load now.", d.HeldBy, stopsOnReport(h, p.Now)), d
	case h.Stopping:
		level := math.Round(h.LevelW)
		d.Outcome, d.PowerW, d.HeldBy = "stops later", &level, h.ProtectionWords()
		return sentences(fmt.Sprintf("Stops no earlier than %s.", notBefore(h.Outlook().NotBefore, p.Now)),
			fmt.Sprintf("Runs at %s until then.", watt(level)), d.HeldBy), d
	}
	d.Outcome = "stops now"
	return "Stops now.", d
}

// heldSays is what a load that will not do what is asked draws, why, and when
// it may start or stop: by the hold, or with none by the limit that leaves it
// no room.
func heldSays(h core.ForcedHold, lim core.ForcedLimit, endsWithSession bool, until, now time.Time) string {
	switch {
	case !h.Holds():
		return noRoomSays(h, lim, until, now)
	case h.Stopping && !h.Lost:
		parts := []string{fmt.Sprintf("Stops no earlier than %s.", notBefore(h.Outlook().NotBefore, now)),
			fmt.Sprintf("Runs at %s until then.", watt(math.Round(h.LevelW))), h.ProtectionWords()}
		if h.Reason() != h.ProtectionWords() {
			parts = append(parts, h.Reason(), holdClears(h, endsWithSession, until, now))
		}
		return sentences(parts...)
	}
	level := "Does not run now."
	switch {
	case h.Lost:
		level = "Does not go ahead now."
	case h.LevelW > 0:
		level = fmt.Sprintf("Runs at %s now.", watt(math.Round(h.LevelW)))
	}
	return sentences(level, h.Reason(), holdClears(h, endsWithSession, until, now))
}

// holdClears says when a held load may start or rise, before its end, and for
// a faulted or unavailable load before the session the run lapses with ends,
// promising no level. It takes every time and condition from the hold's
// outlook, never from one hold, and promises a start only where nothing it
// knows of would still hold the load once what the promise names has passed
// (DEC-PREVIEW-START-PROMISE-FROM-EVERY-HOLD, OBL-USABILITY-001.C3).
func holdClears(h core.ForcedHold, endsWithSession bool, until, now time.Time) string {
	o := h.Outlook()
	has := func(c core.Clearing) bool { return slices.Contains(o.Clears, c) }
	var before []string
	if !until.IsZero() {
		before = append(before, at(until, now))
	}
	if endsWithSession && (h.Fault || h.Unavailable) {
		before = append(before, "its session ends")
	}
	within := func(s string) string {
		if len(before) > 0 {
			s += ", if that is before " + strings.Join(before, " and before ")
		}
		return s + "."
	}
	// A stop's own end is said in its words; only a later time is added.
	timed := !h.Stopping && !o.NotBefore.IsZero() &&
		(!has(core.ClearsOnStopEnd) || h.StopEndsAt.IsZero() || o.NotBefore.After(h.StopEndsAt))
	once, lasts := returning(h, o), outlasting(o, timed, now)
	// The named hold's reason is said already.
	added := slices.DeleteFunc(slices.Clone(lasts), func(s string) bool { return s == o.Reason })
	switch {
	case has(core.ClearsOnStopEnd):
		stop := ""
		if h.StopEnds != "" {
			stop = plain.Sentence("it holds " + h.StopEnds)
		}
		// Where another hold is named, the stop is said by name too.
		if said := (core.ForcedHold{Stopped: true}).Reason(); o.Reason != said {
			stop = sentences(said, stop)
		}
		return sentences(append([]string{stop}, added...)...)
	// A hold with no end removes the promise altogether.
	case o.Never || len(lasts) > 1 || len(lasts) == 1 && (len(once) > 0 || h.Unentitled):
		return sentences(added...)
	case timed && has(core.ClearsOnRestart):
		return within(strings.TrimSuffix(lasts[0], "."))
	case timed:
		return within("It starts no earlier than " + notBefore(o.NotBefore, now))
	case h.Unentitled:
		return sentences(within("It starts if surplus or its demand calls for it"),
			"It is raised no higher than its lowest level until the fail-safe is confirmed.")
	case has(core.ClearsOnDemand):
		if len(before) > 0 {
			return "It starts if the load asks for more before " + before[0] + "."
		}
		return "It starts if the load asks for more."
	}
	does := "starts"
	if h.LevelW > 0 {
		does = "goes up"
	}
	return within(fmt.Sprintf("It %s once %s", does, strings.Join(once, " and ")))
}

// returning are the conditions whose clearing would let a held load start or
// rise. Confirming the fail-safe starts no load that is off.
func returning(h core.ForcedHold, o core.Outlook) []string {
	var once []string
	for _, c := range o.Clears {
		ends := map[core.Clearing]string{
			core.ClearsOnReport:      "the load reports again",
			core.ClearsOnFaultGone:   "the fault clears",
			core.ClearsOnAvailable:   "the load is available",
			core.ClearsOnCheckEnd:    "the commissioning check has ended",
			core.ClearsOnMeasurement: "the measurement is current again",
			core.ClearsOnFailSafe:    "the fail-safe is confirmed",
			core.ClearsOnRoom:        "room returns",
		}[c]
		if ends != "" && (c != core.ClearsOnFailSafe || h.LevelW > 0) {
			once = append(once, ends)
		}
	}
	return once
}

// outlasting is what lasts beyond any returning condition, each in its own
// sentence; timed says a not-before time is to be said.
func outlasting(o core.Outlook, timed bool, now time.Time) []string {
	has := func(c core.Clearing) bool { return slices.Contains(o.Clears, c) }
	var lasts []string
	if has(core.ClearsOnPass) {
		lasts = append(lasts, core.ForcedHold{Uncommissioned: true}.Reason())
	}
	switch {
	case has(core.ClearsOnNoRestart):
		lasts = append(lasts, core.RestartWordsAt(true, ""))
	case !timed:
	case has(core.ClearsOnRestart):
		lasts = append(lasts, core.RestartWordsAt(false, notBefore(o.NotBefore, now)))
	default:
		lasts = append(lasts, notStarted(o.NotBefore, now))
	}
	if has(core.ClearsOnDemand) {
		lasts = append(lasts, core.ForcedHold{Satisfied: true}.Reason())
	}
	return lasts
}

// notStarted says the time a load is not started before.
func notStarted(t, now time.Time) string {
	return fmt.Sprintf("It is not started before %s.", notBefore(t, now))
}

// noRoomSays is that a limit leaves the load no room, and when it may then
// start: when room returns, unless a timed hold outlasts that
// (DEC-PREVIEW-START-PROMISE-FROM-EVERY-HOLD).
func noRoomSays(h core.ForcedHold, lim core.ForcedLimit, until, now time.Time) string {
	starts := "It starts when room returns."
	switch o := h.Outlook(); {
	case !o.NotBefore.IsZero():
		starts = notStarted(o.NotBefore, now)
	case !until.IsZero():
		starts = fmt.Sprintf("It starts if room returns before %s.", at(until, now))
	}
	return fmt.Sprintf("Does not run now. %s leaves no room for it. %s", capitalised(lim.By), starts)
}

// stopsOnReport says when a stop or off command that does not reach a lost load
// now takes effect.
func stopsOnReport(h core.ForcedHold, now time.Time) string {
	if o := h.Outlook(); h.Stopping && !o.NotBefore.IsZero() {
		return fmt.Sprintf("It stops once the load reports again, no earlier than %s.", notBefore(o.NotBefore, now))
	}
	return "It stops once the load reports again."
}

// capitalised is s opening a sentence.
func capitalised(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

// span is a duration as a person says it: "45 min", "2 h", "1 h 30 min".
func span(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)
	switch {
	case m < 60:
		return fmt.Sprintf("%d min", m)
	case m%60 == 0:
		return fmt.Sprintf("%d h", m/60)
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

// afterWords says what the load does once a withdrawal has taken effect, one
// sentence each: a forced run that remains, which goes on whatever the standing
// demands say, or else the one-off target that remains and what then governs.
func afterWords(a loop.After) string {
	var parts []string
	if a.Stop {
		parts = append(parts, "The one-off stop still holds the load off.")
	}
	if a.Forced {
		parts = append(parts, fmt.Sprintf("The forced run at %s goes on %s.", watt(a.ForcedW), a.ForcedEnds))
		switch l := a.ForcedLimit; {
		case a.ForcedHold.Stopping:
			parts = append(parts, heldSays(a.ForcedHold, l, a.EndsWithSession, a.Until, a.Now))
		case a.ForcedHold.Holds():
			parts = append(parts, heldWords("It", a))
		case !l.Holds():
		case l.LevelW > 0:
			parts = append(parts, fmt.Sprintf("It is limited to %s by %s.", watt(math.Round(l.LevelW)), l.By))
		default:
			parts = append(parts, fmt.Sprintf("It is not running. %s leaves no room for it.", capitalised(l.By)))
			if t := a.ForcedHold.Outlook().NotBefore; !t.IsZero() {
				parts = append(parts, notStarted(t, a.Now))
			}
		}
		return strings.Join(parts, " ")
	}
	// A lost load that is meant to be off is not known to be.
	off := "The load is off."
	if a.Off && a.Held.Lost {
		off = "The load is to be off."
	}
	switch {
	case a.TargetReached:
		parts = append(parts, plain.Sentence(a.TargetText+" has been reached"))
	case a.Target:
		parts = append(parts, plain.Sentence(a.TargetText+" stays in force"))
	}
	switch {
	case a.Standing != "":
		parts = append(parts, fmt.Sprintf("The standing demand %q then governs the load.", a.Standing))
	case a.TargetReached:
		parts = append(parts, off)
	case a.Target:
		// Served as the load's own demand: the load is not off.
	case a.AllReached:
		parts = append(parts, "Every standing demand in its window has reached its target or bound. "+off)
	case a.Governed:
		parts = append(parts, "No standing demand covers now. "+off)
	default:
		parts = append(parts, "No standing demand governs it. It runs as the installation's own settings say.")
	}
	if a.Scheduled && a.ForcedHold.Holds() {
		parts = append(parts, heldWords("Its forced run", a))
	}
	switch h := a.Held; {
	case h.Stopping && !h.Lost:
		parts = append(parts, sentences(fmt.Sprintf("The load stops no earlier than %s.", notBefore(h.Outlook().NotBefore, a.Now)),
			fmt.Sprintf("Runs at %s until then.", watt(math.Round(h.LevelW))), h.ProtectionWords()))
	case h.Lost && a.Off:
		what := "The off command"
		if a.Stop {
			what = "The stop"
		}
		parts = append(parts, sentences(what+" does not reach the load now.", h.Reason(), stopsOnReport(h, a.Now)))
	case h.Holds() || a.HeldLimit.Holds():
		parts = append(parts, heldSays(h, a.HeldLimit, a.EndsWithSession, time.Time{}, a.Now))
	}
	return strings.Join(parts, " ")
}

// heldWords says what a held run that remains after a withdrawal draws, why,
// and when it starts or rises.
func heldWords(it string, a loop.After) string {
	level := it + " does not run now."
	switch {
	case a.ForcedHold.Lost:
		level = it + " does not go ahead now."
	case a.ForcedHold.LevelW > 0:
		level = fmt.Sprintf("%s is held at %s.", it, watt(math.Round(a.ForcedHold.LevelW)))
	}
	return sentences(level, a.ForcedHold.Reason(), holdClears(a.ForcedHold, a.EndsWithSession, a.Until, a.Now))
}
