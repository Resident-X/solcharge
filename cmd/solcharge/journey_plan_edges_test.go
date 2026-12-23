package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Today's plan is walked at the edges where its wording or count changes,
// through the home-automation contract alone, as the clause walk is: the plan
// entity the program announces and the preview answers, in the release rig's
// virtual time (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY,
// DEC-HA-CARD-AND-ANSWERED-COMMANDS, DEC-ONE-SIMULATED-SITE).

const edgeAllDays = `,"days":["mon","tue","wed","thu","fri","sat","sun"]`

var edgeFences int

// edgeFence returns once the card's view has everything the broker accepted
// before the call. The program's publisher waits for the broker to take each
// changed entity before the decision that made it ends, and the view hears the
// broker's messages in the order it took them, so a marker the view publishes
// and hears back has every earlier message behind it. A step's read made after
// it is of the plan that step decided, however slow the delivery, with no
// pause to guess at; a plan that did not change is not announced again, and the
// plan seen is then the step's own.
func edgeFence(t *testing.T, c *card) {
	t.Helper()
	edgeFences++
	marker := fmt.Sprintf("%d", edgeFences)
	c.w.r.b.Publish(t, "solcharge/site/fence", []byte(marker), false)
	if _, ok := c.is("solcharge/site/fence", func(s string) bool { return s == marker }); !ok {
		t.Fatal("the card's view never heard its own marker back from the broker")
	}
}

// edgeRead is the named demand's plan entry in the plan entity, once the card
// has everything the step's decision announced and its words satisfy ok, or the
// last the entity gave.
func edgeRead(t *testing.T, c *card, name string, ok func(words string) bool) (words, verdict string) {
	t.Helper()
	edgeFence(t, c)
	var d map[string]any
	c.is("solcharge/site/plan", func(s string) bool {
		var p planView
		if json.Unmarshal([]byte(s), &p) != nil {
			return false
		}
		d = p.demand(name)
		w, _ := d["today"].(string)
		return d != nil && ok(w)
	})
	words, _ = d["today"].(string)
	verdict, _ = d["verdict"].(string)
	return
}

// JRN-SET-POLICY-001.C6, REQ-DEMAND-WINDOWS-001.C1: a demand is active from the
// minute its window opens and ended from the minute it ends, and the owner reads
// it so. Near-miss: one step (the rig's decision step) before the open a
// scheduled forced run is still upcoming ("from 09:21 until"); Positive: at the
// open it is running ("Runs at … until"). Near-miss: one step before the end a
// demand with a minimum power and a target, and no deadline, is still judged;
// Boundary: at the end it reads "Ended at HH:MM." with no verdict, and still
// does after the end.
func TestAWindowIsActiveFromItsOpenMinuteAndEndedFromItsEndMinute(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: slow, a whole run of the program
		// over a test broker in virtual time.
		t.Skip("slow: a whole run of the program over a test broker in virtual time")
	}
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		// The program decides at each reading, here one every rig step, so a read
		// one step before an edge is the plan as decided one step before it.
		w.r.pubOn, w.r.every = true, w.r.step
		c := newCard(w)
		open := w.r.vclk.Now().Truncate(time.Minute).Add(3 * time.Minute)
		end := open.Add(3 * time.Minute)
		hhmm := func(x time.Time) string { return x.Format("15:04") }
		win := edgeAllDays + `,"from":"` + hhmm(open) + `","until":"` + hhmm(end) + `"`
		doc := clauseDoc(`"forced_runs":[`+clauseDemand("free", "charger", win+`,"power_w":1380,"bound":"duration","duration":"1m"`)+`],`,
			rank("charger", "free")+","+rank("charger", "charge")+","+rank("heater", "hot"),
			clauseDemand("charge", "charger", win+`,"minimum_power_w":1380,"target_kwh":0.05`),
			clauseDemand("hot", "heater", everyDay))
		if pv, a := c.askPolicy(doc); !pv.Accepted || !a.Accepted {
			t.Fatalf("the policy: preview %+v, change %+v", pv, a)
		}
		at := func(x time.Time) { w.r.advance(x.Sub(w.r.vclk.Now())) }
		prefix := func(p string) func(string) bool { return func(s string) bool { return strings.HasPrefix(s, p) } }
		run := func(x time.Time, name string, ok func(string) bool) (string, string) {
			t.Helper()
			at(x)
			words, verdict := edgeRead(t, c, name, ok)
			return words, verdict
		}

		// Near-miss: one step before the window opens the forced run is upcoming.
		words, _ := run(open.Add(-2*time.Second), "free", prefix("Runs at 1.38 kW from "))
		if want := fmt.Sprintf("Runs at 1.38 kW from %s until %s.", hhmm(open), hhmm(open.Add(time.Minute))); words != want {
			t.Errorf("one step before it opens, the forced run reads %q, want %q", words, want)
		}
		// Positive: at the minute it opens the forced run is running.
		// The run is bounded to one minute, so it reads when it is expected to
		// stop, not its window's end (JRN-SET-POLICY-001.C6).
		words, _ = run(open, "free", prefix("Runs at 1.38 kW until "))
		if want := fmt.Sprintf("Runs at 1.38 kW until %s.", hhmm(open.Add(time.Minute))); words != want {
			t.Errorf("at the minute it opens, the forced run reads %q, want %q", words, want)
		}
		// Near-miss: one step before the end the demand is still judged.
		words, verdict := run(end.Add(-2*time.Second), "charge", func(s string) bool { return s != "" })
		if strings.HasPrefix(words, "Ended") || verdict == "" {
			t.Errorf("one step before it ends, the demand reads %q with verdict %q, want it still judged", words, verdict)
		}
		// Boundary: at the minute it ends, and after, it is ended with no verdict.
		// Ascending order: the clock never moves back, so the exact end minute must be read first.
		for _, r := range []struct {
			label string
			x     time.Time
		}{{"at the minute it ends", end}, {"a step after it ends", end.Add(2 * time.Second)}, {"a minute after it ends", end.Add(time.Minute)}} {
			label := r.label
			at(r.x)
			words, verdict = edgeRead(t, c, "charge", prefix("Ended"))
			if want := "Ended at " + hhmm(end) + "."; words != want || verdict != "" {
				t.Errorf("%s the demand reads %q with verdict %q, want %q and no verdict", label, words, verdict, want)
			}
		}
		// The ended window is read the same in a preview.
		d := previewPlan(c.previewOnly(policyTopic, `"policy":`+doc)).demand("charge")
		if d == nil || d["today"] != "Ended at "+hhmm(end)+"." || d["verdict"] != nil {
			t.Errorf("a preview of the ended window reads %+v", d)
		}
	})
}

// JRN-SET-POLICY-001.C6: the owner reads when grid would be needed. With a
// window from 10:00 and 1.38 kWh, the cautious rate puts the latest start 75
// minutes before the deadline, so the demand turns urgent exactly there.
// Near-miss: a deadline a minute later than the threshold (11:16) reads "No grid
// needed now. Grid from 10:01 if still short."; Boundary: at the threshold
// (11:15) and a minute earlier (11:14) it reads "Needs grid from 10:00."
func TestTodaysPlanSaysGridIsNeededFromTheLatestStartExactly(t *testing.T) {
	if testing.Short() {
		// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: slow, a whole run of the program
		// over a test broker in virtual time.
		t.Skip("slow: a whole run of the program over a test broker in virtual time")
	}
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		c := newCard(w)
		doc := func(deadline string) string {
			return clauseDoc("", rank("charger", "charge")+","+rank("heater", "hot"),
				clauseDemand("charge", "charger", planFrom+`,"target_kwh":1.38,"deadline":"`+deadline+`"`),
				clauseDemand("hot", "heater", everyDay))
		}
		for _, k := range []struct{ deadline, grid string }{
			{"11:16", "No grid needed now. Grid from 10:01 if still short."},
			{"11:15", "Needs grid from 10:00."},
			{"11:14", "Needs grid from 10:00."},
		} {
			want := "Runs from 10:00. 1.38 kWh expected by 11:00. In time for its " + k.deadline + " deadline. " + k.grid
			pre := previewPlan(c.previewOnly(policyTopic, `"policy":`+doc(k.deadline)))
			if d := pre.demand("charge"); d == nil || d["today"] != want || d["verdict"] != "met" {
				t.Errorf("a preview of a deadline of %s reads %+v, want %q", k.deadline, d, want)
			}
			if pv, a := c.askPolicy(doc(k.deadline)); !pv.Accepted || !a.Accepted {
				t.Fatalf("the policy with a deadline of %s: preview %+v, change %+v", k.deadline, pv, a)
			}
			w.r.advance(10 * time.Second)
			words, verdict := edgeRead(t, c, "charge", func(s string) bool { return strings.Contains(s, k.deadline+" deadline") })
			if words != want || verdict != "met" {
				t.Errorf("with a deadline of %s the plan reads %q with verdict %q, want %q", k.deadline, words, verdict, want)
			}
		}
	})
}

// JRN-SET-POLICY-001.C6: the plan's summary counts the demands judged today and
// those expected to miss. A met charger demand and a heater demand with a target
// and a deadline it cannot meet read "1 of 2 expected to miss", in the plan
// entity and in the preview's answer; a surplus-only demand and a demand that
// does not apply today are left out of the count.
func TestTodaysPlanSummaryCountsAMetAndAMissedDemandOnly(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: slow, a whole run of the program
		// over a test broker in virtual time.
		t.Skip("slow: a whole run of the program over a test broker in virtual time")
	}
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		c := newCard(w)
		doc := clauseDoc("", rank("charger", "charge")+","+rank("heater", "hot")+","+rank("heater", "surplus")+","+rank("heater", "weekend"),
			clauseDemand("charge", "charger", planFrom+`,"target_kwh":1.38,"deadline":"23:00"`),
			clauseDemand("hot", "heater", planFrom+`,"target_kwh":20,"deadline":"12:00"`),
			clauseDemand("surplus", "heater", everyDay),
			clauseDemand("weekend", "heater", weekendOnly))
		const summary = "1 of 2 expected to miss"
		pre := c.previewOnly(policyTopic, `"policy":`+doc)
		p := previewPlan(pre)
		if !pre.Accepted || p.Summary != summary || pre.Words != "With this standing policy, "+summary+" today." {
			t.Errorf("the preview reads %q, summary %q, want %q", pre.Words, p.Summary, summary)
		}
		if pv, a := c.askPolicy(doc); !pv.Accepted || !a.Accepted {
			t.Fatalf("the policy: preview %+v, change %+v", pv, a)
		}
		w.r.advance(10 * time.Second)
		raw, _ := c.is("solcharge/site/plan", func(s string) bool { return strings.Contains(s, `"demand":"weekend"`) && strings.Contains(s, "1 of 2") })
		var plan planView
		if json.Unmarshal([]byte(raw), &plan) != nil || plan.Summary != summary {
			t.Fatalf("the plan entity is %s, want summary %q", raw, summary)
		}
		for name, want := range map[string]string{"charge": "met", "hot": "expected to miss", "surplus": "", "weekend": ""} {
			if v, _ := plan.demand(name)["verdict"].(string); v != want {
				t.Errorf("%s has verdict %q, want %q", name, v, want)
			}
		}
		if got := w.view.get("solcharge/site/plan/summary"); got != summary {
			t.Errorf("the summary entity reads %q, want %q", got, summary)
		}
	})
}
