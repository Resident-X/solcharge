package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

const noProgress = "no-progress"

// npSetup is a load that reports its progress in percent, on a time short enough
// to walk but read from the configuration like any other.
func npSetup() rs.Setup {
	return rs.Setup{ProgressUnit: "percent", Tuning: map[string]string{"no_progress_time": "20m"}}
}

// npRig is a rig whose load has run on plentiful surplus until it draws, and
// whose progress is not yet reported.
func npRig(t *testing.T, s rs.Setup) *rs.Rig {
	t.Helper()
	r := rs.New(t, s)
	r.SetSurplus(3000)
	r.Run(15 * time.Minute)
	if r.DrawW() == 0 {
		t.Fatal("the load is not drawing on surplus")
	}
	return r
}

// decisionGap is the spacing of the loop's decisions.
func decisionGap(r *rs.Rig) time.Duration {
	ds := r.Decisions()
	return ds[len(ds)-1].At.Sub(ds[len(ds)-2].At)
}

// runFor advances the rig by d, a decision's spacing at a time.
func runFor(r *rs.Rig, d time.Duration) {
	step := decisionGap(r)
	for end := r.Elapsed() + d; r.Elapsed() < end; {
		r.Run(min(step, end-r.Elapsed()))
	}
}

// REQ-NO-PROGRESS-001.C1: a load that draws as commanded and whose reported
// progress passed commissioning is alerted as making no progress when the
// progress has not advanced for the configured time, at that time and not
// before. Positive and boundary: the alert is shown at the configured time from
// the first decision with a fresh reading, not a decision before and within a
// decision after. Near-miss: progress advancing one decision before that time
// gives no alert then, and the alert comes the configured time after the
// advance; and it clears once the progress advances.
func TestAStillCommissionedProgressIsAlertedAtTheConfiguredTimeAndNotBefore(t *testing.T) {
	t.Run("positive and boundary: exactly at the configured time, not one decision before", func(t *testing.T) {
		r := npRig(t, npSetup())
		T := r.Params().NoProgressTime
		r.ReportProgress(40)
		reported := r.Elapsed()
		runFor(r, T+4*decisionGap(r))
		first, want := firstDecisionAfter(r, reported), time.Duration(0)
		for _, d := range r.Decisions() {
			if at := d.At.Sub(r.Epoch()); at >= first+T {
				want = at
				break
			}
		}
		at, ok := r.AlertShown(noProgress, 0)
		if !ok {
			t.Fatalf("a load drawing as commanded whose progress stood still was never alerted")
		}
		if at != want {
			t.Errorf("alerted at %v, want exactly the configured time %v after the first decision with the reading at %v, which is %v", at, T, first, want)
		}
	})
	t.Run("near-miss: progress advancing a decision before the time gives no alert then", func(t *testing.T) {
		r := npRig(t, npSetup())
		gap, T := decisionGap(r), r.Params().NoProgressTime
		r.ReportProgress(40)
		from := r.Elapsed()
		runFor(r, T-2*gap)
		r.ReportProgress(41)
		advanced := r.Elapsed()
		runFor(r, T-gap)
		if at, ok := r.AlertShown(noProgress, 0); ok {
			t.Fatalf("alerted at %v though the progress advanced at %v, inside the configured time %v from %v", at, advanced, T, from)
		}
		runFor(r, 3*gap)
		at, ok := r.AlertShown(noProgress, 0)
		if !ok || at < advanced+T {
			t.Errorf("alerted at %v (%v), want one only the configured time %v after the advance at %v", at, ok, T, advanced)
		}
	})
	t.Run("the alert clears once the progress advances", func(t *testing.T) {
		r := npRig(t, npSetup())
		gap, T := decisionGap(r), r.Params().NoProgressTime
		r.ReportProgress(40)
		runFor(r, T+3*gap)
		if _, ok := r.AlertShown(noProgress, r.Elapsed()-gap); !ok {
			t.Fatal("no alert to clear")
		}
		r.ReportProgress(41)
		runFor(r, 2*gap)
		if at, ok := r.AlertShown(noProgress, r.Elapsed()-gap); ok {
			t.Errorf("the alert still shows at %v after the progress advanced", at)
		}
	})
}

// REQ-NO-PROGRESS-001.C2: no alert is raised for a load that reports no
// progress, one whose progress did not pass commissioning, or one not drawing as
// commanded, each with its progress still for at least twice the configured
// time; the same load drawing as commanded with commissioned progress is alerted.
func TestNoProgressIsNotAlertedWithoutTrustedProgressOrDrawing(t *testing.T) {
	t.Parallel()
	still := func(t *testing.T, s rs.Setup, prep func(r *rs.Rig)) *rs.Rig {
		t.Helper()
		r := npRig(t, s)
		if s.ProgressUnit != "" {
			r.ReportProgress(40)
		}
		if prep != nil {
			prep(r)
		}
		runFor(r, 2*r.Params().NoProgressTime+time.Minute)
		return r
	}
	t.Run("positive control: commissioned progress, drawing as commanded", func(t *testing.T) {
		if _, ok := still(t, npSetup(), nil).AlertShown(noProgress, 0); !ok {
			t.Error("not alerted")
		}
	})
	t.Run("a load with no progress input", func(t *testing.T) {
		s := npSetup()
		s.ProgressUnit = ""
		if at, ok := still(t, s, nil).AlertShown(noProgress, 0); ok {
			t.Errorf("alerted at %v", at)
		}
	})
	t.Run("a load whose progress never passed commissioning, or whose check was skipped", func(t *testing.T) {
		if at, ok := still(t, npSetup(), func(r *rs.Rig) { r.CommissionProgress(false) }).AlertShown(noProgress, 0); ok {
			t.Errorf("alerted at %v", at)
		}
	})
	t.Run("a satisfied load at zero draw", func(t *testing.T) {
		r := still(t, npSetup(), func(r *rs.Rig) { r.Satisfy(true) })
		if r.DrawW() != 0 {
			t.Fatalf("the satisfied load draws %v W", r.DrawW())
		}
		if at, ok := r.AlertShown(noProgress, 0); ok {
			t.Errorf("alerted at %v", at)
		}
	})
	t.Run("a load not commanded to draw", func(t *testing.T) {
		if at, ok := still(t, npSetup(), func(r *rs.Rig) { r.SetSurplus(0) }).AlertShown(noProgress, 0); ok {
			t.Errorf("alerted at %v", at)
		}
	})
	t.Run("a stale reading is no progress", func(t *testing.T) {
		if at, ok := still(t, npSetup(), func(r *rs.Rig) { r.StaleProgress() }).AlertShown(noProgress, 0); ok {
			t.Errorf("alerted at %v", at)
		}
	})
	t.Run("a spell broken by the load not drawing restarts the time", func(t *testing.T) {
		r := npRig(t, npSetup())
		gap, T := decisionGap(r), r.Params().NoProgressTime
		r.ReportProgress(40)
		runFor(r, T-2*gap)
		r.Satisfy(true)
		runFor(r, 3*gap)
		r.Satisfy(false)
		var back time.Duration
		for r.Elapsed() < 30*time.Minute+T {
			runFor(r, gap)
			if r.DrawW() > 0 {
				back = r.Elapsed()
				break
			}
		}
		if back == 0 {
			t.Fatal("the load never drew again")
		}
		runFor(r, T+4*gap)
		if at, ok := r.AlertShown(noProgress, 0); !ok || at < back+T-gap {
			t.Errorf("alerted at %v (%v), want only the configured time %v after the load drew again at %v", at, ok, T, back)
		}
	})
}

// firstDecisionAfter is the time of the first decision after the rig's elapsed
// time at, the first to hold what was reported then.
func firstDecisionAfter(r *rs.Rig, at time.Duration) time.Duration {
	for _, d := range r.Decisions() {
		if t := d.At.Sub(r.Epoch()); t > at {
			return t
		}
	}
	return 0
}
