package core

import (
	"math"
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// The decision core's own limit, headroom, freshness and run-state rules, as
// one small pure seam the load gate judges commands by, so the gate applies
// the same rules as the core rather than a second copy of them
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE). The protection rules are the
// protect layer's own, which the gate reads directly.

// SiteFresh reports whether the site's measurements surplus rests on (the
// grid's, and a declared battery's power) are fresh at now by the core's own
// rule ([site.Config.Fresh]), which never reads a source's clock
// (DEF-STALE-MEASUREMENT, REQ-BATTERY-SURPLUS-001.C3).
func (cfg Config) SiteFresh(in site.Inputs, now time.Time) bool {
	return cfg.Site.Fresh(in, now)
}

// DrawFresh reports whether the load's own draw reading is fresh at now by the
// core's own rule.
func (cfg Config) DrawFresh(draw site.Reading, now time.Time) bool {
	return cfg.Load.Draw.Fresh(draw, now)
}

// MaxW is the most the load may be commanded to: the lower of its hard limit,
// the site's and its declared maximum, as the installation configuration
// hands them to the core (DEF-HARD-LIMIT).
func (cfg Config) MaxW() float64 {
	if cfg.Kind == KindOnOff {
		// The configured hard limit, never the learned on draw, which a
		// guard must be able to find above it (DEF-HARD-LIMIT).
		if cfg.OnOff.HardLimitW > 0 {
			return cfg.OnOff.HardLimitW
		}
		if cfg.OnOff.DeclaredW > 0 {
			return cfg.OnOff.DeclaredW
		}
		return cfg.Load.OnW
	}
	return cfg.Control.MaxW
}

// CeilingW is the highest level the load runs at: its one level for an on/off
// load (the on draw, which sits at or below [Config.MaxW]), the hard maximum
// for any other.
func (cfg Config) CeilingW() float64 {
	if cfg.Kind == KindOnOff {
		return cfg.Load.OnW
	}
	return cfg.MaxW()
}

// StepW is the resolution the load is commanded in: its one level for an
// on/off load.
func (cfg Config) StepW() float64 {
	if cfg.Kind == KindOnOff {
		return cfg.Load.OnW
	}
	return cfg.Control.StepW
}

// ResponseTime is how long after a change the load's draw may take to follow
// it, from its kind's configuration.
func (cfg Config) ResponseTime() time.Duration {
	if cfg.Kind == KindOnOff {
		return cfg.OnOff.ResponseTime
	}
	return cfg.Control.ResponseTime
}

// ToleranceW is how far from zero, or from a command, a draw reads as none or
// as following it, from its kind's configuration.
func (cfg Config) ToleranceW() float64 {
	if cfg.Kind == KindOnOff {
		return cfg.OnOff.ToleranceW
	}
	return cfg.Control.ToleranceW
}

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
	return cfg.engine(State{}).CapHeadroom(capW, gridW, cmdW, drawW-gridW)
}

// RunState is the load's run state as the inputs show it at now, by the
// core's one rule (DEC-LAYERED-PURE-DECISION-CORE): running when it reports
// running or a fresh measurement of its draw is above the configured
// tolerance; stopped when neither holds and it reports stopped, a fresh
// measurement shows no draw, or it is unavailable; otherwise unknown.
func (cfg Config) RunState(in Inputs, now time.Time) protect.Found {
	return cfg.observed(in, cfg.Load.Draw.Fresh(in.LoadDraw, now))
}

// advance brings a load's protection record up to the run state judged at
// now, by the core's one run-state rule (REQ-PROTECTION-STATE-UNKNOWN-001):
// from [protect.Begin] at the first decision (found taking in a command in
// force then), then, at the first decision as at every one after it, by
// [Config.reconcile], level-wise; and a load whose run state is unknown on
// its return from a lost stretch (lapsed) is taken as having both just started
// and just stopped. The decision step and [Config.Track] both advance their
// record through it.
//
// commanded is whether the first decision finds a command to run of the
// core's in force at the load; a load seen running without one is taken over
// then, and the takeover counts as the start its response time runs from.
func (cfg Config) advance(p protect.State, found, seen protect.Found, lapsed bool, in Inputs, drawFresh bool,
	now time.Time, commanded bool) protect.State {
	if p.Begun.IsZero() {
		p = protect.Begin(now, found, seen)
		if seen == protect.Running && !commanded {
			p = p.Taken(now)
		}
	}
	p = cfg.reconcile(p, seen, in, drawFresh, now)
	if lapsed && seen == protect.Unknown {
		p = p.Unknown(now)
	}
	return p
}

// reconcile is the one step that brings the protection record to the run
// state seen at now by the core's one rule ([protect.State.Reconcile]),
// whoever holds the record (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE). A
// faulted load, and an unavailable one seen stopped, is judged stopped, and
// at once: its protections do not hold the command
// (DEC-PROTECTIONS-DECLARED-HOLDS-ARE-TUNING, OBL-SAFETY-001.C13). Otherwise
// a load judged stopped while the record holds it running is counted stopped
// only once the latest evidence of its run state postdates its response time
// after the start last commanded to it.
func (cfg Config) reconcile(p protect.State, seen protect.Found, in Inputs, drawFresh bool,
	now time.Time) protect.State {
	at := in.LastReport
	if drawFresh {
		at = in.LoadDraw.Received
	}
	settled := p.StartSent.IsZero() || cfg.engine(State{}).Responded(p.StartSent, at)
	if in.Fault || !in.Available && seen == protect.Stopped {
		seen, settled = protect.Stopped, true
	}
	p = p.Reconcile(cfg.Load.Protections, seen, settled, now)
	if in.Fault || !in.Available {
		// A fault and an unavailable load are not a stop by itself: its return
		// is a start like any other and no resume (OBL-SAFETY-001.C13,
		// REQ-SELF-STOPPED-LOAD-001.C1). A satisfied report does not clear it: the
		// protection against starts holds a start whatever made the load stop, and
		// a satisfied load is only not commanded.
		p.SeenRunning = false
	}
	return p
}

// Record is one record of whether a load runs, kept outside the decision
// step by a holder that commands the load (the load gate): its protection
// state and whether its link is lost.
type Record struct {
	Protect protect.State
	Lost    bool
	// Link is the latest link establishment the record has seen the load on.
	Link time.Time
}

// LostCount is the draw a lost load is counted at against the site's hard limit,
// the one rule the decision step and the gate both count it by
// (REQ-LOST-LOAD-001, REQ-LOST-LOAD-001.C2). Its fail-safe time runs from
// anchor: when the load was last commanded, or, where no command is known (it
// was found lost before any, or the daemon restarted with it lost), from when it
// was first seen lost. Until that time has passed it is counted at the higher
// of its last command and its latest plausible measured draw, and at the
// highest it may draw (its ceiling) where it has neither, and where no command
// is known and the draw reading is not fresh (a stale reading must not lower
// the count: OBL-SAFETY-001.C8); from then at its declared fail-safe draw.
func (cfg Config) LostCount(lastCmdW float64, commandKnown bool, anchor time.Time, draw site.Reading, now time.Time) float64 {
	if !(now.Sub(anchor) < cfg.Load.FailSafeTime) {
		return cfg.Load.FailSafeW
	}
	measuredW, measured := cfg.PlausibleDraw(draw, now)
	if !commandKnown && !(measured && cfg.DrawFresh(draw, now)) {
		return cfg.CeilingW()
	}
	w := lastCmdW
	if measured {
		w = math.Max(w, measuredW)
	}
	return w
}

// PlausibleDraw is the load's latest plausible measured draw, fresh or not:
// received by now and within the load's declared draw bounds.
func (cfg Config) PlausibleDraw(r site.Reading, now time.Time) (float64, bool) {
	if r.Received.IsZero() || r.Received.After(now) || r.Value < cfg.Load.Draw.Min || r.Value > cfg.Load.Draw.Max {
		return 0, false
	}
	return r.Value, true
}

// Reducible reports whether the load can be lowered now: it is available,
// not faulted and not lost, the terms on which the decision step acts on a
// reduction of it. The allocator never waits on a load that is not
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME, REQ-CAP-REDUCTION-001.C2).
func (cfg Config) Reducible(in Inputs, now time.Time) bool {
	return in.Available && !in.Fault && !cfg.lost(in, now)
}

// Relinked reports whether a load seen last on the link established at seen
// now reports on another, at in: its link was established anew, whether or
// not the break was seen as lost (REQ-LINK-ESTABLISHMENT-001.C3). A load with
// no link now, or never seen on one, has not been relinked.
func Relinked(seen, in time.Time) bool { return !seen.IsZero() && !in.IsZero() && !in.Equal(seen) }

// Held reports whether the record holds the load running: its run state is
// known and it runs. A load the record does not hold running is off, so any
// command to run it is a start (DEC-LAYERED-PURE-DECISION-CORE,
// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE). A lost load is not held
// running: its device fail-safe, not the holder's command, commands it
// (DEC-DEVICES-OWN-THEIR-FAIL-SAFE).
func (r Record) Held() bool { return !r.Lost && r.Protect.Known && r.Protect.Running }

// HeldStopped reports whether the record holds the load stopped: its link is
// not lost and its protection state says it may not run, seen stopped or still
// answering a stop commanded to it. A refused start of such a load is passed
// as off (OBL-SAFETY-001.C6).
func (r Record) HeldStopped() bool { return !r.Lost && !r.Protect.MayRun() }

// Track is the one step that advances a record kept outside the decision step
// from the load's inputs at now, with cmd the command in force at the load, by
// the core's own run-state rules (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE):
//   - a load lost by the core's loss rule ([Config.lost]) has a stop pending
//     from its fail-safe ([protect.State.Lost]), once per lost stretch;
//   - otherwise the record follows its run state as the core judges it, level-
//     wise ([Config.advance]), as unknown where that is unknown on its return.
//
// Whether the load has left its commanded state is the core's control
// judgement for resumes (REQ-SELF-STOPPED-LOAD-001), never a protection event
// here. Tracking the same inputs again changes nothing.
func (cfg Config) Track(prev Record, in Inputs, cmd Command, now time.Time) Record {
	link := prev.Link
	if !in.Link.IsZero() {
		link = in.Link
	}
	// REQ-LINK-ESTABLISHMENT-001.C3: a link established anew is a lost
	// stretch for the record as for the decision step, judged once.
	if Relinked(prev.Link, in.Link) || cfg.lost(in, now) {
		if !prev.Lost {
			prev.Protect, prev.Lost = prev.Protect.Lost(), true
		}
		prev.Link = link
		return prev
	}
	drawFresh := cfg.Load.Draw.Fresh(in.LoadDraw, now)
	seen := cfg.observed(in, drawFresh)
	found := seen
	commanded := prev.Protect.Begun.IsZero() && cmd.W() > 0 && !cmd.Keep() && !cmd.None()
	if commanded {
		found = protect.Running
	}
	return Record{Protect: cfg.advance(prev.Protect, found, seen, prev.Lost, in, drawFresh, now, commanded), Link: link}
}
