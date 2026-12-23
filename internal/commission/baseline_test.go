package commission_test

import (
	"context"
	"math"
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
// across a site measurement (consecutive reports more than a step apart, here a
// load suspended on the check's first wait and flipped once after each new
// report, so that no baseline can be taken and no command is sent), the check
// ends as not ready naming that the reported draw did not settle, with the load
// at no more than its floor.
func TestBaselineThatNeverSteadiesEndsNotReady(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger; runs in the daily full run and on demand")
	}
	r := newRig(t, tuned()...)
	r.sleep(30 * time.Second)
	rec, _ := runNeverSteadies(t, r)
	f := finding(t, rec, commission.KindNotReady)
	if want := "did not settle"; !contains(f.Message, want) {
		t.Errorf("the finding does not say the reported draw did not settle: %s", f.Message)
	}
	if got := r.cp.LimitA(); got > floorA {
		t.Errorf("the charge point is left with a limit of %v A, want no more than the floor", got)
	}
}

// runNeverSteadies runs a check on a load that is suspended on the check's
// first wait and flipped once after each new report, and requires from the
// charger's records that no baseline could be taken: no two consecutive
// reports, from the last one before the check, are within a step of each other,
// and no command reaches the charger after the check begins. It returns the
// check's record and when its first wait began.
func runNeverSteadies(t *testing.T, r *rig) (commission.Record, time.Time) {
	t.Helper()
	reports, commands := len(r.cp.Metered()), len(commandsAt(t, r.cp))
	var start time.Time
	seen, suspended := 0, false
	flip := func() {
		suspended = !suspended
		r.cp.Suspend(suspended)
		r.settle()
	}
	rec := r.check(context.Background(), func(d time.Duration) {
		r.settle()
		if start.IsZero() {
			start, seen = r.clk.Now(), len(r.cp.Metered())
			flip()
		}
		r.sleep(d)
		if n := len(r.cp.Metered()); n > seen {
			seen = n
			flip()
		}
	})
	if start.IsZero() {
		t.Fatal("the check never waited")
	}
	m := r.cp.Metered()
	if reports == 0 || len(m) <= reports {
		t.Fatalf("want reports before and during the check, got %d before and %d in all", reports, len(m))
	}
	// One step of the example's load, a resolution of 0.5 A.
	const stepW = 0.5 * volts
	for i := reports; i < len(m); i++ {
		if diff := math.Abs(m[i].PowerW - m[i-1].PowerW); diff <= stepW {
			t.Errorf("the reports at %s and %s differ by %v W, no more than a step of %v W, so a baseline could be taken", m[i-1].At, m[i].At, diff, stepW)
			break
		}
	}
	if n := len(commandsAt(t, r.cp)); n != commands {
		t.Errorf("the charger received %d commands after the check began, want none: a step was taken", n-commands)
	}
	return rec, start
}

// REQ-COMMISSIONING-CHECK-001.C7: the wait for a baseline is bounded at the
// site measurement's maximum age plus two report intervals from its start: a
// load that never steadies ends the check as not ready after longer than that
// bound, and by no more than one poll, since a wait still running at the bound
// goes on. The example's site measurement is fresh for 60 s and the charger
// reports every 7 s. The load never steadies from the check's first wait, so
// the first baseline wait, which starts there, is the one that fails.
func TestBaselineWaitIsBoundedAtMaxAgeAndTwoReportIntervals(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger; runs in the daily full run and on demand")
	}
	const maxAge, report, poll = 60 * time.Second, 7 * time.Second, time.Second
	const bound = maxAge + 2*report
	r := newRig(t, tuned("report_interval: 7s")...)
	r.sleep(30 * time.Second)
	rec, start := runNeverSteadies(t, r)
	f := finding(t, rec, commission.KindNotReady)
	if !contains(f.Message, "did not settle") {
		t.Fatalf("the check did not end for the draw not settling: %s", f.Message)
	}
	if got := r.clk.Now().Sub(start); got <= bound || got > bound+poll {
		t.Errorf("the baseline wait ended after %s, want longer than the bound of %s and at most %s", got, bound, bound+poll)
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
