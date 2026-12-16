package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// Cuts for a cycling house load are not judged here: no clause below states
// them.

// onSurplus is a rig whose load has started on surplus and settled: its level,
// the surplus carrying it and the parameters are returned.
func onSurplus(t *testing.T, s rs.Setup) (*rs.Rig, float64, rs.Params) {
	t.Helper()
	r := rs.New(t, s)
	r.SetSurplus(3000)
	r.Run(5 * time.Minute)
	if r.LevelW() <= r.Params().FloorW {
		t.Fatalf("the load is at %v W, want it above its floor on a surplus of 3000 W", r.LevelW())
	}
	return r, r.LevelW(), r.Params()
}

// REQ-IMPORT-CUT-001.C1: only real import prompts a cut: export smaller than
// the configured margin causes no reduction. A load carried by surplus that
// falls so that the balance shows export smaller than the margin, or none, is
// left as it is (positive); import of one watt is cut (near-miss: the
// condition falls just short and the cut follows); and the balance at no
// import and at the export margin itself pins that import, not export, is the
// prompt (boundary).
func TestExportSmallerThanTheMarginCausesNoCut(t *testing.T) {
	for _, c := range []struct {
		name   string
		export func(p rs.Params) float64 // the balance's export, negative for import
		cut    bool
	}{
		{"positive", func(p rs.Params) float64 { return p.ExportMarginW / 2 }, false},
		{"near-miss one watt of import", func(p rs.Params) float64 { return -1 }, true},
		{"boundary no export", func(p rs.Params) float64 { return 0 }, false},
		{"boundary one watt under the margin", func(p rs.Params) float64 { return p.ExportMarginW - 1 }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, level, p := onSurplus(t, rs.Setup{})
			from := r.Elapsed()
			r.SetSurplus(level + c.export(p))
			r.Run(3 * time.Minute)
			_, cut := firstChange(r, from, func(w float64) bool { return w < level })
			if cut != c.cut {
				t.Errorf("a balance with %v W of export (negative: import) cut=%v, want %v", c.export(p), cut, c.cut)
			}
		})
	}
}

// REQ-IMPORT-CUT-001.C1: import within the loads' entitlement causes no
// reduction. A forced run's set power is a guaranteed draw, which is the
// entitlement here: a load drawing its set power from the grid is not cut
// (positive); the same load carried by surplus and importing as much is
// (near-miss); import exactly the entitlement is not cut, and one watt over it
// is not either for a guaranteed draw, which is not surplus-drawn power to
// reduce, but is for a load carried by surplus, whose entitlement is what its
// surplus carries (boundary).
func TestImportWithinTheEntitlementCausesNoCut(t *testing.T) {
	t.Run("positive", func(t *testing.T) {
		r := rs.New(t, rs.Setup{})
		r.RequestForced(forcedW)
		r.Run(5 * time.Minute)
		if r.LevelW() != forcedW || maxLevel(r) != forcedW {
			t.Errorf("a forced run importing its whole set power is at %v W (highest %v W), want %v W throughout", r.LevelW(), maxLevel(r), forcedW)
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		r, level, _ := onSurplus(t, rs.Setup{})
		from := r.Elapsed()
		r.SetSurplus(0) // the same import as the forced run's, with no entitlement to it
		r.Run(3 * time.Minute)
		if _, ok := firstChange(r, from, func(w float64) bool { return w < level }); !ok {
			t.Errorf("a load with no entitlement to the import it caused was not cut")
		}
	})
	// a guaranteed draw: import of exactly its set power, and one watt over,
	// leave it at its set power.
	for name, over := range map[string]float64{"boundary exactly the entitlement": 0, "boundary one watt over, guaranteed draw": 1} {
		t.Run(name, func(t *testing.T) {
			r := rs.New(t, rs.Setup{})
			r.RequestForced(forcedW)
			r.Run(time.Minute)
			r.SetSurplus(-over) // the set power, plus over, imported
			r.Run(3 * time.Minute)
			if _, cut := firstChange(r, time.Minute, func(w float64) bool { return w < forcedW }); cut || r.LevelW() != forcedW {
				t.Errorf("a forced run with its set power and %v W more imported is at %v W (cut=%v), want %v W throughout", over, r.LevelW(), cut, forcedW)
			}
		})
	}
	// a load carried by surplus: its entitlement is what the surplus carries,
	// so import beyond the balance at nothing is over it.
	for name, c := range map[string]struct {
		over float64
		cut  bool
	}{"boundary exactly the entitlement, surplus-carried": {0, false}, "boundary one watt over, surplus-carried": {1, true}} {
		t.Run(name, func(t *testing.T) {
			r, level, _ := onSurplus(t, rs.Setup{})
			from := r.Elapsed()
			r.SetSurplus(level - c.over) // the balance at nothing, then import of over
			r.Run(3 * time.Minute)
			if _, cut := firstChange(r, from, func(w float64) bool { return w < level }); cut != c.cut {
				t.Errorf("import of %v W over the entitlement cut=%v, want %v", c.over, cut, c.cut)
			}
		})
	}
}

// REQ-IMPORT-CUT-001.C3: a reduction brings the balance that measurement shows
// to the configured export margin and no further. With import of i, a load at
// a level is cut to the level that leaves the margin of export, in whole steps
// of its resolution, rounded down: no higher (so the margin is kept) and no
// lower (so nothing more than needed is given up). The import that puts the
// target exactly on a step is cut to it (boundary), one watt more to the step
// below (boundary).
func TestACutBringsTheBalanceToTheMarginAndNoFurther(t *testing.T) {
	for _, c := range []struct {
		name string
		// imp is the import shown, from the margin and the step.
		imp func(p rs.Params) float64
	}{
		{"positive", func(p rs.Params) float64 { return 3*p.StepW - 7 }},
		// the import that puts the target exactly two steps down, and a watt more
		{"boundary on a step", func(p rs.Params) float64 { return 2*p.StepW - p.ExportMarginW }},
		{"boundary one watt past a step", func(p rs.Params) float64 { return 2*p.StepW - p.ExportMarginW + 1 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, level, p := onSurplus(t, rs.Setup{})
			imp := c.imp(p)
			want := float64(int((level-imp-p.ExportMarginW)/p.StepW)) * p.StepW
			from := r.Elapsed()
			r.SetSurplus(level - imp)
			r.Run(3 * time.Minute)
			at, ok := firstChange(r, from, func(w float64) bool { return w < level })
			if !ok {
				t.Fatalf("import of %v W was never cut", imp)
			}
			if got := levelAt(r, at); got != want {
				t.Errorf("import of %v W from %v W was cut to %v W, want %v W: the balance at the export margin %v W, no further", imp, level, got, want, p.ExportMarginW)
			}
			if r.LevelW() != want {
				t.Errorf("the load ended at %v W, want it left at %v W", r.LevelW(), want)
			}
		})
	}
}

// REQ-IMPORT-CUT-001.C3: a load still within its declared response time after
// an earlier reduction is not reduced again for the same import: a load that
// takes as long as the response time to follow a cut, with the import that
// prompted it still showing meanwhile, is cut once (positive; boundary a
// second after the response time, still once, which the draw has by then
// followed); import that comes after the load has followed is cut again
// (near-miss: the same import is not, new import is).
func TestALoadStillRespondingIsNotCutAgainForTheSameImport(t *testing.T) {
	setup := func(lag time.Duration) rs.Setup { return rs.Setup{Load: rs.LoadModel{FollowLag: lag}} }
	cuts := func(r *rs.Rig, from time.Duration, level float64) int {
		n := 0
		for _, c := range r.Changes() {
			if c.At.Sub(r.Epoch()) > from && c.W < level {
				n++
			}
		}
		return n
	}
	p := rs.New(t, rs.Setup{}).Params()
	for _, c := range []struct {
		name string
		lag  time.Duration
	}{{"positive", p.ResponseTime}, {"boundary a second short", p.ResponseTime - time.Second}, {"boundary a second over", p.ResponseTime + time.Second}} {
		t.Run(c.name, func(t *testing.T) {
			r, level, _ := onSurplus(t, setup(c.lag))
			from := r.Elapsed()
			r.SetSurplus(level - 345)
			r.Run(2 * time.Minute)
			if n := cuts(r, from, level); n != 1 {
				t.Errorf("import shown while a load took %v to follow a cut led to %d reductions, want one", c.lag, n)
			}
		})
	}
	t.Run("near-miss new import after the load has followed", func(t *testing.T) {
		r, level, _ := onSurplus(t, setup(p.ResponseTime))
		from := r.Elapsed()
		r.SetSurplus(level - 345)
		r.Run(2 * time.Minute)
		first := r.LevelW()
		r.SetSurplus(first - 345 - 2*p.StepW)
		r.Run(2 * time.Minute)
		if n := cuts(r, from, level); n != 2 || r.LevelW() >= first {
			t.Errorf("new import after the load followed led to %d reductions, ending at %v W from %v W, want a second reduction", n, r.LevelW(), first)
		}
	})
}

// REQ-IMPORT-CUT-001.C2: the reduction responds to the first site measurement
// that shows the import, without waiting for later measurements to confirm it.
// A measurement is judged at the moment it arrives, so the reduction is
// delivered at that instant, whatever the measurements after it show.
func TestTheFirstMeasurementShowingImportIsActedOn(t *testing.T) {
	t.Run("positive", func(t *testing.T) {
		// A single measurement showing import, the surplus back at the next:
		// there is nothing later to confirm it, and the load is cut then.
		r, level, _ := onSurplus(t, rs.Setup{})
		from := r.Elapsed()
		r.SetSurplus(level - 500)
		r.Run(every)
		shown := r.Elapsed()
		r.SetSurplus(3000)
		r.Run(3 * time.Minute)
		at, ok := firstChange(r, from, func(w float64) bool { return w < level })
		if !ok || at != shown {
			t.Errorf("cut at %v (%v), want at the measurement that showed the import, %v", at, ok, shown)
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		// A measurement that shows no import is not acted on, and the one after
		// it that does is, at once.
		r, level, p := onSurplus(t, rs.Setup{})
		from := r.Elapsed()
		r.SetSurplus(level + p.ExportMarginW/2)
		r.Run(every)
		if _, cut := firstChange(r, from, func(w float64) bool { return w < level }); cut {
			t.Fatalf("cut on a measurement showing export within the margin")
		}
		r.SetSurplus(level - 1)
		r.Run(every)
		shown := r.Elapsed()
		r.Run(3 * time.Minute)
		at, ok := firstChange(r, from, func(w float64) bool { return w < level })
		if !ok || at != shown {
			t.Errorf("cut at %v (%v), want at the first measurement that showed import, %v", at, ok, shown)
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// New import, shown by the first measurement after an earlier cut's
		// response time has passed, is acted on at that measurement; the cut
		// before it was acted on at the measurement that showed its import.
		const tick = 2500 * time.Millisecond
		r, level, p := onSurplus(t, rs.Setup{MeterEvery: tick})
		r.SetSurplus(level - 500)
		r.Run(tick)
		first, ok := firstChange(r, 0, func(w float64) bool { return w < level })
		if !ok || first != r.Elapsed() {
			t.Fatalf("first cut at %v (%v), want at the measurement that showed the import, %v", first, ok, r.Elapsed())
		}
		reduced := r.LevelW()
		r.SetSurplus(reduced - 500)
		r.Run(p.ResponseTime + tick)
		shown := r.Elapsed()
		if shown <= first+p.ResponseTime {
			t.Fatalf("the measurement at %v is not past the response time %v after the cut at %v", shown, p.ResponseTime, first)
		}
		second, ok := firstChange(r, first+tick, func(w float64) bool { return w < reduced })
		if !ok || second > shown {
			t.Errorf("second cut at %v (%v), want no later than the first measurement past the response time, %v", second, ok, shown)
		}
	})
}
