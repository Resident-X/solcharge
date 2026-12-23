package main

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/calendar"
)

// accountingLoadName is the load of the shipped example.
const accountingLoadName = "charger"

const (
	// accountingRoundingWh is the configured rounding of a day's figures: the
	// simulated charger's cumulative meter counts whole watt-hours, so a
	// total and the meter's increase may differ by this much and no more. It
	// is a tolerance of this test, not a site setting. The midnight and restart
	// references are held tighter, to referenceTolWh from the samples' spacing.
	accountingRoundingWh = 5.0
	// accountingAgreement is how far the daemon's totals and the
	// predecessor's may differ over a day, as a share of the day's load
	// energy: never looser than one percent (REQ-UNOBSERVED-ENERGY-001.C2, DEC-PREDECESSOR-DIVERGENCES).
	accountingAgreement = 0.01
	// accountingAgreementCapWh keeps that tolerance meaningful on a day of
	// many kilowatt-hours: the measured difference is a few watt-hours.
	accountingAgreementCapWh = 8.0
)

// meterAt is the simulated charger's cumulative energy at t, in watt-hours:
// the site's own record, the ground truth the daemon's totals are judged
// against. Between two samples it is read in proportion to the time elapsed
// (REQ-LOCAL-TIME-001.C2): the meter never falls and draws at most the
// load's peak power, so the reading errs by at most peakW*h/4 over a span h.
func meterAt(samples []relSample, t time.Time) float64 {
	i := sort.Search(len(samples), func(i int) bool { return samples[i].at.After(t) })
	if i == 0 {
		return samples[0].energyWh
	}
	if i == len(samples) {
		return samples[i-1].energyWh
	}
	a, b := samples[i-1], samples[i]
	frac := float64(t.Sub(a.at)) / float64(b.at.Sub(a.at))
	return a.energyWh + (b.energyWh-a.energyWh)*frac
}

// sampleSpan is the spacing of the two samples either side of t, and whether
// the load drew the same power at both (a steady stretch, where the daemon's
// own proportional split of an interval is exact). Outside the samples it is
// zero and steady.
func sampleSpan(samples []relSample, t time.Time) (h time.Duration, steady bool) {
	i := sort.Search(len(samples), func(i int) bool { return samples[i].at.After(t) })
	if i == 0 || i == len(samples) {
		return 0, true
	}
	return samples[i].at.Sub(samples[i-1].at), samples[i].drawW == samples[i-1].drawW
}

// referenceTolWh is how far the daemon's whole-watt-hour figures may differ
// from the interpolated reference at t (REQ-UNOBSERVED-ENERGY-001.C2): one
// watt-hour, for two readings each rounded to the watt-hour, plus the most
// that interpolating over the samples' spacing can err, a quarter of the
// peak draw over it. Where the draw changed across the span, the daemon's
// own split of the interval it falls in is out by the same quarter of the
// peak draw over a decision interval. The reference is the meter at t less the
// meter at the baseline, a decision instant that is no sample's, so the
// baseline's own spans add the same terms; at t equal to the baseline the
// reference is exactly zero and they are not added twice.
func (f dayFigures) referenceTolWh(samples []relSample, t, baseline time.Time, decision time.Duration) float64 {
	tol := 1 + f.interpolationTolWh(samples, t, decision)
	if !t.Equal(baseline) {
		tol += f.interpolationTolWh(samples, baseline, decision)
	}
	return tol
}

// interpolationTolWh is the most reading the meter at t between its samples
// can err by, and the daemon's own split of the interval around it.
func (f dayFigures) interpolationTolWh(samples []relSample, t time.Time, decision time.Duration) float64 {
	h, steady := sampleSpan(samples, t)
	tol := f.peakW * h.Hours() / 4
	if !steady {
		tol += f.peakW * decision.Hours() / 4
	}
	return tol
}

// midnightSplitErr judges the total less today's at the restart or the end,
// got, against the interpolated meter at local midnight, ref: it may not be
// below ref by more than tol plus lowerExtra (an under-estimate of stale
// readings, settled by later energy), nor above it by more than tol plus
// upperExtra (credit, an over-estimate of stale readings).
func midnightSplitErr(got, ref, tol, lowerExtra, upperExtra float64) error {
	if got < ref-tol-lowerExtra || got > ref+tol+upperExtra {
		return fmt.Errorf("%.2f Wh is outside %.2f Wh less %.2f and plus %.2f", got, ref, tol+lowerExtra, tol+upperExtra)
	}
	return nil
}

// staleSpan is one interval taken on a stale reading.
type staleSpan struct {
	from time.Time
	dt   time.Duration
}

// staleBeforeWh is the most a stale estimate in the intervals that began before
// t can be out by: the peak draw over their length. What a later fresh reading
// settles it by is taken from later energy, so a split of the totals at t
// holds the estimate, not the energy.
func (f dayFigures) staleBeforeWh(t time.Time) float64 {
	var d time.Duration
	for _, sp := range f.staleSpans {
		if sp.from.Before(t) {
			d += sp.dt
		}
	}
	return f.peakW * d.Hours()
}

// peakDrawW is the highest draw among the samples.
func peakDrawW(samples []relSample) float64 {
	var peak float64
	for _, s := range samples {
		peak = math.Max(peak, s.drawW)
	}
	return peak
}

// referenceFrom is where the day's reference starts: local midnight, or the
// baseline when that comes later.
func (f dayFigures) referenceFrom(midnight time.Time) time.Time {
	if midnight.Before(f.baselineAt) {
		return f.baselineAt
	}
	return midnight
}

// dayFigures are what an accounted simulated day gives to judge.
type dayFigures struct {
	// readings are the daemon's decisions, as far as the state file holds
	// them, each with what it decided on.
	readings   []replayReading
	baselineAt time.Time // the first decision that observed the load
	// gapWh is the energy the simulated meter shows across the stretches the
	// daemon did not observe the load (the restart, including what the state
	// file had not yet been given, and a lost link), which the daemon takes
	// from the device meter; gapIntegratedWh is the part of it the first
	// decision after each stretch integrates from measured power.
	gapWh, gapIntegratedWh float64
	// integratedWh is the energy the measured power gives over the decisions
	// the predecessor integrates; meterWh is the meter's increase from the
	// first decision to the last the state file holds.
	integratedWh, meterWh float64
	// peakW is the highest draw the script gives the load (the samples'), fixed
	// by the day and not by which decisions the state file held.
	peakW float64
	// staleSpans are the intervals the daemon took on a stale reading, whose
	// energy it estimates until the next fresh meter reading settles it.
	staleSpans []staleSpan
	zone       *time.Location
}

// accountedDay reads the readings a played day's daemon decided on, up to what
// its state file holds, and the energy the meter shows across the stretches
// it did not observe the load.
func accountedDay(t *testing.T, p *playedDay) dayFigures {
	t.Helper()
	var f dayFigures
	f.zone = p.inst.Site().Zone
	f.peakW = peakDrawW(p.r.sample)
	var lastObserved, prevAt time.Time
	wasObserved, restarting := false, false
	if m := p.start.Meters[accountingLoadName]; m.Valid {
		// the first run begins from what the earlier runs left: the energy
		// since the meter's last baseline is the meter's, as after any restart
		lastObserved, restarting = m.At, true
		f.baselineAt = m.At
	}
	for i, tap := range []*relTap{p.tap1, p.tap2} {
		// The totals are the state file's: the daemon's ledger as of the last
		// decision it had written (its At), so what follows is judged by what
		// the device meter later brings in.
		persisted := []time.Time{p.mid.At, p.end.At}[i]
		got := p.r.replay(p.inst, tap.events(), p.sec)
		for j, d := range got {
			if i == 1 && j == 0 {
				wasObserved, restarting, lastObserved = false, true, p.mid.At
			}
			if d.at.After(persisted) {
				break
			}
			rd := replayReading{at: d.at, gridW: d.grid.Value, gridAt: d.grid.Received}
			// The load is observed unless the core takes it as lost: it has
			// never reported or its last report is the loss bound old. A
			// load that reports without a fresh draw is observed all the
			// same, its draw stale (below).
			bound := p.inst.CoreConfig(0, d.rep.Voltage, d.at).LossBound
			lr := d.rep.LastReport
			rd.observed = !(lr.IsZero() || lr.After(d.at) || d.at.Sub(lr) >= bound)
			if rd.observed {
				rd.drawW, rd.drawAt = d.rep.Draw.Value, d.rep.Draw.Received
			}
			// The energy across a restart or a lost link is the device
			// meter's (energy-from-device-meter): the predecessor integrates
			// nothing into the first reading after it.
			if rd.observed && !wasObserved && !lastObserved.IsZero() {
				rd.restartedBefore = restarting
				f.gapWh += meterAt(p.r.sample, d.at) - meterAt(p.r.sample, lastObserved)
				if !prevAt.IsZero() && d.at.Sub(prevAt) <= p.inst.Tuning().DecisionBound {
					f.gapIntegratedWh += math.Max(0, rd.drawW) * d.at.Sub(prevAt).Hours()
				}
				restarting = false
			}
			if rd.observed {
				lastObserved = d.at
				if f.baselineAt.IsZero() {
					f.baselineAt = d.at
				}
			}
			// An interval the daemon took on a stale reading is import whole,
			// never solar (REQ-INTENDED-IMPORT-001.C4); the predecessor
			// reads stale data its own way, so the interval is outside the
			// comparison on both sides, and which decisions meet one depends
			// on how late the links ran, not on the daemon.
			rd.staleIntake = rd.observed && (!fresh(rd.drawAt, d.at, p.inst.Load(0).Draw.Freshness) || !fresh(rd.gridAt, d.at, p.inst.Site().Grid.Freshness))
			if !rd.restartedBefore && !rd.staleIntake && !prevAt.IsZero() && d.at.Sub(prevAt) <= time.Minute {
				f.integratedWh += math.Max(0, rd.drawW) * d.at.Sub(prevAt).Hours()
			}
			// A draw the samples never caught (held for less than one sample
			// spacing) can only raise the peak, which only widens the bounds
			// built on it; it is never a failure of the daemon.
			f.peakW = math.Max(f.peakW, rd.drawW)
			if rd.staleIntake && !prevAt.IsZero() {
				f.staleSpans = append(f.staleSpans, staleSpan{from: prevAt, dt: d.at.Sub(prevAt)})
			}
			wasObserved = rd.observed
			prevAt = d.at
			f.readings = append(f.readings, rd)
		}
	}
	_ = restarting
	f.meterWh = daemonMeterWh(t, p, f, p.end, "at the end")
	return f
}

// daemonMeterWh is the increase of the load's device meter as the daemon holds
// it in the ledger l: the reading it last took as a baseline, less the
// meter at the day's first decision, plus the energy it has counted from
// measured power since, which the next fresh reading settles. A snapshot
// can fall in a stretch of stale readings, whose energy is estimated until
// then, so the simulated meter at the snapshot's own instant is not what the
// ledger can hold. The baseline reading is held to the simulated meter: it
// is a value the meter had, no older than the load's draw freshness, and the
// energy counted since cannot exceed the peak draw over the time since.
func daemonMeterWh(t *testing.T, p *playedDay, f dayFigures, l core.Ledger, what string) float64 {
	t.Helper()
	m := l.Meters[accountingLoadName]
	if !m.Valid {
		return meterAt(p.r.sample, l.At) - meterAt(p.r.sample, f.baselineAt)
	}
	fresh := p.inst.Load(0).Draw.Freshness
	if lo, hi := meterAt(p.r.sample, m.At.Add(-fresh)), meterAt(p.r.sample, m.At); m.Wh < lo-accountingRoundingWh || m.Wh > hi+accountingRoundingWh {
		t.Errorf("%s the meter reading the ledger took as its baseline, %.2f Wh, is not one the simulated meter had in the %s before %s (%.2f to %.2f Wh)", what, m.Wh, fresh, m.At.Format("15:04:05"), lo, hi)
	}
	// the baseline total is the ledger's at the reading's own instant
	readAt := m.ReadAt
	if readAt.IsZero() {
		readAt = m.At
	}
	since := l.Loads[accountingLoadName].Total.Sum() - m.AccountedWh
	if limit := f.peakW*l.At.Sub(readAt).Hours() + accountingRoundingWh; since > limit {
		t.Errorf("%s the ledger counted %.2f Wh from measured power since its last meter reading, more than the %.2f Wh the peak draw gives in %s", what, since, limit, l.At.Sub(readAt))
	}
	return m.Wh + since - meterAt(p.r.sample, f.baselineAt)
}

// fresh is the core's test of a reading's age: received, not in the future,
// and younger than the bound.
func fresh(received, now time.Time, bound time.Duration) bool {
	age := now.Sub(received)
	return !received.IsZero() && age >= 0 && age < bound
}

// held is a load's totals as the ledger holds them less the credit held
// against later meter energy (where measured power counted more than the
// meter, the excess is kept so no class goes down), and the load's classes.
func held(l core.Ledger) (sum float64, c core.Classes) {
	ld := l.Loads[accountingLoadName]
	return ld.Total.Sum() - l.Meters[accountingLoadName].CreditWh, ld.Total
}

func classesClose(t *testing.T, what string, c core.Classes, l core.Losses) {
	t.Helper()
	for _, e := range closureErrors(what, c, l) {
		t.Error(e)
	}
}

// closureErrors is what is wrong with a load's or the site's losses against its
// class totals: a negative total, a per-constraint sum that is not the class
// total (or the missed-surplus total) within the rounding tolerance, and a
// constraint named that is not from the documented set, for the unintended
// import and for the missed surplus alike (REQ-IMPORT-CONSERVATION-001.C3,
// DEC-LOSSES-BY-BINDING-CONSTRAINT).
func closureErrors(what string, c core.Classes, l core.Losses) []string {
	var errs []string
	var unintended, missed float64
	for what2, w := range map[string]float64{"solar": c.SolarWh, "intended": c.IntendedWh, "unintended": c.UnintendedWh, "missed surplus": l.MissedWh} {
		if w < -1e-9 {
			errs = append(errs, fmt.Sprintf("%s: the %s total is %v", what, what2, w))
		}
	}
	for b, w := range l.UnintendedByBinding {
		if w < -1e-9 {
			errs = append(errs, fmt.Sprintf("%s: unintended import under %q is %v", what, b, w))
		}
		unintended += w
	}
	for b, w := range l.MissedByBinding {
		if w < -1e-9 {
			errs = append(errs, fmt.Sprintf("%s: missed surplus under %q is %v", what, b, w))
		}
		missed += w
	}
	if math.Abs(unintended-c.UnintendedWh) > 1e-6 {
		errs = append(errs, fmt.Sprintf("%s: unintended import by constraint adds to %v, its class total is %v", what, unintended, c.UnintendedWh))
	}
	if math.Abs(missed-l.MissedWh) > 1e-6 {
		errs = append(errs, fmt.Sprintf("%s: missed surplus by constraint adds to %v, its total is %v", what, missed, l.MissedWh))
	}
	documented := map[core.Binding]bool{}
	for _, b := range core.Bindings() {
		documented[b] = true
	}
	for b := range l.UnintendedByBinding {
		if !documented[b] {
			errs = append(errs, fmt.Sprintf("%s: unintended import is filed under %q, which is no documented constraint", what, b))
		}
	}
	for b := range l.MissedByBinding {
		if !documented[b] {
			errs = append(errs, fmt.Sprintf("%s: missed surplus is filed under %q, which is no documented constraint", what, b))
		}
	}
	return errs
}

// sumLoads is the sum over a ledger's loads of each class and loss total.
func sumLoads(l core.Ledger) (total, today core.Classes) {
	for _, ld := range l.Loads {
		total.SolarWh += ld.Total.SolarWh
		total.IntendedWh += ld.Total.IntendedWh
		total.UnintendedWh += ld.Total.UnintendedWh
		today.SolarWh += ld.Today.SolarWh
		today.IntendedWh += ld.Today.IntendedWh
		today.UnintendedWh += ld.Today.UnintendedWh
	}
	return
}

func near(a, b float64) bool { return math.Abs(a-b) <= accountingRoundingWh }

// checkAddsUpAndClosed is REQ-SITE-MEASUREMENTS-001.C1 and REQ-IMPORT-CONSERVATION-001.C3 on a played day.
func checkAddsUpAndClosed(t *testing.T, p *playedDay, f dayFigures) {
	t.Helper()
	load := p.end.Loads[accountingLoadName]
	// every load's classes add up to its measured energy, which the device
	// meter gives. Where measured power counted more than the meter, the
	// excess is held as credit against later meter energy rather than taken
	// back, so no class goes down; the classes less that credit are the
	// meter's.
	startSum, _ := held(p.start)
	endSum, _ := held(p.end)
	if got := endSum - startSum; !near(got, f.meterWh) {
		t.Errorf("the day's solar, intended and unintended import add up to %.2f Wh net of credit, its meter shows %.2f Wh", got, f.meterWh)
	}
	// per-constraint totals close on their class totals, for the load and
	// the site, today and in total
	for _, l := range []struct {
		what   string
		c      core.Classes
		losses core.Losses
	}{
		{"load total", load.Total, load.TotalLosses}, {"load today", load.Today, load.TodayLosses},
		{"site total", p.end.Site.Total, p.end.Site.TotalLosses}, {"site today", p.end.Site.Today, p.end.Site.TodayLosses},
	} {
		classesClose(t, l.what, l.c, l.losses)
	}
	// each site class total equals the sum over the loads
	st, sd := sumLoads(p.end)
	for _, c := range []struct {
		what      string
		got, want core.Classes
	}{{"total", p.end.Site.Total, st}, {"today", p.end.Site.Today, sd}} {
		if math.Abs(c.got.SolarWh-c.want.SolarWh) > 1e-6 || math.Abs(c.got.IntendedWh-c.want.IntendedWh) > 1e-6 || math.Abs(c.got.UnintendedWh-c.want.UnintendedWh) > 1e-6 {
			t.Errorf("the site's %s %+v is not the sum over the loads %+v", c.what, c.got, c.want)
		}
	}
	// no total goes backwards across the restart
	m := p.mid.Loads[accountingLoadName]
	for _, c := range []struct {
		what          string
		before, after float64
	}{
		{"solar", m.Total.SolarWh, load.Total.SolarWh}, {"intended import", m.Total.IntendedWh, load.Total.IntendedWh},
		{"unintended import", m.Total.UnintendedWh, load.Total.UnintendedWh}, {"missed surplus", m.TotalLosses.MissedWh, load.TotalLosses.MissedWh},
		{"site solar", p.mid.Site.Total.SolarWh, p.end.Site.Total.SolarWh},
	} {
		if c.after < c.before {
			t.Errorf("the %s total went backwards across the restart: %.3f Wh, then %.3f Wh", c.what, c.before, c.after)
		}
	}
	for b, w := range m.TotalLosses.UnintendedByBinding {
		if load.TotalLosses.UnintendedByBinding[b] < w {
			t.Errorf("unintended import under %q went backwards across the restart", b)
		}
	}
	// the restart loses at most the configured interval of accounting
	restart := p.r.marks["restart"]
	if lost := restart.Sub(p.mid.At); lost > p.inst.Tuning().StateWriteInterval+p.inst.Tuning().DecisionBound {
		t.Errorf("the state file at the restart was %s behind, more than the %s write interval", lost, p.inst.Tuning().StateWriteInterval)
	}
	midSum, _ := held(p.mid)
	if got, want := midSum-startSum, daemonMeterWh(t, p, f, p.mid, "at the restart"); !near(got, want) {
		t.Errorf("the state file at the restart holds %.2f Wh less its credit, its own time's meter shows %.2f Wh", got, want)
	}
	// no load is attributed import beyond its own draw
	imp := load.Total.IntendedWh + load.Total.UnintendedWh
	imp -= p.start.Loads[accountingLoadName].Total.IntendedWh + p.start.Loads[accountingLoadName].Total.UnintendedWh
	if load.Total.SolarWh < 0 || load.Total.IntendedWh < 0 || load.Total.UnintendedWh < 0 || imp > load.Total.Sum()-p.start.Loads[accountingLoadName].Total.Sum()+1e-9 || imp > f.meterWh+accountingRoundingWh+p.end.Meters[accountingLoadName].CreditWh {
		t.Errorf("the load is attributed %.2f Wh of import, its solar is %.2f Wh and its meter shows %.2f Wh", imp, load.Total.SolarWh, f.meterWh)
	}
	// only the minimum site measurement set: the grid, and each load's own
	// draw
	s := p.inst.Site()
	if s.Solar.Topic != "" || s.Battery.Topic != "" || s.BatterySoC.Topic != "" {
		t.Errorf("the day's site declares more than the minimum set: %+v", s)
	}
}

// checkGapsAndLocalDay is REQ-UNOBSERVED-ENERGY-001.C2 and REQ-LOCAL-TIME-001.C2 on a played day; wantDays are
// the lengths of the local days the ledger is counting at the restart and at
// the end.
func checkGapsAndLocalDay(t *testing.T, p *playedDay, f dayFigures, wantDays [2]time.Duration) {
	t.Helper()
	load := p.end.Loads[accountingLoadName]
	st := p.start.Loads[accountingLoadName].Total
	imp := load.Total.IntendedWh + load.Total.UnintendedWh - st.IntendedWh - st.UnintendedWh
	solar := load.Total.SolarWh - st.SolarWh
	meterOnly := f.gapWh - f.gapIntegratedWh
	if meterOnly < 10 {
		t.Fatalf("the day's restart and lost link gave the meter only %.2f Wh to bring in; the day shows nothing", meterOnly)
	}
	// the energy drawn while the load was not observed reaches the totals as
	// import
	if imp < meterOnly-accountingRoundingWh {
		t.Errorf("import is %.2f Wh, less than the %.2f Wh drawn unobserved", imp, meterOnly)
	}
	// and is never solar
	if limit := load.Total.Sum() - st.Sum() - meterOnly + accountingRoundingWh; solar > limit {
		t.Errorf("solar is %.2f Wh, more than the %.2f Wh drawn while observed: unobserved energy was counted as solar", solar, limit)
	}
	// a gap the device meter covers is accounted, not reported
	if len(p.end.Unaccounted) != 0 || len(p.mid.Unaccounted) != 0 {
		t.Errorf("metered gaps were reported as unaccounted: %+v", p.end.Unaccounted)
	}

	// the daily total covers exactly one local day: the day the ledger counts
	// starts at local midnight, and the energy of it is the meter's increase
	// from that midnight
	for i, c := range []struct {
		what string
		l    core.Ledger
	}{{"at the restart", p.mid}, {"at the end", p.end}} {
		wantDay := wantDays[i]
		start, end := calendar.Day(f.zone, c.l.At)
		if !c.l.Day.Equal(start) {
			t.Errorf("%s the day starts %s, local midnight is %s", c.what, c.l.Day, start)
		}
		if end.Sub(start) != wantDay {
			t.Errorf("%s the local day %s to %s lasts %s, want %s", c.what, start, end, end.Sub(start), wantDay)
		}
		from := f.referenceFrom(start)
		// the meter's increase since local midnight, with any credit measured
		// power over-counted held beside it
		m := c.l.Meters[accountingLoadName]
		credit := m.CreditWh
		want := daemonMeterWh(t, p, f, c.l, c.what) + meterAt(p.r.sample, f.baselineAt) - meterAt(p.r.sample, from)
		slack := f.staleBeforeWh(start.Add(time.Minute))
		if got := c.l.Site.Today.Sum(); got < want-accountingRoundingWh-slack || got > want+credit+accountingRoundingWh {
			t.Errorf("%s today's total is %.2f Wh, the meter's increase since local midnight is %.2f Wh (credit %.2f Wh)", c.what, got, want, credit)
		}
		// the credit is judged on its own (PER-MAINTAINER-001.C2): never
		// negative, and no more than the draw rises since the meter baseline
		// can have made measured power over-count
		// (credit the start ledger carried in is held beside the rises)
		carried := 0.0
		if sm := p.start.Meters[accountingLoadName]; sm.Valid {
			carried = sm.CreditWh
		}
		limit := creditLimitWh(p.r.sample, f.baselineAt, c.l.At, p.inst.Tuning().DecisionBound, carried)
		if err := creditErr(credit, limit); err != nil {
			t.Errorf("%s %v", c.what, err)
		}
		// today is the total less the total at midnight
		if err := f.midnightErr(p, c.l, from); err != nil {
			t.Errorf("%s the total less today's, the total at midnight: %v", c.what, err)
		}
	}
}

// creditErr judges a credit against its limit: never negative, never above it.
func creditErr(credit, limit float64) error {
	if credit < 0 || credit > limit {
		return fmt.Errorf("the credit is %.2f Wh, outside 0 to the %.2f Wh the draw rises since the meter baseline give", credit, limit)
	}
	return nil
}

// creditLimitWh is the most credit the ledger can hold at to: the shortfall
// it keeps against later meter increases is the over-count of measured power,
// and a rise in the draw is over-counted for at most the interval it is
// applied over (the longer of the decision bound and the samples' spacing),
// while a fall only reduces the credit. It sums the rises in the samples
// since from, and adds the meter's rounding and any credit carried in from the
// start ledger (REQ-UNOBSERVED-ENERGY-001.C2).
func creditLimitWh(samples []relSample, from, to time.Time, decision time.Duration, carried float64) float64 {
	limit := accountingRoundingWh + carried
	for i := 1; i < len(samples); i++ {
		a, b := samples[i-1], samples[i]
		if !b.at.After(from) || b.at.After(to) {
			continue
		}
		span := math.Max(decision.Hours(), b.at.Sub(a.at).Hours())
		limit += math.Max(0, b.drawW-a.drawW) * span
	}
	return limit
}

// midnightSplit is the total less today's in the ledger l: what it holds from
// the day's start to local midnight.
func midnightSplit(p *playedDay, l core.Ledger) float64 {
	return l.Site.Total.Sum() - p.start.Site.Total.Sum() - l.Site.Today.Sum()
}

// midnightErr judges the ledger l's split at local midnight (from) against
// the meter there, with the stale estimate admitted on both sides and the
// credit above.
func (f dayFigures) midnightErr(p *playedDay, l core.Ledger, from time.Time) error {
	ref := meterAt(p.r.sample, from) - meterAt(p.r.sample, f.baselineAt)
	tol := f.referenceTolWh(p.r.sample, from, f.baselineAt, p.inst.Tuning().DecisionBound)
	return midnightSplitErr(midnightSplit(p, l), ref, tol, f.midnightLowerExtra(from), f.midnightUpperExtra(l, from))
}

// midnightLowerExtra is how far below the meter at local midnight (from) the
// ledger may hold the total less today's. An interval taken on a stale reading
// holds the estimate from measured power, which can fall short of the energy;
// the shortfall is added only when a later fresh meter reading settles it, as
// import after midnight (settleResidual, internal/core/ledger_gaps.go:231-258,
// a positive residual is added when it is found), so a split at midnight is
// short by up to the peak draw over the stale intervals before it. Which
// intervals were stale depends on how late the links ran, so nothing derives
// that the split cannot fall lower, and the slack is the same as above.
func (f dayFigures) midnightLowerExtra(from time.Time) float64 {
	return f.staleBeforeWh(from.Add(time.Minute))
}

// midnightUpperExtra is how far above the meter at local midnight (from) the
// ledger l may hold it: the credit held at the snapshot (an over-count is kept
// as credit and never lowers a total, settleResidual, ledger_gaps.go:233-236,
// and it carries across meter readings, so it may have been counted before
// midnight) and the over-estimate of the stale intervals before it.
func (f dayFigures) midnightUpperExtra(l core.Ledger, from time.Time) float64 {
	return l.Meters[accountingLoadName].CreditWh + f.staleBeforeWh(from.Add(time.Minute))
}

// agreementTolerance is how far the daemon's totals and the predecessor's may
// differ over a day whose load took meterWh: the stated share of that energy,
// capped, never looser than one percent. The recorded synthetic day's check and
// the whole-day accounting check judge by this one definition
// (DEC-SYNTHETIC-DAY-COMMANDS-COMPARED-IN-PARITY-HARNESS).
func agreementTolerance(meterWh float64) float64 {
	return math.Min(accountingAgreement*meterWh, accountingAgreementCapWh)
}

// agreementErr judges one total of the daemon's against the predecessor's: a
// difference of exactly the tolerance agrees, one beyond it does not, and the
// failure names the total, both figures and the tolerance.
func agreementErr(what string, got, want, tol, meterWh float64) error {
	if math.Abs(got-want) > tol {
		return fmt.Errorf("%s: the daemon's %.2f Wh and the predecessor's %.2f Wh differ by more than %.2f Wh (%.0f%% of the day's %.0f Wh)", what, got, want, tol, 100*accountingAgreement, meterWh)
	}
	return nil
}

// checkAgreesWithPredecessor is DEC-ACCOUNTING-REPLAY-ADMITTED-BY-ORACLE-GUARD on a played day.
func checkAgreesWithPredecessor(t *testing.T, p *playedDay, f dayFigures) {
	t.Helper()
	load := p.end.Loads[accountingLoadName]
	pd := replayPredecessor(f.zone, p.inst.Site().Grid.Freshness, p.inst.Load(0).Draw.Freshness, f.readings)
	// The energy the device meter brought in beyond measured power is the
	// meter's, not the predecessor's (energy-from-device-meter); it is the
	// meter's increase less what measured power gives.
	st := p.start.Loads[accountingLoadName].Total
	fromMeter := f.meterWh - f.integratedWh + p.end.Meters[accountingLoadName].CreditWh - p.start.Meters[accountingLoadName].CreditWh
	imp := load.Total.IntendedWh + load.Total.UnintendedWh - st.IntendedWh - st.UnintendedWh
	tol := agreementTolerance(f.meterWh)
	for _, c := range []struct {
		what      string
		got, want float64
	}{
		{"solar", load.Total.SolarWh - st.SolarWh, pd.solarWh},
		{"import", imp - fromMeter, pd.importWh},
		// The energy the predecessor accounted is what the daemon drew while
		// observed: its solar and its import net of the meter's part. Both parts
		// are compared against the predecessor's own accounting at the same
		// stated tolerance, so the energy row is compared the same way and is
		// no looser (REQ-UNOBSERVED-ENERGY-001.C2, energy-from-device-meter).
		{"energy", (load.Total.SolarWh - st.SolarWh) + (imp - fromMeter), pd.energyWh},
	} {
		if err := agreementErr(c.what, c.got, c.want, tol, f.meterWh); err != nil {
			t.Error(err)
		}
	}
	t.Logf("daemon solar %.2f import %.2f energy %.2f, from the meter %.2f; predecessor %+v; tolerance %.2f", load.Total.SolarWh-st.SolarWh, imp, load.Total.Sum()-st.Sum(), fromMeter, pd, tol)
}

// accountingShortDay is the fast suite's scripted day, started so that the
// first run crosses local midnight on the day Europe/London changes its
// clock, with a long quiet stretch after it that crosses the change.
func accountingShortDay() relDay {
	d := shortDay()
	d.step = 4 * time.Second
	// The state file is written, and synced to disk, once an interval; a
	// longer one keeps the day to a few writes, and the restart check holds
	// the lost accounting to whatever the interval is.
	d.tuning += "\nstate_write_interval: 5m"
	// the first decision is a little over six minutes after the start, so
	// midnight falls in the steady stretch of the first run
	d.start = time.Date(2027, 3, 27, 23, 51, 10, 0, time.UTC)
	// The quiet stretch is a minute of the daemon running, then the host
	// suspended ([simsite.Virtual.Skip]) until a few minutes short of the
	// change, then the daemon running across it: the virtual clock's timers
	// make a running hour cost far more than the test's budget allows.
	skip := func(r *relRig) { r.vclk.Skip(55 * time.Minute) }
	d.run2 = append(d.run2,
		relSeg{d: time.Minute, solar: 0, step: 20 * time.Second, mark: "quiet"},
		relSeg{d: 2 * time.Minute, solar: 0, step: 60 * time.Second, do: skip})
	return d
}

// accountingFullDay is the whole 23-hour local day of the clock change: the
// scripted day of the release test, then steady surplus until the first run
// ends just before the day does, and the second run across the next local
// midnight.
func accountingFullDay() relDay {
	d := fullDay()
	d.start = time.Date(2027, 3, 27, 23, 40, 0, 0, time.UTC)
	d.run1 = append(d.run1, relSeg{until: time.Date(2027, 3, 28, 22, 55, 0, 0, time.UTC), solar: 6500, step: 5 * time.Second, mark: "steady"})
	return d
}

var (
	shortDayOnce sync.Once
	shortDayPlay *playedDay
)

// sharedShortDay is the fast suite's short day, played once for the three fast
// tests that judge it: the first caller pays the play. The day is read-only to
// the tests; each gets its own copy of the rig, reporting to its own test.
func sharedShortDay(t *testing.T) *playedDay {
	t.Helper()
	shortDayOnce.Do(func() { shortDayPlay = playReleaseDay(t, accountingShortDay()) })
	if shortDayPlay == nil {
		t.Fatal("the short day was not played")
	}
	p, r := *shortDayPlay, *shortDayPlay.r
	r.t = t
	p.r = &r
	return &p
}

// REQ-SITE-MEASUREMENTS-001.C1, JRN-UNATTENDED-DAY-001.C2, REQ-IMPORT-CONSERVATION-001.C3:
// a simulated day through the daemon, with house load, a cloud, a lost
// link, a gap in the site's measurements and a restart in the middle of it,
// adds up, closes by constraint and survives the restart.
func TestAccountedDayAddsUpClosesAndSurvivesARestart(t *testing.T) {
	p := sharedShortDay(t)
	checkAddsUpAndClosed(t, p, accountedDay(t, p))
}

// REQ-UNOBSERVED-ENERGY-001.C2, REQ-LOCAL-TIME-001.C2: in the same
// day, energy drawn while the daemon did not observe the load is import, and
// the day that crosses local midnight and the clock change is one local day.
func TestAccountedDayGapEnergyIsImportAndTheClockChangeDayIsOneLocalDay(t *testing.T) {
	p := sharedShortDay(t)
	checkGapsAndLocalDay(t, p, accountedDay(t, p), [2]time.Duration{23 * time.Hour, 23 * time.Hour})
}

// DEC-ACCOUNTING-REPLAY-ADMITTED-BY-ORACLE-GUARD: the
// daemon's solar, import and energy agree with the predecessor's accounting of
// the same readings, replayed at each of the daemon's decisions.
func TestAccountedDayAgreesWithThePredecessor(t *testing.T) {
	p := sharedShortDay(t)
	checkAgreesWithPredecessor(t, p, accountedDay(t, p))
}

// JRN-UNATTENDED-DAY-001.C2: the
// whole 23-hour local day, midnight to midnight, on the built-in tuning.
func TestAccountedFullLocalDay(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		t.Skip("slow: a whole 23-hour local day in virtual time over real links; runs in the daily full run and on demand")
	}
	p := playReleaseDay(t, accountingFullDay())
	f := accountedDay(t, p)
	checkAddsUpAndClosed(t, p, f)
	checkGapsAndLocalDay(t, p, f, [2]time.Duration{23 * time.Hour, 24 * time.Hour})
	checkAgreesWithPredecessor(t, p, f)
	// the first run ended on the 23-hour day, the second on the day after
	if !p.mid.Day.Equal(time.Date(2027, 3, 28, 0, 0, 0, 0, time.UTC)) || !p.end.Day.Equal(time.Date(2027, 3, 28, 23, 0, 0, 0, time.UTC)) {
		t.Errorf("the days counted were %s and %s", p.mid.Day, p.end.Day)
	}
}

// REQ-LOCAL-TIME-001.C2, PER-MAINTAINER-001.C2: the reference energy at an
// instant is read between the samples either side of it, in proportion to the
// time elapsed (positive), and is a sample's own value at its instant and at
// either end (boundary).
func TestMeterAtInterpolatesBetweenTheSamplesEitherSide(t *testing.T) {
	t0 := time.Date(2027, 3, 27, 23, 59, 58, 0, time.UTC)
	s := []relSample{{at: t0, energyWh: 0, drawW: 7200}, {at: t0.Add(4 * time.Second), energyWh: 8, drawW: 0}, {at: t0.Add(8 * time.Second), energyWh: 8, drawW: 0}}
	for _, c := range []struct {
		at   time.Duration
		want float64
	}{{-time.Second, 0}, {0, 0}, {time.Second, 2}, {2 * time.Second, 4}, {4 * time.Second, 8}, {6 * time.Second, 8}, {9 * time.Second, 8}} {
		if got := meterAt(s, t0.Add(c.at)); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("meter at %s is %.4f Wh, want %.4f", c.at, got, c.want)
		}
	}
	if h, steady := sampleSpan(s, t0.Add(time.Second)); h != 4*time.Second || steady {
		t.Errorf("span at 1s is %s steady %v", h, steady)
	}
	if h, steady := sampleSpan(s, t0.Add(6*time.Second)); h != 4*time.Second || !steady {
		t.Errorf("span at 6s is %s steady %v", h, steady)
	}
}

// REQ-UNOBSERVED-ENERGY-001.C2, REQ-LOCAL-TIME-001.C2, DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY:
// the split of the total at local midnight is judged by the stated tolerance:
// a split exactly at it passes (boundary), one beyond it fails (near-miss),
// and the credit and stale estimate are admitted above only.
func TestMidnightSplitJudgedByTheStatedTolerance(t *testing.T) {
	const ref, tol = 100.0, 3.0
	for _, c := range []struct {
		name              string
		got, lower, upper float64
		wantErr           bool
	}{
		{"exact", ref, 0, 0, false},
		{"at the lower tolerance", ref - tol, 0, 0, false},
		{"beyond the lower tolerance", ref - tol - 0.01, 0, 0, true},
		{"credit never excuses a low total", ref - tol - 0.01, 0, 5, true},
		{"stale estimate admitted below", ref - tol - 1.5, 1.5, 0, false},
		{"beyond the stale estimate below", ref - tol - 1.51, 1.5, 0, true},
		{"at the upper tolerance", ref + tol, 0, 0, false},
		{"beyond the upper tolerance", ref + tol + 0.01, 0, 0, true},
		{"credit admitted above", ref + tol + 2, 0, 2, false},
		{"beyond the credit above", ref + tol + 2.01, 0, 2, true},
	} {
		if err := midnightSplitErr(c.got, ref, tol, c.lower, c.upper); (err != nil) != c.wantErr {
			t.Errorf("%s: error %v, want error %v", c.name, err, c.wantErr)
		}
	}
}

// REQ-LOCAL-TIME-001.C2, REQ-UNOBSERVED-ENERGY-001.C2, PER-MAINTAINER-001.C2:
// on the played short day the daemon's split at midnight is right to within
// the stated tolerance whatever the scheduling, and a split moved by just more
// than it fails while one moved to exactly it passes, on the lower side and
// on the upper side (the tolerance plus the credit and stale estimate the
// ledger holds); where the draw changed across midnight the tolerance widens
// by its non-steady term rather than the test failing.
func TestAccountedDayMidnightSplitToleranceBoundary(t *testing.T) {
	p := sharedShortDay(t)
	f := accountedDay(t, p)
	start, _ := calendar.Day(f.zone, p.mid.At)
	from := f.referenceFrom(start)
	if err := f.midnightErr(p, p.mid, from); err != nil {
		t.Fatalf("the daemon's own split at midnight: %v", err)
	}
	tol := f.referenceTolWh(p.r.sample, from, f.baselineAt, p.inst.Tuning().DecisionBound)
	ref := meterAt(p.r.sample, from) - meterAt(p.r.sample, f.baselineAt)
	got := midnightSplit(p, p.mid)
	lower := f.midnightLowerExtra(from)
	// the upper bound is the tolerance plus what the ledger holds beyond the
	// meter, computed from the ledger as midnightErr does
	upper := f.midnightUpperExtra(p.mid, from)
	for _, c := range []struct {
		name    string
		target  float64 // the split the shifted ledger is made to hold
		wantErr bool
	}{
		{"exactly at the tolerance", ref - tol - lower + 1e-6, false},
		{"just beyond the tolerance", ref - tol - lower - 0.01, true},
		{"exactly at the upper bound", ref + tol + upper - 1e-6, false},
		{"just beyond the upper bound", ref + tol + upper + 0.01, true},
	} {
		l := p.mid
		site := l.Site
		site.Today.SolarWh += got - c.target // moving today's total moves the split by as much
		l.Site = site
		if err := f.midnightErr(p, l, from); (err != nil) != c.wantErr {
			t.Errorf("%s: error %v, want error %v", c.name, err, c.wantErr)
		}
	}
}

// PER-MAINTAINER-001.C2, REQ-UNOBSERVED-ENERGY-001.C2: the credit the ledger
// may hold grows with the draw's rises, each over at most the longer of the
// decision bound and the samples' spacing, and not with its falls or with time.
func TestCreditLimitFollowsTheDrawRises(t *testing.T) {
	t0 := time.Date(2027, 3, 27, 23, 59, 0, 0, time.UTC)
	at := func(s int, w float64) relSample {
		return relSample{at: t0.Add(time.Duration(s) * time.Second), drawW: w}
	}
	s := []relSample{at(0, 0), at(4, 3600), at(8, 3600), at(12, 0), at(16, 3600)}
	dec := 2 * time.Second
	// two rises of 3600 W over a 4 s spacing: 4 Wh each, plus the rounding
	if got, want := creditLimitWh(s, t0.Add(-time.Second), t0.Add(time.Minute), dec, 0), accountingRoundingWh+8; math.Abs(got-want) > 1e-9 {
		t.Errorf("limit is %.3f Wh, want %.3f", got, want)
	}
	// only the first rise lies since the baseline and before the snapshot
	if got, want := creditLimitWh(s, t0, t0.Add(10*time.Second), dec, 0), accountingRoundingWh+4; math.Abs(got-want) > 1e-9 {
		t.Errorf("limit is %.3f Wh, want %.3f", got, want)
	}
	// a decision bound longer than the spacing governs
	if got, want := creditLimitWh(s, t0.Add(-time.Second), t0.Add(6*time.Second), 10*time.Second, 0), accountingRoundingWh+10; math.Abs(got-want) > 1e-9 {
		t.Errorf("limit is %.3f Wh, want %.3f", got, want)
	}
}

// PER-MAINTAINER-001.C2, REQ-UNOBSERVED-ENERGY-001.C2: credit carried in from
// the start ledger is added whole to the limit.
func TestCreditLimitAddsTheCarriedCredit(t *testing.T) {
	t0 := time.Date(2027, 3, 27, 23, 59, 0, 0, time.UTC)
	s := []relSample{{at: t0, drawW: 0}, {at: t0.Add(4 * time.Second), drawW: 3600}}
	if got, want := creditLimitWh(s, t0, t0.Add(10*time.Second), 2*time.Second, 2.5), accountingRoundingWh+4+2.5; math.Abs(got-want) > 1e-9 {
		t.Errorf("limit with carried credit is %.3f Wh, want %.3f", got, want)
	}
}

// PER-MAINTAINER-001.C2, REQ-UNOBSERVED-ENERGY-001.C2: a credit within its
// limit passes (positive), exactly at it passes (boundary), one beyond it
// fails (near-miss) and a negative one fails.
func TestCreditJudgedAgainstItsLimit(t *testing.T) {
	const limit = 5.0
	for _, c := range []struct {
		name    string
		credit  float64
		wantErr bool
	}{
		{"within", 2, false},
		{"none", 0, false},
		{"exactly at the limit", limit, false},
		{"just beyond the limit", limit + 0.01, true},
		{"negative", -0.01, true},
	} {
		if err := creditErr(c.credit, limit); (err != nil) != c.wantErr {
			t.Errorf("%s: error %v, want error %v", c.name, err, c.wantErr)
		}
	}
}

// PER-MAINTAINER-001.C2, REQ-LOCAL-TIME-001.C2: where the draw changed across
// the samples either side of an instant the tolerance widens by a quarter of
// the peak draw over a decision interval, so the verdict does not depend on
// which side of a change midnight fell.
func TestReferenceTolWidensWhereTheDrawChanged(t *testing.T) {
	t0 := time.Date(2027, 3, 27, 23, 59, 58, 0, time.UTC)
	s := []relSample{{at: t0, drawW: 3600}, {at: t0.Add(4 * time.Second), drawW: 0}, {at: t0.Add(8 * time.Second), drawW: 0}}
	f := dayFigures{peakW: 3600}
	dec := 2 * time.Second
	base := 1 + 3600*(4*time.Second).Hours()/4
	if got, want := f.referenceTolWh(s, t0.Add(time.Second), t0.Add(time.Second), dec), base+3600*dec.Hours()/4; math.Abs(got-want) > 1e-9 {
		t.Errorf("changed span tolerance %.4f Wh, want %.4f", got, want)
	}
	if got := f.referenceTolWh(s, t0.Add(6*time.Second), t0.Add(6*time.Second), dec); math.Abs(got-base) > 1e-9 {
		t.Errorf("steady span tolerance %.4f Wh, want %.4f", got, base)
	}
}

// REQ-UNOBSERVED-ENERGY-001.C2, REQ-LOCAL-TIME-001.C2, PER-MAINTAINER-001.C2:
// the reference is the meter at an instant less the meter at the baseline, so
// the baseline's own samples' spacing widens the tolerance too: a changed
// draw across the baseline adds the decision term, and a baseline equal to the
// instant adds nothing (the reference is zero there).
func TestReferenceTolIncludesTheBaselinesSpan(t *testing.T) {
	t0 := time.Date(2027, 3, 27, 23, 59, 58, 0, time.UTC)
	s := []relSample{{at: t0, drawW: 3600}, {at: t0.Add(4 * time.Second), drawW: 0}, {at: t0.Add(8 * time.Second), drawW: 0}, {at: t0.Add(16 * time.Second), drawW: 0}}
	f := dayFigures{peakW: 3600}
	dec := 2 * time.Second
	steadyAt, changedAt := t0.Add(10*time.Second), t0.Add(time.Second)
	// the instant's span is 8 s and steady; the baseline's is 4 s and changed
	want := 1 + 3600*(8*time.Second).Hours()/4 + 3600*(4*time.Second).Hours()/4 + 3600*dec.Hours()/4
	if got := f.referenceTolWh(s, steadyAt, changedAt, dec); math.Abs(got-want) > 1e-9 {
		t.Errorf("tolerance with a baseline span %.4f Wh, want %.4f", got, want)
	}
	want = 1 + 3600*(8*time.Second).Hours()/4
	if got := f.referenceTolWh(s, steadyAt, steadyAt, dec); math.Abs(got-want) > 1e-9 {
		t.Errorf("tolerance at the baseline %.4f Wh, want %.4f", got, want)
	}
}

// PER-MAINTAINER-001.C2, REQ-UNOBSERVED-ENERGY-001.C2: the peak draw is the
// samples' own, whatever decisions were held, and a day's reference start is
// local midnight or the baseline when later.
func TestPeakDrawAndReferenceStartAreFixedByTheScript(t *testing.T) {
	t0 := time.Date(2027, 3, 27, 23, 59, 58, 0, time.UTC)
	if got := peakDrawW([]relSample{{drawW: 0}, {drawW: 7200}, {drawW: 3600}}); got != 7200 {
		t.Errorf("peak %.1f W, want 7200", got)
	}
	if got := peakDrawW(nil); got != 0 {
		t.Errorf("peak of none %.1f W", got)
	}
	f := dayFigures{baselineAt: t0}
	if got := f.referenceFrom(t0.Add(-time.Minute)); !got.Equal(t0) {
		t.Errorf("start before the baseline is %s", got)
	}
	if got := f.referenceFrom(t0.Add(time.Minute)); !got.Equal(t0.Add(time.Minute)) {
		t.Errorf("start after the baseline is %s", got)
	}
}

// REQ-LOCAL-TIME-001.C2, REQ-UNOBSERVED-ENERGY-001.C2, PER-MAINTAINER-001.C2:
// on the played day's real ledger, stale intervals before midnight widen the
// lower bound by the peak draw over their length: a split exactly at the
// widened bound passes (boundary), one just beyond fails (near-miss), and the
// same split fails with no stale interval (positive use of the slack).
func TestAccountedDayMidnightLowerBoundHoldsTheStaleEstimate(t *testing.T) {
	p := sharedShortDay(t)
	f := accountedDay(t, p)
	start, _ := calendar.Day(f.zone, p.mid.At)
	from := f.referenceFrom(start)
	f.staleSpans = []staleSpan{{from: from.Add(-30 * time.Second), dt: 6 * time.Second}}
	lower := f.peakW * (6 * time.Second).Hours()
	if got := f.midnightLowerExtra(from); math.Abs(got-lower) > 1e-9 || lower <= 0 {
		t.Fatalf("lower slack %.4f Wh, want %.4f", got, lower)
	}
	ref := meterAt(p.r.sample, from) - meterAt(p.r.sample, f.baselineAt)
	tol := f.referenceTolWh(p.r.sample, from, f.baselineAt, p.inst.Tuning().DecisionBound)
	got := midnightSplit(p, p.mid)
	for _, c := range []struct {
		name    string
		target  float64
		stale   bool
		wantErr bool
	}{
		{"exactly at the widened bound", ref - tol - lower + 1e-6, true, false},
		{"just beyond the widened bound", ref - tol - lower - 0.01, true, true},
		{"the same split without the stale interval", ref - tol - lower + 1e-6, false, true},
	} {
		g := f
		if !c.stale {
			g.staleSpans = nil
		}
		l := p.mid
		site := l.Site
		site.Today.SolarWh += got - c.target
		l.Site = site
		if err := g.midnightErr(p, l, from); (err != nil) != c.wantErr {
			t.Errorf("%s: error %v, want error %v", c.name, err, c.wantErr)
		}
	}
}

// PER-MAINTAINER-001.C2, DEC-SYNTHETIC-DAY-COMMANDS-COMPARED-IN-PARITY-HARNESS,
// DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY: the day's totals agree with the
// predecessor's within the one tolerance the whole-day check uses, no looser
// than one percent of the day's load energy: totals that differ by exactly the
// tolerance agree (boundary), a total just beyond it does not (near-miss) and
// the failure names the total, both figures and the tolerance, and the same
// totals agree (positive).
func TestEnergyTotalsAgreeWithinTheOneTolerance(t *testing.T) {
	for _, day := range []float64{100, 400, 5000} {
		if tol := agreementTolerance(day); tol > accountingAgreement*day || tol <= 0 {
			t.Errorf("the tolerance for a day of %.0f Wh is %.2f Wh, looser than %.0f%%", day, tol, 100*accountingAgreement)
		}
	}
	const day = 400.0 // a share of 4 Wh, under the cap
	tol := agreementTolerance(day)
	if tol != 4 {
		t.Fatalf("the tolerance for a day of %.0f Wh is %v Wh, want 4", day, tol)
	}
	for _, c := range []struct {
		name      string
		got, want float64
		fails     bool
	}{
		{"the same", 250, 250, false},
		{"exactly the tolerance above", 254, 250, false},
		{"exactly the tolerance below", 246, 250, false},
		{"just beyond the tolerance above", 254.01, 250, true},
		{"just beyond the tolerance below", 245.99, 250, true},
	} {
		err := agreementErr("solar", c.got, c.want, tol, day)
		if (err != nil) != c.fails {
			t.Errorf("%s: error %v, want failure %v", c.name, err, c.fails)
		}
		if err != nil {
			for _, want := range []string{"solar", fmt.Sprintf("%.2f", c.got), fmt.Sprintf("%.2f", c.want), "4.00 Wh"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%s: the failure %q does not name %q", c.name, err, want)
				}
			}
		}
	}
	// a long day is held to the cap, not to the share
	if got := agreementTolerance(5000); got != accountingAgreementCapWh {
		t.Errorf("the tolerance for a day of 5000 Wh is %v Wh, want the cap %v", got, accountingAgreementCapWh)
	}
}
