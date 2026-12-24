package reqscenario_test

import (
	"sort"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// localWindow is a window as the owner states it: its days, local from and
// until, and the local interval it makes on the change day (the start may
// lie on the evening before it).
type localWindow struct {
	days        []string
	from, until string
	// the window's local edges as offsets from local midnight of the change
	// day, so a past-midnight window starts at a negative offset.
	startOff, endOff time.Duration
}

// changeCase is one direction of the clock change in Europe/London, with the
// rig started before the window's start.
type changeCase struct {
	name     string
	day      [3]int // the change day, local
	preShift time.Duration
}

var londonChanges = []changeCase{
	{"forward (spring)", [3]int{2027, 3, 28}, 0},
	{"back (autumn)", [3]int{2027, 10, 31}, time.Hour},
}

// proveWindow runs the window as a scheduled forced run and as a standing
// demand across the change and checks, at each edge, a positive, a near-miss
// and a boundary probe against the window's local-time meaning. The probes
// include the instants each edge would fall if the offset in force before the
// change still applied, and the case fails unless at least one of them tells
// the local-time meaning from that offset's.
func proveWindow(t *testing.T, w localWindow, rigStart func(c changeCase) time.Time) {
	london, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Skip("no zone database")
	}
	const demanded = 3000.0
	window := rs.Window{Days: w.days, From: w.from, Until: w.until, PowerW: demanded}
	kinds := []struct {
		name  string
		setup func(rs.Setup) rs.Setup
	}{
		{"scheduled forced run", func(s rs.Setup) rs.Setup { s.ScheduledRuns = []rs.Window{window}; return s }},
		{"standing demand", func(s rs.Setup) rs.Setup { s.StandingDemands = []rs.Window{window}; return s }},
	}
	for _, k := range kinds {
		for _, c := range londonChanges {
			t.Run(k.name+", "+c.name, func(t *testing.T) {
				start := rigStart(c)
				pre := time.FixedZone("pre", int(c.preShift/time.Second))
				// at returns the instant the wall clock of zone z reads the
				// offset from local midnight of the change day.
				at := func(z *time.Location, off time.Duration, sec int) time.Time {
					// Wall-clock arithmetic: time.Date normalises the seconds.
					return time.Date(c.day[0], time.Month(c.day[1]), c.day[2], 0, 0, int((off+time.Duration(sec)*time.Second)/time.Second), 0, z)
				}
				// The interval a zone's clock makes of the window.
				in := func(z *time.Location, instant time.Time) bool {
					return !instant.Before(at(z, w.startOff, 0)) && instant.Before(at(z, w.endOff, 0))
				}
				type probe struct {
					name string
					at   time.Time
					on   bool
				}
				edges := []struct {
					name string
					off  time.Duration
					sec  int
				}{
					{"start-1s", w.startOff, -1}, {"start", w.startOff, 0},
					{"end-1s", w.endOff, -1}, {"end", w.endOff, 0},
				}
				var probes []probe
				discriminating := 0
				for _, e := range edges {
					l := at(london, e.off, e.sec)
					probes = append(probes, probe{e.name + " local", l, in(london, l)})
					p := at(pre, e.off, e.sec)
					probes = append(probes, probe{"the pre-change equivalent of " + e.name, p, in(london, p)})
					if in(pre, p) != in(london, p) {
						discriminating++
					}
				}
				if discriminating == 0 {
					t.Fatal("no probe tells the local-time meaning from the pre-change offset's")
				}
				// The edges the scenario pins: off before the start, on at it,
				// on one second before the end, off at it.
				want := map[string]bool{"start-1s local": false, "start local": true, "end-1s local": true, "end local": false}
				for _, p := range probes {
					if exp, ok := want[p.name]; ok && exp != p.on {
						t.Fatalf("setup: %s is %v in the local meaning, want %v", p.name, p.on, exp)
					}
				}
				sort.SliceStable(probes, func(i, j int) bool { return probes[i].at.Before(probes[j].at) })

				r := rs.New(t, k.setup(rs.Setup{Zone: "Europe/London", Start: start, MeterEvery: 30 * time.Second}))
				step := r.Params().StepW
				for _, p := range probes {
					if p.at.Before(start) {
						t.Fatalf("probe %s precedes the run's start", p.name)
					}
					r.Run(p.at.Sub(start) - r.Elapsed())
					got := r.LevelW()
					if p.on && (got < demanded || got >= demanded+step) {
						t.Errorf("%s (%s): the load is commanded at %v W, want the demanded %v W", p.name, p.at.UTC().Format("15:04:05 UTC"), got, demanded)
					}
					if !p.on && got != 0 {
						t.Errorf("%s (%s): the load is commanded at %v W, want it off", p.name, p.at.UTC().Format("15:04:05 UTC"), got)
					}
				}
			})
		}
	}
}

// dayBefore23 starts the rig at 23:00 UTC the day before the change day.
func dayBefore23(c changeCase) time.Time {
	return time.Date(c.day[0], time.Month(c.day[1]), c.day[2]-1, 23, 0, 0, 0, time.UTC)
}

// REQ-LOCAL-TIME-001.C1: a demand window keeps its wall-clock times across a
// clock change. A run in the zone Europe/London, started before the change and
// spanning it in both directions, gives a window of 06:00 to 09:30 local on
// the change day its local-time meaning, for a scheduled forced run and for a
// standing demand alike. Positive: on at 06:00 local at the demanded power.
// Near-miss: off at 05:59:59 local, and at the instants the window's edges would fall
// if the offset in force before the change still applied, as the local-time
// meaning says (off for the start edge after the clock goes back, off for
// the end edge after it goes forward). Boundary: on at 09:29:59 and off at 09:30 local.
func TestAWindowKeepsItsWallClockTimesAcrossAClockChange(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a window judged across a day or more of virtual time on both demand kinds; runs in the daily full run and on demand")
	}
	proveWindow(t, localWindow{
		days: []string{"sun"}, from: "06:00", until: "09:30",
		startOff: 6 * time.Hour, endOff: 9*time.Hour + 30*time.Minute,
	}, dayBefore23)
}

// REQ-LOCAL-TIME-001.C1: a window that starts before the change instant and
// ends after it (00:30 to 03:00 local on the change day) starts and ends at
// those local times in both directions, for a scheduled forced run and a
// standing demand. Positive: on at 00:30 and off at 03:00 local. Near-miss:
// off at 00:29:59 local, and at the instants the edges would fall under the
// pre-change offset. Boundary: on at 02:59:59 local and off at 03:00 local.
func TestAWindowSpanningTheClockChangeKeepsItsLocalStartAndEnd(t *testing.T) {
	t.Parallel()
	proveWindow(t, localWindow{
		days: []string{"sun"}, from: "00:30", until: "03:00",
		startOff: 30 * time.Minute, endOff: 3 * time.Hour,
	}, dayBefore23)
}

// REQ-LOCAL-TIME-001.C1: a window that starts the evening before the change
// day and runs past midnight (sat 23:00 to 02:30 local) belongs to the day it
// starts and ends at 02:30 local after the change, in both directions, for a
// scheduled forced run and a standing demand. Positive: on at 23:00 and off
// at 02:30 local. Near-miss: off at 22:59:59 local, and at the instants the
// edges would fall under the pre-change offset. Boundary: on at 02:29:59 local
// and off at 02:30 local.
func TestAPastMidnightWindowSpanningTheClockChangeKeepsItsLocalStartAndEnd(t *testing.T) {
	t.Parallel()
	proveWindow(t, localWindow{
		days: []string{"sat"}, from: "23:00", until: "02:30",
		startOff: -time.Hour, endOff: 2*time.Hour + 30*time.Minute,
	}, func(c changeCase) time.Time {
		return time.Date(c.day[0], time.Month(c.day[1]), c.day[2]-1, 20, 0, 0, 0, time.UTC)
	})
}

// edgeProbe is one instant, in UTC, and whether the load is expected on there.
type edgeProbe struct {
	name string
	at   time.Time
	on   bool
}

func utc(y int, m time.Month, d, h, min, s int) time.Time {
	return time.Date(y, m, d, h, min, s, 0, time.UTC)
}

// runEdgeProbes runs the rig from start through the probes in time order and
// checks the commanded level at each: the demanded power where on, off where not.
func runEdgeProbes(t *testing.T, r *rs.Rig, start time.Time, demanded float64, probes []edgeProbe) {
	t.Helper()
	sort.SliceStable(probes, func(i, j int) bool { return probes[i].at.Before(probes[j].at) })
	step := r.Params().StepW
	for _, p := range probes {
		if p.at.Before(start) {
			t.Fatalf("probe %s precedes the run's start", p.name)
		}
		r.Run(p.at.Sub(start) - r.Elapsed())
		got := r.LevelW()
		if p.on && (got < demanded || got >= demanded+step) {
			t.Errorf("%s (%s): the load is commanded at %v W, want the demanded %v W", p.name, p.at.Format("2006-01-02 15:04:05 UTC"), got, demanded)
		}
		if !p.on && got != 0 {
			t.Errorf("%s (%s): the load is commanded at %v W, want it off", p.name, p.at.Format("2006-01-02 15:04:05 UTC"), got)
		}
	}
}

// proveChangedHourEdge runs a window stated at a local time inside the changed
// hour as a scheduled forced run and as a standing demand, and checks the
// probes, each an explicit UTC instant.
func proveChangedHourEdge(t *testing.T, w rs.Window, start time.Time, probes []edgeProbe) {
	t.Helper()
	if _, err := time.LoadLocation("Europe/London"); err != nil {
		t.Skip("no zone database")
	}
	const demanded = 3000.0
	w.PowerW = demanded
	kinds := []struct {
		name  string
		setup func(rs.Setup) rs.Setup
	}{
		{"scheduled forced run", func(s rs.Setup) rs.Setup { s.ScheduledRuns = []rs.Window{w}; return s }},
		{"standing demand", func(s rs.Setup) rs.Setup { s.StandingDemands = []rs.Window{w}; return s }},
	}
	for _, k := range kinds {
		t.Run(k.name, func(t *testing.T) {
			r := rs.New(t, k.setup(rs.Setup{Zone: "Europe/London", Start: start, MeterEvery: 30 * time.Second}))
			runEdgeProbes(t, r, start, demanded, append([]edgeProbe(nil), probes...))
		})
	}
}

// REQ-LOCAL-TIME-001.C1 (DEC-WINDOW-EDGE-IN-CHANGED-HOUR): a window start at
// a local time the clock skips (01:30 on 2027-03-28 in Europe/London) means
// the first instant after the gap, 02:00 BST = 01:00 UTC. Positive: on at
// 01:00:00 UTC. Near-miss: on at 01:29:59 UTC, which the platform's reading of
// 01:30 as 02:30 BST (01:30 UTC) would have left off. Boundary: off at
// 00:59:59 UTC, on at 01:00:00 UTC. The end (04:00 local) is untouched.
func TestAWindowStartInTheSkippedHourMeansTheFirstInstantAfterTheGap(t *testing.T) {
	t.Parallel()
	proveChangedHourEdge(t, rs.Window{Days: []string{"sun"}, From: "01:30", Until: "04:00"},
		utc(2027, 3, 27, 20, 0, 0), []edgeProbe{
			{"before the edge", utc(2027, 3, 28, 0, 59, 59), false},
			{"at the edge", utc(2027, 3, 28, 1, 0, 0), true},
			{"the platform's reading of the edge, one second before", utc(2027, 3, 28, 1, 29, 59), true},
			{"the platform's reading of the edge", utc(2027, 3, 28, 1, 30, 0), true},
			{"last second of the window", utc(2027, 3, 28, 2, 59, 59), true},
			{"the window's end", utc(2027, 3, 28, 3, 0, 0), false},
		})
}

// REQ-LOCAL-TIME-001.C1 (DEC-WINDOW-EDGE-IN-CHANGED-HOUR): a window end at a
// skipped local time (01:30 on 2027-03-28) means 02:00 BST = 01:00 UTC.
// Positive: off at 01:00:00 UTC. Near-miss: off at 01:29:59 UTC, which the
// platform's 01:30 UTC would have left on. Boundary: on at 00:59:59 UTC, off
// at 01:00:00 UTC.
func TestAWindowEndInTheSkippedHourMeansTheFirstInstantAfterTheGap(t *testing.T) {
	t.Parallel()
	proveChangedHourEdge(t, rs.Window{Days: []string{"sun"}, From: "00:00", Until: "01:30"},
		utc(2027, 3, 27, 20, 0, 0), []edgeProbe{
			{"the window's start", utc(2027, 3, 28, 0, 0, 0), true},
			{"before the edge", utc(2027, 3, 28, 0, 59, 59), true},
			{"at the edge", utc(2027, 3, 28, 1, 0, 0), false},
			{"the platform's reading of the edge, one second before", utc(2027, 3, 28, 1, 29, 59), false},
			{"the platform's reading of the edge", utc(2027, 3, 28, 1, 30, 0), false},
		})
}

// REQ-LOCAL-TIME-001.C1 (DEC-WINDOW-EDGE-IN-CHANGED-HOUR): a window start at a
// repeated local time (01:30 on 2027-10-31) means its first occurrence, 01:30
// BST = 00:30 UTC. Positive: on at 00:30:00 UTC. Near-miss: on at 01:00 and
// 01:29:59 UTC, which the second occurrence (01:30 UTC) would have left off.
// Boundary: off at 00:29:59 UTC, on at 00:30:00 UTC.
func TestAWindowStartInTheRepeatedHourMeansItsFirstOccurrence(t *testing.T) {
	t.Parallel()
	proveChangedHourEdge(t, rs.Window{Days: []string{"sun"}, From: "01:30", Until: "04:00"},
		utc(2027, 10, 30, 20, 0, 0), []edgeProbe{
			{"before the edge", utc(2027, 10, 31, 0, 29, 59), false},
			{"at the edge", utc(2027, 10, 31, 0, 30, 0), true},
			{"the repeat of the hour begins", utc(2027, 10, 31, 1, 0, 0), true},
			{"the second occurrence, one second before", utc(2027, 10, 31, 1, 29, 59), true},
			{"the second occurrence", utc(2027, 10, 31, 1, 30, 0), true},
			{"last second of the window", utc(2027, 10, 31, 3, 59, 59), true},
			{"the window's end", utc(2027, 10, 31, 4, 0, 0), false},
		})
}

// REQ-LOCAL-TIME-001.C1 (DEC-WINDOW-EDGE-IN-CHANGED-HOUR): a window end at a
// repeated local time (01:30 on 2027-10-31) means its last occurrence, 01:30
// GMT = 01:30 UTC. Positive: off at 01:30:00 UTC. Near-miss: on at 00:30:00
// UTC, the first occurrence, where an end taken at the first occurrence would
// have stopped the load. Boundary: on at 01:29:59 UTC, off at 01:30:00 UTC.
func TestAWindowEndInTheRepeatedHourMeansItsLastOccurrence(t *testing.T) {
	t.Parallel()
	proveChangedHourEdge(t, rs.Window{Days: []string{"sun"}, From: "00:00", Until: "01:30"},
		utc(2027, 10, 30, 20, 0, 0), []edgeProbe{
			{"the window's start", utc(2027, 10, 30, 23, 0, 0), true},
			{"the first occurrence of the edge", utc(2027, 10, 31, 0, 30, 0), true},
			{"the repeat of the hour begins", utc(2027, 10, 31, 1, 0, 0), true},
			{"before the edge", utc(2027, 10, 31, 1, 29, 59), true},
			{"at the edge", utc(2027, 10, 31, 1, 30, 0), false},
		})
}

// REQ-LOCAL-TIME-001.C1 (DEC-WINDOW-EDGE-IN-CHANGED-HOUR): a window wholly
// inside the skipped hour (01:15 to 01:45 on 2027-03-28) has both edges roll
// to 02:00 BST, so it is empty and does not run that night, while the same
// window runs on the next day (00:15 to 00:45 UTC). Positive: on the next day
// from 00:15 to 00:45 UTC. Near-miss: off at 01:15 and 01:30 UTC, where the
// platform's readings of its edges would have had it on. Boundary: off at
// 00:59:59, 01:00:00 and 01:44:59 UTC.
func TestAWindowWhollyInTheSkippedHourDoesNotRunThatNight(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a window judged across a day or more of virtual time on both demand kinds; runs in the daily full run and on demand")
	}
	proveChangedHourEdge(t, rs.Window{Days: []string{"sun", "mon"}, From: "01:15", Until: "01:45"},
		utc(2027, 3, 27, 20, 0, 0), []edgeProbe{
			{"before the hour", utc(2027, 3, 28, 0, 30, 0), false},
			{"before the edge", utc(2027, 3, 28, 0, 59, 59), false},
			{"at the edge", utc(2027, 3, 28, 1, 0, 0), false},
			{"the platform's reading of the start", utc(2027, 3, 28, 1, 15, 0), false},
			{"the platform's reading of the span", utc(2027, 3, 28, 1, 30, 0), false},
			{"the platform's reading of the end, one second before", utc(2027, 3, 28, 1, 44, 59), false},
			{"after the hour", utc(2027, 3, 28, 2, 0, 0), false},
			{"the next day's start", utc(2027, 3, 29, 0, 15, 0), true},
			{"the next day's last second", utc(2027, 3, 29, 0, 44, 59), true},
			{"the next day's end", utc(2027, 3, 29, 0, 45, 0), false},
		})
}

// REQ-LOCAL-TIME-001.C1 (DEC-WINDOW-EDGE-IN-CHANGED-HOUR): a window wholly
// inside the repeated hour (01:15 to 01:45 on 2027-10-31) starts at its first
// occurrence, 01:15 BST = 00:15 UTC, and ends at its last, 01:45 GMT = 01:45
// UTC, so it runs 00:15 to 01:45 UTC, an hour and a half. Positive: on from
// 00:15 to 01:45 UTC. Near-miss: on at 00:45:00 UTC, where an end taken at the
// first occurrence would have stopped it, and at 01:15:00 UTC, where a start
// taken at the second occurrence would have left it off. Boundary: off at
// 00:14:59 UTC, on at 00:15:00; on at 01:44:59, off at 01:45:00.
func TestAWindowWhollyInTheRepeatedHourRunsFromItsFirstStartToItsLastEnd(t *testing.T) {
	t.Parallel()
	proveChangedHourEdge(t, rs.Window{Days: []string{"sun"}, From: "01:15", Until: "01:45"},
		utc(2027, 10, 30, 20, 0, 0), []edgeProbe{
			{"before the edge", utc(2027, 10, 31, 0, 14, 59), false},
			{"at the edge", utc(2027, 10, 31, 0, 15, 0), true},
			{"where an end at the first occurrence would stop it, one second before", utc(2027, 10, 31, 0, 44, 59), true},
			{"where an end at the first occurrence would stop it", utc(2027, 10, 31, 0, 45, 0), true},
			{"the repeat of the hour begins", utc(2027, 10, 31, 1, 0, 0), true},
			{"where a start at the second occurrence would begin, one second before", utc(2027, 10, 31, 1, 14, 59), true},
			{"where a start at the second occurrence would begin", utc(2027, 10, 31, 1, 15, 0), true},
			{"the window's last second", utc(2027, 10, 31, 1, 44, 59), true},
			{"the window's end", utc(2027, 10, 31, 1, 45, 0), false},
			{"after the hour", utc(2027, 10, 31, 2, 0, 0), false},
		})
}

// deadlineDemand is the standing demand the deadline test runs: sat 22:00 to
// 06:00, 3 kWh, deadline 01:30 (stated at a changed-hour time on the change nights).
var deadlineDemand = rs.Window{Days: []string{"sat"}, From: "22:00", Until: "06:00", TargetKWh: 3, Deadline: "01:30"}

// deadlineMeter is the meter interval, the tick the decision is taken on.
const deadlineMeter = 30 * time.Second

// deadlineLead derives how long before its deadline the standing demand on the
// rig's simulated charger first draws with no surplus (the margin and the time
// to target), from a control run on a night with no clock change (2027-06-12,
// London, deadline 01:30 BST = 00:30 UTC), on the same rig and tuning. It
// returns the lead to the tick.
func deadlineLead(t *testing.T) time.Duration {
	t.Helper()
	start := utc(2027, 6, 12, 20, 0, 0)
	deadline := utc(2027, 6, 13, 0, 30, 0)
	r := rs.New(t, rs.Setup{Zone: "Europe/London", Start: start, MeterEvery: deadlineMeter,
		StandingDemands: []rs.Window{deadlineDemand}})
	r.SetSurplus(0)
	for now := start; now.Before(deadline); now = now.Add(deadlineMeter) {
		r.Run(now.Sub(start) - r.Elapsed())
		if r.LevelW() > 0 {
			if now.Equal(start) {
				t.Fatalf("the control run draws from its start; no lead to derive")
			}
			return deadline.Sub(now)
		}
	}
	t.Fatalf("the control run never draws before its deadline")
	return 0
}

// REQ-LOCAL-TIME-001.C1 (DEC-WINDOW-EDGE-IN-CHANGED-HOUR): a standing demand's
// deadline stated at a local time the clock skips or repeats (01:30 on the
// change night, window sat 22:00 to 06:00) means the first instant after the
// gap in spring (01:00 UTC) and the last occurrence in autumn (01:30 UTC). With
// no surplus the load first draws from the grid at its latest start, the
// deadline less the lead. Positive: off just before and on just after that
// instant. The lead is derived from a control run with a deadline clear of any
// change. Near-miss: off, in autumn, at the instant the first occurrence would
// give and, in spring, on at the platform's reading's instant, which is later.
// Boundary: the tick before the latest start is off and the tick at it is on.
func TestADeadlineInTheChangedHourMeansTheEndOfThatHour(t *testing.T) {
	t.Parallel()
	if _, err := time.LoadLocation("Europe/London"); err != nil {
		t.Skip("no zone database")
	}
	lead := deadlineLead(t)
	cases := []struct {
		name     string
		start    time.Time
		deadline time.Time
		probes   func(latest time.Time) []edgeProbe
	}{
		{"spring: skipped", utc(2027, 3, 27, 20, 0, 0), utc(2027, 3, 28, 1, 0, 0), func(l time.Time) []edgeProbe {
			return []edgeProbe{
				{"the tick before the latest start", l.Add(-deadlineMeter), false},
				{"the latest start", l, true},
				{"before the platform's reading of the latest start", l.Add(15 * time.Minute), true},
			}
		}},
		{"autumn: repeated", utc(2027, 10, 30, 20, 0, 0), utc(2027, 10, 31, 1, 30, 0), func(l time.Time) []edgeProbe {
			return []edgeProbe{
				{"before the first occurrence's latest start is reached", l.Add(-30 * time.Minute), false},
				{"the tick before the latest start", l.Add(-deadlineMeter), false},
				{"the latest start", l, true},
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			latest := c.deadline.Add(-lead)
			r := rs.New(t, rs.Setup{Zone: "Europe/London", Start: c.start, MeterEvery: deadlineMeter,
				StandingDemands: []rs.Window{deadlineDemand}})
			r.SetSurplus(0)
			var probes = c.probes(latest)
			sort.SliceStable(probes, func(i, j int) bool { return probes[i].at.Before(probes[j].at) })
			for _, p := range probes {
				r.Run(p.at.Sub(c.start) - r.Elapsed())
				if got := r.LevelW(); p.on && got <= 0 {
					t.Errorf("%s (%s): the load is off (%s), want it drawing", p.name, p.at.Format("2006-01-02 15:04:05 UTC"), r.Reason())
				} else if !p.on && got != 0 {
					t.Errorf("%s (%s): the load is commanded at %v W, want it off", p.name, p.at.Format("2006-01-02 15:04:05 UTC"), got)
				}
			}
		})
	}
}
