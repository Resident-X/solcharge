package commission_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/state"
)

// refinish gives the rig a new finisher over the state directory dir, as the
// system starts one.
func (f *finishRig) refinish(dir string) {
	f.fin = commission.NewFinisher(commission.FinisherOptions{Passes: f.cov, Path: f.paths.Control, Dir: dir,
		Keep: func(s commission.Section) error { f.kept = append(f.kept, s); return nil }})
}

// the step one observed step is judged at: whole amps above the level reached,
// at a half-amp the load's rounding to whole amps then falls short of by
// exactly the resolution.
func (f *finishRig) target() float64 { return f.now().Unreached.FromW + 3*volts }

// REQ-COMMISSIONING-CHECK-001.C11: an observed step is judged by the check's
// own tolerance of the load's resolution: a load off the commanded level by
// exactly the resolution follows it and leaves no finding; one off by more is
// a coarse-resolution finding that withdraws the pass.
func TestObservedStepDrawExactlyAtTheToleranceFollowsAndJustOverDoesNot(t *testing.T) {
	for _, c := range []struct {
		name   string
		coarse float64
		found  string
	}{
		{"boundary: off by exactly the resolution", 1, ""},
		{"near-miss: off by more than the resolution", 1.2, commission.KindCoarseResolution},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFinishRig(t)
			f.cp.SetCoarserResolution(c.coarse)
			was := f.now()
			f.steady()
			f.hold(f.target(), 120*time.Second)
			got := f.now()
			if len(got.Steps) != len(was.Steps)+1 {
				t.Fatalf("steps %d, want %d", len(got.Steps), len(was.Steps)+1)
			}
			st := got.Steps[len(got.Steps)-1]
			if c.found == "" {
				if !st.Followed || len(got.Findings) != 0 || !got.Passed {
					t.Errorf("a draw exactly at the tolerance did not follow: %+v findings %v passed %v", st, kinds(got), got.Passed)
				}
				return
			}
			if st.Followed || got.Passed || len(got.Findings) == 0 || got.Findings[len(got.Findings)-1].Kind != c.found {
				t.Errorf("a draw over the tolerance: %+v findings %v passed %v, want %s", st, kinds(got), got.Passed, c.found)
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C11: the grid's change agrees with the load's
// within the configured site tolerance, as the check judges it: exactly at it
// agrees and a watt over it is a finding.
func TestObservedStepSiteChangeAtTheConfiguredToleranceAgreesAndOverDoesNot(t *testing.T) {
	for _, c := range []struct {
		name  string
		extra float64
		found bool
	}{
		{"boundary: exactly the tolerance", 0, false},
		{"near-miss: a watt over it", 1, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFinishRig(t)
			tol := f.inst.Tuning().CommissionSiteToleranceW
			change := f.target() - floorA*volts
			f.cp.SetDrawAtSite(1 - (tol+c.extra)/change)
			f.steady()
			f.hold(f.target(), 120*time.Second)
			got := f.now()
			st := got.Steps[len(got.Steps)-1]
			if !st.SiteCompared || st.SiteAgrees == c.found || (got.Passed == c.found) {
				t.Errorf("site change %.1f W against the load's %.1f W (tolerance %.0f W): agrees %v, passed %v, findings %v",
					st.SiteChangeW, st.LoadChangeW, tol, st.SiteAgrees, got.Passed, kinds(got))
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C11: a new check drops a step being observed,
// and so does a changed entry the kept pass no longer covers: nothing is
// appended and no finding is made.
func TestNewCheckOrUncoveredEntryDropsTheStepBeingObserved(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(r commission.Record) commission.Record
	}{
		{"a new check", func(r commission.Record) commission.Record { r.CheckedAt = r.CheckedAt.Add(time.Second); return r }},
		{"a changed entry", func(r commission.Record) commission.Record { r.Entry = commission.Entry{}; return r }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFinishRig(t)
			was := f.now()
			f.steady()
			f.hold(was.Unreached.FromW+2*volts, 4*time.Second) // observed, not yet judged
			f.cov.Record("charger", c.change(f.now()))
			f.hold(was.Unreached.FromW+2*volts, 120*time.Second)
			if got := f.now(); len(got.Steps) != len(was.Steps) || len(got.Findings) != 0 {
				t.Errorf("a dropped step left a trace: steps %d findings %v", len(got.Steps), kinds(got))
			}
		})
	}
}

// DEC-STATE-IN-ONE-ATOMIC-FILE: a state file that must not be replaced, a
// newer one or one that cannot be read, stops a result being appended or
// kept; and the file is read as the finisher is created, never by a decision
// (OBL-SAFETY-001.C11): one that became newer later does not stop it.
func TestProtectedStateFileStopsAResultBeingKept(t *testing.T) {
	step := func(f *finishRig) int {
		was := len(f.now().Steps)
		f.steady()
		f.hold(f.now().Unreached.FromW+2*volts, 90*time.Second)
		return len(f.now().Steps) - was
	}
	for _, c := range []struct {
		name  string
		write func(t *testing.T, dir string)
		steps int
	}{
		{"newer version", func(t *testing.T, dir string) {
			if err := os.WriteFile(state.Path(dir), []byte(`{"schema_version": 99, "sections": {}}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}, 0},
		{"unreadable", func(t *testing.T, dir string) {
			if err := os.Mkdir(state.Path(dir), 0o700); err != nil {
				t.Fatal(err)
			}
		}, 0},
		{"none", func(*testing.T, string) {}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFinishRig(t)
			dir := t.TempDir()
			c.write(t, dir)
			f.refinish(dir)
			if got := step(f); got != c.steps || (c.steps == 0 && len(f.kept) != 0) {
				t.Errorf("%d steps appended and %d kept, want %d", got, len(f.kept), c.steps)
			}
		})
	}
	t.Run("a file that became newer after the finisher was created is not read by a decision", func(t *testing.T) {
		f := newFinishRig(t)
		dir := t.TempDir()
		f.refinish(dir)
		if err := os.WriteFile(state.Path(dir), []byte(`{"schema_version": 99, "sections": {}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := step(f); got != 1 {
			t.Errorf("%d steps appended: a decision read the state file", got)
		}
	})
}

// REQ-COMMISSIONING-CHECK-001.C11: a step the check itself took carries no
// measured_at, so the kept record shows which steps the running system observed.
func TestAStepTheCheckTookKeepsNoMeasuredTime(t *testing.T) {
	b, err := json.Marshal(commission.Step{CommandedW: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "measured_at") {
		t.Fatalf("a step without a measured time serialised one: %s", b)
	}
}
