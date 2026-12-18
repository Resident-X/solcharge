package loop

import (
	"encoding/json"
	"slices"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/request"
)

// PolicySection is the section of the state file the standing policy the owner
// last changed is kept in, whole, in the document shape the change command
// takes, beside the sections of other records (DEC-STATE-IN-ONE-ATOMIC-FILE).
const PolicySection = "standing-policy"

// SetPolicy puts a standing policy in force and decides at once, so it governs
// from the next decision and no restart is needed. The order, share groups and
// weights, the demands and scheduled forced runs of every load, and the
// battery's entry are the policy's; a demand still listed under the same name
// keeps its window's progress, and one renamed or removed starts afresh if it
// is listed again. A one-off request already in force is the request book's and
// is left as it is. The policy is handed to the state file's writer as doc,
// off the decision path, and the alert for a kept policy that did not fit is
// cleared (DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET).
func (l *Loop) SetPolicy(p config.Policy, doc json.RawMessage) {
	l.mu.Lock()
	for _, n := range l.o.Loads.Names() {
		l.setStanding(n, p.DemandsOf(n))
	}
	now := l.o.Clock.Now()
	l.alerts.clear(now, "", AlertKeptPolicy)
	if l.saver != nil && doc != nil {
		if err := l.saver.PutSection(PolicySection, doc); err != nil {
			l.written(err)
		}
	}
	l.mu.Unlock()
	l.decide()
}

// setStanding replaces one load's standing demands. The caller holds mu.
func (l *Loop) setStanding(name string, es []demand.Entry) {
	if len(es) == 0 {
		delete(l.standing, name)
		delete(l.windows, name)
		return
	}
	l.standing[name] = es
	tr := l.windows[name]
	if tr == nil {
		tr = &demand.Tracker{}
		l.windows[name] = tr
	}
	for key := range tr.Occ {
		if !slices.ContainsFunc(es, func(e demand.Entry) bool { return e.Name == key }) {
			delete(tr.Occ, key)
		}
	}
	// A load with a target demand keeps a learned rate toward it.
	if slices.ContainsFunc(es, func(e demand.Entry) bool {
		return e.HasDeadline || (e.Kind == demand.KindDemand && e.TargetWh > 0)
	}) {
		l.deadlined[name] = true
	}
}

// KeptPolicyUnusable reports, as a site alert in plain words, that the policy
// the state file kept does not fit the installation configuration, so the
// system started from the configuration's section; the next accepted policy
// change clears it (DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET).
func (l *Loop) KeptPolicyUnusable(words string) {
	l.alerts.raise(l.o.Clock.Now(), "", AlertKeptPolicy, words)
}

// Held reports whether a one-off request of the kind is in force on the load.
// It reads a record under its own lock and never waits on a decision.
func (l *Loop) Held(name string, kind request.Kind) bool {
	l.hmu.Lock()
	defer l.hmu.Unlock()
	return slices.Contains(l.holds[name], kind)
}

// noteHeld records which requests are in force on the load. The caller holds mu.
func (l *Loop) noteHeld(name string) {
	var kinds []request.Kind
	for _, r := range l.reqs[name].Requests() {
		kinds = append(kinds, r.Kind)
	}
	l.hmu.Lock()
	l.holds[name] = kinds
	l.hmu.Unlock()
}
