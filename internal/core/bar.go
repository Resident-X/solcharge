package core

import "time"

// Bar is what keeps a load from taking room under the site's limits, judged
// once for its claim, for the time a latest start keeps for its deadline and
// for a preview's held answer
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME). Room is no part of it,
// and a wait that ends with no time known (a stale reading, an unconfirmed
// fail-safe, a check under way, a turn to change) is none. Its zero value is
// none.
type Bar struct {
	// Open says no end is known: a lost or faulted load, a stop with no end,
	// no commissioning pass, restarts spent.
	Open bool
	// Until is the known end of a timed bar, zero for none: a stop with an
	// end, a minimum off time or a wait for a restart.
	Until time.Time
	// Absent says the load is unavailable, as an unplugged car is.
	Absent bool
	// Idle says the load reports it wants nothing; it claims the floor it is
	// held at.
	Idle bool
	// Hold is what the bar was judged from, which names it.
	Hold ForcedHold
}

// Shut reports whether the load can take no room now by anything but its
// being idle.
func (b Bar) Shut() bool { return b.Open || b.Absent || !b.Until.IsZero() }

// LeavesTime reports whether a latest start keeps time for the load's run to
// the deadline by.
func (b Bar) LeavesTime(by time.Time) bool {
	switch {
	case b.Absent:
		// An absent car is kept no time, so no other load imports early for
		// it; this one line keeps it instead.
		return false
	case b.Open || b.Idle:
		return false
	}
	return b.Until.IsZero() || b.Until.Before(by)
}

// Bar is what bars the load from taking room at now.
func (cfg Config) Bar(in Inputs, prev State, now time.Time) Bar {
	h := cfg.lasting(cfg.down(in, now), in, prev, now)
	h.Uncommissioned = in.Uncommissioned
	h.Stopped = in.Request.Kind == RequestStop
	b := Bar{Open: h.Lost || h.Fault || h.Uncommissioned || h.RestartSpent, Absent: h.Unavailable, Idle: in.Satisfied}
	until := func(t time.Time) {
		if t.After(b.Until) {
			b.Until = t
		}
	}
	if in.Request.Kind == RequestStop {
		b.Open = b.Open || in.Request.EndsAt.IsZero()
		until(in.Request.EndsAt)
	}
	until(h.Protection.Ends)
	if h.SelfStopped && !h.RestartSpent {
		until(h.RestartAt)
	}
	b.Hold = h
	return b
}

// nameBar tells a load under a bar ([Config.Bar]) the bar: in place of a site
// room limit, and where the load would be started or raised or is owed a
// guaranteed draw above what it runs at. Of several the first in
// [ForcedHold.Reason]'s order is named; an out-of-date reading and an
// unconfirmed fail-safe keep their place in it, ahead of a protection time, a
// restart and an idle report
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME,
// REQ-LOSS-BY-CONSTRAINT-001.C1).
func (t *tick) nameBar(d *Decision) {
	bar := t.cfg.Bar(t.in, t.prev, t.now)
	h := bar.Hold
	// What this decision clears is in the state before it and no longer a bar:
	// a self-stop of a load seen running again, and a protection against
	// starting a load that is on.
	if !t.next.SelfStopped {
		h.SelfStopped, h.RestartSpent = false, false
	}
	if t.next.Protect.Running {
		h.Protection = ProtectionHold{}
	}
	// A self-stop found at this decision is not yet in the state before it.
	if d.StoppedByItself && (d.RestartSpent || !d.RestartAt.IsZero()) {
		h.SelfStopped, h.RestartSpent = true, d.RestartSpent
	}
	if !bar.Shut() && !bar.Idle && !h.SelfStopped {
		return
	}
	// A stop a protection still delays is not yet a bar, and a reduction made
	// for import over the site's limit is what was done to the load, not room
	// it was refused.
	if h.Stopped && d.Command.W() > 0 || t.p.limited && d.Binding == bindingOfRule(ruleLimitReduction) {
		return
	}
	room := d.Binding == BindingSiteHardLimit || d.Binding == BindingImportCap
	owed := d.Command.W() > t.cmdW || t.cfg.GuaranteedLevelW(t.in, t.prev, t.now) > t.cmdW
	if !room && !owed {
		return
	}
	id, ok := namedBar(h, d.Binding)
	if !ok {
		return
	}
	if id == ruleProtection {
		// A copy, so that only a decision told a protection allocates.
		p := h.Protection
		d.Hold = &p
	}
	d.Limit, d.Binding = ForcedLimit{}, bindingOfRule(id)
	d.Reason = reason(d.Binding, d.Hold, t.cfg.Zone)
	if h.Stopped && id == ruleRequest {
		d.Reason = stoppedWords
	}
}

// namedBar is the rule of the bar h a decision bound by binding is told, and
// whether it is told one: the first in [ForcedHold.Reason]'s order, with an
// out-of-date reading and an unconfirmed fail-safe keeping their place.
func namedBar(h ForcedHold, binding Binding) (ruleID, bool) {
	switch {
	case h.Lost:
		return ruleLost, true
	case h.Fault:
		return ruleFault, true
	case h.Unavailable:
		return ruleUnavailable, true
	case h.Stopped:
		return ruleRequest, true
	case h.Uncommissioned:
		return ruleUncommissioned, true
	case binding == BindingStale || binding == BindingFailSafe:
	case h.RestartSpent:
		return ruleSelfStopped, true
	case h.Protection.What != "" && !h.Protection.Ends.IsZero():
		return ruleProtection, true
	case h.SelfStopped:
		return ruleSelfStopped, true
	case h.Satisfied:
		return ruleIdle, true
	}
	var none ruleID
	return none, false
}

// NoRoom reports whether the load's floor does not fit in what is left of the
// site's limits, capW watts under an import cap and leftA amps under the hard
// limit (each +Inf for none) at ampsPerW amps a watt of the load, and the
// limit that leaves it no room.
func (cfg Config) NoRoom(in Inputs, capW, leftA, ampsPerW float64) (ForcedLimit, bool) {
	const roundW = 0.5
	floor := cfg.Load.FloorW
	switch {
	case ampsPerW > 0 && floor*ampsPerW > leftA+roundW*ampsPerW:
		return ForcedLimit{By: limitSiteHard}, true
	case floor > capW+roundW:
		by := limitPeakCap
		if cfg.ImportLimitW > 0 && lowestCap(cfg.ImportLimitW, in.PeakCapW) == cfg.ImportLimitW {
			by = limitSiteImport
		}
		return ForcedLimit{By: by}, true
	}
	return ForcedLimit{}, false
}

// DemandHeld is what keeps the load from serving a demand or a target, and
// whether anything does: the holds of [Config.HeldNow] judged with no limit's
// room taken from the load, or its floor not fitting the site's limits beside
// the forced runs. leftA is as in [Config.NoRoom]; capW is the import cap less
// the forced runs on other loads, and not less the house load, which is a
// wait. Surplus needs no room under an import cap, so the cap holds a demand
// only where the site as it reads now leaves no room either. Room another load
// will give up or finish with is a wait, and holds nothing
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
func (cfg Config) DemandHeld(in Inputs, prev State, now time.Time, decidedW, capW, leftA, ampsPerW float64) (ForcedRun, bool) {
	free, own := in, cfg
	free.SiteRoom, free.PeakCapW, own.ImportLimitW = Room{}, 0, 0
	run := own.HeldNow(free, prev, now, decidedW)
	lim, none := cfg.NoRoom(in, capW, leftA, ampsPerW)
	if none && lim.By != limitSiteHard {
		none = cfg.HeldNow(in, prev, now, decidedW).Limit.Holds()
	}
	if !none {
		return run, run.Hold.Holds()
	}
	if !run.Hold.Stopping {
		run.Limit = lim
		if run.Hold.Holds() {
			run.Hold.Room, run.Hold.LevelW = true, 0
		}
	}
	return run, true
}
