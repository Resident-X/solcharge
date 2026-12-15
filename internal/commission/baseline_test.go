package commission_test

import (
	"context"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/ocpp/ocppj"
	"github.com/Resident-X/solcharge/internal/simsite"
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

// REQ-COMMISSIONING-CHECK-001.C7: the wait for a baseline is bounded at the
// site measurement's maximum age plus two report intervals from its start: a
// load that never steadies ends the check as not ready no sooner than that
// bound less a report interval and no later than that bound plus one. The
// example's site measurement is fresh for 60 s and the charger reports every
// 7 s; the load is established before the check, so its first wait is the
// baseline's.
func TestBaselineWaitIsBoundedAtMaxAgeAndTwoReportIntervals(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger; runs in the daily full run and on demand")
	}
	const maxAge, report = 60 * time.Second, 7 * time.Second
	bound := maxAge + 2*report
	r := newRig(t, tuned("report_interval: 7s")...)
	r.sleep(30 * time.Second)
	var start time.Time
	on := false
	rec := r.check(context.Background(), func(d time.Duration) {
		if start.IsZero() {
			start = r.clk.Now()
		}
		r.settle()
		on = !on
		r.cp.Suspend(on)
		r.settle()
		r.sleep(d)
	})
	f := finding(t, rec, commission.KindNotReady)
	if !contains(f.Message, "did not settle") {
		t.Fatalf("the check did not end for the draw not settling: %s", f.Message)
	}
	if start.IsZero() {
		t.Fatal("the check never waited")
	}
	got := r.clk.Now().Sub(start)
	if got < bound-report {
		t.Errorf("the baseline wait ended after %s, before the bound of %s less a report interval", got, bound)
	}
	if got > bound+report {
		t.Errorf("the baseline wait ended after %s, after the bound of %s plus a report interval", got, bound)
	}
}

// vendorDraw makes the vehicle's limit moreA amps above the floor, as a
// profile of the charger's own cloud would.
func vendorDraw(r *rig, moreA float64) {
	r.cp.Install(1, ocppj.ChargingProfile{ChargingProfileID: 99, ChargingProfilePurpose: ocppj.TxDefaultProfile,
		ChargingProfileKind: ocppj.Relative, ChargingSchedule: ocppj.ChargingSchedule{ChargingRateUnit: "A",
			ChargingSchedulePeriod: []ocppj.ChargingSchedulePeriod{{Limit: floorA + moreA}}}})
}

// runUnsteady runs a check on a load whose reported draw alternates by moreA
// amps from one report to the next, for its first forty reports, so each pair
// of reports either side of a site measurement differs by that much while it
// lasts.
func runUnsteady(t *testing.T, moreA float64) (*rig, commission.Record) {
	r := newRig(t, tuned()...)
	r.sleep(30 * time.Second)
	seen, high := len(r.cp.Metered()), false
	rec := r.check(context.Background(), func(d time.Duration) {
		r.settle()
		for done := time.Duration(0); done < d; done += time.Second {
			if n := len(r.cp.Metered()); n > seen {
				seen, high = n, !high
				if n < 40 {
					vendorDraw(r, moreA*map[bool]float64{false: 0, true: 1}[high])
				}
			}
			r.sleep(time.Second)
		}
	})
	return r, rec
}

// REQ-COMMISSIONING-CHECK-001.C7: reports a hair over one step apart either
// side of every site measurement are not a steady draw: the check ends not
// ready naming that the reported draw did not settle, with the load at no more
// than its floor.
func TestBaselineWithReportsJustOverAStepApartEndsNotReady(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger; runs in the daily full run and on demand")
	}
	r, rec := runUnsteady(t, 0.51)
	f := finding(t, rec, commission.KindNotReady)
	if !contains(f.Message, "did not settle") {
		t.Errorf("the finding does not say the reported draw did not settle: %s", f.Message)
	}
	for _, x := range commandsAt(t, r.cp) {
		if x.a > floorA {
			t.Errorf("a command of %v A was sent, want none above the floor of %v A", x.a, floorA)
		}
	}
}

// REQ-COMMISSIONING-CHECK-001.C7: reports exactly one step apart either side
// of a site measurement agree, so the baseline is taken and the check does not
// end for the draw not settling.
func TestBaselineWithReportsExactlyAStepApartIsTaken(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger; runs in the daily full run and on demand")
	}
	_, rec := runUnsteady(t, 0.5)
	for _, f := range rec.Findings {
		if f.Kind == commission.KindNotReady && contains(f.Message, "did not settle") {
			t.Errorf("the baseline was refused with reports exactly a step apart: %s", f.Message)
		}
	}
	if len(rec.Steps) == 0 {
		t.Errorf("no step was taken: %v\n%+v", kinds(rec), rec.Findings)
	}
}

// REQ-COMMISSIONING-CHECK-001.C7: when no site measurement arrives to take the
// baseline from, the check ends without one, with the load at no more than its
// floor. The site measurement going stale ends the check as interrupted before
// the baseline's own bound is reached, so that is the ending observed.
func TestBaselineWithNoSiteMeasurementEndsWithTheLoadAtItsFloor(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger; runs in the daily full run and on demand")
	}
	r := newRig(t, tuned()...)
	r.sleep(30 * time.Second)
	silent := false
	rec := r.check(context.Background(), func(d time.Duration) {
		r.settle()
		if !silent {
			silent = true
			r.site.SetMeterFaults([]simsite.MeterFault{{Kind: simsite.FaultSilent, From: r.clk.Now(), To: r.clk.Now().Add(time.Hour)}})
		}
		r.sleep(d)
	})
	finding(t, rec, commission.KindInterrupted)
	if got := r.cp.LimitA(); got > floorA {
		t.Errorf("the charge point is left with a limit of %v A, want no more than the floor", got)
	}
}

// REQ-COMMISSIONING-CHECK-001.C7: a draw that stops steadying at a later step,
// with the load above its floor, ends the check not ready with the load back
// at no more than its floor.
func TestBaselineThatStopsSteadyingAtALaterStepEndsNotReady(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger; runs in the daily full run and on demand")
	}
	r := newRig(t, tuned()...)
	r.sleep(30 * time.Second)
	on, raised := false, false
	rec := r.check(context.Background(), func(d time.Duration) {
		r.settle()
		raised = raised || r.cp.LimitA() > floorA
		if raised {
			on = !on
			r.cp.Suspend(on)
			r.settle()
		}
		r.sleep(d)
	})
	if !raised {
		t.Fatal("the check never raised the load above its floor")
	}
	f := finding(t, rec, commission.KindNotReady)
	if !contains(f.Message, "did not settle") {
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
