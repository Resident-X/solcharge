package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// REQ-NO-PROGRESS-001.C2: a load that is not drawing as commanded is never
// alerted as making no progress, each way it may fail to draw as commanded on
// its own: not responding to its commands, stopped by itself, a stale draw, held
// by a commissioning check, lost, or drawing nothing under a command. Each
// case has its commissioned progress still for twice the configured time; the
// positive control, the same load drawing as commanded, is alerted.
func TestNoProgressIsNotAlertedForALoadNotDrawingAsCommanded(t *testing.T) {
	t.Parallel()
	stillFor := func(t *testing.T, prep func(r *rs.Rig)) *rs.Rig {
		t.Helper()
		r := npRig(t, npSetup())
		r.ReportProgress(40)
		if prep != nil {
			prep(r)
		}
		runFor(r, 2*r.Params().NoProgressTime+time.Minute)
		return r
	}
	quiet := func(t *testing.T, r *rs.Rig) {
		t.Helper()
		if at, ok := r.AlertShown(noProgress, 0); ok {
			t.Errorf("alerted at %v", at)
		}
	}
	t.Run("positive control: drawing as commanded", func(t *testing.T) {
		if _, ok := stillFor(t, nil).AlertShown(noProgress, 0); !ok {
			t.Error("not alerted")
		}
	})
	t.Run("stopped by itself and staying away: no draw under a command above zero, not responding", func(t *testing.T) {
		r := stillFor(t, func(r *rs.Rig) { r.Refuse(true); r.StopByItself() })
		if r.DrawW() != 0 || r.LevelW() == 0 {
			t.Fatalf("the load draws %v W under a command of %v W, want none under a command above zero", r.DrawW(), r.LevelW())
		}
		quiet(t, r)
	})
	t.Run("a stale draw", func(t *testing.T) {
		quiet(t, stillFor(t, func(r *rs.Rig) { r.SilenceLoadMeter() }))
	})
	t.Run("held by a commissioning check", func(t *testing.T) {
		r := stillFor(t, func(r *rs.Rig) { r.Claim().Command(3000) })
		if r.DrawW() == 0 {
			t.Fatal("the held load does not draw")
		}
		quiet(t, r)
	})
	t.Run("lost", func(t *testing.T) {
		quiet(t, stillFor(t, func(r *rs.Rig) { r.LoseLink(true) }))
	})
}

// REQ-NO-PROGRESS-001.C1: a progress reading that differs from the last is the
// progress having changed. Positive: a new spell reading lower than the last,
// then rising, is a load advancing and is never alerted. A fall restarts the
// time and leaves an alert already raised as it is; only a rise clears it.
func TestAFallingProgressRestartsTheTimeAndOnlyARiseClearsTheAlert(t *testing.T) {
	t.Parallel()
	t.Run("a lower reading then rising is advancing, not stuck", func(t *testing.T) {
		r := npRig(t, npSetup())
		gap, T := decisionGap(r), r.Params().NoProgressTime
		r.ReportProgress(80)
		runFor(r, T/2)
		r.ReportProgress(20)
		for v := 21.0; v <= 70; v++ {
			runFor(r, T/10)
			r.ReportProgress(v)
		}
		runFor(r, 3*gap)
		if at, ok := r.AlertShown(noProgress, 0); ok {
			t.Errorf("a load whose progress rose from 20 to 70 was alerted at %v", at)
		}
	})
	t.Run("a fall restarts the time", func(t *testing.T) {
		r := npRig(t, npSetup())
		gap, T := decisionGap(r), r.Params().NoProgressTime
		r.ReportProgress(80)
		runFor(r, T-2*gap)
		r.ReportProgress(20)
		fell := r.Elapsed()
		runFor(r, T-gap)
		if at, ok := r.AlertShown(noProgress, 0); ok {
			t.Fatalf("alerted at %v, inside the time after the fall at %v", at, fell)
		}
		runFor(r, 4*gap)
		if at, ok := r.AlertShown(noProgress, 0); !ok || at < fell+T {
			t.Errorf("alerted at %v (%v), want only the configured time after the fall at %v", at, ok, fell)
		}
	})
	t.Run("a fall leaves a raised alert, and a rise clears it", func(t *testing.T) {
		r := npRig(t, npSetup())
		gap, T := decisionGap(r), r.Params().NoProgressTime
		r.ReportProgress(80)
		runFor(r, T+3*gap)
		if _, ok := r.AlertShown(noProgress, r.Elapsed()-gap); !ok {
			t.Fatal("no alert raised")
		}
		r.ReportProgress(20)
		runFor(r, 5*gap)
		if _, ok := r.AlertShown(noProgress, r.Elapsed()-gap); !ok {
			t.Error("a falling reading cleared the alert")
		}
		r.ReportProgress(21)
		runFor(r, 2*gap)
		if at, ok := r.AlertShown(noProgress, r.Elapsed()-gap); ok {
			t.Errorf("the alert still shows at %v after the progress rose", at)
		}
	})
}

// REQ-NO-PROGRESS-001.C1, REQ-NO-PROGRESS-001.C2: the alert is judged from the
// commissioning record itself. A pass whose progress check ran and reached its
// target gives the alert; a pass where a limit held the sweep back, so the check
// was skipped, gives none, though the load draws as commanded with its
// progress still for twice the configured time.
func TestNoProgressAlertFollowsTheRealCommissioningRecord(t *testing.T) {
	still := func(t *testing.T, record string) *rs.Rig {
		t.Helper()
		s := npSetup()
		s.Commissioned = record
		r := npRig(t, s)
		r.ReportProgress(40)
		runFor(r, 2*r.Params().NoProgressTime+time.Minute)
		return r
	}
	t.Run("positive: the progress check reached its target", func(t *testing.T) {
		if _, ok := still(t, "reached").AlertShown(noProgress, 0); !ok {
			t.Error("a load with a trusted progress was not alerted")
		}
	})
	t.Run("near-miss: the progress check was skipped", func(t *testing.T) {
		r := still(t, "unreached")
		if r.DrawW() == 0 {
			t.Fatal("the load does not draw")
		}
		if at, ok := r.AlertShown(noProgress, 0); ok {
			t.Errorf("alerted at %v on a progress the pass skipped", at)
		}
	})
}
