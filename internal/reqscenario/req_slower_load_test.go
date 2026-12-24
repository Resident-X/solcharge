package reqscenario_test

import (
	"fmt"
	"math"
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

// slowSite is what else is on the slow load's site.
type slowSite struct {
	name    string
	setup   func(*rs.Setup)
	arrange func(*rs.Rig)
}

// Sites where the allocator runs as well as the load's own control: beside a
// second load with no demand, and behind a battery below its threshold holding
// a place above the load's demand. They show a slow load is still learned there;
// the tie between the allocator's share and the headroom level is proven at the
// core (internal/core/byheadroom_test.go), not by these runs.
var sharedSites = []slowSite{
	{"beside a second load", func(c *rs.Setup) { c.SecondLoad = true }, func(*rs.Rig) {}},
	{"behind a battery", func(c *rs.Setup) { c.Battery, c.BatteryThresholdPct = true, batteryThresholdPct }, func(r *rs.Rig) {
		r.BatteryYields(batteryChargeW, 0)
		r.SetSoC(batteryThresholdPct - 20)
	}},
}

func newSlowRig(t *testing.T, reg slowRegister, targetKWh float64, sites ...slowSite) slowRig {
	t.Helper()
	model := reg.model
	model.EnergyMeter = true
	setup := rs.Setup{CautiousRateW: fmt.Sprint(slowCautiousW), LoadHardLimitA: "16", Load: model,
		StandingDemands: []rs.Window{{Days: allDaysList, From: "12:00", Until: "00:00", TargetKWh: targetKWh, Deadline: "23:30"}}}
	for _, site := range sites {
		site.setup(&setup)
	}
	r := rs.New(t, setup)
	for _, site := range sites {
		site.arrange(r)
	}
	r.SetSurplus(slowSurplusW)
	return slowRig{Rig: r, t: t, p: r.Params()}
}

// run is one run of d at the surplus, the load taking share of what it is
// offered, or all of capW where that is less. It gives the highest level
// offered while the load drew.
func (s slowRig) run(d time.Duration, surplusW, capW, share float64) (mostOfferedW float64) {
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
		mostOfferedW = max(mostOfferedW, s.LevelW())
	}
	s.Satisfy(true)
	s.Run(30 * time.Second)
	return mostOfferedW
}

// eased is the draw a load slows from: below its most by enough that its offer
// is brought down, and above what it settles at.
const eased = 2600.0

// slowInTwoStages starts the load drawing eased until its offer has come down
// from the most, then slows it to trueW for d, so the headroom level falls
// with the draw and the command follows it down.
func (s slowRig) slowInTwoStages(d time.Duration, surplusW, trueW float64) {
	s.t.Helper()
	s.SetSurplus(surplusW)
	s.Satisfy(false)
	s.CapLoad(eased)
	most := false
	for start := s.Elapsed(); !(most && s.LevelW() < slowMostW-s.p.StepW); s.Run(decisionEvery) {
		most = most || s.LevelW() == slowMostW
		if s.Elapsed()-start > 10*time.Minute {
			s.t.Fatalf("premise: the offer never came down from the most: %v W", s.LevelW())
		}
	}
	s.Run(time.Minute)
	s.CapLoad(trueW)
	s.Run(d)
	s.Satisfy(true)
	// With no surplus everything else on the site stops too, so the next run
	// starts with the slow load first in line for it.
	s.SetSurplus(0)
	s.Run(20 * time.Minute)
}

// learnedW is the rate the prediction uses.
func (s slowRig) learnedW() float64 {
	p := s.Progress()
	return (p.TargetWh - p.DeliveredWh) / p.Deadline.Add(-s.p.DeadlineMargin).Sub(p.LatestStart).Hours()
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
	t.Parallel()
	tol := newSlowRig(t, promisedRegisters[0], 16).p.DeadlineTolerance
	for _, reg := range promisedRegisters {
		for _, c := range []struct {
			name  string
			trueW float64 // what it settles at drawing
			share float64 // of each offer it takes; zero to draw trueW
			early bool    // within tolerance before the configured runs
		}{
			{"far slower, the offer brought down to it", 1800, 0, false},
			{"slower by twice the tolerance, the offer brought down to it", slowCautiousW * (1 - 2*tol), 0, false},
			{"a share of each offer", 1840, 0.8, false},
			{"a little under each offer", 0.95 * slowMostW, 0, true},
			{"a little beyond the tolerance from the cautious time", slowCautiousW * (1 - tol*1.05), 0, false},
			{"exactly the tolerance from the cautious time", slowCautiousW * (1 - tol), 0, true},
		} {
			t.Run(reg.name+"/"+c.name, func(t *testing.T) {
				s := newSlowRig(t, reg, 16)
				capW := c.trueW
				if c.share > 0 {
					capW = slowMostW
				}
				for i := 1; i < s.p.DeadlineRuns; i++ {
					s.run(slowRun, slowSurplusW, capW, c.share)
				}
				s.checkWithin(c.trueW, c.early, "before the configured runs")
				s.run(slowRun, slowSurplusW, capW, c.share)
				s.checkWithin(c.trueW, true, "after the configured runs")
			})
		}
	}
}

// REQ-TIME-TO-TARGET-001.C2: runs offering the load less than its most never
// take the prediction outside the tolerance, however many there are, on a
// coarse, slow-reporting register too. The load takes a fixed share of each
// offer, just inside the tolerance, and each later run is offered the first
// step at or above the rate then learned, a step or more below the most: a rate
// lowered by one such run would lower the next one's offer.
//   - Positive: the prediction stays within the tolerance through them all.
//   - Near-miss: offered within a step of the most, the same share is learned,
//     so a lower true rate is followed.
func TestRunsOfferedLessNeverWalkTheLearnedRateDown(t *testing.T) {
	t.Parallel()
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
			// As many as fit before the demand turns urgent.
			for i := range 4 {
				offered := min(math.Ceil(s.learnedW()/s.p.StepW-1e-3)*s.p.StepW, slowMostW-s.p.StepW)
				// With no surplus the load stops, so it starts at the offer.
				s.SetSurplus(0)
				s.Run(20 * time.Minute)
				if got := s.run(20*time.Minute, offered+s.p.ExportMarginW+1.5*s.p.StepW, slowMostW, share); got != offered {
					t.Fatalf("premise: smaller run %d was offered up to %v W, want %v", i+1, got, offered)
				}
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

// REQ-TIME-TO-TARGET-001.C2: a slow load is learned where the allocator also
// runs, the load slowing in
// stages so that its offer follows its draw down.
//   - Near-miss: before the configured number of runs it is still the cautious
//     prediction.
func TestASlowerLoadSharingTheSiteIsLearned(t *testing.T) {
	t.Parallel()
	const trueW = 1800
	for _, site := range sharedSites {
		for _, reg := range promisedRegisters {
			t.Run(site.name+"/"+reg.name, func(t *testing.T) {
				s := newSlowRig(t, reg, 16, site)
				surplusW := slowSurplusW
				if site.name == "behind a battery" {
					surplusW += batteryChargeW
				}
				for i := 1; i < s.p.DeadlineRuns; i++ {
					s.slowInTwoStages(slowRun, surplusW, trueW)
				}
				s.checkWithin(trueW, false, "before the configured runs")
				s.slowInTwoStages(slowRun, surplusW, trueW)
				s.checkWithin(trueW, true, "after the configured runs")
			})
		}
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: real surplus that takes
// the offer a step or more below the level the underdraw headroom sets ends
// the load's being offered its most, on a shared site too: the load slowing
// further under that offer, which the headroom then holds, teaches nothing.
func TestSurplusAStepBelowTheHeadroomEndsTheOfferOfItsMost(t *testing.T) {
	t.Parallel()
	const firstW, laterW, scarceW = 1800.0, 800.0, 1600.0
	for _, site := range append([]slowSite{{"alone", func(*rs.Setup) {}, func(*rs.Rig) {}}}, sharedSites...) {
		t.Run(site.name, func(t *testing.T) {
			s := newSlowRig(t, promisedRegisters[0], 16, site)
			if site.name == "beside a second load" {
				s.Second().Cap(1) // idle, so the cut falls on the slow load
			}
			spare := 0.0
			if site.name == "behind a battery" {
				spare = batteryChargeW
			}
			for range s.p.DeadlineRuns {
				s.SetSurplus(slowSurplusW + spare)
				s.Satisfy(false)
				s.CapLoad(firstW)
				most := false
				for start := s.Elapsed(); !(most && s.LevelW() < slowMostW-s.p.StepW); s.Run(decisionEvery) {
					most = most || s.LevelW() == slowMostW
					if s.Elapsed()-start > 10*time.Minute {
						t.Fatalf("premise: the offer never came down to the headroom from the most: %v W", s.LevelW())
					}
				}
				level := s.LevelW()
				// Less surplus than the load draws, the battery's charging
				// gone too: the import is cut.
				s.SetSurplus(scarceW)
				s.Run(2 * time.Minute)
				if got := s.LevelW(); !(got > 0 && got <= level-s.p.StepW) {
					t.Fatalf("premise: the offer is %v W, want it a step or more below the headroom level %v W", got, level)
				}
				s.CapLoad(laterW)
				s.Run(slowRun)
				s.Satisfy(true)
				s.Run(30 * time.Second)
			}
			s.checkWithin(slowCautiousW, true, "after the runs")
		})
	}
}

// REQ-LATEST-START-001.C2: a load offered its most whose register shows it
// progressing more slowly than predicted moves its latest start earlier within
// the run. The move follows the register's progress, not the draw.
//   - Positive: drawing far below what was sent, its offer brought down to it
//     by the underdraw headroom, alone or on a shared site; drawing 0.93 of the
//     expected rate with an honest register; and just above the draw that counts
//     as none.
//   - Register keeps up: drawing below what was sent, by exactly the tolerance
//     or by less, with a register that keeps up with the expected rate does not
//     move it. These two rows are not a tolerance boundary: the register decides
//     them, not where the discard threshold lies.
//   - Near-miss and boundary: drawing as sent does not move it; at the draw that
//     counts as none it does not move it, nor drawing nothing.
func TestSlowProgressOfALoadOfferedItsMostMovesItsLatestStartWithinTheRun(t *testing.T) {
	t.Parallel()
	probe := newSlowRig(t, promisedRegisters[0], 16).p
	tolW := probe.ToleranceW
	for _, c := range []struct {
		name  string
		drawW float64
		yield float64 // the share of its draw the register counts
		moved bool
		sites []slowSite
	}{
		{"below by exactly the tolerance", (1 - probe.DeadlineTolerance) * slowCautiousW, 1 / (1 - probe.DeadlineTolerance), false, nil},
		{"far below", 1800, 1, true, nil},
		{"far below beside a second load", 1800, 1, true, sharedSites[:1]},
		{"far below behind a battery", 1800, 1, true, sharedSites[1:]},
		{"below beyond the tolerance", 0.8 * slowCautiousW, 1, true, nil},
		{"just above the draw that counts as none", tolW + 10, 1, true, nil},
		{"at the draw that counts as none", tolW, 1, false, nil},
		{"nothing drawn", 0, 1, false, nil},
		{"drawing 0.93 with an honest register", 0.93 * slowCautiousW, 1, true, nil},
		{"as sent", slowMostW, slowCautiousW / slowMostW, false, nil},
		{"below within the tolerance", 0.93 * slowCautiousW, 1 / 0.93, false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSlowRig(t, slowRegister{"", rs.LoadModel{RegisterStepWh: coarseStepWh, Yield: c.yield * (1 + 1e-9)}}, 16, c.sites...)
			if len(c.sites) > 0 && c.sites[0].name == "behind a battery" {
				s.SetSurplus(slowSurplusW + batteryChargeW)
			}
			s.CapLoad(c.drawW)
			if c.drawW == 0 {
				s.Satisfy(true)
			}
			if len(c.sites) > 0 {
				// Slowed in stages, the offer following the draw down.
				s.CapLoad(eased)
				s.Run(5 * time.Minute)
				s.CapLoad(c.drawW)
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

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: surplus holding the offer
// at the level the underdraw headroom brought it to is another limit once the
// load draws more again: the command not moving, what it draws under it
// teaches nothing lower.
func TestSurplusHoldingTheOfferWhereTheHeadroomLeftItTeachesNothingLower(t *testing.T) {
	const slowedW = 1800
	s := newSlowRig(t, promisedRegisters[0], 16)
	for range s.p.DeadlineRuns {
		s.SetSurplus(slowSurplusW)
		s.Satisfy(false)
		s.CapLoad(slowedW)
		most := false
		for start := s.Elapsed(); !(most && s.LevelW() < slowMostW-s.p.StepW); s.Run(decisionEvery) {
			most = most || s.LevelW() == slowMostW
			if s.Elapsed()-start > 10*time.Minute {
				t.Fatalf("premise: the offer never came down to the headroom from the most: %v W", s.LevelW())
			}
		}
		level := s.LevelW()
		s.SetSurplus(level + s.p.ExportMarginW + s.p.StepW/2)
		s.CapLoad(slowMostW)
		s.Run(slowRun)
		if got := s.LevelW(); got != level {
			t.Fatalf("premise: the offer moved from %v W to %v W", level, got)
		}
		s.Satisfy(true)
		// With no surplus the load stops, so the next run starts afresh.
		s.SetSurplus(0)
		s.Run(20 * time.Minute)
	}
	s.checkWithin(slowCautiousW, true, "after the runs")
}
