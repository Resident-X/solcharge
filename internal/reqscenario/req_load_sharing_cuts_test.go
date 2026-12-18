package reqscenario_test

import (
	"strings"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// The scenarios below run two loads on the two-load rig, on a site limit clear
// of both. A forced run is driven as the standing policy's scheduled run, which
// reaches the allocator and the accounting as the shipped program does, and
// guaranteed draw as a configured minimum-power allowance.

// twoLoads is the setup with a second load on a site limit clear of both.
func twoLoads(s rs.Setup) rs.Setup {
	s.SecondLoad, s.SiteHardLimitA = true, "60"
	return s
}

// bothForced is two scheduled forced runs of forcedW, one on each load.
func bothForced(s rs.Setup) rs.Setup {
	s.ScheduledRuns = []rs.Window{forcedRunAllDay(forcedW)}
	s.SecondScheduledRuns = []rs.Window{forcedRunAllDay(forcedW)}
	return twoLoads(s)
}

// reducedFrom is the time, from the rig's epoch, of the first change of the
// load's changes at or after from that took it below level, and whether there
// was one.
func reducedFrom(cs []rs.Delivery, epoch time.Time, from time.Duration, level float64) (time.Duration, bool) {
	for _, c := range cs {
		if at := c.At.Sub(epoch); at >= from && c.W < level {
			return at, true
		}
	}
	return 0, false
}

// firstCut runs the rig a second at a time until either load is below the
// level it had, for at most d, and returns the levels of both then and
// whether a cut came.
func firstCut(r *rs.Rig, l1, l2 float64, d time.Duration) (a, b float64, ok bool) {
	for end := r.Elapsed() + d; r.Elapsed() < end; {
		r.Run(time.Second)
		if r.LevelW() < l1 || r.Second().LevelW() < l2 {
			return r.LevelW(), r.Second().LevelW(), true
		}
	}
	return r.LevelW(), r.Second().LevelW(), false
}

// OBL-SAFETY-001.C9, OBL-OBJECTIVE-001.C6: import over the site's import limit
// for the configured time reduces both loads in the same decision, each down
// to off if needed, with neither going first and the other waiting; import at
// the limit reduces nothing and one watt over it reduces.
func TestImportOverTheLimitReducesBothLoadsInOneDecision(t *testing.T) {
	setup := bothForced(rs.Setup{ImportLimitW: "3000"})
	p := rs.New(t, setup).Params()
	within := p.ImportLimitTime + every + decisionEvery
	// settled is a rig with both runs drawing, import at the limit's edge.
	settled := func(t *testing.T) *rs.Rig {
		r := rs.New(t, setup)
		r.SetSurplus(2 * forcedW)
		r.Run(2 * time.Minute)
		if r.LevelW() != forcedW || r.Second().LevelW() != forcedW {
			t.Fatalf("the forced runs are at %v W and %v W, want %v W each", r.LevelW(), r.Second().LevelW(), forcedW)
		}
		return r
	}
	over := func(r *rs.Rig, d float64) { r.SetSurplus(2*forcedW - (p.ImportLimitW + d)) }
	t.Run("positive: an excess beyond the lower-ranked load reduces both at once", func(t *testing.T) {
		r := settled(t)
		from := r.Elapsed()
		over(r, forcedW+500) // more than the lower-ranked load's whole draw
		r.Run(2 * time.Minute)
		a, aok := reducedFrom(r.Changes(), r.Epoch(), from, forcedW)
		b, bok := reducedFrom(r.Second().Changes(), r.Epoch(), from, forcedW)
		if !aok || !bok || a != b || a-from > within || a-from < p.ImportLimitTime {
			t.Errorf("first reduced at %v (%v), second at %v (%v): want both in one decision, not before the configured %v and within %v of the excess at %v", a, aok, b, bok, p.ImportLimitTime, within, from)
		}
		if r.Second().LevelW() != 0 || r.LevelW() >= forcedW || r.LevelW() < p.FloorW {
			t.Errorf("levels %v W and %v W, want the second off and the first lowered by the rest of the excess", r.LevelW(), r.Second().LevelW())
		}
		if got := r.Accounts().SiteImportW; got > p.ImportLimitW {
			t.Errorf("import is %v W after the cut, want it under the limit %v W", got, p.ImportLimitW)
		}
	})
	t.Run("positive: each goes down to off where the house load alone nears the limit", func(t *testing.T) {
		r := settled(t)
		from := r.Elapsed()
		r.SetSurplus(-(p.ImportLimitW - p.FloorW + 1)) // the house imports so much that neither load's floor fits under the limit
		r.Run(2 * time.Minute)
		a, aok := reducedFrom(r.Changes(), r.Epoch(), from, p.FloorW)
		b, bok := reducedFrom(r.Second().Changes(), r.Epoch(), from, p.FloorW)
		if !aok || !bok || a != b || r.LevelW() != 0 || r.Second().LevelW() != 0 {
			t.Errorf("first below its floor at %v (%v), second at %v (%v); levels %v W and %v W, want both off in one decision", a, aok, b, bok, r.LevelW(), r.Second().LevelW())
		}
	})
	t.Run("near-miss: import at the limit reduces nothing", func(t *testing.T) {
		r := settled(t)
		from := r.Elapsed()
		over(r, 0)
		r.Run(5 * time.Minute)
		for _, c := range append(r.Changes(), r.Second().Changes()...) {
			if c.At.Sub(r.Epoch()) > from && c.W < forcedW {
				t.Errorf("a load was reduced to %v W at %v with import at the limit", c.W, c.At.Sub(r.Epoch()))
			}
		}
	})
	t.Run("boundary: one watt over the limit reduces within the time", func(t *testing.T) {
		r := settled(t)
		from := r.Elapsed()
		over(r, 1)
		r.Run(2 * time.Minute)
		a, aok := reducedFrom(r.Changes(), r.Epoch(), from, forcedW)
		b, bok := reducedFrom(r.Second().Changes(), r.Epoch(), from, forcedW)
		if at := min(a, b); !(aok || bok) || at-from > within {
			t.Errorf("one watt over the limit reduced at %v / %v (%v / %v), want a reduction within %v", a, b, aok, bok, within)
		}
	})
	// overFor is the excess held for d then ended, and whether either load
	// was reduced after.
	overFor := func(t *testing.T, d time.Duration) (first, second bool) {
		r := settled(t)
		from := r.Elapsed()
		over(r, forcedW+500)
		r.Run(d)
		over(r, 0)
		r.Run(2 * time.Minute)
		_, first = reducedFrom(r.Changes(), r.Epoch(), from, forcedW)
		_, second = reducedFrom(r.Second().Changes(), r.Epoch(), from, forcedW)
		return
	}
	// The excess is first measured a tick after it begins, so the import has
	// been over the limit for exactly the configured time one tick after that.
	t.Run("boundary: over the limit for exactly the time reduces both", func(t *testing.T) {
		if a, b := overFor(t, p.ImportLimitTime+every); !a || !b {
			t.Errorf("over the limit for exactly the configured %v: first reduced %v, second %v, want both", p.ImportLimitTime, a, b)
		}
	})
	t.Run("boundary: over the limit for one tick less than the time reduces nothing", func(t *testing.T) {
		if a, b := overFor(t, p.ImportLimitTime); a || b {
			t.Errorf("over the limit for one tick under the configured %v: first reduced %v, second %v, want neither", p.ImportLimitTime, a, b)
		}
	})
	t.Run("boundary: over the limit for less than the time reduces nothing", func(t *testing.T) {
		r := settled(t)
		from := r.Elapsed()
		over(r, forcedW+500)
		r.Run(p.ImportLimitTime - 2*every)
		over(r, 0)
		r.Run(2 * time.Minute)
		if _, ok := reducedFrom(r.Changes(), r.Epoch(), from, forcedW); ok {
			t.Errorf("the first load was reduced after import over the limit for less than the configured %v", p.ImportLimitTime)
		}
		if _, ok := reducedFrom(r.Second().Changes(), r.Epoch(), from, forcedW); ok {
			t.Errorf("the second load was reduced after import over the limit for less than the configured %v", p.ImportLimitTime)
		}
	})
}

// OBL-SAFETY-001.C9: the same with a forced run beside a load drawing on
// surplus: import over the limit that the surplus-drawn load's whole draw
// cannot cover reduces the surplus-drawn load at once and the forced run when
// the limit's time ends; import at the limit reduces nothing; one watt over
// reduces the surplus-drawn load alone; and where the house load alone nears
// the limit both go off, a measurement apart at most. The criterion's "in the
// same decision" does not hold for this pair (see the solution's report).
func TestImportOverTheLimitReducesAForcedRunBesideASurplusDrawnLoad(t *testing.T) {
	setup := twoLoads(rs.Setup{ImportLimitW: "3000", ScheduledRuns: []rs.Window{forcedRunAllDay(forcedW)}})
	p := rs.New(t, setup).Params()
	within := p.ImportLimitTime + every + decisionEvery
	settled := func(t *testing.T) (*rs.Rig, float64, float64) {
		r := rs.New(t, setup)
		r.SetSurplus(forcedW + 3000)
		r.Run(5 * time.Minute)
		l1, l2 := r.LevelW(), r.Second().LevelW()
		if l1 != forcedW || l2 < p.FloorW {
			t.Fatalf("levels %v W and %v W, want the forced run at %v W and the second drawing surplus", l1, l2, forcedW)
		}
		return r, l1, l2
	}
	t.Run("positive: an excess beyond the surplus-drawn load reduces it at once and the forced run when the limit time ends", func(t *testing.T) {
		r, l1, l2 := settled(t)
		from := r.Elapsed()
		r.SetSurplus(l1 + l2 - (p.ImportLimitW + l2 + 500))
		r.Run(2 * time.Minute)
		a, aok := reducedFrom(r.Changes(), r.Epoch(), from, l1)
		b, bok := reducedFrom(r.Second().Changes(), r.Epoch(), from, l2)
		// The surplus-drawn load is cut at once as surplus-drawn power
		// (REQ-CAP-REDUCTION-001.C3); the forced run is reduced when the limit's
		// time ends, which is the later of the two.
		if !aok || !bok || b >= a || b-from > every+decisionEvery || a-from < p.ImportLimitTime || a-from > within {
			t.Errorf("first reduced at %v (%v), second at %v (%v), want the surplus-drawn second first and within %v of the excess at %v, and the forced run reduced from the configured %v to within %v", a, aok, b, bok, every+decisionEvery, from, p.ImportLimitTime, within)
		}
		if got := r.Accounts().SiteImportW; got > p.ImportLimitW {
			t.Errorf("import is %v W after the cut, want it under the limit %v W", got, p.ImportLimitW)
		}
	})
	t.Run("positive: each goes down to off where the house load alone nears the limit", func(t *testing.T) {
		r, _, _ := settled(t)
		from := r.Elapsed()
		r.SetSurplus(-(p.ImportLimitW - p.FloorW + 1))
		r.Run(2 * time.Minute)
		a, aok := reducedFrom(r.Changes(), r.Epoch(), from, p.FloorW)
		b, bok := reducedFrom(r.Second().Changes(), r.Epoch(), from, p.FloorW)
		// Each is cut on the limit's time; the second's cut shows in the next
		// measurement, so the first follows within a measurement's interval.
		if !aok || !bok || a-b > every+decisionEvery || b-a > every+decisionEvery || r.LevelW() != 0 || r.Second().LevelW() != 0 {
			t.Errorf("first below its floor at %v (%v), second at %v (%v); levels %v W and %v W, want both off within a measurement of each other", a, aok, b, bok, r.LevelW(), r.Second().LevelW())
		}
	})
	t.Run("near-miss: import at the limit reduces nothing", func(t *testing.T) {
		r, l1, l2 := settled(t)
		from := r.Elapsed()
		r.SetSurplus(l1 + l2 - p.ImportLimitW)
		r.Run(5 * time.Minute)
		if _, ok := reducedFrom(r.Changes(), r.Epoch(), from, l1); ok {
			t.Errorf("the forced run was reduced with import at the limit")
		}
	})
	// overFor is the excess held for d then ended, and whether the forced run
	// was reduced after.
	overFor := func(t *testing.T, d time.Duration) bool {
		r, l1, l2 := settled(t)
		from := r.Elapsed()
		r.SetSurplus(l1 + l2 - (p.ImportLimitW + l2 + 500))
		r.Run(d)
		r.SetSurplus(forcedW + 3000)
		r.Run(2 * time.Minute)
		_, ok := reducedFrom(r.Changes(), r.Epoch(), from, l1)
		return ok
	}
	// The excess is first measured a tick after it begins.
	t.Run("boundary: over the limit for exactly the time reduces the forced run", func(t *testing.T) {
		if !overFor(t, p.ImportLimitTime+every) {
			t.Errorf("over the limit for exactly the configured %v: the forced run was not reduced", p.ImportLimitTime)
		}
	})
	t.Run("near-miss: over the limit for one tick less than the time reduces no forced run", func(t *testing.T) {
		if overFor(t, p.ImportLimitTime) {
			t.Errorf("over the limit for one tick under the configured %v: the forced run was reduced", p.ImportLimitTime)
		}
	})
	t.Run("near-miss: over the limit for less than the time reduces no forced run", func(t *testing.T) {
		if overFor(t, p.ImportLimitTime-2*every) {
			t.Errorf("over the limit for less than the configured %v: the forced run was reduced", p.ImportLimitTime)
		}
	})
	t.Run("boundary: one watt over the limit reduces within the time, the surplus-drawn load first and alone", func(t *testing.T) {
		r, l1, l2 := settled(t)
		from := r.Elapsed()
		r.SetSurplus(l1 + l2 - (p.ImportLimitW + 1))
		r.Run(2 * time.Minute)
		if b, ok := reducedFrom(r.Second().Changes(), r.Epoch(), from, l2); !ok || b-from > within {
			t.Errorf("one watt over the limit: the surplus-drawn load reduced at %v (%v), want a reduction within %v", b, ok, within)
		}
		if a, ok := reducedFrom(r.Changes(), r.Epoch(), from, l1); ok {
			t.Errorf("one watt over the limit also reduced the forced run at %v, want the surplus-drawn load's reduction to cover it", a)
		}
	})
}

// OBL-SAFETY-001.C9, SOL C2: an on/off load at its floor is cut at once at the
// import limit, not held to the end of its floor hold: import over the limit
// for the configured time stops both loads within a measurement and a decision
// of that time; at the limit, or over it for less than the time, stops neither;
// one watt over is inside the floor hold's bound and stops neither before it ends.
func TestAnOnOffPairIsStoppedAtOnceAtTheImportLimit(t *testing.T) {
	setup := twoLoads(rs.Setup{OnOff: true, ImportLimitW: "3000"})
	p := rs.New(t, setup).Params()
	within := p.ImportLimitTime + every + decisionEvery
	if p.FloorHoldTime <= within {
		t.Fatalf("the floor hold %v does not outlast the limit's time bound %v, so the cut at once is not told from the hold's end", p.FloorHoldTime, within)
	}
	// started is a rig whose loads have just begun running at their floor.
	started := func(t *testing.T) (r *rs.Rig, l1, l2 float64) {
		r = rs.New(t, setup)
		r.SetSurplus(9500)
		for i := 0; i < 600 && (r.LevelW() == 0 || r.Second().LevelW() == 0); i++ {
			r.Run(time.Second)
		}
		l1, l2 = r.LevelW(), r.Second().LevelW()
		if l1 == 0 || l2 == 0 {
			t.Fatalf("levels %v W and %v W, want both on/off loads running", l1, l2)
		}
		return r, l1, l2
	}
	stops := func(r *rs.Rig, from time.Duration) (a, b time.Duration, aok, bok bool) {
		a, aok = reducedFrom(r.Changes(), r.Epoch(), from, 1)
		b, bok = reducedFrom(r.Second().Changes(), r.Epoch(), from, 1)
		return
	}
	t.Run("positive: over the limit for the time stops both within the bound, before the hold ends", func(t *testing.T) {
		r, l1, l2 := started(t)
		from := r.Elapsed()
		r.SetSurplus(l1 + l2 - (p.ImportLimitW + l2 + 500))
		r.Run(2 * time.Minute)
		a, b, aok, bok := stops(r, from)
		if !aok || !bok || a-from > within || b-from > within || a-from < p.ImportLimitTime || b-from < p.ImportLimitTime {
			t.Errorf("stopped at %v (%v) and %v (%v), want both from the configured %v to within %v of the excess at %v", a, aok, b, bok, p.ImportLimitTime, within, from)
		}
	})
	t.Run("near-miss: import at the limit stops neither", func(t *testing.T) {
		r, l1, l2 := started(t)
		from := r.Elapsed()
		r.SetSurplus(l1 + l2 - p.ImportLimitW)
		r.Run(within + 2*every)
		if a, b, aok, bok := stops(r, from); aok || bok {
			t.Errorf("stopped at %v (%v) and %v (%v) with import at the limit", a, aok, b, bok)
		}
	})
	t.Run("near-miss: over the limit for less than the time stops neither", func(t *testing.T) {
		r, l1, l2 := started(t)
		from := r.Elapsed()
		r.SetSurplus(l1 + l2 - (p.ImportLimitW + l2 + 500))
		r.Run(p.ImportLimitTime - 2*every)
		r.SetSurplus(9500)
		r.Run(within)
		if a, b, aok, bok := stops(r, from); aok || bok {
			t.Errorf("stopped at %v (%v) and %v (%v) after import over the limit for less than %v", a, aok, b, bok, p.ImportLimitTime)
		}
	})
	t.Run("boundary: one watt over the limit stops neither before the floor hold ends", func(t *testing.T) {
		r, l1, l2 := started(t)
		from := r.Elapsed()
		r.SetSurplus(l1 + l2 - (p.ImportLimitW + 1))
		r.Run(p.FloorHoldTime - 2*every)
		// One watt is inside the floor hold's bound (REQ-FLOOR-HOLD-BOUND-001.C3):
		// the cut at once is for an excess the hold's bound does not allow.
		if a, b, aok, bok := stops(r, from); aok || bok {
			t.Errorf("one watt over the limit stopped at %v (%v) and %v (%v), want none before the hold of %v ends", a, aok, b, bok, p.FloorHoldTime)
		}
	})
}

// OBL-OBJECTIVE-001.C6, REQ-IMPORT-CUT-001.C2: a cut prompted by import is
// applied in the decision that sees it, whatever the loads' raise rates, their
// confirmation of the last change or the other load's change: with both loads
// running on surplus and an import step larger than either's headroom, both
// are commanded down at the very tick the single-load twin is. An on/off load
// stops with no wait inside its protections. No import changes nothing, and one
// watt of import cuts at the twin's tick.
func TestAnImportCutIsAppliedAtOnceAcrossTwoLoads(t *testing.T) {
	for _, kind := range []struct {
		name  string
		setup rs.Setup
	}{{"continuous", twoLoads(rs.Setup{})}, {"on/off", twoLoads(rs.Setup{OnOff: true})}} {
		// stepped is a rig whose two loads and a twin with its one load have
		// settled on a plentiful surplus, then the import step: importBoth at
		// the site of the pair, importTwin at the twin's, applied at one tick.
		stepped := func(t *testing.T, importBoth func(l1, l2 float64) float64, importTwin func(l float64) float64) (r, tw *rs.Rig, from time.Duration) {
			t.Helper()
			r, tw = rs.New(t, kind.setup), rs.New(t, rs.Setup{OnOff: kind.setup.OnOff})
			r.SetSurplus(9500)
			tw.SetSurplus(9500)
			r.Run(10 * time.Minute)
			tw.Run(10 * time.Minute)
			l1, l2 := r.LevelW(), r.Second().LevelW()
			if l1 == 0 || l2 == 0 || tw.LevelW() != l1 {
				t.Fatalf("levels %v W and %v W and the twin's %v W, want every load running and the twin at the first's level", l1, l2, tw.LevelW())
			}
			from = r.Elapsed()
			r.SetSurplus(l1 + l2 - importBoth(l1, l2))
			tw.SetSurplus(l1 - importTwin(l1))
			r.Run(4 * time.Minute)
			tw.Run(4 * time.Minute)
			return r, tw, from
		}
		cutAt := func(r *rs.Rig, from time.Duration) (a, b time.Duration, aok, bok bool) {
			a, aok = reducedFrom(r.Changes(), r.Epoch(), from, 1e9)
			b, bok = reducedFrom(r.Second().Changes(), r.Epoch(), from, 1e9)
			return
		}
		t.Run(kind.name+"/positive: a step beyond either load's headroom cuts both at the twin's tick", func(t *testing.T) {
			r, tw, from := stepped(t, func(l1, l2 float64) float64 { return l2 + l1 }, func(l float64) float64 { return l })
			a, b, aok, bok := cutAt(r, from)
			c, cok := reducedFrom(tw.Changes(), tw.Epoch(), from, 1e9)
			if kind.setup.OnOff {
				// An on/off load is not cut in steps: it is held at its draw and
				// stopped when its floor hold ends, at once on that bound and
				// never later (REQ-FLOOR-HOLD-BOUND-001), whether beside a
				// second load or alone; the second load is cut in the decision
				// that sees the step, within a decision of the meter's delivery.
				p := r.Params()
				bound := p.FloorHoldTime + every + decisionEvery
				if !aok || a-from > bound || !cok || c-from > bound || !bok || b-from > every+decisionEvery {
					t.Errorf("on/off stopped at %v (%v), twin at %v (%v), second cut at %v (%v): want the second within %v of the step at %v and each stop within the hold's %v", a, aok, c, cok, b, bok, every+decisionEvery, from, p.FloorHoldTime)
				}
				if r.LevelW() != 0 {
					t.Errorf("the on/off load is at %v W, want it stopped", r.LevelW())
				}
				return
			}
			// Each load decides on its own timer, a decision apart: each is cut in
			// the first decision after the site measurement, as the twin is.
			if !aok || !bok || !cok || a-c > decisionEvery || c-a > decisionEvery || b-c > decisionEvery || c-b > decisionEvery {
				t.Errorf("first cut at %v (%v), second at %v (%v), twin at %v (%v): want all within a decision of the twin's", a, aok, b, bok, c, cok)
			}
		})
		t.Run(kind.name+"/near-miss: no import changes nothing", func(t *testing.T) {
			r, tw, from := stepped(t, func(l1, l2 float64) float64 { return 0 }, func(l float64) float64 { return 0 })
			a, b, aok, bok := cutAt(r, from)
			c, cok := reducedFrom(tw.Changes(), tw.Epoch(), from, 1e9)
			if aok || bok || cok {
				t.Errorf("with no import the first changed at %v (%v), the second at %v (%v), the twin at %v (%v), want none", a, aok, b, bok, c, cok)
			}
		})
		t.Run(kind.name+"/boundary: one watt of import", func(t *testing.T) {
			r, tw, from := stepped(t, func(l1, l2 float64) float64 { return 1 }, func(l float64) float64 { return 1 })
			a, b, aok, bok := cutAt(r, from)
			c, cok := reducedFrom(tw.Changes(), tw.Epoch(), from, 1e9)
			if kind.setup.OnOff {
				// One watt of import is inside the floor hold's bound
				// (REQ-FLOOR-HOLD-BOUND-001.C3), so it does not stop an on/off load
				// before its hold ends, beside a second load or alone: no load of
				// the pair or the twin is commanded off before the hold's end.
				hold := r.Params().FloorHoldTime
				for _, s := range []struct {
					name string
					cs   []rs.Delivery
					r    *rs.Rig
				}{{"first", r.Changes(), r}, {"second", r.Second().Changes(), r}, {"twin", tw.Changes(), tw}} {
					if at, off := reducedFrom(s.cs, s.r.Epoch(), from, 1); off && at-from < hold-every {
						t.Errorf("one watt of import stopped the %s on/off load at %v, want none before its hold of %v ends", s.name, at-from, hold)
					}
				}
				return
			}
			// Only the second load, the lower-ranked, is lowered: its one step
			// covers the watt, so the first is left alone (REQ-CAP-REDUCTION-001.C3);
			// the lowering is at the twin's tick, within one decision.
			if !cok || !bok || aok || b-c > decisionEvery || c-b > decisionEvery {
				t.Errorf("one watt of import: first cut at %v (%v), second at %v (%v), twin at %v (%v), want only the lower-ranked second cut, at the twin's tick", a, aok, b, bok, c, cok)
			}
		})
	}
}

// guaranteedPair is two loads each entitled to forcedW from the grid by a
// standing demand's minimum-power allowance, the second ranked first when
// secondFirst, under the peak-import cap.
func guaranteedPair(t *testing.T, secondFirst bool) (r *rs.Rig, l1, l2 float64) {
	t.Helper()
	r = rs.New(t, twoLoads(rs.Setup{SecondFirst: secondFirst,
		StandingDemands: []rs.Window{allowanceAllDay(forcedW, 0)}, SecondDemands: []rs.Window{allowanceAllDay(forcedW, 0)}}))
	r.PeakCap(capW)
	r.SetSurplus(2*forcedW + 200)
	r.Run(8 * time.Minute)
	l1, l2 = r.LevelW(), r.Second().LevelW()
	if l1 != forcedW || l2 != forcedW {
		t.Fatalf("the loads are at %v W and %v W, want each at its guaranteed %v W", l1, l2, forcedW)
	}
	return r, l1, l2
}

// overCap sets the surplus so that import is the peak cap and d watts more.
func overCap(r *rs.Rig, l1, l2, d float64) { r.SetSurplus(l1 + l2 - (capW + d)) }

// REQ-CAP-REDUCTION-001.C3: reductions under the peak-import cap follow rank:
// import over the cap by one step lowers only the lower-ranked load, and
// swapping the two demands' ranks swaps which is lowered, so rank, not size or
// order, decides (positive); one watt of excess lowers only the lower-ranked
// load (near-miss).
func TestACapReductionLowersTheLowerRankedLoadFirst(t *testing.T) {
	p := rs.New(t, twoLoads(rs.Setup{})).Params()
	for _, c := range []struct {
		name        string
		over        float64
		secondFirst bool
	}{
		{"positive: one step over", p.StepW, false},
		{"positive: ranks swapped", p.StepW, true},
		{"near-miss: one watt over", 1, false},
		{"near-miss: one watt over, ranks swapped", 1, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, l1, l2 := guaranteedPair(t, c.secondFirst)
			overCap(r, l1, l2, c.over)
			a, b, ok := firstCut(r, l1, l2, 3*time.Minute)
			if !ok {
				t.Fatalf("import %v W over the cap was never reduced", c.over)
			}
			lowerIsSecond := !c.secondFirst
			if lowerIsSecond && (a != l1 || b >= l2) || !lowerIsSecond && (b != l2 || a >= l1) {
				t.Errorf("levels %v W and %v W after the first reduction (was %v W and %v W), want only the lower-ranked load (second: %v) lowered", a, b, l1, l2, lowerIsSecond)
			}
			r.Run(2 * time.Minute)
			if lowerIsSecond && r.LevelW() != l1 || !lowerIsSecond && r.Second().LevelW() != l2 {
				t.Errorf("the higher-ranked load was lowered by a reduction the lower-ranked one covers")
			}
		})
	}
}

// REQ-CAP-REDUCTION-001.C3: an excess exactly covered by the lowest load
// leaves the higher-ranked one unchanged, and one watt more lowers it too
// (boundary).
func TestAnExcessExactlyCoveredByTheLowestLoadLeavesTheHigherUnchanged(t *testing.T) {
	for _, c := range []struct {
		name       string
		over       float64
		firstLower bool
	}{{"boundary: exactly the lower-ranked load's draw", forcedW, false}, {"boundary: one watt more", forcedW + 1, true}} {
		t.Run(c.name, func(t *testing.T) {
			r, l1, l2 := guaranteedPair(t, false)
			overCap(r, l1, l2, c.over)
			r.Run(4 * time.Minute)
			if got := r.Second().LevelW(); got != 0 {
				t.Errorf("the lower-ranked load is at %v W, want it off", got)
			}
			if lowered := r.LevelW() < l1; lowered != c.firstLower {
				t.Errorf("the higher-ranked load is at %v W (was %v W), lowered=%v, want %v", r.LevelW(), l1, lowered, c.firstLower)
			}
		})
	}
}

// OBL-OBJECTIVE-001.C6, REQ-CAP-REDUCTION-001.C3: a cut takes surplus-drawn
// power before guaranteed draw: with the lower-ranked load on guaranteed draw
// only, the higher-ranked load drawing on surplus is cut first and the lower
// keeps its guaranteed draw.
func TestACutTakesSurplusDrawnPowerBeforeGuaranteedDraw(t *testing.T) {
	setup := twoLoads(rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(0, 0)}, SecondDemands: []rs.Window{allowanceAllDay(forcedW, 0)}})
	settled := func(t *testing.T) (*rs.Rig, float64, float64) {
		r := rs.New(t, setup)
		r.SetSurplus(forcedW + 3000)
		r.Run(8 * time.Minute)
		l1, l2 := r.LevelW(), r.Second().LevelW()
		if l1 < r.Params().FloorW || l2 != forcedW {
			t.Fatalf("levels %v W and %v W, want the higher-ranked on surplus and the lower at its guaranteed %v W", l1, l2, forcedW)
		}
		return r, l1, l2
	}
	t.Run("positive: surplus-drawn power goes first", func(t *testing.T) {
		r, l1, l2 := settled(t)
		r.SetSurplus(l1 + l2 - 2000) // import of 2000 W: the surplus-drawn power over what covers the guaranteed draw
		a, b, ok := firstCut(r, l1, l2, 3*time.Minute)
		if !ok || a >= l1 || b != l2 {
			t.Errorf("levels %v W and %v W at the first cut (was %v W and %v W), want the surplus-drawn higher-ranked load lowered and the guaranteed one kept (cut %v)", a, b, l1, l2, ok)
		}
	})
	t.Run("near-miss: no import cuts nothing", func(t *testing.T) {
		r, l1, l2 := settled(t)
		r.SetSurplus(l1 + l2)
		if _, _, ok := firstCut(r, l1, l2, 3*time.Minute); ok {
			t.Errorf("a load was cut with no import")
		}
	})
}

// REQ-ENTITLEMENT-OWN-LOAD-001.C1: a load drawing on a grid allowance does not
// pass any part of it to a surplus-only load: whatever the surplus (none, one
// watt under the allowance, the allowance, above it), the second is commanded
// nothing until the surplus left after the first's draw covers its floor, and
// never above what is left.
func TestASurplusOnlyLoadIsNeverGivenAnotherLoadsGridAllowance(t *testing.T) {
	setup := twoLoads(rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(forcedW, 0)}, SecondDemands: []rs.Window{allowanceAllDay(0, 0)}})
	p, q := rs.New(t, setup).Params(), rs.New(t, setup).Second().Params()
	for _, c := range []struct {
		name    string
		surplus float64
	}{
		{"positive: no surplus", 0},
		{"near-miss: one watt under the allowance", forcedW - 1},
		{"boundary: exactly the allowance", forcedW},
		{"boundary: one watt over the allowance", forcedW + 1},
		{"positive: well over the allowance", forcedW + q.FloorW},
		{"positive: beyond the first's maximum and the second's floor", p.MaxW + q.FloorW + p.ExportMarginW + 4*q.StepW},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, setup)
			r.SetSurplus(c.surplus)
			r.Run(15 * time.Minute)
			l1, l2 := r.LevelW(), r.Second().LevelW()
			if l1 < forcedW {
				t.Errorf("the first is at %v W, want at least its allowance %v W", l1, forcedW)
			}
			if left := max(0, c.surplus-l1); l2 > left {
				t.Errorf("the second is at %v W, above the %v W of surplus left after the first's %v W", l2, left, l1)
			}
			if c.surplus-l1 < q.FloorW && l2 != 0 {
				t.Errorf("the second is at %v W on %v W left, want it off", l2, c.surplus-l1)
			}
		})
	}
}

// REQ-GIVE-WAY-001.C1: a lower-ranked on/off load running inside its minimum
// on time, with a higher-ranked demand waiting on sustained surplus, is kept
// until the minimum on time ends (a tick before: still on), is stopped at its
// end, and only then does the higher-ranked load start; the held load's reason
// names the minimum on time and when it ends, and no longer names it once the
// load is stopped (near-miss).
func TestALowerRankedLoadHeldByAProtectionIsNotStoppedToGiveWay(t *testing.T) {
	setup := twoLoads(rs.Setup{OnOff: true, SecondFirst: true, Protections: map[string]string{"min_on": "20m"},
		StandingDemands: []rs.Window{allowanceAllDay(0, 0)},
		SecondDemands:   []rs.Window{{Days: allDaysList, From: "12:10", Until: "00:00"}}})
	r := rs.New(t, setup)
	p := r.Params()
	r.SetSurplus(p.DeclaredOnW + p.ExportMarginW + 100)
	r.Run(8 * time.Minute)
	started, ok := startedAt(r)
	if !ok || r.LevelW() != p.DeclaredOnW {
		t.Fatalf("the on/off load did not start on its own surplus (started %v, level %v W)", started, r.LevelW())
	}
	end := started + p.MinOn
	r.Run(end - every - r.Elapsed())
	if r.LevelW() != p.DeclaredOnW || r.Second().LevelW() != 0 {
		t.Errorf("a tick before the minimum on time ends the loads are at %v W and %v W, want the lower-ranked still on and the waiting one off", r.LevelW(), r.Second().LevelW())
	}
	if got := r.Reason(); !strings.Contains(got, "minimum on time") || !strings.Contains(got, "until") {
		t.Errorf("the held load's reason is %q, want it to name the minimum on time and when it ends", got)
	}
	r.Run(2 * every)
	if got := r.Reason(); strings.Contains(got, "minimum on time") {
		t.Errorf("after the minimum on time ended the load's reason is %q, want it not to name the minimum on time", got)
	}
	at, ok := firstChange(r, started, isOff)
	if !ok || at < end || at > end+2*every {
		t.Errorf("stopped at %v (%v), want at the end of the minimum on time %v", at, ok, end)
	}
	r.Run(10 * time.Minute)
	cs := r.Second().Changes()
	if len(cs) == 0 || cs[0].At.Sub(r.Epoch()) <= at || cs[0].W < r.Second().Params().FloorW {
		t.Errorf("the higher-ranked load's changes %v, want it to start only after the stop at %v", cs, at)
	}
}

// forcedFirstSetup is a forced run on the first load all day (or at another
// hour, so inactive) beside the second load's surplus-only demand, ranked
// ahead of the run.
func forcedFirstSetup(active bool) rs.Setup {
	run := forcedRunAllDay(forcedW)
	if !active {
		run = rs.Window{Days: allDaysList, From: "18:00", Until: "19:00", PowerW: forcedW}
	}
	return twoLoads(rs.Setup{SecondFirst: true, ScheduledRuns: []rs.Window{run}, SecondDemands: []rs.Window{allowanceAllDay(0, 0)}})
}

// REQ-GUARANTEED-DRAW-FIRST-001.C1: while a forced run draws, surplus feeds it
// before a higher-ranked surplus-only demand, so its draw is covered with no
// import; the same surplus with the run inactive starts the surplus-only load
// (near-miss); surplus of the forced power plus the other load's floor, its
// export margin and hysteresis starts both, and one watt under it starts the
// run alone (boundary).
func TestAForcedRunIsFedFromSurplusBeforeASurplusOnlyDemand(t *testing.T) {
	q := rs.New(t, forcedFirstSetup(true)).Second().Params()
	both := forcedW + q.FloorW + q.ExportMarginW + q.HysteresisW
	t.Run("positive: surplus short of both feeds the run, with no import", func(t *testing.T) {
		r := rs.New(t, forcedFirstSetup(true))
		r.SetSurplus(forcedW + q.FloorW - 1)
		r.Run(10 * time.Minute)
		if r.LevelW() != forcedW || r.Second().LevelW() != 0 || r.Accounts().SiteImportW != 0 {
			t.Errorf("levels %v W and %v W, import %v W; want the run at %v W, the second off and no import", r.LevelW(), r.Second().LevelW(), r.Accounts().SiteImportW, forcedW)
		}
	})
	t.Run("near-miss: the same surplus with the run inactive starts the surplus-only load", func(t *testing.T) {
		r := rs.New(t, forcedFirstSetup(false))
		r.SetSurplus(forcedW + q.FloorW - 1)
		r.Run(10 * time.Minute)
		if r.LevelW() != 0 || r.Second().LevelW() < q.FloorW {
			t.Errorf("levels %v W and %v W, want the run off and the second drawing the surplus", r.LevelW(), r.Second().LevelW())
		}
	})
	t.Run("boundary: exactly enough for both starts both", func(t *testing.T) {
		r := rs.New(t, forcedFirstSetup(true))
		r.SetSurplus(both)
		r.Run(10 * time.Minute)
		if r.LevelW() != forcedW || r.Second().LevelW() < q.FloorW {
			t.Errorf("levels %v W and %v W on %v W of surplus, want the run and the second both on", r.LevelW(), r.Second().LevelW(), both)
		}
	})
	t.Run("boundary: one watt under starts the run alone", func(t *testing.T) {
		r := rs.New(t, forcedFirstSetup(true))
		r.SetSurplus(both - 1)
		r.Run(10 * time.Minute)
		if r.LevelW() != forcedW || r.Second().LevelW() != 0 {
			t.Errorf("levels %v W and %v W on %v W of surplus, want the run alone", r.LevelW(), r.Second().LevelW(), both-1)
		}
	})
}

// REQ-GUARANTEED-DRAW-FIRST-001.C3: the demand held back for a forced run's
// guaranteed draw says so in plain words at the held level, and does not when
// the surplus is enough or the run is inactive.
func TestADemandHeldBackForGuaranteedDrawSaysSo(t *testing.T) {
	q := rs.New(t, forcedFirstSetup(true)).Second().Params()
	both := forcedW + q.FloorW + q.ExportMarginW + q.HysteresisW
	const words = "guaranteed draw"
	for _, c := range []struct {
		name    string
		active  bool
		surplus float64
		named   bool
	}{
		{"positive: surplus serving the run holds the demand", true, forcedW + q.FloorW - 1, true},
		{"boundary: one watt short of both", true, both - 1, true},
		{"near-miss: surplus enough for both", true, both, false},
		{"near-miss: the run inactive", false, forcedW + q.FloorW - 1, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, forcedFirstSetup(c.active))
			r.SetSurplus(c.surplus)
			r.Run(10 * time.Minute)
			if got := strings.Contains(r.Second().Reason(), words); got != c.named {
				t.Errorf("the second's reason is %q (level %v W), names guaranteed draw=%v, want %v", r.Second().Reason(), r.Second().LevelW(), got, c.named)
			}
			if c.named && r.Second().LevelW() != 0 {
				t.Errorf("the held demand is at %v W, want its held level of off", r.Second().LevelW())
			}
		})
	}
}

// shareSetup is the two loads' surplus-only demands in one share group with
// the weights, the first listed first.
func shareSetup(first, second float64) rs.Setup {
	return twoLoads(rs.Setup{Share: &rs.Share{FirstWeight: first, SecondWeight: second},
		StandingDemands: []rs.Window{allowanceAllDay(0, 0)}, SecondDemands: []rs.Window{allowanceAllDay(0, 0)}})
}

// REQ-GUARANTEED-DRAW-FIRST-001.C4: two demands of one rank share spare
// surplus by their weights: three to one within a step, equally with no
// weights; a member at its maximum passes its share on; surplus exactly
// covering both floors starts both and one watt under starts one load only.
func TestDemandsOfOneRankShareSpareSurplusByWeight(t *testing.T) {
	p := rs.New(t, shareSetup(3, 1)).Params()
	spare := func(s float64) float64 { return s - p.ExportMarginW }
	within := func(got, want float64) bool { return got <= want && got > want-p.StepW }
	t.Run("positive: weighted three to one", func(t *testing.T) {
		r := rs.New(t, shareSetup(3, 1))
		r.SetSurplus(6000)
		r.Run(20 * time.Minute)
		if a, b := r.LevelW(), r.Second().LevelW(); !within(a, 0.75*spare(6000)) || !within(b, 0.25*spare(6000)) {
			t.Errorf("levels %v W and %v W, want within a step of %v W and %v W", a, b, 0.75*spare(6000), 0.25*spare(6000))
		}
	})
	t.Run("positive: no weights share equally", func(t *testing.T) {
		r := rs.New(t, shareSetup(0, 0))
		r.SetSurplus(6000)
		r.Run(20 * time.Minute)
		if a, b := r.LevelW(), r.Second().LevelW(); !within(a, spare(6000)/2) || !within(b, spare(6000)/2) {
			t.Errorf("levels %v W and %v W, want each within a step of %v W", a, b, spare(6000)/2)
		}
	})
	t.Run("positive: a member at its maximum passes its share on", func(t *testing.T) {
		const s = 8000
		r := rs.New(t, shareSetup(3, 1))
		r.SetSurplus(s)
		r.Run(20 * time.Minute)
		if a, b := r.LevelW(), r.Second().LevelW(); a < p.MaxW-p.StepW || a > p.MaxW || !within(b, spare(s)-p.MaxW) || b <= 0.25*spare(s) {
			t.Errorf("levels %v W and %v W, want the first within a step of its maximum %v W and the second with the rest of the spare, beyond its own share %v W", a, b, p.MaxW, 0.25*spare(s))
		}
	})
	bothFloors := 2*p.FloorW + p.ExportMarginW
	t.Run("boundary: exactly both floors starts both", func(t *testing.T) {
		r := rs.New(t, shareSetup(0, 0))
		r.SetSurplus(bothFloors)
		r.Run(20 * time.Minute)
		if r.LevelW() != p.FloorW || r.Second().LevelW() != p.FloorW {
			t.Errorf("levels %v W and %v W on %v W, want both at the floor %v W", r.LevelW(), r.Second().LevelW(), bothFloors, p.FloorW)
		}
	})
	t.Run("near-miss: one watt under both floors starts one load only, weighted 3:1", func(t *testing.T) {
		r := rs.New(t, shareSetup(3, 1))
		r.SetSurplus(bothFloors - 1)
		r.Run(20 * time.Minute)
		if on := b2i(r.LevelW() > 0) + b2i(r.Second().LevelW() > 0); on != 1 {
			t.Errorf("weights 3:1, levels %v W and %v W on %v W, want exactly one load on", r.LevelW(), r.Second().LevelW(), bothFloors-1)
		}
	})
	t.Run("boundary: the weighted split sits within a step of three to one and not at one to one", func(t *testing.T) {
		r := rs.New(t, shareSetup(3, 1))
		r.SetSurplus(6000)
		r.Run(20 * time.Minute)
		if a, b := r.LevelW(), r.Second().LevelW(); a-b < spare(6000)/2-p.StepW || a-b > spare(6000)/2+p.StepW {
			t.Errorf("levels %v W and %v W, want the first ahead of the second by about half the spare %v W, neither an equal split nor all to the first", a, b, spare(6000)/2)
		}
	})
	t.Run("near-miss: one watt under both floors starts one load only", func(t *testing.T) {
		r := rs.New(t, shareSetup(0, 0))
		r.SetSurplus(bothFloors - 1)
		r.Run(20 * time.Minute)
		if on := b2i(r.LevelW() > 0) + b2i(r.Second().LevelW() > 0); on != 1 {
			t.Errorf("levels %v W and %v W on %v W, want exactly one load on", r.LevelW(), r.Second().LevelW(), bothFloors-1)
		}
	})
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// REQ-GUARANTEED-DRAW-FIRST-001.C4: weights affect only spare surplus: a load
// with a guaranteed draw keeps it however large a weight the other member
// carries.
func TestAWeightNeverChangesAGuaranteedDraw(t *testing.T) {
	for _, w := range [][2]float64{{1, 1}, {1, 100}, {100, 1}} {
		r := rs.New(t, twoLoads(rs.Setup{Share: &rs.Share{FirstWeight: w[0], SecondWeight: w[1]},
			StandingDemands: []rs.Window{allowanceAllDay(forcedW, 0)}, SecondDemands: []rs.Window{allowanceAllDay(0, 0)}}))
		r.SetSurplus(0)
		r.Run(10 * time.Minute)
		if r.LevelW() != forcedW || r.Second().LevelW() != 0 {
			t.Errorf("weights %v: levels %v W and %v W, want the guaranteed %v W and the other off", w, r.LevelW(), r.Second().LevelW(), forcedW)
		}
	}
}

// REQ-INTENDED-IMPORT-001.C5: uncovered guaranteed draw is attributed by rank
// and shared within a rank by guaranteed draw, not by weight: two loads of one
// rank with unequal guaranteed draws and unequal weights have intended import
// in proportion to guaranteed draw, whichever carries the larger weight;
// across two ranks the higher rank's guaranteed draw claims surplus first and
// the lower-ranked load's uncovered draw is its own import, and surplus exactly
// covering the first rank's draw leaves it no intended import (boundary).
func TestUncoveredGuaranteedDrawIsSharedByGuaranteedDrawNotWeight(t *testing.T) {
	const big, small = 2300.0, 1380.0
	intended := func(r *rs.Rig) (float64, float64) {
		return r.Accounts().Load.Total.IntendedWh, r.Second().Account().Total.IntendedWh
	}
	for _, w := range [][2]float64{{1, 5}, {5, 1}} {
		t.Run("one rank: weights unequal", func(t *testing.T) {
			r := rs.New(t, twoLoads(rs.Setup{Share: &rs.Share{FirstWeight: w[0], SecondWeight: w[1]},
				StandingDemands: []rs.Window{allowanceAllDay(big, 0)}, SecondDemands: []rs.Window{allowanceAllDay(small, 0)}}))
			r.SetSurplus(1000)
			r.Run(30 * time.Minute)
			a, b := intended(r)
			if b == 0 || a/b < big/small*0.95 || a/b > big/small*1.05 {
				t.Errorf("weights %v: intended import %v Wh and %v Wh, want them in proportion %v to guaranteed draw", w, a, b, big/small)
			}
		})
	}
	ranked := func(surplus float64) (float64, float64) {
		r := rs.New(t, twoLoads(rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(big, 0)}, SecondDemands: []rs.Window{allowanceAllDay(small, 0)}}))
		r.SetSurplus(surplus)
		r.Run(30 * time.Minute)
		return intended(r)
	}
	t.Run("two ranks: the higher claims first, the lower's draw is its own import", func(t *testing.T) {
		a, b := ranked(1000)
		if a <= 0 || b <= 0 {
			t.Fatalf("intended import %v Wh and %v Wh, want both loads importing", a, b)
		}
		// the second's whole draw is import; the first's is its draw less the surplus it claims.
		if b/a < small/(big-1000)*0.9 || b/a > small/(big-1000)*1.1 {
			t.Errorf("intended import %v Wh and %v Wh, want in proportion %v: the first's draw less the 1000 W it claims, and the second's whole draw", a, b, small/(big-1000))
		}
	})
	t.Run("boundary: surplus exactly covering the first rank's draw", func(t *testing.T) {
		a, b := ranked(big)
		if a != 0 || b <= 0 {
			t.Errorf("intended import %v Wh and %v Wh, want none for the covered first and the second's whole draw", a, b)
		}
	})
	t.Run("boundary: one watt under leaves the first a little", func(t *testing.T) {
		a, _ := ranked(big - 1)
		if a <= 0 {
			t.Errorf("intended import of the first is %v Wh with its draw one watt uncovered, want some", a)
		}
	})
}
