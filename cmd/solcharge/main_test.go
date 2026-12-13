package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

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
	var out, errOut bytes.Buffer
	if code := run([]string{"run", example}, &out, &errOut); code != exitRefused ||
		!strings.Contains(errOut.String(), "no driver for device type ocpp-charger") {
		t.Fatalf("with no compiled driver: exit %d, %q", code, errOut.String())
	}
	m := loadtest.New(load.Report{})
	drivers["ocpp-charger"] = func(config.Load) (load.Driver, error) { return m, nil }
	defer delete(drivers, "ocpp-charger")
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
		if !p.Valid() || p.Command().W > 0 {
			t.Errorf("the control mode, with no commissioning pass and no site reading, passed %+v", p.Command())
		}
	}
}
