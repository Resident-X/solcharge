package loadtest

import (
	"math"
	"sync"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
)

// Behaviour is how a [Simulated] load answers the commands it receives and
// how often it measures itself.
type Behaviour struct {
	// FollowLag is how long after a command the load's draw takes to reach it.
	FollowLag time.Duration
	// MeterEvery is how often the load's own meter reads its draw, zero for a
	// reading taken at each report; MeterOffset is how long after each
	// multiple of it, counted from the load's start, the reading is taken.
	MeterEvery, MeterOffset time.Duration
	// SelfW is what the load draws on its own while commanded off.
	SelfW float64
	// DipAfter and DipFor make the load's meter read nothing drawn for DipFor
	// from DipAfter after its start, whatever it is commanded; zero DipFor is
	// no dip.
	DipAfter, DipFor time.Duration
	// Unavailable starts the load unavailable (for example no car plugged in).
	Unavailable bool
	// ActualOnW is what an on/off load really draws while it is commanded on,
	// whatever on draw its device type declares; zero draws the command.
	ActualOnW float64
	// AlternativeW is what the load draws once its alternative means of
	// reducing its draw is engaged, which a command passed under the binding
	// "alternative-reduction" does; it is honoured whatever the load refuses.
	AlternativeW float64
	// EnergyMeter makes every report carry the load's cumulative energy in
	// watt-hours, the integral of the draw it truly has, counted from start.
	EnergyMeter bool
	// Yield is the share of the energy the load draws that its energy register
	// counts as delivered, so a load that delivers less than its draw predicts
	// can be shown; zero is one (the register counts the whole draw).
	Yield float64
	// RegisterStepWh makes the energy register a report carries move only in
	// whole steps of this many watt-hours, as a coarse meter does; zero is a
	// register that moves continuously.
	RegisterStepWh float64
	// RegisterEvery makes the register be reported only that often, each
	// reading keeping the time it was taken; zero reports it with every report.
	RegisterEvery time.Duration
	// RegisterOnMovement makes the register be reported only when it moves,
	// the reading keeping the time of that report.
	RegisterOnMovement bool
}

// cmdAt is the level the load follows from a moment on.
type cmdAt struct {
	at time.Time
	w  float64
}

// Simulated is a closed-loop simulated load of the simulated site: its draw
// follows each command the gate passed after a lag, up to its cap, and it can
// refuse commands, stop by itself, ignore its command or fall silent, each
// on request. Its own meter reads that draw at its own cadence and offset, so
// each report carries a reading taken at a moment, as a real meter's does.
// It is a device of the simulated site (DEC-ONE-SIMULATED-SITE).
type Simulated struct {
	load.Binding
	*body
	observedStepA float64
}

// body is the load's physical state, which outlives the system's binding to
// it: a restart of the system binds a new driver to the same body.
type body struct {
	mu     sync.Mutex
	now    func() time.Time
	start  time.Time
	b      Behaviour
	avail  bool
	cmds   []cmdAt
	sent   []Delivery
	capW   float64
	ignore float64
	refuse bool
	// stalled: the load draws nothing yet reports running while it is
	// commanded to run, and a command makes no difference.
	stalled bool
	silent  time.Time
	// satisfied: the load reports itself satisfied and draws nothing.
	satisfied bool
	// progress is the load's reported progress while progressOn, fresh at
	// every report until progressFrozen is set, from when it ages.
	progress       float64
	progressOn     bool
	progressFrozen time.Time
	// identity is the identity the load reports of itself, empty for none.
	identity string
	// volts is the voltage the load reports, zero for a load reporting none.
	volts float64
	// alt: the alternative means is engaged by the latest command passed.
	alt bool
	// fault: the load reports a fault.
	fault bool
	// lostAt, when set, is when the link to the load went away: its reports
	// carry no later last-report time.
	lostAt time.Time
	// linkAt and armedAt, when set, are the link time the load reports and the
	// link time its device fail-safe is confirmed armed for: they are pinned
	// together an hour before the start until a scenario moves either.
	linkAt, armedAt time.Time
	// energyWh is the energy the load has drawn up to energyAt.
	energyWh float64
	energyAt time.Time
	// stuckWh, when stuck, is the value the register goes on reporting;
	// quietAt, when set, is when the register was last reported, and regAge
	// how long before the report each reading is said to have arrived.
	stuck   bool
	stuckWh float64
	quietAt time.Time
	quietWh float64
	garbled bool
	regAge  time.Duration
	// reportedWh is the register's latest reading, taken at reportedAt, for a
	// register not reported with every report.
	reportedWh float64
	reportedAt time.Time
}

// Delivery is one command the load received, and when.
type Delivery struct {
	At  time.Time
	Cmd load.Command
}

// NewSimulated is a simulated load with the given behaviour, linked since
// start, read on the given clock.
func NewSimulated(now func() time.Time, start time.Time, b Behaviour) *Simulated {
	return &Simulated{body: &body{now: now, start: start, b: b, avail: !b.Unavailable}}
}

// SetVoltage makes each report carry the voltage v, zero for none.
func (m *Simulated) SetVoltage(v float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.volts = v
}

// Restarted is the same load as a fresh driver, for a system that has
// restarted and binds to its loads anew: its draw, caps and meter go on.
func (m *Simulated) Restarted() *Simulated { return &Simulated{body: m.body} }

// Send keeps a command its own interface's gate passed, and follows it unless
// the load refuses.
func (m *Simulated) Send(p load.Passed) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.AcceptsOn(p, m.linkTime()); err != nil {
		return err
	}
	t := m.now()
	c := p.Command()
	m.sent = append(m.sent, Delivery{At: t, Cmd: c})
	m.alt = p.Binding() == core.BindingAlternative
	if m.refuse {
		return nil
	}
	if c.Kind == load.Level || c.Kind == load.OnOff {
		m.cmds = append(m.cmds, cmdAt{at: t, w: c.W})
	}
	return nil
}

// drawAt is what the load draws at t.
func (m *Simulated) drawAt(t time.Time) float64 {
	if !m.avail || m.satisfied || m.stalled {
		return 0
	}
	if m.b.DipFor > 0 && !t.Before(m.start.Add(m.b.DipAfter)) && t.Before(m.start.Add(m.b.DipAfter+m.b.DipFor)) {
		return 0
	}
	if m.alt {
		return m.b.AlternativeW
	}
	if m.ignore > 0 {
		return m.ignore
	}
	// The command followed is the last kept that has had its lag by t, which
	// the list's order gives and its times do not ([Simulated.StopByItself]
	// keeps one dated back). Looked for from the end, it costs no rescan of
	// every command ever sent at each second of a simulated day.
	w, seen := 0.0, false
	for i := len(m.cmds) - 1; i >= 0; i-- {
		if c := m.cmds[i]; !c.at.Add(m.b.FollowLag).After(t) {
			w, seen = c.w, true
			break
		}
	}
	if w > 0 && m.b.ActualOnW > 0 {
		w = m.b.ActualOnW
	}
	if m.capW > 0 && w > m.capW {
		w = m.capW
	}
	if w == 0 || !seen {
		return m.b.SelfW
	}
	return w
}

// readAt is when the load's meter last read its draw, as of t.
func (m *Simulated) readAt(t time.Time) time.Time {
	r := t
	if e := m.b.MeterEvery; e > 0 {
		since := t.Sub(m.start) - m.b.MeterOffset
		if since < 0 {
			since = 0
		}
		r = m.start.Add(m.b.MeterOffset + since/e*e)
	}
	if !m.silent.IsZero() && r.After(m.silent) {
		r = m.silent
	}
	return r
}

// Report is the load's report as of now.
func (m *Simulated) Report() load.Report {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.now()
	r := m.readAt(t)
	rep := load.Report{Available: m.avail, Link: m.linkTime(), FailSafeArmed: m.armedTime(),
		Device: "simulated", LastReport: t, Refused: m.refuse, Satisfied: m.satisfied}
	rep.Draw = site.Reading{Value: m.drawAt(r), Received: r}
	if m.volts > 0 {
		rep.Voltage = site.Reading{Value: m.volts, Received: t}
	}
	if !m.lostAt.IsZero() {
		rep.LastReport = m.lostAt
	}
	rep.Fault = m.fault
	rep.Identity = m.identity
	if m.b.EnergyMeter {
		m.advanceEnergy(t)
		wh, at := m.reported(t)
		rep.Energy = site.Reading{Value: wh, Received: at.Add(-m.regAge)}
		if m.stuck {
			rep.Energy.Value = m.stuckWh
		}
		if m.garbled {
			rep.Energy.Value = math.NaN()
		}
		if !m.quietAt.IsZero() {
			rep.Energy = site.Reading{Value: m.quietWh, Received: m.quietAt}
		}
	}
	if m.progressOn {
		at := t
		if !m.progressFrozen.IsZero() {
			at = m.progressFrozen
		}
		rep.Progress = site.Reading{Value: m.progress, Received: at}
	}
	rep.RunState = protect.Stopped
	if rep.Draw.Value > 0 || (m.stalled && m.commandedOn()) {
		rep.RunState = protect.Running
	}
	return rep
}

// linkTime is the link time the load reports: an hour before the start unless
// the link was renewed.
func (m *body) linkTime() time.Time {
	if !m.linkAt.IsZero() {
		return m.linkAt
	}
	return m.start.Add(-time.Hour)
}

// armedTime is the link time the load's device fail-safe is confirmed armed for.
func (m *body) armedTime() time.Time {
	if !m.armedAt.IsZero() {
		return m.armedAt
	}
	return m.start.Add(-time.Hour)
}

// RenewLink establishes the link anew without any loss of reports: from now it
// reports a link time of now while its fail-safe stays confirmed only for the
// link before, until [Simulated.ArmFailSafe].
func (m *Simulated) RenewLink() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.armedAt = m.armedTime()
	m.linkAt = m.now()
}

// ArmFailSafe confirms the load's device fail-safe armed for the link it now
// reports.
func (m *Simulated) ArmFailSafe() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.armedAt = m.linkTime()
}

// yield is the share of the draw the energy register counts.
func (m *body) yield() float64 {
	switch {
	case m.b.Yield > 0:
		return m.b.Yield
	case m.b.Yield < 0:
		return 0
	}
	return 1
}

// RegisterWh is the load's cumulative energy register in watt-hours as of t,
// whether or not its reports carry it.
func (m *Simulated) RegisterWh(t time.Time) float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.advanceEnergy(t)
	return m.energyWh
}

// RestartRegister restarts the load's energy register while the load stays
// available, as a new device transaction does: the register is brought up to
// t first, so the energy drawn so far is not lost from the new count's
// reference, and then reads zero.
func (m *Simulated) RestartRegister(t time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.advanceEnergy(t)
	m.energyWh = 0
}

// reported is the register reading a report made at t carries, and when it was
// taken: the one now, or the latest taken at the register's own cadence or
// when it last moved.
func (m *body) reported(t time.Time) (float64, time.Time) {
	now := m.registerNow()
	switch {
	case m.b.RegisterEvery <= 0 && !m.b.RegisterOnMovement:
		return now, t
	case m.reportedAt.IsZero(),
		m.b.RegisterOnMovement && now != m.reportedWh,
		m.b.RegisterEvery > 0 && t.Sub(m.reportedAt) >= m.b.RegisterEvery:
		m.reportedWh, m.reportedAt = now, t
	}
	return m.reportedWh, m.reportedAt
}

// registerNow is the value the register shows, in its steps.
func (m *body) registerNow() float64 {
	if s := m.b.RegisterStepWh; s > 0 {
		return math.Floor(m.energyWh/s) * s
	}
	return m.energyWh
}

// StickRegister makes the energy register go on arriving with the value it
// shows now, whatever is drawn; false lets it show all the energy again.
func (m *Simulated) StickRegister(stuck bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.advanceEnergy(m.now())
	m.stuck, m.stuckWh = stuck, m.registerNow()
}

// QuietRegister stops the energy register arriving: the last reading is kept
// as received now, so it ages; false lets it arrive again.
func (m *Simulated) QuietRegister(quiet bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.quietAt = time.Time{}
	if quiet {
		m.advanceEnergy(m.now())
		m.quietAt, m.quietWh = m.now(), m.registerNow()
	}
}

// GarbleRegister makes each energy reading arrive as no number.
func (m *Simulated) GarbleRegister(garbled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.garbled = garbled
}

// AgeRegister makes each energy reading arrive said to be age old.
func (m *Simulated) AgeRegister(age time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.regAge = age
}

// SetObservedStepA makes the driver say the load has been seen to apply its
// commands in steps of a amperes, zero for none seen.
func (m *Simulated) SetObservedStepA(a float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.observedStepA = a
}

// ObservedStepA is the step the load has been seen to apply ([load.Resolver]).
func (m *Simulated) ObservedStepA() float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.observedStepA
}

// SetYield changes the share of the draw the energy register counts from now,
// zero counting none of it.
func (m *Simulated) SetYield(y float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.advanceEnergy(m.now())
	if y <= 0 {
		y = -1
	}
	m.b.Yield = y
}

// advanceEnergy integrates the true draw up to t in steps of a second, each
// at the draw at its start.
func (m *Simulated) advanceEnergy(t time.Time) {
	if m.energyAt.IsZero() {
		m.energyAt = m.start
	}
	for m.energyAt.Before(t) {
		step := min(time.Second, t.Sub(m.energyAt))
		m.energyWh += m.drawAt(m.energyAt) * step.Hours() * m.yield()
		m.energyAt = m.energyAt.Add(step)
	}
}

// LoseLink makes the link to the load go away: from now its reports carry the
// time of its last report before it, so it ages; false restores the link.
func (m *Simulated) LoseLink(lost bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !lost {
		m.lostAt = time.Time{}
	} else if m.lostAt.IsZero() {
		m.lostAt = m.now()
	}
}

// Fault makes the load report a fault, or no longer.
func (m *Simulated) Fault(fault bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fault = fault
}

// DrawW is what the load draws, as a device of the simulated site.
func (m *Simulated) DrawW(t time.Time) float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.drawAt(t)
}

// Plug makes the load available or not.
func (m *Simulated) Plug(available bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.avail = available
}

// Satisfy makes the load report itself satisfied and draw nothing (for
// example a car that is full); false lets it follow its commands again.
func (m *Simulated) Satisfy(satisfied bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.satisfied = satisfied
}

// SetProgress makes the load report v as its progress towards a target, fresh
// at every report from now on.
func (m *Simulated) SetProgress(v float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.progress, m.progressOn, m.progressFrozen = v, true, time.Time{}
}

// SetIdentity makes the load report id as the identity of its device.
func (m *Simulated) SetIdentity(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.identity = id
}

// StaleProgress stops the load refreshing its progress report: its last
// reading is kept as received now, so it ages.
func (m *Simulated) StaleProgress() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.progressOn && m.progressFrozen.IsZero() {
		m.progressFrozen = m.now()
	}
}

// Cap limits what the load draws to w, whatever it is offered; zero lifts it.
func (m *Simulated) Cap(w float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.capW = w
}

// Ignore makes the load draw w whatever its command; zero lifts it.
func (m *Simulated) Ignore(w float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ignore = w
}

// Stall makes the load draw nothing while it goes on reporting running for as
// long as the latest command it followed is above off, as a device that is
// switched on but not working does; false lets it follow its command again.
func (m *Simulated) Stall(stalled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stalled = stalled
}

// commandedOn reports whether the latest command the load took is above off.
func (m *body) commandedOn() bool { return len(m.cmds) > 0 && m.cmds[len(m.cmds)-1].w > 0 }

// Refuse makes the load refuse each command from now on, reporting that it
// does; false accepts them again.
func (m *Simulated) Refuse(refuse bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refuse = refuse
}

// StopByItself makes the load stop at once, with no command from the system.
func (m *Simulated) StopByItself() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cmds = append(m.cmds, cmdAt{at: m.now().Add(-m.b.FollowLag), w: 0})
}

// Silence stops the load's meter reading: its draw reading ages from now.
func (m *Simulated) Silence() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.silent = m.now()
}

// Unsilence lets the load's meter read again, as it did before [Simulated.Silence].
func (m *Simulated) Unsilence() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.silent = time.Time{}
}

// SentSince is the commands the load received after the first n, so a caller
// following a long run need not copy them all again each time.
func (m *Simulated) SentSince(n int) []Delivery {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Delivery(nil), m.sent[min(n, len(m.sent)):]...)
}

// Sent is every command the load received, in order, with when.
func (m *Simulated) Sent() []Delivery {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Delivery(nil), m.sent...)
}
