package loop_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/loop"
)

const (
	planTopic    = "solcharge/site/plan"
	policyDocTop = "solcharge/site/policy"
	policyCmd    = "solcharge/site/policy/command"
)

// A policy of a deadline demand, a minimum-power demand and a surplus-only one
// in a share group, and a scheduled forced run, in this order.
const mixedPolicy = `  demands:
    - name: by evening
      load: car
      days: [mon]
      from: "09:00"
      until: "20:00"
      target_kwh: 8
      deadline: "18:00"
    - name: top up
      load: car
      days: [mon]
      from: "11:30"
      until: "15:00"
      minimum_power_w: 1380
      target_kwh: 1
    - name: any surplus
      load: car
      days: [mon]
      from: "09:00"
      until: "20:00"
  forced_runs:
    - name: free power
      load: car
      days: [mon]
      from: "11:30"
      until: "12:30"
      power_w: 3000
  priority:
    - {load: car, demand: by evening}
    - group:
        - {load: car, demand: top up, weight: 2}
        - {load: car, demand: any surplus}
    - {load: car, demand: free power}
`

type planAttrs struct {
	Summary string
	Demands []map[string]any
}

// plan is the published entity's attributes once the program has published one
// matching ok, and its state.
func (p *requestProgram) plan(ok func(planAttrs) bool) (planAttrs, string) {
	p.t.Helper()
	var a planAttrs
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		a = planAttrs{}
		if !p.pub.RoundPending() && json.Unmarshal([]byte(p.get(planTopic)), &a) == nil && a.Summary != "" && ok(a) {
			return a, p.get(planTopic + "/summary")
		}
	}
	p.t.Fatalf("the plan entity never matched; it holds %s", p.get(planTopic))
	return a, ""
}

func (p *requestProgram) send(topic, id, body string) map[string]any {
	p.t.Helper()
	p.mu.Lock()
	was := p.count[id]
	p.mu.Unlock()
	payload := strings.Replace(body, "{", fmt.Sprintf(`{"id":%q,`, id), 1)
	if tok := p.w.Publish(topic, 1, false, payload); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		p.t.Fatal("the command was not sent")
	}
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		p.mu.Lock()
		n, a := p.count[id], p.answer[id]
		p.mu.Unlock()
		if n > was {
			var m map[string]any
			if err := json.Unmarshal([]byte(a), &m); err != nil {
				p.t.Fatalf("answer %q is not JSON: %v", a, err)
			}
			return m
		}
	}
	p.t.Fatalf("no answer to %s", payload)
	return nil
}

func jsonPolicy(demands, priority string) string {
	return `{"policy":{"demands":[` + demands + `],"priority":[` + priority + `]}}`
}

func jsonDemand(name, extra string) string {
	return `{"name":"` + name + `","load":"car","days":["mon"],"from":"09:00","until":"20:00"` + extra + `}`
}

func jsonPlace(name string) string { return `{"load":"car","demand":"` + name + `"}` }

// JRN-SET-POLICY-001.C5, JRN-SET-POLICY-001.C6: the site device presents every
// standing demand once in one entity, "Standing policy and today's plan", with its
// schedule, grid allowance and place together, share groups and weights
// included, in the installation's own names and the site's local time, with no
// internal identifier; its state is the one line of how many are expected to
// miss; and a change of policy changes the presentation at the next decision.
func TestThePolicyAndTodaysPlanEntityPresentsEveryDemandOnceAndFollowsAChange(t *testing.T) {
	p := startProgram(t, t0, mixedPolicy, true)
	a, state := p.plan(func(planAttrs) bool { return true })
	if state != "none of 2 expected to miss" {
		t.Errorf("state %q, want none of 2 expected to miss (the deadline demand and the minimum-power demand are met)", state)
	}
	if len(a.Demands) != 4 {
		t.Fatalf("%d demands, want each of the four once: %v", len(a.Demands), a.Demands)
	}
	var names []string
	for _, d := range a.Demands {
		names = append(names, fmt.Sprint(d["demand"]))
	}
	if want := []string{"by evening", "top up", "any surplus", "free power"}; !reflect.DeepEqual(names, want) {
		t.Errorf("the demands in priority order are %v, want %v", names, want)
	}
	by, top, any := a.Demands[0], a.Demands[1], a.Demands[2]
	if by["load"] != "car" || by["window"] != "09:00 to 20:00" || by["deadline"] != "18:00" || by["target"] != "8 kWh" || by["place"] != 1.0 {
		t.Errorf("the deadline demand %v lacks its load, window, deadline, target and place in local time", by)
	}
	if !strings.Contains(fmt.Sprint(by["grid"]), "grid as needed") || by["verdict"] != "met" || !strings.Contains(fmt.Sprint(by["today"]), "11:00") {
		t.Errorf("the deadline demand %v lacks its grid allowance, run time or verdict", by)
	}
	if top["share_group"] == "" || top["share_group"] != any["share_group"] || top["weight"] != 2.0 || any["weight"] != 1.0 || top["place"] != any["place"] {
		t.Errorf("share group, weights and place of %v and %v do not show the group of two weighted 2 and 1", top, any)
	}
	if !strings.Contains(fmt.Sprint(any["today"]), "depends on surplus") || any["verdict"] != nil {
		t.Errorf("the surplus-only demand %v, want its window and that being met depends on surplus, with no verdict", any)
	}
	for _, d := range a.Demands {
		for k := range d {
			if k == "key" || k == "id" || strings.HasSuffix(k, "_id") {
				t.Errorf("demand %v carries an internal identifier %q", d, k)
			}
		}
		if regexp.MustCompile(`\d{4}-\d\d-\d\dT|\dZ\b`).MatchString(fmt.Sprint(d)) {
			t.Errorf("demand %v shows a time that is not the site's local clock", d)
		}
	}
	if by["if_deadline_missed"] == nil || top["if_deadline_missed"] != nil {
		t.Errorf("only a deadline demand says what a missed deadline does: %v, %v", by["if_deadline_missed"], top["if_deadline_missed"])
	}

	// A change of policy, at the next decision, with no clock advance.
	doc := jsonPolicy(jsonDemand("by evening", `,"target_kwh":12,"deadline":"18:00"`), jsonPlace("by evening"))
	if ans := p.send(policyCmd, "chg-1", doc); ans["accepted"] != true {
		t.Fatalf("the policy change was refused: %v", ans)
	}
	a, state = p.plan(func(a planAttrs) bool { return len(a.Demands) == 1 })
	if state != "1 of 1 expected to miss" || a.Demands[0]["verdict"] != "expected to miss" {
		t.Errorf("after the change the state is %q and the demand %v, want it expected to miss", state, a.Demands[0])
	}
}

// OBL-USABILITY-001.C3: a request sent as a preview is answered with a plain
// sentence and the expected detail, and nothing changes: not the load's demand,
// the plain controls, the latest answer, the command ids remembered, nor the
// plan; a repeat of the same id is answered again and the same command then
// sent for real gives the expectation the preview gave. Positive: a target the
// load reaches in time previews met, with no grid needed now and from when if
// still short.
func TestAPreviewedTargetIsAnsweredAndChangesNothingAndTheRealOneGivesTheSame(t *testing.T) {
	p := startProgram(t, t0, mixedPolicy, true)
	p.open()
	p.plan(func(planAttrs) bool { return true })
	state := func() map[string]string {
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
			if !p.pub.RoundPending() {
				break
			}
		}
		out := map[string]string{}
		p.mu.Lock()
		defer p.mu.Unlock()
		for k, v := range p.last {
			if strings.HasPrefix(k, "solcharge/load/") && !strings.HasSuffix(k, "/command") || strings.HasPrefix(k, "solcharge/site/") && !strings.HasSuffix(k, "/command") {
				out[k] = v
			}
		}
		return out
	}
	before := state()
	by := t0.Add(8 * time.Hour)
	body := fmt.Sprintf(`{"command":"target","kwh":3,"by":%q,"preview":true}`, by.Format(time.RFC3339))
	first := p.send(carTopic+"command", "pv-1", body)
	if first["accepted"] != true || first["preview"] != true {
		t.Fatalf("the preview was answered %v, want an accepted preview", first)
	}
	if w := fmt.Sprint(first["words"]); !strings.HasPrefix(w, "Will meet the 19:00 deadline. 3 kWh expected by ") || strings.Contains(w, "keeps drawing") {
		t.Errorf("the sentence %q, want the outcome and the expectation, with what a missed deadline does left to the detail", w)
	}
	exp, _ := first["expected"].(map[string]any)
	if exp["outcome"] != "met" || exp["met"] != true || exp["grid_needed_now"] != false || exp["grid_from"] == nil || exp["expected_at"] == nil {
		t.Errorf("the expected detail is %v", exp)
	}
	// JRN-SESSION-TARGET-001.C5: a met target says it needs no grid now and
	// from when it would, at the time the detail gives as grid_from.
	if gf, err := time.Parse(time.RFC3339, fmt.Sprint(exp["grid_from"])); err != nil {
		t.Errorf("grid_from %v: %v", exp["grid_from"], err)
	} else if w, want := fmt.Sprint(first["words"]), fmt.Sprintf(" No grid needed now. Grid from %s if still short.", gf.Format("15:04")); !strings.HasSuffix(w, want) {
		t.Errorf("the sentence %q, want it to end %q", w, want)
	}
	// A repeat under the same id is answered again: a preview records no id.
	if again := p.send(carTopic+"command", "pv-1", body); again["preview"] != true {
		t.Errorf("the same preview sent again was answered %v", again)
	}
	if after := state(); !reflect.DeepEqual(before, after) {
		for k := range after {
			if before[k] != after[k] {
				t.Errorf("a preview changed %s from %q to %q", k, before[k], after[k])
			}
		}
	}

	// Sent for real under the id the preview used: accepted, and the load's
	// own expectation is the preview's.
	real := p.send(carTopic+"command", "pv-1", strings.Replace(body, `,"preview":true`, "", 1))
	if real["accepted"] != true || real["preview"] != nil || real["expected"] != nil {
		t.Fatalf("the real command was answered %v", real)
	}
	p.settle("demand_source", loop.SourceOneOff)
	p.settle("grid_import_needed", "OFF")
	// The topic is read once the publisher has delivered the real command's
	// expectation to it, not at the moment the other topics settle: it can
	// still hold the earlier value, and a view that never shows the preview's
	// expectation still fails here with the last value seen.
	want, _ := time.Parse(time.RFC3339, fmt.Sprint(exp["expected_at"]))
	shown := func() (time.Time, error) {
		return time.Parse(time.RFC3339, p.get(carTopic+"expected_completion"))
	}
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if got, err := shown(); err == nil && got.Equal(want) {
			break
		}
	}
	if got, err := shown(); err != nil || !got.Equal(want) {
		t.Errorf("the load shows %q, the preview said it would be expected at %s", p.get(carTopic+"expected_completion"), want)
	}
	if ls := p.views.last().Loads[0].Progress.LatestStart; fmt.Sprint(exp["grid_from"]) != ls.Format(time.RFC3339) {
		t.Errorf("the preview said grid from %v, the load's latest start is %s", exp["grid_from"], ls.Format(time.RFC3339))
	}
	// The real one is the load's latest answer; a preview afterwards is not.
	latest := p.get(carTopic + "request_answer")
	p.send(carTopic+"command", "pv-2", `{"command":"stop","preview":true}`)
	p.send(carTopic+"command", "pv-3", `{"command":"target","kwh":2,"preview":true}`)
	if now := state(); now[carTopic+"request_answer"] != latest {
		t.Errorf("a preview became the load's latest answer: %q, was %q", now[carTopic+"request_answer"], latest)
	}
}

// OBL-USABILITY-001.C3: a target whose latest start has already passed
// previews needing grid import now, as the load then shows it; one whose latest
// start is later previews no grid needed now.
func TestAPreviewedTargetPastItsLatestStartNeedsGridNow(t *testing.T) {
	p := startProgram(t, t0.Add(6*time.Hour+30*time.Minute), "", true) // 17:30 local
	p.open()
	deadline := t0.Add(7 * time.Hour) // 18:00 local: 8 kWh needs nearly 6 hours
	a := p.send(carTopic+"command", "late-1", fmt.Sprintf(`{"command":"target","kwh":8,"by":%q,"preview":true}`, deadline.Format(time.RFC3339)))
	exp, _ := a["expected"].(map[string]any)
	if a["accepted"] != true || exp["grid_needed_now"] != true || exp["met"] != false || !strings.Contains(fmt.Sprint(a["words"]), "Needs grid import now.") {
		t.Errorf("a target that cannot be reached is previewed %v, want expected to miss and grid import needed now", a)
	}
	if exp["grid_from"] != nil {
		t.Errorf("a demand already urgent previews grid from %v", exp["grid_from"])
	}
	p.send(carTopic+"command", "late-1", fmt.Sprintf(`{"command":"target","kwh":8,"by":%q}`, deadline.Format(time.RFC3339)))
	p.settle("grid_import_needed", "ON")
}

// OBL-USABILITY-001.C3: every kind a command can be gets an answer, a refusal
// is a real refusal, and a "preview" that is not a boolean is refused as
// malformed on both kinds of command.
func TestEveryCommandKindIsPreviewedAndARefusedChangeIsAnsweredAsARealRefusal(t *testing.T) {
	p := startProgram(t, t0, mixedPolicy, true)
	p.open()
	ask := func(id, body string) map[string]any { return p.send(carTopic+"command", id, body) }
	words := func(a map[string]any) string { return fmt.Sprint(a["words"]) }

	if a := ask("k-1", `{"command":"forced_run","power_w":3000,"minutes":30,"preview":true}`); !strings.Contains(words(a), "Runs at 3 kW for 30 min, until 11:30.") {
		t.Errorf("a forced run previews %v, want its power and end", a)
	}
	if a := ask("k-2", `{"command":"forced_run","power_w":3000,"energy_kwh":2,"preview":true}`); !strings.Contains(words(a), "Runs at 3 kW until 2 kWh is delivered.") {
		t.Errorf("a forced run bounded by energy previews %v, want the energy it stops at", a)
	}
	if a := ask("k-3", `{"command":"stop","preview":true}`); words(a) != "Stops now." {
		t.Errorf("a stop previews %v", a)
	}
	if a := ask("k-4", `{"command":"withdraw","request":"stop","preview":true}`); !strings.Contains(words(a), "No stop is in force to withdraw. Nothing would change.") {
		t.Errorf("withdrawing nothing previews %v", a)
	}
	if a := ask("k-5", `{"command":"target","kwh":2,"preview":true}`); !strings.HasPrefix(words(a), "Will meet the 18:00 deadline. 2 kWh expected by ") {
		t.Errorf("a target with no deadline previews %v, want when it is expected", a)
	}
	// With a forced run and a target in force, withdrawing the forced run
	// leaves the target and the standing policy, and changes nothing yet.
	ask("k-6", `{"command":"forced_run","power_w":3000,"minutes":600}`)
	ask("k-7", `{"command":"target","kwh":2}`)
	a := ask("k-8", `{"command":"withdraw","request":"forced_run","preview":true}`)
	if w := words(a); !strings.Contains(w, "A one-off target of 2 kWh stays in force.") || !strings.Contains(w, "governs the load.") {
		t.Errorf("withdrawing the forced run previews %q, want what remains and the standing policy", w)
	}
	if !p.heldNow("forced_run") {
		t.Error("previewing a withdrawal withdrew the forced run")
	}
	if a := ask("k-9", `{"command":"forced_run","power_w":3000,"minutes":600,"preview":true}`); !strings.HasPrefix(words(a), "No change.") {
		t.Errorf("a command that would change nothing previews %v, want it said", a)
	}

	// A refusal is answered as a real refusal is: the same reasons, no preview.
	for _, body := range []string{`{"command":"forced_run","power_w":99999,"minutes":5`, `{"command":"target","kwh":-1`} {
		pv := ask("r-1", body+`,"preview":true}`)
		rl := ask("r-2", body+`}`)
		if pv["accepted"] != false || pv["preview"] != nil || !reflect.DeepEqual(pv["reasons"], rl["reasons"]) {
			t.Errorf("%s: preview answered %v, real answered %v, want the same refusal", body, pv, rl)
		}
	}
	for _, c := range []struct{ topic, body string }{
		{carTopic + "command", `{"command":"stop","preview":"yes"}`},
		{carTopic + "command", `{"command":"stop","preview":1}`},
		{policyCmd, `{"policy":{},"preview":null}`},
		{policyCmd, `{"policy":{},"preview":"true"}`},
	} {
		if a := p.send(c.topic, "m-"+c.body, c.body); a["accepted"] != false || !strings.Contains(fmt.Sprint(a["reasons"]), `"preview" must be true or false`) {
			t.Errorf("%s answered %v, want it refused as malformed", c.body, a)
		}
	}
}

func (p *requestProgram) heldNow(kind string) bool {
	k := map[string]string{"forced_run": "forced_run", "stop": "stop"}[kind]
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if !p.pub.RoundPending() {
			break
		}
	}
	return p.get(carTopic+k) == "ON"
}

// OBL-USABILITY-001.C3, JRN-SET-POLICY-001.C6: a policy change sent as a
// preview gives today's expected runs under it and changes nothing: the policy
// document and the plan entity keep the policy in force, and the same change
// sent for real then governs. A change that would be refused is refused as a
// real one is.
func TestAPolicyPreviewGivesTodaysPlanUnderItAndChangesNothing(t *testing.T) {
	p := startProgram(t, t0, mixedPolicy, true)
	planBefore, stateBefore := p.plan(func(planAttrs) bool { return true })
	before := p.get(policyDocTop)
	doc := jsonPolicy(jsonDemand("by evening", `,"target_kwh":12,"deadline":"18:00"`), jsonPlace("by evening"))
	a := p.send(policyCmd, "pp-1", strings.Replace(doc, "}}", `},"preview":true}`, 1))
	exp, _ := a["expected"].(map[string]any)
	today, _ := exp["today"].(map[string]any)
	if a["accepted"] != true || a["preview"] != true || !strings.Contains(fmt.Sprint(a["words"]), "1 of 1 expected to miss") || today["summary"] != "1 of 1 expected to miss" {
		t.Fatalf("the policy preview was answered %v, want today's plan under it", a)
	}
	planNow, stateNow := p.plan(func(planAttrs) bool { return true })
	if !reflect.DeepEqual(planBefore, planNow) || stateBefore != stateNow || p.get(policyDocTop) != before {
		t.Errorf("a policy preview changed the plan (%q to %q) or the policy document", stateBefore, stateNow)
	}
	bad := `{"policy":{"demands":[{"name":"x","load":"nowhere"}]}`
	pv, rl := p.send(policyCmd, "pp-2", bad+`,"preview":true}`), p.send(policyCmd, "pp-3", bad+`}`)
	if pv["accepted"] != false || pv["preview"] != nil || !reflect.DeepEqual(pv["reasons"], rl["reasons"]) {
		t.Errorf("a refused policy preview answered %v, the real refusal %v", pv, rl)
	}
	// The same change sent for real under the previewed id is accepted.
	if real := p.send(policyCmd, "pp-1", doc); real["accepted"] != true || real["preview"] != nil {
		t.Errorf("the change sent for real was answered %v", real)
	}
	p.plan(func(a planAttrs) bool { return len(a.Demands) == 1 })
}

// open has the car registered with a session open and the program settled; the
// standing policy may already name a demand.
func (p *requestProgram) open() {
	p.t.Helper()
	registerAt(p.r, 0)
	p.r.clock.Advance(10 * time.Second)
	p.plan(func(planAttrs) bool { return true })
}

// OBL-USABILITY-001.C3, JRN-SET-POLICY-001.C6: a policy previewed shows today's
// plan exactly as the same policy applied then does, for a demand kept by name
// (whose urgency in force carries over, as it does when the policy is applied)
// and for a demand with a new name.
func TestAPolicyPreviewEqualsTodaysPlanOnceTheSamePolicyIsApplied(t *testing.T) {
	const inForce = `  demands:
    - name: by evening
      load: car
      days: [mon]
      from: "09:00"
      until: "20:00"
      target_kwh: 8
      deadline: "18:00"
`
	p := startProgram(t, t0.Add(3*time.Hour+30*time.Minute), inForce, true) // 14:30 local
	p.open()
	p.plan(func(a planAttrs) bool { return len(a.Demands) == 1 })
	doc := jsonPolicy(
		jsonDemand("by evening", `,"target_kwh":3,"deadline":"18:00"`)+","+jsonDemand("extra", `,"target_kwh":2,"deadline":"19:00"`),
		jsonPlace("by evening")+","+jsonPlace("extra"))
	a := p.send(policyCmd, "eq-1", strings.Replace(doc, "}}", `},"preview":true}`, 1))
	exp, _ := a["expected"].(map[string]any)
	today, _ := exp["today"].(map[string]any)
	if a["accepted"] != true || today == nil {
		t.Fatalf("the policy preview was answered %v", a)
	}
	previewed, _ := json.Marshal(today["demands"])
	if ans := p.send(policyCmd, "eq-1", doc); ans["accepted"] != true {
		t.Fatalf("the policy change was refused: %v", ans)
	}
	applied, _ := p.plan(func(a planAttrs) bool { return len(a.Demands) == 2 })
	got, _ := json.Marshal(applied.Demands)
	if string(previewed) != string(got) {
		t.Errorf("the preview showed %s, the applied policy shows %s", previewed, got)
	}
	// The kept demand was already urgent in force (3.5 h left for 8 kWh); at 3
	// kWh it would not be urgent were its standing not carried over, so both
	// views showing grid needed now is the carried-over urgency.
	for who, demands := range map[string][]map[string]any{"previewed": asDemands(t, today["demands"]), "applied": applied.Demands} {
		var kept, fresh map[string]any
		for _, d := range demands {
			switch d["demand"] {
			case "by evening":
				kept = d
			case "extra":
				fresh = d
			}
		}
		if kept == nil || !strings.Contains(fmt.Sprint(kept["today"]), "Needs grid from 14:30.") {
			t.Errorf("%s: the kept urgent demand is %v of %v, want it to need grid (urgency carried over)", who, kept, demands)
		}
		if fresh == nil || !strings.Contains(fmt.Sprint(fresh["today"]), "No grid needed now.") {
			t.Errorf("%s: the new demand is %v, want it not urgent", who, fresh)
		}
	}
}

func asDemands(t *testing.T, v any) []map[string]any {
	t.Helper()
	raw, _ := json.Marshal(v)
	var out []map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("demands %s: %v", raw, err)
	}
	return out
}

// OBL-USABILITY-001.C3: a target previewed against a load that can deliver
// nothing (a site import cap so low that no target is ever reached) says it is
// not expected to be reached, with no deadline and with one.
func TestAPreviewedTargetOfALoadThatCanDeliverNothingIsNotExpectedToBeReached(t *testing.T) {
	site := strings.Replace(fixture, "import_limit_w: 0", "import_limit_w: 0.0001", 1)
	p := startProgramOn(t, t0, "", true, site)
	p.open()
	by := t0.Add(8 * time.Hour).Format(time.RFC3339)
	for _, c := range []struct{ name, body, want string }{
		{"no deadline", `{"command":"target","kwh":3,"preview":true}`, "Target of 3 kWh not expected. The load can deliver nothing."},
		{"with a deadline", fmt.Sprintf(`{"command":"target","kwh":3,"by":%q,"preview":true}`, by), "3 kWh not expected."},
	} {
		a := p.send(carTopic+"command", "nd-"+c.name, c.body)
		if a["accepted"] != true || !strings.Contains(fmt.Sprint(a["words"]), c.want) {
			t.Errorf("%s: answered %v, want %q", c.name, a, c.want)
		}
	}
}

// JRN-SET-POLICY-001.C5, JRN-SET-POLICY-001.C6: once its window has ended, only
// a deadline demand keeps its met or missed outcome; a demand with no deadline
// is shown as ended, at when its window ended, with no outcome and no verdict.
func TestAnEndedDemandKeepsItsOutcomeOnlyWhenItHasADeadline(t *testing.T) {
	const policy = `  demands:
    - name: by ten
      load: car
      days: [mon]
      from: "09:00"
      until: "10:30"
      target_kwh: 8
      deadline: "10:00"
    - name: top up
      load: car
      days: [mon]
      from: "09:00"
      until: "10:30"
      minimum_power_w: 1380
      target_kwh: 8
`
	p := startProgram(t, t0.Add(-90*time.Minute), policy, true) // 09:30 local, inside both windows
	p.open()
	p.r.clock.Advance(2 * time.Hour) // 11:30, both windows ended at 10:30
	a, _ := p.plan(func(a planAttrs) bool {
		return len(a.Demands) == 2 && strings.HasPrefix(fmt.Sprint(a.Demands[0]["today"]), "Missed.")
	})
	by, top := a.Demands[0], a.Demands[1]
	if !strings.HasPrefix(fmt.Sprint(by["today"]), "Missed. ") || by["verdict"] != "missed" {
		t.Errorf("the deadline demand %v, want it ended with its outcome in words and its verdict missed", by)
	}
	if fmt.Sprint(top["today"]) != "Ended at 10:30." || top["verdict"] != nil {
		t.Errorf("the demand with no deadline %v, want it ended at 10:30 with no outcome or verdict", top)
	}
}

// JRN-SET-POLICY-001.C6, REQ-DEMAND-WINDOWS-001.C1: a demand whose window ends
// at midnight reads, in the published plan, the window of today's own
// occurrence with its verdict (not yesterday's span ended at today's 00:00),
// and reads that it does not apply today on a day it is not set to run; the
// instant the window ends is the first of the next day, and a minute short of
// it is still the window's day.
func TestAWindowEndingAtMidnightIsJudgedForToday(t *testing.T) {
	const every = "[mon, tue, wed, thu, fri, sat, sun]"
	policy := func(days, from, until string) string {
		return fmt.Sprintf(`  demands:
    - name: nightly
      load: car
      days: %s
      from: %q
      until: %q
      target_kwh: 8
      deadline: "22:00"
`, days, from, until)
	}
	const (
		mon0000 = -11 * time.Hour // Monday 00:00 local (BST), t0 being Monday 11:00
		mon0800 = -3 * time.Hour
		sun0800 = -27 * time.Hour
	)
	for _, c := range []struct {
		name, days, from, until string
		at                      time.Duration
		today                   string // the plan's words; empty where a window with a verdict is read
		window                  string // the window the plan reads
	}{
		{"every day until midnight before it opens, positive", every, "09:00", "00:00", mon0800, "", "09:00 to 00:00"},
		{"every day until midnight at 00:00, boundary", every, "09:00", "00:00", mon0000, "", "09:00 to 00:00"},
		{"every day until midnight a minute before, near-miss", every, "09:00", "00:00", mon0000 - time.Minute, "", "09:00 to 00:00"},
		{"every day until one minute short, near-miss", every, "09:00", "23:59", mon0800, "", "09:00 to 23:59"},
		{"yesterday's window ending a minute past midnight is still running at 00:00, near-miss", "[sun]", "09:00", "00:01", mon0000, "", "09:00 to 00:01"},
		{"another day until midnight, boundary", "[sun]", "09:00", "00:00", mon0800, "Does not apply today.", ""},
		{"another day until midnight at its end, boundary", "[sun]", "09:00", "00:00", mon0000, "Does not apply today.", ""},
		{"another day until one minute short, near-miss", "[sun]", "09:00", "23:59", mon0800, "Does not apply today.", ""},
		{"whole-day weekend demand on Monday at 00:00, boundary", "[sat, sun]", "00:00", "00:00", mon0000, "Does not apply today.", ""},
		{"whole-day weekend demand on Monday at 08:00", "[sat, sun]", "00:00", "00:00", mon0800, "Does not apply today.", ""},
		{"whole-day weekend demand on Sunday, positive", "[sat, sun]", "00:00", "00:00", sun0800, "", "00:00 to 00:00"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := startProgram(t, t0.Add(c.at), policy(c.days, c.from, c.until), true)
			p.open()
			a, _ := p.plan(func(a planAttrs) bool { return len(a.Demands) == 1 })
			d := a.Demands[0]
			words := fmt.Sprint(d["today"])
			if c.today != "" {
				if words != c.today || d["verdict"] != nil {
					t.Errorf("reads %v, want %q with no verdict", d, c.today)
				}
				return
			}
			if strings.HasPrefix(words, "Ended") || words == "Does not apply today." || d["verdict"] == nil || d["window"] != c.window {
				t.Errorf("today's window reads %v, want the window %s and its verdict", d, c.window)
			}
		})
	}
}

// REQ-DEMAND-WINDOWS-001.C1, REQ-LOCAL-TIME-001.C1: in a zone that skips local
// midnight, a window ending at midnight ended the day before at the first
// instant after the gap, so today's window is read for the day.
func TestAWindowEndingAtASkippedMidnightIsJudgedForToday(t *testing.T) {
	site := strings.Replace(fixture, "Europe/London", "America/Havana", 1)
	// Havana skips 00:00-01:00 on 2028-03-12; the clock reads 05:30Z, 01:30 local.
	start := time.Date(2028, 3, 12, 5, 30, 0, 0, time.UTC)
	p := startProgramOn(t, start, `  demands:
    - name: nightly
      load: car
      days: [mon, tue, wed, thu, fri, sat, sun]
      from: "09:00"
      until: "00:00"
      target_kwh: 8
      deadline: "22:00"
`, true, site)
	p.open()
	a, _ := p.plan(func(a planAttrs) bool { return len(a.Demands) == 1 })
	d := a.Demands[0]
	words := fmt.Sprint(d["today"])
	if strings.HasPrefix(words, "Ended") || d["verdict"] == nil || d["window"] != "09:00 to 00:00" {
		t.Errorf("today's window reads %v, want the window 09:00 to 00:00 and its verdict", d)
	}
}
