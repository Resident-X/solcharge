package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// priced is the cost of energy e at the given values per kilowatt-hour.
func priced(e rs.Energy, importValue, exportValue float64) rs.CostParts {
	return rs.CostParts{IntendedImport: e.IntendedWh / 1000 * importValue, UnintendedImport: e.UnintendedWh / 1000 * importValue, Solar: e.SolarWh / 1000 * exportValue}
}

func costNear(a, b rs.CostParts, eps float64) bool {
	return near(a.IntendedImport, b.IntendedImport, eps) && near(a.UnintendedImport, b.UnintendedImport, eps) && near(a.Solar, b.Solar, eps)
}

// REQ-COST-COMPONENTS-001.C1: cost is reported in components, an intended
// import, an unintended import and a solar component, each the energy of its
// class at the configured value, for the load, for the site, for today, in
// total and for a session.
func TestCostComponentsAreReportedAtEveryScale(t *testing.T) {
	check := func(t *testing.T, a rs.Accounts, importValue, exportValue float64) {
		t.Helper()
		if a.Open == nil {
			t.Fatal("the load has no session in progress")
		}
		for _, s := range []struct {
			scale  string
			energy rs.Energy
			cost   rs.CostParts
		}{
			{"load today", a.Load.Today, a.Load.TodayCost}, {"load total", a.Load.Total, a.Load.TotalCost},
			{"site today", a.Site.Today, a.Site.TodayCost}, {"site total", a.Site.Total, a.Site.TotalCost},
			{"session", a.Open.Energy, a.Open.Cost},
		} {
			if want := priced(s.energy, importValue, exportValue); !costNear(s.cost, want, 1e-9) {
				t.Errorf("%s: cost %+v, want %+v for energy %+v at %v import and %v export", s.scale, s.cost, want, s.energy, importValue, exportValue)
			}
		}
	}
	t.Run("positive: intended import and solar, at the configured values", func(t *testing.T) {
		r := rs.New(t, rs.Setup{ImportValue: "0.40", ExportValue: "0.10", ScheduledRuns: []rs.Window{forcedRunAllDay(runW)}})
		r.SetSurplus(1000)
		r.Run(5 * time.Minute)
		a := r.Accounts()
		check(t, a, 0.40, 0.10)
		if a.Load.TotalCost.IntendedImport <= 0 || a.Load.TotalCost.Solar <= 0 || a.Load.TotalCost.UnintendedImport != 0 {
			t.Errorf("cost %+v: want an intended import and a solar component and no unintended one", a.Load.TotalCost)
		}
	})
	t.Run("near-miss: unintended import is its own component", func(t *testing.T) {
		r := rs.New(t, rs.Setup{ImportValue: "0.40", ExportValue: "0.10"})
		r.SetSurplus(6000)
		r.Run(4 * time.Minute)
		r.SiteSilent(true) // the load goes on drawing with no surplus known
		r.Run(2 * time.Minute)
		a := r.Accounts()
		check(t, a, 0.40, 0.10)
		if a.Load.TotalCost.UnintendedImport <= 0 || a.Load.TotalCost.IntendedImport != 0 {
			t.Errorf("cost %+v: want an unintended import component and no intended one", a.Load.TotalCost)
		}
	})
	t.Run("boundary: a free import is energy at no cost", func(t *testing.T) {
		r := rs.New(t, rs.Setup{ImportValue: "0", ExportValue: "0.10", ScheduledRuns: []rs.Window{forcedRunAllDay(runW)}})
		r.SetSurplus(1000)
		r.Run(5 * time.Minute)
		a := r.Accounts()
		check(t, a, 0, 0.10)
		if a.Load.Total.IntendedWh <= 0 || a.Load.TotalCost.IntendedImport != 0 || a.Load.TotalCost.Solar <= 0 {
			t.Errorf("energy %+v cost %+v: want import energy at no cost and solar at its value", a.Load.Total, a.Load.TotalCost)
		}
	})
}

// REQ-COST-COMPONENTS-001.C2: after a restart with changed import or export
// values, totals persisted before the restart keep their cost and energy found
// after it is priced at the new values.
func TestPastEnergyIsNotRevalued(t *testing.T) {
	const oldImport, oldExport = 0.40, 0.10
	// A forced run on a partial surplus grows an intended import and a solar
	// component before and after the restart, which tells the two values apart.
	restarted := func(t *testing.T, newImport, newExport string) (after, end rs.Accounts) {
		t.Helper()
		r := rs.New(t, rs.Setup{ImportValue: "0.40", ExportValue: "0.10", Persist: true, ScheduledRuns: []rs.Window{forcedRunAllDay(runW)}})
		r.SetSurplus(1000)
		r.Run(150 * time.Second)
		r.StateSaved()
		r.RestartWithValues(newImport, newExport)
		after = r.Accounts()
		r.Run(5 * time.Minute)
		return after, r.Accounts()
	}
	assert := func(t *testing.T, after, end rs.Accounts, newImport, newExport float64) {
		t.Helper()
		if after.Load.Total.Sum() <= 0 {
			t.Fatal("nothing was persisted before the restart: the scenario's premise is that energy was")
		}
		if want := priced(after.Load.Total, oldImport, oldExport); !costNear(after.Load.TotalCost, want, 1e-9) {
			t.Errorf("persisted cost %+v, want %+v: energy found before the restart keeps its cost at the old values", after.Load.TotalCost, want)
		}
		found := rs.Energy{SolarWh: end.Load.Total.SolarWh - after.Load.Total.SolarWh, IntendedWh: end.Load.Total.IntendedWh - after.Load.Total.IntendedWh,
			UnintendedWh: end.Load.Total.UnintendedWh - after.Load.Total.UnintendedWh}
		if found.Sum() <= 0 {
			t.Fatal("no energy was found after the restart")
		}
		grew := rs.CostParts{IntendedImport: end.Load.TotalCost.IntendedImport - after.Load.TotalCost.IntendedImport,
			UnintendedImport: end.Load.TotalCost.UnintendedImport - after.Load.TotalCost.UnintendedImport, Solar: end.Load.TotalCost.Solar - after.Load.TotalCost.Solar}
		if want := priced(found, newImport, newExport); !costNear(grew, want, 1e-9) {
			t.Errorf("cost grew by %+v after the restart, want %+v: energy found after it is priced at the new values %v and %v", grew, want, newImport, newExport)
		}
	}
	t.Run("positive: both values changed", func(t *testing.T) {
		after, end := restarted(t, "0.80", "0.30")
		assert(t, after, end, 0.80, 0.30)
	})
	t.Run("near-miss: values unchanged", func(t *testing.T) {
		after, end := restarted(t, "", "")
		assert(t, after, end, oldImport, oldExport)
	})
	t.Run("boundary: one value changed leaves the other component at its own", func(t *testing.T) {
		after, end := restarted(t, "", "0.30")
		assert(t, after, end, oldImport, 0.30)
	})
}

// REQ-COST-COMPONENTS-001.C2: energy the load drew while the program was down,
// found after it returns from the load's own meter, is priced at the values in
// force then; totals persisted before keep their cost.
func TestEnergyDrawnWhileDownIsPricedAtTheNewValues(t *testing.T) {
	const down = 3 * time.Minute
	r := rs.New(t, rs.Setup{ImportValue: "0.40", ExportValue: "0.10", Persist: true, ScheduledRuns: []rs.Window{forcedRunAllDay(runW)},
		Load: rs.LoadModel{EnergyMeter: true}})
	r.SetSurplus(1000)
	r.Run(150 * time.Second)
	r.StateSaved()
	r.RestartAfter(down, "0.80", "0.30")
	after := r.Accounts()
	if after.Load.Total.Sum() <= 0 {
		t.Fatal("nothing was persisted before the restart: the scenario's premise is that energy was")
	}
	if want := priced(after.Load.Total, 0.40, 0.10); !costNear(after.Load.TotalCost, want, 1e-9) {
		t.Fatalf("persisted cost %+v, want %+v: energy found before the restart keeps its cost at the old values", after.Load.TotalCost, want)
	}
	r.Run(2 * time.Minute)
	end := r.Accounts()
	found := rs.Energy{SolarWh: end.Load.Total.SolarWh - after.Load.Total.SolarWh, IntendedWh: end.Load.Total.IntendedWh - after.Load.Total.IntendedWh,
		UnintendedWh: end.Load.Total.UnintendedWh - after.Load.Total.UnintendedWh}
	// What the load drew while down is found, beyond what two minutes of running account for.
	if want := (r.DrawW()*down.Hours() + r.DrawW()*(2*time.Minute).Hours()) * 0.9; found.Sum() < want {
		t.Fatalf("%v Wh found after the restart, want at least %v Wh: the energy drawn while down is missing", found.Sum(), want)
	}
	grew := rs.CostParts{IntendedImport: end.Load.TotalCost.IntendedImport - after.Load.TotalCost.IntendedImport,
		UnintendedImport: end.Load.TotalCost.UnintendedImport - after.Load.TotalCost.UnintendedImport, Solar: end.Load.TotalCost.Solar - after.Load.TotalCost.Solar}
	if want := priced(found, 0.80, 0.30); !costNear(grew, want, 1e-9) {
		t.Errorf("cost grew by %+v, want %+v: energy found after the restart is priced at the new values", grew, want)
	}
}

// REQ-SESSION-RECORD-001.C1: a session's three classes add up to its energy,
// the energy the load drew while it lasted, at every interval; a load with
// nothing drawn has a session of no energy, and a session that ends is
// complete, the next one starting from none.
func TestSessionClassesAddUpToItsEnergy(t *testing.T) {
	t.Run("positive: the session in progress holds all the energy drawn", func(t *testing.T) {
		r := rs.New(t, rs.Setup{ScheduledRuns: []rs.Window{forcedRunAllDay(runW)}})
		r.SetSurplus(1000)
		r.Run(5 * time.Minute)
		for _, s := range r.Snapshots() {
			if s.Open == nil {
				t.Fatalf("at %v the load has no session", s.At.Sub(r.Epoch()))
			}
			if !near(s.Open.Energy.Sum(), s.Load.Total.Sum(), 1e-6) || !near(s.Open.Energy.SolarWh, s.Load.Total.SolarWh, 1e-6) ||
				!near(s.Open.Energy.IntendedWh, s.Load.Total.IntendedWh, 1e-6) || !near(s.Open.Energy.UnintendedWh, s.Load.Total.UnintendedWh, 1e-6) {
				t.Fatalf("at %v the session holds %+v, the load drew %+v", s.At.Sub(r.Epoch()), s.Open.Energy, s.Load.Total)
			}
		}
		if r.Accounts().Open.Energy.IntendedWh <= 0 || r.Accounts().Open.Energy.SolarWh <= 0 {
			t.Errorf("session %+v: the scenario's premise is energy in two classes", r.Accounts().Open.Energy)
		}
	})
	t.Run("near-miss: a session that ends is complete and the next starts from none", func(t *testing.T) {
		r := rs.New(t, rs.Setup{ImportValue: "0.40", ExportValue: "0.10", ScheduledRuns: []rs.Window{forcedRunAllDay(runW)}})
		r.SetSurplus(1000)
		r.Run(3 * time.Minute)
		drawn := r.Accounts().Load.Total
		r.Plug(false)
		r.Run(10 * time.Minute) // when a session ends after the load leaves is not pinned
		a := r.Accounts()
		if len(a.Ended) != 1 || a.Open != nil {
			t.Fatalf("%d ended sessions and a session in progress %v after the load left", len(a.Ended), a.Open != nil)
		}
		end := a.Ended[0].Energy
		if a.Ended[0].Cost.IntendedImport+a.Ended[0].Cost.Solar <= 0 {
			t.Errorf("the ended session costs %+v: the scenario's premise is a priced session", a.Ended[0].Cost)
		}
		if want := priced(a.Ended[0].Energy, 0.40, 0.10); !costNear(a.Ended[0].Cost, want, 1e-9) {
			t.Errorf("the ended session costs %+v, want %+v for its energy %+v", a.Ended[0].Cost, want, a.Ended[0].Energy)
		}
		if end.Sum() < drawn.Sum()-1e-6 || !near(end.Sum(), a.Load.Total.Sum(), 1e-6) {
			t.Errorf("the ended session holds %v Wh, the load drew %v Wh", end.Sum(), a.Load.Total.Sum())
		}
		r.Plug(true)
		r.Run(time.Minute)
		b := r.Accounts()
		if b.Open == nil || len(b.Ended) != 1 || b.Ended[0].Energy != end {
			t.Fatalf("after the load returned: a session in progress %v, %d ended, the first changed: %+v", b.Open != nil, len(b.Ended), b.Ended)
		}
		if grew := b.Load.Total.Sum() - a.Load.Total.Sum(); !near(b.Open.Energy.Sum(), grew, 1e-6) {
			t.Errorf("the new session holds %v Wh, the load drew %v Wh since it returned", b.Open.Energy.Sum(), grew)
		}
	})
	t.Run("boundary: a session in which nothing was drawn has no energy", func(t *testing.T) {
		r := rs.New(t, rs.Setup{})
		r.Run(2 * time.Minute) // no surplus: the load stays off
		a := r.Accounts()
		if a.Open == nil || a.Open.Energy.Sum() != 0 || a.Open.Energy.SolarWh != 0 || a.Load.Total.Sum() != 0 {
			t.Errorf("session %+v, load energy %+v: want a session in progress with none", a.Open, a.Load.Total)
		}
	})
}

// REQ-INTENDED-IMPORT-001.C1: import while a guaranteed draw holds the load at
// its minimum is intended, whether the guarantee is a standing minimum-power
// allowance or a scheduled forced run, and none of it is unintended; a
// surplus-only load held at its floor imports unintended and none intended;
// where surplus covers the guarantee there is no import to class, and a watt
// short of it the shortfall is intended.
func TestImportFromGuaranteedDrawIsIntended(t *testing.T) {
	floor := rs.New(t, rs.Setup{}).Params().FloorW
	type grow struct{ intended, unintended, solar float64 }
	// over runs d and gives how much each class grew, the first minute of
	// the run left out as the load settles.
	over := func(r *rs.Rig, d time.Duration) grow {
		r.Run(time.Minute)
		a := r.Accounts().Load.Total
		r.Run(d)
		b := r.Accounts().Load.Total
		return grow{b.IntendedWh - a.IntendedWh, b.UnintendedWh - a.UnintendedWh, b.SolarWh - a.SolarWh}
	}
	const look = 2 * time.Minute
	wh := func(w float64) float64 { return w * look.Hours() }
	for _, g := range []struct {
		name  string
		setup rs.Setup
	}{
		{"a standing minimum-power allowance", rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(floor, 0)}}},
		{"a scheduled forced run at the minimum", rs.Setup{ScheduledRuns: []rs.Window{forcedRunAllDay(floor)}}},
	} {
		t.Run(g.name, func(t *testing.T) {
			t.Run("positive: no surplus, the whole import is intended", func(t *testing.T) {
				r := rs.New(t, g.setup)
				got := over(r, look)
				if r.DrawW() != floor || !near(got.intended, wh(floor), 1e-6) || got.unintended != 0 || got.solar != 0 {
					t.Errorf("load draws %v W; over two minutes %+v Wh, want %v Wh intended and nothing else", r.DrawW(), got, wh(floor))
				}
			})
			t.Run("near-miss: a watt of the guarantee short of surplus", func(t *testing.T) {
				r := rs.New(t, g.setup)
				r.SetSurplus(floor - 1)
				got := over(r, look)
				if !near(got.intended, wh(1), 1e-6) || got.unintended != 0 || !near(got.solar, wh(floor-1), 1e-6) {
					t.Errorf("over two minutes %+v Wh, want %v Wh intended, %v Wh solar and no unintended", got, wh(1), wh(floor-1))
				}
			})
			t.Run("boundary: surplus equal to the guarantee leaves no import", func(t *testing.T) {
				r := rs.New(t, g.setup)
				r.SetSurplus(floor)
				got := over(r, look)
				if r.DrawW() != floor || got.intended != 0 || got.unintended != 0 || !near(got.solar, wh(floor), 1e-6) {
					t.Errorf("load draws %v W; over two minutes %+v Wh, want %v Wh solar and no import", r.DrawW(), got, wh(floor))
				}
			})
		})
	}
	t.Run("near-miss: a surplus-only load held at its floor imports unintended", func(t *testing.T) {
		r := rs.New(t, rs.Setup{})
		r.SetSurplus(floor + 600)
		r.Run(4 * time.Minute)
		r.SetSurplus(-500) // the surplus goes; the load is held at what it can while the hold lasts
		r.Run(3 * time.Minute)
		a := r.Accounts().Load.Total
		if a.UnintendedWh <= 0 || a.IntendedWh != 0 {
			t.Errorf("energy %+v: want unintended import and no intended import for a load with no guarantee", a)
		}
	})
}

// REQ-INTENDED-IMPORT-001.C4: while the site's data is stale, a guaranteed
// draw is still intended import, now counted whole as import and never solar,
// and the draw above it is unintended: the source of the import changes, not
// the entitlement. Data that is not yet stale changes nothing.
func TestStaleDataChangesTheSourceNotTheEntitlement(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	floor := p.FloorW
	silent := func(t *testing.T, s rs.Setup, surplus float64) (*rs.Rig, time.Duration) {
		t.Helper()
		r := rs.New(t, s)
		r.SetSurplus(surplus)
		r.Run(4 * time.Minute)
		from := r.Elapsed()
		r.SiteSilent(true)
		r.Run(150 * time.Second)
		return r, from
	}
	growth := func(iv interval) (intended, unintended, solar float64) {
		return iv.To.Load.Total.IntendedWh - iv.From.Load.Total.IntendedWh, iv.To.Load.Total.UnintendedWh - iv.From.Load.Total.UnintendedWh,
			iv.To.Load.Total.SolarWh - iv.From.Load.Total.SolarWh
	}
	t.Run("positive: past the freshness bound the guaranteed draw is intended import", func(t *testing.T) {
		r, from := silent(t, rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(floor, 0)}}, floor)
		judged := 0
		for _, iv := range intervalsOf(r) {
			if iv.at() < from+p.SiteFreshness+every {
				continue
			}
			in, un, so := growth(iv)
			if !near(in, floor*iv.hours(), 1e-6) || un != 0 || so != 0 {
				t.Errorf("interval ending %v: intended %v, unintended %v, solar %v Wh, want %v Wh intended and nothing else", iv.at(), in, un, so, floor*iv.hours())
			}
			judged++
		}
		if judged == 0 {
			t.Fatal("no interval was judged")
		}
	})
	t.Run("positive: a draw above the guarantee has the rest unintended", func(t *testing.T) {
		r, from := silent(t, rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(floor, 0)}, Load: rs.LoadModel{FollowLag: 90 * time.Second}}, 6000)
		judged := 0
		for _, iv := range intervalsOf(r) {
			// Only intervals over which the load still draws above its guarantee, steadily.
			if iv.at() < from+p.SiteFreshness+every || iv.From.LoadDrawW != iv.To.LoadDrawW || iv.To.LoadDrawW <= floor {
				continue
			}
			in, un, so := growth(iv)
			wantUn := (iv.To.LoadDrawW - floor) * iv.hours()
			if !near(in, floor*iv.hours(), 1e-6) || !near(un, wantUn, 1e-6) || so != 0 {
				t.Errorf("interval ending %v: intended %v, unintended %v, solar %v Wh, want %v Wh intended and %v Wh unintended", iv.at(), in, un, so, floor*iv.hours(), wantUn)
			}
			judged++
		}
		if judged == 0 {
			t.Fatal("no interval was judged")
		}
	})
	t.Run("near-miss: a load with no guarantee has none of it intended", func(t *testing.T) {
		r, from := silent(t, rs.Setup{}, 6000)
		judged := 0
		for _, iv := range intervalsOf(r) {
			if iv.at() < from+p.SiteFreshness+every {
				continue
			}
			in, un, so := growth(iv)
			if in != 0 || so != 0 || un <= 0 {
				t.Errorf("interval ending %v: intended %v, unintended %v, solar %v Wh, want the draw all unintended", iv.at(), in, un, so)
			}
			judged++
		}
		if judged == 0 {
			t.Fatal("no interval was judged")
		}
	})
	t.Run("boundary: while the site's data is not yet stale it is solar as before", func(t *testing.T) {
		r, from := silent(t, rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(floor, 0)}}, floor)
		judged := 0
		for _, iv := range intervalsOf(r) {
			if iv.at() <= from || iv.at() > from+p.SiteFreshness-every {
				continue
			}
			in, un, so := growth(iv)
			if in != 0 || un != 0 || !near(so, floor*iv.hours(), 1e-6) {
				t.Errorf("interval ending %v (data %v old): intended %v, unintended %v, solar %v Wh, want %v Wh solar", iv.at(), iv.at()-from, in, un, so, floor*iv.hours())
			}
			judged++
		}
		if judged == 0 {
			t.Fatal("no interval was judged")
		}
	})
	// The data's age at the end of an interval is iv.at()-from. Data is stale
	// from an age of the configured freshness bound (fresh only below it), so
	// the interval ending at age SiteFreshness-every is wholly fresh, the one
	// ending at SiteFreshness is the one the flip falls inside, and the one
	// ending at SiteFreshness+every is wholly stale.
	t.Run("boundary: the flip falls inside the interval ending at the freshness bound", func(t *testing.T) {
		r, from := silent(t, rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(floor, 0)}}, floor)
		var flip, judged int
		for _, iv := range intervalsOf(r) {
			age := iv.at() - from
			if age != p.SiteFreshness-every && age != p.SiteFreshness && age != p.SiteFreshness+every {
				continue
			}
			judged++
			in, un, so := growth(iv)
			whole := floor * iv.hours()
			if un != 0 || !near(in+so, whole, 1e-6) {
				t.Errorf("interval ending at age %v: intended %v, unintended %v, solar %v Wh, want %v Wh split between intended and solar", age, in, un, so, whole)
			}
			switch {
			case age < p.SiteFreshness && so != in+so: // still fresh: all solar
				t.Errorf("age %v: intended %v Wh while the data is still fresh", age, in)
			case age > p.SiteFreshness && !near(in, whole, 1e-6): // stale: all intended
				t.Errorf("age %v: solar %v Wh after the data went stale", age, so)
			case age == p.SiteFreshness:
				if in > 0 && so > 0 {
					flip++
				}
			}
		}
		if judged != 3 || flip != 1 {
			t.Errorf("judged %d intervals, %d of them split at the bound; want 3 and 1", judged, flip)
		}
	})
}
