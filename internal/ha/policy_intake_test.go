package ha_test

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

const policyTopic = "solcharge/site/policy/command"

// policyRig is an intake that takes policy changes. A change's document is
// {"forced_runs_allowed": bool} for the load 'car': the checker stands in for
// the installation configuration's, and names a problem for {"bad": true}.
type policyRig struct {
	*intakeRig
	mu      sync.Mutex
	applied []config.Policy
	held    map[string]bool
	// previewed counts the policy previews asked of the control loop.
	previewed int
}

func (r *policyRig) Held(name string, k request.Kind) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.held[name+"/"+k.Words()]
}

// heldLoop is the book loop with the held record.
type heldLoop struct {
	*bookLoop
	r *policyRig
}

func (h heldLoop) Held(name string, k request.Kind) bool { return h.r.Held(name, k) }

func newPolicyRig(t *testing.T) *policyRig { return newPolicyRigWith(t, true) }

// newPolicyRigWith is the rig with or without the hook that judges a policy
// preview.
func newPolicyRigWith(t *testing.T, previews bool) *policyRig {
	return newPolicyRigLoads(t, previews, []ha.RequestLoad{{Name: "car", FloorW: 1400, CeilingW: 7000}, {Name: "heater", FloorW: 2000, CeilingW: 2000}})
}

// newPolicyRigLoads is the rig over the given loads, which are named car and
// heater.
func newPolicyRigLoads(t *testing.T, previews bool, loads []ha.RequestLoad) *policyRig {
	t.Helper()
	clk := simsite.NewVirtual(t0)
	r := &policyRig{intakeRig: &intakeRig{clk: clk, loop: newBookLoop(clk, "car", "heater"), conn: &pubs{clk: clk}}, held: map[string]bool{}}
	po := &ha.PolicyOptions{Start: config.Policy{}, Source: ha.SourceFile,
		Check: func(doc []byte) (config.Policy, []string) {
			var d struct {
				Allowed *bool `json:"forced_runs_allowed"`
				Bad     bool  `json:"bad"`
				MaxW    float64
			}
			if json.Unmarshal(doc, &d) != nil || d.Bad {
				return config.Policy{}, []string{"bad: this is a problem", "worse: and another"}
			}
			p := config.Policy{}
			if d.Allowed != nil {
				p.OneOff = map[string]config.OneOffLimits{"car": {ForcedRunsSet: true, ForcedRuns: *d.Allowed}}
			}
			return p, nil
		},
		Apply: func(p config.Policy, _ json.RawMessage) {
			r.mu.Lock()
			r.applied = append(r.applied, p)
			r.mu.Unlock()
		},
		Preview: func(config.Policy) []loop.TodayDemand {
			r.mu.Lock()
			r.previewed++
			r.mu.Unlock()
			return nil
		}}
	if !previews {
		po.Preview = nil
	}
	r.in = ha.NewIntake(ha.RequestOptions{Clock: clk, Base: "solcharge", Loop: heldLoop{r.loop, r}, AnswerTime: answerTime, MaxTargetKWh: 80,
		Loads:  loads,
		Policy: po})
	r.in.Attach(r.conn)
	t.Cleanup(r.in.Close)
	return r
}

func (r *policyRig) sendPolicy(payload string) {
	r.in.Receive(broker.Message{Topic: policyTopic, Payload: []byte(payload)})
}

func (r *policyRig) appliedN() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.applied) }

// REQ-HA-REQUEST-ANSWER-001.C3: a policy change is
// answered within the answer time of reaching the program, whatever holds the
// worker up. Positive: handled at once. Boundary: handled exactly at the answer
// time is acted on and answered. Near-miss: a nanosecond later it is not acted
// on, and is answered asking to send it again.
func TestAPolicyChangeIsAnsweredWithinTheAnswerTime(t *testing.T) {
	for _, c := range []struct {
		name     string
		held     time.Duration
		accepted bool
	}{
		{"positive: handled at once", 0, true},
		{"boundary: handled exactly at the answer time", answerTime, true},
		{"near-miss: a nanosecond past the answer time", answerTime + time.Nanosecond, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPolicyRig(t)
			r.loop.gate, r.loop.entered = make(chan struct{}), make(chan struct{}, 1)
			r.send("heater", `{"id":"first","command":"stop"}`)
			<-r.loop.entered
			r.sendPolicy(`{"id":"p1","policy":{"forced_runs_allowed":false}}`)
			r.clk.Advance(c.held)
			close(r.loop.gate)
			a := r.conn.answerTo(t, "p1")
			if a.Accepted != c.accepted {
				t.Fatalf("held %v: answered %+v, want accepted=%v", c.held, a, c.accepted)
			}
			if a.Load != "" || a.Command != "policy change" {
				t.Errorf("a policy change's answer names load %q and command %q", a.Load, a.Command)
			}
			if got := r.appliedN() == 1; got != c.accepted {
				t.Errorf("held %v: applied %d times, want applied=%v", c.held, r.appliedN(), c.accepted)
			}
			if !c.accepted && !strings.Contains(joined(a.Reasons), "Send it again") {
				t.Errorf("the late change's answer is %+v, want it to ask for a resend", a)
			}
		})
	}
}

// OBL-SAFETY-001.C14: a change retained before the
// program started, a redelivered copy, an id already accepted (by a request as
// by a change: they share one id memory), and a payload that cannot be read or
// carries no id are not acted on and are not answered; a change published after
// the program started is acted on.
func TestAPolicyChangeRetainedRedeliveredOrMalformedIsNeverActedOn(t *testing.T) {
	r := newPolicyRig(t)
	body := `{"id":"p1","policy":{"forced_runs_allowed":false}}`
	r.in.Receive(broker.Message{Topic: policyTopic, Payload: []byte(body), Replayed: true})
	for _, p := range []string{`not json`, `{"policy":{}}`, `{"id":"","policy":{}}`, `{"id":7,"policy":{}}`, `[]`, `null`, ``} {
		r.sendPolicy(p)
	}
	if a := r.ask(t, "heater", `"command":"stop"`); !a.Accepted {
		t.Fatal(a)
	}
	if n := r.appliedN(); n != 0 {
		t.Fatalf("%d policies applied from messages that were to be ignored", n)
	}
	if rs, _ := r.conn.answers(t); len(rs) != 1 {
		t.Fatalf("%d answers after messages that were to be ignored, want only the request's: %+v", len(rs), rs)
	}
	// Published after the program started: acted on, once.
	r.sendPolicy(body)
	if a := r.conn.answerTo(t, "p1"); !a.Accepted {
		t.Fatalf("a policy change after the start was answered %+v", a)
	}
	r.sendPolicy(body)
	r.sendPolicy(`{"id":"c1","policy":{}}`) // the request's id, c1, was accepted above
	if a := r.ask(t, "heater", `"command":"withdraw","request":"stop"`); !a.Accepted {
		t.Fatal(a)
	}
	if n := r.appliedN(); n != 1 {
		t.Errorf("%d policies applied, want the one", n)
	}
	rs, _ := r.conn.answers(t)
	for _, a := range rs {
		if a.ID == "c1" && a.Command == "policy change" {
			t.Errorf("a policy change under an id a request had taken was answered %+v", a)
		}
	}
	// A refused change consumes no id: the corrected one under it is judged afresh.
	r.sendPolicy(`{"id":"p2","policy":{"bad":true}}`)
	if a := r.conn.answerTo(t, "p2"); a.Accepted || len(a.Reasons) != 2 {
		t.Fatalf("a refused change was answered %+v, want both problems", a)
	}
	if n := r.appliedN(); n != 1 {
		t.Errorf("a refused change was applied")
	}
}

// DEC-HA-CARD-AND-ANSWERED-COMMANDS: a policy change and a request arriving together are
// judged one at a time in the order they were accepted, each against one whole
// policy, and answered in that order: a request in front of a change is judged by
// the old policy, one behind it by the new.
func TestAPolicyChangeAndRequestsAreJudgedInOrder(t *testing.T) {
	r := newPolicyRig(t)
	r.loop.gate, r.loop.entered = make(chan struct{}), make(chan struct{}, 1)
	r.send("heater", `{"id":"first","command":"stop"}`)
	<-r.loop.entered
	r.send("car", `{"id":"before","command":"forced_run","power_w":2000,"minutes":10}`)
	r.sendPolicy(`{"id":"change","policy":{"forced_runs_allowed":false}}`)
	r.send("car", `{"id":"after","command":"forced_run","power_w":2000,"minutes":10}`)
	close(r.loop.gate)
	r.conn.answerTo(t, "after")
	rs, _ := r.conn.answers(t)
	var order []string
	for _, a := range rs {
		order = append(order, a.ID)
	}
	if strings.Join(order, ",") != "first,before,change,after" {
		t.Fatalf("answered in the order %v, want first, before, change, after", order)
	}
	got := map[string]bool{}
	for _, a := range rs {
		got[a.ID] = a.Accepted
	}
	if !got["before"] || !got["change"] || got["after"] {
		t.Errorf("accepted %v: the request before the change is judged by the old policy, the one after it by the new", got)
	}
}

// JRN-OVERRIDE-001.C5: the plain controls are listened on whatever the policy
// in force allows, announced only where it allows them, and a press of one that
// is not announced is ignored unless its request is in force, when it is taken
// so the request can be cancelled.
func TestAPlainControlIsTakenWhereItsRequestIsInForce(t *testing.T) {
	r := newPolicyRig(t)
	r.sendPolicy(`{"id":"p1","policy":{"forced_runs_allowed":false}}`)
	r.conn.answerTo(t, "p1")
	if of := r.in.Offers("car"); of.ForcedRun || !of.Stop {
		t.Errorf("after the change the car offers %+v, want a stop but no forced run", of)
	}
	if r.in.Handles("solcharge/load/car/forced_run/set") {
		t.Errorf("a press of a withdrawn control was taken")
	}
	r.mu.Lock()
	r.held["car/forced run"] = true
	r.mu.Unlock()
	if !r.in.Handles("solcharge/load/car/forced_run/set") {
		t.Errorf("a press of the control whose request is in force was not taken")
	}
	if r.in.Handles("solcharge/load/car/forced_run_minutes/set") {
		t.Errorf("the minutes control was taken though forced runs are not allowed")
	}
	topics := strings.Join(r.in.Topics(), " ")
	for _, want := range []string{"solcharge/site/policy/command", "solcharge/load/+/forced_run/set", "solcharge/load/+/stop/set", "solcharge/load/+/command"} {
		if !strings.Contains(topics, want) {
			t.Errorf("the intake does not listen on %s: %s", want, topics)
		}
	}
}
