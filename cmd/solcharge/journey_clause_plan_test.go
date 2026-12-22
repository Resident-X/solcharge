package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// The clause cases of the owner's and household member's journeys are walked
// through the home-automation contract alone, as the journey walk is: the
// release rig's charger and bridged heater over a test broker in virtual time,
// every action a command the card publishes (a preview, then the same command
// for real), every answer read by its id from the latest-answers entity and
// every reading taken from the announced entities
// (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY, DEC-HA-CARD-AND-ANSWERED-COMMANDS,
// DEC-ONE-SIMULATED-SITE). Each clause with a condition or threshold is judged
// at a positive, a near-miss and a boundary case.

// clauseDemand is one demand of a policy document: its name, load and members
// after them (which begin with a comma, or are empty).
func clauseDemand(name, load, fields string) string {
	return `{"name":"` + name + `","load":"` + load + `"` + fields + `}`
}

// clauseDoc is a policy document of the demands in the priority given, with the
// document's extra members (which end in a comma).
func clauseDoc(extra, priority string, demands ...string) string {
	return `{` + extra + `"demands":[` + strings.Join(demands, ",") + `],"priority":[` + priority + `]}`
}

// rank is one entry of a priority list.
func rank(load, name string) string { return `{"load":"` + load + `","demand":"` + name + `"}` }

// planView is today's plan as the plan entity's attributes, and a policy
// preview's detail, carry it.
type planView struct {
	Summary string           `json:"summary"`
	Demands []map[string]any `json:"demands"`
}

// demand is the plan's entry for the named demand, nil where it has none.
func (p planView) demand(name string) map[string]any {
	for _, d := range p.Demands {
		if d["demand"] == name {
			return d
		}
	}
	return nil
}

// previewPlan is today's plan a policy preview answers with.
func previewPlan(a walkAnswer) planView {
	var p planView
	b, _ := json.Marshal(a.Expected["today"])
	_ = json.Unmarshal(b, &p)
	return p
}

const (
	// The charger's deadline demand runs from 10:00, an hour after the rig's
	// day starts, so it is judged from that whole minute.
	planFrom = `,"days":["mon","tue","wed","thu","fri","sat","sun"],"from":"10:00","until":"23:00"`
	// Today is the rig's Monday: a demand of the weekend does not apply.
	weekendOnly = `,"days":["sat","sun"],"from":"08:00","until":"20:00"`
	everyDay    = `,` + allDays
)

// JRN-SET-POLICY-001.C6: the owner reads, for each demand, when it runs today
// and whether it is expected to be met. Positive: a deadline demand judged met,
// with when it runs, when its target is expected and when grid would be needed;
// the heater's surplus-only demand, which says it may run and that whether it is
// met depends on surplus, with no verdict; an expected miss, which says so and is
// counted in the summary. Near-miss: a demand whose days leave out today says it
// does not apply and is not counted. Boundary: a deadline at the whole minute the
// target is expected reads met, and one a minute before it reads expected to
// miss.
func TestTodaysPlanSaysWhenEachDemandRunsAndWhetherItIsMet(t *testing.T) {
	if testing.Short() {
		// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: slow, a whole run of the program
		// over a test broker in virtual time; it runs on demand for its area and
		// in full once a day against main.
		t.Skip("slow: a whole run of the program over a test broker in virtual time")
	}
	w := newPolicyWalk(t, filePolicy)
	var failures []string
	fail := func(f string, a ...any) { failures = append(failures, fmt.Sprintf(f, a...)) }
	w.run(func() {
		w.r.pubOn = true
		c := newCard(w)
		pri := rank("charger", "charge") + "," + rank("heater", "hot") + "," + rank("heater", "weekend")
		doc := func(target, deadline string) string {
			return clauseDoc("", pri,
				clauseDemand("charge", "charger", planFrom+`,"target_kwh":`+target+`,"deadline":"`+deadline+`"`),
				clauseDemand("hot", "heater", everyDay),
				clauseDemand("weekend", "heater", weekendOnly))
		}
		words := func(d map[string]any) string { s, _ := d["today"].(string); return s }
		verdict := func(d map[string]any) string { s, _ := d["verdict"].(string); return s }

		// Positive: at the cautious rate the charger's 1.38 kWh takes an hour
		// from 10:00, so it is expected at 11:00; a deadline late in the day is
		// met with no grid needed now. The policy is sent as the card sends it,
		// and today's plan is read from the plan entity.
		if pv, a := c.askPolicy(doc("1.38", "23:00")); !pv.Accepted || !a.Accepted {
			fail("the policy with a deadline late in the day: preview %+v, change %+v", pv, a)
		}
		w.r.advance(10 * time.Second)
		raw, _ := c.is("solcharge/site/plan", func(s string) bool {
			return strings.Contains(s, `"demand":"weekend"`) && strings.Contains(s, "23:00 deadline")
		})
		var plan planView
		if json.Unmarshal([]byte(raw), &plan) != nil || len(plan.Demands) != 3 {
			fail("the plan entity is %s", raw)
		}
		if plan.Summary != "none of 1 expected to miss" {
			fail("the plan's summary is %q, want the one deadline demand judged and none expected to miss", plan.Summary)
		}
		charge, hot, weekend := plan.demand("charge"), plan.demand("hot"), plan.demand("weekend")
		if verdict(charge) != "met" || words(charge) != "Runs from 10:00. 1.38 kWh expected by 11:00. In time for its 23:00 deadline. No grid needed now. Grid from 21:45 if still short." {
			fail("a deadline late in the day reads %q, verdict %q, want met", words(charge), verdict(charge))
		}
		// The heater's surplus-only demand says when it may run and that whether
		// it is met depends on surplus, with no verdict.
		if verdict(hot) != "" || words(hot) != "May run from 00:00 until 00:00 on Tue 15 Dec. Whether it is met depends on surplus." {
			fail("the heater's surplus-only demand reads %q with verdict %q", words(hot), verdict(hot))
		}
		// Near-miss: a demand whose days leave out today does not apply and is
		// not judged.
		if verdict(weekend) != "" || words(weekend) != "Does not apply today." {
			fail("a demand of the weekend reads %q with verdict %q on a Monday", words(weekend), verdict(weekend))
		}

		// Boundary: a deadline at the whole minute the target is expected reads
		// met. Whether it needs grid then is not judged here.
		edge := c.previewOnly(policyTopic, `"policy":`+doc("1.38", "11:00"))
		if p := previewPlan(edge); !edge.Accepted || verdict(p.demand("charge")) != "met" ||
			!strings.HasPrefix(words(p.demand("charge")), "Runs from 10:00. 1.38 kWh expected by 11:00. In time for its 11:00 deadline. ") ||
			p.Summary != "none of 1 expected to miss" {
			fail("a deadline at the expected time was previewed as %q, plan %+v", edge.Words, p)
		}
		// Near-miss (JRN-SET-POLICY-001.C6, DEC-DEADLINE-MISS-DECLARED-ONLY-WHEN-DETERMINED):
		// a deadline a minute before the expected time of a load not yet known,
		// which full draw still reaches, is neither met nor missed: the plan says
		// its finish is not yet known, and the summary counts it neither way.
		early := c.previewOnly(policyTopic, `"policy":`+doc("1.38", "10:59"))
		p := previewPlan(early)
		if d := p.demand("charge"); !early.Accepted || verdict(d) != "finish not yet known" ||
			!strings.HasPrefix(words(d), "Its finish is not yet known. It is working out when it will finish. ") || strings.Contains(words(d), "Will miss") ||
			p.Summary != "finish of 1 not yet known" || early.Words != "With this standing policy, finish of 1 not yet known today." {
			fail("a deadline a minute before the expected time was previewed as %q, plan %+v", early.Words, p)
		}
		// Positive: a target the charger cannot reach by its deadline is an
		// expected miss, said with when it is expected.
		miss := previewPlan(c.previewOnly(policyTopic, `"policy":`+doc("20", "12:00")))
		if d := miss.demand("charge"); verdict(d) != "expected to miss" ||
			!strings.HasPrefix(words(d), "Will miss its 12:00 deadline. 20 kWh expected by ") || miss.Summary != "1 of 1 expected to miss" {
			fail("a target of 20 kWh by 12:00 is in the plan as %+v", miss)
		}
		// The previews changed nothing: the plan in force still has the met
		// demand.
		w.r.advance(10 * time.Second)
		var after planView
		if json.Unmarshal([]byte(c.view.get("solcharge/site/plan")), &after) != nil || after.Summary != "none of 1 expected to miss" ||
			!strings.Contains(words(after.demand("charge")), "23:00 deadline") {
			fail("after the previews the plan is %s", c.view.get("solcharge/site/plan"))
		}
	})
	for _, f := range failures {
		t.Error(f)
	}
}
