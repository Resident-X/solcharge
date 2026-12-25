package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/profiledev"
	"github.com/Resident-X/solcharge/internal/simprofile"
	"github.com/Resident-X/solcharge/internal/simsite"
	"go.yaml.in/yaml/v3"
)

// A synthetic on/off device, described only by a profile, that reports its
// progress in kWh and no energy: the second control shape beside the shipped
// example's continuous one. It names no real device.
const onOffExampleProfile = `declaration:
  shape: discrete
  unit: W
  min: 2000
  max: 2000
  resolution: 1
  response_time: 20s
  protections:
    min_on: 1s
    min_off: 1s
  fail_safe:
    after: 5m
    max_level: 0
  reports:
    run_state: true
    availability: true
    fault: true
    fail_safe_armed: true
    draw: true
    voltage: false
    energy: false
  progress_unit: kWh
  variants:
    - name: fixed
      nominal_v: 230
      min_v: 200
      max_v: 255
roles:
  run_state:
    topic: state
    states: {"on": running, "off": stopped}
  availability:
    topic: avail
    states: {online: available, offline: unavailable}
  fault:
    topic: fault
    states: {"0": ok, "1": faulted}
  satisfied:
    topic: need
    states: {"1": satisfied, "0": in-need}
  fail_safe_armed:
    topic: armed
    states: {"1": armed, "0": not-armed}
  draw:
    topic: power
    unit: W
  progress:
    topic: progress
  command:
    topic: set
    on_payload: ON
    off_payload: OFF
  fail_safe_refresh:
    topic: keepalive
    payload: refresh
`

// profileTrial is the shipped example configuration of a profile device with a
// second load, of the on/off shape, added, in a directory of its own.
func profileTrial(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cfg, err := os.ReadFile("../../examples/profiles/generic-device.yaml")
	if err != nil {
		t.Fatal(err)
	}
	prof, err := os.ReadFile("../../examples/profiles/generic-device-profile.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(cfg)
	for _, e := range [][2]string{
		{"state_dir: /var/lib/solcharge", "state_dir: " + filepath.Join(dir, "state")},
		{"  generic: generic-device-profile.yaml\n", "  generic: generic-device-profile.yaml\n  onoff: onoff.yaml\n"},
	} {
		if !strings.Contains(text, e[0]) {
			t.Fatalf("the example has no %q", e[0])
		}
		text = strings.Replace(text, e[0], e[1], 1)
	}
	text += `  - name: onoff-device
    profile: onoff
    base_topic: home/onoff/
    variant: fixed
    hard_limit_a: 10
    fail_safe_confirm_time: 2m
    progress_rate:
      min_per_hour: 2
      max_per_hour: 20
    draw:
      freshness: 30s
      plausible:
        min_w: -50
        max_w: 3000
`
	for name, b := range map[string][]byte{"site.yaml": []byte(text), "generic-device-profile.yaml": prof, "onoff.yaml": []byte(onOffExampleProfile)} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "site.yaml")
}

// recordingLink is a broker link that records the topics published on it.
type recordingLink struct {
	mu   sync.Mutex
	pubs []string
}

func (r *recordingLink) Close() {}

func (r *recordingLink) Publish(topic string, _ []byte, _ bool, _ time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pubs = append(r.pubs, topic)
	return nil
}

func (r *recordingLink) topics() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.pubs...)
}

// REQ-DEVICE-SIMULATOR-001.C3, DEC-SIMULATE-COMMISSIONS-EACH-SIMULATED-DEVICE,
// DEC-PROFILE-SIMULATOR-REACHED-IN-PROCESS: the simulation mode starts a
// profile-driven simulated device for each profile load, of either control
// shape, in the one simulated site, commissions each with the real check before
// controlling it, and controls it; it never reaches the site's broker with a
// profile topic.
func TestSimulateCommissionsAndControlsProfileDevicesOfBothShapes(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: commissions two profile devices end to end in virtual time; runs in the daily full run and on demand")
	}
	b, _ := fakeBroker(t, nil)
	rec := &recordingLink{}
	was := connect
	connect = func(o broker.Options, handle func(broker.Message)) (closer, error) {
		if _, err := was(o, handle); err != nil {
			return nil, err
		}
		return rec, nil
	}
	passwordSet(t)
	path := profileTrial(t)
	vclk := simsite.NewVirtual(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC))
	var a *profiledev.Adapter
	var fleet *simprofile.Fleet
	advance := func(d time.Duration) {
		for done := time.Duration(0); done < d; done += time.Second {
			a.Quiesce()
			vclk.Advance(time.Second)
			a.Quiesce()
		}
	}
	wasClock, wasStop, wasProf := runClock, stopped, simulatedProfiles
	defer func() { runClock, stopped, simulatedProfiles = wasClock, wasStop, wasProf }()
	runClock = func() (clock.Clock, func(time.Duration)) { return vclk, advance }
	simulatedProfiles = func(ad *profiledev.Adapter, f *simprofile.Fleet) { a, fleet = ad, f }
	var drawing float64
	stopped = func() {
		advance(10 * time.Minute)
		drawing = fleet.Device("device").DrawW(vclk.Now())
	}
	var out bytes.Buffer
	errOut := &safeBuf{}
	if code := run([]string{"simulate", path}, &out, errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	log := errOut.String()
	for _, name := range []string{"device", "onoff-device"} {
		if !strings.Contains(log, "load "+name+": commissioning check PASSED") {
			t.Errorf("the simulated profile device of load %s was not commissioned by a passing check:\n%s", name, log)
		}
	}
	// REQ-COMMISSIONING-CHECK-001.C7, .C10: no record claims a disagreement
	// of a comparison that was not made, as the on/off load's has no energy.
	if strings.Contains(log, "do not agree") {
		t.Errorf("a passing record claims a disagreement:\n%s", log)
	}
	if !strings.Contains(log, "controlling the simulated devices from the simulated site") {
		t.Errorf("the control loop did not start on the passes:\n%s", log)
	}
	if drawing <= 500 {
		t.Errorf("the commissioned continuous profile device draws %.0f W, want it raised above its floor\n%s", drawing, log)
	}
	// Nothing the profiles name was ever subscribed to or published on the
	// site's broker: the link it was given carries no profile topic.
	for _, o := range *b {
		for _, topic := range o.Topics {
			if strings.HasPrefix(topic, "home/device/") || strings.HasPrefix(topic, "home/onoff/") {
				t.Errorf("the simulation subscribed to the profile topic %s on the site's broker", topic)
			}
		}
	}
	for _, m := range rec.topics() {
		if strings.HasPrefix(m, "home/device/") || strings.HasPrefix(m, "home/onoff/") {
			t.Errorf("the simulation published on the profile topic %s on the site's broker", m)
		}
	}
}

// REQ-SELF-CONTAINED-ARTEFACT-001.C2: the synthetic example profile and the
// example configuration that binds it ship in an examples subfolder the release
// copies separately; the configuration passes the validate command and both
// documents pass the published schemas; the profile names no real device; and
// the setup documentation states that a device must publish its fail-safe
// state to be controlled above its floor.
func TestTheExampleProfileShipsValidatedAndDocumented(t *testing.T) {
	passwordSet(t)
	var out, errOut bytes.Buffer
	if code := run([]string{"validate", "../../examples/profiles/generic-device.yaml"}, &out, &errOut); code != exitOK {
		t.Fatalf("the example configuration that binds the profile is refused (exit %d):\n%s", code, out.String())
	}
	for file, schema := range map[string]string{
		"../../examples/profiles/generic-device.yaml":         "solcharge.schema.json",
		"../../examples/profiles/generic-device-profile.yaml": "device-profile.schema.json",
	} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var doc any
		if err := yaml.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		s := readSchema(t, schema)
		if problems := s.Validate(doc); len(problems) > 0 {
			t.Errorf("%s does not validate against %s:\n%s", file, schema, strings.Join(problems, "\n"))
		}
		if strings.Count(string(b), "\n#") < 5 {
			t.Errorf("%s is not commented", file)
		}
	}
	setup, err := os.ReadFile("../../docs/SETUP.md")
	if err != nil {
		t.Fatal(err)
	}
	if doc := strings.Join(strings.Fields(string(setup)), " "); !strings.Contains(doc, "must publish its fail-safe state to be controlled above its floor") {
		t.Error("the setup documentation does not state that a device must publish its fail-safe state to be controlled above its floor")
	}
	task, err := os.ReadFile("../../Taskfile.yml")
	if err != nil {
		t.Fatal(err)
	}
	rel := string(task)[strings.Index(string(task), "\n  release:\n"):]
	if j := strings.Index(rel, "\n\n"); j >= 0 {
		rel = rel[:j]
	}
	if !strings.Contains(rel, "cp examples/profiles/*.yaml dist/release/examples/profiles/") {
		t.Errorf("the release task does not copy the profile examples separately:\n%s", rel)
	}
}
