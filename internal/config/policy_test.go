package config

import (
	"encoding/json"
	"os"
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

// JRN-SET-POLICY-001.C2, REQ-BATTERY-DRAW-001.C5: every problem is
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

// REQ-BATTERY-DRAW-001.C5: a policy document on a battery site that leaves the
// battery setting of a demand entitled to grid draw unset is refused naming that
// demand; the same demand with the setting stated is accepted; an unset setting
// on a demand not entitled to grid draw, or on a site with no battery, is
// accepted.
func TestPolicyDocumentBatterySettingIsRequiredWhereGridDrawIsEntitled(t *testing.T) {
	demand := func(extra string) string {
		return `{"demands":[{"name":"keep","load":"car","days":["mon"],"from":"00:00","until":"00:00"` + extra + `}],"priority":[{"load":"car","demand":"keep"}]}`
	}
	bat, plain := batteryInstallation(t), accepted(t, validFile)
	_, probs := bat.CheckPolicy([]byte(demand(`,"minimum_power_w":1500`)))
	if len(probs) == 0 || !strings.Contains(probs[0], `"keep"`) || !strings.Contains(probs[0], "from_battery") {
		t.Errorf("an entitled demand with no battery setting gave %q, want it refused naming the demand", probs)
	}
	if _, probs := bat.CheckPolicy([]byte(demand(`,"minimum_power_w":1500,"from_battery":false`))); len(probs) > 0 {
		t.Errorf("the same demand with the setting stated was refused: %v", probs)
	}
	if _, probs := bat.CheckPolicy([]byte(demand(``))); len(probs) > 0 {
		t.Errorf("a surplus-only demand with no setting was refused on a battery site: %v", probs)
	}
	if _, probs := plain.CheckPolicy([]byte(demand(`,"minimum_power_w":1500`))); len(probs) > 0 {
		t.Errorf("an entitled demand with no setting was refused on a site with no battery: %v", probs)
	}
}

// JRN-SET-POLICY-001.C4: the peak-import cap is a key of the standing policy
// like any other: zero or more, and unset constrains nothing.
func TestPolicyDocumentPeakImportCap(t *testing.T) {
	in := accepted(t, validFile)
	for _, c := range []struct {
		doc string
		ok  bool
		w   float64
	}{{`{}`, true, 0}, {`{"peak_import_cap_w":0}`, true, 0}, {`{"peak_import_cap_w":0.5}`, true, 0.5}, {`{"peak_import_cap_w":-0.5}`, false, 0}, {`{"peak_import_cap_w":"big"}`, false, 0}} {
		p, probs := in.CheckPolicy([]byte(c.doc))
		if (len(probs) == 0) != c.ok || p.PeakImportCapW != c.w {
			t.Errorf("%s: cap %v, problems %v", c.doc, p.PeakImportCapW, probs)
		}
	}
	file := accepted(t, validFile+"standing_policy:\n  peak_import_cap_w: 4500\n")
	if file.Policy().PeakImportCapW != 4500 {
		t.Errorf("the file's cap is %v", file.Policy().PeakImportCapW)
	}
}

// DEC-HA-CARD-AND-ANSWERED-COMMANDS: the MQTT contract states the policy's topics and each
// refusal reason the checker gives, in the words it gives them, so a
// home-automation user needs no reference to the source tree.
func TestMQTTContractStatesThePolicyTopicsAndEveryRefusalReason(t *testing.T) {
	b, err := os.ReadFile("../../docs/MQTT.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, want := range []string{"<base>/site/policy/command", "<base>/site/policy`", "<base>/site/policy/source", "<prefix>/sensor/<node>/policy/config",
		"kept-policy", "`peak_import_cap_w`", "`{\"policy\": {...}}`"} {
		if !strings.Contains(doc, want) {
			t.Errorf("docs/MQTT.md does not state %q", want)
		}
	}
	in := batteryInstallation(t)
	d := `{"name":"keep","load":"car","days":["mon"],"from":"00:00","until":"00:00"`
	for _, bad := range []string{
		`{"demands":[` + d + `}],"priority":[{"group":[{"load":"car","demand":"keep","weight":0},{"battery":{}}]}]}`,
		`{"demands":[` + d + `}],"priority":[{"load":"car","demand":"keep"},{"load":"car","demand":"keep"}]}`,
		`{"demands":[` + d + `}],"priority":[]}`,
		`{"demands":[` + d + `}],"priority":[{"group":[{"load":"car","demand":"keep"}]}]}`,
		`{"demands":[` + d + `}],"priority":[{"load":"car","demand":"keep","weight":2}]}`,
		`{"demands":[` + strings.Replace(d, `"car"`, `"kettle"`, 1) + `}],"priority":[]}`,
		`{"demands":[` + d + `,"minimum_power_w":99999,"from_battery":true}],"priority":[{"load":"car","demand":"keep"}]}`,
		`{"demands":[` + d + `,"minimum_power_w":1500}],"priority":[{"load":"car","demand":"keep"}]}`,
		`{"peak_import_cap_w":-1}`,
	} {
		_, probs := in.CheckPolicy([]byte(bad))
		if len(probs) == 0 {
			t.Errorf("%s was accepted", bad)
		}
		for _, p := range probs {
			// The words after the item's place, up to the first quoted name or number.
			_, msg, _ := strings.Cut(p, ": ")
			msg = strings.ReplaceAll(msg, "car", "<load>")
			stem := strings.FieldsFunc(msg, func(r rune) bool { return r == '"' || r >= '0' && r <= '9' })[0]
			stem = strings.TrimSpace(stem)
			if len(stem) > 14 && !strings.Contains(doc, stem[:14]) {
				t.Errorf("docs/MQTT.md does not state the reason %q (as %q)", p, stem)
			}
		}
	}
}

// JRN-SET-POLICY-001.C8, DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS: a
// share group's members read back in the order they were saved, before and
// after a restart (the read-back document read again), and the order changes
// no member's rank, group or weight.
func TestPolicyShareGroupOrderReadsBackAsSaved(t *testing.T) {
	in := batteryInstallation(t)
	const head = `{"demands":[` +
		`{"name":"a","load":"car","days":["mon"],"from":"00:00","until":"00:00","from_battery":false},` +
		`{"name":"b","load":"car","days":["mon"],"from":"00:00","until":"00:00","from_battery":false},` +
		`{"name":"c","load":"car","days":["mon"],"from":"00:00","until":"00:00","from_battery":false},` +
		`{"name":"d","load":"car","days":["mon"],"from":"00:00","until":"00:00","from_battery":false}],"priority":[`
	a, b := `{"load":"car","demand":"a","weight":2}`, `{"load":"car","demand":"b"}`
	c, d := `{"load":"car","demand":"c"}`, `{"load":"car","demand":"d"}`
	type saved struct{ name, list string }
	cases := []saved{
		{"two members, saved b then a", `{"group":[` + b + `,` + a + `]},` + c + `,{"group":[` + d + `,` + `{"battery":{"weight":1}}` + `]}`},
		{"two members, saved a then b", `{"group":[` + a + `,` + b + `]},` + c + `,{"group":[` + `{"battery":{"weight":1}}` + `,` + d + `]}`},
		{"groups listed the other way over", `{"group":[` + d + `,` + `{"battery":{"weight":1}}` + `]},` + c + `,{"group":[` + b + `,` + a + `]}`},
	}
	read := func(raw string) (Policy, string) {
		p, probs := in.CheckPolicy([]byte(raw))
		if len(probs) > 0 {
			t.Fatal(probs)
		}
		j, _ := json.Marshal(p.Document()["priority"])
		return p, string(j)
	}
	shape := func(p Policy) string {
		var out []string
		for _, e := range p.DemandsOf("car") {
			out = append(out, e.Name+":"+e.Group+":"+string(rune('0'+e.Rank))+":"+string(rune('0'+int(e.Weight))))
		}
		slices.Sort(out)
		return strings.Join(out, ",")
	}
	var shapes []string
	for _, cs := range cases {
		name := cs.name
		p, got := read(head + cs.list + `]}`)
		// the member order inside each group is the saved one
		ia, ib := strings.Index(got, `"demand":"a"`), strings.Index(got, `"demand":"b"`)
		id, ibat := strings.Index(got, `"demand":"d"`), strings.Index(got, `"battery"`)
		switch name {
		case "two members, saved b then a", "groups listed the other way over":
			if !(ib < ia) {
				t.Errorf("%s: b should precede a: %s", name, got)
			}
		default:
			if !(ia < ib) {
				t.Errorf("%s: a should precede b: %s", name, got)
			}
		}
		if (name == "two members, saved b then a" && !(id < ibat)) ||
			(name == "two members, saved a then b" && !(ibat < id)) ||
			(name == "groups listed the other way over" && !(id < ibat)) {
			t.Errorf("%s: battery/d order wrong: %s", name, got)
		}
		// restart: the read-back document is read again and reads back the same
		raw, _ := json.Marshal(p.Document())
		if _, again := read(string(raw)); again != got {
			t.Errorf("%s: after restart %s, before %s", name, again, got)
		}
		shapes = append(shapes, shape(p))
	}
	// ranks, groups and weights are the same whatever order members were saved in
	if shapes[0] != shapes[1] {
		t.Errorf("order changed a rank, group or weight: %v", shapes)
	}
}
