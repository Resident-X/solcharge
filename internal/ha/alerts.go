package ha

import (
	"encoding/json"
	"strconv"

	"github.com/Resident-X/solcharge/internal/loop"
)

// alertView and alertHistoryView are what the alert attribute payloads carry
// for one active alert and one cleared one, in the site's local times.
type alertView struct {
	Kind  string `json:"kind"`
	Words string `json:"words"`
	Since string `json:"since"`
}

type alertHistoryView struct {
	Load    string `json:"load,omitempty"`
	Kind    string `json:"kind"`
	Words   string `json:"words"`
	Raised  string `json:"raised"`
	Cleared string `json:"cleared"`
}

// ReadAlerts gives the publisher the loop's alert record, which it reads on its
// own tick: a stall in deciding arises with no decision to observe, so the
// site's alerts and the history cannot come from an observation
// (REQ-HA-ALERTS-001.C1). It only hands off and returns.
func (p *Publisher) ReadAlerts(read func() loop.Alerts) {
	p.mu.Lock()
	p.alerts = read
	p.mu.Unlock()
	p.signal()
}

func (p *Publisher) alertRecord() loop.Alerts {
	p.mu.Lock()
	read := p.alerts
	p.mu.Unlock()
	if read == nil {
		return loop.Alerts{}
	}
	return read()
}

func alertViews(as []loop.Alert) []alertView {
	out := []alertView{}
	for _, a := range as {
		out = append(out, alertView{Kind: string(a.Kind), Words: a.Words, Since: stamp(a.Raised)})
	}
	return out
}

// loadAlerts is the load's alerts entity on its device: the count of its
// active alerts as the state and the list as attributes. It lists the system
// status and the decision's freshness as its availability, but not the load's
// own, so a load that cannot be read shows its alert rather than going
// unavailable (REQ-HA-ALERTS-001.C2).
func (p *Publisher) loadAlerts(l loop.LoadView, slug, node string, dev map[string]any, status map[string]string) (announce, state []msg) {
	b, _ := json.Marshal(map[string]any{"alerts": alertViews(l.Alerts)})
	announce = append(announce, p.config("sensor", node, "alerts", map[string]any{
		"name": "Alerts", "unique_id": node + "_alerts", "state_topic": p.loadTopic(slug, "alerts"),
		"json_attributes_topic": p.loadTopic(slug, "alerts/attributes"),
		"availability":          []map[string]string{status, {"topic": p.loadTopic(slug, "decision/freshness")}},
		"availability_mode":     "all", "payload_available": Online, "payload_not_available": Offline, "device": dev,
	}))
	// The attributes go first, so the entity never shows a new count beside the
	// previous list.
	state = append(state, msg{p.loadTopic(slug, "alerts/attributes"), string(b)}, msg{p.loadTopic(slug, "alerts"), strconv.Itoa(len(l.Alerts))})
	return announce, state
}

// siteAlerts are the site's alerts entity and the alert history entity on the
// site device, both listing only the system status, so a stall shows while the
// view is up and everything shows unavailable when the system itself is gone
// (REQ-HA-ALERTS-001.C2, .C3). The history is newest first.
func (p *Publisher) siteAlerts(site1 string, dev map[string]any, status map[string]string) (announce, state []msg) {
	rec := p.alertRecord()
	hist := []alertHistoryView{}
	for _, a := range rec.History {
		hist = append(hist, alertHistoryView{Load: a.Load, Kind: string(a.Kind), Words: a.Words, Raised: stamp(a.Raised), Cleared: stamp(a.Cleared)})
	}
	for _, e := range []struct {
		key, name, count string
		attrs            any
	}{
		{"alerts", "Alerts", strconv.Itoa(len(rec.Site)), map[string]any{"alerts": alertViews(rec.Site)}},
		{"alert_history", "Alert history", strconv.Itoa(len(hist)), map[string]any{"alerts": hist}},
	} {
		b, _ := json.Marshal(e.attrs)
		announce = append(announce, p.config("sensor", site1, e.key, map[string]any{
			"name": e.name, "unique_id": site1 + "_" + e.key, "state_topic": p.siteTopic(e.key),
			"json_attributes_topic": p.siteTopic(e.key + "/attributes"),
			"availability":          []map[string]string{status}, "payload_available": Online, "payload_not_available": Offline, "device": dev,
		}))
		state = append(state, msg{p.siteTopic(e.key + "/attributes"), string(b)}, msg{p.siteTopic(e.key), e.count})
	}
	return announce, state
}
