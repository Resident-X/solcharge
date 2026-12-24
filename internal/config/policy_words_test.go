package config

import (
	"slices"
	"strings"
	"testing"
)

// OBL-USABILITY-001.C1: every key of a standing-policy document has a plain
// name, so none reaches an owner as written.
func TestEveryPolicyKeyHasAPlainName(t *testing.T) {
	for _, key := range slices.Concat(policyKeys, oneOffKeys, priorityKeys, batteryEntryKeys, batteryPointKeys, demandKeys, runKeys, []string{"group", "battery"}) {
		if w := fieldWords[key]; w == "" || strings.Contains(w, "_") {
			t.Errorf("the key %q has the plain name %q", key, w)
		}
	}
}

// OBL-USABILITY-001.C1, REQ-HA-REQUEST-ANSWER-001.C1: a refused policy change
// names each item by its kind and its own name, or its position where it has
// none, with a plain name for the field, and no configuration key, though it
// may quote the sender's own unknown word.
func TestPolicyRefusalsNameItemsAndNoKey(t *testing.T) {
	in := accepted(t, validFile)
	// A site with a battery whose charge it does not report.
	stored := accepted(t, withBattery(t, batteryPower, ""))
	const run = `{"name":"f","load":"car","days":["mon"],"from":"09:00","until":"17:00","power_w":3000,`
	const when = `"days":["mon"],"from":"09:00","until":"17:00"`
	type refusal struct{ doc, want string }
	cases := []refusal{
		{`{"demands":[{"name":"a","load":"car",` + when + `,"minimum_power_w":-1}],"priority":[]}`,
			`The demand "a" of car, minimum power: -1 is out of range: it must be above 0`},
		{`{"demands":[{"name":"a","load":"car",` + when + `},{"load":"car",` + when + `}],"priority":[{"load":"car","demand":"a"}]}`,
			`The second demand of car, name: missing: what this entry is called.`},
		// The count is of the load's own entries, not of the whole list.
		{`{"demands":[{"name":"a","load":"car",` + when + `},{"load":"heater",` + when + `}],"priority":[{"load":"car","demand":"a"}]}`,
			`The first demand of heater, name: missing: what this entry is called.`},
		{`{"forced_runs":[{"name":"f","load":"car",` + when + `,"power_w":3000,"duration":"1h"}],"priority":[]}`,
			`The forced run "f" of car, run time: only a run that ends after a set time has one.`},
		{`{"demands":[{"name":"a","load":"car",` + when + `,"deadline":"12:00"}],"priority":[]}`,
			`The demand "a" of car: a deadline needs a target: give the energy it is to be reached by`},
		{`{"demands":[{"name":"a","load":"car",` + when + `},{"name":"a","load":"car",` + when + `}],"priority":[{"load":"car","demand":"a"}]}`,
			`The demands: car has two entries called "a". Give each a name of its own`},
		{`{"priority":[{"load":"car","demand":"x"}]}`,
			`Place 1 in the priority list: "car" has no demand or forced run called "x".`},
		{`{"priority":[{"group":[{"load":"car"},{"load":"car","demand":"x"}]}]}`,
			`Member 1 of place 1 in the priority list, demand: missing`},
		{`{"priority":[{"battery":{}}]}`, `Place 1 in the priority list: the site has no battery`},
		{`{"one_off_requests":[{"load":"car"},{"load":"car"}]}`, `The one-off limits of car, load: "car" is listed more than once.`},
		{`{"one_off_requests":[{"stops_allowed":1}]}`, `The first one-off limits, whether stops are allowed: must be true or false`},
		{`{"demands":{}}`, `The demands: must be a list, not `},
		{`{"max_target_kwh":0}`, `The largest target: 0 is out of range`},
		{`{"demands":[{"name":"a","load":"car",` + when + `,"colour":1}],"priority":[]}`,
			`The demand "a" of car: "colour" is not something that can be set here`},
		{`{"colour":1}`, `"colour" is not something that can be set here`},
		{`{`, `The policy could not be read. Send it as it is published.`},
		{`[]`, `Must be a group of named values, not `},
		{`{"max_target_kwh":1,"max_target_kwh":2}`, `The largest target: is given more than once`},
		{`{"priority":{}}`, `The priority list: must be a list, not `},
		{`{"one_off_requests":{}}`, `The one-off limits: must be a list, not `},
		{`{"forced_runs":[` + run + `"bound":"energy","energy_kwh":1,"duration":"1h"}],"priority":[]}`,
			`The forced run "f" of car, run time: only a run that ends after a set time has one.`},
		{`{"forced_runs":[` + run + `"bound":"duration","duration":"1h","energy_kwh":1}],"priority":[]}`,
			`The forced run "f" of car, energy: only a run that ends after a set amount of energy has one.`},
	}
	battery := []refusal{
		{`{"priority":[{"battery":{"threshold":1}}]}`, `must be a list holding one charge level, not `},
		{`{"priority":[{"battery":{"threshold":[]}}]}`, `is empty. Remove it for a battery that claims no surplus`},
		{`{"priority":[{"battery":{"threshold":[{"state_of_charge":80},{"state_of_charge":90}]}}]}`, `only one charge level can be set: remove the second`},
		{`{"priority":[{"battery":{"threshold":[{"state_of_charge":80}]}}]}`, `a charge level can be set only where the site reports the battery's charge.`},
	}
	for i, c := range append(cases, battery...) {
		site, want := in, strings.HasPrefix
		if i >= len(cases) {
			site, want = stored, strings.Contains
		}
		_, probs := site.CheckPolicy([]byte(c.doc))
		all := strings.Join(probs, "\n")
		if !slices.ContainsFunc(probs, func(p string) bool { return want(p, c.want) }) {
			t.Errorf("%s: refused as %q, want %q", c.doc, probs, c.want)
		}
		for key := range fieldWords {
			if strings.Contains(key, "_") && strings.Contains(all, key) {
				t.Errorf("%s: the refusal names the key %q: %q", c.doc, key, probs)
			}
		}
		for _, internal := range []string{"standing_policy", "site.", "[", "YAML"} {
			if strings.Contains(all, internal) {
				t.Errorf("%s: the refusal holds %q: %q", c.doc, internal, probs)
			}
		}
	}
}
