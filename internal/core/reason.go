package core

import (
	"fmt"
	"time"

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
	BindingStale:               "A measurement the decision relies on is out of date, so nothing is started or raised.",
	BindingUnavailable:         "The load is not available, so it stays off.",
	BindingNoSustainedSurplus:  "Surplus has not lasted long enough, or the allowed time or grid draw without it is spent, so the load is not started or kept on.",
	BindingLatest:              "The newest site measurement does not leave enough surplus.",
	BindingScheduledRun:        "A scheduled forced run of the standing policy holds the load at its set power until its window or bound ends.",
	BindingNoDemand:            "No standing demand covers this time, so the load is off.",
	BindingHysteresis:          "Surplus is not far enough above the level to raise the load.",
	BindingMaximum:             "The load is at its full draw.",
	BindingUnconfirmed:         "The load's last change is not yet confirmed by its own measurement.",
	BindingHeadroom:            "The load has been drawing less than it is offered, so its offer is held down.",
	BindingAwaitingLoadReading: "Waiting for the load's own measurement before using the newest site measurement.",
	BindingImportCap:           "Grid import is at or over a limit, so the load is held down.",
	BindingImportCut:           "Grid import beyond what the load is entitled to, so the load is cut back.",
	BindingCycling:             "A household load is switching on and off, so the load is held below its earlier level until that settles.",
	BindingRequest:             "A one-off request sets the load.",
	BindingProtection:          "The load is held as it is.",
	BindingAlternative:         "The load did not follow a reduction, so another way of reducing it is in use.",
	BindingLost:                "The load has not reported, so it is left to its own fail-safe.",
	BindingFault:               "The load reports a fault, so it is stopped.",
	BindingFailSafe:            "The load's own fail-safe is not confirmed, so it is held at its lowest running level.",
	BindingGuaranteedDraw:      "Surplus serves another load's guaranteed draw first.",
	BindingHigherRank:          "Surplus serves a higher-ranked demand first.",
	BindingSharedRank:          "Surplus is shared with the other loads of its rank.",
	BindingGiveWay:             "A lower-ranked load has to give way first.",
	BindingOneChange:           "Another load is started or raised this step.",
	BindingBattery:             "The battery is covering the site's draw and this demand is kept off it, so the load draws only solar surplus until the battery stops discharging.",
}

// holdWords is how each declared protection a [Hold] names reads in a reason.
var holdWords = map[string]string{
	protect.HoldMinOn:    "its minimum on time, which has to pass before it is stopped",
	protect.HoldMinOff:   "its minimum off time, which has to pass before it is started",
	protect.HoldMaxStops: "its limit on stops, which allows another stop once an earlier one is out of its period",
}

// reason is the decision's reason in plain words: the table's words for its
// binding and, where a declared protection holds the load, which one and when
// it ends, whatever binding names the decision: stale data and a protection
// both hold it, so both are said (OBL-SAFETY-001.C15).
func reason(b Binding, h *ProtectionHold, now time.Time) string {
	s := reasons[b]
	if h == nil {
		return s
	}
	what := holdWords[h.What]
	if what == "" {
		what = "a protection of the device"
	}
	when := holdEnd(*h, now)
	if b == BindingProtection {
		return fmt.Sprintf("The device's protection holds the load as it is: %s, until %s.", what, when)
	}
	return fmt.Sprintf("%s The device's protection also holds the load as it is: %s, until %s.", s, what, when)
}

// holdEnd is the time a protection ends, as a reason says it.
func holdEnd(h ProtectionHold, now time.Time) string {
	return h.Ends.In(now.Location()).Format("15:04:05 MST on 2 Jan")
}

// pendingStopWords is what a reason adds, after the protection's own words,
// while a device protection delays a stop the household asked for and the
// load keeps running (REQ-HA-LOAD-PROGRESS-001.C5).
func pendingStopWords(h ProtectionHold, now time.Time) string {
	return " The stop asked for takes effect when the protection ends, at " + holdEnd(h, now) + "."
}

// BindingWords is the binding constraint in plain words, as a decision's reason
// says it.
func BindingWords(b Binding) string { return reasons[b] }
