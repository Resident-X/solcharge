package main

import (
	"bytes"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/simcp"
	"github.com/Resident-X/solcharge/internal/simsite"
)

const example = "../../examples/ocpp-charger.yaml"

// DEC-INSTALLATION-CONFIG-STRICT-YAML, JRN-CONFIGURE-SITE-001.C1: the validate
// command passes the shipped example and exits with success, and refuses a
// broken file with failure, printing every problem one per line, each giving
// the file and its place in it. It controls nothing: it reads the one file and
// writes nothing beside it.
func TestValidateCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"validate", example}, &out, &errOut); code != exitOK {
		t.Fatalf("the example: exit %d, want %d\n%s%s", code, exitOK, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "is valid") {
		t.Errorf("the example's output %q does not say it is valid", out.String())
	}

	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	broken := strings.Replace(string(b), "  hard_limit_a: 63\n", "  hard_limt_a: 63\n", 1)
	broken = strings.Replace(broken, "    freshness: 60s\n", "    freshness: 0s\n", 1)
	broken = strings.Replace(broken, "    type: ocpp-charger\n", "    type: ocpp-charger\n    type: ocpp-charger\n", 1)
	dir := t.TempDir()
	path := filepath.Join(dir, "site.yaml")
	if err := os.WriteFile(path, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := run([]string{"validate", path}, &out, &errOut); code != exitRefused {
		t.Fatalf("a broken file: exit %d, want %d", code, exitRefused)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	line := regexp.MustCompile(`^` + regexp.QuoteMeta(path) + `: line \d+, column \d+: \S+: .+`)
	for _, l := range lines {
		if !line.MatchString(l) {
			t.Errorf("report line %q does not give the file and its place in it", l)
		}
	}
	for _, want := range []string{"site.hard_limt_a: unknown item", "site.hard_limit_a: missing", "site.grid.freshness: 0s is out of range", "loads[0].type: repeated"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the report does not name %q:\n%s", want, out.String())
		}
	}
	if len(lines) != 4 {
		t.Errorf("%d report lines, want one per problem (4):\n%s", len(lines), out.String())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("validate wrote beside the file: %d entries", len(entries))
	}

	for _, args := range [][]string{nil, {"validate"}, {"validate", "a", "b"}, {"control"}} {
		if code := run(args, &out, &errOut); code != exitUsage {
			t.Errorf("%q: exit %d, want %d", args, code, exitUsage)
		}
	}
	if code := run([]string{"validate", filepath.Join(dir, "absent.yaml")}, &out, &errOut); code != exitRefused {
		t.Errorf("a missing file: exit %d, want %d", code, exitRefused)
	}
}

// writeEdited writes the shipped example with old replaced by new.
func writeEdited(t *testing.T, old, new string) string {
	t.Helper()
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), old) {
		t.Fatalf("the example has no %q", old)
	}
	path := filepath.Join(t.TempDir(), "site.yaml")
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), old, new, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// REQ-LOCAL-TIME-001: the validate command refuses a file with no site zone,
// or one the zone database does not know, naming the item.
func TestValidateNamesZone(t *testing.T) {
	for _, c := range []struct{ to, want string }{
		{"", "site.zone: missing"},
		{"  zone: Atlantis/Lost\n", "site.zone: \"Atlantis/Lost\" is not a time zone"},
	} {
		var out, errOut bytes.Buffer
		path := writeEdited(t, "  zone: Europe/London\n", c.to)
		if code := run([]string{"validate", path}, &out, &errOut); code != exitRefused || !strings.Contains(out.String(), c.want) {
			t.Errorf("exit %d, report %q; want it refused naming %q", code, out.String(), c.want)
		}
	}
}

// DEC-INSTALLATION-CONFIG-STRICT-YAML, DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE:
// the control mode refuses to start control on a file the validate command
// refuses, with the same report.
func TestRunRefusesWhatValidateRefuses(t *testing.T) {
	path := writeEdited(t, "  hard_limit_a: 63\n", "  hard_limt_a: 63\n")
	var vOut, vErr, rOut, rErr bytes.Buffer
	vCode := run([]string{"validate", path}, &vOut, &vErr)
	called := false
	was := drivers["ocpp-charger"]
	drivers["ocpp-charger"] = func(*config.Installation, clock.Clock, string, io.Writer) (map[string]load.Driver, func(), error) {
		called = true
		return nil, func() {}, nil
	}
	defer func() { drivers["ocpp-charger"] = was }()
	rCode := run([]string{"run", path}, &rOut, &rErr)
	if vCode != exitRefused || rCode != exitRefused {
		t.Fatalf("validate exit %d, run exit %d; want both %d", vCode, rCode, exitRefused)
	}
	if vOut.String() != rOut.String() || vErr.String() != rErr.String() || vOut.Len() == 0 {
		t.Errorf("the run command's report\n%s%s\ndiffers from the validate command's\n%s%s", rOut.String(), rErr.String(),
			vOut.String(), vErr.String())
	}
	if called {
		t.Error("a driver was made for a refused configuration")
	}
}

// The control mode runs the control loop over an accepted configuration's
// loads, through their compiled drivers, until it is stopped; with no driver
// for a load's device type it controls nothing and says why.
func TestRunControlsThroughDrivers(t *testing.T) {
	var out, errOut bytes.Buffer
	was := drivers["ocpp-charger"]
	defer func() { drivers["ocpp-charger"] = was }()
	delete(drivers, "ocpp-charger")
	if code := run([]string{"run", example}, &out, &errOut); code != exitRefused ||
		!strings.Contains(errOut.String(), "no driver for device type ocpp-charger") {
		t.Fatalf("with no compiled driver: exit %d, %q", code, errOut.String())
	}
	m := loadtest.New(load.Report{})
	drivers["ocpp-charger"] = func(inst *config.Installation, _ clock.Clock, _ string, _ io.Writer) (map[string]load.Driver, func(), error) {
		return map[string]load.Driver{inst.Loads()[0].Name: m}, func() {}, nil
	}
	wait := stopped
	defer func() { stopped = wait }()
	stopped = func() {}
	if code := run([]string{"run", example}, &out, &errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	sent := m.Sent()
	if len(sent) == 0 {
		t.Fatal("the control loop sent the load nothing")
	}
	for _, p := range sent {
		if p.Command().W > 0 {
			t.Errorf("the control mode, with no commissioning pass and no site reading, passed %+v", p.Command())
		}
	}
}

// DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM: every device type in the
// declaration registry is served by a compiled driver.
func TestEveryDeviceTypeHasACompiledDriver(t *testing.T) {
	for _, d := range device.Compiled().All() {
		if drivers[d.Type] == nil {
			t.Errorf("device type %s has no compiled driver", d.Type)
		}
	}
}

// freePort is a port on the loopback address nothing listens on.
func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return port
}

// DEC-SIMULATOR-IS-A-MODE-OF-THE-ARTEFACT, DEC-ONE-SIMULATED-SITE: the
// simulation mode, started explicitly on the same file, connects a simulated
// charger over OCPP-J 1.6 to the system listening on the loopback address
// only, and the simulated site meter's reading, which it serves as the site
// measurement, counts the charger's draw. The simulated charger here has no
// smart charging, so the system, which cannot command it, reports it and
// leaves it drawing its own 32 A.
func TestSimulateRunsASimulatedChargerAgainstTheSystem(t *testing.T) {
	port := freePort(t)
	path := writeEdited(t, `  listen: ":8887"`, `  listen: ":`+port+`"`)
	was, wasEvery, wasSim := startSimulators, meterEvery, simulated
	defer func() { startSimulators, meterEvery, simulated = was, wasEvery, wasSim }()
	meterEvery = 10 * time.Millisecond
	simulated = func(cp *simcp.ChargePoint) { cp.NoSmartCharging(true) }
	var s *simsite.Site
	var addr string
	startSimulators = func(inst *config.Installation, clk clock.Clock, site *simsite.Site, at string) (func(), error) {
		s, addr = site, at
		return was(inst, clk, site, at)
	}
	wait := stopped
	defer func() { stopped = wait }()
	want := float64(simHouseW-simSolarW) + 32*230
	stopped = func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && s.Grid().Value != want {
			time.Sleep(5 * time.Millisecond)
		}
	}
	var out bytes.Buffer
	errOut := &safeBuf{}
	if code := run([]string{"simulate", path}, &out, errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if addr != "127.0.0.1:"+port {
		t.Errorf("the simulation mode listened at %s, want the loopback address only", addr)
	}
	if got := s.Grid().Value; got != want {
		t.Errorf("the simulated site's reading is %v W, want house less solar plus the charger's 32 A, %v W\n%s",
			got, want, errOut.String())
	}
	if !strings.Contains(errOut.String(), "load charger lacks a capability its device type relies on") {
		t.Errorf("the control loop of the simulation mode did not report the charger:\n%s", errOut.String())
	}
}

// DEC-SIMULATOR-IS-A-MODE-OF-THE-ARTEFACT: the control mode never starts a
// simulator.
func TestControlModeNeverStartsASimulator(t *testing.T) {
	path := writeEdited(t, `  listen: ":8887"`, `  listen: "127.0.0.1:`+freePort(t)+`"`)
	was := startSimulators
	defer func() { startSimulators = was }()
	startSimulators = func(*config.Installation, clock.Clock, *simsite.Site, string) (func(), error) {
		t.Error("the control mode started a simulator")
		return func() {}, nil
	}
	wait := stopped
	defer func() { stopped = wait }()
	stopped = func() {}
	var out, errOut bytes.Buffer
	if code := run([]string{"run", path}, &out, &errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
}

// DEC-SIMULATOR-IS-A-MODE-OF-THE-ARTEFACT, DEC-INSTALLATION-CONFIG-STRICT-YAML:
// what ships with the artefact (its usage and the commented example) tells
// an installer how to start the simulation mode, how a site trial's file
// differs from a real one, and what each charger connection setting means;
// every command and setting it names exists: each command is one the
// artefact runs, and the example, with every commented-out setting outside
// the tuning section set as shown, is accepted.
func TestShippedDocsNameRealCommandsAndSettings(t *testing.T) {
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	ex := string(b)
	for _, want := range []string{"solcharge simulate <your file>", "differs\n# from a real one only in where each device is reached",
		"charge_point_id:", "password:", "pause_method:", "listen:", "call_timeout:", "link_timeout:", "clock_skew_share:"} {
		if !strings.Contains(ex, want) {
			t.Errorf("the example does not say %q", want)
		}
	}
	cmd := regexp.MustCompile(`solcharge ([a-z]+) <`)
	for _, doc := range []string{ex, usage} {
		for _, m := range cmd.FindAllStringSubmatch(doc, -1) {
			if !commands[m[1]] {
				t.Errorf("the documented command %q does not exist", m[1])
			}
		}
	}
	if !strings.Contains(usage, "simulate") || !strings.Contains(usage, "ocpp.listen") {
		t.Errorf("the usage does not tell how to start the simulation mode:\n%s", usage)
	}
	// Every setting the example shows commented out, outside the tuning
	// section, set as shown, reads back.
	body := ex[:strings.Index(ex, "\n# tuning:")]
	setting := regexp.MustCompile(`(?m)^(\s+)# ([a-z_]+: .+)$`)
	uncommented := setting.ReplaceAllString(body, "$1$2") + ex[strings.Index(ex, "\n# tuning:"):]
	path := filepath.Join(t.TempDir(), "site.yaml")
	if err := os.WriteFile(path, []byte(uncommented), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"validate", path}, &out, &errOut); code != exitOK {
		t.Errorf("the example with its optional settings set is refused:\n%s", out.String())
	}
	if !setting.MatchString(body) {
		t.Error("the example shows no optional setting commented out")
	}
	// ocpp.listen, which the usage names, is a setting of the example.
	if !regexp.MustCompile(`(?m)^ocpp:\n(\s+#.*\n)*\s+listen:`).MatchString(ex) {
		t.Error("the example has no ocpp.listen setting")
	}
}

// safeBuf is a buffer that goroutines still logging after a command returns
// may write to while the test reads it.
type safeBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
