package loop

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/Resident-X/solcharge/internal/load"
)

// AlertKind is the kind of condition an alert reports. Together with the load
// or site it concerns it identifies one alert (REQ-HA-ALERTS-001.C1).
type AlertKind string

// The kinds of alert: the closed set of conditions the requirements oblige the
// system to report to the site owner (REQ-HA-ALERTS-001.C1).
const (
	AlertFault               AlertKind = "fault"
	AlertUnreadable          AlertKind = "unreadable"
	AlertMissingCapability   AlertKind = "missing-capability"
	AlertFailSafeUnconfirmed AlertKind = "fail-safe-unconfirmed"
	AlertNotResponding       AlertKind = "not-responding"
	AlertUncommissioned      AlertKind = "uncommissioned"
	AlertDeadline            AlertKind = "deadline-miss"
	AlertStaleSite           AlertKind = "stale-site"
	AlertStateFile           AlertKind = "state-file"
	AlertStall               AlertKind = "stall"
	AlertKeptPolicy          AlertKind = "kept-policy"
)

// Alert is one alert: a condition the site owner is told of, against the load
// or the site it concerns, in plain words.
type Alert struct {
	// Load is the load the alert concerns; empty for an alert of the site.
	Load string
	Kind AlertKind
	// Words is the cause in plain words; it is updated in place while the
	// alert holds.
	Words string
	// Raised is when the condition was detected, and Cleared when its cause
	// ended; Cleared is zero while the alert is active. Both are in the site's
	// zone.
	Raised, Cleared time.Time
}

// Alerts is the loop's alert record as the publisher reads it on its own tick:
// the site's active alerts and the history of every cleared alert, newest
// first (REQ-HA-ALERTS-001.C2, .C3).
type Alerts struct {
	Site    []Alert
	History []Alert
}

// alertBook is the loop's alert record. Its own lock is held only for the
// instant of a change or a read, never while deciding, so the publisher's tick
// never waits on a decision (OBL-SAFETY-001.C11).
type alertBook struct {
	mu      sync.Mutex
	max     int
	active  []Alert // in the order raised
	history []Alert // newest first
}

func sameAlert(a Alert, load string, kind AlertKind) bool { return a.Load == load && a.Kind == kind }

// raise raises the alert, or, when it already holds, updates its words in
// place: a cause that persists is one alert (REQ-HA-ALERTS-001.C2).
func (b *alertBook) raise(now time.Time, load string, kind AlertKind, words string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.active {
		if sameAlert(b.active[i], load, kind) {
			b.active[i].Words = words
			return
		}
	}
	b.active = append(b.active, Alert{Load: load, Kind: kind, Words: words, Raised: now})
}

// clear moves the alert, if it is active, to the history, dropping the oldest
// entry when the history is at its bound (REQ-HA-ALERTS-001.C3).
func (b *alertBook) clear(now time.Time, load string, kind AlertKind) {
	b.mu.Lock()
	defer b.mu.Unlock()
	i := slices.IndexFunc(b.active, func(a Alert) bool { return sameAlert(a, load, kind) })
	if i < 0 {
		return
	}
	a := b.active[i]
	a.Cleared = now
	b.active = slices.Delete(b.active, i, i+1)
	b.history = slices.Insert(b.history, 0, a)
	if len(b.history) > b.max {
		b.history = b.history[:max(b.max, 0)]
	}
}

// settle raises each alert of the load (or of the site, for an empty load)
// that holds and clears each of the given kinds that does not.
func (b *alertBook) settle(now time.Time, load string, judged []AlertKind, holds map[AlertKind]string) {
	for _, k := range judged {
		if w, ok := holds[k]; ok {
			b.raise(now, load, k, w)
		} else {
			b.clear(now, load, k)
		}
	}
}

// of is the active alerts of the load, in the order raised, in the zone.
func (b *alertBook) of(load string, zone *time.Location) []Alert {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Alert
	for _, a := range b.active {
		if a.Load == load {
			out = append(out, localAlert(a, zone))
		}
	}
	return out
}

func (b *alertBook) view(zone *time.Location) Alerts {
	out := Alerts{Site: b.of("", zone)}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, a := range b.history {
		out.History = append(out.History, localAlert(a, zone))
	}
	return out
}

func localAlert(a Alert, zone *time.Location) Alert {
	if zone != nil {
		a.Raised, a.Cleared = a.Raised.In(zone), a.Cleared.In(zone)
	}
	return a
}

// Alerts is the loop's alert record now: the site's active alerts and the
// history of cleared ones. The publisher reads it on its own tick, since a
// stall in deciding arises with no decision to observe
// (REQ-HA-ALERTS-001.C1).
func (l *Loop) Alerts() Alerts { return l.alerts.view(l.o.Loads.Zone()) }

// loadJudged are the kinds of alert a decision judges of a load.
var loadJudged = []AlertKind{AlertFault, AlertUnreadable, AlertMissingCapability, AlertFailSafeUnconfirmed,
	AlertNotResponding, AlertUncommissioned, AlertDeadline}

// judgeable is whether the decision can judge the causes of a load's alerts: it
// has a report, no commissioning check commands it, and it is not lost. For a
// load it cannot judge every load-scoped alert holds as it is, neither raised
// nor cleared from absent data; a lost link is not itself an alert
// (REQ-HA-ALERTS-001.C2).
func judgeable(p pending, hasReport bool) bool {
	return hasReport && !p.claimed && !p.d.Conditions.Lost
}

// settleAlerts raises and clears, at the decision, the alerts of each load and
// of the site from the conditions the decision found. A load the decision cannot
// judge keeps all its alerts as they are (REQ-HA-ALERTS-001.C2). The caller
// holds mu.
func (l *Loop) settleAlerts(snap load.Snapshot, ps []pending, now time.Time) {
	if len(ps) == 0 {
		return
	}
	for _, p := range ps {
		r, ok := snap.Report(p.name)
		if !judgeable(p, ok) {
			continue
		}
		judged := loadJudged
		holds := map[AlertKind]string{}
		for _, c := range r.Conditions {
			switch c.Kind {
			case load.Unreadable, load.MissingValue:
				holds[AlertUnreadable] = fmt.Sprintf("%s cannot be read: %s; no command is sent to it until it can", p.name, c.Cause)
			case load.MissingCapability:
				holds[AlertMissingCapability] = fmt.Sprintf("%s lacks a capability its device type relies on: %s; no command is sent to it until its link is established again", p.name, c.Cause)
			case load.FailSafeUnconfirmed:
				holds[AlertFailSafeUnconfirmed] = failSafeWords(p.name, c.Cause)
			}
		}
		if _, ok := holds[AlertFailSafeUnconfirmed]; !ok && p.d.Conditions.FailSafeUnconfirmed {
			holds[AlertFailSafeUnconfirmed] = failSafeWords(p.name, "")
		}
		if p.d.Conditions.Fault {
			holds[AlertFault] = p.name + " reports a fault"
		}
		if p.d.Conditions.NotResponding {
			holds[AlertNotResponding] = p.name + " should be drawing but is not responding to its commands"
		}
		if l.uncomm[p.name] {
			holds[AlertUncommissioned] = fmt.Sprintf("%s is not commissioned: it is neither started nor raised until it is; run: solcharge commission %s %s", p.name, l.o.ConfigFile, p.name)
		}
		if pr := l.progress[p.name]; pr.WillMiss && !pr.Deadline.IsZero() {
			holds[AlertDeadline] = fmt.Sprintf("%s will miss its deadline of %s: its target is not expected by then", p.name, pr.Deadline.Format("2006-01-02 15:04"))
		}
		l.alerts.settle(now, p.name, judged, holds)
	}
	// The site's alert is judged from the first load's inputs, which carry the
	// site's measurements; with no loads there is nothing to decide, so none is
	// judged (the site's measurements matter only to what is offered to loads).
	holds := map[AlertKind]string{}
	if !ps[0].cfg.Site.Fresh(ps[0].in.Site, now) {
		holds[AlertStaleSite] = "the site's measurements are stale: no surplus is offered, so no load is started or raised until they are fresh"
	}
	l.alerts.settle(now, "", []AlertKind{AlertStaleSite}, holds)
}

func failSafeWords(name, cause string) string {
	if cause != "" {
		cause = ": " + cause
	}
	return name + "'s device fail-safe is not confirmed armed" + cause + "; it is held at no more than its floor until it is"
}

// alertsOf gives a load's active alerts to its view.
func (l *Loop) alertsOf(v *LoadView) { v.Alerts = l.alerts.of(v.Name, l.o.Loads.Zone()) }
