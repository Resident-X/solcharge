package load

import (
	"math"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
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
	ReasonUnknownLoad   Reason = "unknown-load"
)

// Issued is one command a path issues to the named load.
type Issued struct {
	Load    string
	Command Command
}

// Site is what the gate reads of the site for one pass: the latest site grid
// reading and the standing policy's peak-import cap, zero for none.
type Site struct {
	Grid     site.Reading
	PeakCapW float64
}

// Passed is a command the gate passed: the command actually sent to the load,
// the command issued, and the reason it was lowered. Only the gate makes one
// its drivers accept ([Binding.Accepts]), so a driver forwards only what its
// own interface's gate passed.
type Passed struct {
	load            string
	issued, command Command
	reason          Reason
	by              *Interface
}

// Load is the load it is for.
func (p Passed) Load() string { return p.load }

// Command is the command passed to the load.
func (p Passed) Command() Command { return p.command }

// Issued is the command the path issued.
func (p Passed) Issued() Command { return p.issued }

// Reason is why it was lowered; empty where it passed as issued.
func (p Passed) Reason() Reason { return p.reason }

// gateState is the gate's record of one load: the command in force at it, as
// the gate last delivered it whichever path issued it, and when it was sent;
// the one record of whether it runs, kept by the core's own run-state step
// ([core.Config.Track]); and, while it is lost and on its return, the command
// it was counted at when its link was lost.
type gateState struct {
	inForce Command
	sentAt  time.Time
	rec     core.Record
	lostW   float64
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
	countedA      float64
}

// pass is one pass's shared judgement: the site's freshness and what earlier
// raises in the pass have taken of the import headroom and the site's hard
// limit.
type pass struct {
	f         *Interface
	s         Site
	now       time.Time
	siteFresh bool
	loads     []view
	usedW     float64 // import the pass's earlier raises add
	totalA    float64 // every load counted against the site's hard limit
}

// Pass passes one decision's commands for every load together, in the order
// given, and hands each passed command to its load's driver
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE). It only ever lowers: it passes
// the command issued or a lower one, never a higher one, and never keeps
// running or restarts a load a command has cut or stopped. A raise (from off
// a start; for a running load measured from the higher of the command in
// force and its current floor) is refused, by passing the command in force,
// where it would break the load's hard limit or the site's, start against a
// declared protection's bar on starts, rest on a stale site reading, exceed
// the headroom the latest fresh site reading leaves under the lowest import
// cap in force, or, for the control mode, has no covering commissioning pass
// in passes. Each passed raise is deducted from the shared headroom and the
// site's hard limit. A load whose fail-safe is not confirmed armed for its
// current link, or whose own draw reading is stale, gets no more than its
// floor. Every rule is the decision core's own. A load runs, for the gate,
// only while the one record the core's run-state step keeps holds it running
// ([core.Record.Held]); any command to run a load it does not hold running is
// a start. A refused start leaves the load off, or, where its run state is
// unknown, as it is at no more than its floor. A command is handed to its
// load only while the clock has not passed deadline, the decision's time plus
// the decision bound, judged immediately before each send (OBL-SAFETY-001.C4).
// It returns each command passed with the reason it was lowered, which the
// caller writes back into the core's state as the command in force
// ([core.Received]); one sent too late is the command in force, with
// [ReasonLate].
func (h *Path) Pass(issued []Issued, s Site, passes map[string]bool, now, deadline time.Time) []Passed {
	f := h.Interface
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.view(s, now)
	out := make([]Passed, 0, len(issued))
	for _, is := range issued {
		i, ok := f.byKey[is.Load]
		if !ok {
			out = append(out, Passed{load: is.Load, issued: is.Command, command: Command{Kind: None}, reason: ReasonUnknownLoad})
			continue
		}
		cmd, reason, running := p.judge(i, is.Command, h.commissioning, passes[is.Load])
		out = append(out, f.deliver(i, Passed{load: is.Load, issued: is.Command, command: cmd, reason: reason, by: f}, running,
			now, deadline))
	}
	return out
}

// view reads every load for one pass, and brings the record the gate keeps for
// each up to what it shows by the core's own run-state step
// ([core.Config.Track]): from [protect.Begin] the first time the gate sees it,
// so a restarted gate assumes its run state the most restrictive way, as the
// core does (REQ-PROTECTION-STATE-UNKNOWN-001). A load lost by the core's loss
// rule is commanded by its device fail-safe, not the gate, so its command in
// force is off from then (DEC-DEVICES-OWN-THEIR-FAIL-SAFE); it stays counted
// against the site's hard limit at the command it had until it has returned.
func (f *Interface) view(s Site, now time.Time) *pass {
	p := &pass{f: f, s: s, now: now, loads: make([]view, len(f.drv))}
	for i, d := range f.drv {
		v := view{rep: d.Report()}
		v.cfg = f.inst.CoreConfig(i, v.rep.Voltage, now)
		if i == 0 {
			p.siteFresh = v.cfg.SiteFresh(s.Grid, now)
		}
		v.seen = v.cfg.RunState(v.rep.Inputs(s.Grid), now)
		v.drawFresh = v.cfg.DrawFresh(v.rep.Draw, now)
		if v.drawFresh {
			v.drawW = v.rep.Draw.Value
		}
		if r := v.rep.Draw; !r.Received.IsZero() && !r.Received.After(now) && r.Value >= v.cfg.Load.Draw.Min &&
			r.Value <= v.cfg.Load.Draw.Max {
			v.countW = r.Value
		}
		st := &f.gate[i]
		if st.rec.Protect.Begun.IsZero() && !st.rec.Lost {
			st.inForce = Command{Kind: Level}
		}
		returning := st.rec.Lost
		if !returning {
			st.lostW = 0
		}
		st.rec = v.cfg.Track(st.rec, v.rep.Inputs(s.Grid), st.inForce.Core(), st.sentAt, now)
		if st.rec.Lost && !returning {
			st.lostW, st.inForce = st.inForce.draw(), Command{Kind: Level}
		}
		v.countedA = f.inst.AmpsAt(i, math.Max(math.Max(st.inForce.draw(), st.lostW), v.countW), v.rep.Voltage, now)
		p.totalA += v.countedA
		p.loads[i] = v
	}
	return p
}

// judge is the command the gate passes for an issued one to load i, the
// reason it lowered it, and whether the load runs as the gate sees it.
func (p *pass) judge(i int, issued Command, exempt, covered bool) (Command, Reason, bool) {
	v, st := p.loads[i], p.f.gate[i]
	floor := v.cfg.Load.FloorW
	in := st.inForce
	// DEC-LAYERED-PURE-DECISION-CORE: a load runs only while the one record
	// holds it running; any other is off, so a command to run it is a start,
	// judged from zero.
	running := st.rec.Held()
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
		return issued.at(w), reason, running
	}
	if !(w > base) {
		return issued.at(w), reason, running
	}
	if r := p.refuse(i, w, exempt, covered, running); r != "" {
		// A refused raise passes the command in force, at the level the load
		// runs at; a refused start leaves the load off, never the command in
		// force, which may be the start itself.
		back := Command{Kind: Level}
		switch {
		case running && in.Kind != None && in.Kind != Keep:
			back = in.at(base)
		case running:
			back = back.at(base)
		case !st.rec.Protect.Known, v.seen != protect.Stopped:
			// It may run (its run state is unknown, or it reports running
			// though its measured draw shows it has left its running
			// state): a command to off would be a stop no rule has judged,
			// so whether it runs is left unchanged, at no more than its
			// floor, as the core's own protection gate leaves it.
			back = Command{Kind: Keep, W: floor}
		}
		if back.draw() > w {
			back = back.at(w)
		}
		return back, r, running
	}
	p.take(i, w)
	return issued.at(w), reason, running
}

// refuse is the reason a raise of load i to w is refused, empty where it may
// go ahead.
func (p *pass) refuse(i int, w float64, exempt, covered, running bool) Reason {
	v, st := p.loads[i], p.f.gate[i]
	cfg := v.cfg
	const epsA = 1e-9
	switch {
	case w > cfg.MaxW(): // DEF-HARD-LIMIT
		return ReasonHardLimit
	case p.totalA-v.countedA+p.f.inst.AmpsAt(i, math.Max(w, v.countW), v.rep.Voltage, p.now) > p.f.inst.Site.HardLimitA+epsA:
		return ReasonSiteHardLimit
	case !running && !cfg.Load.Protections.MayStart(st.rec.Protect, p.now): // OBL-SAFETY-001.C6
		return ReasonProtection
	case !p.siteFresh: // REQ-RAISE-UNDER-CAP-001.C3
		return ReasonSiteStale
	}
	// REQ-RAISE-UNDER-CAP-001.C2: within the headroom the latest fresh site
	// reading leaves under the lowest cap in force, less what the pass's
	// earlier raises took.
	if c := cfg.LowestCap(p.s.PeakCapW); c > 0 && w > cfg.CapLevel(c, p.s.Grid.Value+p.usedW, st.inForce.draw(), v.drawW) {
		return ReasonHeadroom
	}
	if !exempt && !covered {
		return ReasonNoPass
	}
	return ""
}

// take deducts a passed raise of load i to w from the shared headroom and the
// site's hard limit: the import it adds, from the load counted at no more
// than it can draw, and the current it is counted at.
func (p *pass) take(i int, w float64) {
	v := &p.loads[i]
	p.usedW += w - math.Min(p.f.gate[i].inForce.draw(), v.drawW)
	a := p.f.inst.AmpsAt(i, math.Max(w, v.countW), v.rep.Voltage, p.now)
	p.totalA += a - v.countedA
	v.countedA = a
}

// deliver hands a passed command to load i's driver and keeps the gate's
// record of it: the command in force, when it was sent and the protection
// state, so a stop by one path counts against a start by another. A command
// is sent only while the clock has not passed deadline, judged immediately
// before the send (OBL-SAFETY-001.C4); one too late, or one the driver could
// not send, leaves the command in force as it was, which is what is reported
// passed.
func (f *Interface) deliver(i int, p Passed, running bool, now, deadline time.Time) Passed {
	st := &f.gate[i]
	if f.clock.Now().After(deadline) {
		p.command, p.reason = st.inForce, ReasonLate
		return p
	}
	if err := f.drv[i].Send(p); err != nil {
		p.command, p.reason = st.inForce, ReasonNotDelivered
		return p
	}
	cmd := p.command
	decl := f.inst.Loads[i].Protections
	pr := &st.rec.Protect
	switch {
	case cmd.Kind == None, cmd.Kind == Keep:
	case cmd.runs() && !running:
		*pr = pr.Started(decl, now)
		st.sentAt = now
	case !cmd.runs() && (running || !pr.Known) && pr.MayRun():
		*pr = pr.Stopped(now)
	}
	if cmd != st.inForce {
		st.sentAt = now
	}
	st.inForce = cmd
	return p
}
