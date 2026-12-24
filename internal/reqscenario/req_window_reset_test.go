package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// londonMidnight is local midnight of the day in Europe/London.
func londonMidnight(t *testing.T, y int, m time.Month, d int) time.Time {
	t.Helper()
	loc, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Skip("no zone database")
	}
	return time.Date(y, m, d, 0, 0, 0, 0, loc)
}

// runAt advances the rig to the instant at.
func runAt(r *rs.Rig, at time.Time) { r.Run(at.Sub(r.Epoch()) - r.Elapsed()) }

// dailySetup is a load with an energy register on a London site.
func dailySetup(start time.Time) rs.Setup {
	return rs.Setup{Zone: "Europe/London", Start: start, MeterEvery: 30 * time.Second, Load: rs.LoadModel{EnergyMeter: true}}
}

// REQ-WINDOW-ENERGY-001.C2, PER-OWNER-001.C2: a daily deadline demand over an
// all-day window is met on two days with no request made. Day one is met from
// surplus and day two, with surplus too little to meet it, only by drawing from
// the grid for its deadline. Once met the load stays off, surplus to spare,
// until local midnight and draws again after it.
func TestADailyDemandStartsAfreshAtEachLocalMidnight(t *testing.T) {
	t.Parallel()
	day1 := londonMidnight(t, 2027, time.June, 10)
	day2, day3 := day1.AddDate(0, 0, 1), day1.AddDate(0, 0, 2)
	setup := dailySetup(day1)
	setup.StandingDemands = []rs.Window{{Days: allDaysList, From: "00:00", Until: "00:00", TargetKWh: 3, Deadline: "20:00"}}
	r := rs.New(t, setup)
	p := r.Params()
	rich := p.MaxW + p.ExportMarginW + p.HysteresisW

	r.SetSurplus(rich)
	runAt(r, day1.Add(12*time.Hour))
	if r.LevelW() != 0 {
		t.Fatalf("day one at noon: the load is at %v W, want its 3 kWh met from surplus and off", r.LevelW())
	}
	for _, at := range []time.Time{day1.Add(20 * time.Hour), day2.Add(-30 * time.Second)} {
		runAt(r, at)
		if r.LevelW() != 0 {
			t.Errorf("%v, met: the load is at %v W with surplus to spare, want it off until midnight", at, r.LevelW())
		}
	}
	runAt(r, day2.Add(10*time.Minute))
	if r.LevelW() == 0 {
		t.Errorf("day two after midnight: the load is off (%s), want it drawing again", r.Reason())
	}

	// Day two: the surplus stops before the target is met and returns no more.
	r.SetSurplus(0)
	runAt(r, day2.Add(12*time.Hour))
	if r.LevelW() != 0 {
		t.Fatalf("day two at noon with no surplus: the load is at %v W, want it off before its latest start", r.LevelW())
	}
	delivered := r.Progress().DeliveredWh
	if !(delivered < 3000) {
		t.Fatalf("day two: %v Wh delivered from surplus, want too little to meet the 3 kWh", delivered)
	}
	at := day2.Add(12 * time.Hour)
	for r.LevelW() == 0 && at.Before(day2.Add(20*time.Hour)) {
		at = at.Add(time.Minute)
		runAt(r, at)
	}
	if r.LevelW() == 0 {
		t.Fatalf("day two: the load never drew for its 20:00 deadline with no surplus")
	}
	runAt(r, day2.Add(20*time.Hour))
	if r.LevelW() != 0 {
		t.Errorf("day two at the deadline: the load is at %v W, want it met and off", r.LevelW())
	}
	r.SetSurplus(rich)
	runAt(r, day3.Add(-30*time.Second))
	if r.LevelW() != 0 {
		t.Errorf("day two, met: the load is at %v W just before midnight, want it off", r.LevelW())
	}
	runAt(r, day3.Add(10*time.Minute))
	if r.LevelW() == 0 {
		t.Errorf("day three after midnight: the load is off (%s), want it drawing again", r.Reason())
	}
	out := r.Outcomes()
	if len(out) < 2 || !out[0].Met || !out[1].Met {
		t.Errorf("deadline records %+v, want both days met", out)
	}
}

// REQ-WINDOW-ENERGY-001.C2: an unmet daily demand shows its delivered energy at
// the last decision before local midnight and zero at midnight.
func TestAnUnmetDailyDemandsProgressStartsAtZeroAtMidnight(t *testing.T) {
	t.Parallel()
	day1 := londonMidnight(t, 2027, time.June, 10)
	day2 := day1.AddDate(0, 0, 1)
	setup := dailySetup(day1)
	setup.StandingDemands = []rs.Window{{Days: allDaysList, From: "00:00", Until: "00:00", TargetKWh: 100, Deadline: "20:00"}}
	setup.LoadHardLimitA = "10" // too little to draw 100 kWh in a day
	r := rs.New(t, setup)
	r.SetSurplus(0)
	runAt(r, day2.Add(-30*time.Second))
	before := r.Progress()
	if !before.HasTarget || before.DeliveredWh < 1000 {
		t.Fatalf("just before midnight: progress %+v, want the day's energy shown", before)
	}
	runAt(r, day2)
	after := r.Progress()
	if !after.At.Equal(day2) || !after.HasTarget || after.DeliveredWh != 0 {
		t.Errorf("at midnight: progress %+v (decided %v), want the next day's demand at zero", after, after.At)
	}
}

// drawsFor checks a run that began at from is commanded up to the instant
// that completes wantFor of drawing and off soon after it.
func drawsFor(t *testing.T, r *rs.Rig, from time.Time, wantFor time.Duration, what string) {
	t.Helper()
	runAt(r, from.Add(wantFor-3*time.Minute))
	if r.LevelW() == 0 {
		t.Errorf("%s: the load is off %v into its draw, want it drawing for %v", what, wantFor-3*time.Minute, wantFor)
	}
	runAt(r, from.Add(wantFor+3*time.Minute))
	if r.LevelW() != 0 {
		t.Errorf("%s: the load is at %v W after %v of drawing, want its energy bound met and off", what, r.LevelW(), wantFor+3*time.Minute)
	}
}

// REQ-WINDOW-ENERGY-001.C2: a daily scheduled forced run bounded by energy
// stays off once met until its next occurrence and runs again there. An unmet
// one draws its whole bound again in the next occurrence, not the bound less
// the earlier draw, while within one occurrence the earlier draw still counts
// and only the remainder is drawn. Delivered energy is not served for a run, so
// it is judged on the commands: 6 kWh at 3 kW is two hours of drawing.
func TestAScheduledRunsEnergyBoundStartsAfreshAtEachOccurrence(t *testing.T) {
	t.Parallel()
	day1 := londonMidnight(t, 2027, time.June, 10)
	day2 := day1.AddDate(0, 0, 1)
	run := rs.Window{Days: allDaysList, From: "10:00", Until: "14:00", PowerW: 3000, EnergyKWh: 6}
	open1, open2 := day1.Add(10*time.Hour), day2.Add(10*time.Hour)
	rig := func(t *testing.T) (*rs.Rig, time.Duration) {
		setup := dailySetup(day1)
		setup.ScheduledRuns = []rs.Window{run}
		r := rs.New(t, setup)
		r.SetSurplus(0)
		return r, 0
	}
	// whole is how long 6 kWh takes at the level the run is commanded at.
	whole := func(r *rs.Rig) time.Duration {
		return time.Duration(6000 / r.LevelW() * float64(time.Hour))
	}
	t.Run("met", func(t *testing.T) {
		r, _ := rig(t)
		runAt(r, open1.Add(5*time.Minute))
		full := whole(r)
		drawsFor(t, r, open1, full, "day one")
		for _, at := range []time.Time{day1.Add(14*time.Hour - 30*time.Second), open2.Add(-30 * time.Second)} {
			runAt(r, at)
			if r.LevelW() != 0 {
				t.Errorf("%v: a met run is at %v W, want it off until its next occurrence", at, r.LevelW())
			}
		}
		drawsFor(t, r, open2, full, "day two")
	})
	t.Run("unmet, the next occurrence draws the whole bound", func(t *testing.T) {
		r, _ := rig(t)
		runAt(r, open1.Add(5*time.Minute))
		full := whole(r)
		runAt(r, open1.Add(full/3))
		r.Plug(false)
		runAt(r, day2.Add(9*time.Hour))
		r.Plug(true)
		drawsFor(t, r, open2, full, "the occurrence after an unmet one")
	})
	t.Run("within one occurrence only the remainder is drawn", func(t *testing.T) {
		r, _ := rig(t)
		runAt(r, open1.Add(5*time.Minute))
		full := whole(r)
		runAt(r, open1.Add(full/3))
		r.Plug(false)
		back := open1.Add(full / 2)
		runAt(r, back)
		r.Plug(true)
		drawsFor(t, r, back, full-full/3, "the rest of the occurrence")
	})
}

// REQ-DEMAND-WINDOWS-001.C2: a window that ends while another demand of the
// same load stays live drops the load to the level that demand allows, at its
// end and not before, and within the device's protections: an on/off load
// inside its minimum on time runs on until that time ends.
func TestAWindowEndingBesideALiveDemandFallsBackToIt(t *testing.T) {
	t.Parallel()
	day := time.Date(2027, time.June, 10, 0, 0, 0, 0, time.UTC)
	end := day.Add(11 * time.Hour)
	t.Run("continuous", func(t *testing.T) {
		r := rs.New(t, rs.Setup{Start: day, StandingDemands: []rs.Window{
			{Days: allDaysList, From: "10:00", Until: "11:00", PowerW: 3000},
			{Days: allDaysList, From: "00:00", Until: "00:00", PowerW: 1610},
		}})
		step := r.Params().StepW
		r.SetSurplus(0)
		at := func(when time.Time, want float64, what string) {
			t.Helper()
			runAt(r, when)
			if got := r.LevelW(); got < want || got >= want+step {
				t.Errorf("%s: the load is at %v W, want %v W", what, got, want)
			}
		}
		at(end.Add(-10*time.Second), 3000, "just before the window's end")
		at(end, 1610, "at the window's end")
		at(end.Add(10*time.Minute), 1610, "after the window's end")
	})
	t.Run("on/off within its minimum on time", func(t *testing.T) {
		r := rs.New(t, rs.Setup{Start: day, OnOff: true, Protections: map[string]string{"min_on": "30m"}, StandingDemands: []rs.Window{
			{Days: allDaysList, From: "10:00", Until: "10:10", PowerW: 2000},
			{Days: allDaysList, From: "00:00", Until: "00:00"},
		}})
		r.SetSurplus(0)
		for _, c := range []struct {
			at   time.Duration
			on   bool
			what string
		}{
			{10*time.Hour + 5*time.Minute, true, "inside the window"},
			{10*time.Hour + 11*time.Minute, true, "past the window, inside the minimum on time"},
			{10*time.Hour + 30*time.Minute - 10*time.Second, true, "just before the minimum on time ends"},
			{10*time.Hour + 30*time.Minute + 30*time.Second, false, "once the minimum on time has ended"},
		} {
			runAt(r, day.Add(c.at))
			if on := r.LevelW() > 0; on != c.on {
				t.Errorf("%s: on is %v, want %v (%s)", c.what, on, c.on, r.Reason())
			}
		}
	})
}

// REQ-LOCAL-TIME-001.C2: the daily total of the clocks-back day covers exactly
// local midnight to local midnight. The load runs in four two-minute pulses of
// different power: just before and just after the midnight that opens the day,
// and just before and just after the midnight that closes it, 25 hours later.
// The pulses inside are in the day's total and the ones outside are not; the
// day's total at its end is what it showed 30 seconds earlier and that
// interval's draw.
func TestTheClocksBackDaysTotalCoversLocalMidnightToLocalMidnight(t *testing.T) {
	t.Parallel()
	open := londonMidnight(t, 2027, time.October, 31)
	closes := londonMidnight(t, 2027, time.November, 1)
	if closes.Sub(open) != 25*time.Hour {
		t.Fatalf("the day is %v long, want the clocks to go back", closes.Sub(open))
	}
	setup := dailySetup(open.Add(-30 * time.Minute))
	setup.ScheduledRuns = []rs.Window{
		{Days: []string{"sat"}, From: "23:58", Until: "00:00", PowerW: 1610},
		{Days: []string{"sun"}, From: "00:00", Until: "00:02", PowerW: 2300},
		{Days: []string{"sun"}, From: "23:58", Until: "00:00", PowerW: 2990},
		{Days: []string{"mon"}, From: "00:00", Until: "00:02", PowerW: 3680},
	}
	r := rs.New(t, setup)
	r.SetSurplus(0)
	// pulse is the energy of a two-minute run at w.
	pulse := func(w float64) float64 { return w / 30 }
	// within checks a total against the energy the pulses in it drew.
	within := func(got, want float64, what string) {
		t.Helper()
		if got < want-0.5 || got > want+0.5 {
			t.Errorf("%s: %v Wh, want %v Wh", what, got, want)
		}
	}
	runAt(r, open)
	within(r.Accounts().Load.Total.Sum(), pulse(1610), "the run just before the day opened")
	within(r.Accounts().Load.Today.Sum(), 0, "the day's total as it opens")
	runAt(r, closes.Add(-30*time.Second))
	within(r.Accounts().Load.Today.Sum(), pulse(2300)+pulse(2990)-2990.0/120, "the day's total 30 seconds before it closes")
	runAt(r, closes)
	within(r.Accounts().Load.Total.Sum(), pulse(1610)+pulse(2300)+pulse(2990), "everything drawn as the day closes")
	within(r.Accounts().Load.Today.Sum(), 0, "the next day's total as it opens")
	runAt(r, closes.Add(10*time.Minute))
	a := r.Accounts().Load
	within(a.Today.Sum(), pulse(3680), "the next day's total, the run just after the close")
	within(a.Total.Sum()-a.Today.Sum(), pulse(1610)+pulse(2300)+pulse(2990), "everything but the next day")
}
