// Package parity runs the predecessor engine's tests against the new core.
// The oracle's tests route every call of the predecessor's decision step
// through a hook that calls [Observe] with the tick the oracle was fed and the
// command it gave. Observe feeds the same inputs to the new core, for one
// continuous load, through the independent safety check, and records both
// commands at every tick. When the test ends, each difference is reported and
// judged by the test's [Registry] entry.
package parity

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// OracleCommand is the predecessor's command in its own terms.
type OracleCommand struct {
	Kind string  // "charge", "pause", "stop" or "none"
	Amps float64 // the offered current, for "charge"
}

func (c OracleCommand) String() string {
	if c.Kind == "charge" {
		return fmt.Sprintf("charge %g A", c.Amps)
	}
	return c.Kind
}

// Tick is one oracle tick: what the predecessor was fed, in its own terms, and
// the command it gave.
type Tick struct {
	Now time.Time

	GridW    float64   // grid power, positive for import
	GridAt   time.Time // its receive time (zero: none received)
	PVW      float64
	PVAt     time.Time
	VoltageV float64 // grid meter voltage (0: unknown)

	Connected bool // the charger is connected
	Plugged   bool // a vehicle is (very likely) plugged in: the load is available
	// Connection is the charger's connection identity, which changes on every
	// (re)connect, and PrevConnection the one the predecessor commanded the
	// limit on as the tick found it (0: none yet).
	Connection, PrevConnection int
	// LastReportAt and AfterOffline are set by the harness from the stream:
	// the last tick on which the charger was connected (zero: none), and
	// whether the stream's previous tick found it offline.
	LastReportAt time.Time
	AfterOffline bool
	ChargerW     float64   // the charger's measured power
	MeterAt      time.Time // its receive time (zero: none received)

	StaleAfter    time.Duration // the predecessor's grid freshness bound
	MeterInterval time.Duration // the charger's metering interval in force
	FloorA        float64       // the predecessor's effective floor this tick
	MaxA          float64       // the predecessor's effective maximum this tick
	StepA         float64       // the predecessor's current resolution

	// The predecessor's raise and start parameters.
	ExportMarginW  float64
	SmoothWindow   time.Duration
	StartDelay     time.Duration
	HysteresisA    float64       // the up hysteresis in force
	EvidenceSPerA  float64       // 0: the predecessor's fixed-step creep
	EvidenceMin    time.Duration // the shortest evidence any rise needs
	ProvenWindow   time.Duration // the longest evidence any rise needs
	AdjustInterval time.Duration // the creep: RampUpA at most once per AdjustInterval
	RampUpA        float64
	ApplyAllowance time.Duration // the settle allowance in force: the declared response time

	// The predecessor's effective mode ("off", "solar", "min_solar" or
	// "fast") and its cut, cap and hold parameters.
	Mode           string
	StopDelay      time.Duration // how long it held the floor without surplus before a pause
	StopImportWh   float64       // the import at the floor that paused it sooner (0: none)
	StaleGrace     time.Duration // how long it held the floor on stale grid data before a pause
	ImportCeilingW float64       // its import ceiling (0: none)
	LoadAware      bool          // its cycling-load rule was on

	// The predecessor's requests and device state: whether it was offering
	// current as the tick found it, the charger's reported status, the current
	// a bring-up calibration asks for (clamped as it clamps it; 0: none), its
	// pause method and its minimum off dwell.
	Charging     bool
	Status       string
	CalibrationA float64
	PauseMethod  string
	MinOff       time.Duration

	// The predecessor's state as the tick found it: the current it was
	// offering (0: not charging) and when that last changed. A stream whose
	// first tick finds the predecessor running starts the core there too.
	PrevA      float64
	PrevChange time.Time

	// Schedule is the predecessor's schedule rules in force, Zone the zone
	// they are reckoned in, ScheduleMode whether the effective mode came from
	// a rule of it and SessionWh the energy of the session as the predecessor
	// counts it. The demand model is given the same rules.
	Schedule     []Rule
	Zone         *time.Location
	ScheduleMode bool
	SessionWh    float64
	// SessionTargetKWh is the session target the predecessor held in force at
	// the tick, in kilowatt-hours: zero for none, and for a tick it did not
	// apply it (a boost, a load with no session).
	SessionTargetKWh float64

	Oracle OracleCommand
	// Recorded, where set, is the command the released artefact recorded at
	// this tick, with the binding constraint of its decision: the harness
	// compares the predecessor's command with it, in place of the command it
	// would recompute for the tick through the shim
	// (DEC-SYNTHETIC-DAY-COMMANDS-COMPARED-IN-PARITY-HARNESS). Nil for every
	// other replay.
	Recorded *Recorded
	// Energy is the predecessor's cumulative energy accounting after the
	// tick; nil for a tick that gives none. It is compared only for a test
	// whose registry entry compares its accounting ([Entry.Accounts]).
	Energy *Energy
	// Hold is the reason the predecessor gives for its own command (its hold
	// reason, "" for none).
	Hold string
	// SpansChange: the predecessor's run of surplus evidence at this decision
	// starts before its own latest change, so surplus it measured before that
	// change counts towards its command.
	SpansChange bool
	// Measured: the state of the predecessor's run of measured surplus at the
	// decision: it did not rise, or it rose and the run alone, from its first
	// to its latest measured site sample, fell short of what its evidence rule
	// needs (it counted time on to the decision), or met it.
	Measured MeasuredRun

	// Fixed are the predecessor's fixed values, passed in from its code.
	Fixed Fixed
}

// Recorded is a command the artefact sent at a tick, and the constraint that
// bound it.
type Recorded struct {
	Command core.Command
	Binding core.Binding
}

// Fixed are the predecessor's fixed values and rules the shim maps across:
// values its own code defines or derives from its settings as its code does,
// and the rounding function it uses. The shim defines none of them itself;
// the oracle's hook passes them in from the predecessor's code on every tick,
// so they cannot drift from it.
type Fixed struct {
	// Its car-limited rule: a charger drawing CarLimitedMarginA below the
	// offer for CarLimitedAfter is offered CarHeadroomA above its draw.
	CarLimitedMarginA float64
	CarLimitedAfter   time.Duration
	CarHeadroomA      float64

	// A load that stops drawing is woken Wakes times per plug-in, a
	// ResumeWatchdog after the resume.
	ResumeWatchdog time.Duration
	Wakes          int

	// Its import ceiling: it reduced once import had stayed above the
	// ceiling for CeilingHold, and again CeilingHold after each reduction.
	CeilingHold time.Duration

	// Its cycling-load rule: the CycleCuts-th import-prompted drop within
	// CycleWindow of the one before and within CycleTolerance of its size
	// marked a cycling load, held until the swing fell below CycleSwingShare
	// of the step. It measured the swing over twice the cycle's period, but
	// only over the samples it kept, which span SwingSpan: the shim's swing
	// window is that span.
	CycleCuts       int
	CycleWindow     time.Duration
	CycleTolerance  float64
	CycleSwingShare float64
	SwingSpan       time.Duration

	// FloorStep is its own rounding of a current down to its resolution.
	FloorStep func(x, step float64) float64

	// A charger's measured power is fresh for MeterFreshIntervals of its
	// metering interval.
	MeterFreshIntervals int

	// A load reported unavailable for UnplugConfirm is gone: its session is
	// over, and a gap shorter than that keeps the session and its target.
	UnplugConfirm time.Duration

	// Its plausibility bounds: the largest grid power either way, the draw
	// range of the charger and the voltage range it accepts, and the voltage
	// it assumes outside that range.
	MaxGridW           float64
	MinDrawW, MaxDrawW float64
	MinV, MaxV         float64
	DefaultV           float64
}

// missing names each fixed value that was not passed in. Every one is
// required: the predecessor defines none of them as zero, so a zero (or nil)
// field can only mean it was left out, and the shim would otherwise map a
// silent zero across.
func (f Fixed) missing() []string {
	v := reflect.ValueOf(f)
	var names []string
	for i := range v.NumField() {
		if v.Field(i).IsZero() {
			names = append(names, v.Type().Field(i).Name)
		}
	}
	return names
}

// lossBound is the shim's loss bound, shorter than one tick, so the core
// treats the charger as lost on the first tick the predecessor sees it
// offline. It belongs to the core's configuration, not the predecessor's.
const lossBound = time.Second

// volts is the tick's voltage as the predecessor uses it: the measured one
// inside its plausible range, else its default.
func (k Tick) volts() float64 {
	if v := k.VoltageV; v >= k.Fixed.MinV && v <= k.Fixed.MaxV {
		return v
	}
	return k.Fixed.DefaultV
}

// drawMaxAge is how long the charger's measured power stays fresh, as the
// predecessor judges it: MeterFreshIntervals of its metering interval.
func (k Tick) drawMaxAge() time.Duration {
	return time.Duration(k.Fixed.MeterFreshIntervals) * k.MeterInterval
}

// Evidence is the core's proportional evidence for a tick's up rule: the
// time per watt of rise, and the shortest and longest time any rise needs.
// The predecessor's own proportional rule maps across at the tick's voltage.
// Its fixed-step creep (EvidenceSPerA zero), RampUpA at most once per
// AdjustInterval, maps to the same rate: a rise of RampUpA needs
// AdjustInterval, no rise needs less, and the full period is the time the
// creep takes from the floor to the maximum. The core is never given a zero
// evidence time: settings that would give one are an error.
func Evidence(k Tick) (perW, minT, full time.Duration, err error) {
	v := k.volts()
	if k.EvidenceSPerA > 0 {
		perW, minT, full = time.Duration(k.EvidenceSPerA/v*float64(time.Second)), k.EvidenceMin, k.ProvenWindow
	} else {
		if !(k.AdjustInterval > 0 && k.RampUpA > 0) {
			return 0, 0, 0, fmt.Errorf("the predecessor creeps by %g A every %s, which maps to no evidence time", k.RampUpA, k.AdjustInterval)
		}
		perW, minT = time.Duration(float64(k.AdjustInterval)/(k.RampUpA*v)), k.AdjustInterval
		steps := math.Max(1, math.Ceil((k.MaxA-k.FloorA)/k.RampUpA-1e-9))
		full = time.Duration(steps) * k.AdjustInterval
	}
	if !(perW > 0) || max(minT, full) <= 0 {
		return 0, 0, 0, fmt.Errorf("the predecessor's evidence settings (%g s/A, minimum %s, full %s) map to a zero evidence time",
			k.EvidenceSPerA, k.EvidenceMin, k.ProvenWindow)
	}
	return perW, minT, full, nil
}

// CoreConfig is the installation configuration the shim gives the core for a
// tick: the predecessor's freshness bounds, floor, maximum, resolution and
// raise and start parameters, in watts at the tick's voltage, with its up
// rule mapped by [Evidence]. Its import ceiling is the site's import limit,
// its stop delay and import at the floor bound the floor hold, its stale
// grace is the stale grace, and its cycling-load rule, when on, is the
// cycling hold. Its minimum off dwell is the core's minimum off hold, control
// tuning; its minimum on dwell and its pause and change budgets were its own
// tuning too, which the core does not keep, and none is a declared device
// protection, so the charger declares none. The loss bound is shorter than one
// tick, so the charger is lost on the first tick the predecessor sees it
// offline; its fail-safe draws the floor, at once, as the predecessor's
// charger fell to its fail-safe limit when offline; it has sessions; and it is
// resumed once, a resume watchdog after the last, as the predecessor woke it.
// It is an error when Evidence is, and when any of the predecessor's fixed
// values was not passed in.
func CoreConfig(k Tick) (core.Config, error) {
	if m := k.Fixed.missing(); len(m) > 0 {
		return core.Config{}, fmt.Errorf("the predecessor's fixed values were not all passed in: %s unset", strings.Join(m, ", "))
	}
	v := k.volts()
	perW, minT, full, err := Evidence(k)
	if err != nil {
		return core.Config{}, err
	}
	cfg := core.Config{
		Site: site.Config{
			Grid:   site.Bounds{MaxAge: k.StaleAfter, Min: -k.Fixed.MaxGridW, Max: k.Fixed.MaxGridW},
			MaxGap: k.StaleAfter,
			Smooth: k.SmoothWindow,
		},
		Load: core.Load{
			FloorW:    k.FloorA * v,
			Draw:      site.Bounds{MaxAge: k.drawMaxAge(), Min: k.Fixed.MinDrawW, Max: k.Fixed.MaxDrawW},
			FailSafeW: k.FloorA * v,
			OwnMaxW:   k.MaxA * v,
		},
		Control: continuous.Config{
			MaxW:          k.MaxA * v,
			StepW:         k.StepA * v,
			ResponseTime:  k.ApplyAllowance,
			ExportMarginW: k.ExportMarginW,
			HysteresisW:   k.HysteresisA * v,
			StartTime:     k.StartDelay,
			EvidencePerW:  perW,
			EvidenceMin:   minT,
			EvidenceFull:  full,
			ToleranceW:    k.Fixed.CarLimitedMarginA * v,
			UnderdrawTime: k.Fixed.CarLimitedAfter,
			HeadroomW:     k.Fixed.CarHeadroomA * v,

			FloorHoldImportWh: k.StopImportWh,
			FloorHoldTime:     k.StopDelay,
		},
		CapTime:       k.Fixed.CeilingHold,
		CapInterval:   k.Fixed.CeilingHold,
		ImportLimitW:  k.ImportCeilingW,
		StaleGrace:    k.StaleGrace,
		MinOffHold:    k.MinOff,
		LossBound:     lossBound,
		RetryInterval: k.Fixed.ResumeWatchdog,
		RetryCount:    k.Fixed.Wakes,

		SessionAbsence: k.Fixed.UnplugConfirm,
	}
	if k.LoadAware {
		cfg.Control.CycleCuts, cfg.Control.CycleInterval, cfg.Control.CycleTolerance = k.Fixed.CycleCuts, k.Fixed.CycleWindow, k.Fixed.CycleTolerance
		cfg.Control.CycleWindow, cfg.Control.CycleSwingShare = k.Fixed.SwingSpan, k.Fixed.CycleSwingShare
	}
	return cfg, nil
}

// CoreInputs are the core's inputs for a tick. A disconnected charger gives
// no draw measurement and no run state; a connected one runs while it reports
// charging, or a vehicle that paused itself, and a fault is its reported
// fault. The load is available while a vehicle is plugged in. The
// predecessor's solar mode draws surplus only, so the demand's guaranteed
// draw is zero; its minimum-plus-solar mode is a minimum power at the floor
// (DEC-DEMAND-ALLOWANCE-MINIMUM-POWER), so the guaranteed draw is the floor,
// and so is its solar mode with the pause method none while it charges, as its
// own engine treats it; its other pause methods are a stop. Its fast mode, a
// boost included, is a forced run at its effective maximum, a calibration a
// forced run at the calibration current, and its off mode a stop request. No
// peak-import cap is in force: the predecessor had none.
//
// A connected charger reports at the tick; a disconnected one last reported
// at the stream's last connected tick. Its fail-safe is confirmed armed
// except on the tick the predecessor sees a new connection, its identity
// changed or reconnecting after being offline, since every establishment of
// the link re-confirms it. The predecessor had no report of a satisfied load,
// so the charger never reports one.
func CoreInputs(k Tick) core.Inputs {
	v := k.volts()
	in := core.Inputs{Site: site.Inputs{
		Grid: site.Reading{Value: k.GridW, Received: k.GridAt},
		PV:   site.Reading{Value: k.PVW, Received: k.PVAt},
	}, Available: k.Plugged, Fault: k.Status == "Faulted"}
	// A mode a schedule rule sets is the demand model's: the harness gives the
	// core the rule as a standing demand or scheduled forced run.
	mode := k.Mode
	if k.ScheduleMode {
		mode = ""
	}
	switch {
	case mode == "min_solar", mode == "solar" && k.PauseMethod == "none" && k.Charging:
		in.AllowanceW = k.FloorA * v
	}
	switch {
	case k.CalibrationA > 0:
		in.Request = core.Request{Kind: core.RequestForced, W: k.CalibrationA * v}
	case mode == "fast":
		in.Request = core.Request{Kind: core.RequestForced, W: k.MaxA * v}
	case mode == "off":
		in.Request = core.Request{Kind: core.RequestStop}
	}
	in.LastReport = k.LastReportAt
	in.FailSafeConfirmed = !(k.Connected && (k.AfterOffline || k.PrevConnection != 0 && k.Connection != k.PrevConnection))
	if k.Connected {
		in.LastReport = k.Now
		in.LoadDraw = site.Reading{Value: k.ChargerW, Received: k.MeterAt}
		in.RunState = protect.Stopped
		if k.Status == "Charging" || k.Status == "SuspendedEV" {
			in.RunState = protect.Running
		}
	}
	return in
}

// InOracleTerms expresses a core command as the predecessor would: off, a
// charge current at the tick's voltage, rounded down to its resolution by its
// own rounding, or,
// for a command that leaves whether the load runs unchanged or for a lost
// load, which is sent nothing, none.
func InOracleTerms(c core.Command, k Tick) OracleCommand {
	if c.Keep() || c.None() {
		return OracleCommand{Kind: "none"}
	}
	if !(c.W() > 0) {
		return OracleCommand{Kind: "off"}
	}
	a := c.W() / k.volts()
	if k.StepA > 0 {
		a = k.Fixed.FloorStep(a, k.StepA)
	}
	return OracleCommand{Kind: "charge", Amps: a}
}

// Same reports whether the oracle's command and the core's, in oracle terms,
// agree. Pause, stop and none all mean the load is not drawing.
func Same(oracle, core OracleCommand) bool {
	if core.Kind != "charge" {
		return oracle.Kind != "charge"
	}
	return oracle.Kind == "charge" && math.Abs(oracle.Amps-core.Amps) < 1e-6
}

// record is one tick as the harness saw it.
type record struct {
	tick Tick
	in   core.Inputs
	core core.Decision
}

type stream struct {
	// windows is the demand model's record of the schedule's occurrences.
	windows demand.Tracker
	n       int
	check   *safetycheck.Check
	state   core.State
	ticks   []record

	// For a harness whose load follows the predecessor (Harness.Follow): the
	// predecessor's command the load follows, its current and when it was
	// sent, and the record of the currents the load was sent, as the core
	// keeps its own record of commands (continuous.State.Commands) but in
	// amps, so it is re-anchored at each tick's voltage.
	followed   OracleCommand
	followedA  float64
	followedAt time.Time
	sentA      continuous.State
}

type testStreams struct {
	order []*stream
	byKey map[any]*stream
}

// Harness holds the parity registry, the source of listed divergence keys and
// the streams of the tests in progress. Attribution judges the differing ticks
// of a test whose entry is [Attributed].
//
// Follow is set for a replay whose load follows the predecessor's commands,
// not the core's: at every tick the core's command, when it was sent, its
// record of the load's commands and its safety check are re-anchored to the
// command the load follows, so the core is judged at every tick from the
// state the load is actually in.
// Without it, the core keeps its own commands, as in the command tests.
type Harness struct {
	Registry    map[string]Entry
	Listed      func() (map[string]bool, error)
	Attribution map[Difference]string
	Follow      bool

	mu    sync.Mutex
	tests map[testing.TB]*testStreams
	acct  map[testing.TB]*acctTest
	sched map[testing.TB]*schedTest
	used  map[Difference]bool // the Attribution entries that matched a differing tick
}

// Default is the harness the oracle's hook uses.
var Default = &Harness{Registry: Registry, Listed: ListedDivergences}

// Observe records one oracle tick for the test tb with the default harness.
// stream identifies one sequence of ticks within the test (each simulated
// site, or each state a test threads through the decision step by hand).
func Observe(tb testing.TB, stream any, k Tick) {
	tb.Helper()
	Default.Observe(tb, stream, k)
}

// Observe feeds the tick to the core through the safety check and records
// both commands. The test's verdict is given when it ends.
func (h *Harness) Observe(tb testing.TB, key any, k Tick) {
	tb.Helper()
	h.mu.Lock()
	if h.tests == nil {
		h.tests = map[testing.TB]*testStreams{}
	}
	ts := h.tests[tb]
	if ts == nil {
		ts = &testStreams{byKey: map[any]*stream{}}
		h.tests[tb] = ts
		tb.Cleanup(func() { h.finish(tb) })
	}
	s := ts.byKey[key]
	if s == nil {
		s = &stream{n: len(ts.order) + 1, check: safetycheck.New(tb), followed: OracleCommand{Kind: "off"}}
		ts.byKey[key] = s
		ts.order = append(ts.order, s)
		if k.PrevA > 0 { // a test that hands the predecessor a running state starts the core there too
			s.state.Command = core.Level(k.PrevA * k.volts())
			s.state.Control = s.state.Control.Changed(continuous.Config{}, k.PrevChange, 0, s.state.Command.W())
			s.state.SentAt = k.PrevChange
			s.check.StartFrom(s.state.Command, k.PrevChange)
			s.followed = OracleCommand{Kind: "charge", Amps: k.PrevA}
			s.followedA, s.followedAt = k.PrevA, k.PrevChange
			s.sentA = continuous.State{}.Changed(continuous.Config{}, k.PrevChange, 0, k.PrevA)
		}
	}
	if n := len(s.ticks); n > 0 {
		last := s.ticks[n-1].tick
		k.AfterOffline = !last.Connected
		k.LastReportAt = last.LastReportAt
		if last.Connected {
			k.LastReportAt = last.Now
		}
	}
	h.mu.Unlock()

	if k.Recorded != nil {
		// The artefact's own command is the one compared; the predecessor
		// is held on it by its caller, so nothing is recomputed and no
		// difference carries into the next tick.
		s.ticks = append(s.ticks, record{tick: k, core: core.Decision{Command: k.Recorded.Command, Binding: k.Recorded.Binding}})
		return
	}
	cfg, err := CoreConfig(k)
	if err != nil {
		tb.Fatalf("parity: stream %d at %s: %v", s.n, k.Now.Format(time.RFC3339), err)
		return
	}
	in := CoreInputs(k)
	if len(k.Schedule) > 0 {
		s.standing(k, &in)
	}
	if k.SessionTargetKWh > 0 && !k.ScheduleMode {
		oneOffTarget(k, &in)
	}
	if h.Follow {
		s.reanchor(k)
	}
	d, next := s.check.Decide(cfg, in, s.state, k.Now)
	s.state = next
	s.ticks = append(s.ticks, record{tick: k, in: in, core: d})
	if h.accounted(tb) {
		h.acctTestOf(tb) // an entry that compares accounting is judged on it, even when no stream opens
		if k.Energy != nil && !h.Follow {
			h.account(tb, key, k, cfg, in, d, next)
		}
	}
	if h.Follow {
		s.follow(cfg, in, k)
	}
}

// reanchor sets the core's state to the command the load follows, at every
// tick: the command, as the current the load follows at the tick's voltage
// (the load follows a current, so that is the power it draws at the tick),
// when it was sent, the record of the load's commands, each at the tick's
// voltage, and the safety check's previous command. Every other part of the
// core's state is its own, apart from when it last stopped on its own, which
// follow sets.
func (s *stream) reanchor(k Tick) {
	v := k.volts()
	w := 0.0
	if s.followed.Kind == "charge" {
		w = s.followed.Amps * v
	}
	s.state.Command = core.Level(w)
	s.state.SentAt = s.followedAt
	s.state.Control.Commands = make([]continuous.Commanded, len(s.sentA.Commands))
	for i, c := range s.sentA.Commands {
		s.state.Control.Commands[i] = continuous.Commanded{At: c.At, W: c.W * v}
	}
	s.check.Follow(s.state.Command, s.followedAt)
}

// follow records the predecessor's command at the tick as the one the load
// follows from then, when it changes it; "none" sends nothing, so the load
// keeps the command before it. A stop the load follows is a stop of the
// load's, so where it is no requested stop, of a load available and not
// faulted (as the core counts its own), the core's minimum off hold runs from
// it, whether or not the core made it.
func (s *stream) follow(cfg core.Config, in core.Inputs, k Tick) {
	if k.Oracle.Kind == "none" || Same(s.followed, k.Oracle) {
		return
	}
	a := 0.0
	if k.Oracle.Kind == "charge" {
		a = k.Oracle.Amps
	}
	if s.followedA > 0 && !(a > 0) && in.Request.Kind != core.RequestStop && in.Available && !in.Fault {
		s.state.AutoStoppedAt = k.Now
	}
	s.sentA = s.sentA.Changed(cfg.Control, k.Now, s.followedA, a)
	s.followed, s.followedA, s.followedAt = k.Oracle, a, k.Now
}

// finish gives the test's verdict from its registry entry. Every stream's
// differences are reported on every path, including when the entry itself is
// refused; the verdict decides only whether they fail the test.
func (h *Harness) finish(tb testing.TB) {
	tb.Helper()
	h.mu.Lock()
	ts := h.tests[tb]
	delete(h.tests, tb)
	h.mu.Unlock()

	// An entry may key a single subtest; the test's own entry covers the rest.
	name := tb.Name()
	entry, ok := h.Registry[name]
	if !ok {
		name, _, _ = strings.Cut(name, "/")
		entry, ok = h.Registry[name]
	}
	refusal, divergence := "", "none; this difference rests on no listed divergence"
	var attribute func(signature) string // for an attributed test: each run's attribution
	switch {
	case !ok:
		refusal = fmt.Sprintf("parity: oracle test %s calls the decision step but has no parity registry entry", name)
	default:
		switch entry.Status {
		case Compared, Pending:
		case NotCommand:
			refusal = fmt.Sprintf("parity: oracle test %s is registered as not a command test, but it calls the decision step", name)
		case Excluded:
			refusal, divergence = h.listed(name, entry)
		case Attributed:
			name = tb.Name() // each recorded day is its own subtest
			listed, err := h.Listed()
			var unlisted []string
			for _, k := range h.Attribution {
				if err == nil && !listed[k] && !slices.Contains(unlisted, k) {
					unlisted = append(unlisted, k)
				}
			}
			slices.Sort(unlisted)
			switch {
			case err != nil:
				refusal = fmt.Sprintf("parity: cannot read the listed divergences: %v", err)
			case len(unlisted) > 0:
				refusal = fmt.Sprintf("parity: the attribution map cites divergence key %s, which DEC-PREDECESSOR-DIVERGENCES does not list", quoted(unlisted))
			}
			attribute = func(sig signature) string {
				e, ok := lookup(h.Attribution, sig.difference())
				if !ok {
					return ""
				}
				h.mu.Lock() // the harness lock was released above
				if h.used == nil {
					h.used = map[Difference]bool{}
				}
				h.used[e] = true
				h.mu.Unlock()
				key := h.Attribution[e]
				if err != nil || !listed[key] {
					return fmt.Sprintf("%q, which DEC-PREDECESSOR-DIVERGENCES does not list", key)
				}
				return fmt.Sprintf("%q", key)
			}
		default:
			refusal = fmt.Sprintf("parity: oracle test %s has a registry entry with unknown parity status %d", name, entry.Status)
		}
	}
	fails := refusal != "" || entry.Status == Compared
	for _, s := range ts.order {
		rep, unattributed := report(name, entry, s, divergence, attribute)
		switch {
		case rep == "":
		case fails || unattributed > 0:
			tb.Error(rep)
		default: // pending, excluded on a listed key, or every differing tick attributed
			tb.Log(rep)
		}
	}
	if refusal != "" {
		tb.Error(refusal)
	}
}

// signature is how a tick differs: the predecessor's command, the core's in
// the predecessor's terms, the constraint that bound the core, the
// predecessor's hold reason, whether its run of surplus evidence spans its
// own latest change and whether its measured run met its evidence need.
type signature struct {
	oracle, core OracleCommand
	binding      core.Binding
	hold         string
	spansChange  bool
	measured     MeasuredRun
}

// difference is how the tick differs, as the attribution map keys it.
func (sig signature) difference() Difference {
	amps := func(c OracleCommand) float64 {
		if c.Kind == "charge" {
			return c.Amps
		}
		return 0
	}
	d := Direction(0)
	switch delta := amps(sig.core) - amps(sig.oracle); {
	case delta > 0:
		d = Above
	case delta < 0:
		d = Below
	}
	return Difference{Binding: sig.binding, Direction: d, Hold: sig.hold, SpansChange: sig.spansChange, Measured: sig.measured}
}

// diffRun is a stretch of consecutive ticks that differ in the same way.
type diffRun struct {
	first, last int
	sig         signature
}

// differences groups the stream's differing ticks into runs. Every differing
// tick falls in exactly one run. Whether the predecessor's evidence spans its
// change and whether its measured run met its need are part of how a tick
// differs only where keyed, for an attributed test.
func differences(s *stream, keyed bool) (runs []diffRun, n int) {
	for i, r := range s.ticks {
		c := InOracleTerms(r.core.Command, r.tick)
		if Same(r.tick.Oracle, c) {
			continue
		}
		n++
		if !keyed {
			r.tick.SpansChange, r.tick.Measured = false, RunAny
		}
		sig := signature{oracle: r.tick.Oracle, core: c, binding: r.core.Binding, hold: r.tick.Hold, spansChange: r.tick.SpansChange, measured: r.tick.Measured}
		if l := len(runs) - 1; l >= 0 && runs[l].last == i-1 && runs[l].sig == sig {
			runs[l].last = i
			continue
		}
		runs = append(runs, diffRun{first: i, last: i, sig: sig})
	}
	return runs, n
}

// report describes the stream's differences, or returns "" when there are
// none: every run of ticks that differ in the same way, with its first and
// last tick in full, and the divergence the differences rest on. For an
// attributed test, attribute gives each run's divergence ("" for none), each
// run names it, the divergence line counts the ticks attributed to each and
// those attributed to none, and unattributed is that last count.
func report(test string, e Entry, s *stream, divergence string, attribute func(signature) string) (rep string, unattributed int) {
	runs, n := differences(s, attribute != nil)
	if n == 0 {
		return "", 0
	}
	if attribute != nil {
		counts := map[string]int{}
		var order []string
		for _, r := range runs {
			a := attribute(r.sig)
			if a == "" {
				unattributed += r.last - r.first + 1
				continue
			}
			if counts[a] == 0 {
				order = append(order, a)
			}
			counts[a] += r.last - r.first + 1
		}
		var parts []string
		for _, a := range order {
			parts = append(parts, fmt.Sprintf("%d tick(s) attributed to %s", counts[a], a))
		}
		if unattributed > 0 {
			parts = append(parts, fmt.Sprintf("%d tick(s) attributed to no divergence: they rest on no listed divergence", unattributed))
		}
		divergence = strings.Join(parts, "; ")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "parity difference in oracle test %s (stream %d; %s)\n", test, s.n, e.describe())
	fmt.Fprintf(&b, "  %d of %d ticks differ, in %d run(s) of consecutive ticks that differ in the same way\n", n, len(s.ticks), len(runs))
	for i, r := range runs {
		span := fmt.Sprintf("tick %d (1 tick)", r.first+1)
		if r.last != r.first {
			span = fmt.Sprintf("ticks %d to %d (%d ticks)", r.first+1, r.last+1, r.last-r.first+1)
		}
		key := ""
		if attribute != nil {
			key = "; " + spans(r.sig.spansChange) + "; " + measured(r.sig.measured)
		}
		fmt.Fprintf(&b, "  run %d: %s: predecessor %s, new core %s (binding constraint %s; predecessor's hold reason %s%s)\n",
			i+1, span, r.sig.oracle, r.sig.core, r.sig.binding, holdReason(r.sig.hold), key)
		if attribute != nil {
			a := attribute(r.sig)
			if a == "" {
				a = "no divergence"
			}
			fmt.Fprintf(&b, "    core %s the predecessor, attributed to %s\n", r.sig.difference().Direction, a)
		}
		writeTick(&b, s, r.first)
		if r.last != r.first {
			writeTick(&b, s, r.last)
		}
	}
	if unattributed > 0 {
		b.WriteString("  ticks attributed to no divergence:\n")
		for _, r := range runs {
			if attribute(r.sig) != "" {
				continue
			}
			for i := r.first; i <= r.last; i++ {
				fmt.Fprintf(&b, "    %s tick %d at %s: predecessor %s, new core %s; binding constraint %s; core %s the predecessor; predecessor's hold reason %s; %s; %s\n",
					test, i+1, s.ticks[i].tick.Now.Format("2006-01-02 15:04:05 MST"), r.sig.oracle, r.sig.core,
					r.sig.binding, r.sig.difference().Direction, holdReason(r.sig.hold), spans(r.sig.spansChange), measured(r.sig.measured))
			}
		}
	}
	b.WriteString("  divergence: " + divergence)
	return b.String(), unattributed
}

// spans names whether the predecessor's run of surplus evidence spans its own
// latest change.
func spans(b bool) string {
	if b {
		return "predecessor's evidence spans its change"
	}
	return "predecessor's evidence within its change"
}

// measured names the state of the predecessor's measured run.
func measured(m MeasuredRun) string {
	switch m {
	case RunMetNeed:
		return "predecessor's measured run met its need"
	case RunFellShort:
		return "predecessor's measured run short of its need"
	}
	return "predecessor did not rise"
}

// holdReason names the predecessor's hold reason, "none" when it gives none.
func holdReason(h string) string {
	if h == "" {
		return "none"
	}
	return h
}

// writeTick writes one tick in full: its time, both commands, the binding
// constraint and the inputs.
func writeTick(b *strings.Builder, s *stream, i int) {
	r := s.ticks[i]
	k := r.tick
	fmt.Fprintf(b, "    tick %d, at %s (%s after the stream's first tick)\n",
		i+1, k.Now.Format("2006-01-02 15:04:05 MST"), k.Now.Sub(s.ticks[0].tick.Now))
	fmt.Fprintf(b, "      predecessor command: %s (hold reason %s)\n", k.Oracle, holdReason(k.Hold))
	fmt.Fprintf(b, "      new core command:    %s in the predecessor's terms (%g W; binding constraint %s)\n",
		InOracleTerms(r.core.Command, k), r.core.Command.W(), r.core.Binding)
	fmt.Fprintf(b, "      inputs: grid %s; PV %s; load draw %s; voltage %g V; floor %g A (%g W); grid bound %s, draw bound %s\n",
		reading(k.GridW, k.GridAt, k.Now), reading(k.PVW, k.PVAt, k.Now), draw(k), k.volts(),
		k.FloorA, k.FloorA*k.volts(), k.StaleAfter, k.drawMaxAge())
}

func reading(w float64, at, now time.Time) string {
	if at.IsZero() {
		return "none received"
	}
	return fmt.Sprintf("%g W received %s ago", w, now.Sub(at))
}

func draw(k Tick) string {
	if !k.Connected {
		return "none (charger not connected)"
	}
	return reading(k.ChargerW, k.MeterAt, k.Now)
}

// lookup finds the attribution entry for a tick's difference: one that names
// its measured-run state, or else one that declares it a don't-care (RunAny).
func lookup(m map[Difference]string, d Difference) (Difference, bool) {
	if _, ok := m[d]; ok {
		return d, true
	}
	d.Measured = RunAny
	_, ok := m[d]
	return d, ok
}

// CheckAttributionUsed fails tb once for each entry of the attribution map
// that matched no differing tick judged by the harness, naming the entry's
// binding constraint, direction, the predecessor's hold reason, whether its
// evidence spans its change, its measured-run state and the divergence it
// cites. An entry the replay never needed is one that may match a difference
// it was not written for, so it fails rather than staying unnoticed
// (DEC-PREDECESSOR-DIVERGENCES, PER-MAINTAINER-001.C2). The harness never
// runs it itself: the caller calls it once, after every day it judges has
// been replayed to its end, and not after a filtered or partial run.
func (h *Harness) CheckAttributionUsed(tb testing.TB) {
	tb.Helper()
	h.mu.Lock()
	var unused []string
	for d, key := range h.Attribution {
		if h.used[d] {
			continue
		}
		state := measured(d.Measured)
		if d.Measured == RunAny {
			state = "any measured-run state"
		}
		unused = append(unused, fmt.Sprintf("parity: attribution entry (binding constraint %s; core %s the predecessor; "+
			"predecessor's hold reason %s; %s; %s) citing divergence %q matched no difference in the full replay: remove it, "+
			"or correct it to the difference it was written for", d.Binding, d.Direction, holdReason(d.Hold), spans(d.SpansChange), state, key))
	}
	h.mu.Unlock()
	slices.Sort(unused)
	for _, u := range unused {
		tb.Error(u)
	}
}

// listed judges an excluded test's entry: it must cite at least one key, and
// every key it cites must be one DEC-PREDECESSOR-DIVERGENCES lists. It gives
// the refusal, empty when the entry stands, and how the test's differences
// are described.
func (h *Harness) listed(name string, entry Entry) (refusal, divergence string) {
	divergence = "none; this difference rests on no listed divergence"
	listed, err := h.Listed()
	var unlisted []string
	for _, k := range entry.Keys {
		if err == nil && !listed[k] {
			unlisted = append(unlisted, k)
		}
	}
	switch {
	case len(entry.Keys) == 0:
		refusal = fmt.Sprintf("parity: oracle test %s is excluded citing no divergence key", name)
	case err != nil:
		refusal = fmt.Sprintf("parity: cannot read the listed divergences: %v", err)
		divergence = fmt.Sprintf("cites %s, but the listed divergences cannot be read", quoted(entry.Keys))
	case len(unlisted) > 0:
		refusal = fmt.Sprintf("parity: oracle test %s is excluded citing divergence key %s, which DEC-PREDECESSOR-DIVERGENCES does not list", name, quoted(unlisted))
		divergence = fmt.Sprintf("cites %s, which DEC-PREDECESSOR-DIVERGENCES does not list, so it rests on no listed divergence", quoted(unlisted))
	default:
		noun := "divergence"
		if len(entry.Keys) > 1 {
			noun = "divergences"
		}
		divergence = fmt.Sprintf("rests on the listed %s %s (DEC-PREDECESSOR-DIVERGENCES)", noun, quoted(entry.Keys))
	}
	return refusal, divergence
}
