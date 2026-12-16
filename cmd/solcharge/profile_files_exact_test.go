package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
)

// readReport reads the site as the validate command does and returns the
// problems it names, each as "file:path" (the file's base name, or "config"),
// sorted, with the report's text for a message check.
func readReport(t *testing.T, s profileSite) (paths []string, text string, accepted bool) {
	t.Helper()
	_, err := config.ReadFile(s.write(t), device.Compiled())
	if err == nil {
		return nil, "", true
	}
	var rep config.Report
	if !errors.As(err, &rep) {
		t.Fatalf("the refusal is not a report: %v", err)
	}
	for _, p := range rep {
		file := "config"
		if p.File != "" {
			file = filepath.Base(p.File)
		}
		paths = append(paths, file+":"+p.Path)
	}
	slices.Sort(paths)
	return paths, rep.Error(), false
}

// exactly checks the site is refused for exactly the given problems (each
// "file:path", repeated for a path named more than once) and for no other, and
// that the report carries each message fragment.
func exactly(t *testing.T, s profileSite, paths []string, fragments ...string) {
	t.Helper()
	got, text, accepted := readReport(t, s)
	if accepted {
		t.Fatalf("accepted; want refused for %v", paths)
	}
	want := slices.Clone(paths)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("problems named:\n  %s\nwant exactly:\n  %s\nreport:\n%s", strings.Join(got, "\n  "), strings.Join(want, "\n  "), text)
	}
	for _, f := range fragments {
		if !strings.Contains(text, f) {
			t.Errorf("the report does not say %q:\n%s", f, text)
		}
	}
}

// REQ-DEVICE-PROFILE-001.C3, REQ-DEVICE-DECLARATION-001.C1: a profile is
// refused for every problem in it at once: a refused value and the declaration
// items it lacks are all named, and an item whose own value was refused is
// named once, not as lacking too.
func TestEveryProblemOfAProfileIsNamedTogether(t *testing.T) {
	base := baseSite()
	exactly(t,
		base.with(t, "heater.yaml", "  resolution: 1\n", "  resolution: -1\n").
			with(t, "heater.yaml", "  response_time: 20s\n", "").
			with(t, "heater.yaml", "    min_on: 3m\n", ""),
		[]string{"heater.yaml:declaration.resolution", "heater.yaml:declaration", "heater.yaml:declaration"},
		"lacks response time", "lacks minimum on time")
	// A variant with a refused value is not also reported as lacking items; a
	// sibling variant missing one is.
	two := base.with(t, "heater.yaml", "      max_v: 255\n", "      max_v: 255\n    - name: other\n      nominal_v: -1\n      min_v: 200\n")
	exactly(t, two, []string{"heater.yaml:declaration.variants[1].nominal_v"})
	three := base.with(t, "heater.yaml", "      max_v: 255\n", "      max_v: 255\n    - name: other\n      nominal_v: 230\n      min_v: 200\n").
		with(t, "heater.yaml", "  resolution: 1\n", "  resolution: -1\n")
	exactly(t, three, []string{"heater.yaml:declaration.resolution", "heater.yaml:declaration"}, "variant other plausible voltage range")
}

// REQ-DEVICE-PROFILE-001.C3: a refused profile adds no problem about the loads
// that select it, however it is refused; the report names exactly the
// profile's own problems and the load's own.
func TestRefusedProfileAddsNoProblemAboutItsLoads(t *testing.T) {
	base := baseSite()
	cases := []struct {
		name  string
		site  profileSite
		paths []string
	}{
		{"file missing", base.with(t, "", "heater: heater.yaml", "heater: gone.yaml"), []string{"config:profiles.heater"}},
		{"path leaves the directory", base.with(t, "", "heater: heater.yaml", "heater: ../heater.yaml"), []string{"config:profiles.heater"}},
		{"path is a directory", base.with(t, "", "heater: heater.yaml", "heater: sub"), []string{"config:profiles.heater"}},
		{"unit refused", base.with(t, "heater.yaml", "    topic: power\n    unit: W\n", "    topic: power\n    unit: MW\n"),
			[]string{"heater.yaml:roles.draw.unit"}},
		{"shape refused", base.with(t, "heater.yaml", "  shape: discrete\n", "  shape: weird\n"),
			[]string{"heater.yaml:declaration.shape"}},
		{"progress unit refused", base.with(t, "heater.yaml", "  progress_unit: percent\n", "  progress_unit: bogus\n"),
			[]string{"heater.yaml:declaration.progress_unit"}},
		{"protections missing", base.with(t, "heater.yaml", "  protections:\n    min_on: 3m\n    min_off: 3m\n", ""),
			[]string{"heater.yaml:declaration"}},
		{"fail-safe missing", base.with(t, "heater.yaml", "  fail_safe:\n    after: 5m\n    max_level: 0\n", ""),
			[]string{"heater.yaml:declaration", "heater.yaml:declaration", "heater.yaml:declaration"}},
		{"command on a level shape with payloads", base.with(t, "heater.yaml", "  shape: discrete\n  unit: W\n  min: 2000\n  max: 2000\n", "  shape: continuous\n  unit: A\n  min: 6\n  max: 16\n").
			with(t, "", "    hard_limit_a: 10\n", "    hard_limit_a: 10\n"),
			[]string{"heater.yaml:roles.command.off_payload", "heater.yaml:roles.command.on_payload"}},
		{"profile no file provides", base.with(t, "", "    profile: heater\n", "    profile: ghost\n"), []string{"config:loads[0].profile"}},
		{"base topic wildcard beside a refused profile", base.with(t, "", "heater: heater.yaml", "heater: gone.yaml").
			with(t, "", "base_topic: home/heater/", "base_topic: home/+/"),
			[]string{"config:profiles.heater", "config:loads[0].base_topic"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { exactly(t, c.site, c.paths) })
	}
	// The load without a profile still may not carry a base topic.
	paths, text, _ := readReport(t, base.with(t, "", "    profile: heater\n", "    type: ocpp-charger\n"))
	if !slices.Contains(paths, "config:loads[0].base_topic") || !strings.Contains(text, "applies only to a load that selects a device profile") {
		t.Errorf("a base topic on a load of a compiled driver is not refused:\n%s", text)
	}
}

// REQ-DEVICE-DECLARATION-001.C1, REQ-DEVICE-PROFILE-001.C3: each item of the
// declaration is refused when missing or zero through the profile path, with a
// near-miss that is accepted.
func TestProfileDeclarationItemsAreEachRequired(t *testing.T) {
	base := baseSite()
	decl := "declaration"
	cases := []struct {
		name      string
		bad, good profileSite
		paths     []string
		fragment  string
	}{
		{"control shape", base.with(t, "heater.yaml", "  shape: discrete\n", ""), profileSite{}, []string{"heater.yaml:" + decl}, "lacks control shape"},
		{"commandable range", base.with(t, "heater.yaml", "  min: 2000\n", ""), profileSite{},
			[]string{"heater.yaml:" + decl, "heater.yaml:" + decl}, "lacks commandable range"},
		{"protections section", base.with(t, "heater.yaml", "  protections:\n    min_on: 3m\n    min_off: 3m\n", ""), profileSite{}, []string{"heater.yaml:" + decl}, "lacks device protections"},
		{"fail-safe", base.with(t, "heater.yaml", "  fail_safe:\n    after: 5m\n    max_level: 0\n", ""), profileSite{},
			[]string{"heater.yaml:" + decl, "heater.yaml:" + decl, "heater.yaml:" + decl}, "lacks device fail-safe"},
		{"fail-safe lapse", base.with(t, "heater.yaml", "    after: 5m\n", ""), profileSite{}, []string{"heater.yaml:" + decl}, "lacks how soon the device fail-safe engages"},
		{"minimum on time of zero", base.with(t, "heater.yaml", "    min_on: 3m\n", "    min_on: 0s\n"),
			base.with(t, "heater.yaml", "    min_on: 3m\n", "    min_on: 1ns\n"), []string{"heater.yaml:declaration"}, "lacks minimum on time"},
		{"minimum off time of zero", base.with(t, "heater.yaml", "    min_off: 3m\n", "    min_off: 0s\n"),
			base.with(t, "heater.yaml", "    min_off: 3m\n", "    min_off: 1ns\n"), []string{"heater.yaml:declaration"}, "lacks minimum off time"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			exactly(t, c.bad, c.paths, c.fragment)
			if c.good.config != "" {
				acceptedBy(t, c.good)
			}
		})
	}
}

// OBL-SAFETY-001.C3: a plausible rate of progress is finite and positive, the
// minimum below the maximum.
func TestProgressRateBoundsThroughTheLoad(t *testing.T) {
	base := baseSite()
	for name, c := range map[string]struct{ old, to, path string }{
		"maximum not a number":    {"      max_per_hour: 50\n", "      max_per_hour: .nan\n", "config:loads[0].progress_rate.max_per_hour"},
		"maximum infinite":        {"      max_per_hour: 50\n", "      max_per_hour: .inf\n", "config:loads[0].progress_rate.max_per_hour"},
		"minimum not a number":    {"      min_per_hour: 5\n", "      min_per_hour: .nan\n", "config:loads[0].progress_rate.min_per_hour"},
		"minimum negative infite": {"      min_per_hour: 5\n", "      min_per_hour: -.inf\n", "config:loads[0].progress_rate.min_per_hour"},
		"maximum zero":            {"      max_per_hour: 50\n", "      max_per_hour: 0\n", "config:loads[0].progress_rate.max_per_hour"},
	} {
		t.Run(name, func(t *testing.T) { exactly(t, base.with(t, "", c.old, c.to), []string{c.path}, "must be") })
	}
	// Just below the maximum is accepted.
	acceptedBy(t, base.with(t, "", "      min_per_hour: 5\n      max_per_hour: 50\n", "      min_per_hour: 49.999\n      max_per_hour: 50\n"))
}

// DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES: a selection the system could only
// guess at is refused, each with the case beside it that is accepted.
func TestProfileSelectionRefusals(t *testing.T) {
	base := baseSite()
	t.Run("both a type and a profile", func(t *testing.T) {
		exactly(t, base.with(t, "", "    profile: heater\n", "    profile: heater\n    type: ocpp-charger\n"),
			[]string{"config:loads[0].type"}, "not both")
	})
	t.Run("type names a profile", func(t *testing.T) {
		exactly(t, base.with(t, "", "    profile: heater\n", "    type: heater\n"),
			[]string{"config:loads[0].type"}, "select it with profile: heater")
	})
	t.Run("profile named like a compiled type", func(t *testing.T) {
		s := base.with(t, "", "heater: heater.yaml", "ocpp-charger: heater.yaml").with(t, "", "    profile: heater\n", "    profile: ocpp-charger\n")
		exactly(t, s, []string{"config:profiles.ocpp-charger"}, "device type served by a compiled driver")
	})
	t.Run("wildcard in a base topic", func(t *testing.T) {
		for _, w := range []string{"home/+/", "home/#"} {
			exactly(t, base.with(t, "", "home/heater/", w), []string{"config:loads[0].base_topic"}, "wildcard")
		}
	})
	t.Run("wildcard in a role topic", func(t *testing.T) {
		exactly(t, base.with(t, "heater.yaml", "    topic: power\n", "    topic: pow+er\n"), []string{"heater.yaml:roles.draw.topic"}, "wildcard")
		acceptedBy(t, base.with(t, "heater.yaml", "    topic: power\n", "    topic: pow-er\n"))
	})
	t.Run("progress rate for a load that reports no progress", func(t *testing.T) {
		exactly(t, base.with(t, "heater.yaml", "  progress_unit: percent\n", "").with(t, "heater.yaml", "  progress:\n    topic: level\n", ""),
			[]string{"config:loads[0].progress_rate"}, "reports no progress")
	})
}

// REQ-DEVICE-PROFILE-001.C3: a link that stays inside the configuration's
// directory is a path within it.
func TestProfilePathThroughALinkInsideTheDirectoryIsAccepted(t *testing.T) {
	s := baseSite()
	s.files["real/heater-real.yaml"] = heaterProfile
	delete(s.files, "heater.yaml")
	path := s.write(t)
	dir := filepath.Dir(path)
	if err := os.Symlink(filepath.Join(dir, "real", "heater-real.yaml"), filepath.Join(dir, "heater.yaml")); err != nil {
		t.Skip("links are not available here")
	}
	if _, err := config.ReadFile(path, device.Compiled()); err != nil {
		t.Errorf("a link within the directory is refused: %v", err)
	}
}

// DEC-INSTALLATION-CONFIG-STRICT-YAML: the published schemas do not admit a
// document the reader refuses for its structure (a missing section or item, a
// value of the wrong kind or out of its simple range, an unknown key); a
// document the reader accepts the schema admits. Rules between items are the
// validate command's alone and are listed as such.
func TestSchemaAdmitsNothingTheReaderRefusesForItsStructure(t *testing.T) {
	prof := readSchema(t, "device-profile.schema.json")
	inst := readSchema(t, "solcharge.schema.json")
	base := baseSite()
	type m struct {
		name  string
		site  profileSite
		file  string // the profile file changed, or "" for the configuration
		cross bool   // the refusal is a rule between items, which only validate judges
	}
	pm := func(name string, old, to string, cross bool) m {
		return m{name, base.with(t, "heater.yaml", old, to), "heater.yaml", cross}
	}
	rolesAt := strings.Index(heaterProfile, "roles:\n")
	muts := []m{
		pm("no protections", "  protections:\n    min_on: 3m\n    min_off: 3m\n", "", false),
		pm("no fail-safe", "  fail_safe:\n    after: 5m\n    max_level: 0\n", "", false),
		pm("no fail-safe lapse", "    after: 5m\n", "", false),
		pm("no fail-safe level", "    max_level: 0\n", "", false),
		pm("no shape", "  shape: discrete\n", "", false),
		pm("no range", "  min: 2000\n", "", false),
		pm("no resolution", "  resolution: 1\n", "", false),
		pm("no response time", "  response_time: 20s\n", "", false),
		pm("no variants", "  variants:\n    - name: fixed\n      nominal_v: 230\n      min_v: 200\n      max_v: 255\n", "", false),
		pm("no reports", "    fault: true\n", "", false),
		pm("no command", "  command:\n    topic: set\n    on_payload: ON\n    off_payload: OFF\n", "", false),
		pm("no command topic", "    topic: set\n", "", false),
		pm("bad shape", "  shape: discrete\n", "  shape: weird\n", false),
		pm("bad progress unit", "  progress_unit: percent\n", "  progress_unit: bogus\n", false),
		pm("bad duration", "    min_on: 3m\n", "    min_on: soon\n", false),
		pm("zero range", "  min: 2000\n", "  min: 0\n", false),
		pm("negative resolution", "  resolution: 1\n", "  resolution: -1\n", false),
		pm("zero scale", "    unit: kWh\n    scale: 1\n", "    unit: kWh\n    scale: 0\n", false),
		pm("unknown key", "    topic: power\n", "    topic: power\n    sclae: 2\n", false),
		pm("unknown role", "roles:\n", "roles:\n  humidity:\n    topic: h\n", false),
		pm("bad unit", "    topic: power\n    unit: W\n", "    topic: power\n    unit: MW\n", false),
		pm("bad meaning", "{\"on\": running, \"off\": stopped}", "{\"on\": running, \"off\": idle}", false),
		pm("no states", "    states: {\"0\": ok, \"1\": faulted}\n", "", false),
		pm("empty states", "    states: {\"0\": ok, \"1\": faulted}\n", "    states: {}\n", false),
		pm("no topic", "    topic: power\n", "", false),
		pm("wildcard topic", "    topic: power\n", "    topic: pow#er\n", false),
		pm("no refresh payload", "    payload: refresh\n", "", false),
		// Rules between items, which a schema does not state.
		pm("no role for a reported value", "  draw:\n    topic: power\n    unit: W\n", "", true),
		pm("no fail-safe refresh role", "  fail_safe_refresh:\n    topic: keepalive\n    payload: refresh\n", "", true),
		pm("no minimum on time", "    min_on: 3m\n", "", true),
		pm("no payload for an on/off command", "    on_payload: ON\n", "", true),
		pm("minimum above maximum", "  min: 2000\n  max: 2000\n", "  min: 3000\n  max: 2000\n", true),
		pm("progress role without a unit", "  progress_unit: percent\n", "", true),
		pm("role for an unreported value", "roles:\n", "roles:\n  voltage:\n    topic: v\n    unit: V\n", true),
		{"no roles", base.with(t, "heater.yaml", heaterProfile[rolesAt:], "roles: {}\n"), "heater.yaml", false},
		{"no roles section", base.with(t, "heater.yaml", heaterProfile[rolesAt:], ""), "heater.yaml", false},
		{"unreadable duration of zero", base.with(t, "heater.yaml", "    min_on: 3m\n", "    min_on: 0s\n"), "heater.yaml", true},
		{"base topic with a wildcard", base.with(t, "", "home/heater/", "home/+/"), "", false},
		{"progress rate not a number", base.with(t, "", "      max_per_hour: 50\n", "      max_per_hour: fast\n"), "", false},
		{"progress rate zero", base.with(t, "", "      max_per_hour: 50\n", "      max_per_hour: 0\n"), "", false},
		{"load names a profile and a type", base.with(t, "", "    profile: heater\n", "    profile: heater\n    type: ocpp-charger\n"), "", true},
	}
	for _, c := range muts {
		t.Run(c.name, func(t *testing.T) {
			_, _, accepted := readReport(t, c.site)
			text, schema := c.site.config, inst
			if c.file != "" {
				text, schema = c.site.files[c.file], prof
			}
			admitted := len(schema.Validate(decodeYAML(t, text))) == 0
			switch {
			case accepted && !admitted:
				t.Errorf("the reader accepts it and the schema refuses it")
			case !accepted && admitted && !c.cross:
				t.Errorf("the schema admits a document the reader refuses for its structure")
			}
		})
	}
}
