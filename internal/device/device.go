// Package device holds the declaration of every supported device type and the
// one registry they are entered in (DEF-DEVICE-TYPE). A declaration from a
// compiled driver and, later, one from a device profile enter the same
// registry and pass the same completeness check
// (DEC-LOAD-INTERFACE-SERVES-EVERY-LOAD-KIND, REQ-DEVICE-DECLARATION-001.C1).
// A device type's declaration fixes only what every device it drives shares;
// the installation configuration states the rest, limits and protections
// that may only tighten the declaration and characteristics that it may state
// in either direction (DEC-DEVICE-TYPE-FIXES-ONLY-WHAT-EVERY-DEVICE-SHARES).
package device

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
)

// Shape is a device type's control shape.
type Shape string

// The control shapes.
const (
	// Continuous: commanded at any level in its range, in whole steps of its
	// resolution.
	Continuous Shape = "continuous"
	// Discrete: commanded on or off.
	Discrete Shape = "discrete"
)

// Protocol is the protocol a compiled driver reaches a device type over.
type Protocol string

// The protocols.
const (
	// OCPP16: OCPP-J 1.6, with the device as the charge point and the system
	// as its central system (DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM).
	OCPP16 Protocol = "OCPP-J 1.6"
)

// Unit is the unit a device type is commanded in.
type Unit string

// The command units.
const (
	// Amps: the device is commanded in current, so its draw in watts depends
	// on the voltage it runs at.
	Amps Unit = "A"
	// Watts: the device is commanded, and known, only in watts.
	Watts Unit = "W"
)

// Source is how a device type is served.
type Source string

// The sources of a device type.
const (
	// CompiledDriver: served by a driver compiled into the artefact.
	CompiledDriver Source = "compiled driver"
	// DeviceProfile: served through a device profile file the installation
	// configuration names.
	DeviceProfile Source = "device profile"
)

// The states the system relies on a device to report. Every declaration lists
// each, as reported or as one it cannot report (REQ-DEVICE-DECLARATION-001).
var ReliedStates = []string{"run state", "availability", "fault", "fail-safe armed"}

// The measurements every declaration lists, as reported or not. Draw is the
// load's own measured draw (DEC-SITE-SIGNAL-NET-OF-CONTROLLED-LOADS); voltage
// is optional for control and never makes surplus stale.
var ReliedMeasurements = []string{MeasureDraw, MeasureVoltage, MeasureEnergy}

// Measurement names.
const (
	MeasureDraw    = "draw"
	MeasureVoltage = "voltage"
	MeasureEnergy  = "energy"
)

// Report is one state or measurement a declaration lists: whether the device
// reports it, or declares it cannot.
type Report struct {
	Name     string
	Reported bool
}

// FailSafe is the device fail-safe (DEF-DEVICE-FAIL-SAFE): how soon after the
// system stops refreshing its control it engages, and the most the device
// draws under it, in the declaration's unit.
type FailSafe struct {
	After    time.Duration
	MaxLevel float64
}

// Variant is a variant of the device type an installer selects between. A
// variant states the nominal voltage it runs at and the plausible range of a
// voltage it reports; a reported voltage outside that range is not believed,
// and the range's low end is the lowest voltage the load can plausibly run at.
// Phases is how many phases a charging limit sent to a device of the variant
// is for; zero is not declared, as for a type that is sent no such limit.
type Variant struct {
	Name                 string
	NominalV, MinV, MaxV float64
	Phases               int
}

// Declaration is a device type's declaration (DEF-DEVICE-TYPE).
type Declaration struct {
	// Type is the name an installation configuration selects it by.
	Type   string
	Source Source
	// Protocol is the protocol its compiled driver speaks; empty for a type
	// served through a device profile.
	Protocol Protocol
	Shape    Shape
	Unit     Unit
	// Min and Max are its commandable range and Resolution the step it is
	// commanded in, in Unit. Min is its floor (DEF-FLOOR).
	Min, Max, Resolution float64
	// ResponseTime is how long after a change its draw may take to follow.
	ResponseTime time.Duration
	// Protections are its device protections (DEF-DEVICE-PROTECTION); a
	// declaration that has none declares an empty set, never nil.
	Protections *protect.Declared
	FailSafe    *FailSafe
	// States and Measurements are what it reports, each listed as reported
	// or declared unreportable.
	States       []Report
	Measurements []Report
	Variants     []Variant
	// AlwaysAvailable: the load has no sessions (DEF-SESSION).
	AlwaysAvailable bool
	// Alternative: it has an alternative means of reducing its draw.
	Alternative bool
	// ProgressUnit is the unit of the progress towards a target the device
	// reports (one of ProgressUnits); empty for a device that reports none.
	ProgressUnit string
}

// ProgressUnits are the units a device may report its progress towards a
// target in.
var ProgressUnits = []string{"percent", "kWh"}

// ReportsProgress says whether the device reports progress towards a target.
func (d Declaration) ReportsProgress() bool { return d.ProgressUnit != "" }

// Reports says whether the declaration lists the named state or measurement
// as reported.
func (d Declaration) Reports(name string) bool {
	for _, r := range append(slices.Clone(d.States), d.Measurements...) {
		if r.Name == name {
			return r.Reported
		}
	}
	return false
}

// Variant returns the named variant and whether the declaration has it.
func (d Declaration) Variant(name string) (Variant, bool) {
	for _, v := range d.Variants {
		if v.Name == name {
			return v, true
		}
	}
	return Variant{}, false
}

// Missing names each item of the declaration that is absent or unusable; none
// for a complete declaration (REQ-DEVICE-DECLARATION-001.C1).
func (d Declaration) Missing() []string {
	var m []string
	add := func(ok bool, item string) {
		if !ok {
			m = append(m, item)
		}
	}
	pos := func(x float64) bool { return x > 0 && !math.IsInf(x, 0) }
	add(d.Type != "", "type name")
	add(d.Source == CompiledDriver || d.Source == DeviceProfile, "source")
	add(d.Shape == Continuous || d.Shape == Discrete, "control shape")
	add(d.Unit == Amps || d.Unit == Watts, "command unit")
	add(pos(d.Min) && pos(d.Max) && d.Min <= d.Max, "commandable range")
	add(pos(d.Resolution), "resolution")
	// A discrete device has one level, its on draw, commanded and known in
	// watts: its commandable range is that one value.
	add(d.Shape != Discrete || d.Unit == Watts && d.Min == d.Max, "an on draw (a discrete device is commanded in watts, with its minimum its maximum)")
	add(d.ResponseTime > 0, "response time")
	add(d.Protections != nil, "device protections")
	add(d.FailSafe != nil, "device fail-safe")
	add(d.FailSafe != nil && d.FailSafe.After > 0, "how soon the device fail-safe engages")
	add(d.FailSafe != nil && d.FailSafe.MaxLevel >= 0 && !math.IsInf(d.FailSafe.MaxLevel, 0) && !math.IsNaN(d.FailSafe.MaxLevel),
		"the most the device draws under its fail-safe")
	for _, s := range ReliedStates {
		add(listed(d.States, s), "reported state "+s)
	}
	for _, s := range ReliedMeasurements {
		add(listed(d.Measurements, s), "reported measurement "+s)
	}
	add(d.ProgressUnit == "" || slices.Contains(ProgressUnits, d.ProgressUnit), "a progress unit the system knows ("+strings.Join(ProgressUnits, ", ")+")")
	// An appliance served by a profile that can short-cycle has its minimum
	// on and off times as its only protection, so they must be declared.
	if d.Source == DeviceProfile && d.Shape == Discrete && d.Protections != nil {
		add(d.Protections.MinOn > 0, "minimum on time (a device of the on/off shape must declare it)")
		add(d.Protections.MinOff > 0, "minimum off time (a device of the on/off shape must declare it)")
	}
	add(len(d.Variants) > 0, "variants")
	for i, v := range d.Variants {
		name := v.Name
		if name == "" {
			name = fmt.Sprint(i)
			m = append(m, fmt.Sprintf("variant %s name", name))
		}
		add(pos(v.NominalV), fmt.Sprintf("variant %s nominal voltage", name))
		add(pos(v.MinV) && pos(v.MaxV) && v.MinV <= v.NominalV && v.NominalV <= v.MaxV,
			fmt.Sprintf("variant %s plausible voltage range", name))
		// Every charging limit sent over OCPP states it; no other type is
		// sent one.
		add(d.Protocol != OCPP16 || v.Phases > 0, fmt.Sprintf("variant %s phase count", name))
	}
	return m
}

func listed(rs []Report, name string) bool {
	return slices.ContainsFunc(rs, func(r Report) bool { return r.Name == name })
}

// Registry holds the declaration of every supported device type.
type Registry struct {
	byType map[string]Declaration
}

// NewRegistry is a registry holding the given declarations. Every
// declaration, from a compiled driver or a device profile, enters through
// this one completeness check: it is an error when one lacks an item of its
// declaration, naming the type and each item, or when two share a type name
// (REQ-DEVICE-DECLARATION-001.C1). Nothing that reads a registered
// declaration need guard against an absent item.
func NewRegistry(ds ...Declaration) (*Registry, error) {
	r := &Registry{byType: map[string]Declaration{}}
	for _, d := range ds {
		if m := d.Missing(); len(m) > 0 {
			return nil, fmt.Errorf("device type %q: its declaration lacks %s", d.Type, strings.Join(m, ", "))
		}
		if _, dup := r.byType[d.Type]; dup {
			return nil, fmt.Errorf("device type %q is declared twice", d.Type)
		}
		r.byType[d.Type] = d
	}
	return r, nil
}

// Lookup returns the declaration of the named device type.
func (r *Registry) Lookup(name string) (Declaration, bool) {
	d, ok := r.byType[name]
	return d, ok
}

// All returns every declaration, ordered by type name.
func (r *Registry) All() []Declaration {
	ds := make([]Declaration, 0, len(r.byType))
	for _, d := range r.byType {
		ds = append(ds, d)
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i].Type < ds[j].Type })
	return ds
}

// Supported returns the device type names, ordered.
func (r *Registry) Supported() []string {
	var names []string
	for _, d := range r.All() {
		names = append(names, d.Type)
	}
	return names
}

// compiled is every device type served by a compiled driver.
var compiled = []Declaration{Charger}

// Compiled is the registry of the device types the artefact serves through
// its compiled drivers.
func Compiled() *Registry {
	r, err := NewRegistry(compiled...)
	if err != nil {
		panic(err) // an incomplete or duplicate compiled-in declaration is a build defect, caught by test
	}
	return r
}
