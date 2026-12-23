package main

import (
	"fmt"
	"testing"
	"time"
)

// A scheduled forced run bounded by a duration or an energy is walked through
// the plan entity and the preview's answer, in the release rig's virtual time
// (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY). The rig decides every two
// seconds, on the odd second, and its charger starts to draw about ten seconds
// after the window opens, so the run's running time and energy count from then.

// forcedRunWalk runs fn on a walk with one scheduled forced run, "free", on the
// charger, with the bound given, from the next minute for the window given, and
// an unbounded run, "plain", on the heater with the same window.
func forcedRunWalk(t *testing.T, bound string, window time.Duration, fn func(read func(at time.Duration, name string) (string, string), open, end time.Time)) {
	t.Helper()
	verdictSlow(t)
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		w.r.pubOn, w.r.every = true, w.r.step
		c := newCard(w)
		hhmm := func(x time.Time) string { return x.Format("15:04") }
		open := w.r.vclk.Now().Truncate(time.Minute).Add(time.Minute)
		end := open.Add(window)
		win := edgeAllDays + `,"from":"` + hhmm(open) + `","until":"` + hhmm(end) + `"`
		doc := clauseDoc(`"forced_runs":[`+
			clauseDemand("free", "charger", win+`,"power_w":1380`+bound)+`,`+
			clauseDemand("plain", "heater", win+`,"power_w":2000`)+`],`,
			rank("charger", "free")+","+rank("heater", "plain")+","+rank("heater", "hot"),
			clauseDemand("hot", "heater", everyDay))
		verdictPolicy(t, c, doc)
		// read moves the rig to the offset from the window's opening, in order,
		// and gives the plan entity's and then the preview's words for the run.
		read := func(at time.Duration, name string) (string, string) {
			t.Helper()
			w.r.advance(open.Add(at).Sub(w.r.vclk.Now()))
			words, _ := edgeRead(t, c, name, func(s string) bool { return s != "" })
			d := previewPlan(c.previewOnly(policyTopic, `"policy":`+doc)).demand(name)
			pre, _ := d["today"].(string)
			return words, pre
		}
		fn(read, open, end)
	})
}

// forcedExpect checks the plan entity and the preview both read want.
func forcedExpect(t *testing.T, label string, words, preview, want string) {
	t.Helper()
	if words != want || preview != want {
		t.Errorf("%s: the plan reads %q and the preview %q, want %q", label, words, preview, want)
	}
}

// JRN-SET-POLICY-001.C6: a forced run bounded by a duration reads when it is
// expected to stop, not its window's end. Positive: before it runs it reads from
// its start until the duration after it, and while it runs it reads until the
// same time. Boundary: the running time counts as the program counts it, from
// when the load draws, so one step before it reaches the duration the run still
// runs and at that step it reads "Ran at ... for 1 min." with no clock time, and
// still does until its window's end. Once the window ends it reads the limit as
// set and claims no outcome. Near-miss: an unbounded run in the same window reads
// until its window's end, running and after.
func TestTodaysPlanWordsADurationBoundedForcedRunByWhenItStops(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	forcedRunWalk(t, `,"bound":"duration","duration":"1m"`, 30*time.Minute, func(read func(time.Duration, string) (string, string), open, end time.Time) {
		hhmm := func(x time.Time) string { return x.Format("15:04") }
		stop := hhmm(open.Add(time.Minute))
		words, pre := read(-3*time.Second, "free")
		forcedExpect(t, "before it runs", words, pre, fmt.Sprintf("Runs at 1.38 kW from %s until %s.", hhmm(open), stop))
		words, pre = read(-3*time.Second, "plain")
		forcedExpect(t, "an unbounded run before it runs", words, pre, fmt.Sprintf("Runs at 2 kW from %s until %s.", hhmm(open), hhmm(end)))
		words, pre = read(31*time.Second, "free")
		forcedExpect(t, "while it runs", words, pre, fmt.Sprintf("Runs at 1.38 kW until %s.", stop))
		words, pre = read(31*time.Second, "plain")
		forcedExpect(t, "an unbounded run while it runs", words, pre, fmt.Sprintf("Runs at 2 kW until %s.", hhmm(end)))
		// Near-miss: one step before the running time reaches the duration. The
		// program counts the interval that ends at the first decision to see the
		// load draw, so the minute is met 9 s after the window opens, read once the
		// decision of that step has settled.
		words, pre = read(time.Minute+7*time.Second, "free")
		forcedExpect(t, "one step before the duration is met", words, pre, fmt.Sprintf("Runs at 1.38 kW until %s.", stop))
		// Boundary: the step at which it is met.
		words, pre = read(time.Minute+9*time.Second, "free")
		forcedExpect(t, "at the step the duration is met", words, pre, "Ran at 1.38 kW for 1 min.")
		words, pre = read(10*time.Minute, "free")
		forcedExpect(t, "after it is met, in its window", words, pre, "Ran at 1.38 kW for 1 min.")
		words, pre = read(10*time.Minute, "plain")
		forcedExpect(t, "an unbounded run, in its window", words, pre, fmt.Sprintf("Runs at 2 kW until %s.", hhmm(end)))
		// One step before the window ends it still reads as met; from its end it
		// reads the limit as set, and the unbounded run reads it ran until its end.
		words, pre = read(30*time.Minute-time.Second, "free")
		forcedExpect(t, "one step before its window ends", words, pre, "Ran at 1.38 kW for 1 min.")
		limit := fmt.Sprintf("Free power 1.38 kW, limited to 1 min, between %s and %s.", hhmm(open), hhmm(end))
		words, pre = read(30*time.Minute+time.Second, "free")
		forcedExpect(t, "from the minute its window ends", words, pre, limit)
		words, pre = read(30*time.Minute+time.Second, "plain")
		forcedExpect(t, "an unbounded run after its window", words, pre, fmt.Sprintf("Ran at 2 kW until %s.", hhmm(end)))
	})
}

// JRN-SET-POLICY-001.C6: where the window ends before the duration a run is
// bounded by, the plan reads the window's end, before and while it runs, and
// after the window it reads the limit as set, in hours.
func TestTodaysPlanReadsAWindowsEndWhenItEndsBeforeTheDurationBound(t *testing.T) {
	forcedRunWalk(t, `,"bound":"duration","duration":"1h"`, 3*time.Minute, func(read func(time.Duration, string) (string, string), open, end time.Time) {
		hhmm := func(x time.Time) string { return x.Format("15:04") }
		words, pre := read(-3*time.Second, "free")
		forcedExpect(t, "before it runs", words, pre, fmt.Sprintf("Runs at 1.38 kW from %s until %s.", hhmm(open), hhmm(end)))
		words, pre = read(time.Minute+31*time.Second, "free")
		forcedExpect(t, "while it runs", words, pre, fmt.Sprintf("Runs at 1.38 kW until %s.", hhmm(end)))
		words, pre = read(3*time.Minute+time.Second, "free")
		forcedExpect(t, "after its window", words, pre, fmt.Sprintf("Free power 1.38 kW, limited to 1 h, between %s and %s.", hhmm(open), hhmm(end)))
	})
}

// JRN-SET-POLICY-001.C6: a forced run bounded by an energy reads when it is
// expected to stop, from the time the load's rate (never above the run's power)
// needs for the energy, not its window's end. Positive: before it runs and while
// it runs. Boundary: the energy counts as the program counts it, so one step
// before the energy is drawn the run still runs and at that step it reads "Ran at
// ... until 0.05 kWh was drawn." with no clock time. After its window it reads the
// limit as set.
func TestTodaysPlanWordsAnEnergyBoundedForcedRunByWhenItStops(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	forcedRunWalk(t, `,"bound":"energy","energy_kwh":0.05`, 30*time.Minute, func(read func(time.Duration, string) (string, string), open, end time.Time) {
		hhmm := func(x time.Time) string { return x.Format("15:04") }
		// 0.05 kWh at the cautious 1.38 kW is 2 min 10 s from the window's start.
		stop := hhmm(open.Add(2 * time.Minute))
		words, pre := read(-3*time.Second, "free")
		forcedExpect(t, "before it runs", words, pre, fmt.Sprintf("Runs at 1.38 kW from %s until %s.", hhmm(open), stop))
		words, pre = read(time.Minute, "free")
		forcedExpect(t, "while it runs", words, pre, fmt.Sprintf("Runs at 1.38 kW until %s.", stop))
		words, pre = read(2*time.Minute+10*time.Second, "free")
		forcedExpect(t, "one step before the energy is drawn", words, pre, fmt.Sprintf("Runs at 1.38 kW until %s.", stop))
		words, pre = read(2*time.Minute+12*time.Second, "free")
		forcedExpect(t, "at the step the energy is drawn", words, pre, "Ran at 1.38 kW until 0.05 kWh was drawn.")
		words, pre = read(30*time.Minute+time.Second, "free")
		forcedExpect(t, "after its window", words, pre, fmt.Sprintf("Free power 1.38 kW, limited to 0.05 kWh, between %s and %s.", hhmm(open), hhmm(end)))
	})
}

// JRN-SET-POLICY-001.C6: the stop of an energy-bound run is the time the rate
// needs: 0.55 kWh at 1.38 kW is 23 min 55 s, inside the hour.
func TestTodaysPlanReadsTheTimeTheRateNeedsForAnEnergyWithinTheWindow(t *testing.T) {
	forcedRunWalk(t, `,"bound":"energy","energy_kwh":0.55`, time.Hour, func(read func(time.Duration, string) (string, string), open, end time.Time) {
		hhmm := func(x time.Time) string { return x.Format("15:04") }
		words, pre := read(-3*time.Second, "free")
		forcedExpect(t, "an energy within the window", words, pre, fmt.Sprintf("Runs at 1.38 kW from %s until %s.", hhmm(open), hhmm(open.Add(23*time.Minute))))
	})
}

// JRN-SET-POLICY-001.C6: the same, for an energy that needs longer than the
// window: the plan reads the window's end, not a time past it.
func TestTodaysPlanReadsTheWindowsEndForAnEnergyBeyondIt(t *testing.T) {
	forcedRunWalk(t, `,"bound":"energy","energy_kwh":5`, time.Hour, func(read func(time.Duration, string) (string, string), open, end time.Time) {
		hhmm := func(x time.Time) string { return x.Format("15:04") }
		words, pre := read(-3*time.Second, "free")
		forcedExpect(t, "an energy beyond the window", words, pre, fmt.Sprintf("Runs at 1.38 kW from %s until %s.", hhmm(open), hhmm(end)))
	})
}
