package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// reducedAfter is the time from the rig's epoch of the first change below the
// forced level at or after from, and whether there was one.
func reducedAfter(r *rs.Rig, from time.Duration) (time.Duration, bool) {
	return firstChange(r, from, func(w float64) bool { return w < forcedW })
}

// REQ-CAP-REDUCTION-001.C1: the first reduction is commanded no later than the
// configured time after import first exceeds the cap, for the site's import
// limit and the peak-import cap alike. Import over the cap by a margin is
// reduced within the time (positive); import at the cap, which does not exceed
// it, never is (near-miss); one watt over the cap is reduced within the time
// and import over it for less than the time, then back under, is not
// (boundary).
func TestFirstReductionComesWithinTheConfiguredTime(t *testing.T) {
	for _, k := range capKinds {
		p := rs.New(t, k.setup(rs.Setup{})).Params()
		within := p.ImportLimitTime + every + decisionEvery
		t.Run(k.name+"/positive", func(t *testing.T) {
			r := forcedUnder(t, k, rs.Setup{})
			from := r.Elapsed()
			importAbove(r, forcedW, p.ToleranceW)
			r.Run(2 * time.Minute)
			at, ok := reducedAfter(r, from)
			if !ok || at-from > within {
				t.Errorf("import over the cap from %v was first reduced at %v (%v), want within the configured %v (and the meter's interval)", from, at, ok, p.ImportLimitTime)
			}
		})
		t.Run(k.name+"/near-miss", func(t *testing.T) {
			r := forcedUnder(t, k, rs.Setup{})
			importAbove(r, forcedW, 0)
			r.Run(5 * time.Minute)
			if at, ok := reducedAfter(r, time.Minute); ok {
				t.Errorf("import at the cap, not above it, was reduced at %v", at)
			}
		})
		t.Run(k.name+"/boundary one watt over", func(t *testing.T) {
			r := forcedUnder(t, k, rs.Setup{})
			from := r.Elapsed()
			importAbove(r, forcedW, 1)
			r.Run(2 * time.Minute)
			at, ok := reducedAfter(r, from)
			if !ok || at-from > within {
				t.Errorf("import one watt over the cap from %v was first reduced at %v (%v), want within the configured %v (and the meter's interval)", from, at, ok, p.ImportLimitTime)
			}
		})
		t.Run(k.name+"/boundary under the time", func(t *testing.T) {
			r := forcedUnder(t, k, rs.Setup{})
			from := r.Elapsed()
			importAbove(r, forcedW, p.ToleranceW)
			r.Run(p.ImportLimitTime - every)
			importAbove(r, forcedW, 0)
			r.Run(2 * time.Minute)
			if at, ok := reducedAfter(r, from); ok {
				t.Errorf("import over the cap for %v, under the configured %v, was reduced at %v", p.ImportLimitTime-every, p.ImportLimitTime, at)
			}
		})
	}
}

// REQ-CAP-REDUCTION-001.C2: each reduction is at least the excess shown by
// the measurement that prompted it. An excess of a few steps is covered
// (positive); a load that follows the first reduction and brings import under
// the cap is reduced once, not again (near-miss); an excess of exactly one
// step is covered by one step, one watt more by two (boundary).
func TestEachReductionCoversTheExcess(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	for _, k := range capKinds {
		for _, c := range []struct {
			name   string
			excess float64
		}{{"positive", 4*p.StepW + 50}, {"boundary one step", p.StepW}, {"boundary one watt over a step", p.StepW + 1}} {
			t.Run(k.name+"/"+c.name, func(t *testing.T) {
				r := forcedUnder(t, k, rs.Setup{})
				from := r.Elapsed()
				importAbove(r, forcedW, c.excess)
				r.Run(2 * time.Minute)
				at, ok := reducedAfter(r, from)
				if !ok {
					t.Fatalf("import %v W over the cap was never reduced", c.excess)
				}
				first := levelAt(r, at)
				if got := forcedW - first; got < c.excess {
					t.Errorf("import %v W over the cap was reduced by %v W, to %v W: less than the excess", c.excess, got, first)
				}
			})
		}
		t.Run(k.name+"/near-miss once under the cap", func(t *testing.T) {
			r := forcedUnder(t, k, rs.Setup{})
			importAbove(r, forcedW, p.StepW)
			r.Run(5 * time.Minute)
			n := 0
			for _, c := range r.Changes() {
				if c.W < forcedW {
					n++
				}
			}
			if n != 1 {
				t.Errorf("a load that followed the first reduction was reduced %d times, want once: import was under the cap after it", n)
			}
		})
	}
}

// REQ-CAP-REDUCTION-001.C2: reductions repeat until import is under the cap:
// with a load that does not follow its command (positive), a further
// reduction comes at the configured cap interval after the one before, and
// none sooner (boundary), until the load is off.
func TestReductionsRepeatAtTheConfiguredInterval(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	for _, k := range capKinds {
		t.Run(k.name, func(t *testing.T) {
			r := forcedUnder(t, k, rs.Setup{})
			from := r.Elapsed()
			r.Ignore(forcedW) // the load keeps drawing whatever it is commanded
			importAbove(r, forcedW, 1)
			r.Run(4 * time.Minute)
			var at []time.Duration
			for _, c := range r.Changes() {
				if c.At.Sub(r.Epoch()) > from && c.W < forcedW {
					at = append(at, c.At.Sub(r.Epoch()))
				}
			}
			if len(at) < 4 {
				t.Fatalf("import that persisted over the cap was reduced %d times in four minutes, want it repeated", len(at))
			}
			for i := 1; i < len(at); i++ {
				if gap := at[i] - at[i-1]; gap < p.CapInterval || gap > p.CapInterval+every+decisionEvery {
					t.Errorf("reduction %d came %v after the one before, want the configured %v (and no later than the meter's interval after)", i+1, gap, p.CapInterval)
				}
			}
		})
	}
}

// REQ-CAP-REDUCTION-001.C4: import above the site's import limit reduces a
// load even against its device protections, and import above the peak-import
// cap reduces it only as they allow. With a minimum on time running, an excess
// that leaves the load nothing to draw stops it at once under the import limit
// (positive) and not before the minimum on time has passed under the peak cap,
// which holds it at its floor meanwhile and stops it as soon as the time has
// passed (boundary); an excess that leaves it its floor stops it under neither
// (near-miss, and the boundary one watt short of needing a stop).
func TestImportLimitOutranksProtectionsAndPeakCapDoesNot(t *testing.T) {
	setup := rs.Setup{Protections: map[string]string{"min_on": "20m"}}
	p := rs.New(t, setup).Params()
	needsStop, atFloor := forcedW-p.FloorW+1, forcedW-p.FloorW
	run := func(k capKind, excess float64, d time.Duration) (*rs.Rig, time.Duration) {
		r := forcedUnder(t, k, setup)
		started, _ := startedAt(r)
		importAbove(r, forcedW, excess)
		r.Run(d)
		return r, started
	}
	limit, peak := capKinds[0], capKinds[1]
	t.Run("positive import limit stops inside the minimum on time", func(t *testing.T) {
		r, started := run(limit, needsStop, 10*time.Minute)
		if at, ok := firstChange(r, started, isOff); !ok || at >= started+p.MinOn {
			t.Errorf("stopped at %v (%v), want inside the minimum on time of %v from the start at %v: the import limit outranks the protection", at, ok, p.MinOn, started)
		}
	})
	t.Run("positive peak cap holds the floor inside the minimum on time", func(t *testing.T) {
		r, started := run(peak, needsStop, 10*time.Minute)
		if at, ok := firstChange(r, started, isOff); ok {
			t.Errorf("stopped at %v inside the minimum on time of %v from the start at %v: the peak cap does not outrank the protection", at, p.MinOn, started)
		}
		if r.LevelW() != p.FloorW {
			t.Errorf("held at %v W, want the floor %v W: reduced as far as the protection allows", r.LevelW(), p.FloorW)
		}
	})
	t.Run("boundary peak cap stops as soon as the minimum on time has passed", func(t *testing.T) {
		r, started := run(peak, needsStop, p.MinOn+time.Minute)
		at, ok := firstChange(r, started, isOff)
		if !ok || at < started+p.MinOn || at > started+p.MinOn+2*every {
			t.Errorf("stopped at %v (%v), want no sooner than %v and within a meter interval or two after: the minimum on time from the start at %v", at, ok, started+p.MinOn, started)
		}
	})
	for _, k := range capKinds {
		t.Run("near-miss "+k.name+" excess leaves the floor", func(t *testing.T) {
			r, started := run(k, atFloor, 10*time.Minute)
			if at, ok := firstChange(r, started, isOff); ok {
				t.Errorf("stopped at %v on an excess the load's floor covers", at)
			}
			if r.LevelW() != p.FloorW {
				t.Errorf("at %v W, want the floor %v W", r.LevelW(), p.FloorW)
			}
		})
	}
}
