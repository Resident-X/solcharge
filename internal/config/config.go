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
	"fmt"
	"maps"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	// The zone database is carried inside the artefact, so a host with none
	// reads a site's zone all the same (DEC-SUPPORTED-PLATFORMS).
	_ "time/tzdata"

	"go.yaml.in/yaml/v3"

	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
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
	// its plausible range, in watts (in percent for a state of charge).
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
	// ImportValue and ExportValue are the site's value of a kilowatt-hour
	// imported and of one exported, in its currency, which cost is reported
	// at (REQ-COST-COMPONENTS-001.C2, DEC-ASSUME-FLAT-TARIFF).
	ImportValue, ExportValue float64
	Grid                     Binding
	// Solar is the site's solar generation, an optional measurement: its
	// Topic is empty when the file binds none. Surplus never depends on it
	// (REQ-SITE-MEASUREMENTS-001.C2).
	Solar Binding
	// Battery is a declared site battery's charging and discharging power,
	// positive while it discharges, and BatterySoC its state of charge in
	// percent; each Topic is empty when the file binds none. A state of
	// charge is read only beside the power
	// (DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED).
	Battery, BatterySoC Binding
	// Zone is the site's local time zone, which local windows and local days
	// are reckoned in (REQ-LOCAL-TIME-001).
	Zone *time.Location
}

// Broker is how the system reaches the site's message broker
// (DEC-SITE-MEASUREMENTS-FROM-THE-BROKER). The password is never in the file:
// it is read from the environment variable [PasswordEnv], or else from the
// file PasswordFile names.
type Broker struct {
	// URL is the broker's address, tcp://host:port or ssl://host:port.
	URL string
	// Username is empty for a broker that takes none.
	Username string
	// PasswordFile is the file holding the password, empty for none.
	PasswordFile string
}

// PasswordEnv is the environment variable whose value, when set, is the
// broker password, over any password file.
const PasswordEnv = "SOLCHARGE_MQTT_PASSWORD"

// Password is the broker password: the environment variable [PasswordEnv]
// where getenv finds it set, else the password file's contents with
// surrounding white space trimmed, else none.
func (b Broker) Password(getenv func(string) (string, bool)) (string, error) {
	if p, ok := getenv(PasswordEnv); ok {
		return p, nil
	}
	if b.PasswordFile == "" {
		return "", nil
	}
	raw, err := os.ReadFile(b.PasswordFile)
	if err != nil {
		return "", fmt.Errorf("cannot read the broker password file: %w", err)
	}
	return strings.TrimSpace(string(raw)), nil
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
	// ResponseTime, Resolution and Floor are the characteristics of the
	// installed device as the load is judged and commanded by: the ones the
	// load's entry states, else its device type's declared ones
	// (JRN-CONFIGURE-SITE-001.C8). Resolution and Floor are in the unit the
	// load is commanded in, amps or watts. They are resolved once, where the
	// file is read.
	ResponseTime time.Duration
	Resolution   float64
	Floor        float64
	// StepA is the step the load is commanded in, a whole multiple of its
	// resolution (amp-commanded loads only).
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
	// CapacityKWh is the energy the load holds, in kilowatt-hours, and
	// Efficiency the share of the delivered energy that reaches it (zero: not
	// given, counted as one): they turn a charge-level target into energy
	// (REQ-CHARGE-LEVEL-TARGET-001.C1). Separate from a simulated vehicle's.
	CapacityKWh, Efficiency float64
	// CautiousRateW is the rate, in watts of energy delivered, a deadline
	// demand's load is predicted to need until its own rate is learned; zero
	// takes its lowest running power (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
	CautiousRateW float64
	// Profile is the name of the device profile the load selects, empty for a
	// load of a compiled driver; BaseTopic is the load's base topic, joined
	// literally in front of each of the profile's topics; Roles holds the
	// profile's roles with that join done.
	Profile, BaseTopic string
	Roles              map[string]Role
	// ProgressMinPerHour and ProgressMaxPerHour are the plausible rate of
	// progress, in the progress unit the device declares per hour; set only
	// for a load whose device reports progress (OBL-SAFETY-001.C3).
	ProgressMinPerHour, ProgressMaxPerHour float64
}

// PauseMethod is how a charger load pauses (DEC-CHARGER-ADMISSION-AND-PAUSE).
type PauseMethod string

// The pause methods.
const (
	// PauseZeroLimit pauses by a zero-amp limit, with a stop of the
	// transaction only where the charger does not honour it. The default.
	PauseZeroLimit PauseMethod = "zero-limit"
)

// Simulation is the simulated site the simulation mode runs
// (DEC-ONE-SIMULATED-SITE).
type Simulation struct {
	// MeterInterval is how often the simulated site's meter reads.
	MeterInterval time.Duration
	// Live is set where the installation configuration explicitly asks for the
	// site's live measurements from the broker, with each simulated load's
	// draw added; unset, the run uses the scripted house load and solar
	// (DEC-SIMULATE-LIVE-IS-EXPLICIT).
	Live bool
	// Vehicle is the simulated vehicle every simulated charger carries
	// (REQ-LIVE-SIMULATION-001.C8).
	Vehicle Vehicle
}

// Vehicle is a simulated vehicle's charge model: the battery's size, the
// fraction of full at which the current it accepts begins to fall, and the
// state of charge it is plugged in at.
type Vehicle struct {
	BatteryKWh float64
	TaperFrom  float64 // fraction of full, above 0 and below 1
	StartSoC   float64 // fraction of full, 0 to 1
}

// The simulated vehicle's defaults: a typical battery, a taper from 80 % and a
// partly charged start.
const (
	DefaultVehicleKWh       = 60.0
	DefaultVehicleTaperFrom = 0.8
	DefaultVehicleStartSoC  = 0.2
)

// DefaultMeterInterval is how often the simulated site's meter reads where the
// file does not say.
const DefaultMeterInterval = 5 * time.Second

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
	broker Broker
	site   Site
	ocpp   OCPP
	loads  []Load
	tuning Tuning
	policy Policy
	sim    Simulation
	ha     HomeAutomation
	rec    Recording
	// stateDir is the directory the one state file is kept in.
	stateDir string
	// accepted is set only by [Parse] on a configuration with no problem, so
	// an installation built by hand is never taken for one the validate
	// command accepted (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
	accepted bool
	// fingerprint is the digest of the file's content, credentials blanked.
	fingerprint string
	// rawDigest is the digest of the raw bytes of the file and of each profile
	// file it names, credentials included; it is only compared in memory,
	// never kept (DEC-STATE-HOLDS-NO-CREDENTIALS).
	rawDigest string
}

// Accepted reports whether the validate command's own reading accepted this
// installation: true only for one [Parse] gave, never for one built by hand.
func (in *Installation) Accepted() bool { return in != nil && in.accepted }

// Broker is how the system reaches the site's message broker.
func (in *Installation) Broker() Broker { return in.broker }

// Site is a copy of the site's part of the installation.
func (in *Installation) Site() Site { return in.site }

// OCPP is where the OCPP central system listens for the chargers.
func (in *Installation) OCPP() OCPP { return in.ocpp }

// HomeAutomation is where and under what names the system publishes to the
// home-automation system (DEC-SYSTEM-OWNS-HOME-AUTOMATION-INTEGRATION).
func (in *Installation) HomeAutomation() HomeAutomation { return in.ha }

// Recording is where a run records the site's measurements, if anywhere
// (REQ-SITE-RECORDER-001.C1).
func (in *Installation) Recording() Recording { return in.rec }

// Simulation is the simulated site's setting, for the simulation mode.
func (in *Installation) Simulation() Simulation { return in.sim }

// Policy is the standing policy the installation starts from.
func (in *Installation) Policy() Policy { return in.policy }

// BatteryEntry is the battery's entry in the standing policy's priority list
// (DEC-BATTERY-THRESHOLD-ON-LIST-ENTRY): Listed where there is one, its Rank,
// share Group and Weight as for a demand's, and the flat threshold, a state of
// charge in percent below which the battery keeps the power it is charging
// from, where the entry states one.
type BatteryEntry struct {
	Listed bool
	Rank   int
	Group  string
	// Seat is the entry's position among the members of its share group, as
	// listed; it is kept only so the policy reads back as saved and changes no
	// rank or share (DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS).
	Seat         int
	Weight       float64
	ThresholdSet bool
	ThresholdPct float64
}

// Threshold is the entry as the site layer reads it.
func (b BatteryEntry) Threshold() site.Threshold {
	return site.Threshold{Set: b.ThresholdSet, Percent: b.ThresholdPct, Rank: b.Rank, Group: b.Group, Weight: b.Weight}
}

// Policy is the standing policy as the installation configuration's optional
// standing-policy section starts it
// (DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET). A value it
// leaves unset constrains nothing.
type Policy struct {
	// Battery is the site battery's own entry in the priority list; the zero
	// value is no entry, and the battery then claims no surplus.
	Battery BatteryEntry
	// MaxTargetKWh is the most energy, in kWh, a demand's target or a forced
	// run's energy bound may be; zero where unset, which takes
	// demand.DefaultMaxTargetKWh.
	MaxTargetKWh float64
	// PeakImportCapW is the site's peak-import cap in watts, which the system
	// holds import under as far as reducing controlled loads can; zero where
	// unset, which constrains nothing (JRN-SET-POLICY-001.C4).
	PeakImportCapW float64
	// Demands holds, by load name, each load's standing demands and scheduled
	// forced runs, in the order the file lists them, demands first
	// (REQ-DEMAND-WINDOWS-001). A load with none is not listed and runs as it
	// would with no standing policy.
	Demands map[string][]demand.Entry
	// OneOff holds, by load name, the bounds the standing policy sets on the
	// one-off requests made of the load; a load with none is not listed, and
	// nothing about its requests is constrained beyond the installation
	// configuration (DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET).
	OneOff map[string]OneOffLimits
}

// OneOffLimits are the bounds the standing policy sets on one load's one-off
// requests: whether forced runs are allowed and the most power one may draw,
// and whether stop requests are allowed. A setting left unstated constrains
// nothing, so an unset allowance allows and an unset power is the load's hard
// limit (JRN-OVERRIDE-001.C4).
type OneOffLimits struct {
	// ForcedRunsSet and ForcedRuns are whether the policy states that forced
	// runs are allowed; StopsSet and Stops the same for stop requests.
	ForcedRunsSet, ForcedRuns bool
	StopsSet, Stops           bool
	// MaxForcedRunW is the most a forced run may draw; zero where unset.
	MaxForcedRunW float64
}

// ForcedRunsAllowed is whether forced runs are allowed: unless the policy says
// they are not.
func (l OneOffLimits) ForcedRunsAllowed() bool { return !l.ForcedRunsSet || l.ForcedRuns }

// StopsAllowed is whether stop requests are allowed: unless the policy says
// they are not.
func (l OneOffLimits) StopsAllowed() bool { return !l.StopsSet || l.Stops }

// OneOffOf is the standing policy's bounds on the named load's one-off
// requests.
func (p Policy) OneOffOf(load string) OneOffLimits { return p.OneOff[load] }

// DemandsOf is the named load's standing demands and scheduled forced runs.
func (p Policy) DemandsOf(load string) []demand.Entry { return slices.Clone(p.Demands[load]) }

// Tuning is a copy of the control tuning.
func (in *Installation) Tuning() Tuning { return in.tuning }

// StateDir is the directory the system keeps its one state file in, apart
// from the installation configuration (DEC-STATE-IN-ONE-ATOMIC-FILE).
func (in *Installation) StateDir() string { return in.stateDir }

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
	if l.Roles != nil {
		roles := make(map[string]Role, len(l.Roles))
		for k, r := range l.Roles {
			r.States = maps.Clone(r.States)
			roles[k] = r
		}
		l.Roles = roles
	}
	return l
}

// The keys each section knows.
var (
	topKeys          = []string{"broker", "site", "ocpp", "state_dir", "profiles", "loads", "tuning", "standing_policy", "simulation", "home_automation", "recording"}
	haKeys           = []string{"base_topic", "discovery_prefix", "node_id"}
	simKeys          = []string{"meter_interval", "live", "vehicle_kwh", "vehicle_taper_from_pct", "vehicle_start_pct"}
	ocppKeys         = []string{"listen"}
	policyKeys       = []string{"max_target_kwh", "peak_import_cap_w", "demands", "forced_runs", "priority", "one_off_requests"}
	oneOffKeys       = []string{"load", "forced_runs_allowed", "forced_run_max_w", "stops_allowed"}
	priorityKeys     = []string{"load", "demand", "weight"}
	batteryEntryKeys = []string{"threshold", "weight"}
	batteryPointKeys = []string{"state_of_charge"}
	demandKeys       = []string{"name", "load", "days", "from", "until", "minimum_power_w", "from_battery", "target_kwh", "deadline"}
	runKeys          = []string{"name", "load", "days", "from", "until", "power_w", "bound", "duration", "energy_kwh"}
	batteryKeys      = []string{"power", "state_of_charge"}
	socKeys          = []string{"topic", "field", "unit", "scale", "freshness", "plausible"}
	brokerKeys       = []string{"url", "username", "password_file"}
	siteKeys         = []string{"zone", "hard_limit_a", "import_limit_w", "import_limit_time", "fallback_grace", "import_value", "export_value", "grid", "solar", "battery"}
	sourceKeys       = []string{"topic", "field", "unit", "scale", "sign"}
	bindingKeys      = []string{"topic", "field", "unit", "scale", "sign", "freshness", "plausible"}
	loadKeys         = []string{"name", "type", "variant", "hard_limit_a", "fail_safe_confirm_time", "draw", "step_a", "fail_safe_after", "protections",
		"charge_point_id", "password", "pause_method",
		"response_time", "resolution_a", "resolution_w", "floor_a", "floor_w", "on_draw_w", "capacity_kwh", "efficiency", "cautious_rate_w",
		"profile", "base_topic", "progress_rate"}
	progressRateKeys = []string{"min_per_hour", "max_per_hour"}
	protectionKeys   = []string{"min_on", "min_off", "max_stops", "stop_period"}
)

// noDefault is why a safety-bounding value must be set (OBL-SAFETY-001.C3).
const noDefault = "; it bounds safety, so it has no default and must be set in the file"

// tariffNoDefault is why the site's tariff must be set: it is the site's own
// figure.
const tariffNoDefault = "; it is the site's own tariff, so it has no default and must be set in the file"

// ReadFile reads and checks the file at path against the device types in reg.
// The error is a [Report] when the file was read but refused.
func ReadFile(path string, reg *device.Registry) (*Installation, error) {
	return ReadFileEnv(path, reg, nil)
}

// ReadFileEnv is [ReadFile] that also checks, with getenv as the
// environment, that the broker password can be read, naming an unreadable
// password file in the same report as every other problem.
func ReadFileEnv(path string, reg *device.Registry, getenv func(string) (string, bool)) (*Installation, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read the configuration file: %w", err)
	}
	return ParseFileEnv(b, path, reg, getenv)
}

// ParseFileEnv is [ReadFileEnv] over bytes already read from the file at
// path, which only locates the profile files the bytes name.
func ParseFileEnv(b []byte, path string, reg *device.Registry, getenv func(string) (string, bool)) (*Installation, error) {
	in, rep := parseIn(b, reg, getenv, filepath.Dir(path))
	if len(rep) > 0 {
		return nil, rep
	}
	return in, nil
}

// Parse reads and checks a configuration against the device types in reg. It
// finds every problem in one read and returns them all; a configuration with
// any problem gives no installation.
func Parse(b []byte, reg *device.Registry) (*Installation, Report) {
	return parseIn(b, reg, nil, "")
}

// parseIn is [Parse]; with a getenv it also reports an unreadable broker
// password file as a problem at the key that names it, and with the
// configuration's directory it reads the profile files the configuration
// names as part of the one configuration, every problem in either file in one
// report (DEC-INSTALLATION-CONFIG-STRICT-YAML).
func parseIn(b []byte, reg *device.Registry, getenv func(string) (string, bool), dir string) (*Installation, Report) {
	r := &reader{}
	root := decodeDocument(r, b)
	if root == nil {
		return nil, r.problems
	}
	top := r.section(root, root, "", topKeys)
	f := &file{site: top.sub("site", siteKeys), tuning: top.sub("tuning", TuningKeys())}
	f.readProfiles(top, dir, reg)
	bs := top.sub("broker", brokerKeys)
	in := &Installation{broker: readBroker(bs), site: readSite(f.site), tuning: readTuning(f.tuning)}
	f.in = in
	if getenv != nil && in.broker.PasswordFile != "" {
		if _, err := in.broker.Password(getenv); err != nil {
			r.add(bs.vals["password_file"], "broker.password_file", "%v", err)
		}
	}
	in.policy, f.policy = readPolicy(top, in.site)
	in.stateDir = readStateDir(top)
	in.sim = readSimulation(top)
	in.rec = readRecording(top)
	in.ha = readHomeAutomation(top.sub("home_automation", haKeys))
	in.loads = f.readLoads(top, reg)
	in.ocpp = readOCPP(top.sub("ocpp", ocppKeys), in.loads)
	f.readStanding(top, in)
	if rep := append(r.sorted(), f.profileProblems...); len(rep) > 0 {
		return nil, rep
	}
	// The installation keeps its own copy of each declaration, so a change
	// to the registry it was read from never reaches it.
	in.loads = in.Loads()
	in.accepted = true
	in.fingerprint = fingerprintOf(b, f.profileBytes)
	in.rawDigest = rawDigestOf(b, f.profileBytes)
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
	policy       *section // the standing-policy section, nil where the file has none
	in           *Installation
	// profiles are the profiles the file names, by name: nil for one that is
	// refused, whose problems are in profileProblems.
	profiles        map[string]*profile
	profileProblems Report
	// profileBytes are the bytes of each profile file read, by name.
	profileBytes map[string][]byte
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
	// The tariff is the site's own figure, not a tuning value: both are
	// required, each zero or more, and neither has a default.
	if st.ImportValue, ok = s.atLeast("import_value", 0, false); !ok && !s.has("import_value") {
		s.missing("import_value", "the value of a kilowatt-hour imported, in the site's currency (0 or more)"+tariffNoDefault)
	}
	if st.ExportValue, ok = s.atLeast("export_value", 0, false); !ok && !s.has("export_value") {
		s.missing("export_value", "the value of a kilowatt-hour exported, in the site's currency (0 or more)"+tariffNoDefault)
	}
	st.Grid = readBinding(s.sub("grid", bindingKeys), "the broker topic the site's grid measurement is read from must be set", "")
	if s.has("solar") {
		st.Solar = readBinding(s.sub("solar", bindingKeys), "the broker topic the site's solar generation is read from must be set", "")
	}
	if s.has("battery") {
		readBattery(s.sub("battery", batteryKeys), &st)
	}
	st.Zone = readZone(s)
	return st
}

// readBattery reads a declared site battery: its charging and discharging
// power, which a declared battery must have, and its optional state of
// charge, refused without the power (DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED).
func readBattery(s *section, st *Site) {
	if s.has("power") {
		st.Battery = readBinding(s.sub("power", bindingKeys), "the broker topic the battery's charging and discharging power is read from must be set", "")
	} else {
		why := "the broker topic, unit, freshness and plausible range of the battery's charging and discharging power (positive while it discharges; sign: inverted where the battery reports charging as positive); a declared battery must have it"
		if s.has("state_of_charge") {
			why = "a battery's state of charge is read only beside its power: set power to the battery's charging and discharging power (positive while it discharges), or remove the battery section"
		}
		s.missing("power", why)
	}
	if s.has("state_of_charge") {
		st.BatterySoC = readBindingOf(s.sub("state_of_charge", socKeys), percent, "the broker topic the battery's state of charge is read from must be set", "")
	}
}

// readPolicy reads the optional standing-policy section the standing policy
// starts from, checked as strictly as the rest of the file; an unset value
// constrains nothing (DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET).
// The battery's threshold is part of its priority-list entry, read with the
// priority list ([file.readPriority]).
func readPolicy(top *section, st Site) (Policy, *section) {
	var p Policy
	if !top.has("standing_policy") {
		return p, nil
	}
	s := top.sub("standing_policy", policyKeys)
	if kwh, ok := s.atLeast("max_target_kwh", 0, true); ok {
		p.MaxTargetKWh = kwh
	}
	if w, ok := s.atLeast("peak_import_cap_w", 0, false); ok {
		p.PeakImportCapW = w
	}
	return p, s
}

// readBroker reads how the system reaches the site's message broker. Its
// address is required, since every site measurement is read from it; the
// password is never in the file.
func readBroker(s *section) Broker {
	var b Broker
	if raw, ok := s.text("url"); ok {
		u, err := url.Parse(raw)
		switch {
		case err != nil || u.Scheme != "tcp" && u.Scheme != "ssl":
			s.r.add(s.vals["url"], join(s.path, "url"), "%q is not a broker address; write it as tcp://host:port, or ssl://host:port for an encrypted connection", raw)
		case u.Hostname() == "" || u.Port() == "" || u.User != nil || u.Path != "" || u.RawQuery != "":
			s.r.add(s.vals["url"], join(s.path, "url"), "%q must name only the broker's host and port, as tcp://host:port; credentials go in username and password_file", raw)
		default:
			b.URL = raw
		}
	} else if !s.has("url") {
		s.missing("url", "the address of the message broker every site measurement is read from (tcp://host:port)")
	}
	b.Username, _ = s.text("username")
	b.PasswordFile, _ = s.text("password_file")
	return b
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

// quantity is what a binding measures: the units its source may report in,
// the keys of its plausible range and the range those must lie within.
type quantity struct {
	units          []string
	unitWhy        string
	minKey, maxKey string
	what           string
	lo, hi         float64
}

var (
	power   = quantity{units: []string{"W", "kW"}, unitWhy: "the unit the source reports in (W or kW) must be set", minKey: "min_w", maxKey: "max_w", what: "in watts", lo: math.Inf(-1), hi: math.Inf(1)}
	percent = quantity{units: []string{"percent"}, unitWhy: "the unit the source reports in must be set (percent; scale it, for example by 100, where the source reports a fraction)", minKey: "min_pct", maxKey: "max_pct", what: "in percent", lo: 0, hi: 100}
)

// readBinding reads a binding of a power ([readBindingOf]).
func readBinding(s *section, sourceWhy, noSource string) Binding {
	return readBindingOf(s, power, sourceWhy, noSource)
}

// readBindingOf reads a measurement binding of quantity q. Its freshness bound and plausible
// range bound safety and must be set; its source (topic and unit) must be set
// when sourceWhy, which says why, is not empty. When noSource, which says
// why, is not empty, the measurement has another source and any broker
// source the file gives it is refused, so none is silently ignored.
func readBindingOf(s *section, q quantity, sourceWhy, noSource string) Binding {
	b := Binding{Scale: 1}
	if noSource != "" {
		refuseBindingSource(s, noSource)
	} else {
		readBindingSource(s, q, sourceWhy, &b)
	}
	var ok bool
	if b.Freshness, ok = s.duration("freshness", false); !ok && !s.has("freshness") {
		s.missing("freshness", "how old a reading may be and still count"+noDefault)
	}
	b.MinW, b.MaxW = readPlausible(s, q)
	return b
}

// refuseBindingSource refuses any broker source the file gives a measurement
// that has another source; noSource says why.
func refuseBindingSource(s *section, noSource string) {
	for _, k := range sourceKeys {
		if s.has(k) {
			s.r.add(s.keys[k], join(s.path, k), "%s", noSource)
		}
	}
}

// readBindingSource reads a measurement's broker source (topic, unit, field,
// scale and sign) into b. The topic and unit must be set when sourceWhy is
// not empty or any of them is given; scale and sign apply only to a
// measurement read from a broker topic.
func readBindingSource(s *section, q quantity, sourceWhy string, b *Binding) {
	var ok bool
	b.Topic, _ = s.text("topic")
	if strings.ContainsAny(b.Topic, "+#") {
		s.r.add(s.vals["topic"], join(s.path, "topic"), "%q holds a wildcard (+ or #): name the one topic this measurement is read from", b.Topic)
	}
	if sourceWhy != "" || s.has("topic") || s.has("unit") || s.has("field") {
		if !s.has("topic") {
			if sourceWhy == "" {
				sourceWhy = "the broker topic this measurement is read from must be set"
			}
			s.missing("topic", sourceWhy)
		}
		if b.Unit, ok = s.oneOf("unit", q.units...); !ok && !s.has("unit") {
			s.missing("unit", q.unitWhy)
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
}

// readPlausible reads a measurement's plausible range of quantity q: both
// bounds must be set, within q's range, and the lower below the upper.
func readPlausible(s *section, q quantity) (minW, maxW float64) {
	p := s.sub("plausible", []string{q.minKey, q.maxKey})
	minW, okMin := p.number(q.minKey)
	maxW, okMax := p.number(q.maxKey)
	if !okMin && !p.has(q.minKey) {
		p.missing(q.minKey, "the lowest plausible reading "+q.what+noDefault)
	}
	if !okMax && !p.has(q.maxKey) {
		p.missing(q.maxKey, "the highest plausible reading "+q.what+noDefault)
	}
	for _, k := range []struct {
		key string
		v   float64
		ok  bool
	}{{q.minKey, minW, okMin}, {q.maxKey, maxW, okMax}} {
		if k.ok && (k.v < q.lo || k.v > q.hi) {
			p.r.add(p.vals[k.key], join(p.path, k.key), "%v is out of range: it must be from %v to %v", k.v, q.lo, q.hi)
			okMin, okMax = false, false
		}
	}
	if okMin && okMax && minW >= maxW {
		p.r.add(p.vals[q.maxKey], join(p.path, q.maxKey), "%v is out of range: it must be above %s (%v)", maxW, q.minKey, minW)
	}
	return minW, maxW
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
	decl, known, prof, selects := f.readDeclaration(s, reg)
	l.Declaration = decl
	if selects {
		// A refused profile is reported where it is read; the load that
		// selects it is not refused again for it.
		base := readBaseTopic(s)
		if prof != nil {
			l.Profile = s.vals["profile"].Value
			l.BaseTopic = base
			l.Roles = prof.resolve(base)
		}
	} else if s.has("base_topic") {
		s.r.add(s.keys["base_topic"], join(s.path, "base_topic"), "applies only to a load that selects a device profile")
	}
	why, other := "", ""
	switch {
	case known && !decl.Reports(device.MeasureDraw):
		why = fmt.Sprintf("device type %s does not report its own draw, so the load has no source for it: its draw must be read from a broker topic", decl.Type)
	case known:
		// DEC-SITE-SIGNAL-NET-OF-CONTROLLED-LOADS: a load's draw is measured
		// from its own source, so a broker binding beside a device that
		// reports its own draw would never be read.
		other = fmt.Sprintf("device type %s reports its own draw, so the load's draw is not read from the broker; remove this item", decl.Type)
	}
	l.Draw = readBinding(s.sub("draw", bindingKeys), why, other)
	if !known {
		// Nothing below can be judged without the declaration; still report
		// what is wrong with the items themselves.
		s.duration("fail_safe_after", false)
		s.atLeast("step_a", 0, false)
		readProtections(s.sub("protections", protectionKeys), &protect.Declared{})
		s.text("charge_point_id")
		s.text("password")
		readPauseMethod(s, l.Name)
		readProgressRate(s, decl, &l, false)
		return l
	}
	readProgressRate(s, decl, &l, true)
	if v, ok := s.text("variant"); ok {
		if l.Variant, ok = decl.Variant(v); !ok {
			s.r.add(s.vals["variant"], join(s.path, "variant"), "%q is not a variant of device type %s; its variants are %s",
				v, decl.Type, variantNames(decl))
		}
	} else if !s.has("variant") {
		s.missing("variant", fmt.Sprintf("choose the variant of device type %s that is installed (%s)", decl.Type, variantNames(decl)))
	}
	readCharacteristics(s, decl, &l)
	l.CapacityKWh, _ = s.atLeast("capacity_kwh", 0, true)
	l.CautiousRateW, _ = s.atLeast("cautious_rate_w", 0, true)
	if e, ok := s.atLeast("efficiency", 0, true); ok {
		if e > 1 {
			s.r.add(s.vals["efficiency"], join(s.path, "efficiency"), "%v is out of range: it must be above 0 and at most 1", e)
		} else {
			l.Efficiency = e
		}
	}
	l.StepA = readStep(s, l)
	if decl.Shape == device.Discrete {
		readOnDraw(s, decl, &l)
	} else {
		if s.has("on_draw_w") {
			s.r.add(s.vals["on_draw_w"], join(s.path, "on_draw_w"), "device type %s is continuous, so it has no on draw; it has a floor", decl.Type)
		}
		readFloor(s, decl, &l)
	}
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

// readDeclaration finds the declaration of the load's device type: that of a
// compiled driver it names by type, or that of the profile it selects by
// profile name. A profile the configuration names but that is refused is
// reported where it is read, so the load is not refused again for it.
func (f *file) readDeclaration(s *section, reg *device.Registry) (decl device.Declaration, known bool, prof *profile, selects bool) {
	if !s.has("profile") {
		if t, ok := s.text("type"); ok {
			if _, named := f.profiles[t]; named {
				s.r.add(s.vals["type"], join(s.path, "type"), "%q is a device profile; select it with profile: %s", t, t)
				return device.Declaration{}, false, nil, true
			}
		}
		d, ok := readType(s, reg)
		return d, ok, nil, false
	}
	if s.has("type") {
		s.r.add(s.keys["type"], join(s.path, "type"), "a load names a device type or selects a profile, not both")
	}
	name, ok := s.text("profile")
	if !ok {
		return device.Declaration{}, false, nil, true
	}
	p, named := f.profiles[name]
	switch {
	case !named:
		s.r.add(s.vals["profile"], join(s.path, "profile"), "no profile file is given for %q; the profiles the file names are %s", name, f.profileNames())
		return device.Declaration{}, false, nil, true
	case p == nil:
		return device.Declaration{}, false, nil, true
	}
	return p.decl, true, p, true
}

// profileNames lists the profiles the file names, for a report.
func (f *file) profileNames() string {
	names := make([]string, 0, len(f.profiles))
	for n := range f.profiles {
		names = append(names, n)
	}
	slices.Sort(names)
	if len(names) == 0 {
		return "none (add a profiles section)"
	}
	return strings.Join(names, ", ")
}

// readBaseTopic reads the load's optional base topic, which is joined
// literally in front of each topic of its profile.
func readBaseTopic(s *section) string {
	b, ok := s.text("base_topic")
	if ok && strings.ContainsAny(b, "+#") {
		s.r.add(s.vals["base_topic"], join(s.path, "base_topic"), "%q holds a wildcard (+ or #): name the one topic", b)
		return ""
	}
	return b
}

// resolve is the profile's roles with a load's base topic joined literally in
// front of each topic, or as written where the load has none.
func (p *profile) resolve(base string) map[string]Role {
	out := make(map[string]Role, len(p.roles))
	for k, r := range p.roles {
		r.Topic = base + r.Topic
		r.States = maps.Clone(r.States)
		out[k] = r
	}
	return out
}

// readProgressRate reads the plausible rate of progress of a load whose
// device reports progress: a minimum and a maximum per hour in the progress
// unit it declares, which bound safety, so they have no default
// (OBL-SAFETY-001.C3). A load whose device reports none has none and is
// refused one. Where the device is not known, the entry's items are checked
// alone.
func readProgressRate(s *section, decl device.Declaration, l *Load, known bool) {
	ps := s.sub("progress_rate", progressRateKeys)
	lo, okLo := ps.atLeast("min_per_hour", 0, true)
	hi, okHi := ps.atLeast("max_per_hour", 0, true)
	if !known {
		return
	}
	who := "load " + l.Name
	if !decl.ReportsProgress() {
		if s.has("progress_rate") {
			s.r.add(s.keys["progress_rate"], join(s.path, "progress_rate"), "%s: device type %s reports no progress, so it has no plausible rate of progress; remove this item", who, decl.Type)
		}
		return
	}
	why := fmt.Sprintf("%s: the plausible %%s rate of progress, in %s per hour (above 0)%s", who, decl.ProgressUnit, noDefault)
	if !okLo && !ps.has("min_per_hour") {
		ps.missing("min_per_hour", fmt.Sprintf(why, "minimum"))
	}
	if !okHi && !ps.has("max_per_hour") {
		ps.missing("max_per_hour", fmt.Sprintf(why, "maximum"))
	}
	if okLo && okHi && lo >= hi {
		ps.r.add(ps.vals["max_per_hour"], join(ps.path, "max_per_hour"), "%s: %v is out of range: it must be above min_per_hour (%v)", who, hi, lo)
		return
	}
	if okLo && okHi {
		l.ProgressMinPerHour, l.ProgressMaxPerHour = lo, hi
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
		s.r.add(s.vals["type"], join(s.path, "type"), "%q is served by a device profile: select it with profile", t)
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

// unitKeys are the keys in which a load states a value in the unit it is
// commanded in, and the keys of the other unit, which it may not use.
func unitKeys(d device.Declaration, name string) (key, other string) {
	if d.Unit == device.Watts {
		return name + "_w", name + "_a"
	}
	return name + "_a", name + "_w"
}

// readCharacteristics reads what the load's entry states of its installed
// device: how quickly it responds and how finely it is commanded. Each may be
// slower or faster, coarser or finer than the device type declares, so the
// declaration holds only what every device of the type shares
// (DEC-DEVICE-TYPE-FIXES-ONLY-WHAT-EVERY-DEVICE-SHARES); one the entry leaves
// out is the declared one. A resolution is written in the load's command unit;
// the key of the other unit is refused, naming the key.
func readCharacteristics(s *section, d device.Declaration, l *Load) {
	l.ResponseTime = d.ResponseTime
	if t, ok := s.duration("response_time", false); ok {
		l.ResponseTime = t
	}
	l.Resolution = d.Resolution
	key, other := unitKeys(d, "resolution")
	if s.has(other) {
		s.r.add(s.vals[other], join(s.path, other), "device type %s is commanded in %s; state the resolution as %s", d.Type, d.Unit, key)
	}
	if x, ok := s.atLeast(key, 0, true); ok {
		l.Resolution = x
	}
}

// readOnDraw gives a discrete load its on draw, which is its floor: the one
// its device type declares, or the one the load's entry states, either way
// round (DEC-DEVICE-TYPE-FIXES-ONLY-WHAT-EVERY-DEVICE-SHARES: a device type
// holds only what every device of it shares, and the draw of the one
// installed is the installation's to say). A floor or step of its own is
// refused: it has one level.
func readOnDraw(s *section, d device.Declaration, l *Load) {
	l.Floor = d.Min
	for _, k := range []string{"floor_w", "floor_a", "resolution_w", "resolution_a"} {
		if s.has(k) {
			s.r.add(s.vals[k], join(s.path, k), "device type %s is discrete, with one level: state its draw as on_draw_w", d.Type)
		}
	}
	if x, ok := s.atLeast("on_draw_w", 0, true); ok {
		if l.floorAboveHardLimit(x) {
			s.r.add(s.vals["on_draw_w"], join(s.path, "on_draw_w"), "%v W is above the load's hard limit, %v A; the load could never run", x, l.HardLimitA)
			return
		}
		l.Floor = x
	}
}

// readFloor reads the floor the load's entry raises above its device type's
// declared minimum, in the load's command unit, and gives the load its floor:
// the stated one, else the declared minimum. A floor only tightens, so one
// below the declared minimum is refused, as is one above the load's hard limit
// or off the load's step (JRN-CONFIGURE-SITE-001.C8,
// DEC-DEVICE-TYPE-FIXES-ONLY-WHAT-EVERY-DEVICE-SHARES).
func readFloor(s *section, d device.Declaration, l *Load) {
	l.Floor = d.Min
	key, other := unitKeys(d, "floor")
	if s.has(other) {
		s.r.add(s.vals[other], join(s.path, other), "device type %s is commanded in %s; state the floor as %s", d.Type, d.Unit, key)
	}
	x, ok := s.atLeast(key, 0, true)
	if !ok {
		return
	}
	where := join(s.path, key)
	step := l.StepA
	if d.Unit == device.Watts {
		step = l.Resolution
	}
	switch k := x / step; {
	case x < d.Min:
		s.r.add(s.vals[key], where, "%v %s is below the lowest the device type %s declares, %v %s; a floor may only be raised", x, d.Unit, d.Type, d.Min, d.Unit)
	case l.floorAboveHardLimit(x):
		s.r.add(s.vals[key], where, "%v %s is above the load's hard limit, %v A; the load could never run", x, d.Unit, l.HardLimitA)
	case step > 0 && math.Abs(k-math.Round(k)) > 1e-9:
		s.r.add(s.vals[key], where, "%v %s is off the load's step: it must be a whole multiple of %v %s", x, d.Unit, step, d.Unit)
	default:
		l.Floor = x
	}
}

// floorAboveHardLimit reports whether a floor of x, in the load's command unit,
// is more current than the load's hard limit allows; a load known only in
// watts is counted at the lowest plausible voltage of its variant, so its
// current is never undercounted.
func (l Load) floorAboveHardLimit(x float64) bool {
	if l.HardLimitA <= 0 {
		return false // a limit left out: named where it is read
	}
	a := x
	if l.Declaration.Unit == device.Watts {
		if l.Variant.MinV <= 0 {
			return false
		}
		a = x / l.Variant.MinV
	}
	return a > l.HardLimitA
}

// readStep reads the step an amp-commanded load is commanded in. A zero step
// could never command the load (REQ-CONFIG-REFUSED-001.C4); a step that is
// not a whole multiple of the load's resolution cannot be commanded.
func readStep(s *section, l Load) float64 {
	d := l.Declaration
	if d.Unit != device.Amps {
		if s.has("step_a") {
			s.r.add(s.vals["step_a"], join(s.path, "step_a"), "device type %s is commanded in watts, so it has no step in amps", d.Type)
		}
		return 0
	}
	step := l.Resolution
	x, ok := s.atLeast("step_a", 0, false)
	if !ok {
		return step
	}
	where := join(s.path, "step_a")
	switch k := x / l.Resolution; {
	case x == 0:
		s.r.add(s.vals["step_a"], where, "can never run the load: a step of 0 A could never command it to any level")
	case math.Abs(k-math.Round(k)) > 1e-9:
		s.r.add(s.vals["step_a"], where, "%v is out of range: it must be a whole multiple of the load's resolution, %v A", x, l.Resolution)
	default:
		step = x
	}
	return step
}

// readProtections reads the file's tightening of the declared device
// protections. A value that would loosen one is refused
// (DEC-DEVICE-TYPE-FIXES-ONLY-WHAT-EVERY-DEVICE-SHARES, OBL-SAFETY-001.C3).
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
	who := "the load"
	if l.Name != "" {
		who += " " + l.Name
	}
	for _, r := range runnableRefusals(l, f.in.site.HardLimitA, f.in.tuning) {
		sec := s
		switch r.in {
		case inSite:
			sec = f.site
		case inTuning:
			sec = f.tuning
		}
		at := sec.vals[r.valKey]
		if at == nil {
			at = s.at // a value left at its default: named at the load it stops
		}
		s.r.add(at, join(sec.path, r.key), "can never run %s: %s", who, r.msg)
	}
	f.checkCore(s, l, who)
}

type refusalPlace int

const (
	inLoad refusalPlace = iota
	inSite
	inTuning
)

// refusal is one value of a load's entry, or of the site or tuning it is
// judged against, that makes the load unable to run, with the reason.
type refusal struct {
	in               refusalPlace
	key, valKey, msg string
}

// runnableRefusals is every refusal of the values that each read well but
// cannot work together (REQ-CONFIG-REFUSED-001.C4): the one judgement both the
// file's strict validation and a proposed change to a load's entry are held
// to, so neither can accept what the other refuses
// (DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH).
func runnableRefusals(l Load, siteHardLimitA float64, t Tuning) []refusal {
	d, v := l.Declaration, l.Variant
	var out []refusal
	add := func(in refusalPlace, key, valKey, format string, a ...any) {
		out = append(out, refusal{in: in, key: key, valKey: valKey, msg: fmt.Sprintf(format, a...)})
	}
	// The floor in amps; for a load known only in watts, at the lowest
	// plausible voltage, the most current it can draw at its floor.
	floorA := l.Floor
	if d.Unit == device.Watts {
		floorA = math.NaN()
		if v.MinV > 0 {
			floorA = l.Floor / v.MinV
		}
	}
	if l.HardLimitA > 0 && l.HardLimitA < floorA {
		add(inLoad, "hard_limit_a", "hard_limit_a", "%v A is below the device type's lowest running current, %.4g A", l.HardLimitA, floorA)
	}
	if a := siteHardLimitA; a > 0 && a < floorA {
		add(inSite, "hard_limit_a", "hard_limit_a", "%v A is below the device type's lowest running current, %.4g A", a, floorA)
	}
	if b := l.Draw; b.MinW < b.MaxW {
		if b.MinW > 0 {
			add(inLoad, "draw.plausible.min_w", "draw", "%v W is above zero, so a stopped load's reading is never plausible and it can never be started", b.MinW)
		}
		// The floor draw must be plausible at every voltage the variant
		// allows, so it is judged where it is greatest: the highest voltage
		// for a load commanded in amps; a load commanded in watts draws its
		// floor in watts at any voltage.
		floorW := l.Floor
		if d.Unit != device.Watts {
			floorW = l.Floor * v.MaxV
		}
		if v.MaxV > 0 && b.MaxW < floorW {
			add(inLoad, "draw.plausible.max_w", "draw", "%v W is below the load's draw at its floor at the variant's highest voltage (%.4g W), so a reading of it running is not plausible at every voltage", b.MaxW, floorW)
		}
	}
	if t.LossBound <= t.ReportInterval {
		add(inTuning, "loss_bound", "loss_bound", "%s is not longer than the load's reporting interval (tuning.report_interval, %s), so the load would count as lost between its reports", t.LossBound, t.ReportInterval)
	}
	if see := l.ResponseTime + t.ReportInterval; l.FailSafeAfter > 0 && l.FailSafeAfter <= see {
		add(inLoad, "fail_safe_after", "fail_safe_after", "the device fail-safe would engage after %s, before the load can be seen to follow a command (its response time %s plus its reporting interval, tuning.report_interval, %s), so it could never be seen to leave its fail-safe", l.FailSafeAfter, l.ResponseTime, t.ReportInterval)
	}
	// A charger's command lapses to its fail-safe the fail-safe time less the
	// tolerated clock skew after it is sent, given to the charger in whole
	// seconds; under a second it would lapse as it is sent
	// (DEC-CHARGER-ADMISSION-AND-PAUSE).
	if lapse := l.FailSafeAfter - time.Duration(float64(l.FailSafeAfter)*t.ClockSkewShare); d.Protocol == device.OCPP16 &&
		l.FailSafeAfter > 0 && lapse < time.Second {
		add(inLoad, "fail_safe_after", "fail_safe_after", "a command would lapse to the device fail-safe %s after it is sent (the fail-safe time %s less the tolerated clock skew, tuning.clock_skew_share %v of it), under the one second a charger can be given, so every command would lapse as it is sent", lapse, l.FailSafeAfter, t.ClockSkewShare)
	}
	return out
}

// RefusalOf is why strict validation would refuse load i's entry were edit
// applied to it, or "" where it would pass: the value checks every entry is
// held to and the guard against a load that could never run. It is the one
// judge of a proposed change to an entry, so a proposal never restates a rule
// (DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH).
func (in *Installation) RefusalOf(i int, edit func(*Load)) string {
	l := in.loads[i]
	edit(&l)
	if l.floorAboveHardLimit(l.Floor) {
		return fmt.Sprintf("a floor of %v is above the load's hard limit, %v A; the load could never run", l.Floor, l.HardLimitA)
	}
	if rs := runnableRefusals(l, in.site.HardLimitA, in.tuning); len(rs) > 0 {
		return rs[0].msg
	}
	_, why := coreRefusal(&Installation{site: in.site, tuning: in.tuning, loads: []Load{l}}, l)
	return why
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
	v, why := coreRefusal(one, l)
	if why == "" {
		return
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
}

// coreRefusal is the voltage at which the one-load installation leaves the load
// no level to run at, and why, or "" where it has one at every voltage.
func coreRefusal(one *Installation, l Load) (float64, string) {
	if l.HardLimitA <= 0 || one.site.HardLimitA <= 0 {
		return 0, "" // a limit left out: named where it is read
	}
	vr := l.Variant
	for _, v := range []float64{vr.NominalV, vr.MinV, vr.MaxV} {
		c := one.coreAt(0, v)
		maxW, stepW, tolW := c.MaxW(), c.StepW(), c.ToleranceW()
		switch {
		case !(stepW > 0):
			return v, "its step is zero, so it could never be commanded to any level"
		case !(maxW >= c.Load.FloorW) || !(maxW > 0):
			return v, fmt.Sprintf("the most it may be commanded to, in whole steps under those limits, is %.4g W, below its lowest running level, %.4g W", maxW, c.Load.FloorW)
		case !(tolW > 0):
			return v, "it has no tolerance, so it could never be seen to follow its command"
		}
	}
	return 0, ""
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
		return fmt.Sprintf("its step of %v W (its resolution)", l.Resolution)
	}
	if s.vals["step_a"] == nil {
		return fmt.Sprintf("its step of %v A (its resolution; %s not set)", l.StepA, join(s.path, "step_a"))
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
	readPauseMethod(s, l.Name)
}

// readPauseMethod judges a charger load's pause_method, whose one value is the
// zero-amp limit; the withdrawn hold-floor is refused with the change to make
// (DEC-CHARGER-ADMISSION-AND-PAUSE).
func readPauseMethod(s *section, name string) {
	n := s.vals["pause_method"]
	if n == nil || n.Value != "hold-floor" {
		s.oneOf("pause_method", string(PauseZeroLimit))
		return
	}
	who := ""
	if name != "" {
		who = fmt.Sprintf("load %q: ", name)
	}
	s.r.add(n, join(s.path, "pause_method"), "%shold-floor is withdrawn. Use %s or remove the line, then commission the load again",
		who, PauseZeroLimit)
}

// readSimulation reads the optional simulated-site section: how often its meter
// reads, [DefaultMeterInterval] where not set. A value that is not positive is
// refused.
func readSimulation(top *section) Simulation {
	sim := Simulation{MeterInterval: DefaultMeterInterval,
		Vehicle: Vehicle{BatteryKWh: DefaultVehicleKWh, TaperFrom: DefaultVehicleTaperFrom, StartSoC: DefaultVehicleStartSoC}}
	s := top.sub("simulation", simKeys)
	if d, ok := s.duration("meter_interval", false); ok {
		sim.MeterInterval = d
	}
	if n := s.vals["live"]; n != nil {
		if n.Kind == yaml.ScalarNode && n.Tag == "!!bool" {
			sim.Live = n.Value == "true"
		} else {
			s.r.add(n, join(s.path, "live"), "must be true or false, not %s", describe(n))
		}
	}
	if x, ok := s.atLeast("vehicle_kwh", 0, true); ok {
		sim.Vehicle.BatteryKWh = x
	}
	if x, ok := s.atLeast("vehicle_taper_from_pct", 0, true); ok {
		if x >= 100 {
			s.r.add(s.vals["vehicle_taper_from_pct"], join(s.path, "vehicle_taper_from_pct"), "%v is out of range: it must be below 100", x)
		} else {
			sim.Vehicle.TaperFrom = x / 100
		}
	}
	if x, ok := s.atLeast("vehicle_start_pct", 0, false); ok {
		if x > 100 {
			s.r.add(s.vals["vehicle_start_pct"], join(s.path, "vehicle_start_pct"), "%v is out of range: it must be at most 100", x)
		} else {
			sim.Vehicle.StartSoC = x / 100
		}
	}
	return sim
}

// readStateDir reads the directory the one state file is kept in. It has no
// default: the file holds what the system must not lose across a restart, so
// where it lives is the installer's choice (DEC-STATE-IN-ONE-ATOMIC-FILE).
func readStateDir(top *section) string {
	dir, ok := top.text("state_dir")
	if !ok && !top.has("state_dir") {
		top.missing("state_dir", "the directory the system keeps its state file in, apart from this file (such as \"/var/lib/solcharge\"); it has no default and must be set")
	}
	return dir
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

// HomeAutomation names what the system publishes to the home-automation
// system: the topic its state is published under, the prefix the
// home-automation system discovers devices under, and the node id of the
// discovered site device. Each has a default; none bounds safety.
type HomeAutomation struct {
	BaseTopic, DiscoveryPrefix, NodeID string
}

// The defaults of the home-automation names.
const (
	DefaultBaseTopic       = "solcharge"
	DefaultDiscoveryPrefix = "homeassistant"
	DefaultNodeID          = "solcharge"
)

// readHomeAutomation reads the home-automation names over their defaults. A
// name must be usable in a topic: not empty, with no wildcard, no slash for
// the node id, and no white space.
func readHomeAutomation(s *section) HomeAutomation {
	h := HomeAutomation{BaseTopic: DefaultBaseTopic, DiscoveryPrefix: DefaultDiscoveryPrefix, NodeID: DefaultNodeID}
	for _, f := range []struct {
		key   string
		to    *string
		slash bool
	}{{"base_topic", &h.BaseTopic, true}, {"discovery_prefix", &h.DiscoveryPrefix, true}, {"node_id", &h.NodeID, false}} {
		v, ok := s.text(f.key)
		if !ok {
			continue
		}
		bad := strings.ContainsAny(v, "+# \t\n") || strings.HasPrefix(v, "/") || strings.HasSuffix(v, "/") || strings.Contains(v, "//")
		if !f.slash && strings.Contains(v, "/") {
			bad = true
		}
		if bad {
			s.r.add(s.vals[f.key], join(s.path, f.key), "%q cannot name a topic: write it with letters, digits, - and _ (and / between levels where it is a topic)", v)
			continue
		}
		*f.to = v
	}
	return h
}
