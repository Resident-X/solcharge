package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A standing demand whose window ends at midnight is walked through the
// home-automation contract alone, as the clause walk is: the announced plan
// entity and the preview answers, in the release rig's virtual time
// (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY, DEC-HA-CARD-AND-ANSWERED-COMMANDS,
// DEC-ONE-SIMULATED-SITE).

const (
	midnightDays = `"mon","tue","wed","thu","fri","sat","sun"`
	midnightTail = `,"target_kwh":1.38,"deadline":"22:00"`
)

// midnightDoc is a policy whose one demand, the charger's, runs on the days
// given from the time given until the time given, with a target and deadline so
// it has a verdict; the heater's demand is the usual every-day one.
func midnightDoc(days, from, until string) string {
	return clauseDoc("", rank("charger", "charge")+","+rank("heater", "hot"),
		clauseDemand("charge", "charger", `,"days":[`+days+`],"from":"`+from+`","until":"`+until+`"`+midnightTail),
		clauseDemand("hot", "heater", everyDay))
}

// midnightRead is the charger demand's plan entry as the plan entity gives it.
func midnightRead(t *testing.T, c *card, want string) (window, words, verdict string) {
	t.Helper()
	raw, _ := c.is("solcharge/site/plan", func(s string) bool { return strings.Contains(s, want) })
	var p planView
	if json.Unmarshal([]byte(raw), &p) != nil || p.demand("charge") == nil {
		t.Fatalf("the plan entity is %s", raw)
	}
	d := p.demand("charge")
	window, _ = d["window"].(string)
	words, _ = d["today"].(string)
	verdict, _ = d["verdict"].(string)
	return
}

// JRN-SET-POLICY-001.C6, REQ-DEMAND-WINDOWS-001.C1: the owner reads, for a
// demand whose window ends at midnight, today's window and its verdict.
// Positive: on a day it is set to run, from 09:05 until 00:00, before the window
// opens and while it runs, in the plan entity and in a preview. Near-miss: the
// same for a window ending at 23:59. Boundary: a demand set for other days
// (the weekend, or Sunday alone with a window ending at midnight) does not
// apply on Monday, with no verdict, read in the morning and, in a second walk
// started at 00:00, at the start of the day, where a window ending at midnight
// that began the day before would otherwise be read for today.
func TestAWindowEndingAtMidnightIsReadForToday(t *testing.T) {
	if testing.Short() {
		// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: slow, a whole run of the program
		// over a test broker in virtual time.
		t.Skip("slow: a whole run of the program over a test broker in virtual time")
	}
	failf, notApply, runsToday := midnightChecks(t)

	// Mid-morning: the rig's Monday 09:00.
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		c := newCard(w)
		// Positive: until midnight, before the window opens, then while it runs.
		if pv, a := c.askPolicy(midnightDoc(midnightDays, "09:05", "00:00")); !pv.Accepted || !a.Accepted {
			failf("the policy until midnight: preview %+v, change %+v", pv, a)
		}
		w.r.advance(10 * time.Second)
		win, words, v := midnightRead(t, c, `"window":"09:05 to 00:00"`)
		runsToday("before the window opens (until 00:00)", "09:05 to 00:00", win, words, v)
		pre := previewPlan(c.previewOnly(policyTopic, `"policy":`+midnightDoc(midnightDays, "09:05", "00:00")))
		if d := pre.demand("charge"); d == nil || d["window"] != "09:05 to 00:00" || d["verdict"] == nil {
			failf("the preview of the window until 00:00 reads %+v", d)
		}
		w.r.advance(6 * time.Minute)
		win, words, v = midnightRead(t, c, `"window":"09:05 to 00:00"`)
		runsToday("while the window runs (until 00:00)", "09:05 to 00:00", win, words, v)

		// Near-miss: a window ending a minute short of midnight.
		if pv, a := c.askPolicy(midnightDoc(midnightDays, "09:05", "23:59")); !pv.Accepted || !a.Accepted {
			failf("the policy until 23:59: preview %+v, change %+v", pv, a)
		}
		w.r.advance(10 * time.Second)
		win, words, v = midnightRead(t, c, `"window":"09:05 to 23:59"`)
		runsToday("while the window runs (until 23:59)", "09:05 to 23:59", win, words, v)
		pre = previewPlan(c.previewOnly(policyTopic, `"policy":`+midnightDoc(midnightDays, "09:15", "23:59")))
		if d := pre.demand("charge"); d == nil || d["window"] != "09:15 to 23:59" || d["verdict"] == nil || strings.HasPrefix(d["today"].(string), "Ended") {
			failf("the preview of a window opening later until 23:59 reads %+v", d)
		}

		// Boundary: set for other days, read mid-morning.
		for label, doc := range map[string]string{
			"a whole-day weekend demand":  midnightDoc(`"sat","sun"`, "00:00", "00:00"),
			"a Sunday demand until 00:00": midnightDoc(`"sun"`, "09:05", "00:00"),
		} {
			p := previewPlan(c.previewOnly(policyTopic, `"policy":`+doc))
			d := p.demand("charge")
			if d == nil {
				failf("%s previewed with no entry", label)
				continue
			}
			win, _ := d["window"].(string)
			words, _ := d["today"].(string)
			v, _ := d["verdict"].(string)
			notApply(label+" in the morning (preview)", win, words, v)
		}
		if pv, a := c.askPolicy(midnightDoc(`"sat","sun"`, "00:00", "00:00")); !pv.Accepted || !a.Accepted {
			failf("the weekend policy: preview %+v, change %+v", pv, a)
		}
		w.r.advance(10 * time.Second)
		win, words, v = midnightRead(t, c, "Does not apply today.")
		notApply("a whole-day weekend demand in the morning", win, words, v)
	})

}

// midnightChecks are the walk's failure report and its two readings.
func midnightChecks(t *testing.T) (failf func(string, ...any), notApply func(label, window, words, verdict string), runsToday func(label, wantWindow, window, words, verdict string)) {
	failf = func(f string, a ...any) { t.Helper(); t.Errorf(f, a...) }
	notApply = func(label, window, words, verdict string) {
		t.Helper()
		if words != "Does not apply today." || verdict != "" {
			failf("%s reads %q (window %q) with verdict %q, want it not to apply today and no verdict", label, words, window, verdict)
		}
	}
	runsToday = func(label, wantWindow, window, words, verdict string) {
		t.Helper()
		if window != wantWindow || verdict == "" || strings.HasPrefix(words, "Ended") || words == "Does not apply today." {
			failf("%s reads window %q, %q, verdict %q, want window %q and a verdict", label, window, words, verdict, wantWindow)
		}
	}
	return
}

// JRN-SET-POLICY-001.C6, REQ-DEMAND-WINDOWS-001.C1: at the start of the day,
// Monday 00:00, where Sunday's window ending at midnight has just ended, a
// demand set for other days (the weekend whole-day, or Sunday until 00:00) does
// not apply today and has no verdict, in a preview and in the plan entity; a
// demand set to run today, from 00:05 until 00:00, is read for today with its
// verdict.
func TestAWindowEndingAtMidnightIsReadAtTheStartOfTheDay(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: slow, a whole run of the program
		// over a test broker in virtual time.
		t.Skip("slow: a whole run of the program over a test broker in virtual time")
	}
	failf, notApply, runsToday := midnightChecks(t)
	w0 := newPolicyWalkAt(t, time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), filePolicy, "")
	w0.run(func() {
		c := newCard(w0)
		for label, doc := range map[string]string{
			"a whole-day weekend demand":  midnightDoc(`"sat","sun"`, "00:00", "00:00"),
			"a Sunday demand until 00:00": midnightDoc(`"sun"`, "09:05", "00:00"),
		} {
			d := previewPlan(c.previewOnly(policyTopic, `"policy":`+doc)).demand("charge")
			if d == nil {
				failf("%s previewed with no entry at the start of the day", label)
				continue
			}
			win, _ := d["window"].(string)
			words, _ := d["today"].(string)
			v, _ := d["verdict"].(string)
			notApply(label+" at the start of the day (preview)", win, words, v)
		}
		if pv, a := c.askPolicy(midnightDoc(`"sat","sun"`, "00:00", "00:00")); !pv.Accepted || !a.Accepted {
			failf("the weekend policy at the start of the day: preview %+v, change %+v", pv, a)
		}
		w0.r.advance(10 * time.Second)
		win, words, v := midnightRead(t, c, "Does not apply today.")
		notApply("a whole-day weekend demand at the start of the day", win, words, v)
		// Positive at the start of the day: set to run today, until midnight.
		if pv, a := c.askPolicy(midnightDoc(midnightDays, "00:05", "00:00")); !pv.Accepted || !a.Accepted {
			failf("the policy from 00:05: preview %+v, change %+v", pv, a)
		}
		w0.r.advance(10 * time.Second)
		win, words, v = midnightRead(t, c, `"window":"00:05 to 00:00"`)
		runsToday("a demand set to run, from 00:05 until 00:00 at 00:00", "00:05 to 00:00", win, words, v)
	})
}
