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
	at      time.Duration
	drawW   float64
	meterWh float64
	noMeter bool
	stale   bool // the meter's reading is old, past its freshness bound
	forcedW float64
	lost    bool
	max     int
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
	return core.Account(prev, Cfg.Site, site.Inputs{Grid: R(0, now)}, []core.LedgerLoad{ll}, time.Minute, time.UTC, now)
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
