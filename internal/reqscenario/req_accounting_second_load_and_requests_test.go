package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// acctTwoLoads is two loads on a site limit clear of both.
var acctTwoLoads = rs.Setup{SecondLoad: true, SiteHardLimitA: "60"}

// acctSettled is how long the loads are left to take their first command and for
// the accounts to show it, before an interval is judged.
const acctSettled = 5 * every

// acctInterval is one meter interval of the two loads' accounts: what each was
// attributed and consumed over it, and what the site and each load drew at
// its end.
type acctInterval struct {
	at                    time.Duration
	hours                 float64
	siteImportW, siteExpW float64
	drawW                 [2]float64
	attributedWh          [2]float64
	consumedWh            [2]float64
	missedWh              [2]float64
}

// acctSteps runs the rig n meter intervals, one at a time, and gives each
// interval's figures for the first and second load.
func acctSteps(r *rs.Rig, n int) []acctInterval {
	var out []acctInterval
	for range n {
		a0, b0 := r.Accounts(), r.Second().Account()
		r.Run(every)
		a1, b1 := r.Accounts(), r.Second().Account()
		out = append(out, acctInterval{
			at: a1.At.Sub(r.Epoch()), hours: a1.At.Sub(a0.At).Hours(),
			siteImportW: a1.SiteImportW, siteExpW: a1.SiteExportW,
			drawW:        [2]float64{r.DrawW(), r.Second().DrawW()},
			attributedWh: [2]float64{attributedWh(a1.Load) - attributedWh(a0.Load), attributedWh(b1) - attributedWh(b0)},
			consumedWh:   [2]float64{a1.Load.Total.Sum() - a0.Load.Total.Sum(), b1.Total.Sum() - b0.Total.Sum()},
			missedWh:     [2]float64{a1.Load.TotalMissedWh - a0.Load.TotalMissedWh, b1.TotalMissedWh - b0.TotalMissedWh},
		})
	}
	return out
}

// acctBothForced is two loads each held by a scheduled forced run, of w1 and w2.
func acctBothForced(t *testing.T, w1, w2, surplusW float64) *rs.Rig {
	t.Helper()
	s := acctTwoLoads
	s.ScheduledRuns = []rs.Window{forcedRunAllDay(w1)}
	s.SecondScheduledRuns = []rs.Window{forcedRunAllDay(w2)}
	r := rs.New(t, s)
	r.SetSurplus(surplusW)
	r.Run(acctSettled)
	return r
}

// REQ-IMPORT-CONSERVATION-001.C1: with two loads, the import attributed to
// them together equals the lesser of the site meter's import and their total
// draw, at every interval, and neither is blamed beyond its own draw: where
// surplus covers part of the draw (positive), a watt of it short of covering
// all (near-miss), where import equals the draw (boundary), and where a house
// load imports beyond the loads' draw (the import is not theirs).
func TestTwoLoadsAttributedImportMatchesTheSiteMetersImport(t *testing.T) {
	w1, w2 := runW, rs.New(t, acctTwoLoads).Params().FloorW
	for _, c := range []struct {
		name     string
		surplusW float64
	}{
		{"positive: surplus covers part of the draw", 1000},
		{"near-miss: surplus covers the draw but a watt", w1 + w2 - 1},
		{"boundary: import equals the loads' draw", 0},
		{"a house load imports beyond the loads' draw", -1500},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := acctBothForced(t, w1, w2, c.surplusW)
			counted := 0
			for _, iv := range acctSteps(r, 12) {
				draw := iv.drawW[0] + iv.drawW[1]
				if draw != w1+w2 {
					t.Fatalf("interval ending %v: the loads draw %v W, want %v W: the scenario's premise", iv.at, draw, w1+w2)
				}
				if want := w1 + w2 - c.surplusW; iv.siteImportW != want {
					t.Fatalf("interval ending %v: the site meter reports %v W of import, want %v W: the scenario's premise", iv.at, iv.siteImportW, want)
				}
				want := min(iv.siteImportW, draw) * iv.hours
				if got := iv.attributedWh[0] + iv.attributedWh[1]; !near(got, want, 1e-6) {
					t.Errorf("interval ending %v: %v Wh attributed to the two loads, want the lesser of the site's import and their draw, %v Wh", iv.at, got, want)
				}
				for k := range iv.attributedWh {
					if iv.attributedWh[k] > iv.drawW[k]*iv.hours+1e-6 || iv.attributedWh[k] > iv.consumedWh[k]+1e-6 {
						t.Errorf("interval ending %v: load %d is blamed for %v Wh, it drew %v W and consumed %v Wh", iv.at, k, iv.attributedWh[k], iv.drawW[k], iv.consumedWh[k])
					}
				}
				counted++
			}
			if counted == 0 {
				t.Fatal("no interval was judged")
			}
		})
	}
}

// acctHeldBack is two loads, both held back from starting on export of surplusW,
// the first and the second each with all their room below their maximum, with
// the setup's demands deciding which is ranked first.
func acctHeldBack(t *testing.T, s rs.Setup, surplusW float64) (*rs.Rig, []acctInterval) {
	t.Helper()
	r := rs.New(t, s)
	r.SetSurplus(surplusW)
	r.Run(acctSettled)
	ivs := acctSteps(r, 6)
	if r.LevelW() != 0 || r.Second().LevelW() != 0 {
		t.Fatalf("the loads are commanded at %v W and %v W: the scenario's premise is that both are held back", r.LevelW(), r.Second().LevelW())
	}
	return r, ivs
}

// REQ-MISSED-SURPLUS-001.C1: missed surplus never exceeds the export or the
// summed room of the two loads, and is assigned in priority order, each up to
// its room: the higher-ranked load's room is filled first, whichever way the
// loads are listed.
func TestMissedSurplusFillsTheHigherRankedLoadsRoomFirst(t *testing.T) {
	room := rs.New(t, acctTwoLoads).Params().MaxW
	firstRanked := rs.Setup{StandingDemands: []rs.Window{allowanceAllDay(0, 0)}, SecondDemands: []rs.Window{allowanceAllDay(0, 0)}}
	secondRanked := firstRanked
	secondRanked.SecondFirst = true
	for _, order := range []struct {
		name  string
		setup rs.Setup
		high  int // the index of the higher-ranked load
	}{
		{"the first load ranked first", firstRanked, 0},
		{"the second load ranked first", secondRanked, 1},
	} {
		t.Run(order.name, func(t *testing.T) {
			for _, c := range []struct {
				name     string
				surplusW float64
				wantHigh float64
				wantLow  float64
			}{
				{"positive: export above the summed room misses the summed room", 2*room + 1500, room, room},
				{"positive: export between the rooms fills the higher first", room + 1500, room, 1500},
				{"near-miss: export below the higher room all goes to the higher", room - 1500, room - 1500, 0},
				{"boundary: export equal to the higher-ranked load's room", room, room, 0},
				{"boundary: a watt over the higher-ranked load's room", room + 1, room, 1},
				{"boundary: export equal to the summed room", 2 * room, room, room},
				{"near-miss: a watt under the summed room", 2*room - 1, room, room - 1},
				{"boundary: a watt over the summed room", 2*room + 1, room, room},
			} {
				t.Run(c.name, func(t *testing.T) {
					s := order.setup
					s.SecondLoad, s.SiteHardLimitA = true, "60"
					_, ivs := acctHeldBack(t, s, c.surplusW)
					for _, iv := range ivs {
						if got := iv.missedWh[order.high]; !near(got, c.wantHigh*iv.hours, 1e-6) {
							t.Errorf("interval ending %v: %v Wh missed by the higher-ranked load, want %v Wh", iv.at, got, c.wantHigh*iv.hours)
						}
						if got := iv.missedWh[1-order.high]; !near(got, c.wantLow*iv.hours, 1e-6) {
							t.Errorf("interval ending %v: %v Wh missed by the lower-ranked load, want %v Wh", iv.at, got, c.wantLow*iv.hours)
						}
						if total := iv.missedWh[0] + iv.missedWh[1]; total > min(iv.siteExpW, 2*room)*iv.hours+1e-6 {
							t.Errorf("interval ending %v: %v Wh missed, over the export %v W and the summed room %v W", iv.at, total, iv.siteExpW, 2*room)
						}
					}
				})
			}
		})
	}
}

// REQ-MISSED-SURPLUS-001.C1, REQ-MISSED-SURPLUS-001.C2: a load with no demand
// permitting surplus at the time adds no room (near-miss for the sum: the
// same load with a demand does), so the missed surplus is bounded by the
// other's room alone, and it adds room again once its window opens (boundary).
func TestAnIneligibleSecondLoadAddsNoRoom(t *testing.T) {
	room := rs.New(t, acctTwoLoads).Params().MaxW
	setup := func(second rs.Window) rs.Setup {
		s := acctTwoLoads
		s.StandingDemands = []rs.Window{allowanceAllDay(0, 0)}
		s.SecondDemands = []rs.Window{second}
		return s
	}
	surplus := 2*room + 1500
	t.Run("positive: outside its window the second adds no room", func(t *testing.T) {
		_, ivs := acctHeldBack(t, setup(window("01:00", "02:00")), surplus)
		for _, iv := range ivs {
			if !near(iv.missedWh[0], room*iv.hours, 1e-6) || iv.missedWh[1] != 0 {
				t.Errorf("interval ending %v: %v Wh and %v Wh missed, want the first's room %v Wh and nothing for the second", iv.at, iv.missedWh[0], iv.missedWh[1], room*iv.hours)
			}
		}
	})
	t.Run("near-miss: the same second load inside its window adds its room", func(t *testing.T) {
		_, ivs := acctHeldBack(t, setup(allowanceAllDay(0, 0)), surplus)
		for _, iv := range ivs {
			if !near(iv.missedWh[1], room*iv.hours, 1e-6) {
				t.Errorf("interval ending %v: %v Wh missed by the second, want its room %v Wh", iv.at, iv.missedWh[1], room*iv.hours)
			}
		}
	})
	t.Run("boundary: the second's room counts from the end of the time its window is shut", func(t *testing.T) {
		r := rs.New(t, setup(window("12:03", "13:00")))
		r.SetSurplus(surplus)
		opens := 3 * time.Minute
		since := func() time.Duration { return r.Accounts().At.Sub(r.Epoch()) }
		counted := 0
		for since() < opens+4*every {
			before := r.Second().Account().TotalMissedWh
			r.Run(every)
			got := r.Second().Account().TotalMissedWh - before
			end := since()
			switch {
			case end <= opens && got != 0:
				t.Errorf("interval ending %v, before the window opens: %v Wh missed by the second, want none", end, got)
			case end > opens+every && got <= 0:
				t.Errorf("interval ending %v, after the window opened: %v Wh missed by the second, want some", end, got)
			}
			counted++
		}
		if counted == 0 {
			t.Fatal("no interval was judged")
		}
	})
}

// acctAskStop asks the first load to stop through the loop's request path, once
// it has a session.
func acctAskStop(t *testing.T, r *rs.Rig) {
	t.Helper()
	r.Run(every)
	if err := r.AskStop(); err != nil {
		t.Fatal(err)
	}
}

// REQ-MISSED-SURPLUS-001.C2: a load asked to stop by a one-off request counts
// no missed surplus while the request holds, where the same load not asked
// counts some (near-miss), and it counts again the interval after the request
// is withdrawn (boundary). With a second load, the asked-to-stop first adds no
// room, so the second's room is filled and the first's is not.
func TestALoadAskedToStopCountsNoMissedSurplus(t *testing.T) {
	const surplus = 6000.0
	room := rs.New(t, acctTwoLoads).Params().MaxW
	t.Run("positive: nothing is missed while the request holds", func(t *testing.T) {
		r := rs.New(t, acctTwoLoads)
		r.SetSurplus(surplus)
		acctAskStop(t, r)
		r.Run(acctSettled)
		if r.LevelW() != 0 {
			t.Fatalf("the load is commanded at %v W while asked to stop", r.LevelW())
		}
		taken := 0.0 // what the second drew at the end of the interval before
		for _, iv := range acctSteps(r, 12) {
			if iv.missedWh[0] != 0 {
				t.Errorf("interval ending %v: %v Wh of surplus missed by a load asked to stop", iv.at, iv.missedWh[0])
			}
			if want := max(0, min(surplus, room)-taken) * iv.hours; !near(iv.missedWh[1], want, 1e-6) {
				t.Errorf("interval ending %v: %v Wh missed by the second, want %v Wh: its room not yet taken, counted while the first adds none", iv.at, iv.missedWh[1], want)
			}
			taken = iv.drawW[1]
		}
	})
	t.Run("near-miss: the same load not asked counts", func(t *testing.T) {
		r := rs.New(t, acctTwoLoads)
		r.SetSurplus(surplus)
		r.Run(acctSettled)
		// The load is not drawing for the first eight intervals (it starts after
		// the settling the rig allows a new session), so each misses its whole
		// room; once it draws, nothing is missed.
		for i, iv := range acctSteps(r, 12) {
			want := 0.0
			if i < 8 {
				want = room * iv.hours
			}
			if !near(iv.missedWh[0], want, 1e-6) {
				t.Errorf("interval ending %v: %v Wh missed by the first load not asked to stop, want %v Wh", iv.at, iv.missedWh[0], want)
			}
		}
	})
	t.Run("boundary: counts again once the request is withdrawn", func(t *testing.T) {
		r := rs.New(t, rs.Setup{})
		r.SetSurplus(surplus)
		acctAskStop(t, r)
		r.Run(acctSettled)
		for i := range 6 {
			if got := missedGrowth(r, every); got != 0 {
				t.Fatalf("interval %d while asked to stop: %v Wh missed, want exactly 0", i+1, got)
			}
		}
		if err := r.WithdrawStop(); err != nil {
			t.Fatal(err)
		}
		// Surplus has held throughout, so the load is wanted at once. The first
		// interval after the withdrawal counts its whole room for the part after
		// the withdrawal took effect (three quarters of the meter interval); the
		// load is then commanded its room and the next interval counts none.
		full := room * every.Hours()
		if got := missedGrowth(r, every); !near(got, 0.75*full, 1e-6) {
			t.Errorf("first interval after the withdrawal: %v Wh missed, want %v Wh", got, 0.75*full)
		}
		if r.LevelW() != room {
			t.Fatalf("the load is commanded at %v W, premise: its whole room %v W", r.LevelW(), room)
		}
		if got := missedGrowth(r, every); got != 0 {
			t.Errorf("%v Wh missed once the load has taken its room, want exactly 0", got)
		}
	})
}

// REQ-UNCOMMANDED-DRAW-001.C1: a load asked to stop that keeps drawing by its
// own choice lowers the surplus offered to the other load by its measured
// draw: with no such draw the second is offered the whole surplus (near-miss),
// with a draw of a step or of a step and a watt it is offered that much less,
// and one short of a step still takes a whole step off (positive).
func TestALoadAskedToStopThatKeepsDrawingLowersTheOthersOffer(t *testing.T) {
	p := rs.New(t, acctTwoLoads).Params()
	surplus := p.FloorW + 10*p.StepW + p.ExportMarginW + p.HysteresisW
	for _, c := range []struct {
		name  string
		drawW float64
	}{
		{"near-miss: no draw, the second is offered the whole surplus", 0},
		{"positive: a draw of one step", p.StepW},
		{"positive: a draw a watt over a step", p.StepW + 1},
		{"positive: a draw of several steps", 6 * p.StepW},
		{"positive: a draw under a step takes off a whole step", p.StepW / 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := rs.New(t, acctTwoLoads)
			r.SetSurplus(surplus)
			acctAskStop(t, r)
			if c.drawW > 0 {
				r.Ignore(c.drawW)
			}
			r.Run(10 * time.Minute)
			if got := r.LevelW(); got != 0 {
				t.Fatalf("the load asked to stop is commanded %v W, want it off", got)
			}
			if got := r.DrawW(); got != c.drawW {
				t.Fatalf("the load asked to stop draws %v W, premise: %v W", got, c.drawW)
			}
			if got, want := r.Second().LevelW(), quantised(surplus-c.drawW, p); got != want {
				t.Errorf("with the first asked to stop and drawing %v W by itself the second was offered %v W, want %v W", c.drawW, got, want)
			}
		})
	}
}

// JRN-OVERRIDE-001.C3: import a one-off forced run causes, entered through
// the loop's request path, is attributed to the load and classed as intended,
// with the rest of its draw solar and none unintended, where surplus is a
// watt under the run's power (positive), equal to it (boundary) and a watt over
// it (near-miss, no import to class).
func TestImportOfAOneOffForcedRunIsIntendedAndAttributed(t *testing.T) {
	const w = runW
	for _, c := range []struct {
		name     string
		surplusW float64
	}{
		{"positive: surplus a watt under the run", w - 1},
		{"positive: no surplus", 0},
		{"boundary: surplus equal to the run", w},
		{"near-miss: surplus a watt over the run", w + 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, rs.Setup{})
			r.SetSurplus(c.surplusW)
			r.Run(every)
			if err := r.AskForced(w, 20*time.Minute); err != nil {
				t.Fatal(err)
			}
			r.Run(acctSettled)
			if r.DrawW() != w {
				t.Fatalf("the load draws %v W, premise: the run's %v W", r.DrawW(), w)
			}
			importW := max(0, w-c.surplusW)
			counted := 0
			for _, iv := range intervalsOf(r) {
				if iv.at() <= acctSettled {
					continue
				}
				h := iv.hours()
				d := func(f func(rs.Account) float64) float64 { return f(iv.To.Load) - f(iv.From.Load) }
				if got := d(func(a rs.Account) float64 { return a.Total.IntendedWh }); !near(got, importW*h, 1e-6) {
					t.Errorf("interval ending %v: %v Wh intended, want %v Wh", iv.at(), got, importW*h)
				}
				if got := d(func(a rs.Account) float64 { return a.Total.UnintendedWh }); got != 0 {
					t.Errorf("interval ending %v: %v Wh unintended, want none", iv.at(), got)
				}
				if got := d(func(a rs.Account) float64 { return a.Total.SolarWh }); !near(got, (w-importW)*h, 1e-6) {
					t.Errorf("interval ending %v: %v Wh solar, want %v Wh", iv.at(), got, (w-importW)*h)
				}
				if got := iv.attributedWh(); !near(got, importW*h, 1e-6) {
					t.Errorf("interval ending %v: %v Wh attributed, want the import %v Wh", iv.at(), got, importW*h)
				}
				counted++
			}
			if counted == 0 {
				t.Fatal("no interval was judged")
			}
		})
	}
}

// DEC-STOP-WITHOUT-END-HOLDS-UNTIL-WITHDRAWN, over the harness: a one-off request set for the load
// through the harness takes precedence over one of another kind entered through
// the loop's request path, so a forced run asked for is stopped by a stop
// request set over it.
func TestAStopRequestOverridesALoopEnteredForcedRun(t *testing.T) {
	r := rs.New(t, rs.Setup{})
	r.SetSurplus(0)
	r.Run(every)
	if err := r.AskForced(runW, 20*time.Minute); err != nil {
		t.Fatal(err)
	}
	r.Run(acctSettled)
	if r.DrawW() != runW {
		t.Fatalf("the load draws %v W, premise: the forced run's %v W", r.DrawW(), runW)
	}
	r.RequestStop()
	r.Run(acctSettled)
	if got := r.LevelW(); got != 0 {
		t.Errorf("the load is commanded %v W with a stop request set over the forced run, want it off", got)
	}
}
