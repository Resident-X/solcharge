package config

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/allocate"
	"github.com/Resident-X/solcharge/internal/core/demand"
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
		{"a negative cap", `{"peak_import_cap_w": -1}`, "The import cap:"},
		{"a weight of zero", strings.Replace(policyDoc, `"weight": 2`, `"weight": 0`, 1), "weight"},
		{"a demand left out", strings.Replace(policyDoc, `,
  {"load": "car", "demand": "free"}`, ``, 1), "is not listed"},
		{"an unknown load", strings.Replace(policyDoc, `"load": "car", "days": ["fri"]`, `"load": "kettle", "days": ["fri"]`, 1), "kettle"},
		{"a battery setting unset", strings.Replace(policyDoc, `, "from_battery": true`, ``, 1), `The demand "night" of car, use of the battery:`},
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

// JRN-SET-POLICY-001.C8: the order a policy lists its demands in gives their
// ranks.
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
	if len(probs) == 0 || !strings.Contains(probs[0], `"keep"`) || !strings.Contains(probs[0], "use of the battery") {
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
			msg = strings.ReplaceAll(msg, "kettle", "<load>")
			stem := strings.FieldsFunc(msg, func(r rune) bool { return r == '"' || r >= '0' && r <= '9' })[0]
			stem = strings.TrimSpace(stem)
			if len(stem) > 14 && !strings.Contains(doc, stem[:14]) {
				t.Errorf("docs/MQTT.md does not state the reason %q (as %q)", p, stem)
			}
		}
	}
}

// shareGroupOrder is the policy document's priority list read as one flat
// order of names, a group's members in the order listed, the battery as
// "battery".
func shareGroupOrder(t *testing.T, doc map[string]any) []string {
	t.Helper()
	var out []string
	name := func(m map[string]any) string {
		if _, ok := m["battery"]; ok {
			return "battery"
		}
		return m["demand"].(string)
	}
	for _, it := range doc["priority"].([]any) {
		m := it.(map[string]any)
		if g, ok := m["group"]; ok {
			for _, x := range g.([]any) {
				out = append(out, name(x.(map[string]any)))
			}
			continue
		}
		out = append(out, name(m))
	}
	return out
}

// JRN-SET-POLICY-001.C8, DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS: a
// share group's members read back in the order they were saved, before and
// after a restart (the read-back document read again), and the order changes
// no member's rank, group or weight and so no allocation. Each pair is one
// layout of groups saved with its members in either order; the pairs
// are compared with each other member for member, with surplus below, at and
// above the members' minimums.
func TestPolicyShareGroupOrderReadsBackAsSaved(t *testing.T) {
	in := batteryInstallation(t)
	const head = `{"demands":[` +
		`{"name":"a","load":"car","days":["mon"],"from":"00:00","until":"00:00","from_battery":false},` +
		`{"name":"b","load":"car","days":["mon"],"from":"00:00","until":"00:00","from_battery":false},` +
		`{"name":"c","load":"car","days":["mon"],"from":"00:00","until":"00:00","from_battery":false},` +
		`{"name":"d","load":"car","days":["mon"],"from":"00:00","until":"00:00","from_battery":false}],"priority":[`
	a, b := `{"load":"car","demand":"a","weight":2}`, `{"load":"car","demand":"b"}`
	c, d, bat := `{"load":"car","demand":"c"}`, `{"load":"car","demand":"d"}`, `{"battery":{"weight":1}}`
	grp := func(x, y string) string { return `{"group":[` + x + `,` + y + `]}` }
	cases := []struct {
		name, list string
		want       []string
		pair       int
	}{
		{"b then a, d then battery", grp(b, a) + `,` + c + `,` + grp(d, bat), []string{"b", "a", "c", "d", "battery"}, 0},
		{"a then b, battery then d", grp(a, b) + `,` + c + `,` + grp(bat, d), []string{"a", "b", "c", "battery", "d"}, 0},
		{"groups the other way over, d then battery, b then a", grp(d, bat) + `,` + c + `,` + grp(b, a), []string{"d", "battery", "c", "b", "a"}, 1},
		{"groups the other way over, battery then d, a then b", grp(bat, d) + `,` + c + `,` + grp(a, b), []string{"battery", "d", "c", "a", "b"}, 1},
	}
	monday := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	// shape is every member's rank, group and weight as the allocator takes them
	// from demand resolution, and the allocation at each surplus.
	shape := func(p Policy, pool float64) (string, string) {
		var loads []allocate.Load
		for _, e := range p.DemandsOf("car") {
			o := demand.Resolve(time.UTC, []demand.Entry{e}, nil, monday)
			if o.Entry != e.Name {
				t.Fatalf("%s does not govern on a Monday noon: %+v", e.Name, o)
			}
			loads = append(loads, allocate.Load{Name: e.Name, Rank: o.Rank, Group: o.Group, Weight: o.Weight,
				TakesSpare: true, FloorW: 1000, MaxW: 3000, StepW: 100, StartNeedW: 1000})
		}
		bt := p.Battery
		loads = append(loads, allocate.Load{Name: "battery", Rank: bt.Rank, Group: bt.Group, Weight: bt.Weight,
			TakesSpare: true, FloorW: 1000, MaxW: 3000, StepW: 100, StartNeedW: 1000})
		slices.SortFunc(loads, func(x, y allocate.Load) int { return strings.Compare(x.Name, y.Name) })
		res, _ := allocate.Allocate(allocate.Config{}, allocate.State{}, monday, allocate.Pool{W: pool, OK: true}, loads)
		var ranks []string
		for _, l := range loads {
			ranks = append(ranks, fmt.Sprintf("%s:%s:%d:%g", l.Name, l.Group, l.Rank, l.Weight))
		}
		grants, _ := json.Marshal(res)
		return strings.Join(ranks, ","), string(grants)
	}
	// below every member's minimum, short of two of them, and above all
	pools := []float64{900, 1500, 2400, 12000}
	read := func(raw string) Policy {
		p, probs := in.CheckPolicy([]byte(raw))
		if len(probs) > 0 {
			t.Fatal(probs)
		}
		return p
	}
	type outcome struct {
		ranks  string
		grants map[float64]string
	}
	var first [2]*outcome
	for _, cs := range cases {
		p := read(head + cs.list + `]}`)
		if got := shareGroupOrder(t, p.Document()); !slices.Equal(got, cs.want) {
			t.Errorf("%s: reads back as %v, want %v", cs.name, got, cs.want)
		}
		// restart: the read-back document is read again and reads back the same
		raw, _ := json.Marshal(p.Document())
		again := read(string(raw))
		if got := shareGroupOrder(t, again.Document()); !slices.Equal(got, cs.want) {
			t.Errorf("%s: after a restart %v, want %v", cs.name, got, cs.want)
		}
		o := &outcome{grants: map[float64]string{}}
		for _, pool := range pools {
			r, g := shape(p, pool)
			o.ranks, o.grants[pool] = r, g
			if r2, g2 := shape(again, pool); r2 != r || g2 != g {
				t.Errorf("%s at %g W: after a restart the allocation differs", cs.name, pool)
			}
		}
		if first[cs.pair] == nil {
			first[cs.pair] = o
			continue
		}
		if o.ranks != first[cs.pair].ranks {
			t.Errorf("%s: member order changed a rank, group or weight: %s vs %s", cs.name, o.ranks, first[cs.pair].ranks)
		}
		for _, pool := range pools {
			if o.grants[pool] != first[cs.pair].grants[pool] {
				t.Errorf("%s at %g W: member order changed the allocation:\n%s\n%s", cs.name, pool, o.grants[pool], first[cs.pair].grants[pool])
			}
		}
	}
}

// JRN-SET-POLICY-001.C3, JRN-SET-POLICY-001.C2, DEF-HARD-LIMIT: a bound on a
// one-off forced run above the most the load may be commanded to is refused,
// naming the load, the bound and the limit, and the policy is not given.
// Positive: a watt over the car's 4600 W is refused; near-miss: a watt under
// and a bound far below are accepted; boundary: exactly 4600 W is accepted. The
// bound is still judged when another part of the same policy is refused.
func TestForcedRunLimitAboveTheHardLimitIsRefused(t *testing.T) {
	in := accepted(t, validFile)
	doc := func(w string) string {
		return `{"one_off_requests":[{"load":"car","forced_run_max_w":` + w + `}]}`
	}
	for _, w := range []string{"4599", "4600", "1500"} {
		if p, probs := in.CheckPolicy([]byte(doc(w))); len(probs) > 0 || p.OneOffOf("car").MaxForcedRunW == 0 {
			t.Errorf("a limit of %s W was refused or lost: %q", w, probs)
		}
	}
	p, probs := in.CheckPolicy([]byte(doc("4601")))
	joined := strings.Join(probs, "|")
	for _, want := range []string{"The one-off limits of car, most power for a forced run:", "car", "4601", "hard limit", "4600"} {
		if !strings.Contains(joined, want) {
			t.Errorf("a limit a watt over was refused as %q, which lacks %q", probs, want)
		}
	}
	if p.OneOffOf("car").MaxForcedRunW != 0 {
		t.Errorf("a refused policy was given: %+v", p)
	}
	// Another problem in the policy does not silence this one.
	_, probs = in.CheckPolicy([]byte(`{"peak_import_cap_w":-1,"one_off_requests":[{"load":"car","forced_run_max_w":4601}]}`))
	if len(probs) != 2 || !strings.Contains(strings.Join(probs, "|"), "hard limit") {
		t.Errorf("two problems gave %q", probs)
	}
}

// JRN-SET-POLICY-001.C2: a demand that is rejected is reported with its own
// problems, and a priority entry naming it adds no claim that it does not
// exist; a name in no list is still refused as unknown.
func TestARejectedDemandNamedInThePriorityAddsNoFalseProblem(t *testing.T) {
	in := accepted(t, validFile)
	demand := func(extra string) string {
		return `{"demands":[{"name":"a","load":"car",` + extra + `}],"priority":[{"load":"car","demand":"a"}]}`
	}
	const unknown = "no demand or forced run called"
	// Positive: one own problem, no unknown-name problem.
	_, probs := in.CheckPolicy([]byte(demand(`"days":["monday"],"from":"09:00","until":"17:00"`)))
	if len(probs) != 1 || !strings.Contains(probs[0], "monday") {
		t.Errorf("a rejected demand gave %q, want its own problem alone", probs)
	}
	// Boundary: two own problems, both reported, still no unknown-name problem.
	_, probs = in.CheckPolicy([]byte(demand(`"days":["monday"],"from":"9:00","until":"17:00"`)))
	if len(probs) != 2 || strings.Contains(strings.Join(probs, "|"), unknown) {
		t.Errorf("a demand rejected twice gave %q, want both problems and no unknown name", probs)
	}
	// Near-miss: a name in no list is still unknown.
	_, probs = in.CheckPolicy([]byte(`{"demands":[{"name":"a","load":"car","days":["monday"],"from":"09:00","until":"17:00"}],"priority":[{"load":"car","demand":"a"},{"load":"car","demand":"other"}]}`))
	if len(probs) != 2 || !strings.Contains(strings.Join(probs, "|"), unknown) || !strings.Contains(strings.Join(probs, "|"), `"other"`) {
		t.Errorf("a name in no list gave %q, want the demand's problem and the unknown name", probs)
	}
}

// JRN-SET-POLICY-001.C3, DEF-HARD-LIMIT: the hard limit of a load that is only
// on or off is its on draw, so a one-off forced-run bound a watt above it is
// refused, naming the load, the bound and the limit; exactly the on draw and
// below it are accepted.
func TestForcedRunLimitOfAnOnOffLoadIsJudgedAgainstItsOnDraw(t *testing.T) {
	in, rep := parseOnOff(t, onOffFile(t, ""))
	if len(rep) > 0 {
		t.Fatalf("refused:\n%s", rep.Error())
	}
	doc := func(w string) string {
		return `{"one_off_requests":[{"load":"car","forced_run_max_w":` + w + `}]}`
	}
	for _, w := range []string{"1999", "2000"} {
		if p, probs := in.CheckPolicy([]byte(doc(w))); len(probs) > 0 || p.OneOffOf("car").MaxForcedRunW == 0 {
			t.Errorf("a limit of %s W on a 2000 W on/off load was refused or lost: %q", w, probs)
		}
	}
	p, probs := in.CheckPolicy([]byte(doc("2001")))
	joined := strings.Join(probs, "|")
	for _, want := range []string{"most power for a forced run", "car", "2001", "hard limit", "2000"} {
		if !strings.Contains(joined, want) {
			t.Errorf("a limit a watt over the on draw was refused as %q, which lacks %q", probs, want)
		}
	}
	if p.OneOffOf("car").MaxForcedRunW != 0 {
		t.Errorf("a refused policy was given: %+v", p)
	}
}

// JRN-SET-POLICY-001.C2: a scheduled forced run that is rejected is reported
// with its own problem, and a priority entry naming it adds no claim that it
// does not exist.
func TestARejectedForcedRunNamedInThePriorityAddsNoFalseProblem(t *testing.T) {
	in := accepted(t, validFile)
	_, probs := in.CheckPolicy([]byte(`{"forced_runs":[{"name":"f","load":"car","days":["monday"],"from":"09:00","until":"17:00","power_w":3000}],"priority":[{"load":"car","demand":"f"}]}`))
	if len(probs) != 1 || !strings.Contains(probs[0], "monday") || strings.Contains(probs[0], "no demand or forced run called") {
		t.Errorf("a rejected forced run gave %q, want its own problem alone", probs)
	}
}
