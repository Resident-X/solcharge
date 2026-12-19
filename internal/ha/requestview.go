package ha

import (
	"encoding/json"
	"strconv"
	"unicode/utf8"

	"github.com/Resident-X/solcharge/internal/loop"
)

// Refresh has the view published again, for a change the publisher is not
// handed by a decision, such as a new answer to a request. It only hands off.
func (p *Publisher) Refresh() { p.signal() }

// requestEntities are the plain controls of a load's device and its latest
// request's answer, where the publisher has a request panel: each control only
// where the standing policy allows its action. The controls publish the same
// commands the load's command topic takes and are answered the same way; the
// answer is shown on the device so a household member without the card sees
// why a request was refused.
func (p *Publisher) requestEntities(l loop.LoadView, slug, node string, dev map[string]any, status map[string]string) (announce, state []msg) {
	pn := p.o.Requests
	if pn == nil {
		return nil, nil
	}
	of := pn.Offers(l.Name)
	st := pn.State(l.Name)
	avail := []map[string]string{status, {"topic": p.loadTopic(slug, "availability")}}
	base := func(key, name string) map[string]any {
		return map[string]any{"name": name, "unique_id": node + "_" + key, "command_topic": p.loadTopic(slug, key+"/set"),
			"state_topic": p.loadTopic(slug, key), "availability": avail, "availability_mode": "all",
			"payload_available": Online, "payload_not_available": Offline, "device": dev}
	}
	onOff := func(b map[string]any) map[string]any {
		b["payload_on"], b["payload_off"] = "ON", "OFF"
		return b
	}
	onOffWord := func(on bool) string {
		if on {
			return "ON"
		}
		return "OFF"
	}
	number := func(b map[string]any, lo, hi, step float64, unit string) map[string]any {
		b["min"], b["max"], b["step"], b["mode"], b["unit_of_measurement"] = lo, hi, step, "box", unit
		return b
	}
	// A control whose request is in force stays announced until the request
	// ends, so it can be cancelled from it (JRN-OVERRIDE-001.C5).
	of.Stop, of.ForcedRun = of.Stop || l.StopHeld, of.ForcedRun || l.ForcedHeld
	if of.Stop {
		announce = append(announce, p.config("switch", node, keyStop, onOff(base(keyStop, "Stop"))))
		state = append(state, msg{p.loadTopic(slug, keyStop), onOffWord(l.StopHeld)})
	}
	if of.ForcedRun {
		announce = append(announce,
			p.config("number", node, keyMinutes, number(base(keyMinutes, "Forced run minutes"), 1, MaxForcedMinutes, 1, "min")),
			p.config("switch", node, keyForced, onOff(base(keyForced, "Forced run"))))
		state = append(state, msg{p.loadTopic(slug, keyForced), onOffWord(l.ForcedHeld)})
		if st.HaveMinutes {
			state = append(state, msg{p.loadTopic(slug, keyMinutes), strconv.FormatFloat(st.Minutes, 'f', -1, 64)})
		}
	}
	if of.Target {
		announce = append(announce, p.config("number", node, keyTargetKWh, number(base(keyTargetKWh, "Session target"), 0.1, pn.MaxTarget(), 0.1, "kWh")))
		if st.HaveTarget {
			state = append(state, msg{p.loadTopic(slug, keyTargetKWh), strconv.FormatFloat(st.TargetKWh, 'f', -1, 64)})
		}
	}
	// The request command is a text entity on the load's command topic, which
	// any home-automation user may set, where the system's message publish
	// action is for administrators only: the card writes each load command
	// into it, the same JSON the command topic takes. It is announced whenever
	// requests are taken, whatever the policy offers, so a request in force can
	// always be withdrawn (DEC-HA-CARD-AND-ANSWERED-COMMANDS).
	announce = append(announce, p.config("text", node, keyCommand, map[string]any{
		"name": "Request command", "unique_id": node + "_" + keyCommand, "command_topic": p.loadTopic(slug, commandLeaf),
		"retain": false, "max": MaxCommandText, "mode": "text", "entity_category": "config",
		"availability": avail, "availability_mode": "all", "payload_available": Online, "payload_not_available": Offline, "device": dev,
	}))
	announce = append(announce, p.config("sensor", node, keyAnswer, map[string]any{
		"name": "Latest request answer", "unique_id": node + "_" + keyAnswer, "state_topic": p.loadTopic(slug, keyAnswer),
		"json_attributes_topic": p.loadTopic(slug, keyAnswer+"/attributes"),
		"availability":          []map[string]string{status}, "payload_available": Online, "payload_not_available": Offline, "device": dev,
	}))
	// Published on every round, empty when the run has no answer yet, so what
	// the broker kept from before a restart is replaced and never shown as
	// current (REQ-HA-REQUEST-ANSWER-001.C4), as the site's answers entity is. The
	// document goes first, so the entity never shows a new answer beside the
	// previous attributes.
	answer, short := "", "none"
	if st.HaveAnswer {
		answer, short = st.AnswerFull, st.Answer
	}
	full, _ := json.Marshal(map[string]string{"answer": answer})
	state = append(state, msg{p.loadTopic(slug, keyAnswer+"/attributes"), string(full)}, msg{p.loadTopic(slug, keyAnswer), short})
	return announce, state
}

// sitePolicy is the standing policy in force on the site device: the one
// document the owner changes the policy with, retained on the site's policy
// topic and shown as the attributes of one entity whose state says where the
// policy came from. The document goes first, so the entity never shows a new
// source beside the previous policy.
func (p *Publisher) sitePolicy(site1 string, dev map[string]any, status map[string]string) (announce, state []msg) {
	if p.o.Policy == nil {
		return nil, nil
	}
	doc, source := p.o.Policy.Policy()
	announce = append(announce, p.config("sensor", site1, "policy", map[string]any{
		"name": "Standing policy", "unique_id": site1 + "_policy", "state_topic": p.siteTopic("policy/source"),
		"json_attributes_topic": p.siteTopic("policy"),
		"availability":          []map[string]string{status}, "payload_available": Online, "payload_not_available": Offline, "device": dev,
	}))
	state = append(state, msg{p.siteTopic("policy"), doc}, msg{p.siteTopic("policy/source"), source})
	return announce, state
}

// siteAnswers is the latest answers on the site device, so anyone who can use
// the home-automation system reads the answer to what they sent without access
// to the broker (REQ-HA-REQUEST-ANSWER-001.C4). Its state is the newest
// answer's id, so each new answer changes it, and it is published on every
// round, empty included, so what the broker kept from before a restart is
// replaced and never shown as current.
func (p *Publisher) siteAnswers(site1 string, dev map[string]any, status map[string]string) (announce, state []msg) {
	if p.o.Requests == nil {
		return nil, nil
	}
	announce = append(announce, p.config("sensor", site1, keyAnswers, map[string]any{
		"name": "Latest answers", "unique_id": site1 + "_" + keyAnswers, "state_topic": p.siteTopic(keyAnswers),
		"json_attributes_topic": p.siteTopic(keyAnswers + "/attributes"),
		"availability":          []map[string]string{status}, "payload_available": Online, "payload_not_available": Offline, "device": dev,
	}))
	list := p.o.Requests.Answers()
	newest := "none"
	if len(list) > 0 {
		var a struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(list[0], &a) // an answer the intake marshalled
		newest = cutRunes(a.ID, 255)
	}
	if list == nil {
		list = []json.RawMessage{}
	}
	b, _ := json.Marshal(map[string]any{"answers": list}) // answers the intake marshalled: cannot fail
	// The list goes first, so the entity never shows a new id beside the
	// previous list.
	return announce, []msg{{p.siteTopic(keyAnswers + "/attributes"), string(b)}, {p.siteTopic(keyAnswers), newest}}
}

// cutRunes is s cut to at most n characters.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
