package main

import (
	"os"
	"strconv"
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
	if inOwnProcess(t) {
		return
	}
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
	if inOwnProcess(t) {
		return
	}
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
	if inOwnProcess(t) {
		return
	}
	verdictSlow(t)
	for _, k := range []struct {
		name, target string
		stop         string // "": none; "held": in force at the deadline; "released": lifted before it; "late": given after it
		verdict      string
		before       string
	}{
		{"met", "0.1", "", "met", "Target reached."},
		{"missed", "5", "", "missed", "Will miss its "},
		{"stopped", "0.1", "held", "stopped", "Will miss its "},
		{"missed", "5", "released", "missed", "Will miss its "},
		{"missed", "5", "late", "missed", "Will miss its "},
	} {
		t.Run(k.name+" "+k.stop, func(t *testing.T) {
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
				stop := func(command string) {
					if pv, a := c.ask("charger", command); !pv.Accepted || !a.Accepted {
						t.Fatalf("%s: preview %+v, answer %+v", command, pv, a)
					}
				}
				if k.stop == "held" || k.stop == "released" {
					stop(`"command":"stop"`)
				}
				verdictPolicy(t, c, doc)
				at := func(x time.Time) { w.r.advance(x.Sub(w.r.vclk.Now())) }
				switch k.stop {
				case "released":
					// a stop lifted a minute before the deadline is not in force when it is judged
					at(by.Add(-time.Minute))
					stop(`"command":"withdraw","request":"stop"`)
				case "late":
					// a stop given after the deadline was judged did not end the demand
					at(by.Add(10 * time.Second))
					stop(`"command":"stop"`)
				}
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

// verdictWindowFromNow is a window on every day that opened at the start of the
// rig's current minute and ends at 23:00, so the demand is active now and no
// energy delivered before it counts toward it.
func verdictWindowFromNow(w *policyWalk) string {
	return edgeAllDays + `,"from":"` + w.r.vclk.Now().Truncate(time.Minute).Format("15:04") + `","until":"23:00"`
}

// verdictDelivered is the energy, in Wh, the program announces a load has
// delivered to its demand.
func verdictDelivered(t *testing.T, w *policyWalk, load string) float64 {
	t.Helper()
	raw := w.view.get("solcharge/load/" + load + "/delivered_wh")
	if raw == "" {
		return 0 // nothing delivered yet: the program has not announced it
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		t.Fatalf("the delivered energy of %s is not announced: %v", load, err)
	}
	return v
}

// verdictTargetWalk walks a demand of the given target (kWh) step by step until
// it reads "Target reached." or steps run out. It returns the delivered energy
// the program announced after each step (so the step a figure is first announced
// is known) and the step the plan read reached, -1 for none.
func verdictTargetWalk(t *testing.T, targetKWh string, steps int) (announced []float64, reached int) {
	t.Helper()
	reached = -1
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		w.r.pubOn, w.r.every = true, w.r.step
		c := newCard(w)
		doc := clauseDoc("", rank("charger", "charge")+","+rank("heater", "hot"),
			clauseDemand("charge", "charger", verdictWindowFromNow(w)+`,"minimum_power_w":1380,"target_kwh":`+targetKWh),
			clauseDemand("hot", "heater", everyDay))
		verdictPolicy(t, c, doc)
		for i := 0; i < steps && reached < 0; i++ {
			w.r.advance(w.r.step)
			words, verdict := edgeRead(t, c, "charge", func(s string) bool { return s != "" })
			announced = append(announced, verdictDelivered(t, w, "charger"))
			switch {
			case words == "Target reached.":
				reached = i
				if verdict != "met" {
					t.Errorf("the target reached reads verdict %q, want met", verdict)
				}
			case !strings.Contains(words, "expected by"):
				t.Fatalf("under the target the plan reads %q, want an expected time", words)
			}
		}
	})
	return announced, reached
}

// JRN-SET-POLICY-001.C6: a demand reads "Target reached." from the first
// decision step whose delivered energy is at or past its target, and not before.
// The program announces delivered energy only when the charger's meter reports
// it, and stops announcing it once the demand is reached, so the step is pinned
// against a walk of the same demand with a target out of reach, which shows when
// each announced figure first appears. Boundary: a target equal to an announced
// figure reads reached at the step that figure first appears; Near-miss: a target
// one watt-hour past it reads an expected time at that step and reached only at
// the next announced figure.
func TestTodaysPlanReadsTheTargetReachedAtItsExactEdge(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	verdictSlow(t)
	var ref []float64
	t.Run("reference", func(t *testing.T) {
		var none int
		ref, none = verdictTargetWalk(t, "0.5", 40)
		if none >= 0 || len(ref) != 40 {
			t.Fatalf("the reference walk, its target out of reach, read reached at step %d after %d steps", none, len(ref))
		}
	})
	// first[i] is the step the i-th distinct announced figure first appears.
	var first []int
	for i, v := range ref {
		if v > 0 && (len(first) == 0 || v != ref[first[len(first)-1]]) {
			first = append(first, i)
		}
	}
	if len(first) < 3 {
		t.Fatalf("the program announced %d distinct delivered figures in 40 steps (%v), want at least 3", len(first), ref)
	}
	for _, k := range []struct {
		name string
		from int // the announced figure the target is built from
		plus float64
		next int // the announced figure at whose first step the demand reads reached
	}{
		{"at an announced figure", 1, 0, 1},
		{"one watt-hour past it", 1, 1, 2},
	} {
		t.Run(k.name, func(t *testing.T) {
			target := ref[first[k.from]] + k.plus
			_, reached := verdictTargetWalk(t, strconv.FormatFloat(target/1000, 'f', -1, 64), 40)
			want := first[k.next]
			if reached != want {
				t.Fatalf("a target of %.1f Wh reads reached at step %d, want step %d, where %.1f Wh is first announced", target, reached, want, ref[want])
			}
			if before := ref[want-1]; before >= target {
				t.Errorf("the figure announced just before is %.1f Wh, at or past the target of %.1f", before, target)
			}
		})
	}
}

// JRN-SET-POLICY-001.C6, REQ-DEMAND-WINDOWS-001.C1: a forced run with no bound
// is judged by its window: one step before the window ends it reads "Runs at
// ... until END.", and from the minute it ends it reads "Ran at ... until
// END." with no verdict, left out of the summary, in the plan and a preview.
func TestTodaysPlanReadsAForcedRunWhoseWindowHasEnded(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	verdictSlow(t)
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		w.r.pubOn, w.r.every = true, w.r.step
		c := newCard(w)
		hhmm := func(x time.Time) string { return x.Format("15:04") }
		open := w.r.vclk.Now().Truncate(time.Minute).Add(time.Minute)
		end := open.Add(3 * time.Minute)
		win := edgeAllDays + `,"from":"` + hhmm(open) + `","until":"` + hhmm(end) + `"`
		doc := clauseDoc(`"forced_runs":[`+clauseDemand("free", "charger", win+`,"power_w":1380`)+`],`,
			rank("charger", "free")+","+rank("heater", "hot"),
			clauseDemand("hot", "heater", everyDay))
		verdictPolicy(t, c, doc)
		at := func(x time.Time) { w.r.advance(x.Sub(w.r.vclk.Now())) }
		running := "Runs at 1.38 kW until " + hhmm(end) + "."
		ran := "Ran at 1.38 kW until " + hhmm(end) + "."
		at(end.Add(-2 * time.Second))
		words, verdict := edgeRead(t, c, "free", func(s string) bool { return s == running })
		if words != running || verdict != "" {
			t.Errorf("one step before its window ends the forced run reads %q with verdict %q, want %q", words, verdict, running)
		}
		if got := w.view.get("solcharge/site/plan/summary"); got != "no demand to judge today" {
			t.Errorf("with only a running forced run the summary reads %q, want that no demand is judged", got)
		}
		for _, r := range []struct {
			label string
			x     time.Time
		}{{"at the minute its window ends", end}, {"a step after it", end.Add(2 * time.Second)}, {"a minute after it", end.Add(time.Minute)}} {
			at(r.x)
			words, verdict = edgeRead(t, c, "free", func(s string) bool { return s == ran })
			if words != ran || verdict != "" {
				t.Errorf("%s the forced run reads %q with verdict %q, want %q and no verdict", r.label, words, verdict, ran)
			}
		}
		if got := w.view.get("solcharge/site/plan/summary"); got != "no demand to judge today" {
			t.Errorf("with only an ended forced run the summary reads %q, want that no demand is judged", got)
		}
		d := previewPlan(c.previewOnly(policyTopic, `"policy":`+doc)).demand("free")
		if d == nil || d["today"] != ran || d["verdict"] != nil {
			t.Errorf("a preview after the window ended reads %+v, want %q and no verdict", d, ran)
		}
	})
}

// JRN-SET-POLICY-001.C6: a surplus-only demand with a target reads that it
// depends on surplus and is not counted until delivery reaches the target, then
// reads "Target reached." with the verdict met and is counted. Near-miss: the
// same demand with no target, under the same surplus, keeps the surplus words
// and the summary says no demand is left to judge.
func TestTodaysPlanJudgesASurplusOnlyDemandWithATarget(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	verdictSlow(t)

	for _, k := range []struct{ name, target, words, verdict, summary string }{
		{"target", `,"target_kwh":0.05`, "Target reached.", "met", "none of 1 expected to miss"},
		{"no target", ``, "", "", "no demand to judge today"},
	} {
		t.Run(k.name, func(t *testing.T) {
			w := newPolicyWalk(t, filePolicy)
			w.run(func() {
				w.r.pubOn = true
				c := newCard(w)
				doc := clauseDoc("", rank("charger", "sun")+","+rank("heater", "hot"),
					clauseDemand("sun", "charger", verdictWindowFromNow(w)+k.target),
					clauseDemand("hot", "heater", everyDay))
				verdictPolicy(t, c, doc)
				w.r.advance(10 * time.Second)
				surplus := "May run from " + w.r.vclk.Now().Truncate(time.Minute).Format("15:04") + " until 23:00. Whether it is met depends on surplus."
				words, verdict := edgeRead(t, c, "sun", func(s string) bool { return s != "" })
				if words != surplus || verdict != "" || w.view.get("solcharge/site/plan/summary") != "no demand to judge today" {
					t.Errorf("before any surplus the demand reads %q with verdict %q and summary %q, want the surplus words, no verdict and none judged",
						words, verdict, w.view.get("solcharge/site/plan/summary"))
				}
				w.solarOf(7000)
				want := k.words
				if want == "" {
					want = surplus
				}
				for i := 0; i < 60 && words != want; i++ {
					w.r.advance(10 * time.Second)
					words, verdict = edgeRead(t, c, "sun", func(s string) bool { return s != "" })
					if k.target == "" && i == 20 {
						break
					}
				}
				if words != want || verdict != k.verdict {
					t.Errorf("under surplus the demand reads %q with verdict %q, want %q and %q", words, verdict, want, k.verdict)
				}
				if got := w.view.get("solcharge/site/plan/summary"); got != k.summary {
					t.Errorf("under surplus the summary reads %q, want %q", got, k.summary)
				}
			})
		})
	}
}
