package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// settled is a rig whose load has started on the given surplus and has
// settled at the level it was started at.
func settled(t *testing.T, s rs.Setup, w float64) *rs.Rig {
	t.Helper()
	r := rs.New(t, s)
	r.SetSurplus(w)
	r.Run(every + r.Params().StartTime + 60*time.Second)
	if r.LevelW() < r.Params().FloorW {
		t.Fatalf("the load did not start on a surplus of %v W", w)
	}
	return r
}

// REQ-RAISE-BOUND-001.C1: no raise takes a load above the level the newest
// site measurement supports with the configured export margin.
func TestNoRaiseExceedsTheLatestMeasurement(t *testing.T) {
	t.Run("positive", func(t *testing.T) {
		// A surplus that climbs, falls and climbs: after every measurement
		// the commanded level is within what that measurement supports.
		p := rs.New(t, rs.Setup{}).Params()
		r := rs.New(t, rs.Setup{})
		var peak float64
		for _, w := range []float64{4000, 3000, 5000, 2000, 4300, 4300, 4300} {
			r.SetSurplus(w)
			for i := 0; i < 20; i++ {
				r.Run(every)
				if bound := w - p.ExportMarginW; r.LevelW() > bound && r.LevelW() > p.FloorW {
					t.Fatalf("at %v the load is commanded %v W on a surplus of %v W, above the %v W it supports", r.Elapsed(), r.LevelW(), w, bound)
				}
				peak = max(peak, r.LevelW())
			}
		}
		if peak <= p.FloorW {
			t.Errorf("the load never rose above its floor (%v W)", p.FloorW)
		}
	})
	// A raise by one step needs the surplus to support the new level with the
	// margin and the hysteresis.
	raiseSurplus := func(base float64, p rs.Params) float64 {
		return base + p.StepW + p.ExportMarginW + p.HysteresisW
	}
	t.Run("near-miss", func(t *testing.T) {
		p := rs.New(t, rs.Setup{}).Params()
		r := settled(t, rs.Setup{}, 4000)
		base := r.LevelW()
		r.SetSurplus(raiseSurplus(base, p) - 1)
		r.Run(300 * time.Second)
		if r.LevelW() != base {
			t.Errorf("raised from %v W to %v W on a surplus one watt short of supporting it", base, r.LevelW())
		}
		// The surplus supports the level with the margin but not the
		// hysteresis, and the decision says it is the hysteresis that holds
		// the raise: one watt either side of the hysteresis edge.
		if got := r.Binding(); got != "rise-hysteresis" {
			t.Errorf("binding %q one watt short of the hysteresis, want rise-hysteresis", got)
		}
	})
	// The bound is the surplus less the configured export margin: with the
	// margin set well above the default, a surplus that would support the
	// next level on the default margin does not raise, and the surplus that
	// supports it on the configured one does, whatever the hysteresis.
	t.Run("margin", func(t *testing.T) {
		wide := rs.Setup{Tuning: map[string]string{"export_margin_w": "400"}}
		p := rs.New(t, wide).Params()
		if p.ExportMarginW != 400 {
			t.Fatalf("margin %v W, want the 400 W placed in the tuning", p.ExportMarginW)
		}
		r := settled(t, wide, 4000)
		base := r.LevelW()
		short := raiseSurplus(base, p) - 1
		r.SetSurplus(short)
		r.Run(300 * time.Second)
		if r.LevelW() != base {
			t.Errorf("raised from %v W to %v W on %v W, one watt short of supporting a step with the %v W margin", base, r.LevelW(), short, p.ExportMarginW)
		}
		r.SetSurplus(raiseSurplus(base, p))
		r.Run(300 * time.Second)
		if r.LevelW() != base+p.StepW {
			t.Errorf("level %v W, want one step above %v W on a surplus that supports it with the margin", r.LevelW(), base)
		}
		if bound := raiseSurplus(base, p) - p.ExportMarginW; r.LevelW() > bound {
			t.Errorf("level %v W above the %v W the surplus supports", r.LevelW(), bound)
		}
	})
	t.Run("boundary", func(t *testing.T) {
		p := rs.New(t, rs.Setup{}).Params()
		r := settled(t, rs.Setup{}, 4000)
		base := r.LevelW()
		w := raiseSurplus(base, p)
		r.SetSurplus(w)
		r.Run(300 * time.Second)
		if r.LevelW() != base+p.StepW {
			t.Errorf("level %v W on a surplus that exactly supports %v W, want it raised one step", r.LevelW(), base+p.StepW)
		}
		if r.LevelW() > w-p.ExportMarginW {
			t.Errorf("level %v W above the %v W the surplus supports", r.LevelW(), w-p.ExportMarginW)
		}
	})
}

// REQ-NO-OVERSTATED-SURPLUS-001.C2: a site measurement taken between a
// commanded change and the first measurement showing the load's response, or
// the end of its declared response time if that comes first, justifies
// holding or reducing and never raising; a load that has not responded by
// then is treated as not following.
func TestMidChangeMeasurementJustifiesNoRaise(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	ladder := func(t *testing.T, lag time.Duration) *rs.Rig {
		r := rs.New(t, rs.Setup{Load: rs.LoadModel{FollowLag: lag}})
		r.SetSurplus(3000)
		r.Run(200 * time.Second)
		r.SetSurplus(3600)
		r.Run(15 * time.Second)
		r.SetSurplus(5000) // more than the load is yet drawing can show
		r.Run(300 * time.Second)
		return r
	}
	// onlyAfterResponse asserts each raise came after the load, at its lag,
	// had followed the change before it. The clause ends the window at the
	// first measurement showing the response, or the declared response time
	// if that is first, so a load that follows within it may be raised
	// before it, and one that has not followed by then is not raised until
	// it has: the lag bounds both.
	onlyAfterResponse := func(t *testing.T, r *rs.Rig, lag time.Duration) {
		t.Helper()
		rs := raises(r)
		if len(rs) < 2 {
			t.Fatalf("%d raises, want the surplus to raise the load twice", len(rs))
		}
		for _, x := range rs {
			if d := x.At.Sub(x.Prev); d <= lag {
				t.Errorf("raised to %v W %v after the change before it, inside the load's lag (%v) with the response time %v", x.W, d, lag, p.ResponseTime)
			}
		}
	}
	t.Run("positive", func(t *testing.T) {
		// A load slower than its response time is not raised again until it
		// has followed.
		lag := p.ResponseTime + 5*time.Second
		onlyAfterResponse(t, ladder(t, lag), lag)
		// A measurement mid-change still justifies reducing: a surplus that
		// vanishes while the change is yet to be followed takes the load down.
		d := ladder(t, lag)
		held := d.LevelW()
		d.SetSurplus(0)
		d.Run(p.ResponseTime / 2)
		d.Run(300 * time.Second)
		if d.LevelW() >= held {
			t.Errorf("the load stayed at %v W (was %v W) through a loss of all surplus", d.LevelW(), held)
		}
		// One that never follows is treated as not following: never raised.
		r := rs.New(t, rs.Setup{})
		r.SetSurplus(3000)
		r.Run(150 * time.Second)
		r.Ignore(p.FloorW)
		r.SetSurplus(5000)
		r.Run(600 * time.Second)
		for _, x := range raises(r) {
			t.Errorf("raised to %v W a load that was not following its commands", x.W)
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		// A load that follows just inside its response time.
		lag := p.ResponseTime - time.Second
		onlyAfterResponse(t, ladder(t, lag), lag)
	})
	t.Run("boundary", func(t *testing.T) {
		// A load that follows exactly at its response time, and one that
		// follows at once.
		onlyAfterResponse(t, ladder(t, p.ResponseTime), p.ResponseTime)
		onlyAfterResponse(t, ladder(t, 0), 0)
		// A measurement exactly at the end of the response time is still
		// taken mid-change (a measurement less than the response time
		// after the change never confirms it, and one at exactly the response
		// time can still show the draw from before: the same boundary the
		// core's Responded states, REQ-CHANGE-CONFIRMATION-001.C1), so it is no evidence for a raise;
		// the first measurement a tick after it is. The next raise on a
		// surplus that stays high is therefore exactly the response time and
		// one tick after the first raise, plus the evidence time that rise
		// needs: not a tick sooner (the measurement at the response time
		// counted) and not a tick later (the one after it did not).
		if p.ResponseTime%every != 0 {
			t.Fatalf("response time %v is off the %v measurement grid: the boundary measurement falls between decisions", p.ResponseTime, every)
		}
		rs := raises(ladder(t, p.ResponseTime+5*time.Second))
		if len(rs) < 2 {
			t.Fatalf("%d raises, want two", len(rs))
		}
		// Evidence is judged at measurements, so the evidence time rounds up
		// to the next whole tick.
		need := p.RiseEvidence(rs[1].W - rs[1].From)
		need = (need + every - 1) / every * every
		if got, want := rs[1].At.Sub(rs[0].At), p.ResponseTime+every+need; got != want {
			t.Errorf("second raise %v after the first, want %v: the response time %v, a tick, and the evidence its rise needs (%v, to the tick)", got, want, p.ResponseTime, need)
		}
	})
}

// REQ-NO-OVERSTATED-SURPLUS-001.C4: no raise or start rests on a surplus
// figure that a change in a load's own draw, between that load's measurement
// and the site measurement it is combined with, could have overstated.
func TestNoRaiseRestsOnAFigureTheLoadsOwnChangeOverstated(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	const w = 3000
	// A load measured every 2 x the site's cadence, 5 s out of step.
	slow := rs.LoadModel{MeterEvery: 2 * every, MeterOffset: every / 2}
	afterReading := func(r *rs.Rig, after time.Duration) {
		for r.Elapsed()%slow.MeterEvery != slow.MeterOffset {
			r.Run(time.Second)
		}
		r.Run(after)
	}
	// The load stops by itself the given time after one of its readings: the
	// site measurements that follow are paired with a reading still showing
	// its draw, which would count that draw as surplus.
	stopsAfterReading := func(t *testing.T, after time.Duration) {
		t.Helper()
		r := settled(t, rs.Setup{Load: slow}, w)
		afterReading(r, after)
		level := r.LevelW()
		stopped := len(raises(r))
		r.StopByItself()
		r.Refuse(true) // and stays stopped, so no later command masks the change
		for i := 0; i < 30; i++ {
			r.Run(every)
			if r.LevelW() > w-p.ExportMarginW {
				t.Fatalf("at %v the load is commanded %v W on a surplus of %v W: its own stop was counted as surplus", r.Elapsed(), r.LevelW(), w)
			}
		}
		for _, x := range raises(r)[stopped:] {
			if x.W > level {
				t.Errorf("raised to %v W above the %v W it was at, after the load stopped by itself", x.W, level)
			}
		}
	}
	// A start on a surplus its own stop overstated: the system takes the load
	// off on a lost surplus, its last reading still showing the draw; no start
	// is then justified while the surplus stays lost.
	startsAfterOwnStop := func(t *testing.T, after time.Duration) {
		t.Helper()
		r := settled(t, rs.Setup{Load: slow}, w)
		afterReading(r, after)
		r.SetSurplus(0)
		changes := len(r.Changes())
		r.Run(10 * time.Minute)
		off := -1
		for i, c := range r.Changes() {
			if i >= changes && c.W == 0 {
				off = i
				break
			}
		}
		if off < 0 {
			t.Fatalf("the load was never taken off on a lost surplus")
		}
		for _, c := range r.Changes()[off+1:] {
			t.Errorf("started at %v W at %v on a lost surplus: the draw it just stopped was counted as surplus", c.W, c.At.Sub(r.Epoch()))
		}
	}
	// A start the stale draw reading alone would justify: the load stops by
	// itself with the true surplus half its floor, while the
	// reading still showing its draw would count that draw too and make the
	// surplus look ample.
	startsOnOverstatedSurplus := func(t *testing.T, after time.Duration) {
		t.Helper()
		r := settled(t, rs.Setup{Load: slow}, w)
		afterReading(r, after)
		changes := len(r.Changes())
		r.StopByItself()
		r.SetSurplus(p.FloorW / 2)
		r.Run(10 * time.Minute)
		off := -1
		for i, c := range r.Changes() {
			if i >= changes && c.W == 0 {
				off = i
				break
			}
		}
		if off < 0 {
			t.Fatalf("the load was never taken off on a surplus short of its floor")
		}
		for _, c := range r.Changes()[off+1:] {
			t.Errorf("started at %v W at %v on a true surplus of %v W, short of the %v W floor: the stale draw was counted", c.W, c.At.Sub(r.Epoch()), p.FloorW/2, p.FloorW)
		}
	}
	t.Run("positive", func(t *testing.T) {
		stopsAfterReading(t, time.Second)
		startsAfterOwnStop(t, time.Second)
		startsOnOverstatedSurplus(t, time.Second)
	})
	t.Run("near-miss", func(t *testing.T) {
		// A reading taken after the change shows it: the surplus is the true
		// one, and the raise it supports is allowed.
		r := settled(t, rs.Setup{Load: slow}, w)
		level := r.LevelW()
		r.StopByItself()
		r.Run(slow.MeterEvery + every) // a reading and a site measurement follow
		r.SetSurplus(w + 2000)
		r.Run(10 * time.Minute)
		if r.LevelW() <= level {
			t.Errorf("level %v W, want the load taken above its %v W once its own reading showed the stop and the surplus rose", r.LevelW(), level)
		}
		stopsAfterReading(t, every)
		startsAfterOwnStop(t, every)
		startsOnOverstatedSurplus(t, every)
	})
	t.Run("boundary", func(t *testing.T) {
		// Stopping at the instant of the reading: the reading shows it.
		stopsAfterReading(t, 0)
		startsAfterOwnStop(t, 0)
		startsOnOverstatedSurplus(t, 0)
	})
}

// REQ-NO-OVERSTATED-SURPLUS-001.C5: while the site and a load's own draw
// keep being freshly measured, the moments at which they are measured never
// stop surplus that has persisted for the configured time from starting or
// raising that load.
func TestMeasurementTimingNeverStallsAStartOrRaise(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	cases := map[string]rs.LoadModel{
		"positive":   {MeterEvery: every, MeterOffset: 3 * time.Second},
		"near-miss":  {MeterEvery: 2 * every, MeterOffset: 7 * time.Second},
		"boundary":   {MeterEvery: p.LoadFreshness - time.Second, MeterOffset: 11 * time.Second},
		"aligned":    {MeterEvery: every},
		"every read": {},
	}
	for name, lm := range cases {
		t.Run(name, func(t *testing.T) {
			cadence := max(every, lm.MeterEvery)
			r := rs.New(t, rs.Setup{Load: lm})
			r.SetSurplus(3000)
			r.Run(10 * time.Minute)
			got, ok := startedAt(r)
			if limit := every + p.StartTime + 4*cadence; !ok || got > limit {
				t.Fatalf("started at %v (%v), want within %v: timing alone held back a persisted surplus", got, ok, limit)
			}
			before := r.LevelW()
			bump := r.Elapsed()
			r.SetSurplus(4000)
			r.Run(10 * time.Minute)
			var at time.Duration
			for _, x := range raises(r) {
				if x.At.After(r.Epoch().Add(bump)) {
					at = x.At.Sub(r.Epoch()) - bump
					break
				}
			}
			if limit := p.EvidenceMin + 4*cadence; at == 0 || at > limit {
				t.Errorf("raised %v after the surplus rose from %v W (level now %v W), want within %v", at, before, r.LevelW(), limit)
			}
		})
	}
}

// REQ-NO-OVERSTATED-SURPLUS-001.C5 binds only while the load's own draw keeps
// being freshly measured. Where it is not, the clause says nothing: a
// stale reading is one older than its freshness bound or missing
// (DEF-STALE-MEASUREMENT) and a load without a fresh measurement of its own
// draw is never started or raised (DEC-PREDECESSOR-DIVERGENCES,
// unmeasured-load-floor-or-off). The definition says "older than"; the site
// reading's freshness boundary (TestSilentSourceIsStaleOnceTheFreshnessBoundHasPassed)
// pins a reading stale once it is as old as the bound, and the load's reading
// is held to the same boundary.
func TestAStaleLoadReadingNeverStartsOrRaises(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	t.Run("positive", func(t *testing.T) {
		// A load meter that never speaks: the load is never started.
		r := rs.New(t, rs.Setup{})
		r.SilenceLoadMeter()
		r.SetSurplus(3000)
		r.Run(10 * time.Minute)
		if at, ok := startedAt(r); ok {
			t.Errorf("started at %v with no reading of its own draw", at)
		}
	})
	afterSilence := func(t *testing.T) (*rs.Rig, time.Time) {
		r := rs.New(t, rs.Setup{})
		r.SetSurplus(3000)
		r.Run(5 * time.Minute)
		if r.LevelW() == 0 {
			t.Fatalf("never started before its meter fell silent")
		}
		r.SilenceLoadMeter()
		silent := r.Epoch().Add(r.Elapsed())
		r.SetSurplus(5000)
		r.Run(10 * time.Minute)
		return r, silent
	}
	t.Run("near-miss", func(t *testing.T) {
		// One tick past the bound with the meter silent: no raise at or after
		// the first decision that reading is stale at.
		r, silent := afterSilence(t)
		for _, x := range raises(r) {
			if !x.At.Before(silent.Add(p.LoadFreshness + every)) {
				t.Errorf("raised to %v W at %v after the load's meter fell silent, its last reading %v older than its freshness bound", x.W, x.At.Sub(silent), x.At.Sub(silent)-p.LoadFreshness)
			}
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// A reading as old as the bound is stale: no raise at that instant or
		// after. (Before it the reading is fresh, so a raise there is allowed
		// and is not asserted either way.)
		r, silent := afterSilence(t)
		for _, x := range raises(r) {
			if !x.At.Before(silent.Add(p.LoadFreshness)) {
				t.Errorf("raised to %v W at %v, when the reading was %s old, the freshness bound", x.W, x.At.Sub(silent), p.LoadFreshness)
			}
		}
	})
}

// The load's reading is at least as old as its freshness bound at every
// other decision here (DEF-STALE-MEASUREMENT), while every site measurement
// is still paired with a load measurement: the load meter reads at each
// other site measurement and the site is measured once per freshness bound,
// so a decision falls exactly at the bound. Nothing but the freshness of the
// load's own reading keeps a start or raise from happening on that
// decision; the same surplus that raises the load at the decisions where the
// reading is younger must not at those where it is as old as the bound or
// older (REQ-NO-OVERSTATED-SURPLUS-001.C5 binds only while it is fresh).
func TestALoadReadingAtOrPastItsFreshnessBoundNeverStartsOrRaises(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	// "at the bound" is aligned, so a decision falls exactly at the bound;
	// "a second inside it" reads a second after a site measurement, so they
	// fall a second inside it and a second either side; "past it" is a site
	// meter slower than the bound, so they fall well past it.
	for name, c := range map[string]struct{ site, period, offset time.Duration }{
		"at the bound":       {p.LoadFreshness, 2 * p.LoadFreshness, 0},
		"a second inside it": {p.LoadFreshness, 2 * p.LoadFreshness, time.Second},
		"past it":            {p.LoadFreshness + 5*time.Second, 2 * (p.LoadFreshness + 5*time.Second), 0},
	} {
		period, offset := c.period, c.offset
		t.Run(name, func(t *testing.T) {
			r := rs.New(t, rs.Setup{MeterEvery: c.site, Load: rs.LoadModel{MeterEvery: period, MeterOffset: offset}})
			r.SetSurplus(2000)
			r.Run(10 * period)
			for w := 2200.0; w < 4600; w += 300 {
				r.SetSurplus(w)
				r.Run(3 * period)
			}
			// age is how old the newest reading of the load's draw is at a time.
			age := func(at time.Time) time.Duration {
				since := at.Sub(r.Epoch()) - offset
				if since < 0 {
					return since
				}
				return since % period
			}
			var younger int
			prev := 0.0
			for _, c := range r.Changes() {
				if c.W > prev {
					if a := age(c.At); a >= p.LoadFreshness {
						t.Errorf("raised to %v W at %v, its newest reading %v old (bound %v)", c.W, c.At.Sub(r.Epoch()), a, p.LoadFreshness)
					} else {
						younger++
					}
				}
				prev = c.W
			}
			if younger < 2 {
				t.Errorf("only %d starts or raises where the reading is younger than its bound", younger)
			}
			var atBound bool
			for _, d := range r.Decisions() {
				atBound = atBound || age(d.At) >= p.LoadFreshness
			}
			if !atBound {
				t.Errorf("no decision fell where the reading was as old as its bound")
			}
		})
	}
}

// longEvidence is a tuning that makes a raise need a whole minute of
// sustained surplus, so the time it rests on spans several site measurements.
var longEvidence = map[string]string{"evidence_min": "60s"}

// riseSurplus is the surplus that supports a raise of one step from base.
func riseSurplus(base float64, p rs.Params) float64 {
	return base + p.StepW + p.ExportMarginW + p.HysteresisW
}

// REQ-RAISE-BOUND-001.C2: no raise rests on surplus that has persisted for
// less than the configured time. Surplus that supports a step appears at the
// first site measurement after X and is judged from that measurement to the
// latest that shows it, so it has persisted for the configured time at the
// measurement that long after the first.
func TestNoRaiseOnBriefSurplus(t *testing.T) {
	setup := rs.Setup{Tuning: longEvidence}
	p := rs.New(t, setup).Params()
	need := p.RiseEvidence(p.StepW)
	if need <= every || need%every != 0 {
		t.Fatalf("the evidence a step needs is %v, want a whole number of measurements over one", need)
	}
	// held is a rig whose load has settled, then sees surplus supporting one
	// more step for d, and then the surplus it settled on again.
	held := func(t *testing.T, d time.Duration) (r *rs.Rig, base float64, x time.Duration) {
		t.Helper()
		r = settled(t, setup, 2500)
		base, x = r.LevelW(), r.Elapsed()
		r.SetSurplus(riseSurplus(base, p))
		r.Run(d)
		r.SetSurplus(2500)
		r.Run(10 * time.Minute)
		return r, base, x
	}
	t.Run("positive", func(t *testing.T) {
		// Surplus that stays is raised on, and not before it has persisted for
		// the configured time from the first measurement that showed it.
		r, base, x := held(t, 5*time.Minute)
		rs := raises(r)
		if len(rs) == 0 || rs[0].From != base || rs[0].W != base+p.StepW {
			t.Fatalf("raises %v, want one step above %v W", rs, base)
		}
		if got, want := rs[0].At.Sub(r.Epoch())-x, every+need; got != want {
			t.Errorf("raised %v after the surplus appeared, want %v: the first measurement showing it and the configured time %v", got, want, need)
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		// Surplus that goes again one measurement before it has persisted for
		// the configured time raises nothing.
		r, base, _ := held(t, need)
		if len(raises(r)) != 0 || maxLevel(r) > base {
			t.Errorf("raised to %v W on surplus that persisted %v, less than %v", maxLevel(r), need-every, need)
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// Surplus whose last measurement is exactly the configured time after
		// its first has persisted for it, and raises; the same measurement
		// the surplus then goes with, one later, does not.
		r, base, x := held(t, need+every)
		rs := raises(r)
		if len(rs) != 1 || rs[0].W != base+p.StepW {
			t.Fatalf("raises %v after surplus persisted exactly %v, want one step above %v W", rs, need, base)
		}
		if got, want := rs[0].At.Sub(r.Epoch())-x, every+need; got != want {
			t.Errorf("raised %v after the surplus appeared, want %v", got, want)
		}
		// The same surplus going one measurement sooner has persisted less.
		if sooner, b, _ := held(t, need); len(raises(sooner)) != 0 || maxLevel(sooner) > b {
			t.Errorf("raised to %v W on surplus that went one measurement short of %v", maxLevel(sooner), need)
		}
	})
}

// REQ-CHANGE-CONFIRMATION-001.C1: a load measurement taken less than the
// declared response time after a change never confirms that change. What
// confirmation gates is the next raise, so it is judged through that: a load
// that shows the change in a measurement inside the response time, however
// early, is raised again no sooner than the first measurement past the
// response time and the evidence the next rise needs, and one that has not
// shown it by then is raised only once it has. The site meter delivers every
// 2.5 s so that measurements fall inside the response time.
func TestMeasurementInsideTheResponseTimeDoesNotConfirm(t *testing.T) {
	const tick = 2500 * time.Millisecond
	setup := func(lag time.Duration) rs.Setup {
		return rs.Setup{MeterEvery: tick, Load: rs.LoadModel{FollowLag: lag}}
	}
	p := rs.New(t, setup(0)).Params()
	if p.ResponseTime%tick != 0 || p.ResponseTime < 2*tick {
		t.Fatalf("response time %v leaves no measurement inside it at %v", p.ResponseTime, tick)
	}
	// ladder raises the load, then offers surplus for another raise, and
	// gives the gap between the first two raises and the evidence the second
	// needed, to the tick.
	ladder := func(t *testing.T, lag time.Duration) (gap, need time.Duration) {
		t.Helper()
		r := rs.New(t, setup(lag))
		r.SetSurplus(3000)
		r.Run(200 * time.Second)
		r.SetSurplus(3600)
		r.Run(15 * time.Second)
		r.SetSurplus(5000)
		r.Run(300 * time.Second)
		rs := raises(r)
		if len(rs) < 2 {
			t.Fatalf("%d raises, want two", len(rs))
		}
		need = (p.RiseEvidence(rs[1].W-rs[1].From) + tick - 1) / tick * tick
		return rs[1].At.Sub(rs[0].At), need
	}
	// A load that shows its change by the first measurement past the response
	// time confirms it there, and is raised again once that evidence is in.
	for _, c := range []struct {
		name string
		lag  time.Duration
	}{
		{"positive: shows the change at once", 0},
		{"near-miss: shows it a measurement inside the response time", p.ResponseTime - tick},
		{"boundary: shows it exactly at the response time", p.ResponseTime},
		{"boundary: shows it at the first measurement past it", p.ResponseTime + tick},
	} {
		t.Run(c.name, func(t *testing.T) {
			gap, need := ladder(t, c.lag)
			if want := p.ResponseTime + tick + need; gap != want {
				t.Errorf("raised again %v after the change, want %v: the first measurement past the response time %v and the evidence it needs %v", gap, want, p.ResponseTime, need)
			}
		})
	}
	t.Run("boundary: not shown by the first measurement past it", func(t *testing.T) {
		// A load that shows the change a measurement later was not confirmed
		// by the one before: it is raised again once the evidence is in from
		// the measurement that showed it.
		_, need := ladder(t, 0)
		lag := p.ResponseTime + tick + need + tick
		gap, _ := ladder(t, lag)
		if gap != lag {
			t.Errorf("raised again %v after the change, want %v: the measurement that first showed it, one past the first the next rise could otherwise be judged at (%v)", gap, lag, p.ResponseTime+tick+need)
		}
	})
}

// REQ-CHANGE-CONFIRMATION-001.C3: what confirms a load's change is a
// measurement of the load's own draw. A site reading that moves while the
// load's own draw does not, such as one that moves as it would had the load
// followed, never confirms the change: a load that has not shown the raise in
// its own draw is not raised again, however the site reading moves and for
// however long past the response time, and one that has shown it is. A
// confirmation judged on the site meter would raise the first load again once
// the reading had moved past the response time.
func TestSiteReadingMovingWithoutTheLoadsDrawDoesNotConfirm(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	// run raises the load once, by far more than the tolerance, then holds
	// its draw where it was (or lets it follow) while the surplus the site
	// meter shows takes further values from the response time on, within the
	// time the evidence for a further rise takes. The time an under-drawing
	// load is cut back after is made long: after a cut its draw would
	// truthfully follow a lower command, which is a different change.
	setup := rs.Setup{Tuning: map[string]string{"underdraw_time": "1h"}}
	run := func(t *testing.T, follows bool) (first, later []raise, r *rs.Rig) {
		t.Helper()
		r = rs.New(t, setup)
		r.SetSurplus(3000)
		r.Run(200 * time.Second)
		base := r.LevelW()
		if base < p.FloorW {
			t.Fatalf("the load did not start")
		}
		if !follows {
			r.Ignore(base) // it keeps drawing what it did whatever it is commanded
		}
		r.SetSurplus(3000 + 2*p.ToleranceW)
		for i := 0; i < 24 && len(raises(r)) == 0; i++ {
			r.Run(every)
		}
		r.Run(p.ResponseTime + every)
		first = raises(r)
		if len(first) == 0 || first[0].From != base || first[0].W-base <= p.ToleranceW {
			t.Fatalf("raises %v, want a first one from %v W by more than the tolerance %v W", first, base, p.ToleranceW)
		}
		// The site reading now moves, as it would had the load followed the
		// raise and then as it would on a further rise in surplus.
		for _, w := range []float64{3000 + p.ToleranceW, 3000 + 4*p.ToleranceW, 3000 + 6*p.ToleranceW} {
			r.SetSurplus(w)
			r.Run(p.UnderdrawTime / 4)
		}
		r.Run(300 * time.Second) // far longer than the evidence a further rise needs
		return first, raises(r)[len(first):], r
	}
	t.Run("positive: a load that shows the raise in its draw is raised again", func(t *testing.T) {
		if _, later, _ := run(t, true); len(later) == 0 {
			t.Errorf("a load following its raise was never raised again on a rising surplus")
		}
	})
	t.Run("near-miss and boundary: a load whose draw did not move is never raised again", func(t *testing.T) {
		// The site reading moved at, before and long past the response time
		// after the raise, by the change the raise would have made and by
		// more; the load's draw never moved.
		first, later, r := run(t, false)
		for _, x := range later {
			t.Errorf("raised to %v W on a site reading that moved while the load's own draw did not", x.W)
		}
		if r.LevelW() != first[0].W {
			t.Errorf("commanded %v W, want it held at the %v W raised to while the load's draw did not move", r.LevelW(), first[0].W)
		}
	})
}

// REQ-CHANGE-CONFIRMATION-001.C1: the response time that governs when a change
// is confirmed is the installation's where it states one, and the device type's
// declared one where it does not. The ladder of TestMeasurementInsideTheResponseTimeDoesNotConfirm
// runs again with a response time stated longer than the declared one and again
// with one stated shorter: a measurement of the load's own draw at the stated
// time does not confirm the change and the first measurement after it does.
//   - Positive: a load that shows its change at once is raised again once the
//     first measurement past the stated time and the evidence the next rise
//     needs are in.
//   - Near-miss: one that shows it a measurement inside the stated time is.
//   - Boundary: one that shows it exactly at the stated time is, and one that
//     shows it at the first measurement past it is; one that has not shown it
//     by then is raised only once it has.
func TestMeasurementAtAStatedResponseTimeDoesNotConfirm(t *testing.T) {
	t.Parallel()
	const tick = 2500 * time.Millisecond
	declared := rs.New(t, rs.Setup{MeterEvery: tick}).Params().ResponseTime
	for _, c := range []struct {
		name   string
		stated time.Duration
	}{{"longer than the declared", declared + 2*time.Duration(tick)}, {"shorter than the declared", declared - 2*time.Duration(tick)}} {
		t.Run(c.name, func(t *testing.T) {
			setup := func(lag time.Duration) rs.Setup {
				return rs.Setup{MeterEvery: tick, ResponseTime: c.stated.String(), Load: rs.LoadModel{FollowLag: lag}}
			}
			p := rs.New(t, setup(0)).Params()
			if p.ResponseTime != c.stated || p.ResponseTime == declared {
				t.Fatalf("the response time is %v, want the %v the installation states, not the declared %v", p.ResponseTime, c.stated, declared)
			}
			if p.ResponseTime%tick != 0 || p.ResponseTime < 2*tick {
				t.Fatalf("response time %v leaves no measurement inside it at %v", p.ResponseTime, tick)
			}
			ladder := func(t *testing.T, lag time.Duration) (gap, need time.Duration) {
				t.Helper()
				r := rs.New(t, setup(lag))
				r.SetSurplus(3000)
				r.Run(200 * time.Second)
				r.SetSurplus(3600)
				r.Run(15 * time.Second)
				r.SetSurplus(5000)
				r.Run(300 * time.Second)
				rs := raises(r)
				if len(rs) < 2 {
					t.Fatalf("%d raises, want two", len(rs))
				}
				need = (p.RiseEvidence(rs[1].W-rs[1].From) + tick - 1) / tick * tick
				return rs[1].At.Sub(rs[0].At), need
			}
			for _, l := range []struct {
				name string
				lag  time.Duration
			}{
				{"positive: shows the change at once", 0},
				{"near-miss: shows it a measurement inside the stated time", p.ResponseTime - tick},
				{"boundary: shows it exactly at the stated time", p.ResponseTime},
				{"boundary: shows it at the first measurement past it", p.ResponseTime + tick},
			} {
				t.Run(l.name, func(t *testing.T) {
					gap, need := ladder(t, l.lag)
					if want := p.ResponseTime + tick + need; gap != want {
						t.Errorf("raised again %v after the change, want %v: the first measurement past the stated response time %v and the evidence it needs %v", gap, want, p.ResponseTime, need)
					}
				})
			}
			t.Run("boundary: not shown by the first measurement past it", func(t *testing.T) {
				_, need := ladder(t, 0)
				lag := p.ResponseTime + tick + need + tick
				if gap, _ := ladder(t, lag); gap != lag {
					t.Errorf("raised again %v after the change, want %v: the measurement that first showed it", gap, lag)
				}
			})
		})
	}
}

// REQ-CHANGE-CONFIRMATION-001.C3: a change to a load is not confirmed by a
// measurement of another load's draw moving as the change would, however long
// after the change it arrives, including at the first measurement after the
// response time; it is confirmed by the load's own measured draw moving as the
// change would. The second load is raised once, by far more than the tolerance,
// and keeps drawing what it did (its own draw never moves) while the first load
// on the site takes on the draw the raise would have added; the site then offers
// more surplus, as the evidence for a further raise needs.
//   - Positive: the first's draw moving a measurement inside the response time,
//     and a long time after the change, never raises the second again.
//   - Near-miss: the same arrangement with the second's own draw following its
//     raise raises it again.
//   - Boundary: the first's draw moving at the response time and at the first
//     measurement after it, the one the second's own draw confirms at, still does
//     not.
func TestAnotherLoadsDrawMovingAsTheChangeWouldDoesNotConfirm(t *testing.T) {
	t.Parallel()
	probe := rs.New(t, rs.Setup{SecondLoad: true})
	p, q := probe.Params(), probe.Second().Params()
	// run settles both loads on surplus that leaves the second room above its
	// floor, raises the surplus so the second is raised by more than the
	// tolerance, moves the first's draw by that raise after the given time, and
	// says what the second was raised by and the raises that came after.
	run := func(t *testing.T, follows bool, firstAfter time.Duration) (first rs.Delivery, later []rs.Delivery) {
		t.Helper()
		r := rs.New(t, rs.Setup{SecondLoad: true, SiteHardLimitA: "60", Tuning: map[string]string{"underdraw_time": "1h"}})
		s0 := p.MaxW + q.FloorW + 3*q.StepW
		r.SetSurplus(s0)
		r.Run(10 * time.Minute)
		base := r.Second().LevelW()
		if base < q.FloorW || r.LevelW() < p.MaxW {
			t.Fatalf("the loads are at %v W (first) and %v W (second), want the first at its maximum and the second running", r.LevelW(), base)
		}
		heldW := p.MaxW - 600
		r.Cap(heldW) // the first draws less than it is commanded, room for its draw to move
		r.Run(time.Minute)
		if !follows {
			r.Second().Ignore(base) // the second keeps drawing what it did whatever it is commanded
		}
		r.SetSurplus(s0 + 2*q.ToleranceW)
		var raised []rs.Delivery
		for i := 0; i < 60 && len(raised) == 0; i++ {
			r.Run(every)
			raised = raisedAfter(r.Second().Changes(), base)
		}
		if len(raised) == 0 || raised[0].W-base <= q.ToleranceW || raised[0].W-base > 600 {
			t.Fatalf("the second was raised %v from %v W, want a first raise by more than the tolerance %v W and no more than the first's room", raised, base, q.ToleranceW)
		}
		first = raised[0]
		runTo(r, every, first.At.Add(firstAfter))
		r.Cap(heldW + (first.W - base)) // the first's draw moves as the second's raise would
		r.Run(p.ResponseTime + every)
		for _, w := range []float64{s0 + q.ToleranceW, s0 + 4*q.ToleranceW, s0 + 6*q.ToleranceW} {
			r.SetSurplus(w)
			r.Run(3 * time.Minute)
		}
		r.Run(5 * time.Minute) // far longer than the evidence a further rise needs
		return first, raisedAfter(r.Second().Changes(), base)[1:]
	}
	for _, c := range []struct {
		name  string
		after time.Duration
	}{
		{"positive: the first's draw moves a measurement inside the response time", p.ResponseTime - every},
		{"boundary: the first's draw moves exactly at the response time", p.ResponseTime},
		{"boundary: the first's draw moves at the first measurement after the response time", p.ResponseTime + every},
		{"positive: the first's draw moves long after the change", p.ResponseTime + 10*time.Minute},
	} {
		t.Run(c.name, func(t *testing.T) {
			first, later := run(t, false, c.after)
			for _, x := range later {
				t.Errorf("the second was raised to %v W after the first raise to %v W, on another load's draw moving as the change would while its own did not", x.W, first.W)
			}
		})
	}
	t.Run("near-miss: the second's own draw moving as the change would raises it again", func(t *testing.T) {
		if _, later := run(t, true, p.ResponseTime+every); len(later) == 0 {
			t.Errorf("a load whose own draw followed its raise was never raised again, the first's draw moving alongside")
		}
	})
}

// raisedAfter are the commands in cs that took the level above the one before
// them, from the load's level base on, the first of them the raise from base.
func raisedAfter(cs []rs.Delivery, base float64) []rs.Delivery {
	var out []rs.Delivery
	prev := 0.0
	for _, c := range cs {
		if c.W > prev && c.W > base && (len(out) > 0 || prev >= base) {
			out = append(out, c)
		}
		prev = c.W
	}
	return out
}
