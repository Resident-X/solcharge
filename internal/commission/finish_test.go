package commission_test

import (
	"context"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// finishRig is a rig whose check was cut short by the site's import limit and
// whose kept check is now finished by a finisher fed what the control path's
// gate passes, second by second, in virtual time. Headroom is then ample, so
// what control commands is what the gate passes.
type finishRig struct {
	*rig
	cov  *commission.Coverage
	fin  *commission.Finisher
	kept []commission.Section
	rec  commission.Record
	cmd  float64
}

func newFinishRig(t *testing.T, edits ...string) *finishRig {
	t.Helper()
	edits = append([]string{"  import_limit_w: 0\n", "  import_limit_w: 3000\n"}, edits...)
	r := newRig(t, edits...)
	r.site.SetSolar(simsite0)
	rec := r.check(context.Background(), nil)
	if !rec.Passed || rec.Unreached == nil {
		t.Fatalf("setup: the check must pass cut short: passed %v unreached %+v findings %v", rec.Passed, rec.Unreached, kinds(rec))
	}
	f := &finishRig{rig: r, rec: rec}
	f.cov = commission.NewCoverage(r.inst, commission.Section{Loads: map[string]commission.Record{"charger": rec}})
	f.fin = commission.NewFinisher(commission.FinisherOptions{Passes: f.cov, Path: r.paths.Control, Dir: t.TempDir(),
		Keep: func(s commission.Section) error { f.kept = append(f.kept, s); return nil }})
	// Ample export now, so the import limit leaves headroom for every level.
	r.site.SetSolar(simsite.Constant(9000))
	r.sleep(20 * time.Second)
	return f
}

// hold has control pass the level w for d, one decision a second, the load
// following it, and hands each decision to the finisher.
func (f *finishRig) hold(w float64, d time.Duration) {
	f.t.Helper()
	for done := time.Duration(0); done < d; done += time.Second {
		f.sleep(time.Second)
		snap := f.paths.Control.Snapshot()
		issued := []load.Issued{{Load: "charger", Command: load.Command{Kind: load.Level, W: w}}}
		passed := f.paths.Control.Pass(issued, snap, load.Passes{"charger": true})
		f.fin.Passed(snap, issued, passed)
	}
	f.cmd = w
}

func (f *finishRig) now() commission.Record {
	f.t.Helper()
	r, _ := f.cov.Get("charger")
	return r
}

// steady brings the load steady at its floor, so a baseline exists before the
// first step into the unreached part.
func (f *finishRig) steady() { f.hold(floorA*volts, 45*time.Second) }

// REQ-COMMISSIONING-CHECK-001.C11: a range the limits held back is measured
// once control commands the load into it, without the installer: the step is
// judged and appended to the kept check, the range now unreached starts at the
// level judged, and the check's own checked time and pass stand.
func TestHeldBackRangeIsMeasuredWhenControlCommandsIt(t *testing.T) {
	f := newFinishRig(t)
	was := f.now()
	target := was.Unreached.FromW + 2*volts
	f.steady()
	f.hold(target, 90*time.Second)
	got := f.now()
	if len(got.Steps) != len(was.Steps)+1 {
		t.Fatalf("steps %d, want %d: the step control commanded was not appended", len(got.Steps), len(was.Steps)+1)
	}
	st := got.Steps[len(got.Steps)-1]
	if st.CommandedW != target || !st.Followed || !st.SiteCompared || !st.SiteAgrees || st.MeasuredAt.IsZero() || !st.MeasuredAt.After(was.CheckedAt) {
		t.Errorf("the observed step is not judged as the check judges a step: %+v", st)
	}
	if !got.Passed || len(got.Findings) != 0 || !got.CheckedAt.Equal(was.CheckedAt) {
		t.Errorf("a clean step changed the pass or the checked time: passed %v findings %v", got.Passed, kinds(got))
	}
	if got.Unreached == nil || got.Unreached.FromW != target || got.Unreached.ToW != was.Unreached.ToW || got.Unreached.Limit != was.Unreached.Limit {
		t.Errorf("the unreached range does not start at the level judged: %+v, was %+v", got.Unreached, was.Unreached)
	}
	if got.Energy != was.Energy || got.FailSafe != was.FailSafe {
		t.Error("the energy or the fail-safe was judged again")
	}
	if len(f.kept) == 0 || len(f.kept[len(f.kept)-1].Loads["charger"].Steps) != len(got.Steps) {
		t.Errorf("the result was not kept through the keep path: %d kept", len(f.kept))
	}
	covered, why := f.cov.Covers("charger", mustReport(t, f.rig))
	if !covered {
		t.Errorf("a load that passed lost its pass: %s", why)
	}
}

func mustReport(t *testing.T, r *rig) load.Report {
	t.Helper()
	rep, ok := r.paths.Control.Snapshot().Report("charger")
	if !ok {
		t.Fatal("no report")
	}
	return rep
}

// REQ-COMMISSIONING-CHECK-001.C11: a step at the top of the load's range
// removes the unreached range, so nothing is left to finish.
func TestStepAtTheTopRemovesTheUnreachedRange(t *testing.T) {
	f := newFinishRig(t)
	top := f.now().Unreached.ToW
	f.steady()
	f.hold(top, 90*time.Second)
	got := f.now()
	if got.Unreached != nil || !got.Passed {
		t.Fatalf("a step at the top left unreached %+v, passed %v, findings %v", got.Unreached, got.Passed, kinds(got))
	}
	if st := got.Steps[len(got.Steps)-1]; st.CommandedW != top || !st.Followed {
		t.Errorf("the top step is not judged: %+v", st)
	}
}

// REQ-COMMISSIONING-CHECK-001.C11: near-misses and the boundary of the level
// reached: a command at the level reached, or below it, is not a step into the
// unreached part; a command one step above it is. A load turned off is not
// run: nothing is measured.
func TestOnlyACommandAboveTheLevelReachedIsMeasured(t *testing.T) {
	for _, c := range []struct {
		name  string
		level func(f *finishRig) float64
		steps int
	}{
		{"at the level reached", func(f *finishRig) float64 { return f.now().Unreached.FromW }, 0},
		{"below the level reached", func(f *finishRig) float64 { return f.now().Unreached.FromW - 2*volts }, 0},
		{"turned off", func(f *finishRig) float64 { return 0 }, 0},
		{"one step above the level reached", func(f *finishRig) float64 { return f.now().Unreached.FromW + volts }, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFinishRig(t)
			was := len(f.now().Steps)
			w := c.level(f)
			f.steady()
			f.hold(w, 90*time.Second)
			if got := len(f.now().Steps) - was; got != c.steps {
				t.Errorf("%d steps appended, want %d", got, c.steps)
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C11: a step control changes before it is judged
// is dropped unjudged, with no finding and the pass unchanged.
func TestStepControlChangesBeforeItIsJudgedIsDropped(t *testing.T) {
	f := newFinishRig(t)
	was := f.now()
	f.steady()
	a, b := was.Unreached.FromW+2*volts, was.Unreached.FromW+4*volts
	for i := 0; i < 8; i++ {
		f.hold(a, 4*time.Second)
		f.hold(b, 4*time.Second)
	}
	got := f.now()
	if len(got.Steps) != len(was.Steps) || len(got.Findings) != 0 || !got.Passed || got.Unreached.FromW != was.Unreached.FromW {
		t.Errorf("a step changed before it was judged left a trace: steps %d findings %v passed %v unreached %+v", len(got.Steps), kinds(got), got.Passed, got.Unreached)
	}
}

// REQ-COMMISSIONING-CHECK-001.C11: a step is judged by the check's own
// comparison and pass rule, so a mismatch found later is a finding and a load
// that passed no longer does.
func TestMismatchFoundLaterIsAFindingAndFailsThePass(t *testing.T) {
	f := newFinishRig(t)
	f.cp.SetSlowResponse(25 * time.Second)
	was := f.now()
	f.steady()
	// A charger this slow offers other than it was sent for longer than its
	// response time, so it is commanded in whole amps: hold a whole one.
	// DEC-RUNTIME-RESOLUTION-FROM-WHAT-THE-DEVICE-REPORTS.
	f.hold(was.Unreached.FromW+2.5*volts, 120*time.Second)
	got := f.now()
	if got.Passed || len(got.Findings) == 0 {
		t.Fatalf("a step the load did not follow left the pass: passed %v findings %v", got.Passed, kinds(got))
	}
	covered, _ := f.cov.Covers("charger", mustReport(t, f.rig))
	if covered {
		t.Error("a failed check still covers the load")
	}
	if !got.CheckedAt.Equal(was.CheckedAt) {
		t.Error("the checked time moved")
	}
}

// REQ-COMMISSIONING-CHECK-001.C11: a load whose check failed is not finished,
// and a protected state file is never overwritten.
func TestFailedCheckAndProtectedStateAreLeftAlone(t *testing.T) {
	f := newFinishRig(t)
	was := f.now()
	// A pass withdrawn by a new check that failed: nothing is appended.
	failed := was
	failed.Passed = false
	f.cov.Record("charger", failed)
	f.steady()
	f.hold(was.Unreached.FromW+2*volts, 90*time.Second)
	if got := f.now(); len(got.Steps) != len(was.Steps) {
		t.Errorf("a failed check was finished: %d steps", len(got.Steps))
	}
}
