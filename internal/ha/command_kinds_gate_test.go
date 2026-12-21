package ha_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/ha"
)

// A kindCase is one command a row sends: the load it is for, what is sent and
// what is done to the rig first, and the reasons its answer must give.
type kindCase struct {
	load, body string
	setup      func(*policyRig)
	want       []string
}

// A kindRow is what one kind of command is proven by: a valid command answered
// with its acceptance, its preview answered as a preview, and each refusal
// reason the code can produce for it, a case meeting two reasons answered with
// both. The reasons of a row are listed by hand; whether a row's list is
// complete is judged at attestation.
type kindRow struct {
	valid   kindCase
	preview string // a preview of the valid command, for a kind that has one
	refuse  []kindCase
}

var closedSession = func(r *policyRig) { r.loop.mu.Lock(); r.loop.closedS["heater"] = true; r.loop.mu.Unlock() }

// kindRows are the rows of the gate. Out of scope, and so given no row: a
// retained or redelivered message, a command with no id (OBL-SAFETY-001.C14), a
// press of a control the program does not offer, and a payload that no offered
// control can produce. Each keeps its handling and is not answered.
var kindRows = map[string]kindRow{
	"request:stop": {
		valid:   kindCase{load: "heater", body: `"command":"stop"`},
		preview: `"command":"stop","preview":true`,
		refuse: []kindCase{
			{load: "car", body: `"command":"stop"`, want: []string{"Stop requests are not allowed for car."}},
			{load: "kettle", body: `"command":"stop"`, want: []string{"There is no load called"}},
			{load: "car", body: `"command":"stop","kwh":1`, want: []string{"Stop requests are not allowed for car.", `"kwh" is not a field of a stop command.`}},
		},
	},
	"request:withdraw": {
		valid:   kindCase{load: "heater", body: `"command":"withdraw","request":"stop"`},
		preview: `"command":"withdraw","request":"stop","preview":true`,
		refuse: []kindCase{
			{load: "heater", body: `"command":"withdraw"`, want: []string{`"request"`}},
			{load: "kettle", body: `"command":"withdraw","request":"stop"`, want: []string{"There is no load called"}},
			{load: "heater", body: `"command":"withdraw","request":"stop","kwh":1`, want: []string{`"kwh" is not a field of a withdraw command.`}},
		},
	},
	"request:target": {
		valid:   kindCase{load: "heater", body: `"command":"target","kwh":5`},
		preview: `"command":"target","kwh":5,"preview":true`,
		refuse: []kindCase{
			{load: "heater", body: `"command":"target","kwh":81`, want: []string{"Target 81 kWh is out of range."}},
			{load: "kettle", body: `"command":"target","kwh":5`, want: []string{"There is no load called"}},
			{load: "heater", body: `"command":"target","kwh":81,"power_w":5`, want: []string{"Target 81 kWh is out of range.", `"power_w" is not a field of a target command.`}},
		},
	},
	"request:forced_run": {
		valid:   kindCase{load: "heater", body: `"command":"forced_run","power_w":2000,"minutes":30`},
		preview: `"command":"forced_run","power_w":2000,"minutes":30,"preview":true`,
		refuse: []kindCase{
			{load: "car", body: `"command":"forced_run","power_w":3001,"minutes":30`, want: []string{"is above the car's 3 kW limit."}},
			{load: "heater", body: `"command":"forced_run","power_w":1000,"minutes":30`, want: []string{"is below the heater's lowest running power"}},
			{load: "kettle", body: `"command":"forced_run","power_w":2000,"minutes":30`, want: []string{"There is no load called"}},
			{load: "heater", body: `"command":"forced_run","power_w":2500,"minutes":0`, want: []string{"is above the heater's", "Forced run minutes"}},
		},
	},
	"policy": {
		valid:   kindCase{body: `"policy":{}`},
		preview: `"policy":{},"preview":true`,
		refuse: []kindCase{
			{body: `"policy":{"bad":true}`, want: []string{"bad: this is a problem", "worse: and another"}},
			{body: `"other":1`, want: []string{`"policy" is missing.`, `"other" is not a field of a policy change.`}},
		},
	},
	"control:stop": {
		valid:  kindCase{load: "heater", body: "ON"},
		refuse: []kindCase{{load: "heater", body: "ON", setup: closedSession, want: []string{"session"}}},
	},
	"control:forced_run": {
		valid: kindCase{load: "heater", body: "ON", setup: func(r *policyRig) { r.press("heater", "forced_run_minutes", "20") }},
		refuse: []kindCase{
			{load: "heater", body: "ON", want: []string{"Set the minutes for the forced run first, then turn it on."}},
		},
	},
	"control:forced_run_minutes": {
		valid:  kindCase{load: "heater", body: "20"},
		refuse: []kindCase{{load: "heater", body: "10081", want: []string{"Forced run minutes 10081 are out of range."}}},
	},
	"control:session_target_kwh": {
		valid:  kindCase{load: "heater", body: "5"},
		refuse: []kindCase{{load: "heater", body: "81", want: []string{"Target 81 kWh is out of range."}}},
	},
}

// newBoundedPolicyRig is the policy rig whose car is bounded by the standing
// policy: forced runs up to 3000 W and no stop requests.
func newBoundedPolicyRig(t *testing.T) *policyRig {
	return newPolicyRigLoads(t, true, []ha.RequestLoad{
		{Name: "car", FloorW: 1400, CeilingW: 7000, Policy: config.OneOffLimits{MaxForcedRunW: 3000, StopsSet: true, Stops: false}},
		{Name: "heater", FloorW: 2000, CeilingW: 2000}})
}

// missingRows are the kinds that have no row.
func missingRows(kinds []string, rows map[string]kindRow) []string {
	var out []string
	for _, k := range kinds {
		if _, ok := rows[k]; !ok {
			out = append(out, k)
		}
	}
	return out
}

// send sends the case as the kind's own sender does and returns the answer.
func (c kindCase) send(t *testing.T, r *policyRig, kind string, n int) reply {
	t.Helper()
	if c.setup != nil {
		c.setup(r)
	}
	switch {
	case strings.HasPrefix(kind, "control:"):
		before := r.pressesAnswered(t)
		r.press(c.load, strings.TrimPrefix(kind, "control:"), c.body)
		return r.conn.answerTo(t, fmt.Sprintf("press-%d", before+1))
	case kind == "policy":
		id := fmt.Sprintf("k%d", n)
		r.sendPolicy(fmt.Sprintf(`{"id":%q,%s}`, id, c.body))
		return r.conn.answerTo(t, id)
	}
	return r.ask(t, c.load, c.body)
}

func (r *policyRig) pressesAnswered(t *testing.T) int {
	t.Helper()
	n := 0
	rs, _ := r.conn.answers(t)
	for _, a := range rs {
		if strings.HasPrefix(a.ID, "press-") {
			n++
		}
	}
	return n
}

// OBL-USABILITY-001.C4: every kind of command a person can send, listed from
// the code's own sources (the request commands, the policy change and each plain
// control), has a row in the gate's table, and the table has no row for a kind
// that does not exist, so a kind added without its row fails here. A kind with
// no row is named.
func TestEveryCommandKindHasARow(t *testing.T) {
	kinds := ha.CommandKinds()
	if m := missingRows(kinds, kindRows); len(m) > 0 {
		t.Errorf("the command kinds %q have no row in the gate's table", m)
	}
	for k := range kindRows {
		if !slices.Contains(kinds, k) {
			t.Errorf("the gate's table has a row for %q, which is no command kind", k)
		}
	}
	if m := missingRows(append(slices.Clone(kinds), "request:new_kind"), kindRows); len(m) != 1 || m[0] != "request:new_kind" {
		t.Errorf("a kind with no row was reported as %q, want it named", m)
	}
	if len(kinds) < 9 {
		t.Errorf("only %d kinds read from the code: %q", len(kinds), kinds)
	}
}

// OBL-USABILITY-001.C4, REQ-HA-REQUEST-ANSWER-001.C1: each kind sent valid is
// answered accepted, and each refusal reason of its row is answered with that
// reason, a case meeting two reasons with both, changing nothing; a kind that
// has a preview answers it as one.
func TestEveryCommandKindIsAnsweredWithItsAcceptanceOrEachRefusalReason(t *testing.T) {
	for _, kind := range ha.CommandKinds() {
		row, ok := kindRows[kind]
		if !ok {
			t.Errorf("no row for %q", kind)
			continue
		}
		t.Run(kind, func(t *testing.T) {
			if a := row.valid.send(t, newBoundedPolicyRig(t), kind, 1); !a.Accepted || len(a.Reasons) != 0 {
				t.Errorf("a valid %s was answered %+v, want accepted", kind, a)
			}
			if row.preview != "" {
				r := newBoundedPolicyRig(t)
				c := kindCase{load: row.valid.load, body: row.preview}
				a := c.send(t, r, kind, 1)
				if !a.Accepted {
					t.Errorf("a preview of %s was answered %+v, want accepted", kind, a)
				}
			}
			if len(row.refuse) == 0 {
				t.Errorf("%s lists no refusal reason", kind)
			}
			for n, c := range row.refuse {
				r := newBoundedPolicyRig(t)
				a := c.send(t, r, kind, n+2)
				if a.Accepted {
					t.Errorf("%s %s was answered accepted, want a refusal naming %q", kind, c.body, c.want)
				}
				for _, w := range c.want {
					if !strings.Contains(joined(a.Reasons), w) {
						t.Errorf("%s %s: no reason says %q; answered %+v", kind, c.body, w, a.Reasons)
					}
				}
				if len(c.want) > 1 && len(a.Reasons) < len(c.want) {
					t.Errorf("%s %s meets %d reasons, answered with %d: %+v", kind, c.body, len(c.want), len(a.Reasons), a.Reasons)
				}
				if got := r.loop.held("heater"); len(got) != 0 || len(r.loop.held("car")) != 0 || r.appliedN() != 0 {
					t.Errorf("%s %s was refused yet changed something: %+v", kind, c.body, got)
				}
			}
		})
	}
}
