package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// These tests are the fast side of the release walk: they judge, on small
// synthetic releases and on the specs, the checks the walk makes before it
// runs the program, and they run in the fast suite
// (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY).

// fakeRelease writes a release directory whose checksum file is true of it.
func fakeRelease(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{"solcharge": "the released program", "examples/ocpp-charger.yaml": "example", "MQTT.md": "contract"}
	var sums strings.Builder
	for _, name := range []string{"MQTT.md", "examples/ocpp-charger.yaml", "solcharge"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, name), files[name])
		d, err := fileDigest(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		sums.WriteString(d + "  " + name + "\n")
	}
	writeFile(t, filepath.Join(dir, "SHA256SUMS"), sums.String())
	return dir
}

// DEC-RELEASE-WALK-RUNS-THE-RELEASED-BINARY-IN-REAL-TIME: the walk runs only a
// program its release's checksum file vouches for. This is the positive case:
// an unpacked release as built passes, and its identity is the checksum file's
// digest. It would fail if the check rejected a true release or named no
// identity for the evidence.
func TestReleaseWalkAcceptsAReleaseThatMatchesItsChecksumFile(t *testing.T) {
	c, err := checkRelease(fakeRelease(t))
	if err != nil {
		t.Fatalf("a true release is refused: %v", err)
	}
	if len(c.Sums) != 64 {
		t.Fatalf("the release's identity is %q, not a SHA-256", c.Sums)
	}
}

// DEC-RELEASE-WALK-RUNS-THE-RELEASED-BINARY-IN-REAL-TIME: the near-miss, a
// program built from the working tree and put in the release's place, has a
// digest the release's checksum file does not hold; and so for a program the
// file does not list, a file it lists that is gone and a file it does not
// list. Each is refused and the refusal names the file. It would fail if the
// walk ran whatever stood at the program's path.
func TestReleaseWalkRefusesAProgramThatIsNotTheReleasesOwn(t *testing.T) {
	cases := []struct {
		name   string
		break_ func(t *testing.T, dir string)
		names  string
	}{
		{"a program built from the working tree in its place", func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "solcharge"), "built from the working tree")
		}, "solcharge"},
		{"a program the checksum file does not list", func(t *testing.T, dir string) {
			sums := readFile(t, filepath.Join(dir, "SHA256SUMS"))
			var keep []string
			for _, l := range strings.Split(strings.TrimSpace(sums), "\n") {
				if !strings.HasSuffix(l, "  solcharge") {
					keep = append(keep, l)
				}
			}
			writeFile(t, filepath.Join(dir, "SHA256SUMS"), strings.Join(keep, "\n")+"\n")
		}, "program"},
		{"a listed file that is gone", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "MQTT.md")); err != nil {
				t.Fatal(err)
			}
		}, "MQTT.md"},
		{"a file the checksum file does not list", func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "extra"), "x")
		}, "extra"},
		{"one byte of the program changed", func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "solcharge"), "the released programs")
		}, "solcharge"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := fakeRelease(t)
			c.break_(t, dir)
			_, err := checkRelease(dir)
			if err == nil {
				t.Fatal("the walk would run it")
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Fatalf("the refusal does not name %q: %v", c.names, err)
			}
		})
	}
	if _, err := checkRelease(t.TempDir()); err == nil {
		t.Fatal("a directory with no checksum file is taken for a release")
	}
}

// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY, DEC-SUPPORTED-PLATFORMS: the walk is
// skipped, with the reason, in the fast suite and on any platform the release
// does not target; it runs only on linux/amd64 outside the fast suite. Each
// platform that differs from linux/amd64 in one part is the near-miss. It
// would fail if the walk ran in the fast suite or tried the linux program on
// another platform.
func TestReleaseWalkIsSkippedInTheFastSuiteAndOffTheReleasePlatform(t *testing.T) {
	for _, c := range []struct {
		short        bool
		goos, goarch string
		skipped      bool
		says         string
	}{
		{false, "linux", "amd64", false, ""},
		{true, "linux", "amd64", true, "slow"},
		{false, "darwin", "arm64", true, "linux/amd64"},
		{false, "linux", "arm64", true, "linux/arm64"},
		{false, "darwin", "amd64", true, "darwin/amd64"},
		{false, "windows", "amd64", true, "windows/amd64"},
	} {
		got := walkSkipReason(c.short, c.goos, c.goarch)
		if (got != "") != c.skipped || !strings.Contains(got, c.says) {
			t.Errorf("short=%v on %s/%s: skip reason %q, want skipped=%v naming %q", c.short, c.goos, c.goarch, got, c.skipped, c.says)
		}
	}
}

// siteWalks are the journeys the walk walks; the walk fails itself for a site-role
// journey active at release that has none.
func missingWalks(active []string) []string {
	var missing []string
	for _, id := range active {
		if _, ok := journeyWalks[id]; !ok {
			missing = append(missing, id)
		}
	}
	return missing
}

// DEC-MAINTAINER-JOURNEYS-WALKED-AT-THE-RELEASED-COMMIT: the journeys the walk
// must cover are those the specs hold as active and not the maintainer's, and
// each has a walk. A journey with no walk is named, so the walk would fail on
// it. It fails if a site-role journey was added without a walk or the
// maintainer's were taken in.
func TestReleaseWalkEverySiteRoleJourneyActiveAtReleaseHasAWalk(t *testing.T) {
	active, err := siteRoleJourneys(walkRepoRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"JRN-CONFIGURE-SITE-001", "JRN-OUTAGE-001", "JRN-OVERRIDE-001", "JRN-REVIEW-ENERGY-001", "JRN-SESSION-TARGET-001", "JRN-SET-POLICY-001", "JRN-UNATTENDED-DAY-001"}
	if !slices.Equal(active, want) {
		t.Fatalf("the site-role journeys active at release are %v, not %v", active, want)
	}
	if m := missingWalks(active); len(m) != 0 {
		t.Fatalf("journeys with no walk: %v", m)
	}
	if m := missingWalks(append(slices.Clone(active), "JRN-INVENTED-001")); !slices.Equal(m, []string{"JRN-INVENTED-001"}) {
		t.Fatalf("a journey with no walk is not named: %v", m)
	}
}
