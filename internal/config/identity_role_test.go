package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/device"
)

// identityLoad reads the walk fixture's configuration with its profile file
// edited, and gives the first load and the read error.
func identityLoad(t *testing.T, old, to string) (Load, error) {
	t.Helper()
	dir := t.TempDir()
	profile := walkProfile
	if old != "" {
		if !strings.Contains(profile, old) {
			t.Fatalf("the fixture has no %q", old)
		}
		profile = strings.Replace(profile, old, to, 1)
	}
	if err := os.WriteFile(filepath.Join(dir, "heater.yaml"), []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "site.yaml")
	if err := os.WriteFile(path, []byte(walkProfileConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	inst, err := ReadFile(path, device.Compiled())
	if err != nil {
		return Load{}, err
	}
	return inst.Loads()[0], nil
}

// SOL-ONBOARD-PROFILE-ADAPTER.C5, DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES: the
// identity role is parsed like the other roles, with the load's base topic
// joined in front, and checked like them; a profile without it stays valid.
func TestIdentityRoleIsParsedCheckedAndOptional(t *testing.T) {
	l, err := identityLoad(t, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := l.Roles["identity"]; !ok || r.Topic != "home/heater/serial" || r.Field != "id" {
		t.Errorf("the identity role is %+v, want topic home/heater/serial, field id", r)
	}
	// optional
	l, err = identityLoad(t, "  identity:\n    topic: serial\n    field: id\n", "")
	if err != nil {
		t.Fatalf("a profile without an identity role is refused: %v", err)
	}
	if _, ok := l.Roles["identity"]; ok {
		t.Error("a profile without an identity role gives the load one")
	}
	// a bare value, no field
	if l, err = identityLoad(t, "    topic: serial\n    field: id\n", "    topic: serial\n"); err != nil || l.Roles["identity"].Field != "" {
		t.Errorf("an identity role with no field: %v, %+v", err, l.Roles["identity"])
	}
	for _, c := range []struct{ name, to, want string }{
		{"a wildcard topic", "    topic: serial/#\n    field: id\n", "wildcard"},
		{"no topic", "    field: id\n", "roles.identity.topic"},
		{"an unknown item", "    topic: serial\n    field: id\n    unit: W\n", "roles.identity.unit"},
		{"a repeated item", "    topic: serial\n    topic: serial\n", "repeated"},
	} {
		_, err := identityLoad(t, "    topic: serial\n    field: id\n", c.to)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want it refused naming %q", c.name, err, c.want)
		}
	}
}
