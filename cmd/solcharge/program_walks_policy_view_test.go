package main

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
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
	if inOwnProcess(t) {
		return
	}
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
	if inOwnProcess(t) {
		return
	}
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

// loadStates is every state a load's state entity published, in order.
func (w *unreachableWalk) statesOf(load string) []string {
	w.settle()
	return w.avail["solcharge/load/"+load+"/state"]
}

// REQ-HA-LOAD-PROGRESS-001.C3: a load that reports it has all it needs is
// published idle, and a load that stops without that report is not; neither is
// published faulted or not responding, and a load published idle raises no
// fault or not-responding alert. The on/off example profile load runs on a simulated
// device that can report it is satisfied, with the other load out of the way.
// Positive: the satisfied load is published idle. Near-miss: the same load,
// stopped by itself with no such report, is never published idle. Boundary: the
// first decision after the report is the one that publishes idle, and the load
// is off or running, not idle, at the decision before.
func TestAnIdleLoadIsPublishedIdleAndNeverFaultedAndOneStoppedWithoutTheReportIsNot(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	runUnreachableWalk(t, func(w *unreachableWalk) {
		const dev = "onoff-device"
		const alerts = "solcharge/load/" + dev + "/alerts"
		device, other := w.fleet.Device(dev), w.fleet.Device("device")
		other.SetUnavailable(true)
		other.Report()
		w.advance(20 * time.Minute)
		w.waitFor("the on/off load runs on the surplus", func() bool { return w.v.seen["solcharge/load/"+dev+"/state"] == "running" })

		// Near-miss: stopped by itself, with no report that it has all it needs.
		device.ChangeByItself(false)
		w.advance(3 * time.Minute)
		for _, s := range w.statesOf(dev) {
			if s == "idle" {
				t.Fatalf("a load that stopped with no satisfied report was published idle: %v", w.statesOf(dev))
			}
		}

		// Boundary: the decision before the report publishes what it did, the one
		// after publishes idle.
		device.Satisfy(true)
		w.advance(0)
		if got := w.get("solcharge/load/" + dev + "/state"); got == "idle" {
			t.Errorf("the load is published idle before the report reached a decision")
		}
		device.Report()
		w.advance(time.Second)
		w.waitFor("the satisfied load is published idle at the first decision after its report", func() bool { return w.v.seen["solcharge/load/"+dev+"/state"] == "idle" })
		n, a := len(w.statesOf(dev)), len(w.avail[alerts])
		w.advance(10 * time.Minute)
		for _, s := range w.statesOf(dev)[n-1:] {
			if s != "idle" {
				t.Errorf("a load published idle was also published %q: %v", s, w.statesOf(dev)[n-1:])
			}
		}
		for _, c := range w.avail[alerts][a:] {
			if c != "0" {
				t.Errorf("an idle load raised an alert: the count read %q", c)
			}
		}
		for _, s := range w.statesOf(dev) {
			if s == "faulted" || s == "not responding" {
				t.Errorf("the load was published %q: %v", s, w.statesOf(dev))
			}
		}
		if got := w.get(alerts); got != "0" {
			t.Errorf("an idle load shows %s alerts, want 0", got)
		}
	})
}

// REQ-HA-LOAD-PROGRESS-001.C3: a load that has delivered its target is
// published reached, never faulted or not responding, and raises no fault or
// not-responding alert while it is. Positive: a charger charged to a target is
// published reached at the decision its delivered energy crosses the target,
// and stops drawing. Near-miss: at every decision before it, with the energy
// delivered the load publishes short of the target, it is not reached, and the
// last of them is short by no more than one decision's energy. Boundary: the
// decision that crosses the target is the very next one, so the flip is at the
// target and not before or after it. The delivered energy shown is the one the
// program judges the target by; once the target is reached the load stops
// publishing it, so the last figure shown is of the decision before.
func TestALoadAtItsTargetIsPublishedReachedAndNotBefore(t *testing.T) {
	if testing.Short() {
		t.Skip(slowWalk)
	}
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		w.r.pubOn = true
		c := newCard(w)
		const load = "solcharge/load/charger/"
		w.solarOf(0)
		w.r.advance(time.Minute)
		// The session's energy so far is already counted, so the target is 100 Wh
		// beyond it.
		if _, a := c.ask("charger", fmt.Sprintf(`"command":"target","kwh":%.6f`, (w.r.cp.EnergyWh()+100)/1000)); !a.Accepted {
			t.Fatalf("the target was answered %+v", a)
		}
		notFaulted := func(what string) {
			t.Helper()
			if s := c.view.get(load + "state"); s == "faulted" || s == "not responding" {
				t.Errorf("%s the charger is published %q", what, s)
			}
			if a := c.view.get(load + "alerts/attributes"); strings.Contains(a, `"fault"`) || strings.Contains(a, `"not-responding"`) {
				t.Errorf("%s the charger raised %s", what, a)
			}
		}
		w.solarOf(6000)
		var target, short, perDecision, last float64
		reached := false
		for i := 0; i < 100 && !reached; i++ {
			w.r.advance(w.r.every)
			c.caughtUp()
			notFaulted("on the way to its target")
			state, delivered := c.view.get(load+"state"), c.number(load+"delivered_wh")
			if tg := c.number(load + "target_wh"); tg > 0 {
				target = tg
			}
			if delivered > 0 && last > 0 {
				perDecision = max(perDecision, delivered-last)
			}
			if delivered > 0 {
				last = delivered
			}
			if state == "reached" {
				reached = true
				break
			}
			if target > 0 && delivered >= target+0.05 {
				t.Fatalf("the charger is published %q with %.1f Wh of %.1f Wh delivered", state, delivered, target)
			}
			if delivered > 0 {
				short = target - delivered
			}
		}
		if !reached {
			t.Fatalf("the charger never read reached")
		}
		if perDecision <= 0 || short < 0 || short > perDecision+0.1 {
			t.Errorf("the load was published reached after a decision with %.1f Wh to go, where one decision delivers %.1f Wh", short, perDecision)
		}
		w.solarOf(0)
		w.r.advance(2 * time.Minute)
		c.caughtUp()
		notFaulted("at its target")
		for i := 0; i < 20; i++ {
			w.r.advance(w.r.every)
			c.caughtUp()
			if s := c.view.get(load + "state"); s != "reached" {
				t.Errorf("a charger past its target is published %q", s)
			}
			notFaulted("past its target")
		}
		if ch := w.r.cp.DrawW(w.r.vclk.Now()); ch > 100 {
			t.Errorf("a charger at its target still draws %.0f W", ch)
		}
	})
}

// siteLimitAmps sets the site's configured hard limit, in amps, in the
// configuration the walk runs on and reads it back.
func siteLimitAmps(t *testing.T, path string, amps float64) float64 {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(b), "  hard_limit_a: 63\n", "  hard_limit_a: "+strconv.FormatFloat(amps, 'g', -1, 64)+"\n", 1)
	if text == string(b) {
		t.Fatal("the configuration has no site hard limit of 63 A to set")
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^  hard_limit_a: (\S+)$`).FindSubmatch([]byte(text))
	got, err := strconv.ParseFloat(string(m[1]), 64)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// JRN-OVERRIDE-001.C5, OBL-SAFETY-001.C8, DEF-HARD-LIMIT: a forced run in force
// when a policy change arrives is held to the room the configured site limit
// leaves, and its command never goes above the load's hard limit. The heater's
// forced run of 2000 W and the charger's of 1495 W are in force, the site limit
// leaving the charger room; a policy change then arrives and the run is read
// across it. Positive: room one watt over the run's draw, and room exactly
// equal to it, leave the run at its draw before and after the change.
// Near-miss: room one watt short holds it to the step below, its 6 A floor,
// before and after. The charger's own limit, 32 A, is never passed by any
// command it is given, with a run at that limit in force across the change.
func TestAForcedRunAcrossAPolicyChangeIsHeldToTheRoomTheSiteLimitLeaves(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		t.Skip(slowWalk)
	}
	// The charger is reckoned at its 230 V, and the heater, commanded in watts,
	// at the lowest voltage its profile allows, 200 V, so its current is never
	// undercounted.
	const runW, heaterW, volts, heaterMinV = 1495.0, 2000.0, 230.0, 200.0
	for _, k := range []struct {
		what    string
		roomW   float64
		reduced bool
	}{
		{"room one watt over its draw", runW + 1, false},
		{"room exactly equal to its draw", runW, false},
		{"room one watt short of its draw", runW - 1, true},
	} {
		t.Run(k.what, func(t *testing.T) {
			w := newPolicyWalk(t, filePolicy)
			// Only the site's limit is set: the heater's current plus the run's room.
			limit := siteLimitAmps(t, w.r.path, heaterW/heaterMinV+k.roomW/volts)
			w.run(func() {
				w.r.pubOn = true
				c := newCard(w)
				w.solarOf(0)
				// The heater's run is in force first, taking its current of the site's.
				if _, a := c.ask("heater", `"command":"forced_run","power_w":2000,"minutes":60`); !a.Accepted {
					t.Fatalf("the heater's forced run was answered %+v", a)
				}
				if _, hh := w.drawsAfter(3 * time.Minute); !within(hh, heaterW, 50) {
					t.Fatalf("the heater's run draws %.0f W, want %.0f W (site limit %.4f A)", hh, heaterW, limit)
				}
				if _, a := c.ask("charger", `"command":"forced_run","power_w":1495,"minutes":60`); !a.Accepted {
					t.Fatalf("the forced run was answered %+v", a)
				}
				before, _ := w.drawsAfter(3 * time.Minute)
				// The policy change arrives with both runs in force.
				if pv, a := c.askPolicy(walkDoc(heaterFirst, "", "")); !pv.Accepted || !a.Accepted {
					t.Fatalf("the policy change: preview %+v, change %+v", pv, a)
				}
				ch, hh := w.drawsAfter(4 * time.Minute)
				if !within(ch, before, 15) || !within(hh, heaterW, 50) {
					t.Errorf("the change moved the loads: the charger from %.0f W to %.0f W, the heater to %.0f W", before, ch, hh)
				}
				if got := ch < runW-15; got != k.reduced {
					t.Errorf("with %s the run draws %.0f W, reduced %v, want reduced %v (site limit %.4f A)", k.what, ch, got, k.reduced, limit)
				}
			})
		})
	}
	// A one-off or scheduled run above the load's limit is refused where it is
	// given, so no request carries more than the limit into the program: the
	// boundary is the limit itself. The run at the limit is held at it, and
	// one watt over is refused, before and after the change.
	t.Run("the load's hard limit", func(t *testing.T) {
		w := newPolicyWalk(t, filePolicy)
		w.run(func() {
			w.r.pubOn = true
			c := newCard(w)
			w.solarOf(20000)
			if pv, a := c.ask("charger", `"command":"forced_run","power_w":7361,"minutes":60`); pv.Accepted || a.Accepted || !strings.Contains(joined(a), "limit") {
				t.Fatalf("a run one watt over the limit was answered %+v, %+v", pv, a)
			}
			if _, a := c.ask("charger", `"command":"forced_run","power_w":7360,"minutes":60`); !a.Accepted {
				t.Fatalf("the forced run at the load's limit was answered %+v", a)
			}
			ch, _ := w.drawsAfter(4 * time.Minute)
			if !within(ch, 7360, 150) {
				t.Fatalf("with surplus far above its limit the run draws %.0f W, want its limit 7360 W", ch)
			}
			if pv, a := c.askPolicy(walkDoc(heaterFirst, "", "")); !pv.Accepted || !a.Accepted {
				t.Fatalf("the policy change: preview %+v, change %+v", pv, a)
			}
			ch, _ = w.drawsAfter(4 * time.Minute)
			if !within(ch, 7360, 150) {
				t.Errorf("across the change the run draws %.0f W, want its limit 7360 W", ch)
			}
			peak := 0.0
			for _, a := range w.r.cp.LimitsSeen() {
				peak = max(peak, a)
			}
			if peak > 32+1e-6 || peak < 32-0.5 {
				t.Errorf("the highest limit the charger was given is %.2f A, want its 32 A hard limit and no more", peak)
			}
		})
	})
}

// capRun is a charger on a deadline demand, set by a policy change that
// carries the peak-import cap, in a window that ends five minutes after the
// deadline; it gives the demand's deadline and its target in Wh.
type capRun struct {
	t0, deadline, end time.Time
}

// capDoc is the policy of the charger's deadline demand for targetWh by the
// run's deadline, with the cap when it is above zero.
func (r capRun) capDoc(capW int, targetWh float64) string {
	extra := ""
	if capW > 0 {
		extra = fmt.Sprintf(`"peak_import_cap_w":%d,`, capW)
	}
	return clauseDoc(extra, rank("charger", "charge")+","+rank("heater", "hot"),
		clauseDemand("charge", "charger", edgeAllDays+`,"from":"00:00","until":"`+r.end.Format("15:04")+fmt.Sprintf(`","target_kwh":%.4f,"deadline":"%s"`, targetWh/1000, r.deadline.Format("15:04"))),
		clauseDemand("hot", "heater", everyDay))
}

// JRN-SET-POLICY-001.C4, REQ-CAP-REDUCTION-001.C1: with a peak-import cap set by
// a policy change, the site's import stays at or under the cap while a deadline
// demand runs. A demand that cannot be met by its deadline draws the most the
// charger may, 7360 W, so the site imports 7760 W with the house's 400 W.
// Positive: a cap one watt under that import holds the import at or under it
// and reduces the charger. Near-miss: no cap leaves the charger at 7360 W.
// Boundary: a cap exactly at that import does not reduce it.
func TestAPeakImportCapHoldsADeadlineDemandsImportAtOrUnderIt(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		t.Skip(slowWalk)
	}
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		w.r.pubOn = true
		c := newCard(w)
		w.solarOf(0)
		w.r.advance(10 * time.Second)
		run := capRun{t0: w.r.vclk.Now()}
		run.deadline = run.t0.Add(time.Hour).Truncate(time.Minute)
		run.end = run.deadline.Add(5 * time.Minute)
		// Far more than the charger can deliver by the deadline, so the demand
		// draws all it may from the start.
		const target = 20000.0
		const maxW = 7360.0
		const importW = maxW + relHouseW
		set := func(what string, capW int) (charger, imported float64) {
			t.Helper()
			if pv, a := c.askPolicy(run.capDoc(capW, target)); !pv.Accepted || !a.Accepted {
				t.Fatalf("%s: preview %+v, change %+v", what, pv, a)
			}
			ch, _ := w.drawsAfter(4 * time.Minute)
			return ch, w.r.site.GridW()
		}
		if ch, imp := set("no cap", 0); !within(ch, maxW, 15) || imp != importW {
			t.Errorf("with no cap the deadline demand draws %.0f W and the site imports %.0f W, want %.0f W and %.0f W", ch, imp, maxW, importW)
		}
		if ch, imp := set("a cap at the import", importW); !within(ch, maxW, 15) || imp > importW {
			t.Errorf("with a cap exactly at the import the demand draws %.0f W and the site imports %.0f W, want %.0f W and at most %.0f W", ch, imp, maxW, float64(importW))
		}
		if ch, imp := set("a cap one watt under the import", importW-1); ch >= maxW-15 || ch <= 0 || imp > importW-1 {
			t.Errorf("with a cap one watt under the import the demand draws %.0f W and the site imports %.0f W, want it reduced and at most %.0f W", ch, imp, importW-1)
		}
		if ch, imp := set("no cap again", 0); !within(ch, maxW, 15) || imp != importW {
			t.Errorf("with the cap removed the demand draws %.0f W and the site imports %.0f W, want %.0f W and %.0f W", ch, imp, maxW, importW)
		}
	})
}

// REQ-DEADLINE-OUTCOME-001.C2, JRN-SET-POLICY-001.C4: when a peak-import cap
// leaves a deadline target short, the published missed record names the import
// cap as what held the load back; a deadline met under a cap that just suffices
// leaves a met record. The charger delivers 2760 W (12 A) at a cap leaving it
// that room beside the house's 400 W, and a power step is 0.5 A at 230 V,
// 115 W. Positive: a cap one power step under the one that suffices, and a cap
// far too low, leave the target short and the record missed, naming the cap.
// Near-miss: the cap that just suffices, with the target set a few minutes
// inside what it delivers by the deadline, leaves a met record. Boundary: the
// same target is missed one power step under it.
func TestACapThatLeavesADeadlineShortIsNamedInTheMissedRecord(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		t.Skip(slowWalk)
	}
	const rateW, powerStep, house = 2760.0, 115.0, relHouseW
	for _, k := range []struct {
		what string
		capW int
		met  bool
	}{
		{"a cap that just suffices", int(rateW + house), true},
		{"a cap one power step short", int(rateW + house - powerStep), false},
		{"a cap far too low", 2000, false},
	} {
		t.Run(k.what, func(t *testing.T) {
			w := newPolicyWalk(t, filePolicy)
			w.run(func() {
				w.r.pubOn = true
				c := newCard(w)
				w.solarOf(0)
				w.r.advance(10 * time.Second)
				run := capRun{t0: w.r.vclk.Now()}
				run.deadline = run.t0.Add(time.Hour).Truncate(time.Minute)
				run.end = run.deadline.Add(5 * time.Minute)
				// The session's energy so far counts toward the target. The target is
				// what 12 A delivers from now to the deadline less 140 s, which the
				// charger's start takes: 3.9% inside the rate at the cap that suffices,
				// and more than a power step (4.2% of the rate) outside the one a step
				// under.
				target := w.r.cp.EnergyWh() + rateW*(run.deadline.Sub(run.t0)-140*time.Second).Hours()
				if pv, a := c.askPolicy(run.capDoc(k.capW, target)); !pv.Accepted || !a.Accepted {
					t.Fatalf("the cap: preview %+v, change %+v", pv, a)
				}
				w.r.advance(run.end.Add(30 * time.Second).Sub(w.r.vclk.Now()))
				c.caughtUp()
				got := c.view.get("solcharge/load/charger/deadline_outcomes")
				var attrs struct {
					Outcomes []struct {
						Demand string `json:"demand"`
						Met    bool   `json:"met"`
						Cause  string `json:"cause"`
					} `json:"outcomes"`
				}
				raw := c.view.get("solcharge/load/charger/deadline_outcomes/attributes")
				if err := json.Unmarshal([]byte(raw), &attrs); err != nil || len(attrs.Outcomes) == 0 {
					t.Fatalf("no deadline outcome was published: %q %q", got, raw)
				}
				o := attrs.Outcomes[len(attrs.Outcomes)-1]
				if k.met {
					if got != "met" || !o.Met || o.Cause != "" {
						t.Errorf("under %s the outcome reads %q, %+v, want a met record naming no cause", k.what, got, o)
					}
					return
				}
				if got != "missed" || o.Met || !strings.Contains(o.Cause, "Grid import is at or over a limit") {
					t.Errorf("under %s the outcome reads %q, %+v, want a missed record naming the import cap", k.what, got, o)
				}
			})
		})
	}
}

// REQ-HA-REQUEST-ANSWER-001.C3: with a short answer time configured, the answer
// entity shows a request's answer within that time, and a request the program
// cannot handle within it is answered as not handled. The program's worker is
// kept busy by holding, at the broker, the publication of the answer to a
// request ahead of it, so a second request waits in the program's intake while
// the virtual clock moves on. Positive: a request answered at once is shown
// within the answer time. Near-miss: a request that waited one second less
// than the answer time is handled. Boundary: one that waited exactly the answer
// time is handled, and one that waited a second more is answered as not
// handled, changing nothing.
func TestAnAnswerIsShownWithinTheAnswerTimeOrTheRequestIsAnsweredAsNotHandled(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		t.Skip(slowWalk)
	}
	w := newPolicyWalk(t, filePolicy)
	writeTuning(t, w.r.path, "  answer_time: 3s\n")
	answerTime := configuredDuration(t, w.r.path, "answer_time")
	w.run(func() {
		w.r.pubOn = true
		c := newCard(w)
		now := func() time.Time { return w.r.vclk.Now() }
		w.solarOf(0)
		w.r.advance(10 * time.Second)

		// Positive: the virtual clock is moved on in steps of a tenth of the
		// answer time while the answer entity is waited for, and the instant
		// the answer appears is read from it.
		before := c.view.get(answersAttrs)
		sent := now()
		c.n++
		id := fmt.Sprintf("card-%d", c.n)
		w.r.send(policyTopic, []byte(`{"id":"`+id+`","preview":true,"policy":`+policyJSON(chargerFirst, "")+`}`))
		var shown time.Time
		for i := 0; i <= 20 && shown.IsZero(); i++ {
			if raw := c.view.get(answersAttrs); raw != "" && raw != before && strings.Contains(raw, `"id":"`+id+`"`) {
				shown = now()
				break
			}
			if i < 20 {
				w.r.vclk.Advance(answerTime / 10)
			}
			// The program's worker answers in real time; the clock does not move while it does.
			for end := time.Now().Add(50 * time.Millisecond); time.Now().Before(end); time.Sleep(time.Millisecond) {
				if raw := c.view.get(answersAttrs); raw != "" && raw != before && strings.Contains(raw, `"id":"`+id+`"`) {
					break
				}
			}
		}
		if pv := c.answerTo(id, before); !pv.Accepted || shown.IsZero() || shown.Sub(sent) > answerTime {
			t.Errorf("a request was answered %+v, shown %v after it was sent (zero: never), want it accepted within %v", pv, shown.Sub(sent), answerTime)
		}

		// A request that waits behind one whose answer the broker holds.
		for _, k := range []struct {
			what    string
			waited  time.Duration
			handled bool
		}{
			{"one second less than the answer time", answerTime - time.Second, true},
			{"exactly the answer time", answerTime, true},
			{"one second more than the answer time", answerTime + time.Second, false},
		} {
			held := &heldPublish{topic: "solcharge/answer", entered: make(chan struct{}, 1), release: make(chan struct{})}
			w.r.heldOut.Store(held)
			c.n++
			ahead, behind := fmt.Sprintf("ahead-%d", c.n), fmt.Sprintf("behind-%d", c.n)
			w.r.send(policyTopic, []byte(`{"id":"`+ahead+`","preview":true,"policy":`+policyJSON(chargerFirst, "")+`}`))
			<-held.entered
			w.r.send(policyTopic, []byte(`{"id":"`+behind+`","preview":true,"policy":`+policyJSON(heaterFirst, "")+`}`))
			// The request behind has been handed to the program and its intake has
			// taken it: every publication to the program has arrived and none is
			// being handled, the worker alone held on the answer ahead. Polled in
			// real time, the virtual clock not moving meanwhile.
			for end := time.Now().Add(10 * time.Second); w.r.subs.outstanding() != 0 || w.r.inflight.Load() != 0; time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("the request behind never reached the program's intake: %s", strings.Join(w.r.unquiet(), "; "))
				}
			}
			before := c.view.get(answersAttrs)
			w.r.vclk.Advance(k.waited)
			w.r.heldOut.Store(nil)
			close(held.release)
			a := c.answerTo(behind, before)
			late := strings.Contains(joined(a), "was not handled within")
			if k.handled && (!a.Accepted || late) || !k.handled && (a.Accepted || !late || !strings.Contains(joined(a), "Nothing changed")) {
				t.Errorf("a request that waited %s was answered %+v, want handled %v", k.what, a, k.handled)
			}
		}
	})
}

// JRN-SET-POLICY-001.C4, JRN-UNATTENDED-DAY-001.C3: a peak-import cap that
// leaves a deadline target out of reach has the charger's will-miss alert
// published before the deadline, and one with room to spare never does and the
// target is met. The charger delivers 2760 W at a cap leaving it that room
// beside the house's 400 W; a power step is 0.5 A at 230 V, 115 W, and the
// target is what 12 A delivers by the deadline less the charger's 140 s start.
// Positive: a cap far too low (full draw cannot reach the target: the alert at
// the first decision) and a cap one power step under the one that suffices
// (the alert once the charger's measured rate shows it) each publish the alert
// before the deadline. Near-miss: a cap with room to spare publishes none at any
// decision up to the deadline, cleared or not, and the record is met.
func TestACapThatMakesADeadlineUnreachableRaisesTheWillMissAlertBeforeTheDeadline(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		t.Skip(slowWalk)
	}
	const rateW, powerStep, house = 2760.0, 115.0, relHouseW
	for _, k := range []struct {
		what     string
		capW     int
		share    float64 // of what 12 A delivers by the deadline, less the start
		alert    bool
		atFirst  bool // raised by the first decision, with the charger not yet drawing
		wantMet  bool
		explains string
	}{
		{"a cap far too low", 2000, 1, true, true, false, "full draw cannot reach the target"},
		{"a cap one power step short", int(rateW + house - powerStep), 1, true, false, false, "the measured rate shows the miss"},
		// Half the target at the cap that suffices for all of it: the rate the
		// charger shows while its energy register catches up with its start
		// stays well inside what the deadline needs.
		{"a cap with room to spare", int(rateW + house), 0.5, false, false, true, "no alert at any decision"},
	} {
		t.Run(k.what, func(t *testing.T) {
			w := newPolicyWalk(t, filePolicy)
			w.run(func() {
				w.r.pubOn = true
				c := newCard(w)
				w.solarOf(0)
				w.r.advance(10 * time.Second)
				run := capRun{t0: w.r.vclk.Now()}
				run.deadline = run.t0.Add(time.Hour).Truncate(time.Minute)
				run.end = run.deadline.Add(5 * time.Minute)
				target := w.r.cp.EnergyWh() + k.share*rateW*(run.deadline.Sub(run.t0)-140*time.Second).Hours()
				if pv, a := c.askPolicy(run.capDoc(k.capW, target)); !pv.Accepted || !a.Accepted {
					t.Fatalf("the cap: preview %+v, change %+v", pv, a)
				}
				const alertTopic = "solcharge/load/charger/alerts/attributes"
				active := func() bool { return strings.Contains(c.view.get(alertTopic), "deadline-miss") }
				var raised time.Time
				first := true
				for w.r.vclk.Now().Before(run.deadline) {
					c.caughtUp()
					if first && k.atFirst && !active() {
						t.Errorf("under %s the alert is not published at the first decision: %s", k.what, c.view.get(alertTopic))
					}
					first = false
					if active() && raised.IsZero() {
						raised = w.r.vclk.Now()
					}
					if !k.alert && active() {
						t.Fatalf("under %s the will-miss alert is published at %s, before the deadline %s: %s", k.what, w.r.vclk.Now().Format("15:04:05"), run.deadline.Format("15:04"), c.view.get(alertTopic))
					}
					w.r.advance(time.Second)
				}
				if k.alert && (raised.IsZero() || !raised.Before(run.deadline)) {
					t.Errorf("under %s (%s) no will-miss alert was published before the deadline %s", k.what, k.explains, run.deadline.Format("15:04"))
				}
				w.r.advance(run.end.Add(30 * time.Second).Sub(w.r.vclk.Now()))
				c.caughtUp()
				got := c.view.get("solcharge/load/charger/deadline_outcomes")
				if k.wantMet && (got != "met" || strings.Contains(c.view.get("solcharge/site/alert_history/attributes"), "deadline-miss")) {
					t.Errorf("under %s the record reads %q and the alert history %s, want met and no will-miss alert ever", k.what, got, c.view.get("solcharge/site/alert_history/attributes"))
				}
				if !k.wantMet && got != "missed" {
					t.Errorf("under %s the record reads %q, want missed", k.what, got)
				}
			})
		})
	}
}
