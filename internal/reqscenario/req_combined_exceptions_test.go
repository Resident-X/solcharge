package reqscenario_test

import (
	"slices"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// The combined checks' exceptions each excuse only what the node they cite
// covers, judged on what the run measured
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME). Each case is a run
// written out by hand that an exception wider than its node would pass.

// written is a run of n seconds of two 1380 to 4600 W loads, each sample as at
// gives it.
func written(n int, c combo, at func(k int, s *rs.Sample, a, b *rs.LoadSample)) *trace {
	p := rs.Params{FloorW: 1380, MaxW: 4600, StepW: 115, ToleranceW: 200, HeadroomW: 500, ExportMarginW: 100,
		FloorHoldTime: 10 * time.Minute, FloorHoldImportWh: 10000, UnderdrawTime: time.Minute, StartTime: time.Minute}
	tr := &trace{c: c, p: [2]rs.Params{p, p}, siteLimitW: 20000}
	for k := range n {
		s := rs.Sample{At: time.Duration(k) * time.Second, GridFresh: true, Loads: make([]rs.LoadSample, 2)}
		for i := range s.Loads {
			s.Loads[i].MeterFresh, s.Loads[i].Available = true, true
		}
		at(k, &s, &s.Loads[0], &s.Loads[1])
		tr.s = append(tr.s, s)
	}
	return tr
}

func runs(l *rs.LoadSample, level, draw float64) { l.LevelW, l.DrawW = level, draw }

func judged(t *testing.T, id string, tr *trace) []string {
	t.Helper()
	var bad []string
	for _, ch := range checks() {
		if ch.id == id {
			bad = append(bad, ch.judge(tr).bad...)
		}
	}
	return bad
}

// REQ-FLOOR-HOLD-BOUND-001.C2: no load's draw excuses an endless hold.
func TestNoOtherLoadExcusesAHoldPastItsBounds(t *testing.T) {
	for _, x := range []struct {
		name    string
		pairing string
		surplus float64
		grid    float64    // zero for what the draws and the surplus give
		other   [2]float64 // level and draw of the other load
		past    bool
	}{
		{"an ignorer drawing more than the import", "P1", 0, 2380, [2]float64{0, 3000}, true},
		{"two of one rank on sun for only one", "P4", 1390, 0, [2]float64{1380, 1380}, true},
		{"positive: sun for both of one rank", "P4", 2760, 0, [2]float64{1380, 1380}, false},
		{"near-miss: sun for the one, the other off", "P4", 1390, 0, [2]float64{0, 0}, false},
		{"a lower-ranked load's floor gives way to it", "P1", 1390, 0, [2]float64{1380, 1380}, false},
		{"one watt short of the floor with it", "P1", 1279, 0, [2]float64{1380, 1380}, true},
		{"an equal's spare gives way to it", "P4", 2760, 0, [2]float64{2000, 2000}, false},
	} {
		t.Run(x.name, func(t *testing.T) {
			tr := written(900, combo{pairing: x.pairing}, func(_ int, s *rs.Sample, a, b *rs.LoadSample) {
				runs(a, 1380, 1380)
				runs(b, x.other[0], x.other[1])
				s.SurplusW = x.surplus
				s.GridNowW = a.DrawW + b.DrawW - x.surplus
				if x.grid != 0 {
					s.GridNowW = x.grid
				}
			})
			if got := tr.heldPastBound(899, 0); got != x.past {
				t.Errorf("held past its bounds %v, want %v", got, x.past)
			}
		})
	}
	t.Run("boundary: a stale meter stops no clock", func(t *testing.T) {
		tr := written(900, combo{pairing: "P1"}, func(k int, s *rs.Sample, a, _ *rs.LoadSample) {
			runs(a, 1380, 1380)
			a.MeterFresh = k%300 != 0
			s.GridNowW = 1380
		})
		if !tr.heldPastBound(899, 0) {
			t.Error("a meter silent now and then restarts the hold's time")
		}
	})
}

// REQ-IMPORT-CUT-001.C3: a guaranteed draw is cut only for what the
// surplus-drawn cut does not cover.
func TestAScheduledDrawIsCutOnlyForWhatIsLeft(t *testing.T) {
	for _, x := range []struct {
		name          string
		first, second float64 // what each load gives
		surplus       float64
		twice         bool
	}{
		{"it covers the excess, and the forced run is cut too", 2300, 2300, 4600, true},
		{"nothing of the forced run is needed at all", 2300, 2300, 0, true},
		{"positive: the forced run gives what is left", 100, 400, 4600, false},
	} {
		t.Run(x.name, func(t *testing.T) {
			tr := written(2, combo{pairing: "P1"}, func(k int, s *rs.Sample, a, b *rs.LoadSample) {
				b.ForcedHeld = true
				runs(a, 4600, 4600)
				runs(b, 4600, 4600)
				if k == 1 {
					runs(a, 4600-x.first, 4600-x.first)
					runs(b, 4600-x.second, 4600-x.second)
					a.Binding, b.Binding = "import-cut", "import-cut"
					s.GridW, s.GridNowW, s.SurplusW = 500, -4000, x.surplus
				}
			})
			tr.c.forcedOn = 1
			if got := len(tr.cutTwice().bad) > 0; got != x.twice {
				t.Errorf("cut twice %v, want %v: %v", got, x.twice, tr.cutTwice().bad)
			}
		})
	}
}

// REQ-RAISE-UNDER-CAP-001.C2: a load drawing on its own is still started, and
// only a link established again commands its floor with no start.
func TestAStartIsJudgedWhateverTheLoadWasDrawing(t *testing.T) {
	for _, x := range []struct {
		name, binding string
		bad           bool
	}{
		{"standby draw", "", true},
		{"positive: taken over on a link established again", "lost-link", false},
	} {
		t.Run(x.name, func(t *testing.T) {
			tr := written(2, combo{pairing: "P1"}, func(k int, s *rs.Sample, a, _ *rs.LoadSample) {
				s.CapW, s.GridW = 2000, 1900
				a.DrawW = 1300
				if k == 1 {
					runs(a, 1380, 1380)
					a.Binding = x.binding
				}
			})
			if got := len(judged(t, "REQ-RAISE-UNDER-CAP-001.C2", tr)) > 0; got != x.bad {
				t.Errorf("failed %v, want %v", got, x.bad)
			}
		})
	}
}

// REQ-GUARANTEED-DRAW-FIRST-001.C3: "no demand" is no reason to wait while the
// demand is unmet.
func TestNoDemandExcusesOnlyADemandThatWasMet(t *testing.T) {
	for _, x := range []struct {
		name      string
		delivered float64
		bad       bool
	}{
		{"an unmet deadline", 100, true},
		{"positive: its target reached", 1000, false},
	} {
		t.Run(x.name, func(t *testing.T) {
			tr := written(600, combo{pairing: "P1"}, func(_ int, s *rs.Sample, a, b *rs.LoadSample) {
				b.ForcedHeld = true
				runs(b, 4600, 4600)
				a.Binding, a.HasTarget, a.TargetWh, a.DeliveredWh = "no-demand", true, 1000, x.delivered
				s.SurplusW, s.GridNowW = 2000, 2600
			})
			tr.c.deadlineOn = 0
			if got := len(judged(t, "REQ-GUARANTEED-DRAW-FIRST-001.C3", tr)) > 0; got != x.bad {
				t.Errorf("failed %v, want %v", got, x.bad)
			}
		})
	}
}

// OBL-OBJECTIVE-001.C6: a guaranteed draw takes the surplus first, whatever
// the rank of the load drawing past its command beside it.
func TestTheSurplusLeftBesideAGuaranteedDrawIsNotCountedTwice(t *testing.T) {
	tr := written(600, combo{pairing: "P1"}, func(_ int, s *rs.Sample, a, b *rs.LoadSample) {
		b.ForcedHeld = true
		runs(a, 2300, 3000)
		runs(b, 2000, 2000)
		s.SurplusW, s.GridNowW = 2300, 2700
	})
	if bad := judged(t, "OBL-OBJECTIVE-001.C6", tr); len(bad) == 0 {
		t.Error("passed a load held above its floor on the surplus the forced run takes")
	}
}

// REQ-UNCOMMANDED-DRAW-001.C2: what an under-drawing load frees is judged only
// once it has drawn less throughout.
func TestFreedWaitsForAnUnderDrawThatLasted(t *testing.T) {
	for _, x := range []struct {
		name  string
		since int // the second the under-draw began
		ok    bool
	}{
		{"positive: throughout", 0, true},
		{"near-miss: only of late", 280, false},
	} {
		t.Run(x.name, func(t *testing.T) {
			tr := written(300, combo{pairing: "P1"}, func(k int, s *rs.Sample, a, b *rs.LoadSample) {
				runs(a, 2300, 2300)
				if k >= x.since {
					a.DrawW = 1000
				}
				s.SurplusW = 9000
			})
			tr.c.eventOn = 0
			if _, ok := tr.freed(299); ok != x.ok {
				t.Errorf("judged %v, want %v", ok, x.ok)
			}
		})
	}
}

// REQ-GIVE-WAY-001.C1: a site limit excuses a stop inside a protection only
// where the other load's surplus-drawn power does not cover the excess.
func TestALimitExcusesAProtectedStopOnlyForWhatTheOtherCannotGive(t *testing.T) {
	for _, x := range []struct {
		name   string
		gridW  float64
		forced bool
		bad    bool
	}{
		{"positive: the other covers the excess", 4000, false, true},
		{"near-miss: it covers exactly", 2000 + 4600, false, true},
		{"one watt more than it has", 2000 + 4602, false, false},
		{"a forced run could give way", 4000, true, true},
		{"one watt more than a forced run has", 2000 + 4602, true, false},
	} {
		t.Run(x.name, func(t *testing.T) {
			// The on/off load has just started, then is stopped.
			tr := written(3, combo{pairing: "P2"}, func(k int, s *rs.Sample, a, b *rs.LoadSample) {
				s.GridW = x.gridW
				a.ForcedHeld = x.forced
				runs(a, 4600, 4600)
				switch k {
				case 1:
					runs(b, 2000, 2000)
				case 2:
					runs(b, 0, 0)
					b.Binding = "import-cap"
				}
			})
			tr.importLimit = 2000
			tr.p[1].MinOn = time.Hour
			if got := len(judged(t, "REQ-GIVE-WAY-001.C1", tr)) > 0; got != x.bad {
				t.Errorf("failed %v, want %v", got, x.bad)
			}
		})
	}
}

// OBL-OBJECTIVE-001.C7: the hard limit lowers an entitled draw on a stale site
// reading only by what is over it.
func TestTheHardLimitExcusesOnlyWhatIsOverIt(t *testing.T) {
	for _, x := range []struct {
		name string
		to   float64
		bad  bool
	}{
		{"positive: by what is over", 3600, false},
		{"stopped for a little over", 0, true},
	} {
		t.Run(x.name, func(t *testing.T) {
			tr := written(2, combo{pairing: "P1"}, func(k int, s *rs.Sample, a, b *rs.LoadSample) {
				s.GridFresh = false
				a.ForcedHeld = true
				runs(a, 4600, 4600)
				runs(b, 4600, 4600)
				if k == 1 {
					runs(a, x.to, x.to)
				}
			})
			tr.c.forcedOn, tr.siteLimitW = 0, 8200
			tr.p[0].CountedPerW, tr.p[1].CountedPerW = 1, 1
			if got := len(judged(t, "OBL-OBJECTIVE-001.C7", tr)) > 0; got != x.bad {
				t.Errorf("failed %v, want %v", got, x.bad)
			}
		})
	}
}

// REQ-FLOOR-HOLD-BOUND-001.C2, REQ-ENTITLEMENT-OWN-LOAD-001.C1: a silent meter
// excuses neither an endless hold nor an offer no surplus can carry.
func TestASilentMeterExcusesOnlyWhatItHides(t *testing.T) {
	for _, x := range []struct {
		name           string
		n              int
		silent         int // the load whose meter is silent
		level, surplus float64
		bad            bool
	}{
		{"its own meter, held past the time", 900, 0, 1380, 0, true},
		{"near-miss: within the time", 500, 0, 1380, 0, false},
		{"the other's meter, offered above the surplus", 300, 1, 3000, 2000, true},
	} {
		t.Run(x.name, func(t *testing.T) {
			tr := written(x.n, combo{pairing: "P1"}, func(_ int, s *rs.Sample, a, b *rs.LoadSample) {
				b.ForcedHeld = true
				runs(a, x.level, x.level)
				runs(b, 4600, 4600)
				s.Loads[x.silent].MeterFresh = false
				s.SurplusW, s.GridNowW = x.surplus, a.DrawW+b.DrawW-x.surplus
			})
			if got := tr.entitled().bad; (len(got) > 0) != x.bad {
				t.Errorf("failed %v, want %v", got, x.bad)
			}
		})
	}
}

// OBL-OBJECTIVE-001.C7: two entitled draws share the hard limit's excess.
func TestTheHardLimitsExcessIsTakenOnceBetweenTwoEntitledDraws(t *testing.T) {
	for _, x := range []struct {
		name string
		a, b float64 // what each gives of 1000 W over
		bad  bool
	}{
		{"positive: shared", 500, 500, false},
		{"each takes the whole", 1000, 1000, true},
	} {
		t.Run(x.name, func(t *testing.T) {
			tr := written(2, combo{pairing: "P1"}, func(k int, s *rs.Sample, a, b *rs.LoadSample) {
				s.GridFresh = false
				a.ForcedHeld, b.Urgent = true, true
				runs(a, 4600, 4600)
				runs(b, 4600, 4600)
				if k == 1 {
					runs(a, 4600-x.a, 4600-x.a)
					runs(b, 4600-x.b, 4600-x.b)
				}
			})
			tr.siteLimitW = 8200
			tr.p[0].CountedPerW, tr.p[1].CountedPerW = 1, 1
			if got := judged(t, "OBL-OBJECTIVE-001.C7", tr); (len(got) > 0) != x.bad {
				t.Errorf("failed %v, want %v", got, x.bad)
			}
		})
	}
}

// REQ-IMPORT-CUT-001.C3: an on/off load that goes off excuses the export of
// its draw only beyond what was still owed.
func TestAnOnOffLoadsStopExcusesOnlyWhatItDrewBeyondWhatWasOwed(t *testing.T) {
	for _, x := range []struct {
		name            string
		given, exported float64 // what the continuous load gives, and what is exported after
		bad             bool
	}{
		{"positive: 400 W owed of its 2000 W", 100, 1700, false},
		{"more than it drew beyond what was owed", 100, 2000, true},
		{"nothing owed: it had no cause to go", 2300, 1700, true},
	} {
		t.Run(x.name, func(t *testing.T) {
			tr := written(100, combo{pairing: "P2"}, func(k int, s *rs.Sample, a, b *rs.LoadSample) {
				s.SurplusW = 9000
				if k < 40 {
					runs(a, 4600, 4600)
					runs(b, 2000, 2000)
					return
				}
				runs(a, 4600-x.given, 4600-x.given)
				if k == 40 {
					a.Binding, s.GridW = "import-cut", 500
				}
				if k >= 65 {
					s.GridNowW = -x.exported
				}
			})
			if got := judged(t, "REQ-IMPORT-CUT-001.C3", tr); (len(got) > 0) != x.bad {
				t.Errorf("failed %v, want %v", got, x.bad)
			}
		})
	}
}

// REQ-START-SUSTAINED-001.C3: a stop with the other load off is a turn taken
// only where surplus carries the load stopped.
func TestAStopSurplusCannotCarryIsNoTurn(t *testing.T) {
	for _, x := range []struct {
		name    string
		surplus float64
		bad     bool
	}{{"boundary: exactly the floor", 1380, true}, {"boundary: one watt under", 1379, false}} {
		tr := written(700, combo{pairing: "P4"}, func(k int, s *rs.Sample, a, _ *rs.LoadSample) {
			s.SurplusW = x.surplus
			if k < 600 {
				runs(a, 1380, 1380)
			}
		})
		if got := len(judged(t, "REQ-START-SUSTAINED-001.C3", tr)) > 0; got != x.bad {
			t.Errorf("%s: judged a departure %v, want %v", x.name, got, x.bad)
		}
	}
}

// REQ-IMPORT-CONSERVATION-001.C1: beside the measured loads' share of the
// import, a silent load's latest draw is booked whole, as the system books it;
// the clause holds "with fresh measurements", which a silent load has not.
func TestASilentLoadsLatestDrawIsAttributedAsImport(t *testing.T) {
	for _, x := range []struct {
		name          string
		grid, bookedW float64
		bad           bool
	}{
		{"positive: the import and the latest draw", 500, 2500, false},
		{"positive: exporting, the latest draw alone", -500, 2000, false},
		{"more than both", 500, 2800, true},
		{"the latest draw left out", 500, 500, true},
	} {
		t.Run(x.name, func(t *testing.T) {
			tr := written(181, combo{pairing: "P1"}, func(k int, s *rs.Sample, a, b *rs.LoadSample) {
				s.GridNowW = x.grid
				runs(a, 2000, 2000)
				runs(b, 1000, 1000)
				a.MeterFresh, a.MeterW = false, 2000
				a.IntendedWh = x.bookedW * float64(k) / 3600
			})
			if got := judged(t, "REQ-IMPORT-CONSERVATION-001.C1", tr); (len(got) > 0) != x.bad {
				t.Errorf("failed %v, want %v", got, x.bad)
			}
		})
	}
}

// REQ-INTENDED-IMPORT-001.C5: no node states how a silent load's draw is
// classed while the site is measured, so the check claims nothing of it.
func TestASilentLoadsIntendedImportIsNotJudged(t *testing.T) {
	for _, x := range []struct {
		name   string
		booked float64 // the silent load's intended import
		bad    bool
	}{{"positive: its latest draw", 1380, false}, {"its whole power", 4600, false}} {
		t.Run(x.name, func(t *testing.T) {
			tr := written(181, combo{pairing: "P1"}, func(k int, s *rs.Sample, a, b *rs.LoadSample) {
				s.SurplusW, s.GridNowW = 1500, 1500
				a.ForcedHeld, b.ForcedHeld = true, true
				runs(a, 1380, 1380)
				runs(b, 2000, 2000)
				a.MeterFresh, a.MeterW = false, 1380
				a.IntendedWh = x.booked * float64(k) / 3600
				b.IntendedWh = 1500 * float64(k) / 3600
			})
			if got := judged(t, "REQ-INTENDED-IMPORT-001.C5", tr); (len(got) > 0) != x.bad {
				t.Errorf("failed %v, want %v", got, x.bad)
			}
		})
	}
}

// DEC-PREDECESSOR-DIVERGENCES, unmeasured-load-floor-or-off: a silent meter
// holds its load at most at its floor, and nothing above it.
func TestASilentMeterHoldsItsLoadOnlyUpToTheFloor(t *testing.T) {
	for _, x := range []struct {
		name  string
		level float64
		held  bool
	}{{"positive: off", 0, true}, {"boundary: at the floor", 1380, true}, {"boundary: past the floor", 1380 + tolW + 1, false}} {
		tr := written(1, combo{pairing: "P1"}, func(_ int, _ *rs.Sample, a, _ *rs.LoadSample) {
			runs(a, x.level, x.level)
			a.MeterFresh = false
		})
		if got := tr.heldByItsMeter(0, 0); got != x.held {
			t.Errorf("%s: held %v, want %v", x.name, got, x.held)
		}
	}
}

// REQ-LIMITED-FORCED-RUN-001.C1, the same decision: a silent load is never
// started.
func TestASilentLoadsForcedRunNeedNotStart(t *testing.T) {
	for _, fresh := range []bool{true, false} {
		tr := written(900, combo{pairing: "P1"}, func(_ int, s *rs.Sample, a, _ *rs.LoadSample) {
			a.ForcedHeld, a.MeterFresh = true, fresh
		})
		if got := judged(t, "REQ-LIMITED-FORCED-RUN-001.C1", tr); (len(got) > 0) != fresh {
			t.Errorf("meter fresh %v: failed %v", fresh, got)
		}
	}
}

// REQ-LOST-LOAD-001.C2, .C4: past its fail-safe time a lost load is counted at
// its fail-safe draw, whatever it drew.
func TestALostLoadPastItsFailSafeTimeIsCountedAtItsFailSafeDraw(t *testing.T) {
	for _, x := range []struct {
		name     string
		failSafe time.Duration
		bad      bool
	}{{"positive: past it", time.Millisecond, false}, {"within it", time.Hour, true}} {
		t.Run(x.name, func(t *testing.T) {
			tr := written(900, combo{pairing: "P1"}, func(_ int, _ *rs.Sample, a, b *rs.LoadSample) {
				runs(a, 0, 2000)
				a.Lost = true
				runs(b, 4370, 4370)
			})
			tr.siteLimitW = 5000
			tr.p[0].CountedPerW, tr.p[1].CountedPerW = 1, 1
			tr.p[0].FailSafeTime = x.failSafe
			got := judged(t, "REQ-LOST-LOAD-001.C4", tr)
			if x.bad != (len(got) > 0) {
				t.Errorf("failed %v, want %v", got, x.bad)
			}
		})
	}
}

// A combination is not produced where its run lacks a condition it is named
// for (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY).
func TestARunLackingANamedConditionIsReported(t *testing.T) {
	d := combo{set: "D", pairing: "P2", limit: "H", demand: "D1", forcedOn: -1, deadlineOn: -1}
	e1 := combo{set: "E", pairing: "P1", demand: "D2", event: "E1-cap", forcedOn: 0, deadlineOn: -1}
	// run is 100 samples at surplus w, its last at last.
	run := func(c combo, w, last, capW, siteW, importW float64) *trace {
		tr := written(100, c, func(k int, s *rs.Sample, _, _ *rs.LoadSample) {
			s.SurplusW, s.CapW = w, capW
			if k == 99 {
				s.SurplusW = last
			}
		})
		tr.siteLimitW, tr.importLimit = siteW, importW
		return tr
	}
	for _, x := range []struct {
		name string
		tr   *trace
		want []string
	}{
		{"positive: set D short and steady", run(d, 6000, 6000, 0, 4370, 0), nil},
		{"near-miss: one watt short", run(d, 6599, 6599, 0, 4370, 0), nil},
		{"boundary: surplus the loads' sum", run(d, 6600, 6600, 0, 4370, 0), []string{"surplus below the two loads' sum"}},
		{"surplus that moves", run(d, 6000, 5000, 0, 4370, 0), []string{"a steady house load"}},
		{"no hard limit to speak of", run(d, 6000, 6000, 0, 6600, 0), []string{"a site hard limit below the two loads' sum"}},
		{"positive: a cap below the import limit", run(e1, -500, -500, 2000, 13800, 5000), nil},
		{"boundary: a cap at the import limit", run(e1, -500, -500, 5000, 13800, 5000), []string{"a cap below the import limit with a house load"}},
		{"a cap with no house load", run(e1, 0, 0, 2000, 13800, 5000), []string{"a cap below the import limit with a house load"}},
	} {
		t.Run(x.name, func(t *testing.T) {
			if got := x.tr.missing(); !slices.Equal(got, x.want) {
				t.Errorf("missing %q, want %q", got, x.want)
			}
		})
	}
}

// REQ-DEADLINE-OUTCOME-001.C1: the record is judged against what was delivered
// by the deadline.
func TestADeadlinesRecordIsJudgedByItsDelivery(t *testing.T) {
	const due = 90 * time.Minute
	met := func(at time.Duration) rs.OutcomeSample {
		return rs.OutcomeSample{Deadline: due, Met: true, Reached: true, ReachedAt: at}
	}
	missed := func(short float64) rs.OutcomeSample { return rs.OutcomeSample{Deadline: due, ShortfallWh: short} }
	for _, x := range []struct {
		name      string
		last      int // the last second the occurrence is seen
		delivered float64
		record    rs.OutcomeSample
		bad       bool
	}{
		{"positive: met early, a register step before", 100, 990, met(101 * time.Second), false},
		{"boundary: met at the deadline", 5400, 1000, met(due), false},
		{"met recorded as missed by 1 Wh", 100, 990, missed(1), true},
		{"met at another time", 100, 990, met(20 * time.Minute), true},
		{"positive: missed by what was left", 5400, 700, missed(300), false},
		{"near-miss: a register step short at the deadline", 5400, 990, missed(10), false},
		{"missed recorded as met", 5400, 990, met(due), true},
		{"boundary: a shortfall out by the register's step", 5400, 700, missed(312), false},
		{"boundary: out by more", 5400, 700, missed(313), true},
		{"recorded as stopped", 5400, 700, rs.OutcomeSample{Deadline: due, Stopped: true, ShortfallWh: 300}, true},
	} {
		t.Run(x.name, func(t *testing.T) {
			tr := written(5401, combo{pairing: "P1"}, func(k int, s *rs.Sample, a, _ *rs.LoadSample) {
				s.At += time.Second
				if k < x.last {
					a.HasTarget, a.Deadline, a.TargetWh, a.DeliveredWh = true, due, 1000, x.delivered
				}
				if k == 5400 {
					a.Outcomes = []rs.OutcomeSample{x.record}
				}
			})
			if got := tr.outcome().bad; (len(got) > 0) != x.bad {
				t.Errorf("failed %v, want %v", got, x.bad)
			}
		})
	}
}
