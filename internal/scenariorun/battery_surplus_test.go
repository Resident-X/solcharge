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
	response         time.Duration // the load's configured response time
	smooth           time.Duration // the configured smoothing span the core judges a spell's start over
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
			bound: o.DecisionBound + o.Config.Control.ResponseTime + scenariorun.MeterEvery, response: o.Config.Control.ResponseTime, smooth: o.Config.Site.Smooth})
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

// REQ-BATTERY-SURPLUS-001.C4: a battery that keeps charging at the same rate
// whatever the loads draw gives a surplus-only load no surplus, so the load
// drawing from the grid is held only within the configured floor-hold bounds
// and, above its floor, is reduced within the settle bound.
//
// spellOutlast finds the first delivery at which a spell of import beyond
// entitlement has outlasted its bounds: the spell's unintended import
// reaching importBoundWh (zero: no bound on import) or its length reaching
// timeBound, whichever comes first, plus slack. It returns the delivery's
// index, or -1 if every spell ended in time. A spell starts as the core's
// judgement starts it (REQ-BATTERY-SURPLUS-001.C4): at the first delivery
// with the load at or above its floor where the mean grid reading over the
// configured smoothing span up to that delivery shows import beyond
// entitlement. Only readings taken once the load's last change had taken
// effect count, the one taken as it changed not among them, and they must
// span the smoothing span; import before that does not count. It runs on while the load is held and the grid imports beyond
// entitlement. Each interval's import is that of the delivery that opened
// it, attributed to the load up to its own command, less what the demand
// entitles it to; a delivery at which the load was just reduced opens no
// spell.
func spellOutlast(ticks []tick, entW, importBoundWh float64, timeBound, slack time.Duration) (int, float64) {
	var start time.Time
	var acc float64
	var deadline time.Time
	for i, k := range ticks {
		in := k.cmdW > 0 && k.cmdW >= k.floorW && k.gridW > entW && entW < k.floorW // an entitlement of the floor is no floor hold
		if !in {
			start = time.Time{}
			continue
		}
		if start.IsZero() {
			// the core starts a spell on the mean over the smoothing span
			// from the readings taken once the last command had taken effect: the
			// one taken as it changed counts for nothing, and the rest must span
			// the smoothing span
			var sum float64
			var n int
			from := k.at.Add(-k.smooth)
			spans := false
			for j := i; j >= 0; j-- {
				if j > 0 && ticks[j-1].cmdW != ticks[j].cmdW || j > 1 && ticks[j-2].cmdW != ticks[j-1].cmdW {
					break
				}
				sum, n = sum+ticks[j].gridW, n+1
				if !ticks[j].at.After(from) {
					spans = true
					break
				}
			}
			if !spans {
				continue
			}
			if sum/float64(n) <= entW {
				continue
			}
			// the delivery that opens a spell is one the load was reduced at: the
			// import it shows is what the reduction is yet to meet, so a spell
			// accrues from the next delivery, the first with the load held
			if i > 0 && ticks[i-1].cmdW > k.cmdW {
				continue
			}
			start, acc = k.at, 0
			deadline = start.Add(timeBound + slack)
		} else {
			p := ticks[i-1]
			over := math.Max(0, math.Min(p.gridW, p.cmdW)-entW)
			acc += over * k.at.Sub(p.at).Hours()
		}
		if importBoundWh > 0 && acc >= importBoundWh {
			if d := k.at.Add(slack); d.Before(deadline) {
				deadline = d
			}
		}
		if k.at.After(deadline) {
			return i, acc
		}
	}
	return -1, 0
}

// TestSpellOutlastCatchesASpellPastItsBounds guards the judgement below with
// synthetic deliveries just inside and just beyond each bound.
func TestSpellOutlastCatchesASpellPastItsBounds(t *testing.T) {
	const every = 5 * time.Second
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	// n deliveries of a load at its 1000 W floor, the grid importing importW.
	spell := func(n int, importW float64) []tick {
		var out []tick
		for i := range n {
			out = append(out, tick{at: t0.Add(time.Duration(i) * every), gridW: importW, cmdW: 1000, floorW: 1000, smooth: 30 * time.Second})
		}
		return out
	}
	slack := 30 * time.Second
	// the smoothing span must be covered before a spell starts: six deliveries
	const warm = 6
	// six deliveries of export, then n of import: the smoothed mean shows
	// import only once the exports are out of the smoothing span
	late := func(n int) []tick {
		out := append(spell(6, -1000), spell(n, 100)...)
		for i := range out {
			out[i].at = t0.Add(time.Duration(i) * every)
		}
		return out
	}
	cases := []struct {
		name   string
		ticks  []tick
		impWh  float64
		bound  time.Duration
		outlas bool
	}{
		{"time bound, inside", spell(int((time.Minute+slack)/every)+1+warm, 100), 0, time.Minute, false},
		{"time bound, beyond", spell(int((time.Minute+slack)/every)+2+warm, 100), 0, time.Minute, true},
		// 720 W for 5 s is 1 Wh: ten deliveries reach 9 Wh, the eleventh 10 Wh
		{"import bound, inside", spell(11+int(slack/every)+warm, 720), 10, time.Hour, false},
		{"import bound, beyond", spell(11+int(slack/every)+1+warm, 720), 10, time.Hour, true},
		// import before the smoothing judgement does not count: the spell starts at
		// delivery 12, so delivery 30 is at its bound and 31 beyond (raw import
		// from delivery 6 would be beyond it at 25)
		{"time bound, import before the judgement, inside", late(31 - 6), 0, time.Minute, false},
		{"time bound, import after the judgement, beyond", late(32 - 6), 0, time.Minute, true},
		{"no import beyond entitlement", spell(1000, 0), 10, time.Minute, false},
	}
	for _, c := range cases {
		i, _ := spellOutlast(c.ticks, 0, c.impWh, c.bound, slack)
		if (i >= 0) != c.outlas {
			t.Errorf("%s: outlasted at delivery %d, want outlasted=%v", c.name, i, c.outlas)
		}
	}
	// a spell that ends and begins again is judged from its second start
	two := append(spell(10, 100), spell(10, 0)...)
	two = append(two, spell(10, 100)...)
	for i := range two {
		two[i].at = t0.Add(time.Duration(i) * every)
	}
	if i, _ := spellOutlast(two, 0, 0, time.Minute, slack); i >= 0 {
		t.Errorf("two short spells outlasted at delivery %d", i)
	}
}

// noYieldIDs are scenarios of the class whose battery keeps charging at its
// rate whatever the loads draw, at the given seeds.
func noYieldIDs(seeds ...int) []string {
	var out []string
	for _, s := range seeds {
		out = append(out, "battery-no-yield/"+strconv.Itoa(s))
	}
	return out
}

func noYieldBounded(t *testing.T, ids []string, from, to time.Duration) {
	t.Helper()
	spells := 0
	for _, id := range ids {
		for _, a := range allowances {
			sc, err := scenario.Generate(id)
			if err != nil {
				t.Fatal(err)
			}
			sc.Allowance = a
			var ticks []tick
			var impWh float64
			var holdTime time.Duration
			_, err = scenariorun.RunWindowCommanded(sc, from, to, nil, func(o scenariorun.Observation) {
				ticks = append(ticks, tick{at: o.Grid.Received, gridW: o.Grid.Value, batteryW: o.Battery.Value, cmdW: o.CommandW,
					floorW: o.Config.Load.FloorW, bound: o.DecisionBound + o.Config.Control.ResponseTime + scenariorun.MeterEvery,
					response: o.Config.Control.ResponseTime, smooth: o.Config.Site.Smooth})
				// the bounds come from the configuration the run decides with
				impWh, holdTime = o.Config.Control.FloorHoldImportWh, o.Config.Control.FloorHoldTime
			})
			if err != nil {
				t.Fatalf("%s: %v", id, err)
			}
			if len(ticks) == 0 {
				t.Fatalf("%s: no meter delivery", id)
			}
			ent := entitlementW(a, ticks[0].floorW)
			slack := ticks[0].bound
			if i, acc := spellOutlast(ticks, ent, impWh, holdTime, slack); i >= 0 {
				t.Fatalf("%s %s at %s (delivery %d): load held at %.0f W with the grid importing %.0f W beyond entitlement %.0f W past the floor-hold bounds (%.1f Wh, %s) plus %s; the spell has accrued %.1f Wh",
					id, a, ticks[i].at.Format(time.TimeOnly), i, ticks[i].cmdW, ticks[i].gridW, ent, impWh, holdTime, slack, acc)
			}
			// above the floor, a load over entitlement is reduced within the settle bound
			var first time.Time
			for _, k := range ticks {
				if k.cmdW > math.Max(ent, k.floorW) && k.gridW > ent {
					if first.IsZero() {
						first = k.at
						spells++
					}
					if held := k.at.Sub(first); held > k.bound {
						t.Errorf("%s %s at %s: load held at %.0f W above its floor %.0f W for %s with the grid importing %.0f W beyond entitlement %.0f W, past the %s settle bound",
							id, a, k.at.Format(time.TimeOnly), k.cmdW, k.floorW, held, k.gridW, ent, k.bound)
						break
					}
				} else {
					first = time.Time{}
				}
			}
			for _, k := range ticks {
				if k.cmdW >= k.floorW && k.cmdW > 0 && k.gridW > ent && ent < k.floorW {
					spells++ // a delivery in a spell: the test is not idle
				}
			}
		}
	}
	if spells == 0 {
		t.Error("not exercised: no load ran with the grid importing beyond entitlement in any scenario played")
	}
}

func TestNonYieldingBatteryBoundedImportWindow(t *testing.T) {
	noYieldBounded(t, noYieldIDs(1, 2), surplusFrom, surplusTo)
}

func TestNonYieldingBatteryBoundedImportWholeDay(t *testing.T) {
	slow(t)
	noYieldBounded(t, noYieldIDs(1, 2, 3, 4), 0, scenariorun.Day)
}
