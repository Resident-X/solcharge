package core_test

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
)

// REQ-RAISE-BOUND-001: a rise of a given size needs surplus sustained
// for a time that grows with its size, never less than the configured
// minimum and never more than the full period; surplus sustained for the
// full period is taken up in one change. Until then the decision names the
// lack of sustained surplus.
// REQ-RAISE-BOUND-001.C2
func TestRiseNeedsPersistedSurplus(t *testing.T) {
	for _, c := range []struct {
		surplusW, wantW float64
		wait            time.Duration
	}{
		{2350, 2200, 10 * time.Second},   // +200 W needs 4 s: the 10 s minimum
		{2650, 2500, 10 * time.Second},   // +500 W: 10 s
		{3150, 3000, 20 * time.Second},   // +1000 W: 20 s
		{4650, 4500, 50 * time.Second},   // +2500 W: 50 s
		{6150, 6000, 60 * time.Second},   // +4000 W would need 80 s: the 60 s full period
		{12000, 7400, 60 * time.Second},  // the whole way to the maximum, in one change
		{2700, 2500, 10 * time.Second},   // 2550 W with the hysteresis supports 2500 W
		{2240, -1, 2 * time.Minute},      // 2090 W with the margin and the hysteresis: no rise at all
		{2150, -1, 2 * time.Minute},      // 2050 W with the export margin: no rise at all
		{2050, -1, 2 * time.Minute},      // 50 W of export, inside the margin: held, not cut
		{6150, 6000, 60 * time.Second},   // repeated: the same evidence gives the same rise
		{3600, 3400, 30*time.Second - 0}, // +1400 W: 28 s, so the tick at 30 s
	} {
		t.Run(fmt.Sprintf("%v W", c.surplusW), func(t *testing.T) {
			l := coretest.Steady(t, coretest.Cfg)
			l.SurplusW = c.surplusW
			if c.wantW < 0 {
				l.Run(c.wait)
				if l.D.Command.W() != 2000 {
					t.Fatalf("raised to %v W on %v W of surplus", l.D.Command.W(), c.surplusW)
				}
				return
			}
			// The first sample showing the new surplus arrives at the first
			// tick, so the evidence has lasted wait at the tick wait later.
			first := l.Tick()
			if first.Command.W() != 2000 {
				t.Fatalf("raised on the first sample: %+v", first)
			}
			took := l.Until(c.wait+time.Minute, core.BindingNoSustainedSurplus)
			if took != c.wait || l.D.Command.W() != c.wantW {
				t.Fatalf("rose to %v W %s after the surplus appeared, want %v W after %s", l.D.Command.W(), took, c.wantW, c.wait)
			}
		})
	}
}

// REQ-RAISE-BOUND-001: no raise takes the load above the level the
// newest site measurement supports with the export margin, however long more
// surplus was sustained before it, and the decision names the latest
// measurement when it is what holds the rise back.
// REQ-RAISE-BOUND-001.C1
func TestRiseBoundedByLatestMeasurement(t *testing.T) {
	l := coretest.Steady(t, coretest.Cfg)
	margin := coretest.Cfg.Control.ExportMarginW
	l.C.AddRule(func(o safetycheck.Observation) string {
		if latest := o.In.LoadDraw.Value - o.In.Site.Grid.Value - margin; o.Raise() && o.Command.W() > latest {
			return fmt.Sprintf("raised above the %v W the latest measurement supports with the margin", latest)
		}
		return ""
	})
	// 40 s of 6200 W of surplus while the load draws only 1000 W of its
	// 2000 W, not following, so no rise; then it follows again and the newest
	// measurement shows only 3050 W.
	l.CapW, l.SurplusW = 1000, 6200
	l.Run(40 * time.Second)
	if l.D.Command.W() != 2000 || l.D.Binding != core.BindingUnconfirmed {
		t.Fatalf("setup: %+v", l.D)
	}
	l.CapW, l.SurplusW = math.Inf(1), 3050
	d := l.Tick()
	if d.Command.W() != 2900 || d.Binding != core.BindingLatest {
		t.Errorf("after 40 s of 6200 W and a latest 3050 W: %+v, want 2900 W naming %s", d, core.BindingLatest)
	}
}

// REQ-RAISE-BOUND-001: a rise rests on every sample of the time it
// needs, not on their average: one dip in that time starts it again, though
// the mean over it stays above the level.
// REQ-RAISE-BOUND-001.C2
func TestRiseNeedsEverySampleOfItsEvidence(t *testing.T) {
	l := coretest.Steady(t, coretest.Cfg)
	l.SurplusW = 3150 // supports 3000 W: +1000 W needs 20 s
	l.Run(10 * time.Second)
	l.SurplusW = 2100 // one sample supporting no rise at all
	l.Tick()
	l.SurplusW = 3150
	took := l.Until(time.Minute, core.BindingNoSustainedSurplus)
	if took != 25*time.Second || l.D.Command.W() != 3000 {
		t.Fatalf("rose to %v W %s after the dip, want 3000 W 20 s after the first sample after it", l.D.Command.W(), took)
	}
}

// REQ-RAISE-BOUND-001: at its maximum the load is held and the
// decision names the maximum.
func TestRiseStopsAtTheMaximum(t *testing.T) {
	l := coretest.Steady(t, coretest.Cfg)
	l.SurplusW = 20000
	l.Run(3 * time.Minute)
	if l.D.Command.W() != coretest.Cfg.Control.MaxW || l.D.Binding != core.BindingMaximum {
		t.Fatalf("%+v, want the %v W maximum named", l.D, coretest.Cfg.Control.MaxW)
	}
}

// REQ-START-SUSTAINED-001: the load starts only once surplus, with its
// demand's grid allowance, has sustained its floor over an unbroken run of
// fresh site measurements covering the start time. One dip below the floor
// anywhere in that time, or a break in the run, starts the time again; a
// grid allowance that covers the dip lets the start go ahead at the floor.
// REQ-START-SUSTAINED-001.C1
func TestStartNeedsSustainedFloor(t *testing.T) {
	dip := func(l *coretest.Loop) {
		l.SurplusW = 3000
		l.Run(40 * time.Second)
		l.SurplusW = 1000 // 900 W with the export margin: below the 1400 W floor
		l.Tick()
		l.SurplusW = 3000
	}
	t.Run("a dip starts the time again", func(t *testing.T) {
		l := coretest.NewLoop(t, coretest.Cfg)
		dip(l)
		took := l.Until(5*time.Minute, core.BindingNoSustainedSurplus)
		if took != 65*time.Second || l.D.Command.W() != 2800 {
			t.Fatalf("started at %v W %s after the dip, want 2800 W 60 s after the first sample after it", l.D.Command.W(), took)
		}
	})
	t.Run("a grid allowance covers the dip", func(t *testing.T) {
		l := coretest.NewLoop(t, coretest.Cfg)
		l.AllowanceW = 800 // 1000 W of surplus and 800 W from the grid keep the floor
		dip(l)
		took := l.Until(5*time.Minute, core.BindingNoSustainedSurplus)
		if started := l.Now.Sub(coretest.T0); started != 65*time.Second || l.D.Command.W() != coretest.Cfg.Load.FloorW {
			t.Fatalf("started at %v W at +%s (%s after the dip), want the floor at +65 s, 60 s after the first sample",
				l.D.Command.W(), started, took)
		}
	})
	t.Run("the allowance is not surplus", func(t *testing.T) {
		l := coretest.NewLoop(t, coretest.Cfg)
		l.AllowanceW, l.SurplusW = 1000, 1000 // the floor needs 1400 W less the 1000 W allowance, plus the margin
		l.Run(5 * time.Minute)
		if l.D.Command.W() != 0 && l.D.Command.W() != coretest.Cfg.Load.FloorW {
			t.Fatalf("started at %v W on 1000 W of surplus", l.D.Command.W())
		}
		l = coretest.NewLoop(t, coretest.Cfg)
		l.AllowanceW, l.SurplusW = 0, 1400 // 1300 W with the margin: below the floor
		l.Run(5 * time.Minute)
		if l.D.Command.W() != 0 || l.D.Binding != core.BindingNoSustainedSurplus {
			t.Fatalf("started on 1400 W of surplus with no allowance: %+v", l.D)
		}
	})
	t.Run("a break in the run starts the time again", func(t *testing.T) {
		l := coretest.NewLoop(t, coretest.Cfg)
		l.SurplusW = 3000
		l.Run(40 * time.Second)
		l.GridOff = true // 15 s without a site measurement: longer than the 12 s gap bound
		l.Run(15 * time.Second)
		l.GridOff = false
		took := l.Until(5*time.Minute, core.BindingNoSustainedSurplus)
		if took != 65*time.Second {
			t.Fatalf("started %s after the site meter came back, want 60 s after its first measurement", took)
		}
	})
}

// REQ-START-SUSTAINED-001: surplus that sustained the floor before the
// load became available counts, so a load that becomes available after
// surplus has persisted starts at once; while unavailable it is not started
// and the decision names its unavailability. Surplus is judged on its recent
// mean as well as on each sample, so after surplus appears the floor counts
// as sustained from the fourth sample, when the 30 s mean first reaches it.
// A load whose meter is silent while it is unavailable (a charger that
// reports its draw only during a session) starts at once too: the site
// measurements from then count with its draw at its lowest plausible value,
// no more than it was.
// REQ-START-SUSTAINED-001.C2, REQ-NO-OVERSTATED-SURPLUS-001.C5
func TestSurplusBeforeAvailabilityCounts(t *testing.T) {
	for _, c := range []struct {
		name       string
		surplusFor time.Duration // before the load becomes available
		unmeasured bool          // the load's meter is silent while unavailable
		wait       time.Duration // from availability to the start
	}{
		{"sustained for 3 min", 3 * time.Minute, false, 5 * time.Second},
		{"sustained for exactly the start time", 75 * time.Second, false, 5 * time.Second},
		{"sustained for 30 s", 30 * time.Second, false, 50 * time.Second},
		{"none", 0, false, 80 * time.Second},
		{"unmeasured for 3 min", 3 * time.Minute, true, 5 * time.Second},
		{"unmeasured for exactly the start time", 75 * time.Second, true, 5 * time.Second},
		{"unmeasured for 30 s", 30 * time.Second, true, 50 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := coretest.NewLoop(t, coretest.Cfg)
			l.Available, l.MeterOff = false, c.unmeasured
			l.Run(2 * time.Minute) // no surplus
			l.SurplusW = 3000
			for range int(c.surplusFor / (5 * time.Second)) {
				if d := l.Tick(); d.Command.W() != 0 || d.Binding != core.BindingUnavailable {
					t.Fatalf("while unavailable: %+v", d)
				}
			}
			l.Available, l.MeterOff = true, false
			took := l.Until(5*time.Minute, core.BindingNoSustainedSurplus)
			if took != c.wait || l.D.Command.W() != 2800 {
				t.Fatalf("started at %v W %s after becoming available, want 2800 W after %s", l.D.Command.W(), took, c.wait)
			}
		})
	}
}

// JRN-SESSION-TARGET-001.C6: a load running on
// surplus that is unplugged is commanded off, and its site measurements are
// mid-change only until the end of its response time: it does not respond,
// its meter silent, so it is treated as not following, but the site
// measurements after that count as evidence with its draw at the lowest it
// can be. Plugged in again after 10 min of continued surplus it starts at
// the first tick, without waiting out the start time again, whether its
// meter was silent or reported 0 W while it was unplugged.
// REQ-START-SUSTAINED-001.C2
func TestPlugInAgainAfterRunningStartsAtOnce(t *testing.T) {
	for _, c := range []struct {
		name   string
		silent bool // the load's meter is silent while it is unplugged
	}{
		{"meter silent while unplugged", true},
		{"meter reporting 0 W while unplugged", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := coretest.NewLoop(t, coretest.Cfg)
			l.SurplusW = 3000
			l.Run(3 * time.Minute)
			if l.D.Command.W() != 2800 || l.Changes != 1 {
				t.Fatalf("setup: %+v after %d changes", l.D, l.Changes)
			}
			l.Available, l.MeterOff = false, c.silent
			for range int(10 * time.Minute / (5 * time.Second)) {
				if d := l.Tick(); d.Command.W() != 0 || d.Binding != core.BindingUnavailable {
					t.Fatalf("while unplugged: %+v", d)
				}
			}
			l.Available, l.MeterOff = true, false
			took := l.Until(5*time.Minute, core.BindingNoSustainedSurplus)
			if took != 5*time.Second || l.D.Command.W() != 2800 {
				t.Fatalf("started at %v W %s after plug-in, want 2800 W at the first tick", l.D.Command.W(), took)
			}
		})
	}
}

// REQ-CHANGE-CONFIRMATION-001.C1: a load measurement taken less than the
// declared response time after a change never confirms it, however much
// sustained surplus a rise has; the decision names the unconfirmed change
// until the first measurement that confirms it. The site measurements taken
// within the response time are mid-change and end the stretch, even with a
// gap bound longer than the span (C3, as amended), so the rise rests only on
// surplus measured from the confirming reading on: need(+1400 W) = 28 s
// after it.
// REQ-CHANGE-CONFIRMATION-001.C1, REQ-NO-OVERSTATED-SURPLUS-001.C2
func TestMeasurementInsideResponseTimeNeverConfirms(t *testing.T) {
	for _, resp := range []time.Duration{10 * time.Second, 20 * time.Second, 30 * time.Second} {
		t.Run(resp.String(), func(t *testing.T) {
			c := coretest.Cfg
			c.Control.ResponseTime = resp
			c.Site.MaxGap = resp + 5*time.Second
			l := coretest.NewLoop(t, c)
			l.AllowanceW, l.SurplusW = 800, 3000
			l.Run(40 * time.Second)
			l.SurplusW = 1000 // a dip the allowance covers: the start goes ahead at the floor
			l.Tick()
			l.SurplusW = 3000
			l.Until(5*time.Minute, core.BindingNoSustainedSurplus)
			if l.D.Command.W() != c.Load.FloorW {
				t.Fatalf("setup: started at %v W", l.D.Command.W())
			}
			// The load draws the floor from the next tick, measured at every
			// tick; the first reading more than resp after the start confirms it.
			start, confirm := l.Now, resp+5*time.Second
			for l.D.Command.W() == c.Load.FloorW && l.Now.Sub(start) < 2*time.Minute {
				l.Tick()
				want := core.BindingNoSustainedSurplus
				if l.Now.Sub(start) < confirm {
					want = core.BindingUnconfirmed
				}
				if l.D.Command.W() == c.Load.FloorW && l.D.Binding != want {
					t.Fatalf("at +%s: %+v, want the floor held naming %s", l.Now.Sub(start), l.D, want)
				}
			}
			if took := l.Now.Sub(start); took != confirm+30*time.Second || l.D.Command.W() != 2800 {
				t.Fatalf("rose to %v W %s after the start, want 2800 W %s after it: 28 s of evidence from the confirming reading",
					l.D.Command.W(), took, confirm+30*time.Second)
			}
		})
	}
}

// REQ-CHANGE-CONFIRMATION-001.C1: with a site meter slower than the load's, the
// load's own measurements inside the response time still never confirm the
// change, and once one confirms it the rise waits for a site measurement
// newer than the one the start was judged on.
// REQ-CHANGE-CONFIRMATION-001.C1
func TestResponseTimeHoldsWithASlowSiteMeter(t *testing.T) {
	c := coretest.Cfg
	c.Site.MaxGap = 25 * time.Second
	c.Control.EvidencePerW, c.Control.EvidenceFull = 50*time.Millisecond, 2*time.Minute
	l := coretest.NewLoop(t, c)
	l.GridEvery, l.SurplusW = 20*time.Second, 3000
	// The site meter reports from 20 s; 60 s of surplus starts the load at
	// its floor, since +1400 W needs 70 s.
	l.Until(5*time.Minute, "")
	start := l.Now
	if l.D.Command.W() != c.Load.FloorW || start != coretest.At(80*time.Second) {
		t.Fatalf("setup: %+v at +%s", l.D, start.Sub(coretest.T0))
	}
	for _, want := range []core.Binding{core.BindingUnconfirmed, core.BindingUnconfirmed, core.BindingNoSustainedSurplus} {
		if d := l.Tick(); d.Command.W() != c.Load.FloorW || d.Binding != want {
			t.Fatalf("%s after the start: %+v, want the floor held naming %s", l.Now.Sub(start), d, want)
		}
	}
	if d := l.Tick(); d.Command.W() != 2800 {
		t.Fatalf("at the next site measurement, 20 s after the start: %+v, want 2800 W", d)
	}
}

// REQ-RAISE-BOUND-001: a rise is judged once on each site
// measurement: time passing with no new site measurement adds no evidence,
// so every rise comes at a tick with a new one.
// REQ-RAISE-BOUND-001.C2
func TestRiseJudgedOncePerSiteMeasurement(t *testing.T) {
	c := coretest.Cfg
	c.Site.MaxGap = 25 * time.Second
	l := coretest.Steady(t, c)
	l.C.AddRule(func(o safetycheck.Observation) string {
		if o.Raise() && o.Command.W() > 0 && o.Prev.W() > 0 && !o.In.Site.Grid.Received.Equal(o.Now) {
			return "raised with no new site measurement"
		}
		return ""
	})
	l.GridEvery = 20 * time.Second
	for l.Now.Sub(coretest.T0)%l.GridEvery != 0 {
		l.Tick()
	}
	l.SurplusW = 2650 // +500 W needs 10 s: shown first at the next site measurement, 20 s on
	l.Run(20 * time.Second)
	took := l.Until(time.Minute, "")
	if took != 20*time.Second || l.D.Command.W() != 2500 {
		t.Fatalf("rose to %v W %s after the first site measurement of the surplus, want 2500 W at the next one, 20 s on",
			l.D.Command.W(), took)
	}
}

// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: site measurements taken between a change and
// the first load measurement showing its response, or the end of the
// response time if that comes first, justify no raise: a burst
// of surplus seen only then is no evidence, where the same burst seen once
// the load has responded is. A load that does not follow its change is
// treated as not following: no raise while it draws less than commanded.
// REQ-NO-OVERSTATED-SURPLUS-001.C2
func TestMidChangeMeasurementJustifiesNoRaise(t *testing.T) {
	c := coretest.Cfg
	c.Control.EvidencePerW, c.Control.EvidenceMin = time.Millisecond, 10*time.Second
	// started brings a load whose meter reports every 20 s to a start at
	// 2800 W on 3000 W of surplus, and returns the start time.
	started := func(t *testing.T) (*coretest.Loop, time.Time) {
		l := coretest.NewLoop(t, c)
		l.MeterEvery, l.SurplusW = 20*time.Second, 3000
		l.Until(5*time.Minute, "")
		if l.D.Command.W() != 2800 {
			t.Fatalf("setup: started at %v W", l.D.Command.W())
		}
		return l, l.Now
	}
	// burst gives 12000 W of surplus at every tick from from to the load's
	// first meter reading at or after until, then 3000 W again for a minute,
	// and returns the highest command seen. Even counted against the draw
	// the load's meter showed before it started, the burst shows enough
	// surplus to support the maximum.
	burst := func(l *coretest.Loop, from, until time.Time) float64 {
		for l.Now.Add(5 * time.Second).Before(from) {
			l.Tick()
		}
		l.SurplusW = 12000
		for l.Now.Before(until) || l.Now.Sub(coretest.T0)%l.MeterEvery != 0 {
			l.Tick()
		}
		hi := l.D.Command.W()
		l.SurplusW = 3000
		for range 12 {
			hi = math.Max(hi, l.Tick().Command.W())
		}
		return hi
	}
	t.Run("mid-change", func(t *testing.T) {
		l, at := started(t)
		resp := at.Add(c.Control.ResponseTime) // the burst lasts until the first reading after the response time
		if hi := burst(l, at.Add(5*time.Second), resp.Add(time.Nanosecond)); hi != 2800 {
			t.Fatalf("raised to %v W on surplus seen only mid-change", hi)
		}
	})
	t.Run("after the response", func(t *testing.T) {
		l, at := started(t)
		from := at.Add(time.Minute)
		if hi := burst(l, from, from.Add(c.Control.EvidenceMin)); hi <= 2800 {
			t.Fatalf("the same burst after the load responded gave no rise: %v W", hi)
		}
	})
	t.Run("not following", func(t *testing.T) {
		l, _ := started(t)
		l.MeterEvery, l.CapW, l.SurplusW = 0, 1600, 9000 // it draws 1600 W of its 2800 W
		for range 8 {                                    // 40 s: under the time that caps its offer
			if d := l.Tick(); d.Command.W() != 2800 || d.Binding != core.BindingUnconfirmed {
				t.Fatalf("a load not following its change: %+v", d)
			}
		}
	})
}

// REQ-UNDERDRAW-HEADROOM-001: after the load has drawn less than commanded,
// beyond the tolerance, for the configured time, its command is at most its
// measured draw plus the headroom, and the decision names the headroom cap;
// before that time, or within the tolerance, it is not capped.
// REQ-UNDERDRAW-HEADROOM-001.C1
func TestUnderdrawCapsTheOffer(t *testing.T) {
	high := func(t *testing.T) *coretest.Loop {
		l := coretest.NewLoop(t, coretest.Cfg)
		l.SurplusW = 6200
		l.Run(3 * time.Minute)
		if l.D.Command.W() != 6000 {
			t.Fatalf("setup: %+v", l.D)
		}
		return l
	}
	t.Run("beyond the tolerance", func(t *testing.T) {
		l := high(t)
		l.CapW = 3000 // the load takes only 3000 W from the next tick
		for k := range 9 {
			if d := l.Tick(); d.Command.W() != 6000 || d.Binding != core.BindingUnconfirmed {
				t.Fatalf("%d s into the under-draw: %+v", 5*k, d)
			}
		}
		d := l.Tick() // 45 s since the first reading showed it
		if d.Command.W() != 3400 || d.Binding != core.BindingHeadroom {
			t.Fatalf("after 45 s drawing 3000 W: %+v, want 3400 W naming %s", d, core.BindingHeadroom)
		}
		for range 24 {
			if d := l.Tick(); d.Command.W() > l.In.LoadDraw.Value+coretest.Cfg.Control.HeadroomW || d.Binding != core.BindingHeadroom {
				t.Fatalf("while capped: %+v on a measured %v W", d, l.In.LoadDraw.Value)
			}
		}
	})
	t.Run("within the tolerance", func(t *testing.T) {
		l := high(t)
		l.CapW = 5700 // 300 W short: within the tolerance
		l.Run(3 * time.Minute)
		if l.D.Command.W() != 6000 || l.SawBindings[core.BindingHeadroom] {
			t.Fatalf("a load within the tolerance was capped: %+v", l.D)
		}
	})
}

// REQ-UNDERDRAW-HEADROOM-001, DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: once the capped load again draws within
// the tolerance of its command, raises resume under the normal rules: the
// cap clears at the first reading of it more than the response time after
// the cap, and the surplus the next rise rests on is measured afresh from
// there, since the samples taken while the cap took effect are mid-change
// and end the stretch (C3), whatever the gap bound.
// REQ-UNDERDRAW-HEADROOM-001.C2
func TestRaisesResumeAfterUnderdraw(t *testing.T) {
	l := coretest.NewLoop(t, coretest.Cfg)
	l.SurplusW = 6200
	l.Run(3 * time.Minute)
	l.CapW = 3000
	l.Run(50 * time.Second)
	if l.D.Command.W() != 3400 || l.D.Binding != core.BindingHeadroom {
		t.Fatalf("setup: %+v", l.D)
	}
	capped := l.Now
	l.CapW = math.Inf(1) // it takes its 3400 W from the next tick
	for l.D.Binding == core.BindingHeadroom && l.Now.Sub(capped) < time.Minute {
		l.Tick()
	}
	if cleared := l.Now.Sub(capped); cleared != 15*time.Second || l.D.Command.W() != 3400 {
		t.Fatalf("the cap cleared %s after it took effect: %+v, want the command held at 15 s", cleared, l.D)
	}
	// +2600 W needs 52 s, from the first trusted sample after the cap: the
	// tick at 55 s after it.
	took := l.Until(2*time.Minute, core.BindingNoSustainedSurplus)
	if took != 55*time.Second || l.D.Command.W() != 6000 {
		t.Fatalf("rose to %v W %s after the cap cleared, want 6000 W after 55 s", l.D.Command.W(), took)
	}
	l.Run(2 * time.Minute)
	if l.D.Command.W() != 6000 || l.D.Binding == core.BindingHeadroom {
		t.Fatalf("after the cap: %+v", l.D)
	}
}

// REQ-RAISE-BOUND-001, DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: a dip seen only in the site measurements
// taken mid-change is never bridged by the samples from before the change,
// whatever the gap bound: a mid-change measurement ends the stretch, so the
// next rise rests only on surplus measured after the load responded.
// REQ-NO-OVERSTATED-SURPLUS-001.C2, REQ-RAISE-BOUND-001.C2
func TestDipSeenOnlyMidChangeBreaksRiseEvidence(t *testing.T) {
	for _, maxGap := range gapBounds {
		t.Run(maxGap.String(), func(t *testing.T) {
			c := coretest.Cfg
			c.Site.MaxGap = maxGap
			dipSeenOnlyMidChangeBreaksRiseEvidence(t, c)
		})
	}
}

func dipSeenOnlyMidChangeBreaksRiseEvidence(t *testing.T, cfg core.Config) {
	l := coretest.Steady(t, cfg)
	l.C.AddRule(func(o safetycheck.Observation) string {
		if o.Raise() && o.Prev.W() == 3000 && o.Now.Before(l.LastChange.Add(35*time.Second)) {
			return "raised across a dip seen only mid-change"
		}
		return ""
	})
	l.SurplusW = 3150 // supports 3000 W: +1000 W needs 20 s
	l.Run(10 * time.Second)
	l.SurplusW = 4150 // supports 4000 W: +1000 W from 3000 W needs 20 s more
	took := l.Until(time.Minute, core.BindingNoSustainedSurplus)
	if l.D.Command.W() != 3000 || took != 15*time.Second {
		t.Fatalf("setup: %+v %s after the 4150 W began", l.D, took)
	}
	// The two site measurements before the load's first reading more than
	// the response time after the rise show 200 W of export, which supports
	// no 4000 W and prompts no cut.
	l.SurplusW = 3200
	for range 2 {
		if d := l.Tick(); d.Command.W() != 3000 || d.Binding != core.BindingUnconfirmed {
			t.Fatalf("mid-change: %+v", d)
		}
	}
	l.SurplusW = 4150
	// Bridged, the 4150 W from before the change would raise at the first
	// sample after the response; the rise instead waits 20 s from it.
	took = l.Until(time.Minute, core.BindingNoSustainedSurplus)
	if took != 25*time.Second || l.D.Command.W() != 4000 {
		t.Fatalf("rose to %v W %s after the dip, want 4000 W 20 s after the first sample after the response", l.D.Command.W(), took)
	}
}

// REQ-RAISE-BOUND-001, REQ-CHANGE-CONFIRMATION-001.C1: a rise waits for nothing but the
// confirmation of the last change and its own evidence: with a 1 s response
// time, the first reading after a rise confirms it, and a further rise whose
// evidence has lasted long enough comes on that same tick, with no other
// wait after the change.
// REQ-RAISE-BOUND-001.C2, REQ-CHANGE-CONFIRMATION-001.C1
func TestRiseFollowsConfirmationWithoutFurtherWait(t *testing.T) {
	c := coretest.Cfg
	c.Control.ResponseTime = time.Second
	l := coretest.Steady(t, c)
	l.SurplusW = 3150 // supports 3000 W: +1000 W needs 20 s
	l.Tick()
	l.SurplusW = 4150 // supports 4000 W: +1000 W from 3000 W needs 20 s, from 5 s on
	l.Until(time.Minute, core.BindingNoSustainedSurplus)
	if l.D.Command.W() != 3000 {
		t.Fatalf("setup: %+v", l.D)
	}
	if d := l.Tick(); d.Command.W() != 4000 {
		t.Fatalf("at the first reading confirming the rise, with 20 s of evidence for 4000 W: %+v", d)
	}
}

// gapBounds are gap bounds shorter and longer than the 10 s response time,
// up to the grid's 60 s freshness bound.
var gapBounds = []time.Duration{12 * time.Second, 30 * time.Second, 60 * time.Second}

// REQ-START-SUSTAINED-001, DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: a dip seen only in the site measurements
// taken while a switch-off took effect is never bridged by the surplus from
// before it, whatever the gap bound: the start waits the full start time
// from the first sample after the load's response.
// REQ-NO-OVERSTATED-SURPLUS-001.C2, REQ-START-SUSTAINED-001.C1
func TestDipSeenOnlyMidChangeBreaksStartEvidence(t *testing.T) {
	for _, maxGap := range gapBounds {
		t.Run(maxGap.String(), func(t *testing.T) {
			c := coretest.Cfg
			c.Site.MaxGap = maxGap
			dipSeenOnlyMidChangeBreaksStartEvidence(t, c)
		})
	}
}

func dipSeenOnlyMidChangeBreaksStartEvidence(t *testing.T, cfg core.Config) {
	l := coretest.NewLoop(t, cfg)
	l.SurplusW = 3000
	l.Run(3 * time.Minute)
	if l.D.Command.W() != 2800 {
		t.Fatalf("setup: %+v", l.D)
	}
	l.Available = false // switched off: the command goes to 0
	l.Tick()
	if l.D.Command.W() != 0 || l.D.Binding != core.BindingUnavailable {
		t.Fatalf("setup: %+v", l.D)
	}
	l.SurplusW = -2000 // seen only by the two site measurements mid-change
	l.Run(10 * time.Second)
	l.SurplusW, l.Available = 3000, true
	took := l.Until(5*time.Minute, "")
	if took != 65*time.Second || l.D.Command.W() != 2800 {
		t.Fatalf("started at %v W %s after the switch-off took effect, want 2800 W after 65 s: the start time from the first sample after it",
			l.D.Command.W(), took)
	}
}

// REQ-START-SUSTAINED-001, DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: a dip seen only by site measurements
// taken while the load's own draw is not freshly measured is never bridged
// by the surplus from before it, whatever the gap bound: those measurements
// are samples counting the draw at its lowest, the dip among them fails the
// floor and ends the stretch, and the start waits the full start time from
// the first sample after it. Bridged, it would start at +65 s. The dip is
// shallow enough that the recent mean from +60 s, which still holds it,
// clears the floor: only the stretch it ends holds the start.
// REQ-NO-OVERSTATED-SURPLUS-001.C2, REQ-START-SUSTAINED-001.C1
func TestDipSeenOnlyWithDrawUnmeasuredBreaksStartEvidence(t *testing.T) {
	for _, maxGap := range []time.Duration{30 * time.Second, 59 * time.Second} {
		t.Run(maxGap.String(), func(t *testing.T) {
			c := coretest.Cfg
			c.Site.MaxGap = maxGap
			l := coretest.NewLoop(t, c)
			l.SurplusW = 3000
			l.Run(20 * time.Second)
			l.MeterOff = true // the load's last reading, at 20 s, goes stale at 50 s
			l.Run(25 * time.Second)
			if l.D.Command.W() != 0 {
				t.Fatalf("setup: %+v", l.D)
			}
			l.SurplusW = -1000 // seen only by the site measurements at 50 and 55 s
			for range 2 {
				if d := l.Tick(); d.Command.W() != 0 || d.Binding != core.BindingStale {
					t.Fatalf("at +%s with the draw unmeasured: %+v", l.Now.Sub(coretest.T0), d)
				}
			}
			l.SurplusW, l.MeterOff = 3000, false // measured again from 60 s
			l.Until(5*time.Minute, "")
			if started := l.Now.Sub(coretest.T0); started != 120*time.Second || l.D.Command.W() != 2800 {
				t.Fatalf("started at %v W at +%s, want 2800 W at +120 s: the start time from the first sample at 60 s",
					l.D.Command.W(), started)
			}
		})
	}
}

// REQ-START-SUSTAINED-001: a start rests on an unbroken run of site
// measurements covering the start time: time passing after the newest one
// adds no evidence, so with a site meter that reports every 25 s the start
// comes at the first measurement 60 s after the first, not 60 s after it on
// the clock.
// REQ-START-SUSTAINED-001.C1, REQ-RAISE-BOUND-001.C2
func TestStartNeedsMeasurementsCoveringTheStartTime(t *testing.T) {
	c := coretest.Cfg
	c.Site.MaxGap = 30 * time.Second
	l := coretest.NewLoop(t, c)
	l.GridEvery, l.SurplusW = 25*time.Second, 3000
	l.C.AddRule(func(o safetycheck.Observation) string {
		if o.Raise() && o.Prev.W() == 0 && o.In.Site.Grid.Received.Sub(coretest.At(25*time.Second)) < c.Control.StartTime {
			return "started on site measurements spanning less than the start time"
		}
		return ""
	})
	l.Until(5*time.Minute, "")
	if started := l.Now.Sub(coretest.T0); started != 100*time.Second || l.D.Command.W() != 2800 {
		t.Fatalf("started at %v W at +%s, want 2800 W at +100 s: the measurements at 25 s to 100 s", l.D.Command.W(), started)
	}
}

// REQ-CHANGE-CONFIRMATION-001.C1: a load that responds late, keeping its old
// draw past its declared response time, is not following: no further raise
// rests on it while its own measurements show the old draw, however much
// surplus there is. Once it follows, raises resume on the evidence.
// REQ-CHANGE-CONFIRMATION-001.C1
func TestLateResponseHoldsFurtherRaises(t *testing.T) {
	l := coretest.Steady(t, coretest.Cfg)
	tol := coretest.Cfg.Control.ToleranceW
	l.C.AddRule(func(o safetycheck.Observation) string {
		if o.Raise() && o.Prev.W() > 0 && o.In.LoadDraw.Value < o.Prev.W()-tol {
			return fmt.Sprintf("raised from %v W on a load measured at %v W", o.Prev.W(), o.In.LoadDraw.Value)
		}
		return ""
	})
	l.FollowLag = 30 * time.Second // the load keeps its old draw for 30 s after each change
	l.SurplusW = 3150
	l.Until(time.Minute, core.BindingNoSustainedSurplus)
	if l.D.Command.W() != 3000 {
		t.Fatalf("setup: %+v", l.D)
	}
	rose := l.Now
	l.SurplusW = 9000
	for l.Now.Sub(rose) < 30*time.Second {
		if d := l.Tick(); d.Command.W() != 3000 || d.Binding != core.BindingUnconfirmed {
			t.Fatalf("%s after the rise, the load still drawing 2000 W: %+v", l.Now.Sub(rose), d)
		}
	}
	l.Until(2*time.Minute, "")
	if l.D.Command.W() <= 3000 || l.Now.Sub(rose) <= 30*time.Second {
		t.Fatalf("after the load followed: %+v at %s", l.D, l.Now.Sub(rose))
	}
}

// REQ-CHANGE-CONFIRMATION-001.C1: a running load measured drawing above its
// command beyond the tolerance has not followed its last change. The load
// runs at 4300 W; its meter falls silent and the core drops it to its floor,
// which it ignores, drawing 4300 W still. Once its meter is back, no raise
// rests on it while it keeps drawing so, however long surplus persists, and
// the decision names the unconfirmed change; once it follows its floor,
// raises resume. (Judged on the low side only, it counted as following and
// was raised to 4300 W within five minutes.) Pursuing the refused reduction
// is out of scope.
// REQ-FLOOR-HOLD-BOUND-001: for the smoothing span after the meter is
// back, the recent mean still holds the site measurements taken while it was
// silent, which count the load's draw at its lowest and so show surplus
// short of the floor: the floor hold holds the floor then, and is named.
// REQ-CHANGE-CONFIRMATION-001.C1
func TestLoadIgnoringAReductionIsUnconfirmed(t *testing.T) {
	l := coretest.NewLoop(t, coretest.Cfg)
	l.SurplusW = 4500
	l.Until(5*time.Minute, "")
	l.Run(3 * time.Minute)
	if l.D.Command.W() != 4300 {
		t.Fatalf("setup: %+v", l.D)
	}
	l.MeterOff = true
	l.Until(time.Minute, "")
	if l.D.Command.W() != coretest.Cfg.Load.FloorW || l.D.Binding != core.BindingStale {
		t.Fatalf("with the meter silent: %+v, want the floor naming %s", l.D, core.BindingStale)
	}
	dropped := l.Now
	l.IgnoreW = 4300 // it ignores the drop
	l.MeterOff = false
	for l.Now.Sub(dropped) < 10*time.Minute {
		want := core.BindingUnconfirmed
		d := l.Tick()
		if l.Now.Sub(dropped) <= coretest.Cfg.Site.Smooth && d.Binding == core.BindingNoSustainedSurplus {
			want = d.Binding
		}
		if d.Command.W() != coretest.Cfg.Load.FloorW || d.Binding != want {
			t.Fatalf("at +%s, the load drawing 4300 W of a %v W command: %+v, want the floor held naming %s",
				l.Now.Sub(dropped), coretest.Cfg.Load.FloorW, d, want)
		}
	}
	l.IgnoreW = 0 // it follows its floor at last
	l.Until(5*time.Minute, "")
	if l.D.Command.W() <= coretest.Cfg.Load.FloorW {
		t.Fatalf("after the load followed: %+v", l.D)
	}
}

// REQ-UNDERDRAW-HEADROOM-001: a load that never takes a rise it was given
// has its offer capped at its measured draw plus the headroom once it has
// drawn less than commanded for the configured time, and no raise rests on
// it while it keeps drawing less, however much surplus there is.
// REQ-UNDERDRAW-HEADROOM-001.C1
func TestUnderdrawOfALoadThatNeverFollows(t *testing.T) {
	l := coretest.Steady(t, coretest.Cfg)
	l.CapW = 2000 // it never draws more than it does now
	l.SurplusW = 9000
	l.Until(2*time.Minute, core.BindingNoSustainedSurplus)
	if l.D.Command.W() <= 2000 {
		t.Fatalf("setup: %+v", l.D)
	}
	l.Until(2*time.Minute, "")
	if l.D.Command.W() != 2400 || l.D.Binding != core.BindingHeadroom {
		t.Fatalf("capped at %+v, want 2400 W naming %s", l.D, core.BindingHeadroom)
	}
	for range 36 {
		if d := l.Tick(); d.Command.W() != 2400 || d.Binding != core.BindingHeadroom {
			t.Fatalf("a load that never follows, capped: %+v", d)
		}
	}
}

// REQ-UNDERDRAW-HEADROOM-001: the headroom cap never goes below the load's
// floor: a load drawing 500 W of a 1400 W floor keeps its floor offer, not
// its 900 W of draw plus headroom, and the decision names the headroom cap.
// REQ-UNDERDRAW-HEADROOM-001.C1
func TestUnderdrawCapHoldsTheFloor(t *testing.T) {
	l := coretest.NewLoop(t, coretest.Cfg)
	l.SurplusW = 1600 // supports the floor, and no more with the hysteresis
	l.Until(5*time.Minute, "")
	if l.D.Command.W() != coretest.Cfg.Load.FloorW {
		t.Fatalf("setup: %+v", l.D)
	}
	l.CapW = 500
	l.Run(time.Minute)
	if l.D.Command.W() != coretest.Cfg.Load.FloorW || l.D.Binding != core.BindingHeadroom {
		t.Fatalf("a load drawing 500 W of its floor: %+v, want the floor naming %s", l.D, core.BindingHeadroom)
	}
}

// REQ-START-SUSTAINED-001, DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: site measurements first seen while the
// load's own draw is not freshly measured count, with its draw at its lowest
// plausible value, and the load's meter resuming on a tick between two site
// measurements neither pairs the newest of them again nor restarts the
// evidence. The load is off, so that is no more than its draw, and the start
// comes the start time after the first site measurement, at +70 s, whether
// the load's meter went silent or its first reading ever arrives then.
// (Before DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY counted
// an unmeasured draw at its lowest, those site measurements ended the stretch
// and the start came at +120 s.)
// REQ-START-SUSTAINED-001.C2, REQ-NO-OVERSTATED-SURPLUS-001.C5
func TestMeterResumingBetweenSiteMeasurementsKeepsEvidence(t *testing.T) {
	for _, maxGap := range []time.Duration{12 * time.Second, 30 * time.Second} {
		for _, c := range []struct {
			name  string
			setup func(l *coretest.Loop)
		}{
			{"meter silent from 20 s", func(l *coretest.Loop) {
				l.Run(20 * time.Second)
				l.MeterOff = true // the reading at 20 s goes stale at 50 s, with a site measurement
				l.Run(30 * time.Second)
			}},
			{"first meter reading at 55 s", func(l *coretest.Loop) {
				l.MeterOff = true
				l.Run(50 * time.Second)
			}},
		} {
			t.Run(fmt.Sprintf("%s/gap bound %s", c.name, maxGap), func(t *testing.T) {
				cc := coretest.Cfg
				cc.Site.MaxGap = maxGap
				l := coretest.NewLoop(t, cc)
				l.GridEvery, l.SurplusW = 10*time.Second, 3000
				c.setup(l)
				if l.D.Command.W() != 0 || l.D.Binding != core.BindingStale {
					t.Fatalf("setup: %+v", l.D)
				}
				l.MeterOff = false // the meter reports again at 55 s; the site measurement at 50 s is still the newest
				l.Until(5*time.Minute, "")
				if started := l.Now.Sub(coretest.T0); started != 70*time.Second || l.D.Command.W() != 2800 {
					t.Fatalf("started at %v W at +%s, want 2800 W at +70 s: the start time from the site measurement at 10 s",
						l.D.Command.W(), started)
				}
			})
		}
	}
}

// REQ-RAISE-BOUND-001, DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: a running load whose meter falls silent
// while the grid shows a dip is not raised on surplus from before the dip.
// The site measurements taken while its draw is unmeasured count it at its
// lowest plausible draw, understating surplus by the 1450 W it still draws
// above that, never overstating it;
// the dip among them ends the stretch, and the raise rests only on the 60 s
// of evidence after it, from the first site measurement after the meter
// resumes, +40 s after it fell silent. Bridged over those site measurements,
// the raise would come at +45 s on evidence from before the dip.
// REQ-NO-OVERSTATED-SURPLUS-001.C4, REQ-RAISE-BOUND-001.C2, OBL-SAFETY-001.C2
func TestSilentMeterDipHoldsARaise(t *testing.T) {
	c := coretest.Cfg
	c.Site.MaxGap = 59 * time.Second
	c.Control.EvidenceMin = time.Minute // every rise needs 60 s of evidence
	l := coretest.NewLoop(t, c)
	l.SurplusW = 1600 // supports the floor, and no more with the hysteresis
	l.Until(5*time.Minute, "")
	l.Run(time.Minute)
	if l.D.Command.W() != c.Load.FloorW {
		t.Fatalf("setup: %+v", l.D)
	}
	l.C.AddRule(func(o safetycheck.Observation) string {
		if o.Raise() && !c.Load.Draw.Fresh(o.In.LoadDraw, o.Now) {
			return "raised with the load's draw unmeasured"
		}
		return ""
	})
	l.SurplusW = 6200
	l.Run(20 * time.Second) // 20 s of evidence for a rise
	silent := l.Now
	l.MeterOff = true // its last reading goes stale 30 s on
	l.Run(25 * time.Second)
	l.SurplusW = -2000 // seen only by the site measurements at +30 and +35 s
	for range 2 {
		if d := l.Tick(); d.Command.W() != c.Load.FloorW || d.Binding != core.BindingStale {
			t.Fatalf("at +%s with the draw unmeasured: %+v", l.Now.Sub(silent), d)
		}
	}
	dip := 0
	for _, s := range l.St.Window.Samples {
		if s.At.After(silent.Add(25 * time.Second)) {
			if dip++; s.W != c.Load.Draw.Min-(c.Load.FloorW+2000) {
				t.Errorf("sample at +%s: %v W, want %v W, the dip with the draw counted at its lowest", s.At.Sub(silent), s.W,
					c.Load.Draw.Min-(c.Load.FloorW+2000))
			}
		}
	}
	if dip != 2 {
		t.Errorf("%d samples from the site measurements at +30 and +35 s, want 2", dip)
	}
	l.SurplusW, l.MeterOff = 6200, false // measured again from +40 s
	l.Until(5*time.Minute, "")
	if raised := l.Now.Sub(silent); raised < 100*time.Second || l.D.Command.W() <= c.Load.FloorW {
		t.Fatalf("raised to %v W at +%s after the meter fell silent, want no raise before +100 s: 60 s of evidence from +40 s",
			l.D.Command.W(), raised)
	}
}

// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: after a restart, the state knows of no change,
// and the load's last reading, still fresh, shows it drawing 3000 W on its
// own thermostat; it has stopped since, and its meter is silent. The site
// measurements show the 3000 W as export, so surplus net of that reading is
// overstated by 3000 W. No start rests on it: no load reading follows any
// site measurement, so none becomes evidence, and the decision names the
// wait for the load's meter until its reading goes stale. Counted, it would
// start the load at 3800 W on 1000 W of surplus.
// REQ-NO-OVERSTATED-SURPLUS-001.C4, OBL-SAFETY-001.C2
func TestRestartNeverStartsOnAnOldLoadReading(t *testing.T) {
	c := coretest.Cfg
	c.Load.Draw.MaxAge = 2 * time.Minute // a slow meter: its reading stays fresh for 2 min
	l := coretest.NewLoop(t, c)
	l.SurplusW, l.MeterOff = 1000, true
	l.In.LoadDraw = coretest.R(3000, coretest.T0) // the load's last reading, before it stopped
	for range 36 {
		d := l.Tick()
		ok := d.Binding == core.BindingNoSustainedSurplus || d.Binding == core.BindingAwaitingLoadReading
		if l.Now.Sub(coretest.T0) >= c.Load.Draw.MaxAge {
			ok = d.Binding == core.BindingStale
		}
		if d.Command.W() != 0 || !ok {
			t.Fatalf("at +%s on a load reading from before it stopped: %+v", l.Now.Sub(coretest.T0), d)
		}
	}
	if !l.SawBindings[core.BindingAwaitingLoadReading] {
		t.Error("the decision never named the wait for the load's meter")
	}
}

// REQ-START-SUSTAINED-001, DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: the site meter reports every 10 s and the
// load's 5 s after it. The load, drawing 3000 W on its own, stops just after
// its reading at 65 s, as a 3000 W house load comes on: the site measurement
// at 70 s is unchanged, so net of that reading it shows 6000 W where there
// are 3000 W. The start waits for the load's reading at 75 s, naming the
// wait, and counts the load's draw at the lower of its readings either side,
// 0 W: 2800 W, the level the latest measurement supports with the margin and
// the hysteresis, not 5800 W.
// REQ-NO-OVERSTATED-SURPLUS-001.C4, REQ-RAISE-BOUND-001.C1
func TestStartNotOverstatedByALoadThatStopsOnItsOwn(t *testing.T) {
	l := coretest.NewLoop(t, coretest.Cfg)
	margin := coretest.Cfg.Control.ExportMarginW
	l.C.AddRule(func(o safetycheck.Observation) string {
		if o.Raise() && o.Command.W() > l.SurplusW-margin {
			return fmt.Sprintf("started at %v W on %v W of surplus", o.Command.W(), l.SurplusW)
		}
		return ""
	})
	l.GridEvery, l.MeterEvery, l.MeterOffset = 10*time.Second, 10*time.Second, 5*time.Second
	l.SelfW, l.SurplusW = 3000, 6000
	l.Run(65 * time.Second)
	if l.D.Command.W() != 0 {
		t.Fatalf("setup: %+v", l.D)
	}
	l.SelfW, l.SurplusW = 0, 3000
	if d := l.Tick(); d.Command.W() != 0 || d.Binding != core.BindingAwaitingLoadReading {
		t.Fatalf("at +70 s, the load last measured at 65 s: %+v, want off naming %s", d, core.BindingAwaitingLoadReading)
	}
	if d := l.Tick(); d.Command.W() != 2800 || d.Binding != core.BindingHysteresis {
		t.Fatalf("at +75 s: %+v, want 2800 W naming %s", d, core.BindingHysteresis)
	}
}

// REQ-RAISE-BOUND-001, DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: a site measurement waiting for the
// load's next reading bounds a start once the paired readings already cover
// the start time, with the load counted at its reading just before it. Both
// meters report every tick, the load's 1 s before the grid's. The load, off,
// draws 3000 W on its own on 6000 W of surplus, and the samples from 5 s to
// 65 s cover the start time when the site measurement at 70 s arrives.
//
// If surplus falls to 3000 W there while the load keeps drawing, that
// measurement, net of the load's 3000 W at 69 s, shows 3000 W: the start
// goes no higher than the 2800 W it supports with the margin and the
// hysteresis, not the 5800 W the samples alone would give.
//
// If instead the load stops between its reading at 69 s and the site
// measurement at 70 s as a 3000 W house load comes on, that measurement is
// unchanged and, net of the load's reading before it, still shows 6000 W:
// the load starts at 5800 W on 3000 W of surplus. That over-offer is the
// residual DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY
// accepts, lasting at most one load-measurement interval, the import it
// causes cut and attributed: counting the load lower there instead held an
// off load that draws on its own from ever starting near the threshold
// (TestOffLoadDrawingOnItsOwnStartsWhateverTheMeterTiming).
// REQ-NO-OVERSTATED-SURPLUS-001.C4, REQ-NO-OVERSTATED-SURPLUS-001.C5, REQ-RAISE-BOUND-001.C1
func TestStartBoundedByAWaitingMeasurementOnceTheStartTimeIsCovered(t *testing.T) {
	for _, c := range []struct {
		name  string
		stops bool
		wantW float64
	}{
		{"surplus falls, the load still drawing", false, 2800},
		{"the load stops as house load rises as much: the accepted residual", true, 5800},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := coretest.NewLoop(t, coretest.Cfg)
			l.MeterLag = time.Second
			l.SelfW, l.SurplusW = 3000, 6000
			l.Run(65 * time.Second)
			if l.D.Command.W() != 0 {
				t.Fatalf("setup: %+v", l.D)
			}
			l.SurplusW = 3000
			if c.stops {
				l.SelfW, l.MeterHeld = 0, true
			}
			if d := l.Tick(); d.Command.W() != c.wantW || d.Binding != core.BindingHysteresis {
				t.Fatalf("at +70 s, the load last measured at 69 s: %+v, want %v W naming %s", d, c.wantW, core.BindingHysteresis)
			}
		})
	}
}

// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: the reverse. The site meter reports every 10 s
// and the load's 5 s after it. The load is off and the site exports 6000 W;
// at 70 s surplus falls to 3000 W, and just after that site measurement the
// load starts drawing 3000 W on its own (a thermostat, or a charger resuming
// after a restart). Net of its reading at 75 s the site measurement at 70 s
// would show 6000 W; at the lower of its readings either side, 0 W, it shows
// the 3000 W there were. The start rests on that: 2800 W, never above the
// real surplus less the margin.
// REQ-NO-OVERSTATED-SURPLUS-001.C4, REQ-RAISE-BOUND-001.C1
func TestStartNotOverstatedByALoadThatStartsOnItsOwn(t *testing.T) {
	l := coretest.NewLoop(t, coretest.Cfg)
	margin := coretest.Cfg.Control.ExportMarginW
	l.C.AddRule(func(o safetycheck.Observation) string {
		if o.Raise() && o.Command.W() > l.SurplusW-margin {
			return fmt.Sprintf("started at %v W on %v W of surplus", o.Command.W(), l.SurplusW)
		}
		return ""
	})
	l.GridEvery, l.MeterEvery, l.MeterOffset = 10*time.Second, 10*time.Second, 5*time.Second
	l.SurplusW = 6000
	l.Run(65 * time.Second)
	if l.D.Command.W() != 0 {
		t.Fatalf("setup: %+v", l.D)
	}
	l.SurplusW = 3000
	if d := l.Tick(); d.Command.W() != 0 || d.Binding != core.BindingAwaitingLoadReading {
		t.Fatalf("at +70 s: %+v, want off naming %s", d, core.BindingAwaitingLoadReading)
	}
	l.SelfW = 3000 // from just after the site measurement at 70 s
	if d := l.Tick(); d.Command.W() != 2800 || d.Binding != core.BindingHysteresis {
		t.Fatalf("at +75 s, the load drawing 3000 W on its own: %+v, want 2800 W naming %s", d, core.BindingHysteresis)
	}
}

// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: the rise variant. The load runs at 2000 W but
// draws only 1000 W for a while (a car's battery management), not following
// its command, while the site shows 6200 W of surplus. At 220 s surplus falls
// to 3000 W; just after that site measurement the load resumes its full
// 2000 W. Net of its reading at 225 s the site measurement at 220 s would
// show 4000 W and raise the load to 3900 W; at the lower of its readings
// either side, 1000 W, it shows the 3000 W there were, which supports no
// rise above 2900 W.
// REQ-NO-OVERSTATED-SURPLUS-001.C4, REQ-RAISE-BOUND-001.C1
func TestRiseNotOverstatedByALoadThatResumesOnItsOwn(t *testing.T) {
	c := coretest.Cfg
	c.Control.EvidencePerW = 5 * time.Millisecond // 30 s of evidence covers a 1900 W rise
	l := coretest.Steady(t, c)
	margin := c.Control.ExportMarginW
	l.C.AddRule(func(o safetycheck.Observation) string {
		if o.Raise() && o.Command.W() > l.SurplusW-margin {
			return fmt.Sprintf("raised to %v W on %v W of surplus", o.Command.W(), l.SurplusW)
		}
		return ""
	})
	l.GridEvery, l.MeterEvery, l.MeterOffset = 10*time.Second, 10*time.Second, 5*time.Second
	l.CapW, l.SurplusW = 1000, 6200
	for l.Now.Sub(coretest.T0) < 215*time.Second {
		if d := l.Tick(); d.Command.W() != 2000 || d.Binding != core.BindingUnconfirmed {
			t.Fatalf("at +%s, the load drawing 1000 W of 2000 W: %+v", l.Now.Sub(coretest.T0), d)
		}
	}
	l.SurplusW = 3000
	l.Tick() // the site measurement at 220 s
	l.CapW = math.Inf(1)
	if d := l.Tick(); d.Command.W() > 2900 {
		t.Fatalf("at +225 s, the load back at 2000 W: %+v, want no rise above 2900 W", d)
	}
}

// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: the moments at which the site and the load
// are measured never stop surplus that has persisted from starting and then
// raising the load. Whether the load's meter reports just before the grid's
// on the same period, lags it, or reports less often, the start and the
// rise each wait at most one load-meter interval past the tick at which
// counting the awaiting site measurements would act, and every tick of that
// wait names it.
// REQ-NO-OVERSTATED-SURPLUS-001.C5, REQ-START-SUSTAINED-001.C1, REQ-RAISE-BOUND-001.C2
func TestMeterTimingNeverStallsAStartOrRise(t *testing.T) {
	for _, m := range []struct {
		name                  string
		gridEvery, meterEvery time.Duration
		meterLag              time.Duration
	}{
		{"same period, load meter 1 s before the grid's", 10 * time.Second, 10 * time.Second, time.Second},
		{"every tick, load readings 5 s old", 0, 0, 5 * time.Second},
		{"load meter every 20 s, grid every 5 s", 0, 20 * time.Second, time.Second},
	} {
		t.Run(m.name, func(t *testing.T) {
			c := coretest.Cfg
			c.Site.MaxGap = 15 * time.Second
			l := coretest.NewLoop(t, c)
			l.GridEvery, l.MeterEvery, l.MeterLag = m.gridEvery, m.meterEvery, m.meterLag
			interval := max(m.meterEvery, 5*time.Second)
			l.SurplusW = 3000
			if l.WaitsForTheMeter(5*time.Minute, interval); l.D.Command.W() < c.Load.FloorW {
				t.Fatalf("started at %+v", l.D)
			}
			l.Run(time.Minute) // past the response time and through the evidence of the start's level
			from := l.D.Command.W()
			l.SurplusW = 6200
			if l.WaitsForTheMeter(5*time.Minute, interval); l.D.Command.W() <= from {
				t.Fatalf("rise from %v W: %+v", from, l.D)
			}
		})
	}
}

// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: whatever the relative timing of the meters, an
// off load measured at 0 W is started on surplus that covers its floor. With
// the load's meter 1 s before the grid's on the same period a site
// measurement is always waiting, and it bounds the start with the load at its
// reading just before it: counting it at the negative lower bound of its
// plausible readings (meter offset, not draw) held a start on surplus just
// above the floor's threshold forever. Surplus 1550–1556 W was such a band
// for this configuration.
// REQ-NO-OVERSTATED-SURPLUS-001.C5
func TestAlignedMetersStartAnOffLoadJustAboveTheFloor(t *testing.T) {
	for _, surplusW := range []float64{1550, 1553, 1556} {
		l := coretest.NewLoop(t, coretest.Cfg)
		l.GridEvery, l.MeterEvery, l.MeterLag = 10*time.Second, 10*time.Second, time.Second
		l.SurplusW = surplusW
		l.Run(10 * time.Minute)
		if l.D.Command.W() < coretest.Cfg.Load.FloorW {
			t.Errorf("surplus %v W: not started after 10 min: %+v", surplusW, l.D)
		}
	}
}

// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: an off load that draws on its own (a water
// heater on its thermostat) is started on surplus just above its floor's
// threshold whatever the relative timing of the meters. Here it draws
// 1000 W on its own and the site would export 1800 W with it off. With its
// meter reporting every tick 1 s before the grid's, a site measurement waits
// for its next reading at every tick; that measurement bounds the start with
// the load counted at its reading just before it, 1000 W, so it shows the
// same 1800 W as the samples and the load starts within one load-meter
// interval of the start time being covered (the first sample is at 5 s, so
// by 70 s). Counting the load at the lower of its reading and zero there
// showed 800 W at every tick, short of the floor, and the load never
// started. With the meters aligned, the control, it starts at 65 s.
// REQ-NO-OVERSTATED-SURPLUS-001.C5, REQ-START-SUSTAINED-001.C1, JRN-SESSION-TARGET-001.C6
func TestOffLoadDrawingOnItsOwnStartsWhateverTheMeterTiming(t *testing.T) {
	const interval = 5 * time.Second // the load's meter reports every tick
	for _, lag := range []time.Duration{time.Second, 0} {
		t.Run(fmt.Sprintf("load readings %s old", lag), func(t *testing.T) {
			l := coretest.NewLoop(t, coretest.Cfg)
			l.MeterLag, l.SelfW, l.SurplusW = lag, 1000, 1800
			by := 5*time.Second + coretest.Cfg.Control.StartTime + interval
			for l.D.Command.W() == 0 && l.Now.Sub(coretest.T0) < 10*time.Minute {
				l.Tick()
			}
			if at := l.Now.Sub(coretest.T0); l.D.Command.W() < coretest.Cfg.Load.FloorW || at > by {
				t.Fatalf("started at +%s: %+v, want started at the floor or above by +%s", at, l.D, by)
			}
		})
	}
}

// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY: a load without a fresh measurement of its own
// draw taken since a site measurement is never started or raised on it: not
// one whose meter never reports, and not one whose meter falls silent while
// it runs, however much surplus there is, while its last reading is still
// fresh and once it is stale.
// OBL-SAFETY-001.C2, REQ-NO-OVERSTATED-SURPLUS-001.C4
func TestUnmeasuredLoadNeverStartedOrRaised(t *testing.T) {
	never := coretest.NewLoop(t, coretest.Cfg)
	never.MeterOff, never.SurplusW = true, 9000
	for range 60 {
		if d := never.Tick(); d.Command.W() != 0 {
			t.Fatalf("at +%s, the load's meter never reporting: %+v", never.Now.Sub(coretest.T0), d)
		}
	}
	l := coretest.Steady(t, coretest.Cfg)
	l.MeterOff, l.SurplusW = true, 2700 // +500 W needs 10 s, well inside the 30 s its last reading stays fresh
	last := l.In.LoadDraw.Received
	for range 60 {
		prev := l.D.Command.W()
		if d := l.Tick(); d.Command.W() > prev {
			t.Fatalf("at +%s, the load last measured at +%s: raised to %+v", l.Now.Sub(coretest.T0), last.Sub(coretest.T0), d)
		}
	}
}

// JRN-SESSION-TARGET-001.C7: over a multi-minute session in which the load's
// cap steps down below its floor but stays above the configured tolerance
// while surplus covers the floor, the command never falls below the floor,
// is never switched off and never sends a restart. The near-misses and the
// boundary: a draw at the tolerance, or below it, from a load not reporting
// itself satisfied is a self-stop, which is resumed and then reported, not a
// taper; the same draw from a load reporting itself satisfied is idle; a draw
// a watt above the tolerance is a taper.
func TestTaperingBelowTheFloorIsNotSwitchedOff(t *testing.T) {
	cfg := coretest.Cfg
	cfg.RetryInterval, cfg.RetryCount = time.Minute, 2
	tolerance, floor := cfg.Control.ToleranceW, cfg.Load.FloorW

	// run is a session at 4500 W of surplus which is let to rise, then capped
	// at each level of caps for 90 s, returning every decision after the first
	// cap.
	run := func(t *testing.T, satisfied bool, caps ...float64) []core.Decision {
		l := coretest.NewLoop(t, cfg)
		l.SurplusW = 4500
		l.Run(4 * time.Minute)
		if l.D.Command.W() < 4000 {
			t.Fatalf("setup: %+v", l.D)
		}
		l.In.Satisfied = satisfied
		var ds []core.Decision
		for _, c := range caps {
			l.CapW = c
			for end := l.Now.Add(90 * time.Second); l.Now.Before(end); {
				ds = append(ds, l.Tick())
			}
		}
		return ds
	}

	t.Run("a cap stepping down below the floor, above the tolerance", func(t *testing.T) {
		ds := run(t, false, 3000, floor, floor-200, 700, tolerance+100, tolerance+1)
		for i, d := range ds {
			if d.Command.W() < floor || d.Command.None() || d.Command.Keep() && d.Command.W() < floor {
				t.Fatalf("decision %d: %+v, want a command of at least the floor %v W", i, d, floor)
			}
			if d.Resume || d.Conditions.NotResponding || d.Conditions.Idle {
				t.Fatalf("decision %d: %+v, want no restart, not responding or idle: a taper", i, d)
			}
		}
		if len(ds) < 6*18 {
			t.Fatalf("only %d decisions: the session is not minutes long", len(ds))
		}
	})

	for _, c := range []struct {
		name      string
		capW      float64
		satisfied bool
		resumed   bool // a restart is sent, then not responding is reported
		idle      bool
	}{
		{"a draw of a watt above the tolerance", tolerance + 1, false, false, false},
		{"a draw at the tolerance", tolerance, false, true, false},
		{"a draw below the tolerance", tolerance - 100, false, true, false},
		{"a draw of zero", 0, false, true, false},
		{"a draw at the tolerance, reporting itself satisfied", tolerance, true, false, true},
		{"a draw of zero, reporting itself satisfied", 0, true, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ds := run(t, c.satisfied, floor, c.capW, c.capW, c.capW, c.capW)
			var resumes int
			var notResponding, idle, belowFloor bool
			for _, d := range ds {
				if d.Resume {
					resumes++
				}
				notResponding = notResponding || d.Conditions.NotResponding
				idle = idle || d.Conditions.Idle
				belowFloor = belowFloor || d.Command.W() < floor && !d.Command.None()
			}
			if (resumes > 0) != c.resumed || notResponding != c.resumed {
				t.Errorf("%d restarts, not responding %v, want a self-stop resumed and reported: %v", resumes, notResponding, c.resumed)
			}
			if idle != c.idle {
				t.Errorf("idle %v, want %v", idle, c.idle)
			}
			// A taper or an idle load is never switched off; a self-stop is
			// left off until its counted resume is due (REQ-SELF-STOPPED-LOAD-001.C1).
			if belowFloor && !c.resumed {
				t.Errorf("a command below the floor was sent")
			}
		})
	}
}
