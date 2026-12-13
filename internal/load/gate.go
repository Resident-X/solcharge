package load

import (
	"math"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// Caller is the path a command comes from.
type Caller int

// The paths that command loads.
const (
	// Control is the control mode.
	Control Caller = iota
	// Commissioning is the commissioning check, which runs before a
	// commissioning pass exists.
	Commissioning
)

// Reason is why the gate lowered a command; empty where it passed as issued.
type Reason string

// The reasons a command is lowered.
const (
	ReasonHardLimit     Reason = "hard-limit"
	ReasonSiteHardLimit Reason = "site-hard-limit"
	ReasonProtection    Reason = "device-protection"
	ReasonSiteStale     Reason = "site-reading-stale"
	ReasonHeadroom      Reason = "import-headroom"
	ReasonNoPass        Reason = "no-commissioning-pass"
	ReasonFailSafe      Reason = "fail-safe-unconfirmed"
	ReasonDrawStale     Reason = "draw-reading-stale"
	ReasonNotDelivered  Reason = "not-delivered"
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
// the command issued, and the reason it was lowered. Only the gate makes a
// valid one, so a driver that accepts only valid ones forwards only what the
// gate passed.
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

// Valid reports whether the gate made it.
func (p Passed) Valid() bool { return p.by != nil }

// gateState is the gate's record of one load: the command in force at it, as
// the gate last passed it whichever path issued it, and the state its
// declared protections are judged on.
type gateState struct {
	begun   bool
	inForce Command
	protect protect.State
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
// floor. Every rule is the decision core's own. It returns each command
// passed with the reason it was lowered, which the caller writes back into
// the core's state as the command in force ([core.Received]).
func (f *Interface) Pass(by Caller, issued []Issued, s Site, passes map[string]bool, now time.Time) []Passed {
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
		cmd, reason, running := p.judge(i, is.Command, by, passes[is.Load])
		out = append(out, f.deliver(i, Passed{load: is.Load, issued: is.Command, command: cmd, reason: reason, by: f}, running, now))
	}
	return out
}

// view reads every load for one pass, and brings the protection state the
// gate keeps for each up to what it shows: from [protect.Begin] the first
// time the gate sees it, so a restarted gate assumes its run state the most
// restrictive way, as the core does (REQ-PROTECTION-STATE-UNKNOWN-001).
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
		if !st.begun {
			st.begun, st.inForce, st.protect = true, Command{Kind: Level}, protect.Begin(now, v.seen, v.seen)
		} else {
			st.protect = st.protect.Observe(v.cfg.Load.Protections, v.seen, now)
		}
		v.countedA = f.inst.AmpsAt(i, math.Max(st.inForce.draw(), v.countW), v.rep.Voltage, now)
		p.totalA += v.countedA
		p.loads[i] = v
	}
	return p
}

// judge is the command the gate passes for an issued one to load i, the
// reason it lowered it, and whether the load runs as the gate sees it.
func (p *pass) judge(i int, issued Command, by Caller, covered bool) (Command, Reason, bool) {
	v, st := p.loads[i], p.f.gate[i]
	floor := v.cfg.Load.FloorW
	in := st.inForce
	running := in.runs() || v.seen == protect.Running
	base := in.draw()
	if in.Kind == Keep && v.seen != protect.Running {
		base = 0
	}
	if running {
		base = math.Max(base, floor)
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
		lower(math.Max(base, floor), ReasonProtection)
		return issued.at(w), reason, running
	}
	if !(w > base) {
		return issued.at(w), reason, running
	}
	if r := p.refuse(i, w, by, covered, running); r != "" {
		back := in
		switch {
		case !running && v.seen == protect.Unknown && !in.runs():
			// It may run: a command to off would be a stop no rule has
			// judged, so whether it runs is left unchanged, at no more than
			// its floor, as the core's own protection gate leaves it.
			back = Command{Kind: Keep, W: floor}
		case in.Kind == None, in.Kind == Keep && running:
			back = Command{Kind: Level}
		}
		if running {
			back = back.at(base)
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
func (p *pass) refuse(i int, w float64, by Caller, covered, running bool) Reason {
	v, st := p.loads[i], p.f.gate[i]
	cfg := v.cfg
	const epsA = 1e-9
	switch {
	case w > cfg.MaxW(): // DEF-HARD-LIMIT
		return ReasonHardLimit
	case p.totalA-v.countedA+p.f.inst.AmpsAt(i, math.Max(w, v.countW), v.rep.Voltage, p.now) > p.f.inst.Site.HardLimitA+epsA:
		return ReasonSiteHardLimit
	case !running && !cfg.Load.Protections.MayStart(st.protect, p.now): // OBL-SAFETY-001.C6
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
	if by == Control && !covered {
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
// record of it: the command in force and the protection state, so a stop by
// one path counts against a start by another. A command the driver could not
// send leaves the command in force as it was, which is what is reported
// passed.
func (f *Interface) deliver(i int, p Passed, running bool, now time.Time) Passed {
	st := &f.gate[i]
	if err := f.drv[i].Send(p); err != nil {
		p.command, p.reason = st.inForce, ReasonNotDelivered
		return p
	}
	cmd := p.command
	decl := f.inst.Loads[i].Protections
	switch {
	case cmd.Kind == None, cmd.Kind == Keep:
	case cmd.runs() && !running:
		st.protect = st.protect.Started(decl, now)
	case !cmd.runs() && (running || !st.protect.Known) && st.protect.MayRun():
		st.protect = st.protect.Stopped(now)
	}
	st.inForce = cmd
	return p
}
