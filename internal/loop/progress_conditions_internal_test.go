package loop

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
)

// REQ-NO-PROGRESS-001.C2: a load is drawing as commanded only when every
// condition holds: a command above zero, a fresh draw above zero, and the load
// not unresponsive, stopped by itself, idle or satisfied. Positive: all hold.
// Near-miss: each condition failing alone, and the draw and command at zero
// and just above it, and the draw one nanosecond inside and exactly at the
// freshness limit.
func TestALoadDrawsAsCommandedOnlyWhenEveryConditionHolds(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	const maxAge = time.Minute
	cfg := core.Config{}
	cfg.Load.Draw = site.Bounds{Min: 0, Max: 1e6, MaxAge: maxAge}
	good := func() (pending, load.Report) {
		p := pending{cfg: cfg}
		p.d.Command = core.Level(1000)
		return p, load.Report{Draw: site.Reading{Value: 900, Received: now.Add(-time.Second)}}
	}
	for _, c := range []struct {
		name string
		mod  func(p *pending, r *load.Report)
		want bool
	}{
		{"positive: every condition holds", func(*pending, *load.Report) {}, true},
		{"the least draw above zero", func(_ *pending, r *load.Report) { r.Draw.Value = math.SmallestNonzeroFloat64 }, true},
		{"a draw of zero", func(_ *pending, r *load.Report) { r.Draw.Value = 0 }, false},
		{"the draw one nanosecond inside the limit", func(_ *pending, r *load.Report) { r.Draw.Received = now.Add(-maxAge + 1) }, true},
		{"the draw exactly at the limit", func(_ *pending, r *load.Report) { r.Draw.Received = now.Add(-maxAge) }, false},
		{"no command", func(p *pending, _ *load.Report) { p.d.Command = core.NoCommand() }, false},
		{"a command of zero", func(p *pending, _ *load.Report) { p.d.Command = core.Level(0) }, false},
		{"not responding", func(p *pending, _ *load.Report) { p.d.Conditions.NotResponding = true }, false},
		{"stopped by itself", func(p *pending, _ *load.Report) { p.d.StoppedByItself = true }, false},
		{"idle", func(p *pending, _ *load.Report) { p.d.Conditions.Idle = true }, false},
		{"satisfied", func(_ *pending, r *load.Report) { r.Satisfied = true }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, r := good()
			c.mod(&p, &r)
			if got := drawingAsCommanded(p, r, now); got != c.want {
				t.Errorf("drawingAsCommanded = %v, want %v", got, c.want)
			}
		})
	}
}

// REQ-CHARGE-LEVEL-TARGET-001.C2: the delivered energy a level stands for runs
// from none at the start, or below it, to the whole target at the goal or
// above it; a level short of the goal by the least amount is always less than
// the whole, so it never ends the target.
func TestTheEnergyAReportedLevelStandsForRunsFromTheStartToJustShortOfTheGoal(t *testing.T) {
	tg := request.Target{Wh: 3600, ByLevel: true, Start: 20, Goal: 80}
	for _, c := range []struct {
		name string
		pct  float64
		ok   func(got float64) bool
	}{
		{"below the start", 19.9, func(g float64) bool { return g == 0 }},
		{"at the start", 20, func(g float64) bool { return g == 0 }},
		{"the least above the start", math.Nextafter(20, 100), func(g float64) bool { return g > 0 && g < 1e-9 }},
		{"half way", 50, func(g float64) bool { return math.Abs(g-1800) < 1e-9 }},
		{"the least below the goal", math.Nextafter(80, 0), func(g float64) bool { return g < tg.Wh }},
		{"at the goal", 80, func(g float64) bool { return g == tg.Wh }},
		{"above the goal", 100, func(g float64) bool { return g == tg.Wh }},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := deliveredAtLevel(tg, c.pct); !c.ok(got) {
				t.Errorf("level %v stands for %v Wh", c.pct, got)
			}
		})
	}
}
