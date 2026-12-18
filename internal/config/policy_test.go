package config

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const policyDoc = `{
 "max_target_kwh": 30,
 "peak_import_cap_w": 4000,
 "demands": [
  {"name": "solar", "load": "car", "days": ["mon","tue"], "from": "10:00", "until": "15:00"},
  {"name": "night", "load": "car", "days": ["fri"], "from": "22:00", "until": "06:00", "minimum_power_w": 1500, "target_kwh": 2, "deadline": "05:00", "from_battery": true}
 ],
 "forced_runs": [
  {"name": "free", "load": "car", "days": ["sat"], "from": "11:00", "until": "14:00", "power_w": 3000, "bound": "duration", "duration": "1h"}
 ],
 "priority": [
  {"load": "car", "demand": "night"},
  {"group": [{"load": "car", "demand": "solar", "weight": 2}, {"battery": {"weight": 1, "threshold": [{"state_of_charge": 70}]}}]},
  {"load": "car", "demand": "free"}
 ],
 "one_off_requests": [{"load": "car", "forced_runs_allowed": false, "forced_run_max_w": 3000, "stops_allowed": true}]
}`

func batteryInstallation(t *testing.T) *Installation {
	return accepted(t, withBattery(t, batteryPower+batterySoC, ""))
}

// DEC-HA-CARD-AND-ANSWERED-COMMANDS, DEF-STANDING-POLICY: a policy document is
// read by the checker the file's own section is read by, and the document the
// policy is published as reads back as the same policy.
func TestPolicyDocumentChecksAndRoundTrips(t *testing.T) {
	in := batteryInstallation(t)
	p, probs := in.CheckPolicy([]byte(policyDoc))
	if len(probs) > 0 {
		t.Fatalf("a valid document was refused: %v", probs)
	}
	if p.PeakImportCapW != 4000 || len(p.DemandsOf("car")) != 3 || !p.Battery.Listed || p.Battery.Group == "" {
		t.Fatalf("read as %+v", p)
	}
	b, _ := json.Marshal(p.Document())
	q, probs := in.CheckPolicy(b)
	if len(probs) > 0 {
		t.Fatalf("the published document was refused: %v\n%s", probs, b)
	}
	b2, _ := json.Marshal(q.Document())
	if string(b) != string(b2) {
		t.Errorf("the document does not read back as itself:\n%s\n%s", b, b2)
	}
	if q.PeakImportCapW != 4000 || q.OneOff["car"].ForcedRunsAllowed() || q.Battery.ThresholdPct != 70 {
		t.Errorf("read back as %+v", q)
	}
}

// SOL-HA-POLICY-ENTRY.C2's checks, REQ-BATTERY-DRAW-001.C5: every problem is
// named, in the document's own terms.
func TestPolicyDocumentRefusalsNameEveryProblem(t *testing.T) {
	in := batteryInstallation(t)
	for _, c := range []struct{ name, doc, want string }{
		{"a negative cap", `{"peak_import_cap_w": -1}`, "peak_import_cap_w"},
		{"a weight of zero", strings.Replace(policyDoc, `"weight": 2`, `"weight": 0`, 1), "weight"},
		{"a demand left out", strings.Replace(policyDoc, `,
  {"load": "car", "demand": "free"}`, ``, 1), "is not listed"},
		{"an unknown load", strings.Replace(policyDoc, `"load": "car", "days": ["fri"]`, `"load": "kettle", "days": ["fri"]`, 1), "kettle"},
		{"a battery setting unset", strings.Replace(policyDoc, `, "from_battery": true`, ``, 1), "from_battery"},
	} {
		_, probs := in.CheckPolicy([]byte(c.doc))
		if !slices.ContainsFunc(probs, func(s string) bool { return strings.Contains(s, c.want) }) {
			t.Errorf("%s: problems %q do not name %q", c.name, probs, c.want)
		}
		for _, s := range probs {
			if strings.Contains(s, "line ") {
				t.Errorf("%s: %q names a line of a file", c.name, s)
			}
		}
	}
	_, probs := in.CheckPolicy([]byte(`{"peak_import_cap_w": -1, "max_target_kwh": -2}`))
	if len(probs) != 2 {
		t.Errorf("two problems gave %q", probs)
	}
	if _, probs := in.CheckPolicy([]byte(`{}`)); len(probs) > 0 {
		t.Errorf("an empty policy was refused: %v", probs)
	}
}

func TestPolicyReorderGivesRanks(t *testing.T) {
	in := batteryInstallation(t)
	doc := `{"demands":[{"name":"a","load":"car","days":["mon"],"from":"00:00","until":"00:00"},{"name":"b","load":"car","days":["mon"],"from":"00:00","until":"00:00"}],"priority":[{"load":"car","demand":"b"},{"load":"car","demand":"a"}]}`
	p, probs := in.CheckPolicy([]byte(doc))
	if len(probs) > 0 {
		t.Fatal(probs)
	}
	es := p.DemandsOf("car")
	if es[0].Name != "a" || es[0].Rank != 2 || es[1].Rank != 1 {
		t.Errorf("%+v", es)
	}
	b, _ := json.Marshal(p.Document())
	if !strings.Contains(string(b), `"priority":[{"demand":"b","load":"car"},{"demand":"a","load":"car"}]`) {
		t.Errorf("%s", b)
	}
}
