package reqscenario

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/onoff"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/loop"
	siterecorder "github.com/Resident-X/solcharge/internal/recorder"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// This file is the harness's adapter: the one file that maps the harness's
// vocabulary to the decision core, the command gate, the loop, the
// configuration and the simulated site (DEC-REQUIREMENT-SCENARIO-HARNESS).

const installation = `broker:
  url: tcp://broker.invalid:1883
site:
  zone: UTC
  hard_limit_a: 40
  import_limit_w: 0
  import_limit_time: 45s
  fallback_grace: 3m
  import_value: 0.30
  export_value: 0.05
  grid:
    topic: meter/grid
    unit: W
    freshness: 50s
    plausible: {min_w: -20000, max_w: 20000}
ocpp:
  listen: ":8887"
loads:
  - name: car
    type: ocpp-charger
    variant: single-phase
    hard_limit_a: 20
    fail_safe_confirm_time: 90s
    charge_point_id: cp-1
    draw:
      freshness: 25s
      plausible: {min_w: -40, max_w: 9000}
`

// start is the virtual time every rig begins at.
var start = time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)

// Rig is one load on the one simulated site, driven in virtual time through
// the loop, the command gate and the independent safety check.
type Rig struct {
	t         *testing.T
	tb        testing.TB // what the safety check reports to: the test, but for the harness's own wiring test
	st        *step
	savedCh   chan struct{} // closed on the first completed state write
	savedOnce sync.Once
	setup     Setup
	inst      *config.Installation
	clk       *simsite.Virtual
	sim       *simsite.Site
	car       *loadtest.Simulated
	lp        *loop.Loop
	cpath     *load.Path // the commissioning check's handle on the load interface
	every     time.Duration
	start     time.Time // the virtual time the rig began at
	store     *storage
	view      *view
	solar     atomic.Uint64
	silent    atomic.Bool
	skew      atomic.Int64
	tick      func()
	// progressTrusted is whether the load's progress input passed commissioning.
	progressTrusted atomic.Bool

	text  string // the installation as parsed, kept so a restart can read it with other values
	snaps []Accounts

	mu  sync.Mutex
	rec record // the first load's decisions
	// second is the opt-in second load ([Setup.SecondLoad]), nil when none.
	second *Load
	// progress is the first load's demand progress at each decision, and
	// outcomes its deadline outcomes as of the latest.
	progress    []Progress
	alertsShown []alertsAt
	outcomes    []Outcome
	// request and observed are what the scenario feeds the decision beside
	// the load's report; shown and reports what the latest decision gave out.
	request  core.Request
	observed core.Observed
	// alerts is every alert the loop has raised for the first load, as of the
	// latest decision.
	alerts []Alert
	// observation is the loop's report of the latest decision; policy is the
	// standing policy in force, once the scenario has changed it.
	observation loop.Observation
	policy      *config.Policy
	// sent and level follow each load's received commands for [Rig.Sample].
	sent  [2]int
	level [2]float64
}

// record is what a load's decision step has recorded: the binding of its
// latest decision, every decision and when it was sent a resume.
type record struct {
	binding string
	bound   []Decided
	resumed []time.Time
}

// secondName is the name of the second load in the installation.
const secondName = "second"

// secondLoad is the installation text of the second load: a continuous
// charger on its own charge point, surplus-only, listed after the first.
const secondLoadText = `  - name: second
    type: ocpp-charger
    variant: single-phase
    hard_limit_a: 20
    fail_safe_confirm_time: 90s
    charge_point_id: cp-2
    draw:
      freshness: 25s
      plausible: {min_w: -40, max_w: 9000}
`

// secondLoadFor is the installation text of the second load: the continuous
// charger, or the synthetic on/off device type with its own on draw.
func secondLoadFor(s Setup) string {
	if !s.SecondOnOff {
		return secondLoadText
	}
	text := secondLoadText
	text = mustReplace(text, "    charge_point_id: cp-2\n", "")
	text = mustReplace(text, "type: ocpp-charger", "type: "+onOffTypeName)
	text = mustReplace(text, "variant: single-phase", "variant: mains")
	text = mustReplace(text, "    hard_limit_a: 20\n", "    hard_limit_a: 10\n")
	text = mustReplace(text, "plausible: {min_w: -40, max_w: 9000}", "plausible: {min_w: -40, max_w: 4000}")
	if s.SecondOnDrawW != "" {
		text = mustReplace(text, "    fail_safe_confirm_time: 90s\n", "    fail_safe_confirm_time: 90s\n    on_draw_w: "+s.SecondOnDrawW+"\n")
	}
	return text
}

// secondLoadText with the setup's statement of its cautious rate and of the
// loads' response time.
func secondWithRate(s Setup) string {
	text := secondLoadFor(s)
	if s.ResponseTime != "" {
		text = mustReplace(text, "    fail_safe_confirm_time: 90s\n", "    fail_safe_confirm_time: 90s\n    response_time: "+s.ResponseTime+"\n")
	}
	if s.SecondCautiousRateW != "" {
		text = mustReplace(text, "    fail_safe_confirm_time: 90s\n", "    fail_safe_confirm_time: 90s\n    cautious_rate_w: "+s.SecondCautiousRateW+"\n")
	}
	return text
}

// Load is the second load of a rig built with [Setup.SecondLoad], the
// harness's own handle for the per-load verbs; the rig's own verbs keep
// meaning the first load.
type Load struct {
	r   *Rig
	sim *loadtest.Simulated
	rec record
	// check is the independent safety check over the load's commands.
	check *safetycheck.Check
}

// Second is the second load; it fails the test when the rig has none.
func (r *Rig) Second() *Load {
	if r.second == nil {
		r.t.Fatal("the rig has no second load: set Setup.SecondLoad")
	}
	return r.second
}

// Check is the second load held by a commissioning check, commanded only
// through the commissioning handle, as the check commands it.
type Check struct {
	r       *Rig
	name    string
	check   *safetycheck.Check
	release func()
}

// carName is the name of the first load in the installation.
const carName = "car"

// Claim holds the second load for a commissioning check, as the installer's check does
// before it commands it: from then only [Check.Command] commands it, until
// [Check.Release]. The check's own sweep timing is not part of it: the
// scenario chooses each command and when.
func (l *Load) Claim() *Check { return l.r.claim(secondName, l.check) }

// Claim holds the first load for a commissioning check, as [Load.Claim] does
// the second.
func (r *Rig) Claim() *Check { return r.claim(carName, r.st.check) }

func (r *Rig) claim(name string, check *safetycheck.Check) *Check {
	release, err := r.cpath.Claim(name)
	if err != nil {
		r.t.Fatal(err)
	}
	return &Check{r: r, name: name, check: check, release: release}
}

// Command passes a level of w watts to the held load through the commissioning
// handle and the command gate, at the time now.
func (c *Check) Command(w float64) {
	r := c.r
	snap := r.cpath.Snapshot()
	p := r.cpath.Pass([]load.Issued{{Load: c.name, Command: load.Command{Kind: load.Level, W: w}}}, snap, nil)[0]
	if p.Held() {
		r.t.Fatalf("the gate held the check's command of %v W back (%s)", w, p.Reason())
	}
	// The independent safety check is told of the command, as the load now
	// follows it, so the decisions after it are judged from the right record.
	c.check.Follow(p.Command().Core(snap.Config(c.name).Levels()), r.clk.Now())
}

// Release ends the check, handing the load back to control.
func (c *Check) Release() { c.release() }

// SilenceMeter stops the load's own meter reading.
func (l *Load) SilenceMeter() { l.sim.Silence() }

// Cap makes the load draw no more than w whatever it is offered; zero lifts it.
func (l *Load) Cap(w float64) { l.sim.Cap(w) }

// Ignore makes the load draw w whatever its command; zero lifts it.
func (l *Load) Ignore(w float64) { l.sim.Ignore(w) }

// Delivered is every command the load received after the command gate.
func (l *Load) Delivered() []Delivery { return deliveredBy(l.sim) }

// Changes is the commands the load received that changed what it was
// commanded at, in order.
func (l *Load) Changes() []Delivery { return changesOf(l.Delivered()) }

// LevelW is the level the load is commanded at now, zero for off or none yet.
func (l *Load) LevelW() float64 { return levelOf(l.Delivered()) }

// DrawW is what the load draws now.
func (l *Load) DrawW() float64 { return l.sim.DrawW(l.r.clk.Now()) }

// Reason is the plain-words reason of the load's latest decision.
func (l *Load) Reason() string {
	l.r.mu.Lock()
	defer l.r.mu.Unlock()
	if len(l.rec.bound) == 0 {
		return ""
	}
	return l.rec.bound[len(l.rec.bound)-1].Reason
}

// scenarioType is the synthetic device type the scenarios register for a load
// that declares an alternative reduction or no sessions: the compiled charger's
// declaration under another name, read through the real parse.
const scenarioType = "scenario-charger"

// onOffTypeName is the synthetic discrete device type the scenarios register
// for an on/off load. It declares a 2000 W on draw and the protections the
// scenarios' near-miss and boundary cases are built from (a minimum on time and
// a minimum off time; a limit on stops is the installation's tightening), read through the real parse; a
// scenario tightens them through Setup.Protections.
const onOffTypeName = "scenario-onoff"

var onOffType = device.Declaration{
	Type: onOffTypeName, Source: device.CompiledDriver, Shape: device.Discrete, Unit: device.Watts,
	Min: 2000, Max: 2000, Resolution: 1, ResponseTime: 10 * time.Second,
	Protections: &protect.Declared{MinOn: 2 * time.Minute, MinOff: 3 * time.Minute},
	FailSafe:    &device.FailSafe{After: 5 * time.Minute, MaxLevel: 0},
	States: []device.Report{{Name: "run state", Reported: true}, {Name: "availability", Reported: true},
		{Name: "fault", Reported: true}, {Name: "fail-safe armed", Reported: true}},
	Measurements: []device.Report{{Name: device.MeasureDraw, Reported: true}, {Name: device.MeasureVoltage, Reported: true},
		{Name: device.MeasureEnergy, Reported: true}},
	Variants: []device.Variant{{Name: "mains", NominalV: 230, MinV: 200, MaxV: 260}},
}

// registry is the device types the installation is read against.
func (s Setup) registry(t *testing.T) *device.Registry {
	if s.SecondOnOff {
		types := []device.Declaration{onOffType, device.Charger}
		reg, err := device.NewRegistry(types...)
		if err != nil {
			t.Fatal(err)
		}
		return reg
	}
	if s.OnOff {
		// A sessionless on/off load is the on/off type declaring itself
		// always available.
		own := onOffType
		own.AlwaysAvailable = s.Sessionless
		types := []device.Declaration{own}
		if s.SecondLoad {
			// The second load is a compiled charger beside the on/off first.
			types = append(types, device.Charger)
		}
		reg, err := device.NewRegistry(types...)
		if err != nil {
			t.Fatal(err)
		}
		return reg
	}
	if !s.Alternative && !s.Sessionless && s.ProgressUnit == "" {
		return device.Compiled()
	}
	d := device.Charger
	d.Type = scenarioType
	d.Alternative, d.AlwaysAvailable, d.ProgressUnit = s.Alternative, s.Sessionless, s.ProgressUnit
	reg, err := device.NewRegistry(d)
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

// step is the decision step: the core through the safety check, judging the
// command the gate passed, with the decision's binding recorded.
type step struct {
	r     *Rig
	check *safetycheck.Check
	rec   *record
}

func (s *step) Decide(cfg core.Config, in core.Inputs, prev core.State, now time.Time) (core.Decision, core.State) {
	in = s.r.overlay(s.rec, in)
	d, next := s.check.Decide(cfg, in, prev, now)
	var reps []Reported
	for _, x := range d.Reports {
		reps = append(reps, Reported{What: x.What, Observed: x.Observed, Configured: x.Configured})
	}
	s.r.mu.Lock()
	s.rec.binding = string(d.Binding)
	s.rec.bound = append(s.rec.bound, Decided{At: now, Binding: string(d.Binding), Shown: shown(d.Conditions), Reports: reps, Reason: d.Reason})
	s.r.mu.Unlock()
	return d, next
}

func (s *step) Passed(cfg core.Config, in core.Inputs, now time.Time, cmd core.Command, resume bool) {
	if resume {
		s.r.mu.Lock()
		s.rec.resumed = append(s.rec.resumed, now)
		s.r.mu.Unlock()
	}
	s.check.Passed(cfg, s.r.overlay(s.rec, in), now, cmd, resume)
}

// overlay adds what the scenario feeds the decision beside the load's report:
// the one-off request in force and the characteristics seen of the load. They
// are the first load's, as the rig's own verbs mean it: the second load of a
// rig is decided on its report alone.
func (r *Rig) overlay(rec *record, in core.Inputs) core.Inputs {
	if rec != &r.rec {
		return in
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// The harness's own request replaces the one the loop's request book gave
	// the decision, so a request entered through the loop's request path
	// ([Rig.AskStop], [Rig.AskForced]) reaches the decision and the accounting
	// alike and is not cleared here.
	if r.request.Kind != core.RequestNone {
		in.Request = r.request
	}
	in.Observed = r.observed
	return in
}

// shown names the conditions a decision shows.
func shown(c core.Conditions) []string {
	var out []string
	for _, x := range []struct {
		on   bool
		name string
	}{{c.Lost, "lost"}, {c.Fault, "fault"}, {c.Idle, "idle"}, {c.NotResponding, "not-responding"}, {c.KeepsStopping, "keeps-stopping"}, {c.FailSafeUnconfirmed, "fail-safe-unconfirmed"}} {
		if x.on {
			out = append(out, x.name)
		}
	}
	return out
}

func (s *step) Dropped() { s.check.Dropped() }

// New is a rig built from the setup, started: the load is plugged in unless
// the setup says not, the surplus is none, and the site meter delivers on its
// cadence from the first interval on.
func New(t *testing.T, s Setup) *Rig { t.Helper(); return newRig(t, t, s) }

// installationText is the installation text the setup describes.
func installationText(t *testing.T, s Setup) string {
	t.Helper()
	text := installation
	if s.ImportLimitW != "" {
		text = mustReplace(text, "import_limit_w: 0\n", "import_limit_w: "+s.ImportLimitW+"\n")
	}
	if s.SiteHardLimitA != "" {
		text = setValue(t, text, "hard_limit_a", s.SiteHardLimitA)
	}
	if s.Battery {
		text = mustReplace(text, "ocpp:\n", "  battery:\n    power:\n      topic: meter/battery\n      unit: W\n      freshness: 50s\n      plausible: {min_w: -20000, max_w: 20000}\nocpp:\n")
		if s.BatteryThresholdPct > 0 {
			text = mustReplace(text, "ocpp:\n", "    state_of_charge:\n      topic: meter/battery_soc\n      unit: percent\n      freshness: 1m\n      plausible: {min_pct: 0, max_pct: 100}\nocpp:\n")
		}
	} else if s.BatteryThresholdPct > 0 {
		t.Fatal("Setup.BatteryThresholdPct needs Setup.Battery")
	}
	if (s.Alternative || s.Sessionless || s.ProgressUnit != "") && !s.OnOff {
		text = mustReplace(text, "type: ocpp-charger", "type: "+scenarioType)
	}
	if s.ProgressUnit != "" {
		if s.OnOff || s.SecondLoad {
			t.Fatal("Setup.ProgressUnit is a continuous load that reports progress; it is not combined with OnOff or SecondLoad")
		}
		text = mustReplace(text, "    charge_point_id: cp-1\n", "    charge_point_id: cp-1\n    progress_rate: {min_per_hour: 1, max_per_hour: 60}\n")
	}
	anchor := "    charge_point_id: cp-1\n"
	if s.OnOff {
		// An on/off load is no charger: it has no charge point id, and its
		// device type's variant and 10 A hard limit (its on draw at the
		// variant's lowest voltage) are its own.
		text = mustReplace(text, anchor, "")
		text = mustReplace(text, "type: ocpp-charger", "type: "+onOffTypeName)
		text = mustReplace(text, "variant: single-phase", "variant: mains")
		text = mustReplace(text, "    hard_limit_a: 20\n", "    hard_limit_a: 10\n")
		text = mustReplace(text, "plausible: {min_w: -40, max_w: 9000}", "plausible: {min_w: -40, max_w: 4000}")
		anchor = "    fail_safe_confirm_time: 90s\n"
		if s.OnDrawW != "" {
			if strings.ContainsFunc(s.OnDrawW, unicode.IsControl) {
				t.Fatalf("on draw %q: control characters are not allowed", s.OnDrawW)
			}
			text = mustReplace(text, anchor, anchor+"    on_draw_w: "+s.OnDrawW+"\n")
		}
	}
	text = loadFieldText(t, text, s, anchor)
	if s.SecondLoad {
		if s.Alternative || s.Sessionless {
			t.Fatal("Setup.SecondLoad is a second continuous charger beside the first (continuous or on/off) and declares no alternative reduction or sessionless type")
		}
		text += secondWithRate(s)
	}
	if len(s.Tuning) > 0 {
		keys := make([]string, 0, len(s.Tuning))
		for k := range s.Tuning {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		text += "tuning:\n"
		for _, k := range keys {
			if strings.ContainsFunc(k+s.Tuning[k], unicode.IsControl) {
				t.Fatalf("tuning value %q: control characters are not allowed", k)
			}
			text += "  " + k + ": " + s.Tuning[k] + "\n"
		}
	}
	if s.Zone != "" {
		if strings.ContainsFunc(s.Zone, unicode.IsControl) {
			t.Fatalf("zone %q: control characters are not allowed", s.Zone)
		}
		text = mustReplace(text, "  zone: UTC\n", "  zone: "+s.Zone+"\n")
	}
	text += standingPolicy(t, s)
	// The installation always declares a state directory (the configuration
	// requires one); the loop is given what the installation says. Whether a
	// restart keeps what is in it is the setup's: see Restart.
	text += "state_dir: " + strconv.Quote(t.TempDir()) + "\n"
	if loc := recordingLocation(t, s.Recording); loc != "" {
		text += "recording:\n  location: " + strconv.Quote(loc) + "\n"
	}
	return text
}

// loadFieldText is text with the setup's load fields applied: the load's hard
// limit, cautious rate, import and export values and protections. The anchor is
// the line the load's optional fields follow.
func loadFieldText(t *testing.T, text string, s Setup, anchor string) string {
	t.Helper()
	if s.LoadHardLimitA != "" {
		if strings.ContainsFunc(s.LoadHardLimitA, unicode.IsControl) {
			t.Fatalf("load hard limit %q: control characters are not allowed", s.LoadHardLimitA)
		}
		text = mustReplace(text, "    hard_limit_a: "+loadLimitA(text)+"\n", "    hard_limit_a: "+s.LoadHardLimitA+"\n")
	}
	if s.StepA != "" {
		if strings.ContainsFunc(s.StepA, unicode.IsControl) {
			t.Fatalf("step %q: control characters are not allowed", s.StepA)
		}
		text = mustReplace(text, anchor, anchor+"    step_a: "+s.StepA+"\n")
	}
	if s.CautiousRateW != "" {
		if strings.ContainsFunc(s.CautiousRateW, unicode.IsControl) {
			t.Fatalf("cautious rate %q: control characters are not allowed", s.CautiousRateW)
		}
		text = mustReplace(text, anchor, anchor+"    cautious_rate_w: "+s.CautiousRateW+"\n")
	}
	if s.ResponseTime != "" {
		if strings.ContainsFunc(s.ResponseTime, unicode.IsControl) {
			t.Fatalf("response time %q: control characters are not allowed", s.ResponseTime)
		}
		text = mustReplace(text, anchor, anchor+"    response_time: "+s.ResponseTime+"\n")
	}
	if s.ImportValue != "" {
		text = setValue(t, text, "import_value", s.ImportValue)
	}
	if s.ExportValue != "" {
		text = setValue(t, text, "export_value", s.ExportValue)
	}
	if len(s.Protections) > 0 {
		keys := make([]string, 0, len(s.Protections))
		for k := range s.Protections {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		block := "    protections:\n"
		for _, k := range keys {
			if strings.ContainsFunc(k+s.Protections[k], unicode.IsControl) {
				t.Fatalf("protection value %q: control characters are not allowed", k)
			}
			block += "      " + k + ": " + s.Protections[k] + "\n"
		}
		text = mustReplace(text, anchor, anchor+block)
	}
	return text
}

// newRig is New with the safety check reporting to tb.
func newRig(t *testing.T, tb testing.TB, s Setup) *Rig {
	t.Helper()
	text := installationText(t, s)
	r := &Rig{t: t, tb: tb, setup: s, every: s.MeterEvery, savedCh: make(chan struct{}), start: start}
	if !s.Start.IsZero() {
		r.start = s.Start
	}
	if r.every == 0 {
		r.every = 10 * time.Second
	}
	r.text = text
	r.inst = r.parse(text)
	r.clk = simsite.NewVirtual(r.start)
	r.sim = simsite.New(r.clk)
	r.sim.SetBatteryThreshold(r.inst.Policy().Battery.Threshold())
	r.sim.SetSolar(func(time.Time) float64 { return math.Float64frombits(r.solar.Load()) })
	r.car = loadtest.NewSimulated(r.clk.Now, r.start, loadtest.Behaviour{FollowLag: s.Load.FollowLag,
		MeterEvery: s.Load.MeterEvery, MeterOffset: s.Load.MeterOffset, SelfW: s.Load.SelfW, DipAfter: s.Load.DipAfter, DipFor: s.Load.DipFor, Unavailable: s.Unplugged,
		AlternativeW: s.Load.AlternativeW, ActualOnW: s.Load.ActualOnW, EnergyMeter: s.Load.EnergyMeter, Yield: s.Load.Yield,
		RegisterStepWh: s.Load.RegisterStepWh, RegisterEvery: s.Load.RegisterEvery, RegisterOnMovement: s.Load.RegisterOnMovement})
	r.sim.Register(r.car)
	r.progressTrusted.Store(s.ProgressUnit != "")
	if s.SecondLoad {
		r.second = &Load{r: r, sim: loadtest.NewSimulated(r.clk.Now, r.start, loadtest.Behaviour{FollowLag: s.Load.FollowLag,
			MeterEvery: s.Load.MeterEvery, MeterOffset: s.Load.MeterOffset, SelfW: s.Load.SelfW, Unavailable: s.Unplugged,
			EnergyMeter: s.Load.EnergyMeter, Yield: s.Load.Yield, RegisterStepWh: s.Load.RegisterStepWh,
			RegisterEvery: s.Load.RegisterEvery, RegisterOnMovement: s.Load.RegisterOnMovement})}
		r.sim.Register(r.second.sim)
	}
	r.store = newStorage(s.Storage, r.clk, s.StorageDelay)
	r.view = newView(r.inst, r.clk, s.Link, s.LinkDelay, s.Recording)
	r.build()
	// Cleanups run last in, first out: the storage is released before the loop
	// stops, which waits on its writer; the link and the recording location
	// are released before the publisher and the recorder close, which wait on
	// their own goroutines.
	t.Cleanup(r.store.release)
	t.Cleanup(r.view.close)
	t.Cleanup(r.view.release)
	return r
}

// loadLimitA is the first load's hard limit in amps as the installation text
// has it now, which the template or the on/off kind set.
func loadLimitA(text string) string {
	return regexp.MustCompile(`(?m)^    hard_limit_a: (.*)$`).FindStringSubmatch(text)[1]
}

// parse reads installation text through the real configuration path.
func (r *Rig) parse(text string) *config.Installation {
	inst, rep := config.Parse([]byte(text), r.setup.registry(r.t))
	if len(rep) > 0 {
		r.t.Fatalf("the synthetic installation: %s", rep.Error())
	}
	return inst
}

// setValue sets a top-level site value of the installation text.
func setValue(t testing.TB, text, key, v string) string {
	t.Helper()
	if strings.ContainsFunc(v, unicode.IsControl) {
		t.Fatalf("%s %s: control characters are not allowed", key, strconv.Quote(v))
	}
	re := regexp.MustCompile(`(?m)^  ` + key + `: .*$`)
	if !re.MatchString(text) {
		t.Fatalf("the installation has no %s", key)
	}
	return re.ReplaceAllLiteralString(text, "  "+key+": "+v)
}

// standingPolicy renders the setup's scheduled forced runs and standing
// demands as the installation's standing policy section, for the one load.
func standingPolicy(t *testing.T, s Setup) string {
	if len(s.ScheduledRuns) == 0 && len(s.StandingDemands) == 0 && len(s.SecondDemands) == 0 && len(s.SecondScheduledRuns) == 0 {
		return ""
	}
	checkStandingSetup(t, s)
	entry := func(loadName, kind string, i int, w Window, powerKey string) string {
		for _, v := range append([]string{w.From, w.Until, w.Deadline}, w.Days...) {
			if strings.ContainsFunc(v, unicode.IsControl) || strings.ContainsAny(v, "\"[]") {
				t.Fatalf("window value %q: control characters, quotes and brackets are not allowed", v)
			}
		}
		text := "    - name: " + kind + strconv.Itoa(i) + "\n      load: " + loadName + "\n      days: [" + strings.Join(w.Days, ", ") +
			"]\n      from: \"" + w.From + "\"\n      until: \"" + w.Until + "\"\n"
		if w.PowerW > 0 || powerKey == "power_w" {
			text += "      " + powerKey + ": " + strconv.FormatFloat(w.PowerW, 'f', -1, 64) + "\n"
		}
		if w.TargetKWh > 0 {
			text += "      target_kwh: " + strconv.FormatFloat(w.TargetKWh, 'f', -1, 64) + "\n"
		}
		if w.EnergyKWh > 0 {
			text += "      bound: energy\n      energy_kwh: " + strconv.FormatFloat(w.EnergyKWh, 'f', -1, 64) + "\n"
		}
		if w.Deadline != "" {
			text += "      deadline: \"" + w.Deadline + "\"\n"
		}
		if s.Battery && kind != "run" {
			text += "      from_battery: " + strconv.FormatBool(!w.KeptOffBattery) + "\n"
		}
		return text
	}
	out, runs, demands, secondDemands := "standing_policy:\n", "", "", ""
	if len(s.ScheduledRuns) > 0 || len(s.SecondScheduledRuns) > 0 {
		out += "  forced_runs:\n"
		for i, w := range s.ScheduledRuns {
			out += entry("car", "run", i, w, "power_w")
			runs += "    - {load: car, demand: run" + strconv.Itoa(i) + "}\n"
		}
		for i, w := range s.SecondScheduledRuns {
			out += entry(secondName, "second-run", i, w, "power_w")
			runs += "    - {load: " + secondName + ", demand: second-run" + strconv.Itoa(i) + "}\n"
		}
	}
	if len(s.StandingDemands) > 0 || len(s.SecondDemands) > 0 {
		out += "  demands:\n"
		for i, w := range s.StandingDemands {
			out += entry("car", "demand", i, w, "minimum_power_w")
			demands += "    - {load: car, demand: demand" + strconv.Itoa(i) + "}\n"
		}
		for i, w := range s.SecondDemands {
			out += entry(secondName, "second-demand", i, w, "minimum_power_w")
			secondDemands += "    - {load: " + secondName + ", demand: second-demand" + strconv.Itoa(i) + "}\n"
		}
	}
	if s.ShareGroup {
		if len(s.StandingDemands) == 0 || len(s.SecondDemands) == 0 {
			t.Fatal("Setup.ShareGroup needs standing demands on both loads")
		}
		members := strings.ReplaceAll(demands+secondDemands, "    - {", "        - {")
		return out + "  priority:\n    - group:\n" + members + runs
	}
	if s.SecondBetween {
		head, rest, _ := strings.Cut(demands, "\n")
		demands = head + "\n" + secondDemands + rest
	} else if s.SecondFirst {
		demands = secondDemands + demands
	} else {
		demands += secondDemands
	}
	if s.Share != nil {
		demands = shareGroup(demands, *s.Share)
	}
	// The site-wide priority lists each forced run and demand once, demands
	// before runs: the order a demand and a run at one rank always had.
	battery := ""
	if s.BatteryThresholdPct > 0 {
		battery = "    - battery:\n        threshold:\n          - state_of_charge: " + strconv.FormatFloat(s.BatteryThresholdPct, 'f', -1, 64) + "\n"
	}
	return out + "  priority:\n" + priorityEntries(t, s, battery, demands, runs)
}

// priorityEntries orders the site-wide priority entries: the battery beside
// the first demand when it holds a share, runs ahead of demands when the setup
// asks, otherwise the battery, then demands, then runs.
func priorityEntries(t *testing.T, s Setup, battery, demands, runs string) string {
	if s.BatteryShareWeight > 0 {
		return batteryBesideFirstDemand(t, s, demands) + runs
	}
	if s.RunsFirst {
		return battery + runs + demands
	}
	return battery + demands + runs
}

// batteryBesideFirstDemand renders the priority entries with the battery in one
// share group with the first load's first standing demand.
func batteryBesideFirstDemand(t *testing.T, s Setup, demands string) string {
	if s.BatteryThresholdPct <= 0 || len(s.StandingDemands) == 0 {
		t.Fatal("Setup.BatteryShareWeight needs Setup.BatteryThresholdPct and a standing demand")
	}
	first := "    - {load: car, demand: demand0}\n"
	group := "    - group:\n        - {load: car, demand: demand0, weight: 1}\n        - battery:\n            weight: " +
		strconv.FormatFloat(s.BatteryShareWeight, 'f', -1, 64) + "\n            threshold:\n              - state_of_charge: " +
		strconv.FormatFloat(s.BatteryThresholdPct, 'f', -1, 64) + "\n"
	return mustReplace(demands, first, group)
}

// checkStandingSetup refuses a setup whose second-load or share fields have
// no second load or no demands to act on.
func checkStandingSetup(t *testing.T, s Setup) {
	if (len(s.SecondDemands) > 0 || len(s.SecondScheduledRuns) > 0 || s.Share != nil) && !s.SecondLoad {
		t.Fatal("Setup.SecondDemands, SecondScheduledRuns and Share need Setup.SecondLoad")
	}
	if s.Share != nil && (len(s.StandingDemands) == 0 || len(s.SecondDemands) == 0) {
		t.Fatal("Setup.Share groups the first demand of each load: both loads need a standing demand")
	}
}

// shareGroup puts the first demand of each load in one share group, each with
// its weight where given, so they hold one rank; the other demands keep their
// places.
func shareGroup(demands string, sh Share) string {
	member := func(loadName, demand string, weight float64) string {
		m := "{load: " + loadName + ", demand: " + demand
		if weight > 0 {
			m += ", weight: " + strconv.FormatFloat(weight, 'f', -1, 64)
		}
		return m + "}"
	}
	first := "    - {load: car, demand: demand0}\n"
	second := "    - {load: " + secondName + ", demand: second-demand0}\n"
	group := "    - group:\n        - " + member("car", "demand0", sh.FirstWeight) + "\n        - " +
		member(secondName, "second-demand0", sh.SecondWeight) + "\n"
	return strings.Replace(strings.Replace(demands, first, group, 1), second, "", 1)
}

// build makes the load interface and a loop over it and starts both.
func (r *Rig) build() {
	drivers, plain := map[string]load.Driver{"car": r.car}, load.Passes{"car": true}
	var passes load.Coverage = rigPasses{Passes: plain, trusted: &r.progressTrusted}
	if r.setup.Commissioned != "" {
		passes = r.commissionedCoverage()
	}
	// Each load has its own step and safety check: one shared across loads
	// would mix their bindings and history.
	newStep := func(rec *record) *step {
		check := safetycheck.New(r.tb)
		check.Gated()
		return &step{r: r, check: check, rec: rec}
	}
	st := newStep(&r.rec)
	r.st = st
	steps := map[string]*step{"car": st}
	if r.second != nil {
		drivers[secondName], plain[secondName] = r.second.sim, true
		steps[secondName] = newStep(&r.second.rec)
		r.second.check = steps[secondName].check
		safetycheck.Join(st.check, r.second.check)
	}
	ps, err := load.New(r.inst, r.clk, r.sim, drivers)
	if err != nil {
		r.t.Fatal(err)
	}
	r.cpath = ps.Commissioning
	r.lp = loop.New(loop.Options{Clock: r.clk, Loads: ps.Control, Log: io.Discard, Passes: passes,
		Steps: func(name string) loop.Step { return steps[name] }, StateDir: r.inst.StateDir(), WriteInterval: time.Minute, Write: r.store.write(), Observe: r.observeWith(r.view.observe()),
		MaxSessions: r.inst.Tuning().SessionHistoryLen, MaxAlerts: r.inst.Tuning().AlertHistoryLen,
		OnWrite: func(err error) {
			if err == nil {
				r.savedOnce.Do(func() { close(r.savedCh) })
			}
		}})
	r.t.Cleanup(r.lp.Stop)
	if r.view.pub != nil {
		r.view.pub.ReadAlerts(r.lp.Alerts)
	}
	r.lp.Start()
	r.schedule()
}

// schedule starts the site meter's cadence.
func (r *Rig) schedule() {
	var tick func()
	var stopped atomic.Bool
	tick = func() {
		if stopped.Load() {
			return
		}
		if !r.silent.Load() {
			if off := time.Duration(r.skew.Load()); off != 0 {
				r.sim.MeasureSourced(r.clk.Now().Add(off))
			} else {
				r.sim.Measure()
			}
			r.lp.Measured()
		}
		r.clk.AfterFunc(r.every, tick)
	}
	r.clk.AfterFunc(r.every, tick)
	r.tick = func() { stopped.Store(true) }
}

// Params are the thresholds read from the rig's configuration.
func (r *Rig) Params() Params { return r.paramsOf(0) }

// Params are the thresholds read from the second load's configuration.
func (l *Load) Params() Params { return l.r.paramsOf(1) }

// paramsOf is the thresholds of the i-th load of the installation.
func (r *Rig) paramsOf(i int) Params {
	c := r.inst.CoreConfig(i, site.Reading{}, r.start)
	// The longest gap a run of surplus survives is the core's own rule,
	// gap > MaxGap || gap >= Grid.MaxAge (internal/core/site Config.gapBreaks).
	gap := c.Site.MaxGap
	if c.Site.Grid.MaxAge < gap {
		gap = c.Site.Grid.MaxAge
	}
	// An on/off load's own configuration reads through its engine; the shared
	// values through the core's accessors, whichever kind the load is.
	k := c.Control
	if c.Kind == core.KindOnOff {
		k = c.OnOff.Engine(onoff.State{})
	}
	k.MaxW, k.StepW, k.ResponseTime, k.ToleranceW = c.MaxW(), c.StepW(), c.ResponseTime(), c.ToleranceW()
	k.CapTime, k.CapInterval = c.CapTime, c.CapInterval
	if c.Kind == core.KindOnOff {
		// The configured hysteresis, in watts at the load's voltage, is the
		// slack the scenarios carry a load with above its start margin; an
		// on/off kind's controller has no hysteresis of its own.
		k.HysteresisW = r.inst.Tuning().HysteresisA * r.inst.Voltage(i, site.Reading{}, r.start)
	}
	th := r.inst.Policy().Battery.Threshold()
	return Params{StaleGrace: c.StaleGrace, BatteryDischargingW: c.Site.DischargingW, BatteryFreshness: c.Site.Battery.MaxAge, SoCFreshness: c.Site.SoC.MaxAge,
		BatteryThresholdPct: th.Percent, SoCMaxPct: c.Site.SoC.Max, LoadFreshness: c.Load.Draw.MaxAge, EvidenceMin: k.EvidenceMin, FloorW: c.Load.FloorW, MaxW: k.MaxW, StepW: k.StepW, StartTime: k.StartTime,
		SiteFreshness: c.Site.Grid.MaxAge, GapBound: gap, ResponseTime: k.ResponseTime,
		ExportMarginW: k.ExportMarginW, ImportLimitW: c.ImportLimitW, ImportLimitTime: k.CapTime, HysteresisW: k.HysteresisW, ToleranceW: k.ToleranceW,
		CycleCuts: k.CycleCuts, CycleInterval: k.CycleInterval,
		CycleTolerance: k.CycleTolerance, CycleWindow: k.CycleWindow, CycleSwingShare: k.CycleSwingShare,
		HeadroomW: k.HeadroomW, UnderdrawTime: k.UnderdrawTime, LossBound: c.LossBound, FailSafeTime: c.Load.FailSafeTime, FailSafeW: c.Load.FailSafeW,
		CountedPerW: r.inst.AmpsAt(i, 1, site.Reading{}, r.start) * r.inst.Voltage(i, site.Reading{}, r.start),
		SiteLimitW:  r.inst.Site().HardLimitA * r.inst.Voltage(i, site.Reading{}, r.start),
		MinOn:       c.Load.Protections.MinOn, MinOff: c.Load.Protections.MinOff, MaxStops: c.Load.Protections.MaxStops,
		StopPeriod: c.Load.Protections.StopPeriod, MinOffHold: c.MinOffHold, RetryInterval: c.RetryInterval, RetryCount: c.RetryCount,
		CapInterval: k.CapInterval, FloorHoldImportWh: k.FloorHoldImportWh, FloorHoldTime: k.FloorHoldTime,
		DeadlineMargin: c.Deadline.Margin, DeadlineRuns: c.Deadline.Runs, DeadlineMinRun: c.Deadline.MinRun, DeadlineTolerance: c.Deadline.Tolerance,
		CautiousRateW: c.Deadline.DefaultRateW, SessionHistoryLen: r.inst.Tuning().SessionHistoryLen, SessionAbsence: c.SessionAbsence, NoProgressTime: r.inst.Tuning().NoProgressTime,
		LearnRuns: c.OnOff.LearnRuns, LearnTolerance: c.OnOff.LearnTolerance, DeclaredOnW: c.OnOff.DeclaredW,
		RiseEvidence: func(riseW float64) time.Duration {
			d := time.Duration(math.Round(riseW*float64(k.EvidencePerW)/float64(time.Millisecond))) * time.Millisecond
			return min(max(d, k.EvidenceMin), max(k.EvidenceFull, k.EvidenceMin))
		}}
}

// SiteReplayed makes the site meter's readings arrive marked by the transport
// as buffered, retained or replayed, or no longer; the values are the site's
// current ones, delivered on the meter's cadence.
func (r *Rig) SiteReplayed(replayed bool) {
	if !replayed {
		r.sim.SetMeterFaults(nil)
		return
	}
	r.sim.SetMeterFaults([]simsite.MeterFault{{Kind: simsite.FaultReplayed, From: r.clk.Now(), To: r.clk.Now().Add(365 * 24 * time.Hour)}})
}

// LoseLink makes the link to the load go away, so its last report ages, or
// restores it.
func (r *Rig) LoseLink(lost bool) { r.car.LoseLink(lost) }

// SetSurplus sets the surplus the site would have with the load off.
func (r *Rig) SetSurplus(w float64) { r.solar.Store(math.Float64bits(w)) }

// Run advances virtual time by d, the site meter delivering on its cadence.
// It advances one meter interval at a time and takes a snapshot of the
// accounts after each ([Rig.Snapshots]).
func (r *Rig) Run(d time.Duration) {
	for d > 0 {
		s := min(d, r.every)
		r.clk.Advance(s)
		r.snaps = append(r.snaps, r.Accounts())
		d -= s
	}
}

// Elapsed is the virtual time since the rig began.
func (r *Rig) Elapsed() time.Duration { return r.clk.Now().Sub(r.start) }

// Plug makes the load available or not.
func (r *Rig) Plug(available bool) { r.car.Plug(available) }

// SiteSilent makes the site meter report itself available and send nothing.
func (r *Rig) SiteSilent(silent bool) { r.silent.Store(silent) }

// SourceClockOffset makes the site meter's own clock wrong by d.
func (r *Rig) SourceClockOffset(d time.Duration) { r.skew.Store(int64(d)) }

// Fault makes the load report a fault, or no longer.
func (r *Rig) Fault(fault bool) { r.car.Fault(fault) }

// Satisfy makes the load report itself satisfied and draw nothing.
func (r *Rig) Satisfy(satisfied bool) { r.car.Satisfy(satisfied) }

// RequestStop is a one-off request to stop the load, in force until cleared.
func (r *Rig) RequestStop() { r.setRequest(core.Request{Kind: core.RequestStop}) }

// RequestForced is a one-off request to run the load at w watts whatever the
// surplus, in force until cleared.
func (r *Rig) RequestForced(w float64) { r.setRequest(core.Request{Kind: core.RequestForced, W: w}) }

// ClearRequest ends the one-off request.
func (r *Rig) ClearRequest() { r.setRequest(core.Request{}) }

func (r *Rig) setRequest(q core.Request) {
	r.mu.Lock()
	r.request = q
	r.mu.Unlock()
}

// Observe sets the characteristics seen of the load at run time.
func (r *Rig) Observe(o Observation) {
	r.mu.Lock()
	r.observed = core.Observed{StepW: o.StepW, MaxW: o.MaxW, ResponseTime: o.ResponseTime, DrawScale: o.DrawScale}
	r.mu.Unlock()
}

// ApplySteps makes the load's driver report that the load applies its commands
// in steps of a amperes, which reaches the loop as a real driver's observation
// does, its decisions and what it learns from them alike. [Rig.Observe] feeds
// the decision alone.
func (r *Rig) ApplySteps(a float64) { r.car.SetObservedStepA(a) }

// PeakCap sets the standing policy's peak-import cap, zero for none.
func (r *Rig) PeakCap(w float64) { r.sim.SetPeakCap(w) }

// SetBattery sets the site battery's power: positive while it discharges,
// negative while it charges, constant whatever the loads draw. The site must
// declare a battery ([Setup.Battery]).
func (r *Rig) SetBattery(w float64) { r.sim.SetBattery(simsite.Constant(w)) }

// BatteryYields makes the site battery one run by its own controller: it
// charges from what the site would otherwise export, up to chargeW, and
// discharges to cover what it would otherwise import, up to dischargeW, so
// the grid shows only what it cannot take or cover, and loads that draw more
// leave it less to charge from.
func (r *Rig) BatteryYields(chargeW, dischargeW float64) {
	r.sim.SetBatteryFollowing(chargeW, dischargeW)
}

// SilenceBattery makes the site meter deliver the battery's reading no more
// (or again), the grid's reading clean and on time throughout.
func (r *Rig) SilenceBattery(silent bool) {
	if !silent {
		r.sim.SetMeterFaults(nil)
		return
	}
	r.sim.SetMeterFaults([]simsite.MeterFault{{Kind: simsite.FaultSilent, Target: simsite.TargetBattery,
		From: r.clk.Now(), To: r.clk.Now().Add(365 * 24 * time.Hour)}})
}

// SetSoC sets the battery's state of charge in percent, delivered with the
// site meter's readings on its cadence. The site must declare it
// ([Setup.BatteryThresholdPct]).
func (r *Rig) SetSoC(pct float64) { r.sim.SetSoC(pct) }

// SilenceSoC makes the site meter deliver the battery's state of charge no
// more (or again), the grid's and the battery's power readings clean and on
// time throughout.
func (r *Rig) SilenceSoC(silent bool) {
	if !silent {
		r.sim.SetMeterFaults(nil)
		return
	}
	r.sim.SetMeterFaults([]simsite.MeterFault{{Kind: simsite.FaultSilent, Target: simsite.TargetSoC,
		From: r.clk.Now(), To: r.clk.Now().Add(365 * 24 * time.Hour)}})
}

// BatteryReplayed makes the battery's reading alone arrive marked by the
// transport as buffered, retained or replayed (or no longer), the grid's clean.
func (r *Rig) BatteryReplayed(replayed bool) {
	if !replayed {
		r.sim.SetMeterFaults(nil)
		return
	}
	r.sim.SetMeterFaults([]simsite.MeterFault{{Kind: simsite.FaultReplayed, Target: simsite.TargetBattery,
		From: r.clk.Now(), To: r.clk.Now().Add(365 * 24 * time.Hour)}})
}

// Cap makes the load draw no more than w whatever it is offered; zero lifts it.
func (r *Rig) Cap(w float64) { r.car.Cap(w) }

// Ignore makes the load draw w whatever its command; zero lifts it.
func (r *Rig) Ignore(w float64) { r.car.Ignore(w) }

// Refuse makes the load refuse each command from now on.
func (r *Rig) Refuse(refuse bool) { r.car.Refuse(refuse) }

// StopByItself makes the load stop with no command from the system.
func (r *Rig) StopByItself() { r.car.StopByItself() }

// Stall makes the load draw nothing while it goes on reporting running,
// whatever its commands; false lets it follow its command again.
func (r *Rig) Stall(stalled bool) { r.car.Stall(stalled) }

// SilenceLoadMeter stops the load's own meter reading.
func (r *Rig) SilenceLoadMeter() { r.car.Silence() }

// RestoreLoadMeter lets the load's own meter read again.
func (r *Rig) RestoreLoadMeter() { r.car.Unsilence() }

// RenewLink establishes the link to the load anew with no loss of reports: the
// link time it reports is now, and its device fail-safe stays confirmed only
// for the link before, until [Rig.ArmFailSafe].
func (r *Rig) RenewLink() { r.car.RenewLink() }

// ArmFailSafe confirms the load's device fail-safe armed for its current link.
func (r *Rig) ArmFailSafe() { r.car.ArmFailSafe() }

// StopByItself makes the load stop with no command from the system.
func (l *Load) StopByItself() { l.sim.StopByItself() }

// RestoreMeter lets the load's own meter read again.
func (l *Load) RestoreMeter() { l.sim.Unsilence() }

// Restart restarts the system: the loop and the load interface are built
// again over the same site and load, the first command after it passing
// through the same gate and safety check. Its state is lost or persisted as
// the setup declares: with Setup.Persist the record written before the
// restart is read back from the installation's declared state directory;
// without, that directory is lost with the restart and nothing survives.
func (r *Rig) Restart() { r.restart(r.text) }

// RestartWithValues is [Rig.Restart] with the installation's import and
// export values (per kilowatt-hour) changed, as written in the installation;
// an empty one stays as it was. The state directory is the same.
func (r *Rig) RestartWithValues(importValue, exportValue string) {
	r.RestartAfter(0, importValue, exportValue)
}

// RestartAfter is [Rig.RestartWithValues] with the program down for d before
// it comes back: the load goes on drawing meanwhile, and nothing reads its
// meter until the program returns.
func (r *Rig) RestartAfter(d time.Duration, importValue, exportValue string) {
	text := r.text
	if importValue != "" {
		text = setValue(r.t, text, "import_value", importValue)
	}
	if exportValue != "" {
		text = setValue(r.t, text, "export_value", exportValue)
	}
	r.restartAfter(d, text)
}

// RestartWithMargin is [Rig.RestartAfter] with the installation's deadline
// margin changed. The setup must have set one in Setup.Tuning.
func (r *Rig) RestartWithMargin(d, margin time.Duration) {
	r.restartAfter(d, setValue(r.t, r.text, "deadline_margin", margin.String()))
}

func (r *Rig) restart(text string) { r.restartAfter(0, text) }

func (r *Rig) restartAfter(down time.Duration, text string) {
	r.text = text
	r.inst = r.parse(text)
	r.store.release()
	r.lp.Stop()
	r.tick()
	if down > 0 {
		r.clk.Advance(down)
	}
	if !r.setup.Persist {
		// The declared directory does not survive this restart.
		dir := r.inst.StateDir()
		if err := os.RemoveAll(dir); err != nil {
			r.t.Fatal(err)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			r.t.Fatal(err)
		}
	}
	r.car = r.car.Restarted()
	if r.second != nil {
		r.second.sim = r.second.sim.Restarted()
	}
	r.build()
}

// Accounts is the energy accounts as of the latest decision: the load's and
// the site's, with the session in progress and the ended ones, beside what
// the site meter last reported.
func (r *Rig) Accounts() Accounts {
	l := r.lp.Ledger()
	a := Accounts{At: l.At, Load: account(l.Loads["car"]), Site: account(l.Site.Totals), LoadDrawW: r.DrawW()}
	g := r.sim.Grid().Value
	a.SiteImportW, a.SiteExportW = math.Max(0, g), math.Max(0, -g)
	if s, ok := l.Open["car"]; ok {
		v := session(s)
		a.Open = &v
	}
	for _, s := range l.Sessions {
		a.Ended = append(a.Ended, session(s))
	}
	return a
}

// Account is the second load's energy, cost and losses as of the latest
// decision, as [Rig.Accounts] gives the first load's.
func (l *Load) Account() Account {
	return account(l.r.lp.Ledger().Loads[secondName])
}

// Snapshots is the accounts after each step Run took, in order.
func (r *Rig) Snapshots() []Accounts { return append([]Accounts(nil), r.snaps...) }

// ReportedBindings is the set of binding names the program reports.
func ReportedBindings() []string {
	var out []string
	for _, b := range core.Bindings() {
		out = append(out, string(b))
	}
	return out
}

func classes(c core.Classes) Energy {
	return Energy{SolarWh: c.SolarWh, IntendedWh: c.IntendedWh, UnintendedWh: c.UnintendedWh}
}

func costParts(c core.Cost) CostParts {
	return CostParts{IntendedImport: c.IntendedImport, UnintendedImport: c.UnintendedImport, Solar: c.Solar}
}

func byName(m map[core.Binding]float64) map[string]float64 {
	out := map[string]float64{}
	for b, w := range m {
		out[string(b)] = w
	}
	return out
}

func account(t core.Totals) Account {
	return Account{Today: classes(t.Today), Total: classes(t.Total), TodayCost: costParts(t.TodayCost), TotalCost: costParts(t.TotalCost),
		TodayMissedWh: t.TodayLosses.MissedWh, TotalMissedWh: t.TotalLosses.MissedWh,
		TodayUnintendedBy: byName(t.TodayLosses.UnintendedByBinding), TotalUnintendedBy: byName(t.TotalLosses.UnintendedByBinding),
		TodayMissedBy: byName(t.TodayLosses.MissedByBinding), TotalMissedBy: byName(t.TotalLosses.MissedByBinding)}
}

func session(s core.Session) SessionRecord {
	return SessionRecord{Start: s.Start, End: s.End, Energy: classes(s.Energy), Cost: costParts(s.Cost)}
}

// StateSaved reports whether a state record has been written to the
// installation's declared state directory. It blocks on the
// writer's own report of a completed write, not on any clock.
func (r *Rig) StateSaved() bool {
	// No timeout: a write that never comes is bounded by the test's own
	// -timeout, so the harness never reads the real clock.
	<-r.savedCh
	return true
}

// EnergyWh is the energy the system has accounted to its loads in total: it
// carries on from the record read back after a restart that kept its state,
// and counts again from zero after one that lost it.
func (r *Rig) EnergyWh() float64 {
	sum := 0.0
	for _, tot := range r.lp.Ledger().Loads {
		sum += tot.Total.Sum()
	}
	return sum
}

// Delivered is every command the load received after the command gate.
func (r *Rig) Delivered() []Delivery { return deliveredBy(r.car) }

// deliveredBy is every command a simulated load received after the gate.
func deliveredBy(sim *loadtest.Simulated) []Delivery {
	sent := sim.Sent()
	if len(sent) == 0 {
		return nil
	}
	// Sized once: a scenario reads this often over a long run.
	out := make([]Delivery, 0, len(sent))
	for _, d := range sent {
		out = append(out, Delivery{At: d.At, W: d.Cmd.W, Kept: d.Cmd.Kind == load.Keep})
	}
	return out
}

// LevelW is the level the load is commanded at now: the latest level it
// received, zero for off or none yet.
func (r *Rig) LevelW() float64 { return levelOf(r.Delivered()) }

func levelOf(ds []Delivery) float64 {
	w := 0.0
	for _, d := range ds {
		if !d.Kept {
			w = d.W
		}
	}
	return w
}

// DrawW is what the load draws now.
func (r *Rig) DrawW() float64 { return r.car.DrawW(r.clk.Now()) }

// Binding is the constraint that set the latest decision.
func (r *Rig) Binding() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rec.binding
}

// Reason is the plain-words reason of the latest decision.
func (r *Rig) Reason() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.rec.bound) == 0 {
		return ""
	}
	return r.rec.bound[len(r.rec.bound)-1].Reason
}

// Conditions are the conditions the load reports.
func (r *Rig) Conditions() []string {
	var out []string
	for _, c := range r.car.Report().Conditions {
		out = append(out, string(c.Kind))
	}
	return out
}

// Resumes is when the load was sent a resume after the gate: the command that
// restarts a load that left its commanded state, which the loop tells the step
// apart from the routine refresh of the same command.
func (r *Rig) Resumes() []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Time(nil), r.rec.resumed...)
}

// Shown is the conditions the latest decision shows.
func (r *Rig) Shown() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.rec.bound) == 0 {
		return nil
	}
	return r.rec.bound[len(r.rec.bound)-1].Shown
}

// Reports is the observations the latest decision reports and does not apply.
func (r *Rig) Reports() []Reported {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.rec.bound) == 0 {
		return nil
	}
	return r.rec.bound[len(r.rec.bound)-1].Reports
}

// Play applies a seeded sequence: each step after its dwell, the surplus,
// availability, site meter and one-off request as the input says, the system
// restarted first where it says so.
func (r *Rig) Play(seq []Input) {
	for _, in := range seq {
		if in.Restart {
			r.Restart()
		}
		switch {
		case in.Stop:
			r.RequestStop()
		case in.ForcedW > 0:
			r.RequestForced(in.ForcedW)
		default:
			r.ClearRequest()
		}
		r.SetSurplus(in.SurplusW)
		r.Plug(in.Plugged)
		r.SiteSilent(in.Silent)
		r.Run(in.Dwell)
	}
}

// Decisions is every decision taken, with the binding that set it.
func (r *Rig) Decisions() []Decided {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Decided(nil), r.rec.bound...)
}

// Changes is the commands the load received that changed what it was
// commanded at, in order: repeats of the level in force are left out.
func (r *Rig) Changes() []Delivery { return changesOf(r.Delivered()) }

func changesOf(ds []Delivery) []Delivery {
	var out []Delivery
	w := 0.0
	for _, d := range ds {
		if d.Kept || d.W == w {
			continue
		}
		w = d.W
		out = append(out, d)
	}
	return out
}

// LoadMeterPhase is how long after each multiple of its cadence the load's own
// meter takes a reading.
func (r *Rig) LoadMeterPhase() time.Duration { return r.setup.Load.MeterOffset }

// Epoch is the virtual time the rig began at; every elapsed time a scenario
// reads is counted from it.
func (r *Rig) Epoch() time.Time { return r.start }

// mustReplace splices repl over the first place old stands in a template, and
// panics when it stands nowhere, so a setup knob cannot silently do nothing.
func mustReplace(text, old, repl string) string {
	if !strings.Contains(text, old) {
		panic("reqscenario: the installation template has no " + strconv.Quote(old) + " to splice into")
	}
	return strings.Replace(text, old, repl, 1)
}

// storage is the state storage a rig's loop writes through: the program's own
// write, or one that is blocked, slow or failing, behind the loop's unset-by-
// default write seam.
type storage struct {
	kind  Storage
	clk   *simsite.Virtual
	delay time.Duration
	gate  chan struct{}
	once  sync.Once
	calls atomic.Int64
}

func newStorage(k Storage, clk *simsite.Virtual, delay time.Duration) *storage {
	return &storage{kind: k, clk: clk, delay: delay, gate: make(chan struct{})}
}

// write is the write function the loop is given, nil for the program's own.
func (s *storage) write() func(string, state.File) error {
	if s.kind == StorageInstant {
		return nil
	}
	return func(dir string, f state.File) error {
		s.calls.Add(1)
		switch s.kind {
		case StorageFailing:
			return errors.New("the storage failed")
		case StorageSlow:
			done := make(chan struct{})
			s.clk.AfterFunc(s.delay, func() { close(done) })
			select {
			case <-done:
			case <-s.gate:
			}
		default:
			<-s.gate
		}
		return state.Write(dir, f)
	}
}

// release lets every blocked or slow write finish.
func (s *storage) release() { s.once.Do(func() { close(s.gate) }) }

// StorageWrites is how many state writes the system has begun through a
// blocked, slow or failing storage; an instant storage counts none.
func (r *Rig) StorageWrites() int { return int(r.store.calls.Load()) }

// ReleaseStorage lets every blocked or slow write finish.
func (r *Rig) ReleaseStorage() { r.store.release() }

// recordingLocation is the recording location the installation declares for
// the setup's recording, empty for none: a fresh directory under the test's
// temporary directory, or, where the location is unwritable, a regular file
// standing where its directory should be.
func recordingLocation(t *testing.T, k Recording) string {
	if k == RecordingNone {
		return ""
	}
	loc := t.TempDir() + "/recording"
	if k == RecordingUnwritable {
		if err := os.WriteFile(loc, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return loc
}

// view is the home-automation publisher and the site recorder a rig's loop
// hands each decision to, fanned out on the one observe hook as the program
// does: the real publisher over an injected link and the real recorder over
// an injected write, each healthy, blocked, slow or failing as the setup says.
type view struct {
	link      Link
	recording Recording
	clk       *simsite.Virtual
	delay     time.Duration
	gate      chan struct{}
	once      sync.Once
	publishes atomic.Int64
	writes    atomic.Int64
	pub       *ha.Publisher
	rec       *siterecorder.Recorder
}

func newView(inst *config.Installation, clk *simsite.Virtual, l Link, delay time.Duration, k Recording) *view {
	v := &view{link: l, recording: k, clk: clk, delay: delay, gate: make(chan struct{})}
	if l != LinkNone {
		st := inst.Site()
		v.pub = ha.New(ha.Options{Clock: clk, Names: inst.HomeAutomation(), Interval: inst.Tuning().PublishInterval(),
			Solar: site.Bounds{MaxAge: st.Solar.Freshness, Min: st.Solar.MinW, Max: st.Solar.MaxW}, HasSolar: st.Solar.Topic != "", Log: io.Discard})
		v.pub.Attach(v)
	}
	if k != RecordingNone {
		rec := inst.Recording()
		v.rec = siterecorder.New(siterecorder.Options{Dir: rec.Location, Retention: rec.RetentionDays, Zone: inst.Site().Zone, Clock: clk,
			RunID: "scenario-run", Log: io.Discard, ReorderWindow: inst.Tuning().RecordingReorderWindow, Write: v.write()})
	}
	return v
}

// Publish is the link the publisher publishes over.
func (v *view) Publish(string, []byte, bool, time.Duration) error {
	v.publishes.Add(1)
	switch v.link {
	case LinkFailing:
		return errors.New("the home-automation link failed")
	case LinkSlow:
		v.wait()
	case LinkBlocked:
		<-v.gate
	}
	return nil
}

// write is the recorder's write, nil for the file write itself.
func (v *view) write() func(*os.File, []byte) (int, error) {
	switch v.recording {
	case RecordingBlocked:
		return func(f *os.File, b []byte) (int, error) {
			v.writes.Add(1)
			<-v.gate
			return f.Write(b)
		}
	case RecordingFailing:
		return func(*os.File, []byte) (int, error) {
			v.writes.Add(1)
			return 0, errors.New("the recording location failed")
		}
	}
	return nil
}

// wait waits the link's delay of virtual time, or until released.
func (v *view) wait() {
	done := make(chan struct{})
	t := v.clk.AfterFunc(v.delay, func() { close(done) })
	select {
	case <-done:
	case <-v.gate:
		t.Stop()
	}
}

// observe is the one observe hook the loop is given: the publisher's and the
// recorder's, each handed every decision in turn, nil when there is neither.
func (v *view) observe() func(loop.Observation) {
	var set []func(loop.Observation)
	if v.pub != nil {
		set = append(set, v.pub.Observe)
	}
	if v.rec != nil {
		set = append(set, v.rec.Observe)
	}
	if len(set) == 0 {
		return nil
	}
	return func(o loop.Observation) {
		for _, f := range set {
			f(o)
		}
	}
}

// release lets every blocked or slow publish and write finish.
func (v *view) release() { v.once.Do(func() { close(v.gate) }) }

// close closes the publisher and the recorder.
func (v *view) close() {
	if v.pub != nil {
		v.pub.Close()
	}
	if v.rec != nil {
		v.rec.Close()
	}
}

// LinkPublishes is how many publishes the home-automation view has tried over
// its link.
func (r *Rig) LinkPublishes() int { return int(r.view.publishes.Load()) }

// RecordingWrites is how many writes the site recorder has begun to a blocked
// or failing recording location; the file write itself counts none.
func (r *Rig) RecordingWrites() int { return int(r.view.writes.Load()) }

// RecordedLines is how many lines the site recorder has written to files under
// its recording location; a blocked, failing or unwritable location holds none.
func (r *Rig) RecordedLines() int {
	if r.view.rec == nil {
		return 0
	}
	n := 0
	_ = filepath.WalkDir(r.inst.Recording().Location, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if name := d.Name(); !strings.HasPrefix(name, "feed") || !strings.HasSuffix(name, ".jsonl") {
			return nil
		}
		if b, err := os.ReadFile(p); err == nil {
			n += bytes.Count(b, []byte("\n"))
		}
		return nil
	})
	return n
}

// RecordingDropped is how many lines the site recorder has dropped.
func (r *Rig) RecordingDropped() int {
	if r.view.rec == nil {
		return 0
	}
	return int(r.view.rec.Dropped())
}

// observeWith is the loop's observe hook: it keeps the first load's progress
// and deadline outcomes as each decision shows them, then hands the decision to
// the view's own hook where there is one.
func (r *Rig) observeWith(next func(loop.Observation)) func(loop.Observation) {
	return func(o loop.Observation) {
		r.mu.Lock()
		r.observation = o
		r.mu.Unlock()
		for _, l := range o.Loads {
			if l.Name != carName {
				continue
			}
			p := l.Progress
			var outs []Outcome
			for _, x := range l.Outcomes {
				outs = append(outs, Outcome{Name: x.Name, Deadline: x.Deadline, Met: x.Met, Stopped: x.Stopped, ReachedAt: x.ReachedAt,
					ShortfallWh: x.ShortfallWh, Cause: x.Cause, EndedAt: x.EndedAt, Words: x.Words,
					StoppedAt: x.StoppedAt, EndedBy: x.EndedBy})
			}
			r.mu.Lock()
			r.noteAlerts(o.At, l.Alerts)
			r.progress = append(r.progress, Progress{At: o.At, Demand: p.Demand, HasTarget: p.HasTarget, TargetWh: p.TargetWh,
				DeliveredWh: p.DeliveredWh, Deadline: p.Deadline, LatestStart: p.LatestStart, Urgent: p.ImportNeeded, Overdue: p.Overdue, Expected: p.Expected})
			r.outcomes = outs
			var kinds []string
			for _, al := range l.Alerts {
				kinds = append(kinds, string(al.Kind))
			}
			r.alertsShown = append(r.alertsShown, alertsAt{At: o.At, Kinds: kinds})
			r.mu.Unlock()
		}
		if next != nil {
			next(o)
		}
	}
}

// Progress is the demand the load serves as a decision showed it: its target
// and the energy delivered toward it, its deadline, the latest start, whether
// the demand is urgent (the grid is drawn from to meet it), whether the
// deadline passed with the target short and when the target is expected to be
// reached, zero where no time is shown.
type Progress struct {
	At                    time.Time
	Demand                string
	HasTarget             bool
	TargetWh, DeliveredWh float64
	Deadline, LatestStart time.Time
	Urgent, Overdue       bool
	Expected              time.Time
}

// Outcome is the record of one ended deadline occurrence: met or missed, when
// the target was reached (zero when it never was), how far short it fell at the
// deadline, the binding constraint that held a miss, and when the record closed.
// A stopped record also says when the stop took hold (StoppedAt, zero otherwise)
// and what ended the occurrence (EndedBy).
type Outcome struct {
	Name        string
	Deadline    time.Time
	Met         bool
	Stopped     bool
	ReachedAt   time.Time
	ShortfallWh float64
	Cause       string
	EndedAt     time.Time
	Words       string
	StoppedAt   time.Time
	EndedBy     string
}

// Progress is the load's demand progress as of the latest decision, the zero
// value before any.
func (r *Rig) Progress() Progress {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.progress) == 0 {
		return Progress{}
	}
	return r.progress[len(r.progress)-1]
}

// Progresses is the load's demand progress at every decision, in order.
func (r *Rig) Progresses() []Progress {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Progress(nil), r.progress...)
}

// Outcomes are the load's deadline outcomes as of the latest decision, the
// newest last.
func (r *Rig) Outcomes() []Outcome {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Outcome(nil), r.outcomes...)
}

// RequestTarget is a one-off request for the load to reach wh watt-hours by the
// given time, made through the loop's request path, as the home-automation
// view's request is. It lasts for the load's session.
func (r *Rig) RequestTarget(wh float64, by time.Time) error {
	return r.lp.Request(carName, request.Request{Kind: request.Goal, WantWh: wh, By: by})
}

// RequestTarget is a one-off request for the second load to reach wh watt-hours
// by the given time (none when zero), made through the loop's request path as
// [Rig.RequestTarget] is for the first load. It lasts for the load's session.
func (l *Load) RequestTarget(wh float64, by time.Time) error {
	return l.r.lp.Request(secondName, request.Request{Kind: request.Goal, WantWh: wh, By: by})
}

// RequestForcedFor is a one-off request to run the load at w watts whatever
// the surplus for the duration d, made through the loop's request path, as the
// home-automation view's request is. It is decided at once and ends d after it
// was made.
func (r *Rig) RequestForcedFor(w float64, d time.Duration) error {
	return r.lp.Request(carName, request.Request{Kind: request.Forced, W: w, For: d})
}

// WithdrawTarget withdraws the one-off target request through the loop's request
// path, leaving the load's session as it is.
func (r *Rig) WithdrawTarget() error { return r.lp.Withdraw(carName, request.Goal) }

// AskStop is a one-off request to stop the load, made through the loop's
// request path as the home-automation entry makes it, so the loop's decision
// and its accounting both read it. It lasts for the load's session.
func (r *Rig) AskStop() error { return r.lp.Request(carName, request.Request{Kind: request.Stop}) }

// WithdrawStop withdraws the one-off stop request through the loop's request path.
func (r *Rig) WithdrawStop() error { return r.lp.Withdraw(carName, request.Stop) }

// AskForced is a one-off request to run the load at w watts whatever the
// surplus for d, made through the loop's request path as AskStop is.
func (r *Rig) AskForced(w float64, d time.Duration) error {
	return r.lp.Request(carName, request.Request{Kind: request.Forced, W: w, For: d})
}

// AskForcedEnergy is a one-off request to run the load at w watts whatever the
// surplus until wh watt-hours are delivered, made through the loop's request
// path as AskForced is.
func (r *Rig) AskForcedEnergy(w, wh float64) error {
	return r.lp.Request(carName, request.Request{Kind: request.Forced, W: w, EnergyWh: wh})
}

// WithdrawForced withdraws the one-off forced run through the loop's request path.
func (r *Rig) WithdrawForced() error { return r.lp.Withdraw(carName, request.Forced) }

// RegisterWh is the load's energy register in watt-hours now, what it counts as
// delivered since the rig began.
func (r *Rig) RegisterWh() float64 { return r.car.RegisterWh(r.clk.Now()) }

// Alert is an alert the loop publishes to the owner about the load: its kind
// (for a deadline that will be missed, "deadline-miss"), its words, when it was
// raised and, once its cause ended, when it was cleared (zero while it holds).
type Alert struct {
	Kind    string
	Words   string
	Raised  time.Time
	Cleared time.Time
}

// DeadlineMissAlert is the kind of the alert that a deadline will be missed.
const DeadlineMissAlert = string(loop.AlertDeadline)

// noteAlerts keeps every alert the loop has raised for the load: those active
// at the decision at the time at, and the earlier ones cleared by it. The
// caller holds mu.
func (r *Rig) noteAlerts(at time.Time, active []loop.Alert) {
	live := map[int]bool{}
	for _, a := range active {
		i := slices.IndexFunc(r.alerts, func(x Alert) bool { return x.Kind == string(a.Kind) && x.Raised.Equal(a.Raised) })
		if i < 0 {
			r.alerts = append(r.alerts, Alert{Kind: string(a.Kind), Words: a.Words, Raised: a.Raised})
			i = len(r.alerts) - 1
		}
		r.alerts[i].Words = a.Words
		live[i] = true
	}
	for i := range r.alerts {
		if !live[i] && r.alerts[i].Cleared.IsZero() {
			r.alerts[i].Cleared = at
		}
	}
}

// Alerts is every alert the loop has raised for the load, in the order raised,
// as of the latest decision.
func (r *Rig) Alerts() []Alert {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Alert(nil), r.alerts...)
}

// RestartRegister restarts the load's energy register while the load stays
// available, as a new device transaction does: the register counts again from
// zero.
func (r *Rig) RestartRegister() { r.car.RestartRegister(r.clk.Now()) }

// StickRegister keeps the load's energy readings at the value shown now.
func (r *Rig) StickRegister(stuck bool) { r.car.StickRegister(stuck) }

// QuietRegister stops the load's energy readings arriving.
func (r *Rig) QuietRegister(quiet bool) { r.car.QuietRegister(quiet) }

// GarbleRegister makes the load's energy readings arrive unreadable.
func (r *Rig) GarbleRegister(garbled bool) { r.car.GarbleRegister(garbled) }

// CapLoad holds the load's draw at no more than w, whatever it is commanded.
func (r *Rig) CapLoad(w float64) { r.car.Cap(w) }

// ReplaceDevice makes the load report another device identity, so a
// commissioning pass of the old one no longer covers it.
func (r *Rig) ReplaceDevice(identity string) { r.car.SetIdentity(identity) }

// AgeRegister makes each energy reading arrive said to be age old.
func (r *Rig) AgeRegister(age time.Duration) { r.car.AgeRegister(age) }

// SetVoltage makes the load report the voltage v.
func (r *Rig) SetVoltage(v float64) { r.car.SetVoltage(v) }

// SetYield changes the share of its draw the load's register counts.
func (r *Rig) SetYield(y float64) { r.car.SetYield(y) }

// commissionedCoverage is the real commissioning record of the load: a passed
// check of the load as configured, its device identified, and either reaching
// the top of its range or held short of it by a limit
// (Setup.Commissioned).
func (r *Rig) commissionedCoverage() *commission.Coverage {
	const identity = "scenario device"
	r.car.SetIdentity(identity)
	rec := commission.Record{Passed: true, Identity: identity, CheckedAt: r.clk.Now()}
	for _, l := range r.inst.Loads() {
		if l.Name == carName {
			rec.Entry, rec.DeviceType = commission.EntryOf(l), l.Declaration.Type
		}
	}
	switch r.setup.Commissioned {
	case "reached":
	case "unreached":
		rec.Unreached = &commission.Unreached{FromW: 3000, ToW: 3600, Limit: "the load's hard limit"}
	default:
		r.t.Fatalf("Setup.Commissioned %q: want reached or unreached", r.setup.Commissioned)
	}
	return commission.NewCoverage(r.inst, commission.Section{Loads: map[string]commission.Record{carName: rec}})
}

// rigPasses is the rig's commissioning record: the load is covered, and its
// reported progress is trusted unless the scenario marks it not commissioned.
type rigPasses struct {
	load.Passes
	trusted *atomic.Bool
}

// ProgressTrusted is whether the load's progress input passed commissioning.
func (p rigPasses) ProgressTrusted(name string, _ load.Report) bool {
	return name == carName && p.Passes[name] && p.trusted.Load()
}

// ReportProgress makes the load report v as its progress towards a target,
// fresh at every report from now on. It needs Setup.ProgressUnit.
func (r *Rig) ReportProgress(v float64) { r.car.SetProgress(v) }

// StaleProgress stops the load refreshing its progress report, so the reading
// ages.
func (r *Rig) StaleProgress() { r.car.StaleProgress() }

// CommissionProgress marks the load's progress input as having passed its
// commissioning check (true, the default for a load that reports progress) or
// as never having passed it, as when a limit held the check's sweep back.
func (r *Rig) CommissionProgress(passed bool) { r.progressTrusted.Store(passed) }

// RequestLevel is a one-off request for the load to reach the charge level goal
// percent from start percent, for a load of capacityWh watt-hours, made through
// the loop's request path. It lasts for the load's session.
func (r *Rig) RequestLevel(start, goal, capacityWh float64) error {
	return r.lp.Request(carName, request.Request{Kind: request.Goal, WantLevel: &request.Level{Start: start, Goal: goal, CapacityWh: capacityWh}})
}

// AlertShown is the first decision at or after from (the time from the rig's
// epoch) whose view shows the load with an active alert of the kind, and whether
// there was one.
func (r *Rig) AlertShown(kind string, from time.Duration) (time.Duration, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.alertsShown {
		if a.At.Sub(r.start) >= from && slices.Contains(a.Kinds, kind) {
			return a.At.Sub(r.start), true
		}
	}
	return 0, false
}

// alertsAt is the kinds of alert a decision showed of the first load.
type alertsAt struct {
	At    time.Time
	Kinds []string
}

// Sample is the run as it stands now: what the site and each load show, and
// what the loop reported of each at its latest decision.
func (r *Rig) Sample() Sample {
	now := r.clk.Now()
	r.mu.Lock()
	o := r.observation
	r.mu.Unlock()
	grid := o.Control.Grid
	s := Sample{At: now.Sub(r.start), SurplusW: math.Float64frombits(r.solar.Load()), GridNowW: r.sim.GridW(), CapW: r.sim.PeakCapW(),
		GridW: grid.Value, GridFresh: !grid.Received.IsZero() && !math.IsNaN(grid.Value) && now.Sub(grid.Received) < r.paramsOf(0).SiteFreshness,
		GridReceived: grid.Received.Sub(r.start)}
	sims := []*loadtest.Simulated{r.car}
	recs := []*record{&r.rec}
	names := []string{carName}
	if r.second != nil {
		sims, recs, names = append(sims, r.second.sim), append(recs, &r.second.rec), append(names, secondName)
	}
	for i, sim := range sims {
		for _, d := range sim.SentSince(r.sent[i]) {
			r.sent[i]++
			if d.Cmd.Kind != load.Keep {
				r.level[i] = d.Cmd.W
			}
		}
		rep := sim.Report()
		l := LoadSample{LevelW: r.level[i], DrawW: sim.DrawW(now), Available: rep.Available}
		r.mu.Lock()
		if n := len(recs[i].bound); n > 0 {
			l.Binding = recs[i].bound[n-1].Binding
		}
		r.mu.Unlock()
		for _, v := range o.Loads {
			if v.Name != names[i] {
				continue
			}
			l.MeterW = v.Draw.Value
			l.MeterFresh = !v.Draw.Received.IsZero() && now.Sub(v.Draw.Received) < v.Bounds.MaxAge
			l.Lost, l.Reason, l.ForcedHeld = v.Lost, v.Reason, v.ForcedHeld
			p := v.Progress
			l.Demand, l.HasTarget, l.TargetWh, l.DeliveredWh = p.Demand, p.HasTarget, p.TargetWh, p.DeliveredWh
			l.Urgent, l.Overdue = p.ImportNeeded, p.Overdue
			if !p.Deadline.IsZero() {
				l.Deadline = p.Deadline.Sub(r.start)
			}
			if !p.LatestStart.IsZero() {
				l.LatestStart = p.LatestStart.Sub(r.start)
			}
			for _, x := range v.Outcomes {
				out := OutcomeSample{Deadline: x.Deadline.Sub(r.start), Met: x.Met, Stopped: x.Stopped, ShortfallWh: x.ShortfallWh, Cause: x.Cause}
				if !x.ReachedAt.IsZero() {
					out.Reached, out.ReachedAt = true, x.ReachedAt.Sub(r.start)
				}
				l.Outcomes = append(l.Outcomes, out)
			}
			for _, a := range v.Alerts {
				l.Alerts = append(l.Alerts, string(a.Kind))
			}
			e := v.Energy
			l.SolarWh, l.IntendedWh, l.UnintendedWh, l.MissedWh = e.Total.SolarWh, e.Total.IntendedWh, e.Total.UnintendedWh, e.TotalLosses.MissedWh
			for _, w := range e.TotalLosses.UnintendedByBinding {
				l.UnintendedByWh += w
			}
			for _, w := range e.TotalLosses.MissedByBinding {
				l.MissedByWh += w
			}
		}
		s.Loads = append(s.Loads, l)
	}
	return s
}

// DropLink makes the link to the load go away: its reports age and its meter
// reads no more.
func (r *Rig) DropLink() { r.car.LoseLink(true); r.car.Silence() }

// RestoreLink brings a dropped link back: the load reports again, the link is
// new and its device fail-safe is confirmed for it.
func (r *Rig) RestoreLink() { restoreLink(r.car) }

// DropLink is [Rig.DropLink] for the second load.
func (l *Load) DropLink() { l.sim.LoseLink(true); l.sim.Silence() }

// RestoreLink is [Rig.RestoreLink] for the second load.
func (l *Load) RestoreLink() { restoreLink(l.sim) }

func restoreLink(sim *loadtest.Simulated) {
	sim.LoseLink(false)
	sim.Unsilence()
	sim.RenewLink()
	sim.ArmFailSafe()
}

// Plug makes the second load available or not.
func (l *Load) Plug(available bool) { l.sim.Plug(available) }

// SetYield changes the share of its draw the second load's register counts.
func (l *Load) SetYield(y float64) { l.sim.SetYield(y) }

// Satisfy makes the load report itself satisfied, as [Rig.Satisfy] does.
func (l *Load) Satisfy(satisfied bool) { l.sim.Satisfy(satisfied) }

// AskForced is a one-off request to run the second load at w watts whatever
// the surplus for d, through the loop's request path as [Rig.AskForced] is.
func (l *Load) AskForced(w float64, d time.Duration) error {
	return l.r.lp.Request(secondName, request.Request{Kind: request.Forced, W: w, For: d})
}

// PreviewForced is what [Load.AskForced] would do now, changing nothing: the
// level it would run at and the limit that holds it there.
func (l *Load) PreviewForced(w float64, d time.Duration) (levelW float64, limitedBy string, err error) {
	p, err := l.r.lp.PreviewRequest(secondName, request.Request{Kind: request.Forced, W: w, For: d})
	if p.Limit.Holds() {
		return p.Limit.LevelW, p.Limit.By, err
	}
	return p.PowerW, "", err
}

// ReverseOrder changes the standing policy while the system runs, reversing
// its priority order, as the program applies an owner's change.
func (r *Rig) ReverseOrder() error {
	return r.changePolicy(func(doc map[string]any) {
		if list, ok := doc["priority"].([]any); ok {
			slices.Reverse(list)
		}
	})
}

// SetPolicyCap changes the standing policy's peak-import cap while the system
// runs, as the program applies an owner's change; zero removes it.
func (r *Rig) SetPolicyCap(w float64) error {
	return r.changePolicy(func(doc map[string]any) {
		if w > 0 {
			doc["peak_import_cap_w"] = w
		} else {
			delete(doc, "peak_import_cap_w")
		}
	})
}

// changePolicy is the program's apply step: the changed document judged by the
// configuration's own policy check, its cap and battery threshold put on the
// simulated site, then policy and document handed to the loop.
func (r *Rig) changePolicy(edit func(map[string]any)) error {
	cur := r.inst.Policy()
	if r.policy != nil {
		cur = *r.policy
	}
	doc := cur.Document()
	edit(doc)
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	p, problems := r.inst.CheckPolicy(raw)
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, " "))
	}
	r.policy = &p
	r.sim.SetPeakCap(p.PeakImportCapW)
	r.sim.SetBatteryThreshold(p.Battery.Threshold())
	r.lp.SetPolicy(p, raw)
	return nil
}
