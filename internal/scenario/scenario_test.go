package scenario_test

import (
	"bufio"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/scenario"
)

func gen(t *testing.T, id string) scenario.Scenario {
	t.Helper()
	s, err := scenario.Generate(id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func ids(seeds ...int) []string {
	var out []string
	for _, c := range scenario.Classes() {
		for _, s := range seeds {
			out = append(out, c.Name+"/"+strconv.Itoa(s))
		}
	}
	return out
}

// REQ-SCENARIO-GENERATOR-001.C1: the same identifier gives an identical
// scenario on every run, and a different seed or class gives a different one.
func TestSameIdentifierGivesIdenticalScenario(t *testing.T) {
	for _, id := range ids(1, 2, 3, 17) {
		a, b := gen(t, id), gen(t, id)
		if string(a.Canonical()) != string(b.Canonical()) || a.Digest() != b.Digest() || a.ID() != id {
			t.Errorf("%s generated twice differs", id)
		}
	}
	if gen(t, "clear-summer/1").Digest() == gen(t, "clear-summer/2").Digest() {
		t.Error("two seeds gave one scenario")
	}
	if gen(t, "clear-summer/1").Digest() == gen(t, "broken-summer/1").Digest() {
		t.Error("two classes gave one scenario at one seed")
	}
}

// REQ-SCENARIO-GENERATOR-001.C1: every scenario's digest equals the stored
// one, which was recorded off one platform and is checked on linux/amd64 and
// darwin/arm64 alike, so the scenario is identical on each.
func TestDigestsMatchStoredOnEveryPlatform(t *testing.T) {
	f, err := os.Open("testdata/digests.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}()
	stored := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		id, digest, ok := strings.Cut(strings.TrimSpace(sc.Text()), " ")
		if !ok {
			t.Fatalf("stored line %q is not '<id> <digest>'", sc.Text())
		}
		stored[id] = digest
	}
	want := ids(1, 2, 3)
	if len(stored) != len(want) {
		t.Errorf("%d digests stored for %d scenarios", len(stored), len(want))
	}
	for _, id := range want {
		if got := gen(t, id).Digest(); got != stored[id] {
			t.Errorf("%s digest %s, stored %q", id, got, stored[id])
		}
	}
}

// REQ-SCENARIO-GENERATOR-001.C1: a scenario is held as integers only, so no
// floating-point fusing can differ between platforms; the generator reads no
// clock and does no input or output.
func TestScenarioIsIntegersOnlyAndPure(t *testing.T) {
	var walk func(reflect.Type)
	walk = func(ty reflect.Type) {
		switch ty.Kind() {
		case reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128:
			t.Errorf("a scenario holds a %s", ty)
		case reflect.Slice:
			walk(ty.Elem())
		case reflect.Struct:
			for i := 0; i < ty.NumField(); i++ {
				walk(ty.Field(i).Type)
			}
		}
	}
	walk(reflect.TypeOf(scenario.Scenario{}))

	banned := map[string]bool{"time": true, "os": true, "io": true, "math/rand": true, "math/rand/v2": true, "math": true,
		"net": true, "net/http": true, "io/ioutil": true}
	files, _ := filepath.Glob("*.go")
	for _, p := range files {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range f.Imports {
			if path, _ := strconv.Unquote(im.Path.Value); banned[path] {
				t.Errorf("%s imports %s", p, path)
			}
		}
	}
}

// REQ-SCENARIO-GENERATOR-001.C1: a bad identifier is refused, naming it.
func TestBadIdentifierRefused(t *testing.T) {
	for _, id := range []string{"", "clear-summer", "clear-summer/x", "clear-summer/-1", "nowhere/1"} {
		if _, err := scenario.Generate(id); err == nil {
			t.Errorf("%q was accepted", id)
		}
	}
}

// REQ-SCENARIO-GENERATOR-001.C2: every stated condition value has a class,
// and the scenario generated for it shows that value.
func TestSetCoversTheStatedConditionClasses(t *testing.T) {
	seen := map[string]bool{}
	mark := func(k string) { seen[k] = true }
	for _, c := range scenario.Classes() {
		s := gen(t, c.Name+"/1")
		season := map[string]bool{"winter": s.DayOfYear > 330 || s.DayOfYear < 20, "equinox": s.DayOfYear > 60 && s.DayOfYear < 100,
			"summer": s.DayOfYear > 150 && s.DayOfYear < 195}[string(c.Season)]
		if !season {
			t.Errorf("%s: day %d is not %s", c.Name, s.DayOfYear, c.Season)
		}
		mark(fmt.Sprintf("sky %s %s", s.Sky, c.Season))
		switch s.House {
		case scenario.Steady, scenario.Spiking:
			if len(s.HouseEvents) == 0 || s.CyclePeriodS != 0 {
				t.Errorf("%s: %s house load has events %d, cycle %d", c.Name, s.House, len(s.HouseEvents), s.CyclePeriodS)
			}
		case scenario.Cycling:
			if s.CyclePeriodS == 0 || s.CycleOnS == 0 {
				t.Errorf("%s: cycling house load without a cycle", c.Name)
			}
		}
		mark("house " + string(s.House))
		for _, f := range s.Faults {
			mark("fault " + string(f.Kind))
			if f.Target == scenario.BatteryReading {
				mark("fault target battery")
			}
		}
		if c.Fault != "" && len(s.Faults) == 0 {
			t.Errorf("%s: no %s measurement in the scenario", c.Name, c.Fault)
		}
		if c.Fault == "" && len(s.Faults) != 0 {
			t.Errorf("%s: faults in a clean class", c.Name)
		}
		if s.BatteryChargeW > 0 {
			mark("battery with")
		} else {
			mark("battery without")
		}
		if (s.BatteryChargeW > 0) != (c.Battery != scenario.NoBattery) || s.BatteryKind != c.Battery {
			t.Errorf("%s: battery class %q, scenario %q %d W", c.Name, c.Battery, s.BatteryKind, s.BatteryChargeW)
		}
		mark("battery " + string(c.Battery))
		if len(s.Visits) == 0 {
			t.Errorf("%s: the load never comes", c.Name)
		}
		mark("allowance " + string(s.Allowance))
	}
	var want []string
	for _, sk := range []string{"clear", "broken", "overcast"} {
		for _, se := range []string{"winter", "equinox", "summer"} {
			want = append(want, "sky "+sk+" "+se)
		}
	}
	for _, h := range []string{"steady", "spiking", "cycling"} {
		want = append(want, "house "+h)
	}
	for _, f := range []string{"stale", "missing", "repeated", "implausible", "late"} {
		want = append(want, "fault "+f)
	}
	want = append(want, "battery with", "battery without", "battery following", "battery fixed-charging", "fault target battery",
		"allowance surplus-only", "allowance minimum-power")
	for _, w := range want {
		if !seen[w] {
			t.Errorf("no scenario for %q", w)
		}
	}
}

// REQ-SCENARIO-GENERATOR-001.C2: the day's length and strength follow the
// season: midsummer's day is longer and stronger than an equinox's, whose is
// longer and stronger than midwinter's.
func TestSeasonsOrderDayLengthAndStrength(t *testing.T) {
	w, e, s := gen(t, "clear-winter/1"), gen(t, "clear-equinox/1"), gen(t, "clear-summer/1")
	length := func(x scenario.Scenario) int { return x.SunsetS - x.SunriseS }
	if !(length(w) < length(e) && length(e) < length(s)) || !(w.PeakW < e.PeakW && e.PeakW < s.PeakW) {
		t.Errorf("day lengths %d, %d, %d s and peaks %d, %d, %d W do not rise from winter to summer",
			length(w), length(e), length(s), w.PeakW, e.PeakW, s.PeakW)
	}
}

// regularity is how successive events of one scenario fail to differ: it
// names the first repeat of size, duration or gap before, or "".
func regularity(es []scenario.Event) string {
	for i := 1; i < len(es); i++ {
		a, b := es[i-1], es[i]
		switch {
		case a.Size == b.Size:
			return "size"
		case a.DurS == b.DurS:
			return "duration"
		case i >= 2 && b.StartS-(a.StartS+a.DurS) == gapBefore(es, i-1):
			return "spacing"
		}
	}
	return ""
}

func gapBefore(es []scenario.Event, i int) int {
	if i == 0 {
		return -1 // the first event's gap is from the start of the stretch, unknown here
	}
	return es[i].StartS - (es[i-1].StartS + es[i-1].DurS)
}

// REQ-SCENARIO-GENERATOR-001.C3: over a sample of seeds in every class,
// successive cloud events and successive house-load events differ in size,
// duration and spacing (the cycling load, which cycles by nature, is
// exempt), and the check itself fails on a fixed-period spike pattern.
func TestEventsAreNotArtificiallyRegular(t *testing.T) {
	regular := []scenario.Event{{StartS: 100, DurS: 180, Size: 50}, {StartS: 700, DurS: 180, Size: 50}, {StartS: 1300, DurS: 180, Size: 50}}
	if regularity(regular) == "" {
		t.Fatal("the check does not flag a fixed pattern")
	}
	if regularity([]scenario.Event{{StartS: 0, DurS: 10, Size: 1}, {StartS: 100, DurS: 20, Size: 2}, {StartS: 210, DurS: 30, Size: 3}}) != "spacing" {
		t.Error("the check does not flag a repeated gap")
	}
	checked := 0
	for seed := 1; seed <= 60; seed++ {
		for _, c := range scenario.Classes() {
			s := gen(t, c.Name+"/"+strconv.Itoa(seed))
			if r := regularity(s.Clouds); r != "" {
				t.Errorf("%s: successive cloud events repeat their %s", s.ID(), r)
			}
			if s.House != scenario.Cycling {
				if r := regularity(s.HouseEvents); r != "" {
					t.Errorf("%s: successive house-load events repeat their %s", s.ID(), r)
				}
			}
			checked += len(s.Clouds) + len(s.HouseEvents)
		}
	}
	if checked < 1000 {
		t.Errorf("only %d events sampled", checked)
	}
}

// REQ-SCENARIO-GENERATOR-001.C3: the check above has events to judge in each
// class: the cloudy classes have many cloud events, the spiking house load
// many spikes.
func TestClassesHaveEventsToJudge(t *testing.T) {
	for _, c := range scenario.Classes() {
		s := gen(t, c.Name+"/5")
		if c.Sky != scenario.Clear && len(s.Clouds) < 2 {
			t.Errorf("%s: %d cloud events", c.Name, len(s.Clouds))
		}
		if c.House == scenario.Spiking && len(s.HouseEvents) < 5 {
			t.Errorf("%s: %d house-load events", c.Name, len(s.HouseEvents))
		}
	}
}

// REQ-BATTERY-SURPLUS-001.C3, .C4: the appended battery classes are the last
// classes, in their stated order, so the identifier of every earlier class is
// unmoved; a battery that does not yield only charges, and a battery-only
// fault leaves the grid reading alone.
func TestAppendedBatteryClasses(t *testing.T) {
	cs := scenario.Classes()
	if n := len(cs); n < 4 || cs[n-4].Name != "battery-no-yield" || cs[n-3].Name != "meter-battery-stale" ||
		cs[n-2].Name != "battery-shared-rank" || cs[n-1].Name != "battery-kept-off" {
		t.Fatalf("the last classes are not the appended battery classes, in order: %v", cs)
	}
	fixed := gen(t, "battery-no-yield/1")
	if fixed.BatteryKind != scenario.BatteryFixed || fixed.BatteryChargeW == 0 || fixed.BatteryDischargeW != 0 {
		t.Errorf("a battery that does not yield is %q charging %d W discharging %d W", fixed.BatteryKind, fixed.BatteryChargeW, fixed.BatteryDischargeW)
	}
	if !strings.Contains(string(fixed.Canonical()), "batterykind=fixed-charging\n") {
		t.Error("the fixed battery's kind is not in its canonical text")
	}
	stale := gen(t, "meter-battery-stale/1")
	if len(stale.Faults) == 0 {
		t.Fatal("no battery meter fault")
	}
	for _, f := range stale.Faults {
		if f.Kind != scenario.Stale || f.Target != scenario.BatteryReading {
			t.Errorf("fault %+v is not a stale battery reading", f)
		}
	}
	// the earlier classes carry no kind or target line, so their text is as it was
	for _, c := range cs[:len(cs)-4] {
		txt := string(gen(t, c.Name+"/1").Canonical())
		for _, ln := range strings.Split(txt, "\n") {
			if strings.HasPrefix(ln, "batterykind=") || (strings.HasPrefix(ln, "fault=") && strings.Count(ln, ",") > 3) {
				t.Errorf("%s: canonical line %q is not as it was", c.Name, ln)
			}
		}
	}
}

// REQ-BATTERY-PRIORITY-001.C5, REQ-BATTERY-DRAW-001.C1: the generator adds reproducible battery
// scenarios, one with the battery sharing a rank with the load's demand and one
// with the load's minimum-power demand kept off a battery that discharges; the
// same seed gives the same day.
func TestBatteryPolicyClasses(t *testing.T) {
	for id, want := range map[string]scenario.BatteryPolicy{"battery-shared-rank/1": scenario.SharedRank, "battery-kept-off/1": scenario.KeptOff} {
		s := gen(t, id)
		if s.BatteryPolicy != want || s.BatteryKind != scenario.BatteryFollowing || s.BatteryChargeW == 0 || s.BatteryDischargeW == 0 {
			t.Errorf("%s: policy %q, battery %q charging %d W discharging %d W", id, s.BatteryPolicy, s.BatteryKind, s.BatteryChargeW, s.BatteryDischargeW)
		}
		if again := gen(t, id); again.Digest() != s.Digest() {
			t.Errorf("%s is not reproducible", id)
		}
	}
	if gen(t, "battery-kept-off/1").Allowance != scenario.MinimumPower || gen(t, "battery-shared-rank/1").Allowance != scenario.SurplusOnly {
		t.Error("the kept-off class entitles a minimum power and the shared-rank class draws surplus only")
	}
}
