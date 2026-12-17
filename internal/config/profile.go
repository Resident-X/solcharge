package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/device"
)

// A device profile is one self-contained file that describes a device type
// reached over the message broker: its declaration, and where each value of
// the fixed role vocabulary is found. It locates and labels values and
// computes nothing: it holds no expression, template or include, and is read
// as data with the configuration's strictness
// (DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES, REQ-DEVICE-PROFILE-001.C4).

// Role is where one value of a device is found among its topics and payloads
// (or, for the command and the fail-safe refresh, where it is sent), as one
// load's profile and base topic resolve it.
type Role struct {
	// Topic is the profile's topic for the role joined literally behind the
	// load's base topic.
	Topic string
	// Field is the field of the payload that holds the value; empty for a
	// bare value.
	Field string
	// Unit is the unit a measurement is reported in; Scale multiplies it
	// (and divides a command's level).
	Unit  string
	Scale float64
	// States maps each payload value of a state role to its meaning.
	States map[string]string
	// OnPayload and OffPayload are what a command to an on/off device
	// sends; Payload is what the fail-safe refresh sends.
	OnPayload, OffPayload, Payload string
}

// stateRole is one reported state of the role vocabulary: its role, the state
// the declaration lists it as, and the meanings a payload value may be given.
type stateRole struct {
	role, report string
	meanings     []string
}

// measureRole is one reported measurement of the vocabulary and the units its
// source may report in.
type measureRole struct {
	role, report string
	units        []string
}

// The role vocabulary is the declaration's own: every state and measurement a
// declaration lists as reported or not, plus the progress towards a target,
// the command and the fail-safe refresh (DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES).
var (
	stateRoles = []stateRole{
		{"run_state", "run state", []string{"running", "stopped"}},
		{"availability", "availability", []string{"available", "unavailable"}},
		{"fault", "fault", []string{"ok", "faulted"}},
		{"fail_safe_armed", "fail-safe armed", []string{"armed", "not-armed"}},
	}
	// satisfiedRole is the optional state role of a device that reports it has
	// all it needs. It is not a state of the declaration, so no profile or
	// device is incomplete for lacking it (DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES).
	satisfiedRole = stateRole{"satisfied", "", []string{"satisfied", "in-need"}}
	measureRoles  = []measureRole{
		{"draw", device.MeasureDraw, []string{"W", "kW"}},
		{"voltage", device.MeasureVoltage, []string{"V"}},
		{"energy", device.MeasureEnergy, []string{"Wh", "kWh"}},
	}
)

// The keys of the profile format.
var (
	profileKeys      = []string{"declaration", "roles"}
	declarationKeys  = []string{"shape", "unit", "min", "max", "resolution", "response_time", "protections", "fail_safe", "reports", "progress_unit", "variants", "always_available", "alternative"}
	failSafeKeys     = []string{"after", "max_level"}
	variantKeys      = []string{"name", "nominal_v", "min_v", "max_v"}
	stateRoleKeys    = []string{"topic", "field", "states"}
	measureRoleKeys  = []string{"topic", "field", "unit", "scale"}
	progressRoleKeys = []string{"topic", "field", "scale"}
	commandRoleKeys  = []string{"topic", "field", "scale", "on_payload", "off_payload"}
	refreshRoleKeys  = []string{"topic", "payload"}
	identityRoleKeys = []string{"topic", "field"}
)

// reportKeys are the keys of the declaration's reports: one per state and
// measurement of the role vocabulary.
func reportKeys() []string { return append(stateRoleNames(), measureRoleNames()...) }

// profileRoleKeys are the roles of the vocabulary: the declaration's own,
// the progress, the command, the fail-safe refresh, the optional identity
// the device reports of itself and the optional satisfied state.
func profileRoleKeys() []string {
	return append(reportKeys(), "progress", "command", "fail_safe_refresh", "identity", "satisfied")
}

func stateRoleNames() (n []string) {
	for _, r := range stateRoles {
		n = append(n, r.role)
	}
	return n
}

func measureRoleNames() (n []string) {
	for _, r := range measureRoles {
		n = append(n, r.role)
	}
	return n
}

// profile is one profile as read: its declaration and the roles it binds, with
// the topics as the profile writes them.
type profile struct {
	name  string
	decl  device.Declaration
	roles map[string]Role
}

// readProfiles reads every profile the configuration names, each file as data
// with the configuration's strictness. It returns the profiles that read
// without a problem by name (a refused one is nil), and every named name. The
// problems in the profile files go to f.profileProblems, each with its file.
func (f *file) readProfiles(top *section, dir string, reg *device.Registry) {
	f.profiles = map[string]*profile{}
	n := top.vals["profiles"]
	if n == nil {
		return
	}
	if n.Kind != yaml.MappingNode {
		top.r.add(n, "profiles", "must be a set of named profiles (name: file), not %s", describe(n))
		return
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		name, path := k.Value, join("profiles", k.Value)
		if _, dup := f.profiles[name]; dup {
			top.r.add(k, path, "repeated")
			continue
		}
		f.profiles[name] = nil
		switch {
		case strings.TrimSpace(name) == "":
			top.r.add(k, "profiles", "a profile needs a name")
		case func() bool { _, ok := reg.Lookup(name); return ok }():
			top.r.add(k, path, "is the name of a device type served by a compiled driver; name the profile for its own device type")
		case v.Kind != yaml.ScalarNode || v.Tag != "!!str" || strings.TrimSpace(v.Value) == "":
			top.r.add(v, path, "must be the path of the profile file, not %s", describe(v))
		default:
			f.readProfileFile(top.r, name, v, path, dir)
		}
	}
}

// readProfileFile reads the profile file at the path node v names, relative
// to the configuration's directory.
func (f *file) readProfileFile(r *reader, name string, v *yaml.Node, path, dir string) {
	full, problem := resolveProfilePath(dir, v.Value)
	if problem != "" {
		r.add(v, path, "%s", problem)
		return
	}
	b, err := os.ReadFile(full)
	if err != nil {
		r.add(v, path, "cannot read the profile file %s: %v", v.Value, errors.Unwrap(err))
		return
	}
	if f.profileBytes == nil {
		f.profileBytes = map[string][]byte{}
	}
	f.profileBytes[name] = b
	pr := &reader{}
	p := readProfile(pr, b, name)
	if len(pr.problems) > 0 {
		for _, pb := range pr.sorted() {
			pb.File = full
			f.profileProblems = append(f.profileProblems, pb)
		}
		return
	}
	f.profiles[name] = p
}

// resolveProfilePath is the file a profile path names: relative to the
// configuration's directory, and never outside it, by name or by a link.
func resolveProfilePath(dir, p string) (string, string) {
	switch {
	case dir == "":
		return "", "the configuration's directory is not known, so a profile file cannot be read"
	case filepath.IsAbs(p):
		return "", fmt.Sprintf("%q is an absolute path; a profile path is relative to the configuration's directory", p)
	}
	clean := filepath.Clean(p)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Sprintf("%q leaves the configuration's directory; a profile file lies within it", p)
	}
	full := filepath.Join(dir, clean)
	realDir, derr := filepath.EvalSymlinks(dir)
	realFull, ferr := filepath.EvalSymlinks(full)
	if derr == nil && ferr == nil {
		if rel, err := filepath.Rel(realDir, realFull); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Sprintf("%q leaves the configuration's directory through a link; a profile file lies within it", p)
		}
	}
	return full, ""
}

// readProfile reads one profile document, finding every problem in it.
func readProfile(r *reader, b []byte, name string) *profile {
	root := decodeDocument(r, b)
	if root == nil {
		return nil
	}
	top := r.section(root, root, "", profileKeys)
	d := readProfileDeclaration(top.sub("declaration", declarationKeys), name)
	// A role is not refused for what a declaration item that was itself
	// refused would have said.
	roles := readRoles(top.sub("roles", profileRoleKeys()), d, !r.clean("declaration.progress_unit"))
	return &profile{name: name, decl: d, roles: roles}
}

// decodeDocument reads b as exactly one YAML document, reporting a syntax
// problem or a further document; nil when it cannot be read at all.
func decodeDocument(r *reader, b []byte) *yaml.Node {
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		r.problems = append(r.problems, syntaxProblem(err))
		return nil
	}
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
	return root
}

// readProfileDeclaration reads the profile's declaration and, when each item
// read well, checks it complete by the one completeness check every
// declaration passes, naming each missing item.
func readProfileDeclaration(s *section, name string) device.Declaration {
	d := device.Declaration{Type: name, Source: device.DeviceProfile}
	if v, ok := s.oneOf("shape", string(device.Continuous), string(device.Discrete)); ok {
		d.Shape = device.Shape(v)
	}
	if v, ok := s.oneOf("unit", string(device.Amps), string(device.Watts)); ok {
		d.Unit = device.Unit(v)
	}
	d.Min, _ = s.atLeast("min", 0, true)
	d.Max, _ = s.atLeast("max", 0, true)
	d.Resolution, _ = s.atLeast("resolution", 0, true)
	if d.Min > 0 && d.Max > 0 && d.Min > d.Max {
		s.r.add(s.vals["min"], join(s.path, "min"), "%v is above max, %v", d.Min, d.Max)
	}
	d.ResponseTime, _ = s.duration("response_time", false)
	if s.has("protections") {
		p := readProtections(s.sub("protections", protectionKeys), &protect.Declared{})
		d.Protections = &p
	}
	if s.has("fail_safe") {
		fs := s.sub("fail_safe", failSafeKeys)
		d.FailSafe = &device.FailSafe{}
		d.FailSafe.After, _ = fs.duration("after", false)
		var ok bool
		if d.FailSafe.MaxLevel, ok = fs.atLeast("max_level", 0, false); !ok && !fs.has("max_level") {
			fs.missing("max_level", "the most the device draws under its fail-safe, in the declaration's unit")
		}
	}
	rs := s.sub("reports", reportKeys())
	for _, sr := range stateRoles {
		if v, ok := rs.flag(sr.role); ok {
			d.States = append(d.States, device.Report{Name: sr.report, Reported: v})
		}
	}
	for _, mr := range measureRoles {
		if v, ok := rs.flag(mr.role); ok {
			d.Measurements = append(d.Measurements, device.Report{Name: mr.report, Reported: v})
		}
	}
	d.ProgressUnit, _ = s.oneOf("progress_unit", device.ProgressUnits...)
	d.AlwaysAvailable, _ = s.flag("always_available")
	d.Alternative, _ = s.flag("alternative")
	d.Variants = readProfileVariants(s)
	// Every missing item is named beside the values refused, except one whose
	// own value was refused, which is already reported where it is.
	var lacks []string
	for _, item := range d.Missing() {
		if !s.itemRefused(item, d) {
			lacks = append(lacks, item)
		}
	}
	for _, item := range lacks {
		s.r.add(s.at, "declaration", "the declaration lacks %s", item)
	}
	return d
}

// itemRefused reports whether a problem was already found with the value the
// completeness item d.Missing names, so the item is not reported twice. A
// declaration that is not a set of items at all refuses every item.
func (s *section) itemRefused(item string, d device.Declaration) bool {
	for _, p := range s.r.problems {
		if p.Path == s.path {
			return true
		}
	}
	has := func(prefixes ...string) bool {
		for _, p := range prefixes {
			if strings.HasPrefix(item, p) {
				return true
			}
		}
		return false
	}
	keys := func(ks ...string) bool {
		for _, k := range ks {
			if !s.r.clean(join(s.path, k)) {
				return true
			}
		}
		return false
	}
	switch {
	case has("control shape"):
		return keys("shape")
	case has("command unit"):
		return keys("unit")
	case has("commandable range"):
		return keys("min", "max")
	case has("an on draw"):
		return keys("shape", "unit", "min", "max")
	case has("resolution"):
		return keys("resolution")
	case has("response time"):
		return keys("response_time")
	case has("device protections"), has("minimum on time"), has("minimum off time"):
		return keys("protections")
	case has("device fail-safe"):
		return keys("fail_safe")
	case has("how soon"):
		return keys("fail_safe.after")
	case has("the most the device"):
		return keys("fail_safe.max_level")
	case has("a progress unit"):
		return keys("progress_unit")
	case has("reported state "):
		for _, sr := range stateRoles {
			if item == "reported state "+sr.report {
				return keys("reports." + sr.role)
			}
		}
	case has("reported measurement "):
		for _, mr := range measureRoles {
			if item == "reported measurement "+mr.report {
				return keys("reports." + mr.role)
			}
		}
	case has("variant "):
		// A variant's items are skipped when that variant had a refused value.
		for i, v := range d.Variants {
			name := v.Name
			if name == "" {
				name = fmt.Sprint(i)
			}
			if strings.HasPrefix(item, "variant "+name+" ") {
				return !s.r.clean(fmt.Sprintf("%s.variants[%d]", s.path, i))
			}
		}
	case has("variants"):
		return keys("variants")
	}
	return false
}

// readProfileVariants reads the declaration's variants.
func readProfileVariants(s *section) []device.Variant {
	n := s.vals["variants"]
	if n == nil {
		return nil
	}
	if n.Kind != yaml.SequenceNode {
		s.r.add(n, join(s.path, "variants"), "must be a list of variants (each starting with \"- \"), not %s", describe(n))
		return nil
	}
	var vs []device.Variant
	for i, item := range n.Content {
		vsec := s.r.section(item, item, fmt.Sprintf("%s[%d]", join(s.path, "variants"), i), variantKeys)
		var v device.Variant
		v.Name, _ = vsec.text("name")
		v.NominalV, _ = vsec.atLeast("nominal_v", 0, true)
		v.MinV, _ = vsec.atLeast("min_v", 0, true)
		v.MaxV, _ = vsec.atLeast("max_v", 0, true)
		vs = append(vs, v)
	}
	return vs
}

// readRoles reads the roles the profile binds, and refuses a profile that
// lacks one its declaration needs: the command, every state or measurement the
// declaration says the device reports, the progress where it reports any, and
// the fail-safe refresh where the declared fail-safe has a lapse.
func readRoles(s *section, d device.Declaration, progressUnitRefused bool) map[string]Role {
	rr := roleReader{s: s, d: d}
	roles := map[string]Role{}
	rr.readReported(roles)
	// A refused progress unit leaves unknown whether the device reports
	// progress, so the role is neither required nor refused then.
	switch {
	case progressUnitRefused:
	case d.ReportsProgress():
		rr.need("progress", "the declaration says the device reports progress, so the profile must say where it is found", true)
	case s.has("progress"):
		s.r.add(s.vals["progress"], join(s.path, "progress"), "the declaration states no progress unit, so the device reports no progress and this role has no place")
	}
	if s.has("progress") {
		rs := s.sub("progress", progressRoleKeys)
		roles["progress"] = Role{Topic: readRoleTopic(rs), Field: optText(rs, "field"), Scale: readScale(rs), Unit: d.ProgressUnit}
	}
	rr.readCommand(roles)
	rr.readRefresh(roles)
	// The identity a device reports of itself is optional: a device is never
	// required to publish one (DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES).
	if s.has("identity") {
		rs := s.sub("identity", identityRoleKeys)
		roles["identity"] = Role{Topic: readRoleTopic(rs), Field: optText(rs, "field")}
	}
	// So is the device's report that it has all it needs: a device that
	// publishes none is never taken as satisfied.
	if s.has("satisfied") {
		rs := s.sub("satisfied", stateRoleKeys)
		roles["satisfied"] = Role{Topic: readRoleTopic(rs), Field: optText(rs, "field"), States: readStates(rs, satisfiedRole)}
	}
	return roles
}

// roleReader reads the roles of one profile against its declaration.
type roleReader struct {
	s *section
	d device.Declaration
}

// need reports whether the role is bound, refusing its absence when needed.
func (rr roleReader) need(role, why string, needed bool) bool {
	if rr.s.has(role) {
		return true
	}
	if needed {
		rr.s.missing(role, why)
	}
	return false
}

// listedAs reports whether the declaration lists the named state or
// measurement, and whether the device reports it.
func (rr roleReader) listedAs(name string) (reported, listed bool) {
	for _, rs := range [][]device.Report{rr.d.States, rr.d.Measurements} {
		for _, r := range rs {
			if r.Name == name {
				return r.Reported, true
			}
		}
	}
	return false, false
}

// refuse refuses a role for a value the declaration says the device cannot
// report.
func (rr roleReader) refuse(role, report string) bool {
	if reported, listed := rr.listedAs(report); listed && !reported && rr.s.has(role) {
		rr.s.r.add(rr.s.vals[role], join(rr.s.path, role), "the declaration says the device does not report its %s, so it has no role here", report)
		return true
	}
	return false
}

// readReported reads the roles of the states and measurements the device
// reports.
func (rr roleReader) readReported(roles map[string]Role) {
	s := rr.s
	for _, sr := range stateRoles {
		reported, _ := rr.listedAs(sr.report)
		if rr.refuse(sr.role, sr.report) || !rr.need(sr.role, "the declaration says the device reports its "+sr.report+", so the profile must say where it is found", reported) {
			continue
		}
		rs := s.sub(sr.role, stateRoleKeys)
		role := Role{Field: optText(rs, "field")}
		role.Topic = readRoleTopic(rs)
		role.States = readStates(rs, sr)
		roles[sr.role] = role
	}
	for _, mr := range measureRoles {
		reported, _ := rr.listedAs(mr.report)
		if rr.refuse(mr.role, mr.report) || !rr.need(mr.role, "the declaration says the device reports its "+mr.report+", so the profile must say where it is found", reported) {
			continue
		}
		rs := s.sub(mr.role, measureRoleKeys)
		role := Role{Field: optText(rs, "field"), Scale: 1}
		role.Topic = readRoleTopic(rs)
		if role.Unit, _ = rs.oneOf("unit", mr.units...); !rs.has("unit") {
			rs.missing("unit", "the unit the source reports in ("+strings.Join(mr.units, " or ")+")")
		}
		role.Scale = readScale(rs)
		roles[mr.role] = role
	}
}

// readCommand reads the command role, with the payloads of an on/off device.
func (rr roleReader) readCommand(roles map[string]Role) {
	if !rr.need("command", "the profile must say how the device is commanded", true) {
		return
	}
	rs := rr.s.sub("command", commandRoleKeys)
	role := Role{Topic: readRoleTopic(rs), Field: optText(rs, "field"), Scale: readScale(rs)}
	if rr.d.Shape == device.Discrete {
		for _, k := range []struct {
			key string
			to  *string
		}{{"on_payload", &role.OnPayload}, {"off_payload", &role.OffPayload}} {
			if *k.to, _ = rs.text(k.key); !rs.has(k.key) {
				rs.missing(k.key, "what is sent to command a device of the on/off shape "+strings.TrimSuffix(k.key, "_payload"))
			}
		}
	} else if rr.d.Shape == device.Continuous {
		for _, k := range []string{"on_payload", "off_payload"} {
			if rs.has(k) {
				rs.r.add(rs.vals[k], join(rs.path, k), "applies only to a device of the on/off shape; this one is commanded at a level")
			}
		}
	}
	roles["command"] = role
}

// readRefresh reads the fail-safe refresh role, required where the declared
// fail-safe has a lapse.
func (rr roleReader) readRefresh(roles map[string]Role) {
	lapse := rr.d.FailSafe != nil && rr.d.FailSafe.After > 0
	if !rr.need("fail_safe_refresh", "the declared fail-safe lapses, so the profile must say how the device's fail-safe is refreshed", lapse) {
		return
	}
	rs := rr.s.sub("fail_safe_refresh", refreshRoleKeys)
	role := Role{Topic: readRoleTopic(rs)}
	if role.Payload, _ = rs.text("payload"); !rs.has("payload") {
		rs.missing("payload", "what is sent to refresh the device's fail-safe")
	}
	roles["fail_safe_refresh"] = role
}

// optText reads an optional piece of text.
func optText(s *section, key string) string {
	v, _ := s.text(key)
	return v
}

// readScale reads a role's optional scale, one where it is left out.
func readScale(s *section) float64 {
	if x, ok := s.atLeast("scale", 0, true); ok {
		return x
	}
	return 1
}

// readRoleTopic reads the topic of a role, written relative to a load's base
// topic: one topic, never a wildcard.
func readRoleTopic(s *section) string {
	t, ok := s.text("topic")
	if !ok {
		if !s.has("topic") {
			s.missing("topic", "the topic the value is found on, relative to the load's base topic")
		}
		return ""
	}
	if strings.ContainsAny(t, "+#") {
		s.r.add(s.vals["topic"], join(s.path, "topic"), "%q holds a wildcard (+ or #): name the one topic", t)
	}
	return t
}

// readStates reads what each payload value of a state role means: a set of
// payload value to meaning, each meaning one the system recognises.
func readStates(s *section, sr stateRole) map[string]string {
	n := s.vals["states"]
	if n == nil {
		s.missing("states", "what each payload value means ("+strings.Join(sr.meanings, " or ")+")")
		return nil
	}
	path := join(s.path, "states")
	if n.Kind != yaml.MappingNode || len(n.Content) == 0 {
		s.r.add(n, path, "must be a set of payload value: meaning lines, with meanings from %s", strings.Join(sr.meanings, ", "))
		return nil
	}
	states := map[string]string{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		switch {
		case k.Value == "":
			s.r.add(k, path, "a payload value cannot be empty")
		case func() bool { _, dup := states[k.Value]; return dup }():
			s.r.add(k, join(path, k.Value), "repeated")
		case v.Kind != yaml.ScalarNode || !slices.Contains(sr.meanings, v.Value):
			s.r.add(v, join(path, k.Value), "%s is not a meaning the system recognises for %s; it must be one of %s", describe(v), sr.role, strings.Join(sr.meanings, ", "))
		default:
			states[k.Value] = v.Value
		}
	}
	return states
}
