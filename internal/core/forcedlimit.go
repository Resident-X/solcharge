package core

import (
	"math"
	"strings"
	"time"

	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/plain"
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
}

// Holds reports whether a limit holds the run.
func (l ForcedLimit) Holds() bool { return l.By != "" }

// Words says that the run is limited, to what and by which limit, or that it
// does not run and which limit holds it (REQ-LIMITED-FORCED-RUN-002.C1).
func (l ForcedLimit) Words() string {
	if !(l.LevelW > 0) {
		return "The forced run is not running. " + strings.ToUpper(l.By[:1]) + l.By[1:] + " leaves no room for it."
	}
	return "The forced run is limited to " + plain.Power(math.Round(l.LevelW)) + " by " + l.By + "."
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
	return ForcedLimit{By: low.by, LevelW: w, Scheduled: scheduled}, low.bind
}

// ForcedHold is what outranks the limits and keeps a forced run below its
// power: the load is lost, faulted or unavailable, a reading it relies on is
// out of date, or its fail-safe is unconfirmed. Its zero value is none.
type ForcedHold struct {
	// Lost, Fault and Unavailable are the holds under which the load does not
	// run; at most one is set, the first in this order, and no other hold with
	// it.
	Lost, Fault, Unavailable bool
	// Stale and FailSafe are the holds in force on a load that is none of those.
	Stale, FailSafe bool
	// LevelW is what the load draws while held, zero where it does not run.
	LevelW float64
	// Room says a limit keeps the run down too, so room has to return as well
	// before it starts or rises.
	Room bool
}

// Holds reports whether the run is held.
func (h ForcedHold) Holds() bool {
	return h.Lost || h.Fault || h.Unavailable || h.Stale || h.FailSafe
}

// Reason is why the run is held, in the status's words, the stale reading
// first (OBL-USABILITY-001.C2). A load that does not run is not also said to be
// held at its lowest level.
func (h ForcedHold) Reason() string {
	switch {
	case h.Lost:
		return reasons[BindingLost]
	case h.Fault:
		return reasons[BindingFault]
	case h.Unavailable:
		return reasons[BindingUnavailable]
	case h.Stale && h.FailSafe && h.LevelW > 0:
		return reasons[BindingStale] + " " + reasons[BindingFailSafe]
	case h.Stale:
		return reasons[BindingStale]
	case h.FailSafe && !(h.LevelW > 0):
		return failSafeOffWords
	case h.FailSafe:
		return reasons[BindingFailSafe]
	}
	return ""
}

// forcedHold is the hold on a forced run of the guaranteed draw g and the
// power given. A lost load is not commanded, and a faulted or unavailable one
// is off, whatever else holds. Otherwise it is the stale-data rule and the
// unconfirmed fail-safe's floor the decision applies, from the command in
// force, and its level is what those two rules alone allow.
func (cfg Config) forcedHold(k controller, in Inputs, prev State, g, power float64, now time.Time) ForcedHold {
	switch {
	case cfg.lost(in, now):
		return ForcedHold{Lost: true}
	case in.Fault:
		return ForcedHold{Fault: true}
	case !in.Available:
		return ForcedHold{Unavailable: true}
	}
	drawFresh := cfg.Load.Draw.Fresh(in.LoadDraw, now)
	lc := lowerCtx{cfg: cfg, next: &prev, cmdW: prev.Command.W(), failSafeConfirmed: in.FailSafeConfirmed,
		fresh: drawFresh && cfg.Site.Fresh(in.Site, now), drawFresh: drawFresh, allowanceW: g,
		guaranteedFn: k.requestLevel, now: now}
	stale, failSafe := entryOf(ruleStale).lower(lc), entryOf(ruleFailSafe).lower(lc)
	w := math.Inf(1)
	for _, r := range []rule{stale, failSafe} {
		if r.on {
			w = math.Min(w, r.w)
		}
	}
	if !(w+wattTolerance < power) {
		return ForcedHold{}
	}
	return ForcedHold{Stale: stale.on, FailSafe: failSafe.on && failSafe.w+wattTolerance < power, LevelW: w}
}

// held is the run with the hold on it, where there is one; level is what the
// limits alone give the run.
func (run ForcedRun) held(h ForcedHold, level float64) ForcedRun {
	if !h.Holds() {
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
		grid := in.Site.Grid.Value
		if fit := cfg.fitW(ctl, ctl.CapHeadroom(capW, grid, cmdW, in.LoadDraw.Value-grid)); fit+wattTolerance < power {
			w, b = math.Min(w, fit), bindingOfRule(ruleCapReduction)
		}
	}
	lim, _ := cfg.forcedLimit(k, ctl, in, b, w, now)
	run := ForcedRun{PowerW: power, Limit: lim, OwnMaximum: lim.Holds() && most <= w+wattTolerance}
	return run.held(cfg.forcedHold(k, in, prev, g, power, now), w)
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
