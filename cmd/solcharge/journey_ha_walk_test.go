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

// The home-automation journeys are walked through the whole program as the
// card walks them: the release rig's charger and bridged heater over a test
// broker in virtual time, every action a command published on its documented
// topic (a preview first, then the same command for real), every answer read
// by its id from the site's latest-answers entity, and every reading taken from
// the announced entities. The simulated devices' own draw and the commands they
// receive are the second witness
// (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY, DEC-ONE-SIMULATED-SITE,
// DEC-HA-CARD-AND-ANSWERED-COMMANDS).

// walkAnswer is an answer as the latest-answers entity carries it.
type walkAnswer struct {
	ID       string         `json:"id"`
	Load     string         `json:"load"`
	Accepted bool           `json:"accepted"`
	Reasons  []string       `json:"reasons"`
	Preview  bool           `json:"preview"`
	Words    string         `json:"words"`
	Expected map[string]any `json:"expected"`
}

// cardViews counts the readers made, so each has a client identity of its own.
var cardViews int

const answersAttrs = "solcharge/site/answers/attributes"

// card is the household's and the owner's client of the home-automation
// system: it publishes what the card publishes and reads what the card reads.
type card struct {
	w    *policyWalk
	view *latest
	n    int
}

func newCard(w *policyWalk) *card {
	return &card{w: w, view: watchTopics2(w, "solcharge/load/+/+", "solcharge/load/+/+/attributes", "solcharge/site/+", "solcharge/site/+/attributes", "solcharge/site/policy", "solcharge/site/policy/source")}
}

// watchTopics2 is a second reader of the broker, as the card is, with a client
// of its own.
func watchTopics2(w *policyWalk, filters ...string) *latest {
	w.t.Helper()
	cardViews++
	return watchTopicsAs(w.t, w.r, fmt.Sprintf("card-view-%d", cardViews), filters...)
}

// answerTo is the newest answer to id once the entity holds one not seen
// before.
func (c *card) answerTo(id, before string) walkAnswer {
	c.w.t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		raw := c.view.get(answersAttrs)
		if raw == "" || raw == before {
			continue
		}
		var doc struct {
			Answers []walkAnswer `json:"answers"`
		}
		if json.Unmarshal([]byte(raw), &doc) == nil && len(doc.Answers) > 0 && doc.Answers[0].ID == id {
			c.w.r.settle()
			return doc.Answers[0]
		}
	}
	c.w.t.Fatalf("the latest-answers entity never showed an answer to %s: %s", id, c.view.get(answersAttrs))
	return walkAnswer{}
}

// publish sends the command under a fresh id, as a preview or for real, and
// reads its answer from the latest-answers entity.
func (c *card) publish(topic, id, body string, preview bool) walkAnswer {
	c.w.t.Helper()
	before := c.view.get(answersAttrs)
	p := ""
	if preview {
		p = `,"preview":true`
	}
	c.w.r.send(topic, []byte(`{"id":"`+id+`",`+body+p+`}`))
	return c.answerTo(id, before)
}

// ask is a load command, previewed and then sent for real under one id, as the
// card does.
func (c *card) ask(load, body string) (preview, final walkAnswer) {
	c.w.t.Helper()
	c.n++
	id := fmt.Sprintf("card-%d", c.n)
	topic := "solcharge/load/" + load + "/command"
	preview = c.publish(topic, id, body, true)
	final = c.publish(topic, id, body, false)
	return
}

// askPolicy is a policy change, previewed and then sent for real.
func (c *card) askPolicy(doc string) (preview, final walkAnswer) {
	c.w.t.Helper()
	c.n++
	id := fmt.Sprintf("card-%d", c.n)
	body := `"policy":` + doc
	preview = c.publish(policyTopic, id, body, true)
	final = c.publish(policyTopic, id, body, false)
	return
}

// previewOnly is a command previewed and not sent.
func (c *card) previewOnly(topic, body string) walkAnswer {
	c.w.t.Helper()
	c.n++
	return c.publish(topic, fmt.Sprintf("card-%d", c.n), body, true)
}

// is is the entity's payload once it satisfies ok within the wait, or the last
// one seen.
func (c *card) is(topic string, ok func(string) bool) (string, bool) {
	var got string
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if got = c.view.get(topic); ok(got) {
			return got, true
		}
	}
	return got, false
}

func (c *card) number(topic string) float64 { return number(c.view.get(topic)) }

// numbers is [card.number] of two topics, taken together after one wait.
func (c *card) numbers(a, b string) (float64, float64) {
	x, y := c.view.pair(a, b)
	return number(x), number(y)
}

// number is the payload as a number, or -1 where it is none.
func number(payload string) float64 {
	f, err := strconv.ParseFloat(payload, 64)
	if err != nil {
		return -1
	}
	return f
}

func joined(a walkAnswer) string { return strings.Join(a.Reasons, " | ") }

// walkDoc is a policy document of the charger's and the heater's demands in the
// priority given, the charger's demand carrying chargeFields and the document
// the members of extra (which ends in a comma).
func walkDoc(priority, extra, chargeFields string) string {
	return `{` + extra + `"demands":[{"name":"charge","load":"charger",` + allDays + chargeFields + `},{"name":"hot","load":"heater",` + allDays + `}],"priority":[` + priority + `]}`
}

const (
	// A forced run on the charger may draw 4600 W, a whole 20 A at 230 V; the
	// heater's may not run at all.
	oneOffLimits = `"one_off_requests":[{"load":"charger","forced_run_max_w":4600},{"load":"heater","forced_runs_allowed":false}],`
	// The charger's demand has a target and a deadline late in the day.
	lateDeadline = `,"target_kwh":2,"deadline":"23:30"`
)

// atWatts is true when the draw is within 150 W of want.
func atWatts(got, want float64) bool { return within(got, want, 150) }

// JRN-SET-POLICY-001.C5, .C6, .C7, .C8, JRN-REVIEW-ENERGY-001.C1,
// JRN-SESSION-TARGET-001.C5, JRN-OVERRIDE-001.C4, JRN-OUTAGE-001.C2,
// REQ-HA-REQUEST-ANSWER-001.C4, DEC-REQUEST-AUTHORITY-FROM-HOME-AUTOMATION:
// the owner's and the household member's journeys walked through the
// home-automation contract alone.
func TestHomeAutomationJourneysAreWalkedThroughTheContract(t *testing.T) {
	if testing.Short() {
		// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: slow. Measured at 3.5 s
		// (go test -run TestHomeAutomationJourneys -v, not -short), over the fast-test
		// target of 1 s (Taskfile TEST_TARGET), so it is marked slow: it runs on
		// demand for its area and in full once a day against main.
		t.Skip("slow: a whole run of the program over a test broker in virtual time, restarted once")
	}
	w := newPolicyWalk(t, filePolicy)
	// The alert time is set in the configuration the program is run on, and
	// read back from that text below.
	writeTuning(t, w.r.path, "  alert_time: 20s\n")
	r := w.r
	var failures []string
	fail := func(f string, a ...any) { failures = append(failures, fmt.Sprintf(f, a...)) }
	var chargerTotalBefore float64

	w.run(func() {
		r.pubOn = true
		c := newCard(w)
		now := func() time.Time { return r.vclk.Now() }

		// --- The owner reads the policy in force and today's plan.
		doc, ok := c.is("solcharge/site/policy", func(s string) bool { return s != "" })
		if !ok || !strings.Contains(doc, `"priority":[{"demand":"charge","load":"charger"},{"demand":"hot","load":"heater"}]`) {
			fail("the policy in force is %s", doc)
		}
		if src, _ := c.is("solcharge/site/policy/source", func(s string) bool { return s != "" }); src != "the installation configuration" {
			fail("the policy's source is %q", src)
		}
		if p, _ := c.is("solcharge/site/plan", func(s string) bool { return strings.Contains(s, `"demand":"hot"`) }); !strings.Contains(p, `"demand":"charge"`) {
			fail("the plan does not present both demands: %s", p)
		}

		// --- The owner orders, groups and weights demands (C3).
		w.idle()
		if pv, a := c.askPolicy(walkDoc(heaterFirst, "", "")); !pv.Accepted || !pv.Preview || pv.Words != "This is what the standing policy would do today." || !a.Accepted || a.Preview {
			fail("heater first: preview %+v, change %+v", pv, a)
		}
		w.solarOf(3500)
		if ch, h := w.drawsAfter(4 * time.Minute); h < 1900 || ch > 100 {
			fail("heater first: the charger draws %.0f W and the heater %.0f W, want the heater served first", ch, h)
		}
		w.idle()
		if _, a := c.askPolicy(walkDoc(equalGroup, "", "")); !a.Accepted {
			fail("equal group: %+v", a)
		}
		w.solarOf(4000)
		_, eqH := w.drawsAfter(4 * time.Minute)
		w.idle()
		if _, a := c.askPolicy(walkDoc(weightedGroup, "", "")); !a.Accepted {
			fail("weighted group: %+v", a)
		}
		w.solarOf(4000)
		_, wH := w.drawsAfter(4 * time.Minute)
		if wH < 1900 || wH <= eqH+500 {
			fail("a weight of 2 on the heater left it at %.0f W (equal share: %.0f W)", wH, eqH)
		}
		// An invalid grouping: a group of one with a weight of 0 is refused with
		// each problem named, and nothing changes.
		inForce := c.view.get("solcharge/site/policy")
		bad := `{"group":[{"load":"charger","demand":"charge","weight":0},{"load":"heater","demand":"hot"}]},{"load":"heater","demand":"hot"}`
		pv, a := c.askPolicy(walkDoc(bad, "", ""))
		for _, x := range []walkAnswer{pv, a} {
			if x.Accepted || !strings.Contains(joined(x), "weight: 0 is out of range") || !strings.Contains(joined(x), `"hot" of "heater" is listed twice`) {
				fail("an invalid grouping was answered %+v", x)
			}
		}
		if got := c.view.get("solcharge/site/policy"); got != inForce {
			fail("a refused grouping changed the policy in force: %s", got)
		}
		if _, h := w.drawsAfter(2 * time.Minute); !within(h, wH, 100) {
			fail("a refused grouping moved the heater from %.0f W to %.0f W", wH, h)
		}

		// --- The owner's change: refused for one problem, at the limit the
		// checker accepts, and the policy the household runs on.
		w.idle()
		pv, a = c.askPolicy(walkDoc(heaterFirst, `"peak_import_cap_w":-1,`, ""))
		for _, x := range []walkAnswer{pv, a} {
			if x.Accepted || len(x.Reasons) != 1 || !strings.HasPrefix(joined(x), "The import cap: ") {
				fail("a negative cap was answered %+v", x)
			}
		}
		pv, a = c.askPolicy(walkDoc(heaterFirst, "", `,"minimum_power_w":7361`))
		for _, x := range []walkAnswer{pv, a} {
			if x.Accepted || !strings.Contains(joined(x), "minimum power 7361 W is outside the load's limits") {
				fail("a minimum power one watt over the charger's limit was answered %+v", x)
			}
		}
		if got := c.view.get("solcharge/site/policy"); !strings.Contains(got, `"weight":2`) {
			fail("a refused change replaced the policy in force: %s", got)
		}
		if _, h := w.drawsAfter(time.Minute); h > 100 {
			fail("a refused change moved the heater to %.0f W", h)
		}
		// The checker's limits: a peak import cap is "at least 0" and a weight is
		// "above 0" (internal/config/read.go atLeast), so a cap of 0 and a
		// smallest weight of 0.001 are accepted.
		edge := `{"group":[{"load":"charger","demand":"charge","weight":0.001},{"load":"heater","demand":"hot","weight":2}]}`
		if pv, a = c.askPolicy(walkDoc(edge, `"peak_import_cap_w":0,`, "")); !pv.Accepted || !a.Accepted {
			fail("a cap of 0 and a weight of 0.001: preview %+v, change %+v", pv, a)
		}
		if pv, a = c.askPolicy(walkDoc(heaterFirst, oneOffLimits, `,"minimum_power_w":7360`)); !pv.Accepted || !a.Accepted {
			fail("a minimum power at the charger's limit: preview %+v, change %+v", pv, a)
		}
		if ch, _ := w.drawsAfter(3 * time.Minute); ch < 7000 {
			fail("a minimum power at the charger's limit left it drawing %.0f W", ch)
		}
		if lim := r.cp.LimitsSeen(); len(lim) == 0 || lim[len(lim)-1] < 31.9 {
			fail("the charge point was last given %v A, want its 32 A", lim)
		}
		// The owner gives the charger's demand a target and a deadline late in
		// the day, and reads what the policy does today.
		if pv, a = c.askPolicy(walkDoc(heaterFirst, oneOffLimits, lateDeadline)); !pv.Accepted || !a.Accepted {
			fail("the deadline policy: preview %+v, change %+v", pv, a)
		}
		w.idle()
		if ch, _ := w.drawsAfter(time.Minute); ch > 100 {
			fail("back on surplus alone the charger draws %.0f W", ch)
		}

		// --- The owner reads the whole policy and what it does today.
		if got, _ := c.is("solcharge/site/policy/source", func(s string) bool { return strings.Contains(s, "owner's last accepted change") }); got == "" {
			fail("the policy's source never became the owner's change")
		}
		plan, _ := c.is("solcharge/site/plan", func(s string) bool { return strings.Contains(s, "if_deadline_missed") })
		var attrs struct {
			Summary string           `json:"summary"`
			Demands []map[string]any `json:"demands"`
		}
		if json.Unmarshal([]byte(plan), &attrs) != nil || len(attrs.Demands) != 2 {
			fail("the plan is %s", plan)
		} else {
			first, second := attrs.Demands[0], attrs.Demands[1]
			if first["demand"] != "hot" || second["demand"] != "charge" {
				fail("the plan is not in the priority order: %s", plan)
			}
			if s, _ := second["if_deadline_missed"].(string); !strings.Contains(s, "keeps drawing, from the grid if needed") {
				fail("the deadline demand does not say what it does if missed: %v", second)
			}
			if second["verdict"] != "met" || !strings.Contains(fmt.Sprint(second["today"]), "Grid from") {
				fail("the deadline demand is not judged met with its latest grid start: %v", second)
			}
			if !strings.Contains(attrs.Summary, "none of 1 expected to miss") {
				fail("the plan's summary is %q", attrs.Summary)
			}
		}

		// The household's standing policy has surplus-only demands and the
		// owner's limits on requests.
		if pv, a = c.askPolicy(walkDoc(heaterFirst, oneOffLimits, "")); !pv.Accepted || !a.Accepted {
			fail("the household's policy: preview %+v, change %+v", pv, a)
		}

		// --- The household member: a forced run is accepted within the policy's
		// bounds, refused above them, runs out its minutes and is cancelled.
		w.idle()
		pv, a = c.ask("heater", `"command":"forced_run","power_w":2000,"minutes":30`)
		for _, x := range []walkAnswer{pv, a} {
			if x.Accepted || !strings.Contains(joined(x), "Forced runs are not allowed for heater.") {
				fail("a forced run on the heater was answered %+v", x)
			}
		}
		if _, h := w.drawsAfter(2 * time.Minute); h > 100 {
			fail("a refused forced run left the heater drawing %.0f W", h)
		}
		pv, a = c.ask("charger", `"command":"forced_run","power_w":4601,"minutes":30`)
		for _, x := range []walkAnswer{pv, a} {
			if x.Accepted || !strings.Contains(joined(x), "Forced run power 4.601 kW is above the charger's 4.6 kW limit.") {
				fail("a forced run one watt over the policy was answered %+v", x)
			}
		}
		if ch, _ := w.drawsAfter(2 * time.Minute); ch > 100 {
			fail("a refused forced run left the charger drawing %.0f W", ch)
		}
		pv, a = c.ask("charger", `"command":"forced_run","power_w":4600,"minutes":10`)
		if !pv.Accepted || !pv.Preview || !strings.Contains(pv.Words, "Runs at 4.6 kW for 10 min") || !a.Accepted {
			fail("a forced run at exactly the allowed power: preview %+v, answer %+v", pv, a)
		}
		if ch, _ := w.drawsAfter(3 * time.Minute); !atWatts(ch, 4600) {
			fail("a forced run of 4600 W has the charger at %.0f W", ch)
		}
		if st, _ := c.is("solcharge/load/charger/forced_run", func(s string) bool { return s == "ON" }); st != "ON" {
			fail("the forced run is not shown held")
		}
		// Just before its 10 minutes end it still draws; at them it has stopped.
		// The program counts the minutes from the decision that first runs it, a
		// step after the request, and reads the stop at the decision of the step
		// in which they are met, so the step after the tenth minute since the
		// request is the one at which it has stopped (PER-MAINTAINER-001.C2).
		w.r.advance(7 * time.Minute)
		if ch, _ := w.drawsAfter(0); !atWatts(ch, 4600) {
			fail("a forced run of 10 min has the charger at %.0f W one step before its minutes end", ch)
		}
		if ch, _ := w.drawsAfter(r.step); atWatts(ch, 4600) {
			fail("at its minutes' end the forced run still holds the charger at %.0f W", ch)
		}
		if ch, _ := w.drawsAfter(time.Minute); ch > 100 {
			fail("after its minutes the forced run left the charger at %.0f W, want it back on its demands", ch)
		}
		if st, _ := c.is("solcharge/load/charger/forced_run", func(s string) bool { return s == "OFF" }); st != "OFF" {
			fail("the forced run is still shown held after its minutes")
		}
		if _, a = c.ask("charger", `"command":"forced_run","power_w":3000,"minutes":60`); !a.Accepted {
			fail("a second forced run was answered %+v", a)
		}
		if ch, _ := w.drawsAfter(3 * time.Minute); !atWatts(ch, 3000) {
			fail("the second forced run has the charger at %.0f W", ch)
		}
		pv, a = c.ask("charger", `"command":"withdraw","request":"forced_run"`)
		if !pv.Accepted || !a.Accepted {
			fail("cancelling the forced run: preview %+v, answer %+v", pv, a)
		}
		if ch, _ := w.drawsAfter(3 * time.Minute); ch > 100 {
			fail("a cancelled forced run left the charger at %.0f W", ch)
		}

		// The household member stops a drawing load, as the card's Stop control
		// does, and resumes it, as its Resume control does (JRN-SESSION-TARGET-001.C4).
		w.solarOf(4000)
		if _, h := w.drawsAfter(4 * time.Minute); h < 1900 {
			fail("before the stop the heater draws %.0f W", h)
		}
		pv, a = c.ask("heater", `"command":"stop"`)
		if !pv.Accepted || !pv.Preview || pv.Words != "Stops now." || !a.Accepted || a.Preview {
			fail("stopping the heater: preview %+v, answer %+v", pv, a)
		}
		if _, h := w.drawsAfter(3 * time.Minute); h > 100 {
			fail("a stopped heater draws %.0f W", h)
		}
		if got, _ := c.is("solcharge/load/heater/stop", func(s string) bool { return s == "ON" }); got != "ON" {
			fail("the stop is not shown held: %q", got)
		}
		if got, _ := c.is("solcharge/load/heater/reason", func(s string) bool { return strings.Contains(s, "Stopped at the household's request") }); !strings.Contains(got, "Stopped at the household's request") {
			fail("the stopped heater's reason is %q", got)
		}
		pv, a = c.ask("heater", `"command":"withdraw","request":"stop"`)
		if !pv.Accepted || !a.Accepted {
			fail("resuming the heater: preview %+v, answer %+v", pv, a)
		}
		// Resumed: the reason no longer names a stop, and under the same steady
		// surplus the heater draws again (REQ-GIVE-WAY-001.C2: the charger gives way once it has lasted).
		if got, _ := c.is("solcharge/load/heater/reason", func(s string) bool { return !strings.Contains(s, "Stopped at the household's request") }); strings.Contains(got, "Stopped at the household's request") {
			fail("a withdrawn stop is still named in the reason: %q", got)
		}
		if _, h := w.drawsAfter(10 * time.Minute); h < 1900 {
			fail("a resumed heater draws %.0f W", h)
		}
		if got, _ := c.is("solcharge/load/heater/stop", func(s string) bool { return s == "OFF" }); got != "OFF" {
			fail("the stop is still shown held after it was withdrawn: %q", got)
		}
		w.idle()

		// --- The household member: a target with no session is refused; on a
		// newly plugged charger a target with a deadline is previewed before it
		// is relied on, and the session ends with its deadline outcome.
		r.cp.Plug(false)
		w.r.advance(time.Minute)
		pv, a = c.ask("charger", `"command":"target","kwh":1`)
		for _, x := range []walkAnswer{pv, a} {
			if x.Accepted || !strings.Contains(joined(x), "No session is open") {
				fail("a target with no session open was answered %+v", x)
			}
		}
		r.cp.Plug(true)
		w.r.advance(30 * time.Second)
		// A target the session will meet is previewed and not relied on.
		easy := c.previewOnly("solcharge/load/charger/command", fmt.Sprintf(`"command":"target","kwh":0.2,"by":%q`, now().Add(6*time.Hour).Format(time.RFC3339)))
		if !easy.Accepted || !easy.Preview || !strings.HasPrefix(easy.Words, "Will meet the ") || easy.Expected["outcome"] != "met" || easy.Expected["grid_needed_now"] != false {
			fail("a target the session meets was previewed as %+v", easy)
		}
		by := now().Add(10 * time.Minute)
		pv, a = c.ask("charger", fmt.Sprintf(`"command":"target","kwh":40,"by":%q`, by.Format(time.RFC3339)))
		if !pv.Accepted || !pv.Preview || !strings.HasPrefix(pv.Words, "Will miss the ") || !strings.Contains(pv.Words, "Needs grid import now.") ||
			pv.Expected["outcome"] != "expected to miss" || pv.Expected["grid_needed_now"] != true || !a.Accepted || a.Preview {
			fail("a target of 40 kWh in ten minutes: preview %+v, answer %+v", pv, a)
		}
		ch, _ := w.drawsAfter(3 * time.Minute)
		if ch < 4000 {
			fail("a target that needs grid import has the charger at %.0f W", ch)
		}
		// "demand_source" is announced and read by the home-automation system's
		// device page, not the card; it is the only proof that a target set by a
		// request is the demand the load follows (JRN-SESSION-TARGET-001). The
		// need for grid import is judged from the preview's answer above.
		for name, want := range map[string]string{"expectation": "will miss its deadline", "demand_source": "one-off request"} {
			if got, _ := c.is("solcharge/load/charger/"+name, func(s string) bool { return s == want }); got != want {
				fail("the charger's %s is %q, want %q", name, got, want)
			}
		}
		if got, _ := c.is("solcharge/load/charger/expected_completion", func(s string) bool { return s != "" && s != "unavailable" }); got == "" {
			fail("the charger shows no expected completion for the target")
		}
		if got, _ := c.is("solcharge/load/charger/deadline", func(s string) bool { return s != "" }); !strings.Contains(got, by.Format("2006-01-02T15:04")) {
			fail("the charger's deadline is %q, want %s", got, by.Format(time.RFC3339))
		}
		if got, _ := c.is("solcharge/load/charger/alerts/attributes", func(s string) bool { return strings.Contains(s, "deadline-miss") }); !strings.Contains(got, "will miss") {
			fail("the owner is not alerted that the target will miss its deadline: %s", got)
		}
		w.r.advance(10 * time.Minute)
		if got := c.view.get("solcharge/load/charger/overdue"); got != "ON" {
			fail("the charger past its deadline is shown overdue %q", got)
		}
		outcomes := func() []map[string]any {
			var out struct {
				Outcomes []map[string]any `json:"outcomes"`
			}
			_ = json.Unmarshal([]byte(c.view.get("solcharge/load/charger/deadline_outcomes/attributes")), &out)
			return out.Outcomes
		}
		stamp := func(t time.Time) string { return t.Format("2006-01-02T15:04") }
		outcomeAt := func(at time.Time) map[string]any {
			for _, o := range outcomes() {
				if d, _ := o["deadline"].(string); strings.HasPrefix(d, stamp(at)) {
					return o
				}
			}
			return nil
		}
		// The session ends when the car is unplugged, and is recorded.
		r.cp.Plug(false)
		w.r.advance(time.Minute)
		sessions := func() []map[string]any {
			var out struct {
				Sessions []map[string]any `json:"sessions"`
			}
			raw := c.view.get("solcharge/load/charger/recent_sessions/attributes")
			var plain []map[string]any
			if json.Unmarshal([]byte(raw), &out) == nil && len(out.Sessions) > 0 {
				return out.Sessions
			}
			_ = json.Unmarshal([]byte(raw), &plain)
			return plain
		}
		until(t, "the first session recorded with its end", func() bool {
			l := sessions()
			return len(l) > 0 && l[len(l)-1]["end"] != nil && l[len(l)-1]["current"] != true
		})
		if l := sessions(); len(l) == 0 || l[len(l)-1]["energy_wh"] == nil {
			fail("the session is recorded as %v", l)
		}
		until(t, "the missed deadline's outcome", func() bool { return outcomeAt(by) != nil })
		if o := outcomeAt(by); o["met"] != false || o["shortfall_wh"] == nil || o["shortfall_wh"].(float64) <= 0 || o["cause"] == "" || o["words"] == "" {
			fail("the missed deadline is recorded as %v", o)
		}
		if got := c.view.get("solcharge/load/charger/deadline_outcomes"); got != "missed" {
			fail("the latest deadline outcome is %q after a deadline was missed, want missed", got)
		}

		// A second session: a target the session meets is reached, and the
		// session is recorded with the deadline met.
		w.solarOf(6000)
		r.cp.Plug(true)
		w.r.advance(30 * time.Second)
		byB := now().Add(4 * time.Hour)
		pv, a = c.ask("charger", fmt.Sprintf(`"command":"target","kwh":0.3,"by":%q`, byB.Format(time.RFC3339)))
		if !pv.Accepted || !strings.HasPrefix(pv.Words, "Will meet the ") || pv.Expected["outcome"] != "met" || !a.Accepted {
			fail("a target the session meets: preview %+v, answer %+v", pv, a)
		}
		for i := 0; i < 20 && c.view.get("solcharge/load/charger/state") != "reached"; i++ {
			w.r.advance(time.Minute)
		}
		if got, _ := c.is("solcharge/load/charger/state", func(s string) bool { return s == "reached" }); got != "reached" {
			fail("the charger's state is %q after its target, want reached", got)
		}
		r.cp.Plug(false)
		w.r.advance(time.Minute)
		until(t, "the second session recorded", func() bool {
			l := sessions()
			return len(l) >= 2 && l[len(l)-1]["end"] != nil
		})
		until(t, "the met deadline's outcome", func() bool { return outcomeAt(byB) != nil })
		if o := outcomeAt(byB); o["met"] != true {
			fail("the met deadline is recorded as %v", o)
		}
		if got := c.view.get("solcharge/load/charger/deadline_outcomes"); got != "met" {
			fail("the latest deadline outcome is %q after a deadline was met, want met", got)
		}

		// --- The owner reviews the energy: today and in total, by class.
		for _, l := range []string{"charger", "heater"} {
			for _, class := range []string{"solar", "intended_import", "other_import"} {
				today, total := c.numbers("solcharge/load/"+l+"/"+class+"_today_wh", "solcharge/load/"+l+"/"+class+"_total_wh")
				if today < 0 || total < today {
					fail("%s's %s energy is %.1f Wh today and %.1f Wh in total", l, class, today, total)
				}
			}
		}
		if c.number("solcharge/load/charger/solar_total_wh") <= 0 || c.number("solcharge/load/charger/intended_import_total_wh") <= 0 {
			fail("the charger's totals show no solar (%v) or no intended import (%v)", c.number("solcharge/load/charger/solar_total_wh"), c.number("solcharge/load/charger/intended_import_total_wh"))
		}
		if today, total := c.numbers("solcharge/site/missed_surplus_today_wh", "solcharge/site/missed_surplus_total_wh"); today < 0 || total < today {
			fail("the missed surplus is %v Wh today and %v Wh in total", today, total)
		}
		// The missed surplus is announced and read by the home-automation system's
		// device page, not the card; it is the only proof of the owner's view of
		// surplus no load took (JRN-REVIEW-ENERGY-001.C1).
		chargerTotalBefore = c.number("solcharge/load/charger/solar_total_wh") + c.number("solcharge/load/charger/intended_import_total_wh") + c.number("solcharge/load/charger/other_import_total_wh")

		// --- The owner is alerted to a load that stops responding and sees the
		// alert clear.
		w.solarOf(4000)
		w.r.advance(5 * time.Minute)
		if got, _ := c.is("solcharge/load/heater/state", func(s string) bool { return s == "running" }); got != "running" || r.heaterDrawW(now()) < 1900 {
			fail("the heater's state is %q and it draws %.0f W before it fails", got, r.heaterDrawW(now()))
		}
		heater := r.bridge.fleet.Device("heater")
		// The heater stops by itself and then takes the resume it is sent an hour
		// late: it is resumed once, still draws nothing, and is shown not
		// responding.
		heater.SetSlowResponse(time.Hour)
		heater.FlipRunState(true) // it still reports running
		heater.ChangeByItself(false)
		// Stepped at the control step: no alert is shown while the heater still
		// reads as following, and the alert is shown no later than the configured
		// alert time (an upper bound on its presentation) after it reads not responding.
		alertTime := configuredAlertTime(t, r.path)
		// The state and the alerts are read together from the card's view once it
		// has everything the step's decision published, never one now and the
		// other later (PER-MAINTAINER-001.C2).
		for i := 0; i < 400; i++ {
			w.r.advance(r.step)
			c.caughtUp()
			state, alerts := c.view.pair("solcharge/load/heater/state", "solcharge/load/heater/alerts")
			if state == "not responding" {
				break
			}
			if alerts != "0" {
				fail("the heater's alert is shown while it still reads %q", state)
				break
			}
		}
		if got, _ := c.is("solcharge/load/heater/state", func(s string) bool { return s == "not responding" }); got != "not responding" {
			fail("the heater's state is %q after it stopped following its commands", got)
		}
		for waited := time.Duration(0); waited < alertTime && c.view.get("solcharge/load/heater/alerts") != "1"; waited += r.step {
			w.r.advance(r.step)
		}
		if got := c.view.get("solcharge/load/heater/alerts"); got != "1" {
			fail("the heater's active alerts number %q within the alert time (%v) of its not responding", got, alertTime)
		}
		if got := c.view.get("solcharge/load/heater/alerts/attributes"); !strings.Contains(got, "not-responding") || !strings.Contains(got, "not responding to its commands") {
			fail("the heater's alert is %s", got)
		}
		heater.SetSlowResponse(0)
		heater.FlipRunState(false)
		heater.ChangeByItself(true)
		for i := 0; i < 40 && c.view.get("solcharge/load/heater/alerts") != "0"; i++ {
			w.r.advance(30 * time.Second)
		}
		if got, _ := c.is("solcharge/load/heater/alerts", func(s string) bool { return s == "0" }); got != "0" {
			fail("the heater's alert did not clear once it followed its commands: %q", got)
		}
		if got, _ := c.is("solcharge/site/alert_history/attributes", func(s string) bool { return strings.Contains(s, "not-responding") }); !strings.Contains(got, `"cleared"`) {
			fail("the cleared alert is not in the history: %s", got)
		}
	})
	r.vclk.Advance(time.Second)

	// --- After a restart the owner's policy still governs, the energy kept is
	// still shown and the limits on requests still bind.
	r.cp.Plug(true)
	w.run(func() {
		r.pubOn = true
		c := newCard(w)
		if got, _ := c.is("solcharge/site/answers", func(s string) bool { return s == "none" }); got != "none" {
			fail("after a restart the latest answer is shown as %q, want none", got)
		}
		w.solarOf(3500)
		if ch, h := w.drawsAfter(5 * time.Minute); h < 1900 || ch > 100 {
			fail("after a restart the charger draws %.0f W and the heater %.0f W, want the owner's order (heater first)", ch, h)
		}
		if src, _ := c.is("solcharge/site/policy/source", func(s string) bool { return s != "" }); !strings.Contains(src, "owner's last accepted change") {
			fail("after a restart the policy's source is %q", src)
		}
		if got := c.view.get("solcharge/site/policy"); !strings.Contains(got, `"forced_run_max_w":4600`) {
			fail("after a restart the policy in force is %s", got)
		}
		total := c.number("solcharge/load/charger/solar_total_wh") + c.number("solcharge/load/charger/intended_import_total_wh") + c.number("solcharge/load/charger/other_import_total_wh")
		if total < chargerTotalBefore || total <= 0 {
			fail("the charger's energy in total is %.1f Wh after a restart, was %.1f Wh", total, chargerTotalBefore)
		}
		if _, a := c.ask("charger", `"command":"forced_run","power_w":4601,"minutes":10`); a.Accepted || !strings.Contains(joined(a), "4.6 kW limit") {
			fail("after a restart a forced run over the policy was answered %+v", a)
		}
	})
	for _, f := range failures {
		t.Error(f)
	}
}

// writeTuning adds lines to the tuning section of the configuration file.
func writeTuning(t *testing.T, path, lines string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(b), "\ntuning:\n", "\ntuning:\n"+lines, 1)
	if text == string(b) {
		t.Fatal("the configuration has no tuning section")
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

var alertTimeLine = regexp.MustCompile(`(?m)^  alert_time: (\S+)$`)

// configuredAlertTime is the alert time the configuration text gives.
func configuredAlertTime(t *testing.T, path string) time.Duration {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := alertTimeLine.FindSubmatch(b)
	if m == nil {
		t.Fatal("the configuration gives no alert time")
	}
	d, err := time.ParseDuration(string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	return d
}
