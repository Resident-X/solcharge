// Package simcp is the simulated OCPP charge point: an OCPP-J 1.6 client
// that connects to the system over WebSocket as a real charger does, runs on
// the injected clock, and draws its current from the one simulated site
// (DEC-SIMULATORS-SPEAK-DEVICE-INTERFACE, DEC-ONE-SIMULATED-SITE). It keeps
// its charging profiles across a reconnect as a real charge point does, and
// can be set to the deviations the system guards against: link loss,
// implausible reports, refused commands, state changes it makes by itself,
// faults and a charge unrestricted by a limit that does not state one phase
// (REQ-DEVICE-SIMULATOR-001.C2).
package simcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/ocpp/ocppj"
)

// Options are what a simulated charge point is.
type Options struct {
	// URL is the central system's address, to which its charge point id is
	// appended (for example ws://127.0.0.1:8887/ocpp).
	URL string
	// ID and Password are what it connects with; no password for none.
	ID, Password string
	Clock        clock.Clock
	// VoltageV is the voltage it runs at (230 V where zero); MaxA the most
	// current it and the vehicle draw (32 A where zero); MinA the lowest
	// limit at which the vehicle charges (6 A where zero).
	VoltageV, MaxA, MinA float64
	// Vendor, Model and Serial are the identity it gives.
	Vendor, Model, Serial string
	// MaxStackLevel is the highest stack level it takes a charging profile
	// at (8 where zero), which it reports as its ChargeProfileMaxStackLevel
	// configuration key; below zero, it takes any and reports none.
	MaxStackLevel int
	// Connectors is how many connectors it has (1 where zero), which it
	// reports as its NumberOfConnectors configuration key. The vehicle is on
	// connector 1.
	Connectors int
	// ReportedStackLevel and ReportedConnectors, where not empty, are given
	// verbatim as the ChargeProfileMaxStackLevel and NumberOfConnectors
	// configuration values, whatever it actually takes or has: a charger that
	// reports a value outside any sane range.
	ReportedStackLevel, ReportedConnectors string
	// Unbooted: it sends no boot notification by itself when it connects, so
	// the central system has to ask for one.
	Unbooted bool
	// PhaseSamples, where above zero, is how many phases (L1 up) it samples
	// its power, current and voltage on, the draw split evenly between them,
	// with no unphased total unless PhaseTotals is set too.
	PhaseSamples int
	PhaseTotals  bool
	// Vehicle, where its BatteryWh is above zero, is the charge model of the
	// vehicle plugged in (REQ-LIVE-SIMULATION-001.C8): its state of charge
	// rises with the energy it takes, the current it accepts falls from
	// TaperFrom of full to a trickle at full, and it draws nothing when full.
	// With none the vehicle takes whatever the limit allows, whatever it has
	// taken.
	Vehicle Vehicle
}

// Vehicle is a simulated vehicle's charge model.
type Vehicle struct {
	// BatteryWh is the battery's usable size in watt-hours.
	BatteryWh float64
	// TaperFrom is the fraction of full (above 0, below 1) from which the
	// current it accepts falls.
	TaperFrom float64
	// StartSoC is the fraction of full it is first plugged in at.
	StartSoC float64
}

// trickle is the share of the most current the vehicle still accepts just short
// of full: the taper ends near zero, not at it, so it fills in finite time.
const trickle = 0.05

// accrueStep bounds how long a stretch of charging is taken as one, so the taper
// is followed through a long gap.
const accrueStep = 10 * time.Second

// Reaction is how it treats one call from the central system, for the
// deviations a test sets ([ChargePoint.React]).
type Reaction int

// The reactions to a call.
const (
	// Answer: it answers as it would.
	Answer Reaction = iota
	// Ignore: it never answers, so the call times out.
	Ignore
	// Refuse: it answers with an error.
	Refuse
	// AnswerThenDrop: it answers as it would, then its link is lost.
	AnswerThenDrop
)

// Implausible is how the charge point's draw reports are wrong.
type Implausible int

// The ways a report is implausible.
const (
	// Plausible: reports are true.
	Plausible Implausible = iota
	// OutOfRange: the power it reports is far outside any plausible range.
	OutOfRange
	// NonNumeric: the power and current it report are not numbers.
	NonNumeric
)

// profile is one charging profile installed on it, on a connector, with when
// it was received.
type profile struct {
	ocppj.ChargingProfile
	connector int
	received  time.Time
}

// ChargePoint is one simulated charge point.
type ChargePoint struct {
	o Options

	mu  sync.Mutex
	ws  *websocket.Conn
	ctx context.Context
	end context.CancelFunc
	// profiles are kept across links, as a real charge point keeps them.
	profiles map[int]profile
	plugged  bool
	// tx is the running transaction's id, zero for none; txStart when it began.
	tx         int
	txStart    time.Time
	txPending  bool
	stopped    bool    // stopped remotely: it does not start again by itself
	suspended  bool    // the vehicle stopped taking power by itself
	leakA      float64 // the current a suspended vehicle still draws
	fault      bool
	refuse     bool
	noSmart    bool
	implaus    Implausible
	skew       time.Duration
	offset     time.Duration // its clock less the injected one, as last set
	status     string
	energyWh   float64
	energyAt   time.Time
	meterEvery time.Duration
	meterT     clock.Timer
	beatEvery  time.Duration
	beatT      clock.Timer
	seq        int
	replies    map[string]func(ocppj.Message)
	// sentN and recvN count frames, for tests that wait for the link to
	// settle; calls records each call the central system made, by action.
	sentN, recvN int
	// linkRecvN counts the frames received and handled since the link was
	// last made.
	linkRecvN int
	// hold, while set, keeps a frame read off the link unhandled.
	hold    chan struct{}
	calls   []Call
	metered []Metering
	// react decides how each call is treated, nil to answer every one.
	react func(Call) Reaction
	// seen is the limit in force after each frame it received and each call
	// it answered or ignored, for tests that check its limit between frames.
	seen []float64
	// soc is the vehicle's state of charge as a fraction of full, where the
	// charge model is on.
	soc float64
	// bootTrigger, where set, is its answer to a request for a boot
	// notification, which it then never sends ([ChargePoint.AnswerBootTrigger]).
	bootTrigger string
	// The deviations the commissioning check guards against
	// (REQ-DEVICE-SIMULATOR-001.C2): a command taking effect only after
	// delay, a limit rounded down to a multiple of coarse, a draw at the site
	// of drawShare times what it reports, energy counted at energyShare times
	// what it draws, and a fail-safe that never engages (holdLast).
	delay       time.Duration
	coarse      float64
	nearest     bool     // it rounds to the nearest step, not down
	refuseFiner float64  // it rejects a limit that is no multiple of this
	noOffered   bool     // it reports no offered current, and refuses to
	offeredA    *float64 // what it reports as offered in place of what it applies
	vehicleA    float64  // the most the vehicle draws of what is offered, zero for all
	drawShare   float64
	energyShare float64
	holdLast    bool
	// failSafeDelay is how long after the profile's own lapse its fail-safe
	// engages (REQ-DEVICE-SIMULATOR-001.C2).
	failSafeDelay time.Duration
	// needsOnePhase: a limit in force that does not state one phase does not
	// restrict it.
	needsOnePhase bool
	// stampText, where set, gives the text of every timestamp it sends.
	stampText func(time.Time) string
}

// Call is one call the central system made to the charge point.
type Call struct {
	Action  string
	Payload json.RawMessage
	At      time.Time
}

// New is a simulated charge point, not yet connected and with no vehicle.
func New(o Options) *ChargePoint {
	if o.VoltageV == 0 {
		o.VoltageV = 230
	}
	if o.MaxA == 0 {
		o.MaxA = 32
	}
	if o.MinA == 0 {
		o.MinA = 6
	}
	if o.MaxStackLevel == 0 {
		o.MaxStackLevel = 8
	}
	if o.Connectors == 0 {
		o.Connectors = 1
	}
	if o.Vendor == "" {
		o.Vendor, o.Model = "solcharge", "simulated charge point"
	}
	cp := &ChargePoint{o: o, profiles: map[int]profile{}, status: "Available", meterEvery: 10 * time.Second,
		replies: map[string]func(ocppj.Message){}}
	cp.soc = math.Max(0, math.Min(1, o.Vehicle.StartSoC))
	return cp
}

// now is the charge point's own clock: the injected one, offset as the
// central system last set it, or by the skew it is set to keep.
func (cp *ChargePoint) now() time.Time { return cp.o.Clock.Now().Add(cp.offset) }

// Connect opens its link to the central system and boots on it. A refused
// connection is an error.
func (cp *ChargePoint) Connect(ctx context.Context) error {
	h := http.Header{}
	if cp.o.Password != "" {
		h.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(cp.o.ID+":"+cp.o.Password)))
	}
	ws, _, err := websocket.Dial(ctx, cp.o.URL+"/"+cp.o.ID, &websocket.DialOptions{
		Subprotocols: []string{ocppj.Subprotocol}, HTTPHeader: h})
	if err != nil {
		return err
	}
	lctx, end := context.WithCancel(context.Background())
	cp.mu.Lock()
	cp.ws, cp.ctx, cp.end = ws, lctx, end
	cp.linkRecvN = 0
	cp.mu.Unlock()
	if cp.o.Unbooted {
		go cp.read(ws, lctx)
		cp.mu.Lock()
		cp.reconcileLocked(true)
		cp.mu.Unlock()
		cp.meterTick()
		return nil
	}
	cp.send(ocppj.BootNotification, ocppj.BootNotificationReq{ChargePointVendor: cp.o.Vendor,
		ChargePointModel: cp.o.Model, ChargePointSerialNumber: cp.o.Serial}, func(m ocppj.Message) {
		var conf ocppj.BootNotificationConf
		if ocppj.Decode(m.Payload, &conf) == nil {
			cp.setClock(conf.CurrentTime)
			if conf.Interval > 0 {
				cp.mu.Lock()
				cp.beatEvery = time.Duration(conf.Interval) * time.Second
				cp.mu.Unlock()
				cp.heartbeat()
			}
		}
	})
	// Its boot is the first frame on the link, written before it answers any
	// call of the central system's (PER-MAINTAINER-001.C2).
	go cp.read(ws, lctx)
	cp.mu.Lock()
	cp.reconcileLocked(true)
	cp.mu.Unlock()
	cp.meterTick()
	return nil
}

// HoldFrames keeps each frame it reads from the link unhandled while on is
// true, as a frame still in transit, and lets them through once it is false.
func (cp *ChargePoint) HoldFrames(on bool) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if on && cp.hold == nil {
		cp.hold = make(chan struct{})
	} else if !on && cp.hold != nil {
		close(cp.hold)
		cp.hold = nil
	}
}

// SetVoltage is the voltage the charge point runs and reports at.
func (cp *ChargePoint) SetVoltage(v float64) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.o.VoltageV = v
}

// SetSlowResponse makes each charging profile it is sent take effect only
// after delay, though it answers at once: a load slower to follow than its
// device type declares. Zero is as declared.
func (cp *ChargePoint) SetSlowResponse(delay time.Duration) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.delay = delay
}

// SetCoarserResolution makes it round every limit down to a multiple of step
// amps: a load that resolves its command more coarsely than its device type
// declares. Zero is as declared.
func (cp *ChargePoint) SetCoarserResolution(step float64) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.coarse = step
}

// SetVehicleDraws makes the vehicle draw at most a amps of what it is offered, as
// one charging slowly does; zero takes all it is offered.
func (cp *ChargePoint) SetVehicleDraws(a float64) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.vehicleA = a
}

// SetRoundNearest makes the coarser resolution ([ChargePoint.SetCoarserResolution])
// round to the nearest step, a half upwards, instead of down.
func (cp *ChargePoint) SetRoundNearest(on bool) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.nearest = on
}

// SetRefuseFiner makes it reject every charging profile with a limit that is no
// whole multiple of step amps. Zero accepts any.
func (cp *ChargePoint) SetRefuseFiner(step float64) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.refuseFiner = step
}

// SetNoOffered makes it a charger that does not report its offered current: it
// rejects a list of sampled values naming it and never samples it.
func (cp *ChargePoint) SetNoOffered(on bool) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.noOffered = on
}

// SetReportedOffered makes it report a amps as its offered current, whatever it
// applies, as a charger whose report disagrees with a command; nil reports what
// it applies.
func (cp *ChargePoint) SetReportedOffered(a *float64) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.offeredA = a
}

// SetUnrestrictedWithoutOnePhase makes it charge at its own maximum under any
// limit in force that does not state one phase, a zero-amp limit included: a
// charger that mishandles a limit with no phase count, or one for three.
func (cp *ChargePoint) SetUnrestrictedWithoutOnePhase(on bool) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.accrueLocked(cp.now()) // the energy drawn as it behaved until now
	cp.needsOnePhase = on
	cp.reconcileLocked(false)
}

// appliedA is a limit as it applies it: at its coarser resolution.
func (cp *ChargePoint) appliedA(a float64) float64 {
	switch {
	case !(cp.coarse > 0):
		return a
	case cp.nearest:
		return math.Floor(a/cp.coarse+0.5+1e-9) * cp.coarse
	}
	return math.Floor(a/cp.coarse+1e-9) * cp.coarse
}

// SetDrawAtSite makes the draw the site's meter counts share times the draw it
// reports: a load whose reported draw disagrees with the site. One, or zero,
// is as reported.
func (cp *ChargePoint) SetDrawAtSite(share float64) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.drawShare = share
}

// SetEnergyCounted makes its cumulative energy count share times the energy
// it draws: a load whose reported energy disagrees with its draw. One, or
// zero, is as drawn.
func (cp *ChargePoint) SetEnergyCounted(share float64) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.accrueLocked(cp.now())
	cp.energyShare = share
}

// IgnoreFailSafe makes it keep the limit it was last given after that limit
// lapses: a device fail-safe that does not engage.
func (cp *ChargePoint) IgnoreFailSafe(on bool) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.holdLast = on
}

// SetFailSafeDelay makes its fail-safe engage d after the lapse a command
// profile names, instead of at it: a device whose fail-safe is later than
// declared. Zero, or less, is at the lapse.
func (cp *ChargePoint) SetFailSafeDelay(d time.Duration) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.failSafeDelay = max(d, 0)
}

// DropLink is the link lost: its socket is closed at once. Its profiles, its
// vehicle and its transaction are kept.
func (cp *ChargePoint) DropLink() {
	cp.mu.Lock()
	ws, end := cp.ws, cp.end
	cp.ws = nil
	cp.stopTimersLocked()
	cp.mu.Unlock()
	if end != nil {
		end()
	}
	if ws != nil {
		_ = ws.CloseNow()
	}
}

// Reboot makes it boot again on the same link, as a charger that restarted
// without its connection being seen to drop.
func (cp *ChargePoint) Reboot() {
	cp.send(ocppj.BootNotification, ocppj.BootNotificationReq{ChargePointVendor: cp.o.Vendor,
		ChargePointModel: cp.o.Model, ChargePointSerialNumber: cp.o.Serial}, nil)
}

// Beat sends one heartbeat now, and takes the time the central system gives
// in its answer as a charger does.
func (cp *ChargePoint) Beat() {
	cp.send(ocppj.Heartbeat, struct{}{}, func(m ocppj.Message) {
		var conf ocppj.HeartbeatConf
		if ocppj.Decode(m.Payload, &conf) == nil {
			cp.setClock(conf.CurrentTime)
		}
	})
}

// SampleNow sends its sampled values now, and every interval after, so a
// timestamp from its clock reaches the central system at a chosen instant.
func (cp *ChargePoint) SampleNow() { cp.meterTick() }

// AnswerBootTrigger makes it answer each later request for a boot
// notification with status (such as Rejected, NotImplemented, or Accepted)
// and never send the boot it was asked for; empty answers and boots as it
// would.
func (cp *ChargePoint) AnswerBootTrigger(status string) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.bootTrigger = status
}

// ReplaceTimestamps makes every timestamp it sends the text f gives for the
// time it would have sent, such as none or one that is not a time; nil sends
// them as they are.
func (cp *ChargePoint) ReplaceTimestamps(f func(time.Time) string) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.stampText = f
}

// stampLocked is the text of the timestamp for t.
func (cp *ChargePoint) stampLocked(t time.Time) string {
	if cp.stampText != nil {
		return cp.stampText(t)
	}
	return ocppj.Time(t)
}

// Close drops its link.
func (cp *ChargePoint) Close() { cp.DropLink() }

func (cp *ChargePoint) stopTimersLocked() {
	clear(cp.replies) // a dropped link answers nothing more
	if cp.meterT != nil {
		cp.meterT.Stop()
	}
	if cp.beatT != nil {
		cp.beatT.Stop()
	}
}

// Plug connects or disconnects the vehicle: a state change it makes by
// itself.
func (cp *ChargePoint) Plug(on bool) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.plugged = on
	if !on {
		cp.stopped = false
	}
	cp.reconcileLocked(false)
}

// Plugged reports whether the vehicle is connected.
func (cp *ChargePoint) Plugged() bool {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.plugged
}

// SetSoC sets the vehicle's state of charge, as a percentage of full, kept to
// 0 to 100. Where the charge model is off the value is still held, but it
// drives nothing.
func (cp *ChargePoint) SetSoC(pct float64) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if math.IsNaN(pct) {
		return
	}
	cp.accrueLocked(cp.now())
	cp.soc = math.Max(0, math.Min(100, pct)) / 100
	cp.reconcileLocked(false)
}

// SoC is the vehicle's state of charge as a percentage of full, as of now, and
// whether the charge model is on.
func (cp *ChargePoint) SoC() (pct float64, ok bool) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.accrueLocked(cp.now())
	return cp.soc * 100, cp.o.Vehicle.BatteryWh > 0
}

// acceptA is the most current the vehicle accepts at its state of charge: all
// the charger can give up to TaperFrom, then falling in a line to a trickle at
// full, and nothing once full.
func (cp *ChargePoint) acceptA() float64 {
	v := cp.o.Vehicle
	if v.BatteryWh <= 0 {
		return cp.o.MaxA
	}
	if cp.soc >= 1 {
		return 0
	}
	if cp.soc <= v.TaperFrom {
		return cp.o.MaxA
	}
	return cp.o.MaxA * (trickle + (1-trickle)*(1-cp.soc)/(1-v.TaperFrom))
}

// Suspend makes the vehicle stop, or start again, taking power by itself.
func (cp *ChargePoint) Suspend(on bool) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.suspended = on
	cp.reconcileLocked(false)
}

// SetSuspendedDraw makes a vehicle that reports itself suspended still draw a
// amps, a vehicle that stops taking power only in part.
func (cp *ChargePoint) SetSuspendedDraw(a float64) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.leakA = a
}

// SetFault makes it report a fault, or clear it.
func (cp *ChargePoint) SetFault(on bool) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.fault = on
	cp.reconcileLocked(false)
}

// Install installs a charging profile on connector as someone other than the
// central system would, a vendor's cloud for example: it replaces any with the
// same id, or the same connector, purpose and stack level, and is kept across
// links.
func (cp *ChargePoint) Install(connector int, p ocppj.ChargingProfile) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.installLocked(connector, p)
}

// installLocked installs p on connector: a profile with the same id, or the
// same connector, purpose and stack level, is replaced, as OCPP 1.6 has it.
func (cp *ChargePoint) installLocked(connector int, p ocppj.ChargingProfile) {
	cp.accrueLocked(cp.now()) // the energy drawn under the profiles in force until now
	for id, q := range cp.profiles {
		if q.connector == connector && q.ChargingProfilePurpose == p.ChargingProfilePurpose && q.StackLevel == p.StackLevel {
			delete(cp.profiles, id)
		}
	}
	cp.profiles[p.ChargingProfileID] = profile{ChargingProfile: p, connector: connector, received: cp.now()}
}

// Profiles are the ids of the charging profiles installed on it, in order.
func (cp *ChargePoint) Profiles() []int {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	ids := make([]int, 0, len(cp.profiles))
	for id := range cp.profiles {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	return ids
}

// RefuseProfiles makes it reject every charging profile sent to it.
func (cp *ChargePoint) RefuseProfiles(on bool) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.refuse = on
}

// NoSmartCharging makes it a charger without smart charging: it answers the
// charging-profile actions as not implemented.
func (cp *ChargePoint) NoSmartCharging(on bool) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.noSmart = on
}

// SetImplausible makes its draw reports implausible in the given way.
func (cp *ChargePoint) SetImplausible(i Implausible) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.implaus = i
}

// SetClockSkew makes its clock run skew from the injected one and keep that
// skew whatever time the central system sets.
func (cp *ChargePoint) SetClockSkew(skew time.Duration) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.skew, cp.offset = skew, skew
}

// Calls are the calls the central system has made to it, in order.
func (cp *ChargePoint) Calls() []Call {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return append([]Call(nil), cp.calls...)
}

// React makes it treat each call from the central system as f says, from
// now on; nil answers every one. f is called with its lock held, so it must
// not call the charge point.
func (cp *ChargePoint) React(f func(Call) Reaction) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.react = f
}

// LimitsSeen is the limit in force, in amps, after each frame it received and
// after each call it handled, in order.
func (cp *ChargePoint) LimitsSeen() []float64 {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return append([]float64(nil), cp.seen...)
}

// Frames are the frames it has sent and received.
func (cp *ChargePoint) Frames() (sent, received int) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.sentN, cp.recvN
}

// LinkReceived is the frames it has received and handled on its current link
// since it connected; up is false while there is no link.
func (cp *ChargePoint) LinkReceived() (n int, up bool) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.linkRecvN, cp.ws != nil
}

// Awaiting is the calls it has sent, whatever their reply handler, that the
// central system has not yet answered; a dropped link clears it.
func (cp *ChargePoint) Awaiting() int {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return len(cp.replies)
}

// Connected reports whether its link is up.
func (cp *ChargePoint) Connected() bool {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.ws != nil
}

// Status is the status its connector last reported.
func (cp *ChargePoint) Status() string {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.status
}

// Transaction is the running transaction's id, zero for none.
func (cp *ChargePoint) Transaction() int {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.tx
}

// LimitA is the limit in force now on the vehicle's connector, in amps, by
// its own clock, as OCPP 1.6 composes it: a transaction profile over a
// default one, a default profile on the connector over one for the whole
// charge point, and the highest stack level among those, at the period in
// force; MaxA, the most it draws, where none is.
func (cp *ChargePoint) LimitA() float64 {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.limitLocked(cp.now())
}

func (cp *ChargePoint) limitLocked(at time.Time) float64 {
	ids := make([]int, 0, len(cp.profiles))
	for id := range cp.profiles {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := cp.profiles[ids[i]], cp.profiles[ids[j]]
		pa, pb := a.ChargingProfilePurpose == ocppj.TxProfile, b.ChargingProfilePurpose == ocppj.TxProfile
		if pa != pb {
			return pa // a transaction's own profile overrides a default one
		}
		if ca, cb := a.connector != 0, b.connector != 0; ca != cb {
			return ca // one on the connector overrides one for the whole charge point
		}
		if a.StackLevel != b.StackLevel {
			return a.StackLevel > b.StackLevel
		}
		return a.ChargingProfileID < b.ChargingProfileID
	})
	for _, id := range ids {
		p := cp.profiles[id]
		if p.connector != 0 && p.connector != 1 {
			continue // another connector's
		}
		if p.ChargingProfilePurpose == ocppj.TxProfile && cp.tx == 0 {
			continue
		}
		start := p.received
		switch p.ChargingProfileKind {
		case ocppj.Absolute:
			t, ok := ocppj.ParseTime(p.ChargingSchedule.StartSchedule)
			if ok {
				start = t
			}
		case ocppj.Relative:
			if cp.tx != 0 {
				start = cp.txStart
			}
		}
		el := at.Sub(start)
		if el < 0 {
			continue
		}
		if d := p.ChargingSchedule.Duration; d != nil && el >= time.Duration(*d)*time.Second {
			continue
		}
		limit, found, phases := 0.0, false, 0
		for i, per := range p.ChargingSchedule.ChargingSchedulePeriod {
			if cp.holdLast && i > 0 {
				break // the lapse to the fail-safe is ignored
			}
			start := time.Duration(per.StartPeriod) * time.Second
			if i > 0 {
				start += cp.failSafeDelay
			}
			if el >= start {
				limit, found, phases = per.Limit, true, per.NumberPhases
			}
		}
		if found {
			if cp.needsOnePhase && phases != 1 {
				return cp.o.MaxA
			}
			return limit
		}
	}
	return cp.o.MaxA
}

// drawingA is the current it draws at its own time at: through a running,
// unsuspended transaction, its limit if that lets the vehicle charge.
func (cp *ChargePoint) drawingA(at time.Time) float64 {
	if !cp.plugged || cp.tx == 0 || cp.fault {
		return 0
	}
	if cp.suspended {
		return cp.leakA
	}
	a := math.Min(cp.limitLocked(at), cp.o.MaxA)
	a = cp.appliedA(a)
	if a < cp.o.MinA {
		return 0
	}
	if cp.vehicleA > 0 {
		a = math.Min(a, cp.vehicleA)
	}
	return math.Min(a, cp.acceptA())
}

// DrawW is its draw now, in watts, as the simulated site's meter counts it: a
// simulated device of the one simulated site (DEC-ONE-SIMULATED-SITE).
func (cp *ChargePoint) DrawW(time.Time) float64 {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	w := cp.drawingA(cp.now()) * cp.o.VoltageV
	if cp.drawShare > 0 {
		w *= cp.drawShare
	}
	return w
}

// LimitNow is the current limit in force on it now, in amperes, the profiles'
// own answer before the vehicle's and the charger's own caps, and its clock's
// offset from the injected one: what a test dumps to see what it was held to.
func (cp *ChargePoint) LimitNow() (limitA float64, offset time.Duration) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.limitLocked(cp.now()), cp.offset
}

// Metering is one set of meter values it sent: its own record of what it
// told the central system, by its own clock.
type Metering struct {
	At       time.Time
	PowerW   float64
	EnergyWh float64
	Status   string
}

// Metered is every set of meter values it has sent, in order.
func (cp *ChargePoint) Metered() []Metering {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return append([]Metering(nil), cp.metered...)
}

// EnergyWh is the energy it has delivered, in watt-hours, by its own clock, as
// its meter counts it: the simulated site's own record of the load's energy
// (DEC-ONE-SIMULATED-SITE).
func (cp *ChargePoint) EnergyWh() float64 {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.accrueLocked(cp.now())
	return cp.energyWh
}

// reconcileLocked brings its transaction and its status up to its state and
// reports a changed status; force reports it whatever it was.
func (cp *ChargePoint) reconcileLocked(force bool) {
	at := cp.now()
	cp.accrueLocked(at)
	if cp.plugged && cp.tx == 0 && !cp.txPending && !cp.stopped && !cp.fault && cp.ws != nil {
		cp.startTxLocked()
	}
	if !cp.plugged && cp.tx != 0 {
		cp.stopTxLocked("EVDisconnected")
	}
	status := "Available"
	switch {
	case cp.fault:
		status = "Faulted"
	case !cp.plugged:
	case cp.tx == 0:
		status = "Preparing"
	case cp.suspended, cp.o.Vehicle.BatteryWh > 0 && cp.soc >= 1:
		status = "SuspendedEV"
	case cp.drawingA(at) == 0:
		status = "SuspendedEVSE"
	default:
		status = "Charging"
	}
	if status == cp.status && !force {
		return
	}
	cp.status = status
	code := "NoError"
	if cp.fault {
		code = "OtherError"
	}
	cp.sendLocked(ocppj.StatusNotification, ocppj.StatusNotificationReq{ConnectorID: 1, ErrorCode: code, Status: status,
		Timestamp: cp.stampLocked(at)}, nil)
}

// accrueLocked adds the energy drawn since it was last counted.
func (cp *ChargePoint) accrueLocked(at time.Time) {
	share := 1.0
	if cp.energyShare > 0 {
		share = cp.energyShare
	}
	for !cp.energyAt.IsZero() && at.After(cp.energyAt) {
		step := at.Sub(cp.energyAt)
		if cp.o.Vehicle.BatteryWh > 0 && step > accrueStep {
			step = accrueStep // the taper is followed through a long gap
		}
		wh := cp.drawingA(cp.energyAt) * cp.o.VoltageV * step.Hours()
		cp.energyWh += share * wh
		if cp.o.Vehicle.BatteryWh > 0 {
			cp.soc = math.Min(1, cp.soc+wh/cp.o.Vehicle.BatteryWh)
		}
		cp.energyAt = cp.energyAt.Add(step)
	}
	cp.energyAt = at
}

func (cp *ChargePoint) startTxLocked() {
	cp.txPending = true
	cp.sendLocked(ocppj.StartTransaction, ocppj.StartTransactionReq{ConnectorID: 1, IDTag: "simulated",
		MeterStart: ocppj.Num(cp.energyWh), Timestamp: cp.stampLocked(cp.now())}, func(m ocppj.Message) {
		var conf ocppj.StartTransactionConf
		cp.mu.Lock()
		defer cp.mu.Unlock()
		cp.txPending = false
		if ocppj.Decode(m.Payload, &conf) == nil && conf.TransactionID > 0 && cp.plugged {
			cp.tx, cp.txStart = conf.TransactionID, cp.now()
			cp.reconcileLocked(false)
		}
	})
}

func (cp *ChargePoint) stopTxLocked(reason string) {
	tx := cp.tx
	cp.tx = 0
	cp.sendLocked(ocppj.StopTransaction, ocppj.StopTransactionReq{TransactionID: ocppj.Num(tx),
		MeterStop: ocppj.Num(cp.energyWh), Timestamp: cp.stampLocked(cp.now()), Reason: reason}, nil)
}

// meterTick sends its sampled values now and every interval after.
func (cp *ChargePoint) meterTick() {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if cp.ws == nil {
		return
	}
	cp.meterLocked()
	if cp.meterT != nil {
		cp.meterT.Stop()
	}
	cp.meterT = cp.o.Clock.AfterFunc(cp.meterEvery, cp.meterTick)
}

// setMeterEveryLocked sets the sample interval and, where the meter is running,
// has the next sample that interval from now, as a charger applies a new sample
// interval at once, not after the one it was running on.
func (cp *ChargePoint) setMeterEveryLocked(every time.Duration) {
	if every == cp.meterEvery {
		return
	}
	cp.meterEvery = every
	if cp.meterT != nil && cp.ws != nil {
		cp.meterT.Stop()
		cp.meterT = cp.o.Clock.AfterFunc(every, cp.meterTick)
	}
}

// meterLocked sends its sampled values: power, current, voltage and energy.
func (cp *ChargePoint) meterLocked() {
	at := cp.now()
	cp.reconcileLocked(false)
	a := cp.drawingA(at)
	power, current := ocppj.V(a*cp.o.VoltageV), ocppj.V(a)
	switch cp.implaus {
	case OutOfRange:
		power = ocppj.V(1e6)
	case NonNumeric:
		power, current = ocppj.Value{V: math.NaN()}, ocppj.Value{V: math.NaN()}
	}
	cp.metered = append(cp.metered, Metering{At: at, PowerW: a * cp.o.VoltageV, EnergyWh: math.Round(cp.energyWh), Status: cp.status})
	volts := ocppj.V(cp.o.VoltageV)
	var sampled []ocppj.SampledValue
	if n := cp.o.PhaseSamples; n > 0 {
		share := func(v ocppj.Value) ocppj.Value {
			if !v.Valid {
				return v
			}
			return ocppj.V(v.V / float64(n))
		}
		for i := 1; i <= n; i++ {
			ph := "L" + strconv.Itoa(i)
			sampled = append(sampled,
				ocppj.SampledValue{Value: share(power), Measurand: ocppj.Power, Unit: "W", Phase: ph},
				ocppj.SampledValue{Value: share(current), Measurand: ocppj.Current, Unit: "A", Phase: ph},
				ocppj.SampledValue{Value: volts, Measurand: ocppj.Voltage, Unit: "V", Phase: ph + "-N"})
		}
	}
	if cp.o.PhaseSamples <= 0 || cp.o.PhaseTotals {
		sampled = append(sampled,
			ocppj.SampledValue{Value: power, Measurand: ocppj.Power, Unit: "W"},
			ocppj.SampledValue{Value: current, Measurand: ocppj.Current, Unit: "A"},
			ocppj.SampledValue{Value: volts, Measurand: ocppj.Voltage, Unit: "V"})
	}
	if !cp.noOffered {
		offered := cp.appliedA(math.Min(cp.limitLocked(at), cp.o.MaxA))
		if cp.offeredA != nil {
			offered = *cp.offeredA
		}
		sampled = append(sampled, ocppj.SampledValue{Value: ocppj.V(offered), Measurand: ocppj.Offered, Unit: "A"})
	}
	sampled = append(sampled, ocppj.SampledValue{Value: ocppj.V(math.Round(cp.energyWh)), Measurand: ocppj.Energy, Unit: "Wh"})
	req := ocppj.MeterValuesReq{ConnectorID: 1, MeterValue: []ocppj.MeterValue{{Timestamp: cp.stampLocked(at),
		SampledValue: sampled}}}
	if cp.tx != 0 {
		n := ocppj.Num(cp.tx)
		req.TransactionID = &n
	}
	cp.sendLocked(ocppj.MeterValues, req, nil)
}

// heartbeat sends a heartbeat every interval the central system set.
func (cp *ChargePoint) heartbeat() {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if cp.ws == nil || cp.beatEvery <= 0 {
		return
	}
	if cp.beatT != nil {
		cp.beatT.Stop()
	}
	cp.beatT = cp.o.Clock.AfterFunc(cp.beatEvery, func() {
		cp.send(ocppj.Heartbeat, struct{}{}, func(m ocppj.Message) {
			var conf ocppj.HeartbeatConf
			if ocppj.Decode(m.Payload, &conf) == nil {
				cp.setClock(conf.CurrentTime)
			}
		})
		cp.heartbeat()
	})
}

// setClock takes the time the central system gives, unless it keeps a skew.
func (cp *ChargePoint) setClock(s string) {
	t, ok := ocppj.ParseTime(s)
	if !ok {
		return
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if cp.skew == 0 {
		cp.offset = t.Sub(cp.o.Clock.Now()).Truncate(time.Second)
		if cp.offset < time.Second && cp.offset > -time.Second {
			cp.offset = 0
		}
	}
}

func (cp *ChargePoint) send(action string, req any, reply func(ocppj.Message)) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.sendLocked(action, req, reply)
}

// sendLocked sends one call, its reply handled by reply where given.
func (cp *ChargePoint) sendLocked(action string, req any, reply func(ocppj.Message)) {
	if cp.ws == nil {
		return
	}
	cp.seq++
	id := "cp" + strconv.Itoa(cp.seq)
	b, err := ocppj.EncodeCall(id, action, req)
	if err != nil {
		return
	}
	cp.replies[id] = reply // held (even nil) until answered or the link drops
	cp.writeLocked(b)
}

func (cp *ChargePoint) writeLocked(b []byte) {
	ws, ctx := cp.ws, cp.ctx
	if ws == nil {
		return
	}
	cp.sentN++
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = ws.Write(wctx, websocket.MessageText, b)
}

// read reads the central system's frames until the link ends.
func (cp *ChargePoint) read(ws *websocket.Conn, ctx context.Context) {
	defer func() {
		cp.mu.Lock()
		if cp.ws == ws {
			cp.ws = nil
			cp.stopTimersLocked()
		}
		cp.mu.Unlock()
	}()
	for {
		_, data, err := ws.Read(ctx)
		if err != nil {
			return
		}
		cp.mu.Lock()
		hold := cp.hold
		cp.mu.Unlock()
		if hold != nil { // a frame in transit: read, not yet received
			select {
			case <-hold:
			case <-ctx.Done():
				return
			}
		}
		m, err := ocppj.Parse(data)
		cp.mu.Lock()
		cp.recvN++
		cp.seen = append(cp.seen, cp.limitLocked(cp.now()))
		if err != nil {
			cp.linkRecvN++
			cp.mu.Unlock()
			continue
		}
		if m.Type != ocppj.Call {
			reply := cp.replies[m.ID]
			delete(cp.replies, m.ID)
			cp.mu.Unlock()
			if reply != nil {
				reply(m)
			}
			cp.mu.Lock()
			cp.linkRecvN++ // handled once its reply handler has run
			cp.mu.Unlock()
			continue
		}
		call := Call{Action: m.Action, Payload: m.Payload, At: cp.o.Clock.Now()}
		cp.calls = append(cp.calls, call)
		react := Answer
		if cp.react != nil {
			react = cp.react(call)
		}
		switch react {
		case Ignore:
		case Refuse:
			cp.writeLocked(ocppj.EncodeError(m.ID, ocppj.InternalError, "refused"))
		default:
			answer, after := cp.answerLocked(m)
			cp.writeLocked(answer)
			if after != nil {
				after()
			}
		}
		cp.seen = append(cp.seen, cp.limitLocked(cp.now()))
		cp.linkRecvN++
		if react == AnswerThenDrop && cp.ws == ws {
			end := cp.end
			cp.ws = nil
			cp.stopTimersLocked()
			cp.mu.Unlock()
			end()
			_ = ws.CloseNow()
			return
		}
		cp.mu.Unlock()
	}
}

var errNotImplemented = errors.New("not implemented")

// answerLocked answers one call from the central system, and gives what it
// does next, run once the answer is sent.
func (cp *ChargePoint) answerLocked(m ocppj.Message) ([]byte, func()) {
	switch m.Action {
	case ocppj.SetChargingProfile, ocppj.ClearChargingProfile:
		return cp.profileLocked(m)
	case ocppj.ChangeConfiguration:
		var req ocppj.ChangeConfigurationReq
		_ = ocppj.Decode(m.Payload, &req)
		switch req.Key {
		case ocppj.MeterValueSampleInterval:
			if n, err := strconv.Atoi(req.Value); err == nil && n > 0 {
				cp.setMeterEveryLocked(time.Duration(n) * time.Second)
			}
			return status(m, "Accepted"), nil
		case ocppj.MeterValuesSampledData:
			if cp.noOffered && strings.Contains(req.Value, ocppj.Offered) {
				return status(m, "Rejected"), nil
			}
			return status(m, "Accepted"), nil
		}
		return status(m, "NotSupported"), nil
	case ocppj.GetConfiguration:
		var req ocppj.GetConfigurationReq
		_ = ocppj.Decode(m.Payload, &req)
		b, _ := ocppj.EncodeResult(m.ID, cp.configurationLocked(req.Key))
		return b, nil
	case ocppj.TriggerMessage:
		return cp.triggerLocked(m)
	case ocppj.RemoteStartTransaction, ocppj.RemoteStopTransaction:
		return cp.remoteLocked(m)
	}
	return ocppj.EncodeError(m.ID, ocppj.NotImplemented, errNotImplemented.Error()), nil
}

// configurationLocked answers a request for the configuration keys named, or
// for every key it has where none is named: only keys OCPP 1.6 defines, each
// other named key reported unknown.
func (cp *ChargePoint) configurationLocked(keys []string) ocppj.GetConfigurationConf {
	values := map[string]string{
		ocppj.MeterValueSampleInterval: strconv.Itoa(int(cp.meterEvery / time.Second)),
		ocppj.MeterValuesSampledData:   ocppj.Power + "," + ocppj.Current + "," + ocppj.Voltage + "," + ocppj.Energy,
		ocppj.NumberOfConnectors:       strconv.Itoa(cp.o.Connectors),
	}
	if cp.o.MaxStackLevel >= 0 {
		values[ocppj.ChargeProfileMaxStackLevel] = strconv.Itoa(cp.o.MaxStackLevel)
	}
	if cp.o.ReportedStackLevel != "" {
		values[ocppj.ChargeProfileMaxStackLevel] = cp.o.ReportedStackLevel
	}
	if cp.o.ReportedConnectors != "" {
		values[ocppj.NumberOfConnectors] = cp.o.ReportedConnectors
	}
	if len(keys) == 0 {
		for k := range values {
			keys = append(keys, k)
		}
		sort.Strings(keys)
	}
	var conf ocppj.GetConfigurationConf
	for _, k := range keys {
		v, ok := values[k]
		if !ok {
			conf.UnknownKey = append(conf.UnknownKey, k)
			continue
		}
		conf.ConfigurationKey = append(conf.ConfigurationKey, ocppj.KeyValue{Key: k, Readonly: k != ocppj.MeterValueSampleInterval && k != ocppj.MeterValuesSampledData, Value: &v})
	}
	return conf
}

// status is the answer to m carrying only a status.
func status(m ocppj.Message, s string) []byte {
	b, _ := ocppj.EncodeResult(m.ID, ocppj.StatusConf{Status: s})
	return b
}

// profileLocked answers a call that sets or clears a charging profile; a
// charge point without smart charging answers it as not implemented.
func (cp *ChargePoint) profileLocked(m ocppj.Message) ([]byte, func()) {
	if cp.noSmart {
		return ocppj.EncodeError(m.ID, ocppj.NotImplemented, errNotImplemented.Error()), nil
	}
	if m.Action == ocppj.SetChargingProfile {
		var req ocppj.SetChargingProfileReq
		if ocppj.Decode(m.Payload, &req) != nil || cp.refuse ||
			cp.o.MaxStackLevel >= 0 && req.CsChargingProfiles.StackLevel > cp.o.MaxStackLevel {
			return status(m, "Rejected"), nil
		}
		for _, per := range req.CsChargingProfiles.ChargingSchedule.ChargingSchedulePeriod {
			if st := cp.refuseFiner; st > 0 && math.Abs(per.Limit/st-math.Round(per.Limit/st)) > 1e-9 {
				return status(m, "Rejected"), nil
			}
		}
		if cp.delay > 0 {
			cp.o.Clock.AfterFunc(cp.delay, func() {
				cp.mu.Lock()
				defer cp.mu.Unlock()
				cp.installLocked(req.ConnectorID, req.CsChargingProfiles)
				cp.reconcileLocked(false)
			})
			return status(m, "Accepted"), nil
		}
		cp.installLocked(req.ConnectorID, req.CsChargingProfiles)
		return status(m, "Accepted"), func() { cp.reconcileLocked(false) }
	}
	// A clear matches exactly on every field it names, as OCPP 1.6 has it:
	// one naming no connector clears on every connector, connector 0
	// included, and one naming no stack level clears at every level.
	var req ocppj.ClearChargingProfileReq
	_ = ocppj.Decode(m.Payload, &req)
	cp.accrueLocked(cp.now())
	cleared := false
	for id, p := range cp.profiles {
		if req.ID != nil && *req.ID != id || req.ChargingProfilePurpose != "" && req.ChargingProfilePurpose != p.ChargingProfilePurpose ||
			req.ConnectorID != nil && *req.ConnectorID != p.connector || req.StackLevel != nil && *req.StackLevel != p.StackLevel {
			continue
		}
		delete(cp.profiles, id)
		cleared = true
	}
	if !cleared {
		return status(m, "Unknown"), nil
	}
	return status(m, "Accepted"), func() { cp.reconcileLocked(false) }
}

// triggerLocked answers a request to send a message now, and sends it once
// the answer is sent.
func (cp *ChargePoint) triggerLocked(m ocppj.Message) ([]byte, func()) {
	var req ocppj.TriggerMessageReq
	_ = ocppj.Decode(m.Payload, &req)
	switch req.RequestedMessage {
	case ocppj.BootNotification:
		if cp.bootTrigger != "" {
			return status(m, cp.bootTrigger), nil
		}
		return status(m, "Accepted"), func() {
			cp.sendLocked(ocppj.BootNotification, ocppj.BootNotificationReq{ChargePointVendor: cp.o.Vendor,
				ChargePointModel: cp.o.Model, ChargePointSerialNumber: cp.o.Serial}, func(m ocppj.Message) {
				var conf ocppj.BootNotificationConf
				if ocppj.Decode(m.Payload, &conf) == nil {
					cp.setClock(conf.CurrentTime)
				}
			})
		}
	case ocppj.StatusNotification:
		return status(m, "Accepted"), func() { cp.reconcileLocked(true) }
	case ocppj.MeterValues:
		return status(m, "Accepted"), cp.meterLocked
	}
	return status(m, "NotImplemented"), nil
}

// remoteLocked answers a remote start or stop of a transaction.
func (cp *ChargePoint) remoteLocked(m ocppj.Message) ([]byte, func()) {
	if m.Action == ocppj.RemoteStartTransaction {
		if !cp.plugged || cp.tx != 0 || cp.fault {
			return status(m, "Rejected"), nil
		}
		cp.stopped = false
		return status(m, "Accepted"), func() { cp.reconcileLocked(false) }
	}
	var req ocppj.RemoteStopTransactionReq
	_ = ocppj.Decode(m.Payload, &req)
	if cp.tx == 0 || req.TransactionID != cp.tx {
		return status(m, "Rejected"), nil
	}
	cp.stopped = true
	return status(m, "Accepted"), func() {
		cp.stopTxLocked("Remote")
		cp.reconcileLocked(false)
	}
}
