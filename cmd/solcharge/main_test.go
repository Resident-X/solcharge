package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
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
