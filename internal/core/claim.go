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

// ClaimW is what the load claims of the room under the site's limits: the
// highest level it could be commanded now were the limits to leave it all the
// room, under every bound on its own level and in whole steps, zero where it
// would be commanded nothing. takesSpare is whether its demand permits surplus
// draw, heldOff whether a protection holds it from starting and heldOn whether
// one holds it from stopping. A wait that ends by itself does not lower it
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
func (cfg Config) ClaimW(in Inputs, prev State, takesSpare, heldOff, heldOn bool, now time.Time) float64 {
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
			fresh := cfg.DrawFresh(in.LoadDraw, now)
			drawW := in.LoadDraw.Value
			switch {
			case prev.Control.Capped && on:
				w = math.Min(w, ctl.CapW(drawW))
			case prev.CapClaim.Held:
				w = math.Min(w, ctl.CapW(prev.CapClaim.HighW))
			case on && fresh && drawW < cmdW-ctl.ToleranceW:
				// Not yet seen to follow its last command: it claims that.
				w = math.Min(w, cmdW)
			}
		}
	}
	if heldOn && on {
		w = math.Max(w, floor)
	}
	return w
}
