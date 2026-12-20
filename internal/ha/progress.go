package ha

import (
	"encoding/json"
	"math"
	"strconv"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/loop"
)

// entity is one entity of a load's device whose value may not apply at the
// moment: it then shows unavailable, never its last value
// (REQ-HA-LOAD-PROGRESS-001, DEC-SYSTEM-OWNS-HOME-AUTOMATION-INTEGRATION).
type entity struct {
	component, key, name string
	value                string
	ok                   bool
	extra                map[string]any
	attrs                string // the JSON attributes topic's payload, when the entity has one
}

func wh(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) }

func onOff(b bool) string {
	if b {
		return "ON"
	}
	return "OFF"
}

func stamp(t time.Time) string { return t.Format(time.RFC3339) }

// sessionView and outcomeView are what the attribute payloads carry for one
// recorded session and one deadline occurrence, in the site's local times.
type sessionView struct {
	Start         string  `json:"start"`
	End           string  `json:"end,omitempty"`
	Current       bool    `json:"current"`
	EnergyWh      float64 `json:"energy_wh"`
	SolarWh       float64 `json:"solar_wh"`
	IntendedWh    float64 `json:"intended_import_wh"`
	OtherWh       float64 `json:"other_import_wh"`
	SolarSharePct float64 `json:"solar_share_pct"`
	Cost          float64 `json:"cost"`
}

type outcomeView struct {
	Demand      string  `json:"demand"`
	Deadline    string  `json:"deadline"`
	Met         bool    `json:"met"`
	Stopped     bool    `json:"stopped,omitempty"`
	ShortfallWh float64 `json:"shortfall_wh"`
	Cause       string  `json:"cause,omitempty"`
	Words       string  `json:"words"`
}

func sessionOf(s core.Session, current bool) sessionView {
	v := sessionView{Start: stamp(s.Start), Current: current, EnergyWh: s.EnergyWh(), SolarWh: s.Energy.SolarWh,
		IntendedWh: s.Energy.IntendedWh, OtherWh: s.Energy.UnintendedWh, Cost: math.Round(s.Cost.Sum()*1e4) / 1e4}
	if !current {
		v.End = stamp(s.End)
	}
	if v.EnergyWh > 0 {
		v.SolarSharePct = s.Energy.SolarWh / v.EnergyWh * 100
	}
	return v
}

// progressEntities are the entities that show what a load serves and has done,
// worked out by the decision (loop.LoadView), never again here.
func (p *Publisher) progressEntities(l loop.LoadView) []entity {
	g := l.Progress
	demand, source := g.Demand, g.Source
	if demand == "" {
		demand, source = loop.SourceNone, loop.SourceNone
	}
	pct := 0.0
	if g.HasTarget {
		pct = min(g.DeliveredWh/g.TargetWh*100, 100)
	}
	hasDeadline := !g.Deadline.IsZero()
	out := []entity{
		{component: "sensor", key: "demand", name: "Demand", value: demand, ok: true},
		{component: "sensor", key: "demand_source", name: "Demand source", value: source, ok: true},
		{component: "sensor", key: "target_wh", name: "Target", value: wh(g.TargetWh), ok: g.HasTarget,
			extra: map[string]any{"unit_of_measurement": "Wh", "device_class": "energy"}},
		{component: "sensor", key: "delivered_wh", name: "Delivered toward target", value: wh(g.DeliveredWh), ok: g.HasTarget,
			extra: map[string]any{"unit_of_measurement": "Wh", "device_class": "energy"}},
		{component: "sensor", key: "progress_pct", name: "Progress", value: wh(pct), ok: g.HasTarget,
			extra: map[string]any{"unit_of_measurement": "%"}},
		{component: "sensor", key: "deadline", name: "Deadline", value: stamp(g.Deadline), ok: hasDeadline,
			extra: map[string]any{"device_class": "timestamp"}},
		{component: "sensor", key: "expected_completion", name: "Expected completion", value: stamp(g.Expected), ok: g.HasTarget && !g.Expected.IsZero(),
			extra: map[string]any{"device_class": "timestamp"}},
		{component: "sensor", key: "expectation", name: "Expectation", value: g.Expectation(), ok: g.HasTarget},
		{component: "binary_sensor", key: "grid_import_needed", name: "Grid import needed", value: onOff(g.ImportNeeded), ok: hasDeadline,
			extra: map[string]any{"payload_on": "ON", "payload_off": "OFF"}},
		{component: "binary_sensor", key: "overdue", name: "Overdue", value: onOff(g.Overdue), ok: true,
			extra: map[string]any{"payload_on": "ON", "payload_off": "OFF"}},
	}
	for _, c := range []struct {
		key, name    string
		today, total float64
	}{
		{"solar", "Solar", l.Energy.Today.SolarWh, l.Energy.Total.SolarWh},
		{"intended_import", "Intended import", l.Energy.Today.IntendedWh, l.Energy.Total.IntendedWh},
		{"other_import", "Other load-caused import", l.Energy.Today.UnintendedWh, l.Energy.Total.UnintendedWh},
	} {
		out = append(out,
			entity{component: "sensor", key: c.key + "_today_wh", name: c.name + " today", value: wh(c.today), ok: true,
				extra: map[string]any{"unit_of_measurement": "Wh", "device_class": "energy"}},
			entity{component: "sensor", key: c.key + "_total_wh", name: c.name + " total", value: wh(c.total), ok: true,
				extra: map[string]any{"unit_of_measurement": "Wh", "device_class": "energy", "state_class": "total_increasing"}})
	}
	var sessions []sessionView
	for _, s := range l.Sessions {
		sessions = append(sessions, sessionOf(s, false))
	}
	if l.Open != nil {
		sessions = append(sessions, sessionOf(*l.Open, true))
	}
	var outcomes []outcomeView
	last := "none"
	for _, r := range l.Outcomes {
		outcomes = append(outcomes, outcomeView{Demand: r.Name, Deadline: stamp(r.Deadline), Met: r.Met, Stopped: r.Stopped, ShortfallWh: r.ShortfallWh, Cause: r.CauseWords, Words: r.Words})
		switch {
		case r.Met:
			last = "met"
		case r.Stopped:
			last = "stopped"
		default:
			last = "missed"
		}
	}
	sb, _ := json.Marshal(map[string]any{"sessions": sessions})
	ob, _ := json.Marshal(map[string]any{"outcomes": outcomes})
	out = append(out,
		entity{component: "sensor", key: "recent_sessions", name: "Recent sessions", value: strconv.Itoa(len(sessions)), ok: true, attrs: string(sb)},
		entity{component: "sensor", key: "deadline_outcomes", name: "Latest deadline outcome", value: last, ok: true, attrs: string(ob)})
	return out
}

// loadEntities announces each progress entity on the load's device, listing the
// system status, the load's availability and its own, and states the value
// only while it applies.
func (p *Publisher) loadEntities(l loop.LoadView, s, node string, dev map[string]any, status map[string]string, avail string) (announce, state []msg) {
	for _, e := range p.progressEntities(l) {
		own := p.loadTopic(s, e.key+"/availability")
		body := map[string]any{"name": e.name, "unique_id": node + "_" + e.key, "state_topic": p.loadTopic(s, e.key),
			"availability":      []map[string]string{status, {"topic": avail}, {"topic": own}},
			"availability_mode": "all", "payload_available": Online, "payload_not_available": Offline, "device": dev}
		for k, v := range e.extra {
			body[k] = v
		}
		if e.attrs != "" {
			body["json_attributes_topic"] = p.loadTopic(s, e.key+"/attributes")
			state = append(state, msg{p.loadTopic(s, e.key+"/attributes"), e.attrs})
		}
		announce = append(announce, p.config(e.component, node, e.key, body))
		state = append(state, msg{own, word(e.ok)})
		if e.ok {
			state = append(state, msg{p.loadTopic(s, e.key), e.value})
		}
	}
	return announce, state
}

// siteEnergy announces the energy exported while a demand could have absorbed
// it, for today and in total, on the site device.
func (p *Publisher) siteEnergy(o loop.Observation, site1 string, dev map[string]any, status map[string]string) (announce, state []msg) {
	for _, c := range []struct {
		key, name string
		v         float64
	}{
		{"missed_surplus_today_wh", "Missed surplus today", o.Site.TodayLosses.MissedWh},
		{"missed_surplus_total_wh", "Missed surplus total", o.Site.TotalLosses.MissedWh},
	} {
		body := map[string]any{"name": c.name, "unique_id": site1 + "_" + c.key, "state_topic": p.siteTopic(c.key),
			"availability": []map[string]string{status}, "payload_available": Online, "payload_not_available": Offline,
			"unit_of_measurement": "Wh", "device_class": "energy", "device": dev}
		if c.key == "missed_surplus_total_wh" {
			body["state_class"] = "total_increasing"
		}
		announce = append(announce, p.config("sensor", site1, c.key, body))
		state = append(state, msg{p.siteTopic(c.key), wh(c.v)})
	}
	return announce, state
}
