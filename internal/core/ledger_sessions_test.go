package core_test

import (
	"encoding/json"
	"math"
	"testing"
	"time"
	_ "time/tzdata" // the daylight-saving days below need the zone database on every host

	"github.com/Resident-X/solcharge/internal/core"
	. "github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// sessionTick is one decision's accounting input for the single load "car".
type sessionTick struct {
	at        time.Duration
	gridW     float64
	drawW     float64
	available bool
	lost      bool
	always    bool
	importV   float64 // the site's import value in force, per kWh
	exportV   float64
	absence   time.Duration  // the configured session absence
	target    request.Target // the one-off target in force
}

func sessionAccount(prev core.Ledger, s sessionTick) core.Ledger {
	now := At(s.at)
	in := Fresh(now)
	in.Site.Grid = R(s.gridW, now)
	in.LoadDraw = R(s.drawW, now)
	in.Available = s.available
	if s.lost {
		in.LastReport = time.Time{}
	}
	cfg := Cfg
	cfg.Load.AlwaysAvailable = s.always
	cfg.Site.ImportValue, cfg.Site.ExportValue = s.importV, s.exportV
	cfg.SessionAbsence = s.absence
	in.OneOff = s.target
	ll := core.LedgerLoad{Name: "car", Cfg: cfg, In: in, Next: core.State{DrawW: s.drawW, DrawSeen: true}}
	return core.Account(prev, cfg.Site, in.Site, []core.LedgerLoad{ll}, time.Minute, time.UTC, now)
}

// sessionRun runs ticks 10 s apart from at for n ticks of the same input.
func sessionRun(l core.Ledger, at time.Duration, n int, s sessionTick) (core.Ledger, time.Duration) {
	for i := 0; i < n; i++ {
		s.at = at
		l = sessionAccount(l, s)
		at += 10 * time.Second
	}
	return l, at
}

// REQ-SESSION-RECORD-001.C1, DEF-SESSION: an ended session's record holds its
// energy in the three classes, which add up to its energy; the device ending
// and restarting its own transaction inside the session does not split it.
func TestSessionClassesAddUpAndTransactionsDoNotSplit(t *testing.T) {
	on := sessionTick{gridW: 1000, drawW: 3000, available: true}
	l, at := sessionRun(core.Ledger{}, 0, 31, on) // 5 min at 3 kW with 1 kW import
	idle := on
	idle.drawW, idle.gridW = 0, 0 // the device's transaction ends; the car stays plugged in
	l, at = sessionRun(l, at, 7, idle)
	l, at = sessionRun(l, at, 31, on) // a new transaction of the same session
	if len(l.Sessions) != 0 || len(l.Open) != 1 {
		t.Fatalf("a transaction restarting split the session: %d ended, %d open", len(l.Sessions), len(l.Open))
	}
	gone := on
	gone.available, gone.drawW, gone.gridW = false, 0, 0
	l, _ = sessionRun(l, at, 1, gone)
	if len(l.Sessions) != 1 || len(l.Open) != 0 {
		t.Fatalf("the car going ends the session: %d ended, %d open", len(l.Sessions), len(l.Open))
	}
	s := l.Sessions[0]
	car := l.Loads["car"].Total
	near(t, "session solar", s.Energy.SolarWh, car.SolarWh)
	near(t, "session intended", s.Energy.IntendedWh, car.IntendedWh)
	near(t, "session unintended", s.Energy.UnintendedWh, car.UnintendedWh)
	near(t, "classes add up to the energy", s.EnergyWh(), s.Energy.SolarWh+s.Energy.IntendedWh+s.Energy.UnintendedWh)
	near(t, "session energy is the load's", s.EnergyWh(), car.Sum())
	if s.EnergyWh() < 100 || s.Energy.SolarWh <= 0 || s.Energy.UnintendedWh <= 0 {
		t.Errorf("session record is empty of energy or a class: %+v", s)
	}
	if !s.Start.Equal(At(0)) || !s.End.Equal(At(at)) || s.Load != "car" {
		t.Errorf("session bounds %v..%v of %q", s.Start, s.End, s.Load)
	}
}

// REQ-SESSION-RECORD-001.C1: a load whose status is lost keeps its session
// open, and a load that is always available has no sessions.
func TestSessionStaysOpenWhileLostAndAlwaysAvailableHasNone(t *testing.T) {
	on := sessionTick{gridW: 0, drawW: 3000, available: true}
	l, at := sessionRun(core.Ledger{}, 0, 6, on)
	lost := on
	lost.lost, lost.available = true, false // a lost load's availability is not known
	l, at = sessionRun(l, at, 6, lost)
	if len(l.Open) != 1 || len(l.Sessions) != 0 {
		t.Fatalf("a lost load's session did not stay open: %d open, %d ended", len(l.Open), len(l.Sessions))
	}
	l, _ = sessionRun(l, at, 6, on)
	if len(l.Open) != 1 || len(l.Sessions) != 0 || !l.Open["car"].Start.Equal(At(0)) {
		t.Fatalf("the load's return split the session: %+v", l.Open)
	}

	always := on
	always.always = true
	a, at := sessionRun(core.Ledger{}, 0, 6, always)
	always.available = false
	a, _ = sessionRun(a, at, 2, always)
	if len(a.Open) != 0 || len(a.Sessions) != 0 {
		t.Errorf("an always-available load has sessions: %+v %+v", a.Open, a.Sessions)
	}
}

// restoredFrom is the ledger a restart resumes: written to the state file as
// JSON and restored with the given history length.
func restoredFrom(t *testing.T, l core.Ledger, max int) core.Ledger {
	t.Helper()
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	var saved core.Ledger
	if err := json.Unmarshal(b, &saved); err != nil {
		t.Fatal(err)
	}
	return core.Restore(saved, 5, max, []string{"car"})
}

// REQ-SESSION-RECORD-001.C1, REQ-RECORDS-PERSIST-001.C1: a session in
// progress and the ended ones survive a restart; the saved open session
// resumes when the load is available at the first decision after it, with its
// energy, and ends at the first decision that sees the load unavailable.
func TestSessionSurvivesRestart(t *testing.T) {
	on := sessionTick{gridW: 500, drawW: 3000, available: true}
	l, at := sessionRun(core.Ledger{}, 0, 13, on)
	gone := on
	gone.available = false
	l, at = sessionRun(l, at, 1, gone)
	l, at = sessionRun(l, at, 13, on) // a second session
	before := l.Open["car"]
	if before.EnergyWh() <= 0 || len(l.Sessions) != 1 {
		t.Fatalf("setup: open %+v, %d ended", before, len(l.Sessions))
	}

	// Resumes: available at the first decision after the restart.
	r := restoredFrom(t, l, 5)
	if len(r.Sessions) != 1 || r.Open["car"].EnergyWh() != before.EnergyWh() || !r.Open["car"].Start.Equal(before.Start) {
		t.Fatalf("the restart lost the session: %+v", r.Open)
	}
	resumed, at2 := sessionRun(r, at, 2, on)
	if len(resumed.Open) != 1 || !resumed.Open["car"].Start.Equal(before.Start) || len(resumed.Sessions) != 1 {
		t.Fatalf("the session did not resume: %+v, %d ended", resumed.Open, len(resumed.Sessions))
	}
	if resumed.Open["car"].EnergyWh() <= before.EnergyWh() {
		t.Errorf("the resumed session does not continue with its energy: %.3f then %.3f Wh", before.EnergyWh(), resumed.Open["car"].EnergyWh())
	}
	_ = at2

	// Ends: unavailable at the first decision after the restart.
	ended, _ := sessionRun(restoredFrom(t, l, 5), at, 1, gone)
	if len(ended.Open) != 0 || len(ended.Sessions) != 2 || near2(ended.Sessions[1].EnergyWh(), before.EnergyWh()) {
		t.Errorf("the saved session did not end at the first unavailable decision: %d open, %d ended", len(ended.Open), len(ended.Sessions))
	}
}

func near2(a, b float64) bool { return math.Abs(a-b) > tol }

// REQ-SESSION-RECORD-001.C1: a state file written before sessions existed
// reads back with none, and counting goes on.
func TestStateFileWithoutSessionsReadsBackEmpty(t *testing.T) {
	var saved core.Ledger
	if err := json.Unmarshal([]byte(`{"Loads":{"car":{}},"Meters":{}}`), &saved); err != nil {
		t.Fatal(err)
	}
	r := core.Restore(saved, 5, 5, []string{"car"})
	if len(r.Open) != 0 || len(r.Sessions) != 0 {
		t.Fatalf("an older file has sessions: %+v %+v", r.Open, r.Sessions)
	}
	l, _ := sessionRun(r, 0, 3, sessionTick{drawW: 3000, available: true})
	if len(l.Open) != 1 {
		t.Errorf("sessions do not start on a restored older file: %+v", l.Open)
	}
}

// REQ-SESSION-RECORD-001.C1: ended sessions are a bounded history of the
// configured length, the oldest dropped first, 20 where none is configured.
func TestSessionHistoryIsBoundedOldestDroppedFirst(t *testing.T) {
	for _, c := range []struct{ max, want int }{{3, 3}, {0, core.DefaultSessions}} {
		on := sessionTick{gridW: 0, drawW: 3000, available: true}
		off := on
		off.available = false
		l := core.Ledger{MaxSessions: c.max}
		at := time.Duration(0)
		for i := 0; i < 25; i++ {
			l, at = sessionRun(l, at, 3, on)
			l, at = sessionRun(l, at, 1, off)
		}
		if len(l.Sessions) != c.want {
			t.Fatalf("max %d: %d sessions kept, want %d", c.max, len(l.Sessions), c.want)
		}
		last := l.Sessions[len(l.Sessions)-1]
		if !last.End.Equal(At(at - 10*time.Second)) {
			t.Errorf("max %d: the newest session is not last: ends %v", c.max, last.End)
		}
		first := l.Sessions[0]
		if want := At(time.Duration(25-c.want) * 40 * time.Second); !first.Start.Equal(want) {
			t.Errorf("max %d: oldest kept starts %v, want %v: the oldest is not the one dropped", c.max, first.Start, want)
		}
	}
}

// REQ-COST-COMPONENTS-001.C1: cost is reported as intended import,
// unintended import and solar, each at its value, for today, in total and for
// each session.
func TestCostIsReportedInComponentsAtEveryScale(t *testing.T) {
	// 3.6 kW for one hour of 10 s ticks, 1.2 kW of it imported: 2.4 kWh solar
	// and 1.2 kWh unintended import (no demand entitles the load to grid).
	tk := sessionTick{gridW: 1200, drawW: 3600, available: true, importV: 0.30, exportV: 0.05}
	l, at := sessionRun(core.Ledger{}, 0, 360, tk)
	tk.available = false
	l, _ = sessionRun(l, at, 1, tk)
	want := core.Cost{UnintendedImport: 1.2 * 0.30, Solar: 2.4 * 0.05}
	got := func(what string, c core.Cost) {
		t.Helper()
		near(t, what+" intended cost", c.IntendedImport*1000, want.IntendedImport*1000)
		near(t, what+" unintended cost", c.UnintendedImport*1000, want.UnintendedImport*1000)
		near(t, what+" solar cost", c.Solar*1000, want.Solar*1000)
	}
	got("load today", l.Loads["car"].TodayCost)
	got("load total", l.Loads["car"].TotalCost)
	got("site today", l.Site.TodayCost)
	got("site total", l.Site.TotalCost)
	got("session", l.Sessions[0].Cost)
}

// REQ-COST-COMPONENTS-001.C2: a change of a configured value applies only to
// energy drawn after it; cost already accumulated is not revalued, and it
// survives a restart as saved.
func TestPastEnergyIsNotRevaluedWhenAValueChanges(t *testing.T) {
	a := sessionTick{gridW: 1200, drawW: 3600, available: true, importV: 0.30, exportV: 0.05}
	l, at := sessionRun(core.Ledger{}, 0, 181, a) // half an hour at the first values
	before := l.Loads["car"].TotalCost
	if before.Sum() <= 0 {
		t.Fatalf("no cost accumulated: %+v", before)
	}
	l = restoredFrom(t, l, 5) // the values change by editing the file and restarting
	b := a
	b.importV, b.exportV = 0.60, 0.10
	l, _ = sessionRun(l, at, 181, b)
	after := l.Loads["car"].TotalCost
	// The second half hour is priced at double the first: 3× in all.
	near(t, "intended cost", after.IntendedImport*1e6, 0)
	near(t, "unintended cost", after.UnintendedImport*1e6, before.UnintendedImport*3*1e6)
	near(t, "solar cost", after.Solar*1e6, before.Solar*3*1e6)
	s := l.Open["car"].Cost
	near(t, "session cost", s.Sum()*1e6, after.Sum()*1e6)
}

// REQ-COST-COMPONENTS-001.C2, REQ-UNOBSERVED-ENERGY-001.C1: energy attributed
// from the device meter while the load was unobserved is priced the same way,
// at the values in force when it is found.
func TestMeterFoundEnergyIsPriced(t *testing.T) {
	tick := func(prev core.Ledger, at time.Duration, meterWh float64) core.Ledger {
		now := At(at)
		in := Fresh(now)
		in.LoadDraw = R(0, now)
		cfg := Cfg
		cfg.Site.ImportValue, cfg.Site.ExportValue = 0.40, 0.10
		ll := core.LedgerLoad{Name: "car", Cfg: cfg, In: in, Next: core.State{DrawSeen: true}, Energy: R(meterWh, now)}
		return core.Account(prev, cfg.Site, site.Inputs{Grid: R(0, now)}, []core.LedgerLoad{ll}, time.Minute, time.UTC, now)
	}
	l := tick(core.Ledger{}, 0, 1000)
	l = tick(l, 10*time.Second, 1000)
	l = restoredFrom(t, l, 5)
	l = tick(l, time.Hour, 3000)                // the first decision after the restart: 2 kWh were drawn while it was down
	l = tick(l, time.Hour+10*time.Second, 3000) // the gap is settled from the meter
	car := l.Loads["car"]
	near(t, "found energy", car.Total.UnintendedWh, 2000)
	near(t, "found energy cost", car.TotalCost.UnintendedImport*1000, 2*0.40*1000)
	near(t, "found energy cost is import, never solar", car.TotalCost.Solar, 0)
	near(t, "site cost", l.Site.TotalCost.Sum()*1000, car.TotalCost.Sum()*1000)
}

// REQ-LOCAL-TIME-001.C2, REQ-COST-COMPONENTS-001.C1: on a day with a
// daylight-saving change the daily total covers exactly local midnight to
// local midnight, 23 or 25 hours, including an interval that straddles
// midnight and a session that crosses it, which is one record.
func TestDailyTotalCoversExactlyOneLocalDayAcrossClockChanges(t *testing.T) {
	zone, err := time.LoadLocation("Australia/Sydney")
	if err != nil {
		t.Skipf("no zone database: %v", err)
	}
	for _, c := range []struct {
		name  string
		day   time.Time // local midnight starting the day under test
		hours float64
	}{
		{"shortened by the change (clocks forward)", time.Date(2026, 10, 4, 0, 0, 0, 0, zone), 23},
		{"lengthened by the change (clocks back)", time.Date(2026, 4, 5, 0, 0, 0, 0, zone), 25},
	} {
		t.Run(c.name, func(t *testing.T) {
			next := time.Date(c.day.Year(), c.day.Month(), c.day.Day()+1, 0, 0, 0, 0, zone)
			if got := next.Sub(c.day).Hours(); got != c.hours {
				t.Fatalf("the day under test lasts %.0f h, want %.0f: the zone has no change here", got, c.hours)
			}
			const w = 3600.0 // drawn from solar throughout: 1 Wh per second
			account := func(prev core.Ledger, now time.Time) core.Ledger {
				cfg := Cfg
				cfg.Site.ImportValue, cfg.Site.ExportValue = 0.30, 0.10
				in := Fresh(now)
				in.Site.Grid = R(-5000, now)
				in.LoadDraw = R(w, now)
				ll := core.LedgerLoad{Name: "car", Cfg: cfg, In: in, Next: core.State{DrawW: w, DrawSeen: true}}
				return core.Account(prev, cfg.Site, in.Site, []core.LedgerLoad{ll}, time.Hour, zone, now)
			}
			// Ticks every 7 minutes from the evening before, so one interval
			// straddles midnight, then through the whole day.
			now := c.day.Add(-95 * time.Minute)
			l := account(core.Ledger{}, now)
			var straddled bool
			for now.Add(7 * time.Minute).Before(next.Add(-time.Second)) {
				prev := now
				now = now.Add(7 * time.Minute)
				l = account(l, now)
				if prev.Before(c.day) && !now.Before(c.day) {
					straddled = true
					// The share of the straddling interval after midnight is today's.
					near(t, "the straddling interval's today share", l.Loads["car"].Today.SolarWh, w*now.Sub(c.day).Hours())
					if open := l.Open["car"]; open.EnergyWh() < l.Loads["car"].Today.Sum() {
						t.Errorf("the session record is split at midnight: %.3f Wh against %.3f today", open.EnergyWh(), l.Loads["car"].Today.Sum())
					}
				}
			}
			if !straddled {
				t.Fatal("no interval straddled midnight")
			}
			l = account(l, next.Add(-time.Second))
			car := l.Loads["car"]
			near(t, "today's energy", car.Today.SolarWh, w*(next.Add(-time.Second).Sub(c.day)).Hours())
			if math.Abs(car.Today.SolarWh-w*(c.hours-1.0/3600)) > tol {
				t.Errorf("today's total %.3f Wh does not cover the whole %v h local day", car.Today.SolarWh, c.hours)
			}
			near(t, "today's solar cost", car.TodayCost.Solar*1e6, car.Today.SolarWh/1000*0.10*1e6)
			if car.Total.SolarWh <= car.Today.SolarWh {
				t.Errorf("the total %.1f does not include the evening before today's %.1f", car.Total.SolarWh, car.Today.SolarWh)
			}
			if len(l.Open) != 1 || len(l.Sessions) != 0 || l.Open["car"].EnergyWh() < car.Total.Sum()-w*0.01 {
				t.Errorf("a session that crosses midnight is not one record: %d open, %d ended", len(l.Open), len(l.Sessions))
			}
			l = account(l, next.Add(time.Second)) // the next local day starts afresh
			near(t, "the next day starts at midnight", l.Loads["car"].Today.SolarWh, w*1.0/3600)
		})
	}
}

// REQ-SESSION-RECORD-001.C1: a saved open
// session of a load no longer configured, or now always available, is dropped
// at the restart or its first decision, while one of a configured available load still resumes.
func TestRestoreDropsOpenSessionsOfLoadsWithNone(t *testing.T) {
	saved := core.Ledger{Open: map[string]core.Session{
		"car":     {Load: "car", Start: time.Unix(100, 0)},
		"removed": {Load: "removed", Start: time.Unix(100, 0)},
		"always":  {Load: "always", Start: time.Unix(100, 0)},
	}}
	r := core.Restore(saved, 5, 5, []string{"car", "always"})
	if _, ok := r.Open["removed"]; ok || len(r.Open) != 2 {
		t.Fatalf("restored open sessions %v, want car's and always's only", r.Open)
	}
	// "always" is now declared always available: its first decision drops the session.
	cfg := Cfg
	cfg.Load.AlwaysAvailable = true
	ll := core.LedgerLoad{Name: "always", Cfg: cfg, In: core.Inputs{}, Next: core.State{}}
	r = core.Account(r, cfg.Site, site.Inputs{}, []core.LedgerLoad{ll}, time.Minute, time.UTC, time.Unix(1000, 0))
	if _, ok := r.Open["always"]; ok {
		t.Fatalf("an always-available load kept its saved session: %v", r.Open)
	}
	l, _ := sessionRun(r, 0, 2, sessionTick{drawW: 3000, available: true})
	if !l.Open["car"].Start.Equal(time.Unix(100, 0)) {
		t.Errorf("the configured load's session did not resume: %+v", l.Open["car"])
	}
}

// REQ-COST-COMPONENTS-001.C1: with two loads whose guaranteed draws surplus
// does not wholly cover, the intended-import cost is non-zero and priced at
// the import value at every scale (each load today and in total, the site
// today and in total, and each load's session); where surplus covers the
// guaranteed draws exactly or more it is zero, and one watt short of that it
// is a non-zero cost of that watt.
func TestIntendedImportCostIsReportedAtEveryScale(t *testing.T) {
	const importV, exportV = 0.30, 0.05
	const carW, hwW = 2000.0, 1000.0 // the guaranteed draws, the car ranked first
	for _, c := range []struct {
		name  string
		gridW float64 // import at the grid; surplus is the guaranteed draws less this
	}{
		{"surplus covers part", 1500},
		{"surplus short by a watt", 1},
		{"surplus just covers", 0},
		{"surplus more than covers", -500},
	} {
		t.Run(c.name, func(t *testing.T) {
			surplus := carW + hwW - c.gridW
			carCovered := math.Min(carW, math.Max(surplus, 0))
			hwCovered := math.Min(hwW, math.Max(surplus-carCovered, 0))
			// Over one hour of 10 s intervals, in kWh.
			wantCar := (carW - carCovered) / 1000 * importV
			wantHW := (hwW - hwCovered) / 1000 * importV
			car := leg{name: "car", drawW: carW, forcedW: carW, rank: 0}
			hw := leg{name: "hw", drawW: hwW, allowanceW: hwW, rank: 1}
			tick := func(prev core.Ledger, at time.Duration, carAvailable bool) core.Ledger {
				now := At(at)
				sc, si, ls := tickOf(now, c.gridW, 0, false, car, hw)
				sc.ImportValue, sc.ExportValue = importV, exportV
				for i := range ls {
					ls[i].Cfg.Site = sc
				}
				ls[0].In.Available = carAvailable
				return core.Account(prev, sc, si, ls, time.Minute, time.UTC, now)
			}
			l := core.Ledger{}
			for i := 0; i < 360; i++ {
				l = tick(l, time.Duration(i)*10*time.Second, true)
			}
			l = tick(l, 360*10*time.Second, false) // the car goes: its session ends
			if len(l.Sessions) != 1 {
				t.Fatalf("%d sessions ended, want the car's", len(l.Sessions))
			}
			check := func(what string, got, want float64) {
				t.Helper()
				near(t, what+" intended cost", got*1e6, want*1e6)
				if want > 0 && !(got > 0) {
					t.Errorf("%s intended cost is %v, want a non-zero cost", what, got)
				}
			}
			check("car today", l.Loads["car"].TodayCost.IntendedImport, wantCar)
			check("car total", l.Loads["car"].TotalCost.IntendedImport, wantCar)
			check("hw today", l.Loads["hw"].TodayCost.IntendedImport, wantHW)
			check("hw total", l.Loads["hw"].TotalCost.IntendedImport, wantHW)
			check("site today", l.Site.TodayCost.IntendedImport, wantCar+wantHW)
			check("site total", l.Site.TotalCost.IntendedImport, wantCar+wantHW)
			check("session", l.Sessions[0].Cost.IntendedImport, wantCar)
		})
	}
}

// REQ-ONE-OFF-LIFETIME-001.C1: a
// session ends only once the load has been unavailable for the configured
// absence: a shorter absence keeps the one session and its energy across the
// device's transactions, exactly the absence ends it, and it ends at the
// moment the load was first seen unavailable.
func TestSessionEndsOnlyAfterTheConfiguredAbsence(t *testing.T) {
	const absence = 30 * time.Second
	for _, c := range []struct {
		name  string
		gone  int // ticks, 10 s apart, the load is unavailable for
		ended bool
	}{
		{"near-miss: one step short", 3, false},
		{"boundary: exactly the absence", 4, true},
		{"positive: one step over", 5, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			on := sessionTick{gridW: 0, drawW: 3000, available: true, absence: absence}
			l, at := sessionRun(core.Ledger{}, 0, 6, on)
			gone := on
			gone.available, gone.drawW = false, 0
			firstGone := at
			l, at = sessionRun(l, at, c.gone, gone)
			if got := len(l.Sessions) == 1; got != c.ended {
				t.Fatalf("unavailable for %d steps: ended %v, want %v", c.gone, got, c.ended)
			}
			if !c.ended {
				s := l.Open["car"]
				if !s.Start.Equal(At(0)) || s.AbsentSince.IsZero() {
					t.Fatalf("open session %+v", s)
				}
				l, _ = sessionRun(l, at, 6, on) // back: the same session goes on
				if len(l.Sessions) != 0 || !l.Open["car"].Start.Equal(At(0)) || !l.Open["car"].AbsentSince.IsZero() {
					t.Errorf("a brief absence split or marked the session: %d ended, %+v", len(l.Sessions), l.Open["car"])
				}
				if wh := l.Open["car"].EnergyWh(); wh < 3000*11.0/360-1 {
					t.Errorf("energy across the absence %v Wh: it counts the whole session", wh)
				}
				return
			}
			if s := l.Sessions[0]; !s.End.Equal(At(firstGone)) || !s.Start.Equal(At(0)) {
				t.Errorf("session %v..%v, want it ended when the load was first seen unavailable, %v", s.Start, s.End, At(firstGone))
			}
			if len(l.Open) != 0 {
				t.Errorf("an ended session is still open: %+v", l.Open)
			}
		})
	}
}

// REQ-SESSION-RECORD-001.C2: the
// session record states the target set for the session, whether it was
// reached and when: not reached while the energy is just under it, reached at
// the decision the energy first covers it, exactly covering included.
func TestSessionRecordStatesTheTargetOutcome(t *testing.T) {
	on := sessionTick{gridW: 0, drawW: 3600, available: true} // 10 Wh a tick
	l, at := sessionRun(core.Ledger{}, 0, 4, on)
	e := l.Open["car"].EnergyWh()
	if e < 29 || e > 31 {
		t.Fatalf("setup: %v Wh", e)
	}
	words := request.Target{Wh: e + 0.01, Text: "a one-off target of 0.03 kWh"}
	on.target = words
	l, at = sessionRun(l, at, 1, sessionTick{gridW: 0, drawW: 0, available: true, target: words}) // no energy this tick
	if tg := l.Open["car"].Target; tg == nil || tg.Wh != words.Wh || tg.Text != words.Text || tg.Reached || !tg.ReachedAt.IsZero() {
		t.Fatalf("just under: %+v, want the target stated and not reached", tg)
	}
	// Exactly covering: the target is the session's energy.
	exact := request.Target{Wh: l.Open["car"].EnergyWh(), Text: words.Text}
	l, at = sessionRun(l, at, 1, sessionTick{drawW: 0, available: true, target: exact})
	tg := l.Open["car"].Target
	if tg == nil || !tg.Reached || !tg.ReachedAt.Equal(At(at-10*time.Second)) {
		t.Fatalf("exactly covering: %+v at %v, want reached at that decision", tg, At(at-10*time.Second))
	}
	reachedAt := tg.ReachedAt
	// Reached stays reached, and more energy does not move when.
	l, at = sessionRun(l, at, 3, sessionTick{drawW: 3600, available: true, target: exact})
	if tg := l.Open["car"].Target; !tg.Reached || !tg.ReachedAt.Equal(reachedAt) {
		t.Errorf("later: %+v", tg)
	}
	// The ended session keeps the outcome.
	l, _ = sessionRun(l, at, 1, sessionTick{available: false})
	if len(l.Sessions) != 1 || l.Sessions[0].Target == nil || !l.Sessions[0].Target.Reached ||
		!l.Sessions[0].Target.ReachedAt.Equal(reachedAt) {
		t.Fatalf("ended: %+v", l.Sessions)
	}
	plainWords(t, "the session's target", l.Sessions[0].Target.Text)
}

// REQ-SESSION-RECORD-001.C2: a session with no target states none; a later
// request replaces the target and starts its outcome again; a target that
// lapses before the session ends is still the one set for it.
func TestSessionRecordTargetReplacedAndAbsent(t *testing.T) {
	on := sessionTick{drawW: 3600, available: true}
	l, at := sessionRun(core.Ledger{}, 0, 3, on)
	if l.Open["car"].Target != nil {
		t.Fatalf("no target set: %+v", l.Open["car"].Target)
	}
	first := request.Target{Wh: 1, Text: "a one-off target of 0.00 kWh"}
	on.target = first
	l, at = sessionRun(l, at, 1, on)
	if !l.Open["car"].Target.Reached {
		t.Fatalf("setup: %+v", l.Open["car"].Target)
	}
	later := request.Target{Wh: 50000, Text: "a one-off target of 50.00 kWh"}
	on.target = later
	l, at = sessionRun(l, at, 1, on)
	if tg := l.Open["car"].Target; tg.Wh != 50000 || tg.Reached {
		t.Errorf("a later target starts again: %+v", tg)
	}
	on.target = request.Target{} // it lapsed
	l, _ = sessionRun(l, at, 1, on)
	if tg := l.Open["car"].Target; tg == nil || tg.Wh != 50000 || tg.Reached {
		t.Errorf("the lapsed target stays as the one set for the session: %+v", tg)
	}
}

// REQ-SESSION-RECORD-001.C2: setting an identical target again after it was
// reached leaves the outcome reached, at the decision the energy first covered
// it; the record follows the target's value, not the act of setting it.
func TestSessionRecordIdenticalTargetSetAgainStaysReached(t *testing.T) {
	on := sessionTick{drawW: 3600, available: true, target: request.Target{Wh: 1, Text: "a one-off target of 0.00 kWh"}}
	l, at := sessionRun(core.Ledger{}, 0, 3, on)
	tg := l.Open["car"].Target
	if tg == nil || !tg.Reached {
		t.Fatalf("setup: %+v", tg)
	}
	reachedAt := tg.ReachedAt
	l, at = sessionRun(l, at, 1, sessionTick{available: true}) // the target lapsed
	l, _ = sessionRun(l, at, 2, on)                             // the same target set again
	if tg := l.Open["car"].Target; tg == nil || !tg.Reached || !tg.ReachedAt.Equal(reachedAt) {
		t.Errorf("an identical target set again: %+v, want reached at %v", tg, reachedAt)
	}
}

// REQ-SESSION-RECORD-001.C2: the record survives the state file, and a
// record written before targets existed reads as no target.
func TestSessionRecordTargetSurvivesTheStateFileAndOldRecordsReadAsNone(t *testing.T) {
	on := sessionTick{drawW: 3600, available: true, target: request.Target{Wh: 5, Text: "a one-off target of 0.01 kWh"}}
	l, at := sessionRun(core.Ledger{}, 0, 3, on)
	l, _ = sessionRun(l, at, 1, sessionTick{available: false})
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	var back core.Ledger
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if got, want := back.Sessions[0].Target, l.Sessions[0].Target; got == nil || *got != *want || !got.Reached {
		t.Errorf("after a restart %+v, want %+v", got, want)
	}
	old := `{"Sessions":[{"Load":"car","Start":"2026-12-11T12:00:00Z","End":"2026-12-11T12:30:00Z","Energy":{"SolarWh":10},"Cost":{}}]}`
	var prev core.Ledger
	if err := json.Unmarshal([]byte(old), &prev); err != nil {
		t.Fatal(err)
	}
	if len(prev.Sessions) != 1 || prev.Sessions[0].Target != nil || prev.Sessions[0].EnergyWh() != 10 {
		t.Errorf("an older record: %+v, want it read with no target", prev.Sessions)
	}
}

// REQ-CHARGE-LEVEL-TARGET-001.C1: a
// charge-level target counts by delivered energy converted at the load's
// configured capacity and efficiency: just under the needed energy is not
// reached, exactly covering and just over are.
func TestChargeLevelTargetCountsByDeliveredEnergy(t *testing.T) {
	conv := request.Conversion{CapacityWh: 40, Efficiency: 0.5}
	wh, err := request.Level{Start: 0, Goal: 50}.NeededWh(conv) // 20 Wh drawn to add 10 Wh of charge
	if err != nil || wh != 40 {
		t.Fatalf("the energy to deliver: %v, %v", wh, err)
	}
	for _, c := range []struct {
		name    string
		after   int // ticks of 10 Wh
		reached bool
	}{{"just under", 3, false}, {"exactly covering", 4, true}, {"just over", 5, true}} {
		on := sessionTick{drawW: 3600, available: true, target: request.Target{Wh: wh, Text: "a one-off target of 50 % from 0 %"}}
		l, at := sessionRun(core.Ledger{}, 0, c.after+1, on) // the first decision opens the session
		_ = at
		tg := l.Open["car"].Target
		if tg == nil || tg.Reached != c.reached {
			t.Errorf("%s: %+v after %v Wh, want reached %v", c.name, tg, l.Open["car"].EnergyWh(), c.reached)
		}
	}
}
