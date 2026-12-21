package main

import (
	"bytes"
	elffile "debug/elf"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// elfHeader is the header of an ELF executable of the machine.
func elfHeader(m elffile.Machine) []byte {
	h := make([]byte, 64)
	copy(h, "\x7fELF")
	h[elffile.EI_CLASS], h[elffile.EI_DATA], h[elffile.EI_VERSION] = byte(elffile.ELFCLASS64), byte(elffile.ELFDATA2LSB), 1
	h[16], h[18], h[19], h[20] = byte(elffile.ET_EXEC), byte(m), byte(m>>8), 1
	h[52], h[54] = 64, 56
	return h
}

// fullRelease writes a built release holding every item, and the repository's
// card beside it, and returns both.
func fullRelease(t *testing.T) (release, card string) {
	t.Helper()
	dir := t.TempDir()
	release, card = filepath.Join(dir, "release"), filepath.Join(dir, "repo-card.js")
	files := map[string][]byte{
		"solcharge":                              elfHeader(elffile.EM_X86_64),
		"solcharge-card.js":                      []byte("card\n"),
		"examples/ocpp-charger.yaml":             []byte("loads:\n  - name: car\n    type: ocpp-charger\n"),
		"examples/profiles/generic-profile.yaml": []byte("profile: {}\n"),
		"SETUP.md":                               []byte("setup\n"),
	}
	for name, b := range files {
		p := filepath.Join(release, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(card, []byte("card\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return release, card
}

// REQ-SELF-CONTAINED-ARTEFACT-001.C2: the check over a built release passes a
// release holding the binary for the platform it is deployed on, the card, an
// example configuration for each device type a compiled driver serves, the
// example device profile and the setup documentation; with each of them
// removed in turn, or replaced by something that is not it, it fails naming
// that item and no other.
func TestReleaseContentsCheckNamesEachMissingItem(t *testing.T) {
	release, card := fullRelease(t)
	if m := CheckReleaseContents(release, card); len(m) != 0 {
		t.Fatalf("a complete release was refused: %q", m)
	}
	for _, c := range []struct {
		name   string
		break_ func(string)
		want   string
	}{
		{"binary removed", func(r string) { _ = os.Remove(filepath.Join(r, "solcharge")) }, "linux/amd64 binary solcharge: it is missing"},
		{"binary not a program", func(r string) { _ = os.WriteFile(filepath.Join(r, "solcharge"), []byte("text"), 0o755) }, "it is not an executable program"},
		{"binary for another machine", func(r string) { _ = os.WriteFile(filepath.Join(r, "solcharge"), elfHeader(elffile.EM_AARCH64), 0o755) }, "it is built for EM_AARCH64"},
		{"card removed", func(r string) { _ = os.Remove(filepath.Join(r, "solcharge-card.js")) }, "has no card solcharge-card.js"},
		{"card altered", func(r string) { _ = os.WriteFile(filepath.Join(r, "solcharge-card.js"), []byte("other\n"), 0o644) }, "differs from the repository's copy"},
		{"example removed", func(r string) { _ = os.Remove(filepath.Join(r, "examples", "ocpp-charger.yaml")) }, "no example configuration for the device type ocpp-charger"},
		{"example of another type", func(r string) {
			_ = os.WriteFile(filepath.Join(r, "examples", "ocpp-charger.yaml"), []byte("loads:\n  - type: other-device\n"), 0o644)
		}, "no example configuration for the device type ocpp-charger"},
		{"profile removed", func(r string) { _ = os.Remove(filepath.Join(r, "examples", "profiles", "generic-profile.yaml")) }, "no example device profile"},
		{"setup removed", func(r string) { _ = os.Remove(filepath.Join(r, "SETUP.md")) }, "no setup documentation SETUP.md"},
		{"setup empty", func(r string) { _ = os.WriteFile(filepath.Join(r, "SETUP.md"), nil, 0o644) }, "no setup documentation SETUP.md"},
	} {
		t.Run(c.name, func(t *testing.T) {
			release, card := fullRelease(t)
			c.break_(release)
			m := CheckReleaseContents(release, card)
			if len(m) != 1 || !strings.Contains(m[0], c.want) {
				t.Errorf("the check named %q, want only an item saying %q", m, c.want)
			}
		})
	}
	t.Run("several missing are each named", func(t *testing.T) {
		release, card := fullRelease(t)
		_ = os.Remove(filepath.Join(release, "SETUP.md"))
		_ = os.Remove(filepath.Join(release, "solcharge"))
		if m := CheckReleaseContents(release, card); len(m) != 2 {
			t.Errorf("two missing items were named as %q", m)
		}
	})
}

// REQ-SELF-CONTAINED-ARTEFACT-001.C2: the command run by the release task exits
// 0 on a complete release, and 1 naming each missing item otherwise, 2 for a
// missing flag.
func TestReleaseContentsCommandExitsOnWhatIsMissing(t *testing.T) {
	release, card := fullRelease(t)
	var out, errOut bytes.Buffer
	if code := run([]string{"release-contents", "-release", release, "-card", card}, &out, &errOut); code != 0 {
		t.Fatalf("a complete release: exit %d: %s", code, errOut.String())
	}
	_ = os.Remove(filepath.Join(release, "SETUP.md"))
	out.Reset()
	errOut.Reset()
	if code := run([]string{"release-contents", "-release", release, "-card", card}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "SETUP.md") {
		t.Errorf("a release without its setup documentation: exit %d: %q", code, errOut.String())
	}
	if code := run([]string{"release-contents", "-release", release}, &out, &errOut); code != 2 {
		t.Errorf("no card flag: exit %d, want 2", code)
	}
}
