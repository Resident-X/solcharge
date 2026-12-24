package load

import (
	"errors"
	"math"
	"slices"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/device"
)

// Reason is why the gate lowered a command; empty where it passed as issued.
type Reason string

// The reasons a command is lowered.
const (
	ReasonHardLimit     Reason = "hard-limit"
	ReasonSiteHardLimit Reason = "site-hard-limit"
	ReasonProtection    Reason = "device-protection"
	ReasonKept          Reason = "kept-no-higher"
	ReasonSiteStale     Reason = "site-reading-stale"
	ReasonHeadroom      Reason = "import-headroom"
	ReasonNoPass        Reason = "no-commissioning-pass"
	ReasonFailSafe      Reason = "fail-safe-unconfirmed"
	ReasonDrawStale     Reason = "draw-reading-stale"
	ReasonNotDelivered  Reason = "not-delivered"
	ReasonLate          Reason = "decision-too-old"
	ReasonForeign       Reason = "not-this-gates-snapshot"
	ReasonUnknownLoad   Reason = "unknown-load"
	ReasonLost          Reason = "load-lost"
	// ReasonUnderCommissioning: the load is held for a commissioning check, so
	// the control path is passed nothing for it
	// (DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM).
	ReasonUnderCommissioning Reason = "under-commissioning"
	// ReasonHeldAtFloor: a pause the core issued for want of sustained
	// surplus was applied by holding the load at its floor, as its pause
	// method is configured (DEC-CHARGER-ADMISSION-AND-PAUSE).
	ReasonHeldAtFloor Reason = "held-at-floor"
)

// Issued is one command a path issues to the named load, with the binding
// constraint that set it, empty where the path names none.
type Issued struct {
	Load    string
	Command Command
	Binding core.Binding
}

// Passed is a command the gate passed: the command actually sent to the load,
// the command issued, and the reason it was lowered. Only the gate makes one
// its drivers accept ([Binding.AcceptsOn]), so a driver forwards only what its
// own interface's gate passed.
type Passed struct {
	load            string
	issued, command Command
	binding         core.Binding
	reason          Reason
	by              *Interface
	deadline        time.Time
	// level is the command's level in the unit the load's device type is
	// commanded in, rounded down to a whole step.
	level float64
	// hold is set where the zero passed may be applied as a hold at the
	// floor, at floor in the device's unit ([Passed.HoldAtFloor]).
	hold  bool
	floor float64
	// byCheck: passed on the commissioning check's handle.
	byCheck bool
	// link is the link establishment of the load the gate judged the command
	// against: the snapshot's report of it ([Report.Link]).
	link time.Time
	// seq is the load's decision sequence the gate stamped it with: later
	// commands for a load carry higher ones, so a driver refuses a copy of an
	// earlier command after a later one ([ErrSuperseded]).
	seq uint64
}

// Load is the load it is for.
func (p Passed) Load() string { return p.load }

// ByCheck reports whether the commissioning check's handle passed it: a probe,
// which a driver observes nothing of the device's resolution from
// (DEC-RUNTIME-RESOLUTION-FROM-WHAT-THE-DEVICE-REPORTS).
func (p Passed) ByCheck() bool { return p.byCheck }

// Command is the command passed to the load.
func (p Passed) Command() Command { return p.command }

// Issued is the command the path issued.
func (p Passed) Issued() Command { return p.issued }

// Reason is why it was lowered; empty where it passed as issued.
func (p Passed) Reason() Reason { return p.reason }

// Binding is the binding constraint the issuing path named for the command.
func (p Passed) Binding() core.Binding { return p.binding }

// Level is the command's level in the unit the load's device type is
// commanded in (amps for a charger), rounded down to a whole step, so a
// driver that sends it never rounds a command upward; zero for off or for
// nothing sent.
func (p Passed) Level() float64 { return p.level }

// HoldAtFloor reports whether the command is a pause the driver applies by
// holding the load at its floor, and that floor in the device's unit. It is
// set only on a zero the gate passed as issued under the core's
// no-sustained-surplus binding, to a load the gate holds running at no less
// than its floor on a confirmed fail-safe and a fresh draw, whose pause
// method is configured to hold at the floor; every other stop is sent as a
// stop (DEC-CHARGER-ADMISSION-AND-PAUSE). Once the driver has taken it, the
// gate reports the floor as the command in force, so the core's record
// matches what the load received.
func (p Passed) HoldAtFloor() (float64, bool) { return p.floor, p.hold }

// Link is the link establishment the gate judged the command against: the
// load's current link in the snapshot it was passed on, zero where it had
// none. A driver delivers it only on that link ([Binding.AcceptsOn]), so a
// confirmation from one link never carries a command onto another
// (DEC-CHARGER-ADMISSION-AND-PAUSE, REQ-LINK-ESTABLISHMENT-001.C2).
func (p Passed) Link() time.Time { return p.link }

// Deadline is the latest time, by the gate's clock, the command may be sent:
// its decision's time plus the configured decision bound, worked out by the
// gate. A driver refuses it after that ([Binding.AcceptsOn]).
func (p Passed) Deadline() time.Time { return p.deadline }

// Held reports whether the gate held the command back unsent, because its
// decision was too old or its snapshot not this gate's, leaving the command in
// force as it was.
func (p Passed) Held() bool { return p.reason == ReasonLate || p.reason == ReasonForeign }

// gateState is the gate's record of one load: the command in force at it, as
// the gate last delivered it whichever path issued it; the one record of whether it runs, kept by the core's own run-state step
// ([core.Config.Track]); and, while it is lost and on its return, the command
// it was counted at when its link was lost.
type gateState struct {
	// seq is the decision sequence of the last command passed to it.
	seq     uint64
	inForce Command
	// sentW is the level the load's driver last accepted, in watts as that
	// level was converted: zero for nothing sent, and wherever the gate resets
	// its command in force
	// (DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE).
	sentW float64
	rec   core.Record
	lostW float64
	// anchor is when the load was last seen connected, whose decision commanded
	// it, which its device fail-safe time runs from; known says one was seen. A
	// load first seen lost has none, and is timed from that first sight
	// ([core.Config.LostCount]).
	anchor time.Time
	known  bool
	// countedW is the draw the load was last counted at against the site's
	// hard limit.
	countedW float64
}

// view is one load as one pass sees it.
type view struct {
	rep       Report
	cfg       core.Config
	seen      protect.Found
	drawFresh bool
	// drawW is its latest fresh draw, zero where stale; countW its latest
	// plausible draw, fresh or not, as the hard limits count it.
	drawW, countW float64
	measured      bool // countW is a plausible reading
	// stepA is the observed step it is commanded in, zero for none.
	stepA    float64
	countedA float64
}

// pass is one pass's shared judgement: the site's freshness and what earlier
// raises in the pass have taken of the import headroom and the site's hard
// limit.
type pass struct {
	f         *Interface
	snap      Snapshot
	now       time.Time
	siteFresh bool
	loads     []view
	usedW     float64 // import the pass's earlier raises add
	totalA    float64 // every load counted against the site's hard limit
}

// Pass passes one decision's commands for every load together, in the order
// given, and hands each passed command to its load's driver
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE). It judges on the snapshot the
// decision was taken on ([Interface.Snapshot]) at the time of its own clock,
// never at a time, on reports or on a site reading its caller supplies: the
// site's grid reading and peak-import cap are the snapshot's, read from the
// interface's own site source, and works out each
// command's deadline itself: the snapshot's time plus the configured decision
// bound. A snapshot another interface read, or one older than the bound by the
// gate's clock, passes nothing: every command is held back unsent, the
// command in force left as it was, with [ReasonForeign] or [ReasonLate].
//
// It only ever lowers: it passes the command issued or a lower one, never a
// higher one, and never keeps running or restarts a load a command has cut or
// stopped. A raise (from off a start; for a running load measured from the
// higher of the command in force and its current floor) is refused, by
// passing the command in force, where it would break the load's hard limit,
// start against a declared protection's bar on starts, rest on a stale site
// reading, exceed the headroom the latest fresh site reading leaves under the
// lowest import cap in force, or, for the control mode, has no covering
// covering commissioning pass ([Coverage]), judged on this decision's report. The site's hard limit applies to every
// command passed, a lift to a risen floor and a kept command included
// (OBL-SAFETY-001.C8). Each passed raise is deducted from the shared headroom,
// and each passed command from the site's hard limit. A load whose fail-safe
// is not confirmed armed for its current link, or whose own draw reading is
// stale, gets no more than its floor. Every rule is the decision core's own. A
// load runs, for the gate, only while the one record the core's run-state step
// keeps holds it running ([core.Record.Held]); any command to run a load it
// does not hold running is a start. A lost load is passed nothing; a refused
// start leaves the load off where the record holds it stopped, seen stopped or
// still answering a stop the gate commanded, and, only where its run state is
// unknown and its link is not lost, as it is at no more than its floor
// (OBL-SAFETY-001.C6, DEC-DEVICES-OWN-THEIR-FAIL-SAFE). A
// command is handed to its load only while the gate's clock has not passed
// its deadline, judged immediately before each send (OBL-SAFETY-001.C4).
// It returns each command passed with the reason it was lowered, which the
// caller writes back into the core's state as the command in force
// ([core.Received]); one held back ([Passed.Held]) is the command in force.
func (h *Path) Pass(issued []Issued, snap Snapshot, passes Coverage) []Passed {
	f := h.Interface
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.clock.Now()
	deadline := snap.at.Add(f.in().Tuning().DecisionBound)
	held := Reason("")
	switch {
	case snap.by != f || snap.at.After(now):
		held = ReasonForeign
	case now.After(deadline):
		held = ReasonLate
	}
	out := make([]Passed, 0, len(issued))
	if held != "" {
		for _, is := range issued {
			cmd := Command{Kind: None}
			if i, ok := f.byKey[is.Load]; ok {
				cmd = f.gate[i].inForce
			}
			out = append(out, Passed{load: is.Load, issued: is.Command, command: cmd, reason: held})
		}
		return out
	}
	p := f.view(snap, now, f.gate)
	for _, is := range issued {
		i, ok := f.byKey[is.Load]
		if !ok {
			out = append(out, Passed{load: is.Load, issued: is.Command, command: Command{Kind: None}, reason: ReasonUnknownLoad})
			continue
		}
		covered := false
		if passes != nil {
			covered, _ = passes.Covers(is.Load, p.loads[i].rep)
		}
		// DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM,
		// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: while a check holds the
		// load, only the checking handle commands it; a path is known by the
		// handle it was given, so the hold is the gate's, not the caller's.
		if f.claimed[i] && !h.commissioning {
			out = append(out, Passed{load: is.Load, issued: is.Command, command: Command{Kind: None}, binding: is.Binding,
				reason: ReasonUnderCommissioning, by: f})
			continue
		}
		cmd, reason, running := p.judge(i, is.Command, h.commissioning, covered)
		if !h.commissioning {
			cmd = p.wholeSteps(i, cmd)
		}
		pd := Passed{load: is.Load, issued: is.Command, command: cmd, binding: is.Binding, reason: reason, by: f,
			deadline: deadline, link: p.loads[i].rep.Link, byCheck: h.commissioning}
		f.gate[i].seq++
		pd.seq = f.gate[i].seq
		p.holdAtFloor(i, &pd, running)
		got := f.deliver(i, pd, running, now, p.loads[i])
		// The commissioning check's delivered command is kept, with its send
		// time, until the control path reads it, so the loop holds it as the
		// command in force the other loads' decisions judge mid-change by
		// (REQ-NO-OVERSTATED-SURPLUS-001.C2).
		if h.commissioning && f.draining && !got.Held() && got.reason != ReasonNotDelivered && got.command.Kind != None {
			f.checked[i] = append(f.checked[i], Checked{Command: got.command, At: f.clock.Now()})
		}
		out = append(out, got)
	}
	return out
}

// wholeSteps is c brought down to a whole number of the step the load has been
// observed to apply, and off below its lowest level: a level the gate itself
// lowered, or one in force from before a voltage change, is never sent as a
// fraction of that step (REQ-OBSERVED-ONLY-TIGHTENS-001.C1,
// DEC-RUNTIME-RESOLUTION-FROM-WHAT-THE-DEVICE-REPORTS).
func (p *pass) wholeSteps(i int, c Command) Command {
	st, v := p.snap.stepW[i], p.loads[i]
	if !(st > 0) || !(c.W > 0) {
		return c
	}
	w := math.Floor(math.Min(c.W, v.cfg.CeilingW())/st+1e-9) * st
	if w < v.cfg.Load.FloorW*(1-1e-9) {
		w = 0
	}
	c.W = math.Min(w, c.W)
	return c
}

// view takes every load as the snapshot read it for one pass, and brings the record the gate keeps for
// each up to what it shows by the core's own run-state step
// ([core.Config.Track]): from [protect.Begin] the first time the gate sees it,
// so a restarted gate assumes its run state the most restrictive way, as the
// core does (REQ-PROTECTION-STATE-UNKNOWN-001). A load lost by the core's loss
// rule is commanded by its device fail-safe, not the gate, so its command in
// force is off from then (DEC-DEVICES-OWN-THEIR-FAIL-SAFE); it stays counted
// against the site's hard limit at the command it had until it has returned.
func (f *Interface) view(snap Snapshot, now time.Time, gate []gateState) *pass {
	p := &pass{f: f, snap: snap, now: now, loads: make([]view, len(f.drv))}
	for i := range f.drv {
		v := view{rep: snap.reps[i]}
		v.cfg = f.coreConfig(i, v.rep.Voltage, now)
		if snap.stepW != nil {
			v.cfg, v.stepA = coarsened(v.cfg, snap.stepW[i]), snap.stepA[i]
		}
		if f.shaped != nil {
			v.cfg = f.shaped(v.cfg)
		}
		// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: a configuration the
		// kind cannot be commanded under is refused here, as the core's
		// controller refuses it, so the gate emits only what its kind can give.
		if err := v.cfg.CheckKind(); err != nil {
			panic("load: " + err.Error())
		}
		if i == 0 {
			p.siteFresh = v.cfg.SiteFresh(snap.inputs(v.rep).Site, now)
		}
		in := snap.inputs(v.rep)
		v.seen = v.cfg.RunState(in, now)
		v.drawFresh = v.cfg.DrawFresh(v.rep.Draw, now)
		if v.drawFresh {
			v.drawW = v.rep.Draw.Value
		}
		v.countW, v.measured = v.cfg.PlausibleDraw(v.rep.Draw, now)
		st := &gate[i]
		if st.rec.Protect.Begun.IsZero() && !st.rec.Lost {
			st.inForce, st.sentW = offOf(v.cfg.Levels()), 0
		}
		returning := st.rec.Lost
		if !returning {
			st.lostW = 0
		}
		st.rec = v.cfg.Track(st.rec, in, st.inForce.Core(v.cfg.Levels()), now)
		if st.rec.Lost && !returning {
			st.lostW, st.inForce, st.sentW = st.inForce.draw(), offOf(v.cfg.Levels()), 0
		}
		if !st.rec.Lost {
			st.anchor, st.known = now, true
		} else if st.anchor.IsZero() {
			st.anchor = now
		}
		countedW := math.Max(math.Max(st.inForce.draw(), st.lostW), v.countW)
		if st.rec.Lost {
			// REQ-LOST-LOAD-001.C2: the decision step's own count
			// ([core.Config.LostCount]).
			countedW = v.cfg.LostCount(math.Max(st.inForce.draw(), st.lostW), st.known, st.anchor, v.rep.Draw, now)
		}
		st.countedW = countedW
		v.countedA = f.in().AmpsAt(i, countedW, v.rep.Voltage, now)
		p.totalA += v.countedA
		p.loads[i] = v
	}
	return p
}

// Hold is the device protection that holds a start (start true) or a stop of
// the named load at the snapshot's time, and when it ends; ok is false where
// none does. It is the declared protections' own judgement
// ([protect.Declared.StartHold], [protect.Declared.StopHold]) of the gate's
// record of the load, brought to the snapshot by the run-state step a pass
// takes, which the record keeps as after a pass of no command, so a load the
// gate had not yet seen is taken as it is found once and not anew at every
// read. A load that is lost is passed nothing, so nothing of it is held, and a
// stop is held only while the load may be running
// (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING). It is the commissioning
// check's: whether a start is allowed stays the pass's to judge
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
func (h *Path) Hold(name string, snap Snapshot, start bool) (protect.Hold, bool) {
	f := h.Interface
	f.mu.Lock()
	defer f.mu.Unlock()
	i, ok := f.byKey[name]
	if !ok || !h.commissioning || snap.by != f {
		return protect.Hold{}, false
	}
	now := f.clock.Now()
	p := f.view(snap, now, f.gate)
	rec, decl := f.gate[i].rec, p.loads[i].cfg.Load.Protections
	switch {
	case rec.Lost:
	case start:
		return decl.StartHold(rec.Protect, now)
	case rec.Protect.MayRun():
		return decl.StopHold(rec.Protect, now)
	}
	return protect.Hold{}, false
}

// Running reports whether the gate's record of the named load, brought to the
// snapshot as [Path.Hold] brings it, holds it running, so that a command of a
// level no higher than it runs at starts nothing, and the watts of the command
// in force on it (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE). It is the
// commissioning check's.
func (h *Path) Running(name string, snap Snapshot) (running bool, inForceW float64) {
	f := h.Interface
	f.mu.Lock()
	defer f.mu.Unlock()
	i, ok := f.byKey[name]
	if !ok || !h.commissioning || snap.by != f {
		return false, 0
	}
	f.view(snap, f.clock.Now(), f.gate)
	return f.gate[i].rec.Held(), f.gate[i].inForce.draw()
}

// siteRooms is each load's room under the site's hard limit on the snapshot:
// the watts it could be counted at beside every other load as a pass would
// count it, none of them lowered for it. It is the gate's own counting
// ([Interface.view], [pass.siteBreach]), run on copies of the gate's records so
// that reading it changes nothing
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
func (f *Interface) siteRooms(snap Snapshot) []core.Room {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.view(snap, snap.at, slices.Clone(f.gate))
	rooms := make([]core.Room, len(p.loads))
	for i, v := range p.loads {
		leftA := f.in().Site().HardLimitA + siteEpsA - (p.totalA - v.countedA)
		rooms[i] = core.Room{Set: true, W: math.Max(leftA/f.in().AmpsAt(i, 1, v.rep.Voltage, snap.at), 0)}
	}
	return rooms
}

// siteEpsA forgives the rounding of the sum of currents judged against the
// site's hard limit.
const siteEpsA = 1e-9

// judge is the command the gate passes for an issued one to load i, the
// reason it lowered it, and whether the load runs as the gate sees it.
func (p *pass) judge(i int, issued Command, exempt, covered bool) (Command, Reason, bool) {
	v, st := p.loads[i], p.f.gate[i]
	floor := v.cfg.Load.FloorW
	lv := v.cfg.Levels()
	in := st.inForce
	// DEC-LAYERED-PURE-DECISION-CORE: a load runs only while the one record
	// holds it running; any other is off, so a command to run it is a start,
	// judged from zero.
	running := st.rec.Held()
	// OBL-SAFETY-001.C6, DEC-DEVICES-OWN-THEIR-FAIL-SAFE: a lost load is
	// passed nothing, whatever was issued and whatever rule would have
	// refused it: its device fail-safe commands it, and a stop or a level
	// the gate sent it would be one no rule has judged.
	if st.rec.Lost {
		return Command{Kind: None}, ReasonLost, false
	}
	base := 0.0
	if running {
		base = math.Max(in.draw(), floor)
	}
	if issued.Kind == None {
		return issued, "", running
	}
	w, reason := issued.draw(), Reason("")
	lower := func(to float64, r Reason) {
		if w > to {
			w = to
			if reason == "" {
				reason = r
			}
		}
	}
	// REQ-LINK-ESTABLISHMENT-001.C2, DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR, and
	// the core's stale hold on the load's own draw: no more than the floor.
	if !v.rep.FailSafeConfirmed() {
		lower(floor, ReasonFailSafe)
	}
	if !v.drawFresh {
		lower(floor, ReasonDrawStale)
	}
	if issued.Kind == Keep {
		// It starts nothing: a load that may run is held at no more than
		// the higher of the level it runs at and its floor.
		lower(math.Max(base, floor), ReasonKept)
	}
	// OBL-SAFETY-001.C8: the site's hard limit applies to every command
	// passed, not only to raises: a lift to a risen floor or a kept command
	// above the command in force that would break it is lowered to the
	// command in force, which the site is already counted at.
	if w > in.draw() && p.siteBreach(i, w) {
		lower(in.draw(), ReasonSiteHardLimit)
	}
	if issued.Kind == Keep || !(w > base) {
		p.count(i, w)
		return issued.at(lv, w), reason, running
	}
	if r := p.refuse(i, w, exempt, covered, running); r != "" {
		// A refused raise passes the command in force, at the level the load
		// runs at; a refused start leaves the load off, never the command in
		// force, which may be the start itself.
		back := offOf(lv)
		switch {
		case running && in.Kind != None && in.Kind != Keep:
			back = in.at(lv, base)
		case running && lv.Kind == core.KindOnOff:
			// The command in force was no level to hold at: an on/off load
			// that runs is held as it runs, never given a level of the
			// continuous kind, and never stopped by the refusal.
			back = FromCore(lv.Settle(core.Hold(base), w))
		case running:
			back = Command{Kind: Level}.at(lv, base)
		case !st.rec.HeldStopped():
			// Its link is not lost (a lost load is passed nothing above) and
			// its run state is unknown, so it may be running: a command to
			// off would be a stop no rule has judged, so whether it runs is
			// left unchanged, at no more than its floor, as the core's own
			// protection gate leaves it. A load the record holds stopped,
			// even one still reporting running while it answers the stop the
			// gate commanded, is passed off, never a level that would resume
			// it (OBL-SAFETY-001.C6, DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
			back = FromCore(lv.Settle(core.Hold(floor), w))
		}
		if back.draw() > w {
			back = back.at(lv, w)
		}
		return back, r, running
	}
	p.take(i, w)
	return issued.at(lv, w), reason, running
}

// holdAtFloor marks a passed zero to load i as one its driver applies by
// holding the load at its floor, where its pause method says so and it is a
// pause for want of sustained surplus, passed as issued, of a load the gate
// holds running at no less than its floor on a confirmed fail-safe and a
// fresh draw, within the site's hard limit at the floor
// (DEC-CHARGER-ADMISSION-AND-PAUSE). Every other stop is a stop.
func (p *pass) holdAtFloor(i int, pd *Passed, running bool) {
	v, st := p.loads[i], p.f.gate[i]
	floorW := v.cfg.Load.FloorW
	c := pd.command
	if p.f.in().Load(i).PauseMethod != config.PauseHoldFloor || pd.binding != core.BindingNoSustainedSurplus ||
		pd.reason != "" || c.Kind != Level || c.W != 0 || pd.issued != c || !running || st.inForce.draw() < floorW ||
		!v.rep.FailSafeConfirmed() || !v.drawFresh || p.siteBreach(i, floorW) {
		return
	}
	pd.hold, pd.floor = true, p.f.in().DeviceLevel(i, floorW, v.stepA, v.rep.Voltage, p.now)
	p.count(i, floorW)
}

// holds reports whether the command is one of the system's own commands to
// run, still holding at the load, at no less than w. The gate resets its
// command in force to off on a lost link and on a stop of its own, so a command
// that no longer holds is never one.
func (c Command) holds(w float64) bool { return c.runs() && w <= c.W }

// repeats reports whether a command to run of w to load i is a repeat of the
// command in force still holding, which is no start its protection against
// starts bars: only where the load has not been seen running under that
// command (it never followed it, so it is commanded again and not left off), or
// reports itself satisfied (it is left idle, not switched off and on). A load
// seen running that then stopped by itself and is not satisfied is restarted
// only as a start its declared protections hold
// (REQ-SELF-STOPPED-LOAD-001.C1, .C2, DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING).
func (p *pass) repeats(i int, w float64) bool {
	return p.f.gate[i].repeats(w, p.loads[i].rep.Satisfied)
}

// repeats is [pass.repeats] on the load's gate record, satisfied being whether
// it reports itself satisfied.
func (st *gateState) repeats(w float64, satisfied bool) bool {
	return st.inForce.holds(w) && (!st.rec.Protect.SeenRunning || satisfied)
}

// refuse is the reason a raise of load i to w is refused, empty where it may
// go ahead.
func (p *pass) refuse(i int, w float64, exempt, covered, running bool) Reason {
	v, st := p.loads[i], p.f.gate[i]
	cfg := v.cfg
	switch {
	case w > cfg.MaxW(): // DEF-HARD-LIMIT
		return ReasonHardLimit
	case p.siteBreach(i, w):
		return ReasonSiteHardLimit
	case !running && !p.repeats(i, w) && !cfg.Load.Protections.MayStart(st.rec.Protect, p.now): // OBL-SAFETY-001.C6
		return ReasonProtection
	case !p.siteFresh: // REQ-RAISE-UNDER-CAP-001.C3
		return ReasonSiteStale
	}
	// REQ-RAISE-UNDER-CAP-001.C2: within the headroom the latest fresh site
	// reading leaves under the lowest cap in force, less what the pass's
	// earlier raises took.
	if c := cfg.LowestCap(p.snap.peakCapW); c > 0 && w > cfg.CapLevel(c, p.snap.grid.Value+p.usedW, st.inForce.draw(), v.drawW) {
		return ReasonHeadroom
	}
	if !exempt && !covered {
		return ReasonNoPass
	}
	return ""
}

// siteBreach reports whether load i counted at w, with every other load as
// the pass counts it, would break the site's hard limit.
func (p *pass) siteBreach(i int, w float64) bool {
	v := p.loads[i]
	return p.totalA-v.countedA+p.f.in().AmpsAt(i, math.Max(w, v.countW), v.rep.Voltage, p.now) > p.f.in().Site().HardLimitA+siteEpsA
}

// take deducts a passed raise of load i to w from the shared headroom and the
// site's hard limit: the import it adds, from the load counted at no more
// than it can draw, and the current it is counted at.
func (p *pass) take(i int, w float64) {
	p.usedW += w - math.Min(p.f.gate[i].inForce.draw(), p.loads[i].drawW)
	p.count(i, w)
}

// count counts load i at w, where that is more than it is counted at, against
// the site's hard limit for the rest of the pass: every passed command, not
// only a raise, so a later load in the pass sees it.
func (p *pass) count(i int, w float64) {
	v := &p.loads[i]
	if a := p.f.in().AmpsAt(i, math.Max(w, v.countW), v.rep.Voltage, p.now); a > v.countedA {
		p.totalA += a - v.countedA
		v.countedA = a
	}
}

// deliver hands a passed command to load i's driver and keeps the gate's
// record of it: the command in force, when it was sent and the protection
// state, so a stop by one path counts against a start by another. A command
// is sent only while the gate's clock has not passed its deadline, judged
// immediately before the send (OBL-SAFETY-001.C4); one too late, or one the
// driver could not send, leaves the command in force as it was, which is what
// is reported passed.
func (f *Interface) deliver(i int, p Passed, running bool, now time.Time, v view) Passed {
	st := &f.gate[i]
	if f.clock.Now().After(p.deadline) {
		p.command, p.reason, p.hold = st.inForce, ReasonLate, false
		return p
	}
	p.level = f.in().DeviceLevel(i, p.command.draw(), v.stepA, v.rep.Voltage, now)
	if err := f.drv[i].Send(p); err != nil {
		// A driver that refused the command as past its deadline, time spent
		// inside the send included, sent nothing: held back as too late.
		p.command, p.reason, p.hold = st.inForce, ReasonNotDelivered, false
		if errors.Is(err, ErrExpired) {
			p.reason = ReasonLate
		}
		return p
	}
	if p.hold {
		// The driver held the load at its floor: that is the command in
		// force, and the one the core is told it received.
		floorW := v.cfg.Load.FloorW
		p.command, p.reason, p.level = FromCore(v.cfg.Levels().Settle(core.Level(floorW), floorW)), ReasonHeldAtFloor, p.floor
	}
	cmd := p.command
	if cmd.Kind == None && st.rec.Lost {
		// A lost load is passed nothing: the command in force and the
		// protection record stay as they are (DEC-DEVICES-OWN-THEIR-FAIL-SAFE).
		return p
	}
	st.sentW = f.sentWatts(i, p, v, now)
	decl := f.in().Load(i).Protections
	pr := &st.rec.Protect
	switch {
	case cmd.Kind == None, cmd.Kind == Keep:
	case cmd.runs() && !running && !st.repeats(cmd.W, v.rep.Satisfied):
		// A repeat of a command still holding, of a load not seen running
		// under it or satisfied, is no start: the record keeps what the load
		// reports (REQ-SELF-STOPPED-LOAD-001.C2).
		*pr = pr.Started(decl, now)
	case !cmd.runs() && (running || !pr.Known) && pr.MayRun():
		*pr = pr.Stopped(now)
	}
	st.inForce = cmd
	return p
}

// sentWatts is the level a driver accepted in watts: a level in amps at the
// voltage it was converted with, one in watts as it is, and an on/off command,
// which carries no level of its own, at the command's watts.
func (f *Interface) sentWatts(i int, p Passed, v view, now time.Time) float64 {
	switch {
	case p.command.Kind == OnOff:
		return p.command.draw()
	case f.in().Load(i).Declaration.Unit == device.Watts:
		return p.level
	}
	return p.level * f.in().Voltage(i, v.rep.Voltage, now)
}
