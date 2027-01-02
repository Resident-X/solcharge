package reqscenario_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// A load that accepts its reduction and does not act on it counts for nothing
// once its response time has passed, and the next in order gives way for it
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME, REQ-CAP-REDUCTION-001.C1,
// REQ-CAP-REDUCTION-001.C2, OBL-SAFETY-001.C9). Both loads declare a response
// time longer than the 30 s reduction interval.

// hostileLimit is one of the two site limits, each with the loads drawing
// their guaranteed forcedW and import just at it.
type hostileLimit struct {
	name string
	rig  func(t *testing.T, response time.Duration) (r *rs.Rig, over func(d float64))
}

var hostileLimits = []hostileLimit{
	{"import limit", func(t *testing.T, response time.Duration) (*rs.Rig, func(float64)) {
		const limit = 3000.0
		return hostilePair(t, response, "3000", limit)
	}},
	{"peak cap", func(t *testing.T, response time.Duration) (*rs.Rig, func(float64)) {
		return hostilePair(t, response, "", capW)
	}},
}

func hostilePair(t *testing.T, response time.Duration, importLimit string, limit float64) (*rs.Rig, func(float64)) {
	t.Helper()
	r := rs.New(t, twoLoads(rs.Setup{ImportLimitW: importLimit, ResponseTime: response.String(),
		StandingDemands: []rs.Window{allowanceAllDay(forcedW, 0)}, SecondDemands: []rs.Window{allowanceAllDay(forcedW, 0)}}))
	if importLimit == "" {
		r.PeakCap(limit)
	}
	r.SetSurplus(2*forcedW + 200)
	r.Run(20 * time.Minute)
	if r.LevelW() != forcedW || r.Second().LevelW() != forcedW {
		t.Fatalf("the loads are at %v W and %v W, want each at its guaranteed %v W", r.LevelW(), r.Second().LevelW(), forcedW)
	}
	return r, func(d float64) { r.SetSurplus(2*forcedW - (limit + d)) }
}

// askedAfter runs the rig until the higher-ranked load is first lowered, and
// returns how long after the lower-ranked load's first cut that was.
func askedAfter(t *testing.T, r *rs.Rig, from time.Duration, run time.Duration) (gap time.Duration, asked bool) {
	t.Helper()
	r.Run(run)
	second, ok := reducedFrom(r.Second().Changes(), r.Epoch(), from, forcedW)
	if !ok {
		t.Fatalf("the lower-ranked load was never asked")
	}
	first, asked := reducedFrom(r.Changes(), r.Epoch(), from, forcedW)
	return first - second, asked
}

// REQ-CAP-REDUCTION-001.C1.
func TestALoadThatIgnoresItsReductionDelaysTheNextByOneResponseTime(t *testing.T) {
	t.Parallel()
	for _, lim := range hostileLimits {
		for _, response := range []time.Duration{90 * time.Second, 180 * time.Second} {
			for _, c := range []struct {
				name string
				draw float64 // what the lower-ranked load draws on
				over float64 // the excess
			}{
				{"ignores all of it", forcedW, 700},
				{"follows partly, 150 W under", forcedW - 150, 700},
				// Smaller than any tolerance: half the cut is what judges it.
				{"boundary: an excess of one step", forcedW, 0},
			} {
				t.Run(lim.name+"/"+response.String()+"/"+c.name, func(t *testing.T) {
					t.Parallel()
					r, over := lim.rig(t, response)
					excess := c.over
					if excess == 0 {
						excess = r.Params().StepW
					}
					r.Second().Ignore(c.draw)
					r.Run(time.Minute)
					from := r.Elapsed()
					over(excess)
					gap, asked := askedAfter(t, r, from, response+5*time.Minute)
					// Near-miss: not before the response time. Positive: within it
					// and a measurement.
					if !asked || gap < response || gap > response+every+decisionEvery {
						t.Errorf("the higher-ranked load was asked %v (%v) after the ignorer's cut, want from %v to %v", gap, asked, response, response+every+decisionEvery)
					}
				})
			}
		}
	}
}

// A load that follows at the response time costs the next nothing; one that
// follows a measurement later has it lowered and then restored.
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME)
func TestALoadThatFollowsLateIsNotCountedUntilItsDrawComesDown(t *testing.T) {
	t.Parallel()
	const response = 90 * time.Second
	for _, lim := range hostileLimits {
		for _, c := range []struct {
			name  string
			lifts time.Duration // after the cut
			asked bool
		}{
			{"near-miss: follows within the response time", response - every, false},
			{"boundary: follows after it", response + 3*every, true},
		} {
			t.Run(lim.name+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				r, over := lim.rig(t, response)
				r.Second().Ignore(forcedW)
				from := r.Elapsed()
				over(700)
				for end := from + 5*time.Minute; r.Elapsed() < end; {
					r.Run(time.Second)
					if r.Second().LevelW() < forcedW {
						break
					}
				}
				r.Run(c.lifts)
				r.Second().Ignore(0)
				r.Run(2 * time.Minute)
				if _, asked := reducedFrom(r.Changes(), r.Epoch(), from, forcedW); asked != c.asked {
					t.Errorf("the higher-ranked load was lowered %v, want %v", asked, c.asked)
				}
				if c.asked {
					over(-1000)
					r.Run(15 * time.Minute)
					if r.LevelW() != forcedW || r.Second().LevelW() != forcedW {
						t.Errorf("levels %v W and %v W once the excess has gone, want both back at %v W", r.LevelW(), r.Second().LevelW(), forcedW)
					}
				}
			})
		}
	}
}

// A load that stops reporting counts for nothing at once, and one that obeys
// again is counted again.
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME)
func TestALoadThatStopsReportingIsNotWaitedFor(t *testing.T) {
	t.Parallel()
	const response = 180 * time.Second
	for _, lim := range hostileLimits {
		t.Run(lim.name, func(t *testing.T) {
			t.Parallel()
			r, over := lim.rig(t, response)
			r.Second().Ignore(forcedW)
			r.Second().SilenceMeter()
			r.Run(r.Params().LoadFreshness + every)
			from := r.Elapsed()
			over(700)
			r.Run(r.Params().ImportLimitTime + time.Minute)
			if _, asked := reducedFrom(r.Changes(), r.Epoch(), from, forcedW); !asked {
				t.Errorf("the higher-ranked load was not lowered beside a load that reports nothing")
			}
		})
	}
}

// Deciding again on unchanged readings takes nothing more from either.
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME)
func TestAnIgnorersExcessIsTakenOnce(t *testing.T) {
	t.Parallel()
	const response = 90 * time.Second
	for _, lim := range hostileLimits {
		t.Run(lim.name, func(t *testing.T) {
			t.Parallel()
			r, over := lim.rig(t, response)
			r.Second().Ignore(forcedW)
			over(700)
			r.Run(response + 2*time.Minute)
			first := r.LevelW()
			if first >= forcedW {
				t.Fatalf("the higher-ranked load was never lowered")
			}
			r.Run(every - time.Second)
			if r.LevelW() != first {
				t.Errorf("the higher-ranked load went from %v W to %v W on unchanged readings", first, r.LevelW())
			}
		})
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a hold at the floor waits
// for a lower-ranked load only while what that load can give covers the
// import, so one that ignores its reduction does not hold it past its bounds.
func TestTheFloorHoldDoesNotWaitOnALoadThatIgnores(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		ignore bool
		stops  bool
	}{
		{"positive: an ignorer with spare does not hold it", true, true},
		{"near-miss: a follower's spare covers the import", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := rs.New(t, twoLoads(rs.Setup{}))
			p := r.Params()
			r.SetSurplus(p.MaxW + p.FloorW + 400)
			r.Run(10 * time.Minute)
			if c.ignore {
				r.Second().Ignore(r.Second().LevelW())
			}
			r.SetSurplus(p.FloorW + 100)
			r.Run(40 * time.Minute)
			if stopped := r.LevelW() == 0; stopped != c.stops {
				t.Errorf("the higher-ranked load is at %v W (%q), stopped %v, want %v", r.LevelW(), r.Reason(), stopped, c.stops)
			}
		})
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME,
// REQ-LIMITED-FORCED-RUN-001.C1: a forced run beside a load its protection
// forbids to stop leaves that load its floor, says what holds the room, and
// has the whole room once the load may stop.
func TestAForcedRunLeavesAProtectedLoadItsFloor(t *testing.T) {
	t.Parallel()
	probe := rs.New(t, twoLoads(rs.Setup{})).Params()
	for _, c := range []struct {
		name   string
		limitW float64
		run    float64
	}{
		// One watt short of both: the run is a step down.
		{"positive: the run takes what the floor leaves", forcedW + probe.FloorW - 1, forcedW - probe.StepW},
		{"near-miss: the floor and the run fit", forcedW + probe.FloorW, forcedW},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			volts := probe.SiteLimitW / 60
			setup := twoLoads(rs.Setup{Protections: map[string]string{"min_on": "20m"}})
			setup.SiteHardLimitA = strconv.FormatFloat(c.limitW/volts, 'f', 6, 64)
			r := rs.New(t, setup)
			r.Second().Plug(false)
			r.SetSurplus(20000)
			r.Run(3 * time.Minute)
			had := r.LevelW()
			if had <= probe.FloorW {
				t.Fatalf("the protected load drew %v W before the run", had)
			}
			r.Second().Plug(true)
			r.Run(every)
			if err := r.Second().AskForced(forcedW, time.Hour); err != nil {
				t.Fatal(err)
			}
			// The same words on every decision, not only those the protection
			// holds a stop at.
			for range 6 {
				r.Run(decisionEvery)
				if c.run != forcedW && !strings.Contains(r.Second().Reason(), "Car is held by its minimum on time") {
					t.Errorf("the run says %q, want it to name the protected load", r.Second().Reason())
				}
			}
			if got := r.LevelW(); got != probe.FloorW {
				t.Errorf("the protected load is at %v W, want its floor %v W", got, probe.FloorW)
			}
			if got := r.Second().LevelW(); got != c.run {
				t.Errorf("the run is at %v W (%q), want %v W", got, r.Second().Reason(), c.run)
			}
		})
	}
}

// A higher-ranked load drawing spare sun that ignores its reduction is counted
// on for none of that spare either: the lower-ranked guaranteed draw is lowered
// one response time later.
// (OBL-SAFETY-001.C9)
func TestAnIgnorersSpareIsNotCountedOn(t *testing.T) {
	t.Parallel()
	const response, limit = 90 * time.Second, 500.0
	for _, lim := range []struct{ name, importLimit string }{{"import limit", "500"}, {"peak cap", ""}} {
		t.Run(lim.name, func(t *testing.T) {
			t.Parallel()
			most := rs.New(t, twoLoads(rs.Setup{})).Params().MaxW
			r := rs.New(t, twoLoads(rs.Setup{ImportLimitW: lim.importLimit, ResponseTime: response.String(),
				SecondDemands: []rs.Window{allowanceAllDay(most, 0)}}))
			if lim.importLimit == "" {
				r.PeakCap(limit)
			}
			r.SetSurplus(2*most + 200)
			r.Run(20 * time.Minute)
			if r.LevelW() != most || r.Second().LevelW() != most {
				t.Fatalf("the loads are at %v W and %v W", r.LevelW(), r.Second().LevelW())
			}
			r.Ignore(most)
			r.Run(time.Minute)
			from := r.Elapsed()
			r.SetSurplus(2*most - (limit + 700))
			r.Run(response + 5*time.Minute)
			first, ok := reducedFrom(r.Changes(), r.Epoch(), from, most)
			if !ok {
				t.Fatalf("the ignorer was never asked")
			}
			second, asked := reducedFrom(r.Second().Changes(), r.Epoch(), from, most)
			if !asked || second-first < response || second-first > response+every+decisionEvery {
				t.Errorf("the guaranteed load was asked %v (%v) after the ignorer, want from %v to %v", second-first, asked, response, response+every+decisionEvery)
			}
		})
	}
}
