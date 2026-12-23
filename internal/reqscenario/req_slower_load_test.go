package reqscenario_test

import (
	"fmt"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// The slower-load scenarios ask the program for far more energy than one run
// delivers, from surplus, by late at night, of a load held to 16 A (3680 W)
// that is taken to need slowCautiousW until it is known. A run ends when the
// load reports itself satisfied. The prediction is read with no run in
// progress, as the deadline less the margin less the latest start.
const (
	slowCautiousW = 3600
	slowMostW     = 16 * 230.0
	slowSurplusW  = 7200.0
	slowRun       = time.Hour
)

// slowRegister is how the load's register is reported.
type slowRegister struct {
	name  string
	model rs.LoadModel
}

// The registers a learned time is promised on: one reporting whenever it
// moves, and one reporting four times in the 300 s a 300 Wh step takes at the
// cautious rate.
var promisedRegisters = []slowRegister{
	{"reporting on movement", rs.LoadModel{RegisterStepWh: coarseStepWh, RegisterOnMovement: true}},
	{"reporting four times a step", rs.LoadModel{RegisterStepWh: coarseStepWh, RegisterEvery: 75 * time.Second}},
}

type slowRig struct {
	*rs.Rig
	t *testing.T
	p rs.Params
}

func newSlowRig(t *testing.T, reg slowRegister, targetKWh float64) slowRig {
	t.Helper()
	model := reg.model
	model.EnergyMeter = true
	r := rs.New(t, rs.Setup{CautiousRateW: fmt.Sprint(slowCautiousW), LoadHardLimitA: "16", Load: model,
		StandingDemands: []rs.Window{{Days: allDaysList, From: "12:00", Until: "00:00", TargetKWh: targetKWh, Deadline: "23:30"}}})
	r.SetSurplus(slowSurplusW)
	return slowRig{Rig: r, t: t, p: r.Params()}
}

// run is one run of d at the surplus, the load taking share of what it is
// offered, or all of capW where that is less.
func (s slowRig) run(d time.Duration, surplusW, capW, share float64) {
	s.t.Helper()
	s.SetSurplus(surplusW)
	s.Satisfy(false)
	for start := s.Elapsed(); s.DrawW() == 0; {
		if s.Elapsed()-start > 10*time.Minute {
			s.t.Fatalf("the load never started at %v W of surplus", surplusW)
		}
		s.Run(decisionEvery)
	}
	for end := s.Elapsed() + d; s.Elapsed() < end; {
		draw := capW
		if share > 0 {
			draw = min(draw, share*s.LevelW())
		}
		s.CapLoad(draw)
		s.Run(decisionEvery)
	}
	s.Satisfy(true)
	s.Run(30 * time.Second)
}

// outBy is how far, as a share of the true time, the prediction is from the
// time the load takes at trueW.
func (s slowRig) outBy(trueW float64) float64 {
	p := s.Progress()
	if p.Urgent {
		s.t.Fatalf("premise: a demand not yet urgent, whose latest start still moves: %+v", p)
	}
	predicted := p.Deadline.Add(-s.p.DeadlineMargin).Sub(p.LatestStart)
	truth := time.Duration((p.TargetWh - p.DeliveredWh) / trueW * float64(time.Hour))
	return float64(predicted-truth) / float64(truth)
}

func (s slowRig) checkWithin(trueW float64, want bool, after string) {
	s.t.Helper()
	out := s.outBy(trueW)
	if got := out <= s.p.DeadlineTolerance && out >= -s.p.DeadlineTolerance; got != want {
		s.t.Errorf("%s the prediction is %.1f%% from the time at %v W, within the tolerance %v: %v, want %v", after, out*100, trueW, s.p.DeadlineTolerance, got, want)
	}
}

// REQ-TIME-TO-TARGET-001.C2: a load slower than expected and offered its most
// is learned at what it then delivers, after the configured number of runs, on
// a register reporting on movement or four times a step.
//   - Positive: slower by well over the tolerance, its offer brought down by the
//     underdraw headroom; and drawing a little under each offer, its offer left
//     at the most.
//   - Near-miss: before the configured number of runs the prediction is still
//     the cautious one, outside the tolerance for a load that slow.
//   - Boundary: a load whose true time sits exactly the tolerance from the
//     cautious prediction is within it at once, one a little beyond it only
//     once learned.
func TestASlowerLoadOfferedItsMostIsLearned(t *testing.T) {
	tol := newSlowRig(t, promisedRegisters[0], 16).p.DeadlineTolerance
	for _, reg := range promisedRegisters {
		for _, c := range []struct {
			name  string
			trueW float64
			early bool // within tolerance before the configured runs
		}{
			{"far slower, the offer brought down to it", 1800, false},
			{"slower by twice the tolerance, the offer brought down to it", slowCautiousW * (1 - 2*tol), false},
			{"a little under each offer", 0.95 * slowMostW, true},
			{"a little beyond the tolerance from the cautious time", slowCautiousW * (1 - tol*1.05), false},
			{"exactly the tolerance from the cautious time", slowCautiousW * (1 - tol), true},
		} {
			t.Run(reg.name+"/"+c.name, func(t *testing.T) {
				s := newSlowRig(t, reg, 16)
				for i := 1; i < s.p.DeadlineRuns; i++ {
					s.run(slowRun, slowSurplusW, c.trueW, 0)
				}
				s.checkWithin(c.trueW, c.early, "before the configured runs")
				s.run(slowRun, slowSurplusW, c.trueW, 0)
				s.checkWithin(c.trueW, true, "after the configured runs")
			})
		}
	}
}

// REQ-TIME-TO-TARGET-001.C2: runs offering the load less than its most never
// take the prediction outside the tolerance, however many there are, on a
// coarse, slow-reporting register too. The load takes a fixed share of each
// offer, just inside the tolerance, and each later run offers about the rate
// learned, a step or more below the most: results fed back as the next offer
// would walk the rate down.
//   - Positive: the prediction stays within the tolerance through them all.
//   - Near-miss: offered within a step of the most, the same share is learned,
//     so a lower true rate is followed.
func TestRunsOfferedLessNeverWalkTheLearnedRateDown(t *testing.T) {
	const share = 0.93
	for _, reg := range append([]slowRegister{
		{"coarse, reporting every four minutes", rs.LoadModel{RegisterStepWh: 1000, RegisterEvery: 4 * time.Minute}},
	}, promisedRegisters...) {
		t.Run(reg.name, func(t *testing.T) {
			s := newSlowRig(t, reg, 28)
			const fullRun = 40 * time.Minute
			for range s.p.DeadlineRuns {
				s.run(fullRun, slowSurplusW, slowMostW, share)
			}
			trueW := share * slowMostW
			s.checkWithin(trueW, true, "after the full runs")
			// A step below the most: the rate learned, and no lower.
			offered := slowMostW - s.p.StepW
			for i := range 8 {
				s.run(20*time.Minute, offered+s.p.ExportMarginW+s.p.StepW/2, slowMostW, share)
				s.checkWithin(trueW, true, fmt.Sprintf("after %d smaller runs", i+1))
			}
		})
	}
	t.Run("near-miss: the same share offered the most is followed down", func(t *testing.T) {
		s := newSlowRig(t, promisedRegisters[0], 28)
		for range s.p.DeadlineRuns {
			s.run(slowRun, slowSurplusW, slowMostW, 0)
		}
		s.checkWithin(slowMostW, true, "after the full runs")
		for range s.p.DeadlineRuns {
			s.run(slowRun, slowSurplusW, 0.8*slowMostW, 0)
		}
		s.checkWithin(0.8*slowMostW, true, "after slower full runs")
		s.checkWithin(slowMostW, false, "after slower full runs")
	})
}

// REQ-LATEST-START-001.C2: a load offered its most that draws below what it was
// sent by more than the tolerance moves its latest start earlier within the run
// as its register shows the slow progress.
//   - Positive: far below, its offer brought down to it by the underdraw
//     headroom; and just above the draw that counts as none.
//   - Near-miss: drawing as sent, or below by no more than the tolerance while
//     the register keeps up with the expected rate, does not move it.
//   - Boundary: at the draw that counts as none it does not move it either, nor
//     drawing nothing.
func TestSlowProgressOfALoadOfferedItsMostMovesItsLatestStartWithinTheRun(t *testing.T) {
	probe := newSlowRig(t, promisedRegisters[0], 16).p
	tolW := probe.ToleranceW
	for _, c := range []struct {
		name  string
		drawW float64
		yield float64 // the share of its draw the register counts
		moved bool
	}{
		{"far below", 1800, 1, true},
		{"below beyond the tolerance", 0.8 * slowCautiousW, 1, true},
		{"just above the draw that counts as none", tolW + 10, 1, true},
		{"at the draw that counts as none", tolW, 1, false},
		{"nothing drawn", 0, 1, false},
		{"as sent", slowMostW, slowCautiousW / slowMostW, false},
		{"below within the tolerance", 0.93 * slowCautiousW, 1 / 0.93, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSlowRig(t, slowRegister{"", rs.LoadModel{RegisterStepWh: coarseStepWh, Yield: c.yield * (1 + 1e-9)}}, 16)
			s.CapLoad(c.drawW)
			if c.drawW == 0 {
				s.Satisfy(true)
			}
			// Long enough for the register to have moved several times, in
			// the one run.
			s.Run(3 * time.Hour)
			moved := false
			for _, p := range s.Progresses() {
				moved = moved || p.LatestStart.Before(predictedStart(s.Rig, p).Add(-time.Minute))
			}
			if p := s.Progress(); moved != c.moved {
				t.Errorf("latest start %v against the expected rate's %v with %v Wh delivered: moved %v, want %v", p.LatestStart.Sub(s.Epoch()), predictedStart(s.Rig, p).Sub(s.Epoch()), p.DeliveredWh, moved, c.moved)
			}
		})
	}
}
