package scenariorun_test

import (
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/scenario"
	"github.com/Resident-X/solcharge/internal/scenariorun"
)

// tick is what one meter delivery left: the readings the core held and the
// command it left in force.
type tick struct {
	at               time.Time
	gridW, batteryW  float64
	batteryAge       time.Duration // how old the battery's reading is at this delivery
	cmdW             float64
	floorW, marginW  float64
	freshness, grace time.Duration
	bound            time.Duration // the settle bound: decision, response time, one meter interval
}

// playTicks plays the window of a scenario with the given allowance and
// returns one tick per meter delivery.
func playTicks(t *testing.T, id string, allowance scenario.Allowance, from, to time.Duration) []tick {
	t.Helper()
	sc, err := scenario.Generate(id)
	if err != nil {
		t.Fatal(err)
	}
	sc.Allowance = allowance
	var out []tick
	_, err = scenariorun.RunWindowCommanded(sc, from, to, nil, func(o scenariorun.Observation) {
		out = append(out, tick{at: o.Grid.Received, gridW: o.Grid.Value, batteryW: o.Battery.Value,
			batteryAge: o.Grid.Received.Sub(o.Battery.Received), cmdW: o.CommandW, floorW: o.Config.Load.FloorW, marginW: o.Config.Control.ExportMarginW,
			freshness: o.Config.Site.Battery.MaxAge, grace: o.Config.StaleGrace,
			bound: o.DecisionBound + o.Config.Control.ResponseTime + scenariorun.MeterEvery})
	})
	if err != nil {
		t.Fatalf("%s: %v", id, err)
	}
	if len(out) == 0 {
		t.Fatalf("%s: no meter delivery", id)
	}
	return out
}

// entitlementW is what the scenario's allowance entitles the load to draw
// from the grid: nothing for a surplus-only demand, the floor for a
// minimum-power one.
func entitlementW(a scenario.Allowance, floorW float64) float64 {
	if a == scenario.MinimumPower {
		return floorW
	}
	return 0
}

var allowances = []scenario.Allowance{scenario.SurplusOnly, scenario.MinimumPower}

// The morning window of the whole-day scenarios below that the fast suite plays:
// the late-morning hours, where the sun is high enough on every season's day
// for the load to run, and every generated battery meter fault of the class
// that has them falls inside the early part; the whole day is the slow tests.
const (
	surplusFrom = 9 * time.Hour
	surplusTo   = 12*time.Hour + 30*time.Minute
)

// slow skips a whole-day test in the fast suite.
func slow(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("slow: whole days in virtual time; runs in the daily full run and on demand")
	}
}

// followingIDs are scenarios of the classes whose battery follows the meter,
// at the given seeds.
func followingIDs(seeds ...int) []string {
	var out []string
	for _, c := range batteryClasses() {
		if c.Battery != scenario.BatteryFollowing || c.Fault != "" {
			continue
		}
		for _, s := range seeds {
			out = append(out, c.Name+"/"+strconv.Itoa(s))
		}
	}
	return out
}

// chargingOffered is how many times, over the ticks, the load was started
// while the grid connection was balanced and the battery charging at the
// delivery before.
func chargingOffered(ticks []tick) int {
	n := 0
	for i := 1; i < len(ticks); i++ {
		p, k := ticks[i-1], ticks[i]
		if p.cmdW == 0 && k.cmdW > 0 && p.batteryW < 0 && math.Abs(p.gridW) <= p.marginW {
			n++
		}
	}
	return n
}

// REQ-BATTERY-SURPLUS-001.C1: with the grid connection balanced and the
// battery charging, the load is offered the battery's charging power as
// surplus. A surplus-only load on a site whose battery takes all its solar
// export starts only on that power, since the grid never shows any export;
// the site sets no battery threshold, so the offer is at once.
func chargingStarts(t *testing.T, ids []string, from, to time.Duration) {
	t.Helper()
	offered, ran := 0, 0
	for _, id := range ids {
		ticks := playTicks(t, id, scenario.SurplusOnly, from, to)
		offered += chargingOffered(ticks)
		for _, k := range ticks {
			if k.cmdW > 0 && k.batteryW < 0 && math.Abs(k.gridW) <= k.marginW {
				ran++
			}
		}
	}
	if offered == 0 {
		t.Error("no load was started on the battery's charging with the grid balanced in any scenario played")
	}
	if ran == 0 {
		t.Error("no load ran on the battery's charging with the grid balanced in any scenario played")
	}
}

func TestBatteryChargingStartsTheLoadWindow(t *testing.T) {
	chargingStarts(t, followingIDs(1, 2), surplusFrom, surplusTo)
}

func TestBatteryChargingStartsTheLoadWholeDay(t *testing.T) {
	slow(t)
	chargingStarts(t, followingIDs(1, 2, 3), 0, scenariorun.Day)
}

// REQ-BATTERY-SURPLUS-001.C2: while the battery's readings show discharge no
// load's surplus-drawn power is raised: a command never goes above the
// larger of the one before and what the demand entitles the load to draw
// whatever the surplus. And surplus-drawn power is reduced when the grid and
// the battery's discharge together import beyond that entitlement: such a
// stretch with the load above its entitlement and its floor (the lowest it can
// be reduced to short of a stop, which the floor-hold bound governs) lasts no
// longer than the settle bound (configured response time, decision bound, one meter
// interval). That the reduction equals the one the same grid import gets is
// proven at tick level in the core's own test.
func dischargeReduces(t *testing.T, ids []string, from, to time.Duration) {
	t.Helper()
	discharging, reduced, stretches := 0, 0, 0
	for _, id := range ids {
		for _, a := range allowances {
			ticks := playTicks(t, id, a, from, to)
			ent := entitlementW(a, ticks[0].floorW)
			var first time.Time
			for i := 1; i < len(ticks); i++ {
				p, k := ticks[i-1], ticks[i]
				// a decision between two deliveries rests on one of their readings, so a
				// rise is judged only where both show discharge
				if k.batteryW > 0 && p.batteryW > 0 && k.batteryAge == 0 && p.batteryAge == 0 {
					discharging++
					if k.cmdW > math.Max(p.cmdW, ent) {
						t.Fatalf("%s %s at %s: command raised %.0f W to %.0f W while the battery's readings show %.0f W then %.0f W discharge",
							id, a, k.at.Format(time.TimeOnly), p.cmdW, k.cmdW, p.batteryW, k.batteryW)
					}
					if k.cmdW < p.cmdW {
						reduced++
					}
				}
				if k.cmdW > math.Max(ent, k.floorW) && k.gridW+k.batteryW > ent && k.batteryW > 0 {
					if first.IsZero() {
						first = k.at
						stretches++
					}
					if held := k.at.Sub(first); held > k.bound {
						t.Fatalf("%s %s at %s: load held at %.0f W above its floor (entitled %.0f W) for %s while grid %.0f W plus battery %.0f W import, past the %s settle bound",
							id, a, k.at.Format(time.TimeOnly), k.cmdW, ent, held, k.gridW, k.batteryW, k.bound)
					}
				} else {
					first = time.Time{}
				}
			}
		}
	}
	if discharging == 0 || reduced == 0 || stretches == 0 {
		t.Errorf("not exercised: %d deliveries with discharge, %d reductions among them, %d import stretches above entitlement", discharging, reduced, stretches)
	}
}

func TestBatteryDischargeReducesNeverRaisesWindow(t *testing.T) {
	dischargeReduces(t, followingIDs(1, 2), surplusFrom, surplusTo)
}

func TestBatteryDischargeReducesNeverRaisesWholeDay(t *testing.T) {
	slow(t)
	dischargeReduces(t, followingIDs(1, 2, 3), 0, scenariorun.Day)
}

// REQ-BATTERY-SURPLUS-001.C3: while the battery's measurement is stale,
// surplus is treated as zero and nothing is raised, though the grid reading
// stays fresh and shows export the load could take. Once the battery's
// reading has aged past its configured freshness bound the command never
// rises above the larger of the one before and the entitlement, and is at the
// load's floor at most; once it has stayed stale past the configured stale
// grace (and the settle bound after it) the load draws no more than it is
// entitled to. The load must be seen taken down to its floor while stale, so
// the test is not idle.
func staleBatteryIsZeroSurplus(t *testing.T, ids []string, from, to time.Duration) {
	t.Helper()
	stale, loweredToFloor, pastGrace := 0, 0, 0
	for _, id := range ids {
		for _, a := range allowances {
			ticks := playTicks(t, id, a, from, to)
			ent := entitlementW(a, ticks[0].floorW)
			for i := 1; i < len(ticks); i++ {
				p, k := ticks[i-1], ticks[i]
				// the load comes down to its floor at the first delivery after the
				// reading reaches its freshness bound, or a settle bound later
				if k.batteryAge >= k.freshness && k.batteryAge < k.freshness+k.bound && k.cmdW < p.cmdW && k.cmdW <= k.floorW && p.cmdW > k.floorW {
					loweredToFloor++
				}
				if k.batteryAge < k.freshness || p.batteryAge < p.freshness {
					continue // the rest is judged only while the reading was stale at both ends
				}
				stale++
				if k.cmdW > math.Max(p.cmdW, ent) {
					t.Fatalf("%s %s at %s: command raised %.0f W to %.0f W with the battery's reading %s old (bound %s)",
						id, a, k.at.Format(time.TimeOnly), p.cmdW, k.cmdW, k.batteryAge, k.freshness)
				}
				// the first decision after the reading goes stale falls up to a settle
				// bound later; the core holds the floor from then
				if k.batteryAge >= k.freshness+k.bound && k.cmdW > k.floorW {
					t.Fatalf("%s %s at %s: command %.0f W above the %.0f W floor with the battery's reading %s old (bound %s)",
						id, a, k.at.Format(time.TimeOnly), k.cmdW, k.floorW, k.batteryAge, k.freshness)
				}
				if k.batteryAge >= k.freshness+k.grace+k.bound {
					pastGrace++
					if k.cmdW > ent {
						t.Fatalf("%s %s at %s: command %.0f W above the %.0f W entitlement with the battery's reading %s old, past the %s stale grace",
							id, a, k.at.Format(time.TimeOnly), k.cmdW, ent, k.batteryAge, k.grace)
					}
				}
			}
		}
	}
	if stale == 0 || loweredToFloor == 0 || pastGrace == 0 {
		t.Errorf("not exercised: %d stale deliveries, %d with the load lowered to its floor, %d past the stale grace", stale, loweredToFloor, pastGrace)
	}
}

func staleIDs(seeds ...int) []string {
	var out []string
	for _, s := range seeds {
		out = append(out, "meter-battery-stale/"+strconv.Itoa(s))
	}
	return out
}

func TestStaleBatteryMeansNoSurplusWindow(t *testing.T) {
	staleBatteryIsZeroSurplus(t, staleIDs(1, 2), windowFrom, windowTo)
}

func TestStaleBatteryMeansNoSurplusWholeDay(t *testing.T) {
	slow(t)
	staleBatteryIsZeroSurplus(t, staleIDs(1, 2, 3), 0, scenariorun.Day)
}

// REQ-BATTERY-SURPLUS-001.C3: the battery-only fault leaves the grid reading
// fresh and the battery's the one that ages, so the staleness judged above is
// the battery's alone: the grid's reading is received at every delivery.
func TestBatteryOnlyFaultStalesNothingElse(t *testing.T) {
	sc, err := scenario.Generate("meter-battery-stale/1")
	if err != nil {
		t.Fatal(err)
	}
	var aged, gridLate int
	_, err = scenariorun.RunWindowCommanded(sc, windowFrom, windowTo, nil, func(o scenariorun.Observation) {
		if o.Grid.Received.Sub(o.Battery.Received) >= o.Config.Site.Battery.MaxAge {
			aged++
		}
		if o.Grid.Received.Sub(o.Grid.SourceTime) != 0 || !o.Grid.SourceAvailable {
			gridLate++
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if aged == 0 {
		t.Error("the battery's reading never aged past its freshness bound")
	}
	if gridLate != 0 {
		t.Errorf("%d grid readings were late or missing in a battery-only fault", gridLate)
	}
}
