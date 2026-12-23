package main

import (
	"strings"
	"testing"
	"time"
)

// REQ-HA-LOAD-PROGRESS-001.C1, DEC-FORCED-RUN-KEEPS-THE-DEMAND-NAME: through the
// running program, a household's one-off forced run publishes its source as a
// one-off request over a standing demand, over a one-off target, over a
// scheduled forced run and with no demand in force, and changes nothing else it
// publishes about the demand. Near miss: before each run the source is the
// demand's own. Boundary: the decision made as the run is accepted and the last
// before its end read one-off request; the one at its end reads as before.
func TestAOneOffForcedRunIsPublishedAsAOneOffRequest(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		t.Skip(slowWalk)
	}
	w := newPolicyWalk(t, filePolicy)
	w.run(func() {
		// The program decides at each reading, here one every rig step.
		w.r.pubOn, w.r.every = true, w.r.step
		c := newCard(w)
		c.view = watchTopics2(w, "solcharge/load/+/+", "solcharge/load/+/+/availability",
			"solcharge/load/+/+/attributes", "solcharge/site/+", "solcharge/site/+/attributes")
		step := w.r.step
		const load, length = "solcharge/load/charger/", 2 * time.Minute
		read := func(at time.Time, leaves ...string) string {
			t.Helper()
			w.r.advance(at.Sub(w.r.vclk.Now()))
			c.caughtUp()
			var got []string
			for _, leaf := range leaves {
				v := c.view.get(load + leaf)
				got = append(got, v)
			}
			return strings.Join(got, "|")
		}
		now := func() time.Time { return w.r.vclk.Now() }
		apply := func(charger, forced string) {
			t.Helper()
			extra, order, demands := "", rank("charger", "charge")+","+rank("heater", "hot"),
				[]string{clauseDemand("charge", "charger", charger), clauseDemand("hot", "heater", everyDay)}
			if forced != "" {
				extra = `"forced_runs":[` + clauseDemand("free", "charger", forced) + `],`
				order = rank("charger", "free") + "," + order
			}
			if pv, a := c.askPolicy(clauseDoc(extra, order, demands...)); !pv.Accepted || !a.Accepted {
				t.Fatalf("the policy: preview %+v, change %+v", pv, a)
			}
			w.r.advance(3 * step)
		}
		// over runs a one-off forced run over what is published and checks the
		// source and demand name during it and at its end; every other leaf
		// given stays as it was.
		over := func(situation, source, demand string, unchanged ...string) {
			t.Helper()
			name := demand
			if name == "none" {
				name = "one-off forced run"
			}
			leaves := append([]string{"demand_source", "demand"}, unchanged...)
			before := read(now().Add(step), leaves...)
			if want := source + "|" + demand; !strings.HasPrefix(before+"|", want+"|") {
				t.Fatalf("%s: before the run it publishes %q, want %q", situation, before, want)
			}
			rest := strings.TrimPrefix(before, source+"|"+demand)
			during := "one-off request|" + name + rest
			sent := now()
			if _, a := c.ask("charger", `"command":"forced_run","power_w":1380,"minutes":2`); !a.Accepted {
				t.Fatalf("%s: the forced run was answered %+v", situation, a)
			}
			if got := read(now(), leaves...); got != during {
				t.Errorf("%s: as the run is accepted it publishes\n%q\nwant\n%q", situation, got, during)
			}
			if got := read(sent.Add(length-step), leaves...); got != during {
				t.Errorf("%s: one decision before the run ends it publishes\n%q\nwant\n%q", situation, got, during)
			}
			if got := read(sent.Add(length), "demand_source", "demand"); got != source+"|"+demand {
				t.Errorf("%s: at the decision the run ends it publishes %q, want %q", situation, got, source+"|"+demand)
			}
		}
		w.solarOf(0)

		// A standing demand whose deadline it cannot meet, so it is alerted.
		by := now().Add(30 * time.Minute).Format("15:04")
		apply(everyDay+`,"target_kwh":20,"deadline":"`+by+`"`, "")
		figures := []string{"target_wh", "deadline", "expectation", "grid_import_needed", "overdue", "alerts/attributes"}
		w.r.advance(time.Minute) // the publisher's own tick carries the alert
		if got := read(now().Add(step), "expectation", "grid_import_needed", "alerts/attributes"); !strings.HasPrefix(got, "will miss its deadline|ON|") || !strings.Contains(got, "will miss its "+by+" deadline") {
			t.Fatalf("before the run the deadline demand publishes %q, want it expected to miss and alerted", got)
		}
		over("over a standing demand", "standing policy", "charge", figures...)

		// The charger's demand does not cover now, so no demand is in force.
		later := now().Add(3 * time.Hour)
		apply(edgeAllDays+`,"from":"`+later.Format("15:04")+`","until":"`+later.Add(time.Hour).Format("15:04")+`"`, "")
		over("with no demand in force", "none", "none", "target_wh/availability", "deadline/availability")
		if got := c.view.get(load + "target_wh/availability"); got != "offline" {
			t.Errorf("with no demand the target is %q, want it not to apply", got)
		}

		// A one-off target is then the demand.
		if _, a := c.ask("charger", `"command":"target","kwh":20,"by":"`+now().Add(30*time.Minute).Format(time.RFC3339)+`"`); !a.Accepted {
			t.Fatalf("the one-off target was answered %+v", a)
		}
		over("over a one-off target", "one-off request", "one-off target", figures...)
		if got := c.view.get(load + "target_wh"); got != "20000.0" {
			t.Errorf("after the run over the one-off target it publishes a target of %q", got)
		}
		if _, a := c.ask("charger", `"command":"withdraw","request":"target"`); !a.Accepted {
			t.Fatalf("the withdrawal was answered %+v", a)
		}

		// A scheduled forced run in force.
		apply(everyDay, everyDay+`,"power_w":1380`)
		over("over a scheduled forced run", "scheduled forced run", "free", "target_wh/availability")
	})
}
