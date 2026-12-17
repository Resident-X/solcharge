package profiledev_test

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/profiledev"
	"github.com/Resident-X/solcharge/internal/simsite"
)

var t0 = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

// widgetProfile is a synthetic continuous device, commanded in watts, that
// names no real device and that no code names.
const widgetProfile = `declaration:
  shape: continuous
  unit: W
  min: 1000
  max: 5000
  resolution: 100
  response_time: 10s
  protections:
    min_on: 0s
    min_off: 0s
  fail_safe:
    after: 60s
    max_level: 1000
  reports:
    run_state: true
    availability: true
    fault: true
    fail_safe_armed: true
    draw: true
    voltage: true
    energy: true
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
  fail_safe_armed:
    topic: armed
    states: {"1": armed, "0": not-armed}
  draw:
    topic: power
    field: p
    unit: W
  voltage:
    topic: volts
    unit: V
  energy:
    topic: energy
    unit: kWh
  command:
    topic: set
    field: level
    scale: 1
  fail_safe_refresh:
    topic: keepalive
    payload: refresh
  identity:
    topic: serial
`

// switchProfile is a synthetic on/off device, with no identity role.
const switchProfile = `declaration:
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
  command:
    topic: set
    on_payload: ON
    off_payload: OFF
  fail_safe_refresh:
    topic: keepalive
    payload: refresh
`

const siteText = `broker:
  url: tcp://broker.invalid:1883
site:
  hard_limit_a: 63
  import_limit_w: 5000
  import_limit_time: 45s
  fallback_grace: 3m
  import_value: 0.30
  export_value: 0.05
  grid:
    topic: meter/grid
    unit: W
    freshness: 50s
    plausible:
      min_w: -20000
      max_w: 20000
  zone: Europe/London
state_dir: STATE
profiles:
  widget: widget.yaml
  switch: switch.yaml
loads:
  - name: wa
    profile: widget
    base_topic: dev/a/
    variant: fixed
    hard_limit_a: 20
    fail_safe_confirm_time: 90s
    draw:
      freshness: 25s
      plausible:
        min_w: -50
        max_w: 5000
  - name: wb
    profile: widget
    base_topic: dev/b/
    variant: fixed
    hard_limit_a: 20
    fail_safe_confirm_time: 90s
    draw:
      freshness: 25s
      plausible:
        min_w: -50
        max_w: 5000
  - name: sw
    profile: switch
    base_topic: dev/s/
    variant: fixed
    hard_limit_a: 10
    fail_safe_confirm_time: 90s
    draw:
      freshness: 25s
      plausible:
        min_w: -50
        max_w: 3000
`

// edit replaces old by to once in the named file of the fixture: the
// configuration ("site.yaml") or a profile file.
type edit struct{ file, old, to string }

// installation writes the configuration and the profile files, each with its
// edits made, into a fresh directory and reads them as the validate command
// does.
func installation(t *testing.T, edits ...edit) *config.Installation {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{"site.yaml": strings.Replace(siteText, "STATE", filepath.Join(dir, "state"), 1),
		"widget.yaml": widgetProfile, "switch.yaml": switchProfile}
	for _, e := range edits {
		if !strings.Contains(files[e.file], e.old) {
			t.Fatalf("%s of the fixture has no %q", e.file, e.old)
		}
		files[e.file] = strings.Replace(files[e.file], e.old, e.to, 1)
	}
	cfg := files["site.yaml"]
	for name, text := range files {
		if name == "site.yaml" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "site.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	inst, err := config.ReadFile(path, device.Compiled())
	if err != nil {
		t.Fatalf("the fixture is refused: %v", err)
	}
	return inst
}

// meter is a site source the test sets.
type meter struct {
	mu   sync.Mutex
	grid site.Reading
}

func (m *meter) Grid() site.Reading {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.grid
}
func (m *meter) PV() site.Reading                 { return site.Reading{} }
func (m *meter) Draw(string) (site.Reading, bool) { return site.Reading{}, false }
func (m *meter) PeakCapW() float64                { return 0 }
func (m *meter) Battery() site.Reading            { return site.Reading{} }
func (m *meter) SoC() site.Reading                { return site.Reading{} }
func (m *meter) BatteryThreshold() site.Threshold { return site.Threshold{} }

// sent is one message the adapter published.
type sent struct {
	Topic   string
	Payload string
	Retain  bool
}

// bus is the in-test broker: it records what the adapter publishes.
type bus struct {
	mu   sync.Mutex
	got  []sent
	down bool
}

func (b *bus) Publish(topic string, payload []byte, retain bool, _ time.Duration) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.down {
		return broker.ErrNotConnected
	}
	b.got = append(b.got, sent{topic, string(payload), retain})
	return nil
}

func (b *bus) all() []sent {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]sent(nil), b.got...)
}

// on is what was published to topic.
func (b *bus) on(topic string) []sent {
	var out []sent
	for _, s := range b.all() {
		if s.Topic == topic {
			out = append(out, s)
		}
	}
	return out
}

func (b *bus) forget() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.got = nil
}

func (b *bus) setDown(down bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.down = down
}

// rig is the adapter, the load interface it sits behind and the in-test
// broker, on one virtual clock.
type rig struct {
	t     *testing.T
	clk   *simsite.Virtual
	inst  *config.Installation
	a     *profiledev.Adapter
	bus   *bus
	site  *meter
	paths load.Paths
}

func newRig(t *testing.T, edits ...edit) *rig {
	t.Helper()
	r := &rig{t: t, clk: simsite.NewVirtual(t0), inst: installation(t, edits...), bus: &bus{}, site: &meter{}}
	r.a = profiledev.New(r.inst, r.clk)
	t.Cleanup(r.a.Close)
	var err error
	if r.paths, err = load.New(r.inst, r.clk, r.site, r.a.Drivers()); err != nil {
		t.Fatal(err)
	}
	r.a.Attach(r.bus)
	r.exportAt()
	return r
}

// exportAt gives the site a fresh export now.
func (r *rig) exportAt() {
	r.site.mu.Lock()
	defer r.site.mu.Unlock()
	r.site.grid = site.Reading{Value: -6000, Received: r.clk.Now()}
}

// msg delivers one message from a device as the broker's intake would.
func (r *rig) msg(topic, payload string) {
	r.t.Helper()
	r.a.Receive(broker.Message{Topic: topic, Payload: []byte(payload)})
}

// replay delivers one message the broker marked retained.
func (r *rig) replay(topic, payload string) {
	r.t.Helper()
	r.a.Receive(broker.Message{Topic: topic, Payload: []byte(payload), Replayed: true})
}

// advance moves virtual time on, with the site's export kept fresh.
func (r *rig) advance(d time.Duration) {
	r.t.Helper()
	for done := time.Duration(0); done < d; done += time.Second {
		r.clk.Advance(time.Second)
		r.exportAt()
	}
	r.a.Quiesce()
}

func (r *rig) report(name string) load.Report {
	r.t.Helper()
	rep, ok := r.paths.Control.Snapshot().Report(name)
	if !ok {
		r.t.Fatalf("no load %s", name)
	}
	return rep
}

// pass issues one command to the named load through the gate and gives what
// the gate passed.
func (r *rig) pass(name string, c load.Command) load.Passed {
	r.t.Helper()
	return r.passOn(r.paths.Control.Snapshot(), name, c)
}

func (r *rig) passOn(snap load.Snapshot, name string, c load.Command) load.Passed {
	r.t.Helper()
	out := r.paths.Control.Pass([]load.Issued{{Load: name, Command: c, Binding: core.BindingMaximum}}, snap, load.Passes{name: true})
	r.a.Quiesce()
	return out[0]
}

// deliver publishes what a healthy device whose topics start with base
// publishes: availability, state, fault, the fail-safe armed, its draw and, for
// a widget, its voltage and its serial.
func (r *rig) deliver(base, drawW string) {
	r.t.Helper()
	r.msg(base+"avail", "online")
	r.msg(base+"fault", "0")
	r.msg(base+"armed", "1")
	if base == "dev/s/" {
		r.msg(base+"state", "off")
		r.msg(base+"power", drawW)
		return
	}
	r.msg(base+"state", `{"mode":"off"}`)
	r.msg(base+"power", `{"p":`+drawW+`}`)
	r.msg(base+"volts", "230")
	r.msg(base+"serial", "SN-"+strings.TrimSuffix(strings.TrimPrefix(base, "dev/"), "/"))
}

// healthy brings every load to a link that is established, read and confirmed
// armed, idle, and the clock a second on.
func (r *rig) healthy() {
	r.t.Helper()
	r.a.Connected()
	r.a.Quiesce()
	r.advance(time.Second)
	for _, b := range []string{"dev/a/", "dev/b/", "dev/s/"} {
		r.deliver(b, "0")
	}
	r.advance(time.Second)
	r.refresh()
}

// refresh keeps the site and the devices' readings fresh.
func (r *rig) refresh() {
	r.exportAt()
}

func has(rep load.Report, k load.ConditionKind) (string, bool) {
	for _, c := range rep.Conditions {
		if c.Kind == k {
			return c.Cause, true
		}
	}
	return "", false
}

// prime lets the gate see the named load stopped, then waits out its declared
// minimum off time, so the next command to run it is judged on its merits.
func (r *rig) prime(name string) {
	r.t.Helper()
	r.pass(name, load.Command{Kind: load.Level})
	r.advance(5 * time.Second)
	r.exportAt()
}

// levels are the levels published to the widget at base, in order.
func (b *bus) levels(topic string) []string {
	var out []string
	for _, s := range b.on(topic) {
		out = append(out, s.Payload)
	}
	return out
}
