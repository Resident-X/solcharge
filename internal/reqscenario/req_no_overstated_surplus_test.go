package reqscenario_test

import (
	"strconv"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// REQ-NO-OVERSTATED-SURPLUS-001.C3: a reduction prompted by import goes ahead
// while the load's draw is uncertain: its own meter has fallen silent, so what
// it draws is not known, and import that comes meanwhile is cut as it is for a
// load that is measured (positive: the same cut, at the same time). Without
// import there is no reduction on account of the unknown draw (near-miss), and
// one watt of import is cut (boundary). The same holds once the load's last
// reading has gone stale, its meter silent for longer than the load freshness,
// with the import coming after that: positive at and past the bound, and the
// bound itself pinned from both sides.
func TestACutGoesAheadWhileTheLoadsDrawIsUncertain(t *testing.T) {
	// cutAfter has the import come once the load's meter has been silent for
	// quiet.
	cutAfter := func(silent bool, quiet time.Duration, importW float64) (time.Duration, float64, bool) {
		r, level, _ := onSurplus(t, rs.Setup{})
		if silent {
			r.SilenceLoadMeter()
			r.Run(quiet)
		}
		from := r.Elapsed()
		r.SetSurplus(level - importW)
		r.Run(15 * time.Second) // inside the freshness of the load's last reading
		at, ok := firstChange(r, from, func(w float64) bool { return w < level })
		return at - from, levelAt(r, at), ok
	}
	cutOf := func(silent bool, importW float64) (time.Duration, float64, bool) {
		return cutAfter(silent, 0, importW)
	}
	t.Run("positive", func(t *testing.T) {
		heardAt, heard, ok := cutOf(false, 345)
		if !ok {
			t.Fatal("import over a measured load was not cut")
		}
		at, lvl, ok := cutOf(true, 345)
		if !ok || at != heardAt || lvl != heard {
			t.Errorf("with the load's meter silent the cut was to %v W at %v (%v), want what it is for a measured load: %v W at %v", lvl, at, ok, heard, heardAt)
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		if _, _, ok := cutOf(true, 0); ok {
			t.Errorf("a load with a silent meter was cut with no import")
		}
	})
	t.Run("boundary", func(t *testing.T) {
		if _, _, ok := cutOf(true, 1); !ok {
			t.Errorf("one watt of import was not cut while the load's meter was silent")
		}
	})
	// Once the load's own reading is stale the load is held at its floor
	// whatever the import, so the cut is not later than a measured load's and
	// goes no less far, and the load is never above it afterwards.
	t.Run("stale reading", func(t *testing.T) {
		p := rs.New(t, rs.Setup{}).Params()
		heardAt, heard, ok := cutAfter(false, 0, 345)
		if !ok {
			t.Fatal("import over a measured load was not cut")
		}
		for name, quiet := range map[string]time.Duration{
			"import arriving as the reading is about to go stale": p.LoadFreshness - 5*time.Second,
			"import one second inside the freshness bound":        p.LoadFreshness - time.Second,
			"import at the freshness bound":                       p.LoadFreshness,
			"import one second past the bound":                    p.LoadFreshness + time.Second,
			"import well past the bound":                          3 * p.LoadFreshness,
		} {
			r, level, _ := onSurplus(t, rs.Setup{})
			r.SilenceLoadMeter()
			r.Run(quiet)
			from := r.Elapsed()
			r.SetSurplus(level - 345)
			r.Run(15 * time.Second)
			if got := levelAt(r, from+heardAt); got > heard {
				t.Errorf("%s: %v after the import the load is at %v W, want no more than the measured load's cut to %v W", name, heardAt, got, heard)
			}
			if r.LevelW() > heard || maxLevelSince(r, from) > level {
				t.Errorf("%s: the load ended at %v W (highest %v W since), want no more than %v W and never above its %v W", name, r.LevelW(), maxLevelSince(r, from), heard, level)
			}
		}
	})
}

// maxLevelSince is the highest level the load was set to at or after from.
func maxLevelSince(r *rs.Rig, from time.Duration) float64 {
	m := 0.0
	for _, c := range r.Changes() {
		if c.At.Sub(r.Epoch()) >= from {
			m = max(m, c.W)
		}
	}
	return m
}

// REQ-NO-OVERSTATED-SURPLUS-001.C3: a reduction prompted by import goes ahead
// while a load's draw is uncertain because it is part-way through a raise or a
// start, its draw yet to reach what it was last commanded. Under the same
// import, the cut comes no later and goes no less deep than for a load settled
// at the commanded level (positive); with no import there is no cut (near-miss);
// one watt of import is cut, and the declared response time is tried from both
// sides, with the load following just inside it, at it and just past it
// (boundary).
func TestACutGoesAheadWhileTheLoadIsMidChange(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	// midChange has the load commanded up by the first change after the given
	// point, and returns the rig the moment after it, its draw yet to follow,
	// with the level it was commanded and the level it drew before.
	midChange := func(t *testing.T, lag time.Duration, start bool) (r *rs.Rig, commanded, drew float64) {
		t.Helper()
		r = rs.New(t, rs.Setup{Load: rs.LoadModel{FollowLag: lag}})
		if start {
			r.SetSurplus(3000)
		} else {
			r.SetSurplus(3000)
			r.Run(5 * time.Minute)
			drew = r.LevelW()
			r.SetSurplus(3000 + 3*p.StepW)
		}
		n := len(r.Changes())
		for i := 0; i < 600 && len(r.Changes()) == n; i++ {
			r.Run(time.Second)
		}
		if len(r.Changes()) == n {
			t.Fatal("the load was not commanded up")
		}
		return r, r.LevelW(), drew
	}
	// measurementsToCut counts the site measurements from the import's
	// arrival to the cut, so the phase the import arrives at does not count.
	measurementsToCut := func(r *rs.Rig, from time.Duration, commanded float64) (int, bool) {
		abs, ok := firstChange(r, from, func(w float64) bool { return w < commanded })
		first := (from/every + 1) * every
		return int((abs - first) / every), ok
	}
	// cutOf brings import over a load part-way through its change, its draw
	// as it was before the change, or none: a surplus that supports the
	// commanded level.
	cutOf := func(t *testing.T, lag time.Duration, start bool, importW float64) (n int, lvl float64, ok bool) {
		t.Helper()
		r, commanded, drew := midChange(t, lag, start)
		from := r.Elapsed()
		if importW > 0 {
			r.SetSurplus(drew - importW)
		} else {
			r.SetSurplus(commanded + p.ExportMarginW) // supports the commanded level
		}
		r.Run(40 * time.Second)
		n, ok = measurementsToCut(r, from, commanded)
		return n, r.LevelW(), ok
	}
	// twinOf is the same load settled at the commanded level under the same import.
	twinOf := func(t *testing.T, start bool, importW float64) (int, float64, bool) {
		t.Helper()
		r, commanded, _ := midChange(t, 0, start)
		r.Run(p.ResponseTime + 5*time.Second)
		if r.LevelW() != commanded {
			t.Fatalf("the settled twin moved to %v W from %v W", r.LevelW(), commanded)
		}
		from := r.Elapsed()
		r.SetSurplus(commanded - importW)
		r.Run(40 * time.Second)
		n, ok := measurementsToCut(r, from, commanded)
		return n, r.LevelW(), ok
	}
	for _, start := range []bool{false, true} {
		kind := map[bool]string{false: "raise", true: "start"}[start]
		same := func(t *testing.T, lag time.Duration, importW float64) {
			t.Helper()
			tAt, tLvl, tOK := twinOf(t, start, importW)
			if !tOK {
				t.Fatalf("%s: import over a settled load was not cut", kind)
			}
			at, lvl, ok := cutOf(t, lag, start, importW)
			if !ok {
				t.Fatalf("%s: import %v W over a load following at %v was not cut", kind, importW, lag)
			}
			if at > tAt || lvl > tLvl {
				t.Errorf("%s: cut to %v W after %d measurements with the load mid-change (lag %v), want no later than %d and no less than the settled load's cut to %v W", kind, lvl, at, lag, tAt, tLvl)
			}
		}
		t.Run(kind+" positive", func(t *testing.T) {
			same(t, p.ResponseTime-time.Second, 345)
		})
		t.Run(kind+" near-miss", func(t *testing.T) {
			if _, _, ok := cutOf(t, p.ResponseTime-time.Second, start, 0); ok {
				t.Errorf("%s: a load mid-change was cut with no import", kind)
			}
		})
		t.Run(kind+" boundary", func(t *testing.T) {
			same(t, p.ResponseTime-time.Second, 1)
			for _, lag := range []time.Duration{0, p.ResponseTime, p.ResponseTime + time.Second} {
				same(t, lag, 345)
			}
		})
	}
}

// twoLoadsOnSurplus is a rig of two loads on one site, both started on
// surplus and settled: the first carries what it can and the second the rest.
// The loads' summed level is returned beside the rig.
func twoLoadsOnSurplus(t *testing.T) (r *rs.Rig, totalW float64) {
	t.Helper()
	r = rs.New(t, rs.Setup{SecondLoad: true})
	r.SetSurplus(7000)
	r.Run(5 * time.Minute)
	if r.LevelW() <= r.Params().FloorW || r.Second().LevelW() < r.Params().FloorW {
		t.Fatalf("the loads are at %v W and %v W, want both running on a surplus of 7000 W", r.LevelW(), r.Second().LevelW())
	}
	return r, r.LevelW() + r.Second().LevelW()
}

// firstReduction is the time, from the rig's epoch, of the first change at or
// after from that took a load below the level it was commanded at, and
// whether there was one.
func firstReduction(r *rs.Rig, from time.Duration) (time.Duration, bool) {
	var best time.Duration
	found := false
	for _, cs := range [][]rs.Delivery{r.Changes(), r.Second().Changes()} {
		for i := 1; i < len(cs); i++ {
			if at := cs[i].At.Sub(r.Epoch()); at >= from && cs[i].W < cs[i-1].W && (!found || at < best) {
				best, found = at, true
			}
		}
	}
	return best, found
}

// REQ-NO-OVERSTATED-SURPLUS-001.C3: with two loads on one site, a reduction
// prompted by import goes ahead while either load's draw is uncertain: its own
// meter has fallen silent, or its last reading has gone stale. Under the same
// import, against a twin site where every load is measured and settled, the
// first reduction any load receives comes no later and the loads' summed draw
// and summed level end no higher (positive). With no import there is no
// reduction (near-miss). One watt of import is cut, and the load freshness
// bound is tried from both sides: the import arriving as the reading is about
// to go stale, one second inside the bound, at it and one second past it, and
// well past it (boundary). A stale load may fall to its floor or off; the
// scenarios judge the site, not where the stale load ends.
func TestACutGoesAheadWhileASecondLoadsDrawIsUncertain(t *testing.T) {
	p := rs.New(t, rs.Setup{SecondLoad: true}).Params()
	silence := map[string]func(*rs.Rig){
		"the first load's meter silent":  func(r *rs.Rig) { r.SilenceLoadMeter() },
		"the second load's meter silent": func(r *rs.Rig) { r.Second().SilenceMeter() },
	}
	type outcome struct {
		at        time.Duration
		cut       bool
		draw, lvl float64
	}
	// play has the import come once the silenced load's meter has been silent
	// for quiet (not silenced at all where silence is nil).
	play := func(t *testing.T, silence func(*rs.Rig), quiet time.Duration, importW float64) outcome {
		t.Helper()
		r, total := twoLoadsOnSurplus(t)
		quietFrom := r.Elapsed()
		if silence != nil {
			silence(r)
		}
		r.Run(quiet)
		r.SetSurplus(total - importW)
		r.Run(15 * time.Second)
		// The reduction is timed from the moment the meter fell silent, so a
		// stale load's own fall to its floor before the import counts.
		at, cut := firstReduction(r, quietFrom)
		return outcome{at: at - quietFrom, cut: cut, draw: r.DrawW() + r.Second().DrawW(), lvl: r.LevelW() + r.Second().LevelW()}
	}
	same := func(t *testing.T, name string, silence func(*rs.Rig), quiet time.Duration, importW float64) {
		t.Helper()
		twin := play(t, nil, quiet, importW)
		if !twin.cut {
			t.Fatalf("%s: import over measured, settled loads was not cut", name)
		}
		got := play(t, silence, quiet, importW)
		if !got.cut || got.at > twin.at {
			t.Errorf("%s: first reduction %v after the meter went quiet (%v), want one no later than the measured twin's %v", name, got.at, got.cut, twin.at)
		}
		if got.draw > twin.draw || got.lvl > twin.lvl {
			t.Errorf("%s: the loads end drawing %v W at %v W commanded, want no more than the twin's %v W and %v W", name, got.draw, got.lvl, twin.draw, twin.lvl)
		}
	}
	// The subtests run beside each other inside one subtest, so this test's
	// reported time covers them.
	t.Run("cases", func(t *testing.T) {
		for name, f := range silence {
			t.Run("positive: "+name, func(t *testing.T) {
				t.Parallel()
				same(t, name, f, 0, 345)
			})
			t.Run("near-miss: "+name+", no import", func(t *testing.T) {
				t.Parallel()
				if got := play(t, f, 0, 0); got.cut {
					t.Errorf("%s: a load was reduced %v after its meter went quiet with no import", name, got.at)
				}
			})
			t.Run("boundary: "+name+", one watt of import", func(t *testing.T) {
				t.Parallel()
				same(t, name, f, 0, 1)
			})
			for bname, quiet := range map[string]time.Duration{
				"import arriving as the reading is about to go stale": p.LoadFreshness - 5*time.Second,
				"import one second inside the freshness bound":        p.LoadFreshness - time.Second,
				"import at the freshness bound":                       p.LoadFreshness,
				"import one second past the bound":                    p.LoadFreshness + time.Second,
				"import well past the bound":                          3 * p.LoadFreshness,
			} {
				t.Run("boundary: "+name+", "+bname, func(t *testing.T) {
					t.Parallel()
					same(t, name+", "+bname, f, quiet, 345)
				})
			}
		}
	})
}

// REQ-NO-OVERSTATED-SURPLUS-001.C1: while one load's own draw is not freshly
// measured, no other load is raised by more than the surplus would allow with
// that load's draw counted as zero. The first of two loads is silenced at a
// high draw and its real draw then falls, so its stale reading overstates what
// it draws and counting it at that reading would enlarge the second load's
// raise. The second's level then stays within what the surplus leaves with the
// first counted as zero (positive); the same raise decided while the reading is
// still fresh is raised past that bound (near-miss); and the surplus is raised
// with the reading aged one cadence inside the freshness bound, exactly at it
// (stale: age < bound is fresh) and one cadence beyond. The second's raise
// takes longer than the bound, so those cases do not separate by level; the
// fresh-reading peak over the bound shows the guard, not the slow raise, holds
// the stale cases back.
func TestAnUnmeasuredLoadCannotEnlargeAnotherLoadsRaise(t *testing.T) {
	// The loads settle on a surplus under a site limit clear of both.
	const clearA = 60
	const settledSurplus = 7000
	probe := rs.New(t, rs.Setup{SecondLoad: true, SiteHardLimitA: strconv.Itoa(clearA)}).Params()
	// The site meter delivers at a fifth of the freshness bound, so a decision
	// can fall exactly at the bound and one cadence either side of it.
	cadence := probe.LoadFreshness / 5
	// The first load's reading when it falls silent, and what it really draws
	// after: the stale reading is well over the real draw.
	stale := probe.MaxW + 8*probe.ToleranceW
	real := probe.MaxW + 3*probe.ToleranceW
	// run silences the first load's meter at T0 and moves its real draw down,
	// and raises the surplus to raised after the reading has aged by after.
	// With silent false the meter is left on. It returns the second load's
	// level before and the highest it reached after, with the first load's real
	// draw.
	run := func(t *testing.T, silent bool, after time.Duration, ticks int, raised float64) (before, peak float64, rise time.Duration) {
		t.Helper()
		r := rs.New(t, rs.Setup{SecondLoad: true, SiteHardLimitA: strconv.Itoa(clearA), MeterEvery: cadence})
		r.SetSurplus(settledSurplus)
		r.Run(5 * time.Minute)
		first := r.LevelW()
		before = r.Second().LevelW()
		if first != probe.MaxW || before < probe.FloorW {
			t.Fatalf("the loads settled at %v W and %v W, want the first at its maximum %v W and the second running", first, before, probe.MaxW)
		}
		// The first load draws well over its command, measured, with the surplus
		// raised to carry it so that no import follows.
		r.Ignore(stale)
		r.SetSurplus(settledSurplus + stale - first)
		r.Run(2 * cadence)
		if silent {
			r.SilenceLoadMeter()
		}
		r.Ignore(real)
		r.Run(after)
		r.SetSurplus(raised)
		peak, rise = before, -1
		for i := 0; i < ticks; i++ {
			r.Run(cadence)
			if lvl := r.Second().LevelW(); lvl > peak {
				peak = lvl
				if rise < 0 {
					rise = time.Duration(i+1) * cadence
				}
			}
		}
		return before, peak, rise
	}
	// raised is a surplus that would carry the second a long way if the stale
	// reading were counted. With the first counted as zero the surplus is what
	// is left beside its real draw; an unmeasured load is held at its floor at
	// most, which the second's share leaves to it, less the export margin. The
	// second is not raised beyond that (it keeps what it held where that is
	// more).
	long := 2 * int(probe.FailSafeTime/cadence)
	raised := settledSurplus + stale - real + 12*probe.StepW
	zeroBound := raised - real - probe.FloorW - probe.ExportMarginW
	within := func(before, peak float64) bool { return peak <= max(before, zeroBound) }
	t.Run("positive", func(t *testing.T) {
		before, peak, _ := run(t, true, 0, long, raised)
		if !within(before, peak) {
			t.Errorf("second raised from %v W to %v W with the first's reading stale, over the %v W the surplus allows with it counted as zero", before, peak, zeroBound)
		}
	})
	t.Run("near-miss: a fresh reading", func(t *testing.T) {
		before, peak, _ := run(t, false, 0, long, raised)
		if peak <= zeroBound {
			t.Fatalf("with the first measured the second peaked at %v W, not over the %v W bound, so a stale reading held under it would not show the guard", peak, zeroBound)
		}
		if peak <= before {
			t.Errorf("second held at %v W with the first load measured, want it raised on the surplus left beside the first's draw", before)
		}
	})
	// A reading is fresh while its age is under LoadFreshness (core/site
	// site.go Bounds.Fresh: age < MaxAge), so at exactly the bound it is
	// stale. A silenced first load holds the second's raise back on both sides of
	// the bound, so these cases try the ages and the exact tick is proven by the
	// single-load freshness scenario (REQ-NO-OVERSTATED-SURPLUS-001.C1).
	for _, c := range []struct {
		name  string
		after time.Duration // the reading's age when the surplus is raised
	}{
		{"before the bound: the reading one cadence inside it", probe.LoadFreshness - cadence},
		{"at the bound: the reading exactly at it is stale", probe.LoadFreshness},
		{"after the bound: the reading one cadence beyond it", probe.LoadFreshness + cadence},
	} {
		t.Run(c.name, func(t *testing.T) {
			before, peak, _ := run(t, true, c.after, long, raised)
			if !within(before, peak) {
				t.Errorf("second raised from %v W to %v W with the first's reading aged %v, over the %v W the surplus allows with it counted as zero", before, peak, c.after, zeroBound)
			}
		})
	}
}
