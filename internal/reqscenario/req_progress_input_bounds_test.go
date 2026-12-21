package reqscenario_test

import (
	"math"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// freezeAt reports v as progress and stops refreshing it, so it is received at
// the rig's present time and ages from there.
func freezeAt(r *rs.Rig, v float64) {
	r.ReportProgress(v)
	r.StaleProgress()
}

// REQ-CHARGE-LEVEL-TARGET-001.C2: a reported level counts while it is fresh, by
// the load's reading freshness, and not at or past it. Positive: one decision
// inside the limit the level is used. Boundary: a reading exactly the limit old
// is stale and the estimate is used again. Near-miss: one decision past it is
// stale as well. The ages are counted from when the reading was received to
// each decision, as the program counts them.
func TestAReportedLevelIsFreshJustInsideTheLoadsFreshnessAndStaleAtIt(t *testing.T) {
	r := levelRig(t, "percent", nil)
	gap, limit := decisionGap(r), r.Params().LoadFreshness
	if limit%gap != 0 || limit < 3*gap {
		t.Fatalf("freshness %v is not a whole number of decisions (%v) of at least three", limit, gap)
	}
	const level = levelGoal - 1
	fromLevel := (level - levelStart) / (levelGoal - levelStart) * levelTargetWh
	if r.Progress().DeliveredWh >= fromLevel {
		t.Fatalf("the estimate %v Wh is not below the level's %v Wh, so the two cannot be told apart", r.Progress().DeliveredWh, fromLevel)
	}
	freezeAt(r, level)
	for age := gap; age <= limit+gap; age += gap {
		r.Run(gap)
		used := math.Abs(r.Progress().DeliveredWh-fromLevel) < 1e-6
		switch want := age < limit; {
		case age == limit-gap && !used:
			t.Errorf("at age %v, one decision inside the limit %v, the reported level is not used", age, limit)
		case age == limit && used:
			t.Errorf("at age %v, exactly the limit, the reported level is still used", age)
		case age == limit+gap && used:
			t.Errorf("at age %v, one decision past the limit %v, the reported level is still used", age, limit)
		case age < limit-gap && used != want:
			t.Errorf("at age %v, inside the limit, the level used is %v, want %v", age, used, want)
		}
	}
}

// REQ-NO-PROGRESS-001.C1: a progress reading counts while fresh, by the load's
// reading freshness. A reading that goes stale ends the spell, so a raised
// alert clears at the first decision at which it is exactly the limit old and
// not one decision before it.
func TestTheNoProgressAlertHoldsToJustInsideTheFreshnessAndClearsAtIt(t *testing.T) {
	r := npRig(t, npSetup())
	gap, T := decisionGap(r), r.Params().NoProgressTime
	limit := r.Params().LoadFreshness
	if limit%gap != 0 || limit < 3*gap {
		t.Fatalf("freshness %v is not a whole number of decisions (%v) of at least three", limit, gap)
	}
	r.ReportProgress(40)
	runFor(r, T+3*gap)
	if _, ok := r.AlertShown(noProgress, r.Elapsed()-gap); !ok {
		t.Fatal("no alert to age out")
	}
	freezeAt(r, 40)
	frozen := r.Elapsed()
	runFor(r, limit+2*gap)
	if at, ok := r.AlertShown(noProgress, frozen+limit-gap); !ok || at != frozen+limit-gap {
		t.Errorf("one decision inside the limit (%v after) the alert shows at %v (%v), want it shown", limit-gap, at, ok)
	}
	if at, ok := r.AlertShown(noProgress, frozen+limit); ok {
		t.Errorf("the alert still shows at %v, %v after the reading was received: at the limit it is stale and clears", at, at-frozen)
	}
}

// REQ-CHARGE-LEVEL-TARGET-001.C2: a percent progress counts as a level only from
// 0 to 100 inclusive; 100 and 0 are levels, just above 100 and just below 0 are
// no reading and the estimate is used, never lengthening a draw.
func TestAPercentLevelCountsOnlyFromZeroToOneHundredInclusive(t *testing.T) {
	r0 := levelRig(t, "percent", nil)
	estimate := r0.Progress().DeliveredWh
	if estimate <= 0 || estimate >= levelTargetWh {
		t.Fatalf("estimate %v Wh does not sit between a level at the start and at the goal", estimate)
	}
	for _, c := range []struct {
		name       string
		level      float64
		wantWh     float64
		wantRuns   bool
		fromLevel  bool
		isEstimate bool
	}{
		{"100 is the goal reached, ending the target", 100, 0, false, false, false},
		{"just above 100 is no reading", 100.1, 0, true, false, true},
		{"0 is the start", 0, 0, true, true, false},
		{"just below 0 is no reading, not delivered energy reset to nothing", -0.1, 0, true, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := levelRig(t, "percent", func(r *rs.Rig) { r.ReportProgress(c.level) })
			got := r.Progress().DeliveredWh
			if c.fromLevel && math.Abs(got-c.wantWh) > 1e-6 {
				t.Errorf("progress shows %v Wh delivered, want %v Wh from the level %v", got, c.wantWh, c.level)
			}
			if c.isEstimate && (got <= 0 || got >= levelTargetWh) {
				t.Errorf("progress shows %v Wh with level %v, want the estimate between 0 and %v Wh", got, c.level, levelTargetWh)
			}
			if runsOn(r) != c.wantRuns {
				t.Errorf("the load runs is %v with level %v, want %v", !c.wantRuns, c.level, c.wantRuns)
			}
		})
	}
}

// REQ-NO-PROGRESS-001.C1: the same range applies to the progress the alert
// reads: 0 and 100 are readings, so a load still at either is alerted; just
// outside is no reading, so none is. A progress in another unit has no range.
func TestTheNoProgressAlertReadsOnlyAPercentFromZeroToOneHundredInclusive(t *testing.T) {
	for _, c := range []struct {
		unit  string
		v     float64
		alert bool
	}{
		{"percent", 100, true}, {"percent", 100.1, false}, {"percent", 0, true}, {"percent", -0.1, false},
		{"kWh", 150, true}, {"kWh", -5, true},
	} {
		s := npSetup()
		s.ProgressUnit = c.unit
		r := npRig(t, s)
		r.ReportProgress(c.v)
		runFor(r, r.Params().NoProgressTime+4*decisionGap(r))
		if at, ok := r.AlertShown(noProgress, 0); ok != c.alert {
			t.Errorf("%s progress %v: alerted %v (at %v), want %v", c.unit, c.v, ok, at, c.alert)
		}
	}
}

// REQ-CHARGE-LEVEL-TARGET-001.C2: a reported level replaces the estimate only
// for a target stated as a level, judged against its start and goal. Boundary
// at the start: a level at the start, or below it, is none delivered and one
// just above it is the proportion; a level just short of the goal, however near,
// does not end the target. A target stated in energy keeps the estimate whatever
// level is reported.
func TestAReportedLevelJudgesALevelTargetFromItsStartToJustShortOfItsGoal(t *testing.T) {
	for _, c := range []struct {
		name  string
		level float64
		wantW float64
	}{
		{"at the start", levelStart, 0},
		{"below the start", levelStart - 0.5, 0},
		{"just above the start", levelStart + 0.6, 0.6 / (levelGoal - levelStart) * levelTargetWh},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := levelRig(t, "percent", func(r *rs.Rig) { r.ReportProgress(c.level) })
			if got := r.Progress().DeliveredWh; math.Abs(got-c.wantW) > 1e-6 {
				t.Errorf("progress shows %v Wh with level %v, want %v Wh", got, c.level, c.wantW)
			}
			if !runsOn(r) {
				t.Errorf("the target ended at level %v", c.level)
			}
		})
	}
	t.Run("the nearest level short of the goal does not end the target", func(t *testing.T) {
		r := levelRig(t, "percent", nil)
		r.ReportProgress(math.Nextafter(levelGoal, 0))
		if !runsOn(r) {
			t.Error("the target ended at a level short of the goal by the least amount")
		}
	})
	t.Run("a target stated in energy keeps the estimate whatever level is reported", func(t *testing.T) {
		r := rs.New(t, rs.Setup{ProgressUnit: "percent", Load: rs.LoadModel{EnergyMeter: true}})
		r.SetSurplus(3000)
		r.Run(time.Minute)
		if err := r.RequestTarget(levelTargetWh, time.Time{}); err != nil {
			t.Fatal(err)
		}
		r.ReportProgress(100)
		r.Run(20 * time.Minute)
		if !runsOn(r) {
			t.Error("a reported level ended a target stated in energy")
		}
	})
}

// REQ-NO-PROGRESS-001.C2: a load counts as drawing as commanded on a draw that
// is fresh, by the load's reading freshness: the alert holds one decision inside
// the limit and clears at the decision where the draw is exactly the limit old.
func TestTheNoProgressAlertClearsWhereTheDrawReachesTheFreshnessLimit(t *testing.T) {
	r := npRig(t, npSetup())
	gap, T := decisionGap(r), r.Params().NoProgressTime
	limit := r.Params().LoadFreshness
	r.ReportProgress(40)
	runFor(r, T+3*gap)
	if _, ok := r.AlertShown(noProgress, r.Elapsed()-gap); !ok {
		t.Fatal("no alert to age out")
	}
	r.SilenceLoadMeter()
	silenced := r.Elapsed()
	runFor(r, limit+3*gap)
	cleared := time.Duration(0)
	for at := silenced; at <= silenced+limit+3*gap; at += gap {
		if _, ok := r.AlertShown(noProgress, at); !ok {
			cleared = at
			break
		}
	}
	if cleared == 0 {
		t.Fatal("the alert never cleared on a silent draw")
	}
	if age := cleared - silenced; age < limit-gap || age > limit {
		t.Errorf("the alert cleared %v after the draw was last read, want within a decision of the freshness limit %v", age, limit)
	}
}

// REQ-NO-PROGRESS-001.C1: any change in the progress restarts the time, the
// smallest rise included.
func TestTheSmallestRiseInProgressRestartsTheNoProgressTime(t *testing.T) {
	r := npRig(t, npSetup())
	gap, T := decisionGap(r), r.Params().NoProgressTime
	r.ReportProgress(40)
	runFor(r, T-2*gap)
	r.ReportProgress(math.Nextafter(40, 41))
	advanced := r.Elapsed()
	runFor(r, T-gap)
	if at, ok := r.AlertShown(noProgress, 0); ok {
		t.Errorf("alerted at %v though the progress rose at %v, inside the time", at, advanced)
	}
}
