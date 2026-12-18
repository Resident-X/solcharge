package ha

import (
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/loop"
)

// MaxStateChars is the most characters Home Assistant takes in an entity's
// state; a longer reason is cut for the state and given whole in its
// attribute (JRN-REVIEW-ENERGY-001.C1).
const MaxStateChars = 255

// StateWords is a reason cut to fit an entity state: whole when it fits, and
// otherwise cut at a word boundary to at most [MaxStateChars] characters,
// ending with an ellipsis.
func StateWords(s string) string {
	if utf8.RuneCountInString(s) <= MaxStateChars {
		return s
	}
	r := []rune(s)[:MaxStateChars-1]
	cut := string(r)
	if i := strings.LastIndexByte(cut, ' '); i > 0 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:.") + "…"
}

// decisionFresh is whether the decision is still current at now: one exactly at
// the decision bound is, one beyond it is not (REQ-HA-UNAVAILABLE-001).
func (p *Publisher) decisionFresh(o loop.Observation, now time.Time) bool {
	return p.o.Interval <= 0 || now.Sub(o.At) <= p.o.Interval
}

// loadStateEntities is a load's state and reason entities on its device: the
// announcements, the availability and freshness messages, and, while the
// decision is fresh, the values.
func (p *Publisher) loadStateEntities(o loop.Observation, now time.Time, l loop.LoadView, slug, node string,
	dev map[string]any, status map[string]string) (announce, state, vals []msg) {
	fresh := p.decisionFresh(o, now)
	freshTopic := p.loadTopic(slug, "decision/freshness")
	avail := []map[string]string{status, {"topic": p.loadTopic(slug, "availability")}, {"topic": freshTopic}}
	options := make([]string, len(core.LoadStates))
	for i, s := range core.LoadStates {
		options[i] = string(s)
	}
	announce = append(announce,
		p.config("sensor", node, "state", map[string]any{
			"name": "State", "unique_id": node + "_state", "state_topic": p.loadTopic(slug, "state"),
			"availability": avail, "availability_mode": "all", "payload_available": Online, "payload_not_available": Offline,
			"device_class": "enum", "options": options, "device": dev,
		}),
		p.config("sensor", node, "reason", map[string]any{
			"name": "Reason", "unique_id": node + "_reason", "state_topic": p.loadTopic(slug, "reason"),
			"json_attributes_topic": p.loadTopic(slug, "reason/attributes"),
			"availability":          avail, "availability_mode": "all", "payload_available": Online, "payload_not_available": Offline,
			"device": dev,
		}))
	state = append(state, msg{freshTopic, word(fresh)})
	if fresh {
		full, _ := json.Marshal(map[string]string{"reason": l.Reason})
		// The attributes go first, so an entity never shows a new state or
		// reason beside the previous decision's attributes.
		vals = append(vals, msg{p.loadTopic(slug, "reason/attributes"), string(full)},
			msg{p.loadTopic(slug, "state"), l.State}, msg{p.loadTopic(slug, "reason"), StateWords(l.Reason)})
	}
	return announce, state, vals
}
