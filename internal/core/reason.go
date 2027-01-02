package core

import (
	"fmt"
	"strings"
	"time"

	"github.com/Resident-X/solcharge/internal/core/plain"
	"github.com/Resident-X/solcharge/internal/core/protect"
)

// ProtectionHold is a declared protection that holds the load where the core would
// otherwise change it, and when it ends.
type ProtectionHold = protect.Hold

// reasons is the one table of plain words for a decision's binding constraint,
// keyed by binding and kind-independent: a reader of the decision needs no
// identifier of the code or the graph to follow it
// (DEF-BINDING-CONSTRAINT, REQ-LOSS-BY-CONSTRAINT-001.C1). A decision that a
// declared protection holds appends what holds it and when it ends
// ([reason]).
var reasons = map[Binding]string{
	BindingStale:               "A measurement it relies on is out of date. Nothing is started or raised.",
	BindingUnavailable:         "The load is not available, so it stays off.",
	BindingNoSustainedSurplus:  "Surplus has not lasted long enough, or its allowance is used up. The load is not started.",
	BindingLatest:              "There is not enough surplus for this load to draw more right now.",
	BindingScheduledRun:        "A scheduled forced run holds the load at its set power. It holds until its window or bound ends.",
	BindingNoDemand:            "No standing demand covers this time, so the load is off.",
	BindingHysteresis:          "Surplus is not far enough above the level to raise the load.",
	BindingMaximum:             "The load is at its full draw.",
	BindingUnconfirmed:         "The load has not yet confirmed its last change.",
	BindingHeadroom:            "The load draws less than it is offered. Its offer is held down.",
	BindingAwaitingLoadReading: "Waiting for the load's own measurement first.",
	BindingImportCap:           "Grid import is at or over a limit, so the load is held down.",
	BindingImportCut:           "The house was drawing from the grid, so this load was turned down.",
	BindingCycling:             "A household load is switching on and off. The load is held lower until that settles.",
	BindingRequest:             "A one-off request sets the load.",
	BindingProtection:          "The load is held as it is.",
	BindingAlternative:         "The load did not follow a reduction. Another way of reducing it is in use.",
	BindingLost:                "The load has not reported. It is left to its own fail-safe.",
	BindingFault:               "The load reports a fault, so it is stopped.",
	BindingFailSafe:            "The load's fail-safe is not confirmed. It is held at its lowest running level.",
	BindingGuaranteedDraw:      "Surplus serves another load's guaranteed draw first.",
	BindingHigherRank:          "Surplus serves a higher-ranked demand first.",
	BindingSharedRank:          "Surplus is shared with the other loads of its rank.",
	BindingGiveWay:             "A lower-ranked load has to give way first.",
	BindingOneChange:           "Another load is started or raised first.",
	BindingSiteHardLimit:       "The site's hard limit holds the load down.",
	BindingUncommissioned:      uncommissionedWords,
	BindingSelfStopped:         selfStoppedWords,
	BindingIdle:                satisfiedWords,
	BindingBattery:             "The battery is covering the site's draw. This demand is kept off it. The load draws only solar surplus until the battery stops discharging.",
}

// The words of a binding whose table words would not be true of a load in that
// state.
const (
	holdingFloorWords = "There is not enough surplus. This load waits at its lowest level before it is stopped."
	waitingRiseWords  = "Surplus has not lasted long enough to turn this load up."
	noRoomWords       = "This load is off: the site's hard limit leaves no room for it."
)

// stateWords makes the decision's binding and reason true of the load as it is
// commanded (REQ-LOSS-BY-CONSTRAINT-001.C1): a load at its most is not short
// of surplus, one drawing less than offered is held by its own draw, and a
// load that runs is not told it is not started.
func (cfg Config) stateWords(d *Decision, next State) {
	was := reasons[d.Binding]
	on := d.Command.W() > 0
	var words string
	switch {
	case d.Binding == BindingLatest && on && d.Command.W() >= cfg.CeilingW()-wattTolerance:
		d.Binding = BindingMaximum
	case d.Binding == BindingLatest && on && next.Control.Capped:
		d.Binding = BindingHeadroom
	case d.Binding == BindingNoSustainedSurplus && on && cfg.HeldAtFloor(next):
		words = holdingFloorWords
	case d.Binding == BindingNoSustainedSurplus && on:
		words = waitingRiseWords
	case d.Binding == BindingSiteHardLimit && !on && !d.Command.Keep():
		words = noRoomWords
	}
	if words == "" {
		words = reasons[d.Binding]
	}
	if rest, ok := strings.CutPrefix(d.Reason, was); ok {
		d.Reason = words + rest
	}
}

// holdWords is how each declared protection a [Hold] names reads in a reason.
var holdWords = map[string]string{
	protect.HoldMinOn:    "Its minimum on time has to pass before it is stopped.",
	protect.HoldMinOff:   "Its minimum off time has to pass before it is started.",
	protect.HoldMaxStops: "Its limit on stops allows another stop once an earlier one is out of its period.",
}

// holdNames name each declared protection in a sentence about it.
var holdNames = map[string]string{
	protect.HoldMinOn: "its minimum on time", protect.HoldMinOff: "its minimum off time", protect.HoldMaxStops: "its limit on stops",
}

// reason is the decision's reason in plain words: the table's words for its
// binding and, where a declared protection holds the load, which one and when
// it ends, whatever binding names the decision: stale data and a protection
// both hold it, so both are said (OBL-SAFETY-001.C15).
func reason(b Binding, h *ProtectionHold, zone *time.Location) string {
	s := reasons[b]
	if h == nil {
		return s
	}
	what := holdWords[h.What]
	when := fmt.Sprintf("This lasts until %s.", holdEnd(h.Ends, zone))
	if what != "" {
		when = what + " " + when
	}
	if b == BindingProtection {
		return "The device's protection holds the load as it is. " + when
	}
	return s + " The device's protection also holds the load as it is. " + when
}

// selfStopWords is what a reason says first of a load that stopped by itself
// and awaits its restart: that it stopped by itself, and when it is restarted,
// where the reason does not already say it by the protection that holds the
// start (REQ-SELF-STOPPED-LOAD-001.C3).
func selfStopWords(d Decision, zone *time.Location) string {
	s := "The load stopped by itself. "
	if d.Hold != nil && d.Binding == BindingProtection {
		return s // the protection's own words give when
	}
	return s + RestartWords(d, zone) + " "
}

// RestartWords says when a load that stopped by itself is restarted: no
// earlier than the time its protection and retry spacing allow, as soon as it
// may be where neither holds it, or not again once its resumes are spent.
func RestartWords(d Decision, zone *time.Location) string {
	when := ""
	if !d.RestartAt.IsZero() {
		when = holdEnd(d.RestartAt, zone)
	}
	return RestartWordsAt(d.RestartSpent, when)
}

// RestartWordsAt is [RestartWords] with the time written by the caller, empty
// where nothing holds the restart to a time.
func RestartWordsAt(spent bool, when string) string {
	switch {
	case spent:
		return "It is not restarted again."
	case when != "":
		return "It is restarted no earlier than " + when + "."
	}
	return "It is restarted as soon as it may be started."
}

// holdEnd is the time a protection ends, as a reason says it: in the site's
// zone (OBL-USABILITY-001.C1).
func holdEnd(ends time.Time, zone *time.Location) string {
	return plain.In(ends, zone).Format("15:04:05 MST on 2 Jan")
}

// pendingStopWords is what a reason adds, after the protection's own words,
// while a device protection delays a stop the household asked for and the
// load keeps running (REQ-HA-LOAD-PROGRESS-001.C5).
func pendingStopWords(h ProtectionHold, zone *time.Location) string {
	return " The stop asked for takes effect at " + holdEnd(h.Ends, zone) + "."
}

// BindingWords is the binding constraint in plain words, as a decision's reason
// says it.
func BindingWords(b Binding) string { return reasons[b] }
