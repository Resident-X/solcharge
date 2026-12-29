package device

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
)

type protectDeclaredT = protect.Declared

var protectDeclared = protect.Declared{MinOn: 3 * time.Minute, MinOff: 3 * time.Minute}

// REQ-DEVICE-DECLARATION-001.C1: every device type served by a compiled
// driver carries each item of its declaration; a missing item fails naming
// the type and the item.
func TestCompiledDeclarationsComplete(t *testing.T) {
	all := Compiled().All()
	if len(all) == 0 {
		t.Fatal("no compiled-driver device type is registered")
	}
	for _, d := range all {
		if d.Source != CompiledDriver {
			t.Errorf("device type %s is in the compiled registry but is served by a %s", d.Type, d.Source)
		}
		for _, item := range d.Missing() {
			t.Errorf("device type %s: its declaration lacks %s", d.Type, item)
		}
	}
	if _, ok := Compiled().Lookup("ocpp-charger"); !ok {
		t.Error("the charger's declaration is not entered in the registry")
	}
}

// REQ-DEVICE-DECLARATION-001.C1: the completeness check finds each item of a
// declaration absent, so the check over the compiled types cannot pass a
// declaration that lacks one.
func TestMissingNamesEachItem(t *testing.T) {
	for _, c := range []struct {
		item  string
		strip func(*Declaration)
	}{
		{"control shape", func(d *Declaration) { d.Shape = "" }},
		{"command unit", func(d *Declaration) { d.Unit = "" }},
		{"commandable range", func(d *Declaration) { d.Max = 0 }},
		{"commandable range", func(d *Declaration) { d.Min, d.Max = 10, 6 }},
		{"resolution", func(d *Declaration) { d.Resolution = 0 }},
		{"response time", func(d *Declaration) { d.ResponseTime = 0 }},
		{"device protections", func(d *Declaration) { d.Protections = nil }},
		{"device fail-safe", func(d *Declaration) { d.FailSafe = nil }},
		{"how soon the device fail-safe engages", func(d *Declaration) { d.FailSafe = &FailSafe{MaxLevel: 6} }},
		{"reported state fault", func(d *Declaration) {
			d.States = slices.DeleteFunc(slices.Clone(d.States), func(r Report) bool { return r.Name == "fault" })
		}},
		{"reported measurement voltage", func(d *Declaration) {
			d.Measurements = slices.DeleteFunc(slices.Clone(d.Measurements), func(r Report) bool { return r.Name == MeasureVoltage })
		}},
		{"variants", func(d *Declaration) { d.Variants = nil }},
		{"variant single-phase nominal voltage", func(d *Declaration) {
			d.Variants = []Variant{{Name: "single-phase", MinV: 180, MaxV: 270, Phases: 1}}
		}},
		{"variant single-phase plausible voltage range", func(d *Declaration) {
			d.Variants = []Variant{{Name: "single-phase", NominalV: 230, Phases: 1}}
		}},
		{"variant single-phase phase count", func(d *Declaration) {
			d.Variants = []Variant{{Name: "single-phase", NominalV: 230, MinV: 180, MaxV: 270}}
		}},
	} {
		d := Charger
		c.strip(&d)
		if m := d.Missing(); !slices.Contains(m, c.item) {
			t.Errorf("a declaration without %s: Missing() = %q, want it named", c.item, m)
		}
	}
	// A state declared unreportable is still declared.
	d := Charger
	d.States = slices.Clone(d.States)
	d.States[3].Reported = false
	if m := d.Missing(); len(m) != 0 {
		t.Errorf("a state declared unreportable counts as missing: %q", m)
	}
	if d.Reports("fail-safe armed") {
		t.Error("a state declared unreportable is taken as reported")
	}
}

// REQ-DEVICE-DECLARATION-001.C1: the charger declares every item, its one
// variant with a nominal voltage inside its plausible range.
func TestChargerDeclaration(t *testing.T) {
	d := Charger
	if d.Shape != Continuous || d.Unit != Amps || d.Protections == nil || d.FailSafe == nil {
		t.Fatalf("charger declaration %+v", d)
	}
	v, ok := d.Variant("single-phase")
	if !ok || !(v.MinV < v.NominalV && v.NominalV < v.MaxV) {
		t.Errorf("single-phase variant %+v (found %v)", v, ok)
	}
	if !d.Reports(MeasureDraw) {
		t.Error("the charger does not report its own draw")
	}
	if d.FailSafe.MaxLevel > d.Min {
		t.Errorf("the charger's fail-safe draws %g A, above its floor %g A", d.FailSafe.MaxLevel, d.Min)
	}
}

// REQ-DEVICE-DECLARATION-001.C1: a type driven over OCPP is sent charging
// limits, so each of its variants states a phase count, one being enough; a
// type that is sent none, a device profile's among them, is not asked for one.
func TestPhaseCountAskedOfOCPPTypesOnly(t *testing.T) {
	const item = "variant single-phase phase count"
	if v, _ := Charger.Variant("single-phase"); v.Phases != 1 {
		t.Errorf("the single-phase variant declares %d phases, want 1", v.Phases)
	}
	with := func(n int) Declaration {
		d := Charger
		d.Variants = []Variant{{Name: "single-phase", NominalV: 230, MinV: 180, MaxV: 270, Phases: n}}
		return d
	}
	if m := with(1).Missing(); len(m) != 0 {
		t.Errorf("boundary, one phase: Missing() = %q", m)
	}
	if _, err := NewRegistry(with(0)); err == nil || !strings.Contains(err.Error(), item) {
		t.Errorf("no phase count over OCPP: NewRegistry = %v, want %q named", err, item)
	}
	two := with(1)
	two.Variants = append(two.Variants, Variant{Name: "other", NominalV: 230, MinV: 180, MaxV: 270})
	if m := two.Missing(); !slices.Equal(m, []string{"variant other phase count"}) {
		t.Errorf("a second variant without a count: Missing() = %q", m)
	}
	profile := with(0)
	profile.Source, profile.Protocol = DeviceProfile, ""
	compiled := with(0)
	compiled.Protocol = ""
	for name, d := range map[string]Declaration{"a device profile's type": profile, "a compiled type sent no charging limit": compiled} {
		if m := d.Missing(); len(m) != 0 {
			t.Errorf("%s with no phase count: Missing() = %q, want nothing", name, m)
		}
	}
}

// DEC-LOAD-INTERFACE-SERVES-EVERY-LOAD-KIND: one registry, one entry per type.
func TestRegistryRefusesDuplicate(t *testing.T) {
	if _, err := NewRegistry(Charger, Charger); err == nil || !strings.Contains(err.Error(), "ocpp-charger") {
		t.Errorf("a duplicate device type: err = %v", err)
	}
}

// REQ-DEVICE-DECLARATION-001.C1: a declaration that lacks an item is refused
// by the one registry every declaration enters, naming the type and the item,
// whatever its source, so no reader of the registry meets an absent item.
func TestRegistryRefusesIncomplete(t *testing.T) {
	for _, src := range []Source{CompiledDriver, DeviceProfile} {
		d := Charger
		d.Type, d.Source = "bare", src
		d.Protections, d.FailSafe = nil, nil
		_, err := NewRegistry(Charger, d)
		if err == nil {
			t.Fatalf("%s: a declaration without protections or fail-safe is registered", src)
		}
		for _, want := range []string{`"bare"`, "device protections", "device fail-safe"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: the refusal %q does not name %s", src, err, want)
			}
		}
	}
	if _, err := NewRegistry(Charger); err != nil {
		t.Errorf("a complete declaration is refused: %v", err)
	}
}

// REQ-DEVICE-DECLARATION-001.C3: the charger declaration holds only what every
// charger of the type shares: its floor is the signalling standard's lowest
// current and its ceiling the most that signalling can express, so no charger
// of the type is refused a range the standard allows.
func TestChargerDeclarationHoldsTheStandardsRange(t *testing.T) {
	if Charger.Min != 6 || Charger.Max != 80 {
		t.Errorf("the charger declares %g to %g A, want the signalling standard's 6 to 80 A", Charger.Min, Charger.Max)
	}
}

// profileOnOff is a complete declaration of the on/off shape served through a
// device profile.
func profileOnOff() Declaration {
	d := Charger
	d.Type, d.Source, d.Shape, d.Unit = "profile-heater", DeviceProfile, Discrete, Watts
	d.Min, d.Max, d.Resolution = 2000, 2000, 1
	d.Protections = &protectDeclared
	return d
}

// REQ-DEVICE-DECLARATION-001.C1: a declaration served through a profile of the
// on/off shape that declares no minimum on time or no minimum off time is
// incomplete, naming the missing one; with both it is complete (positive,
// near-miss, boundary at one nanosecond), and a compiled driver's declaration
// is not judged by this item.
func TestOnOffProfileMustDeclareMinimumOnAndOffTimes(t *testing.T) {
	d := profileOnOff()
	if m := d.Missing(); len(m) != 0 {
		t.Fatalf("a complete on/off profile declaration lacks %v", m)
	}
	for _, c := range []struct {
		item string
		set  func(*protectDeclaredT)
	}{{"minimum on time", func(p *protectDeclaredT) { p.MinOn = 0 }}, {"minimum off time", func(p *protectDeclaredT) { p.MinOff = 0 }}} {
		p := protectDeclared
		c.set(&p)
		d := profileOnOff()
		d.Protections = &p
		m := d.Missing()
		if len(m) != 1 || !strings.Contains(m[0], c.item) {
			t.Errorf("without the %s the declaration lacks %v, want only that item", c.item, m)
		}
	}
	p := protectDeclared
	p.MinOn, p.MinOff = 1, 1
	d.Protections = &p
	if m := d.Missing(); len(m) != 0 {
		t.Errorf("minimum on and off times of one nanosecond are refused: %v", m)
	}
	compiled := profileOnOff()
	compiled.Source, compiled.Protections = CompiledDriver, &protectDeclaredT{}
	if m := compiled.Missing(); len(m) != 0 {
		t.Errorf("a compiled on/off declaration is refused for its protections: %v", m)
	}
}

// REQ-DEVICE-DECLARATION-001.C1: a progress unit the system does not know is
// an incomplete declaration; none means the device reports no progress.
func TestProgressUnitMustBeKnown(t *testing.T) {
	d := Charger
	if d.ReportsProgress() || len(d.Missing()) != 0 {
		t.Fatalf("a declaration with no progress unit reports progress or is incomplete: %v", d.Missing())
	}
	d.ProgressUnit = "furlongs"
	if m := d.Missing(); len(m) != 1 || !strings.Contains(m[0], "progress unit") {
		t.Errorf("an unknown progress unit lacks %v", m)
	}
	d.ProgressUnit = "kWh"
	if !d.ReportsProgress() || len(d.Missing()) != 0 {
		t.Errorf("a known progress unit is refused: %v", d.Missing())
	}
}
