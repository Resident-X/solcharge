package ocpp

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/ocpp/ocppj"
)

// errTimeout is a call the charger did not answer within the call timeout;
// errClosed one cut short by the link closing; errWithheld one never sent,
// since what it was sent for no longer held when it would have gone out.
var (
	errTimeout  = errors.New("the charger did not answer in time")
	errClosed   = errors.New("the link closed")
	errWithheld = errors.New("not sent: the link or its establishment changed, or its fail-safe is not confirmed")
)

// callError is a call the charger answered with an error.
type callError struct{ code, desc string }

func (e *callError) Error() string { return fmt.Sprintf("the charger answered %s: %s", e.code, e.desc) }

// unsupported reports whether err is the charger saying it does not have the
// action at all.
func unsupported(err error) bool {
	var ce *callError
	return errors.As(err, &ce) && (ce.code == ocppj.NotImplemented || ce.code == ocppj.NotSupported)
}

// link is one connection from the charger: one link establishment. Its state
// is read and written under its driver's mutex; nothing of it is carried to
// the next link (REQ-LINK-ESTABLISHMENT-001.C4).
type link struct {
	d      *Driver
	ws     *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc
	kicks  chan struct{}
	// frames counts the frames written on this link, under the driver's mutex;
	// kicked counts the commands handed to its worker and not yet applied.
	frames int
	kicked atomic.Int32

	// at is when it was established, by the system's clock, renewed when
	// the charger boots again on it.
	at time.Time
	// gen counts its establishments; an establishment's outcome counts only
	// for the one it was made for.
	gen int

	// booted: a boot notification has arrived on it; begun: its
	// establishment has begun, so any boot not asked for is the charger
	// restarting; bootAsked: the establishment asked for a boot and is still
	// waiting on it, until bootDue once the charger accepted the request
	// (zero while the request is unanswered).
	booted, begun, bootAsked bool
	bootDue                  time.Time
	// clockSet: the charger's clock was set from the system's on it;
	// skewSeen: a timestamp within the tolerated skew has arrived since;
	// skewed: the latest timestamp was outside it.
	clockSet, skewSeen, skewed bool
	// established: its establishment has run; armed: the charger accepted
	// its fail-safe on it; failSafeWhy why not, while not.
	established, armed bool
	failSafeWhy        string
	triedAt            time.Time
	// missing names a capability the charger lacks, empty for none.
	missing string

	status, errorCode string
	statusSeen        bool
	fault0            bool // the whole charger reports a fault
	draw, voltage     site.Reading
	energy            site.Reading
	drawSeen          bool
	tx                int

	// The command: the latest passed (want, wanted), the level last sent
	// (sentA, sentAt, sent), whether the last was refused, and whether the
	// transaction was stopped as the fallback of a pause.
	want    load.Passed
	wanted  bool
	sentA   float64
	sentAt  time.Time
	sent    bool
	refused bool
	stopped bool

	// changedAt is when the limit in force was first sent, and pairing that
	// one reading offered under it differed, awaiting a second.
	changedAt time.Time
	pairing   bool
	// probe: the commissioning check sent the limit in force.
	probe bool

	// replaced: a new link is replacing it, so nothing more is written to it
	// (read and written under the driver's mutex).
	replaced bool

	// wmu is held across each frame's check that it may go out and its
	// write, and by whatever replaces the link or renews its establishment,
	// so no frame checked before either goes out after it
	// (REQ-LINK-ESTABLISHMENT-001.C3). It is taken before the driver's mutex.
	wmu sync.Mutex

	pmu     sync.Mutex
	seq     int
	pending map[string]chan ocppj.Message

	tmu      sync.Mutex
	watchdog clock.Timer
	ended    bool
}

func newLink(d *Driver, ws *websocket.Conn) *link {
	ctx, cancel := context.WithCancel(context.Background())
	return &link{d: d, ws: ws, ctx: ctx, cancel: cancel, kicks: make(chan struct{}, 1),
		pending: map[string]chan ocppj.Message{}}
}

// readable reports whether the charger's state and own draw have both been
// read on this link. It is unreadable only until the first of each arrives; a
// later stale draw is the core's freshness rule, which holds the floor
// (DEC-CHARGER-ADMISSION-AND-PAUSE). The caller holds the driver's mutex.
func (l *link) readable() bool { return l.statusSeen && l.drawSeen }

// confirmed reports whether the fail-safe is confirmed armed on this link:
// the charger accepted it here, and its clock, which every command's lapse is
// reckoned by, is known to within the tolerated skew: it was set from the
// system's and a timestamp within the skew has arrived since, so a charger
// that ignores the time it is given, or sends no timestamp that can be read,
// is never confirmed. The caller holds the driver's mutex.
func (l *link) confirmed() bool { return l.armed && l.clockSet && l.skewSeen && !l.skewed }

// unconfirmedWhy says why the fail-safe is not confirmed. The caller holds
// the driver's mutex.
func (l *link) unconfirmedWhy() string {
	switch {
	case !l.armed && l.failSafeWhy != "":
		return l.failSafeWhy
	case !l.armed:
		return "the charger has not accepted it"
	case l.skewed:
		return fmt.Sprintf("the charger's clock is more than %s from the system's, so when its limits lapse cannot be bounded", l.d.skew)
	case !l.clockSet:
		return "the charger's clock has not been set, so when its limits lapse cannot be bounded"
	default:
		return fmt.Sprintf("no timestamp within %s of the system's clock has arrived since the charger's clock was set, so when its limits lapse cannot be bounded", l.d.skew)
	}
}

// clockMismatched is whether a person can be told the charger's clock is why
// its fail-safe is unconfirmed: it accepted its fail-safe, and a timestamp
// outside the tolerated skew has arrived. A clock not yet set, or no readable
// timestamp, shows no mismatch (OBL-USABILITY-001.C1). The caller holds the
// driver's mutex.
func (l *link) clockMismatched() bool { return l.armed && l.skewed }

// judgeFrom restarts the judgement of offered readings where the fail-safe has
// just become confirmed, was being whether it was: until then the charger may
// hold its fail-safe in place of the limit in force, so it has its response time
// from now to apply that limit. The caller holds the driver's mutex.
func (l *link) judgeFrom(was bool, now time.Time) {
	if !was && l.confirmed() {
		l.changedAt, l.pairing = now, false
	}
}

// current reports whether l is still its driver's link. The caller holds the
// driver's mutex.
func (l *link) current() bool { return l.d.cur == l && !l.replaced }

func (l *link) kick() {
	// Counted before it is handed over, so no moment between the hand-over
	// and the worker's apply reads as nothing pending (PER-MAINTAINER-001.C2).
	l.kicked.Add(1)
	select {
	case l.kicks <- struct{}{}:
	default:
		l.kicked.Add(-1) // one is already waiting and covers this one
	}
	if l.ctx.Err() != nil {
		l.kicked.Store(0) // the worker has gone or is going: nothing will apply it
	}
}

// close drops the link at once.
func (l *link) close() {
	l.cancel()
	_ = l.ws.CloseNow()
}

// end is the link gone: it stops being the driver's link.
func (l *link) end() {
	l.close()
	l.tmu.Lock()
	l.ended = true
	if l.watchdog != nil {
		l.watchdog.Stop()
	}
	l.tmu.Unlock()
	d := l.d
	d.mu.Lock()
	was := d.cur == l && !l.replaced
	if was {
		d.cur = nil
	}
	d.mu.Unlock()
	if was {
		d.c.say("charger %s (load %s) disconnected", d.id, d.name)
	}
}

// touch re-arms the watchdog that drops a link silent for the link timeout,
// so the charger connects again.
func (l *link) touch() {
	l.tmu.Lock()
	defer l.tmu.Unlock()
	if l.ended {
		return
	}
	if l.watchdog != nil {
		l.watchdog.Stop()
	}
	l.watchdog = l.d.c.clk.AfterFunc(l.d.c.tuning.LinkTimeout, func() {
		l.d.c.say("charger %s (load %s) has been silent for %s; its connection is dropped", l.d.id, l.d.name, l.d.c.tuning.LinkTimeout)
		l.close()
	})
}

// read reads the charger's frames until the link ends. A frame that cannot be
// read is answered, where it is a call, and otherwise ignored; it never ends
// the link or panics the driver (DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM).
func (l *link) read() {
	defer l.end()
	l.touch()
	for {
		_, data, err := l.ws.Read(l.ctx)
		if err != nil {
			return
		}
		m, perr := ocppj.Parse(data)
		isCall := m.Type == ocppj.Call && (perr == nil || m.ID != "")
		d := l.d
		d.mu.Lock()
		if !l.current() {
			d.mu.Unlock()
			return // replaced: never read again
		}
		d.in++
		if isCall {
			d.busy++ // pending until its answer is written
		}
		d.lastFrame = d.c.clk.Now()
		d.mu.Unlock()
		l.touch()
		if isCall {
			l.answerCall(m, perr)
			continue
		}
		if perr != nil {
			continue
		}
		l.pmu.Lock()
		ch := l.pending[m.ID]
		delete(l.pending, m.ID)
		l.pmu.Unlock()
		if ch != nil {
			ch <- m
		}
	}
}

// answerCall answers a charge-point call (or its malformed frame) and then
// ends its busy mark, so a call received counts as under way until its
// answer is written or the link is gone.
func (l *link) answerCall(m ocppj.Message, perr error) {
	defer func() {
		d := l.d
		d.mu.Lock()
		d.busy--
		d.mu.Unlock()
	}()
	if perr != nil {
		l.write(ocppj.EncodeError(m.ID, ocppj.FormationViolation, perr.Error()), nil)
		return
	}
	l.write(l.answer(m), nil)
}

// write sends one frame on the link, only while it is still the driver's
// current link and, where ok is given, ok holds; it reports whether it sent
// it. The check and the write are made under the link's write lock, so a
// frame never goes out after the link is replaced or its establishment
// renewed (REQ-LINK-ESTABLISHMENT-001.C3); ok is judged under the driver's
// mutex.
func (l *link) write(b []byte, ok func() bool) bool {
	l.wmu.Lock()
	defer l.wmu.Unlock()
	d := l.d
	d.mu.Lock()
	send := l.current() && l.ctx.Err() == nil && (ok == nil || ok())
	if send {
		d.out++
		l.frames++
	}
	d.mu.Unlock()
	if !send {
		return false // a replaced link is never written to
	}
	ctx, cancel := context.WithTimeout(l.ctx, 10*time.Second)
	defer cancel()
	if err := l.ws.Write(ctx, websocket.MessageText, b); err != nil {
		l.close()
	}
	return true
}

// call sends one call and waits for its answer, within the configured call
// timeout. Only the link's worker calls, so there is one call at a time. A
// call whose ok no longer holds when it would go out is never sent
// ([errWithheld]).
func (l *link) call(action string, req, resp any, ok func() bool) error {
	l.pmu.Lock()
	l.seq++
	id := strconv.Itoa(l.seq)
	ch := make(chan ocppj.Message, 1)
	l.pending[id] = ch
	l.pmu.Unlock()
	defer func() {
		l.pmu.Lock()
		delete(l.pending, id)
		l.pmu.Unlock()
	}()
	b, err := ocppj.EncodeCall(id, action, req)
	if err != nil {
		return err
	}
	timeout := make(chan struct{})
	t := l.d.c.clk.AfterFunc(l.d.c.tuning.CallTimeout, func() { close(timeout) })
	defer t.Stop()
	if !l.write(b, ok) {
		return errWithheld
	}
	select {
	case m := <-ch:
		if m.Type == ocppj.CallError {
			return &callError{code: m.Code, desc: m.Description}
		}
		if resp != nil {
			return ocppj.Decode(m.Payload, resp)
		}
		return nil
	case <-timeout:
		return errTimeout
	case <-l.ctx.Done():
		return errClosed
	}
}

// answer is the answer to a call from the charger. An action it does not know
// is answered as not implemented and the link kept; unknown fields are
// ignored (DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM).
func (l *link) answer(m ocppj.Message) []byte {
	d := l.d
	now := d.c.clk.Now()
	bad := func(err error) []byte { return ocppj.EncodeError(m.ID, ocppj.FormationViolation, err.Error()) }
	ok := func(payload any) []byte {
		b, err := ocppj.EncodeResult(m.ID, payload)
		if err != nil {
			return ocppj.EncodeError(m.ID, ocppj.ProtocolError, err.Error())
		}
		return b
	}
	switch m.Action {
	case ocppj.BootNotification:
		var req ocppj.BootNotificationReq
		if err := ocppj.Decode(m.Payload, &req); err != nil {
			return bad(err)
		}
		// The write lock first: no frame checked against the establishment
		// before a renewal goes out after it (REQ-LINK-ESTABLISHMENT-001.C3).
		l.wmu.Lock()
		d.mu.Lock()
		d.vendor, d.model, d.serial = req.ChargePointVendor, req.ChargePointModel, req.ChargePointSerialNumber
		// REQ-LINK-ESTABLISHMENT-001.C3, DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE:
		// any boot after the establishment began is the charger restarting, a
		// new establishment, unless it answers a boot the establishment asked
		// for and is still waiting on.
		asked := l.bootAsked && (l.bootDue.IsZero() || !now.After(l.bootDue))
		if l.begun && !asked {
			l.renewLocked()
		}
		l.booted, l.bootAsked, l.bootDue, l.clockSet = true, false, time.Time{}, true
		d.mu.Unlock()
		l.wmu.Unlock()
		interval := max(1, int(d.c.tuning.LinkTimeout/3/time.Second))
		return ok(ocppj.BootNotificationConf{Status: "Accepted", CurrentTime: ocppj.Time(now), Interval: interval})
	case ocppj.Heartbeat:
		d.mu.Lock()
		l.clockSet = true
		d.mu.Unlock()
		return ok(ocppj.HeartbeatConf{CurrentTime: ocppj.Time(now)})
	case ocppj.StatusNotification:
		var req ocppj.StatusNotificationReq
		if err := ocppj.Decode(m.Payload, &req); err != nil {
			return bad(err)
		}
		d.mu.Lock()
		l.stamp(req.Timestamp, now)
		if req.ConnectorID == 0 {
			l.fault0 = req.Status == "Faulted"
		} else {
			l.status, l.errorCode, l.statusSeen = req.Status, req.ErrorCode, true
		}
		d.mu.Unlock()
		l.kick()
		return ok(struct{}{})
	case ocppj.MeterValues:
		var req ocppj.MeterValuesReq
		if err := ocppj.Decode(m.Payload, &req); err != nil {
			return bad(err)
		}
		d.mu.Lock()
		l.meter(req, now)
		d.mu.Unlock()
		l.kick()
		return ok(struct{}{})
	case ocppj.StartTransaction:
		var req ocppj.StartTransactionReq
		if err := ocppj.Decode(m.Payload, &req); err != nil {
			return bad(err)
		}
		d.mu.Lock()
		l.stamp(req.Timestamp, now)
		d.nextTx++
		l.tx = d.nextTx
		tx := l.tx
		d.mu.Unlock()
		return ok(ocppj.StartTransactionConf{IDTagInfo: ocppj.IDTagInfo{Status: "Accepted"}, TransactionID: tx})
	case ocppj.StopTransaction:
		var req ocppj.StopTransactionReq
		if err := ocppj.Decode(m.Payload, &req); err != nil {
			return bad(err)
		}
		d.mu.Lock()
		l.stamp(req.Timestamp, now)
		if int(req.TransactionID) == l.tx {
			l.tx = 0
		}
		d.mu.Unlock()
		return ok(ocppj.AuthorizeConf{IDTagInfo: ocppj.IDTagInfo{Status: "Accepted"}})
	case ocppj.Authorize:
		return ok(ocppj.AuthorizeConf{IDTagInfo: ocppj.IDTagInfo{Status: "Accepted"}})
	case "FirmwareStatusNotification", "DiagnosticsStatusNotification":
		return ok(struct{}{})
	}
	return ocppj.EncodeError(m.ID, ocppj.NotImplemented, "action "+m.Action+" is not implemented")
}

// renewLocked starts a new establishment on the link: its time is renewed and
// nothing read or confirmed on it before is kept
// (REQ-LINK-ESTABLISHMENT-001.C4). The caller holds the driver's mutex.
func (l *link) renewLocked() {
	l.gen++
	l.at = l.d.nextLinkLocked()
	l.booted, l.begun, l.bootAsked, l.bootDue = false, false, false, time.Time{}
	l.clockSet, l.skewSeen, l.skewed = false, false, false
	l.established, l.armed, l.failSafeWhy, l.triedAt, l.missing = false, false, "", time.Time{}, ""
	l.status, l.errorCode, l.statusSeen, l.fault0 = "", "", false, false
	l.draw, l.voltage, l.energy, l.drawSeen, l.tx = site.Reading{}, site.Reading{}, site.Reading{}, false, 0
	l.want, l.wanted, l.sentA, l.sentAt, l.sent, l.refused, l.stopped = load.Passed{}, false, 0, time.Time{}, false, false, false
	l.changedAt, l.pairing, l.probe = time.Time{}, false, false
	l.kick()
}

// stamp judges the charger's clock by a timestamp it sent, against the
// system's at receipt. Only a timestamp that can be read, within the
// tolerated skew, after the charger's clock was set, counts as proof its
// clock is bounded; a missing or unreadable one proves nothing. The caller
// holds the driver's mutex.
func (l *link) stamp(ts string, now time.Time) {
	t, ok := ocppj.ParseTime(ts)
	if !ok {
		return
	}
	was := l.confirmed()
	defer l.judgeFrom(was, now)
	skew := t.Sub(now)
	l.skewed = skew > l.d.skew || skew < -l.d.skew
	l.skewSeen = l.skewSeen || !l.skewed && l.clockSet
}

// meter reads a charger's sampled values, received at now: its own draw
// (power, or current at the voltage it gives), the voltage and the energy
// register. A value that is not a finite number is not a reading. Where a
// charger samples a measurand both as a total and per phase, the total is
// taken; where only per phase, the draw is the sum over the phases and the
// voltage their mean, so a charger that reports per phase is never counted at
// one phase's draw. The caller holds the driver's mutex.
func (l *link) meter(req ocppj.MeterValuesReq, now time.Time) {
	if req.TransactionID != nil && *req.TransactionID > 0 {
		l.tx = int(*req.TransactionID)
	}
	for _, mv := range req.MeterValue {
		l.stamp(mv.Timestamp, now)
		var power, current, volts, offered sample
		for _, sv := range mv.SampledValue {
			if !sv.Value.Valid {
				continue
			}
			v := sv.Value.V
			switch sv.Measurand {
			case ocppj.Power:
				if sv.Unit == "kW" {
					v *= 1000
				}
				power.add(sv.Phase, v)
			case ocppj.Current:
				current.add(sv.Phase, v)
			case ocppj.Offered:
				offered.add(sv.Phase, v)
			case ocppj.Voltage:
				volts.add(sv.Phase, v)
			case ocppj.Energy, "":
				if sv.Unit == "kWh" {
					v *= 1000
				}
				l.energy = reading(v, now)
			}
		}
		v, haveVolts := volts.mean()
		if haveVolts {
			l.voltage = reading(v, now)
		}
		if p, ok := power.sum(); ok {
			l.draw, l.drawSeen = reading(p, now), true
		} else if a, ok := current.sum(); ok && haveVolts {
			l.draw, l.drawSeen = reading(a*v, now), true
		}
		if a, ok := offered.mean(); ok {
			// Judged at when it was sampled, where the charger says, so a
			// queued reading sent late counts for no later limit.
			at := now
			if t, ok := ocppj.ParseTime(mv.Timestamp); ok && t.Before(now) {
				at = t
			}
			// A charger whose limit has lapsed, by its own clock, offers its
			// fail-safe, which is no disagreement
			// (DEC-RUNTIME-RESOLUTION-FROM-WHAT-THE-DEVICE-REPORTS).
			own := at
			if t, ok := ocppj.ParseTime(mv.Timestamp); ok {
				own = t
			}
			if l.sent && !own.Before(l.sentAt.Truncate(time.Second).Add(l.d.lapse().Truncate(time.Second))) {
				l.pairing = false
			} else {
				l.offered(a, at)
			}
		}
	}
}

// sample is one measurand of one meter value: its unphased total, where
// given, and its per-phase values.
type sample struct {
	total     float64
	haveTotal bool
	phases    map[string]float64
}

// add takes a value sampled on phase, empty for the total. Only the line
// phases (L1, L2, L3, alone or to neutral) are phases of the draw; a neutral
// or line-to-line value is not one.
func (s *sample) add(phase string, v float64) {
	if phase == "" {
		s.total, s.haveTotal = v, true
		return
	}
	line := strings.TrimSuffix(phase, "-N")
	if line != "L1" && line != "L2" && line != "L3" {
		return
	}
	if s.phases == nil {
		s.phases = map[string]float64{}
	}
	s.phases[line] = v
}

// sum is the total, else the sum over the phases.
func (s *sample) sum() (float64, bool) {
	if s.haveTotal {
		return s.total, true
	}
	t := 0.0
	for _, v := range s.phases {
		t += v
	}
	return t, len(s.phases) > 0
}

// mean is the total, else the mean over the phases.
func (s *sample) mean() (float64, bool) {
	t, ok := s.sum()
	if ok && !s.haveTotal {
		t /= float64(len(s.phases))
	}
	return t, ok
}

// work establishes the link, then sends each command in turn until it ends.
func (l *link) work(started func()) {
	// However the worker leaves, no command is left counted as pending: the
	// count never stays above zero once nothing will apply it
	// (PER-MAINTAINER-001.C2).
	defer l.kicked.Store(0)
	func() {
		defer started()
		l.establish()
	}()
	for {
		select {
		case <-l.ctx.Done():
			return
		case <-l.kicks:
			l.applyCounted()
		}
	}
}

// applyCounted applies the waiting command and, even if the apply does not
// return normally, takes it off the pending count.
func (l *link) applyCounted() {
	defer l.kicked.Add(-1)
	l.apply()
}

// begin marks a call under way, for tests that wait for the link to settle;
// the returned func ends it.
func (l *link) begin() func() {
	d := l.d
	d.mu.Lock()
	d.busy++
	d.mu.Unlock()
	return func() {
		d.mu.Lock()
		d.busy--
		d.mu.Unlock()
	}
}

// establish runs one link establishment (REQ-LINK-ESTABLISHMENT-001): first
// the fail-safe is armed ([link.arm]), so the charger is never left without a
// floor-level limit; then its clock and identity, where it has not booted on
// this link, and its readings are asked for. A charger that has no smart
// charging lacks a capability its declaration relies on and is reported,
// never commanded.
func (l *link) establish() {
	defer l.begin()()
	d := l.d
	d.mu.Lock()
	gen, booted := l.gen, l.booted
	l.begun = true
	l.triedAt = d.c.clk.Now()
	d.mu.Unlock()
	same := func() bool { return l.gen == gen }
	one := 1
	l.arm(gen)
	if !booted {
		l.askBoot(gen)
	}
	interval := strconv.Itoa(max(1, int(d.c.tuning.ReportInterval/time.Second)))
	_ = l.call(ocppj.ChangeConfiguration, ocppj.ChangeConfigurationReq{Key: ocppj.MeterValueSampleInterval, Value: interval}, nil, same)
	// The offered current is what a disagreeing charger is observed from
	// (DEC-RUNTIME-RESOLUTION-FROM-WHAT-THE-DEVICE-REPORTS); a charger that
	// does not take the longer list is asked again without it.
	readings := ocppj.Power + "," + ocppj.Current + "," + ocppj.Voltage + "," + ocppj.Energy
	var asked ocppj.StatusConf
	err := l.call(ocppj.ChangeConfiguration, ocppj.ChangeConfigurationReq{Key: ocppj.MeterValuesSampledData,
		Value: readings + "," + ocppj.Offered}, &asked, same)
	if err != nil || asked.Status != "Accepted" && asked.Status != "RebootRequired" {
		_ = l.call(ocppj.ChangeConfiguration, ocppj.ChangeConfigurationReq{Key: ocppj.MeterValuesSampledData,
			Value: readings}, nil, same)
	}
	_ = l.call(ocppj.TriggerMessage, ocppj.TriggerMessageReq{RequestedMessage: ocppj.StatusNotification, ConnectorID: &one}, nil, same)
	_ = l.call(ocppj.TriggerMessage, ocppj.TriggerMessageReq{RequestedMessage: ocppj.MeterValues, ConnectorID: &one}, nil, same)
	d.mu.Lock()
	if l.gen == gen {
		l.established = true
	}
	d.mu.Unlock()
}

// askBoot asks the charger for a boot notification on the establishment gen,
// for its clock and identity. While the request is unanswered, and for the
// call timeout after the charger accepts it, the next boot is the one asked
// for; a request refused, failed or unanswered asks for nothing, so a later
// boot is the charger restarting (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
func (l *link) askBoot(gen int) {
	d := l.d
	d.mu.Lock()
	if l.gen != gen {
		d.mu.Unlock()
		return
	}
	l.bootAsked, l.bootDue = true, time.Time{}
	d.mu.Unlock()
	var conf ocppj.StatusConf
	err := l.call(ocppj.TriggerMessage, ocppj.TriggerMessageReq{RequestedMessage: ocppj.BootNotification}, &conf,
		func() bool { return l.gen == gen })
	now := d.c.clk.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	if l.gen != gen || !l.bootAsked {
		return // renewed, or the boot asked for has arrived
	}
	if err != nil || conf.Status != "Accepted" {
		l.bootAsked = false
		return
	}
	l.bootDue = now.Add(d.c.tuning.CallTimeout)
}

// failed records a call of the establishment that failed: an action the
// charger does not have is a missing capability, ended only by a new link;
// any other failure leaves the fail-safe unconfirmed, to be tried again.
func (l *link) failed(gen int, what string, err error) {
	d := l.d
	d.mu.Lock()
	defer d.mu.Unlock()
	if l.gen != gen {
		return
	}
	if unsupported(err) {
		l.missing = "it does not support smart charging (" + what + ": " + err.Error() + ")"
		return
	}
	l.failSafeWhy = what + " failed: " + err.Error()
}

// unconfirmed records why the fail-safe is not confirmed on the
// establishment gen, where that is still the link's.
func (l *link) unconfirmed(gen int, why string) {
	d := l.d
	d.mu.Lock()
	defer d.mu.Unlock()
	if l.gen == gen {
		l.failSafeWhy = why
	}
}

// arm arms the charger's fail-safe on the establishment gen, in the order
// DEC-CHARGER-ADMISSION-AND-PAUSE sets, so the charger is never left without
// a floor-level limit (REQ-LINK-ESTABLISHMENT-001.C2, .C4):
//
//  1. its own default limit, at no more than its floor, is installed as its
//     fail-safe: a default profile at stack level 0 on connector 0, with no
//     end and no clock to lapse by, replacing whatever sits there;
//  2. the highest stack level it takes is read from ChargeProfileMaxStackLevel,
//     and its connectors from NumberOfConnectors; a charger that does not
//     report the first lacks smart charging and is reported, never commanded;
//  3. every transaction profile is cleared, then every default profile above
//     stack level 0 on every connector, a level at a time, and the default
//     profile at stack level 0 on each connector other than connector 0, so
//     no request can remove the fail-safe itself.
//
// It is armed only when the install was accepted and every clear answered on
// this link; a refusal, a timeout or the link dropping on the way leaves it
// unconfirmed, with the fail-safe, or the floor-level limit kept from before,
// still in place.
func (l *link) arm(gen int) {
	d := l.d
	same := func() bool { return l.gen == gen }
	var conf ocppj.StatusConf
	err := l.call(ocppj.SetChargingProfile, ocppj.SetChargingProfileReq{ConnectorID: 0,
		CsChargingProfiles: ocppj.ChargingProfile{ChargingProfileID: failSafeProfileID, StackLevel: 0,
			ChargingProfilePurpose: ocppj.TxDefaultProfile, ChargingProfileKind: ocppj.Relative,
			ChargingSchedule: ocppj.ChargingSchedule{ChargingRateUnit: "A",
				ChargingSchedulePeriod: []ocppj.ChargingSchedulePeriod{{StartPeriod: 0, Limit: d.failSafeA}}}}}, &conf, same)
	if err != nil {
		l.failed(gen, "installing its fail-safe", err)
		return
	}
	if conf.Status != "Accepted" {
		l.unconfirmed(gen, fmt.Sprintf("the charger answered %q to its fail-safe", conf.Status))
		return
	}
	var cfg ocppj.GetConfigurationConf
	if err := l.call(ocppj.GetConfiguration, ocppj.GetConfigurationReq{
		Key: []string{ocppj.ChargeProfileMaxStackLevel, ocppj.NumberOfConnectors}}, &cfg, same); err != nil {
		l.failed(gen, "reading its configuration", err)
		return
	}
	lacking := func(key string) {
		d.mu.Lock()
		if l.gen == gen {
			l.missing = "it does not support smart charging: it reports no valid " + key
		}
		d.mu.Unlock()
	}
	top, ok := configured(cfg, ocppj.ChargeProfileMaxStackLevel, minStackLevel, maxStackLevel)
	if !ok {
		lacking(ocppj.ChargeProfileMaxStackLevel)
		return
	}
	connectors, ok := configured(cfg, ocppj.NumberOfConnectors, minConnectors, maxConnectors)
	if !ok {
		lacking(ocppj.NumberOfConnectors)
		return
	}
	zero := 0
	clears := []ocppj.ClearChargingProfileReq{{ChargingProfilePurpose: ocppj.TxProfile}}
	for k := 1; k <= top; k++ {
		clears = append(clears, ocppj.ClearChargingProfileReq{ChargingProfilePurpose: ocppj.TxDefaultProfile, StackLevel: &k})
	}
	for c := 1; c <= connectors; c++ {
		clears = append(clears, ocppj.ClearChargingProfileReq{ConnectorID: &c, ChargingProfilePurpose: ocppj.TxDefaultProfile, StackLevel: &zero})
	}
	// The clears take the command in force with them, however far they get, so
	// none is taken as sent afterwards: it is sent again, and no reading of the
	// fail-safe in its place counts against it
	// (DEC-RUNTIME-RESOLUTION-FROM-WHAT-THE-DEVICE-REPORTS).
	defer func() {
		d.mu.Lock()
		if l.gen == gen {
			l.sent = false
		}
		d.mu.Unlock()
		l.kick()
	}()
	for _, req := range clears {
		var conf ocppj.StatusConf
		if err := l.call(ocppj.ClearChargingProfile, req, &conf, same); err != nil {
			l.failed(gen, "clearing the charging profiles it kept", err)
			return
		}
		if conf.Status != "Accepted" && conf.Status != "Unknown" {
			l.unconfirmed(gen, fmt.Sprintf("the charger answered %q to clearing the charging profiles it kept", conf.Status))
			return
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if l.gen == gen && l.current() {
		was := l.confirmed()
		l.armed = true
		l.judgeFrom(was, d.c.clk.Now())
	}
}

// The bounds on what a charger may report as its highest stack level and its
// connector count (DEC-CHARGER-ADMISSION-AND-PAUSE): the clears sent at
// establishment are one per level and per connector, so a value outside
// these is not believed, and the charger is treated as lacking smart charging,
// never looped over.
const (
	minStackLevel, maxStackLevel = 1, 32
	minConnectors, maxConnectors = 1, 16
)

// configured is the whole number from least to most that cfg gives for key; not
// ok where it gives none, or one outside that range.
func configured(cfg ocppj.GetConfigurationConf, key string, least, most int) (int, bool) {
	for _, kv := range cfg.ConfigurationKey {
		if kv.Key != key || kv.Value == nil {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(*kv.Value))
		return n, err == nil && n >= least && n <= most
	}
	return 0, false
}

// apply sends the latest command the gate passed, if it is still within its
// deadline: a command is sent once, and repeated only to refresh it before it
// lapses, never beyond the decision it passed for
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE). Nothing is sent before the
// establishment has run, nor to a charger that cannot be read or lacks a
// capability; a command is sent, and re-sent, only on the link establishment
// the gate judged it against (DEC-CHARGER-ADMISSION-AND-PAUSE).
func (l *link) apply() {
	defer l.begin()()
	d := l.d
	now := d.c.clk.Now()
	d.mu.Lock()
	gen, at := l.gen, l.at
	established, armed, missing := l.established, l.armed, l.missing
	retry := now.Sub(l.triedAt) >= d.c.tuning.CallTimeout
	d.mu.Unlock()
	if missing != "" {
		return
	}
	if !established {
		if retry {
			l.establish()
		}
		return
	}
	if !armed && retry {
		d.mu.Lock()
		l.triedAt = now
		d.mu.Unlock()
		l.arm(gen)
	}
	d.mu.Lock()
	p, wanted, readable := l.want, l.wanted, l.readable()
	d.mu.Unlock()
	if !wanted || !readable || d.AcceptsOn(p, at) != nil {
		return
	}
	// The binding judges the command again as each frame goes out, so a
	// command superseded or past its deadline while this one waited is never
	// sent (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
	ok := func() bool { return d.AcceptsOn(p, at) == nil }
	d.mu.Lock()
	l.probe = p.ByCheck()
	d.mu.Unlock()
	cmd := p.Command()
	if floorA, hold := p.HoldAtFloor(); hold {
		// DEC-CHARGER-ADMISSION-AND-PAUSE: the one case the driver applies
		// other than as passed: a pause for want of surplus, held at the floor.
		l.limit(gen, at, floorA, ok)
		return
	}
	switch cmd.Kind {
	case load.None:
		// Nothing is sent: the fail-safe governs once the last limit lapses.
	case load.Keep:
		l.limit(gen, at, p.Level(), ok)
	default:
		if !(cmd.W > 0) {
			l.pause(gen, at, ok)
			return
		}
		// DEC-CHARGER-ADMISSION-AND-PAUSE: a start is withheld with the
		// command it would carry, so no transaction is started for a level
		// above the floor while the fail-safe is unconfirmed.
		d.mu.Lock()
		withhold := p.Level() > d.floorA() && !l.confirmed()
		if withhold {
			l.withheldLocked(gen, at)
		}
		d.mu.Unlock()
		if withhold {
			return
		}
		l.start(gen, at, ok)
		l.limit(gen, at, p.Level(), ok)
	}
}

// on reports whether the link is still on the establishment gen, made at at.
// The caller holds the driver's mutex.
func (l *link) on(gen int, at time.Time) bool { return l.gen == gen && l.at.Equal(at) }

// limit sends a limit of a amps on the establishment gen, made at at, where
// it differs from the last sent, or the last is due a refresh, and only while
// passed, the binding's judgement of the command it carries, holds as it goes
// out. Every limit lapses to the fail-safe within the declared
// fail-safe time unless refreshed. A limit above the floor is sent only while
// the fail-safe is confirmed on this link, judged again as it goes out: one
// that is not is never sent nor turned into a lower one, but reported as not
// delivered, and the charger stays at its fail-safe, at no more than the floor
// (DEC-CHARGER-ADMISSION-AND-PAUSE, REQ-LINK-ESTABLISHMENT-001.C2). It reports
// whether the charger accepted it.
func (l *link) limit(gen int, at time.Time, a float64, passed func() bool) bool {
	d := l.d
	now := d.c.clk.Now()
	d.mu.Lock()
	if a > d.floorA() && !l.confirmed() {
		l.withheldLocked(gen, at)
		d.mu.Unlock()
		return false
	}
	due := !l.sent || l.sentA != a || (!d.unrefreshed && now.Sub(l.sentAt) >= d.refresh())
	accepted := !l.refused
	d.mu.Unlock()
	if !due {
		return accepted
	}
	// The profile starts the tolerated skew (in whole seconds, rounded up)
	// before now, so a charger whose clock is behind by up to the skew has it in
	// force at once and not after the profile it replaced has gone; its
	// lapse period is that much later, so the instant it lapses is the lapse after
	// the time it is sent, whatever the charger's offset
	// (DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM).
	back := (d.skew + time.Second - 1) / time.Second * time.Second
	lapse := int(d.lapse()/time.Second) + int(back/time.Second)
	var conf ocppj.StatusConf
	err := l.call(ocppj.SetChargingProfile, ocppj.SetChargingProfileReq{ConnectorID: 0,
		CsChargingProfiles: ocppj.ChargingProfile{ChargingProfileID: commandProfileID, StackLevel: 1,
			ChargingProfilePurpose: ocppj.TxDefaultProfile, ChargingProfileKind: ocppj.Absolute,
			ChargingSchedule: ocppj.ChargingSchedule{StartSchedule: ocppj.Time(now.Add(-back)), ChargingRateUnit: "A",
				ChargingSchedulePeriod: []ocppj.ChargingSchedulePeriod{{StartPeriod: 0, Limit: a},
					{StartPeriod: lapse, Limit: d.failSafeA}}}}}, &conf,
		func() bool { return l.on(gen, at) && (a <= d.floorA() || l.confirmed()) && passed() })
	d.mu.Lock()
	defer d.mu.Unlock()
	if errors.Is(err, errWithheld) {
		l.withheldLocked(gen, at)
		return false
	}
	if l.gen != gen {
		return false
	}
	if unsupported(err) {
		l.missing = "it does not support smart charging (setting a limit: " + err.Error() + ")"
		return false
	}
	// A limit whose last sending may have lapsed on the charger, its clock
	// ahead by up to the skew, is applied afresh, so it has its response time
	// again.
	if !l.sent || l.sentA != a || l.refused || now.Sub(l.sentAt) >= d.lapse()-d.skew {
		// A new limit starts the pair of offered readings again.
		l.changedAt, l.pairing = now, false
	}
	l.sent, l.sentA, l.sentAt = true, a, now
	l.refused = err != nil || conf.Status != "Accepted"
	var ce *callError
	// Only the charger's own rejection counts, not a call left unanswered.
	if !l.probe && l.refused && (err == nil || errors.As(err, &ce)) {
		d.disagreedLocked()
	}
	return !l.refused
}

// withheldLocked records a command not sent on the establishment gen, made
// at at, where that is still the link's: the command is reported not
// delivered, so the core never believes a level the charger did not receive.
// The core may read that as a refusal, the conservative reading
// (DEC-CHARGER-ADMISSION-AND-PAUSE). The caller holds the driver's mutex.
func (l *link) withheldLocked(gen int, at time.Time) {
	if l.on(gen, at) {
		l.refused = true
	}
}

// pause pauses the charger by a zero-amp limit and, only where it does not
// honour that, by stopping its transaction (DEC-CHARGER-ADMISSION-AND-PAUSE).
// Not honoured is its refusing or erroring the zero limit; a charger that
// accepts it but keeps drawing is left to the core's measured-draw judgement.
func (l *link) pause(gen int, at time.Time, passed func() bool) {
	if l.limit(gen, at, 0, passed) {
		return
	}
	d := l.d
	d.mu.Lock()
	tx, stopped := l.tx, l.stopped
	d.mu.Unlock()
	if tx == 0 || stopped {
		return
	}
	var conf ocppj.StatusConf
	if err := l.call(ocppj.RemoteStopTransaction, ocppj.RemoteStopTransactionReq{TransactionID: tx}, &conf,
		func() bool { return l.on(gen, at) && passed() }); err != nil {
		return
	}
	d.mu.Lock()
	if l.gen == gen && conf.Status == "Accepted" {
		l.stopped = true
	}
	d.mu.Unlock()
}

// start starts a transaction again after the fallback of a pause stopped it:
// the command to run that asks for it is a start the core and the gate
// judged like any other.
func (l *link) start(gen int, at time.Time, passed func() bool) {
	d := l.d
	d.mu.Lock()
	stopped := l.stopped
	d.mu.Unlock()
	if !stopped {
		return
	}
	var conf ocppj.StatusConf
	one := 1
	if err := l.call(ocppj.RemoteStartTransaction, ocppj.RemoteStartTransactionReq{ConnectorID: &one, IDTag: "solcharge"}, &conf,
		func() bool { return l.on(gen, at) && passed() }); err != nil {
		return
	}
	d.mu.Lock()
	if l.gen == gen && conf.Status == "Accepted" {
		l.stopped = false
	}
	d.mu.Unlock()
}
