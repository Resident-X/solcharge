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
	b := Bar{Open: h.Lost || h.Fault || in.Uncommissioned || h.RestartSpent, Absent: h.Unavailable, Idle: in.Satisfied}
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
	return b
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
