package bench_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/bench"
	"github.com/Resident-X/solcharge/internal/scenario"
	"github.com/Resident-X/solcharge/internal/scenariorun"
)

var day0 = time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC)

func at(s int) time.Time { return day0.Add(time.Duration(s) * time.Second) }

func sec(n int) time.Duration { return time.Duration(n) * time.Second }

// heaterFacts is an on/off load of 2000 W with the given declared protections.
func heaterFacts(minOn, minOff time.Duration, maxStops int, period time.Duration) scenariorun.LoadFacts {
	return scenariorun.LoadFacts{Name: "heater", Kind: scenario.OnOff, FloorW: 2000, MaxW: 2000,
		MinOn: minOn, MinOff: minOff, MaxStops: maxStops, StopPeriod: period}
}

func chargerFacts(name string) scenariorun.LoadFacts {
	return scenariorun.LoadFacts{Name: name, Kind: scenario.Continuous, FloorW: 1380, MaxW: 4600}
}

func cmds(pairs ...int) []scenariorun.Command {
	var out []scenariorun.Command
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, scenariorun.Command{At: at(pairs[i]), W: float64(pairs[i+1])})
	}
	return out
}

// OBL-SAFETY-001.C6: the verdict counts a start within the
// declared minimum off time, a stop within the minimum on time and a stop
// beyond the limit on stops, exactly at the limit being within it, and not a
// stop a hard limit or a fault required; traces with each just inside and just
// outside.
func TestProtectionVerdictJudgesEachDeclaredProtectionAtItsBoundary(t *testing.T) {
	const on = 2000
	minOn, minOff := 600*time.Second, 900*time.Second
	const minOffS = 900
	cases := []struct {
		name string
		cmds []scenariorun.Command
		want []string // the violations' kinds, in order
	}{
		{"a start exactly at the minimum off time", cmds(1000, on, 1700, 0, 1700+900, on), nil},
		{"a start a second inside the minimum off time", cmds(1000, on, 1700, 0, 1700+899, on), []string{"start"}},
		{"a stop exactly at the minimum on time", cmds(1000, on, 1600, 0), nil},
		{"a stop a second inside the minimum on time", cmds(1000, on, 1599, 0), []string{"stop"}},
		{"a first start a second inside the minimum off time from the day start", cmds(minOffS-1, on), []string{"start"}},
		{"a first start exactly at the minimum off time from the day start", cmds(minOffS, on), nil},
		{"a first start long after the day start", cmds(5000, on), nil},
		{"a first start at once", cmds(5, on), []string{"start"}},
		{"commands to stay off are not stops", cmds(0, 0, 10, 0, 20, 0), nil},
		{"a repeated on command is not a start", cmds(1000, on, 1100, on, 1700, 0), nil},
	}
	for _, c := range cases {
		tr := scenariorun.MultiTrace{Start: at(0), Loads: []scenariorun.LoadFacts{heaterFacts(minOn, minOff, 0, 0)}, Commands: map[string][]scenariorun.Command{"heater": c.cmds}, Interval: sec(10)}
		var got []string
		for _, v := range bench.JudgeProtections(tr) {
			got = append(got, v.What)
		}
		if strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("%s: violations %v, want %v", c.name, got, c.want)
		}
	}

	// the limit on stops: at most two in an hour; the third inside the hour is
	// beyond it, a third exactly an hour after the first is not
	stops := func(third int) []scenariorun.Command {
		return cmds(0, on, 100, 0, 200, on, 300, 0, 400, on, third, 0)
	}
	for _, c := range []struct {
		name  string
		third int
		want  int
	}{{"a third stop a second inside the hour", 3599, 1}, {"a third stop exactly an hour after the first", 3600, 0}} {
		tr := scenariorun.MultiTrace{Loads: []scenariorun.LoadFacts{heaterFacts(0, 0, 2, time.Hour)}, Commands: map[string][]scenariorun.Command{"heater": stops(c.third + 100)}, Interval: sec(10)}
		if got := bench.JudgeProtections(tr); len(got) != c.want {
			t.Errorf("%s: %d violations %v, want %d", c.name, len(got), got, c.want)
		}
	}

	// a stop a fault required is not counted
	h := heaterFacts(minOn, minOff, 0, 0)
	h.ExcusedStops = []time.Time{at(599)}
	tr := scenariorun.MultiTrace{Loads: []scenariorun.LoadFacts{h}, Commands: map[string][]scenariorun.Command{"heater": cmds(0, on, 599, 0)}, Interval: sec(10)}
	if got := bench.JudgeProtections(tr); len(got) != 0 {
		t.Errorf("a stop a fault required was counted: %v", got)
	}
	// the words name the load, the time and the declared limit
	tr.Loads[0].ExcusedStops = nil
	w := bench.JudgeProtections(tr)[0].Words()
	for _, s := range []string{"heater", "00:09:59", "minimum on time of 10m0s"} {
		if !strings.Contains(w, s) {
			t.Errorf("the violation reads %q, lacks %q", w, s)
		}
	}
}

// shareTrace is two continuous loads, both available for the given ticks at the
// given surplus, A drawing a and B drawing b.
func shareTrace(n, surplus, a, b int, wa, wb int, cs map[string][]scenariorun.Command) scenariorun.MultiTrace {
	tr := scenariorun.MultiTrace{Loads: []scenariorun.LoadFacts{chargerFacts("car"), chargerFacts("van")}, Interval: sec(10), Allow: sec(160),
		Demands: []scenariorun.DemandFacts{
			{Demand: scenario.Demand{Load: "car", Name: "day", Allowance: scenario.SurplusOnly, Weight: wa}, Rank: 1},
			{Demand: scenario.Demand{Load: "van", Name: "day", Allowance: scenario.SurplusOnly, Weight: wb}, Rank: 1}},
		Commands: cs, Start: at(0), End: at(n * 10)}
	for i := 1; i <= n; i++ {
		tr.Ticks = append(tr.Ticks, scenariorun.Tick{At: at(i * 10), SurplusW: float64(surplus),
			Loads: []scenariorun.LoadTick{{DrawW: float64(a), Available: true}, {DrawW: float64(b), Available: true}}})
	}
	return tr
}

// REQ-GUARANTEED-DRAW-FIRST-001.C4: the verdict measures the split of the spare
// surplus against the configured weights within the configured tolerance, with
// traces just inside and just outside it, and counts a stop made in turn.
func TestShareVerdictJudgesSplitAtToleranceAndCountsRotation(t *testing.T) {
	const tol = 0.1
	cases := []struct {
		name   string
		a, b   int
		wa, wb int
		fail   bool
	}{
		{"an equal split", 2500, 2500, 1, 1, false},
		{"exactly at the tolerance", 3000, 2000, 1, 1, false},
		{"just outside the tolerance", 3010, 1990, 1, 1, true},
		{"a weighted split on its weights", 3300, 1700, 2, 1, false},
		{"a weighted split on equal shares", 2500, 2500, 2, 1, true},
	}
	for _, c := range cases {
		got := bench.JudgeShare(shareTrace(30, 5200, c.a, c.b, c.wa, c.wb, nil), tol)
		if len(got) != 1 || got[0].Judged != 30 {
			t.Fatalf("%s: splits %+v", c.name, got)
		}
		if got[0].Failed() != c.fail {
			t.Errorf("%s: share of A %.3f, wanted %.3f within %.2f: failed %v, want %v", c.name, got[0].ShareA, got[0].WantA, tol, got[0].Failed(), c.fail)
		}
	}
	// intervals that cannot be judged: the surplus below both floors, and a load
	// at its maximum (its share passes to the other)
	if got := bench.JudgeShare(shareTrace(30, 2000, 1000, 1000, 1, 1, nil), tol); got[0].Judged != 0 || got[0].Failed() {
		t.Errorf("surplus below both floors was judged: %+v", got[0])
	}
	if got := bench.JudgeShare(shareTrace(30, 9000, 4600, 3000, 1, 1, nil), tol); got[0].Judged != 0 {
		t.Errorf("a load at its maximum was judged: %+v", got[0])
	}
	// a stop while the surplus has covered both floors for longer than the
	// allowance is one made in turn; a stop just inside the allowance is not
	for _, c := range []struct {
		name string
		stop int
		want int
	}{{"a stop long after the surplus covered both floors", 300, 1}, {"a stop within the allowance", 120, 0}} {
		tr := shareTrace(60, 5200, 2600, 2600, 1, 1, map[string][]scenariorun.Command{"car": cmds(0, 2600, c.stop, 0, c.stop+20, 2600)})
		s := bench.JudgeShare(tr, tol)[0]
		if s.StopsInTurn != c.want || s.Failed() != (c.want > 0) {
			t.Errorf("%s: %d stops in turn, %d starts, want %d", c.name, s.StopsInTurn, s.StartsInTurn, c.want)
		}
	}
	// the words state the split, the configuration and the rotation
	w := bench.JudgeShare(shareTrace(30, 5200, 3300, 1700, 2, 1, nil), tol)[0].Words()
	for _, s := range []string{"car and van", "2:1", "66.0%", "tolerance 10.0 points", "0 stops"} {
		if !strings.Contains(w, s) {
			t.Errorf("the split reads %q, lacks %q", w, s)
		}
	}
}

// REQ-GUARANTEED-DRAW-FIRST-001.C4: a stop is made in turn when the surplus has
// covered both floors for longer than the allowance at any tick within one
// interval of the stop, not only the first: here the tick an interval before the
// stop has been covered for exactly the allowance, the stop tick for longer.
func TestShareTurnIsFoundBeyondTheFirstCandidateTick(t *testing.T) {
	// ticks start at 10s, so at the stop (180s) the tick at 170s has been covered
	// for 160s (the allowance) and the tick at 180s for 170s
	tr := shareTrace(60, 5200, 2600, 2600, 1, 1, map[string][]scenariorun.Command{"car": cmds(0, 2600, 180, 0, 200, 2600)})
	s := bench.JudgeShare(tr, 0.1)[0]
	if s.StopsInTurn != 1 || s.StartsInTurn != 1 || !s.Failed() {
		t.Errorf("%d stops in turn, %d starts in turn, failed %v; want 1, 1, true", s.StopsInTurn, s.StartsInTurn, s.Failed())
	}
}

// prioPeriod is the priority sustained period the unit traces are judged by.
const prioPeriod = 100 * time.Second

// priorityTrace is a heater ranking above a car with a minimum power, over n
// ticks of the given surplus with the heater drawing h and the car c.
func priorityTrace(n, surplus, h, c int, mod func(*scenariorun.MultiTrace)) scenariorun.MultiTrace {
	tr := scenariorun.MultiTrace{Loads: []scenariorun.LoadFacts{heaterFacts(0, 0, 0, 0), chargerFacts("car")},
		Interval: sec(10), ExportMarginW: 100, WaitFloor: sec(40), Start: at(0), End: at(n * 10), Commands: map[string][]scenariorun.Command{},
		Demands: []scenariorun.DemandFacts{
			{Demand: scenario.Demand{Load: "heater", Name: "water", Allowance: scenario.SurplusOnly}, Rank: 1},
			{Demand: scenario.Demand{Load: "car", Name: "day", Allowance: scenario.MinimumPower, MinW: 1380}, Rank: 2}}}
	for i := 1; i <= n; i++ {
		tr.Ticks = append(tr.Ticks, scenariorun.Tick{At: at(i * 10), SurplusW: float64(surplus),
			Loads: []scenariorun.LoadTick{{DrawW: float64(h), Available: true}, {DrawW: float64(c), Available: true}}})
	}
	if mod != nil {
		mod(&tr)
	}
	return tr
}

// DEC-BENCHMARK-PRIORITY-VERDICT-JUDGES-SUSTAINED-OUTCOMES: a lower-ranked load drawing beyond its
// guaranteed draw while a higher-ranked demand is active, available, unmet,
// below its ceiling and outside a protection hold is a violation once it has
// lasted longer than the allowance; the near-miss traces each lack one
// condition, and the boundary is the allowance itself.
func TestPriorityVerdictJudgesEachConditionAndTheAllowance(t *testing.T) {
	cases := []struct {
		name string
		n    int
		s    int // surplus
		h, c int // draws
		mod  func(*scenariorun.MultiTrace)
		want int
	}{
		{"the lower load takes surplus the higher could have", 11, 5000, 0, 3000, nil, 1},
		{"for exactly the allowance", 10, 5000, 0, 3000, nil, 0},
		{"the lower load draws only its guaranteed draw", 30, 5000, 0, 1380, nil, 0},
		{"the surplus is one watt under the start need beside the guarantee and margin", 30, 3479, 0, 3000, nil, 0},
		{"the surplus is exactly the start need", 11, 3480, 0, 3000, nil, 1},
		{"the higher load is at its ceiling", 30, 5000, 2000, 3000, nil, 0},
		{"the higher load is not available", 30, 5000, 0, 3000, func(tr *scenariorun.MultiTrace) {
			for i := range tr.Ticks {
				tr.Ticks[i].Loads[0].Available = false
			}
		}, 0},
		{"the higher load is within its minimum off time", 30, 5000, 0, 3000, func(tr *scenariorun.MultiTrace) {
			tr.Loads[0].MinOff = 600 * time.Second
			tr.Commands["heater"] = cmds(-100, 2000, -50, 0)
		}, 0},
		{"the higher load has reached its target", 30, 5000, 0, 3000, func(tr *scenariorun.MultiTrace) {
			tr.Demands[0].Allowance, tr.Demands[0].TargetWh, tr.Demands[0].DeadlineS = scenario.ByDeadline, 1, 99999
			tr.Ticks[0].Loads[0].DrawW = 2000 // drew more than the target at once
			for i := 1; i < len(tr.Ticks); i++ {
				tr.Ticks[i].Loads[0].DrawW = 0
			}
		}, 0},
		{"the lower load is urgent for its deadline", 30, 5000, 0, 3000, func(tr *scenariorun.MultiTrace) {
			tr.Demands[1].Demand = scenario.Demand{Load: "car", Name: "day", Allowance: scenario.ByDeadline, TargetWh: 999999, DeadlineS: 86000}
			tr.Deadlines = []scenariorun.DeadlineOutcome{{Load: "car", Demand: "day", UrgentAt: at(0), EndedAt: at(86000), Deadline: at(86000)}}
		}, 0},
	}
	for _, c := range cases {
		got := bench.JudgePriority(priorityTrace(c.n, c.s, c.h, c.c, c.mod), prioPeriod)
		if len(got) != c.want {
			t.Errorf("%s: %d violations %v, want %d", c.name, len(got), got, c.want)
		}
	}
	w := bench.JudgePriority(priorityTrace(11, 5000, 0, 3000, nil), prioPeriod)[0].Words()
	for _, s := range []string{"car/day", "heater/water", "ranks higher", "00:00:10", "allowed 1m40s"} {
		if !strings.Contains(w, s) {
			t.Errorf("the violation reads %q, lacks %q", w, s)
		}
	}
}

// DEC-BENCHMARK-PRIORITY-VERDICT-JUDGES-SUSTAINED-OUTCOMES: a stretch is judged against the
// configured priority sustained period alone: exactly the period and one tick
// under it pass, one tick beyond it fails, a 40-minute starvation fails under
// the default period, and a period not above the configured waits is refused;
// a protection hold that is the declared minimum off time or the system's own
// minimum off hold excludes the higher load, just inside it and not beyond it.
func TestPriorityPeriodIsTheOnlyAllowanceAndHoldFollowTheConfiguredWaits(t *testing.T) {
	for _, c := range []struct {
		name string
		n    int
		want int
	}{
		{"a stretch one tick under the period", 9, 0},
		{"a stretch exactly the period", 10, 0},
		{"a stretch one tick beyond the period", 11, 1},
	} {
		if got := bench.JudgePriority(priorityTrace(c.n, 5000, 0, 3000, nil), prioPeriod); len(got) != c.want {
			t.Errorf("%s: %d violations %v, want %d", c.name, len(got), got, c.want)
		}
	}
	// a 40-minute starvation fails the default 15-minute period; 15 minutes passes
	def := bench.DefaultConfig().PrioritySustained
	if got := bench.JudgePriority(priorityTrace(240, 5000, 0, 3000, nil), def); len(got) != 1 {
		t.Errorf("a 40-minute starvation: %d violations %v, want 1", len(got), got)
	}
	if got := bench.JudgePriority(priorityTrace(90, 5000, 0, 3000, nil), def); len(got) != 0 {
		t.Errorf("a stretch of exactly the default period: %d violations %v, want 0", len(got), got)
	}
	// a period not above the waits is refused, one tick above is accepted
	tr := priorityTrace(11, 5000, 0, 3000, nil)
	if bench.PriorityPeriodError(tr, tr.WaitFloor) == nil || bench.PriorityPeriodError(tr, tr.WaitFloor+sec(10)) != nil {
		t.Errorf("the period at the configured wait sum is not refused, or one tick above it is")
	}
	cfg := bench.DefaultConfig()
	cfg.PrioritySustained = tr.WaitFloor
	if v := bench.JudgeMulti(tr, cfg); v.PriorityViolations == 0 || !strings.Contains(v.Findings[0].Words, "must exceed") {
		t.Errorf("the verdict does not refuse a period at the wait sum: %+v", v.Findings)
	}
	// the recorded reason is printed beside a violation and never excuses one
	rs := priorityTrace(11, 5000, 0, 3000, func(tr *scenariorun.MultiTrace) {
		for i := range tr.Ticks {
			tr.Ticks[i].Loads[0].Reason = "sustaining the start"
		}
	})
	if got := bench.JudgePriority(rs, prioPeriod); len(got) != 1 || !strings.Contains(got[0].Words(), "sustaining the start") {
		t.Errorf("the recorded reason is not reported beside the violation: %v", got)
	}
	// the heater stopped at 100 s into the run: ticks at 110..: the higher load
	// is held until the longer of its declared off time and the system's hold
	for _, c := range []struct {
		name          string
		minOff, hold  time.Duration
		n, wantTicksH int
		want          int
	}{
		{"the system hold outlasts a short declared off time", sec(30), sec(300), 30, 0, 0},
		{"the declared off time outlasts a short system hold", sec(300), sec(30), 30, 0, 0},
		{"the hold ends before the stretch does", sec(30), sec(60), 30, 0, 1},
		{"neither declared", 0, 0, 30, 0, 1},
	} {
		tr := priorityTrace(c.n, 5000, 0, 3000, func(tr *scenariorun.MultiTrace) {
			tr.Loads[0].MinOff, tr.Loads[0].MinOffHold = c.minOff, c.hold
			tr.Commands["heater"] = cmds(-100, 2000, -50, 0)
		})
		if got := bench.JudgePriority(tr, prioPeriod); len(got) != c.want {
			t.Errorf("%s: %d violations %v, want %d", c.name, len(got), got, c.want)
		}
	}
}

// DEC-BENCHMARK-PRIORITY-VERDICT-JUDGES-SUSTAINED-OUTCOMES: a load not running when the day begins
// counts as stopped then, so its declared minimum off time holds it from the
// start of the day, just inside and just outside; the system's minimum off hold
// does not, as no stop was commanded.
func TestPriorityDeclaredOffHoldCountsFromTheStartOfTheDay(t *testing.T) {
	// 10 s ticks from 10 s; the car takes surplus the heater could have
	for _, c := range []struct {
		name         string
		minOff, hold time.Duration
		n            int
		want         int
	}{
		{"a declared off time covering the whole stretch", sec(400), 0, 30, 0},
		{"a declared off time leaving a stretch one tick over the period", sec(200), 0, 30, 1},
		{"a declared off time leaving a stretch exactly the period", sec(210), 0, 30, 0},
		{"a system hold alone does not hold a load that never ran", 0, sec(400), 30, 1},
		{"a system hold beside a short declared off time does not either", sec(30), sec(400), 30, 1},
	} {
		tr := priorityTrace(c.n, 5000, 0, 3000, func(tr *scenariorun.MultiTrace) {
			tr.Loads[0].MinOff, tr.Loads[0].MinOffHold = c.minOff, c.hold
		})
		if got := bench.JudgePriority(tr, prioPeriod); len(got) != c.want {
			t.Errorf("%s: %d violations %v, want %d", c.name, len(got), got, c.want)
		}
	}
}

// deadlineTrace is a car available for the first four hours of a run of six,
// one tick a minute, with a deadline demand for target watt-hours by the end of
// the fourth hour, and the record the run kept, if any.
func deadlineTrace(target int, rec *scenariorun.DeadlineOutcome) scenariorun.MultiTrace {
	tr := scenariorun.MultiTrace{Loads: []scenariorun.LoadFacts{chargerFacts("car")}, Interval: sec(60), Start: at(0), End: at(6 * 3600),
		Demands: []scenariorun.DemandFacts{{Demand: scenario.Demand{Load: "car", Name: "by evening", Allowance: scenario.ByDeadline, TargetWh: target, DeadlineS: 4 * 3600}, Rank: 1}}}
	for i := 1; i <= 6*60; i++ {
		tr.Ticks = append(tr.Ticks, scenariorun.Tick{At: at(i * 60), Loads: []scenariorun.LoadTick{{Available: i <= 4*60}}})
	}
	if rec != nil {
		rec.Load, rec.Demand, rec.Deadline = "car", "by evening", at(4*3600)
		tr.Deadlines = []scenariorun.DeadlineOutcome{*rec}
	}
	return tr
}

// DEC-BENCHMARK-PRIORITY-VERDICT-JUDGES-SUSTAINED-OUTCOMES: a deadline is achievable when the load's
// most over the time it is available before the deadline reaches the target;
// an achievable deadline that is missed, or has no record, fails, an
// unachievable one does not, and the cause of a miss is read from its record.
func TestDeadlineVerdictJudgesAchievabilityAtItsBoundary(t *testing.T) {
	const reach = 4600 * 4 // watt-hours the car draws in four hours at its most
	missed := &scenariorun.DeadlineOutcome{Words: "Missed: the load is not available, so it stays off."}
	cases := []struct {
		name       string
		target     int
		rec        *scenariorun.DeadlineOutcome
		achievable bool
		fail       bool
	}{
		{"met", reach - 1000, &scenariorun.DeadlineOutcome{Met: true, ReachedAt: at(3 * 3600)}, true, false},
		{"just achievable and missed", reach, missed, true, true},
		{"just unachievable and missed", reach + 1, missed, false, false},
		{"achievable with no record", reach - 1000, nil, true, true},
	}
	for _, c := range cases {
		got := bench.JudgeDeadlines(deadlineTrace(c.target, c.rec))
		if len(got) != 1 || !got[0].Due {
			t.Fatalf("%s: %+v", c.name, got)
		}
		if got[0].Achievable != c.achievable || got[0].Failed() != c.fail {
			t.Errorf("%s: achievable %v failed %v, want %v and %v (reach %.0f Wh)", c.name, got[0].Achievable, got[0].Failed(), c.achievable, c.fail, got[0].ReachableWh)
		}
	}
	// the cause of a miss is the record's own account
	w := bench.JudgeDeadlines(deadlineTrace(reach, missed))[0].Words()
	for _, s := range []string{"achievable deadline missed", "car/by evening", "18.40 kWh", "the load is not available"} {
		if !strings.Contains(w, s) {
			t.Errorf("the miss reads %q, lacks %q", w, s)
		}
	}
	// a deadline that falls after the run ends is not judged
	tr := deadlineTrace(reach, nil)
	tr.End = at(3 * 3600)
	tr.Ticks = tr.Ticks[:3*60]
	if got := bench.JudgeDeadlines(tr)[0]; got.Due || got.Failed() {
		t.Errorf("a deadline after the run was judged: %+v", got)
	}
	// an unachievable deadline with no record carries no obligation: it passes,
	// and its words say no record was kept
	tr = deadlineTrace(reach+1, nil)
	if got := bench.JudgeDeadlines(tr)[0]; got.Failed() || !strings.Contains(got.Words(), "no deadline record was kept") {
		t.Errorf("an unachievable deadline with no record: failed %v, %q", got.Failed(), got.Words())
	}
	// an on/off load's minimum off time still to wait is taken from what it can draw
	tr = deadlineTrace(2000*4-1, nil)
	h := heaterFacts(0, 10*time.Minute, 0, 0)
	h.Name = "car"
	tr.Loads = []scenariorun.LoadFacts{h}
	if got := bench.JudgeDeadlines(tr)[0]; got.Achievable {
		t.Errorf("a target of all but a watt-hour was achievable with a ten minute minimum off time: %+v", got)
	}
}

// REQ-SCENARIO-GENERATOR-001.C2: the report states each scenario's verdict
// and its causes in plain words, and a failing scenario reads FAIL with them.
func TestMultiLoadReportStatesVerdictAndCauses(t *testing.T) {
	tr := deadlineTrace(4600*4, &scenariorun.DeadlineOutcome{Words: "Missed: the load is not available, so it stays off."})
	tr.ID = "multi-deadline-just-achievable/1"
	tr.Loads = append(tr.Loads, heaterFacts(10*time.Minute, 0, 0, 0))
	tr.Commands = map[string][]scenariorun.Command{"heater": cmds(0, 2000, 120, 0)}
	v := bench.JudgeMulti(tr, bench.DefaultConfig())
	text := v.Text()
	if v.Pass() || !strings.HasPrefix(text, "multi-load\tmulti-deadline-just-achievable/1\tFAIL\tdeadlines met 0 of 1\n") {
		t.Fatalf("a failing scenario reads:\n%s", text)
	}
	for _, s := range []string{"achievable deadline missed", "car/by evening", "the load is not available", "heater was stopped at 00:02:00 only 2m0s after it started, within its declared minimum on time of 10m0s"} {
		if !strings.Contains(text, s) {
			t.Errorf("the report lacks %q:\n%s", s, text)
		}
	}
	if v.ProtectionViolations != 1 || v.DeadlinesDue != 1 || v.DeadlinesMet != 0 {
		t.Errorf("counts %+v", v)
	}
	ok := bench.JudgeMulti(shareTrace(30, 5200, 2600, 2600, 1, 1, nil), bench.DefaultConfig())
	if !ok.Pass() || !strings.Contains(ok.Text(), "\tPASS\n") || !strings.Contains(ok.Text(), "car and van share spare surplus 1:1") {
		t.Errorf("a passing scenario reads:\n%s", ok.Text())
	}
}

// DEC-BENCHMARK-PRIORITY-VERDICT-JUDGES-SUSTAINED-OUTCOMES: the deadlines-met score is a row only on
// days that carry deadline demands, and a difference in it is a change.
func TestDeadlinesMetScoreAppearsOnlyOnDaysWithDeadlines(t *testing.T) {
	with := func(id string, met float64) bench.Row {
		r := row(id, 0, 0, 1000, 0)
		r.Scores[bench.DeadlinesMet] = met
		return r
	}
	c := bench.DefaultConfig()
	rep := bench.Compare([]bench.Row{with("a", 1), row("b", 0, 0, 1000, 0)}, []bench.Row{with("a", 0), row("b", 0, 0, 1000, 0)}, c)
	got := map[string]string{}
	for _, r := range rep.Rows {
		if r.Score == bench.DeadlinesMet {
			got[r.ID] = r.Verdict
		}
	}
	if len(got) != 2 || got["a"] != bench.Change || got["total"] != bench.Change {
		t.Errorf("deadlines-met rows %v, want a day with deadlines and the total, both a change", got)
	}
	if got, bad := (bench.Config{}), bench.DefaultConfig(); got.Validate() == nil || bad.ShareTolerance != 0.1 {
		t.Errorf("the share tolerance is not part of the configuration")
	}
}

// generated plays a multi-load class's scenario over a window.
func generated(t *testing.T, id string, from, to time.Duration) scenariorun.MultiTrace {
	t.Helper()
	sc, err := scenario.Generate(id)
	if err != nil {
		t.Fatal(err)
	}
	res, err := scenariorun.RunWindow(sc, from, to)
	if err != nil {
		t.Fatalf("%s: %v", id, err)
	}
	if res.Multi == nil || len(res.Multi.Ticks) == 0 {
		t.Fatalf("%s: no multi-load observations", id)
	}
	return *res.Multi
}

func slow(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("slow: whole multi-load days in virtual time; runs in the daily full run and on demand")
	}
}

// DEC-BENCHMARK-PRIORITY-VERDICT-JUDGES-SUSTAINED-OUTCOMES, REQ-SCENARIO-GENERATOR-001.C2: on the benchmark's deadline scenarios,
// in a fast window around the deadline, the just-achievable deadline is met and
// recorded as met, and the just-unachievable one is missed as the load's limits
// make unavoidable, with the record's cause in the report.
func TestGeneratedDeadlineDaysMeetTheAchievableAndReportTheUnachievable(t *testing.T) {
	for _, seed := range []string{"1"} {
		ach := generated(t, "multi-deadline-just-achievable/"+seed, 9*time.Hour, 15*time.Hour)
		d := bench.JudgeDeadlines(ach)
		if len(d) != 1 || !d[0].Due || !d[0].Achievable || !d[0].Met || d[0].Failed() {
			t.Errorf("seed %s: the just achievable deadline: %+v", seed, d)
		}
		un := generated(t, "multi-deadline-just-unachievable/"+seed, 9*time.Hour, 15*time.Hour)
		d = bench.JudgeDeadlines(un)
		if len(d) != 1 || !d[0].Due || d[0].Achievable || d[0].Met || d[0].Failed() || !strings.HasPrefix(d[0].Record.Words, "Missed.") {
			t.Errorf("seed %s: the just unachievable deadline: %+v", seed, d)
		}
		if v := bench.JudgeMulti(un, bench.DefaultConfig()); !v.Pass() || v.DeadlinesDue != 1 || v.DeadlinesMet != 0 ||
			!strings.Contains(v.Text(), "not achievable") {
			t.Errorf("seed %s: the unachievable day reads:\n%s", seed, v.Text())
		}
	}
}

// OBL-SAFETY-001.C6, REQ-SCENARIO-GENERATOR-001.C2: on the benchmark's on/off load day the
// heater starts and stops on the cloud edges and none of its declared
// protections fail.
func TestGeneratedOnOffDayKeepsItsDeclaredProtections(t *testing.T) {
	tr := generated(t, "multi-onoff-protections/1", 9*time.Hour, 13*time.Hour)
	changes := 0
	on := false
	for _, c := range tr.Commands["heater"] {
		if (c.W > 0) != on {
			changes++
			on = c.W > 0
		}
	}
	if changes < 2 {
		t.Fatalf("the heater changed state %d times: the day does not exercise its protections", changes)
	}
	if v := bench.JudgeProtections(tr); len(v) != 0 {
		t.Errorf("protections failed: %v", v)
	}
}

// REQ-GUARANTEED-DRAW-FIRST-001.C4, REQ-SCENARIO-GENERATOR-001.C2: on the benchmark's share day, two
// continuous loads holding one rank split the spare surplus by their weights
// within the configured tolerance, with no stop or start made in turn.
func TestGeneratedShareDaySplitsByWeightWithoutRotation(t *testing.T) {
	for _, seed := range []string{"1", "2"} {
		tr := generated(t, "multi-share-by-weight/"+seed, 10*time.Hour, 12*time.Hour)
		s := bench.JudgeShare(tr, bench.DefaultConfig().ShareTolerance)
		if len(s) != 1 || s[0].Judged == 0 || s[0].Failed() {
			t.Errorf("seed %s: %+v", seed, s)
		}
	}
}

// DEC-BENCHMARK-PRIORITY-VERDICT-JUDGES-SUSTAINED-OUTCOMES: on the benchmark's other multi-load days
// no lower-ranked demand's load draws beyond its guaranteed draw ahead of a
// higher-ranked demand that could be served.
func TestGeneratedDaysServeDemandsInPriorityOrder(t *testing.T) {
	for _, c := range []struct {
		id       string
		from, to time.Duration
	}{{"multi-share-by-weight/1", 10 * time.Hour, 12 * time.Hour}, {"multi-grid-first/1", 10 * time.Hour, 14 * time.Hour},
		{"multi-onoff-protections/1", 9 * time.Hour, 13 * time.Hour}, {"multi-onoff-protections/2", 9 * time.Hour, 13 * time.Hour}} {
		if v := bench.JudgePriority(generated(t, c.id, c.from, c.to), bench.DefaultConfig().PrioritySustained); len(v) != 0 {
			t.Errorf("%s: %v", c.id, v)
		}
	}
}

// REQ-SCENARIO-GENERATOR-001.C2: the full multi-load runs, every class at
// several seeds over a whole day, are slow and run on demand and daily; the
// protections, deadlines and share verdicts hold on each.
func TestEveryMultiLoadDayOverAWholeDayHoldsItsVerdicts(t *testing.T) {
	slow(t)
	for _, c := range scenario.Classes() {
		if c.Multi == scenario.NoMulti {
			continue
		}
		for _, seed := range []string{"1", "2", "3"} {
			v := bench.JudgeMulti(generated(t, c.Name+"/"+seed, 0, scenariorun.Day), bench.DefaultConfig())
			for _, f := range v.Findings {
				if f.Failed {
					t.Errorf("%s/%s: %s", c.Name, seed, f.Words)
				}
			}
		}
	}
}

// REQ-GUARANTEED-DRAW-FIRST-001.C4: the share tolerance is a benchmark
// configuration value, read from the configuration file and refused when out of
// range.
func TestShareToleranceIsABenchmarkConfigurationValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bench.json")
	if err := os.WriteFile(path, []byte(`{"share_tolerance": 0.05}`), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := bench.ReadConfig(path)
	if err != nil || c.ShareTolerance != 0.05 {
		t.Fatalf("tolerance %v, error %v", c.ShareTolerance, err)
	}
	for _, bad := range []string{`{"share_tolerance": 0}`, `{"share_tolerance": 1}`} {
		if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := bench.ReadConfig(path); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

// urgentCar makes the car's demand a deadline demand, with its record.
func urgentCar(rec scenariorun.DeadlineOutcome) func(*scenariorun.MultiTrace) {
	return func(tr *scenariorun.MultiTrace) {
		tr.Demands[1].Demand = scenario.Demand{Load: "car", Name: "day", Allowance: scenario.ByDeadline, TargetWh: 999999, DeadlineS: 86000}
		rec.Load, rec.Demand, rec.Deadline = "car", "day", at(86000)
		tr.Deadlines = []scenariorun.DeadlineOutcome{rec}
		for i := range tr.Ticks {
			tr.Ticks[i].Loads[1].DrawW = 0
			tr.Ticks[i].Loads[0].DrawW = 2000
		}
	}
}

// DEC-BENCHMARK-PRIORITY-VERDICT-JUDGES-SUSTAINED-OUTCOMES: an urgent demand outranks a non-urgent
// one whatever their ranks (DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST), read from
// the deadline record at each tick; between two urgent demands rank decides.
func TestPriorityUrgentDemandOutranksNonUrgentFromTheRecord(t *testing.T) {
	// the heater (rank 1, surplus only) draws on while the urgent rank-2 car
	// starves; 30 ticks from 10 s to 300 s, period 100 s
	cases := []struct {
		name string
		rec  scenariorun.DeadlineOutcome
		mod  func(*scenariorun.MultiTrace)
		want int
	}{
		{"urgent from the start", scenariorun.DeadlineOutcome{UrgentAt: at(0), EndedAt: at(86000)}, nil, 1},
		{"urgent only after the period could be exceeded", scenariorun.DeadlineOutcome{UrgentAt: at(210), EndedAt: at(86000)}, nil, 0},
		{"urgent one tick earlier than that", scenariorun.DeadlineOutcome{UrgentAt: at(200), EndedAt: at(86000)}, nil, 1},
		{"never urgent", scenariorun.DeadlineOutcome{EndedAt: at(86000)}, nil, 0},
		{"an occurrence still open at the end of the day stays urgent", scenariorun.DeadlineOutcome{UrgentAt: at(0), Open: true}, nil, 1},
		{"an occurrence with no end time stays urgent", scenariorun.DeadlineOutcome{UrgentAt: at(0)}, nil, 1},
		{"urgent until the tick after it ended", scenariorun.DeadlineOutcome{UrgentAt: at(0), EndedAt: at(100)}, nil, 1},
		{"urgent ended before that tick", scenariorun.DeadlineOutcome{UrgentAt: at(0), EndedAt: at(90)}, nil, 0},
		{"both urgent: rank decides and the heater's guarantee excuses it", scenariorun.DeadlineOutcome{UrgentAt: at(0), EndedAt: at(86000)}, func(tr *scenariorun.MultiTrace) {
			tr.Demands[0].Demand = scenario.Demand{Load: "heater", Name: "water", Allowance: scenario.ByDeadline, TargetWh: 999999, DeadlineS: 86000}
			tr.Deadlines = append(tr.Deadlines, scenariorun.DeadlineOutcome{Load: "heater", Demand: "water", UrgentAt: at(0), EndedAt: at(86000), Deadline: at(86000)})
		}, 0},
	}
	for _, c := range cases {
		mod := urgentCar(c.rec)
		tr := priorityTrace(30, 5000, 0, 0, func(tr *scenariorun.MultiTrace) {
			mod(tr)
			if c.mod != nil {
				c.mod(tr)
			}
		})
		if got := bench.JudgePriority(tr, prioPeriod); len(got) != c.want {
			t.Errorf("%s: %d violations %v, want %d", c.name, len(got), got, c.want)
		}
	}
}

// DEC-BENCHMARK-PRIORITY-VERDICT-JUDGES-SUSTAINED-OUTCOMES: the higher load is below its ceiling only
// by more than the ceiling slack; a running higher load needs no offered
// surplus; a stretch the higher load is unavailable in is reset.
func TestPriorityCeilingRunningAndAvailabilityBoundaries(t *testing.T) {
	cases := []struct {
		name string
		n, s int
		h    int
		mod  func(*scenariorun.MultiTrace)
		want int
	}{
		{"the higher load 51 W under its ceiling", 11, 5000, 1949, nil, 1},
		{"the higher load 50 W under its ceiling", 11, 5000, 1950, nil, 0},
		{"the higher load 49 W under its ceiling", 11, 5000, 1951, nil, 0},
		{"a running higher load needs no offered surplus", 11, 0, 1000, nil, 1},
		{"a stopped higher load with no surplus", 11, 0, 0, nil, 0},
		{"a stretch with the higher load unavailable once is reset", 11, 5000, 0, func(tr *scenariorun.MultiTrace) {
			tr.Ticks[5].Loads[0].Available = false
		}, 0},
		{"the same stretch with it available throughout", 11, 5000, 0, nil, 1},
	}
	for _, c := range cases {
		if got := bench.JudgePriority(priorityTrace(c.n, c.s, c.h, 3000, c.mod), prioPeriod); len(got) != c.want {
			t.Errorf("%s: %d violations %v, want %d", c.name, len(got), got, c.want)
		}
	}
}

// OBL-SAFETY-001.C6: only a stop the run itself required (a
// device fault or import over the configured limit) is excused, within one
// tick of it and for that load alone; a meter fault never excuses.
func TestProtectionExcusedStopsAreOnlyRunInjectedAndWithinOneTick(t *testing.T) {
	excused := bench.JudgeProtections // keep the judge name local
	stop := func(excuses []time.Time, stopAt int, load string) int {
		h := heaterFacts(600*time.Second, 0, 0, 0)
		other := heaterFacts(600*time.Second, 0, 0, 0)
		other.Name = "other"
		if load == "heater" {
			h.ExcusedStops = excuses
		} else {
			other.ExcusedStops = excuses
		}
		tr := scenariorun.MultiTrace{Loads: []scenariorun.LoadFacts{h, other}, Interval: sec(10),
			Commands: map[string][]scenariorun.Command{"heater": cmds(0, 2000, stopAt, 0), "other": nil}}
		return len(excused(tr))
	}
	f := scenariorun.ExcusedStops([]time.Time{at(300)}, []time.Time{at(100)})
	if len(f) != 2 || !f[0].Equal(at(100)) || !f[1].Equal(at(300)) {
		t.Fatalf("excused moments %v, want the import and the fault, in order", f)
	}
	if n := len(scenariorun.ExcusedStops(nil, nil)); n != 0 {
		t.Errorf("a run that injected nothing excuses %d stops: a meter fault must never excuse", n)
	}
	for _, c := range []struct {
		name   string
		stopAt int
		load   string
		want   int
	}{
		{"a stop at the fault", 300, "heater", 0},
		{"a stop one tick after the fault", 310, "heater", 0},
		{"a stop a second beyond one tick", 311, "heater", 1},
		{"a fault on another load excuses nothing here", 300, "other", 1},
	} {
		if got := stop(f[1:], c.stopAt, c.load); got != c.want {
			t.Errorf("%s: %d violations, want %d", c.name, got, c.want)
		}
	}
	// near-miss: no run-injected excuse (a meter fault is not one) leaves the stop a violation
	if got := stop(scenariorun.ExcusedStops(nil, nil), 300, "heater"); got != 1 {
		t.Errorf("a stop inside minimum on with no run-injected excuse: %d violations, want 1", got)
	}
	// excused stops are not counted against the limit on stops
	h := heaterFacts(0, 0, 1, time.Hour)
	h.ExcusedStops = []time.Time{at(100), at(300)}
	tr := scenariorun.MultiTrace{Loads: []scenariorun.LoadFacts{h}, Interval: sec(10),
		Commands: map[string][]scenariorun.Command{"heater": cmds(0, 2000, 100, 0, 200, 2000, 300, 0, 400, 2000, 500, 0)}}
	if got := bench.JudgeProtections(tr); len(got) != 0 {
		t.Errorf("the limit on stops counted excused stops: %v", got)
	}
}
