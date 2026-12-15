package reqscenario_test

import (
	"sort"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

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
	london, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Skip("no zone database")
	}
	const demanded = 3000.0
	window := rs.Window{Days: []string{"sun"}, From: "06:00", Until: "09:30", PowerW: demanded}
	kinds := []struct {
		name  string
		setup func(rs.Setup) rs.Setup
	}{
		{"scheduled forced run", func(s rs.Setup) rs.Setup { s.ScheduledRuns = []rs.Window{window}; return s }},
		{"standing demand", func(s rs.Setup) rs.Setup { s.StandingDemands = []rs.Window{window}; return s }},
	}
	changes := []struct {
		name     string
		start    time.Time // before the change, a day earlier than it in UTC
		day      [3]int
		forward  bool
		preShift time.Duration // the offset in force before the change
	}{
		{"forward (spring)", time.Date(2027, 3, 27, 23, 0, 0, 0, time.UTC), [3]int{2027, 3, 28}, true, 0},
		{"back (autumn)", time.Date(2027, 10, 30, 23, 0, 0, 0, time.UTC), [3]int{2027, 10, 31}, false, time.Hour},
	}
	for _, k := range kinds {
		for _, c := range changes {
			t.Run(k.name+", "+c.name, func(t *testing.T) {
				local := func(h, m, s int) time.Time {
					return time.Date(c.day[0], time.Month(c.day[1]), c.day[2], h, m, s, 0, london)
				}
				// The window's local meaning, and the meaning a run that held
				// the offset in force before the change would give.
				inLocal := func(at time.Time) bool {
					l := at.In(london)
					m := l.Hour()*60 + l.Minute()
					return m >= 6*60 && m < 9*60+30
				}
				inPre := func(at time.Time) bool {
					l := at.In(time.FixedZone("pre", int(c.preShift/time.Second)))
					m := l.Hour()*60 + l.Minute()
					return m >= 6*60 && m < 9*60+30
				}
				preEdge := func(h, m, sec int) time.Time {
					return time.Date(c.day[0], time.Month(c.day[1]), c.day[2], h, m, sec, 0, time.FixedZone("pre", int(c.preShift/time.Second)))
				}
				probes := []struct {
					name string
					at   time.Time
					on   bool
				}{
					{"05:59:59 local", local(5, 59, 59), false},
					{"06:00 local", local(6, 0, 0), true},
					{"09:29:59 local", local(9, 29, 59), true},
					{"09:30 local", local(9, 30, 0), false},
					{"the pre-change equivalent of 06:00", preEdge(6, 0, 0), inLocal(preEdge(6, 0, 0))},
					{"the pre-change equivalent of 09:29:59", preEdge(9, 29, 59), inLocal(preEdge(9, 29, 59))},
				}
				discriminating := 0
				for _, p := range probes[4:] {
					if inPre(p.at) != inLocal(p.at) {
						discriminating++
					}
				}
				if discriminating == 0 {
					t.Fatal("no probe tells the local-time meaning from the pre-change offset's")
				}
				sort.SliceStable(probes, func(i, j int) bool { return probes[i].at.Before(probes[j].at) })

				r := rs.New(t, k.setup(rs.Setup{Zone: "Europe/London", Start: c.start, MeterEvery: 30 * time.Second}))
				step := r.Params().StepW
				for _, p := range probes {
					r.Run(p.at.Sub(c.start) - r.Elapsed())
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
