package core

import (
	"math"
	"time"

	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// This file is what the core tells a sharing of one reading's excess about one
// load (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME). Every figure is
// zero for a load that cannot be relied on: lost, unavailable, faulted, its
// draw stale, or refusing its command.

// Sheddable is what the load can still give of an excess on these inputs:
// what it draws under its command, split into the surplus above its floor and
// guaranteed draw and the surplus part of its floor. ok is false where the
// load cannot be relied on, or is not commanded to run.
func (cfg Config) Sheddable(in Inputs, prev State, now time.Time) (p continuous.Peer, ok bool) {
	cmdW := prev.Command.W()
	if !cfg.relied(in, now) || !(cmdW > 0) || prev.Command.Keep() {
		return continuous.Peer{}, false
	}
	g := cfg.GuaranteedLevelW(in, prev, now)
	p.Missed = cfg.NotFollowing(in, prev, now)
	p.LevelW = math.Min(math.Max(in.LoadDraw.Value, 0), cmdW)
	p.SpareW = math.Max(p.LevelW-math.Max(cfg.Load.FloorW, g), 0)
	p.FloorW = math.Max(math.Min(p.LevelW, cfg.Load.FloorW)-g, 0)
	// A load inside an interval between reductions cannot be reduced for a
	// cap on this reading.
	for _, s := range []continuous.CapStretch{prev.LimitCap, prev.PeakCap} {
		if !s.CutAt.IsZero() && (now.Sub(s.CutAt) < cfg.CapInterval || !in.Site.Grid.Received.After(s.CutAt)) {
			p.Busy = true
		}
	}
	return p, true
}

func (cfg Config) relied(in Inputs, now time.Time) bool {
	return cfg.Reducible(in, now) && cfg.DrawFresh(in.LoadDraw, now) && !in.Refused
}

// Reduction is one reduction commanded that a site reading may not yet show:
// when it was commanded, what the load was drawing under its command then and
// the level it was asked down to, the first measurement since that showed the
// load drawing less, and whether it has been judged followed or not.
type Reduction struct {
	At     time.Time
	W      float64
	ToW    float64
	Seen   time.Time
	SeenW  float64
	Judged bool
}

// PendingW is what the load has been commanded to give up that the latest site
// reading cannot be relied on to show: the reading was taken before the load's
// declared response time after the reduction had passed, and no measurement of
// the load taken by then showed it drawing less. It is no more than the load
// can have been drawing above the command now in force, and it is fixed by the
// reading: a measurement taken after the reading does not change it. A load
// that has not followed counts for nothing.
func (cfg Config) PendingW(in Inputs, prev State, now time.Time) float64 {
	if !cfg.relied(in, now) || prev.Command.Keep() {
		return 0
	}
	given, missed, _ := cfg.following(in, prev, now)
	if missed {
		return 0
	}
	ctl, at := cfg.engine(prev), in.Site.Grid.Received
	for _, g := range given {
		if ctl.Responded(g.At, at) {
			continue
		}
		w := g.W
		if !g.Seen.IsZero() && !g.Seen.After(at) {
			w = g.SeenW
		}
		return math.Max(w-prev.Command.W(), 0)
	}
	return 0
}

// seen is the reductions with the load's latest measurement noted on each one
// it is the first to show.
func seen(prev []Reduction, draw site.Reading) []Reduction {
	out := append([]Reduction(nil), prev...)
	for i, g := range out {
		if g.Seen.IsZero() && draw.Received.After(g.At) && draw.Value < g.W {
			out[i].Seen, out[i].SeenW = draw.Received, draw.Value
		}
	}
	return out
}

// given is the record [Config.PendingW] and following read, brought up to a
// decision that changes the command from cmdW to cmd: a raise ends it, and a
// reduction of a load whose draw is fresh is added. One the latest reading
// shows and a measurement has judged is dropped then.
func (cfg Config) given(ctl continuous.Config, prev []Reduction, in Inputs, cmdW float64, cmd Command,
	drawFresh bool, now time.Time) []Reduction {
	if cmd.Keep() || cmd.W() == cmdW {
		return prev
	}
	if cmd.W() > cmdW {
		return nil
	}
	var out []Reduction
	for _, g := range prev {
		if !g.Judged || !ctl.Responded(g.At, in.Site.Grid.Received) {
			out = append(out, g)
		}
	}
	if drawFresh {
		w := math.Min(math.Max(in.LoadDraw.Value, 0), cmdW)
		// A load drawing no more than it is asked down to has nothing to follow.
		out = append(out, Reduction{At: now, W: w, ToW: cmd.W(), Judged: !(w > cmd.W())})
	}
	return out
}

// following is the one judgement of whether the load follows its reductions:
// the record of them brought up to its latest measurement, and whether it has
// missed one. A load has followed a reduction when a measurement of its draw,
// taken after its declared response time, shows it down at what it was asked,
// within the configured tolerance or half the reduction, whichever is less.
// One that has not followed has missed it until a measurement shows it down at
// the command then in force; a later command does not restore it. Only a load
// that can be relied on is judged, so a load that stops reporting stays as it
// was (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
func (cfg Config) following(in Inputs, prev State, now time.Time) (given []Reduction, missed bool, marginW float64) {
	given, missed, marginW = prev.Given, prev.Missed, prev.MissedMarginW
	if !cfg.relied(in, now) {
		return given, missed, marginW
	}
	ctl, draw := cfg.engine(prev), in.LoadDraw
	given = seen(given, draw)
	if missed && !prev.Command.Keep() && draw.Value <= prev.Command.W()+marginW {
		missed, marginW = false, 0
	}
	for i, g := range given {
		if g.Judged || !ctl.Responded(g.At, draw.Received) {
			continue
		}
		given[i].Judged = true
		if m := math.Min(cfg.ToleranceW(), (g.W-g.ToW)/2); draw.Value > g.ToW+m {
			missed, marginW = true, m
		}
	}
	return given, missed, marginW
}

// NotFollowing is whether the load has missed a reduction and no measurement
// has yet shown it following (see following).
func (cfg Config) NotFollowing(in Inputs, prev State, now time.Time) bool {
	_, missed, _ := cfg.following(in, prev, now)
	return missed
}

// HeldAtFloor reports whether the floor hold's spell is running on a load
// commanded to run.
func (cfg Config) HeldAtFloor(s State) bool {
	c := s.Control
	if cfg.Kind == KindOnOff {
		c = s.OnOff.Ctl
	}
	return s.Command.W() > 0 && !c.SpellSince.IsZero()
}
