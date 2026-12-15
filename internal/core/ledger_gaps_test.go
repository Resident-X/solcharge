package core_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	. "github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// gapTick is one decision of the load "car" at At(at): it draws drawW, its
// device meter reads meterWh (no reading when noMeter), it is in a forced run
// of forcedW when that is above zero, and its link is lost when lost.
type gapTick struct {
	at       time.Duration
	drawW    float64
	meterWh  float64
	noMeter  bool
	stale    bool // the meter's reading is old, past its freshness bound
	forcedW  float64
	lost     bool
	max      int
	batteryW float64 // a site battery's discharge, declared when not zero
}

func account(prev core.Ledger, g gapTick) core.Ledger {
	now := At(g.at)
	in := Fresh(now)
	in.LoadDraw = R(g.drawW, now)
	if g.forcedW > 0 {
		in.Request = core.Request{Kind: core.RequestForced, W: g.forcedW}
	}
	if g.lost {
		in.LastReport = time.Time{}
	}
	ll := core.LedgerLoad{Name: "car", Cfg: Cfg, In: in, Next: core.State{DrawW: g.drawW, DrawSeen: true}}
	if !g.noMeter {
		ll.Energy = R(g.meterWh, now)
		if g.stale {
			ll.Energy = R(g.meterWh, now.Add(-24*time.Hour))
		}
	}
	if prev.MaxUnaccounted == 0 {
		prev.MaxUnaccounted = g.max
	}
	sc, si := Cfg.Site, site.Inputs{Grid: R(0, now)}
	if g.batteryW != 0 {
		sc.BatteryDeclared, si.Battery = true, R(g.batteryW, now)
	}
	return core.Account(prev, sc, si, []core.LedgerLoad{ll}, time.Minute, time.UTC, now)
}

// steady runs the load at drawW for n ticks 10 s apart from at, with a meter
// that agrees with the integrated power, and gives the ledger and the meter
// reading at the end.
func steady(prev core.Ledger, at time.Duration, meter float64, n int, drawW, forcedW float64) (core.Ledger, time.Duration, float64) {
	l := prev
	for i := 0; i < n; i++ {
		if i > 0 || !prev.At.IsZero() {
			meter += drawW * 10 / 3600
		}
		l = account(l, gapTick{at: at, drawW: drawW, meterWh: meter, forcedW: forcedW})
		at += 10 * time.Second
	}
	return l, at, meter
}

// restarted is the ledger after a restart: written out as the state file
// holds it and restored.
func restarted(t *testing.T, l core.Ledger) core.Ledger {
	t.Helper()
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	var saved core.Ledger
	if err := json.Unmarshal(b, &saved); err != nil {
		t.Fatal(err)
	}
	return core.Restore(saved, 5, 5, []string{"car"})
}

func neverBack(t *testing.T, was, now core.Ledger) {
	t.Helper()
	for n, w := range was.Loads {
		g := now.Loads[n]
		for what, d := range map[string][2]float64{
			"solar": {w.Total.SolarWh, g.Total.SolarWh}, "intended": {w.Total.IntendedWh, g.Total.IntendedWh},
			"unintended": {w.Total.UnintendedWh, g.Total.UnintendedWh}, "missed": {w.TotalLosses.MissedWh, g.TotalLosses.MissedWh},
		} {
			if d[1] < d[0]-tol {
				t.Errorf("%s total of %s went backwards: %.6f to %.6f", what, n, d[0], d[1])
			}
		}
	}
}

func bindingsClose(t *testing.T, l core.Ledger) {
	t.Helper()
	var sum float64
	for _, w := range l.Loads["car"].TotalLosses.UnintendedByBinding {
		sum += w
	}
	near(t, "per-binding unintended import", sum, l.Loads["car"].Total.UnintendedWh)
}

// REQ-UNOBSERVED-ENERGY-001.C1, REQ-UNOBSERVED-ENERGY-001.C2: after a restart
// the load's total rises by the meter's increase over the gap, as import and
// never solar, filed under the fail-safe binding.
func TestRestartGapFollowsMeterAsUnintendedImport(t *testing.T) {
	l, at, meter := steady(core.Ledger{}, 0, 100, 6, 1000, 0)
	before := l.Loads["car"].Total
	r := restarted(t, l)
	gap := 3 * time.Hour
	meter += 1500 // drawn while the system was down
	r = account(r, gapTick{at: at + gap, drawW: 1000, meterWh: meter})
	if got := r.Loads["car"].Total.Sum(); got != before.Sum() {
		t.Fatalf("the first decision after a restart changed the total: %.6f to %.6f", before.Sum(), got)
	}
	meter += 1000 * 10 / 3600.0
	r = account(r, gapTick{at: at + gap + 10*time.Second, drawW: 1000, meterWh: meter})
	got := r.Loads["car"].Total
	near(t, "total's rise", got.Sum()-before.Sum(), 1500+wh(1000))
	near(t, "solar's rise", got.SolarWh-before.SolarWh, wh(1000))
	near(t, "intended import", got.IntendedWh-before.IntendedWh, 0)
	near(t, "fail-safe unintended import", r.Loads["car"].TotalLosses.UnintendedByBinding[core.BindingFailSafe]-
		l.Loads["car"].TotalLosses.UnintendedByBinding[core.BindingFailSafe], 1500)
	near(t, "site total's rise", r.Site.Total.Sum()-l.Site.Total.Sum(), 1500+wh(1000))
	bindingsClose(t, r)
	neverBack(t, l, r)
}

// REQ-UNOBSERVED-ENERGY-001.C2: the gap's energy is intended only up to the
// lesser of the guaranteed draw before and after, times the gap, and only when
// both are non-zero.
func TestRestartGapIntendedOnlyUpToGuaranteedDrawInForce(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after float64
		wantIntended  float64
	}{
		{"lesser of the two", 2000, 3000, 2000},
		{"lesser of the two, other way", 4000, 1600, 1600},
		{"none before", 0, 2000, 0},
		{"none after", 2000, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, at, meter := steady(core.Ledger{}, 0, 0, 4, 1000, tc.before)
			r := restarted(t, l)
			base := r.Loads["car"].Total
			meter += 3000
			r = account(r, gapTick{at: at + time.Hour, drawW: 1000, meterWh: meter, forcedW: tc.after})
			meter += wh(1000)
			r = account(r, gapTick{at: at + time.Hour + 10*time.Second, drawW: 1000, meterWh: meter, forcedW: tc.after})
			got := r.Loads["car"].Total
			// The cap is the lesser guaranteed draw times the gap, from the
			// load's last observed decision to the one that settles it.
			gapH := (time.Hour + 20*time.Second).Hours()
			near(t, "intended import", got.IntendedWh-base.IntendedWh, min(3000, tc.wantIntended*gapH))
			near(t, "total's rise", got.Sum()-base.Sum(), 3000+wh(1000))
			bindingsClose(t, r)
		})
	}
}

// REQ-UNOBSERVED-ENERGY-001.C1: a lost link is a gap too, and its unintended
// import is filed under the lost-link binding.
func TestLostLinkGapFollowsMeterUnderLostBinding(t *testing.T) {
	l, at, meter := steady(core.Ledger{}, 0, 0, 4, 1000, 0)
	for i := 0; i < 3; i++ {
		l = account(l, gapTick{at: at, drawW: 1000, lost: true})
		at += 10 * time.Minute
	}
	meter += 900
	r := account(l, gapTick{at: at, drawW: 1000, meterWh: meter})
	meter += wh(1000)
	r = account(r, gapTick{at: at + 10*time.Second, drawW: 1000, meterWh: meter})
	near(t, "lost-link unintended import", r.Loads["car"].TotalLosses.UnintendedByBinding[core.BindingLost], 900)
	near(t, "total's rise", r.Loads["car"].Total.Sum()-l.Loads["car"].Total.Sum(), 900+wh(1000))
	bindingsClose(t, r)
	neverBack(t, l, r)
}

// REQ-RECORDS-PERSIST-001.C2, REQ-UNOBSERVED-ENERGY-001.C3: a meter reading
// below the last one takes a new baseline, adds nothing for that stretch and
// is reported as an interval that could not be accounted.
func TestMeterResetTakesNewBaselineAndIsReported(t *testing.T) {
	l, at, _ := steady(core.Ledger{}, 0, 5000, 4, 1000, 0)
	was := l.Loads["car"].Total.Sum()
	baselineAt := At(at - 10*time.Second)
	r := account(l, gapTick{at: at, drawW: 1000, meterWh: 3})
	near(t, "total's rise over a reset", r.Loads["car"].Total.Sum()-was, wh(1000))
	if len(r.Unaccounted) != 1 {
		t.Fatalf("unaccounted = %v, want one interval", r.Unaccounted)
	}
	if u := r.Unaccounted[0]; u.Load != "car" || !u.Start.Equal(baselineAt) || !u.End.Equal(At(at)) || u.Reason != core.ReasonReset {
		t.Errorf("unaccounted = %+v, want car from %v to %v: %s", u, baselineAt, At(at), core.ReasonReset)
	}
	// The new baseline is followed from here.
	r = account(r, gapTick{at: at + 10*time.Second, drawW: 1000, meterWh: 3 + wh(1000) + 50})
	near(t, "import after the new baseline", r.Loads["car"].TotalLosses.UnintendedByBinding[core.BindingFailSafe], 50)
	neverBack(t, l, r)
}

// REQ-RECORDS-PERSIST-001.C2: where the integrated power exceeds the meter's
// increase no class is reduced; the shortfall is a credit against later
// residual, so the total follows the meter and never goes backwards.
func TestShortfallIsCreditedAgainstLaterResidual(t *testing.T) {
	l, at, meter := steady(core.Ledger{}, 0, 0, 2, 1000, 0)
	was := l
	start := l.Loads["car"].Total.Sum()
	for i := 0; i < 3; i++ { // the meter stands still while power integrates
		l = account(l, gapTick{at: at, drawW: 1000, meterWh: meter})
		neverBack(t, was, l)
		was = l
		at += 10 * time.Second
	}
	near(t, "total while the meter stands still", l.Loads["car"].Total.Sum()-start, 3*wh(1000))
	meter += 20
	l = account(l, gapTick{at: at, drawW: 1000, meterWh: meter})
	near(t, "total follows the meter", l.Loads["car"].Total.Sum()-start, 20)
	neverBack(t, was, l)
}

// REQ-UNOBSERVED-ENERGY-001.C3: for a device type with no cumulative reading,
// the interval of a gap is reported with its start and end, in a list of the
// configured length.
func TestGapWithoutMeterIsReportedInBoundedList(t *testing.T) {
	var l core.Ledger
	var at time.Duration
	for i := 0; i < 3; i++ {
		l = account(l, gapTick{at: at, drawW: 1000, noMeter: true})
		at += 10 * time.Second
	}
	for i := 0; i < 4; i++ {
		lastSeen := l.Meters["car"].LastSeen
		for _, lost := range []bool{true, true, false, false} {
			l = account(l, gapTick{at: at, drawW: 1000, noMeter: true, lost: lost, max: 3})
			at += 10 * time.Second
		}
		if lastSeen.IsZero() {
			t.Fatal("no last seen")
		}
		at += time.Hour
		l = account(l, gapTick{at: at, drawW: 1000, noMeter: true, max: 3})
		at += 10 * time.Second
	}
	if len(l.Unaccounted) != 3 {
		t.Fatalf("unaccounted has %d intervals, want the configured 3: %v", len(l.Unaccounted), l.Unaccounted)
	}
	for _, u := range l.Unaccounted {
		if !u.End.After(u.Start) || u.Load != "car" || u.Reason != core.ReasonNoReading {
			t.Errorf("unaccounted interval %+v lacks its start, end or reason", u)
		}
	}
	for i := 1; i < len(l.Unaccounted); i++ {
		if l.Unaccounted[i].Start.Before(l.Unaccounted[i-1].End) {
			t.Errorf("the list is not the newest last: %v", l.Unaccounted)
		}
	}
}

// REQ-UNOBSERVED-ENERGY-001.C1, .C3: a metered load's gap with no usable reading
// yet stays open, and the first usable reading settles the whole gap from the
// meter once: nothing is reported for a stretch the meter then accounts.
func TestOpenGapIsSettledOnceFromTheFirstUsableReading(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stale bool
	}{{"no reading", false}, {"stale reading", true}} {
		t.Run(tc.name, func(t *testing.T) {
			l, at, meter := steady(core.Ledger{}, 0, 0, 3, 1000, 0)
			r := restarted(t, l)
			before := r.Loads["car"].Total.Sum()
			for i := 0; i < 4; i++ {
				r = account(r, gapTick{at: at + time.Hour, drawW: 1000, meterWh: meter, noMeter: !tc.stale, stale: tc.stale})
				at += 10 * time.Second
			}
			if len(r.Unaccounted) != 0 {
				t.Fatalf("reported a gap the meter still covers: %v", r.Unaccounted)
			}
			meter += 1200
			r = account(r, gapTick{at: at + time.Hour, drawW: 1000, meterWh: meter})
			if len(r.Unaccounted) != 0 {
				t.Fatalf("reported a gap the meter accounted: %v", r.Unaccounted)
			}
			near(t, "fail-safe import from the whole gap", r.Loads["car"].TotalLosses.UnintendedByBinding[core.BindingFailSafe], 1200-4*wh(1000))
			if got := r.Loads["car"].Total.Sum(); got < before+1200 {
				t.Errorf("total %.3f did not take the gap's energy", got)
			}
			bindingsClose(t, r)
			neverBack(t, l, r)
		})
	}
}

// REQ-UNOBSERVED-ENERGY-001.C1: a lost link stays a lost-link gap across ticks
// with no usable reading.
func TestOpenLostGapKeepsItsBinding(t *testing.T) {
	l, at, meter := steady(core.Ledger{}, 0, 0, 4, 1000, 0)
	for i := 0; i < 3; i++ {
		l = account(l, gapTick{at: at, drawW: 1000, lost: true})
		at += 10 * time.Minute
	}
	r := account(l, gapTick{at: at, drawW: 1000, noMeter: true})
	meter += 900
	r = account(r, gapTick{at: at + 10*time.Second, drawW: 1000, meterWh: meter})
	if len(r.Unaccounted) != 0 {
		t.Fatalf("reported an accounted gap: %v", r.Unaccounted)
	}
	near(t, "lost-link import", r.Loads["car"].TotalLosses.UnintendedByBinding[core.BindingLost], 900-wh(1000))
	bindingsClose(t, r)
}

// REQ-UNOBSERVED-ENERGY-001.C3: a reset during an open gap is reported once,
// from the gap's start, with nothing booked from the meter.
func TestResetDuringOpenGapIsReportedOnce(t *testing.T) {
	l, at, _ := steady(core.Ledger{}, 0, 5000, 3, 1000, 0)
	seen := l.Meters["car"].LastSeen
	r := restarted(t, l)
	r = account(r, gapTick{at: at + time.Hour, drawW: 1000, noMeter: true})
	r = account(r, gapTick{at: at + time.Hour + 10*time.Second, drawW: 1000, meterWh: 3})
	if len(r.Unaccounted) != 1 || !r.Unaccounted[0].Start.Equal(seen) || r.Unaccounted[0].Reason != core.ReasonReset {
		t.Fatalf("unaccounted = %v, want one reset interval from %v", r.Unaccounted, seen)
	}
	r = account(r, gapTick{at: at + time.Hour + 20*time.Second, drawW: 1000, meterWh: 3 + wh(1000)})
	if len(r.Unaccounted) != 1 {
		t.Fatalf("a later tick reported again: %v", r.Unaccounted)
	}
	near(t, "no import from a reset gap", r.Loads["car"].TotalLosses.UnintendedByBinding[core.BindingFailSafe], 0)
	neverBack(t, l, r)
}

// REQ-RECORDS-PERSIST-001.C2, REQ-UNOBSERVED-ENERGY-001.C1: a restart while a gap
// is open resumes it from the saved baseline and settles it once.
func TestRestartWhileGapOpenStillSettlesOnce(t *testing.T) {
	l, at, meter := steady(core.Ledger{}, 0, 0, 3, 1000, 0)
	r := restarted(t, l)
	r = account(r, gapTick{at: at + time.Hour, drawW: 1000, noMeter: true})
	r = restarted(t, r)
	meter += 700
	r = account(r, gapTick{at: at + 2*time.Hour, drawW: 1000, meterWh: meter})
	meter += wh(1000)
	r = account(r, gapTick{at: at + 2*time.Hour + 10*time.Second, drawW: 1000, meterWh: meter})
	if len(r.Unaccounted) != 0 {
		t.Fatalf("reported an accounted gap: %v", r.Unaccounted)
	}
	near(t, "import over both restarts", r.Loads["car"].TotalLosses.UnintendedByBinding[core.BindingFailSafe], 700)
	bindingsClose(t, r)
}

// lostGap runs one gap of a load with no cumulative reading, in decisions 10 s
// apart: observed at base (a gap that follows another begins at the decision
// that ended it), lost from base+10 s, observed again at base+30 s. It returns
// the ledger and the interval the gap spans, from the last decision that
// observed the load to the first that observed it again.
func lostGap(l core.Ledger, base time.Duration, max int) (core.Ledger, core.Interval) {
	if l.At.IsZero() { // the first decision only begins the load's record
		l = account(l, gapTick{at: base - 10*time.Second, drawW: 1000, noMeter: true, max: max})
		l = account(l, gapTick{at: base, drawW: 1000, noMeter: true})
	}
	l = account(l, gapTick{at: base + 10*time.Second, drawW: 1000, noMeter: true, lost: true})
	l = account(l, gapTick{at: base + 20*time.Second, drawW: 1000, noMeter: true, lost: true})
	l = account(l, gapTick{at: base + 30*time.Second, drawW: 1000, noMeter: true})
	return l, core.Interval{Load: "car", Start: At(base), End: At(base + 30*time.Second), Reason: core.ReasonNoReading}
}

func sameInterval(a, b core.Interval) bool {
	return a.Load == b.Load && a.Reason == b.Reason && a.Start.Equal(b.Start) && a.End.Equal(b.End)
}

// REQ-UNOBSERVED-ENERGY-001.C3: the interval reported for a gap carries its
// actual start, the last decision that observed the load, and its end, the
// first that observed it again, for a lost link and for a restart alike.
// Swapping the two, or reporting the settling decision as both, fails.
func TestReportedGapIntervalIsTheGapsActualStartAndEnd(t *testing.T) {
	l, want := lostGap(core.Ledger{}, time.Minute, 3)
	if len(l.Unaccounted) != 1 || !sameInterval(l.Unaccounted[0], want) {
		t.Errorf("lost link: unaccounted = %+v, want exactly %+v", l.Unaccounted, want)
	}

	var m core.Ledger
	for i := 0; i < 3; i++ {
		m = account(m, gapTick{at: time.Duration(i) * 10 * time.Second, drawW: 1000, noMeter: true})
	}
	m = restarted(t, m)
	m = account(m, gapTick{at: time.Hour, drawW: 1000, noMeter: true})
	m = account(m, gapTick{at: time.Hour + 10*time.Second, drawW: 1000, noMeter: true}) // the first decision after a gap is the one that is not integrated
	wantRestart := core.Interval{Load: "car", Start: At(20 * time.Second), End: At(time.Hour + 10*time.Second), Reason: core.ReasonNoReading}
	if len(m.Unaccounted) != 1 || !sameInterval(m.Unaccounted[0], wantRestart) {
		t.Errorf("restart: unaccounted = %+v, want exactly %+v", m.Unaccounted, wantRestart)
	}
}

// REQ-UNOBSERVED-ENERGY-001.C3: the list of reported intervals keeps exactly
// the configured number, the newest last: the gaps up to that number are all
// kept, and the next one evicts exactly the oldest and nothing else. An
// off-by-one in the length, or evicting the newest, fails.
func TestUnaccountedListKeepsExactlyTheConfiguredNumberOfGaps(t *testing.T) {
	const max = 3
	var l core.Ledger
	var want []core.Interval
	for i := 0; i < max+2; i++ {
		var gap core.Interval
		l, gap = lostGap(l, time.Minute+time.Duration(i)*30*time.Second, max)
		want = append(want, gap)
		kept := want
		if len(kept) > max {
			kept = kept[len(kept)-max:]
		}
		if len(l.Unaccounted) != len(kept) {
			t.Fatalf("after %d gaps the list has %d intervals, want %d: %+v", i+1, len(l.Unaccounted), len(kept), l.Unaccounted)
		}
		for j := range kept {
			if !sameInterval(l.Unaccounted[j], kept[j]) {
				t.Errorf("after %d gaps entry %d is %+v, want %+v", i+1, j, l.Unaccounted[j], kept[j])
			}
		}
	}
}

// REQ-UNOBSERVED-ENERGY-001.C3, REQ-RECORDS-PERSIST-001.C2: the intervals
// reported for a device with no cumulative reading are kept in the saved
// record, so after a restart the list still holds them, unchanged and in
// order, ahead of the restart's own gap. A record that dropped the list fails.
func TestReportedGapsOfAMeterlessDeviceSurviveARestart(t *testing.T) {
	var l core.Ledger
	var want []core.Interval
	for i := 0; i < 2; i++ {
		var gap core.Interval
		l, gap = lostGap(l, time.Minute+time.Duration(i)*30*time.Second, 5)
		want = append(want, gap)
	}
	r := restarted(t, l)
	if len(r.Unaccounted) != len(want) {
		t.Fatalf("after the restart the list has %d intervals, want the %d saved: %+v", len(r.Unaccounted), len(want), r.Unaccounted)
	}
	r = account(r, gapTick{at: 2 * time.Hour, drawW: 1000, noMeter: true})
	r = account(r, gapTick{at: 2*time.Hour + 10*time.Second, drawW: 1000, noMeter: true})
	if len(r.Unaccounted) != len(want)+1 {
		t.Fatalf("after the restart's own gap the list has %d intervals, want %d: %+v", len(r.Unaccounted), len(want)+1, r.Unaccounted)
	}
	for i := range want {
		if !sameInterval(r.Unaccounted[i], want[i]) {
			t.Errorf("saved entry %d is %+v after the restart, want %+v", i, r.Unaccounted[i], want[i])
		}
	}
	if last := r.Unaccounted[len(want)]; !last.End.Equal(At(2*time.Hour+10*time.Second)) || !last.Start.Equal(At(2*time.Minute)) {
		t.Errorf("the restart's gap is %+v, want from the last decision before it", last)
	}
}

// lostRun is a lost-link gap of the load "car" after a steady forced run of
// 2000 W: a lost decision every 10 minutes from its last observed one, the
// forced guarantee at decision i given by guarantee[i] (a lapse is a zero),
// settled 10 s after the last by a decision whose guarantee is after, with
// 3000 Wh on the meter over the gap. A decision 10 s later closes the
// interval. The system restarts after decision restartAfter (none when
// negative), with forget applied to the saved ledger first. It gives the
// ledger before the gap and the one after.
func lostRun(t *testing.T, guarantee []float64, after float64, restartAfter int, forget func(*core.Meter)) (core.Ledger, core.Ledger) {
	t.Helper()
	l, at, meter := steady(core.Ledger{}, 0, 0, 4, 1000, 2000)
	before := l
	at += 10*time.Minute - 10*time.Second // 10 minutes after the last observed decision
	for i, g := range guarantee {
		l = account(l, gapTick{at: at, drawW: 1000, lost: true, forcedW: g})
		if i == restartAfter {
			if forget != nil {
				m := l.Meters["car"]
				forget(&m)
				l.Meters["car"] = m
			}
			l = restarted(t, l)
		}
		at += 10 * time.Minute
	}
	at -= 10*time.Minute - 10*time.Second
	meter += 3000 + wh(1000)
	r := account(l, gapTick{at: at, drawW: 1000, meterWh: meter, forcedW: after})
	meter += wh(1000)
	r = account(r, gapTick{at: at + 10*time.Second, drawW: 1000, meterWh: meter, forcedW: after})
	return before, r
}

// wantGapIntended is the energy a gap's guarantee covers: the last observed
// guarantee (2000 W) for the first 10 minutes, each lost decision's for the 10
// minutes after it and the last one's for the 10 s to the settling decision,
// capped by the 3000 Wh the meter showed.
func wantGapIntended(guarantee ...float64) float64 {
	w := 2000.0
	for i, g := range guarantee {
		if i == len(guarantee)-1 {
			w += g / 60
		} else {
			w += g
		}
	}
	return min(3000, w/6)
}

func checkGapFigures(t *testing.T, before, r core.Ledger, wantIntended float64, binding core.Binding) {
	t.Helper()
	b, a := before.Loads["car"], r.Loads["car"]
	near(t, "intended import", a.Total.IntendedWh-b.Total.IntendedWh, wantIntended)
	near(t, "total's rise", a.Total.Sum()-b.Total.Sum(), 3000+2*wh(1000))
	near(t, "solar's rise", a.Total.SolarWh-b.Total.SolarWh, 2*wh(1000))
	near(t, "unintended import under the gap's binding", a.TotalLosses.UnintendedByBinding[binding], 3000-wantIntended)
	bindingsClose(t, r)
	neverBack(t, before, r)
}

// REQ-UNOBSERVED-ENERGY-001.C2: a guarantee that lapses at a
// decision inside a lost-link gap is credited only for the time it was in
// force, the rest is unintended import under the lost-link binding, never
// solar.
func TestLapseInsideGapCreditsOnlyTheTimeInForce(t *testing.T) {
	for _, tc := range []struct {
		name      string
		guarantee []float64
	}{
		{"lapses at the second decision and stays lapsed (the probe)", []float64{2000, 0, 0, 0}},
		{"lapses and returns inside the gap", []float64{2000, 0, 2000, 2000}},
		{"steady across the gap keeps its figures", []float64{2000, 2000, 2000, 2000}},
		{"covered at every decision up to the settling one", []float64{2000, 2000}},
		{"lapsed at the first decision", []float64{0, 0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, r := lostRun(t, tc.guarantee, 2000, -1, nil)
			checkGapFigures(t, before, r, wantGapIntended(tc.guarantee...), core.BindingLost)
		})
	}
	// boundary: the settling decision's own guarantee starts the next
	// interval, not the gap, so it neither adds to nor takes from the gap
	for _, after := range []float64{0, 2000, 5000} {
		before, r := lostRun(t, []float64{2000, 0, 0}, after, -1, nil)
		checkGapFigures(t, before, r, wantGapIntended(2000, 0, 0), core.BindingLost)
	}
}

// REQ-UNOBSERVED-ENERGY-001.C2: a lapse seen before a
// restart in the middle of a gap is still counted after it, from the state
// file; one written before the record existed falls back to the lesser of the
// guarantee before and after.
func TestLapseBeforeARestartInTheGapIsStillCounted(t *testing.T) {
	// the lapse is at the second decision and the system restarts after it
	before, r := lostRun(t, []float64{2000, 0, 2000, 2000}, 2000, 1, nil)
	checkGapFigures(t, before, r, wantGapIntended(2000, 0, 0, 2000), core.BindingFailSafe)
	// near miss: a guarantee steady across a restart in the middle is credited
	// as if there had been none
	before, r = lostRun(t, []float64{2000, 2000, 2000, 2000}, 2000, 1, nil)
	checkGapFigures(t, before, r, wantGapIntended(2000, 2000, 2000, 2000), core.BindingFailSafe)
	// boundary: a file without the in-gap record keeps the lesser of the
	// guarantee before and after over the whole gap
	before, r = lostRun(t, []float64{2000, 0, 2000, 2000}, 2000, 1, func(m *core.Meter) {
		m.GapAt, m.GapGuaranteedW, m.GapCoveredWh = time.Time{}, 0, 0
	})
	checkGapFigures(t, before, r, min(3000, 2000.0*(40+1.0/6)/60), core.BindingFailSafe)
}

// staleRun is a gap whose in-gap decisions are observed but cannot settle it:
// after a steady forced run of 2000 W, the load is not observed until 10
// minutes after its last decision (lost, with the forced 2000 W still in
// force) unless the first decision is observed (lostFirst false), then n
// observed decisions 10 s apart with the meter stale and forced power
// forcedW, then a usable reading 4000 Wh up. restartAfter restarts the system
// after the i-th stale decision (none when negative). With retick each stale
// decision is accounted twice with identical readings. It gives the ledger
// before the gap and the one after.
func staleRun(t *testing.T, lostFirst bool, n int, forcedW float64, restartAfter int, retick bool) (core.Ledger, core.Ledger) {
	t.Helper()
	l, at, meter := steady(core.Ledger{}, 0, 0, 4, 1000, 2000)
	before := l
	at += 10*time.Minute - 10*time.Second
	if lostFirst {
		l = account(l, gapTick{at: at, drawW: 1000, lost: true, forcedW: 2000})
		at += 10 * time.Second
	}
	for i := 0; i < n; i++ {
		tick := gapTick{at: at, drawW: 1000, stale: true, meterWh: meter, forcedW: forcedW}
		l = account(l, tick)
		if retick {
			l = account(l, tick)
		}
		if i == restartAfter {
			l = restarted(t, l)
		}
		at += 10 * time.Second
	}
	meter += 4000
	return before, account(l, gapTick{at: at, drawW: 1000, meterWh: meter})
}

func stale(t *testing.T, before, r core.Ledger, wantIntended float64, binding core.Binding) {
	t.Helper()
	b, a := before.Loads["car"], r.Loads["car"]
	near(t, "intended import", a.Total.IntendedWh-b.Total.IntendedWh, wantIntended)
	solar := a.Total.SolarWh - b.Total.SolarWh
	// Never solar: the meter's 4000 Wh is the whole rise, and solar takes only
	// what the measured 1000 W gave over at most 41 minutes (about 683 Wh).
	if solar > 700 {
		t.Errorf("solar rose by %.1f Wh: unobserved energy was booked as solar", solar)
	}
	near(t, "total's rise", a.Total.Sum()-b.Total.Sum(), 4000)
	near(t, "unintended import under the gap's binding", a.TotalLosses.UnintendedByBinding[binding], 4000-solar-wantIntended)
	bindingsClose(t, r)
	neverBack(t, before, r)
}

// REQ-UNOBSERVED-ENERGY-001.C2: a lapse at an observed
// decision whose meter reading cannot settle the gap is booked like one at an
// unobserved decision, through the same stretch bookkeeping.
func TestLapseAtObservedStaleDecisionsInsideGapIsCounted(t *testing.T) {
	// the reviewer's scenario: 2000 W lost stretch, then 30 minutes of
	// observed stale decisions with no guarantee: 10 minutes at 2000 W and the
	// lost decision's 10 s, not the 40 minutes the last lost decision held
	before, r := staleRun(t, true, 180, 0, -1, false)
	want := 2000.0 * (10*60 + 10) / 3600
	stale(t, before, r, want, core.BindingLost)
	// the same sequence with each decision re-ticked on identical readings
	// does not change a figure
	before2, r2 := staleRun(t, true, 180, 0, -1, true)
	stale(t, before2, r2, want, core.BindingLost)
	// near miss: a guarantee that holds through the stale decisions is
	// credited for all of it
	before, r = staleRun(t, true, 180, 2000, -1, false)
	stale(t, before, r, 2000.0*(10*60+10+1800)/3600, core.BindingLost)
	// boundary: one observed stale decision with no guarantee
	before, r = staleRun(t, true, 1, 0, -1, false)
	stale(t, before, r, want, core.BindingLost)
	// no lost decision before the stale ones: the guarantee before the gap
	// covers up to the first decision, none after
	before, r = staleRun(t, false, 180, 0, -1, false)
	stale(t, before, r, 2000.0*10*60/3600, core.BindingFailSafe)
}

// REQ-UNOBSERVED-ENERGY-001.C2: a restart's downtime
// credits the lesser guarantee before and after, an observed stale decision
// after it books the lapse once, and a restart in the middle of stale
// decisions keeps what they recorded.
func TestLapseAfterARestartAtObservedStaleDecisionsIsCounted(t *testing.T) {
	// restart right away: 10 minutes of downtime, first decision lapsed
	// first decision after a restart is observed and stale (lapsed)
	l, at, meter := steady(core.Ledger{}, 0, 0, 4, 1000, 2000)
	before := l
	l = restarted(t, l)
	at += 10*time.Minute - 10*time.Second
	for i := 0; i < 180; i++ {
		l = account(l, gapTick{at: at, drawW: 1000, stale: true, meterWh: meter})
		at += 10 * time.Second
	}
	r := account(l, gapTick{at: at, drawW: 1000, meterWh: meter + 4000})
	stale(t, before, r, 0, core.BindingFailSafe)
	// same, with the guarantee held: the downtime and the stale decisions are
	// all covered
	l = restarted(t, before)
	at = 4*10*time.Second + 10*time.Minute - 10*time.Second
	for i := 0; i < 180; i++ {
		l = account(l, gapTick{at: at, drawW: 1000, stale: true, meterWh: meter, forcedW: 2000})
		at += 10 * time.Second
	}
	r = account(l, gapTick{at: at, drawW: 1000, meterWh: meter + 4000})
	stale(t, before, r, 2000.0*(10*60+1800)/3600, core.BindingFailSafe)
	// a restart after the 5th stale decision keeps the lapse recorded before it
	before, r = staleRun(t, true, 180, 0, 4, false)
	stale(t, before, r, 2000.0*(10*60+10)/3600, core.BindingFailSafe)
}
