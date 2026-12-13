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
