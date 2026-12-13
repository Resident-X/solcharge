package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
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
	drivers["ocpp-charger"] = func(config.Load) (load.Driver, error) { called = true; return nil, nil }
	defer delete(drivers, "ocpp-charger")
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
	passwordSet(t)
	var out, errOut bytes.Buffer
	if code := run([]string{"run", example}, &out, &errOut); code != exitRefused ||
		!strings.Contains(errOut.String(), "no driver for device type ocpp-charger") {
		t.Fatalf("with no compiled driver: exit %d, %q", code, errOut.String())
	}
	m := loadtest.New(load.Report{})
	drivers["ocpp-charger"] = func(config.Load) (load.Driver, error) { return m, nil }
	defer delete(drivers, "ocpp-charger")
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
	drivers["ocpp-charger"] = func(config.Load) (load.Driver, error) {
		if runs++; runs > 1 {
			return loadtest.New(load.Report{}), nil // a later run's own
		}
		return m, nil
	}
	defer delete(drivers, "ocpp-charger")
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
	if o.URL != "tcp://broker.example:1883" || o.Username != "solcharge" || o.Password != "s3cret" || len(o.Topics) != 1 || o.Topics[0] != "site/grid" {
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
	drivers["ocpp-charger"] = func(config.Load) (load.Driver, error) { return m, nil }
	defer delete(drivers, "ocpp-charger")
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
