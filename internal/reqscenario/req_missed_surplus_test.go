package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// missedGrowth is how much the load's missed surplus grows over the next d.
func missedGrowth(r *rs.Rig, d time.Duration) float64 {
	before := r.Accounts().Load.TotalMissedWh
	r.Run(d)
	return r.Accounts().Load.TotalMissedWh - before
}

// window is a standing demand of the load on every day between two times of
// day (hh:mm, in the site's zone), entitled to nothing from the grid.
func window(from, until string) rs.Window {
	return rs.Window{Days: allDaysList, From: from, Until: until}
}

// REQ-MISSED-SURPLUS-001.C1: missed surplus is bounded by the export and by the
// room of the load below its maximum draw, whichever is the less, at every
// interval: with the load held back from starting (its full room), export
// above the room misses the room, export below it misses the export, and
// export equal to the room is the boundary where both are the same.
func TestMissedSurplusIsBoundedByExportAndRoom(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	for _, c := range []struct {
		name     string
		surplusW float64
		wantW    float64
	}{
		{"positive: export above the room misses the room", p.MaxW + 1500, p.MaxW},
		{"near-miss: export below the room misses the export", p.MaxW - 2600, p.MaxW - 2600},
		{"boundary: export equal to the room", p.MaxW, p.MaxW},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, rs.Setup{})
			r.SetSurplus(c.surplusW)
			r.Run(p.StartTime - 2*every) // the load is held back from starting throughout
			if r.LevelW() != 0 {
				t.Fatalf("the load is commanded at %v W: the scenario's premise is that it is held back", r.LevelW())
			}
			counted := 0
			for _, s := range intervalsOf(r) {
				if s.To.At.Sub(r.Epoch()) <= warmup*every {
					continue
				}
				got := s.To.Load.TotalMissedWh - s.From.Load.TotalMissedWh
				if want := c.wantW * s.hours(); !near(got, want, 1e-6) {
					t.Errorf("interval ending %v: %v Wh missed, want %v Wh (export %v W, room %v W)", s.To.At.Sub(r.Epoch()), got, want, c.surplusW, p.MaxW)
				}
				// Attributed to the constraint that held the load back.
				if by := s.To.Load.TotalMissedBy["no-sustained-surplus"] - s.From.Load.TotalMissedBy["no-sustained-surplus"]; !near(by, got, 1e-6) {
					t.Errorf("interval ending %v: %v Wh of the %v Wh missed is filed under no-sustained-surplus", s.To.At.Sub(r.Epoch()), by, got)
				}
				counted++
			}
			if counted == 0 {
				t.Fatal("no interval was judged")
			}
		})
	}
	// A load already drawing is bounded by the room left below its maximum, not
	// by its maximum: surplus steps up over a load running at a lower level,
	// and until it rises the missed surplus is the less of export and room.
	for _, c := range []struct {
		name  string
		extra float64 // export above the remaining room
	}{
		{"running below its maximum: export above the remaining room misses the room", 1500},
		{"running below its maximum: export equal to the remaining room", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, rs.Setup{})
			r.SetSurplus(p.MaxW / 2)
			r.Run(p.StartTime + 3*time.Minute)
			draw := r.DrawW()
			room := p.MaxW - draw
			if draw <= 0 || room <= 0 {
				t.Fatalf("draw %v W, room %v W: the scenario's premise is a load running below its maximum", draw, room)
			}
			r.SetSurplus(p.MaxW + c.extra) // export is the room and the extra
			from := r.Elapsed()
			r.Run(time.Minute)
			counted := 0
			for _, s := range intervalsOf(r) {
				if s.at() <= from+every || s.From.LoadDrawW != draw || s.To.LoadDrawW != draw {
					continue // only while the load has not yet risen
				}
				got := s.To.Load.TotalMissedWh - s.From.Load.TotalMissedWh
				if want := room * s.hours(); !near(got, want, 1e-6) {
					t.Errorf("interval ending %v: %v Wh missed, want %v Wh (room %v W, export %v W)", s.at(), got, want, room, room+c.extra)
				}
				counted++
			}
			if counted == 0 {
				t.Fatal("no interval was judged")
			}
		})
	}
	t.Run("a running load's missed surplus never exceeds its export", func(t *testing.T) {
		r := rs.New(t, rs.Setup{})
		r.SetSurplus(3000)
		r.Run(6 * time.Minute)
		for _, s := range intervalsOf(r) {
			got := s.To.Load.TotalMissedWh - s.From.Load.TotalMissedWh
			if bound := max(s.From.SiteExportW, s.To.SiteExportW) * s.hours(); got > bound+1e-6 {
				t.Errorf("interval ending %v: %v Wh missed, the export was at most %v Wh", s.To.At.Sub(r.Epoch()), got, bound)
			}
		}
		if r.Accounts().Load.TotalMissedWh <= 0 {
			t.Error("no surplus was missed: the scenario's premise is that some was")
		}
	})
}

// REQ-MISSED-SURPLUS-001.C2: a load that is unavailable, faulted, at its
// target, drawing less by its own choice, without a demand that permits
// surplus, or behind stale site data counts no missed surplus, where the same
// load without that condition counts some (near-miss) and counts again once
// the condition is lifted (boundary).
func TestLoadsThatCouldNotTakeSurplusCountNothing(t *testing.T) {
	// withHeldBack runs a load held back from starting on plentiful export.
	held := func(t *testing.T, s rs.Setup, apply func(*rs.Rig)) *rs.Rig {
		t.Helper()
		r := rs.New(t, s)
		if apply != nil {
			apply(r)
		}
		r.SetSurplus(6000)
		r.Run(warmup * every)
		return r
	}
	const look = time.Minute
	for _, c := range []struct {
		name  string
		setup rs.Setup
		apply func(*rs.Rig) // the condition
		lift  func(*rs.Rig) // ends it
	}{
		{"unavailable", rs.Setup{Unplugged: true}, nil, func(r *rs.Rig) { r.Plug(true) }},
		{"faulted", rs.Setup{}, func(r *rs.Rig) { r.Fault(true) }, func(r *rs.Rig) { r.Fault(false) }},
		{"behind stale site data", rs.Setup{}, func(r *rs.Rig) { r.SiteSilent(true) }, func(r *rs.Rig) { r.SiteSilent(false) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Run("positive: counts nothing", func(t *testing.T) {
				r := held(t, c.setup, c.apply)
				if got := missedGrowth(r, look); got != 0 {
					t.Errorf("%v Wh of surplus missed", got)
				}
			})
			t.Run("near-miss: the same load without it counts", func(t *testing.T) {
				r := held(t, rs.Setup{}, nil)
				if got := missedGrowth(r, look); got <= 0 {
					t.Errorf("%v Wh of surplus missed, want some", got)
				}
			})
			t.Run("boundary: counts again once it is lifted", func(t *testing.T) {
				r := held(t, c.setup, c.apply)
				c.lift(r)
				r.Run(2 * every) // the lift is seen
				if got := missedGrowth(r, 30*time.Second); got <= 0 {
					t.Errorf("%v Wh of surplus missed after the condition was lifted, want some", got)
				}
			})
		})
	}

	t.Run("without a demand that permits surplus", func(t *testing.T) {
		// The standing policy's one demand covers 12:00 to 12:03; the load is
		// off wherever no demand covers the time.
		setup := rs.Setup{StandingDemands: []rs.Window{window("12:00", "12:03")}}
		t.Run("positive: outside the window counts nothing", func(t *testing.T) {
			r := held(t, rs.Setup{StandingDemands: []rs.Window{window("01:00", "02:00")}}, nil)
			if got := missedGrowth(r, look); got != 0 {
				t.Errorf("%v Wh of surplus missed with no demand covering the time", got)
			}
		})
		t.Run("near-miss: inside the window counts", func(t *testing.T) {
			r := held(t, setup, nil)
			if got := missedGrowth(r, 30*time.Second); got <= 0 {
				t.Errorf("%v Wh of surplus missed inside the demand's window", got)
			}
		})
		t.Run("boundary: counts to the end of the window and not after it", func(t *testing.T) {
			r := held(t, setup, nil)
			r.Run(3*time.Minute + 2*every - r.Elapsed()) // two measurements past 12:03
			if got := missedGrowth(r, time.Minute); got != 0 {
				t.Errorf("%v Wh of surplus missed after the window ended", got)
			}
			if r.Accounts().Load.TotalMissedWh <= 0 {
				t.Error("no surplus was counted inside the window")
			}
		})
	})

	t.Run("drawing less by its own choice", func(t *testing.T) {
		const ownW = 500.0
		running := func(t *testing.T, capW float64) *rs.Rig {
			t.Helper()
			r := rs.New(t, rs.Setup{})
			r.Cap(capW)
			r.SetSurplus(3000)
			r.Run(6 * time.Minute)
			return r
		}
		t.Run("positive: a load held under what it is offered counts nothing", func(t *testing.T) {
			r := running(t, ownW)
			if r.DrawW() != ownW {
				t.Fatalf("the load draws %v W, premise: %v W", r.DrawW(), ownW)
			}
			if got := missedGrowth(r, look); got != 0 {
				t.Errorf("%v Wh of surplus missed by a load that draws less by its own choice", got)
			}
		})
		t.Run("near-miss: the same load not held under it counts", func(t *testing.T) {
			r := running(t, 0)
			if got := missedGrowth(r, look); got <= 0 {
				t.Errorf("%v Wh of surplus missed, want some", got)
			}
		})
		t.Run("boundary: counts again once it draws what it is offered", func(t *testing.T) {
			r := running(t, ownW)
			r.Cap(0)
			r.Run(5 * time.Minute)
			if got := missedGrowth(r, look); got <= 0 {
				t.Errorf("%v Wh of surplus missed after the load drew what it was offered, want some", got)
			}
		})
	})

	t.Run("at its target", func(t *testing.T) {
		// A standing demand with an energy target of 0.1 kWh on a load that
		// meters its energy: surplus is missed while the target is unmet and
		// not once it is met.
		const targetKWh = 0.1
		setup := rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(0, targetKWh)}, Load: rs.LoadModel{EnergyMeter: true}}
		run := func(t *testing.T, s rs.Setup) []interval {
			t.Helper()
			r := rs.New(t, s)
			r.SetSurplus(3000)
			r.Run(8 * time.Minute)
			return intervalsOf(r)
		}
		t.Run("positive: nothing is missed after the target is met", func(t *testing.T) {
			ivs := run(t, setup)
			met := -1
			for k, iv := range ivs {
				if iv.To.Load.Total.Sum() >= targetKWh*1000 {
					met = k
					break
				}
			}
			if met < 0 || met+3 >= len(ivs) {
				t.Fatalf("the target was met at interval %d of %d: the scenario's premise is that it is met part way", met, len(ivs))
			}
			for _, iv := range ivs[met+2:] { // the interval that meets it is judged by the decision before it
				if got := iv.To.Load.TotalMissedWh - iv.From.Load.TotalMissedWh; got != 0 {
					t.Errorf("interval ending %v: %v Wh missed after the target was met", iv.at(), got)
				}
			}
		})
		t.Run("near-miss: surplus is missed while the target is unmet", func(t *testing.T) {
			ivs := run(t, rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(0, 100)}, Load: rs.LoadModel{EnergyMeter: true}})
			for _, iv := range ivs[len(ivs)-12:] {
				if got := iv.To.Load.TotalMissedWh - iv.From.Load.TotalMissedWh; got <= 0 {
					t.Errorf("interval ending %v: %v Wh missed with the target far from met", iv.at(), got)
				}
			}
		})
		t.Run("boundary: every interval before the target is met counts and every one after it does not", func(t *testing.T) {
			ivs := run(t, setup)
			met := len(ivs)
			for k, iv := range ivs {
				if iv.To.Load.Total.Sum() >= targetKWh*1000 {
					met = k
					break
				}
			}
			counted, uncounted := 0, 0
			for k, iv := range ivs {
				if iv.at() <= 4*every {
					continue // the start is not yet settled
				}
				got := iv.To.Load.TotalMissedWh - iv.From.Load.TotalMissedWh
				switch {
				case k < met:
					if got <= 0 {
						t.Errorf("interval ending %v: nothing missed with %v Wh of the %v Wh drawn", iv.at(), iv.To.Load.Total.Sum(), targetKWh*1000)
					}
					counted++
				case k >= met+2: // the interval that meets it is judged by the decision before it
					if got != 0 {
						t.Errorf("interval ending %v: %v Wh missed after the target was met", iv.at(), got)
					}
					uncounted++
				}
			}
			if counted == 0 || uncounted == 0 {
				t.Errorf("%d intervals before the target and %d after it were judged: want both", counted, uncounted)
			}
		})
	})
}

// REQ-MISSED-SURPLUS-001.C2, DEF-STALE-MEASUREMENT: a load that could take
// surplus accrues missed surplus while the site reading is fresh and while it
// is just inside its freshness bound, none from the instant the reading reaches
// that bound, a reading exactly at its bound being stale, and none while it is
// older than the bound. Missed surplus is judged at the end of each interval, so
// the interval ending at the decision where the reading's age equals the bound
// accrues nothing. The site goes quiet after a reading is delivered and the
// load, held back from starting on plentiful export, is judged decision by
// decision to the end.
//   - Positive: every interval ending with the reading older than the bound
//     accrues nothing.
//   - Near-miss: every interval ending with the reading inside the bound, the
//     last a decision short of it, accrues missed surplus.
//   - Boundary: the interval ending exactly as the reading's age equals the
//     bound accrues nothing, and the one before it does.
func TestAHeldBackLoadMissesNothingFromTheInstantTheSiteReadingReachesItsFreshnessBound(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	r := rs.New(t, rs.Setup{})
	r.SetSurplus(6000)
	r.Run(warmup * every)
	if r.LevelW() != 0 {
		t.Fatalf("the load is commanded at %v W: the scenario's premise is that it is held back", r.LevelW())
	}
	last := r.Elapsed() // the reading was delivered at this instant, the tick that ended the run
	r.SiteSilent(true)
	for r.Elapsed() < last+p.SiteFreshness+8*decisionEvery {
		r.Run(decisionEvery)
	}
	judged := map[time.Duration]float64{} // by the reading's age at the interval's end
	for _, s := range intervalsOf(r) {
		if age := s.at() - last; age > 0 {
			judged[age] = s.To.Load.TotalMissedWh - s.From.Load.TotalMissedWh
		}
	}
	for _, age := range []time.Duration{decisionEvery, p.SiteFreshness / 2, p.SiteFreshness - decisionEvery} {
		if got, ok := judged[age]; !ok || got <= 0 {
			t.Errorf("the interval ending with the reading %v old, inside its bound %v, accrued %v Wh (judged %v), want some", age, p.SiteFreshness, got, ok)
		}
	}
	for _, age := range []time.Duration{p.SiteFreshness, p.SiteFreshness + decisionEvery, p.SiteFreshness + 4*decisionEvery} {
		if got, ok := judged[age]; !ok || got != 0 {
			t.Errorf("the interval ending with the reading %v old, at or past its bound %v, accrued %v Wh (judged %v), want none", age, p.SiteFreshness, got, ok)
		}
	}
}

// REQ-MISSED-SURPLUS-001.C1, DEC-MISSED-SURPLUS-UPPER-BOUND: surplus held
// back by a device protection or a higher-ranked demand is counted, up to the
// load's room, attributed to that constraint and never filed as having no
// demand.
//   - Positive: a load held off by its minimum off time, and one behind a
//     higher-ranked demand that takes the surplus.
//   - Near-miss: export beyond the room is not counted under the protection
//     either.
//   - Boundary: once the protection's time has passed nothing more is filed
//     under it.
func TestSurplusHeldByAProtectionOrAHigherRankIsAttributedToIt(t *testing.T) {
	const protection, higher, noDemand = "device-protection", "higher-ranked-demand", "no-demand"
	grew := func(s interval, by string) float64 {
		return s.To.Load.TotalMissedBy[by] - s.From.Load.TotalMissedBy[by]
	}
	t.Run("a device protection", func(t *testing.T) {
		const minOff = 10 * time.Minute
		r := rs.New(t, rs.Setup{Protections: map[string]string{"min_off": "10m"}})
		room, start := r.Params().MaxW, r.Params().StartTime
		r.SetSurplus(room + 1500)
		r.Run(minOff + 5*time.Minute)
		held, after := 0, 0
		for _, s := range intervalsOf(r) {
			switch from, to := s.From.At.Sub(r.Epoch()), s.To.At.Sub(r.Epoch()); {
			case from <= start+warmup*every: // held for want of sustained surplus
			case to <= minOff:
				if got, want := grew(s, protection), room*s.hours(); !near(got, want, 1e-6) || !near(s.To.Load.TotalMissedWh-s.From.Load.TotalMissedWh, want, 1e-6) {
					t.Errorf("interval ending %v: %v Wh filed under %s of %v Wh missed, want both the room's %v Wh", to, got, protection, s.To.Load.TotalMissedWh-s.From.Load.TotalMissedWh, want)
				}
				held++
			case from >= minOff+every:
				if got := grew(s, protection); got != 0 {
					t.Errorf("interval ending %v: %v Wh filed under %s after it ended", to, got, protection)
				}
				after++
			}
		}
		if held == 0 || after == 0 {
			t.Fatalf("judged %d intervals held and %d after", held, after)
		}
		if got := r.Accounts().Load.TotalMissedBy[noDemand]; got != 0 {
			t.Errorf("%v Wh filed as having no demand", got)
		}
	})
	t.Run("a higher-ranked demand", func(t *testing.T) {
		r := rs.New(t, rs.Setup{SecondLoad: true, SecondFirst: true,
			StandingDemands: []rs.Window{window("12:00", "00:00")}, SecondDemands: []rs.Window{window("12:00", "00:00")}})
		// Enough for the higher-ranked load, and short of both.
		const surplusW = 5000.0
		r.SetSurplus(surplusW)
		r.Run(5 * time.Minute)
		from := r.Accounts().Load
		r.Run(5 * time.Minute)
		to := r.Accounts().Load
		if r.DrawW() != 0 || r.Second().DrawW() == 0 {
			t.Fatalf("premise: the higher-ranked load takes the surplus: %v W and %v W", r.DrawW(), r.Second().DrawW())
		}
		want := (surplusW - r.Second().DrawW()) * (5 * time.Minute).Hours()
		if got := to.TotalMissedBy[higher] - from.TotalMissedBy[higher]; !near(got, want, 1e-6) || !near(to.TotalMissedWh-from.TotalMissedWh, want, 1e-6) {
			t.Errorf("%v Wh filed under %s of %v Wh missed, want both %v Wh", got, higher, to.TotalMissedWh-from.TotalMissedWh, want)
		}
		if got := to.TotalMissedBy[noDemand]; got != 0 {
			t.Errorf("%v Wh filed as having no demand", got)
		}
	})
}
