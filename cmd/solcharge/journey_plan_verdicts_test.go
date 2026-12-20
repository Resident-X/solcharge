package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

// Today's plan is walked at each wording branch of a demand's expected outcome,
// through the home-automation contract alone: the plan entity the program
// announces, its summary and the preview's answers, in the release rig's
// virtual time (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY,
// DEC-HA-CARD-AND-ANSWERED-COMMANDS, DEC-ONE-SIMULATED-SITE). It reuses the
// edge walk's reads.

// verdictSlow skips a walk under -short: a whole run of the program over a
// test broker in virtual time (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY).
func verdictSlow(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time")
	}
}

// verdictPolicy commits the policy and fails the walk when it is refused.
func verdictPolicy(t *testing.T, c *card, doc string) {
	t.Helper()
	if pv, a := c.askPolicy(doc); !pv.Accepted || !a.Accepted {
		t.Fatalf("the policy: preview %+v, change %+v", pv, a)
	}
}

// JRN-SET-POLICY-001.C6: a demand whose target has been delivered reads "Target
// reached." with the verdict met, while it is in its window. Near-miss: the
// same demand before delivery reaches the target is still judged with an
// expected time and no "Target reached."
func TestTodaysPlanSaysTheTargetIsReachedOnceDeliveryReachesIt(t *testing.T) {
	verdictSlow(t)
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		w.r.pubOn, w.r.every = true, w.r.step
		c := newCard(w)
		doc := clauseDoc("", rank("charger", "charge")+","+rank("heater", "hot"),
			clauseDemand("charge", "charger", everyDay+`,"minimum_power_w":1380,"target_kwh":0.3`),
			clauseDemand("hot", "heater", everyDay))
		verdictPolicy(t, c, doc)
		w.r.advance(2 * time.Second)
		words, verdict := edgeRead(t, c, "charge", func(s string) bool { return s != "" })
		if strings.Contains(words, "Target reached.") || !strings.Contains(words, "expected by") {
			t.Errorf("before delivery reaches the target the demand reads %q, want it judged with an expected time", words)
		}
		reached := false
		for i := 0; i < 60 && !reached; i++ {
			w.r.advance(10 * time.Second)
			words, verdict = edgeRead(t, c, "charge", func(s string) bool { return true })
			reached = words == "Target reached."
		}
		if !reached || verdict != "met" {
			t.Errorf("after delivery the demand reads %q with verdict %q, want %q and met", words, verdict, "Target reached.")
		}
	})
}

// JRN-SET-POLICY-001.C6: a demand with a minimum power and neither a target nor
// a deadline reads "Runs at least ... It has no target to judge." with no
// verdict, in the plan entity and in a preview. Near-miss: a surplus-only demand
// in the same window reads that it depends on surplus.
func TestTodaysPlanSaysAMinimumPowerDemandHasNoTargetToJudge(t *testing.T) {
	verdictSlow(t)
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		c := newCard(w)
		doc := clauseDoc("", rank("charger", "floor")+","+rank("heater", "hot"),
			clauseDemand("floor", "charger", planFrom+`,"minimum_power_w":1380`),
			clauseDemand("hot", "heater", planFrom))
		const floor = "Runs at least 1.38 kW from 10:00 until 23:00. It has no target to judge."
		const surplus = "May run from 10:00 until 23:00. Whether it is met depends on surplus."
		pre := previewPlan(c.previewOnly(policyTopic, `"policy":`+doc))
		verdictPolicy(t, c, doc)
		w.r.advance(10 * time.Second)
		for _, r := range []struct{ where, name, want string }{{"preview", "floor", floor}, {"preview", "hot", surplus}} {
			if d := pre.demand(r.name); d == nil || d["today"] != r.want || d["verdict"] != nil {
				t.Errorf("a %s of %s reads %+v, want %q and no verdict", r.where, r.name, d, r.want)
			}
		}
		for name, want := range map[string]string{"floor": floor, "hot": surplus} {
			words, verdict := edgeRead(t, c, name, func(s string) bool { return s == want })
			if words != want || verdict != "" {
				t.Errorf("the plan reads %q with verdict %q for %s, want %q and no verdict", words, verdict, name, want)
			}
		}
		if got := w.view.get("solcharge/site/plan/summary"); got != "no demand to judge today" {
			t.Errorf("the summary reads %q, want that no demand is judged", got)
		}
	})
}

// JRN-SET-POLICY-001.C6: a target with no deadline is judged against the end of
// its window, and a result exactly at the window's end counts as met. With a
// window from 10:00 and 1.38 kWh at the demand's 1.38 kW, the result is due at
// 11:00. Boundary: a window ending at 11:00 reads met; Near-miss: one minute
// earlier (10:59) reads that it will miss; one minute later (11:01) reads met.
func TestTodaysPlanJudgesATargetWithNoDeadlineAgainstTheEndOfItsWindow(t *testing.T) {
	verdictSlow(t)
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		c := newCard(w)
		doc := func(end string) string {
			return clauseDoc("", rank("charger", "charge")+","+rank("heater", "hot"),
				clauseDemand("charge", "charger", edgeAllDays+`,"from":"10:00","until":"`+end+`","minimum_power_w":1380,"target_kwh":1.38`),
				clauseDemand("hot", "heater", everyDay))
		}
		for _, k := range []struct{ end, want, verdict string }{
			{"10:59", "Will miss the end of its window at 10:59. 1.38 kWh expected by 11:00.", "expected to miss"},
			{"11:00", "Runs from 10:00. 1.38 kWh expected by 11:00. In time for the end of its window at 11:00.", "met"},
			{"11:01", "Runs from 10:00. 1.38 kWh expected by 11:00. In time for the end of its window at 11:01.", "met"},
		} {
			pre := previewPlan(c.previewOnly(policyTopic, `"policy":`+doc(k.end)))
			if d := pre.demand("charge"); d == nil || d["today"] != k.want || d["verdict"] != k.verdict {
				t.Errorf("a preview of a window ending at %s reads %+v, want %q", k.end, d, k.want)
			}
			verdictPolicy(t, c, doc(k.end))
			w.r.advance(10 * time.Second)
			words, verdict := edgeRead(t, c, "charge", func(s string) bool { return strings.Contains(s, "window at "+k.end) })
			if words != k.want || verdict != k.verdict {
				t.Errorf("with a window ending at %s the plan reads %q with verdict %q, want %q and %s", k.end, words, verdict, k.want, k.verdict)
			}
		}
	})
}

// verdictCapped is a walk of the program whose configuration, given at start,
// caps the site's grid import at limitW.
func verdictCapped(t *testing.T, limitW string) *policyWalk {
	t.Helper()
	w := newPolicyWalk(t, filePolicy)
	b, err := os.ReadFile(w.r.path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "  import_limit_w: 0\n") {
		t.Fatal("the configuration has no import limit to state")
	}
	text := strings.Replace(string(b), "  import_limit_w: 0\n", "  import_limit_w: "+limitW+"\n", 1)
	if err := os.WriteFile(w.r.path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return w
}

// JRN-SET-POLICY-001.C6: a deadline demand whose load can deliver nothing, the
// site's grid import being capped to nothing, reads that its target is not
// expected to be reached, with the verdict expected to miss. Near-miss: the
// same demand with no cap reads the energy expected by a time, and is met.
func TestTodaysPlanSaysATargetIsNotExpectedWhenTheLoadCanDeliverNothing(t *testing.T) {
	verdictSlow(t)
	doc := clauseDoc("", rank("charger", "charge")+","+rank("heater", "hot"),
		clauseDemand("charge", "charger", planFrom+`,"target_kwh":1.38,"deadline":"23:00"`),
		clauseDemand("hot", "heater", everyDay))
	for _, k := range []struct{ name, limit, want, verdict string }{
		{"no cap", "0", "Runs from 10:00. 1.38 kWh expected by 11:00. In time for its 23:00 deadline. No grid needed now. Grid from 21:45 if still short.", "met"},
		{"a cap of nothing", "0.0001", "Will miss its 23:00 deadline. Its target is not expected to be reached. Needs grid from 10:00.", "expected to miss"},
	} {
		t.Run(k.name, func(t *testing.T) {
			w := verdictCapped(t, k.limit)
			w.run(func() {
				c := newCard(w)
				d := previewPlan(c.previewOnly(policyTopic, `"policy":`+doc)).demand("charge")
				if d == nil || d["today"] != k.want || d["verdict"] != k.verdict {
					t.Errorf("%s: a preview reads %+v, want %q", k.name, d, k.want)
				}
				verdictPolicy(t, c, doc)
				w.r.advance(10 * time.Second)
				words, verdict := edgeRead(t, c, "charge", func(s string) bool { return s != "" })
				if words != k.want || verdict != k.verdict {
					t.Errorf("%s: the plan reads %q with verdict %q, want %q and %s", k.name, words, verdict, k.want, k.verdict)
				}
			})
		})
	}
}

// REQ-DEADLINE-OUTCOME-001.C1, JRN-SET-POLICY-001.C6: once its window has ended
// after its deadline, a deadline demand reads its outcome in today's plan: met
// when its target was reached, missed when the window was too small for it,
// stopped when a one-off stop was in force when the deadline was judged.
// Near-miss: one step before the window ends the demand is still judged and
// shows no outcome; Boundary: at the minute the window ends the outcome shows.
func TestTodaysPlanShowsAnEndedDemandsOutcome(t *testing.T) {
	verdictSlow(t)
	for _, k := range []struct {
		name, target string
		stop         bool
		verdict      string
		before       string
	}{
		{"met", "0.1", false, "met", "Target reached."},
		{"missed", "5", false, "missed", "Will miss its "},
		{"stopped", "0.1", true, "stopped", "Will miss its "},
	} {
		t.Run(k.name, func(t *testing.T) {
			w := newPolicyWalk(t, filePolicy)
			w.run(func() {
				w.r.pubOn, w.r.every = true, w.r.step
				c := newCard(w)
				from := w.r.vclk.Now().Truncate(time.Minute)
				hhmm := func(x time.Time) string { return x.Format("15:04") }
				by, end := from.Add(8*time.Minute), from.Add(12*time.Minute)
				win := edgeAllDays + `,"from":"` + hhmm(from) + `","until":"` + hhmm(end) + `","target_kwh":` + k.target + `,"deadline":"` + hhmm(by) + `"`
				doc := clauseDoc("", rank("charger", "charge")+","+rank("heater", "hot"),
					clauseDemand("charge", "charger", win), clauseDemand("hot", "heater", everyDay))
				if k.stop {
					if pv, a := c.ask("charger", `"command":"stop"`); !pv.Accepted || !a.Accepted {
						t.Fatalf("the stop: preview %+v, answer %+v", pv, a)
					}
				}
				verdictPolicy(t, c, doc)
				at := func(x time.Time) { w.r.advance(x.Sub(w.r.vclk.Now())) }
				at(end.Add(-2 * time.Second))
				words, verdict := edgeRead(t, c, "charge", func(s string) bool { return s != "" })
				if !strings.HasPrefix(words, k.before) || strings.HasPrefix(words, strings.ToUpper(k.name[:1])+k.name[1:]+".") || verdict == k.verdict && k.name != "met" {
					t.Errorf("one step before the window ends the demand reads %q with verdict %q, want it still judged (%q) with no outcome", words, verdict, k.before)
				}
				at(end)
				prefix := strings.ToUpper(k.name[:1]) + k.name[1:] + ". "
				words, verdict = edgeRead(t, c, "charge", func(s string) bool { return strings.HasPrefix(s, "Ended") || strings.HasPrefix(s, prefix) })
				if !strings.HasPrefix(words, prefix) || verdict != k.verdict {
					t.Errorf("at the minute the window ends the demand reads %q with verdict %q, want its %s outcome", words, verdict, k.name)
				}
			})
		})
	}
}

// JRN-SET-POLICY-001.C6: when no demand is left to judge today (every demand is
// surplus-only or has a minimum power and no target) the plan entity and its
// summary say no demand is judged, and the preview says so in its own words.
// Near-miss: adding one judged demand reads "none of 1 expected to miss".
func TestTodaysPlanSummarySaysWhenNoDemandIsLeftToJudge(t *testing.T) {
	verdictSlow(t)
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		c := newCard(w)
		prio := rank("charger", "floor") + "," + rank("heater", "hot") + ","
		none := clauseDoc("", prio+rank("charger", "extra"),
			clauseDemand("floor", "charger", planFrom+`,"minimum_power_w":1380`),
			clauseDemand("hot", "heater", planFrom),
			clauseDemand("extra", "charger", weekendOnly))
		one := clauseDoc("", prio+rank("charger", "charge"),
			clauseDemand("floor", "charger", planFrom+`,"minimum_power_w":1380`),
			clauseDemand("hot", "heater", planFrom),
			clauseDemand("charge", "charger", planFrom+`,"target_kwh":1.38,"deadline":"23:00"`))
		for _, k := range []struct{ name, doc, summary, preview string }{
			{"none", none, "no demand to judge today", "With this standing policy, no demand is judged today."},
			{"one", one, "none of 1 expected to miss", "With this standing policy, none of 1 expected to miss today."},
		} {
			pre := c.previewOnly(policyTopic, `"policy":`+k.doc)
			if p := previewPlan(pre); !pre.Accepted || pre.Words != k.preview || p.Summary != k.summary {
				t.Errorf("%s: the preview reads %q with summary %q, want %q and %q", k.name, pre.Words, p.Summary, k.preview, k.summary)
			}
			verdictPolicy(t, c, k.doc)
			w.r.advance(10 * time.Second)
			edgeFence(t, c)
			raw, _ := c.is("solcharge/site/plan", func(s string) bool { return strings.Contains(s, `"summary":"`+k.summary+`"`) })
			if !strings.Contains(raw, `"summary":"`+k.summary+`"`) {
				t.Errorf("%s: the plan entity is %s, want summary %q", k.name, raw, k.summary)
			}
			if got := w.view.get("solcharge/site/plan/summary"); got != k.summary {
				t.Errorf("%s: the summary entity reads %q, want %q", k.name, got, k.summary)
			}
		}
	})
}
