package ocpp

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
)

// The errors Send gives for a command it does not send.
var (
	errNotConnected = errors.New("the charger is not connected")
	errUnreadable   = errors.New("the charger cannot be read, so it is not commanded")
	errMissing      = errors.New("the charger lacks a capability its device type relies on, so it is not commanded")
)

// The charging profiles the driver installs: the fail-safe, the charger's own
// default limit at the lowest stack level, and the command, above it.
const (
	failSafeProfileID = 1
	commandProfileID  = 2
)

// Driver drives one charger load: the charger that connects with the load's
// charge point id. It is a driver of the one load interface ([load.Driver]).
type Driver struct {
	load.Binding
	c        *Central
	name, id string
	password string
	// floorBits holds the load's floor (see [Driver.floorA]) and failSafeA the
	// limit its fail-safe installs, at no more than the floor, both in amps.
	floorBits atomic.Uint64
	failSafeA float64
	// failSafeAfter is how soon its fail-safe must engage once the system
	// stops refreshing it; skew is the clock skew tolerated within it;
	// confirmTime how long the fail-safe has to be confirmed before it is
	// reported unconfirmed.
	failSafeAfter, skew, confirmTime time.Duration

	// cfg is the load as configured, which the draw's freshness bounds and the
	// voltage the tolerance is reckoned at are read from, and toleranceA the one
	// configured tolerance, in amps, the decision core reads too
	// (REQ-SELF-STOPPED-LOAD-001.C1).
	cfg        config.Load
	toleranceA float64

	// amu makes one link establishment replace another at a time.
	amu sync.Mutex

	mu  sync.Mutex
	cur *link
	// The identity the charger gives, kept across links: it is neither
	// confirmation nor surplus evidence (REQ-LINK-ESTABLISHMENT-001.C4).
	vendor, model, serial string
	// lastFrame is when the system last received a frame from the charger,
	// by its own clock (REQ-FRESHNESS-001.C1); lastLink the latest link
	// establishment.
	lastFrame, lastLink time.Time
	nextTx              int
	// unrefreshed is set while the commissioning check has the driver stop
	// repeating the limit it last sent, so the charger's own fail-safe can be
	// seen to engage (DEC-DEVICES-OWN-THEIR-FAIL-SAFE).
	unrefreshed bool
	// statable reports whether the configuration accepts the load stated as
	// commanded in whole amps from a floor of floorA amps.
	statable func(floorA float64) bool
	// ceilingA is the most current the load may be commanded.
	ceilingA float64
	// whole is set once the charger has disagreed with a command, so it is
	// commanded in whole amps.
	whole bool
	// in and out count the frames received and sent, busy the calls under
	// way and those queued, for tests that wait for the link to settle.
	in, out, busy int
}

func newDriver(c *Central, l config.Load) *Driver {
	// The charger's own fail-safe level stays the declared lowest level even
	// when the load states a raised floor: a charger whose floor is higher
	// draws nothing at that level, so it falls to off, never to more
	// (DEC-DEVICES-OWN-THEIR-FAIL-SAFE).
	d := &Driver{c: c, name: l.Name, id: l.ChargePointID, password: l.Password,
		failSafeA: math.Min(l.Declaration.FailSafe.MaxLevel, l.Declaration.Min), failSafeAfter: l.FailSafeAfter,
		confirmTime: l.FailSafeConfirmTime, cfg: l, toleranceA: c.tuning.ToleranceA}
	// The tolerated skew is the configured share of the fail-safe time, so a
	// command sent to lapse that much before the time lapses within it even on
	// a charger whose clock is that far behind (DEC-CHARGER-ADMISSION-AND-PAUSE).
	d.skew = time.Duration(float64(d.failSafeAfter) * c.tuning.ClockSkewShare)
	d.floorBits.Store(math.Float64bits(l.Floor))
	d.nextTx = int(c.clk.Now().Unix()%1_000_000) + 1
	return d
}

// lapse is how long after it is sent a command lapses to the fail-safe, by
// the charger's clock: the fail-safe time less the tolerated skew, so it
// lapses within the fail-safe time by the system's clock
// (DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM).
func (d *Driver) lapse() time.Duration { return d.failSafeAfter - d.skew }

// refresh is how old a command may be before it is sent again: half its
// lapse, so a command refreshed by a running system never lapses.
func (d *Driver) refresh() time.Duration { return d.lapse() / 2 }

// SetRefreshing turns the repeating of the last limit sent off (false) or on
// (true); a limit of another level is sent whichever it is. It is reached only
// through the load interface's commissioning handle ([load.Path.StopRefresh]),
// never by the control path.
func (d *Driver) SetRefreshing(on bool) {
	d.mu.Lock()
	d.unrefreshed = !on
	l := d.cur
	d.mu.Unlock()
	if on && l != nil {
		l.kick()
	}
}

// attach makes ws the charger's current link: a new establishment, whatever
// came before it, unless the central system has closed. A link it replaces is closed and is never read or commanded
// again (REQ-LINK-ESTABLISHMENT-001.C3): it is marked replaced and cancelled,
// and any frame it is part way through writing is finished, before the new
// link becomes current, so no frame goes out on it afterwards.
func (d *Driver) attach(ws *websocket.Conn) *link {
	l := newLink(d, ws)
	d.amu.Lock()
	defer d.amu.Unlock()
	d.mu.Lock()
	old := d.cur
	if old != nil {
		old.replaced = true
	}
	d.mu.Unlock()
	if old != nil {
		old.cancel()
		old.wmu.Lock()
	}
	d.mu.Lock()
	d.cur = l
	l.at = d.nextLinkLocked()
	// The establishment has begun from the moment the link is current, before
	// any frame of it can be read, so a boot that is the first frame is a
	// restart in every ordering of the two ends: never taken for the answer to
	// one not asked for (REQ-LINK-ESTABLISHMENT-001.C3, PER-MAINTAINER-001.C2).
	l.begun = true
	d.mu.Unlock()
	if old != nil {
		old.wmu.Unlock()
		d.c.say("charger %s (load %s): a new connection replaces the one before it", d.id, d.name)
		old.close()
	}
	// Judged after the link became current: either the central system's
	// Close finds it, or it finds the central system closed and drops it, so
	// no link attached during shutdown is left open.
	if d.c.isClosed() {
		l.close()
		return l
	}
	// The worker counts as under way from the moment the link is current, not
	// from when it is first scheduled, so a driver that has a link but has not
	// yet begun to establish it is never taken for idle (PER-MAINTAINER-001.C2).
	end := l.begin()
	go l.work(end)
	return l
}

// nextLinkLocked is the time of a new link establishment: now, made later
// than the last one where the clock has not moved, so no two links share a
// time and a confirmation from one never counts for another.
func (d *Driver) nextLinkLocked() time.Time {
	t := d.c.clk.Now()
	if !t.After(d.lastLink) {
		t = d.lastLink.Add(time.Nanosecond)
	}
	d.lastLink = t
	return t
}

// Send queues a command the load interface's gate passed and returns at once;
// the link sends it in turn. Whether it may be delivered is the binding's one
// judgement ([load.Binding.AcceptsOn]), made against the current link
// establishment, so a command for another load, past its deadline, judged on
// another link or older than one already accepted is refused
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE). Nothing is sent to a charger
// that is not connected, cannot be read, or lacks a capability its
// declaration relies on (REQ-LINK-ESTABLISHMENT-001.C1).
func (d *Driver) Send(p load.Passed) error {
	d.mu.Lock()
	l := d.cur
	var at time.Time
	if l != nil && !l.replaced {
		at = l.at
	}
	err := d.AcceptsOn(p, at)
	if err == nil {
		switch {
		case l == nil || l.replaced:
			err = errNotConnected
		case l.missing != "":
			err = errMissing
		case !l.readable():
			err = errUnreadable
		default:
			l.want, l.wanted = p, true
		}
	}
	d.mu.Unlock()
	if err != nil {
		return err
	}
	l.kick()
	return nil
}

// Report is the load's report from the latest readings on its current link,
// stamped by the system's clock on receipt.
func (d *Driver) Report() load.Report {
	now := d.c.clk.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	r := load.Report{Device: d.identityLocked(), Identity: d.reportedLocked(), LastReport: d.lastFrame, RunState: protect.Unknown}
	l := d.cur
	if l == nil {
		r.Conditions = []load.Condition{{Kind: load.Unreadable, Cause: "the charger is not connected", Words: "Its charger is not connected"}}
		return r
	}
	r.Link = l.at
	if l.confirmed() {
		r.FailSafeArmed = l.at
	}
	r.Draw, r.Voltage, r.Energy = l.draw, l.voltage, l.energy
	if l.statusSeen {
		r.Available = plugged(l.status)
		r.RunState = protect.Stopped
		if l.status == "Charging" {
			r.RunState = protect.Running
		}
	}
	r.Satisfied = d.satisfiedLocked(l, now)
	r.Fault = l.status == "Faulted" || l.fault0 || l.errorCode != "" && l.errorCode != "NoError"
	r.Refused = l.refused
	if l.missing != "" {
		r.Conditions = append(r.Conditions, load.Condition{Kind: load.MissingCapability, Cause: l.missing,
			Words: "charger cannot have its power set, so it cannot be controlled"})
	}
	if !l.readable() {
		// what is for the log, unread for a person.
		var what, unread []string
		if !l.statusSeen {
			what, unread = append(what, "its state"), append(unread, "its state")
		}
		if !l.drawSeen {
			what, unread = append(what, "its own draw"), append(unread, "its power reading")
		}
		r.Conditions = append(r.Conditions, load.Condition{Kind: load.Unreadable,
			Cause: "no reading of " + strings.Join(what, " or ") + " has arrived on its current connection",
			Words: "Its charger has not yet sent " + strings.Join(unread, " or ")})
	}
	// REQ-LINK-ESTABLISHMENT-001.C2: reported once the configured time to
	// confirm it has passed on this link without confirmation.
	if !l.confirmed() && now.Sub(l.at) >= d.confirmTime {
		c := load.Condition{Kind: load.FailSafeUnconfirmed, Since: l.at,
			Cause: fmt.Sprintf("%s after its connection at %s: %s", d.confirmTime, l.at.Format(time.RFC3339), l.unconfirmedWhy())}
		if l.clockMismatched() {
			c.Words = "Its clock does not match the system's"
		}
		r.Conditions = append(r.Conditions, c)
	}
	return r
}

// satisfiedLocked is whether the vehicle is suspended by itself: the charger
// reports it suspended on this link, its fresh draw is at or below the
// configured tolerance by the one drawing rule, and the limit last sent was at
// or above the floor, so power was on offer. A missing status, a status from a
// former link, or a stale draw is never satisfied, so the core's freshness
// hold to the floor applies, and an unplugged, faulted or refused charger
// never is. The response-time wait is the decision core's, so the driver holds
// no timer (REQ-SELF-STOPPED-LOAD-001.C1, DEF-STALE-MEASUREMENT). The caller
// holds the driver's mutex.
func (d *Driver) satisfiedLocked(l *link, now time.Time) bool {
	if !l.readable() || l.status != "SuspendedEV" || l.refused || l.fault0 ||
		l.errorCode != "" && l.errorCode != "NoError" || !l.sent || l.sentA < d.floorA() {
		return false
	}
	b := site.Bounds{MaxAge: d.cfg.Draw.Freshness, Min: d.cfg.Draw.MinW, Max: d.cfg.Draw.MaxW}
	if !b.Fresh(l.draw, now) {
		return false
	}
	tol := continuous.Config{ToleranceW: d.toleranceA * d.cfg.VoltageAt(l.voltage, now)}
	return !tol.Drawing(l.draw.Value)
}

// reportedLocked is the identity the charger reported of itself, vendor,
// model and serial number, empty until it has reported it.
func (d *Driver) reportedLocked() string {
	if d.vendor == "" && d.model == "" && d.serial == "" {
		return ""
	}
	return d.vendor + " / " + d.model + " / " + d.serial
}

// identityLocked is the charger's identity as it gives it, with the charge
// point id it connects with.
func (d *Driver) identityLocked() string {
	var parts []string
	for _, s := range []string{d.vendor, d.model} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	if d.serial != "" {
		parts = append(parts, "serial "+d.serial)
	}
	parts = append(parts, "charge point "+d.id)
	return strings.Join(parts, ", ")
}

// plugged reports whether a connector status says a vehicle is connected.
func plugged(status string) bool {
	switch status {
	case "Preparing", "Charging", "SuspendedEV", "SuspendedEVSE", "Finishing":
		return true
	}
	return false
}

// reading is a measurement received at now, by the system's clock.
func reading(v float64, now time.Time) site.Reading {
	return site.Reading{Value: v, Received: now}
}

// floorA is the load's floor in amps now.
func (d *Driver) floorA() float64 { return math.Float64frombits(d.floorBits.Load()) }

// Reconfigure takes the load's floor from an entry put in force by an adopted
// proposal; its fail-safe level stays the declared lowest level
// (DEC-DEVICES-OWN-THEIR-FAIL-SAFE).
func (d *Driver) Reconfigure(l config.Load) { d.floorBits.Store(math.Float64bits(l.Floor)) }
