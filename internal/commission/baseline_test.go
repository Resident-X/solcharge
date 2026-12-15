package commission_test

import (
	"context"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
)

// REQ-COMMISSIONING-CHECK-001.C7: a load that starts drawing just after its
// latest report, while the site's grid measurement already includes the draw,
// is not read as idle: the baseline waits for reports bracketing the grid
// measurement to agree, and the step passes with no mismatch. The report
// interval is 7 s and the site meter's 5 s, and each case begins the check at
// another phase of them, with the load resumed on the check's first wait.
func TestBaselineIsNotTakenWhileTheLoadStartsDrawingAfterItsLatestReport(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger; runs in the daily full run and on demand")
	}
	for _, phase := range []time.Duration{0, 2 * time.Second, 4 * time.Second, 6 * time.Second} {
		t.Run(phase.String(), func(t *testing.T) {
			r := newRig(t, tuned()...)
			r.cp.Suspend(true)
			r.sleep(30*time.Second + phase)
			resumed := false
			rec := r.check(context.Background(), func(d time.Duration) {
				r.settle()
				if !resumed {
					resumed = true
					r.cp.Suspend(false)
					r.settle()
				}
				r.sleep(d)
			})
			if !resumed {
				t.Fatal("the check never waited, so the load was never resumed inside it")
			}
			for _, f := range rec.Findings {
				if f.Kind == commission.KindSiteDisagrees {
					t.Errorf("the load's draw that began after its latest report was read as idle: %s", f.Message)
				}
			}
			if !rec.Passed {
				t.Fatalf("the check did not pass: %v\n%+v", kinds(rec), rec.Findings)
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C7: when the load's reported draw never steadies
// across a site measurement (reports more than a step apart, here a load that
// is resumed and suspended again with every wait), the check ends as not ready
// naming that the reported draw did not settle, with the load at no more than
// its floor.
func TestBaselineThatNeverSteadiesEndsNotReady(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger; runs in the daily full run and on demand")
	}
	r := newRig(t, tuned()...)
	r.sleep(30 * time.Second)
	on := false
	rec := r.check(context.Background(), func(d time.Duration) {
		r.settle()
		on = !on
		r.cp.Suspend(on)
		r.settle()
		r.sleep(d)
	})
	f := finding(t, rec, commission.KindNotReady)
	if want := "did not settle"; !contains(f.Message, want) {
		t.Errorf("the finding does not say the reported draw did not settle: %s", f.Message)
	}
	if got := r.cp.LimitA(); got > floorA {
		t.Errorf("the charge point is left with a limit of %v A, want no more than the floor", got)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
