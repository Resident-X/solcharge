// Package load is the one load interface: every component above the drivers
// commands and reads every load through it, whatever its kind, never through
// a device's own protocol (DEC-LOAD-INTERFACE-SERVES-EVERY-LOAD-KIND). It
// holds the one registry of loads, built only from an installation
// configuration the validate command accepts, and the one gate every command
// to any load passes, whichever path issued it, so no path guards itself
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE). A driver accepts only a
// command its own interface's gate passed, a value only that gate can make.
package load

import (
	"errors"
	"fmt"
	"github.com/Resident-X/solcharge/internal/core/onoff"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// Kind is which kind of instruction a command is.
type Kind int

// The command kinds.
const (
	// None: nothing is sent, so the load's own device fail-safe governs it.
	None Kind = iota
	// Level: run at a level, in watts; zero is off.
	Level
	// OnOff: on, at its on draw, or off at zero.
	OnOff
	// Keep: leave whether the load runs unchanged, and a load that runs at no
	// more than the level.
	Keep
)

// Command is one instruction to a load: its kind and its level in watts.
type Command struct {
	Kind Kind
	W    float64
}

// draw is the most the command lets the load draw: none for nothing sent.
func (c Command) draw() float64 {
	if c.Kind == None || !(c.W > 0) {
		return 0
	}
	return c.W
}

// runs reports whether the command is one to run.
func (c Command) runs() bool { return (c.Kind == Level || c.Kind == OnOff) && c.W > 0 }

// at is the command of the same kind of instruction at the level w, lowered
// by the decision core's one command check ([core.Levels.At]), so the result
// is one the load's kind can give: for an on/off load its command at its on
// draw or off, never a level between, and a hold stays a hold
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
func (c Command) at(l core.Levels, w float64) Command { return FromCore(l.At(c.Core(l), w)) }

// offOf is the command to off of a load whose level set is l: a level of zero
// for a continuous load, off as an on/off instruction for an on/off one.
func offOf(l core.Levels) Command { return FromCore(l.OnOff(false)) }

// FromCore is the decision core's command as a command of the interface.
func FromCore(c core.Command) Command {
	switch {
	case c.None():
		return Command{Kind: None}
	case c.Keep():
		return Command{Kind: Keep, W: c.W()}
	case c.IsOnOff():
		return Command{Kind: OnOff, W: c.W()}
	}
	return Command{Kind: Level, W: c.W()}
}

// Core is the command as the decision core holds it, for a load of the kind
// whose level set is l: an on/off command's level is the kind's on draw, never
// the command's own.
func (c Command) Core(l core.Levels) core.Command {
	switch c.Kind {
	case None:
		return core.NoCommand()
	case Keep:
		return core.Hold(c.W)
	case OnOff:
		return l.OnOff(c.W > 0)
	}
	return core.Level(c.W)
}

// Report is what a load reports of itself.
type Report struct {
	// Draw is its own measured draw, Energy its cumulative energy in
	// watt-hours and Voltage the voltage it reports, each as received.
	Draw, Energy, Voltage site.Reading
	// Progress is the load's reading of its progress towards a target, in the
	// unit its device type declares, as received; the zero reading for a
	// device that reports none.
	Progress site.Reading
	// Available is whether it can take power at all (for example a charger
	// with a vehicle plugged in).
	Available bool
	// RunState is whether it reports running, Unknown when it does not say.
	RunState protect.Found
	// Fault, Satisfied and Refused are the states it reports: a fault, that
	// it needs no more energy, and that it refused the command in force.
	Fault, Satisfied, Refused bool
	// Device is the device's identity as it gives it, with how it reaches
	// the system.
	Device string
	// Identity is the identity the device reports of itself (for a charger
	// its vendor, model and serial number); empty until it has reported it.
	// A commissioning pass is for the device that earned it
	// (REQ-COMMISSIONING-VALIDITY-001.C2).
	Identity string
	// Link is when its current link was established, zero while it has
	// none; FailSafeArmed is the link establishment its device fail-safe was
	// last confirmed armed on, zero for none.
	Link, FailSafeArmed time.Time
	// LastReport is when it last reported; zero for never.
	LastReport time.Time
	// Conditions are the conditions its driver reports of it: that it cannot
	// be read, lacks a capability its declaration relies on, or has a device
	// fail-safe not confirmed armed in the configured time; none while it is
	// well (REQ-LINK-ESTABLISHMENT-001).
	Conditions []Condition
}

// ConditionKind is a kind of condition a driver reports of its load.
type ConditionKind string

// The conditions a driver reports.
const (
	// Unreadable: the load's state or own draw cannot be read, so no command
	// is sent to it (REQ-LINK-ESTABLISHMENT-001.C1). It ends when the first
	// reading of each arrives on its current link; a later stale draw is the
	// core's freshness rule, which holds the floor
	// (DEC-CHARGER-ADMISSION-AND-PAUSE).
	Unreadable ConditionKind = "unreadable"
	// MissingCapability: the device lacks a capability its declaration relies
	// on, so no command is sent to it (REQ-LINK-ESTABLISHMENT-001.C1). It
	// ends only with a new link establishment.
	MissingCapability ConditionKind = "missing-capability"
	// FailSafeUnconfirmed: the device fail-safe is not confirmed armed on the
	// current link once the configured time to confirm it has passed, so the
	// load is held at no more than its floor
	// (DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR).
	FailSafeUnconfirmed ConditionKind = "fail-safe-unconfirmed"
	// MissingValue: a value the load's device type reports besides its state
	// and own draw (its voltage, energy or progress) is absent, of the wrong
	// type, unmapped or out of range, so it is treated as missing. It ends
	// when a value that can be interpreted arrives
	// (REQ-DEVICE-PROFILE-001.C5).
	MissingValue ConditionKind = "missing-value"
)

// Condition is one condition a driver reports of its load. Cause is what the
// installer's log and commissioning say of it, naming what finds the fault; an
// alert is built from Words and Since alone, which are in the site's own terms
// (OBL-USABILITY-001.C1).
type Condition struct {
	Kind  ConditionKind
	Cause string
	// Words is what the person is told beyond the kind, with no name or stop:
	// what cannot be read (Unreadable), which of the load's readings is missing
	// (MissingValue), what the load cannot do (MissingCapability), or why its
	// fail-safe is unconfirmed, where a person can act on it
	// (FailSafeUnconfirmed). Empty says nothing more.
	Words string
	// Since is when the wait for the fail-safe began (FailSafeUnconfirmed).
	Since time.Time
}

// FailSafeConfirmed reports whether the load's device fail-safe is confirmed
// armed for its current link (REQ-LINK-ESTABLISHMENT-001).
func (r Report) FailSafeConfirmed() bool { return !r.Link.IsZero() && r.FailSafeArmed.Equal(r.Link) }

// Inputs are the decision core's inputs for a load with this report, on the
// site's grid reading and the standing policy's peak-import cap (zero for
// none), with no demand and no request.
func (r Report) Inputs(grid site.Reading, peakCapW float64) core.Inputs {
	return core.Inputs{
		Site:              site.Inputs{Grid: grid},
		PeakCapW:          peakCapW,
		LoadDraw:          r.Draw,
		Available:         r.Available,
		RunState:          r.RunState,
		Fault:             r.Fault,
		LastReport:        r.LastReport,
		Satisfied:         r.Satisfied,
		Refused:           r.Refused,
		FailSafeConfirmed: r.FailSafeConfirmed(),
		Link:              r.Link,
	}
}

// RealGridSource is a site source whose grid figure for control adds to the real
// site's grid reading (a simulated site on live measurements): it also gives the
// real reading apart, so the snapshot carries both
// (REQ-LIVE-SIMULATION-001.C1).
type RealGridSource interface {
	RealGrid() site.Reading
}

// SiteSource is where the load interface reads the site's measurements, the
// one source it was built with ([New]), so no path hands the gate a site
// reading of its own (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
type SiteSource interface {
	// Grid is the latest grid reading the source received, with the time it
	// arrived; the zero reading before the first.
	Grid() site.Reading
	// PV is the latest solar generation reading the source received, an
	// optional measurement surplus never depends on; the zero reading before
	// the first or where the site has none.
	PV() site.Reading
	// Draw is the latest reading of the named load's own draw the source
	// received, and whether the source reads it at all: it does only for a
	// load whose device does not report its own draw, and then that reading
	// is the load's draw.
	Draw(load string) (site.Reading, bool)
	// PeakCapW is the standing policy's peak-import cap in force, zero for
	// none.
	PeakCapW() float64
	// Battery is the latest reading of a declared site battery's power the
	// source received, positive while it discharges, and SoC of its state of
	// charge, in percent; each the zero reading before the first or where
	// none is bound.
	Battery() site.Reading
	SoC() site.Reading
	// BatteryThreshold is the standing policy's battery threshold in force,
	// unset for none.
	BatteryThreshold() site.Threshold
}

// Coverage judges, at each decision, whether a load has a commissioning pass
// that covers its current device and configuration
// (REQ-COMMISSIONING-VALIDITY-001). It is judged per decision on the load's
// report, because the device's identity arrives only after it connects, and
// until it does the load is uncovered. It gives the reason a load is not
// covered, in plain words.
type Coverage interface {
	Covers(load string, rep Report) (covered bool, why string)
}

// ProgressCoverage is a [Coverage] that also judges whether a load's reported
// progress is trusted: the load is covered by a pass whose progress check ran
// and reached its target, so its progress is known to move plausibly while it
// runs (REQ-NO-PROGRESS-001.C1, REQ-COMMISSIONING-CHECK-001.C9). A pass where a
// limit held the sweep back, and the check was skipped, is not trusted.
type ProgressCoverage interface {
	Coverage
	ProgressTrusted(load string, rep Report) bool
}

// Passes is a [Coverage] that covers each load it holds true for, whatever
// the load reports.
type Passes map[string]bool

// Covers is whether the load is held true.
func (p Passes) Covers(load string, _ Report) (bool, string) {
	if p[load] {
		return true, ""
	}
	return false, "it has no commissioning pass"
}

// Refresher is a driver whose repeating of the control it last sent its
// device, to keep the device's fail-safe from engaging, can be stopped. Only
// the commissioning check's handle reaches it ([Path.StopRefresh]).
type Refresher interface {
	// SetRefreshing turns the repeating off (false) or on (true); a command
	// of a different level is sent whichever it is.
	SetRefreshing(on bool)
}

// Resolver is a driver that observes, from its device's own reports, that it
// is to be commanded in a coarser step than configured
// (DEC-RUNTIME-RESOLUTION-FROM-WHAT-THE-DEVICE-REPORTS). It holds the one
// record of it, in amps.
type Resolver interface {
	// ObservedStepA is the step it is commanded in, zero for none.
	ObservedStepA() float64
	// SetObservedStepA restores a kept step, or clears it at zero.
	SetObservedStepA(float64)
}

// ObservedStepA is the named load's observed step in amps to keep across
// restarts, zero for none.
func (f *Interface) ObservedStepA(name string) float64 {
	i, ok := f.byKey[name]
	if !ok {
		return 0
	}
	if r, ok := f.drv[i].(Resolver); ok {
		return r.ObservedStepA()
	}
	return 0
}

// SetObservedStepA restores the named load's observed step, or clears it at
// zero.
func (f *Interface) SetObservedStepA(name string, a float64) {
	i, ok := f.byKey[name]
	if !ok {
		return
	}
	if r, ok := f.drv[i].(Resolver); ok {
		r.SetObservedStepA(a)
	}
}

// observedStep is the observed step of load i, in amps and in watts at the
// voltage cfg was built with; zero for none, and none for a load a
// commissioning check holds, so the check's own commands are never coarsened
// (DEC-RUNTIME-RESOLUTION-FROM-WHAT-THE-DEVICE-REPORTS).
func (f *Interface) observedStep(i int, cfg core.Config) (a, w float64) {
	r, ok := f.drv[i].(Resolver)
	if !ok || cfg.Kind != core.KindContinuous || f.checking[i].Load() {
		return 0, 0
	}
	a = r.ObservedStepA()
	if stepA := f.in().Load(i).StepA; stepA > 0 && a > 0 {
		return a, a / stepA * cfg.StepW()
	}
	return 0, 0
}

// coarsened is cfg with the lowest running level at the first whole observed
// step at or above the floor.
func coarsened(cfg core.Config, stepW float64) core.Config {
	if stepW > 0 {
		cfg.Load.FloorW = math.Ceil(cfg.Load.FloorW/stepW-1e-9) * stepW
	}
	return cfg
}

// Driver drives one load of the registry. It is bound to one load interface
// when that interface is built ([New]), through the [Binding] it embeds, and
// accepts only a command its own interface's gate passed
// ([Binding.AcceptsOn]), which it forwards to the device; it never originates a
// command above the load's floor. Send and Report never wait on the device:
// the driver queues the command and reports from its latest reading.
type Driver interface {
	Send(Passed) error
	Report() Report
	// Bound is the driver's binding, which it embeds ([Binding]).
	Bound() *Binding
}

// Binding binds a driver to the one load interface of its installation. A
// driver embeds it; only [New] binds it, to one load of that interface, so a
// driver accepts only what that interface's gate passed for its own load
// ([Binding.AcceptsOn]).
type Binding struct {
	mu   sync.Mutex
	to   *Interface
	load string
	// newest is the decision sequence of the newest command accepted for the
	// load: an older one is never accepted after it.
	newest uint64
}

// Bound is the binding itself, so a driver that embeds it is a [Driver].
func (b *Binding) Bound() *Binding { return b }

// ErrNotPassed is the error for a command the driver's own interface's gate
// did not pass for the driver's own load.
var ErrNotPassed = errors.New("the command did not pass this load's gate")

// ErrExpired is the error for a command whose deadline has passed by the
// clock of the interface that passed it: the decision it came from is older
// than the decision bound, so it is never sent or re-sent (OBL-SAFETY-001.C4).
var ErrExpired = errors.New("the command's decision is older than the decision bound")

// ErrStaleLink is the error for a command the gate judged against a link
// establishment that is no longer the load's current one: it is never sent,
// since the confirmation it was judged on does not hold for the link it would
// reach (DEC-CHARGER-ADMISSION-AND-PAUSE, REQ-LINK-ESTABLISHMENT-001.C2).
var ErrStaleLink = errors.New("the command was judged against an earlier link establishment of the load")

// ErrSuperseded is the error for a command older than the newest the driver
// has accepted for its load: a copy of an earlier command is never replayed
// after a later one, such as a cut (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
var ErrSuperseded = errors.New("a later command for the load has been accepted")

// AcceptsOn is the one judgement of whether a driver may deliver a passed
// command on a link of its load established at link
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE): nil only for a command the
// gate of the interface the driver is bound to passed for the driver's own
// load ([ErrNotPassed] otherwise), within its deadline by that interface's
// clock ([ErrExpired]), judged against that link ([ErrStaleLink], [Passed.Link])
// and no older than the newest command accepted for the load
// ([ErrSuperseded]). A command it accepts becomes the newest. A driver asks
// it each time it would send, re-sends included, against the link the send
// would go out on, and judges no part of it itself.
func (b *Binding) AcceptsOn(p Passed, link time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	to := b.to
	switch {
	case to == nil || p.by != to || p.load != b.load:
		return ErrNotPassed
	case to.clock.Now().After(p.deadline):
		return ErrExpired
	case !p.link.Equal(link):
		return ErrStaleLink
	case p.seq < b.newest:
		return ErrSuperseded
	}
	b.newest = p.seq
	return nil
}

// bind binds the driver to load name of f, refusing one already bound to an
// interface.
func (b *Binding) bind(f *Interface, name string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.to != nil {
		return false
	}
	b.to, b.load, b.newest = f, name, 0
	return true
}

func (b *Binding) unbind() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.to, b.load, b.newest = nil, "", 0
}

// Interface is the one load interface: the registry of loads, each with its
// driver, and the gate every command to them passes. It reads the loads; it
// passes commands only through a path's handle ([Path]).
type Interface struct {
	// cur is the configuration the gate judges by: its own copy, replaced only
	// by [Path.Replace] under the pass lock.
	cur atomic.Pointer[config.Installation]
	// shaped, set only by tests, turns each load's configuration into one of
	// another kind, until the configuration can describe one.
	shaped func(core.Config) core.Config
	clock  clock.Clock
	site   SiteSource
	names  []string
	byKey  map[string]int
	drv    []Driver

	// unreported are, by load, the states its declaration says it cannot
	// report (REQ-DEVICE-DECLARATION-001.C2).
	unreported []unreported

	mu   sync.Mutex // one pass at a time: every path's commands pass in turn
	gate []gateState
	// claimed is, for each load, whether a commissioning check holds it; under mu.
	claimed []bool
	// checking mirrors claimed, for readers that do not hold mu.
	checking []atomic.Bool
	// checked holds, for each load, the commands the commissioning handle
	// delivered since the control path last read the snapshot, and draining
	// whether a control path reads it at all (nothing is kept while none does);
	// both under mu.
	checked  [][]Checked
	draining bool

	// learned are, by load, the on draws the control loop has learned for
	// on/off loads, which the decision core and this gate both read the
	// load's configuration with ([core.Config.WithLearned]), so they judge
	// one set of levels (REQ-DISCRETE-ON-DRAW-001.C2).
	lmu     sync.Mutex
	learned []float64
}

// OnOffConfig is the on/off configuration of the named load as the installation
// gives it, with its configured hard limit (DEF-HARD-LIMIT), for a record
// judged before the first snapshot. Zero for a load it does not hold.
func (f *Interface) OnOffConfig(name string) onoff.Config {
	i, ok := f.byKey[name]
	if !ok {
		return onoff.Config{}
	}
	return f.in().CoreConfig(i, site.Reading{}, f.clock.Now()).OnOff
}

// SetLearned tells the interface the on draw learned for the named on/off
// load, zero for none. The configuration every later snapshot and pass gives
// for the load carries it ([core.Config.WithLearned]).
func (f *Interface) SetLearned(name string, w float64) {
	i, ok := f.byKey[name]
	if !ok {
		return
	}
	f.lmu.Lock()
	defer f.lmu.Unlock()
	if f.learned == nil {
		f.learned = make([]float64, len(f.names))
	}
	f.learned[i] = w
}

// coreConfig is the decision core's configuration for load i at now, with the
// on draw learned for it.
func (f *Interface) coreConfig(i int, reported site.Reading, now time.Time) core.Config {
	cfg := f.in().CoreConfig(i, reported, now)
	f.lmu.Lock()
	defer f.lmu.Unlock()
	if i < len(f.learned) {
		cfg = cfg.WithLearned(f.learned[i])
	}
	return cfg
}

// unreported are the relied-on states a load's declaration says it cannot
// report.
type unreported struct {
	runState, failSafe bool
}

// confirmed is the report with every state its declaration says it cannot
// report taken as unconfirmed, whatever its driver gives: its run state as
// unknown and its device fail-safe as not confirmed armed
// (REQ-DEVICE-DECLARATION-001.C2).
func (u unreported) confirmed(r Report) Report {
	if u.runState {
		r.RunState = protect.Unknown
	}
	if u.failSafe {
		r.FailSafeArmed = time.Time{}
	}
	return r
}

// Path is one path's handle on the gate: the only way to pass a command.
// A path is known by the handle it was given when the interface was built,
// never by what it declares (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
type Path struct {
	*Interface
	// commissioning is whether it is the commissioning check's handle, the
	// one exempt from the commissioning hold.
	commissioning bool
}

// Paths are the handles of the one load interface, one per path; the wiring
// hands each path only its own.
type Paths struct {
	// Control is the control mode's.
	Control *Path
	// Commissioning is the commissioning check's, which runs before a
	// commissioning pass exists.
	Commissioning *Path
}

// New is the one load interface for an installation configuration the
// validate command accepted ([config.Installation.Accepted]), with a driver
// for each of its loads by name, each bound to it, clk the one clock the gate
// judges by and src the one source of the site's measurements it reads. A
// configuration the validate command refused gives no
// installation, and one built by hand is not accepted, so neither builds an
// interface or commands a load; a driver already bound to an interface is
// refused, so an installation has one interface.
func New(inst *config.Installation, clk clock.Clock, src SiteSource, drivers map[string]Driver) (Paths, error) {
	if !inst.Accepted() {
		return Paths{}, errors.New("no installation configuration the validate command accepted, so no load can be commanded")
	}
	if clk == nil {
		return Paths{}, errors.New("no clock for the gate to judge by")
	}
	if src == nil {
		return Paths{}, errors.New("no source of the site's measurements for the gate to read")
	}
	// The gate keeps its own copy of the configuration, so nothing its caller
	// holds afterwards changes what it judges by
	// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
	inst = inst.Clone()
	f := &Interface{clock: clk, site: src, byKey: map[string]int{}}
	f.cur.Store(inst)
	for i, l := range inst.Loads() {
		d, ok := drivers[l.Name]
		if !ok || d == nil {
			return Paths{}, fmt.Errorf("load %s has no driver", l.Name)
		}
		f.byKey[l.Name] = i
		f.names = append(f.names, l.Name)
		f.drv = append(f.drv, d)
		f.unreported = append(f.unreported, unreported{runState: !l.Declaration.Reports("run state"),
			failSafe: !l.Declaration.Reports("fail-safe armed")})
	}
	for name := range drivers {
		if _, ok := f.byKey[name]; !ok {
			return Paths{}, fmt.Errorf("a driver is given for %s, which the configuration does not describe", name)
		}
	}
	for i, d := range f.drv {
		if !d.Bound().bind(f, f.names[i]) {
			for _, b := range f.drv[:i] {
				b.Bound().unbind()
			}
			return Paths{}, fmt.Errorf("the driver of load %s is already bound to a load interface", f.names[i])
		}
	}
	f.gate = make([]gateState, len(f.drv))
	f.claimed = make([]bool, len(f.drv))
	f.checking = make([]atomic.Bool, len(f.drv))
	f.checked = make([][]Checked, len(f.drv))
	return Paths{Control: &Path{Interface: f}, Commissioning: &Path{Interface: f, commissioning: true}}, nil
}

// ErrNotCommissioning is the error for a handle other than the commissioning
// check's reaching for what only it may.
var ErrNotCommissioning = errors.New("only the commissioning check may stop a load's control being refreshed")

// ErrNotRefreshable is the error for a load whose driver cannot stop
// refreshing its device's control.
var ErrNotRefreshable = errors.New("the load's driver cannot stop refreshing the device's control")

// StopRefresh stops (stop true) or resumes the refreshing of the control last
// sent to the named load's device, so the commissioning check can observe the
// device's own fail-safe engage (DEC-DEVICES-OWN-THEIR-FAIL-SAFE). It is
// reachable only through the commissioning handle: the control path cannot
// stop a refresh.
func (h *Path) StopRefresh(name string, stop bool) error {
	if !h.commissioning {
		return ErrNotCommissioning
	}
	i, ok := h.byKey[name]
	if !ok {
		return fmt.Errorf("no load %s", name)
	}
	r, ok := h.drv[i].(Refresher)
	if !ok {
		return ErrNotRefreshable
	}
	r.SetRefreshing(!stop)
	return nil
}

// Entry is the configuration entry of the named load, as the gate holds it.
func (f *Interface) Entry(name string) (config.Load, bool) {
	i, ok := f.byKey[name]
	if !ok {
		return config.Load{}, false
	}
	return f.in().Load(i), true
}

// Fingerprint is the digest of the configuration, and the profiles it names,
// the interface was built on, credentials blanked.
func (f *Interface) Fingerprint() string { return f.in().Fingerprint() }

// CommandCeiling is the most the named load can be commanded, in the unit it is
// commanded in, before rounding down to a whole step.
func (f *Interface) CommandCeiling(name string) (float64, bool) {
	i, ok := f.byKey[name]
	if !ok {
		return 0, false
	}
	return f.in().CommandCeiling(i), true
}

// RefusalOf is why the configuration's strict validation would refuse the
// named load's entry were edit applied to it, or "" where it would pass.
func (f *Interface) RefusalOf(name string, edit func(*config.Load)) string {
	i, ok := f.byKey[name]
	if !ok {
		return "the load is not in the configuration"
	}
	return f.in().RefusalOf(i, edit)
}

// Tuning is the configured control tuning the gate judges by.
func (f *Interface) Tuning() config.Tuning { return f.in().Tuning() }

// Clock is the clock the interface judges by.
func (f *Interface) Clock() clock.Clock { return f.clock }

// Names are the loads in the configuration's order.
func (f *Interface) Names() []string { return append([]string(nil), f.names...) }

// Snapshot is every load's report and the site's measurements read once for
// one decision, with the time of the interface's clock it was read at. The
// decision core and the gate judge the same snapshot, so they never decide on
// different data, and only the interface makes one, from the loads and the
// site source it was built with: a path cannot hand the gate reports, a site
// reading or a time of its own (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
type Snapshot struct {
	by       *Interface
	at       time.Time
	reps     []Report
	grid, pv site.Reading
	// realGrid is the real site's grid reading apart from the grid figure
	// control decides on: the same reading where the source adds nothing to it.
	realGrid site.Reading
	peakCapW float64
	// battery and soc are a declared battery's power and state of charge,
	// and threshold the standing policy's battery threshold.
	battery, soc site.Reading
	threshold    site.Threshold
	// checked is, for each load, the commands the commissioning check
	// delivered since the control path last read a snapshot, up to this one's
	// time ([Path.Snapshot]).
	checked [][]Checked
	// sent is, for each load, the level its driver had last accepted, in watts,
	// when the snapshot was read.
	sent []float64
	// room is each load's room under the site's hard limit.
	room  []core.Room
	count SiteCount
	// stepA and stepW are each load's observed step in amps and in watts,
	// zero for none.
	stepA, stepW []float64
}

// Checked is a command the commissioning check's handle delivered to a load,
// with the time it was sent, as the gate passed it: the command in force the
// control path has not yet seen
// (REQ-NO-OVERSTATED-SURPLUS-001.C2, DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM).
type Checked struct {
	Command Command
	At      time.Time
}

// Snapshot is the interface's snapshot ([Interface.Snapshot]); read through the
// control path it also carries, and clears from the gate, each command the
// commissioning check delivered since the control path last read one, so the
// control path folds every one into the load's held state exactly once. The
// commissioning handle's own reads take nothing.
func (h *Path) Snapshot() Snapshot {
	s := h.Interface.Snapshot()
	if h.commissioning {
		return s
	}
	f := h.Interface
	f.mu.Lock()
	defer f.mu.Unlock()
	f.draining = true
	for i := range f.checked {
		n := 0
		for n < len(f.checked[i]) && !f.checked[i][n].At.After(s.at) {
			n++
		}
		if n == 0 {
			continue
		}
		if s.checked == nil {
			s.checked = make([][]Checked, len(f.checked))
		}
		s.checked[i] = append([]Checked(nil), f.checked[i][:n]...)
		f.checked[i] = append([]Checked(nil), f.checked[i][n:]...)
	}
	return s
}

// SentW is the level the named load's driver last accepted, on whichever path,
// in watts as it was converted: what was sent to the load up to this snapshot
// (DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE).
func (s Snapshot) SentW(name string) float64 {
	if s.by == nil {
		return 0
	}
	i, ok := s.by.byKey[name]
	if !ok {
		return 0
	}
	return s.sent[i]
}

// Checked is the commands the commissioning check delivered to the named load
// before the snapshot's time that the control path has not read before, in the
// order sent.
func (s Snapshot) Checked(name string) []Checked {
	if s.by == nil || s.checked == nil {
		return nil
	}
	i, ok := s.by.byKey[name]
	if !ok {
		return nil
	}
	return s.checked[i]
}

// Snapshot reads every load's report and the site's measurements once, at the
// time of the interface's clock, taken after them so the snapshot is never
// older than what it holds: a measurement that arrives while it is read is
// fresh at its time, never stale for having been received after it
// (REQ-FRESHNESS-001). A state a load's declaration says it cannot
// report is taken as unconfirmed, whatever its driver gives
// (REQ-DEVICE-DECLARATION-001.C2).
func (f *Interface) Snapshot() Snapshot {
	s := Snapshot{by: f, reps: make([]Report, len(f.drv)), stepA: make([]float64, len(f.drv)), stepW: make([]float64, len(f.drv))}
	for i, d := range f.drv {
		s.reps[i] = f.unreported[i].confirmed(d.Report())
	}
	s.grid, s.pv, s.peakCapW = f.site.Grid(), f.site.PV(), f.site.PeakCapW()
	s.realGrid = s.grid
	if rg, ok := f.site.(RealGridSource); ok {
		s.realGrid = rg.RealGrid()
	}
	s.battery, s.soc, s.threshold = f.site.Battery(), f.site.SoC(), f.site.BatteryThreshold()
	// A load whose device does not report its own draw has it read from the
	// broker by the site source, and that reading is its draw.
	for i, n := range f.names {
		if r, ok := f.site.Draw(n); ok {
			s.reps[i].Draw = r
		}
	}
	f.mu.Lock()
	for _, st := range f.gate {
		s.sent = append(s.sent, st.sentW)
	}
	f.mu.Unlock()
	s.at = f.clock.Now()
	for i := range f.drv {
		s.stepA[i], s.stepW[i] = f.observedStep(i, f.coreConfig(i, s.reps[i].Voltage, s.at))
	}
	s.room, s.count = f.siteRooms(s)
	return s
}

// SiteCount is the site's hard limit and the named load's count against it on
// the snapshot, both in amps, and the amps a watt of it draws.
func (s Snapshot) SiteCount(name string) (limitA, countA, ampsPerW float64) {
	i, ok := s.by.byKey[name]
	if !ok || i >= len(s.count.CountA) {
		return 0, 0, 0
	}
	return s.count.LimitA, s.count.CountA[i], s.count.AmpsPerW[i]
}

// Inputs are the decision core's inputs for the named load on the snapshot:
// its report and the site's measurements as the snapshot read them.
func (s Snapshot) Inputs(name string) core.Inputs {
	r, _ := s.Report(name)
	in := s.inputs(r)
	if s.by != nil {
		if i, ok := s.by.byKey[name]; ok {
			in.SiteRoom = s.room[i]
			in.Observed.StepW = s.stepW[i]
		}
	}
	return in
}

// inputs are the decision core's inputs for a load with report r on the
// snapshot's site measurements.
func (s Snapshot) inputs(r Report) core.Inputs {
	in := r.Inputs(s.grid, s.peakCapW)
	in.Site.PV, in.Site.Battery, in.Site.SoC = s.pv, s.battery, s.soc
	in.BatteryThreshold = s.threshold
	return in
}

// BatteryThreshold is the battery's own entry in the standing policy's priority
// list as the snapshot read it.
func (s Snapshot) BatteryThreshold() site.Threshold { return s.threshold }

// Time is when the snapshot was read, by the interface's clock: the decision's
// time.
func (s Snapshot) Time() time.Time { return s.at }

// Site is the site's measurements as the snapshot read them from the source:
// the real grid reading, solar generation and a declared battery's power and
// state of charge.
func (s Snapshot) Site() site.Inputs {
	return site.Inputs{Grid: s.realGrid, PV: s.pv, Battery: s.battery, SoC: s.soc}
}

// Report is the named load's report in the snapshot.
func (s Snapshot) Report(name string) (Report, bool) {
	if s.by == nil {
		return Report{}, false
	}
	i, ok := s.by.byKey[name]
	if !ok {
		return Report{}, false
	}
	return s.reps[i], true
}

// Config is the decision core's configuration for the named load at the
// snapshot's time, at the voltage its report in the snapshot gives.
func (s Snapshot) Config(name string) core.Config {
	i := s.by.byKey[name]
	return coarsened(s.by.coreConfig(i, s.reps[i].Voltage, s.at), s.stepW[i])
}

// StandingDemands is the named load's standing demands and scheduled forced
// runs from the standing policy the installation starts from; none for a load
// with none (REQ-DEMAND-WINDOWS-001).
func (f *Interface) StandingDemands(load string) []demand.Entry {
	return f.in().Policy().DemandsOf(load)
}

// Zone is the site's local time zone.
func (f *Interface) Zone() *time.Location { return f.in().Site().Zone }

// DecisionBound is the configured decision bound the gate's deadlines are
// reckoned by; the control loop takes it from here, so its age check, its
// stall and its timers use the same value (REQ-DECISION-TIMING-001,
// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
func (f *Interface) DecisionBound() time.Duration { return f.in().Tuning().DecisionBound }

// ErrUnderCommissioning is the error for a claim of a load a check already
// holds.
var ErrUnderCommissioning = errors.New("the load is already under a commissioning check")

// Claim holds the named load for a commissioning check: from then the gate
// passes the control path nothing for it, and only this handle commands it,
// within the same limits as any command, until the returned release is called
// (DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM). It is reachable only
// through the commissioning handle, and a load already held is refused
// ([ErrUnderCommissioning]). The release is safe to call more than once.
func (h *Path) Claim(name string) (func(), error) {
	if !h.commissioning {
		return nil, ErrNotCommissioning
	}
	f := h.Interface
	f.mu.Lock()
	defer f.mu.Unlock()
	i, ok := f.byKey[name]
	if !ok {
		return nil, fmt.Errorf("no load %s", name)
	}
	if f.claimed[i] {
		return nil, ErrUnderCommissioning
	}
	f.claimed[i] = true
	f.checking[i].Store(true)
	var once sync.Once
	return func() {
		once.Do(func() {
			f.mu.Lock()
			f.claimed[i] = false
			f.checking[i].Store(false)
			f.mu.Unlock()
		})
	}, nil
}

// Claimed reports whether a commissioning check holds the named load.
func (f *Interface) Claimed(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	i, ok := f.byKey[name]
	return ok && f.claimed[i]
}

// in is the configuration the gate judges by now.
func (f *Interface) in() *config.Installation { return f.cur.Load() }

// ErrNotSameLoads is the error for a replacement configuration that does not
// describe the same loads, in the same order, as the one in force.
var ErrNotSameLoads = errors.New("the replacement configuration does not describe the same set of loads")

// Reconfigurer is a driver that copied a value of its load's entry which an
// adopted proposal can change; it is told the new entry.
type Reconfigurer interface {
	Reconfigure(config.Load)
}

// Replace puts a configuration in force: the gate takes its own copy and
// judges every later pass by it, and each driver that copied a value of its
// entry is told the new entry. It is reachable only through the
// commissioning handle and only for the same set of loads, and it waits for a
// pass in progress, so no pass is judged by half of each
// (DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH,
// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
func (h *Path) Replace(inst *config.Installation) error {
	if !h.commissioning {
		return ErrNotCommissioning
	}
	if !inst.Accepted() {
		return errors.New("no installation configuration the validate command accepted")
	}
	f := h.Interface
	ls := inst.Loads()
	if len(ls) != len(f.names) {
		return ErrNotSameLoads
	}
	for i, l := range ls {
		if l.Name != f.names[i] {
			return ErrNotSameLoads
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cur.Store(inst.Clone())
	for i, d := range f.drv {
		if r, ok := d.(Reconfigurer); ok {
			r.Reconfigure(ls[i])
		}
	}
	return nil
}
