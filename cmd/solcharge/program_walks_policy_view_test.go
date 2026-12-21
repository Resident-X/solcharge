package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// The policy and load-view walks: the whole program over a test broker and the
// simulated devices in virtual time, driven by the messages a person's
// home-automation sends and judged by what the program publishes and what the
// loads draw (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY,
// DEC-HA-CARD-AND-ANSWERED-COMMANDS, DEC-ONE-SIMULATED-SITE). Each is slow, a
// whole run of the program, and runs in the daily full run and on demand
// (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY).

const slowWalk = "slow: a whole run of the program over a test broker in virtual time; runs in the daily full run and on demand"

// ifMissed is the sentence a deadline demand carries about its missed deadline.
const ifMissed = "keeps drawing, from the grid if needed"

// ifMissedOf is the missed-deadline sentence an entry of the plan or of a
// preview carries, empty where it has none.
func ifMissedOf(d map[string]any) string {
	s, _ := d["if_deadline_missed"].(string)
	return s
}

// JRN-SET-POLICY-001.C7: the owner reads, for a demand with a deadline, that it
// keeps drawing from the grid if needed until its target is reached or its
// window or session ends, in the policy-change preview, in the plan the
// program publishes and in a one-off target's preview. Positive: a demand with
// a deadline. Near-miss: a demand in the same policy with a target and no
// deadline, and a one-off target with no deadline, carry no such sentence. The
// condition is whether a deadline is set, so there is no further threshold.
func TestADeadlineDemandSaysWhatHappensIfItIsMissedAndOthersSayNothing(t *testing.T) {
	if testing.Short() {
		t.Skip(slowWalk)
	}
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		w.r.pubOn = true
		c := newCard(w)
		w.solarOf(0)
		doc := clauseDoc("", rank("charger", "charge")+","+rank("heater", "hot"),
			clauseDemand("charge", "charger", planFrom+`,"target_kwh":1.38,"deadline":"23:00"`),
			clauseDemand("hot", "heater", planFrom+`,"target_kwh":1`))
		pv := c.previewOnly(policyTopic, `"policy":`+doc)
		if !pv.Accepted {
			t.Fatalf("the policy was previewed as %+v", pv)
		}
		p := previewPlan(pv)
		if s := ifMissedOf(p.demand("charge")); !strings.Contains(s, ifMissed) || !strings.Contains(s, "stops when its target is reached or its window or session ends") {
			t.Errorf("the preview of a deadline demand says %q", s)
		}
		if s := ifMissedOf(p.demand("hot")); s != "" {
			t.Errorf("the preview of a target with no deadline says %q", s)
		}
		if pv, a := c.askPolicy(doc); !pv.Accepted || !a.Accepted {
			t.Fatalf("the policy: preview %+v, change %+v", pv, a)
		}
		w.r.advance(10 * time.Second)
		raw, _ := c.is("solcharge/site/plan", func(s string) bool { return strings.Contains(s, ifMissed) })
		var plan planView
		if err := json.Unmarshal([]byte(raw), &plan); err != nil {
			t.Fatalf("the plan entity is %s", raw)
		}
		if s := ifMissedOf(plan.demand("charge")); !strings.Contains(s, ifMissed) || !strings.Contains(s, "stops when its target is reached or its window or session ends") {
			t.Errorf("the published plan says %q of the deadline demand", s)
		}
		if s := ifMissedOf(plan.demand("hot")); s != "" {
			t.Errorf("the published plan says %q of the demand with no deadline", s)
		}

		// A one-off target: with a deadline it says so; with none it does not.
		by := w.r.vclk.Now().Add(6 * time.Hour).Format(time.RFC3339)
		with := c.previewOnly("solcharge/load/charger/command", fmt.Sprintf(`"command":"target","kwh":1.38,"by":%q`, by))
		if !with.Accepted || !strings.Contains(fmt.Sprint(with.Expected["if_deadline_missed"]), ifMissed) {
			t.Errorf("a one-off target with a deadline was previewed as %+v", with)
		}
		without := c.previewOnly("solcharge/load/charger/command", `"command":"target","kwh":1.38`)
		if !without.Accepted || ifMissedOf(without.Expected) != "" {
			t.Errorf("a one-off target with no deadline was previewed as %+v", without)
		}
	})
}

// shownNow is what the card reads of the topics now, once it has everything the
// program published.
func (c *card) shownNow(topics ...string) string {
	c.caughtUp()
	var b strings.Builder
	for _, t := range topics {
		fmt.Fprintf(&b, "%s=%q;", t, c.view.get(t))
	}
	return b.String()
}

// OBL-USABILITY-001.C3: through the program, a preview of each kind of request
// is answered with what the system expects, and nothing the loads draw or the
// program publishes as in force changes until the same request is sent without
// the preview flag, which then takes effect. Positive, for each of a target, a
// forced run, a stop, a withdrawal and a policy change: the preview is accepted
// and says it is one; near-miss: minutes after it the loads draw as before and
// the published controls and policy read as before; boundary: the very next
// message, the same request for real under the same id, takes effect.
func TestEachRequestKindIsPreviewedWithNoEffectUntilItIsSentForReal(t *testing.T) {
	if testing.Short() {
		t.Skip(slowWalk)
	}
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		w.r.pubOn = true
		c := newCard(w)
		const command = "solcharge/load/charger/command"
		controls := []string{"solcharge/load/charger/forced_run", "solcharge/load/charger/stop", "solcharge/load/charger/target_wh", "solcharge/load/charger/demand_source", "solcharge/site/policy", "solcharge/site/policy/source"}
		n := 0
		// previewed sends the request as a preview and checks it is answered as
		// one with what is expected, and that for the stretch after it nothing
		// drawn or published as in force moves; then sends it for real.
		previewed := func(kind, topic, body string, stretch time.Duration) walkAnswer {
			t.Helper()
			n++
			id := fmt.Sprintf("pv-%d", n)
			cBefore, hBefore := w.r.cp.DrawW(w.r.vclk.Now()), w.r.heaterDrawW(w.r.vclk.Now())
			before := c.shownNow(controls...)
			pv := c.publish(topic, id, body, true)
			if !pv.Accepted || !pv.Preview || pv.Words == "" || pv.Expected == nil {
				t.Errorf("%s: the preview was answered %+v, want an accepted preview with what is expected", kind, pv)
			}
			cAfter, hAfter := w.drawsAfter(stretch)
			if !within(cAfter, cBefore, 120) || !within(hAfter, hBefore, 120) {
				t.Errorf("%s: after the preview the loads draw %.0f W and %.0f W, were %.0f W and %.0f W", kind, cAfter, hAfter, cBefore, hBefore)
			}
			if after := c.shownNow(controls...); after != before {
				t.Errorf("%s: the preview changed what is published as in force:\nbefore %s\nafter  %s", kind, before, after)
			}
			a := c.publish(topic, id, body, false)
			if !a.Accepted || a.Preview {
				t.Errorf("%s: sent for real it was answered %+v", kind, a)
			}
			return a
		}

		// A forced run, then its withdrawal.
		w.solarOf(0)
		w.r.advance(time.Minute)
		previewed("a forced run", command, `"command":"forced_run","power_w":1495,"minutes":60`, 3*time.Minute)
		if ch, _ := w.drawsAfter(3 * time.Minute); !within(ch, 1495, 30) {
			t.Errorf("the forced run, sent for real, has the charger at %.0f W", ch)
		}
		if got, _ := c.is("solcharge/load/charger/forced_run", func(s string) bool { return s == "ON" }); got != "ON" {
			t.Errorf("the forced run, sent for real, is shown %q", got)
		}
		previewed("a withdrawal", command, `"command":"withdraw","request":"forced_run"`, 3*time.Minute)
		if ch, _ := w.drawsAfter(3 * time.Minute); ch > 100 {
			t.Errorf("the withdrawal, sent for real, left the charger at %.0f W", ch)
		}

		// A target, for a load with surplus to deliver it from.
		w.solarOf(2500)
		w.r.advance(3 * time.Minute)
		by := w.r.vclk.Now().Add(6 * time.Hour).Format(time.RFC3339)
		previewed("a target", command, fmt.Sprintf(`"command":"target","kwh":1.38,"by":%q`, by), time.Minute)
		if got, _ := c.is("solcharge/load/charger/target_wh", func(s string) bool { return s != "" && s != "0" }); got == "" {
			t.Errorf("the target, sent for real, is not published")
		}
		w.r.advance(3 * time.Minute)
		previewed("a withdrawal of the target", command, `"command":"withdraw","request":"target"`, time.Minute)

		// A stop, on a drawing load.
		if ch, _ := w.drawsAfter(3 * time.Minute); ch < 1300 {
			t.Fatalf("before the stop the charger draws %.0f W, want it on the surplus", ch)
		}
		previewed("a stop", command, `"command":"stop"`, 3*time.Minute)
		if ch, _ := w.drawsAfter(3 * time.Minute); ch > 100 {
			t.Errorf("the stop, sent for real, left the charger at %.0f W", ch)
		}
		if got, _ := c.is("solcharge/load/charger/stop", func(s string) bool { return s == "ON" }); got != "ON" {
			t.Errorf("the stop, sent for real, is shown %q", got)
		}
		previewed("the stop's withdrawal", command, `"command":"withdraw","request":"stop"`, time.Minute)

		// A policy change: the heater first, on a surplus that serves one load.
		w.idle()
		w.solarOf(3500)
		if ch, hh := w.drawsAfter(6 * time.Minute); ch < 2500 || hh > 100 {
			t.Fatalf("before the change the charger draws %.0f W and the heater %.0f W, want the charger served first", ch, hh)
		}
		previewed("a policy change", policyTopic, `"policy":`+policyJSON(heaterFirst, ""), 3*time.Minute)
		if ch, hh := w.drawsAfter(6 * time.Minute); hh < 1900 || ch > 100 {
			t.Errorf("the policy change, sent for real, has the charger at %.0f W and the heater at %.0f W", ch, hh)
		}
		if got := c.shownNow("solcharge/site/policy/source"); !strings.Contains(got, "owner's last accepted change") {
			t.Errorf("after the change sent for real the policy's source reads %s", got)
		}
	})
}

// REQ-HA-LOAD-PROGRESS-001.C1: the demand source a load publishes reads
// standing policy, scheduled forced run and one-off request as each comes into
// force. Positive: a scheduled forced run is the source at the decision its
// window opens and at the last decision before it closes. Near-miss: one
// decision before it opens the source is still the standing policy. Boundary:
// at the decision its window closes it is the standing policy again, as
// REQ-DEMAND-WINDOWS-001.C1 reads a window (active from its open minute, ended
// from its end minute). A one-off target reads as a one-off request while it is in force.
func TestTheDemandSourceFollowsEachDemandIntoAndOutOfForce(t *testing.T) {
	if testing.Short() {
		t.Skip(slowWalk)
	}
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		// The program decides at each reading, here one every rig step, so a read
		// one step before an edge is the decision made one step before it.
		w.r.pubOn, w.r.every = true, w.r.step
		c := newCard(w)
		const source = "solcharge/load/charger/demand_source"
		open := w.r.vclk.Now().Truncate(time.Minute).Add(3 * time.Minute)
		end := open.Add(3 * time.Minute)
		hhmm := func(x time.Time) string { return x.Format("15:04") }
		win := edgeAllDays + `,"from":"` + hhmm(open) + `","until":"` + hhmm(end) + `"`
		doc := clauseDoc(`"forced_runs":[`+clauseDemand("free", "charger", win+`,"power_w":1380`)+`],`,
			rank("charger", "free")+","+rank("charger", "charge")+","+rank("heater", "hot"),
			clauseDemand("charge", "charger", everyDay), clauseDemand("hot", "heater", everyDay))
		if pv, a := c.askPolicy(doc); !pv.Accepted || !a.Accepted {
			t.Fatalf("the policy: preview %+v, change %+v", pv, a)
		}
		sourceAt := func(x time.Time) string {
			t.Helper()
			w.r.advance(x.Sub(w.r.vclk.Now()))
			c.caughtUp()
			return c.view.get(source)
		}
		step := w.r.step
		if got := sourceAt(w.r.vclk.Now().Add(step)); got != "standing policy" {
			t.Errorf("with a standing demand in force the source reads %q, want standing policy", got)
		}
		if got := sourceAt(open.Add(-step)); got != "standing policy" {
			t.Errorf("one decision before the forced run's window opens the source reads %q, want standing policy", got)
		}
		if got := sourceAt(open); got != "scheduled forced run" {
			t.Errorf("at the decision its window opens the source reads %q, want scheduled forced run", got)
		}
		if got := sourceAt(end.Add(-step)); got != "scheduled forced run" {
			t.Errorf("one decision before its window closes the source reads %q, want scheduled forced run", got)
		}
		if got := sourceAt(end); got != "standing policy" {
			t.Errorf("at the decision its window closes the source reads %q, want standing policy", got)
		}
		// A one-off request is the source while it is in force, and the standing
		// policy again once it is withdrawn.
		if _, a := c.ask("charger", `"command":"target","kwh":1.38`); !a.Accepted {
			t.Fatalf("the one-off target was answered %+v", a)
		}
		if got := sourceAt(w.r.vclk.Now().Add(2 * step)); got != "one-off request" {
			t.Errorf("with a one-off request in force the source reads %q, want one-off request", got)
		}
		if _, a := c.ask("charger", `"command":"withdraw","request":"target"`); !a.Accepted {
			t.Fatalf("the withdrawal was answered %+v", a)
		}
		if got := sourceAt(w.r.vclk.Now().Add(2 * step)); got != "standing policy" {
			t.Errorf("after the one-off request is withdrawn the source reads %q, want standing policy", got)
		}
	})
}

// REQ-HA-LOAD-PROGRESS-001.C4: a deadline demand short of its target is
// published overdue after its deadline, and stops being overdue when its window
// ends or when its session ends. Positive: with the target out of reach the
// load is overdue at the decision its deadline falls in. Near-miss: it is not
// overdue one decision before, is still overdue one decision before its window
// ends, and for a one-off target is still overdue one second before the
// configured absence time has passed after the charger is unplugged. Boundary:
// it is not overdue at the decision its window ends (REQ-DEMAND-WINDOWS-001.C1),
// nor at the decision the absence time is reached, counted as the program counts
// it, from the first decision that finds the charger away.
func TestADeadlineDemandIsOverdueUntilItsWindowOrSessionEnds(t *testing.T) {
	if testing.Short() {
		t.Skip(slowWalk)
	}
	w := newPolicyWalk(t, filePolicy)
	writeTuning(t, w.r.path, "  session_absence: 20s\n")
	absence := configuredDuration(t, w.r.path, "session_absence")
	w.run(func() {
		w.r.pubOn, w.r.step, w.r.every = true, time.Second, time.Second
		c := newCard(w)
		const overdue = "solcharge/load/charger/overdue"
		step := w.r.step
		hhmm := func(x time.Time) string { return x.Format("15:04") }
		w.solarOf(0)
		overdueAt := func(x time.Time) string {
			t.Helper()
			w.r.advance(x.Sub(w.r.vclk.Now()))
			c.caughtUp()
			return c.view.get(overdue)
		}
		// A deadline demand whose 1.38 kWh target the minutes to its deadline
		// cannot deliver, in a window that ends after it.
		deadline := w.r.vclk.Now().Truncate(time.Minute).Add(2 * time.Minute)
		end := deadline.Add(3 * time.Minute)
		doc := clauseDoc("", rank("charger", "charge")+","+rank("heater", "hot"),
			clauseDemand("charge", "charger", edgeAllDays+`,"from":"00:00","until":"`+hhmm(end)+`","target_kwh":1.38,"deadline":"`+hhmm(deadline)+`"`),
			clauseDemand("hot", "heater", everyDay))
		if pv, a := c.askPolicy(doc); !pv.Accepted || !a.Accepted {
			t.Fatalf("the policy: preview %+v, change %+v", pv, a)
		}
		for _, k := range []struct {
			what string
			at   time.Time
			want string
		}{
			{"one decision before its deadline", deadline.Add(-step), "OFF"},
			{"the decision its deadline falls in", deadline, "ON"},
			{"one decision before its window ends", end.Add(-step), "ON"},
			{"the decision its window ends", end, "OFF"},
			{"a minute after its window ends", end.Add(time.Minute), "OFF"},
		} {
			if got := overdueAt(k.at); got != k.want {
				t.Errorf("at %s the standing demand's overdue reads %q, want %q", k.what, got, k.want)
			}
		}

		// A one-off target on a fresh session, past its deadline, with the
		// charger then unplugged.
		w.r.cp.Plug(false)
		w.r.advance(time.Minute)
		w.r.cp.Plug(true)
		w.r.advance(30 * time.Second)
		by := w.r.vclk.Now().Add(time.Minute)
		if pv, a := c.ask("charger", `"command":"target","kwh":1.38,"by":"`+by.Format(time.RFC3339)+`"`); !pv.Accepted || !a.Accepted {
			t.Fatalf("the one-off target: preview %+v, answer %+v", pv, a)
		}
		if got := overdueAt(by.Add(10 * time.Second)); got != "ON" {
			t.Fatalf("a one-off target past its deadline with the target short reads overdue %q, want ON", got)
		}
		w.r.cp.Plug(false)
		// The first decision that finds the charger away starts the absence.
		away := w.r.vclk.Now().Add(step)
		if got := overdueAt(away.Add(absence - step)); got != "ON" {
			t.Errorf("one second before the absence time has passed the one-off target's overdue reads %q, want ON", got)
		}
		if got := overdueAt(away.Add(absence)); got != "OFF" {
			t.Errorf("at the absence time the one-off target's overdue reads %q, want OFF", got)
		}
	})
}
