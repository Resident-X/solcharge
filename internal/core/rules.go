package core

import (
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// The decision core's own limit, headroom, freshness and run-state rules, as
// one small pure seam the load gate judges commands by, so the gate applies
// the same rules as the core rather than a second copy of them
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE). The protection rules are the
// protect layer's own, which the gate reads directly.

// SiteFresh reports whether the site's grid reading is fresh at now by the
// core's own rule ([site.Bounds.Fresh]), which never reads a source's clock
// (DEF-STALE-MEASUREMENT).
func (cfg Config) SiteFresh(grid site.Reading, now time.Time) bool {
	return cfg.Site.Fresh(site.Inputs{Grid: grid}, now)
}

// DrawFresh reports whether the load's own draw reading is fresh at now by the
// core's own rule.
func (cfg Config) DrawFresh(draw site.Reading, now time.Time) bool {
	return cfg.Load.Draw.Fresh(draw, now)
}

// MaxW is the most the load may be commanded to: the lower of its hard limit,
// the site's and its declared maximum, as the installation configuration
// hands them to the core (DEF-HARD-LIMIT).
func (cfg Config) MaxW() float64 { return cfg.Control.MaxW }

// LowestCap is the lowest import cap in force, of the site's import limit and
// the standing policy's peak-import cap; zero when neither is.
func (cfg Config) LowestCap(peakCapW float64) float64 {
	return lowestCap(cfg.ImportLimitW, peakCapW)
}

// CapLevel is the most the load may draw under capW on a fresh site reading
// of gridW, with its command in force cmdW and its latest fresh draw drawW,
// by the core's one headroom rule ([continuous.Config.CapHeadroom]): a load
// still moving toward an earlier command counts at no more than it can draw.
func (cfg Config) CapLevel(capW, gridW, cmdW, drawW float64) float64 {
	return cfg.Control.CapHeadroom(capW, gridW, cmdW, drawW-gridW)
}

// RunState is the load's run state as the inputs show it at now, by the
// core's one rule (DEC-LAYERED-PURE-DECISION-CORE): running when it reports
// running or a fresh measurement of its draw is above the configured
// tolerance; stopped when neither holds and it reports stopped, a fresh
// measurement shows no draw, or it is unavailable; otherwise unknown.
func (cfg Config) RunState(in Inputs, now time.Time) protect.Found {
	return cfg.observed(in, cfg.Load.Draw.Fresh(in.LoadDraw, now))
}

// advance brings a load's protection record up to the run state seen at now,
// by the core's one run-state rule (REQ-PROTECTION-STATE-UNKNOWN-001): from
// [protect.Begin] at the first decision (found taking in a command in force
// then), by [protect.State.Observe] after it; a load whose run state is
// unknown on its return from a lost stretch (lapsed) is taken as having both
// just started and just stopped; and a load that is unavailable and seen
// stopped, or faulted, has left its running state by itself, so its
// protections do not hold the command (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING,
// OBL-SAFETY-001.C13). The decision step and [Config.Track] both advance
// their record through it.
func (cfg Config) advance(p protect.State, found, seen protect.Found, lapsed bool, in Inputs, now time.Time) protect.State {
	if p.Begun.IsZero() {
		p = protect.Begin(now, found, seen)
	} else {
		p = p.Observe(cfg.Load.Protections, seen, now)
	}
	if lapsed && seen == protect.Unknown {
		p = p.Unknown(now)
	}
	if !in.Available && seen == protect.Stopped || in.Fault {
		p = p.Left(cfg.Load.Protections, now)
	}
	return p
}

// Record is one record of whether a load runs, kept outside the decision
// step by a holder that commands the load (the load gate): its protection
// state and whether its link is lost.
type Record struct {
	Protect protect.State
	Lost    bool
}

// Held reports whether the record holds the load running: its run state is
// known and it runs. A load the record does not hold running is off, so any
// command to run it is a start (DEC-LAYERED-PURE-DECISION-CORE,
// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE). A lost load is not held
// running: its device fail-safe, not the holder's command, commands it
// (DEC-DEVICES-OWN-THEIR-FAIL-SAFE).
func (r Record) Held() bool { return !r.Lost && r.Protect.Known && r.Protect.Running }

// Track is the one step that advances a record kept outside the decision step
// from the load's inputs at now, with cmd the command in force at the load
// and sentAt when it was sent, by the core's own run-state rules
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE):
//   - a load lost by the core's loss rule ([Config.lost]) has a stop pending
//     from its fail-safe ([protect.State.Lost]), once per lost stretch;
//   - otherwise the record follows its run state as the core sees it
//     ([Config.advance]), as unknown where that is unknown on its return;
//   - a load the record holds running that has not drawn, by a fresh
//     measurement taken more than its response time after the command in
//     force was sent, has left its running state, even while it reports
//     running (REQ-SELF-STOPPED-LOAD-001): it stopped by itself, so the next
//     command to run it is a start.
//
// Each change fires only on a change in what the inputs show, so tracking the
// same inputs again changes nothing.
func (cfg Config) Track(prev Record, in Inputs, cmd Command, sentAt, now time.Time) Record {
	if cfg.lost(in, now) {
		if !prev.Lost {
			prev.Protect, prev.Lost = prev.Protect.Lost(), true
		}
		return prev
	}
	drawFresh := cfg.Load.Draw.Fresh(in.LoadDraw, now)
	seen := cfg.observed(in, drawFresh)
	found := seen
	if prev.Protect.Begun.IsZero() && cmd.W > 0 && !cmd.Keep && !cmd.None {
		found = protect.Running
	}
	next := Record{Protect: cfg.advance(prev.Protect, found, seen, prev.Lost, in, now)}
	if next.Held() && !prev.Lost && cfg.leftCommand(cfg.Control, in, cmd, sentAt, drawFresh) {
		next.Protect = next.Protect.Left(cfg.Load.Protections, now)
	}
	return next
}
