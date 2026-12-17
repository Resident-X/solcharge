package commission

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
)

// bench is a finisher with one kept check and one step being observed, for
// driving how far a step is taken at the readings it has, at chosen times.
type bench struct {
	f  *Finisher
	w  *watch
	at time.Time // the step's command
}

const (
	benchResp   = 10 * time.Second
	benchReport = 2 * time.Second
	benchLevel  = 1200.0
)

var benchJudge = stepJudge{n: 1, expectedW: benchLevel, tolW: 100, siteTolW: 300, resp: benchResp, report: benchReport, resolution: "resolution_a"}

func newBench() *bench {
	t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	rec := Record{Passed: true, CheckedAt: t0.Add(-time.Hour), FailSafe: FailSafe{Observed: true}, Unreached: &Unreached{FromW: 1000, ToW: 3000}}
	cov := &Coverage{sec: Section{Loads: map[string]Record{"x": rec}}, entries: map[string]Entry{}, types: map[string]string{}}
	b := &bench{f: NewFinisher(FinisherOptions{Passes: cov}), at: t0, w: &watch{}}
	b.w.pend = &pending{checkedAt: rec.CheckedAt, cmdW: benchLevel, t0: t0, phaseAt: t0, j: benchJudge,
		st: Step{RequestedW: benchLevel, CommandedW: benchLevel, ExpectedW: benchLevel}}
	b.f.by["x"] = b.w
	return b
}

// draw gives the load's draw w, received d after the step was commanded.
func (b *bench) draw(d time.Duration, w float64) {
	b.w.samples = append(b.w.samples, sample{at: b.at.Add(d), drawW: w})
	b.w.grids = append(b.w.grids, site.Reading{Value: w, Received: b.at.Add(d)})
}

// advance takes the step as far as it goes at d after the command, and gives
// the kept check's findings once it ended, nil while it is still observed.
func (b *bench) advance(d time.Duration) ([]Finding, bool) {
	b.f.advance("x", b.w, core.Config{}, load.Report{}, device.Declaration{}, b.at.Add(d))
	if b.w.pend != nil {
		return nil, false
	}
	r, _ := b.f.o.Passes.Get("x")
	return r.Findings, true
}

func kindsOf(fs []Finding) []string {
	var k []string
	for _, f := range fs {
		k = append(k, f.Kind)
	}
	return k
}

// REQ-COMMISSIONING-CHECK-001.C11: a step is judged within the time bounds
// the check judges it by: the first reading at or after the response time,
// and no later than the check waits for it (two report intervals after), is
// the load's draw at the response time; a reading one control step later is
// not, and the step is then found to have no reading, as the check finds it.
func TestObservedStepReadsTheDrawWithinTheChecksBound(t *testing.T) {
	bound := benchResp + 2*benchReport
	for _, c := range []struct {
		name string
		at   time.Duration
		want []string
	}{
		{"at the response time", benchResp, nil},
		{"at the bound", bound, nil},
		{"one control step past the bound", bound + time.Second, []string{KindNoReading}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newBench()
			b.draw(c.at, benchLevel)
			got, done := b.advance(bound + 3*time.Second)
			if !done {
				t.Fatal("the step was not judged")
			}
			if g := kindsOf(got); len(g) != len(c.want) || (len(g) > 0 && g[0] != c.want[0]) {
				t.Errorf("findings %v, want %v", g, c.want)
			}
		})
	}
	// Still waiting for the reading at the bound itself, not past it.
	b := newBench()
	if _, done := b.advance(bound); done {
		t.Error("a step was judged to have no reading at the bound, while one may still arrive")
	}
}

// REQ-COMMISSIONING-CHECK-001.C11: a load off the level at the response time
// is given until the check's settle bound to reach it: a reading at the bound
// is the load reaching it late (slow); one control step after is not, and the
// load is found to settle elsewhere (coarse), as the check finds it.
func TestObservedStepGivesTheLoadTheChecksSettleBound(t *testing.T) {
	bound := benchJudge.settleBound()
	for _, c := range []struct {
		name string
		at   time.Duration
		want string
	}{
		{"at the bound", bound, KindSlowResponse},
		{"one control step past the bound", bound + time.Second, KindCoarseResolution},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newBench()
			b.draw(benchResp, benchLevel-400)
			b.draw(c.at, benchLevel)
			got, done := b.advance(bound + time.Second)
			if !done {
				t.Fatal("the step was not judged")
			}
			if g := kindsOf(got); len(g) == 0 || g[0] != c.want {
				t.Errorf("findings %v, want %s first", g, c.want)
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C11: a step with no reading of the load's draw
// by the time the check would stop waiting is a finding (no reading), judged
// as the check judges it, and the pass is withdrawn.
func TestObservedStepWithNoDrawIsAFinding(t *testing.T) {
	b := newBench()
	got, done := b.advance(benchResp + 2*benchReport + time.Second)
	if g := kindsOf(got); !done || len(g) != 1 || g[0] != KindNoReading {
		t.Fatalf("findings %v done %v, want one no-reading finding", g, done)
	}
	if r, _ := b.f.o.Passes.Get("x"); r.Passed {
		t.Error("the pass stood with a step that had no reading")
	}
}
