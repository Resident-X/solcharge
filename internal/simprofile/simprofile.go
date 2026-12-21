// Package simprofile is the simulated device of a load that selects a device
// profile: any valid profile drives one, so a device type described by a
// profile can be exercised without hardware and without code of its own
// (REQ-DEVICE-SIMULATOR-001.C3). It publishes the values the profile says it
// publishes, on the profile's own topics and in its own payloads, and takes the
// commands and the fail-safe refresh the profile says are sent to it, on the
// injected clock. Its draw is counted in the one simulated site
// ([simsite.Site.Register], DEC-ONE-SIMULATED-SITE).
//
// It is reached in-process, through the profile adapter's own receive, attach
// and connected seam, never on the site's broker, so it cannot command a real
// device by construction (DEC-PROFILE-SIMULATOR-REACHED-IN-PROCESS). Each device
// can be set to every deviation the safety and commissioning criteria guard
// against (REQ-DEVICE-SIMULATOR-001.C2, DEC-SIMULATORS-SPEAK-DEVICE-INTERFACE).
package simprofile

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Resident-X/solcharge/internal/binding"
	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// Link is the profile adapter's seam: it takes the messages the devices publish
// and is told each time the link is connected again.
type Link interface {
	Receive(m broker.Message)
	Connected()
}

// Fleet is the simulated devices of the profile loads of an installation. It
// stands in for the broker between them and the adapter, which publishes to it
// as to its broker link ([profiledev.Publisher]).
type Fleet struct {
	clk   clock.Clock
	link  Link
	devs  map[string]*Device
	order []string
	// owner is the device and role each command or refresh topic belongs to.
	owner map[string][]route

	mu  sync.Mutex
	cut bool
}

type route struct {
	d    *Device
	role string
}

// Start makes a simulated device for each load of inst that selects a profile,
// registers each with the simulated site and starts their reports on clk. It
// reports nothing until [Fleet.Connect].
func Start(inst *config.Installation, clk clock.Clock, s *simsite.Site, link Link) *Fleet {
	f := &Fleet{clk: clk, link: link, devs: map[string]*Device{}, owner: map[string][]route{}}
	every := inst.Tuning().ReportInterval
	for _, l := range inst.Loads() {
		if l.Profile == "" {
			continue
		}
		d := newDevice(f, l, clk, every)
		f.devs[l.Name] = d
		f.order = append(f.order, l.Name)
		for _, role := range []string{"command", "fail_safe_refresh"} {
			if r, ok := l.Roles[role]; ok {
				f.owner[r.Topic] = append(f.owner[r.Topic], route{d, role})
			}
		}
		if s != nil {
			s.Register(d)
		}
	}
	return f
}

// Names are the names of the loads simulated, in configuration order.
func (f *Fleet) Names() []string { return append([]string(nil), f.order...) }

// Device is the simulated device of the named load, nil where there is none.
func (f *Fleet) Device(name string) *Device { return f.devs[name] }

// Connect connects the link: the adapter begins a new establishment of every
// load and each device begins to report.
func (f *Fleet) Connect() {
	f.link.Connected()
	for _, n := range f.order {
		f.devs[n].begin()
	}
}

// Close stops every device's reports.
func (f *Fleet) Close() {
	for _, d := range f.devs {
		d.stop()
	}
}

// Cut cuts the exchange between the adapter and the devices: nothing reaches
// either side while it is cut, as when a broker link is lost.
func (f *Fleet) Cut() {
	f.mu.Lock()
	f.cut = true
	f.mu.Unlock()
}

// Restore ends the cut and tells the adapter its link is connected again, which
// begins a new establishment as a real broker reconnection does.
func (f *Fleet) Restore() {
	f.mu.Lock()
	f.cut = false
	f.mu.Unlock()
	f.link.Connected()
}

func (f *Fleet) isCut() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cut
}

// deliver gives the adapter a message a device published, unless the exchange
// is cut.
func (f *Fleet) deliver(m broker.Message) {
	if !f.isCut() {
		f.link.Receive(m)
	}
}

// Publish takes one message the adapter publishes: a command or a fail-safe
// refresh, for the device whose topic it is. It fails while the exchange is
// cut, as a broker link that is not connected does.
func (f *Fleet) Publish(topic string, payload []byte, _ bool, _ time.Duration) error {
	if f.isCut() {
		return broker.ErrNotConnected
	}
	for _, r := range f.owner[topic] {
		r.d.take(r.role, payload)
	}
	return nil
}

// deviation is the set of ways a device is set to misbehave.
type deviation struct {
	refuse      bool          // commands are ignored
	slow        time.Duration // extra delay before a command is followed
	ignoreSafe  bool          // the fail-safe never engages
	safeDelay   time.Duration // extra delay before the fail-safe engages
	neverArmed  bool          // the fail-safe is never reported armed
	noArmed     bool          // nothing is published on the fail-safe role
	silent      bool          // nothing is reported
	faulted     bool
	unavailable bool
	coarse      float64 // a coarser resolution than declared, in the command unit
	siteShare   float64 // the share of its draw the site meter sees (1 where unset)
	energyShare float64 // the share of its energy it counts (1 where unset)
	stateFlip   bool    // the run state reported is the opposite of the draw's
	satisfied   bool    // it has all it needs: it draws nothing, ignores commands and reports so
	garble      map[string]bool
	implausible map[string]bool
	progress    float64 // factor on the rate of progress (1 where unset)
	progressSet bool
}

// Device is the simulated device of one load.
type Device struct {
	f     *Fleet
	clk   clock.Clock
	l     config.Load
	every time.Duration
	id    string

	mu sync.Mutex
	dv deviation
	// commands are the payloads of the commands the device was given, taken
	// or not.
	commands []string
	// targetW is the draw the device is commanded to in watts, prevW the draw
	// it had before, and at when the command takes effect.
	targetW, prevW float64
	at             time.Time
	// lastKeep is when the device last had its control refreshed; engaged
	// whether its fail-safe has taken over, and refreshed whether it has ever
	// been refreshed.
	lastKeep  time.Time
	engaged   bool
	refreshed bool
	accrued   time.Time
	energyWh  float64
	progress  float64
	timer     clock.Timer
	closed    bool
}

func newDevice(f *Fleet, l config.Load, clk clock.Clock, every time.Duration) *Device {
	d := &Device{f: f, clk: clk, l: l, every: every, id: "SIM-" + strings.ToUpper(strings.NewReplacer(" ", "-", "_", "-").Replace(l.Name)),
		dv: deviation{garble: map[string]bool{}, implausible: map[string]bool{}}, accrued: clk.Now(), at: clk.Now(), lastKeep: clk.Now()}
	if l.Declaration.ProgressUnit == "percent" {
		d.progress = 20
	}
	return d
}

// ---- the device's own behaviour

func (d *Device) discrete() bool { return d.l.Declaration.Shape == device.Discrete }

// toW is a level in the command unit in watts.
func (d *Device) toW(level float64) float64 {
	if d.l.Declaration.Unit == device.Amps {
		return level * d.l.Variant.NominalV
	}
	return level
}

// failSafeW is the draw under the device fail-safe: off for an on/off device,
// no more than the declared level for a continuous one.
func (d *Device) failSafeW(now time.Time) float64 {
	if d.discrete() {
		return 0
	}
	return math.Min(d.drawAt(now), d.toW(d.l.Declaration.FailSafe.MaxLevel))
}

// drawAt is the draw at t, as commanded: the earlier draw until the command
// takes effect.
func (d *Device) drawAt(t time.Time) float64 {
	if d.dv.faulted || d.dv.unavailable {
		return 0
	}
	if t.Before(d.at) {
		return d.prevW
	}
	return d.targetW
}

// settleLocked lets the fail-safe take over where the device has not been
// refreshed for the fail-safe time.
func (d *Device) settleLocked(now time.Time) {
	if d.engaged || d.dv.ignoreSafe || d.l.FailSafeAfter <= 0 {
		return
	}
	lapse := d.lastKeep.Add(d.l.FailSafeAfter + d.dv.safeDelay)
	if now.Before(lapse) {
		return
	}
	d.accrueLocked(lapse)
	d.prevW, d.targetW, d.at, d.engaged = d.drawAt(lapse), d.failSafeW(lapse), lapse, true
}

// accrueLocked counts the energy and the progress up to now.
func (d *Device) accrueLocked(now time.Time) {
	for d.accrued.Before(now) {
		to := now
		if d.accrued.Before(d.at) && d.at.Before(now) {
			to = d.at
		}
		w := d.drawAt(d.accrued)
		h := to.Sub(d.accrued).Hours()
		share := 1.0
		if d.dv.energyShare != 0 {
			share = d.dv.energyShare
		}
		d.energyWh += w * h * share
		if w > 0 {
			d.progress += d.progressRate() * h
		}
		if d.l.Declaration.ProgressUnit == "percent" {
			d.progress = math.Min(d.progress, 100)
		}
		d.accrued = to
	}
}

// progressRate is the progress per hour while the device runs: the middle of
// the configured plausible range, scaled by a deviation.
func (d *Device) progressRate() float64 {
	f := 1.0
	if d.dv.progressSet {
		f = d.dv.progress
	}
	return (d.l.ProgressMinPerHour + d.l.ProgressMaxPerHour) / 2 * f
}

// DrawW is the draw the site meter counts now ([simsite.Device]).
func (d *Device) DrawW(now time.Time) float64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.settleLocked(now)
	w := d.drawAt(now)
	if d.dv.siteShare != 0 {
		w *= d.dv.siteShare
	}
	return w
}

// take reads a command or a fail-safe refresh the adapter published.
func (d *Device) take(role string, payload []byte) {
	now := d.clk.Now()
	var out []broker.Message
	d.mu.Lock()
	d.settleLocked(now)
	switch role {
	case "fail_safe_refresh":
		d.keepLocked(now)
		d.refreshed = true
		// Answered at once only by an armed report: a device that answers a
		// refresh with not armed would be refreshed again at once, without end.
		if d.meaningLocked("fail_safe_armed") == "armed" {
			out = append(out, d.stateLocked("fail_safe_armed")...)
		}
	case "command":
		d.commands = append(d.commands, string(payload))
		if d.dv.refuse || d.dv.satisfied {
			d.mu.Unlock()
			return
		}
		if w, ok := d.parseCommand(payload, now); ok {
			wasEngaged := d.engaged
			d.keepLocked(now)
			// A command for the draw already commanded changes nothing, so
			// repeating it never delays it.
			if w != d.targetW || wasEngaged {
				d.accrueLocked(now)
				d.prevW = d.drawAt(now)
				d.targetW, d.at = w, now.Add(d.l.ResponseTime/2+d.dv.slow)
			}
		}
	}
	d.mu.Unlock()
	for _, m := range out {
		d.f.deliver(m)
	}
}

// keepLocked notes the control refreshed: a fail-safe that had taken over
// releases.
func (d *Device) keepLocked(now time.Time) {
	d.lastKeep = now
	d.engaged = false
}

// parseCommand is the draw a command asks for, in watts, as the profile says
// the command is sent.
func (d *Device) parseCommand(payload []byte, now time.Time) (float64, bool) {
	r := d.l.Roles["command"]
	if d.discrete() {
		v, ok := binding.Text(r.Field, payload)
		switch {
		case !ok:
			return 0, false
		case v == r.OnPayload:
			return d.toW(d.l.Declaration.Max), true
		case v == r.OffPayload:
			return 0, true
		}
		return 0, false
	}
	scale := r.Scale
	if scale == 0 {
		scale = 1
	}
	rd := binding.Read(config.Binding{Field: r.Field, Scale: scale}, payload, now, false)
	if math.IsNaN(rd.Value) {
		return 0, false
	}
	level := rd.Value
	step := d.l.Declaration.Resolution
	if d.dv.coarse > step {
		step = d.dv.coarse
	}
	if step > 0 {
		level = math.Floor(level/step+1e-9) * step
	}
	level = math.Min(level, d.l.Declaration.Max)
	if level < d.l.Declaration.Min {
		return 0, true
	}
	return d.toW(level), true
}

// ---- reports

// begin starts the device's reports: the first now, then each interval.
func (d *Device) begin() {
	d.mu.Lock()
	if d.timer != nil || d.closed {
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()
	d.tick()
}

func (d *Device) tick() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.timer = d.clk.AfterFunc(d.every, d.tick)
	now := d.clk.Now()
	d.settleLocked(now)
	d.accrueLocked(now)
	msgs := d.reportLocked()
	d.mu.Unlock()
	for _, m := range msgs {
		d.f.deliver(m)
	}
}

func (d *Device) stop() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	if d.timer != nil {
		d.timer.Stop()
	}
}

// reportLocked is every value the profile says the device publishes, in the
// order a device reports them: its states before its measurements.
func (d *Device) reportLocked() []broker.Message {
	if d.dv.silent {
		return nil
	}
	var out []broker.Message
	for _, role := range []string{"availability", "fault", "fail_safe_armed", "run_state", "satisfied"} {
		out = append(out, d.stateLocked(role)...)
	}
	for _, role := range []string{"draw", "voltage", "energy", "progress", "identity"} {
		out = append(out, d.measureLocked(role)...)
	}
	return out
}

// meaningLocked is the meaning the device's state role has now.
func (d *Device) meaningLocked(role string) string {
	now := d.clk.Now()
	switch role {
	case "availability":
		if d.dv.unavailable {
			return "unavailable"
		}
		return "available"
	case "fault":
		if d.dv.faulted {
			return "faulted"
		}
		return "ok"
	case "satisfied":
		if d.dv.satisfied {
			return "satisfied"
		}
		return "in-need"
	case "fail_safe_armed":
		_, needs := d.l.Roles["fail_safe_refresh"]
		if d.dv.neverArmed || needs && !d.refreshed {
			return "not-armed"
		}
		return "armed"
	}
	running := d.drawAt(now) > 0
	if d.dv.stateFlip {
		running = !running
	}
	if running {
		return "running"
	}
	return "stopped"
}

// stateLocked is the message of a state role, none where the profile has no
// such role.
func (d *Device) stateLocked(role string) []broker.Message {
	r, ok := d.l.Roles[role]
	if !ok || d.dv.silent || role == "fail_safe_armed" && d.dv.noArmed {
		return nil
	}
	if d.dv.garble[role] {
		return []broker.Message{{Topic: r.Topic, Payload: []byte("?")}}
	}
	if _, needs := d.l.Roles["fail_safe_refresh"]; role == "fail_safe_armed" && needs && !d.refreshed && !d.dv.neverArmed {
		// A device reports itself armed once it has been refreshed; a report of
		// not armed would begin a new establishment of the link.
		return nil
	}
	meaning := d.meaningLocked(role)
	var raws []string
	for raw, m := range r.States {
		if m == meaning {
			raws = append(raws, raw)
		}
	}
	if len(raws) == 0 {
		return nil
	}
	sort.Strings(raws)
	return []broker.Message{{Topic: r.Topic, Payload: encode(r.Field, strconv.Quote(raws[0]))}}
}

// measureLocked is the message of a measurement role (or the identity), none
// where the profile has no such role.
func (d *Device) measureLocked(role string) []broker.Message {
	r, ok := d.l.Roles[role]
	if !ok {
		return nil
	}
	now := d.clk.Now()
	if d.dv.garble[role] {
		return []broker.Message{{Topic: r.Topic, Payload: []byte("not a value")}}
	}
	scale := r.Scale
	if scale == 0 {
		scale = 1
	}
	var v float64
	switch role {
	case "identity":
		return []broker.Message{{Topic: r.Topic, Payload: encode(r.Field, strconv.Quote(d.id))}}
	case "draw":
		v = d.drawAt(now)
		if d.dv.implausible[role] {
			v = d.l.Draw.MaxW*2 + 1000
		}
		if r.Unit == "kW" {
			v /= 1000
		}
	case "voltage":
		v = d.l.Variant.NominalV
		if d.dv.implausible[role] {
			v = d.l.Variant.MaxV * 2
		}
	case "energy":
		v = d.energyWh
		if r.Unit == "kWh" {
			v /= 1000
		}
	case "progress":
		v = math.Floor(d.progress)
	}
	return []broker.Message{{Topic: r.Topic, Payload: encode(r.Field, strconv.FormatFloat(v/scale, 'f', -1, 64))}}
}

// encode is a payload that carries the JSON value at field, a dotted path into
// nested objects, or the value itself for no field.
func encode(field, value string) []byte {
	if field == "" {
		return []byte(strings.Trim(value, `"`))
	}
	parts := strings.Split(field, ".")
	out := value
	for i := len(parts) - 1; i >= 0; i-- {
		out = fmt.Sprintf("{%q:%s}", parts[i], out)
	}
	if !json.Valid([]byte(out)) {
		return []byte(value)
	}
	return []byte(out)
}

// ---- the household's and the maintainer's controls

// With applies a deviation under the device's lock.
func (d *Device) with(f func(dv *deviation)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.accrueLocked(d.clk.Now())
	f(&d.dv)
}

// RefuseCommands makes the device ignore every command it is given.
func (d *Device) RefuseCommands(on bool) { d.with(func(v *deviation) { v.refuse = on }) }

// SetSlowResponse makes the device follow a command extra later than its
// declared response time allows for.
func (d *Device) SetSlowResponse(extra time.Duration) { d.with(func(v *deviation) { v.slow = extra }) }

// SetCoarserResolution makes the device apply commands in whole steps of step,
// in the command unit, coarser than it declares.
func (d *Device) SetCoarserResolution(step float64) { d.with(func(v *deviation) { v.coarse = step }) }

// IgnoreFailSafe makes the device's fail-safe never engage.
func (d *Device) IgnoreFailSafe(on bool) { d.with(func(v *deviation) { v.ignoreSafe = on }) }

// SetFailSafeDelay makes the device's fail-safe engage extra later than it
// declares.
func (d *Device) SetFailSafeDelay(extra time.Duration) {
	d.with(func(v *deviation) { v.safeDelay = extra })
}

// NeverArmed makes the device never report its fail-safe armed.
func (d *Device) NeverArmed(on bool) { d.with(func(v *deviation) { v.neverArmed = on }) }

// WithholdArmed makes the device publish nothing on its fail-safe role, while
// everything else is reported: a device that never says whether it is armed.
func (d *Device) WithholdArmed(on bool) { d.with(func(v *deviation) { v.noArmed = on }) }

// Silence makes the device report nothing, while its link stays up.
func (d *Device) Silence(on bool) { d.with(func(v *deviation) { v.silent = on }) }

// SetFault makes the device report a fault, and stop.
func (d *Device) SetFault(on bool) { d.with(func(v *deviation) { v.faulted = on }) }

// SetUnavailable makes the device report itself unavailable, and stop.
func (d *Device) SetUnavailable(on bool) { d.with(func(v *deviation) { v.unavailable = on }) }

// SetDrawAtSite makes the site meter see only share of the device's draw.
func (d *Device) SetDrawAtSite(share float64) { d.with(func(v *deviation) { v.siteShare = share }) }

// SetEnergyCounted makes the device count only share of the energy it draws.
func (d *Device) SetEnergyCounted(share float64) {
	d.with(func(v *deviation) { v.energyShare = share })
}

// FlipRunState makes the run state the device reports disagree with its draw.
func (d *Device) FlipRunState(on bool) { d.with(func(v *deviation) { v.stateFlip = on }) }

// Garble makes the device publish a value for role that cannot be interpreted.
func (d *Device) Garble(role string, on bool) { d.with(func(v *deviation) { v.garble[role] = on }) }

// SetImplausible makes the device publish an implausible value for role (its
// draw or voltage); an implausible progress is [Device.SetProgressRate].
func (d *Device) SetImplausible(role string, on bool) {
	d.with(func(v *deviation) { v.implausible[role] = on })
}

// SetProgressRate scales the rate the device's progress moves at: zero for
// none, above one for faster than plausible, below zero for the wrong way.
func (d *Device) SetProgressRate(factor float64) {
	d.with(func(v *deviation) { v.progress, v.progressSet = factor, true })
}

// ChangeByItself makes the device change what it draws with no command, as a
// device that starts or stops of its own accord does: to its top draw where on,
// off where not.
func (d *Device) ChangeByItself(on bool) {
	now := d.clk.Now()
	d.mu.Lock()
	d.settleLocked(now)
	d.accrueLocked(now)
	d.prevW = d.drawAt(now)
	d.targetW, d.at = 0, now
	if on {
		d.targetW = d.toW(d.l.Declaration.Max)
	}
	d.mu.Unlock()
}

// Commands are the payloads of the commands the device has been given, in
// order, including those it took no notice of.
func (d *Device) Commands() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.commands...)
}

// Satisfy makes the device stop by itself and report that it has all it needs
// (on), taking no command while it does, or report that it is in need again
// (off), when it draws as it is next commanded (DEC-SIMULATION-EXERCISES-SYSTEM-NOT-DEVICE-MODEL).
func (d *Device) Satisfy(on bool) {
	now := d.clk.Now()
	d.mu.Lock()
	d.settleLocked(now)
	d.accrueLocked(now)
	if on && !d.dv.satisfied {
		d.prevW = d.drawAt(now)
		d.targetW, d.at = 0, now
	}
	d.dv.satisfied = on
	d.mu.Unlock()
}

// Satisfied is whether the device has been made satisfied.
func (d *Device) Satisfied() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dv.satisfied
}

// Report is the device's reports now, delivered to the adapter at once: what a
// device that reports on a change does.
func (d *Device) Report() {
	now := d.clk.Now()
	d.mu.Lock()
	d.settleLocked(now)
	d.accrueLocked(now)
	msgs := d.reportLocked()
	d.mu.Unlock()
	for _, m := range msgs {
		d.f.deliver(m)
	}
}

// Progress is the progress the device holds now, before it is rounded to the
// whole units it reports.
func (d *Device) Progress() float64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.accrueLocked(d.clk.Now())
	return d.progress
}

// EnergyWh is the energy the device has counted.
func (d *Device) EnergyWh() float64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.accrueLocked(d.clk.Now())
	return d.energyWh
}
