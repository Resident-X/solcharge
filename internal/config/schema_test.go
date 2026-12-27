package config

import (
	"os"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/Resident-X/solcharge/internal/schemacheck"
)

const (
	installationSchemaPath = "../../schema/solcharge.schema.json"
	profileSchemaPath      = "../../schema/device-profile.schema.json"
)

func loadSchema(t *testing.T, path string) schemacheck.Schema {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := schemacheck.Parse(b)
	if err != nil {
		t.Fatalf("%s is not a schema document: %v", path, err)
	}
	return s
}

func keySet(keys ...[]string) []string {
	var all []string
	for _, k := range keys {
		all = append(all, k...)
	}
	slices.Sort(all)
	return slices.Compact(all)
}

// schemaSection is a place in a document where the reader accepts a fixed set
// of keys: doc is "inst" for the installation configuration or "prof" for a
// profile file, path the property names down to it ("[]" for each list item).
type schemaSection struct {
	doc  string
	path []string
	keys []string
}

// schemaSections is every section of both documents with the keys the reader
// accepts there, taken from the reader's own key tables.
func schemaSections() []schemaSection {
	return []schemaSection{
		{"inst", nil, topKeys},
		{"inst", []string{"broker"}, brokerKeys},
		{"inst", []string{"site"}, siteKeys},
		{"inst", []string{"site", "grid"}, bindingKeys},
		{"inst", []string{"site", "solar"}, bindingKeys},
		{"inst", []string{"site", "battery"}, batteryKeys},
		{"inst", []string{"site", "battery", "power"}, bindingKeys},
		{"inst", []string{"site", "battery", "state_of_charge"}, socKeys},
		{"inst", []string{"ocpp"}, ocppKeys},
		{"inst", []string{"loads", "[]"}, loadKeys},
		{"inst", []string{"loads", "[]", "draw"}, bindingKeys},
		{"inst", []string{"loads", "[]", "protections"}, protectionKeys},
		{"inst", []string{"loads", "[]", "progress_rate"}, progressRateKeys},
		{"inst", []string{"tuning"}, TuningKeys()},
		{"inst", []string{"standing_policy"}, policyKeys},
		{"inst", []string{"standing_policy", "demands", "[]"}, demandKeys},
		{"inst", []string{"standing_policy", "forced_runs", "[]"}, runKeys},
		{"inst", []string{"standing_policy", "one_off_requests", "[]"}, oneOffKeys},
		{"inst", []string{"standing_policy", "priority", "[]"}, keySet(priorityKeys, []string{"battery", "group"})},
		{"inst", []string{"standing_policy", "priority", "[]", "battery"}, batteryEntryKeys},
		{"inst", []string{"standing_policy", "priority", "[]", "battery", "threshold", "[]"}, batteryPointKeys},
		{"inst", []string{"standing_policy", "priority", "[]", "group", "[]"}, keySet(priorityKeys, []string{"battery"})},
		{"inst", []string{"standing_policy", "priority", "[]", "group", "[]", "battery"}, batteryEntryKeys},
		{"inst", []string{"standing_policy", "priority", "[]", "group", "[]", "battery", "threshold", "[]"}, batteryPointKeys},
		{"inst", []string{"simulation"}, simKeys},
		{"inst", []string{"home_automation"}, haKeys},
		{"inst", []string{"recording"}, recordingKeys},
		{"prof", nil, profileKeys},
		{"prof", []string{"declaration"}, declarationKeys},
		{"prof", []string{"declaration", "protections"}, protectionKeys},
		{"prof", []string{"declaration", "fail_safe"}, failSafeKeys},
		{"prof", []string{"declaration", "reports"}, reportKeys()},
		{"prof", []string{"declaration", "variants", "[]"}, variantKeys},
		{"prof", []string{"roles"}, profileRoleKeys()},
		{"prof", []string{"roles", "run_state"}, stateRoleKeys},
		{"prof", []string{"roles", "fault"}, stateRoleKeys},
		{"prof", []string{"roles", "draw"}, measureRoleKeys},
		{"prof", []string{"roles", "energy"}, measureRoleKeys},
		{"prof", []string{"roles", "progress"}, progressRoleKeys},
		{"prof", []string{"roles", "command"}, commandRoleKeys},
		{"prof", []string{"roles", "fail_safe_refresh"}, refreshRoleKeys},
		{"prof", []string{"roles", "identity"}, identityRoleKeys},
		{"prof", []string{"roles", "satisfied"}, stateRoleKeys},
		{"inst", []string{"site", "grid", "plausible"}, []string{"min_w", "max_w"}},
		{"inst", []string{"site", "solar", "plausible"}, []string{"min_w", "max_w"}},
		{"inst", []string{"site", "battery", "power", "plausible"}, []string{"min_w", "max_w"}},
		{"inst", []string{"site", "battery", "state_of_charge", "plausible"}, []string{"min_pct", "max_pct"}},
		{"inst", []string{"loads", "[]", "draw", "plausible"}, []string{"min_w", "max_w"}},
	}
}

// DEC-INSTALLATION-CONFIG-STRICT-YAML: every key the reader accepts is in the schema,
// and the schema admits no key the reader refuses as unknown: at every section
// of the installation configuration and of the profile format, the schema's
// properties are exactly the keys the reader knows.
func TestSchemasAdmitExactlyTheKeysTheReaderAccepts(t *testing.T) {
	inst := loadSchema(t, installationSchemaPath)
	prof := loadSchema(t, profileSchemaPath)
	for _, c := range schemaSections() {
		schema := inst
		if c.doc == "prof" {
			schema = prof
		}
		got, err := schema.Properties(c.path...)
		if err != nil {
			t.Errorf("%v: %v", c.path, err)
			continue
		}
		if want := keySet(c.keys); !slices.Equal(got, want) {
			t.Errorf("%s: the schema admits %v, the reader accepts %v", strings.Join(c.path, "."), got, want)
		}
	}
}

// DEC-INSTALLATION-CONFIG-STRICT-YAML: the shipped example configuration validates
// against the schema and the reader accepts it, and each way a document
// departs from the schema in shape (an unknown key, a value of the wrong kind,
// a missing required item) is found by it.
func TestShippedExampleValidatesAgainstTheSchema(t *testing.T) {
	inst := loadSchema(t, installationSchemaPath)
	var doc any
	if err := yaml.Unmarshal([]byte(readExample(t)), &doc); err != nil {
		t.Fatal(err)
	}
	if problems := inst.Validate(doc); len(problems) > 0 {
		t.Fatalf("the example does not validate against the schema:\n%s", strings.Join(problems, "\n"))
	}
	m := doc.(map[string]any)
	for name, mutate := range map[string]func(map[string]any){
		"an unknown key":   func(m map[string]any) { m["bogus"] = 1 },
		"a wrong kind":     func(m map[string]any) { m["state_dir"] = 7 },
		"a missing item":   func(m map[string]any) { delete(m, "loads") },
		"a bad duration":   func(m map[string]any) { m["site"].(map[string]any)["fallback_grace"] = "soon" },
		"a bad enum":       func(m map[string]any) { m["site"].(map[string]any)["grid"].(map[string]any)["unit"] = "MW" },
		"a non-positive":   func(m map[string]any) { m["site"].(map[string]any)["hard_limit_a"] = 0 },
		"a nested unknown": func(m map[string]any) { m["loads"].([]any)[0].(map[string]any)["hard_limt_a"] = 3 },
		"the withdrawn pause method": func(m map[string]any) {
			m["loads"].([]any)[0].(map[string]any)["pause_method"] = "hold-floor"
		},
	} {
		var c any
		b, _ := yaml.Marshal(m)
		_ = yaml.Unmarshal(b, &c)
		mutate(c.(map[string]any))
		if len(inst.Validate(c)) == 0 {
			t.Errorf("the schema admits a document with %s", name)
		}
	}
}
