package profiledev

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Resident-X/solcharge/internal/binding"
	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
)

// The errors Send gives for a command it does not send.
var (
	errNotConnected = errors.New("the load's link is not established")
	errUnreadable   = errors.New("the load cannot be read, so it is not commanded")
	errHeld         = errors.New("the load is held at no more than its floor, so no command above it is sent")
)

// The roles that are read from a topic: the declaration's own states and
// measurements, the progress, the identity and the optional satisfied state.
var (
	stateRoleNames   = []string{"run_state", "availability", "fault", "fail_safe_armed", "satisfied"}
	numericRoleNames = []string{"draw", "voltage", "energy", "progress"}
)

// held is what the driver holds of one role: the reading or the meaning that
// last arrived, whether it can be interpreted now (ok), and whether one has
// been since the current establishment began (seen).
type held struct {
	r       site.Reading
	meaning string
	ok      bool
	seen    bool
	// arrived is whether a value has ever arrived, so a role that has never
	// been sent a value is not reported missing for one that was bad.
	arrived bool
	why     string
}

// pending is a command the gate passed that is waiting to be published.
type pending struct {
	p       load.Passed
	topic   string
	payload []byte
	sent    bool
}

// Driver drives one load that selects a profile. It is a driver of the one load
// interface ([load.Driver]).
type Driver struct {
	load.Binding
	a    *Adapter
	name string
	l    config.Load
	// floor is the load's floor in the unit it is commanded in; discrete is
	// whether it is commanded on or off.
	floorBits atomic.Uint64
	discrete  bool
	device    string
	// refreshEvery is how often the fail-safe refresh is repeated: half the
	// device's fail-safe lapse (zero where the device has none).
	refreshEvery time.Duration

	mu sync.Mutex
	// link is the current establishment of the link, zero before the first and
	// strictly later for each; lastLink the latest one made.
	link, lastLink time.Time
	// refreshSent is whether the fail-safe refresh the establishment began
	// with has been sent (always so where the device needs none), and armed
	// whether an armed report has followed it.
	refreshSent, armed bool
	// msgSince is whether a message that is not a replay has arrived since
	// the establishment began; lastMsg is when the latest did.
	msgSince bool
	lastMsg  time.Time
	// wasUnavailable is whether the device last reported itself unavailable
	// since the establishment began.
	wasUnavailable bool
	vals           map[string]*held
	identity       string
	refreshing     bool
	want           *pending
	timer          clock.Timer
	closed         bool
}

func newDriver(a *Adapter, l config.Load) *Driver {
	d := &Driver{a: a, name: l.Name, l: l, discrete: l.Declaration.Shape == device.Discrete,
		vals: map[string]*held{}, refreshing: true,
		device: fmt.Sprintf("profile %s at %q", l.Profile, l.BaseTopic)}
	d.floorBits.Store(math.Float64bits(l.Floor))
	if _, ok := l.Roles["fail_safe_refresh"]; ok && l.FailSafeAfter > 0 {
		d.refreshEvery = l.FailSafeAfter / 2
	}
	for _, role := range append(append([]string{}, stateRoleNames...), numericRoleNames...) {
		if _, ok := l.Roles[role]; ok {
			d.vals[role] = &held{why: "no value has arrived"}
		}
	}
	return d
}

// subscribed are the roles of the load that are read from a topic.
func (d *Driver) subscribed() []string {
	var rs []string
	for role := range d.l.Roles {
		if role != "command" && role != "fail_safe_refresh" {
			rs = append(rs, role)
		}
	}
	sort.Strings(rs)
	return rs
}

// required are the roles the load must be read from to be commanded: its
// states other than the fail-safe's, and its own draw (REQ-LINK-ESTABLISHMENT-001.C1).
func (d *Driver) required() []string {
	var rs []string
	for _, role := range []string{"run_state", "availability", "fault", "draw"} {
		if _, ok := d.vals[role]; ok {
			rs = append(rs, role)
		}
	}
	return rs
}

// SetRefreshing turns the repeating of the fail-safe refresh off (false) or on
// (true). It is reached only through the load interface's commissioning handle
// ([load.Path.StopRefresh]), so the device's own fail-safe can be seen to
// engage (DEC-DEVICES-OWN-THEIR-FAIL-SAFE).
func (d *Driver) SetRefreshing(on bool) {
	d.mu.Lock()
	d.refreshing = on
	d.mu.Unlock()
	if on {
		d.enqueueRefresh()
	}
}

// nextLinkLocked is the time of a new establishment: now, made later than the
// last one where the clock has not moved, so no two share a time and a
// confirmation from one never counts for another.
func (d *Driver) nextLinkLocked(now time.Time) time.Time {
	t := now
	if !t.After(d.lastLink) {
		t = d.lastLink.Add(time.Nanosecond)
	}
	d.lastLink = t
	return t
}

// establish begins a new establishment of the load's link at now: everything
// about the load from before it, its confirmation, its states and the command
// waiting to be sent, is dropped, and the device's fail-safe is refreshed
// (REQ-LINK-ESTABLISHMENT-001.C3, REQ-LINK-ESTABLISHMENT-001.C4).
func (d *Driver) establish(now time.Time) {
	d.mu.Lock()
	d.establishLocked(now)
	d.mu.Unlock()
	d.enqueueRefresh()
}

func (d *Driver) establishLocked(now time.Time) {
	d.link = d.nextLinkLocked(now)
	d.armed, d.msgSince, d.wasUnavailable = false, false, false
	// An identity held from before the establishment is never carried across it.
	d.identity = ""
	_, needs := d.l.Roles["fail_safe_refresh"]
	d.refreshSent = !needs
	d.want = nil
	for _, h := range d.vals {
		h.ok, h.seen, h.why = false, false, "no value has arrived since the link was established"
	}
	if d.timer == nil && d.refreshEvery > 0 && !d.closed {
		d.tickLocked()
	}
}

// tickLocked arms the timer of the next repeat of the fail-safe refresh.
func (d *Driver) tickLocked() {
	d.timer = d.a.clk.AfterFunc(d.refreshEvery, func() {
		d.mu.Lock()
		closed := d.closed
		if !closed {
			d.tickLocked()
		}
		d.mu.Unlock()
		if !closed {
			d.enqueueRefresh()
			d.resendCommand()
		}
	})
}

func (d *Driver) stop() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	if d.timer != nil {
		d.timer.Stop()
	}
}

// enqueueRefresh queues a publish of the fail-safe refresh, where the device
// needs one and the link is established and refreshing.
func (d *Driver) enqueueRefresh() {
	d.mu.Lock()
	r, ok := d.l.Roles["fail_safe_refresh"]
	link, on := d.link, d.refreshing
	d.mu.Unlock()
	if !ok || link.IsZero() || !on {
		return
	}
	d.a.enqueue(func() {
		d.mu.Lock()
		// Counted as sent from the moment it goes out, so an armed report
		// that answers it before the broker's acknowledgement is not lost;
		// undone if it fails.
		current := d.link.Equal(link)
		if current {
			d.refreshSent = true
		}
		d.mu.Unlock()
		if !current {
			return
		}
		if err := d.a.publish(r.Topic, []byte(r.Payload)); err != nil {
			d.mu.Lock()
			if d.link.Equal(link) {
				d.refreshSent, d.armed = false, false
			}
			d.mu.Unlock()
		}
	})
}

// resend publishes what has not been delivered on the current establishment:
// its fail-safe refresh, if that failed, and the command last passed.
func (d *Driver) resend() {
	d.mu.Lock()
	needs := !d.refreshSent
	d.mu.Unlock()
	if needs {
		d.enqueueRefresh()
	}
	d.resendCommand()
}

// resendCommand queues the command last passed again where it was not
// delivered.
func (d *Driver) resendCommand() {
	d.mu.Lock()
	w := d.want
	d.mu.Unlock()
	if w != nil && !w.sent {
		d.enqueueCommand(w)
	}
}

// receive reads one message for the roles of the load found on its topic.
func (d *Driver) receive(m broker.Message, roles []string, now time.Time) {
	if d.receiveLocked(m, roles, now) {
		d.enqueueRefresh()
	}
}

// receiveLocked reads the message under the driver's lock and reports whether
// it began a new establishment, whose fail-safe refresh is then sent.
func (d *Driver) receiveLocked(m broker.Message, roles []string, now time.Time) (began bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !m.Replayed {
		// REQ-LINK-ESTABLISHMENT-001.C3: a load that was lost and then
		// reports again is a new establishment.
		if !d.link.IsZero() && !d.lastMsg.IsZero() && now.Sub(d.lastMsg) >= d.a.loss {
			d.establishLocked(now)
			began = true
		}
		d.lastMsg, d.msgSince = now, true
	}
	var identityHere bool
	for _, role := range roles {
		if role == "identity" {
			identityHere = true
			continue
		}
		h := d.vals[role]
		if h == nil {
			continue
		}
		if d.readLocked(role, h, m, now) {
			// The message is the first of the establishment it began.
			d.establishLocked(now)
			began = true
			d.readLocked(role, h, m, now)
		}
	}
	// Read after the roles that may begin an establishment, and only from a
	// message that is not a replay, so what is held was reported on the current
	// establishment (REQ-COMMISSIONING-VALIDITY-001.C2, DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES).
	if identityHere && !m.Replayed {
		// A fresh message that cannot be read as text leaves nothing held, so a
		// unit swapped without a link break is not taken for the one before it.
		v, _ := binding.Text(d.l.Roles["identity"].Field, m.Payload)
		d.identity = v
	}
	return began
}

// readLocked reads one role's value from a message. It reports whether the
// message starts a new establishment: a device reporting itself available
// again after it reported itself unavailable, or reporting its fail-safe not
// armed (DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES).
func (d *Driver) readLocked(role string, h *held, m broker.Message, now time.Time) (restart bool) {
	r := d.l.Roles[role]
	if isState(role) {
		if m.Replayed {
			// Nothing retained or redelivered is acted on.
			return false
		}
		h.arrived = true
		raw, found := binding.State(r.Field, m.Payload)
		meaning, ok := r.States[raw]
		if !found || !ok {
			h.ok, h.why = false, d.noMeaning(r, raw, found)
			if role == "fail_safe_armed" {
				d.armed = false
			}
			return false
		}
		h.meaning, h.ok, h.seen, h.why = meaning, true, true, ""
		switch role {
		case "availability":
			if meaning == "unavailable" {
				d.wasUnavailable = true
			} else if d.wasUnavailable && !d.link.IsZero() {
				d.wasUnavailable = false
				return true
			}
		case "fail_safe_armed":
			if meaning == "not-armed" {
				// Only a device that lost an arming it was confirmed to have
				// on this establishment begins a new one; while unconfirmed,
				// the confirmation time keeps running from the establishment
				// it belongs to (OBL-SAFETY-001.C10).
				lost := d.armed
				d.armed = false
				return lost && !d.link.IsZero()
			}
			d.armed = !d.link.IsZero() && d.refreshSent
		}
		return false
	}
	b := config.Binding{Field: r.Field, Unit: r.Unit, Scale: r.Scale}
	if role == "energy" && r.Unit == "kWh" {
		b.Scale = r.Scale * 1000
	}
	rd := binding.Read(b, m.Payload, now, m.Replayed)
	h.arrived = true
	why := ""
	switch {
	case math.IsNaN(rd.Value):
		why = "the payload has no number at " + d.fieldOf(r)
	case role == "draw" && (rd.Value < d.l.Draw.MinW || rd.Value > d.l.Draw.MaxW):
		why = fmt.Sprintf("%g W is outside the plausible range %g W to %g W", rd.Value, d.l.Draw.MinW, d.l.Draw.MaxW)
	case role == "voltage" && (rd.Value < d.l.Variant.MinV || rd.Value > d.l.Variant.MaxV):
		why = fmt.Sprintf("%g V is outside the plausible range %g V to %g V", rd.Value, d.l.Variant.MinV, d.l.Variant.MaxV)
	}
	if why != "" {
		rd.Value = math.NaN()
		h.r, h.ok, h.why = rd, false, why
		return false
	}
	h.r = rd
	if !m.Replayed {
		h.ok, h.seen, h.why = true, true, ""
	}
	return false
}

func isState(role string) bool {
	for _, s := range stateRoleNames {
		if s == role {
			return true
		}
	}
	return false
}

func (d *Driver) fieldOf(r config.Role) string {
	if r.Field == "" {
		return "the message"
	}
	return "field " + strconv.Quote(r.Field)
}

func (d *Driver) noMeaning(r config.Role, raw string, found bool) string {
	if !found {
		return "the payload has no value at " + d.fieldOf(r)
	}
	return fmt.Sprintf("%q is not a value the profile gives a meaning", raw)
}

// cause is a condition's cause: the load, the role and the topic, then what is
// wrong.
func (d *Driver) cause(role, why string) string {
	return fmt.Sprintf("load %s, role %s, topic %s: %s", d.name, role, d.l.Roles[role].Topic, why)
}

// Report is the load's report from the latest readings on its current
// establishment, stamped by the system's clock on receipt.
func (d *Driver) Report() load.Report {
	now := d.a.clk.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	r := load.Report{Device: d.device, LastReport: d.lastMsg, RunState: protect.Unknown, Link: d.link, Available: true}
	d.fillReadings(&r)
	if d.armed && !d.link.IsZero() {
		r.FailSafeArmed = d.link
	}
	r.Identity = d.identityLocked()
	if d.link.IsZero() {
		r.Conditions = append(r.Conditions, load.Condition{Kind: load.Unreadable, Cause: fmt.Sprintf("load %s: the broker link has not been connected", d.name),
			Words: "Its connection has not been made yet"})
		return r
	}
	r.Conditions = d.conditions(now)
	return r
}

// fillReadings sets the report's readings, its run, availability and fault
// state from the latest values; a state that cannot be read leaves the run
// state unknown.
func (d *Driver) fillReadings(r *load.Report) {
	if h := d.vals["draw"]; h != nil {
		r.Draw = h.r
	}
	if h := d.vals["voltage"]; h != nil {
		r.Voltage = h.r
	}
	if h := d.vals["energy"]; h != nil {
		r.Energy = h.r
	}
	if h := d.vals["progress"]; h != nil {
		r.Progress = h.r
	}
	unknown := false
	for _, role := range []string{"run_state", "availability", "fault"} {
		if h := d.vals[role]; h != nil && !h.ok {
			unknown = true
		}
	}
	if h := d.vals["availability"]; h != nil {
		r.Available = h.ok && h.meaning == "available"
	}
	if h := d.vals["fault"]; h != nil {
		r.Fault = h.ok && h.meaning == "faulted"
	}
	// Only a report that was read on this establishment, and can be
	// interpreted now, says the load is satisfied (REQ-SELF-STOPPED-LOAD-001.C1).
	if h := d.vals["satisfied"]; h != nil {
		r.Satisfied = h.ok && h.meaning == "satisfied"
	}
	if h := d.vals["run_state"]; h != nil && h.ok && !unknown {
		r.RunState = protect.Stopped
		if h.meaning == "running" {
			r.RunState = protect.Running
		}
	}
}

// personRole names each role a person is told is missing, in their words
// (OBL-USABILITY-001.C1).
var personRole = map[string]string{
	"run_state":    "report of whether it is running",
	"availability": "report of whether it is available",
	"fault":        "report of whether it has a fault",
	"draw":         "power reading",
	"voltage":      "voltage reading",
	"energy":       "energy reading",
	"progress":     "progress reading",
	"satisfied":    "report of whether it needs more",
}

// unreadWords says that what is named cannot be used; an Unreadable alert
// takes it as its own sentence, and a MissingValue one after the load's name.
func unreadWords(what string) string { return what + " is missing or makes no sense" }

// conditions is the report's conditions on the current establishment.
func (d *Driver) conditions(now time.Time) []load.Condition {
	var cs []load.Condition
	for _, role := range d.required() {
		if h := d.vals[role]; !h.ok {
			cs = append(cs, load.Condition{Kind: load.Unreadable, Cause: d.cause(role, h.why), Words: "Its " + unreadWords(personRole[role])})
		}
	}
	// A satisfied report that cannot be read is missing and reported, and does
	// not hold the load (REQ-DEVICE-PROFILE-001.C5).
	for _, role := range []string{"voltage", "energy", "progress", "satisfied"} {
		if h := d.vals[role]; h != nil && h.arrived && !h.ok && h.why != "" && !strings.HasPrefix(h.why, "no value has arrived") {
			cs = append(cs, load.Condition{Kind: load.MissingValue, Cause: d.cause(role, h.why), Words: unreadWords(personRole[role])})
		}
	}
	// REQ-LINK-ESTABLISHMENT-001.C2: reported once the configured time to
	// confirm it has passed on this establishment without confirmation, or as
	// soon as the device's report of it cannot be read.
	if !d.armed {
		h := d.vals["fail_safe_armed"]
		switch {
		case h != nil && h.arrived && !h.ok && !strings.HasPrefix(h.why, "no value has arrived"):
			cs = append(cs, load.Condition{Kind: load.FailSafeUnconfirmed, Since: d.link, Cause: d.cause("fail_safe_armed", h.why)})
		case now.Sub(d.link) >= d.l.FailSafeConfirmTime:
			cs = append(cs, load.Condition{Kind: load.FailSafeUnconfirmed, Since: d.link, Cause: fmt.Sprintf("%s after the link was established at %s: %s",
				d.l.FailSafeConfirmTime, d.link.Format(time.RFC3339), d.unconfirmedWhy())})
		}
	}
	return cs
}

func (d *Driver) unconfirmedWhy() string {
	switch {
	case d.vals["fail_safe_armed"] == nil:
		return "the profile has no role that reports the fail-safe armed, so it cannot be confirmed"
	case !d.refreshSent:
		return "the fail-safe refresh has not been sent"
	}
	return "no armed report has followed the fail-safe refresh"
}

// identityLocked is the identity the device reports of itself: the value of
// the profile's identity role where it declares one, else the profile's name
// with the load's base topic. Either kind is reported only once a message that
// is not a replay has arrived since the establishment began, so none is carried
// across an establishment (REQ-COMMISSIONING-VALIDITY-001.C2). The role's value
// is set only from such a message and cleared at each establishment, so the
// one check here judges both kinds.
func (d *Driver) identityLocked() string {
	if d.link.IsZero() || !d.msgSince {
		return ""
	}
	if _, ok := d.l.Roles["identity"]; ok {
		return d.identity
	}
	return FallbackIdentity(d.l.Profile, d.l.BaseTopic)
}

// FallbackIdentity is the identity of a load of a profile that declares no
// identity role: the profile's name with the load's base topic.
func FallbackIdentity(profile, baseTopic string) string { return profile + " at " + baseTopic }

// Send queues a command the load interface's gate passed and returns at once;
// the adapter publishes it in turn. Whether it may be delivered is the
// binding's one judgement ([load.Binding.AcceptsOn]), made against the current
// establishment, so a command for another load, past its deadline, judged on
// another establishment or older than one already accepted is refused
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE). Nothing is sent to a load whose
// state or own draw cannot be read (REQ-LINK-ESTABLISHMENT-001.C1), and no
// more than its floor, off for an on/off load, to a load whose device fail-safe
// is not confirmed armed or one of whose values is missing
// (REQ-LINK-ESTABLISHMENT-001.C2, REQ-DEVICE-PROFILE-001.C5).
func (d *Driver) Send(p load.Passed) error {
	d.mu.Lock()
	err := d.AcceptsOn(p, d.link)
	var w *pending
	if err == nil {
		w, err = d.admitLocked(p)
	}
	d.mu.Unlock()
	if err != nil {
		return err
	}
	if w != nil {
		d.enqueueCommand(w)
	}
	return nil
}

// allowedLocked judges whether the passed command may be sent now by the
// adapter's own state: not while the link is not established or a value the
// load must be read by has not been read since it was, and no more than its
// floor while its fail-safe is not confirmed armed or a value is missing.
func (d *Driver) allowedLocked(p load.Passed) error {
	if d.link.IsZero() {
		return errNotConnected
	}
	capped := !d.armed
	for _, role := range d.required() {
		h := d.vals[role]
		if !h.seen {
			return errUnreadable
		}
		if !h.ok {
			capped = true
		}
	}
	if capped && d.above(p, p.Command()) {
		return errHeld
	}
	return nil
}

// admitLocked judges the passed command ([Driver.allowedLocked]) and gives
// what to publish for it, nil for nothing.
func (d *Driver) admitLocked(p load.Passed) (*pending, error) {
	if err := d.allowedLocked(p); err != nil {
		return nil, err
	}
	topic, payload, ok := d.encode(p, p.Command())
	if !ok {
		return nil, nil
	}
	w := &pending{p: p, topic: topic, payload: payload}
	d.want = w
	return w, nil
}

// above reports whether the command lets the load draw more than its floor: any
// command to run an on/off load, a level above the floor of a continuous one.
func (d *Driver) above(p load.Passed, cmd load.Command) bool {
	switch cmd.Kind {
	case load.None:
		return false
	case load.OnOff:
		return cmd.W > 0
	}
	if d.discrete {
		return cmd.W > 0
	}
	return p.Level() > d.floor()+1e-9
}

// encode is the topic and payload of the command as the profile says it is
// sent, and whether anything is sent for it: nothing for none, and a hold only
// of a load that runs, at no more than the level
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
func (d *Driver) encode(p load.Passed, cmd load.Command) (string, []byte, bool) {
	r := d.l.Roles["command"]
	switch cmd.Kind {
	case load.None:
		return "", nil, false
	case load.Keep:
		if d.discrete {
			return "", nil, false
		}
		if h := d.vals["run_state"]; h == nil || !h.ok || h.meaning != "running" {
			return "", nil, false
		}
		return r.Topic, d.level(r, p.Level()), true
	}
	if d.discrete {
		v := r.OffPayload
		if cmd.W > 0 {
			v = r.OnPayload
		}
		if r.Field != "" {
			return r.Topic, []byte(fmt.Sprintf(`{%q:%q}`, r.Field, v)), true
		}
		return r.Topic, []byte(v), true
	}
	return r.Topic, d.level(r, p.Level()), true
}

// level is the payload of a command at level in the unit the load is commanded
// in: the level divided by the role's scale.
func (d *Driver) level(r config.Role, level float64) []byte {
	v := strconv.FormatFloat(level/r.Scale, 'f', -1, 64)
	if r.Field != "" {
		return []byte(fmt.Sprintf(`{%q:%s}`, r.Field, v))
	}
	return []byte(v)
}

// enqueueCommand queues the publishing of a command. It is judged again as it
// goes out: one superseded, past its deadline, for an earlier establishment,
// or no longer allowed by the load's state is never sent
// (OBL-SAFETY-001.C4, DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
func (d *Driver) enqueueCommand(w *pending) {
	d.a.enqueue(func() {
		d.mu.Lock()
		if d.want != w || w.sent {
			d.mu.Unlock()
			return
		}
		ok := d.AcceptsOn(w.p, d.link) == nil && d.allowedLocked(w.p) == nil
		d.mu.Unlock()
		if !ok {
			return
		}
		if err := d.a.publish(w.topic, w.payload); err != nil {
			return
		}
		d.mu.Lock()
		w.sent = true
		d.mu.Unlock()
	})
}

// floor is the load's floor in the unit it is commanded in now.
func (d *Driver) floor() float64 { return math.Float64frombits(d.floorBits.Load()) }

// Reconfigure takes the load's floor from an entry put in force by an adopted
// proposal.
func (d *Driver) Reconfigure(l config.Load) { d.floorBits.Store(math.Float64bits(l.Floor)) }
