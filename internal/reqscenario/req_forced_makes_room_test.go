package reqscenario_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// A forced run asked for while another load holds the site's room
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME,
// REQ-LIMITED-FORCED-RUN-001.C1): power drawn from spare sun makes way for it
// at once, a guaranteed draw never does, and each load says why.

// forcedBesideSecond runs the second load alone, drawing what it will, then
// plugs in the first under a site hard limit of limitW and asks for its forced
// run of forcedW watts.
func forcedBesideSecond(t *testing.T, limitW float64, second []rs.Window) (r *rs.Rig, had float64) {
	t.Helper()
	probe := rs.New(t, twoLoads(rs.Setup{}))
	volts := probe.Params().SiteLimitW / 60
	setup := twoLoads(rs.Setup{SecondDemands: second})
	setup.SiteHardLimitA = strconv.FormatFloat(limitW/volts, 'f', 6, 64)
	setup.Unplugged = true
	r = rs.New(t, setup)
	r.Second().Plug(true)
	// A guaranteed draw is tried with no sun, so all it draws is guaranteed.
	if second == nil {
		r.SetSurplus(20000)
	}
	r.Run(10 * time.Minute)
	had = r.Second().LevelW()
	r.Plug(true)
	r.Run(every)
	if err := r.AskForced(forcedW, time.Hour); err != nil {
		t.Fatal(err)
	}
	r.Run(time.Minute)
	return r, had
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME,
// REQ-LIMITED-FORCED-RUN-001.C1: the surplus load turns down, or off where what is left is below its floor,
// and the run starts within a minute.
func TestAForcedRunTurnsDownPowerDrawnFromSpareSun(t *testing.T) {
	t.Parallel()
	p := rs.New(t, twoLoads(rs.Setup{})).Params()
	for _, c := range []struct {
		name   string
		limitW float64
		left   float64
	}{
		{"positive: room to turn down into", forcedW + p.FloorW + 1150, p.FloorW + 1150},
		{"boundary: its floor fits exactly", forcedW + p.FloorW, p.FloorW},
		{"boundary: one watt short of its floor", forcedW + p.FloorW - 1, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, had := forcedBesideSecond(t, c.limitW, nil)
			if had <= c.left {
				t.Fatalf("the other load drew %v W before the run, want more than %v W", had, c.left)
			}
			if run, other := r.LevelW(), r.Second().LevelW(); run != forcedW || other != c.left {
				t.Errorf("the run is at %v W and the other load at %v W (%q, %q), want %v W and %v W", run, other, r.Reason(), r.Second().Reason(), forcedW, c.left)
			}
			want := "Turned down to make room for car's forced run."
			if c.left == 0 {
				want = "to make room for car's forced run."
			}
			if got := r.Second().Reason(); !strings.Contains(got, want) && !strings.Contains(got, "car's forced run is using the power") {
				t.Errorf("the load that gave way says %q, want it to name the run", got)
			}
		})
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME,
// REQ-LIMITED-FORCED-RUN-001.C1: a guaranteed draw is not touched: the run takes what is left, or waits, and
// says which load holds the room and what ends the wait.
func TestAForcedRunLeavesAGuaranteedDrawAlone(t *testing.T) {
	t.Parallel()
	p := rs.New(t, twoLoads(rs.Setup{})).Params()
	for _, c := range []struct {
		name   string
		limitW float64
		run    float64
		want   string
	}{
		{"near-miss: the run is limited", forcedW + p.FloorW + 460, p.FloorW + 460, "is drawing power its schedule guarantees. It can draw more when that ends."},
		{"boundary: its floor fits exactly", forcedW + p.FloorW, p.FloorW, "is drawing power its schedule guarantees. It can draw more when that ends."},
		{"boundary: one watt short", forcedW + p.FloorW - 1, 0, "is drawing power its schedule guarantees. It can start when that ends."},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, had := forcedBesideSecond(t, c.limitW, []rs.Window{allowanceAllDay(forcedW, 0)})
			if had != forcedW {
				t.Fatalf("the other load drew %v W before the run, want its guaranteed %v W", had, forcedW)
			}
			r.Run(10 * time.Minute)
			if run, other := r.LevelW(), r.Second().LevelW(); run != c.run || other != forcedW {
				t.Errorf("the run is at %v W and the other load at %v W, want %v W and %v W", run, other, c.run, forcedW)
			}
			if got := r.Reason(); !strings.Contains(got, c.want) {
				t.Errorf("the run says %q, want %q", got, c.want)
			}
		})
	}
}
