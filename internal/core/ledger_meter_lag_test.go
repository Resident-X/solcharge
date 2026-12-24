package core_test

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	. "github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/site"
)

const lagDrawW = 7500.0

// lagWh is the energy a steady lagDrawW draw takes in d.
func lagWh(d time.Duration) float64 { return lagDrawW * d.Hours() }

// lagTick is one decision at At(at) of a load drawing lagDrawW with the site
// exporting. Its cumulative reading is value, taken at At(readAt), which may be
// before the decision; none when noMeter.
type lagTick struct {
	at, readAt time.Duration
	value      float64
	noMeter    bool
}

func lagAccount(prev core.Ledger, g lagTick) core.Ledger {
	now := At(g.at)
	in := Fresh(now)
	in.LoadDraw = R(lagDrawW, now)
	ll := core.LedgerLoad{Name: "car", Cfg: Cfg, In: in, Next: core.State{DrawW: lagDrawW, DrawSeen: true}}
	if !g.noMeter {
		ll.Energy = R(g.value, At(g.readAt))
	}
	prev.MaxUnaccounted = 5
	return core.Account(prev, Cfg.Site, site.Inputs{Grid: R(-1000, now)}, []core.LedgerLoad{ll}, time.Minute, time.UTC, now)
}

// lagRun decides every 2.5 s from 0 to span with a whole-Wh meter whose frame
// arrives every frame, the first one lead before the first decision. A
// reading is the latest frame at its decision, so it is stamped before it.
func lagRun(frame, lead, span time.Duration) core.Ledger {
	meter := func(t time.Duration) float64 { return math.Round(1000 + lagWh(t)) }
	var l core.Ledger
	for at := time.Duration(0); at <= span; at += 2500 * time.Millisecond {
		fr := at - ((at + lead) % frame)
		if fr < -lead {
			fr = -lead
		}
		l = lagAccount(l, lagTick{at: at, readAt: fr, value: meter(fr)})
	}
	return l
}

// JRN-REVIEW-ENERGY-001.C2, REQ-IMPORT-CONSERVATION-001.C1: with fresh
// readings of every age up to just inside the bound and the site exporting, the
// classes add to the meter's increase within one Wh and no import is booked.
func TestMeterReadingLagIsNotBookedAsImport(t *testing.T) {
	for _, tc := range []struct {
		name        string
		frame, lead time.Duration
	}{
		{"frames every 10 s, first 2.5 s before the baseline", 10 * time.Second, 2500 * time.Millisecond},
		{"frames every 10 s, first on the baseline", 10 * time.Second, 0},
		{"frames far apart, ages up to just inside the bound", 27500 * time.Millisecond, 10 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := lagRun(tc.frame, tc.lead, 500*time.Second)
			c := l.Loads["car"].Total
			if got := c.IntendedWh + c.UnintendedWh; got >= 1 {
				t.Errorf("import booked while the site exports and every reading is fresh: %.2f Wh", got)
			}
			if d := c.Sum() - lagWh(500*time.Second); math.Abs(d) > 1 {
				t.Errorf("classes %.2f Wh, the meter's increase over the same instants %.2f Wh", c.Sum(), lagWh(500*time.Second))
			}
			if l.Site.Total.IntendedWh+l.Site.Total.UnintendedWh >= 1 {
				t.Errorf("site import %.2f Wh", l.Site.Total.IntendedWh+l.Site.Total.UnintendedWh)
			}
		})
	}
}

// DEC-LOAD-ENERGY-FOLLOWS-DEVICE-METER, JRN-REVIEW-ENERGY-001.C2: while
// observed, a meter increase 5 Wh beyond what measured power explains is
// booked as import and the total follows the meter.
func TestMeterIncreaseBeyondMeasuredPowerWhileObservedIsImport(t *testing.T) {
	var l core.Ledger
	extra := 0.0
	for at := time.Duration(0); at <= 200*time.Second; at += 2500 * time.Millisecond {
		fr := at - at%(10*time.Second) - 2500*time.Millisecond
		if fr < -2500*time.Millisecond {
			fr = -2500 * time.Millisecond
		}
		if fr >= 100*time.Second {
			extra = 5
		}
		l = lagAccount(l, lagTick{at: at, readAt: fr, value: 1000 + lagWh(fr) + extra})
	}
	c := l.Loads["car"].Total
	// the whole-Wh arithmetic is exact here: the excess is the import
	if imp := c.IntendedWh + c.UnintendedWh; math.Abs(imp-5) > 0.01 {
		t.Errorf("import %.3f Wh, want the 5 Wh the meter showed beyond measured power", imp)
	}
	// the meter ran 5 Wh above its own power-explained increase, to the last
	// frame at 200 s less 2.5 s: the totals follow it
	want := lagWh(200*time.Second) + 5
	if math.Abs(c.Sum()-want) > 0.01 {
		t.Errorf("total %.3f Wh, the meter's increase is %.3f Wh", c.Sum(), want)
	}
}

// JRN-REVIEW-ENERGY-001.C2: a reading received at the decision instant gives
// the figures it always did; one a tick inside the freshness bound counts its
// lag once; one at the bound is not usable and moves nothing. Decisions are one
// bound apart, so a reading received a tick inside the bound is first seen in
// the interval it closes, and its age is what decides whether it is usable.
func TestMeterReadingFreshnessBoundCountsLagOnce(t *testing.T) {
	maxAge := Cfg.Load.Draw.MaxAge
	tick := 100 * time.Millisecond
	// warm-up readings are received a second before their decision, so a
	// reading received at the last warm-up decision is still newer than the baseline
	warm := time.Second
	run := func(lag time.Duration, jump float64, upTo int) core.Ledger {
		var l core.Ledger
		for at := time.Duration(0); at < 3*maxAge; at += maxAge {
			rd := max(at-warm, 0)
			l = lagAccount(l, lagTick{at: at, readAt: rd, value: 1000 + lagWh(rd)})
		}
		at := 3 * maxAge
		l = lagAccount(l, lagTick{at: at, readAt: at - lag, value: 1000 + lagWh(at-lag) + jump})
		if upTo == 1 {
			return l
		}
		return lagAccount(l, lagTick{at: at + maxAge, readAt: at + maxAge, value: 1000 + lagWh(at+maxAge) + jump})
	}
	for _, tc := range []struct {
		name string
		lag  time.Duration
	}{{"at the decision instant", 0}, {"one tick inside the bound", maxAge - tick}} {
		t.Run(tc.name, func(t *testing.T) {
			c := run(tc.lag, 0, 2).Loads["car"].Total
			if imp := c.IntendedWh + c.UnintendedWh; imp > 0.01 {
				t.Errorf("import %.3f Wh with a reading %s old", imp, tc.lag)
			}
			if want := lagWh(4 * maxAge); math.Abs(c.Sum()-want) > 0.01 {
				t.Errorf("total %.3f Wh, want %.3f", c.Sum(), want)
			}
		})
	}
	// at the bound the reading is not usable: a jump in it moves nothing, then
	// the next reading brings the jump in once
	if imp := impWh(run(maxAge, 500, 1)); imp > 0.01 {
		t.Errorf("a reading at the bound booked %.3f Wh of import", imp)
	}
	c := run(maxAge, 500, 2).Loads["car"].Total
	if imp := c.IntendedWh + c.UnintendedWh; math.Abs(imp-500) > 0.01 {
		t.Errorf("import %.3f Wh, the unusable reading's 500 Wh should arrive once with the next", imp)
	}
}

// JRN-REVIEW-ENERGY-001.C2, REQ-IMPORT-CONSERVATION-001.C1: with decisions one
// bound apart and each reading received a different age up to just inside the
// bound, every reading is first seen in its interval, the classes add to the
// meter's increase and no import is booked.
func TestMeterReadingAgesUpToTheBoundBookNoImport(t *testing.T) {
	maxAge := Cfg.Load.Draw.MaxAge
	lags := []time.Duration{0, maxAge - 100*time.Millisecond, maxAge / 2, 100 * time.Millisecond, maxAge - 100*time.Millisecond, maxAge / 3}
	var l core.Ledger
	var lastRead time.Duration
	for i, lag := range lags {
		at := time.Duration(i) * maxAge
		lastRead = at - lag
		l = lagAccount(l, lagTick{at: at, readAt: lastRead, value: 1000 + lagWh(lastRead)})
	}
	if imp := impWh(l); imp >= 1 {
		t.Errorf("import %.3f Wh booked with every reading fresh and the site exporting", imp)
	}
	if got, want := l.Loads["car"].Total.Sum(), lagWh(time.Duration(len(lags)-1)*maxAge); math.Abs(got-want) > 1 {
		t.Errorf("classes %.2f Wh, the meter's increase over the same instants %.2f Wh", got, want)
	}
}

// DEC-STATE-IN-ONE-ATOMIC-FILE: a state file written before the reading's
// instant was kept reads it as zero and gives the figures it always gave, once.
func TestStateFileWithoutReadingInstantReadsZeroAndSettlesOnce(t *testing.T) {
	lag := 2500 * time.Millisecond
	var l core.Ledger
	for _, at := range []time.Duration{0, 10 * time.Second, 20 * time.Second} {
		l = lagAccount(l, lagTick{at: at, readAt: at - lag, value: 1000 + lagWh(at-lag)})
	}
	// as an older build wrote it: the total at the decision, no reading instant
	m := l.Meters["car"]
	m.AccountedWh = l.Loads["car"].Total.Sum()
	l.Meters["car"] = m
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	delete(raw["Meters"].(map[string]any)["car"].(map[string]any), "read_at")
	b, _ = json.Marshal(raw)
	var saved core.Ledger
	if err := json.Unmarshal(b, &saved); err != nil {
		t.Fatal(err)
	}
	if !saved.Meters["car"].ReadAt.IsZero() {
		t.Fatalf("an older file's reading instant reads %v, want zero", saved.Meters["car"].ReadAt)
	}
	imp := func(l core.Ledger) float64 { c := l.Loads["car"].Total; return c.IntendedWh + c.UnintendedWh }
	// the file is read as a restart reads it; the first decision after it does
	// not settle, the second brings the meter's increase in
	a := core.Restore(saved, 5, 5, []string{"car"})
	was := imp(a)
	var at time.Duration
	for _, at = range []time.Duration{50 * time.Second, 60 * time.Second} {
		a = lagAccount(a, lagTick{at: at, readAt: at, value: 1000 + lagWh(at)})
	}
	// the older baseline holds the decision's total, as ever: the reading's lag
	// and the downtime settle as import, once
	if want := lagWh(40*time.Second+lag) - lagWh(10*time.Second); math.Abs(imp(a)-was-want) > 0.01 {
		t.Errorf("the first settle booked %.3f Wh, want %.3f Wh, the figure an older file always gave", imp(a)-was, want)
	}
	first := imp(a)
	for i := 1; i <= 4; i++ {
		at += 10 * time.Second
		a = lagAccount(a, lagTick{at: at, readAt: at, value: 1000 + lagWh(at)})
	}
	if math.Abs(imp(a)-first) > 0.01 {
		t.Errorf("import went from %.3f to %.3f Wh: the older file's skew was booked more than once", first, imp(a))
	}
}

// varTick is one decision at At(at) of a load drawing drawW with the site
// exporting, whose reading (value, taken at At(readAt)) may be absent.
type varTick struct {
	at, readAt time.Duration
	drawW      float64
	value      float64
	noMeter    bool
}

func varAccount(prev core.Ledger, g varTick) core.Ledger {
	now := At(g.at)
	in := Fresh(now)
	in.LoadDraw = R(g.drawW, now)
	ll := core.LedgerLoad{Name: "car", Cfg: Cfg, In: in, Next: core.State{DrawW: g.drawW, DrawSeen: true}}
	if !g.noMeter {
		ll.Energy = R(g.value, At(g.readAt))
	}
	prev.MaxUnaccounted = 5
	return core.Account(prev, Cfg.Site, site.Inputs{Grid: R(-1000, now)}, []core.LedgerLoad{ll}, time.Minute, time.UTC, now)
}

func impWh(l core.Ledger) float64 {
	c := l.Loads["car"].Total
	return c.IntendedWh + c.UnintendedWh
}

// stepRun decides every 5 s for len(draws) decisions, the ledger counting each
// interval at the draw of the decision that closes it; its meter follows the
// same intervals, so the figures are exact. Each reading is taken lag before
// its decision (the first at it), and extra is added to every reading from the
// decision index extraFrom on.
func stepRun(draws []float64, lag time.Duration, extra float64, extraFrom int) core.Ledger {
	step := 5 * time.Second
	meter := func(t time.Duration) float64 {
		wh := 1000.0
		for k := 1; k < len(draws); k++ {
			lo, hi := time.Duration(k-1)*step, time.Duration(k)*step
			if t > lo {
				wh += draws[k] * (min(t, hi) - lo).Hours()
			}
		}
		return wh
	}
	var l core.Ledger
	for i, d := range draws {
		at := time.Duration(i) * step
		rd := at - lag
		if i == 0 {
			rd = at
		}
		v := meter(rd)
		if i >= extraFrom {
			v += extra
		}
		l = varAccount(l, varTick{at: at, readAt: rd, drawW: d, value: v})
	}
	return l
}

// JRN-REVIEW-ENERGY-001.C2, REQ-IMPORT-CONSERVATION-001.C1: a draw that steps
// down to zero inside the reading's lag books no import and the classes add to
// the meter (the old estimate of lag at the current draw read zero there).
func TestMeterReadingLagWithDrawSteppingDownBooksNoImport(t *testing.T) {
	l := stepRun([]float64{lagDrawW, lagDrawW, lagDrawW, 0, 0, 0}, 2*time.Second, 0, 99)
	if imp := impWh(l); imp > 0.01 {
		t.Errorf("import %.3f Wh booked with the draw stepping down inside the lag", imp)
	}
	if want := lagWh(10 * time.Second); math.Abs(l.Loads["car"].Total.Sum()-want) > 1 {
		t.Errorf("classes %.2f Wh, meter's increase %.2f Wh", l.Loads["car"].Total.Sum(), want)
	}
}

// REQ-IMPORT-CONSERVATION-001.C1:
// A draw that steps up inside the lag credits nothing: a genuine meter excess
// afterwards is still booked as import.
func TestMeterReadingLagWithDrawSteppingUpHidesNoImport(t *testing.T) {
	draws := []float64{0, 0, 0, lagDrawW, lagDrawW, lagDrawW, lagDrawW, lagDrawW}
	if imp := impWh(stepRun(draws, 2*time.Second, 0, 99)); imp > 0.01 {
		t.Fatalf("import %.3f Wh booked with the draw stepping up inside the lag", imp)
	}
	if got := impWh(stepRun(draws, 2*time.Second, 50, 6)); math.Abs(got-50) > 0.01 {
		t.Errorf("a genuine 50 Wh excess booked %.3f Wh of import: credit from the step hid it", got)
	}
}

// REQ-IMPORT-CONSERVATION-001.C1:
// The same reading at several decisions with a varying draw is counted once.
func TestMeterReadingSeenAtSeveralDecisionsIsCountedOnce(t *testing.T) {
	var l core.Ledger
	l = varAccount(l, varTick{at: 0, readAt: 0, drawW: lagDrawW, value: 1000})
	draws := []float64{lagDrawW, 2000, 0, 5000, lagDrawW}
	want := 0.0
	for i, d := range draws {
		at := time.Duration(i+1) * 5 * time.Second
		// the frame was received at 2 s and is the only reading seen
		l = varAccount(l, varTick{at: at, readAt: 2 * time.Second, drawW: d, value: 1000})
		want += d * (5 * time.Second).Hours()
	}
	if imp := impWh(l); imp > 0.01 {
		t.Errorf("import %.3f Wh from one reading seen at %d decisions", imp, len(draws))
	}
	if d := l.Loads["car"].Total.Sum() - want; math.Abs(d) > 0.01 {
		t.Errorf("total %.3f Wh, integrated %.3f Wh", l.Loads["car"].Total.Sum(), want)
	}
}

// REQ-IMPORT-CONSERVATION-001.C1:
// A reading received before the baseline's is not usable for settling.
func TestMeterReadingOlderThanBaselineIsNotUsable(t *testing.T) {
	var l core.Ledger
	l = varAccount(l, varTick{at: 0, readAt: 0, drawW: lagDrawW, value: 1000})
	l = varAccount(l, varTick{at: 10 * time.Second, readAt: 10 * time.Second, drawW: lagDrawW, value: 1000 + lagWh(10*time.Second)})
	b := l.Meters["car"]
	l = varAccount(l, varTick{at: 20 * time.Second, readAt: 5 * time.Second, drawW: lagDrawW, value: 1000 + lagWh(5*time.Second) + 400})
	if got := l.Meters["car"]; got.Wh != b.Wh || !got.ReadAt.Equal(b.ReadAt) || got.AccountedWh != b.AccountedWh {
		t.Errorf("an older reading moved the baseline: %+v -> %+v", b, got)
	}
	if imp := impWh(l); imp > 0.01 {
		t.Errorf("an older reading booked %.3f Wh of import", imp)
	}
}

// REQ-IMPORT-CONSERVATION-001.C1:
// After a gap the first reading anchors on the interval actually integrated:
// with the load unobserved nothing is double counted.
func TestMeterFirstReadingAfterResetAnchorsOnIntegratedInterval(t *testing.T) {
	var l core.Ledger
	l = varAccount(l, varTick{at: 0, readAt: 0, drawW: lagDrawW, value: 1000, noMeter: true})
	// first decision with a reading received 5 s before it: no baseline yet
	l = varAccount(l, varTick{at: 10 * time.Second, readAt: 5 * time.Second, drawW: lagDrawW, value: 1000 + lagWh(5*time.Second)})
	l = varAccount(l, varTick{at: 20 * time.Second, readAt: 15 * time.Second, drawW: lagDrawW, value: 1000 + lagWh(15*time.Second)})
	l = varAccount(l, varTick{at: 30 * time.Second, readAt: 25 * time.Second, drawW: lagDrawW, value: 1000 + lagWh(25*time.Second)})
	if imp := impWh(l); imp > 0.01 {
		t.Errorf("import %.3f Wh after the first reading", imp)
	}
	if d := l.Loads["car"].Total.Sum() - lagWh(30*time.Second); math.Abs(d) > 1 {
		t.Errorf("total %.3f Wh, want %.3f", l.Loads["car"].Total.Sum(), lagWh(30*time.Second))
	}
}

// gapRecovery runs a load observed for a minute at lagDrawW, lost for 30 s,
// then observed again with the only reading received during the loss, 5 s
// before the last lost decision; a second reading arrives 10 s after recovery.
// It gives the ledger at the recovery decision and after the second reading.
func gapRecovery(t *testing.T) (atRecovery, after core.Ledger) {
	t.Helper()
	tick := func(l core.Ledger, at, readAt time.Duration, lost bool) core.Ledger {
		now := At(at)
		in := Fresh(now)
		in.LoadDraw = R(lagDrawW, now)
		if lost {
			in.LastReport = time.Time{}
		}
		ll := core.LedgerLoad{Name: "car", Cfg: Cfg, In: in, Next: core.State{DrawW: lagDrawW, DrawSeen: true}}
		ll.Energy = R(1000+lagWh(readAt)+500, At(readAt)) // the gap's 500 Wh beyond measured power is import
		if readAt < 60*time.Second {
			ll.Energy = R(1000+lagWh(readAt), At(readAt))
		}
		l.MaxUnaccounted = 5
		return core.Account(l, Cfg.Site, site.Inputs{Grid: R(-1000, now)}, []core.LedgerLoad{ll}, time.Minute, time.UTC, now)
	}
	var l core.Ledger
	for at := time.Duration(0); at <= 60*time.Second; at += 10 * time.Second {
		l = tick(l, at, at, false)
	}
	for at := 70 * time.Second; at <= 90*time.Second; at += 10 * time.Second {
		l = tick(l, at, 60*time.Second, true)
	}
	// the reading was received at 85 s, before the 90 s decision, while lost
	atRecovery = tick(l, 100*time.Second, 85*time.Second, false)
	after = tick(atRecovery, 110*time.Second, 110*time.Second, false)
	return
}

// REQ-UNOBSERVED-ENERGY-001.C1, REQ-UNOBSERVED-ENERGY-001.C2,
// JRN-REVIEW-ENERGY-001.C2: a reading fresh by the bound, received during a gap
// before the previous decision, closes the gap at the first observed decision,
// as the ledger did before meter lag was anchored at the reading's instant.
// The figures below were taken by running this scenario against origin/main's
// ledger: the gap closes at the 100 s decision with nothing covered, nothing
// intended and nothing unaccounted, and after the next reading the load's
// total is 729.1667 Wh with 562.5 Wh import, all unintended. The only
// difference is that the closing decision books the 20.8333 Wh of draw
// integrated since the previous decision (552.0833 Wh of import, main 531.25),
// which main left to the next reading to book as import.
func TestGapClosesOnAReadingReceivedDuringIt(t *testing.T) {
	r, a := gapRecovery(t)
	m := r.Meters["car"]
	if !m.Valid || m.Wh != 1000+lagWh(85*time.Second)+500 || !m.At.Equal(At(100*time.Second)) || m.GapCoveredWh != 0 {
		t.Fatalf("gap not closed at the first observed decision: %+v", m)
	}
	c := r.Loads["car"].Total
	if len(r.Unaccounted) != 0 || c.IntendedWh != 0 || math.Abs(c.UnintendedWh-552.0833) > 0.001 {
		t.Errorf("at closure: intended %.4f unintended %.4f unaccounted %d, want 0, 552.0833, 0", c.IntendedWh, c.UnintendedWh, len(r.Unaccounted))
	}
	ca := a.Loads["car"].Total
	if ca.IntendedWh != 0 || math.Abs(ca.UnintendedWh-562.5) > 0.001 || math.Abs(ca.Sum()-729.1667) > 0.001 {
		t.Errorf("after the next reading: intended %.4f unintended %.4f total %.4f, main gives 0, 562.5, 729.1667", ca.IntendedWh, ca.UnintendedWh, ca.Sum())
	}
}

// JRN-REVIEW-ENERGY-001.C2, REQ-IMPORT-CONSERVATION-001.C1: a reading received
// exactly at the previous decision, first seen at the next, is settled there
// and books no import.
func TestMeterReadingReceivedAtThePreviousDecisionIsSettledNext(t *testing.T) {
	var l core.Ledger
	l = varAccount(l, varTick{at: 0, readAt: 0, drawW: lagDrawW, value: 1000})
	l = varAccount(l, varTick{at: 10 * time.Second, drawW: lagDrawW, noMeter: true})
	l = varAccount(l, varTick{at: 20 * time.Second, readAt: 10 * time.Second, drawW: lagDrawW, value: 1000 + lagWh(10*time.Second)})
	if m := l.Meters["car"]; !m.ReadAt.Equal(At(10 * time.Second)) {
		t.Fatalf("reading received at the previous decision not settled: %+v", m)
	}
	l = varAccount(l, varTick{at: 30 * time.Second, readAt: 30 * time.Second, drawW: lagDrawW, value: 1000 + lagWh(30*time.Second)})
	if imp := impWh(l); imp > 0.01 {
		t.Errorf("import %.3f Wh", imp)
	}
	if d := l.Loads["car"].Total.Sum() - lagWh(30*time.Second); math.Abs(d) > 0.01 {
		t.Errorf("total %.3f Wh, want %.3f", l.Loads["car"].Total.Sum(), lagWh(30*time.Second))
	}
}
