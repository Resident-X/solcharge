package core_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// stretchPath is one load's path through a run of decisions every 5 s, from a
// load running at 3000 W that last reported at 5 s.
type stretchPath struct {
	cfg  core.Config
	peak float64
	// state is "lost", "unavailable" or "running" at each decision time.
	state func(at time.Duration) string
	// grid is the grid reading at each decision time; fresh false is a
	// missing (stale) reading.
	grid func(at time.Duration) (w float64, fresh bool)
	// relink, when set, is when the load reports on a link established anew:
	// it is running and reporting from then, on a link before it from the start.
	relink time.Duration
}

// run decides every 5 s up to 100 s, each through the independent safety check,
// and returns each decision and the state it left.
func (p stretchPath) run(t *testing.T) (map[time.Duration]core.Decision, map[time.Duration]core.State) {
	t.Helper()
	c, st := running(t, 3000)
	ds, sts := map[time.Duration]core.Decision{}, map[time.Duration]core.State{}
	for at := 5 * time.Second; at <= 100*time.Second; at += 5 * time.Second {
		now := coretest.At(at)
		in := drawing(now, 3000)
		if w, fresh := p.grid(at); fresh {
			in.Site.Grid = coretest.R(w, now)
		} else {
			in.Site.Grid = site.Reading{}
		}
		in.PeakCapW = p.peak
		if p.relink > 0 {
			in.Link = coretest.T0
			if at >= p.relink {
				in.Link, in.RunState = coretest.At(p.relink), protect.Running
			}
		}
		switch p.state(at) {
		case "lost":
			in.LastReport = coretest.At(5 * time.Second)
		case "unavailable":
			in.Available = false
		case "fault":
			in.Fault = true
		}
		var d core.Decision
		d, st = c.Decide(p.cfg, in, st, now)
		ds[at], sts[at] = d, st
	}
	return ds, sts
}

func stretchCfg(limit float64) core.Config {
	cfg := coretest.Cfg
	cfg.ImportLimitW = limit
	cfg.Control.CapTime, cfg.Control.CapInterval = 30*time.Second, 30*time.Second
	cfg.LossBound = 30 * time.Second
	return cfg
}

// pathWith is a load that runs, is away (lost, unavailable or faulted) from
// 40 s until it is back at back, and runs again from there.
func pathWith(cfg core.Config, peak float64, away string, back time.Duration, grid func(at time.Duration) (float64, bool)) stretchPath {
	return stretchPath{cfg: cfg, peak: peak, grid: grid,
		state: func(at time.Duration) string {
			if at >= 40*time.Second && at < back {
				return away
			}
			return "running"
		}}
}

// overFrom is a grid reading of 5000 W from 45 s and 0 W before.
func overFrom(at time.Duration) (float64, bool) {
	if at >= 45*time.Second {
		return 5000, true
	}
	return 0, true
}

// REQ-CAP-REDUCTION-001.C1 (SOL-MAINT-CAP-STRETCH-TIMED-FROM-READINGS.C1):
// the first reduction is commanded no later than the cap time after the first
// fresh reading above the cap, whether the load was lost, unavailable or
// faulted when the stretch began, for the import limit (judged by the safety
// check on every decision) and for the peak cap. A load back before the cap
// time has passed is not cut yet; back at it, it is cut on that decision.
func TestFirstReductionFromTheReadingOnEveryPath(t *testing.T) {
	const back = 75 * time.Second // 45 s + the 30 s cap time
	for _, c := range []struct {
		name        string
		limit, peak float64
		away        string
	}{
		{"import limit, lost", 4000, 0, "lost"},
		{"import limit, unavailable", 4000, 0, "unavailable"},
		{"import limit, faulted", 4000, 0, "fault"},
		{"peak cap, lost", 0, 3000, "lost"},
		{"peak cap, unavailable", 0, 3000, "unavailable"},
		{"peak cap, faulted", 0, 3000, "fault"},
	} {
		t.Run(c.name, func(t *testing.T) {
			// At the cap time: cut on the load's first commanded decision.
			ds, _ := pathWith(stretchCfg(c.limit), c.peak, c.away, back, overFrom).run(t)
			if d := ds[back]; d.Command.W != 0 || d.Command.None {
				t.Errorf("back at the cap time: %+v, want it cut to off", d)
			}
			if c.away == "lost" && ds[back].Binding != core.BindingImportCap {
				t.Errorf("back at the cap time: binding %v, want the import cap", ds[back].Binding)
			}
			// One decision before: no cut by the stretch yet.
			ds, _ = pathWith(stretchCfg(c.limit), c.peak, c.away, back-5*time.Second, overFrom).run(t)
			if d := ds[back-5*time.Second]; c.away == "lost" && (d.Command.W != coretest.Cfg.Load.FloorW || d.Binding == core.BindingImportCap) {
				t.Errorf("back one decision before the cap time: %+v, want the restart at its floor, not cut", d)
			}
			if d := ds[back-5*time.Second]; c.away != "lost" && d.Binding == core.BindingImportCap {
				t.Errorf("back one decision before the cap time: binding %v, want no cut by the stretch yet", d.Binding)
			}
			if d := ds[back]; d.Command.W != 0 {
				t.Errorf("the decision after: %+v, want it cut", d)
			}
		})
	}
}

// REQ-CAP-REDUCTION-001.C1: a stale reading neither starts nor ends the
// stretch, and a fresh reading at or below the cap ends it, so the first
// reduction after the load's return waits a full cap time from the next
// reading above it.
func TestStaleReadingNeitherStartsNorEndsTheStretch(t *testing.T) {
	grid := func(f func(at time.Duration) (float64, bool)) func(time.Duration) (float64, bool) { return f }
	for _, c := range []struct {
		name  string
		grid  func(time.Duration) (float64, bool)
		cutAt time.Duration // the first cut
	}{
		{"stale readings while lost do not end it", grid(func(at time.Duration) (float64, bool) {
			switch {
			case at >= 50*time.Second && at < 75*time.Second:
				return 0, false
			case at >= 45*time.Second:
				return 5000, true
			}
			return 0, true
		}), 75 * time.Second},
		{"stale readings while lost do not start it", grid(func(at time.Duration) (float64, bool) {
			switch {
			case at >= 70*time.Second:
				return 5000, true
			case at >= 45*time.Second:
				return 0, false
			}
			return 0, true
		}), 100 * time.Second},
		{"a fresh reading under the cap while lost ends it", grid(func(at time.Duration) (float64, bool) {
			switch {
			case at == 60*time.Second:
				return 1000, true
			case at >= 45*time.Second:
				return 5000, true
			}
			return 0, true
		}), 95 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			ds, _ := pathWith(stretchCfg(4000), 0, "lost", 75*time.Second, c.grid).run(t)
			for at := 75 * time.Second; at <= 100*time.Second; at += 5 * time.Second {
				cut := ds[at].Command.W == 0 && !ds[at].Command.None
				if cut != (at >= c.cutAt) {
					t.Errorf("at +%s: %+v, want the first cut at +%s", at, ds[at], c.cutAt)
				}
			}
		})
	}
}

// REQ-CAP-REDUCTION-001.C1: the stretch is timed on every tick of a load that
// is away, for the import limit and for the lowest cap in force, from the
// first fresh reading above it, and a fresh reading under it ends it.
func TestAwayTicksCarryTheStretch(t *testing.T) {
	for _, away := range []string{"lost", "unavailable", "fault"} {
		t.Run(away, func(t *testing.T) {
			_, sts := pathWith(stretchCfg(4000), 3000, away, 200*time.Second, func(at time.Duration) (float64, bool) {
				switch {
				case at == 70*time.Second:
					return 100, true // under both caps
				case at >= 45*time.Second:
					return 5000, true
				}
				return 0, true
			}).run(t)
			over := coretest.At(45 * time.Second)
			if s := sts[65*time.Second]; s.LimitCap.OverSince != over || s.Control.Cap.OverSince != over {
				t.Errorf("at 65 s the stretches begin at %v and %v, want %v", s.LimitCap.OverSince, s.Control.Cap.OverSince, over)
			}
			if s := sts[70*time.Second]; !s.LimitCap.OverSince.IsZero() || !s.Control.Cap.OverSince.IsZero() {
				t.Errorf("at 70 s the stretches are %+v and %+v, want them ended", s.LimitCap, s.Control.Cap)
			}
			if s := sts[75*time.Second]; s.LimitCap.OverSince != coretest.At(75*time.Second) {
				t.Errorf("at 75 s the import limit's stretch begins at %v, want a new one at 75 s", s.LimitCap.OverSince)
			}
		})
	}
}

// REQ-CAP-REDUCTION-001.C1: a load that relinks while the grid is over the
// cap, running, is cut on its first commanded decision when the stretch has by
// then lasted the cap time, and not before; the relink decision itself is a lost
// decision that commands nothing. Judged by the safety check on every decision.
func TestRelinkRunningIsCutOnceTheStretchLastedTheCapTime(t *testing.T) {
	for _, c := range []struct {
		name        string
		limit, peak float64
	}{{"import limit", 4000, 0}, {"peak cap", 0, 3000}} {
		t.Run(c.name, func(t *testing.T) {
			// Over from 45 s: the cap time has passed at 75 s.
			at := func(relink time.Duration) map[time.Duration]core.Decision {
				p := pathWith(stretchCfg(c.limit), c.peak, "lost", relink, overFrom)
				p.relink = relink
				ds, _ := p.run(t)
				return ds
			}
			ds := at(70 * time.Second)
			if !ds[70*time.Second].Command.None {
				t.Errorf("on the new link: %+v, want a lost decision", ds[70*time.Second])
			}
			if d := ds[75*time.Second]; d.Command.W != 0 || d.Command.None || d.Binding != core.BindingImportCap {
				t.Errorf("first decision on the link at the cap time: %+v, want it cut to off", d)
			}
			ds = at(65 * time.Second)
			if d := ds[70*time.Second]; d.Command.None || d.Binding == core.BindingImportCap {
				t.Errorf("first decision on the link one before the cap time: %+v, want it not cut", d)
			}
		})
	}
}

// REQ-CAP-REDUCTION-001.C1: a first decision with the load found running, after
// a stretch that began on lost ticks and has lasted the cap time, cuts at once;
// one decision earlier it does not. Judged by the safety check on every
// decision.
func TestFoundRunningFirstDecisionIsCutOnceTheStretchLastedTheCapTime(t *testing.T) {
	cfg := stretchCfg(4000)
	first := func(at time.Duration) core.Decision {
		c := safetycheck.New(t)
		var st core.State
		var d core.Decision
		for k := 40 * time.Second; k <= at; k += 5 * time.Second {
			now := coretest.At(k)
			in := drawing(now, 3000)
			in.Site.Grid = coretest.R(0, now)
			if k >= 45*time.Second {
				in.Site.Grid = coretest.R(5000, now)
			}
			if k < at {
				in.LastReport = coretest.At(0) // lost
			} else {
				in.RunState = protect.Running
			}
			d, st = c.Decide(cfg, in, st, now)
		}
		return d
	}
	if d := first(75 * time.Second); d.Command.W != 0 || d.Command.None || d.Binding != core.BindingImportCap {
		t.Errorf("found running at the cap time: %+v, want it cut to off", d)
	}
	if d := first(70 * time.Second); d.Binding == core.BindingImportCap {
		t.Errorf("found running one decision before the cap time: %+v, want it not cut", d)
	}
}
