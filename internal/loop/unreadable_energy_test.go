package loop_test

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// unreadableAt is the cumulative energy reading of a profile load whose value
// could not be read through its profile: it arrived, and it is not a number.
func unreadableAt(r *rig) {
	now := r.clock.Now()
	r.car.Set(func(rep *load.Report) { rep.Energy = site.Reading{Value: math.NaN(), Received: now} })
}

// REQ-DEVICE-PROFILE-001.C5, REQ-WINDOW-ENERGY-001.C1: while a load's
// cumulative energy is unreadable its energy-bounded demand behaves as for a
// device type that reports no energy (the load goes on drawing and no number
// is counted), and counting resumes at the next readable value, so the energy
// bound still ends the demand. Near miss: just under the target in sum still
// draws. Boundary: at the target in sum the load stops.
func TestUnreadableEnergyDoesNotPoisonAnEnergyBoundedDemand(t *testing.T) {
	r, _ := persistRig2(t, t0, t.TempDir(), targeted)
	r.loop.Start()
	stop := r.meter(time.Second)
	defer stop()
	u := runner{r}
	feed := func(at time.Duration, put func()) float64 {
		u.to(at)
		put()
		return u.to(at + 3*time.Second)
	}
	readable := func(wh float64) func() { return func() { registerAt(r, wh) } }
	if got := feed(35*time.Minute, readable(0)); !atLevel(got, 1500) {
		t.Fatalf("inside the window the demand holds the minimum: %v W", got)
	}
	if got := feed(40*time.Minute, readable(600)); !atLevel(got, 1500) {
		t.Fatalf("600 of 1000 Wh: %v W", got)
	}
	// An unreadable reading: the load is still drawn, as for a device type
	// with no energy.
	if got := feed(45*time.Minute, func() { unreadableAt(r) }); !atLevel(got, 1500) {
		t.Fatalf("with the energy unreadable the load is held: %v W", got)
	}
	if got := feed(50*time.Minute, func() { unreadableAt(r) }); !atLevel(got, 1500) {
		t.Fatalf("with the energy still unreadable the load is held: %v W", got)
	}
	// The next readable value counts: 999 of 1000 Wh still draws, 1000 stops.
	if got := feed(55*time.Minute, readable(999)); !atLevel(got, 1500) {
		t.Fatalf("999 of 1000 Wh after an unreadable stretch still draws: %v W", got)
	}
	if got := feed(60*time.Minute, readable(1000)); got != 0 {
		t.Fatalf("1000 of 1000 Wh after an unreadable stretch stops: %v W (an unreadable reading poisoned the count)", got)
	}
	r.loop.Stop()
}

// REQ-DEVICE-PROFILE-001.C5, REQ-TIME-TO-TARGET-001.C3: a run in which the
// load's cumulative energy is unreadable for a stretch teaches the learned rate
// a finite rate near what the load drew, never a number the unreadable reading
// made, and a load that reports no energy at all learns none.
func TestUnreadableEnergyDoesNotPoisonDeadlineLearning(t *testing.T) {
	dir := t.TempDir()
	r, _ := dlRig(t, t0, dir, evening)
	r.loop.Start()
	stop := r.meter(time.Second)
	u := runner{r}
	// the urgent run draws 4600 W from the latest start: 76.67 Wh a minute
	const whPerMin = 4600.0 / 60
	wh := 0.0
	at := latestStart + 5*time.Second
	u.to(at)
	registerAt(r, wh)
	step := func(mins int, readable bool) {
		for i := 0; i < mins; i++ {
			at += time.Minute
			wh += whPerMin
			u.to(at)
			if readable {
				registerAt(r, wh)
			} else {
				unreadableAt(r)
			}
		}
	}
	step(20, true)
	step(2, false)
	// the demand's 8 kWh is delivered: the load stops and the run ends
	step(84, true)
	u.to(at + 10*time.Minute)
	stop()
	r.loop.Stop()

	f, err := state.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	var learned map[string]deadline.Learner
	if ok, err := f.Get(loop.LearnedRateSection, &learned); err != nil || !ok {
		t.Fatalf("no learned rate was kept after a run at full power: %v %v", ok, err)
	}
	l := learned["car"]
	if len(l.Samples) == 0 {
		t.Fatalf("the run taught no rate: %+v", l)
	}
	for _, s := range l.Samples {
		if math.IsNaN(s) || math.IsInf(s, 0) || s < 4600/2 || s > 4600*2 {
			t.Errorf("the run taught the rate %v W, want a finite one near the 4600 W the load drew", s)
		}
	}
}

// ledgerRun is the car under a forced run for 40 minutes at 3000 W, its
// cumulative energy reported each minute as feed says, and what the ledger
// holds for it after.
func ledgerRun(t *testing.T, feed func(r *rig, drawnWh float64)) (drawW float64, imported, total float64) {
	t.Helper()
	r := newRigAt(t, t0, windowText(freePower), load.Passes{"car": true}, nil, func(o *loop.Options) {})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(0))
	r.loop.Start()
	stop := r.meter(time.Second)
	u := runner{r}
	registerAt(r, 0)
	u.to(31 * time.Minute)
	drawn, last := 0.0, 31*time.Minute
	for at := 32 * time.Minute; at <= 70*time.Minute; at += time.Minute {
		drawW = u.to(at)
		drawn += r.car.Report().Draw.Value * float64(at-last) / float64(time.Hour)
		last = at
		feed(r, drawn)
	}
	stop()
	r.loop.Stop()
	c := r.loop.Ledger().Loads["car"].Total
	return drawW, c.IntendedWh + c.UnintendedWh, c.Sum()
}

// REQ-DEVICE-PROFILE-001.C5, DEC-LOAD-ENERGY-FOLLOWS-DEVICE-METER: a load that
// draws while its cumulative energy is unreadable is still raised and is
// accounted from its measured power against the site's measurements, as for a
// device type that reports no energy: its energy and its import are those of
// the same load whose meter agrees, and not all counted as import. Near miss:
// a readable meter whose increase exceeds the measured draw has the residual
// counted as import.
func TestAnUnreadableEnergyAccountsTheLoadFromItsMeasuredDraw(t *testing.T) {
	t.Parallel()
	agreeW, agreeImport, agreeTotal := ledgerRun(t, func(r *rig, wh float64) { registerAt(r, wh) })
	if agreeW < 2900 {
		t.Fatalf("the forced run draws %v W, want about 3000 W", agreeW)
	}
	if agreeTotal < 1500 {
		t.Fatalf("the load is accounted %.0f Wh over the forced run, want about 1900 Wh", agreeTotal)
	}
	missW, missImport, missTotal := ledgerRun(t, func(r *rig, _ float64) { unreadableAt(r) })
	if missW < 2900 {
		t.Errorf("with its energy unreadable the load draws %v W, want it still raised to about 3000 W", missW)
	}
	if !(math.Abs(missTotal-agreeTotal) <= 0.02*agreeTotal) {
		t.Errorf("with its energy unreadable the load is accounted %.0f Wh, with its meter agreeing %.0f Wh", missTotal, agreeTotal)
	}
	if !(math.Abs(missImport-agreeImport) <= 0.02*agreeTotal) {
		t.Errorf("with its energy unreadable %.0f Wh of its energy is import, with its meter agreeing %.0f Wh", missImport, agreeImport)
	}
	// near miss: the meter counts twice the measured draw
	_, overImport, overTotal := ledgerRun(t, func(r *rig, wh float64) { registerAt(r, 2*wh) })
	if !(overImport >= agreeImport+0.3*agreeTotal) || !(overTotal >= agreeTotal+0.3*agreeTotal) {
		t.Errorf("a meter counting twice the measured draw has import %.0f Wh and total %.0f Wh, want the residual added to %.0f Wh and %.0f Wh", overImport, overTotal, agreeImport, agreeTotal)
	}
}
