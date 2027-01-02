package core

import (
	"math"
	"strings"
	"time"

	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/plain"
	"github.com/Resident-X/solcharge/internal/core/protect"
)

// Room is the draw a limit leaves a load, in watts; unset for no limit.
type Room struct {
	Set bool
	W   float64
}

// MaxSource is what sets the most a load may be commanded to.
type MaxSource int

// The maxima, in the order one is named where two give the same level.
const (
	MaxByLoadLimit MaxSource = iota
	MaxBySiteLimit
	MaxByDevice
)

// The names a limit on a forced run goes by (OBL-USABILITY-001.C2).
const (
	limitLoadHard   = "the load's hard limit"
	limitSiteHard   = "the site's hard limit"
	limitDevice     = "the device's maximum"
	limitSiteImport = "the site's import limit"
	limitPeakCap    = "the policy's peak-import cap"
)

// ForcedLimit is the limit that holds a forced run below its power
// (DEF-FORCED-RUN). Its zero value is none.
type ForcedLimit struct {
	// By names the limit; empty for none.
	By string
	// LevelW is the level the run runs at, zero where it does not run.
	LevelW float64
	// Scheduled is whether the run is the standing policy's scheduled one and
	// not a one-off request.
	Scheduled bool
	// Holder says what other load holds the room and what ends the wait,
	// empty where none does.
	Holder string
}

// Holds reports whether a limit holds the run.
func (l ForcedLimit) Holds() bool { return l.By != "" }

// Words says that the run is limited, to what and by which limit, or that it
// does not run and which limit holds it (REQ-LIMITED-FORCED-RUN-002.C1).
func (l ForcedLimit) Words() string {
	s := "The forced run is limited to " + plain.Power(math.Round(l.LevelW)) + " by " + l.By + "."
	if !(l.LevelW > 0) {
		s = "The forced run is not running. " + strings.ToUpper(l.By[:1]) + l.By[1:] + " leaves no room for it."
	}
	if l.Holder != "" {
		s += " " + plain.Sentence(l.Holder)
	}
	return s
}

// failSafeOffWords is the unconfirmed fail-safe's reason where the site's hard
// limit leaves no room for the load's floor.
const failSafeOffWords = "The load's fail-safe is not confirmed. It is off."

// wattTolerance forgives the rounding error of a level worked out in watts.
const wattTolerance = 1e-6

// runPowerW is the power of a forced run of the guaranteed draw g: the
// requested power at the load's own step, whatever the load's maximum.
func (cfg Config) runPowerW(ctl continuous.Config, g float64) float64 {
	if cfg.Kind == KindOnOff {
		return cfg.Load.OnW
	}
	ctl.MaxW = math.Inf(1)
	return ctl.GuaranteedLevel(g)
}

// fitW is the highest level the load can be given within room watts: a whole
// step of it, the floor where only that fits, and off where the floor does not
// (REQ-LIMITED-FORCED-RUN-001.C3).
func (cfg Config) fitW(ctl continuous.Config, room float64) float64 {
	floor := cfg.Load.FloorW
	if room+wattTolerance < floor {
		return 0
	}
	if cfg.Kind == KindOnOff {
		return cfg.Load.OnW
	}
	st := math.Max(ctl.StepW, ctl.AppliedStepW)
	if !(st > 0) {
		st = 1
	}
	return math.Max(math.Floor((room+wattTolerance)/st)*st, floor)
}

// roomRule is the rule the site's hard limit gives a forced run: on where the
// room it leaves is below the run's power, at the highest level that fits
// (REQ-LIMITED-FORCED-RUN-001.C1).
func (cfg Config) roomRule(ctl continuous.Config, in Inputs, now time.Time) rule {
	req, _ := effectiveRequest(in)
	if req.Kind != RequestForced || !in.SiteRoom.Set {
		return rule{}
	}
	w := cfg.fitW(ctl, in.SiteRoom.W)
	return rule{on: w+wattTolerance < cfg.runPowerW(ctl, cfg.guaranteedDraw(in, now)), w: w}
}

// startRoomRule is [Config.roomRule] for the decision's command: it also holds
// a load starting from off to what fits beside the others, where the level it
// would start at does not. More is refused at the gate and the load would stay
// off, as after a cap for drawing less has ended while its claim is still the
// capped level (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
func (cfg Config) startRoomRule(ctl continuous.Config, in Inputs, cmdW, level float64, now time.Time) rule {
	r := cfg.roomRule(ctl, in, now)
	if r.on || cmdW > 0 || !in.SiteRoom.Set {
		return r
	}
	w := cfg.fitW(ctl, in.SiteRoom.W)
	return rule{on: w+wattTolerance < math.Min(level, cfg.CeilingW()), w: w}
}

// forcedLimit is the limit that holds the forced run at w below its power, and
// the binding that names it: of the load's maximum, the site's hard limit's
// room and the import cap that lowered it (b), the one giving the lowest level,
// hard limits before import limits where two give the same one. None where the
// level w is not that limit's: something else holds the run there
// (REQ-LIMITED-FORCED-RUN-002.C1, .C2).
func (cfg Config) forcedLimit(k controller, ctl continuous.Config, in Inputs, b Binding, w float64, now time.Time) (ForcedLimit, Binding) {
	req, scheduled := effectiveRequest(in)
	if req.Kind != RequestForced {
		return ForcedLimit{}, b
	}
	g := cfg.guaranteedDraw(in, now)
	power := cfg.runPowerW(ctl, g)
	if !(w+wattTolerance < power) {
		return ForcedLimit{}, b
	}
	type candidate struct {
		w    float64
		by   string
		bind Binding
	}
	// In the order one is named on a tie.
	var at [3]*candidate
	room := cfg.roomRule(ctl, in, now)
	if m := k.requestLevel(g); m+wattTolerance < power {
		c := &candidate{w: m, by: limitLoadHard, bind: limitBinding(continuousLimit(continuous.Maximum))}
		switch cfg.Load.MaxSetBy {
		case MaxBySiteLimit:
			c.by, c.bind = limitSiteHard, bindingOfRule(ruleForcedRoom)
			at[1] = c
		case MaxByDevice:
			c.by = limitDevice
			at[2] = c
		default:
			at[0] = c
		}
	}
	if room.on && (at[1] == nil || room.w < at[1].w) {
		at[1] = &candidate{w: room.w, by: limitSiteHard, bind: bindingOfRule(ruleForcedRoom)}
	}
	var low *candidate
	for _, c := range at {
		if c != nil && (low == nil || c.w+wattTolerance < low.w) {
			low = c
		}
	}
	// The import caps fit the level themselves, so the cap holds the run where
	// it is what lowered it.
	if b == bindingOfRule(ruleCapReduction) && (low == nil || w+wattTolerance < low.w) {
		low = &candidate{w: w, by: limitPeakCap, bind: b}
		if cfg.ImportLimitW > 0 && lowestCap(cfg.ImportLimitW, in.PeakCapW) == cfg.ImportLimitW {
			low.by = limitSiteImport
		}
	}
	if low == nil || math.Abs(low.w-w) > wattTolerance {
		return ForcedLimit{}, b
	}
	lim := ForcedLimit{By: low.by, LevelW: w, Scheduled: scheduled}
	// Only a site limit is shared with other loads.
	if in.Alloc.Set && (low.by == limitSiteHard || low.by == limitSiteImport || low.by == limitPeakCap) {
		lim.Holder = in.Alloc.Holder
	}
	return lim, low.bind
}

// ForcedHold is everything known to keep a load from doing what is asked of
// it: a lost link, a fault, unavailability, the household's stop, a
// commissioning check under way or missing, an out-of-date reading, an
// unconfirmed fail-safe, a declared device protection, a self-stop and a
// satisfied report. All that apply are carried, so that no start is promised
// which another of them would still stop; the first in that order is the one
// named (OBL-USABILITY-001.C3). Its zero value is none.
type ForcedHold struct {
	// Lost, Fault and Unavailable are the holds under which the load does not
	// run; at most one is set, the first in this order.
	Lost, Fault, Unavailable bool
	// Stopped says the household's stop holds the load off; StopEnds is what
	// ends it in words and StopEndsAt when, zero where no time is stated.
	Stopped    bool
	StopEnds   string
	StopEndsAt time.Time
	// UnderCheck and Uncommissioned say the load gate neither starts nor raises
	// the load.
	UnderCheck, Uncommissioned bool
	// Stale and FailSafe are the holds in force on a load that is none of those.
	Stale, FailSafe bool
	// Protected says a declared protection holds the start the run would make,
	// or with Stopping the stop. Protection is that hold; where Protected is
	// unset it is the protection time still running on a start, if any.
	Protected, Stopping bool
	Protection          ProtectionHold
	// SelfStopped says the load stopped by itself and its restart is not due,
	// RestartAt when it is. RestartSpent says it is not restarted again.
	SelfStopped  bool
	RestartAt    time.Time
	RestartSpent bool
	// Satisfied says the load reports it wants nothing.
	Satisfied bool
	// Unentitled says the load is off and the decision would not start it, so
	// the hold is not what keeps it off.
	Unentitled bool
	// LevelW is what the load draws while held, zero where it does not run.
	LevelW float64
	// Room says a limit keeps the run down too, so room has to return as well
	// before it starts or rises.
	Room bool
}

// Holds reports whether the run is held.
func (h ForcedHold) Holds() bool {
	return h.Lost || h.Fault || h.Unavailable || h.Stopped || h.UnderCheck || h.Uncommissioned ||
		h.Stale || h.FailSafe || h.Protected || h.SelfStopped || h.Satisfied
}

// Clearing is a condition that applies to a hold: what has to happen, or what
// says it never does, before the load may start or rise.
type Clearing int

// The conditions, in the order a preview names them.
const (
	ClearsOnReport Clearing = iota
	ClearsOnFaultGone
	ClearsOnAvailable
	ClearsOnCheckEnd
	ClearsOnPass
	ClearsOnMeasurement
	ClearsOnFailSafe
	ClearsOnRoom
	ClearsOnStopEnd
	ClearsOnRestart
	ClearsOnNoRestart
	ClearsOnDemand
)

// Outlook is when a held load may start or rise, or, where a protection delays
// a stop, when it stops, from every hold together
// (DEC-PREVIEW-START-PROMISE-FROM-EVERY-HOLD, OBL-USABILITY-001.C3).
type Outlook struct {
	// Reason is the one hold named.
	Reason string
	// Clears is every condition that applies.
	Clears []Clearing
	// NotBefore is the latest end of every timed hold, zero for none.
	NotBefore time.Time
	// Never says a hold with no end applies, so nothing is promised.
	Never bool
}

// Outlook is the hold's outlook. A protection that delays a stop is the one
// timed hold on stopping; the other timed holds are on a start.
func (h ForcedHold) Outlook() Outlook {
	o := Outlook{Reason: h.Reason(), Never: h.RestartSpent || h.Uncommissioned}
	for c, applies := range [...]bool{
		ClearsOnReport: h.Lost, ClearsOnFaultGone: h.Fault, ClearsOnAvailable: h.Unavailable,
		ClearsOnCheckEnd: h.UnderCheck, ClearsOnPass: h.Uncommissioned, ClearsOnMeasurement: h.Stale,
		ClearsOnFailSafe: h.FailSafe, ClearsOnRoom: h.Room, ClearsOnStopEnd: h.Stopped,
		ClearsOnRestart: h.SelfStopped && !h.RestartSpent, ClearsOnNoRestart: h.RestartSpent,
		ClearsOnDemand: h.Satisfied,
	} {
		if applies {
			o.Clears = append(o.Clears, Clearing(c))
		}
	}
	ends := []time.Time{h.Protection.Ends}
	if !h.Stopping {
		ends = append(ends, h.RestartAt)
		if h.Stopped {
			ends = append(ends, h.StopEndsAt)
		}
	}
	for _, t := range ends {
		if t.After(o.NotBefore) {
			o.NotBefore = t
		}
	}
	return o
}

// The words of the holds the decision's reasons have none for.
const (
	underCheckWords     = "The load is being checked for commissioning. The check alone commands it."
	uncommissionedWords = "The load has no passing commissioning check, so it is neither started nor raised."
	stoppedWords        = "Stopped at the household's request."
	selfStoppedWords    = "The load stopped by itself."
	satisfiedWords      = "The load is idle."
)

// Reason is why the run is held, in the status's words: the hold [namedBar]
// names, so a preview and a decision are told the same one
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME, OBL-USABILITY-001.C2). A
// check under way, a stale reading and an unconfirmed fail-safe are no bars and
// keep their place in it. A load that does not run is not also said to be held
// at its lowest level.
func (h ForcedHold) Reason() string {
	var binding Binding
	switch {
	case h.Stale:
		binding = BindingStale
	case h.FailSafe:
		binding = BindingFailSafe
	}
	id, ok := namedBar(h, binding)
	switch {
	case h.UnderCheck && !(h.Lost || h.Fault || h.Unavailable || h.Stopped):
		return underCheckWords
	case !ok:
	case id == ruleLost:
		return reasons[BindingLost]
	case id == ruleFault:
		return reasons[BindingFault]
	case id == ruleUnavailable:
		return reasons[BindingUnavailable]
	case id == ruleRequest:
		return stoppedWords
	case id == ruleUncommissioned:
		return uncommissionedWords
	case id == ruleProtection:
		return h.ProtectionWords()
	case id == ruleSelfStopped:
		return selfStoppedWords
	case id == ruleIdle:
		return satisfiedWords
	}
	switch {
	case h.Stale && h.FailSafe && h.LevelW > 0:
		return reasons[BindingStale] + " " + reasons[BindingFailSafe]
	case h.Stale:
		return reasons[BindingStale]
	case h.FailSafe && !(h.LevelW > 0):
		return failSafeOffWords
	case h.FailSafe:
		return reasons[BindingFailSafe]
	case h.Protected:
		return h.ProtectionWords()
	}
	return ""
}

// ProtectionWords says that a declared protection holds the load, and which.
func (h ForcedHold) ProtectionWords() string {
	s := reasons[BindingProtection]
	if what := holdWords[h.Protection.What]; what != "" {
		s = "The device's protection holds the load as it is. " + what
	}
	return s
}

// forcedHold is every hold on a forced run of the guaranteed draw g and the
// power given, whose level the limits put at w, each judged by the rule the
// decision or the load gate applies, from the command in force. A lost load is
// not commanded, and a faulted or unavailable one is off.
func (cfg Config) forcedHold(k controller, in Inputs, prev State, g, power, w float64, now time.Time) ForcedHold {
	h := cfg.down(in, now)
	down := h.Lost || h.Fault || h.Unavailable
	cmdW, level := prev.Command.W(), math.Inf(1)
	// The load gate neither starts nor raises it: a running load goes on at
	// no more than the command in force.
	if at := math.Min(cmdW, w); (in.UnderCheck || in.Uncommissioned) && (down || at+wattTolerance < power) {
		h.UnderCheck, h.Uncommissioned, level = in.UnderCheck, !in.UnderCheck, at
	}
	// A lost load's readings are old because it is lost. A faulted or
	// unavailable one need not report its draw, so only the site's readings
	// are judged.
	if !h.Lost {
		drawFresh := down || cfg.Load.Draw.Fresh(in.LoadDraw, now)
		lc := lowerCtx{cfg: cfg, next: &prev, cmdW: cmdW, failSafeConfirmed: in.FailSafeConfirmed,
			fresh: drawFresh && cfg.Site.Fresh(in.Site, now), drawFresh: drawFresh, allowanceW: g,
			guaranteedFn: k.requestLevel, now: now}
		stale, failSafe := entryOf(ruleStale).lower(lc), entryOf(ruleFailSafe).lower(lc)
		low := math.Inf(1)
		for _, r := range []rule{stale, failSafe} {
			if r.on {
				low = math.Min(low, r.w)
			}
		}
		if low+wattTolerance < power {
			h.Stale, h.FailSafe = stale.on, failSafe.on && failSafe.w+wattTolerance < power
			level = math.Min(level, low)
		}
	}
	// The protection gate judges the command where nothing else holds it, and
	// the stop it delays where another hold would have a running load off.
	if !h.Holds() {
		if p, ok := cfg.protectionHold(prev, w, now); ok {
			h, level = p, p.LevelW
		}
	} else if !down && !(math.Min(level, w) > 0) && running(prev) {
		if p, ok := cfg.protectionHold(prev, 0, now); ok && p.Stopping {
			h.Protected, h.Stopping, h.Protection, level = true, true, p.Protection, p.LevelW
		}
	}
	h = cfg.lasting(h, in, prev, now)
	switch {
	case !h.Holds():
		return ForcedHold{}
	case down || math.IsInf(level, 1):
		level = 0
	}
	// A load that is off stays off while a timed start hold or a restart wait
	// runs, whatever level another hold would leave it, and a satisfied load is
	// expected to draw nothing (OBL-USABILITY-001.C3).
	if h.Satisfied || !running(prev) && !h.Stopping && (h.SelfStopped || h.Protection.Ends.After(now)) {
		level = 0
	}
	h.LevelW = level
	return h
}

// down is the hold under which the load does not run at all, if any.
func (cfg Config) down(in Inputs, now time.Time) ForcedHold {
	switch {
	case cfg.lost(in, now):
		return ForcedHold{Lost: true}
	case in.Fault:
		return ForcedHold{Fault: true}
	case !in.Available:
		return ForcedHold{Unavailable: true}
	}
	return ForcedHold{}
}

// lasting adds to the holds those that no returning condition ends: the
// protection time still running on a start of a load that is off, a self-stop
// whose restart is not due or is spent, and a satisfied report.
func (cfg Config) lasting(h ForcedHold, in Inputs, prev State, now time.Time) ForcedHold {
	if p, ok := cfg.Load.Protections.StartHold(prev.Protect, now); ok && !h.Protected && !running(prev) {
		h.Protected, h.Protection = true, p
	}
	if at, spent := cfg.restartDue(&prev, now); prev.SelfStopped && !h.Stopping && (spent || !at.IsZero()) {
		h.SelfStopped, h.RestartAt, h.RestartSpent = true, at, spent
	}
	h.Satisfied = !h.Lost && !h.Stopping && in.Satisfied
	return h
}

// running reports whether the load is on by the decision's record.
func running(prev State) bool { return prev.Command.W() > 0 || prev.Protect.Running }

// protectionHold is the hold the protection gate puts on the start or stop a
// command of w makes.
func (cfg Config) protectionHold(prev State, w float64, now time.Time) (ForcedHold, bool) {
	on := running(prev)
	level, _, held := cfg.gate(prev.Protect, on, prev.Command.W(), w, now)
	if !held {
		return ForcedHold{}, false
	}
	stopping := on || !(w > 0)
	var p ProtectionHold
	var ok bool
	if stopping {
		p, ok = cfg.Load.Protections.StopHold(prev.Protect, now)
	} else {
		p, ok = cfg.Load.Protections.StartHold(prev.Protect, now)
	}
	if !ok {
		return ForcedHold{}, false
	}
	return ForcedHold{Protected: true, Stopping: stopping, Protection: p, LevelW: level}, true
}

// StopNow is what a household stop in the inputs does now: nothing reaches a
// lost load and a faulted one is stopped already; otherwise the stop holds the
// load off, once a protection that delays it lets it (OBL-SAFETY-001.C6). A
// lost load carries that protection too, as it stops no sooner for reporting
// again. What
// else would hold the load once the stop ended is carried with it.
func (cfg Config) StopNow(in Inputs, prev State, now time.Time) ForcedHold {
	h := cfg.down(in, now)
	h.Stopped, h.StopEnds, h.StopEndsAt = true, in.Request.Ends, in.Request.EndsAt
	if h.Lost {
		if p, ok := cfg.protectionHold(prev, 0, now); ok && p.Stopping {
			h.Stopping, h.Protection = true, p.Protection
		}
	} else if !h.Fault {
		if p, ok := cfg.protectionHold(prev, 0, now); ok && p.Stopping {
			h.Unavailable = false
			h.Protected, h.Stopping, h.Protection, h.LevelW = true, true, p.Protection, p.LevelW
		}
	}
	h.Uncommissioned = in.Uncommissioned
	return cfg.lasting(h, in, prev, now)
}

// HeldNow is what keeps the load from drawing what a demand or a target asks:
// the household's stop, or else the holds and limits on a forced run, judged
// at the request in force or, with none, at the most the load draws. Its
// limit holds only where it leaves no room for the load's lowest level. A
// hold never raises an off load to a level: with no request in force, it is
// given no more than decidedW, what the decision itself commands on these
// inputs (OBL-USABILITY-001.C3).
func (cfg Config) HeldNow(in Inputs, prev State, now time.Time, decidedW float64) ForcedRun {
	asked := in
	switch in.Request.Kind {
	case RequestStop:
		return ForcedRun{Hold: cfg.StopNow(in, prev, now)}
	case RequestNone:
		// A demand turns no other load down.
		in.Request, in.Standing.RunW, in.OthersGiveW = Request{Kind: RequestForced, W: cfg.CeilingW()}, 0, 0
	}
	run := cfg.ForcedRunNow(in, prev, now)
	if run.Limit.LevelW > 0 {
		run.Limit, run.OwnMaximum = ForcedLimit{}, false
	}
	if asked.Request.Kind == RequestNone && !running(prev) && cfg.RunState(asked, now) != protect.Running && run.Hold.LevelW > 0 {
		run.Hold.LevelW = math.Min(run.Hold.LevelW, decidedW)
		run.Hold.Unentitled = !(run.Hold.LevelW > 0)
	}
	return run
}

// held is the run with the hold on it, where there is one; level is what the
// limits alone give the run.
func (run ForcedRun) held(h ForcedHold, level float64) ForcedRun {
	if !h.Holds() {
		return run
	}
	// A protection that delays a stop keeps the load running whatever the
	// limit that would stop it.
	if h.Stopping {
		run.Hold = h
		return run
	}
	// The limit keeps the run down too where the hold alone would let it draw
	// as much or more.
	room := run.Limit.Holds() && !(h.LevelW+wattTolerance < run.Limit.LevelW)
	// The load's own maximum returns no room: where the hold allows that much,
	// the maximum is what holds the run.
	if room && run.OwnMaximum && run.Limit.LevelW > 0 {
		return run
	}
	if room {
		h.Room, h.LevelW = true, run.Limit.LevelW
	} else {
		h.LevelW = math.Min(h.LevelW, level)
		run.Limit, run.OwnMaximum = ForcedLimit{}, false
	}
	run.Hold = h
	return run
}

// ForcedRun is what a forced run settles at with the site as it reads.
type ForcedRun struct {
	// PowerW is the requested power at the load's own step.
	PowerW float64
	// Limit is the limit that holds the run below it, its level zero where the
	// run does not run; its zero value is none.
	Limit ForcedLimit
	// OwnMaximum says the load's own maximum gives the held level, so no
	// returning room raises it.
	OwnMaximum bool
	// Hold is what outranks the limits and keeps the run
	// below its power now; its zero value is none. Where it holds, Limit is set
	// only if a limit keeps the run down too.
	Hold ForcedHold
}

// ForcedRunNow is the level the forced run in the inputs settles at with the
// house and the other loads as they read, and the limit that holds it there
// (OBL-USABILITY-001.C3, DEC-LIMITED-FORCED-RUN-RUNS-AT-WHAT-FITS): the lowest
// of its power, the load's own maximum, the room under the site's hard limit
// and the headroom under the lowest import cap. The cap is judged only on a
// fresh site reading and, for a load in command, a fresh reading of its draw.
// A lost, faulted or unavailable load, a stale reading or an unconfirmed
// fail-safe that keeps the load lower still is given as its hold. It commands
// nothing.
func (cfg Config) ForcedRunNow(in Inputs, prev State, now time.Time) ForcedRun {
	if req, _ := effectiveRequest(in); req.Kind == RequestForced {
		in.SiteRoom.W += in.OthersGiveW
		in.Site.Grid.Value -= in.OthersGiveW
	}
	ctl := cfg.controlFor(prev, in.Observed.StepW)
	k := cfg.controllerFor(ctl)
	g := cfg.guaranteedDraw(in, now)
	power := cfg.runPowerW(ctl, g)
	most := k.requestLevel(g)
	w := math.Min(power, most)
	if r := cfg.roomRule(ctl, in, now); r.on {
		w = math.Min(w, r.w)
	}
	var b Binding
	capW, cmdW := lowestCap(cfg.ImportLimitW, in.PeakCapW), prev.Command.W()
	if capW > 0 && cfg.Site.Grid.Fresh(in.Site.Grid, now) && (!(cmdW > 0) || cfg.Load.Draw.Fresh(in.LoadDraw, now)) {
		if fit := cfg.capFitW(ctl, in, capW, cmdW); fit+wattTolerance < power {
			w, b = math.Min(w, fit), bindingOfRule(ruleCapReduction)
		}
	}
	lim, _ := cfg.forcedLimit(k, ctl, in, b, w, now)
	run := ForcedRun{PowerW: power, Limit: lim, OwnMaximum: lim.Holds() && most <= w+wattTolerance}
	return run.held(cfg.forcedHold(k, in, prev, g, power, w, now), w)
}

// capFitW is the level the import cap capW lets a forced run commanded cmdW
// reach: what fits the headroom, and no start or raise into the room other
// loads' minimum offers keep.
func (cfg Config) capFitW(ctl continuous.Config, in Inputs, capW, cmdW float64) float64 {
	grid := in.Site.Grid.Value
	room := ctl.CapHeadroom(capW, grid, cmdW, in.LoadDraw.Value-grid)
	fit := cfg.fitW(ctl, room)
	if !(in.OthersKeptW > 0) {
		return fit
	}
	return math.Max(cfg.fitW(ctl, room-in.OthersKeptW), math.Min(cmdW, fit))
}

// nameForcedLimit gives the decision the limit that holds its forced run, and
// the words for it. Stale data, faults, a lost link, protections and an
// unconfirmed fail-safe outrank them
// (REQ-LIMITED-FORCED-RUN-002.C1).
func (t *tick) nameForcedLimit(d *Decision) {
	if !t.in.Available || t.in.Fault || d.Command.None() {
		return
	}
	outranking := Binding("")
	switch {
	case !(t.siteFresh && t.drawFresh):
		outranking = bindingOfRule(ruleStale)
	case !t.in.FailSafeConfirmed:
		outranking = bindingOfRule(ruleFailSafe)
	}
	if outranking != "" {
		// The room's rule lowers under them too, and is not what is named.
		if d.Binding == bindingOfRule(ruleForcedRoom) {
			d.Binding = outranking
			d.Reason = reason(d.Binding, d.Hold, t.cfg.Zone)
			// No room for the floor: the load is off, not held at it.
			if d.Binding == BindingFailSafe && !(d.Command.W() > 0) {
				d.Reason = strings.Replace(d.Reason, reasons[BindingFailSafe], failSafeOffWords, 1)
			}
		}
		return
	}
	switch d.Binding {
	case BindingLost, BindingFault, BindingProtection, BindingAlternative:
		return
	}
	lim, b := t.cfg.forcedLimit(t.k, t.ctl, t.in, d.Binding, d.Command.W(), t.now)
	if !lim.Holds() {
		return
	}
	d.Limit, d.Binding, d.Reason = lim, b, lim.Words()
}
