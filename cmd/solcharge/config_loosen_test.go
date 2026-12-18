package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// looseCase is one limit of a load's entry judged against what its device type
// declares: the key it is set at (as the report names it), the entry's lines
// that state it, and the verdict the program gives.
type looseCase struct {
	name  string
	key   string
	lines string
	ok    bool
	named string // what the refusal says, where refused
}

// validateSite runs the validate command on the site and gives its exit code
// and all it printed.
func validateSite(t *testing.T, path string) (int, string) {
	t.Helper()
	passwordSet(t)
	var out, errOut bytes.Buffer
	code := run([]string{"validate", path}, &out, &errOut)
	return code, out.String() + errOut.String()
}

func judgeLooseCases(t *testing.T, cases []looseCase, site func(lines string) string) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, "site.yaml")
			text := site(c.lines)
			if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			for name, body := range heaterFiles {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			code, out := validateSite(t, p)
			if c.ok {
				if code != exitOK {
					t.Fatalf("%s: exit %d, want the configuration accepted:\n%s", c.name, code, out)
				}
				return
			}
			if code != exitRefused || !strings.Contains(out, c.key) || !strings.Contains(out, c.named) {
				t.Fatalf("%s: exit %d, want it refused naming %q and %q:\n%s", c.name, code, c.key, c.named, out)
			}
		})
	}
}

// heaterFiles is the profile file the protections cases are given through: a
// device type's protections and fail-safe time reach a configuration only in
// a profile's declaration. It declares each protection the entry may tighten.
var heaterFiles = map[string]string{}

func init() {
	heaterFiles["heater.yaml"] = strings.Replace(heaterProfile, "    min_off: 3m\n", "    min_off: 3m\n    max_stops: 6\n    stop_period: 1h\n", 1)
}

// JRN-CONFIGURE-SITE-001.C4: each device protection (minimum on, minimum off,
// maximum stops, stop period) and the fail-safe time of a load's entry is
// judged against the device type's declaration, through the validate command:
// a value equal to the declared one is accepted, the smallest step tighter is
// accepted and the smallest step looser (a second for a time, a stop for the
// count) is refused naming the key.
func TestConfigurationNeverLoosensDeclaredProtectionsOrFailSafe(t *testing.T) {
	site := func(lines string) string {
		return siteHead + "profiles:\n  heater: heater.yaml\nloads:\n" +
			strings.Replace(heaterLoad, "    hard_limit_a: 10\n", "    hard_limit_a: 10\n"+lines, 1)
	}
	prot := func(k, v string) string { return "    protections:\n      " + k + ": " + v + "\n" }
	const loosen = "loosen"
	judgeLooseCases(t, []looseCase{
		{"min_on equal", "protections.min_on", prot("min_on", "3m"), true, ""},
		{"min_on one second longer", "protections.min_on", prot("min_on", "3m1s"), true, ""},
		{"min_on one second shorter", "loads[0].protections.min_on", prot("min_on", "2m59s"), false, loosen},
		{"min_off equal", "protections.min_off", prot("min_off", "3m"), true, ""},
		{"min_off one second longer", "protections.min_off", prot("min_off", "3m1s"), true, ""},
		{"min_off one second shorter", "loads[0].protections.min_off", prot("min_off", "2m59s"), false, loosen},
		{"max_stops equal", "protections.max_stops", prot("max_stops", "6"), true, ""},
		{"max_stops one fewer", "protections.max_stops", prot("max_stops", "5"), true, ""},
		{"max_stops one more", "loads[0].protections.max_stops", prot("max_stops", "7"), false, loosen},
		{"max_stops none", "loads[0].protections.max_stops", prot("max_stops", "0"), false, loosen},
		{"stop_period equal", "protections.stop_period", prot("stop_period", "1h"), true, ""},
		{"stop_period one second longer", "protections.stop_period", prot("stop_period", "1h0m1s"), true, ""},
		{"stop_period one second shorter", "loads[0].protections.stop_period", prot("stop_period", "59m59s"), false, loosen},
		{"fail_safe_after equal", "fail_safe_after", "    fail_safe_after: 5m\n", true, ""},
		{"fail_safe_after one second sooner", "fail_safe_after", "    fail_safe_after: 4m59s\n", true, ""},
		{"fail_safe_after one second later", "loads[0].fail_safe_after", "    fail_safe_after: 5m1s\n", false, loosen},
	}, site)
}

// JRN-CONFIGURE-SITE-001.C4: a load's commandable range is judged against its
// device type's declared range through the validate command: the ceiling (its
// hard limit) and the floor, a value equal to the declared one is accepted,
// the smallest step (the half amp the device type is commanded in) tighter is
// accepted, and the smallest step looser is refused naming the key.
func TestConfigurationNeverWidensTheDeclaredCommandableRange(t *testing.T) {
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	site := func(lines string) string {
		text := strings.Replace(string(b), "  hard_limit_a: 63\n", "  hard_limit_a: 100\n", 1)
		const at = "    pause_method: zero-limit\n"
		if !strings.Contains(text, at) || !strings.Contains(text, "    hard_limit_a: 32\n") {
			t.Fatal("the example is not as the test expects")
		}
		text = strings.Replace(text, "    hard_limit_a: 32\n", "", 1)
		return strings.Replace(text, at, at+lines, 1)
	}
	limit := func(v string) string { return "    hard_limit_a: " + v + "\n" }
	judgeLooseCases(t, []looseCase{
		{"ceiling equal", "hard_limit_a", limit("80"), true, ""},
		{"ceiling a step lower", "hard_limit_a", limit("79.5"), true, ""},
		{"ceiling a step higher", "loads[0].hard_limit_a", limit("80.5"), false, "at most 80 A"},
		{"floor equal", "floor_a", limit("32") + "    floor_a: 6\n", true, ""},
		{"floor a step higher", "floor_a", limit("32") + "    floor_a: 6.5\n", true, ""},
		{"floor a step lower", "loads[0].floor_a", limit("32") + "    floor_a: 5.5\n", false, "may only be raised"},
		{"fail_safe_after equal", "fail_safe_after", limit("32") + "    fail_safe_after: 5m\n", true, ""},
		{"fail_safe_after one second sooner", "fail_safe_after", limit("32") + "    fail_safe_after: 4m59s\n", true, ""},
		{"fail_safe_after one second later", "loads[0].fail_safe_after", limit("32") + "    fail_safe_after: 5m1s\n", false, "may only be shortened"},
	}, site)
}
