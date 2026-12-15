package loop_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// lossBound is the configured loss bound's built-in default.
const lossBound = time.Minute

// REQ-RECORDS-PERSIST-001.C2, positive and boundary: across repeated restarts
// every total resumes at exactly the stored record (equal to it, never below
// it), and the totals read between decisions never decrease within a run, each
// class included.
func TestTotalsResumeAtTheStoredRecordAcrossRepeatedRestarts(t *testing.T) {
	dir := t.TempDir()
	start := t0
	var prevRecord core.Classes
	for restart := 0; restart < 4; restart++ {
		r, _ := persistRig(t, start, dir)
		resumed := r.loop.Ledger().Loads["car"].Total
		if restart > 0 {
			if resumed != prevRecord {
				t.Errorf("restart %d resumed at %+v, want exactly the stored record %+v", restart, resumed, prevRecord)
			}
			if resumed.Sum() < prevRecord.Sum() {
				t.Errorf("restart %d resumed below the stored record: %+v < %+v", restart, resumed, prevRecord)
			}
		}
		r.loop.Start()
		stop := r.meter(time.Second)
		last := resumed
		for step := 0; step < 48; step++ {
			r.clock.Advance(5 * time.Second)
			got := r.loop.Ledger().Loads["car"].Total
			if got.SolarWh < last.SolarWh || got.IntendedWh < last.IntendedWh || got.UnintendedWh < last.UnintendedWh {
				t.Fatalf("restart %d: totals went backwards between decisions: %+v after %+v", restart, got, last)
			}
			last = got
		}
		stop()
		r.loop.Stop()
		prevRecord = saved(t, dir).Loads["car"].Total
		if prevRecord.Sum() <= 0 {
			t.Fatalf("restart %d: nothing was stored", restart)
		}
		start = start.Add(30 * time.Minute)
	}
}

// quietCar is a metered load whose reports can be stopped: while quiet its
// last report time and draw time stay where they were frozen, as when its link
// is down, while the device itself goes on drawing and its meter on counting.
type quietCar struct {
	*meteredCar
	quiet  atomic.Bool
	frozen atomic.Int64
}

func (q *quietCar) Report() load.Report {
	rep := q.meteredCar.Report()
	if q.quiet.Load() {
		at := time.Unix(0, q.frozen.Load())
		rep.LastReport, rep.Draw.Received = at, at
	}
	return rep
}

// lostLinkRun runs a metered load for five minutes, stops its reports for
// quietFor, then lets it report again for twenty seconds. It returns the
// ledger as it stood when the quiet stretch ended, the time then, the final
// ledger and the device meter's increase over the whole run.
func lostLinkRun(t *testing.T, quietFor time.Duration) (inGap core.Ledger, gapEnd time.Time, final core.Ledger, meterWh float64) {
	t.Helper()
	var car *quietCar
	r := newRigAt(t, t0, fixture, load.Passes{"car": true}, func(m *loadtest.Memory) load.Driver {
		car = &quietCar{meteredCar: &meteredCar{Memory: m, base: 1000}}
		return car
	}, func(o *loop.Options) {
		o.StateDir, o.WriteInterval, o.MaxUnaccounted, o.MaxSessions = t.TempDir(), writeEvery, 4, 3
	})
	car.now = r.clock.Now
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(4000))
	r.loop.Start()
	stop := r.meter(time.Second)
	r.clock.Advance(5 * time.Minute)
	car.frozen.Store(r.clock.Now().UnixNano())
	car.quiet.Store(true)
	r.clock.Advance(quietFor)
	inGap, gapEnd = r.loop.Ledger(), r.clock.Now()
	car.quiet.Store(false)
	r.clock.Advance(20 * time.Second)
	final = r.loop.Ledger()
	stop()
	r.loop.Stop()
	return inGap, gapEnd, final, car.wh
}

func lostImport(l core.Ledger) float64 {
	return l.Loads["car"].TotalLosses.UnintendedByBinding[core.BindingLost]
}

// REQ-UNOBSERVED-ENERGY-001.C1, positive: reports stop well past the
// configured loss bound, the load is lost, and when its reports return the
// total rises by the device meter's increase over the gap, as import filed
// under the lost link, with no interval listed as unmetered.
func TestLostLinkGapEnergyReachesTheTotalsFromTheMeter(t *testing.T) {
	inGap, _, final, meterWh := lostLinkRun(t, 3*lossBound)
	if got := final.Loads["car"].Total.Sum(); got < inGap.Loads["car"].Total.Sum() {
		t.Errorf("the total fell: %.1f Wh after %.1f Wh", got, inGap.Loads["car"].Total.Sum())
	}
	if lostImport(inGap) != 0 {
		t.Errorf("import was filed under the lost link before the link returned: %.1f Wh", lostImport(inGap))
	}
	if lost := lostImport(final); lost <= 0 {
		t.Errorf("the lost stretch's energy was not booked as import under the lost link: %.1f Wh", lost)
	}
	if d := final.Loads["car"].Total.Sum() - meterWh; d < -2 || d > 2 {
		t.Errorf("the total is %.1f Wh, the device meter counted %.1f Wh over the run", final.Loads["car"].Total.Sum(), meterWh)
	}
	if len(final.Unaccounted) != 0 {
		t.Errorf("an interval was listed as unmetered though the device's meter covers it: %+v", final.Unaccounted)
	}
}

// REQ-UNOBSERVED-ENERGY-001.C1, near-miss: reports resume one step short of
// the configured loss bound, so the load is never lost: no gap opens, nothing
// is booked under the lost link and no interval is listed as unmetered (the
// stale draw is booked as import, as the staleness definition sets).
func TestReportsResumingJustShortOfTheLossBoundOpenNoGap(t *testing.T) {
	_, gapEnd, final, meterWh := lostLinkRun(t, lossBound-time.Second)
	if lost := lostImport(final); lost != 0 {
		t.Errorf("a load that was never lost has %.1f Wh booked under the lost link", lost)
	}
	if len(final.Unaccounted) != 0 {
		t.Errorf("an interval was listed as unmetered: %+v", final.Unaccounted)
	}
	if seen := final.Meters["car"].LastSeen; seen.Before(gapEnd) {
		t.Errorf("the load was last seen at %s, before its reports returned at %s", seen, gapEnd)
	}
	if d := final.Loads["car"].Total.Sum() - meterWh; d < -2 || d > 2 {
		t.Errorf("the total is %.1f Wh, the device meter counted %.1f Wh", final.Loads["car"].Total.Sum(), meterWh)
	}
}

// REQ-UNOBSERVED-ENERGY-001.C1, boundary: no report for exactly the loss bound
// counts as lost: the decision at that instant does not see the load, and the
// energy over the gap reaches the totals as import under the lost link when
// it reports again.
func TestNoReportForExactlyTheLossBoundOpensTheGap(t *testing.T) {
	inGap, gapEnd, final, meterWh := lostLinkRun(t, lossBound)
	if seen := inGap.Meters["car"].LastSeen; !seen.Before(gapEnd) {
		t.Errorf("the load was seen at %s, at the instant it had not reported for the loss bound", seen)
	}
	if lost := lostImport(final); lost <= 0 {
		t.Errorf("no energy was booked under the lost link: the gap did not open at the bound")
	}
	if d := final.Loads["car"].Total.Sum() - meterWh; d < -2 || d > 2 {
		t.Errorf("the total is %.1f Wh, the device meter counted %.1f Wh", final.Loads["car"].Total.Sum(), meterWh)
	}
	// One step earlier the same decision sees the load.
	short, shortEnd, _, _ := lostLinkRun(t, lossBound-time.Second)
	if seen := short.Meters["car"].LastSeen; !seen.Equal(shortEnd) {
		t.Errorf("a load one step short of the loss bound was last seen at %s, want the latest decision %s", seen, shortEnd)
	}
}
