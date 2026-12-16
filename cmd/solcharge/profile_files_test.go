package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/schemacheck"
)

// A synthetic on/off device that reports progress: a profile that names no
// real device.
const heaterProfile = `declaration:
  shape: discrete
  unit: W
  min: 2000
  max: 2000
  resolution: 1
  response_time: 20s
  protections:
    min_on: 3m
    min_off: 3m
  fail_safe:
    after: 5m
    max_level: 0
  reports:
    run_state: true
    availability: true
    fault: true
    fail_safe_armed: false
    draw: true
    voltage: false
    energy: true
  progress_unit: percent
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
    states: {online: available, offline: unavailable}
  fault:
    topic: fault
    states: {"0": ok, "1": faulted}
  draw:
    topic: power
    unit: W
  energy:
    topic: energy
    unit: kWh
    scale: 1
  progress:
    topic: level
  command:
    topic: set
    on_payload: ON
    off_payload: OFF
  fail_safe_refresh:
    topic: keepalive
    payload: refresh
`

const siteHead = `broker:
  url: tcp://broker.invalid:1883
site:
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
    freshness: 50s
    plausible:
      min_w: -20000
      max_w: 20000
  zone: Europe/London
state_dir: /var/lib/solcharge
`

const heaterLoad = `  - name: heater
    profile: heater
    base_topic: home/heater/
    variant: fixed
    hard_limit_a: 10
    fail_safe_confirm_time: 90s
    progress_rate:
      min_per_hour: 5
      max_per_hour: 50
    draw:
      freshness: 25s
      plausible:
        min_w: -50
        max_w: 3000
`

// profileSite is a configuration directory: the configuration, and the
// profile files by path under it.
type profileSite struct {
	config string
	files  map[string]string
}

func baseSite() profileSite {
	return profileSite{
		config: siteHead + "profiles:\n  heater: heater.yaml\nloads:\n" + heaterLoad,
		files:  map[string]string{"heater.yaml": heaterProfile},
	}
}

// with is the site with old replaced by new in the configuration (file "") or
// in the named profile file; old must occur once.
func (s profileSite) with(t *testing.T, file, old, to string) profileSite {
	t.Helper()
	files := map[string]string{}
	for k, v := range s.files {
		files[k] = v
	}
	text := s.config
	if file != "" {
		text = files[file]
	}
	if n := strings.Count(text, old); n != 1 {
		t.Fatalf("test fixture: %q occurs %d times in %q", old, n, file)
	}
	text = strings.Replace(text, old, to, 1)
	if file == "" {
		return profileSite{config: text, files: files}
	}
	files[file] = text
	return profileSite{config: s.config, files: files}
}

func (s profileSite) write(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range s.files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "site.yaml")
	if err := os.WriteFile(path, []byte(s.config), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// validateAndRun runs the validate command and the control mode on the site
// and gives each one's exit code and output; a driver for the profile's
// device type, if ever made, is noted.
func validateAndRun(t *testing.T, s profileSite) (vCode int, vOut string, rCode int, rOut string, driverMade bool) {
	t.Helper()
	path := s.write(t)
	was, had := drivers["heater"]
	drivers["heater"] = func(*config.Installation, clock.Clock, string, io.Writer) (map[string]load.Driver, func(), error) {
		driverMade = true
		return nil, func() {}, nil
	}
	t.Cleanup(func() {
		if had {
			drivers["heater"] = was
		} else {
			delete(drivers, "heater")
		}
	})
	var vo, ve, ro, re bytes.Buffer
	vCode = run([]string{"validate", path}, &vo, &ve)
	// The control mode only gets as far as the refusal when the file is
	// refused; an accepted file is the adapter's to start.
	if vCode == exitRefused {
		rCode = run([]string{"run", path}, &ro, &re)
	}
	return vCode, vo.String() + ve.String(), rCode, ro.String() + re.String(), driverMade
}

// refusedBy checks the validate command refuses the site naming every want in
// its report, and that the control mode refuses it with the same report and
// controls nothing.
func refusedBy(t *testing.T, s profileSite, wants ...string) string {
	t.Helper()
	vCode, vOut, rCode, rOut, made := validateAndRun(t, s)
	if vCode != exitRefused {
		t.Fatalf("validate exit %d, want %d (refused); output:\n%s", vCode, exitRefused, vOut)
	}
	for _, w := range wants {
		if !strings.Contains(vOut, w) {
			t.Errorf("the report does not name %q:\n%s", w, vOut)
		}
	}
	if rCode != exitRefused || rOut != vOut {
		t.Errorf("the control mode exit %d, report\n%s\nwant it refused with validate's report\n%s", rCode, rOut, vOut)
	}
	if made {
		t.Error("a driver was made for a refused configuration")
	}
	return vOut
}

func acceptedBy(t *testing.T, s profileSite) {
	t.Helper()
	vCode, vOut, _, _, _ := validateAndRun(t, s)
	if vCode != exitOK {
		t.Fatalf("validate exit %d, want %d (valid); output:\n%s", vCode, exitOK, vOut)
	}
}

// REQ-DEVICE-PROFILE-001.C3: the configuration and the profile it names
// are read as one unit; a valid one is accepted.
func TestProfileConfigurationIsAcceptedWhole(t *testing.T) {
	acceptedBy(t, baseSite())
}

// REQ-DEVICE-PROFILE-001.C3: each refusal reason refuses the whole
// configuration through the validate command and the control mode, naming
// the file the problem is in and the path of the item, with a positive and a
// boundary case beside each.
func TestProfileFileProblemsRefuseTheWholeConfiguration(t *testing.T) {
	base := baseSite()
	type c struct {
		name      string
		bad, good profileSite
		wants     []string
	}
	cases := []c{
		{name: "unknown key",
			bad:   base.with(t, "heater.yaml", "    topic: power\n", "    topic: power\n    sclae: 2\n"),
			wants: []string{"heater.yaml", "roles.draw.sclae", "unknown item"}},
		{name: "repeated key",
			bad:   base.with(t, "heater.yaml", "    topic: power\n", "    topic: power\n    topic: power\n"),
			wants: []string{"heater.yaml", "roles.draw.topic", "repeated"}},
		{name: "out-of-range value",
			bad:   base.with(t, "heater.yaml", "  min: 2000\n", "  min: -1\n"),
			wants: []string{"heater.yaml", "declaration.min", "out of range"}},
		{name: "missing file",
			bad:   base.with(t, "", "heater: heater.yaml", "heater: gone.yaml"),
			wants: []string{"profiles.heater", "cannot read the profile file"}},
		{name: "path leaves the directory",
			bad:   base.with(t, "", "heater: heater.yaml", "heater: ../heater.yaml"),
			good:  base.with(t, "", "heater: heater.yaml", "heater: sub/../heater.yaml"),
			wants: []string{"profiles.heater", "leaves the configuration's directory"}},
		{name: "absolute path",
			bad:   base.with(t, "", "heater: heater.yaml", "heater: /etc/heater.yaml"),
			wants: []string{"profiles.heater", "absolute path"}},
		{name: "unknown role",
			bad:   base.with(t, "heater.yaml", "roles:\n", "roles:\n  humidity:\n    topic: h\n"),
			wants: []string{"heater.yaml", "roles.humidity", "unknown item"}},
		{name: "unrecognised unit",
			bad:   base.with(t, "heater.yaml", "    topic: power\n    unit: W\n", "    topic: power\n    unit: MW\n"),
			good:  base.with(t, "heater.yaml", "    topic: power\n    unit: W\n", "    topic: power\n    unit: kW\n"),
			wants: []string{"heater.yaml", "roles.draw.unit", "not allowed"}},
		{name: "unrecognised state meaning",
			bad:   base.with(t, "heater.yaml", "{\"on\": running, \"off\": stopped}", "{\"on\": running, \"off\": idle}"),
			wants: []string{"heater.yaml", "roles.run_state.states.off", "not a meaning the system recognises"}},
		{name: "missing command role",
			bad:   base.with(t, "heater.yaml", "  command:\n    topic: set\n    on_payload: ON\n    off_payload: OFF\n", ""),
			wants: []string{"heater.yaml", "roles.command", "missing"}},
		{name: "missing role for a reported measurement",
			bad:   base.with(t, "heater.yaml", "  draw:\n    topic: power\n    unit: W\n", ""),
			wants: []string{"heater.yaml", "roles.draw", "the declaration says the device reports its draw"}},
		{name: "missing role for a reported state",
			bad:   base.with(t, "heater.yaml", "  fault:\n    topic: fault\n    states: {\"0\": ok, \"1\": faulted}\n", ""),
			wants: []string{"heater.yaml", "roles.fault", "missing"}},
		{name: "missing fail-safe refresh",
			bad:   base.with(t, "heater.yaml", "  fail_safe_refresh:\n    topic: keepalive\n    payload: refresh\n", ""),
			wants: []string{"heater.yaml", "roles.fail_safe_refresh", "missing"}},
		{name: "role for a value declared unreported",
			bad:   base.with(t, "heater.yaml", "roles:\n", "roles:\n  voltage:\n    topic: volts\n    unit: V\n"),
			wants: []string{"heater.yaml", "roles.voltage", "does not report"}},
		{name: "load selects a profile no file provides",
			bad:   base.with(t, "", "    profile: heater\n", "    profile: ghost\n"),
			wants: []string{"loads[0].profile", "ghost"}},
		// REQ-DEVICE-PROFILE-001.C4: nothing that computes is admitted.
		{name: "expression key",
			bad:   base.with(t, "heater.yaml", "    topic: power\n", "    topic: power\n    expr: draw * 2\n"),
			wants: []string{"heater.yaml", "roles.draw.expr", "unknown item"}},
		{name: "template key",
			bad:   base.with(t, "heater.yaml", "    topic: set\n", "    topic: set\n    template: \"{{ level }}\"\n"),
			wants: []string{"heater.yaml", "roles.command.template", "unknown item"}},
		{name: "include key",
			bad:   base.with(t, "heater.yaml", "roles:\n", "include: other.yaml\nroles:\n"),
			wants: []string{"heater.yaml", "include", "unknown item"}},
		// REQ-DEVICE-DECLARATION-001.C1: every declaration is complete.
		{name: "missing response time",
			bad:   base.with(t, "heater.yaml", "  response_time: 20s\n", ""),
			wants: []string{"heater.yaml", "declaration", "response time"}},
		{name: "missing minimum off time of an on/off device",
			bad:   base.with(t, "heater.yaml", "    min_off: 3m\n", ""),
			good:  base.with(t, "heater.yaml", "    min_off: 3m\n", "    min_off: 1s\n"),
			wants: []string{"heater.yaml", "minimum off time"}},
		{name: "missing minimum on time of an on/off device",
			bad:   base.with(t, "heater.yaml", "    min_on: 3m\n", ""),
			wants: []string{"heater.yaml", "minimum on time"}},
		{name: "missing reported state",
			bad:   base.with(t, "heater.yaml", "    fault: true\n", ""),
			wants: []string{"heater.yaml", "reported state fault"}},
		{name: "missing variants",
			bad:   base.with(t, "heater.yaml", "  variants:\n    - name: fixed\n      nominal_v: 230\n      min_v: 200\n      max_v: 255\n", ""),
			wants: []string{"heater.yaml", "variants"}},
		{name: "hard limit above the most the declaration says the device draws",
			bad:   base.with(t, "", "    hard_limit_a: 10\n", "    hard_limit_a: 11\n"),
			wants: []string{"loads[0].hard_limit_a", "looser than device type heater allows"}},
		// OBL-SAFETY-001.C3: a plausible rate of progress.
		{name: "progress rate missing",
			bad:   base.with(t, "", "    progress_rate:\n      min_per_hour: 5\n      max_per_hour: 50\n", ""),
			wants: []string{"loads[0].progress_rate.min_per_hour", "loads[0].progress_rate.max_per_hour", "load heater"}},
		{name: "progress rate minimum equals maximum",
			bad:   base.with(t, "", "      max_per_hour: 50\n", "      max_per_hour: 5\n"),
			good:  base.with(t, "", "      max_per_hour: 50\n", "      max_per_hour: 5.001\n"),
			wants: []string{"loads[0].progress_rate.max_per_hour", "above min_per_hour"}},
		{name: "progress rate zero bound",
			bad:   base.with(t, "", "      min_per_hour: 5\n", "      min_per_hour: 0\n"),
			wants: []string{"loads[0].progress_rate.min_per_hour", "out of range"}},
		{name: "progress rate negative bound",
			bad:   base.with(t, "", "      max_per_hour: 50\n", "      max_per_hour: -3\n"),
			wants: []string{"loads[0].progress_rate.max_per_hour", "out of range"}},
		{name: "progress rate maximum missing",
			bad:   base.with(t, "", "      max_per_hour: 50\n", ""),
			wants: []string{"loads[0].progress_rate.max_per_hour", "missing"}},
		{name: "progress rate for a device that reports no progress",
			bad: base.with(t, "heater.yaml", "  progress_unit: percent\n", "").
				with(t, "heater.yaml", "  progress:\n    topic: level\n", ""),
			wants: []string{"loads[0].progress_rate", "reports no progress"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			refusedBy(t, c.bad, c.wants...)
			if c.good.config != "" {
				acceptedBy(t, c.good)
			}
		})
	}
	// A device that reports no progress is accepted without a rate.
	noProgress := base.with(t, "heater.yaml", "  progress_unit: percent\n", "").
		with(t, "heater.yaml", "  progress:\n    topic: level\n", "").
		with(t, "", "    progress_rate:\n      min_per_hour: 5\n      max_per_hour: 50\n", "")
	acceptedBy(t, noProgress)
}

// REQ-DEVICE-PROFILE-001.C3: one problem in one profile among several valid
// ones names that file alone, and every problem of every file is in the one
// report.
func TestOneBadProfileAmongValidOnesIsNamedAlone(t *testing.T) {
	s := baseSite()
	s.config = strings.Replace(s.config, "profiles:\n  heater: heater.yaml\n", "profiles:\n  heater: heater.yaml\n  spare: spare.yaml\n  broken: broken.yaml\n", 1)
	s.files["spare.yaml"] = strings.Replace(heaterProfile, "    topic: state\n", "    topic: status\n", 1)
	s.files["broken.yaml"] = strings.Replace(heaterProfile, "    topic: power\n", "    topic: power\n    sclae: 2\n", 1)
	out := refusedBy(t, s, "broken.yaml", "roles.draw.sclae")
	if strings.Contains(out, "spare.yaml") || strings.Contains(out, "heater.yaml") || strings.Count(out, "sclae") != 1 {
		t.Errorf("the report names more than the one bad profile:\n%s", out)
	}
	// Two files with a problem each: both in the one report, with the
	// configuration's own problem.
	s.files["spare.yaml"] = strings.Replace(heaterProfile, "  response_time: 20s\n", "", 1)
	s = s.with(t, "", "  zone: Europe/London\n", "  zone: Nowhere/Land\n")
	refusedBy(t, s, "site.zone", "broken.yaml", "spare.yaml", "response time")
}

// DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES: two loads of one device type share
// one profile with only their base topics differing; a load with no base
// topic uses the profile's topics as written, and the base topic is joined
// literally.
func TestLoadsShareAProfileWithTheirOwnBaseTopics(t *testing.T) {
	s := baseSite()
	second := strings.Replace(strings.Replace(heaterLoad, "name: heater", "name: heater2", 1), "    base_topic: home/heater/\n", "", 1)
	third := strings.Replace(strings.Replace(heaterLoad, "name: heater", "name: heater3", 1), "base_topic: home/heater/", "base_topic: other-", 1)
	s.config += second + third
	path := s.write(t)
	in, err := config.ReadFile(path, device.Compiled())
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	ls := in.Loads()
	if len(ls) != 3 {
		t.Fatalf("%d loads, want 3", len(ls))
	}
	for i, want := range []string{"home/heater/set", "set", "other-set"} {
		if got := ls[i].Roles["command"].Topic; got != want || ls[i].Profile != "heater" {
			t.Errorf("load %s: command topic %q on profile %q, want %q on heater", ls[i].Name, got, ls[i].Profile, want)
		}
	}
	if got := ls[0].Roles["run_state"].States["on"]; got != "running" {
		t.Errorf("the meaning of the state value on is %q, want running", got)
	}
	// A load may not carry a base topic or a device type beside the profile
	// it does not select.
	refusedBy(t, s.with(t, "", "    profile: heater\n    base_topic: home/heater/\n", "    profile: heater\n    type: ocpp-charger\n    base_topic: home/heater/\n"), "loads[0].type", "not both")
	refusedBy(t, s.with(t, "", "base_topic: home/heater/", "base_topic: home/+/"), "loads[0].base_topic", "wildcard")
}

// REQ-DEVICE-PROFILE-001.C3: a link in the configuration's directory to a
// file outside it is a path that leaves the directory.
func TestProfilePathThroughALinkOutOfTheDirectoryIsRefused(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "heater.yaml"), []byte(heaterProfile), 0o600); err != nil {
		t.Fatal(err)
	}
	s := baseSite()
	path := s.write(t)
	dir := filepath.Dir(path)
	if err := os.Remove(filepath.Join(dir, "heater.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "heater.yaml"), filepath.Join(dir, "heater.yaml")); err != nil {
		t.Skip("links are not available here")
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"validate", path}, &out, &errOut); code != exitRefused || !strings.Contains(out.String(), "leaves the configuration's directory through a link") {
		t.Errorf("exit %d, report %q; want it refused for the link", code, out.String())
	}
}

func readSchema(t *testing.T, name string) schemacheck.Schema {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "schema", name))
	if err != nil {
		t.Fatal(err)
	}
	s, err := schemacheck.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func decodeYAML(t *testing.T, text string) any {
	t.Helper()
	var doc any
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// DEC-INSTALLATION-CONFIG-STRICT-YAML, REQ-DEVICE-PROFILE-001.C4: a profile and a
// configuration the reader accepts validate against the published schemas, a
// profile carrying an expression-like key does not, and the schema of the
// profile format admits a computation nowhere.
func TestAcceptedProfileAndConfigurationValidateAgainstTheSchemas(t *testing.T) {
	acceptedBy(t, baseSite())
	profSchema, instSchema := readSchema(t, "device-profile.schema.json"), readSchema(t, "solcharge.schema.json")
	if p := profSchema.Validate(decodeYAML(t, heaterProfile)); len(p) > 0 {
		t.Errorf("the accepted profile does not validate against the profile schema:\n%s", strings.Join(p, "\n"))
	}
	if p := instSchema.Validate(decodeYAML(t, baseSite().config)); len(p) > 0 {
		t.Errorf("the accepted configuration does not validate against the schema:\n%s", strings.Join(p, "\n"))
	}
	withExpr := strings.Replace(heaterProfile, "    topic: power\n", "    topic: power\n    expr: draw * 2\n", 1)
	if p := profSchema.Validate(decodeYAML(t, withExpr)); len(p) == 0 {
		t.Error("the profile schema admits a profile with an expression key")
	}
	for _, bad := range []string{
		strings.Replace(heaterProfile, "min_on: 3m", "min_on: soon", 1),
		heaterProfile + "extra: 1\n",
		strings.Replace(heaterProfile, "{\"on\": running, \"off\": stopped}", "{\"on\": idle}", 1),
	} {
		if p := profSchema.Validate(decodeYAML(t, bad)); len(p) == 0 {
			t.Errorf("the profile schema admits a profile it should not:\n%s", bad)
		}
	}
}

// OBL-SAFETY-001.C3, DEC-INSTALLATION-CONFIG-STRICT-YAML: every example
// configuration the release ships is accepted by the validate command and by
// the configuration schema, so one with a load reporting progress carries the
// plausible rate of progress.
func TestEveryShippedExampleValidates(t *testing.T) {
	passwordSet(t)
	examples, err := filepath.Glob("../../examples/*.yaml")
	if err != nil || len(examples) == 0 {
		t.Fatalf("no shipped example configuration found (%v)", err)
	}
	schema := readSchema(t, "solcharge.schema.json")
	for _, ex := range examples {
		var out, errOut bytes.Buffer
		if code := run([]string{"validate", ex}, &out, &errOut); code != exitOK {
			t.Errorf("%s is refused:\n%s%s", ex, out.String(), errOut.String())
		}
		b, _ := os.ReadFile(ex)
		if p := schema.Validate(decodeYAML(t, string(b))); len(p) > 0 {
			t.Errorf("%s does not validate against the schema:\n%s", ex, strings.Join(p, "\n"))
		}
	}
}

// DEC-INSTALLATION-CONFIG-STRICT-YAML: the release carries both schemas, and the
// setup documentation names each and the profile settings.
func TestReleaseCarriesAndDocumentsTheSchemas(t *testing.T) {
	task, err := os.ReadFile("../../Taskfile.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(task), "cp schema/*.json dist/release/schema/") {
		t.Error("the release task does not copy the schemas")
	}
	doc, err := os.ReadFile("../../docs/SETUP.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"schema/solcharge.schema.json", "schema/device-profile.schema.json", "`profile`", "`base_topic`", "`progress_rate`", "profiles:\n"} {
		if !strings.Contains(string(doc), want) {
			t.Errorf("the setup documentation does not mention %s", want)
		}
	}
}
