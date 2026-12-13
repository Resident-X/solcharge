package config

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/Resident-X/solcharge/internal/device"
)

const examplePath = "../../examples/ocpp-charger.yaml"

func readExample(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// DEC-INSTALLATION-CONFIG-STRICT-YAML: the commented example for the charger
// device type passes validation, sets the charger's type, and sets an import
// limit of 0, which the example explains means none.
func TestExampleValidates(t *testing.T) {
	ex := readExample(t)
	in, err := ReadFile(examplePath, device.Compiled())
	if err != nil {
		t.Fatalf("the shipped example is refused:\n%v", err)
	}
	if len(in.Loads()) != 1 || in.Loads()[0].Declaration.Type != device.Charger.Type {
		t.Errorf("the example does not describe one %s load", device.Charger.Type)
	}
	if !strings.Contains(ex, "0 means the site has no import limit") {
		t.Error("the example does not say that an import limit of 0 means none")
	}
}

// DEC-INSTALLATION-CONFIG-STRICT-YAML: every value the example sets has a
// short explanation in a comment directly above it, or above the section it
// opens.
func TestExampleExplainsEveryValue(t *testing.T) {
	lines := strings.Split(readExample(t), "\n")
	key := regexp.MustCompile(`^(\s*)(- )?([a-z_]+):`)
	for i, l := range lines {
		m := key.FindStringSubmatch(l)
		if m == nil || strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		prev := ""
		if i > 0 {
			prev = strings.TrimSpace(lines[i-1])
		}
		explained := strings.HasPrefix(prev, "#") || prev == "-" ||
			strings.HasPrefix(prev, "- #") || strings.HasSuffix(prev, ":") || m[3] == "site" || m[3] == "max_w"
		if !explained {
			t.Errorf("line %d (%s) has no explanation above it", i+1, strings.TrimSpace(l))
		}
	}
}

// DEC-INSTALLATION-CONFIG-STRICT-YAML: the example lists every tuning value
// once, as a commented-out line at its built-in default; uncommented, they
// read back as exactly the built-in tuning record, so they cannot drift.
func TestExampleTuningDefaultsMatchBuiltIn(t *testing.T) {
	ex := readExample(t)
	i := strings.Index(ex, "\n# tuning:\n")
	if i < 0 {
		t.Fatal("the example has no commented-out tuning section")
	}
	var keys []string
	var block strings.Builder
	block.WriteString("tuning:\n")
	value := regexp.MustCompile(`^#   ([a-z_]+): (.+)$`)
	explained := false
	for _, l := range strings.Split(ex[i+len("\n# tuning:\n"):], "\n") {
		if strings.HasPrefix(l, "#   # ") {
			explained = true
			continue
		}
		m := value.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		if !explained {
			t.Errorf("tuning value %s has no explanation above it", m[1])
		}
		explained = false
		keys = append(keys, m[1])
		block.WriteString("  " + m[1] + ": " + m[2] + "\n")
	}
	if !slices.Equal(keys, TuningKeys()) {
		t.Errorf("the example lists tuning values %q, want every one of %q once, in that order", keys, TuningKeys())
	}
	// Read the uncommented block as a file's tuning section would be.
	r := &reader{}
	var doc = mustNode(t, block.String())
	got := readTuning(r.section(doc, doc, "", topKeys).sub("tuning", TuningKeys()))
	if len(r.problems) > 0 {
		t.Fatalf("the commented tuning lines do not read:\n%s", r.problems.Error())
	}
	if got != DefaultTuning() {
		t.Errorf("the example's commented defaults\n%+v\ndiffer from the built-in ones\n%+v", got, DefaultTuning())
	}
	// And the check is real: one changed default is caught.
	r2 := &reader{}
	changed := mustNode(t, strings.Replace(block.String(), "export_margin_w: 100", "export_margin_w: 101", 1))
	if readTuning(r2.section(changed, changed, "", topKeys).sub("tuning", TuningKeys())) == DefaultTuning() {
		t.Error("a changed commented default reads back equal to the built-in one")
	}
}

// DEC-INSTALLATION-CONFIG-STRICT-YAML: each report line gives a place in the
// file and plain words, with no source path or internal identifier.
func TestReportInPlainWords(t *testing.T) {
	rep := refused(t, edit(t, "  hard_limit_a: 40\n", "  hard_limt_a: 40\n", "type: ocpp-charger", "type: nope",
		"    freshness: 50s\n", "    freshness: 0s\n")+"  loss_bound: 1s\n  retry_count: x\n")
	place := regexp.MustCompile(`^line \d+, column \d+: [a-z_\[\]0-9.]+: \S`)
	internal := regexp.MustCompile(`\.go\b|internal/|config\.|device\.|core\.|yaml\.|[A-Z][a-z]+[A-Z]\w*|\bnil\b|\bstruct\b|%!`)
	for _, p := range rep {
		s := p.String()
		if strings.Contains(s, "\n") || !place.MatchString(s) {
			t.Errorf("not one line giving its place in the file: %q", s)
		}
		if m := internal.FindString(s); m != "" {
			t.Errorf("%q names %q, which an installer cannot act on", s, m)
		}
	}
	if n := strings.Count(Report(rep).Error(), "\n") + 1; n != len(rep) {
		t.Errorf("the report has %d lines for %d problems", n, len(rep))
	}
}

// DEC-DEPENDENCIES-ONLY-WHERE-STDLIB-LACKS: the module requires only the
// WebSocket library, the MQTT client, the MQTT broker run inside tests and the
// YAML library, each named in go.mod with why the standard library does not
// cover it. Only the broker link imports the MQTT client; only the in-test
// broker package imports the broker, and no package but a test imports that,
// so the broker never reaches the artefact. No production package imports the
// parity harness or the oracle.
func TestDependenciesAndImports(t *testing.T) {
	mod, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	var reqs []string
	inBlock := false
	for _, l := range strings.Split(string(mod), "\n") {
		l = strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "require ("):
			inBlock = true
		case inBlock && l == ")":
			inBlock = false
		case inBlock && l != "" && !strings.HasPrefix(l, "//") && !strings.HasSuffix(l, "// indirect"):
			reqs = append(reqs, strings.Fields(l)[0])
		case strings.HasPrefix(l, "require "):
			reqs = append(reqs, strings.Fields(l)[1])
		}
	}
	const client, server = "github.com/eclipse/paho.mqtt.golang", "github.com/mochi-mqtt/server/v2"
	if !slices.Equal(reqs, []string{"github.com/coder/websocket", client, server, "go.yaml.in/yaml/v3"}) {
		t.Errorf("the module requires %q, want only the WebSocket library, the MQTT client, the in-test MQTT broker and the YAML library", reqs)
	}
	// Comments read as one text, however they wrap.
	var text strings.Builder
	for _, l := range strings.Split(string(mod), "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "//") {
			text.WriteString(strings.TrimSpace(strings.TrimPrefix(l, "//")) + " ")
		}
	}
	for _, why := range []string{"the Go standard library has no YAML reader", "the Go standard library has no WebSocket implementation",
		"the Go standard library has no MQTT client", "the Go standard library has no MQTT broker"} {
		if !strings.Contains(text.String(), why) {
			t.Errorf("go.mod does not say %q", why)
		}
	}
	err = filepath.WalkDir("../..", func(f string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "engine" || strings.HasPrefix(d.Name(), ".") && f != "../..") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(f, ".go") || strings.HasSuffix(f, "_test.go") {
			return nil
		}
		af, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		dir := filepath.ToSlash(filepath.Dir(f))
		for _, im := range af.Imports {
			path, _ := strconv.Unquote(im.Path.Value)
			switch {
			case strings.HasPrefix(path, client) && !strings.HasSuffix(dir, "internal/broker"):
				t.Errorf("%s imports the MQTT client; only the broker link may", f)
			case strings.HasPrefix(path, server) && !strings.HasSuffix(dir, "internal/broker/brokertest"):
				t.Errorf("%s imports the in-test MQTT broker outside a test", f)
			case strings.HasSuffix(path, "internal/broker/brokertest"):
				t.Errorf("%s imports the in-test broker outside a test", f)
			case strings.HasPrefix(dir, "../../internal/oracle") || strings.HasPrefix(dir, "../../internal/parity"):
			case strings.HasSuffix(path, "internal/parity") || strings.HasSuffix(path, "internal/oracle"):
				t.Errorf("%s imports %s", f, path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func mustNode(t *testing.T, s string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(s), &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Content[0]
}

// uncomment is the example with the commented-out block that opens with the
// line opener (its own indent, then "# key:") made live: the block's lines
// lose their leading "# ", keeping their comments as comments.
func uncomment(t *testing.T, ex, opener string) string {
	t.Helper()
	lines := strings.Split(ex, "\n")
	indent := opener[:strings.Index(opener, "#")]
	at := slices.Index(lines, opener)
	if at < 0 {
		t.Fatalf("the example has no commented-out block %q", opener)
	}
	for i := at; i < len(lines) && strings.HasPrefix(lines[i], indent+"#"); i++ {
		lines[i] = indent + strings.TrimPrefix(lines[i], indent+"# ")
	}
	return strings.Join(lines, "\n")
}

// SOL-RUN-SITE-MEASUREMENT-LINK.C5, DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET:
// the example shows the battery declaration, with its power and optional
// state of charge, and the standing-policy section with the battery
// threshold, each commented out and saying what leaving it unset means. As
// shipped the site has no battery and no threshold; made live, the blocks
// validate and declare a battery with its state of charge and an 80 %
// threshold, and the battery alone, without the policy, validates too.
func TestExampleShowsBatteryAndThreshold(t *testing.T) {
	ex := readExample(t)
	for _, says := range []string{
		"Leave it out where the site has no battery",
		"use sign: inverted where the\n  #   # battery reports charging as positive",
		"Left out, or while its\n  #   # reading is missing or stale, the state of charge is unknown, which\n  #   # never stops a load",
		"a value left out constrains\n# nothing",
		"Left out, the battery claims no surplus: its\n#   # charging goes to loads whether or not its state of charge is known",
		"a load's guaranteed\n#   # draw is served whatever the state of charge",
	} {
		if !strings.Contains(ex, says) {
			t.Errorf("the example does not say %q", says)
		}
	}
	shipped, err := ReadFile(examplePath, device.Compiled())
	if err != nil {
		t.Fatal(err)
	}
	if shipped.Site().Battery.Topic != "" || shipped.Policy().BatteryThresholdSet {
		t.Error("the example as shipped declares a battery or a threshold")
	}
	live := uncomment(t, uncomment(t, ex, "  # battery:"), "# standing_policy:")
	in, rep := Parse([]byte(live), device.Compiled())
	if len(rep) > 0 {
		t.Fatalf("the example's battery and standing-policy blocks, made live, are refused:\n%s", rep.Error())
	}
	st, p := in.Site(), in.Policy()
	if st.Battery.Topic == "" || st.BatterySoC.Topic == "" || st.BatterySoC.Unit != "percent" || !p.BatteryThresholdSet || p.BatteryThresholdPct != 80 {
		t.Errorf("made live, the example reads as battery %+v, state of charge %+v, policy %+v", st.Battery, st.BatterySoC, p)
	}
	if _, rep := Parse([]byte(uncomment(t, ex, "  # battery:")), device.Compiled()); len(rep) > 0 {
		t.Errorf("the example's battery block alone, made live, is refused:\n%s", rep.Error())
	}
}
