package core

import (
	"math"
	"time"
)

// CapClaim is the memory of an underdraw cap for the load's claim of the room
// under the site's limits: once the cap ends, the claim stays at the capped
// level of the highest draw measured since, until the load draws more than it
// last did under the cap by more than the tolerance, or a new session or
// demand begins (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
type CapClaim struct {
	Held              bool
	CappedW, HighW    float64
	Session, Occasion time.Time
}

// occasion is what a new one of ends a cap's memory: the session, or for a
// load with no sessions the demand's occurrence.
func occasion(next State, in Inputs) (session, demand time.Time) {
	if !next.SessionStart.IsZero() {
		return next.SessionStart, time.Time{}
	}
	return time.Time{}, in.Standing.EndsAt
}

func (c CapClaim) observe(toleranceW float64, next State, in Inputs, fresh bool) CapClaim {
	session, demand := occasion(next, in)
	if c.Held && (!session.Equal(c.Session) || !demand.Equal(c.Occasion)) {
		c = CapClaim{}
	}
	if !fresh {
		return c
	}
	drawW := in.LoadDraw.Value
	switch {
	case next.Control.Capped:
		return CapClaim{Held: true, CappedW: drawW, Session: session, Occasion: demand}
	case c.Held && drawW > c.CappedW+toleranceW:
		return CapClaim{}
	case c.Held:
		c.HighW = math.Max(c.HighW, drawW)
	}
	return c
}

// ClaimW is what the load takes of the room under the site's limits from the
// other loads: its [Config.OwnClaimW], but for a load barred from taking room
// ([Config.Bar]) no more than the floor its protection holds it at
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
func (cfg Config) ClaimW(in Inputs, prev State, takesSpare, heldOff, heldOn bool, now time.Time) float64 {
	if !cfg.Bar(in, prev, now).Shut() {
		return cfg.OwnClaimW(in, prev, takesSpare, heldOff, heldOn, now)
	}
	if heldOn && prev.Command.W() > 0 {
		return cfg.Load.FloorW
	}
	return 0
}

// OwnClaimW is what the load's own grant of the room is judged with: the
// highest level it could be commanded now were the limits to leave it all the
// room, under every bound on its own level and in whole steps, zero where it
// would be commanded nothing. takesSpare is whether its demand permits surplus
// draw, heldOff whether a protection holds it from starting and heldOn whether
// one holds it from stopping. A wait that ends by itself does not lower it. A
// bar that only keeps the load from taking room from others (no commissioning
// pass, a wait for a restart, restarts spent) does not lower it either, so the
// load's own decision is what it would be without the bar.
func (cfg Config) OwnClaimW(in Inputs, prev State, takesSpare, heldOff, heldOn bool, now time.Time) float64 {
	floor := cfg.Load.FloorW
	cmdW := prev.Command.W()
	on := cmdW > 0
	w := 0.0
	switch req, _ := effectiveRequest(in); {
	case !cfg.Reducible(in, now) || req.Kind == RequestStop || heldOff && !on:
	case takesSpare:
		w = cfg.CeilingW()
	case in.Satisfied && on && cfg.Kind != KindOnOff:
		w = floor
	default:
		w = cfg.GuaranteedLevelW(in, prev, now)
	}
	if w > 0 {
		if !in.FailSafeConfirmed {
			w = math.Min(w, floor)
		}
		if cfg.Kind == KindContinuous {
			ctl := cfg.controlFor(prev, in.Observed.StepW)
			switch {
			case prev.Control.Capped && on:
				w = math.Min(w, ctl.CapW(in.LoadDraw.Value))
			case prev.CapClaim.Held:
				w = math.Min(w, ctl.CapW(prev.CapClaim.HighW))
			}
			if on && !prev.Control.Capped && prev.Control.SeenNotFollowing(ctl, cmdW, in.LoadDraw) {
				// Measured not to follow its last command: it claims that.
				w = math.Min(w, cmdW)
			}
		}
	}
	if heldOn && on {
		w = math.Max(w, floor)
	}
	return w
}

// ForcedW is the level a forced run on the inputs would be given were the
// other loads to leave it all the room under the site's limits, zero where
// none would run: its own bounds and its bars apply
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
func (cfg Config) ForcedW(in Inputs, prev State, heldOff, heldOn bool, now time.Time) float64 {
	if req, _ := effectiveRequest(in); req.Kind != RequestForced {
		return 0
	}
	in.SiteRoom = Room{}
	return math.Min(cfg.GuaranteedLevelW(in, prev, now), cfg.ClaimW(in, prev, false, heldOff, heldOn, now))
}

// CapRoomW is what an import cap leaves one load for a latest start: the cap
// less the mean house load, counting on no solar or battery, and less the
// forced runs on other loads, +Inf with no cap
// (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD, REQ-LATEST-START-001.C3).
func (cfg Config) CapRoomW(in Inputs, houseW, forcedW float64) float64 {
	if c := lowestCap(cfg.ImportLimitW, in.PeakCapW); c > 0 {
		return c - houseW - forcedW
	}
	return math.Inf(1)
}

// PlanningW is the level a latest start assumes the load can be given in
// roomW, what the site's limits leave it: the most it may be commanded to,
// within the room and in whole steps where the room cuts it, and at least its
// floor
// (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
func (cfg Config) PlanningW(roomW float64) float64 {
	w := math.Min(cfg.CeilingW(), roomW)
	if w < cfg.CeilingW() {
		if step := cfg.StepW(); step > 0 {
			w = math.Floor(w/step+1e-9) * step
		}
	}
	return math.Max(w, cfg.Load.FloorW)
}
