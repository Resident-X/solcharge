package demand_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/calendar"
	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/demand"
)

var sydney = func() *time.Location {
	l, err := time.LoadLocation("Australia/Sydney")
	if err != nil {
		panic(err)
	}
	return l
}()

func at(y int, mo time.Month, d, h, mi, s int) time.Time {
	return time.Date(y, mo, d, h, mi, s, 0, sydney)
}

func sched(from, until string, days ...time.Weekday) calendar.Weekly {
	f, _ := demand.ParseClock(from)
	u, _ := demand.ParseClock(until)
	return calendar.Weekly{Days: days, Window: calendar.Window{Start: f, End: u}}
}

func solar(name string, rank int, s calendar.Weekly) demand.Entry {
	return demand.Entry{Name: name, Kind: demand.KindDemand, Rank: rank, Schedule: s}
}

func run(name string, rank int, s calendar.Weekly, w float64) demand.Entry {
	return demand.Entry{Name: name, Kind: demand.KindRun, Rank: rank, Schedule: s, PowerW: w}
}

// governing is the entry that governs at t.
func governing(entries []demand.Entry, t time.Time) string {
	return demand.Resolve(sydney, entries, nil, t).Entry
}

// REQ-DEMAND-WINDOWS-001.C1: a demand is
// active exactly within each window its schedule states, with the start
// included and the end not, a window past midnight belonging to the day it
// starts on, one spanning a whole day, one limited to listed days; the
// predecessor's schedule cases, the first listed rule ranked highest.
func TestWindowsMatchThePredecessorsSchedules(t *testing.T) {
	night := run("night", 1, sched("22:00", "06:00", time.Friday), 3000)
	day := solar("day", 2, sched("10:00", "15:00", time.Monday, time.Tuesday))
	full := solar("full", 3, sched("07:00", "07:00", time.Wednesday))
	entries := []demand.Entry{night, day, full}
	cases := []struct {
		name string
		t    time.Time
		want string
	}{
		{"fri one minute before the start", at(2026, 12, 4, 21, 59, 59), ""},
		{"fri at the start", at(2026, 12, 4, 22, 0, 0), "night"},
		{"fri late", at(2026, 12, 4, 23, 30, 0), "night"},
		{"sat after midnight, still fri's", at(2026, 12, 5, 0, 0, 0), "night"},
		{"sat one second before the end", at(2026, 12, 5, 5, 59, 59), "night"},
		{"sat at the end, which is exclusive", at(2026, 12, 5, 6, 0, 0), ""},
		{"sat 23:00 is not a start day", at(2026, 12, 5, 23, 0, 0), ""},
		{"fri 02:00 would need thu's start", at(2026, 12, 4, 2, 0, 0), ""},
		{"mon in the window", at(2026, 12, 7, 10, 0, 0), "day"},
		{"mon one second before the start", at(2026, 12, 7, 9, 59, 59), ""},
		{"mon at the end", at(2026, 12, 7, 15, 0, 0), ""},
		{"wed whole day at its start", at(2026, 12, 9, 7, 0, 0), "full"},
		{"thu 06:59:59 is still wed's whole day", at(2026, 12, 10, 6, 59, 59), "full"},
		{"thu 07:00 is over", at(2026, 12, 10, 7, 0, 0), ""},
		{"wed one second before the start", at(2026, 12, 9, 6, 59, 59), ""},
		{"a UTC instant read in the site's zone", time.Date(2026, 12, 4, 11, 30, 0, 0, time.UTC), "night"},
	}
	for _, c := range cases {
		if got := governing(entries, c.t); got != c.want {
			t.Errorf("%s: %q governs, want %q", c.name, got, c.want)
		}
	}
	// The first listed rule is ranked highest where windows overlap.
	a := solar("a", 1, sched("00:00", "00:00", time.Monday))
	b := run("b", 2, sched("10:00", "11:00", time.Monday), 3000)
	if got := governing([]demand.Entry{a, b}, at(2026, 12, 7, 10, 30, 0)); got != "a" {
		t.Errorf("a higher rank governs: got %q", got)
	}
	a.Rank, b.Rank = 2, 1
	if got := governing([]demand.Entry{a, b}, at(2026, 12, 7, 10, 30, 0)); got != "b" {
		t.Errorf("rank, not list order, decides: got %q", got)
	}
	a.Rank, b.Rank = 1, 1
	if got := governing([]demand.Entry{b, a}, at(2026, 12, 7, 10, 30, 0)); got != "b" {
		t.Errorf("equal ranks keep the listed order: got %q", got)
	}
}

// REQ-LOCAL-TIME-001.C1: windows keep their
// wall-clock times across a daylight-saving change in each direction.
func TestWindowsAcrossDaylightSavingChange(t *testing.T) {
	early := []demand.Entry{solar("early", 1, sched("01:00", "04:00", time.Sunday))}
	// Sydney: clocks forward 02:00 to 03:00 on 2026-10-04, back 03:00 to 02:00 on 2026-04-05.
	spring := time.Date(2026, 10, 3, 15, 30, 0, 0, time.UTC) // Sun 01:30 AEST
	for _, c := range []struct {
		name string
		t    time.Time
		want bool
	}{
		{"spring 01:30", spring, true},
		{"spring an hour on is 03:30", spring.Add(time.Hour), true},
		{"spring 05:00", spring.Add(150 * time.Minute), false},
		{"autumn 02:30 the first time", time.Date(2026, 4, 4, 15, 30, 0, 0, time.UTC), true},
		{"autumn 02:30 the second time", time.Date(2026, 4, 4, 16, 30, 0, 0, time.UTC), true},
		{"autumn 04:00 is the end", time.Date(2026, 4, 4, 18, 0, 0, 0, time.UTC), false},
	} {
		if got := governing(early, c.t) != ""; got != c.want {
			t.Errorf("%s: active %v, want %v", c.name, got, c.want)
		}
	}
	wrapped := []demand.Entry{solar("w", 1, sched("22:00", "06:00", time.Saturday))}
	if governing(wrapped, spring.Add(time.Hour)) == "" {
		t.Error("a window past midnight covers the night the clocks go forward")
	}
	if governing(wrapped, time.Date(2026, 10, 3, 20, 0, 0, 0, time.UTC)) != "" { // Sun 07:00 AEDT
		t.Error("a window past midnight ends at 06:00 local")
	}
}

// REQ-DEMAND-WINDOWS-001.C1: a load with standing demands is off
// whenever none covers the time; one with none is not governed at all.
func TestLoadIsOffWhenNoDemandCoversTheTime(t *testing.T) {
	if o := demand.Resolve(sydney, nil, nil, at(2026, 12, 7, 10, 0, 0)); o.Governed || o.None() {
		t.Errorf("a load with no standing demands is governed: %+v", o)
	}
	e := []demand.Entry{solar("day", 1, sched("10:00", "15:00", time.Monday))}
	o := demand.Resolve(sydney, e, nil, at(2026, 12, 7, 15, 0, 0))
	if !o.None() || !strings.Contains(o.Reason, "off") {
		t.Errorf("outside every window: %+v", o)
	}
}

var monday = sched("09:00", "17:00", time.Monday)

// REQ-WINDOW-ENERGY-001.C1, .C2: energy drawn in several sessions within one
// occurrence adds up toward its target, the register of a new session counting
// from zero, and the next occurrence starts from zero.
func TestEnergyAddsAcrossSessionsAndEachOccurrenceStartsAfresh(t *testing.T) {
	e := []demand.Entry{{Name: "boost", Kind: demand.KindDemand, Rank: 1, Schedule: monday, TargetWh: 3000}}
	var tr demand.Tracker
	step := func(t0 time.Time, wh float64) {
		tr.Observe(sydney, e, t0, wh, true, true, time.Hour)
	}
	// 2026-12-07 is a Monday.
	step(at(2026, 12, 7, 9, 0, 0), 5000) // first reading in the window: nothing counted yet
	step(at(2026, 12, 7, 10, 0, 0), 6000)
	if got := tr.Occ["boost"].EnergyWh; got != 1000 {
		t.Fatalf("after the first session: %v Wh", got)
	}
	// The vehicle is unplugged and another plugged in: its register restarts.
	step(at(2026, 12, 7, 11, 0, 0), 800)
	if got := tr.Occ["boost"].EnergyWh; got != 1800 {
		t.Fatalf("a second session adds to the first: %v Wh, want 1800", got)
	}
	step(at(2026, 12, 7, 12, 0, 0), 1800)
	if o := demand.Resolve(sydney, e, tr.Occ, at(2026, 12, 7, 12, 0, 0)); o.Entry != "boost" {
		t.Fatalf("2800 Wh of 3000: the demand still stands: %+v", o)
	}
	step(at(2026, 12, 7, 12, 30, 0), 2000)
	if o := demand.Resolve(sydney, e, tr.Occ, at(2026, 12, 7, 12, 30, 0)); !o.None() {
		t.Fatalf("3000 Wh of 3000 reaches the target, which ends it: %+v", o)
	}
	// The window ends; the next Monday's occurrence starts from zero.
	step(at(2026, 12, 7, 17, 0, 0), 2000)
	if len(tr.Occ) != 0 {
		t.Fatalf("an ended window leaves a record: %+v", tr.Occ)
	}
	step(at(2026, 12, 14, 9, 0, 0), 2500)
	step(at(2026, 12, 14, 9, 30, 0), 2600)
	if got := tr.Occ["boost"].EnergyWh; got != 100 {
		t.Fatalf("the next occurrence counts from zero: %v Wh, want 100", got)
	}
	if o := demand.Resolve(sydney, e, tr.Occ, at(2026, 12, 14, 9, 30, 0)); o.Entry != "boost" {
		t.Fatalf("the next occurrence's target is unmet again: %+v", o)
	}
}

// REQ-WINDOW-ENERGY-001.C1: the energy counted so far survives a
// restart: a restart inside the window continues toward the same target, one
// after the window ended starts the next occurrence from zero, and one at the
// window's end instant leaves nothing of the ended occurrence.
func TestOccurrenceEnergySurvivesARestart(t *testing.T) {
	e := []demand.Entry{{Name: "boost", Kind: demand.KindDemand, Rank: 1, Schedule: monday, TargetWh: 3000}}
	reload := func(tr *demand.Tracker) *demand.Tracker {
		b, err := json.Marshal(tr)
		if err != nil {
			t.Fatal(err)
		}
		var out demand.Tracker
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		return &out
	}
	var tr demand.Tracker
	tr.Observe(sydney, e, at(2026, 12, 7, 9, 0, 0), 0, true, true, time.Hour)
	tr.Observe(sydney, e, at(2026, 12, 7, 10, 0, 0), 2500, true, true, time.Hour)
	// Restart inside the window: the register carried on, 400 Wh more.
	back := reload(&tr)
	back.Observe(sydney, e, at(2026, 12, 7, 10, 5, 0), 2900, true, true, time.Hour)
	if got := back.Occ["boost"].EnergyWh; got != 2900 {
		t.Fatalf("a restart inside the window continues: %v Wh, want 2900", got)
	}
	if o := demand.Resolve(sydney, e, back.Occ, at(2026, 12, 7, 10, 5, 0)); o.Entry != "boost" {
		t.Fatalf("100 Wh short of the target: %+v", o)
	}
	back.Observe(sydney, e, at(2026, 12, 7, 10, 10, 0), 3000, true, true, time.Hour)
	if o := demand.Resolve(sydney, e, reload(back).Occ, at(2026, 12, 7, 10, 10, 0)); !o.None() {
		t.Fatalf("a restart after the target was reached does not draw it again: %+v", o)
	}
	// Restart after the window ended: the next occurrence starts from zero.
	after := reload(&tr)
	after.Observe(sydney, e, at(2026, 12, 14, 9, 0, 0), 9000, true, true, time.Hour)
	if o := demand.Resolve(sydney, e, after.Occ, at(2026, 12, 14, 9, 0, 0)); o.Entry != "boost" || after.Occ["boost"].EnergyWh != 0 {
		t.Fatalf("a restart after the window starts afresh: %+v %+v", o, after.Occ)
	}
	// Restart exactly at the window's end instant: the occurrence is over.
	end := reload(&tr)
	end.Observe(sydney, e, at(2026, 12, 7, 17, 0, 0), 4000, true, true, time.Hour)
	if len(end.Occ) != 0 {
		t.Fatalf("at the end instant the occurrence is gone: %+v", end.Occ)
	}
	if o := demand.Resolve(sydney, e, end.Occ, at(2026, 12, 7, 17, 0, 0)); !o.None() {
		t.Fatalf("at the end instant the demand no longer justifies draw: %+v", o)
	}
}

// REQ-DEMAND-WINDOWS-001.C2: a forced run bounded by a duration counts
// the time the load actually ran in the occurrence, never past the window's
// end: a late start does not shorten it, one second short of the duration
// still runs, the duration ends it, and the window's end ends it first.
func TestDurationBoundCountsRunningTime(t *testing.T) {
	win := sched("11:00", "14:00", time.Monday)
	r := demand.Entry{Name: "free power", Kind: demand.KindRun, Rank: 1, Schedule: win, PowerW: 3000, Bound: demand.BoundDuration, Duration: time.Hour}
	e := []demand.Entry{r}
	var tr demand.Tracker
	obs := func(t0 time.Time, ran bool) {
		tr.Observe(sydney, e, t0, 0, false, ran, 10*time.Minute)
	}
	// The load is unavailable until 11:30 (a late start): that time is not run.
	obs(at(2026, 12, 7, 11, 0, 0), false)
	obs(at(2026, 12, 7, 11, 30, 0), false)
	if got := tr.Occ["free power"].Ran; got != 0 {
		t.Fatalf("time not running counted: %v", got)
	}
	obs(at(2026, 12, 7, 11, 30, 0).Add(time.Second), true) // started
	for m := 1; m <= 5; m++ {
		obs(at(2026, 12, 7, 11, 30, 0).Add(time.Second+time.Duration(m)*10*time.Minute), true)
	}
	ran := tr.Occ["free power"].Ran
	if ran != 50*time.Minute+time.Second {
		t.Fatalf("ran %v, want 50m1s", ran)
	}
	if o := demand.Resolve(sydney, e, tr.Occ, at(2026, 12, 7, 12, 21, 1)); o.Entry != "free power" || o.RunW != 3000 {
		t.Fatalf("a late start does not shorten the run: %+v", o)
	}
	// A gap longer than the bound is time the system itself was not running:
	// it is never counted as the load's.
	before := tr.Occ["free power"].Ran
	obs(at(2026, 12, 7, 13, 0, 0), true)
	if got := tr.Occ["free power"].Ran; got != before {
		t.Fatalf("a gap over the bound counted: %v after %v", got, before)
	}
	// Near-miss: one second short of the duration still runs.
	tr.Occ["free power"] = demand.Occurrence{Start: tr.Occ["free power"].Start, Ran: time.Hour - time.Second}
	if o := demand.Resolve(sydney, e, tr.Occ, at(2026, 12, 7, 12, 30, 0)); o.RunW != 3000 {
		t.Fatalf("one second short of the duration: %+v", o)
	}
	// Boundary: at the duration it has ended, and the load is off.
	tr.Occ["free power"] = demand.Occurrence{Start: tr.Occ["free power"].Start, Ran: time.Hour}
	if o := demand.Resolve(sydney, e, tr.Occ, at(2026, 12, 7, 12, 30, 0)); o.RunW != 0 || !o.None() {
		t.Fatalf("at the duration: %+v", o)
	}
	// The window's end ends it first, with the duration unmet.
	short := demand.Occurrence{Start: tr.Occ["free power"].Start, Ran: 10 * time.Minute}
	if o := demand.Resolve(sydney, e, map[string]demand.Occurrence{"free power": short}, at(2026, 12, 7, 13, 59, 59)); o.RunW != 3000 {
		t.Fatalf("one second before the window's end: %+v", o)
	}
	if o := demand.Resolve(sydney, e, map[string]demand.Occurrence{"free power": short}, at(2026, 12, 7, 14, 0, 0)); o.RunW != 0 || !o.None() {
		t.Fatalf("at the window's end: %+v", o)
	}
}

// REQ-DEMAND-WINDOWS-001.C2, DEC-DEMAND-ALLOWANCE-MINIMUM-POWER: a forced run bounded by energy ends
// when its energy is reached; the window's end and the bound reached in the
// same step leave the load at what its remaining entitlement allows, never
// above either.
func TestWindowEndAndBoundInTheSameStep(t *testing.T) {
	win := sched("11:00", "14:00", time.Monday)
	run := demand.Entry{Name: "boost", Kind: demand.KindRun, Rank: 1, Schedule: win, PowerW: 3000, Bound: demand.BoundEnergy, EnergyWh: 2000}
	min := demand.Entry{Name: "base", Kind: demand.KindDemand, Rank: 2, Schedule: sched("00:00", "00:00", time.Monday), MinW: 1500}
	e := []demand.Entry{run, min}
	start := at(2026, 12, 7, 11, 0, 0)
	occ := func(wh float64) map[string]demand.Occurrence {
		return map[string]demand.Occurrence{"boost": {Start: start, EnergyWh: wh}}
	}
	if o := demand.Resolve(sydney, e, occ(1999), at(2026, 12, 7, 12, 0, 0)); o.RunW != 3000 || o.AllowanceW != 0 {
		t.Errorf("1 Wh short of the energy: %+v", o)
	}
	o := demand.Resolve(sydney, e, occ(2000), at(2026, 12, 7, 12, 0, 0))
	if o.RunW != 0 || o.Entry != "base" || o.AllowanceW != 1500 {
		t.Errorf("at the energy the load falls to the remaining entitlement: %+v", o)
	}
	// The window ends in the same step the energy is reached.
	o = demand.Resolve(sydney, e, occ(2000), at(2026, 12, 7, 14, 0, 0))
	if o.RunW != 0 || o.Entry != "base" || o.AllowanceW != 1500 {
		t.Errorf("window end and bound in one step: %+v", o)
	}
	o = demand.Resolve(sydney, e[:1], occ(2000), at(2026, 12, 7, 14, 0, 0))
	if o.RunW != 0 || o.AllowanceW != 0 || !o.None() {
		t.Errorf("window end and bound in one step with nothing remaining is off: %+v", o)
	}
}

// REQ-DEMAND-WINDOWS-001.C2: a window that ends on its own, its bound unmet,
// leaves the load at what the remaining demand allows and never above it.
// Positive: well before the end the higher demand governs. Near miss: one
// second before the end it still does. Boundary: at the end instant the load
// falls to the remaining entitlement.
func TestWindowEndAloneFallsToTheRemainingEntitlement(t *testing.T) {
	win := sched("11:00", "14:00", time.Monday)
	boost := demand.Entry{Name: "boost", Kind: demand.KindRun, Rank: 1, Schedule: win, PowerW: 3000, Bound: demand.BoundEnergy, EnergyWh: 2000}
	base := demand.Entry{Name: "base", Kind: demand.KindDemand, Rank: 2, Schedule: sched("00:00", "00:00", time.Monday), MinW: 1500}
	e := []demand.Entry{boost, base}
	occ := map[string]demand.Occurrence{"boost": {Start: at(2026, 12, 7, 11, 0, 0), EnergyWh: 500}}
	for _, c := range []struct {
		name         string
		t            time.Time
		entry        string
		runW, allowW float64
	}{
		{"positive, mid-window", at(2026, 12, 7, 12, 0, 0), "boost", 3000, 0},
		{"near miss, one second before the end", at(2026, 12, 7, 13, 59, 59), "boost", 3000, 0},
		{"boundary, at the end instant", at(2026, 12, 7, 14, 0, 0), "base", 0, 1500},
	} {
		o := demand.Resolve(sydney, e, occ, c.t)
		if o.Entry != c.entry || o.RunW != c.runW || o.AllowanceW != c.allowW {
			t.Errorf("%s: %+v, want %s run %v W allowance %v W", c.name, o, c.entry, c.runW, c.allowW)
		}
	}
}

// REQ-DEMAND-WINDOWS-001.C2: each state a standing demand introduces
// says what ends it in plain words, with no identifier of the code or graph.
func TestEveryStateSaysWhatEndsItInPlainWords(t *testing.T) {
	win := sched("11:00", "14:00", time.Monday)
	cases := []struct {
		e    demand.Entry
		want []string
	}{
		{demand.Entry{Name: "free power", Kind: demand.KindRun, Rank: 1, Schedule: win, PowerW: 3000}, []string{"free power", "scheduled forced run", "3 kW", "the window ends at 14:00"}},
		{demand.Entry{Name: "free power", Kind: demand.KindRun, Rank: 1, Schedule: win, PowerW: 3000, Bound: demand.BoundEnergy, EnergyWh: 2500}, []string{"2.5 kWh has been drawn", "the window ends at 14:00"}},
		{demand.Entry{Name: "free power", Kind: demand.KindRun, Rank: 1, Schedule: win, PowerW: 3000, Bound: demand.BoundDuration, Duration: time.Hour}, []string{"it has run for 1h0m0s more", "the window ends at 14:00"}},
		{demand.Entry{Name: "day", Kind: demand.KindDemand, Rank: 1, Schedule: win, MinW: 1500, TargetWh: 4000}, []string{"at least 1.5 kW", "4 kWh target is reached", "the window ends at 14:00"}},
		{demand.Entry{Name: "day", Kind: demand.KindDemand, Rank: 1, Schedule: win}, []string{"surplus only", "the window ends at 14:00"}},
	}
	for _, c := range cases {
		got := demand.Resolve(sydney, []demand.Entry{c.e}, nil, at(2026, 12, 7, 12, 0, 0)).Reason
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%q does not say %q", got, w)
			}
		}
		for _, bad := range []string{"DEC-", "REQ-", "SOL-", "Kind", "Bound", "Entry", "rule"} {
			if strings.Contains(got, bad) {
				t.Errorf("%q has the internal word %q", got, bad)
			}
		}
	}
}

// REQ-DEMAND-WINDOWS-001.C1 (validation): the predecessor's accept and reject
// outcomes for schedule values, as the new entries judge them.
func TestEntryChecks(t *testing.T) {
	lim := demand.Limits{FloorW: 1380, MaxW: 4600}
	good := run("r", 1, monday, 3000)
	if err := good.Check(lim); err != nil {
		t.Fatalf("a good run refused: %v", err)
	}
	bad := map[string]func(*demand.Entry){
		"no name":            func(e *demand.Entry) { e.Name = "" },
		"no days":            func(e *demand.Entry) { e.Schedule.Days = nil },
		"rank zero":          func(e *demand.Entry) { e.Rank = 0 },
		"power under floor":  func(e *demand.Entry) { e.PowerW = 1379 },
		"power over the max": func(e *demand.Entry) { e.PowerW = 4601 },
		"zero duration":      func(e *demand.Entry) { e.Bound, e.Duration = demand.BoundDuration, 0 },
		"zero energy":        func(e *demand.Entry) { e.Bound, e.EnergyWh = demand.BoundEnergy, 0 },
		"energy over bound":  func(e *demand.Entry) { e.Bound, e.EnergyWh = demand.BoundEnergy, 100001 },
	}
	for name, f := range bad {
		e := good
		f(&e)
		if e.Check(lim) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, p := range map[string]float64{"at the floor": 1380, "at the max": 4600} {
		e := good
		e.PowerW = p
		if err := e.Check(lim); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
	d := solar("d", 1, monday)
	d.TargetWh = -1
	if d.Check(lim) == nil {
		t.Error("a negative target accepted")
	}
	d.TargetWh = 100000
	if err := d.Check(lim); err != nil {
		t.Errorf("a target at the bound refused: %v", err)
	}
	d.TargetWh = 100001
	if d.Check(lim) == nil {
		t.Error("a target over the bound accepted")
	}
	// REQ-DEMAND-WINDOWS-001.C1, DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET:
	// the configured bound replaces the default of 100 kWh.
	cfg := lim
	cfg.MaxTargetKWh = 30
	d.TargetWh = 30000
	if err := d.Check(cfg); err != nil {
		t.Errorf("a target at the configured bound refused: %v", err)
	}
	d.TargetWh = 30001
	if d.Check(cfg) == nil {
		t.Error("a target over the configured bound accepted")
	}
	if err := d.Check(lim); err != nil {
		t.Errorf("the default bound is 100 kWh, not the configured one: %v", err)
	}
	if demand.DefaultMaxTargetKWh != 100 {
		t.Errorf("the default bound is %v kWh, want 100", demand.DefaultMaxTargetKWh)
	}
	if err := demand.CheckSet([]demand.Entry{good, good}, lim); err == nil || !strings.Contains(err.Error(), "used twice") {
		t.Errorf("a repeated name: %v", err)
	}
	for _, s := range []string{"9:00", "24:00", "09:60", "09:0x", ""} {
		if _, err := demand.ParseClock(s); err == nil {
			t.Errorf("time %q accepted", s)
		}
	}
	if _, err := demand.ParseDays([]string{"mon", "mon"}); err == nil {
		t.Error("a repeated day accepted")
	}
	if _, err := demand.ParseDays([]string{"monday"}); err == nil {
		t.Error("an unknown day accepted")
	}
}

var override = func(targetWh, deliveredWh float64) demand.Override {
	return demand.Override{TargetWh: targetWh, DeliveredWh: deliveredWh,
		Text: "a one-off target of 5.00 kWh", Ends: "until the session ends"}
}

// REQ-ONE-OFF-LIFETIME-001.C4: a
// one-off target replaces the target of each active standing demand, each
// keeping its own rank and grid allowance, and is met by the energy delivered
// in the session, not the window's.
func TestOneOffTargetReplacesTheStandingTargetKeepingRankAndAllowance(t *testing.T) {
	// Two active demands: the higher-ranked has a minimum power and a target
	// its window's energy has already met; the lower is surplus only.
	top := demand.Entry{Name: "top", Kind: demand.KindDemand, Rank: 1, Schedule: sched("00:00", "00:00", time.Friday),
		MinW: 1400, TargetWh: 1000}
	low := solar("low", 2, sched("00:00", "00:00", time.Friday))
	now := at(2026, 12, 4, 10, 0, 0)
	occ := map[string]demand.Occurrence{"top": {Start: at(2026, 12, 4, 0, 0, 0), EnergyWh: 1000}}

	if o := demand.Resolve(sydney, []demand.Entry{top, low}, occ, now); o.Entry != "low" {
		t.Fatalf("setup: the met demand gives way to the next: %+v", o)
	}
	o := demand.ResolveWith(sydney, []demand.Entry{top, low}, occ, now, override(5000, 0))
	if o.Entry != "top" || o.AllowanceW != 1400 || !o.OneOff {
		t.Fatalf("the one-off target replaces the met target and the demand keeps its rank and allowance: %+v", o)
	}
	if !strings.Contains(o.Reason, "one-off target of 5.00 kWh replaces its target. It holds until the session ends.") {
		t.Errorf("reason %q", o.Reason)
	}
	// The target is counted in the session's energy: just under serves, exactly
	// covered and over do not.
	for _, c := range []struct {
		name      string
		delivered float64
		serving   bool
	}{{"just under", 4999.9, true}, {"exactly covered", 5000, false}, {"just over", 5000.1, false}} {
		o := demand.ResolveWith(sydney, []demand.Entry{top, low}, occ, now, override(5000, c.delivered))
		if (o.Entry != "") != c.serving {
			t.Errorf("%s: %+v, want serving %v", c.name, o, c.serving)
		}
		if !c.serving && (!o.None() || !strings.Contains(o.Reason, "has been reached")) {
			t.Errorf("%s: a reached target leaves the load off and says so: %+v", c.name, o)
		}
	}
}

// REQ-ONE-OFF-LIFETIME-001.C4: a
// request arriving one step before the end of a standing demand's window
// replaces that demand's target; one arriving at the end instant, when the
// demand is no longer active, is served on its own, from surplus only, below
// every standing entry.
func TestOneOffTargetAtTheEndOfAStandingWindow(t *testing.T) {
	d := demand.Entry{Name: "evening", Kind: demand.KindDemand, Rank: 1, Schedule: sched("18:00", "21:00", time.Friday),
		MinW: 1400, TargetWh: 1000}
	end := at(2026, 12, 4, 21, 0, 0)
	for _, c := range []struct {
		name      string
		now       time.Time
		entry     string
		allowance float64
	}{
		{"near-miss: one step before the end", end.Add(-5 * time.Second), "evening", 1400},
		{"boundary: at the end instant", end, demand.OwnEntry, 0},
		{"positive: one step after the end", end.Add(5 * time.Second), demand.OwnEntry, 0},
	} {
		o := demand.ResolveWith(sydney, []demand.Entry{d}, nil, c.now, override(5000, 0))
		if o.Entry != c.entry || o.AllowanceW != c.allowance || o.RunW != 0 {
			t.Errorf("%s: %+v, want %q at %v W", c.name, o, c.entry, c.allowance)
		}
	}
}

// REQ-ONE-OFF-LIFETIME-001.C4: with no standing demand of the load, a
// one-off target is served as a demand of its own from surplus only, and the
// load is off once it is reached; with no target the load is as it was.
func TestOneOffTargetWithNoStandingDemandIsServedOnItsOwn(t *testing.T) {
	now := at(2026, 12, 4, 10, 0, 0)
	o := demand.ResolveWith(sydney, nil, nil, now, override(5000, 100))
	if o.Entry != demand.OwnEntry || o.AllowanceW != 0 || o.RunW != 0 || !o.Governed {
		t.Fatalf("a one-off target with no standing policy: %+v", o)
	}
	if !strings.Contains(o.Reason, "surplus only") || !strings.Contains(o.Reason, "until the session ends") {
		t.Errorf("reason %q", o.Reason)
	}
	if o := demand.ResolveWith(sydney, nil, nil, now, override(5000, 5000)); !o.None() {
		t.Errorf("reached: %+v, want the load off", o)
	}
	if o := demand.ResolveWith(sydney, nil, nil, now, demand.Override{}); o.Governed || o.OneOff {
		t.Errorf("no target and no entries is no standing policy: %+v", o)
	}
	// Entries that do not cover the time: the target is served on its own, and
	// it is the load's only demand.
	d := solar("night", 1, sched("22:00", "23:00", time.Friday))
	if o := demand.ResolveWith(sydney, []demand.Entry{d}, nil, now, override(5000, 0)); o.Entry != demand.OwnEntry {
		t.Errorf("outside every window: %+v", o)
	}
}

// DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: forced runs ignore targets: a
// scheduled forced run keeps its set power while a one-off target is in
// force, and the target does not replace its bound.
func TestScheduledForcedRunIgnoresAOneOffTarget(t *testing.T) {
	r := run("free", 1, sched("00:00", "00:00", time.Friday), 3000)
	now := at(2026, 12, 4, 10, 0, 0)
	o := demand.ResolveWith(sydney, []demand.Entry{r}, nil, now, override(5000, 5000))
	if o.Entry != "free" || o.RunW != 3000 {
		t.Errorf("a forced run with a reached one-off target: %+v", o)
	}
}

// REQ-DEMANDS-ON-ONE-LOAD-001.C1, .C2: a load with several active demands is
// governed by one of them, so its allowances never add; when it reaches its
// target the next unmet demand governs at its own rank and allowance.
func TestAllowancesDoNotAddAndTheNextDemandTakesOverAtItsRank(t *testing.T) {
	win := sched("00:00", "00:00", time.Monday)
	hi := demand.Entry{Name: "hi", Kind: demand.KindDemand, Rank: 1, Schedule: win, MinW: 1500, TargetWh: 1000}
	lo := demand.Entry{Name: "lo", Kind: demand.KindDemand, Rank: 2, Schedule: win, MinW: 2500, Group: "g", Weight: 3}
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	got := demand.Resolve(time.UTC, []demand.Entry{hi, lo}, nil, at)
	if got.Entry != "hi" || got.AllowanceW != 1500 || got.Rank != 1 || got.Weight != 1 {
		t.Errorf("two active demands: %+v, want the higher-ranked one alone, at 1500 W, not 4000 W", got)
	}
	// Boundary: one watt-hour short of the target, the first still governs;
	// at the target, the next takes over at its own rank, group, weight and allowance.
	occ := map[string]demand.Occurrence{"hi": {Start: at.Truncate(24 * time.Hour), EnergyWh: 999}}
	if got = demand.Resolve(time.UTC, []demand.Entry{hi, lo}, occ, at); got.Entry != "hi" {
		t.Errorf("just short of the target: %+v, want the first demand", got)
	}
	occ["hi"] = demand.Occurrence{Start: at.Truncate(24 * time.Hour), EnergyWh: 1000}
	got = demand.Resolve(time.UTC, []demand.Entry{hi, lo}, occ, at)
	if got.Entry != "lo" || got.AllowanceW != 2500 || got.Rank != 2 || got.Group != "g" || got.Weight != 3 {
		t.Errorf("at the target: %+v, want the next demand at its own rank, share group and 2500 W allowance", got)
	}
}

// REQ-HA-LOAD-PROGRESS-001.C1, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: the
// entry the decision serves is always one of the demands the view and the
// deadline model are made from, with the same figures, whatever mix of standing
// demands and forced runs is active, met or not, and whatever the one-off
// target's state.
func TestTheDecisionServesExactlyADemandTheViewCarries(t *testing.T) {
	win := sched("11:00", "14:00", time.Monday)
	now := at(2026, 12, 7, 12, 0, 0)
	start := at(2026, 12, 7, 11, 0, 0)
	dem := demand.Entry{Name: "d", Kind: demand.KindDemand, Rank: 2, Schedule: win, TargetWh: 4000,
		HasDeadline: true, Deadline: calendar.Clock{Hour: 13}}
	dem2 := demand.Entry{Name: "e", Kind: demand.KindDemand, Rank: 3, Schedule: win, TargetWh: 3000,
		HasDeadline: true, Deadline: calendar.Clock{Hour: 14}}
	forced := demand.Entry{Name: "f", Kind: demand.KindRun, Rank: 1, Schedule: win, PowerW: 3000, Bound: demand.BoundEnergy, EnergyWh: 2000}
	state := []struct {
		name    string
		entries []demand.Entry
		wh      map[string]float64
	}{
		{"active demand", []demand.Entry{dem}, map[string]float64{"d": 1000}},
		{"met demand", []demand.Entry{dem}, map[string]float64{"d": 4000}},
		{"active forced run", []demand.Entry{forced}, map[string]float64{"f": 500}},
		{"met forced run", []demand.Entry{forced}, map[string]float64{"f": 2000}},
		{"met forced run and active demand", []demand.Entry{forced, dem}, map[string]float64{"f": 2000, "d": 1000}},
		{"two standing demands", []demand.Entry{dem, dem2}, map[string]float64{"d": 1000, "e": 500}},
		{"two standing demands, the first met", []demand.Entry{dem, dem2}, map[string]float64{"d": 4000, "e": 500}},
		{"none", nil, nil},
	}
	ovs := []struct {
		name string
		ov   demand.Override
	}{
		{"unset", demand.Override{}},
		{"set", demand.Override{TargetWh: 5000, DeliveredWh: 1000, Since: start, Text: "a one-off target", Ends: "until the session ends"}},
		{"reached", demand.Override{TargetWh: 5000, DeliveredWh: 5000, Since: start, Text: "a one-off target", Ends: "until the session ends"}},
	}
	for _, s := range state {
		for _, o := range ovs {
			occ := map[string]demand.Occurrence{}
			for k, wh := range s.wh {
				occ[k] = demand.Occurrence{Start: start, EnergyWh: wh}
			}
			// With no plans, and with each entry in turn made urgent: the entry
			// served under urgency is one the view carries as well.
			plansets := []map[string]deadline.Plan{nil}
			for _, e := range s.entries {
				plansets = append(plansets, map[string]deadline.Plan{e.Name: {Urgent: true}})
			}
			plansets = append(plansets, map[string]deadline.Plan{demand.OwnEntry: {Urgent: true}})
			for pi, plans := range plansets {
				got := demand.ResolveWithPlans(sydney, s.entries, occ, now, o.ov, plans)
				if got.Entry == "" {
					continue
				}
				found := false
				for _, sv := range demand.ServedDemands(sydney, s.entries, occ, now, o.ov) {
					if sv.Key != got.Entry {
						continue
					}
					found = true
					var e demand.Entry
					for _, x := range s.entries {
						if x.Name == got.Entry {
							e = x
						}
					}
					wantT, wantD := e.TargetWh, occ[e.Name].EnergyWh
					if got.Entry == demand.OwnEntry || (o.ov.TargetWh > 0 && e.Kind == demand.KindDemand) {
						wantT, wantD = o.ov.TargetWh, o.ov.DeliveredWh
					}
					if sv.Kind != got.Kind || sv.TargetWh != wantT || sv.DeliveredWh != wantD {
						t.Errorf("%s / override %s / plans %d: decision serves %q, view carries %+v, want target %v delivered %v", s.name, o.name, pi, got.Entry, sv, wantT, wantD)
					}
				}
				if !found {
					t.Errorf("%s / override %s / plans %d: decision serves %q, which the view does not carry", s.name, o.name, pi, got.Entry)
				}
			}
		}
	}
}

// REQ-HA-LOAD-PROGRESS-001.C1, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: a
// forced run active and already met does not stop a one-off target being a
// demand of its own; an unmet one does not either, and a reached one is off.
func TestAMetForcedRunLeavesAOneOffTargetServedOnItsOwn(t *testing.T) {
	win := sched("11:00", "14:00", time.Monday)
	now := at(2026, 12, 7, 12, 0, 0)
	start := at(2026, 12, 7, 11, 0, 0)
	forced := demand.Entry{Name: "f", Kind: demand.KindRun, Rank: 1, Schedule: win, PowerW: 3000, Bound: demand.BoundEnergy, EnergyWh: 2000}
	for _, c := range []struct {
		name         string
		fwh, deliver float64
		serves       string
	}{
		{"forced run met", 2000, 1000, demand.OwnEntry},
		{"forced run not met", 1999, 1000, "f"},
		{"one-off reached", 2000, 5000, ""},
	} {
		occ := map[string]demand.Occurrence{"f": {Start: start, EnergyWh: c.fwh}}
		ov := demand.Override{TargetWh: 5000, DeliveredWh: c.deliver, Since: start, Text: "a one-off target", Ends: "until the session ends"}
		if got := demand.ResolveWithPlans(sydney, []demand.Entry{forced}, occ, now, ov, nil).Entry; got != c.serves {
			t.Errorf("%s: decision serves %q, want %q", c.name, got, c.serves)
		}
		own := false
		for _, s := range demand.ServedDemands(sydney, []demand.Entry{forced}, occ, now, ov) {
			own = own || s.Key == demand.OwnEntry
		}
		if !own {
			t.Errorf("%s: the one-off target is not among the served demands", c.name)
		}
	}
}
