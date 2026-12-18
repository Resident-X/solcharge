package ha_test

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

var progressConfig = regexp.MustCompile(`/<node>_<load>/(demand|demand_source|target_wh|delivered_wh|progress_pct|deadline|expected_completion|expectation|grid_import_needed|overdue|(solar|intended_import|other_import)_(today|total)_wh|recent_sessions|deadline_outcomes)/config`)

var progressEntity = regexp.MustCompile(`/<load>/(demand|demand_source|target_wh|delivered_wh|progress_pct|deadline|expected_completion|expectation|grid_import_needed|overdue|(solar|intended_import|other_import)_(today|total)_wh|recent_sessions|deadline_outcomes)\b`)

// DEC-SYSTEM-OWNS-HOME-AUTOMATION-INTEGRATION:
// docs/MQTT.md states every topic the system publishes (read back from a real
// broker, for a site with solar and two loads), every payload word, the
// availability topic and how the view recovers, so what an installer reads is
// what is on the wire.
func TestDocumentationStatesEveryPublishedTopic(t *testing.T) {
	b, err := os.ReadFile("../../docs/MQTT.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	r := newRig(t)
	r.observe(-3000, 4500, up("charger"), up("heat pump"))
	r.w.expect(t, "solcharge/status", "online")
	time.Sleep(200 * time.Millisecond)
	topics := map[string]bool{}
	for _, m := range r.w.seen() {
		topics[m.topic] = true
	}
	if len(topics) < 20 {
		t.Fatalf("only %d topics were published: %v", len(topics), topics)
	}
	// A topic as the documentation writes it: the base topic, the node and the
	// load as placeholders.
	slug := regexp.MustCompile(`charger|heat_pump`)
	for topic := range topics {
		d := topic
		if strings.HasPrefix(d, "homeassistant/") {
			d = strings.Replace(d, "homeassistant/", "<prefix>/", 1)
			d = slug.ReplaceAllString(d, "<load>")
			d = strings.Replace(d, "/solcharge_<load>/", "/<node>_<load>/", 1)
			d = strings.Replace(d, "/solcharge/", "/<node>/", 1)
		} else {
			d = strings.Replace(d, "solcharge/", "<base>/", 1)
			d = slug.ReplaceAllString(d, "<load>")
		}
		d = regexp.MustCompile(`/(real_grid_w|control_grid_w|solar_w|surplus_w|missed_surplus_today_wh|missed_surplus_total_wh)`).ReplaceAllString(d, "/<entity>")
		// A load's progress and energy entities, each documented in its table.
		d = progressEntity.ReplaceAllString(d, "/<load>/<entity>")
		d = progressConfig.ReplaceAllString(d, "/<node>_<load>/<entity>/config")
		if !strings.Contains(doc, d) {
			t.Errorf("docs/MQTT.md does not state the topic %s (as %s)", topic, d)
		}
	}
	for _, want := range []string{"online", "offline", "last will", "retained", "availability_mode", "<prefix>/status", "tuning.broker_keepalive",
		"home_automation.base_topic", "home_automation.discovery_prefix", "home_automation.node_id", "unavailable", "Recovery", "freshness"} {
		if !strings.Contains(doc, want) {
			t.Errorf("docs/MQTT.md does not state %q", want)
		}
	}
}
