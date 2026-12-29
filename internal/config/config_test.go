package config

import (
	"math"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
)

// validFile sets every value a file must set, and one tuning value.
const validFile = `broker:
  url: tcp://broker.invalid:1883
site:
  hard_limit_a: 40
  import_limit_w: 5000
  import_limit_time: 45s
  fallback_grace: 3m
  import_value: 0.30
  export_value: 0.05
  grid:
    topic: meter/grid
    field: power
    unit: W
    freshness: 50s
    plausible:
      min_w: -20000
      max_w: 20000
  zone: Europe/London
ocpp:
  listen: ":8887"
state_dir: /var/lib/solcharge
loads:
  - name: car
    type: ocpp-charger
    variant: single-phase
    hard_limit_a: 20
    fail_safe_confirm_time: 90s
    charge_point_id: cp-1
    draw:
      freshness: 25s
      plausible:
        min_w: -40
        max_w: 9000
tuning:
  export_margin_w: 150
`

// edit returns validFile with old replaced by new; old must occur once.
func edit(t *testing.T, pairs ...string) string {
	t.Helper()
	f := validFile
	for i := 0; i+1 < len(pairs); i += 2 {
		if n := strings.Count(f, pairs[i]); n != 1 {
			t.Fatalf("test fixture: %q occurs %d times", pairs[i], n)
		}
		f = strings.Replace(f, pairs[i], pairs[i+1], 1)
	}
	return f
}

func parse(t *testing.T, file string) (*Installation, Report) {
	t.Helper()
	return Parse([]byte(listed(file)), device.Compiled())
}

// listed is the file with a priority list added, in the order the entries are
// written, for a file whose standing policy lists demands and has none.
func listed(file string) string {
	if !strings.Contains(file, "standing_policy:") || strings.Contains(file, "priority:") {
		return file
	}
	var out string
	for _, m := range regexp.MustCompile(`- name: ([^\n]+)\n\s+load: ([^\n]+)\n`).FindAllStringSubmatch(file, -1) {
		out += "    - {load: " + m[2] + ", demand: " + strings.Trim(m[1], `"`) + "}\n"
	}
	if out == "" {
		return file
	}
	return file + "  priority:\n" + out
}

// refused parses file and checks it is refused, with no installation, and
// that each want (a path and a fragment of its message) is named.
func refused(t *testing.T, file string, want ...[2]string) []Problem {
	t.Helper()
	in, rep := parse(t, file)
	if in != nil || len(rep) == 0 {
		t.Fatalf("the file was accepted (installation %v); want it refused naming %q", in != nil, want)
	}
	for _, w := range want {
		if !slices.ContainsFunc(rep, func(p Problem) bool { return p.Path == w[0] && strings.Contains(p.Message, w[1]) }) {
			t.Errorf("no problem names %s with %q; the report:\n%s", w[0], w[1], rep.Error())
		}
	}
	return rep
}

func accepted(t *testing.T, file string) *Installation {
	t.Helper()
	in, rep := parse(t, file)
	if len(rep) > 0 || in == nil {
		t.Fatalf("the file was refused:\n%s", rep.Error())
	}
	return in
}

var t0 = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

// nominal is no reported voltage: the variant's nominal voltage applies.
var nominal = site.Reading{}

// DEC-INSTALLATION-CONFIG-STRICT-YAML: a file with no problem is read into the
// decision core's configuration with each value it gives; a tuning value it
// leaves out takes its built-in default.
func TestValidFileReadIntoCore(t *testing.T) {
	in := accepted(t, validFile)
	if len(in.Loads()) != 1 {
		t.Fatalf("%d loads read, want 1", len(in.Loads()))
	}
	c := in.CoreConfig(0, nominal, t0)
	def := DefaultTuning()
	for _, x := range []struct {
		name      string
		got, want any
	}{
		{"grid freshness", c.Site.Grid.MaxAge, 50 * time.Second},
		{"grid plausible", [2]float64{c.Site.Grid.Min, c.Site.Grid.Max}, [2]float64{-20000, 20000}},
		{"draw freshness", c.Load.Draw.MaxAge, 25 * time.Second},
		{"draw plausible", [2]float64{c.Load.Draw.Min, c.Load.Draw.Max}, [2]float64{-40, 9000}},
		{"import limit", c.ImportLimitW, 5000.0},
		{"import limit time", c.CapTime, 45 * time.Second},
		{"fallback grace", c.StaleGrace, 3 * time.Minute},
		{"load maximum", c.Control.MaxW, 20 * 230.0},
		{"floor", c.Load.FloorW, 6 * 230.0},
		{"step", c.Control.StepW, 0.5 * 230},
		{"response time", c.Control.ResponseTime, 10 * time.Second},
		{"fail-safe time", c.Load.FailSafeTime, 5 * time.Minute},
		{"fail-safe draw", c.Load.FailSafeW, 6 * 230.0},
		{"export margin set in the file", c.Control.ExportMarginW, 150.0},
		{"start time left out", c.Control.StartTime, def.StartTime},
		{"loss bound left out", c.LossBound, def.LossBound},
		{"hysteresis left out", c.Control.HysteresisW, def.HysteresisA * 230},
	} {
		if x.got != x.want {
			t.Errorf("%s: %v, want %v", x.name, x.got, x.want)
		}
	}
	if in.Loads()[0].FailSafeConfirmTime != 90*time.Second || in.Site().Grid.Topic != "meter/grid" || in.Site().Grid.Field != "power" {
		t.Errorf("values not carried: %+v %+v", in.Loads()[0], in.Site().Grid)
	}
}

// REQ-CONFIG-REFUSED-001.C1, DEC-INSTALLATION-CONFIG-STRICT-YAML: one file
// with a problem of every kind is refused whole, and every problem is named in
// one report by its place in the file.
func TestEveryProblemInOneReport(t *testing.T) {
	reg, err := device.NewRegistry(device.Charger, wattHeater())
	if err != nil {
		t.Fatal(err)
	}
	file := `site:
  hard_limit_a: 40
  import_limt_w: 0
  import_limit_time: 45s
  import_limit_time: 50s
  fallback_grace: -3m
  grid:
    topic: meter/grid
    unit: W
    freshness: 50s
loads:
  - name: car
    type: ocpp-charger
    variant: single-phase
    hard_limit_a: 20
    fail_safe_confirm_time: 90s
    protections:
      min_on: 1m
    step_a: 0
    draw:
      freshness: 25s
      plausible:
        min_w: -40
        max_w: 9000
  - name: water
    type: water-heater
    variant: three-phase
    hard_limit_a: 20
    fail_safe_confirm_time: 90s
    draw:
      freshness: 25s
      plausible: {min_w: -40, max_w: 9000}
  - name: tank
    type: hot-water
tuning:
  loss_bound: 5s
`
	in, rep := Parse([]byte(file), reg)
	if in != nil {
		t.Fatal("a refused file gave an installation: part of it would reach the decision core")
	}
	for _, w := range []struct {
		line int
		path string
		msg  string
	}{
		{3, "site.import_limt_w", "unknown item"},
		{5, "site.import_limit_time", "repeated"},
		{6, "site.fallback_grace", "out of range"},
		{2, "site.import_limit_w", "missing"},
		{8, "site.grid.plausible.min_w", "missing"},
		{19, "loads[0].step_a", "can never run"},
		{31, "loads[1].draw.topic", "no source"},
		{27, "loads[1].variant", "not a variant"},
		{34, "loads[2].type", "not a supported device type"},
		{36, "tuning.loss_bound", "can never run"},
	} {
		if !slices.ContainsFunc(rep, func(p Problem) bool {
			return p.Line == w.line && p.Path == w.path && strings.Contains(p.Message, w.msg)
		}) {
			t.Errorf("line %d %s %q is not in the report:\n%s", w.line, w.path, w.msg, rep.Error())
		}
	}
	// A loosened protection, with a test type that declares one.
	reg2, _ := device.NewRegistry(protectedCharger())
	_, rep = Parse([]byte(strings.Replace(edit(t, "tuning:\n", "    protections:\n      min_on: 1m\ntuning:\n"),
		"type: ocpp-charger", "type: protected-charger", 1)), reg2)
	if !slices.ContainsFunc(rep, func(p Problem) bool { return p.Path == "loads[0].protections.min_on" }) {
		t.Errorf("a loosened protection is not named:\n%s", rep.Error())
	}
	if !sorted(rep) {
		t.Errorf("the report is not in file order:\n%s", rep.Error())
	}
}

func sorted(rep Report) bool {
	return slices.IsSortedFunc(rep, func(a, b Problem) int { return a.Line - b.Line })
}

// REQ-CONFIG-REFUSED-001.C1: a misspelt or repeated item is refused and named,
// at every level of the file.
func TestUnknownAndRepeatedItems(t *testing.T) {
	for _, c := range []struct {
		name, file, path, msg string
	}{
		{"misspelt top level", validFile + "tunning:\n  loss_bound: 2m\n", "tunning", "unknown item"},
		{"misspelt in site", edit(t, "  fallback_grace: 3m\n", "  fallback_grace: 3m\n  fallbak_grace: 3m\n"), "site.fallbak_grace", "unknown item"},
		{"misspelt in a binding", edit(t, "    field: power\n", "    feild: power\n"), "site.grid.feild", "unknown item"},
		{"misspelt in a load", edit(t, "    variant: single-phase\n", "    variant: single-phase\n    hardlimit_a: 10\n"), "loads[0].hardlimit_a", "unknown item"},
		{"misspelt tuning value", validFile + "  export_marjin_w: 20\n", "tuning.export_marjin_w", "unknown item"},
		{"repeated top level", validFile + "tuning:\n  loss_bound: 2m\n", "tuning", "repeated"},
		{"repeated in site", edit(t, "  import_limit_w: 5000\n", "  import_limit_w: 5000\n  import_limit_w: 9000\n"), "site.import_limit_w", "repeated"},
		{"repeated in a load", edit(t, "    hard_limit_a: 20\n", "    hard_limit_a: 20\n    hard_limit_a: 16\n"), "loads[0].hard_limit_a", "repeated"},
		{"repeated in plausible", edit(t, "        max_w: 9000\n", "        max_w: 9000\n        max_w: 9500\n"), "loads[0].draw.plausible.max_w", "repeated"},
	} {
		t.Run(c.name, func(t *testing.T) { refused(t, c.file, [2]string{c.path, c.msg}) })
	}
}

// OBL-SAFETY-001.C3, REQ-CONFIG-REFUSED-001.C2: a file that leaves out any
// value that bounds safety is refused naming each one; none is filled from a
// default. An import limit of 0 means none; an omitted one is refused.
func TestSafetyValuesHaveNoDefault(t *testing.T) {
	required := []struct{ line, path string }{
		{"  hard_limit_a: 40\n", "site.hard_limit_a"},
		{"  import_limit_w: 5000\n", "site.import_limit_w"},
		{"  import_limit_time: 45s\n", "site.import_limit_time"},
		{"  fallback_grace: 3m\n", "site.fallback_grace"},
		{"    freshness: 50s\n", "site.grid.freshness"},
		{"      min_w: -20000\n", "site.grid.plausible.min_w"},
		{"      max_w: 20000\n", "site.grid.plausible.max_w"},
		{"    hard_limit_a: 20\n", "loads[0].hard_limit_a"},
		{"    fail_safe_confirm_time: 90s\n", "loads[0].fail_safe_confirm_time"},
		{"      freshness: 25s\n", "loads[0].draw.freshness"},
		{"        min_w: -40\n", "loads[0].draw.plausible.min_w"},
		{"        max_w: 9000\n", "loads[0].draw.plausible.max_w"},
	}
	for _, r := range required {
		t.Run(r.path, func(t *testing.T) { refused(t, edit(t, r.line, ""), [2]string{r.path, "no default"}) })
	}
	// Every one left out at once: every one named.
	var all []string
	var want [][2]string
	for _, r := range required {
		all = append(all, r.line, "")
		want = append(want, [2]string{r.path, "missing"})
	}
	refused(t, edit(t, all...), want...)
	// A whole section left out names every value it must set.
	refused(t, "loads: []\n", [2]string{"site.hard_limit_a", "missing"}, [2]string{"site.grid.freshness", "missing"})

	in := accepted(t, edit(t, "  import_limit_w: 5000\n", "  import_limit_w: 0\n"))
	if got := in.CoreConfig(0, nominal, t0).ImportLimitW; got != 0 {
		t.Errorf("an import limit of 0 gives the core %g W, want 0 (none)", got)
	}
}

// REQ-COST-COMPONENTS-001.C2, DEC-OBJECTIVE-FORM-FIXED-VALUES-CONFIGURED,
// DEC-ASSUME-FLAT-TARIFF: the site's import and export values are required,
// neither has a default, each is zero or more, and a missing or negative one
// refuses the file naming its key; both reach the core's site configuration.
func TestTariffValuesAreRequiredAndNotNegative(t *testing.T) {
	for _, k := range []string{"import_value", "export_value"} {
		line := map[string]string{"import_value": "  import_value: 0.30\n", "export_value": "  export_value: 0.05\n"}[k]
		refused(t, edit(t, line, ""), [2]string{"site." + k, "no default"})
		refused(t, edit(t, line, "  "+k+": -0.01\n"), [2]string{"site." + k, "out of range"})
		refused(t, edit(t, line, "  "+k+": cheap\n"), [2]string{"site." + k, "number"})
	}
	in := accepted(t, edit(t, "  import_value: 0.30\n", "  import_value: 0\n", "  export_value: 0.05\n", "  export_value: 0\n"))
	if sc := in.CoreConfig(0, nominal, t0).Site; sc.ImportValue != 0 || sc.ExportValue != 0 {
		t.Errorf("values of 0 give the core %g and %g", sc.ImportValue, sc.ExportValue)
	}
	sc := accepted(t, validFile).CoreConfig(0, nominal, t0).Site
	if sc.ImportValue != 0.30 || sc.ExportValue != 0.05 {
		t.Errorf("the core's site configuration has import %g and export %g, want the file's 0.30 and 0.05", sc.ImportValue, sc.ExportValue)
	}
}

// protectedCharger is a test device type that declares device protections.
func protectedCharger() device.Declaration {
	d := device.Charger
	d.Type = "protected-charger"
	d.Protections = &protect.Declared{MinOn: 2 * time.Minute, MinOff: 3 * time.Minute, MaxStops: 6, StopPeriod: time.Hour}
	return d
}

// wattHeater is a test device type commanded only in watts that does not
// report its own draw.
func wattHeater() device.Declaration {
	d := device.Charger
	d.Type = "water-heater"
	d.Unit = device.Watts
	d.Min, d.Max, d.Resolution = 1000, 3600, 100
	d.FailSafe = &device.FailSafe{After: 5 * time.Minute, MaxLevel: 0}
	d.Measurements = []device.Report{{Name: device.MeasureDraw}, {Name: device.MeasureVoltage}, {Name: device.MeasureEnergy}}
	d.Variants = []device.Variant{{Name: "fixed", NominalV: 230, MinV: 200, MaxV: 255, Phases: 1}}
	return d
}

// DEC-DEVICE-TYPE-FIXES-ONLY-WHAT-EVERY-DEVICE-SHARES, OBL-SAFETY-001.C3: a value that tightens
// a declared protection is accepted and used; one that would loosen it is
// refused and named. The declared fail-safe may be shortened, never lengthened.
func TestProtectionsTightenNeverLoosen(t *testing.T) {
	reg, _ := device.NewRegistry(protectedCharger())
	file := func(p string) string {
		return strings.Replace(edit(t, "tuning:\n", strings.ReplaceAll(p, "|", "\n")+"tuning:\n"),
			"type: ocpp-charger", "type: protected-charger", 1)
	}
	in, rep := Parse([]byte(file("    fail_safe_after: 4m|    protections:|      min_on: 3m|      min_off: 3m|      max_stops: 4|      stop_period: 2h|")), reg)
	if len(rep) > 0 {
		t.Fatalf("tightening refused:\n%s", rep.Error())
	}
	want := protect.Declared{MinOn: 3 * time.Minute, MinOff: 3 * time.Minute, MaxStops: 4, StopPeriod: 2 * time.Hour}
	if got := in.CoreConfig(0, nominal, t0); got.Load.Protections != want || got.Load.FailSafeTime != 4*time.Minute {
		t.Errorf("tightened protections %+v fail-safe %s, want %+v and 4m", got.Load.Protections, got.Load.FailSafeTime, want)
	}
	for _, c := range []struct{ set, path string }{
		{"    protections:|      min_on: 1m|", "loads[0].protections.min_on"},
		{"    protections:|      min_off: 2m|", "loads[0].protections.min_off"},
		{"    protections:|      max_stops: 7|", "loads[0].protections.max_stops"},
		{"    protections:|      max_stops: 0|", "loads[0].protections.max_stops"},
		{"    protections:|      stop_period: 30m|", "loads[0].protections.stop_period"},
		{"    fail_safe_after: 6m|", "loads[0].fail_safe_after"},
	} {
		_, rep := Parse([]byte(file(c.set)), reg)
		if !slices.ContainsFunc(rep, func(p Problem) bool { return p.Path == c.path && strings.Contains(p.Message, "loosen") }) {
			t.Errorf("%q: the loosening is not named at %s:\n%s", c.set, c.path, rep.Error())
		}
	}
}

// REQ-CONFIG-REFUSED-001.C3: a load naming a device type the registry does
// not hold, or with no source for its own measured draw, is refused and named.
// A load whose type does not report its draw has a source once its draw is
// bound to a broker topic.
func TestLoadNeedsSupportedTypeAndOwnDraw(t *testing.T) {
	refused(t, edit(t, "type: ocpp-charger", "type: ocpp-chargr"), [2]string{"loads[0].type", "not a supported device type"})
	refused(t, edit(t, "    type: ocpp-charger\n", ""), [2]string{"loads[0].type", "missing"})

	reg, _ := device.NewRegistry(wattHeater())
	heater := edit(t, "type: ocpp-charger", "type: water-heater", "variant: single-phase", "variant: fixed",
		"    hard_limit_a: 20\n", "    hard_limit_a: 10\n")
	_, rep := Parse([]byte(heater), reg)
	if !slices.ContainsFunc(rep, func(p Problem) bool {
		return p.Path == "loads[0].draw.topic" && strings.Contains(p.Message, "no source")
	}) {
		t.Errorf("a load with no source for its draw is not named:\n%s", rep.Error())
	}
	bound := strings.Replace(heater, "      freshness: 25s\n", "      topic: heater/power\n      unit: W\n      freshness: 25s\n", 1)
	if in, rep := Parse([]byte(bound), reg); len(rep) > 0 || in.Loads()[0].Draw.Topic != "heater/power" {
		t.Errorf("a load whose draw is bound to a topic is refused:\n%s", rep.Error())
	}
	// A device profile type is not supported by this version.
	prof := wattHeater()
	prof.Source = device.DeviceProfile
	reg, _ = device.NewRegistry(prof)
	if _, rep := Parse([]byte(bound), reg); !slices.ContainsFunc(rep, func(p Problem) bool { return p.Path == "loads[0].type" }) {
		t.Errorf("a device-profile type is accepted:\n%s", rep.Error())
	}
}

// REQ-CONFIG-REFUSED-001.C4: a load setting with which the load could never
// be started or never confirmed is refused and named; usable values are not
// refused on that account.
func TestNeverRunnableRefused(t *testing.T) {
	for _, c := range []struct {
		name, file, path, msg string
	}{
		{"zero loss bound", validFile + "  loss_bound: 0s\n", "tuning.loss_bound", "out of range"},
		{"loss bound within a report", validFile + "  loss_bound: 10s\n", "tuning.loss_bound", "can never run"},
		{"zero draw age", edit(t, "      freshness: 25s\n", "      freshness: 0s\n"), "loads[0].draw.freshness", "out of range"},
		{"zero grid age", edit(t, "    freshness: 50s\n", "    freshness: 0s\n"), "site.grid.freshness", "out of range"},
		{"zero step", edit(t, "    hard_limit_a: 20\n", "    hard_limit_a: 20\n    step_a: 0\n"), "loads[0].step_a", "can never run"},
		{"step off the resolution", edit(t, "    hard_limit_a: 20\n", "    hard_limit_a: 20\n    step_a: 0.7\n"), "loads[0].step_a", "whole multiple"},
		{"fail-safe before a response is seen", edit(t, "    hard_limit_a: 20\n", "    hard_limit_a: 20\n    fail_safe_after: 20s\n"), "loads[0].fail_safe_after", "never be seen to leave"},
		{"fail-safe default before a response is seen", validFile + "  report_interval: 5m\n", "loads[0].fail_safe_after", "never be seen to leave"},
		{"charger command lapse under a second", validFile + "  clock_skew_share: 0.999\n", "loads[0].fail_safe_after", "lapse as it is sent"},
		{"charger command lapse under a second, set", edit(t, "    hard_limit_a: 20\n", "    hard_limit_a: 20\n    fail_safe_after: 40s\n") + "  clock_skew_share: 0.98\n", "loads[0].fail_safe_after", "lapse as it is sent"},
		{"zero fail-safe confirmation", edit(t, "fail_safe_confirm_time: 90s", "fail_safe_confirm_time: 0s"), "loads[0].fail_safe_confirm_time", "out of range"},
		{"load limit below the floor", edit(t, "    hard_limit_a: 20\n", "    hard_limit_a: 5\n"), "loads[0].hard_limit_a", "can never run"},
		{"site limit below the floor", edit(t, "  hard_limit_a: 40\n", "  hard_limit_a: 5.5\n"), "site.hard_limit_a", "can never run"},
		{"draw range above zero", edit(t, "        min_w: -40\n", "        min_w: 10\n"), "loads[0].draw.plausible.min_w", "can never run"},
		{"draw range below the floor", edit(t, "        max_w: 9000\n", "        max_w: 1000\n"), "loads[0].draw.plausible.max_w", "can never run"},
		// Covers the 6 A floor at 180 V (1080 W) but not at 230 V or 270 V.
		{"draw range covers the floor only at the lowest voltage", edit(t, "        max_w: 9000\n", "        max_w: 1200\n"), "loads[0].draw.plausible.max_w", "highest voltage"},
		{"draw range short of the floor at the highest voltage", edit(t, "        max_w: 9000\n", "        max_w: 1619\n"), "loads[0].draw.plausible.max_w", "highest voltage"},
	} {
		t.Run(c.name, func(t *testing.T) { refused(t, c.file, [2]string{c.path, c.msg}) })
	}
	// A charger command that lapses a second after it is sent is accepted.
	accepted(t, edit(t, "    hard_limit_a: 20\n", "    hard_limit_a: 20\n    fail_safe_after: 50s\n")+"  clock_skew_share: 0.98\n")
	// Usable values at their edges are accepted.
	in := accepted(t, edit(t,
		"    hard_limit_a: 20\n", "    hard_limit_a: 6\n    step_a: 1\n    fail_safe_after: 21s\n",
		"  hard_limit_a: 40\n", "  hard_limit_a: 6\n",
		"        min_w: -40\n", "        min_w: 0\n",
		"        max_w: 9000\n", "        max_w: 1620\n")+"  loss_bound: 11s\n") // the floor at the highest voltage, 6 A at 270 V
	if c := in.CoreConfig(0, nominal, t0); c.Control.StepW != 230 || c.LossBound != 11*time.Second || c.Load.FailSafeTime != 21*time.Second {
		t.Errorf("usable values not carried: step %g W, loss bound %s, fail-safe %s", c.Control.StepW, c.LossBound, c.Load.FailSafeTime)
	}
}

// REQ-CONFIG-REFUSED-001.C4: values that each read well but together leave
// the load no level it may be commanded to are refused by the guard on the
// core configuration the installation builds, named at the hard limit that
// binds and naming the step and both limits by their place in the file. A
// step that lands exactly on the floor under the limit is accepted.
func TestNeverRunnableCombinationRefused(t *testing.T) {
	for _, c := range []struct {
		name, loadA, siteA, step, path string
	}{
		{"load limit 9 A, step 5 A", "9", "40", "5", "loads[0].hard_limit_a"},
		{"load limit 7 A, step 4 A", "7", "40", "4", "loads[0].hard_limit_a"},
		{"site limit 7 A, step 4 A", "20", "7", "4", "site.hard_limit_a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			file := edit(t, "    hard_limit_a: 20\n", "    hard_limit_a: "+c.loadA+"\n    step_a: "+c.step+"\n",
				"  hard_limit_a: 40\n", "  hard_limit_a: "+c.siteA+"\n")
			rep := refused(t, file, [2]string{c.path, "can never run"})
			for _, p := range rep {
				if p.Path == c.path && !(strings.Contains(p.Message, "loads[0].step_a, line 27") &&
					strings.Contains(p.Message, "loads[0].hard_limit_a, line 26") && strings.Contains(p.Message, "site.hard_limit_a, line 4")) {
					t.Errorf("the refusal does not name the step and both limits by their place: %s", p)
				}
			}
		})
	}
	for _, c := range []struct{ name, loadA, siteA, step string }{
		{"load limit 7 A, step 3 A lands on the 6 A floor", "7", "40", "3"},
		{"site limit 7 A, step 3 A lands on the 6 A floor", "20", "7", "3"},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := accepted(t, edit(t, "    hard_limit_a: 20\n", "    hard_limit_a: "+c.loadA+"\n    step_a: "+c.step+"\n",
				"  hard_limit_a: 40\n", "  hard_limit_a: "+c.siteA+"\n"))
			if cfg := in.CoreConfig(0, nominal, t0); cfg.Control.MaxW != cfg.Load.FloorW {
				t.Errorf("maximum %g W, want the floor %g W", cfg.Control.MaxW, cfg.Load.FloorW)
			}
		})
	}
}

// REQ-CONFIG-REFUSED-001.C4: a tuning value is refused at zero wherever zero
// would leave the load never started or never confirmed, the tolerance among
// them: with none, a load drawing 9.9 A against a 10 A command is never seen
// to follow it. Every row of the tuning record holds to its rule.
func TestTuningZeroRefusedWhereItNeverRuns(t *testing.T) {
	refused(t, validFile+"  tolerance_a: 0\n", [2]string{"tuning.tolerance_a", "above 0"})
	for _, e := range tuningRecord {
		zero := "0"
		if _, ok := e.def.(time.Duration); ok {
			zero = "0s"
		}
		file := edit(t, "  export_margin_w: 150\n", "  "+e.key+": "+zero+"\n")
		if e.zeroOK {
			if _, rep := parse(t, file); len(rep) > 0 {
				t.Errorf("%s: 0 has a meaning but is refused:\n%s", e.key, rep.Error())
			}
			continue
		}
		refused(t, file, [2]string{"tuning." + e.key, "out of range"})
	}
}

// JRN-CONFIGURE-SITE-001.C4: a load hard limit above the most current its
// device type declares it can draw sets the load's limits looser than the
// device type declares, and is refused, saying the most the device can draw.
// The site's hard limit is not a device's and may exceed it.
func TestLoadLimitNoLooserThanDevice(t *testing.T) {
	refused(t, edit(t, "    hard_limit_a: 20\n", "    hard_limit_a: 90\n", "  hard_limit_a: 40\n", "  hard_limit_a: 100\n"),
		[2]string{"loads[0].hard_limit_a", "can draw at most 80 A; set the limit to 80 A or less"})
	in := accepted(t, edit(t, "    hard_limit_a: 20\n", "    hard_limit_a: 32\n", "  hard_limit_a: 40\n", "  hard_limit_a: 63\n"))
	if got := in.CoreConfig(0, nominal, t0).Control.MaxW; got != 32*230 {
		t.Errorf("maximum %g W, want 32 A at 230 V", got)
	}
	// A load known only in watts can draw at most its declared maximum at the
	// low end of its plausible range: 3600 W at 200 V is 18 A.
	reg, _ := device.NewRegistry(wattHeater())
	heater := edit(t, "type: ocpp-charger", "type: water-heater", "variant: single-phase", "variant: fixed",
		"      freshness: 25s\n", "      topic: heater/power\n      unit: W\n      freshness: 25s\n")
	for _, c := range []struct {
		limit string
		ok    bool
	}{{"18", true}, {"18.5", false}} {
		_, rep := Parse([]byte(strings.Replace(heater, "    hard_limit_a: 20\n", "    hard_limit_a: "+c.limit+"\n", 1)), reg)
		named := slices.ContainsFunc(rep, func(p Problem) bool {
			return p.Path == "loads[0].hard_limit_a" && strings.Contains(p.Message, "can draw at most 18 A")
		})
		if named == c.ok || c.ok && len(rep) > 0 {
			t.Errorf("watt-only load, limit %s A: want accepted %v, got:\n%s", c.limit, c.ok, rep.Error())
		}
	}
}

// REQ-CONFIG-REFUSED-001.C3: a file of two valid loads is accepted and both
// reach the core's configuration; a defect in the second is named by its place
// and leaves the first unaffected; one load reads as before.
func TestSeveralLoadsReadForEveryLoad(t *testing.T) {
	head := validFile[:strings.Index(validFile, "tuning:")]
	van := strings.NewReplacer("name: car", "name: van", "cp-1", "cp-2").Replace(head[strings.Index(head, "  - name: car"):])
	two := head + van
	set := accepted(t, two)
	if ls := set.Loads(); len(ls) != 2 || ls[0].Name != "car" || ls[1].Name != "van" {
		t.Errorf("two valid loads: want car and van, got %+v", set.Loads())
	}
	// Near-miss: the second load's type is not supported; it alone is named.
	rep := refused(t, strings.Replace(two, "name: van\n    type: ocpp-charger", "name: van\n    type: nope", 1),
		[2]string{"loads[1].type", "not a supported"})
	for _, p := range rep {
		if strings.HasPrefix(p.Path, "loads[0]") {
			t.Errorf("the first load is named though it is fine: %s", p.Path)
		}
	}
	// Near-miss: the second load lacks its draw measurement; it is named.
	drawless := strings.Replace(two, "name: van\n    type: ocpp-charger\n    variant: single-phase\n    hard_limit_a: 20\n    fail_safe_confirm_time: 90s\n    charge_point_id: cp-2\n    draw:\n      freshness: 25s\n      plausible:\n        min_w: -40\n        max_w: 9000\n",
		"name: van\n    type: ocpp-charger\n    variant: single-phase\n    hard_limit_a: 20\n    fail_safe_confirm_time: 90s\n    charge_point_id: cp-2\n", 1)
	if drawless == two {
		t.Fatal("test fixture: the second load's draw was not removed")
	}
	rep = refused(t, drawless, [2]string{"loads[1].draw.freshness", "missing"})
	for _, p := range rep {
		if strings.HasPrefix(p.Path, "loads[0]") {
			t.Errorf("the first load is named though it is fine: %s", p.Path)
		}
	}
	// Boundary: a demand listed for a load the file does not describe is named.
	refused(t, two+"standing_policy:\n  demands:\n    - name: a\n      load: boiler\n      days: [mon]\n      from: \"09:00\"\n      until: \"17:00\"\n",
		[2]string{"standing_policy.demands[0].load", `"boiler" is not a load`})
	// Boundary: exactly one load is read as before.
	if ls := accepted(t, validFile).Loads(); len(ls) != 1 {
		t.Errorf("one load: got %d loads", len(ls))
	}
}

// REQ-CONFIG-REFUSED-001.C3: a measurement binding that lacks its plausible
// range or its freshness bound is refused and named.
func TestBindingNeedsRangeAndFreshness(t *testing.T) {
	refused(t, edit(t, "    plausible:\n      min_w: -20000\n      max_w: 20000\n", ""),
		[2]string{"site.grid.plausible.min_w", "missing"}, [2]string{"site.grid.plausible.max_w", "missing"})
	refused(t, edit(t, "    freshness: 50s\n", ""), [2]string{"site.grid.freshness", "missing"})
	refused(t, edit(t, "    topic: meter/grid\n", ""), [2]string{"site.grid.topic", "missing"})
	refused(t, edit(t, "    unit: W\n", ""), [2]string{"site.grid.unit", "missing"})
	refused(t, edit(t, "      max_w: 20000\n", "      max_w: -20000\n"), [2]string{"site.grid.plausible.max_w", "above min_w"})
	refused(t, edit(t, "    draw:\n      freshness: 25s\n      plausible:\n        min_w: -40\n        max_w: 9000\n", ""),
		[2]string{"loads[0].draw.freshness", "missing"}, [2]string{"loads[0].draw.plausible.min_w", "missing"})
}

// REQ-DEVICE-DECLARATION-001.C1: a load that selects a variant its device
// type does not declare is refused and named; a missing variant is named too.
func TestVariantMustBeDeclared(t *testing.T) {
	refused(t, edit(t, "variant: single-phase", "variant: three-phase"), [2]string{"loads[0].variant", "not a variant"})
	refused(t, edit(t, "    variant: single-phase\n", ""), [2]string{"loads[0].variant", "missing"})
}

// DEC-INSTALLATION-CONFIG-STRICT-YAML:
// Every value is checked for its type and sign.
func TestValuesOfTheWrongKindRefused(t *testing.T) {
	for _, c := range []struct{ old, new, path string }{
		{"hard_limit_a: 40", "hard_limit_a: forty", "site.hard_limit_a"},
		{"hard_limit_a: 40", "hard_limit_a: .inf", "site.hard_limit_a"},
		{"hard_limit_a: 40", "hard_limit_a: 0", "site.hard_limit_a"},
		{"import_limit_time: 45s", "import_limit_time: 45", "site.import_limit_time"},
		{"unit: W", "unit: MW", "site.grid.unit"},
		{"export_margin_w: 150", "export_margin_w: -1", "tuning.export_margin_w"},
	} {
		refused(t, edit(t, c.old, c.new), [2]string{c.path, ""})
	}
	refused(t, validFile+"  retry_count: 1.5\n", [2]string{"tuning.retry_count", "whole number"})
	refused(t, "site: [1, 2]\n", [2]string{"site", "named items"})
	if _, rep := parse(t, "site: {\n"); len(rep) != 1 || !strings.Contains(rep[0].Message, "not readable as YAML") {
		t.Errorf("a file that is not YAML: %q", rep)
	}
	// REQ-CONFIG-REFUSED-001.C1: whatever follows a valid first document is
	// read too; text there that is not YAML is named with its place.
	in, rep := parse(t, validFile+"---\nsite: {\n")
	if in != nil || !slices.ContainsFunc(rep, func(p Problem) bool {
		return strings.Contains(p.Message, "not readable as YAML") && p.Line > strings.Count(validFile, "\n")
	}) {
		t.Errorf("a malformed second document is not named at its place: installation %v, report:\n%s", in != nil, rep.Error())
	}
}

// DEF-HARD-LIMIT, DEC-INSTALLATION-CONFIG-STRICT-YAML: hard limits are read in
// amps. The core's maximum is the lower of the load's and the site's limit,
// at the load's fresh reported voltage inside its variant's plausible range,
// edges included, and otherwise at its nominal voltage; its commanded current
// at that voltage never exceeds either limit.
func TestHardLimitsInAmpsAtTheChosenVoltage(t *testing.T) {
	fresh := func(v float64) site.Reading { return site.Reading{Value: v, Received: t0.Add(-5 * time.Second)} }
	for _, c := range []struct {
		name          string
		siteA, loadA  string
		reading       site.Reading
		wantV, wantMA float64
	}{
		{"inside the range", "40", "20", fresh(241.5), 241.5, 20},
		{"at the low edge", "40", "20", fresh(180), 180, 20},
		{"at the high edge", "40", "20", fresh(270), 270, 20},
		{"below the range", "40", "20", fresh(179.9), 230, 20},
		{"above the range", "40", "20", fresh(270.1), 230, 20},
		{"missing", "40", "20", site.Reading{}, 230, 20},
		{"older than the draw's freshness bound", "40", "20", site.Reading{Value: 240, Received: t0.Add(-25 * time.Second)}, 230, 20},
		{"just inside the draw's freshness bound", "40", "20", site.Reading{Value: 240, Received: t0.Add(-24 * time.Second)}, 240, 20},
		{"site limit below the load's", "16.2", "20", fresh(250), 250, 16},
		{"site limit equal to the load's", "20", "20", fresh(250), 250, 20},
		{"site limit above the load's", "63", "20", fresh(250), 250, 20},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := accepted(t, edit(t, "  hard_limit_a: 40\n", "  hard_limit_a: "+c.siteA+"\n", "    hard_limit_a: 20\n", "    hard_limit_a: "+c.loadA+"\n"))
			if v := in.Voltage(0, c.reading, t0); v != c.wantV {
				t.Errorf("voltage %g, want %g", v, c.wantV)
			}
			cfg := in.CoreConfig(0, c.reading, t0)
			if got := cfg.Control.MaxW; math.Abs(got-c.wantMA*c.wantV) > 1e-9 {
				t.Errorf("maximum %g W, want %g A at %g V", got, c.wantMA, c.wantV)
			}
			l := in.Loads()[0]
			if a := cfg.Control.MaxW / c.wantV; a > l.HardLimitA || a > in.Site().HardLimitA {
				t.Errorf("the maximum is %g A at %g V, above the load's %g A or the site's %g A", a, c.wantV, l.HardLimitA, in.Site().HardLimitA)
			}
			if cfg.Load.FloorW != 6*c.wantV || cfg.Control.HysteresisW != DefaultTuning().HysteresisA*c.wantV {
				t.Errorf("floor %g W, hysteresis %g W not at %g V", cfg.Load.FloorW, cfg.Control.HysteresisW, c.wantV)
			}
		})
	}
}

// DEC-INSTALLATION-CONFIG-STRICT-YAML: a load known only in watts is counted
// against an amp limit at the low end of its variant's plausible voltage
// range, whatever voltage is reported, so its current is never undercounted.
func TestWattOnlyLoadCountedAtLowestVoltage(t *testing.T) {
	reg, _ := device.NewRegistry(wattHeater())
	file := edit(t, "type: ocpp-charger", "type: water-heater", "variant: single-phase", "variant: fixed",
		"      freshness: 25s\n", "      topic: heater/power\n      unit: W\n      freshness: 25s\n",
		"    hard_limit_a: 20\n", "    hard_limit_a: 10\n")
	for _, c := range []struct {
		name, siteA string
		reading     site.Reading
		wantW       float64
	}{
		{"load limit binds", "40", site.Reading{Value: 250, Received: t0}, 2000}, // 10 A at 200 V
		{"site limit binds", "8", site.Reading{Value: 250, Received: t0}, 1600},  // 8 A at 200 V
		{"declared maximum binds", "63", site.Reading{}, 2000},
	} {
		in, rep := Parse([]byte(strings.Replace(file, "  hard_limit_a: 40\n", "  hard_limit_a: "+c.siteA+"\n", 1)), reg)
		if len(rep) > 0 {
			t.Fatalf("%s: refused:\n%s", c.name, rep.Error())
		}
		cfg := in.CoreConfig(0, c.reading, t0)
		if cfg.Control.MaxW != c.wantW {
			t.Errorf("%s: maximum %g W, want %g W", c.name, cfg.Control.MaxW, c.wantW)
		}
		if a := cfg.Control.MaxW / 200; a > in.Loads()[0].HardLimitA || a > in.Site().HardLimitA {
			t.Errorf("%s: %g A at the lowest plausible voltage exceeds a hard limit", c.name, a)
		}
	}
	// 1000 W at 200 V is 5 A: a 4 A limit could never run it.
	_, rep := Parse([]byte(strings.Replace(file, "    hard_limit_a: 10\n", "    hard_limit_a: 4\n", 1)), reg)
	if !slices.ContainsFunc(rep, func(p Problem) bool {
		return p.Path == "loads[0].hard_limit_a" && strings.Contains(p.Message, "can never run")
	}) {
		t.Errorf("a limit below the watt load's floor at its lowest voltage is accepted:\n%s", rep.Error())
	}
}

// DEC-CHARGER-ADMISSION-AND-PAUSE, DEC-INSTALLATION-CONFIG-STRICT-YAML: a
// charger's connection settings are read strictly. Its charge point id, which
// admits it, and where the system listens for it, have no default and must be
// set; its password is off unless set; it pauses by a zero-amp limit, the one
// value, and the withdrawn hold-floor is refused by name with the change to
// make; an unknown, unusable or repeated value refuses the
// file. Its call and link timeouts and its tolerated clock skew are tuning
// values with built-in defaults; a skew of the whole fail-safe time or more is
// refused.
func TestChargerSettingsReadStrictly(t *testing.T) {
	in := accepted(t, validFile)
	l := in.Loads()[0]
	if l.ChargePointID != "cp-1" || l.Password != "" || l.PauseMethod != PauseZeroLimit || in.OCPP().Listen != ":8887" {
		t.Errorf("read %q, password %q, pause %q, listen %q", l.ChargePointID, l.Password, l.PauseMethod, in.OCPP().Listen)
	}
	if tu := in.Tuning(); tu.CallTimeout != 10*time.Second || tu.LinkTimeout != 90*time.Second || tu.ClockSkewShare != 0.2 {
		t.Errorf("timeouts %s and %s, skew share %v, want the built-in 10s, 90s and 0.2", tu.CallTimeout, tu.LinkTimeout, tu.ClockSkewShare)
	}
	set := accepted(t, edit(t, "    charge_point_id: cp-1\n", "    charge_point_id: cp-1\n    password: pw\n    pause_method: zero-limit\n",
		"  export_margin_w: 150\n", "  export_margin_w: 150\n  call_timeout: 4s\n  link_timeout: 2m\n  clock_skew_share: 0.1\n"))
	if l := set.Loads()[0]; l.Password != "pw" || l.PauseMethod != PauseZeroLimit || set.Tuning().CallTimeout != 4*time.Second ||
		set.Tuning().LinkTimeout != 2*time.Minute || set.Tuning().ClockSkewShare != 0.1 {
		t.Errorf("set values not read: %+v, %+v", l, set.Tuning())
	}
	for _, c := range []struct {
		name string
		file string
		want [2]string
	}{
		{"no charge point id", edit(t, "    charge_point_id: cp-1\n", ""), [2]string{"loads[0].charge_point_id", "missing"}},
		{"an empty id", edit(t, "    charge_point_id: cp-1\n", "    charge_point_id: \"\"\n"), [2]string{"loads[0].charge_point_id", "empty"}},
		{"an id no charger can dial", edit(t, "    charge_point_id: cp-1\n", "    charge_point_id: a/b\n"), [2]string{"loads[0].charge_point_id", "cannot be the last part"}},
		{"an unknown pause method", edit(t, "    charge_point_id: cp-1\n", "    charge_point_id: cp-1\n    pause_method: nap\n"), [2]string{"loads[0].pause_method", "\"nap\" is not allowed. It must be one of zero-limit"}},
		{"a repeated password", edit(t, "    charge_point_id: cp-1\n", "    charge_point_id: cp-1\n    password: a\n    password: b\n"), [2]string{"loads[0].password", "repeated"}},
		{"nowhere to listen", edit(t, "ocpp:\n  listen: \":8887\"\n", ""), [2]string{"ocpp.listen", "missing"}},
		{"no port", edit(t, "  listen: \":8887\"\n", "  listen: \"host\"\n"), [2]string{"ocpp.listen", "not an address and port"}},
		{"an unknown ocpp key", edit(t, "  listen: \":8887\"\n", "  listen: \":8887\"\n  port: 1\n"), [2]string{"ocpp.port", "unknown"}},
		{"a zero call timeout", edit(t, "  export_margin_w: 150\n", "  export_margin_w: 150\n  call_timeout: 0s\n"), [2]string{"tuning.call_timeout", "out of range"}},
		{"a zero link timeout", edit(t, "  export_margin_w: 150\n", "  export_margin_w: 150\n  link_timeout: 0s\n"), [2]string{"tuning.link_timeout", "out of range"}},
		{"a zero clock skew", edit(t, "  export_margin_w: 150\n", "  export_margin_w: 150\n  clock_skew_share: 0\n"), [2]string{"tuning.clock_skew_share", "out of range"}},
		{"a skew of the whole fail-safe time", edit(t, "  export_margin_w: 150\n", "  export_margin_w: 150\n  clock_skew_share: 1\n"), [2]string{"tuning.clock_skew_share", "below 1"}},
	} {
		t.Run(c.name, func(t *testing.T) { refused(t, c.file, c.want) })
	}
	// The withdrawn value, also on a load whose device type is unknown, with
	// and without a name.
	held := edit(t, "    charge_point_id: cp-1\n", "    charge_point_id: cp-1\n    pause_method: hold-floor\n")
	const change = "hold-floor is withdrawn. Use zero-limit or remove the line, then commission the load again"
	for _, c := range []struct{ name, file, want string }{
		{"hold-floor", held, `load "car": ` + change},
		{"hold-floor, unknown type", strings.Replace(held, "type: ocpp-charger", "type: toaster", 1), `load "car": ` + change},
		{"hold-floor, no name", strings.Replace(held, "- name: car\n    ", "- ", 1), change},
	} {
		t.Run(c.name, func(t *testing.T) { refused(t, c.file, [2]string{"loads[0].pause_method", c.want}) })
	}
	// Two loads cannot share a charge point id.
	two := validFile[:strings.Index(validFile, "tuning:")]
	two += strings.Replace(two[strings.Index(two, "  - name: car"):], "name: car", "name: van", 1)
	refused(t, two, [2]string{"loads[1].charge_point_id", "the charge point id of another load"})
	// A load not reached over OCPP cannot take a charger's settings.
	reg, err := device.NewRegistry(func() device.Declaration {
		d := device.Charger
		d.Protocol = ""
		return d
	}())
	if err != nil {
		t.Fatal(err)
	}
	if _, rep := Parse([]byte(validFile), reg); !slices.ContainsFunc(rep, func(p Problem) bool {
		return p.Path == "loads[0].charge_point_id" && strings.Contains(p.Message, "applies only to a charger reached over OCPP")
	}) {
		t.Errorf("a charge point id on a load not reached over OCPP was not refused:\n%s", rep.Error())
	}
}

// REQ-SELF-STOPPED-LOAD-001.C3: the self-stop count and period are strict like
// their neighbours (the retry interval, and for a count the learn runs, since
// the retry count alone allows zero): zero, a negative and a wrong
// type are refused with the neighbour's wording, an unset value gets the
// default, and a valid value is accepted.
func TestSelfStopTuningIsStrict(t *testing.T) {
	message := func(key, value string) string {
		t.Helper()
		_, rep := parse(t, validFile+"  "+key+": "+value+"\n")
		for _, p := range rep {
			if p.Path == "tuning."+key {
				return p.Message
			}
		}
		t.Fatalf("%s: %s is not refused; the report:\n%s", key, value, rep.Error())
		return ""
	}
	for _, c := range []struct{ key, neighbour, value string }{
		{"self_stop_count", "learn_runs", "0"},
		{"self_stop_count", "learn_runs", "-1"},
		{"self_stop_count", "learn_runs", "many"},
		{"self_stop_period", "retry_interval", "0s"},
		{"self_stop_period", "retry_interval", "-1h"},
		{"self_stop_period", "retry_interval", "30"},
	} {
		if got, want := message(c.key, c.value), message(c.neighbour, c.value); got != want {
			t.Errorf("%s: %s: refused as %q, want the neighbour's wording %q", c.key, c.value, got, want)
		}
	}
	tn := accepted(t, validFile).Tuning()
	if tn.SelfStopCount != 3 || tn.SelfStopPeriod != time.Hour {
		t.Errorf("unset: got %d and %v, want 3 and 1h", tn.SelfStopCount, tn.SelfStopPeriod)
	}
	tn = accepted(t, validFile+"  self_stop_count: 5\n  self_stop_period: 2h\n").Tuning()
	if tn.SelfStopCount != 5 || tn.SelfStopPeriod != 2*time.Hour {
		t.Errorf("valid: got %d and %v, want 5 and 2h", tn.SelfStopCount, tn.SelfStopPeriod)
	}
}
