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
	tolW             float64 // the configured tolerance around a command: within it a load is at its floor
	freshness, grace time.Duration
	bound            time.Duration // the settle bound: decision, response time, one meter interval
	response         time.Duration // the load's configured response time
	smooth           time.Duration // the configured smoothing span the core judges a spell's start over
}

// tickOf is the one place a meter delivery becomes a tick: every site that
// judges deliveries builds them here so the judges cannot diverge (the
// configured tolerance, floor, response time and smoothing span all come from
// the run's configuration).
func tickOf(o scenariorun.Observation) tick {
	return tick{at: o.Grid.Received, gridW: o.Grid.Value, batteryW: o.Battery.Value,
		batteryAge: o.Grid.Received.Sub(o.Battery.Received), cmdW: o.CommandW, floorW: o.Config.Load.FloorW,
		marginW: o.Config.Control.ExportMarginW, tolW: o.Config.Control.ToleranceW,
		freshness: o.Config.Site.Battery.MaxAge, grace: o.Config.StaleGrace,
		bound: o.DecisionBound + o.Config.Control.ResponseTime + scenariorun.MeterEvery, response: o.Config.Control.ResponseTime, smooth: o.Config.Site.Smooth}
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
		out = append(out, tickOf(o))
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

// Where the fast suite starts playing the whole-day scenarios below: the
// late-morning hour, where the sun is high enough on every season's day for the
// load to run. Each fast test plays only a short window from here, and the
// whole day is the slow tests.
const (
	surplusFrom = 9 * time.Hour
)

// slow skips a whole-day test in the fast suite.
func slow(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("slow: whole days in virtual time; runs in the daily full run and on demand")
	}
	// Each day has its own virtual clock and site, so these run beside each
	// other and beside the other whole-day tests.
	t.Parallel()
}

// followingIDs are scenarios of the classes whose battery follows the meter,
// at the given seeds.
func followingIDs(seeds ...int) []string {
	var out []string
	for _, c := range batteryClasses() {
		// A class with a battery policy states its own allowance in the standing
		// policy, which these tests' allowance override would contradict.
		if c.Battery != scenario.BatteryFollowing || c.Fault != "" || c.BatteryPolicy != scenario.NoBatteryPolicy {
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

// REQ-BATTERY-SURPLUS-001.C1: battery charging starts the load as surplus,
// over an hour.
func TestBatteryChargingStartsTheLoadWindow(t *testing.T) {
	chargingStarts(t, followingIDs(2), surplusFrom, surplusFrom+time.Hour)
}

// REQ-BATTERY-SURPLUS-001.C1: battery charging starts the load as surplus,
// over whole days.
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

// REQ-BATTERY-SURPLUS-001.C2: battery discharge reduces and never raises, over
// an hour.
func TestBatteryDischargeReducesNeverRaisesWindow(t *testing.T) {
	dischargeReduces(t, followingIDs(2), surplusFrom, surplusFrom+time.Hour)
}

// REQ-BATTERY-SURPLUS-001.C2: battery discharge reduces and never raises, over
// whole days.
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

// REQ-BATTERY-SURPLUS-001.C3: a stale battery measurement leaves no surplus,
// over two hours.
func TestStaleBatteryMeansNoSurplusWindow(t *testing.T) {
	staleBatteryIsZeroSurplus(t, staleIDs(1), 9*time.Hour, 11*time.Hour)
}

// REQ-BATTERY-SURPLUS-001.C3: a stale battery measurement leaves no surplus,
// over whole days.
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
// loadShows is the one place a command is compared with the load's floor:
// held is at or above the floor (and drawing), above is strictly over it.
func loadShows(cmdW, floorW float64) (held, above bool) {
	return cmdW > 0 && cmdW >= floorW, cmdW > floorW
}

// heldAtFloor is the floor-hold test: the load is on and its command is within
// the configured tolerance of the floor, either side. A load above that is on
// its way down and is judged by the reduction rule (aboveFloorSettle).
func heldAtFloor(k tick) bool {
	return k.cmdW > 0 && math.Abs(k.cmdW-k.floorW) <= k.tolW
}

// stopped is a stop: the load's command is zero or below the floor by more than
// the configured tolerance. A command above the floor plus tolerance is not.
func stopped(k tick) bool {
	return k.cmdW <= 0 || k.cmdW < k.floorW-k.tolW
}

// settledFlags marks each delivery settled when it is at least the load's
// configured response time since the command last changed; the first
// delivery of a run counts as settled.
func settledFlags(ticks []tick) []bool {
	out := make([]bool, len(ticks))
	var changed time.Time
	for i, k := range ticks {
		if i > 0 && ticks[i-1].cmdW != k.cmdW {
			changed = k.at
		}
		out[i] = changed.IsZero() || !k.at.Before(changed.Add(k.response))
	}
	return out
}

// spellOutlast judges a floor-held load from its own observed deliveries
// alone (REQ-FLOOR-HOLD-BOUND-001, DEC-FLOOR-HOLD-ENDS-ON-IMPORT-OR-TIME,
// REQ-BATTERY-SURPLUS-001.C4). Every delivery flows through one rule table.
// A delivery is "held" when the load is held at its floor (heldAtFloor: on, and
// within the configured tolerance of the floor, either side)
// with the grid importing beyond entitlement, and the entitlement is below
// the floor (an entitlement of the floor is no floor hold).
//
//	stretch  delivery                         settled?   effect
//	closed   held                             any        OPEN: start at this delivery, accrued 0
//	open     held                             any        stay open
//	open     held, previous delivery settled  settled    accrue the previous delivery's import beyond entitlement
//	open     held, either end unsettled       -          no accrual for that interval
//	open     below floor - tolerance / zero   settled    CLOSE (a stop)
//	open     grid not beyond entitlement      settled    CLOSE
//	open     above floor + tolerance          any        stay open, no accrual (the reduction rule judges it)
//	open     not held                         unsettled  nothing: neither accrues nor closes
//	closed   not held                         any        nothing
//
// An interval accrues import only when both the delivery that closes it and
// the previous delivery are settled and held at the floor: the core accrues
// unintended import only between fresh settled measurements, and an unsettled
// delivery still shows the previous draw settling (REQ-FLOOR-HOLD-BOUND-001,
// DEC-FLOOR-HOLD-ENDS-ON-IMPORT-OR-TIME). Nothing but a settled stop or the end of import beyond entitlement closes a stretch; a command change of any size or frequency opens, closes and resets nothing.
// The time bound runs from the opening delivery whether or not any delivery
// is settled. Outlast: the stretch reached its accrued-import bound
// (importBoundWh, zero: no bound) or its time bound at time t and is still
// held at a delivery later than t plus slack (floorHoldSlack: the stop
// allowance and the detection latency). It returns the outlasting delivery's
// index (-1 if none), the stretch's accrued Wh, and how many stretches opened.
func spellOutlast(ticks []tick, entW, importBoundWh float64, timeBound, slack time.Duration) (int, float64, int) {
	i, acc, n, _ := spellJudge(ticks, entW, importBoundWh, timeBound, slack)
	return i, acc, n
}

// floorHoldSlack is the time a floor-held load is allowed past the moment its
// floor-hold bound is reached (REQ-FLOOR-HOLD-BOUND-001,
// DEC-FLOOR-HOLD-ENDS-ON-IMPORT-OR-TIME), every term read from the run's
// configuration:
//   - the stop allowance: the decision bound (the core decides on a period),
//     the load's declared response time (the stop takes that long to show in
//     the load's draw) and one meter interval (the delivery that shows it);
//   - the detection latency: the core judges a spell to have begun only once
//     a full smoothing span of settled readings shows the shortfall (the
//     smoothing span), those readings being settled only a response time
//     after the load's last change, then pairs the site and load readings
//     over one more meter interval.
//
// t.bound already holds the stop allowance.
func floorHoldSlack(t tick) time.Duration {
	stop := t.bound
	detect := t.smooth + t.response + scenariorun.MeterEvery
	return stop + detect
}

// spellJudge is spellOutlast that also returns the smallest margin of any
// stretch: its deadline minus the time the load was seen stopped (the settled
// delivery that closed it) or minus the last delivery for a stretch still
// open at the end. A margin below zero is an outlast.
func spellJudge(ticks []tick, entW, importBoundWh float64, timeBound, slack time.Duration) (int, float64, int, time.Duration) {
	var start, deadline time.Time
	var acc float64
	open := false
	stretches := 0
	margin := time.Duration(math.MaxInt64)
	settled := settledFlags(ticks)
	for i, k := range ticks {
		held := heldAtFloor(k) && k.gridW > entW && entW < k.floorW
		switch {
		case held && !open:
			open, start, acc = true, k.at, 0
			deadline = start.Add(timeBound + slack)
			stretches++
		case held && settled[i] && settled[i-1]:
			p := ticks[i-1]
			acc += math.Max(0, math.Min(p.gridW, p.cmdW)-entW) * k.at.Sub(p.at).Hours()
			if importBoundWh > 0 && acc >= importBoundWh {
				if d := k.at.Add(slack); d.Before(deadline) {
					deadline = d
				}
			}
		case !held && settled[i] && (stopped(k) || !(k.gridW > entW && entW < k.floorW)):
			if open {
				margin = min(margin, deadline.Sub(k.at))
			}
			open = false
			continue
		}
		if held && open && k.at.After(deadline) {
			return i, acc, stretches, deadline.Sub(k.at)
		}
	}
	if open {
		margin = min(margin, deadline.Sub(ticks[len(ticks)-1].at))
	}
	return -1, acc, stretches, margin
}

// aboveFloorSettle judges the other half of REQ-BATTERY-SURPLUS-001.C4: a
// load above its floor with the grid importing beyond entitlement is reduced
// within the settle bound. The timer starts at the first delivery showing
// that; it resets only on a settled delivery that shows the load not above
// its floor or the grid not importing beyond entitlement (an unsettled
// delivery neither counts nor resets, so a command alternating floor and
// floor+1 W is never taken for a reduction). It returns the offending
// delivery (-1 if none) and how many deliveries showed the condition.
func aboveFloorSettle(ticks []tick, entW float64) (int, int) {
	var first time.Time
	seen := 0
	settled := settledFlags(ticks)
	for i, k := range ticks {
		_, above := loadShows(k.cmdW, math.Max(entW, k.floorW))
		if above && k.gridW > entW {
			seen++
			if first.IsZero() {
				first = k.at
			}
			if k.at.Sub(first) > k.bound {
				return i, seen
			}
		} else if settled[i] {
			first = time.Time{}
		}
	}
	return -1, seen
}

// REQ-BATTERY-SURPLUS-001.C4:
// TestSpellOutlastCatchesASpellPastItsBounds guards the judgement above with
// synthetic deliveries just inside and just beyond each bound.
func TestSpellOutlastCatchesASpellPastItsBounds(t *testing.T) {
	const every = 5 * time.Second
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	// n deliveries of a load at its 1000 W floor, the grid importing importW.
	spell := func(n int, importW float64) []tick {
		var out []tick
		for i := range n {
			out = append(out, tick{at: t0.Add(time.Duration(i) * every), gridW: importW, cmdW: 1000, floorW: 1000, tolW: 500, smooth: 30 * time.Second})
		}
		return out
	}
	// the slack is the stop allowance plus the detection latency (floorHoldSlack)
	slack := floorHoldSlack(tick{bound: 30 * time.Second, smooth: 30 * time.Second, response: 10 * time.Second})
	cases := []struct {
		name   string
		ticks  []tick
		impWh  float64
		bound  time.Duration
		outlas bool
	}{
		{"time bound, inside", spell(int((time.Minute+slack)/every)+1, 100), 0, time.Minute, false},
		{"time bound, beyond", spell(int((time.Minute+slack)/every)+2, 100), 0, time.Minute, true},
		// 720 W for 5 s is 1 Wh: ten deliveries reach 9 Wh, the eleventh 10 Wh
		{"import bound, inside", spell(11+int(slack/every), 720), 10, time.Hour, false},
		{"import bound, beyond", spell(11+int(slack/every)+1, 720), 10, time.Hour, true},
		{"no import beyond entitlement", spell(1000, 0), 10, time.Minute, false},
	}
	for _, c := range cases {
		i, _, n := spellOutlast(c.ticks, 0, c.impWh, c.bound, slack)
		if (i >= 0) != c.outlas {
			t.Errorf("%s: outlasted at delivery %d, want outlasted=%v", c.name, i, c.outlas)
		}
		if want := 1; c.name != "no import beyond entitlement" && n != want {
			t.Errorf("%s: %d stretches opened, want %d", c.name, n, want)
		}
	}
	// REQ-FLOOR-HOLD-BOUND-001: a command that moves by a watt every few
	// deliveries, the import staying beyond entitlement, never resets the stretch
	jitter := func(n int, every2 int) []tick {
		out := spell(n, 720)
		for i := range out {
			out[i].response = every
			out[i].cmdW += float64(i/every2 + 1) // a watt more each time it changes
		}
		return out
	}
	for _, every2 := range []int{1, 2, 3} {
		long := jitter(4*(11+int(slack/every))*every2, every2)
		if i, _, n := spellOutlast(long, 0, 10, time.Minute, slack); i < 0 || n != 1 {
			t.Errorf("jitter every %d deliveries: outlasted at %d, %d opened, want caught and 1", every2, i, n)
		}
		short := jitter(5, every2)
		if i, _, n := spellOutlast(short, 0, 10, time.Hour, slack); i >= 0 || n > 1 {
			t.Errorf("jitter every %d deliveries inside the bound: outlasted at %d, %d opened", every2, i, n)
		}
	}
	// a load genuinely stopped (below its floor once settled) closes the
	// stretch, and the next one accrues from zero: two stretches each inside
	// the import bound are never judged as one
	stopped := spell(10, 720) // nine intervals: 9 Wh against a 10 Wh bound
	stopped = append(stopped, spell(4, 720)...)
	for i := 10; i < 14; i++ {
		stopped[i].cmdW = 0 // below its floor
	}
	stopped = append(stopped, spell(11, 720)...)
	for i := range stopped {
		stopped[i].at = t0.Add(time.Duration(i) * every)
		stopped[i].response = every
	}
	if i, acc, n := spellOutlast(stopped, 0, 10, time.Hour, 0); i >= 0 || n != 2 || math.Abs(acc-9) > 1e-9 {
		t.Errorf("stopped load: outlasted at %d, %d opened, %.2f Wh, want none, 2 and 9 Wh", i, n, acc)
	}
	// an unsettled delivery neither accrues import nor ends the stretch: the
	// delivery of a command change costs the interval before it and the one after it, nothing more
	changing := spell(11, 720)
	for i := range changing {
		changing[i].response = every
	}
	for i := 5; i < len(changing); i++ {
		changing[i].cmdW++ // the command changes once, at delivery 5
	}
	if i, acc, n := spellOutlast(changing, 0, 100, time.Hour, 0); i >= 0 || n != 1 || math.Abs(acc-8) > 1e-9 {
		t.Errorf("unsettled delivery: outlasted at %d, %d opened, %.2f Wh, want none, 1 and 8 Wh", i, n, acc)
	}
	// a stretch that ends and begins again is judged from its second start
	two := append(spell(10, 100), spell(10, 0)...)
	two = append(two, spell(10, 100)...)
	for i := range two {
		two[i].at = t0.Add(time.Duration(i) * every)
	}
	if i, _, n := spellOutlast(two, 0, 0, time.Minute, slack); i >= 0 || n != 2 {
		t.Errorf("two short stretches: outlasted at %d, %d opened, want none outlasted and 2", i, n)
	}
}

// TestSpellOutlastRuleTable has one case per row of the rule table above
// spellOutlast (REQ-FLOOR-HOLD-BOUND-001, REQ-BATTERY-SURPLUS-001.C4).
func TestSpellOutlastRuleTable(t *testing.T) {
	const every = 5 * time.Second
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	mk := func(cmds, grids []float64) []tick {
		var out []tick
		for i := range cmds {
			out = append(out, tick{at: t0.Add(time.Duration(i) * every), gridW: grids[i], cmdW: cmds[i], floorW: 1000, tolW: 5, response: every, smooth: 0})
		}
		return out
	}
	rep := func(v float64, n int) []float64 {
		out := make([]float64, n)
		for i := range out {
			out[i] = v
		}
		return out
	}
	cat := func(parts ...[]float64) []float64 {
		var out []float64
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	// row: closed + held, unsettled, opens; time bound runs without any settled delivery.
	// A leading idle delivery, then the command changes on every delivery while import stays.
	var jc []float64
	for i := 0; i < 40; i++ {
		jc = append(jc, 1000+float64(i%2)) // alternating floor / floor+1 W
	}
	idle := mk(cat([]float64{0}, jc), cat([]float64{0}, rep(720, 40)))
	if i, acc, n := spellOutlast(idle, 0, 0, time.Minute, 0); i < 0 || n != 1 || acc != 0 {
		t.Errorf("jitter from the first delivery: outlasted at %d, %d opened, %.2f Wh, want caught, 1 and 0 Wh (open on unsettled, no accrual)", i, n, acc)
	}
	if i, _, n := spellOutlast(idle[:12], 0, 0, time.Minute, 0); i >= 0 || n != 1 {
		t.Errorf("jitter inside the time bound: outlasted at %d, %d opened, want none and 1", i, n)
	}
	// row: the above-floor settle path too: floor / floor+1 W alternation is never a reduction
	if i, seen := aboveFloorSettle(idle, 0); i < 0 || seen == 0 {
		t.Errorf("alternating floor/floor+1 W: settle bound caught at %d after %d above-floor deliveries, want caught", i, seen)
	}
	// row: above the floor plus tolerance is on its way down, not a floor hold:
	// import there opens no stretch (the reduction rule judges it)
	above := mk(rep(1100, 40), rep(720, 40))
	if i, acc, n := spellOutlast(above, 0, 1, time.Minute, 0); i >= 0 || n != 0 || acc != 0 {
		t.Errorf("above floor plus tolerance: outlasted at %d, %d opened, %.2f Wh, want none, 0 and 0", i, n, acc)
	}
	if i, seen := aboveFloorSettle(above, 0); i < 0 || seen == 0 {
		t.Errorf("above floor with import: settle bound caught at %d after %d deliveries, want caught", i, seen)
	}
	// and the load then reaching its floor opens the stretch at that delivery
	down := mk(cat(rep(1100, 10), rep(1000, 5)), rep(720, 15))
	if _, _, n := spellOutlast(down, 0, 0, time.Hour, 0); n != 1 {
		t.Errorf("reaching the floor from above: %d stretches, want 1", n)
	}
	// row: an unsettled opening delivery accrues nothing for the interval that
	// follows it; the interval accrues once both ends are settled
	// idle, then the load starts at delivery 1 (a change: unsettled until delivery 3);
	// the stretch opens at 1; intervals 1-2, 2-3 have an unsettled end and accrue
	// nothing; 3-4 and 4-5 accrue.
	op := mk(cat([]float64{0}, rep(1000, 5)), cat([]float64{0}, rep(720, 5)))
	for i := range op {
		op[i].response = 2 * every
	}
	want := 720 * 2 * every.Hours()
	if _, acc, n := spellOutlast(op, 0, 0, time.Hour, 0); n != 1 || math.Abs(acc-want) > 1e-9 {
		t.Errorf("accrual needs both ends settled: %d opened, %.4f Wh, want 1 and %.4f", n, acc, want)
	}
	// the unsettled opening delivery's interval does not push the stretch to its import bound
	if i, _, _ := spellOutlast(op, 0, want+0.001, time.Hour, 0); i >= 0 {
		t.Errorf("import bound not reached: outlasted at %d", i)
	}
	// row: held at exactly the floor is held (no exact-equality shortcut) and accrues once settled
	atFloor := mk(rep(1000, 20), rep(720, 20))
	if i, acc, _ := spellOutlast(atFloor, 0, 100, time.Hour, 0); i >= 0 || math.Abs(acc-19) > 1e-9 {
		t.Errorf("at the floor: outlasted at %d, %.2f Wh, want none and 19 Wh", i, acc)
	}
	// row: settled below-floor delivery closes; settled import-end closes; each restart accrues from zero
	for _, c := range []struct {
		name      string
		cmd, grid float64
	}{{"stop", 0, 720}, {"reduced below floor", 900, 720}, {"import ends", 1000, 0}} {
		cmds := cat(rep(1000, 6), rep(c.cmd, 3), rep(1000, 6))
		grids := cat(rep(720, 6), rep(c.grid, 3), rep(720, 6))
		ts := mk(cmds, grids)
		for i := range ts {
			ts[i].response = 0 // every delivery settled
		}
		if i, acc, n := spellOutlast(ts, 0, 8, time.Hour, 0); i >= 0 || n != 2 || math.Abs(acc-5) > 1e-9 {
			t.Errorf("%s then restart: outlasted at %d, %d opened, %.2f Wh, want none, 2 and 5 Wh", c.name, i, n, acc)
		}
	}
	// row: unsettled not-held deliveries close nothing (a dip below the floor right after a change)
	dip := mk(cat(rep(1000, 3), []float64{900}, rep(1000, 3)), rep(720, 7))
	if _, _, n := spellOutlast(dip, 0, 0, time.Hour, 0); n != 1 {
		t.Errorf("unsettled dip below the floor: %d stretches, want 1 (neither closes)", n)
	}
	// row: above floor + tolerance, settled, leaves the stretch open without accrual;
	// floor -> floor+tol+1 -> floor is ONE stretch and the time bound still fires
	var cyc []float64
	for i := 0; i < 40; i++ {
		if i%4 == 1 {
			cyc = append(cyc, 1006) // floor + tolerance + 1
		} else {
			cyc = append(cyc, 1000)
		}
	}
	cy := mk(cyc, rep(720, 40))
	for i := range cy {
		cy[i].response = 0 // every delivery settled
	}
	if i, _, n := spellOutlast(cy, 0, 0, time.Minute, 0); i < 0 || n != 1 {
		t.Errorf("floor / above-tolerance cycling: outlasted at %d, %d opened, want caught and 1", i, n)
	}
	// row: floor / floor+1 W alternating, all settled, is one stretch and is caught
	alt := mk(jc, rep(720, 40))
	for i := range alt {
		alt[i].response = 0
	}
	if i, _, n := spellOutlast(alt, 0, 0, time.Minute, 0); i < 0 || n != 1 {
		t.Errorf("floor / floor+1 W settled: outlasted at %d, %d opened, want caught and 1", i, n)
	}
	// boundary exactly at each bound: time bound 60 s, no slack
	hold := func(n int) []tick {
		ts := mk(rep(1000, n), rep(100, n))
		for i := range ts {
			ts[i].response = 0
		}
		return ts
	}
	if i, _, _ := spellOutlast(hold(13), 0, 0, time.Minute, 0); i >= 0 { // last delivery at exactly 60 s
		t.Errorf("exactly at the time bound: outlasted at %d, want none", i)
	}
	if i, _, _ := spellOutlast(hold(14), 0, 0, time.Minute, 0); i != 13 { // 65 s
		t.Errorf("just beyond the time bound: outlasted at %d, want 13", i)
	}
	// import bound: 720 W x 5 s = 1 Wh; 10 Wh reached at delivery 10
	imp := func(n int) []tick {
		ts := mk(rep(1000, n), rep(720, n))
		for i := range ts {
			ts[i].response = 0
		}
		return ts
	}
	if i, _, _ := spellOutlast(imp(11), 0, 10, time.Hour, 0); i >= 0 {
		t.Errorf("exactly at the import bound: outlasted at %d, want none", i)
	}
	if i, _, _ := spellOutlast(imp(12), 0, 10, time.Hour, 0); i != 11 {
		t.Errorf("just beyond the import bound: outlasted at %d, want 11", i)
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
	stretches, above := 0, 0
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
				ticks = append(ticks, tickOf(o))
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
			// the stop allowance plus the detection latency, from configuration
			slack := floorHoldSlack(ticks[0])
			i, acc, n, margin := spellJudge(ticks, ent, impWh, holdTime, slack)
			stretches += n
			t.Logf("margin %s %s: %s (slack %s, %d stretches)", id, a, margin, slack, n)
			if i >= 0 {
				t.Fatalf("%s %s at %s (delivery %d): load held at %.0f W with the grid importing %.0f W beyond entitlement %.0f W past the floor-hold bounds (%.1f Wh, %s) plus %s; the spell has accrued %.1f Wh",
					id, a, ticks[i].at.Format(time.TimeOnly), i, ticks[i].cmdW, ticks[i].gridW, ent, impWh, holdTime, slack, acc)
			}
			// above the floor, a load over entitlement is reduced within the settle bound
			j, seen := aboveFloorSettle(ticks, ent)
			above += seen
			if j >= 0 {
				k := ticks[j]
				t.Errorf("%s %s at %s: load held at %.0f W above its floor %.0f W with the grid importing %.0f W beyond entitlement %.0f W, past the %s settle bound",
					id, a, k.at.Format(time.TimeOnly), k.cmdW, k.floorW, k.gridW, ent, k.bound)
			}
		}
	}
	if stretches == 0 {
		t.Error("not exercised: no floor-hold stretch was judged in any scenario played")
	}
	if above == 0 {
		t.Error("not exercised: no delivery showed the load above its floor with the grid importing beyond entitlement")
	}
}

// REQ-BATTERY-SURPLUS-001.C4: a battery that does not yield causes no import
// beyond the floor-hold bounds, over an hour.
func TestNonYieldingBatteryBoundedImportWindow(t *testing.T) {
	noYieldBounded(t, noYieldIDs(1), surplusFrom, surplusFrom+time.Hour)
}

// REQ-BATTERY-SURPLUS-001.C4: a battery that does not yield causes no import
// beyond the floor-hold bounds, over whole days.
func TestNonYieldingBatteryBoundedImportWholeDay(t *testing.T) {
	slow(t)
	noYieldBounded(t, noYieldIDs(1, 2, 3, 4), 0, scenariorun.Day)
}

// TestHarnessTicksCarryTheConfiguredTolerance: the ticks the real run judges
// carry the configured tolerance and floor, so a floor / floor+1 W producer is
// one held stretch (REQ-BATTERY-SURPLUS-001.C4).
func TestHarnessTicksCarryTheConfiguredTolerance(t *testing.T) {
	ticks := playTicks(t, "battery-no-yield/1", scenario.SurplusOnly, surplusFrom, surplusFrom+time.Minute)
	k := ticks[0]
	if k.tolW <= 0 || k.floorW <= 0 {
		t.Fatalf("tolerance %.1f W, floor %.1f W: want both configured", k.tolW, k.floorW)
	}
	var alt []tick
	for i := range 40 {
		x := k
		x.at = k.at.Add(time.Duration(i) * 5 * time.Second)
		x.gridW, x.cmdW, x.response = 720, k.floorW+float64(i%2), 0
		alt = append(alt, x)
	}
	if i, _, n := spellOutlast(alt, 0, 0, time.Minute, 0); i < 0 || n != 1 {
		t.Errorf("floor / floor+1 W with the configured tolerance: outlasted at %d, %d opened, want caught and 1", i, n)
	}
}
