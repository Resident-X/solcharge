package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/Resident-X/solcharge/internal/device"
)

// walkConfig sets every key the reader accepts in the configuration for a
// compiled-driver load, and walkProfileConfig every key for a load that
// selects a profile; walkProfile sets every key of a profile file. Between
// them each key of every section in schemaSections is present once.
const walkConfig = `broker:
  url: tcp://broker.invalid:1883
  username: solcharge
  password_file: /etc/solcharge/broker-password
site:
  zone: Europe/London
  hard_limit_a: 40
  import_limit_w: 5000
  import_limit_time: 45s
  fallback_grace: 3m
  import_value: 0.30
  export_value: 0.05
  grid:
    topic: meter/grid
    field: power
    unit: W
    scale: 1
    sign: as-is
    freshness: 50s
    plausible: {min_w: -20000, max_w: 20000}
  solar:
    topic: inverter
    field: p
    unit: kW
    scale: 1
    sign: inverted
    freshness: 2m
    plausible: {min_w: -100, max_w: 15000}
  battery:
    power:
      topic: battery/state
      field: p
      unit: kW
      scale: 1
      sign: inverted
      freshness: 40s
      plausible: {min_w: -5000, max_w: 5000}
    state_of_charge:
      topic: battery/state
      field: soc
      unit: percent
      scale: 100
      freshness: 5m
      plausible: {min_pct: 0, max_pct: 100}
ocpp:
  listen: ":8887"
state_dir: /var/lib/solcharge
loads:
  - name: car
    type: ocpp-charger
    variant: single-phase
    hard_limit_a: 20
    fail_safe_confirm_time: 90s
    charge_point_id: cp-1
    password: secret
    pause_method: hold-floor
    step_a: 1
    fail_safe_after: 5m
    response_time: 10s
    resolution_a: 0.5
    floor_a: 6
    capacity_kwh: 60
    efficiency: 0.9
    cautious_rate_w: 3000
    protections:
      min_on: 1m
      min_off: 1m
      max_stops: 4
      stop_period: 1h
    draw:
      freshness: 25s
      plausible: {min_w: -40, max_w: 9000}
standing_policy:
  max_target_kwh: 60
  peak_import_cap_w: 5000
  demands:
    - name: overnight minimum
      load: car
      days: [fri]
      from: "22:00"
      until: "06:00"
      minimum_power_w: 1500
      from_battery: true
      target_kwh: 2
      deadline: "06:00"
  forced_runs:
    - name: free power
      load: car
      days: [sat, sun]
      from: "11:00"
      until: "14:00"
      power_w: 3000
      bound: duration
      duration: 1h
    - name: free energy
      load: car
      days: [sat]
      from: "15:00"
      until: "18:00"
      power_w: 3000
      bound: energy
      energy_kwh: 2
  one_off_requests:
    - load: car
      forced_runs_allowed: true
      forced_run_max_w: 4000
      stops_allowed: true
  priority:
    - {load: car, demand: overnight minimum}
    - group:
        - battery: {threshold: [{state_of_charge: 50}], weight: 1}
        - {load: car, demand: free power, weight: 2}
        - {load: car, demand: free energy, weight: 1}
simulation:
  meter_interval: 10s
  live: false
  vehicle_kwh: 82
  vehicle_taper_from_pct: 70
  vehicle_start_pct: 35
home_automation:
  base_topic: solcharge
  discovery_prefix: homeassistant
  node_id: solcharge
recording:
  location: RECORDING
  retention_days: 30
`

const walkProfileConfig = `broker:
  url: tcp://broker.invalid:1883
site:
  hard_limit_a: 40
  import_limit_w: 5000
  import_limit_time: 45s
  fallback_grace: 3m
  import_value: 0.30
  export_value: 0.05
  zone: Europe/London
  grid:
    topic: meter/grid
    field: power
    unit: W
    freshness: 50s
    plausible: {min_w: -20000, max_w: 20000}
state_dir: /var/lib/solcharge
profiles:
  heater: heater.yaml
loads:
  - name: heater
    profile: heater
    base_topic: home/heater/
    variant: fixed
    hard_limit_a: 10
    fail_safe_confirm_time: 90s
    progress_rate: {min_per_hour: 5, max_per_hour: 50}
    on_draw_w: 2000
    draw:
      freshness: 25s
      plausible: {min_w: -50, max_w: 3000}
`

const walkProfile = `declaration:
  shape: discrete
  unit: W
  min: 2000
  max: 2000
  resolution: 1
  response_time: 20s
  protections:
    min_on: 3m
    min_off: 3m
    max_stops: 6
    stop_period: 1h
  fail_safe:
    after: 5m
    max_level: 0
  reports:
    run_state: true
    availability: true
    fault: true
    fail_safe_armed: true
    draw: true
    voltage: true
    energy: true
  progress_unit: percent
  always_available: true
  alternative: true
  variants:
    - name: fixed
      nominal_v: 230
      min_v: 200
      max_v: 255
roles:
  run_state:
    topic: state
    field: mode
    states: {"on": running, "off": stopped}
  availability:
    topic: avail
    field: a
    states: {online: available, offline: unavailable}
  fault:
    topic: fault
    field: f
    states: {"0": ok, "1": faulted}
  fail_safe_armed:
    topic: armed
    field: f
    states: {"1": armed, "0": not-armed}
  draw:
    topic: power
    field: p
    unit: W
    scale: 1
  voltage:
    topic: volts
    field: v
    unit: V
    scale: 1
  energy:
    topic: energy
    field: e
    unit: kWh
    scale: 1
  progress:
    topic: level
    field: l
    scale: 1
  command:
    topic: set
    field: cmd
    scale: 1
    on_payload: ON
    off_payload: OFF
  fail_safe_refresh:
    topic: keepalive
    payload: refresh
  identity:
    topic: serial
    field: id
  satisfied:
    topic: need
    field: n
    states: {"1": satisfied, "0": in-need}
`

// walkMeasuredProfile reports no draw of its own, so its load's draw is read
// from the broker with a binding of its own.
var walkMeasuredLoad = `    draw:
      topic: heater/power
      field: p
      unit: W
      scale: 1
      sign: as-is
      freshness: 25s
      plausible: {min_w: -50, max_w: 3000}
`

// walkDoc is one valid document set: the configuration and the profile files
// it names, decoded.
type walkDoc struct {
	name     string
	config   map[string]any
	profiles map[string]map[string]any
}

func decodeWalk(t *testing.T, text string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := yaml.Unmarshal([]byte(text), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func (d walkDoc) clone(t *testing.T) walkDoc {
	t.Helper()
	c := walkDoc{name: d.name, config: copyTree(t, d.config), profiles: map[string]map[string]any{}}
	for f, p := range d.profiles {
		c.profiles[f] = copyTree(t, p)
	}
	return c
}

func copyTree(t *testing.T, m map[string]any) map[string]any {
	t.Helper()
	b, err := yaml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return decodeWalk(t, string(b))
}

// read reports whether the reader accepts the document set, as written to a
// directory of its own.
func (d walkDoc) read(t *testing.T) bool {
	t.Helper()
	err := d.readErr(t)
	return err == nil
}

func (d walkDoc) readErr(t *testing.T) error {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, tree map[string]any) {
		b, err := yaml.Marshal(tree)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for f, p := range d.profiles {
		write(f, p)
	}
	if rec, ok := d.config["recording"].(map[string]any); ok && rec["location"] == "RECORDING" {
		rec["location"] = filepath.Join(dir, "recorded")
		defer func() { rec["location"] = "RECORDING" }()
	}
	write("site.yaml", d.config)
	_, err := ReadFile(filepath.Join(dir, "site.yaml"), device.Compiled())
	return err
}

// nodesAt is every mapping at path below tree ("[]" for each item of a list).
func nodesAt(tree any, path []string) []map[string]any {
	if len(path) == 0 {
		if m, ok := tree.(map[string]any); ok {
			return []map[string]any{m}
		}
		return nil
	}
	var out []map[string]any
	if path[0] == "[]" {
		l, _ := tree.([]any)
		for _, e := range l {
			out = append(out, nodesAt(e, path[1:])...)
		}
		return out
	}
	m, _ := tree.(map[string]any)
	return nodesAt(m[path[0]], path[1:])
}

// wrongType is a value of another kind than v: a list in place of anything
// that is not a list, a bare word in place of a list.
func wrongType(v any) any {
	if _, ok := v.([]any); ok {
		return "not-a-list"
	}
	return []any{"not", "a", "value"}
}

// unsettable names each key the reader accepts but only to refuse it where it
// stands (so no valid document sets it there), with where it is walked
// instead.
var unsettable = map[string]string{
	"inst:standing_policy.priority.[].weight":         "a weight is for a member of a share group; walked as a group member's",
	"inst:standing_policy.priority.[].battery.weight": "a weight is for a member of a share group; walked as a group member's",
}

// validateOnlyRules are the rules the schema cannot state, each with the
// words docs/SETUP.md lists it under. Each depends on another item (a device
// type, a declaration, a section elsewhere in the document) or on a value's
// size, so only validate judges it.
var validateOnlyRules = map[string]string{
	"one-of-type-profile": "a load names its device `type` or a `profile`",
	"device-items":        "the items the load's device needs",
	"draw-binding":        "a load's `draw` binding has a `topic` and a `unit` only",
	"progress-rate":       "`progress_rate` where the device reports progress",
	"stop-limits":         "`max_stops` and `stop_period` together",
	"battery":             "the battery the priority list or a demand refers to",
	"policy-references":   "each demand and forced run is named in the priority list",
	"forced-run-bound":    "the `duration` or `energy_kwh` the forced run's `bound` calls for",
	"recording":           "`retention_days` with a `location`",
	"profile-roles":       "each role and declaration item the declaration's shape and reports call for",
	"zero-duration":       "a duration of zero",
}

// validateOnly maps each mutation the walk meets, from the reader's key
// tables, that the reader refuses and the schema admits to the rule that makes
// it so.
var validateOnly = map[string]string{
	"inst:.ocpp removed":                                        "device-items",
	"inst:.profiles removed":                                    "device-items",
	"inst:ocpp.listen removed":                                  "device-items",
	"inst:loads.[].charge_point_id removed":                     "device-items",
	"inst:loads.[].type removed":                                "one-of-type-profile",
	"inst:loads.[].profile removed":                             "one-of-type-profile",
	"inst:loads.[].draw.topic removed":                          "draw-binding",
	"inst:loads.[].draw.unit removed":                           "draw-binding",
	"inst:loads.[].progress_rate removed":                       "progress-rate",
	"inst:loads.[].protections.stop_period removed":             "stop-limits",
	"inst:site.battery removed":                                 "battery",
	"inst:site.battery.state_of_charge removed":                 "battery",
	"inst:standing_policy.demands.[].from_battery removed":      "battery",
	"inst:standing_policy.demands.[].target_kwh removed":        "policy-references",
	"inst:standing_policy.demands removed":                      "policy-references",
	"inst:standing_policy.forced_runs removed":                  "policy-references",
	"inst:standing_policy.priority removed":                     "policy-references",
	"inst:standing_policy.priority.[].battery removed":          "policy-references",
	"inst:standing_policy.priority.[].demand removed":           "policy-references",
	"inst:standing_policy.priority.[].load removed":             "policy-references",
	"inst:standing_policy.priority.[].group removed":            "policy-references",
	"inst:standing_policy.priority.[].group.[].battery removed": "policy-references",
	"inst:standing_policy.priority.[].group.[].demand removed":  "policy-references",
	"inst:standing_policy.priority.[].group.[].load removed":    "policy-references",
	"inst:standing_policy.forced_runs.[].bound removed":         "forced-run-bound",
	"inst:standing_policy.forced_runs.[].duration removed":      "forced-run-bound",
	"inst:standing_policy.forced_runs.[].energy_kwh removed":    "forced-run-bound",
	"inst:recording.location removed":                           "recording",
	"prof:declaration.progress_unit removed":                    "profile-roles",
	"prof:declaration.protections.min_on removed":               "profile-roles",
	"prof:declaration.protections.min_off removed":              "profile-roles",
	"prof:declaration.protections.stop_period removed":          "stop-limits",
	"prof:roles.availability removed":                           "profile-roles",
	"prof:roles.command.on_payload removed":                     "profile-roles",
	"prof:roles.command.off_payload removed":                    "profile-roles",
	"prof:roles.draw removed":                                   "profile-roles",
	"prof:roles.energy removed":                                 "profile-roles",
	"prof:roles.fail_safe_armed removed":                        "profile-roles",
	"prof:roles.fail_safe_refresh removed":                      "profile-roles",
	"prof:roles.fault removed":                                  "profile-roles",
	"prof:roles.progress removed":                               "profile-roles",
	"prof:roles.run_state removed":                              "profile-roles",
	"prof:roles.voltage removed":                                "profile-roles",
}

// DEC-INSTALLATION-CONFIG-STRICT-YAML: the schemas are held in step with the
// reader from the reader's own key tables, not from a list of cases. For every
// key the reader accepts, in every section of the configuration and of the
// profile format, a valid document has the key removed and then given a value
// of the wrong kind, and the schema's verdict equals the reader's: a
// document the reader accepts the schema admits, and one the reader refuses
// the schema refuses, except for the rules named in validateOnly, which
// depend on another item or on a value's size. A key no valid document sets is
// a failure, so no key is left unwalked.
func TestSchemaVerdictEqualsReaderVerdictAtEveryKey(t *testing.T) {
	inst := loadSchema(t, installationSchemaPath)
	prof := loadSchema(t, profileSchemaPath)
	docs := []walkDoc{
		{"compiled-driver load", withTuning(decodeWalk(t, walkConfig)), nil},
		{"continuous profile load", continuousDoc(t), map[string]map[string]any{"heater.yaml": continuousProfile(t)}},
		{"battery listed on its own", ungroupedBattery(t), nil},
		{"profile load drawn from the broker", measuredDoc(t), map[string]map[string]any{"heater.yaml": measuredProfile(t)}},
		{"profile load", decodeWalk(t, walkProfileConfig), map[string]map[string]any{"heater.yaml": decodeWalk(t, walkProfile)}},
	}
	for _, d := range docs {
		if err := d.readErr(t); err != nil {
			t.Fatalf("%s: the reader refuses the starting document: %v", d.name, err)
		}
		if p := inst.Validate(d.config); len(p) > 0 {
			t.Fatalf("%s: the schema refuses the starting document: %v", d.name, p)
		}
		for f, p := range d.profiles {
			if pr := prof.Validate(p); len(pr) > 0 {
				t.Fatalf("%s: the schema refuses the starting profile %s: %v", d.name, f, pr)
			}
		}
	}
	covered := map[string]bool{}
	used := map[string]bool{}
	judge := func(label string, d walkDoc, tree map[string]any, schemaOK bool) {
		readerOK := d.read(t)
		switch {
		case readerOK && !schemaOK:
			t.Errorf("%s: the reader accepts it and the schema refuses it", label)
		case !readerOK && schemaOK && strings.HasSuffix(label, " zero"):
			// The schema's duration pattern cannot say "above zero".
			used["zero-duration"] = true
		case !readerOK && schemaOK:
			if _, ok := validateOnly[label]; !ok {
				t.Errorf("%s: the reader refuses it and the schema admits it", label)
			}
			used[label] = true
		}
	}
	for _, sec := range schemaSections() {
		for _, key := range sec.keys {
			for _, d := range docs {
				schema, files := inst, []string{""}
				if sec.doc == "prof" {
					schema, files = prof, nil
					for f := range d.profiles {
						files = append(files, f)
					}
					slices.Sort(files)
				}
				for _, f := range files {
					root := func(x walkDoc) map[string]any {
						if f == "" {
							return x.config
						}
						return x.profiles[f]
					}
					n := len(nodesAt(root(d), sec.path))
					for i := 0; i < n; i++ {
						if _, ok := nodesAt(root(d), sec.path)[i][key]; !ok {
							continue
						}
						covered[sec.doc+":"+strings.Join(sec.path, ".")+"."+key] = true
						for _, mut := range []string{"removed", "wrong kind", "zero"} {
							c := d.clone(t)
							node := nodesAt(root(c), sec.path)[i]
							switch mut {
							case "removed":
								delete(node, key)
							case "wrong kind":
								node[key] = wrongType(node[key])
							default:
								// A duration of zero, for each value that is one.
								str, _ := node[key].(string)
								if dur, err := time.ParseDuration(str); err != nil || dur == 0 {
									continue
								}
								node[key] = "0s"
							}
							judge(sec.doc+":"+strings.Join(sec.path, ".")+"."+key+" "+mut, c, root(c), len(schema.Validate(root(c))) == 0)
						}
					}
				}
			}
		}
	}
	for _, sec := range schemaSections() {
		for _, key := range sec.keys {
			if k := sec.doc + ":" + strings.Join(sec.path, ".") + "." + key; !covered[k] && unsettable[k] == "" {
				t.Errorf("no valid document sets %s, so the walk cannot judge it", k)
			}
		}
	}
	setup, err := os.ReadFile("../../docs/SETUP.md")
	if err != nil {
		t.Fatal(err)
	}
	for label, rule := range validateOnly {
		if !used[label] {
			t.Errorf("%q is named as validate-only (%s) and the walk no longer meets it", label, rule)
		}
		if _, ok := validateOnlyRules[rule]; !ok {
			t.Errorf("%q names a rule, %q, that is not listed", label, rule)
		}
	}
	if !used["zero-duration"] {
		t.Error("no duration of zero was met that the reader refuses and the schema admits; the zero-duration rule is stale")
	}
	for rule, phrase := range validateOnlyRules {
		if !strings.Contains(string(setup), phrase) {
			t.Errorf("docs/SETUP.md does not list the validate-only rule %s (%q)", rule, phrase)
		}
	}
}

func measuredDoc(t *testing.T) map[string]any {
	t.Helper()
	i := strings.Index(walkProfileConfig, "    draw:\n")
	return decodeWalk(t, walkProfileConfig[:i]+walkMeasuredLoad)
}

func measuredProfile(t *testing.T) map[string]any {
	t.Helper()
	p := decodeWalk(t, walkProfile)
	p["declaration"].(map[string]any)["reports"].(map[string]any)["draw"] = false
	delete(p["roles"].(map[string]any), "draw")
	return p
}

// withTuning sets every tuning value at its built-in default.
func withTuning(m map[string]any) map[string]any {
	tu := map[string]any{}
	for _, e := range tuningRecord {
		switch v := e.def.(type) {
		case time.Duration:
			tu[e.key] = v.String()
		default:
			tu[e.key] = v
		}
	}
	m["tuning"] = tu
	return m
}

// ungroupedBattery is the compiled-driver document with the battery listed on
// its own in the priority list, not as a member of a share group.
func ungroupedBattery(t *testing.T) map[string]any {
	t.Helper()
	m := withTuning(decodeWalk(t, walkConfig))
	m["standing_policy"].(map[string]any)["priority"] = []any{
		map[string]any{"load": "car", "demand": "overnight minimum"},
		map[string]any{"battery": map[string]any{"threshold": []any{map[string]any{"state_of_charge": 50}}}},
		map[string]any{"load": "car", "demand": "free power"},
		map[string]any{"load": "car", "demand": "free energy"},
	}
	return m
}

// continuousDoc is a profile load whose device is commanded across a range, so
// its floor and resolution in watts are the load's to state.
func continuousDoc(t *testing.T) map[string]any {
	t.Helper()
	m := decodeWalk(t, walkProfileConfig)
	l := m["loads"].([]any)[0].(map[string]any)
	delete(l, "on_draw_w")
	l["floor_w"] = 500
	l["resolution_w"] = 100
	return m
}

func continuousProfile(t *testing.T) map[string]any {
	t.Helper()
	p := decodeWalk(t, walkProfile)
	d := p["declaration"].(map[string]any)
	d["shape"], d["min"], d["max"], d["resolution"] = "continuous", 500, 3000, 100
	cmd := p["roles"].(map[string]any)["command"].(map[string]any)
	delete(cmd, "on_payload")
	delete(cmd, "off_payload")
	return p
}
