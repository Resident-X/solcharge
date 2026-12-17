package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/device"
)

func fingerprintOfFile(t *testing.T, file string) string {
	t.Helper()
	in, rep := parse(t, file)
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	return in.Fingerprint()
}

// DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH, DEC-STATE-HOLDS-NO-CREDENTIALS:
// the fingerprint of a configuration is the same for the same content, differs
// for an edit to any other value (a near-miss one digit away included) and a
// comment, and does not depend on, nor contain, a load's password.
func TestFingerprintFollowsContentAndIgnoresCredentials(t *testing.T) {
	base := fingerprintOfFile(t, validFile)
	if !strings.HasPrefix(base, "sha256:") || len(base) != len("sha256:")+64 {
		t.Fatalf("the fingerprint is %q", base)
	}
	if again := fingerprintOfFile(t, validFile); again != base {
		t.Error("the same content has two fingerprints")
	}
	for name, edited := range map[string]string{
		"a changed value":        edit(t, "import_limit_w: 5000", "import_limit_w: 5001"),
		"a tuning value":         edit(t, "export_margin_w: 150", "export_margin_w: 151"),
		"a comment":              edit(t, "state_dir: /var/lib/solcharge", "# a note\nstate_dir: /var/lib/solcharge"),
		"the charge point id":    edit(t, "charge_point_id: cp-1", "charge_point_id: cp-2"),
		"a load's hard limit":    edit(t, "    hard_limit_a: 20", "    hard_limit_a: 19"),
		"a lengthened fail-safe": edit(t, "fail_safe_confirm_time: 90s", "fail_safe_confirm_time: 91s"),
	} {
		if fingerprintOfFile(t, edited) == base {
			t.Errorf("%s did not change the fingerprint", name)
		}
	}
	withPassword := func(pw string) string {
		return edit(t, "    charge_point_id: cp-1\n", "    charge_point_id: cp-1\n    password: "+pw+"\n")
	}
	one, two := fingerprintOfFile(t, withPassword("s3cret-one")), fingerprintOfFile(t, withPassword(`"another secret"`))
	if one != two {
		t.Error("the fingerprint depends on the load's password")
	}
	if one == base {
		t.Error("adding a password key to the file changed nothing in the fingerprint; the credential's presence is content")
	}
	if strings.Contains(one, "s3cret") {
		t.Error("the fingerprint holds the password")
	}
}

// DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES, DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH:
// the fingerprint covers the profile files the configuration names: an edit to
// one, a comment included, changes it, and the same files give the same one.
func TestFingerprintCoversTheProfileFiles(t *testing.T) {
	dir := t.TempDir()
	profile, err := os.ReadFile("../../examples/profiles/generic-device-profile.yaml")
	if err != nil {
		t.Fatal(err)
	}
	site, err := os.ReadFile("../../examples/profiles/generic-device.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "site.yaml")
	read := func(p []byte) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "profile.yaml"), p, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfg, []byte(rewriteProfilePath(string(site))), 0o600); err != nil {
			t.Fatal(err)
		}
		in, err := ReadFile(cfg, device.Compiled())
		if err != nil {
			t.Fatal(err)
		}
		return in.Fingerprint()
	}
	a := read(profile)
	if read(profile) != a {
		t.Error("the same files have two fingerprints")
	}
	if read(append([]byte("# a note\n"), profile...)) == a {
		t.Error("an edit to the profile file did not change the fingerprint")
	}
}

func rewriteProfilePath(site string) string {
	var out []string
	in := false
	for _, l := range strings.Split(site, "\n") {
		if strings.HasPrefix(l, "profiles:") {
			in = true
			out = append(out, l)
			continue
		}
		if in && strings.HasPrefix(l, "  ") && strings.Contains(l, ":") {
			name, _, _ := strings.Cut(strings.TrimSpace(l), ":")
			out = append(out, "  "+name+": profile.yaml")
			continue
		}
		in = false
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

// OBL-SAFETY-001.C3: the most a load can be commanded is its device type's
// maximum within its own hard limit and the site's: the lower of them, and the
// declared maximum where both limits are above it.
func TestCommandCeilingIsTheDeclaredMaximumWithinTheHardLimits(t *testing.T) {
	declared := func() float64 {
		in, rep := parse(t, validFile)
		if len(rep) > 0 {
			t.Fatal(rep.Error())
		}
		return in.Load(0).Declaration.Max
	}()
	for name, c := range map[string]struct {
		edits []string
		want  float64
	}{
		"under the load's hard limit":            {[]string{"    hard_limit_a: 20", "    hard_limit_a: 16"}, 16},
		"under the site's hard limit":            {[]string{"  hard_limit_a: 40", "  hard_limit_a: 12"}, 12},
		"the load's limit the lower of the two":  {[]string{"  hard_limit_a: 40", "  hard_limit_a: 18", "    hard_limit_a: 20", "    hard_limit_a: 14"}, 14},
		"both limits above the declared maximum": {[]string{"  hard_limit_a: 40", "  hard_limit_a: 90", "    hard_limit_a: 20", "    hard_limit_a: 80"}, declared},
	} {
		in, rep := parse(t, edit(t, c.edits...))
		if len(rep) > 0 {
			t.Fatal(name, rep.Error())
		}
		if got := in.CommandCeiling(0); got != c.want {
			t.Errorf("%s: ceiling %v, want %v", name, got, c.want)
		}
	}
}
