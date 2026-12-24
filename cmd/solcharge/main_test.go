package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/commission"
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
	passwordSet(t)
	var out, errOut bytes.Buffer
	if code := run([]string{"validate", example}, &out, &errOut); code != exitOK {
		t.Fatalf("the example: exit %d, want %d\n%s%s", code, exitOK, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "is valid") {
		t.Errorf("the example's output %q does not say it is valid", out.String())
	}
	// DEC-INSTALLATION-CONFIG-STRICT-YAML: the report states the
	// reorder window in force.
	if !strings.Contains(out.String(), "tuning.recording_reorder_window is 100ms") {
		t.Errorf("the example's output %q does not state the reorder window", out.String())
	}

	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ set, want string }{{"250ms", "is 250ms"}, {"0s", "is 0s"}} {
		d := t.TempDir()
		p := filepath.Join(d, "site.yaml")
		cfg := string(b) + "\ntuning:\n  recording_reorder_window: " + c.set + "\n"
		if err := os.WriteFile(p, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		var o, e bytes.Buffer
		if code := run([]string{"validate", p}, &o, &e); code != exitOK || !strings.Contains(o.String(), "tuning.recording_reorder_window "+c.want) {
			t.Errorf("window %s: exit %d, output %q does not state it", c.set, code, o.String()+e.String())
		}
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
// fastMeter sets the simulated site's meter to read often, in a test of the
// simulation mode on the real clock (DEC-ONE-SIMULATED-SITE).
const fastMeter = "\n\nsimulation:\n  meter_interval: 10ms"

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

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE:
// The control mode runs the control loop over an accepted configuration's
// loads, through their compiled drivers, until it is stopped; with no driver
// for a load's device type it controls nothing and says why.
func TestRunControlsThroughDrivers(t *testing.T) {
	passwordSet(t)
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
	fakeBroker(t, nil)
	getenv = func(k string) (string, bool) { return "pw", k == config.PasswordEnv }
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

// link is a broker connection the control mode was given in a test.
type link struct{ closed bool }

func (l *link) Close() { l.closed = true }

func (l *link) Publish(string, []byte, bool, time.Duration) error { return nil }

// fakeBroker stands in for the site's message broker for one test: each
// connection is recorded and, where deliver is set, handed messages before
// connect returns; the password environment variable reads as unset.
func fakeBroker(t *testing.T, deliver func(func(broker.Message))) (*[]broker.Options, *link) {
	t.Helper()
	var seen []broker.Options
	l := &link{}
	was, wasEnv := connect, getenv
	t.Cleanup(func() { connect, getenv = was, wasEnv })
	getenv = func(string) (string, bool) { return "", false }
	connect = func(o broker.Options, handle func(broker.Message)) (closer, error) {
		seen = append(seen, o)
		if deliver != nil {
			deliver(handle)
		}
		return l, nil
	}
	return &seen, l
}

// DEC-SITE-MEASUREMENTS-FROM-THE-BROKER, REQ-DECISION-TIMING-001.C1: the control mode connects to the broker
// the installation configuration names, with its username and the password
// from the environment or the password file, subscribes to every bound
// measurement's topic, and hands each measurement that arrives to the control
// loop, which decides on it at once; it disconnects when it stops. An
// unreadable password file refuses the run.
func TestRunReadsTheSiteFromTheBroker(t *testing.T) {
	pw := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(pw, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := writeEdited(t, "  password_file: /etc/solcharge/broker-password\n", "  password_file: "+pw+"\n")
	m := loadtest.New(load.Report{})
	runs := 0
	stubDriver(t, func() load.Driver {
		if runs++; runs > 1 {
			return loadtest.New(load.Report{}) // a later run's own
		}
		return m
	})
	var deliver func(broker.Message)
	seen, l := fakeBroker(t, func(h func(broker.Message)) { deliver = h })
	wait := stopped
	defer func() { stopped = wait }()
	before := 0
	stopped = func() {
		before = len(m.Sent())
		deliver(broker.Message{Topic: "site/grid", Payload: []byte(`{"power": -500}`)})
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"run", path}, &out, &errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if len(*seen) != 1 {
		t.Fatalf("%d connections, want 1", len(*seen))
	}
	o := (*seen)[0]
	if o.URL != "tcp://broker.example:1883" || o.Username != "solcharge" || o.Password != "s3cret" || len(o.Topics) < 2 || o.Topics[0] != "site/grid" || o.Topics[1] != "homeassistant/status" || !slices.Contains(o.Topics[2:], "solcharge/load/+/command") {
		t.Errorf("connected with %+v", o)
	}
	if len(m.Sent()) != before+1 {
		t.Errorf("a measurement that arrived was not decided on at once: %d commands before it, %d after", before, len(m.Sent()))
	}
	if !l.closed {
		t.Error("the broker connection was not closed when the control mode stopped")
	}

	getenv = func(k string) (string, bool) { return "from-env", k == config.PasswordEnv }
	stopped = func() {}
	if code := run([]string{"run", path}, &out, &errOut); code != exitOK || (*seen)[1].Password != "from-env" {
		t.Errorf("exit %d; the password from the environment was not used: %+v", code, (*seen)[1])
	}

	getenv = func(string) (string, bool) { return "", false }
	errOut.Reset()
	bad := writeEdited(t, "  password_file: /etc/solcharge/broker-password\n", "  password_file: "+pw+".absent\n")
	out.Reset()
	if code := run([]string{"run", bad}, &out, &errOut); code != exitRefused || !strings.Contains(out.String(), "broker password file") {
		t.Errorf("an unreadable password file: exit %d, %q", code, out.String())
	}
}

// passwordSet makes the password environment variable read as set, so the
// example's password file, which a test host lacks, is not consulted.
func passwordSet(t *testing.T) {
	t.Helper()
	was := getenv
	t.Cleanup(func() { getenv = was })
	getenv = func(k string) (string, bool) { return "x", k == config.PasswordEnv }
}

// JRN-CONFIGURE-SITE-001.C2: the validate command reports a broker password
// file that cannot be read, like any other problem, when the password
// environment variable is unset, and passes it where the variable is set.
func TestValidateReportsUnreadablePasswordFile(t *testing.T) {
	was := getenv
	defer func() { getenv = was }()
	getenv = func(string) (string, bool) { return "", false }
	var out, errOut bytes.Buffer
	if code := run([]string{"validate", example}, &out, &errOut); code != exitRefused || !strings.Contains(out.String(), "broker.password_file") {
		t.Errorf("exit %d, %q: an unreadable password file was not reported", code, out.String())
	}
	out.Reset()
	passwordSet(t)
	if code := run([]string{"validate", example}, &out, &errOut); code != exitOK {
		t.Errorf("exit %d, %q: with the password in the environment", code, out.String())
	}
}

// JRN-CONFIGURE-SITE-001.C2: an unreadable password file is named in the same
// report as every other problem, and counted with them.
func TestValidateNamesPasswordFileWithOtherProblems(t *testing.T) {
	was := getenv
	defer func() { getenv = was }()
	getenv = func(string) (string, bool) { return "", false }
	raw, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	bad := strings.Replace(string(raw), "  hard_limit_a: 63\n", "  hard_limit_a: 63\n  no_such_key: 1\n", 1)
	if bad == string(raw) {
		t.Fatal("example changed: cannot inject a problem")
	}
	path := filepath.Join(t.TempDir(), "site.yaml")
	if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"validate", path}, &out, &errOut); code != exitRefused {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out.String(), "no_such_key") || !strings.Contains(out.String(), "broker.password_file") || !strings.Contains(errOut.String(), "2 problem(s)") {
		t.Errorf("out %q err %q: want both problems named and counted 2", out.String(), errOut.String())
	}
}

// REQ-FRESHNESS-001.C2, DEC-SITE-MEASUREMENTS-FROM-THE-BROKER: a broker that
// cannot be reached at the start does not stop the run: the control loop runs
// with no site reading, so no load is raised; when the broker appears the
// readings arrive and the loop acts on them.
func TestRunStartsWithBrokerUnreachable(t *testing.T) {
	passwordSet(t)
	addr := brokertest.FreeAddress(t)
	path := writeEdited(t, "tcp://broker.example:1883", "tcp://"+addr)
	m := loadtest.New(load.Report{})
	stubDriver(t, func() load.Driver { return m })
	wasRetry, wait := brokerRetry, stopped
	defer func() { brokerRetry, stopped = wasRetry, wait }()
	brokerRetry = 20 * time.Millisecond
	var before, after int
	stopped = func() {
		time.Sleep(300 * time.Millisecond) // several failed attempts, loop running
		for _, p := range m.Sent() {
			if p.Command().W > 0 {
				t.Errorf("with no broker, the loop passed %+v", p.Command())
			}
		}
		before = len(m.Sent())
		b := brokertest.StartAt(t, addr)
		for end := time.Now().Add(10 * time.Second); len(m.Sent()) == before && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			b.Publish(t, "site/grid", []byte(`{"power": -500}`), false)
		}
		after = len(m.Sent())
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"run", path}, &out, &errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if before == 0 {
		t.Error("the control loop did not run while the broker was unreachable")
	}
	if after == before {
		t.Error("the loop did not act on readings once the broker appeared")
	}
	if !strings.Contains(errOut.String(), "Connect failed") {
		t.Errorf("failed attempts were not logged: %q", errOut.String())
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

// The ports freePort may return: above the privileged ports and below the
// lowest ephemeral port of either supported platform (Linux 32768, macOS
// 49152), so no outbound connection of the host can hold one between the pick
// and the program's bind.
const (
	freePortLow  = 10000
	freePortHigh = 32000
)

// givenPorts are ports already handed out, never to be handed out again.
type givenPorts struct {
	sync.Mutex
	used map[int]bool
}

// portsGiven are the ports freePort has returned in this test process, so two
// tests running at once are never handed the same one. A check of the picker
// takes a set of its own, or its verdict would depend on which ports the
// process drew before it (PER-MAINTAINER-001.C2).
var portsGiven = &givenPorts{used: map[int]bool{}}

// freePort is a port on the loopback address nothing listens on, picked at
// random below every platform's ephemeral range and confirmed free by a bind
// on the loopback and the wildcard address (the configurations listen on
// either).
func freePort(t *testing.T) string {
	t.Helper()
	port, err := portsGiven.pick(freePortLow, freePortHigh, rand.IntN, bindFree)
	if err != nil {
		t.Fatal(err)
	}
	return strconv.Itoa(port)
}

// pick draws ports in [lo, hi] with draw until one has not been given and is
// free.
func (g *givenPorts) pick(lo, hi int, draw func(n int) int, free func(port int) bool) (int, error) {
	g.Lock()
	defer g.Unlock()
	for range 1000 {
		p := lo + draw(hi-lo+1)
		if g.used[p] || !free(p) {
			continue
		}
		g.used[p] = true
		return p, nil
	}
	return 0, fmt.Errorf("no free port found in %d-%d", lo, hi)
}

// bindFree is whether the port can be bound on the loopback and wildcard addresses.
func bindFree(port int) bool {
	for _, host := range []string{"127.0.0.1", ""} {
		ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			return false
		}
		_ = ln.Close()
	}
	return true
}

// DEC-SIMULATOR-IS-A-MODE-OF-THE-ARTEFACT, DEC-ONE-SIMULATED-SITE: the
// simulation mode, started explicitly on the same file, connects a simulated
// charger over OCPP-J 1.6 to the system listening on the loopback address
// only, and the simulated site meter's reading, which it serves as the site
// measurement, counts the charger's draw. The simulated charger here has no
// smart charging, so the system, which cannot command it, reports it and
// leaves it drawing its own 32 A.
func TestSimulateRunsASimulatedChargerAgainstTheSystem(t *testing.T) {
	passwordSet(t)
	port := freePort(t)
	path := writeEdited(t, `  listen: ":8887"`, `  listen: ":`+port+`"`+fastMeter)
	was, wasSim := startSimulators, simulated
	defer func() { startSimulators, simulated = was, wasSim }()
	simulated = func(cp *simcp.ChargePoint) { cp.NoSmartCharging(true) }
	// This test is of the control loop in the simulation mode, not of the
	// check, which commission_test.go runs for real in virtual time.
	wasCheck := checkLoad
	defer func() { checkLoad = wasCheck }()
	checkLoad = func(context.Context, commission.Env) commission.Record { return commission.Record{} }
	var s *simsite.Site
	var addr string
	startSimulators = func(inst *config.Installation, clk clock.Clock, site *simsite.Site, at string, f *fleet) (func(), error) {
		s, addr = site, at
		return was(inst, clk, site, at, f)
	}
	wait := stopped
	defer func() { stopped = wait }()
	want := float64(simHouseW-simSolarW) + 32*230
	errOut := &safeBuf{}
	stopped = func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && (s.Grid().Value != want || !strings.Contains(errOut.String(), "lacks a capability")) {
			time.Sleep(5 * time.Millisecond)
		}
	}
	var out bytes.Buffer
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

// DEC-ONE-SIMULATED-SITE: the simulation mode reads the
// simulated site's meter at the interval the configuration sets for the
// simulated site, every 5 s where it sets none, and refuses one that is not
// positive.
func TestSimulateReadsTheMeterAtTheConfiguredInterval(t *testing.T) {
	passwordSet(t)
	wasCheck, wasStop, wasSim := checkLoad, stopped, startSimulators
	defer func() { checkLoad, stopped, startSimulators = wasCheck, wasStop, wasSim }()
	checkLoad = func(context.Context, commission.Env) commission.Record { return commission.Record{} }
	stopped = func() {}
	startSimulators = func(*config.Installation, clock.Clock, *simsite.Site, string, *fleet) (func(), error) {
		return func() {}, nil
	}
	for _, c := range []struct{ section, every string }{
		{"", "5s"},
		{"\n\nsimulation:\n  meter_interval: 750ms", "750ms"},
		{"\n\nsimulation:\n  meter_interval: 2m", "2m0s"},
	} {
		path := writeEdited(t, `  listen: ":8887"`, `  listen: ":`+freePort(t)+`"`+c.section)
		var out bytes.Buffer
		errOut := &safeBuf{}
		if code := run([]string{"simulate", path}, &out, errOut); code != exitOK {
			t.Fatalf("exit %d: %s", code, errOut.String())
		}
		if want := "the site meter reads every " + c.every + "\n"; !strings.Contains(errOut.String(), want) {
			t.Errorf("the simulation mode did not report %q:\n%s", want, errOut.String())
		}
	}
	for _, v := range []string{"0s", "-1s"} {
		path := writeEdited(t, `  listen: ":8887"`, `  listen: ":8887"`+"\n\nsimulation:\n  meter_interval: "+v)
		var out, errOut bytes.Buffer
		if code := run([]string{"simulate", path}, &out, &errOut); code != exitRefused || !strings.Contains(out.String(), "simulation.meter_interval") {
			t.Errorf("a meter interval of %s: exit %d, want it refused naming simulation.meter_interval:\n%s%s", v, code, out.String(), errOut.String())
		}
	}
}

// DEC-SIMULATOR-IS-A-MODE-OF-THE-ARTEFACT: the control mode never starts a
// simulator.
func TestControlModeNeverStartsASimulator(t *testing.T) {
	fakeBroker(t, nil)
	passwordSet(t)
	path := writeEdited(t, `  listen: ":8887"`, `  listen: "127.0.0.1:`+freePort(t)+`"`)
	was := startSimulators
	defer func() { startSimulators = was }()
	startSimulators = func(*config.Installation, clock.Clock, *simsite.Site, string, *fleet) (func(), error) {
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
	passwordSet(t)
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

// stubDriver compiles, for one test, a charger driver that gives every
// installation's first load the driver mk makes; the compiled driver is
// restored after.
func stubDriver(t *testing.T, mk func() load.Driver) {
	t.Helper()
	was := drivers["ocpp-charger"]
	t.Cleanup(func() { drivers["ocpp-charger"] = was })
	drivers["ocpp-charger"] = func(inst *config.Installation, _ clock.Clock, _ string, _ io.Writer) (map[string]load.Driver, func(), error) {
		return map[string]load.Driver{inst.Loads()[0].Name: mk()}, func() {}, nil
	}
}

// OBL-SAFETY-001.C11, REQ-HA-UNAVAILABLE-001.C1, REQ-HA-UNAVAILABLE-001.C3:
// the control mode publishes to home automation over the one broker link it
// reads the site from, never a second: that link carries a retained will saying
// the system is offline, listens for the home-automation system's birth message,
// and tells the publisher of each connection, while the commissioning check's
// link carries no will.
func TestRunPublishesOverTheOneBrokerLink(t *testing.T) {
	stubDriver(t, func() load.Driver { return loadtest.New(load.Report{}) })
	seen, _ := fakeBroker(t, nil)
	passwordSet(t)
	wait := stopped
	defer func() { stopped = wait }()
	stopped = func() {}
	var out, errOut bytes.Buffer
	if code := run([]string{"run", writeEdited(t, "state_dir: /var/lib/solcharge", "state_dir: "+t.TempDir())}, &out, &errOut); code != exitOK {
		t.Fatalf("exit %d: %s%s", code, out.String(), errOut.String())
	}
	if len(*seen) != 1 {
		t.Fatalf("%d broker connections, want the one", len(*seen))
	}
	o := (*seen)[0]
	if o.Will == nil || o.Will.Topic != "solcharge/status" || string(o.Will.Payload) != "offline" || !o.Will.Retain {
		t.Errorf("the link's will is %+v, want a retained %q on solcharge/status", o.Will, "offline")
	}
	if o.OnConnect == nil {
		t.Error("the publisher is not told of a connection")
	}
	if o.KeepAlive != config.DefaultTuning().BrokerKeepAlive {
		t.Errorf("the link's keepalive is %s, want the configured %s", o.KeepAlive, config.DefaultTuning().BrokerKeepAlive)
	}
}

// OBL-SAFETY-001.C11: the commission command is a client of the running
// system and opens no broker link and no driver of its own, so running it never
// marks the running system offline or takes a device's connection from it.
func TestCommissionCommandOpensNoLinkOfItsOwn(t *testing.T) {
	made := false
	stubDriver(t, func() load.Driver { made = true; return loadtest.New(load.Report{}) })
	seen, _ := fakeBroker(t, nil)
	passwordSet(t)
	path, _ := stateSite(t)
	var out, errOut bytes.Buffer
	if code := run([]string{"commission", path}, &out, &errOut); code != exitRefused {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if len(*seen) != 0 || made {
		t.Errorf("the commission command made %d broker connections and a driver %v, want none", len(*seen), made)
	}
}
