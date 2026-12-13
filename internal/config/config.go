// Package config reads the installation configuration
// (DEF-INSTALLATION-CONFIGURATION): one YAML file the installer edits by hand,
// read strictly, refused whole when any item is unrecognised, repeated, out of
// range, missing where it bounds safety, or unusable, with every problem named
// in one report (DEC-INSTALLATION-CONFIG-STRICT-YAML, REQ-CONFIG-REFUSED-001).
//
// YAML is read with go.yaml.in/yaml/v3, the module's one dependency: the Go
// standard library has no YAML reader (DEC-DEPENDENCIES-ONLY-WHERE-STDLIB-LACKS).
//
// Validation is this one library function, [Parse] (or [ReadFile] for a file), so
// the validate command, the control mode and the command gate all refuse the
// same files.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	// The zone database is carried inside the artefact, so a host with none
	// reads a site's zone all the same (DEC-SUPPORTED-PLATFORMS).
	_ "time/tzdata"

	"go.yaml.in/yaml/v3"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/device"
)

// Binding is how one measurement is read from the message broker
// (DEC-SITE-MEASUREMENTS-FROM-THE-BROKER), with the freshness bound and
// plausible range that judge each reading (DEF-STALE-MEASUREMENT). For a
// load's own draw that its device reports itself, Topic is empty and only the
// freshness bound and plausible range apply.
type Binding struct {
	Topic string
	// Field is the field of the message that holds the value; empty when the
	// message is the bare number.
	Field string
	// Unit is "W" or "kW"; Scale multiplies the value; Inverted is set when
	// the source's sign is opposite to the system's (import and draw positive).
	Unit     string
	Scale    float64
	Inverted bool
	// Freshness is how old a reading may be and still count; MinW and MaxW
	// its plausible range, in watts.
	Freshness  time.Duration
	MinW, MaxW float64
}

// Site is the site's part of the installation.
type Site struct {
	// HardLimitA is the site's hard limit (DEF-HARD-LIMIT), in amps.
	HardLimitA float64
	// ImportLimitW is the site's import limit, zero for none, and
	// ImportLimitTime how long import may stay above it.
	ImportLimitW    float64
	ImportLimitTime time.Duration
	// FallbackGrace is how long data may stay stale before a load not
	// entitled to grid draw is stopped.
	FallbackGrace time.Duration
	Grid          Binding
	// Zone is the site's local time zone, which local windows and local days
	// are reckoned in (REQ-LOCAL-TIME-001).
	Zone *time.Location
}

// Load is one controlled load (DEF-CONTROLLED-LOAD).
type Load struct {
	Name        string
	Declaration device.Declaration
	Variant     device.Variant
	// HardLimitA is the load's hard limit, in amps.
	HardLimitA float64
	// Draw is the source of the load's own measured draw.
	Draw Binding
	// FailSafeConfirmTime is how long the system allows to confirm the
	// load's device fail-safe is armed.
	FailSafeConfirmTime time.Duration
	// StepA is the step the load is commanded in, a whole multiple of its
	// declared resolution (amp-commanded loads only).
	StepA float64
	// FailSafeAfter is how soon the device fail-safe engages: the declared
	// time, or a shorter one the file sets.
	FailSafeAfter time.Duration
	// Protections are the declared device protections as the file tightens
	// them.
	Protections protect.Declared
	// ChargePointID is the id a charger connects with, the one id its
	// central system admits for the load; Password, empty for none, is the
	// password it must give (DEC-CHARGER-ADMISSION-AND-PAUSE). Chargers only.
	ChargePointID, Password string
	// PauseMethod is how the load pauses (chargers only).
	PauseMethod PauseMethod
}

// PauseMethod is how a charger load pauses (DEC-CHARGER-ADMISSION-AND-PAUSE).
type PauseMethod string

// The pause methods.
const (
	// PauseZeroLimit pauses by a zero-amp limit, with a stop of the
	// transaction only where the charger does not honour it. The default.
	PauseZeroLimit PauseMethod = "zero-limit"
	// PauseHoldFloor holds the load at its floor where the core pauses it
	// for want of sustained surplus, for a vehicle that will not wake after a
	// pause; every other stop still pauses it by a zero-amp limit.
	PauseHoldFloor PauseMethod = "hold-floor"
)

// OCPP is where the system's OCPP central system listens for chargers.
type OCPP struct {
	// Listen is the address and port it listens on, as host:port; an empty
	// host listens on every address of the host.
	Listen string
}

// Installation is a configuration that passed every check. Nothing of a
// refused file reaches it. Only [Parse] makes one, and nothing outside this
// package can change one: its values are read through accessors that hand out
// copies, so what a holder does with them never reaches the installation, and
// a copy of the struct carries the same values it read
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
type Installation struct {
	site   Site
	ocpp   OCPP
	loads  []Load
	tuning Tuning
	// accepted is set only by [Parse] on a configuration with no problem, so
	// an installation built by hand is never taken for one the validate
	// command accepted (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
	accepted bool
}

// Accepted reports whether the validate command's own reading accepted this
// installation: true only for one [Parse] gave, never for one built by hand.
func (in *Installation) Accepted() bool { return in != nil && in.accepted }

// Site is a copy of the site's part of the installation.
func (in *Installation) Site() Site { return in.site }

// OCPP is where the OCPP central system listens for the chargers.
func (in *Installation) OCPP() OCPP { return in.ocpp }

// Tuning is a copy of the control tuning.
func (in *Installation) Tuning() Tuning { return in.tuning }

// Loads is a copy of every controlled load, in the file's order; changing it
// changes nothing of the installation.
func (in *Installation) Loads() []Load {
	ls := make([]Load, len(in.loads))
	for i, l := range in.loads {
		ls[i] = l.clone()
	}
	return ls
}

// Load is a copy of load i, in the file's order.
func (in *Installation) Load(i int) Load { return in.loads[i].clone() }

// Clone is a copy of the installation that shares nothing with it, accepted
// as it is.
func (in *Installation) Clone() *Installation {
	if in == nil {
		return nil
	}
	c := *in
	c.loads = in.Loads()
	return &c
}

// clone is a copy of the load that shares nothing with it: its declaration's
// lists and records are copied too, so neither the registry it was read
// from nor a holder of the copy reaches the installation's.
func (l Load) clone() Load {
	d := &l.Declaration
	if d.Protections != nil {
		p := *d.Protections
		d.Protections = &p
	}
	if d.FailSafe != nil {
		f := *d.FailSafe
		d.FailSafe = &f
	}
	d.States = slices.Clone(d.States)
	d.Measurements = slices.Clone(d.Measurements)
	d.Variants = slices.Clone(d.Variants)
	return l
}

// The keys each section knows.
var (
	topKeys       = []string{"site", "ocpp", "loads", "tuning"}
	ocppKeys      = []string{"listen"}
	siteKeys      = []string{"zone", "hard_limit_a", "import_limit_w", "import_limit_time", "fallback_grace", "grid"}
	bindingKeys   = []string{"topic", "field", "unit", "scale", "sign", "freshness", "plausible"}
	plausibleKeys = []string{"min_w", "max_w"}
	loadKeys      = []string{"name", "type", "variant", "hard_limit_a", "fail_safe_confirm_time", "draw", "step_a", "fail_safe_after", "protections",
		"charge_point_id", "password", "pause_method"}
	protectionKeys = []string{"min_on", "min_off", "max_stops", "stop_period"}
)

// noDefault is why a safety-bounding value must be set (OBL-SAFETY-001.C3).
const noDefault = "; it bounds safety, so it has no default and must be set in the file"

// ReadFile reads and checks the file at path against the device types in reg.
// The error is a [Report] when the file was read but refused.
func ReadFile(path string, reg *device.Registry) (*Installation, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read the configuration file: %w", err)
	}
	in, rep := Parse(b, reg)
	if len(rep) > 0 {
		return nil, rep
	}
	return in, nil
}

// Parse reads and checks a configuration against the device types in reg. It
// finds every problem in one read and returns them all; a configuration with
// any problem gives no installation.
func Parse(b []byte, reg *device.Registry) (*Installation, Report) {
	r := &reader{}
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return nil, Report{syntaxProblem(err)}
	}
	// Whatever follows the first document is read too: a second document is a
	// problem, and so is anything there that is not readable as YAML.
	var extra yaml.Node
	switch err := dec.Decode(&extra); {
	case err == nil:
		r.add(&extra, "", "the file holds more than one document; it must hold exactly one")
	case !errors.Is(err, io.EOF):
		r.problems = append(r.problems, syntaxProblem(err))
	}
	root := &yaml.Node{Kind: yaml.MappingNode, Line: 1, Column: 1}
	if len(doc.Content) > 0 {
		root = doc.Content[0]
	}
	top := r.section(root, root, "", topKeys)
	f := &file{site: top.sub("site", siteKeys), tuning: top.sub("tuning", TuningKeys())}
	in := &Installation{site: readSite(f.site), tuning: readTuning(f.tuning)}
	f.in = in
	in.loads = f.readLoads(top, reg)
	in.ocpp = readOCPP(top.sub("ocpp", ocppKeys), in.loads)
	if rep := r.sorted(); len(rep) > 0 {
		return nil, rep
	}
	// The installation keeps its own copy of each declaration, so a change
	// to the registry it was read from never reaches it.
	in.loads = in.Loads()
	in.accepted = true
	return in, nil
}

// syntaxProblem is the YAML library's own complaint about a file that is not
// YAML at all, with its line where it gives one.
func syntaxProblem(err error) Problem {
	msg := strings.TrimPrefix(err.Error(), "yaml: ")
	p := Problem{Line: 1, Column: 1, Message: "not readable as YAML: " + msg}
	var line int
	if _, e := fmt.Sscanf(msg, "line %d:", &line); e == nil {
		p.Line = line
		p.Message = "not readable as YAML:" + strings.SplitN(msg, ":", 2)[1]
	}
	return p
}

// file holds the sections a load's checks read beside its own.
type file struct {
	site, tuning *section
	in           *Installation
}

func readSite(s *section) Site {
	var st Site
	var ok bool
	if st.HardLimitA, ok = s.atLeast("hard_limit_a", 0, true); !ok && !s.has("hard_limit_a") {
		s.missing("hard_limit_a", "the site's hard limit in amps"+noDefault)
	}
	if st.ImportLimitW, ok = s.atLeast("import_limit_w", 0, false); !ok && !s.has("import_limit_w") {
		s.missing("import_limit_w", "the site's import limit in watts (0 for none)"+noDefault)
	}
	if st.ImportLimitTime, ok = s.duration("import_limit_time", false); !ok && !s.has("import_limit_time") {
		s.missing("import_limit_time", "how long import may stay above the import limit"+noDefault)
	}
	if st.FallbackGrace, ok = s.duration("fallback_grace", false); !ok && !s.has("fallback_grace") {
		s.missing("fallback_grace", "how long data may stay stale before a load is stopped"+noDefault)
	}
	st.Grid = readBinding(s.sub("grid", bindingKeys), "the broker topic the site's grid measurement is read from must be set")
	st.Zone = readZone(s)
	return st
}

// readZone reads the site's local time zone: a name from the standard zone
// database, which has no default (REQ-LOCAL-TIME-001). The database is read
// from inside the artefact where the host has none.
func readZone(s *section) *time.Location {
	name, ok := s.text("zone")
	if !ok {
		if !s.has("zone") {
			s.missing("zone", "the site's local time zone, named as the standard time zone database names it (such as Europe/London); it has no default and must be set")
		}
		return nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil || name == "Local" {
		s.r.add(s.vals["zone"], join(s.path, "zone"), "%q is not a time zone of the standard time zone database; name the site's zone as the database does, such as Europe/London or Australia/Sydney", name)
		return nil
	}
	return loc
}

// readBinding reads a measurement binding. Its freshness bound and plausible
// range bound safety and must be set; its source (topic and unit) must be set
// when sourceWhy, which says why, is not empty.
func readBinding(s *section, sourceWhy string) Binding {
	b := Binding{Scale: 1}
	var ok bool
	b.Topic, _ = s.text("topic")
	if sourceWhy != "" || s.has("topic") || s.has("unit") || s.has("field") {
		if !s.has("topic") {
			if sourceWhy == "" {
				sourceWhy = "the broker topic this measurement is read from must be set"
			}
			s.missing("topic", sourceWhy)
		}
		if b.Unit, ok = s.oneOf("unit", "W", "kW"); !ok && !s.has("unit") {
			s.missing("unit", "the unit the source reports in (W or kW) must be set")
		}
	} else {
		for _, k := range []string{"scale", "sign"} {
			if s.has(k) {
				s.r.add(s.vals[k], join(s.path, k), "applies only to a measurement read from a broker topic")
			}
		}
	}
	b.Field, _ = s.text("field")
	if s.has("scale") {
		if b.Scale, ok = s.atLeast("scale", 0, true); !ok {
			b.Scale = 1
		}
	}
	if sign, ok := s.oneOf("sign", "as-is", "inverted"); ok {
		b.Inverted = sign == "inverted"
	}
	if b.Freshness, ok = s.duration("freshness", false); !ok && !s.has("freshness") {
		s.missing("freshness", "how old a reading may be and still count"+noDefault)
	}
	p := s.sub("plausible", plausibleKeys)
	minW, okMin := p.number("min_w")
	maxW, okMax := p.number("max_w")
	if !okMin && !p.has("min_w") {
		p.missing("min_w", "the lowest plausible reading in watts"+noDefault)
	}
	if !okMax && !p.has("max_w") {
		p.missing("max_w", "the highest plausible reading in watts"+noDefault)
	}
	if okMin && okMax && minW >= maxW {
		p.r.add(p.vals["max_w"], join(p.path, "max_w"), "%v is out of range: it must be above min_w (%v)", maxW, minW)
	}
	b.MinW, b.MaxW = minW, maxW
	return b
}

func (f *file) readLoads(top *section, reg *device.Registry) []Load {
	n := top.vals["loads"]
	if n == nil {
		top.missing("loads", "the file must describe its controlled load")
		return nil
	}
	if n.Kind != yaml.SequenceNode {
		top.r.add(n, "loads", "must be a list of loads (each starting with \"- \"), not %s", describe(n))
		return nil
	}
	if len(n.Content) == 0 {
		top.r.add(n, "loads", "the list is empty; the file must describe its controlled load")
	}
	var loads []Load
	ids := map[string]bool{}
	for i, item := range n.Content {
		if i == 1 {
			top.r.add(item, "loads[1]", "more than one controlled load is not supported yet: this version cannot share surplus between loads; describe one load")
		}
		s := top.r.section(item, item, fmt.Sprintf("loads[%d]", i), loadKeys)
		l := f.readLoad(s, reg)
		// DEC-CHARGER-ADMISSION-AND-PAUSE: an id admits one charger load only.
		if id := l.ChargePointID; id != "" {
			if ids[id] {
				s.r.add(s.vals["charge_point_id"], join(s.path, "charge_point_id"), "%q is the charge point id of another load; each charger connects with its own", id)
			}
			ids[id] = true
		}
		loads = append(loads, l)
	}
	return loads
}

func (f *file) readLoad(s *section, reg *device.Registry) Load {
	var l Load
	var ok bool
	if l.Name, ok = s.text("name"); !ok && !s.has("name") {
		s.missing("name", "every load needs a name")
	}
	if l.HardLimitA, ok = s.atLeast("hard_limit_a", 0, true); !ok && !s.has("hard_limit_a") {
		s.missing("hard_limit_a", "the load's hard limit in amps"+noDefault)
	}
	if l.FailSafeConfirmTime, ok = s.duration("fail_safe_confirm_time", false); !ok && !s.has("fail_safe_confirm_time") {
		s.missing("fail_safe_confirm_time", "the time allowed to confirm the load's device fail-safe"+noDefault)
	}
	decl, known := readType(s, reg)
	l.Declaration = decl
	why := ""
	if known && !decl.Reports(device.MeasureDraw) {
		why = fmt.Sprintf("device type %s does not report its own draw, so the load has no source for it: its draw must be read from a broker topic", decl.Type)
	}
	l.Draw = readBinding(s.sub("draw", bindingKeys), why)
	if !known {
		// Nothing below can be judged without the declaration; still report
		// what is wrong with the items themselves.
		s.duration("fail_safe_after", false)
		s.atLeast("step_a", 0, false)
		readProtections(s.sub("protections", protectionKeys), &protect.Declared{})
		s.text("charge_point_id")
		s.text("password")
		s.oneOf("pause_method", string(PauseZeroLimit), string(PauseHoldFloor))
		return l
	}
	if v, ok := s.text("variant"); ok {
		if l.Variant, ok = decl.Variant(v); !ok {
			s.r.add(s.vals["variant"], join(s.path, "variant"), "%q is not a variant of device type %s; its variants are %s",
				v, decl.Type, variantNames(decl))
		}
	} else if !s.has("variant") {
		s.missing("variant", fmt.Sprintf("choose the variant of device type %s that is installed (%s)", decl.Type, variantNames(decl)))
	}
	l.StepA = readStep(s, decl)
	l.FailSafeAfter = decl.FailSafe.After
	if d, ok := s.duration("fail_safe_after", false); ok {
		if d > decl.FailSafe.After {
			s.r.add(s.vals["fail_safe_after"], join(s.path, "fail_safe_after"),
				"%s would loosen the device type's declared fail-safe, which engages after %s; it may only be shortened", d, decl.FailSafe.After)
		} else {
			l.FailSafeAfter = d
		}
	}
	l.Protections = readProtections(s.sub("protections", protectionKeys), decl.Protections)
	readCharger(s, &l)
	f.checkLooser(s, l)
	f.checkRunnable(s, l)
	return l
}

// checkLooser refuses a load hard limit above the most current its device
// type declares it can draw: a configuration may set a load's limits only as
// tight as its device type declares or tighter (JRN-CONFIGURE-SITE-001.C4).
// For a load known only in watts that is its declared maximum at the low end
// of its variant's plausible voltage range. The site's hard limit is not a
// device's and may exceed it.
func (f *file) checkLooser(s *section, l Load) {
	d := l.Declaration
	maxA := d.Max
	if d.Unit == device.Watts {
		if l.Variant.MinV <= 0 {
			return // the variant is refused where it is read
		}
		maxA = d.Max / l.Variant.MinV
	}
	if l.HardLimitA > maxA {
		s.r.add(s.vals["hard_limit_a"], join(s.path, "hard_limit_a"),
			"%v A is looser than device type %s allows: the device can draw at most %.4g A; set the limit to %.4g A or less",
			l.HardLimitA, d.Type, maxA, maxA)
	}
}

func readType(s *section, reg *device.Registry) (device.Declaration, bool) {
	t, ok := s.text("type")
	if !ok {
		if !s.has("type") {
			s.missing("type", "every load must name its device type ("+strings.Join(reg.Supported(), ", ")+")")
		}
		return device.Declaration{}, false
	}
	d, ok := reg.Lookup(t)
	if !ok {
		s.r.add(s.vals["type"], join(s.path, "type"), "%q is not a supported device type; the supported types are %s",
			t, strings.Join(reg.Supported(), ", "))
		return device.Declaration{}, false
	}
	if d.Source != device.CompiledDriver {
		s.r.add(s.vals["type"], join(s.path, "type"), "%q is served by a device profile, which this version does not support", t)
		return device.Declaration{}, false
	}
	return d, true
}

func variantNames(d device.Declaration) string {
	var ns []string
	for _, v := range d.Variants {
		ns = append(ns, v.Name)
	}
	return strings.Join(ns, ", ")
}

// readStep reads the step an amp-commanded load is commanded in. A zero step
// could never command the load (REQ-CONFIG-REFUSED-001.C4); a step that is
// not a whole multiple of the declared resolution cannot be commanded.
func readStep(s *section, d device.Declaration) float64 {
	if d.Unit != device.Amps {
		if s.has("step_a") {
			s.r.add(s.vals["step_a"], join(s.path, "step_a"), "device type %s is commanded in watts, so it has no step in amps", d.Type)
		}
		return 0
	}
	step := d.Resolution
	x, ok := s.atLeast("step_a", 0, false)
	if !ok {
		return step
	}
	where := join(s.path, "step_a")
	switch k := x / d.Resolution; {
	case x == 0:
		s.r.add(s.vals["step_a"], where, "can never run the load: a step of 0 A could never command it to any level")
	case math.Abs(k-math.Round(k)) > 1e-9:
		s.r.add(s.vals["step_a"], where, "%v is out of range: it must be a whole multiple of the device type's resolution, %v A", x, d.Resolution)
	default:
		step = x
	}
	return step
}

// readProtections reads the file's tightening of the declared device
// protections. A value that would loosen one is refused
// (DEC-DEVICE-FACTS-FROM-DECLARATION, OBL-SAFETY-001.C3).
func readProtections(s *section, decl *protect.Declared) protect.Declared {
	p := *decl
	loosen := func(key string, declared any) {
		s.r.add(s.vals[key], join(s.path, key), "would loosen the device type's declared protection (%v); it may only be tightened", declared)
	}
	if d, ok := s.duration("min_on", true); ok {
		if d < decl.MinOn {
			loosen("min_on", decl.MinOn)
		} else {
			p.MinOn = d
		}
	}
	if d, ok := s.duration("min_off", true); ok {
		if d < decl.MinOff {
			loosen("min_off", decl.MinOff)
		} else {
			p.MinOff = d
		}
	}
	if n, ok := s.count("max_stops", true); ok {
		if decl.MaxStops > 0 && (n == 0 || n > decl.MaxStops) {
			loosen("max_stops", fmt.Sprintf("%d stops", decl.MaxStops))
		} else {
			p.MaxStops = n
		}
	}
	if d, ok := s.duration("stop_period", true); ok {
		if d < decl.StopPeriod {
			loosen("stop_period", decl.StopPeriod)
		} else {
			p.StopPeriod = d
		}
	}
	if p.MaxStops > 0 && p.StopPeriod <= 0 {
		s.r.add(s.at, join(s.path, "stop_period"), "missing; a limit on stops needs the period it applies over")
	}
	return p
}

// checkRunnable refuses a setting with which the load could never be started
// or never confirmed (REQ-CONFIG-REFUSED-001.C4). The file's other problems
// are reported where they are read; this judges only values that each read
// well but cannot work together.
func (f *file) checkRunnable(s *section, l Load) {
	d, v, in := l.Declaration, l.Variant, f.in
	who := "the load"
	if l.Name != "" {
		who += " " + l.Name
	}
	neverAt := func(sec *section, key string, at *yaml.Node, format string, a ...any) {
		if at == nil {
			at = s.at // a value left at its default: named at the load it stops
		}
		s.r.add(at, join(sec.path, key), "can never run "+who+": "+format, a...)
	}
	// The floor in amps; for a load known only in watts, at the lowest
	// plausible voltage, the most current it can draw at its floor.
	floorA := d.Min
	if d.Unit == device.Watts {
		floorA = math.NaN()
		if v.MinV > 0 {
			floorA = d.Min / v.MinV
		}
	}
	if l.HardLimitA > 0 && l.HardLimitA < floorA {
		neverAt(s, "hard_limit_a", s.vals["hard_limit_a"], "%v A is below the device type's lowest running current, %.4g A", l.HardLimitA, floorA)
	}
	if a := in.site.HardLimitA; a > 0 && a < floorA {
		neverAt(f.site, "hard_limit_a", f.site.vals["hard_limit_a"], "%v A is below the device type's lowest running current, %.4g A", a, floorA)
	}
	if b := l.Draw; b.MinW < b.MaxW {
		if b.MinW > 0 {
			neverAt(s, "draw.plausible.min_w", s.vals["draw"], "%v W is above zero, so a stopped load's reading is never plausible and it can never be started", b.MinW)
		}
		// The floor draw must be plausible at every voltage the variant
		// allows, so it is judged where it is greatest: the highest voltage
		// for a load commanded in amps; a load commanded in watts draws its
		// floor in watts at any voltage.
		floorW := d.Min
		if d.Unit != device.Watts {
			floorW = d.Min * v.MaxV
		}
		if v.MaxV > 0 && b.MaxW < floorW {
			neverAt(s, "draw.plausible.max_w", s.vals["draw"], "%v W is below the load's draw at its floor at the variant's highest voltage (%.4g W), so a reading of it running is not plausible at every voltage", b.MaxW, floorW)
		}
	}
	t := in.tuning
	if t.LossBound <= t.ReportInterval {
		neverAt(f.tuning, "loss_bound", f.tuning.vals["loss_bound"], "%s is not longer than the load's reporting interval (tuning.report_interval, %s), so the load would count as lost between its reports", t.LossBound, t.ReportInterval)
	}
	if see := d.ResponseTime + t.ReportInterval; l.FailSafeAfter > 0 && l.FailSafeAfter <= see {
		neverAt(s, "fail_safe_after", s.vals["fail_safe_after"], "the device fail-safe would engage after %s, before the load can be seen to follow a command (its response time %s plus its reporting interval, tuning.report_interval, %s), so it could never be seen to leave its fail-safe", l.FailSafeAfter, d.ResponseTime, t.ReportInterval)
	}
	// A charger's command lapses to its fail-safe the fail-safe time less the
	// tolerated clock skew after it is sent, given to the charger in whole
	// seconds; under a second it would lapse as it is sent
	// (DEC-CHARGER-ADMISSION-AND-PAUSE).
	if lapse := l.FailSafeAfter - time.Duration(float64(l.FailSafeAfter)*t.ClockSkewShare); d.Protocol == device.OCPP16 &&
		l.FailSafeAfter > 0 && lapse < time.Second {
		neverAt(s, "fail_safe_after", s.vals["fail_safe_after"], "a command would lapse to the device fail-safe %s after it is sent (the fail-safe time %s less the tolerated clock skew, tuning.clock_skew_share %v of it), under the one second a charger can be given, so every command would lapse as it is sent", lapse, l.FailSafeAfter, t.ClockSkewShare)
	}
	f.checkCore(s, l, who)
}

// checkCore is the guard against a load that could never run: it judges the
// decision core's configuration the installation builds for the load
// ([Installation.CoreConfig]), the one place its hard limits, the site's, its
// declared commandable range, its step and its voltage meet, at its variant's
// nominal voltage and at both ends of its plausible range. A configuration
// that leaves the load no level it may be commanded to, or no tolerance to be
// seen following its command at, is refused, naming the step and the limits
// by their place in the file (REQ-CONFIG-REFUSED-001.C4). The checks of
// single values above give the precise reasons; this one runs once each value
// it reads was read without a problem, so it catches what only their
// combination does.
func (f *file) checkCore(s *section, l Load, who string) {
	if !s.r.clean("site.hard_limit_a", join(s.path, "hard_limit_a"), join(s.path, "step_a"),
		join(s.path, "type"), join(s.path, "variant"), "tuning.tolerance_a") {
		return
	}
	if l.HardLimitA <= 0 || f.in.site.HardLimitA <= 0 {
		return // a limit left out: named where it is read
	}
	one := &Installation{site: f.in.site, tuning: f.in.tuning, loads: []Load{l}}
	vr := l.Variant
	for _, v := range []float64{vr.NominalV, vr.MinV, vr.MaxV} {
		c := one.coreAt(0, v)
		ctl := c.Control
		var why string
		switch {
		case !(ctl.StepW > 0):
			why = "its step is zero, so it could never be commanded to any level"
		case !(ctl.MaxW >= c.Load.FloorW) || !(ctl.MaxW > 0):
			why = fmt.Sprintf("the most it may be commanded to, in whole steps under those limits, is %.4g W, below its lowest running level, %.4g W", ctl.MaxW, c.Load.FloorW)
		case !(ctl.ToleranceW > 0):
			why = "it has no tolerance, so it could never be seen to follow its command"
		default:
			continue
		}
		// Named at the hard limit that binds: the load's own, which is never
		// above what its device can draw (checkLooser), or the site's.
		at, path := s.vals["hard_limit_a"], join(s.path, "hard_limit_a")
		if f.in.site.HardLimitA < l.HardLimitA {
			at, path = f.site.vals["hard_limit_a"], "site.hard_limit_a"
		}
		s.r.add(at, path, "can never run %s at %g V: with %s, %s and %s, %s",
			who, v, f.stepPlace(s, l), place(s, "hard_limit_a", "the load's hard limit", l.HardLimitA),
			place(f.site, "hard_limit_a", "the site's hard limit", f.in.site.HardLimitA), why)
		return
	}
}

// place names a value the file sets by its value and its place in the file.
func place(sec *section, key, what string, a float64) string {
	n := sec.vals[key]
	if n == nil {
		return fmt.Sprintf("%s %v A (%s)", what, a, join(sec.path, key))
	}
	return fmt.Sprintf("%s %v A (%s, line %d)", what, a, join(sec.path, key), n.Line)
}

// stepPlace names the step the load is commanded in and where it comes from.
func (f *file) stepPlace(s *section, l Load) string {
	d := l.Declaration
	if d.Unit == device.Watts {
		return fmt.Sprintf("its step of %v W (device type %s's resolution)", d.Resolution, d.Type)
	}
	if s.vals["step_a"] == nil {
		return fmt.Sprintf("its step of %v A (device type %s's resolution; %s not set)", l.StepA, d.Type, join(s.path, "step_a"))
	}
	return place(s, "step_a", "its step", l.StepA)
}

// readCharger reads a charger load's connection settings: the charge point id
// it connects with, which admits it and so has no default; an optional
// password, off unless set; and how it pauses, by default a zero-amp limit
// (DEC-CHARGER-ADMISSION-AND-PAUSE). A load of a device type not reached over
// OCPP may not set them.
func readCharger(s *section, l *Load) {
	keys := []string{"charge_point_id", "password", "pause_method"}
	if l.Declaration.Protocol != device.OCPP16 {
		for _, k := range keys {
			if s.has(k) {
				s.r.add(s.vals[k], join(s.path, k), "applies only to a charger reached over OCPP, which device type %s is not", l.Declaration.Type)
			}
		}
		return
	}
	if id, ok := s.text("charge_point_id"); ok {
		switch {
		case id == "":
			s.r.add(s.vals["charge_point_id"], join(s.path, "charge_point_id"), "is empty; give the charge point id the charger connects with")
		case strings.ContainsAny(id, "/?#%\\ \t"):
			s.r.add(s.vals["charge_point_id"], join(s.path, "charge_point_id"), "%q cannot be the last part of the address a charger dials: it may not hold a space, /, ?, #, %% or \\", id)
		default:
			l.ChargePointID = id
		}
	} else if !s.has("charge_point_id") {
		s.missing("charge_point_id", "the charge point id the charger connects with; only a charger connecting with it is admitted, so it has no default and must be set")
	}
	l.Password, _ = s.text("password")
	l.PauseMethod = PauseZeroLimit
	if m, ok := s.oneOf("pause_method", string(PauseZeroLimit), string(PauseHoldFloor)); ok {
		l.PauseMethod = PauseMethod(m)
	}
}

// readOCPP reads where the OCPP central system listens. It must be set where
// the file describes a charger, which connects to it; it has no default.
func readOCPP(s *section, loads []Load) OCPP {
	var o OCPP
	charger := slices.ContainsFunc(loads, func(l Load) bool { return l.Declaration.Protocol == device.OCPP16 })
	addr, ok := s.text("listen")
	switch {
	case !ok:
		if charger && !s.has("listen") {
			s.missing("listen", "the address and port the system listens on for chargers (such as \":8887\"); a charger is set to dial it, so it has no default and must be set")
		}
	default:
		_, port, err := net.SplitHostPort(addr)
		n, perr := strconv.Atoi(port)
		if err != nil || perr != nil || n < 1 || n > 65535 {
			s.r.add(s.vals["listen"], join(s.path, "listen"), "%q is not an address and port to listen on; write it as host:port, or :port for every address of the host, such as \":8887\"", addr)
			break
		}
		o.Listen = addr
	}
	return o
}
