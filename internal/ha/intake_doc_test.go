package ha_test

import (
	"os"
	"strings"
	"testing"
)

// REQ-HA-REQUEST-ANSWER-001.C1, DEC-SYSTEM-OWNS-HOME-AUTOMATION-INTEGRATION:
// docs/MQTT.md gives each command, its payload, the answer, every plain control
// and every refusal reason the intake answers in, in the words it answers in,
// so a home-automation user can follow it with no reference to the source tree.
func TestDocumentationStatesEveryRequestCommandControlAndRefusal(t *testing.T) {
	b, err := os.ReadFile("../../docs/MQTT.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, want := range []string{"<base>/answer", "<base>/load/<load>/command", "`target`", "`forced_run`", "`stop`", "`withdraw`",
		"`kwh`", "`level_percent`", "`start_percent`", "`capacity_kwh`", "`by`", "`power_w`", "`minutes`", "`energy_kwh`", "`request`",
		"`accepted`", "`reasons`", "tuning.answer_time", "standing_policy.one_off_requests", "forced_runs_allowed", "forced_run_max_w", "stops_allowed",
		"`stop` (switch)", "`forced_run_minutes`", "`forced_run` (switch)", "`session_target_kwh`", "`request_answer`",
		"<base>/load/<load>/stop/set", "<base>/load/<load>/forced_run_minutes/set", "<base>/load/<load>/forced_run/set", "<base>/load/<load>/session_target_kwh/set",
		"retained on the broker before the system started", "redelivers", "already accepted", "may be used again", "acted on once", "send it again"} {
		if !strings.Contains(doc, want) {
			t.Errorf("docs/MQTT.md does not state %q", want)
		}
	}
	// Each reason the answers give, as the answer words it, is in the document.
	r := newIntakeRig(t)
	r.loop.checked["heater"] = false
	for _, c := range []struct{ load, fields, reason string }{
		{"car", `"command":"forced_run","power_w":3001,"minutes":5`, "is above the most allowed for"},
		{"car", `"command":"forced_run","power_w":1000,"minutes":5`, "is below the lowest"},
		{"car", `"command":"stop"`, "stop requests are not allowed for"},
		{"heater", `"command":"target","kwh":81`, "is not above 0 and at most the most allowed"},
		{"heater", `"command":"forced_run","power_w":2000,"energy_kwh":81`, "is not above 0 and at most"},
		{"heater", `"command":"forced_run","power_w":2000,"minutes":99999`, "are not above 0 and at most 10080"},
		{"heater", `"command":"forced_run","power_w":2000`, "a forced run needs an end"},
		{"heater", `"command":"target","kwh":"x"`, "must be a number"},
		{"heater", `"command":"stop","kwh":1`, "is not a field of a stop command"},
		{"heater", `"command":"boil"`, "is not a command"},
		{"heater", `"command":"withdraw","request":"all"`, "must say what to withdraw"},
		{"heater", `"command":"target","level_percent":80`, `"start_percent" is missing`},
		{"heater", `"command":"target","kwh":5,"by":"soon"`, "is not a time written like"},
		{"heater", `"command":"target","kwh":5,"level_percent":80,"start_percent":10`, `not both`},
	} {
		a := r.ask(t, c.load, c.fields)
		if a.Accepted || !strings.Contains(joined(a.Reasons), c.reason) {
			t.Errorf("%s: answered %+v, want a refusal saying %q", c.fields, a, c.reason)
		}
	}
	for _, phrase := range []string{"forced runs are not allowed for", "is above the most allowed for", "is below the lowest", "stop requests are not allowed for",
		"at most the most allowed", "are not above 0 and at most 10080", "a forced run needs an end", "no session is open", "is being checked for commissioning",
		"there is no load called", "must be a number", "is not a field of a", "is not a command", "must say what to withdraw", "too many requests arrived at once",
		"set the minutes for the forced run first"} {
		if !strings.Contains(doc, phrase) {
			t.Errorf("docs/MQTT.md does not give the refusal reason %q", phrase)
		}
	}
}
