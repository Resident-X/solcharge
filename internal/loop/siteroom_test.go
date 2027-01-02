package loop_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/simsite"
)

const twoSolar = "    - {load: car, demand: car solar}\n    - {load: van, demand: van solar}\n"

// limitedPair is the car over the van on surplus, on a site with a hard limit
// of the watts given and ample solar.
func limitedPair(t *testing.T, limitW float64) *pair {
	t.Helper()
	text := strings.Replace(fixture, "hard_limit_a: 40", "hard_limit_a: "+strconv.FormatFloat(limitW/230, 'f', 4, 64), 1)
	p := newPairOn(t, text+van, daytime("car solar", "car")+daytime("van solar", "van"), "", twoSolar)
	p.site.SetHouse(simsite.Constant(500))
	p.site.SetSolar(simsite.Constant(12000))
	p.loop.Start()
	return p
}

// run runs the pair for d with the meter reading every 5 s, failing if the two
// loads' commands together pass limitW, and gives the two draws then.
func (p *pair) within(t *testing.T, d time.Duration, limitW float64) (car, van float64) {
	t.Helper()
	from := p.clock.Now()
	stop := p.site.Meter(5*time.Second, func(site.Reading) { p.loop.Measured() })
	p.clock.Advance(d)
	stop()
	cmds := map[time.Time]float64{}
	for _, n := range []string{"car", "van"} {
		for _, x := range p.rec[n].decisions() {
			if x.at.After(from) {
				cmds[x.at] += x.cmd.W()
			}
		}
	}
	for at, w := range cmds {
		if w > limitW+0.5 {
			t.Errorf("at %v the loads are commanded %v W together, above the site's hard limit of %v W", at, w, limitW)
		}
	}
	return p.car.Report().Draw.Value, p.van.Report().Draw.Value
}

// last is the latest observation's level and reason of the load.
func (p *pair) last(name string) (string, string) {
	o := p.obs[len(p.obs)-1]
	for _, l := range o.Loads {
		if l.Name == name {
			return string(l.State), l.Reason
		}
	}
	return "", ""
}

// REQ-LOSS-BY-CONSTRAINT-001.C1, DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME:
// two loads on surplus for both under a hard limit below the sum of their
// maxima (4600 W each) both settle drawing, the lower-ranked at the highest
// level that fits; one control step below its floor (1380 W) of room it is off
// and the reason names the site's hard limit; exactly its floor it runs there.
func TestTheLowerRankedLoadTakesWhatTheHardLimitLeaves(t *testing.T) {
	for _, c := range []struct {
		name   string
		limitW float64
		van    float64
	}{
		{"positive: room well above the floor", 4600 + 2300, 2300},
		{"near-miss: room one step below the floor", 4600 + 1380 - 115, 0},
		{"boundary: room exactly the floor", 4600 + 1380, 1380},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := limitedPair(t, c.limitW)
			car, vanW := p.within(t, 10*time.Minute, c.limitW)
			p.loop.Stop()
			if car != 4600 || vanW != c.van {
				t.Fatalf("the loads settled at %v W and %v W, want 4600 W and %v W", car, vanW, c.van)
			}
			state, reason := p.last("van")
			if !strings.Contains(reason, "site's hard limit") {
				t.Errorf("the van (%s) says %q, want the site's hard limit named", state, reason)
			}
		})
	}
}

// limitedPairWith is limitedPair with the demands, forced runs and priority
// given.
func limitedPairWith(t *testing.T, limitW float64, demands, forced, priority string) *pair {
	t.Helper()
	text := strings.Replace(fixture, "hard_limit_a: 40", "hard_limit_a: "+strconv.FormatFloat(limitW/230, 'f', 4, 64), 1)
	p := newPairOn(t, text+van, demands, forced, priority)
	p.site.SetHouse(simsite.Constant(500))
	p.site.SetSolar(simsite.Constant(12000))
	p.loop.Start()
	return p
}

// forcedRun is a run of 4600 W of the load from the time given.
func forcedRun(load, from string) string {
	return "    - name: run " + load + "\n      load: " + load + "\n      days: [mon]\n      from: \"" + from + "\"\n      until: \"17:00\"\n      power_w: 4600\n"
}

// window is daytime from the time given.
func window(name, loadName, from string) string {
	return strings.Replace(daytime(name, loadName), `"09:00"`, `"`+from+`"`, 1)
}

// REQ-LOSS-BY-CONSTRAINT-001.C1, DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME:
// the settled levels are the same whichever load drew first. The lower-ranked
// van draws alone, then the car's demand begins: the van gives way after the
// give-way time, no sooner, and the two settle as when they start together.
func TestTheSettledLevelsDoNotDependOnWhoDrewFirst(t *testing.T) {
	const limit = 4600 + 2300
	p := limitedPairWith(t, limit, window("car solar", "car", "11:10")+daytime("van solar", "van"), "", twoSolar)
	if car, vanW := p.within(t, 9*time.Minute, limit); car != 0 || vanW != 4600 {
		t.Fatalf("before the car's demand the loads draw %v W and %v W, want 0 and 4600", car, vanW)
	}
	// Short of the give-way time the van keeps its level and the car waits.
	car, vanW := p.within(t, 90*time.Second, limit)
	if vanW != 4600 || car > 2300 {
		t.Errorf("just after the car's demand begins the loads draw %v W and %v W, want the van kept at 4600", car, vanW)
	}
	if _, reason := p.last("car"); !strings.Contains(reason, "give way") {
		t.Errorf("while it waits the car says %q, want the load it waits for to give way named", reason)
	}
	car, vanW = p.within(t, 15*time.Minute, limit)
	p.loop.Stop()
	if car != 4600 || vanW != 2300 {
		t.Errorf("the loads settled at %v W and %v W, want 4600 and 2300", car, vanW)
	}
}

// REQ-GUARANTEED-DRAW-FIRST-001.C2, DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME:
// a forced run on either load under the hard limit has its power first; the
// other load follows the surplus at the highest level beside it and stays,
// off one control step below its floor and on at exactly its floor.
func TestAForcedRunAndASurplusLoadShareTheHardLimit(t *testing.T) {
	for _, c := range []struct {
		name   string
		runs   string
		limitW float64
		follow float64
	}{
		{"positive: run on the lower-ranked load", "van", 4600 + 2300, 2300},
		{"near-miss: a step below the follower's floor", "van", 4600 + 1380 - 115, 0},
		{"boundary: exactly the follower's floor", "van", 4600 + 1380, 1380},
		{"positive: run on the higher-ranked load", "car", 4600 + 2300, 2300},
		{"near-miss: run on the higher, a step below the floor", "car", 4600 + 1380 - 115, 0},
		{"boundary: run on the higher, exactly the floor", "car", 4600 + 1380, 1380},
	} {
		t.Run(c.name, func(t *testing.T) {
			follower := "car"
			if c.runs == "car" {
				follower = "van"
			}
			priority := "    - {load: " + c.runs + ", demand: run " + c.runs + "}\n" + twoSolar
			p := limitedPairWith(t, c.limitW, daytime("car solar", "car")+daytime("van solar", "van"),
				"  forced_runs:\n"+forcedRun(c.runs, "11:01"), priority)
			car, vanW := p.within(t, 15*time.Minute, c.limitW)
			got := map[string]float64{"car": car, "van": vanW}
			if got[c.runs] != 4600 || got[follower] != c.follow {
				t.Fatalf("the run draws %v W and the follower %v W, want 4600 and %v", got[c.runs], got[follower], c.follow)
			}
			// It stays there, give-way time after give-way time.
			car, vanW = p.within(t, 20*time.Minute, c.limitW)
			p.loop.Stop()
			got = map[string]float64{"car": car, "van": vanW}
			if got[c.runs] != 4600 || got[follower] != c.follow {
				t.Errorf("later the run draws %v W and the follower %v W, want 4600 and %v", got[c.runs], got[follower], c.follow)
			}
		})
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a forced run asked while a
// load draws surplus turns it down to what is left beside the run, and off
// where that is below its floor.
func TestAForcedRunAskedSecondTurnsTheSurplusLoadDown(t *testing.T) {
	for _, c := range []struct {
		name       string
		limitW     float64
		car, other float64
	}{
		{"the surplus load turns down", 4600 + 2300, 2300, 4600},
		{"what is left is below its floor", 4600 + 1150, 0, 4600},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := limitedPairWith(t, c.limitW, daytime("car solar", "car"), "  forced_runs:\n"+forcedRun("van", "11:10"),
				"    - {load: van, demand: run van}\n    - {load: car, demand: car solar}\n")
			if car, _ := p.within(t, 9*time.Minute, c.limitW); car != 4600 {
				t.Fatalf("before the run the car draws %v W, want 4600", car)
			}
			car, vanW := p.within(t, 20*time.Minute, c.limitW)
			p.loop.Stop()
			if car != c.car || vanW != c.other {
				t.Errorf("the car draws %v W and the run %v W, want %v and %v", car, vanW, c.car, c.other)
			}
		})
	}
}

// OBL-USABILITY-001.C3, DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: the
// preview of a forced run beside a load drawing surplus counts the room that
// load would give up.
func TestAForcedRunPreviewCountsTheSurplusLoadTurningDown(t *testing.T) {
	const limit = 4600 + 2300
	p := limitedPairWith(t, limit, daytime("car solar", "car"), "", "    - {load: car, demand: car solar}\n")
	if car, _ := p.within(t, 9*time.Minute, limit); car != 4600 {
		t.Fatalf("the car draws %v W, want 4600", car)
	}
	got, err := p.loop.PreviewRequest("van", request.Request{Kind: request.Forced, W: 4600, For: time.Hour})
	p.loop.Stop()
	if err != nil || got.Limit.Holds() {
		t.Errorf("the preview says %+v (%v), want the run at its full power", got.Limit, err)
	}
}

// REQ-LOSS-BY-CONSTRAINT-001.C1, REQ-MISSED-SURPLUS-001.C1: what the reason
// names follows what holds the load: its own maximum with room to spare and
// with room exactly its maximum, the lack of surplus with none, and the site's
// hard limit where its maximum is set by the site's limit, the surplus it
// misses then counted to its own maximum.
func TestTheReasonNamesWhatHoldsTheLoad(t *testing.T) {
	for _, c := range []struct {
		name    string
		limitW  float64
		solarW  float64
		want    string
		notWant string
	}{
		{"near-miss: at its own maximum with room to spare", 12000, 12000, "full draw", "site's hard limit"},
		{"boundary: room exactly its maximum", 9200, 12000, "full draw", "site's hard limit"},
		{"near-miss: no surplus", 4600 + 1150, 500, "surplus", "site's hard limit"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := limitedPair(t, c.limitW)
			p.site.SetSolar(simsite.Constant(c.solarW))
			p.within(t, 10*time.Minute, c.limitW)
			p.loop.Stop()
			_, reason := p.last("van")
			if !strings.Contains(reason, c.want) || strings.Contains(reason, c.notWant) {
				t.Errorf("the van says %q, want %q named and not %q", reason, c.want, c.notWant)
			}
		})
	}
}

// REQ-LOSS-BY-CONSTRAINT-001.C1, REQ-MISSED-SURPLUS-001.C1: a load whose
// maximum is set by the site's hard limit, not its own, names that limit and
// has the surplus it misses counted up to its own maximum of 4600 W.
func TestAMaximumSetByTheSiteLimitNamesItAndCountsToTheOwnMaximum(t *testing.T) {
	const limit = 16 * 230
	p := limitedPairWith(t, limit, daytime("car solar", "car"), "", "    - {load: car, demand: car solar}\n")
	if car, _ := p.within(t, 70*time.Minute, limit); car != limit {
		t.Fatalf("the car draws %v W, want the site's %v W", car, float64(limit))
	}
	p.loop.Stop()
	if _, reason := p.last("car"); !strings.Contains(reason, "site's hard limit") {
		t.Errorf("the car says %q, want the site's hard limit named", reason)
	}
	// Seventy minutes of ample surplus, the car 920 W short of its own
	// maximum: about a kilowatt-hour of it is counted as missed.
	missed := p.obs[len(p.obs)-1].Loads[0].Energy.TotalLosses.MissedByBinding[core.BindingSiteHardLimit]
	if missed < 850 || missed > 1100 {
		t.Errorf("the surplus counted as missed against the site's hard limit is %.0f Wh, want about 1 kWh", missed)
	}
}

// REQ-START-SUSTAINED-001.C2, REQ-LOSS-BY-CONSTRAINT-001.C1: after surplus
// for both has lasted under the hard limit, a load that becomes available
// starts at once at the highest level that fits, without waiting for the
// surplus to last again; a step below its floor it does not start.
func TestALoadBecomingAvailableStartsAtOnceInTheRoomLeft(t *testing.T) {
	for _, c := range []struct {
		name   string
		limitW float64
		van    float64
	}{
		{"positive: room well above its floor", 4600 + 2300, 2300},
		{"near-miss: a step below its floor", 4600 + 1380 - 115, 0},
		{"boundary: exactly its floor", 4600 + 1380, 1380},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := limitedPairWith(t, c.limitW, daytime("car solar", "car")+window("van solar", "van", "11:10"), "", twoSolar)
			if car, vanW := p.within(t, 9*time.Minute, c.limitW); car != 4600 || vanW != 0 {
				t.Fatalf("before its demand begins the loads draw %v W and %v W, want 4600 and 0", car, vanW)
			}
			_, vanW := p.within(t, 90*time.Second, c.limitW)
			p.loop.Stop()
			if vanW != c.van {
				t.Errorf("half a minute after its demand begins the van draws %v W, want %v", vanW, c.van)
			}
		})
	}
}

// REQ-START-SUSTAINED-001.C2, DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME:
// the same for a load whose device reports unavailable while its demand is in
// force, as a car not plugged in: once it reports available it starts at the
// highest level that fits, sooner than surplus would have to last again (the
// start time of 2 minutes), and a step below its floor it does not start.
func TestAnUnavailableLoadStartsAtOnceWhenItBecomesAvailable(t *testing.T) {
	for _, c := range []struct {
		name   string
		limitW float64
		van    float64
	}{
		{"positive: room well above its floor", 4600 + 2300, 2300},
		{"near-miss: a step below its floor", 4600 + 1380 - 115, 0},
		{"boundary: exactly its floor", 4600 + 1380, 1380},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := limitedPairWith(t, c.limitW, daytime("car solar", "car")+daytime("van solar", "van"), "", twoSolar)
			p.van.Set(func(r *load.Report) { r.Available = false })
			if car, vanW := p.within(t, 9*time.Minute, c.limitW); car != 4600 || vanW != 0 {
				t.Fatalf("while the van is unavailable the loads draw %v W and %v W, want 4600 and 0", car, vanW)
			}
			p.van.Set(func(r *load.Report) { r.Available = true })
			car, vanW := p.within(t, 30*time.Second, c.limitW)
			p.loop.Stop()
			if car != 4600 || vanW != c.van {
				t.Errorf("half a minute after it becomes available the loads draw %v W and %v W, want 4600 and %v", car, vanW, c.van)
			}
		})
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a forced run that has turned
// a surplus load down keeps its power when the surplus then goes.
func TestAForcedRunRisesIntoTheRoomASurplusLoadLeaves(t *testing.T) {
	const limit = 4600 + 2300
	p := limitedPairWith(t, limit, daytime("car solar", "car"), "  forced_runs:\n"+forcedRun("van", "11:10"),
		"    - {load: van, demand: run van}\n    - {load: car, demand: car solar}\n")
	p.within(t, 9*time.Minute, limit)
	if car, vanW := p.within(t, 10*time.Minute, limit); car != 2300 || vanW != 4600 {
		t.Fatalf("beside the car the run is at %v W and the car %v W, want 4600 and 2300", vanW, car)
	}
	p.site.SetSolar(simsite.Constant(500))
	_, vanW := p.within(t, 20*time.Minute, limit)
	p.loop.Stop()
	if vanW != 4600 {
		t.Errorf("with the surplus gone the run draws %v W, want its full 4600 W", vanW)
	}
}
