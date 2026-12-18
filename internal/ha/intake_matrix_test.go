package ha_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// REQ-HA-REQUEST-ANSWER-001.C1, DEC-HA-CARD-AND-ANSWERED-COMMANDS: a command
// refused as too late asks to be sent again; a resend under the same id is
// judged afresh and accepted.
func TestARefusedRequestIsResentUnderTheSameIdAndJudgedAfresh(t *testing.T) {
	r := newIntakeRig(t)
	r.loop.gate, r.loop.entered = make(chan struct{}), make(chan struct{}, 1)
	r.send("heater", `{"id":"first","command":"stop"}`)
	<-r.loop.entered
	body := `"command":"forced_run","power_w":2000,"minutes":10`
	r.send("heater", `{"id":"second",`+body+`}`)
	r.clk.Advance(answerTime + time.Nanosecond)
	close(r.loop.gate)
	a := r.conn.answerTo(t, "second")
	if a.Accepted || !strings.Contains(joined(a.Reasons), "send it again") || strings.Contains(joined(a.Reasons), "new id") {
		t.Fatalf("the late request was answered %+v, want a refusal asking to send it again", a)
	}
	r.send("heater", `{"id":"second",`+body+`}`)
	waitCount(t, r, 3)
	if got := r.loop.held("heater"); len(got) != 1 || got[0].Kind != request.Forced {
		t.Errorf("the book holds %+v, want the forced run of the resend", got)
	}
}

// REQ-HA-REQUEST-ANSWER-001.C1, DEC-HA-CARD-AND-ANSWERED-COMMANDS: the overflow
// reason asks to send again, and the overflowed id resent is judged afresh.
func TestAnOverflowedRequestResentUnderTheSameIdIsJudgedAfresh(t *testing.T) {
	r := newIntakeRig(t)
	r.loop.gate, r.loop.entered = make(chan struct{}), make(chan struct{}, 1)
	r.send("heater", `{"id":"first","command":"stop"}`)
	<-r.loop.entered
	for n := 0; n < 66; n++ {
		r.send("heater", fmt.Sprintf(`{"id":"n%d","command":"target","kwh":1}`, n))
	}
	close(r.loop.gate)
	a := r.conn.answerTo(t, "n65")
	if a.Accepted || !strings.Contains(joined(a.Reasons), "send it again") || strings.Contains(joined(a.Reasons), "new id") {
		t.Fatalf("the overflowed request was answered %+v", a)
	}
	r.conn.answerTo(t, "n63")
	before := r.conn.count()
	r.send("heater", `{"id":"n65","command":"target","kwh":1}`)
	waitCount(t, r, before+1)
	if got := r.conn.lastFor(t, "n65"); !got.Accepted {
		t.Errorf("the resend of the overflowed id was answered %+v, want accepted", got)
	}
}

// waitCount waits until the connection holds n publications.
func waitCount(t *testing.T, r *intakeRig, n int) {
	t.Helper()
	for k := 0; k < 2000 && r.conn.count() < n; k++ {
		time.Sleep(time.Millisecond)
	}
	if r.conn.count() != n {
		t.Fatalf("%d publications, want %d", r.conn.count(), n)
	}
}

// REQ-HA-REQUEST-ANSWER-001.C1, DEC-HA-CARD-AND-ANSWERED-COMMANDS: for every
// reason a command is refused, the same id resent once the cause is cured is
// judged afresh (a refusal consumes nothing), and once accepted an id is acted
// on once: a further resend is ignored.
func TestEveryRefusalReasonLeavesItsIdFreeToBeResentAfterTheCauseIsCured(t *testing.T) {
	forced := func(w int) string { return fmt.Sprintf(`"command":"forced_run","power_w":%d,"minutes":10`, w) }
	for _, c := range []struct {
		name, load, bad, good string
		break_, cure          func(r *intakeRig)
	}{
		{"commissioning", "heater", forced(2000), forced(2000),
			func(r *intakeRig) { r.loop.mu.Lock(); r.loop.checked["heater"] = true; r.loop.mu.Unlock() },
			func(r *intakeRig) { r.loop.mu.Lock(); r.loop.checked["heater"] = false; r.loop.mu.Unlock() }},
		{"no session", "heater", forced(2000), forced(2000),
			func(r *intakeRig) { r.loop.mu.Lock(); r.loop.closedS["heater"] = true; r.loop.mu.Unlock() },
			func(r *intakeRig) { r.loop.mu.Lock(); r.loop.closedS["heater"] = false; r.loop.mu.Unlock() }},
		{"policy not allowed", "car", `"command":"stop"`, forced(2000), nil, nil},
		{"over limit", "heater", forced(2500), forced(2000), nil, nil},
		{"malformed field", "heater", `"command":"forced_run","power_w":"lots","minutes":10`, forced(2000), nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newIntakeRig(t)
			if c.break_ != nil {
				c.break_(r)
			}
			r.send(c.load, `{"id":"x",`+c.bad+`}`)
			if a := r.conn.answerTo(t, "x"); a.Accepted {
				t.Fatalf("answered %+v, want a refusal", a)
			}
			if c.cure != nil {
				c.cure(r)
			}
			r.send(c.load, `{"id":"x",`+c.good+`}`)
			waitCount(t, r, 2)
			if a := r.conn.lastFor(t, "x"); !a.Accepted {
				t.Fatalf("the resend under the same id was answered %+v, want accepted", a)
			}
			r.send(c.load, `{"id":"x",`+c.good+`}`)
			time.Sleep(20 * time.Millisecond)
			if r.conn.count() != 2 {
				t.Errorf("%d answers, want an accepted id's resend ignored", r.conn.count())
			}
			if got := r.loop.held(c.load); len(got) != 1 {
				t.Errorf("the book holds %+v, want one request", got)
			}
		})
	}
	t.Run("unknown load", func(t *testing.T) {
		r := newIntakeRig(t)
		r.send("kettle", `{"id":"x","command":"stop"}`)
		if a := r.conn.answerTo(t, "x"); a.Accepted {
			t.Fatalf("answered %+v", a)
		}
		r.send("kettle", `{"id":"x","command":"stop"}`)
		waitCount(t, r, 2) // not ignored: answered afresh (the load is still unknown)
	})
	t.Run("reserved id", func(t *testing.T) {
		r := newIntakeRig(t)
		r.send("heater", `{"id":"press-1","command":"stop"}`)
		if a := r.conn.answerTo(t, "press-1"); a.Accepted {
			t.Fatalf("answered %+v", a)
		}
		r.send("heater", `{"id":"press-1","command":"stop"}`)
		waitCount(t, r, 2) // judged afresh, and still refused: a reserved id cannot be cured by resending
	})
}

// REQ-HA-REQUEST-ANSWER-001.C1, REQ-HA-REQUEST-ANSWER-001.C2: every numeric
// bound a command is judged against, each with a positive, a near-miss and the
// boundary: a refused one is answered and holds nothing, an accepted one is held.
func TestEveryNumericBoundOfACommandHasItsPositiveNearMissAndBoundary(t *testing.T) {
	r := newBoundsRig(t) // 'open': floor 1400 W, hard limit 2000 W, target at most 80 kWh
	by := func(d time.Duration) string { return fmt.Sprintf(`"by":%q`, r.clk.Now().Add(d).Format(time.RFC3339)) }
	f := `"command":"forced_run",`
	g := `"command":"target",`
	for _, c := range []struct {
		fields string
		want   bool
	}{
		// target kwh: above 0 and at most the most (80).
		{g + `"kwh":5`, true}, {g + `"kwh":0.001`, true}, {g + `"kwh":0`, false}, {g + `"kwh":-1`, false},
		{g + `"kwh":79.999`, true}, {g + `"kwh":80`, true}, {g + `"kwh":80.001`, false},
		// forced power: from the floor (1400) to the hard limit (2000), above 0.
		{f + `"power_w":1700,"minutes":5`, true}, {f + `"power_w":1400,"minutes":5`, true}, {f + `"power_w":1399.9,"minutes":5`, false},
		{f + `"power_w":0,"minutes":5`, false}, {f + `"power_w":-1,"minutes":5`, false}, {f + `"power_w":0.1,"minutes":5`, false},
		{f + `"power_w":2000,"minutes":5`, true}, {f + `"power_w":2000.1,"minutes":5`, false},
		// forced minutes: above 0 and at most 10080.
		{f + `"power_w":2000,"minutes":0.001`, true}, {f + `"power_w":2000,"minutes":0`, false}, {f + `"power_w":2000,"minutes":-1`, false},
		{f + `"power_w":2000,"minutes":10079.5`, true}, {f + `"power_w":2000,"minutes":10080`, true}, {f + `"power_w":2000,"minutes":10080.001`, false},
		{f + `"power_w":2000,"minutes":1e999`, false},
		// forced energy: above 0 and at most the most (80).
		{f + `"power_w":2000,"energy_kwh":0.001`, true}, {f + `"power_w":2000,"energy_kwh":0`, false}, {f + `"power_w":2000,"energy_kwh":-1`, false},
		{f + `"power_w":2000,"energy_kwh":79.99`, true}, {f + `"power_w":2000,"energy_kwh":80`, true}, {f + `"power_w":2000,"energy_kwh":80.001`, false},
		{f + `"power_w":2000,"minutes":10,"energy_kwh":5`, true}, {f + `"power_w":2000,"minutes":10,"energy_kwh":0`, false},
		// level target: 0 to 100 percent, the goal above the start.
		{g + `"level_percent":80,"start_percent":20`, true}, {g + `"level_percent":50,"start_percent":0`, true}, {g + `"level_percent":50,"start_percent":-0.1`, false},
		{g + `"level_percent":100,"start_percent":50`, true}, {g + `"level_percent":100.1,"start_percent":50`, false},
		{g + `"level_percent":50.1,"start_percent":50`, true}, {g + `"level_percent":50,"start_percent":50`, false}, {g + `"level_percent":49.9,"start_percent":50`, false},
		{g + `"level_percent":100,"start_percent":99.9`, true}, {g + `"level_percent":100,"start_percent":100`, false},
		// capacity: left out or 0 takes the configured one; above 0 is taken; below 0 is refused.
		{g + `"level_percent":80,"start_percent":20,"capacity_kwh":0`, true}, {g + `"level_percent":80,"start_percent":20,"capacity_kwh":0.001`, true},
		{g + `"level_percent":80,"start_percent":20,"capacity_kwh":-0.001`, false}, {g + `"level_percent":80,"start_percent":20,"capacity_kwh":-1`, false},
		// the target needs exactly one way of being given.
		{g + `"kwh":5,"level_percent":80,"start_percent":20`, false}, {g + `"start_percent":20`, false}, {g + `"capacity_kwh":40`, false}, {g + `"by":"` + t0.Format(time.RFC3339) + `"`, false},
		// deadline: after the time of the request.
		{g + `"kwh":5,` + by(time.Second), true}, {g + `"kwh":5,` + by(0), false}, {g + `"kwh":5,` + by(-time.Second), false},
		{g + `"kwh":5,"by":""`, false}, {g + `"kwh":5,"by":5`, false},
		// withdraw names what it withdraws.
		{`"command":"withdraw","request":"stop"`, true}, {`"command":"withdraw","request":"forced_run"`, true}, {`"command":"withdraw","request":"target"`, true},
		{`"command":"withdraw"`, false}, {`"command":"withdraw","request":""`, false}, {`"command":"withdraw","request":7`, false}, {`"command":"withdraw","request":"stop","kwh":1`, false},
		// the command itself.
		{`"command":5`, false}, {`"command":"stop"`, true}, {`"command":"STOP"`, false},
	} {
		before := fmt.Sprintf("%+v", r.loop.held("open"))
		a := r.ask(t, "open", c.fields)
		after := fmt.Sprintf("%+v", r.loop.held("open"))
		if a.Accepted != c.want {
			t.Errorf("%s: answered %+v, want accepted=%v", c.fields, a, c.want)
		}
		if !a.Accepted && (len(a.Reasons) == 0 || before != after) {
			t.Errorf("%s: refused with reasons %v, book changed from %s to %s", c.fields, a.Reasons, before, after)
		}
	}
	r.send("open", `{"id":"nocmd"}`)
	if a := r.conn.answerTo(t, "nocmd"); a.Accepted || !strings.Contains(joined(a.Reasons), `"command" is missing`) {
		t.Errorf("a payload with no command was answered %+v", a)
	}
}

// REQ-HA-REQUEST-ANSWER-001.C1: a payload is acted on only when it is an object
// carrying a non-blank text id; each other shape is ignored with no answer.
func TestOnlyAnObjectWithATextIdIsAnsweredAndEveryOtherShapeIsIgnored(t *testing.T) {
	r := newIntakeRig(t)
	for _, p := range []string{`"text"`, `5`, `true`, `{"id":"  ","command":"stop"}`, `{"id":" \t","command":"stop"}`, `{"id":null,"command":"stop"}`, `{"id":["a"],"command":"stop"}`, `{"id":false,"command":"stop"}`} {
		r.send("heater", p)
	}
	for _, c := range []struct{ id string }{{"a"}, {" a "}} {
		r.send("heater", fmt.Sprintf(`{"id":%q,"command":"stop"}`, c.id))
	}
	r.conn.answerTo(t, " a ")
	rs, _ := r.conn.answers(t)
	if len(rs) != 2 {
		t.Errorf("answers %+v, want only the two to the payloads with a text id", rs)
	}
	if !r.in.Handles("solcharge/load/heater/command") || r.in.Handles("solcharge/load/heater/command/extra") || r.in.Handles("solcharge/load/heater/nothing/set") ||
		r.in.Handles("solcharge/load/kettle/stop/set") || r.in.Handles("solcharge/load/heater/stop") || r.in.Handles("other/load/heater/command") {
		t.Error("the intake takes a topic that is not a load's command or an offered plain control, or not its own command topic")
	}
}

// DEC-HA-CARD-AND-ANSWERED-COMMANDS, REQ-HA-REQUEST-ANSWER-001.C1: the plain
// controls' values have the same bounds as the commands. A value a control does
// not take is ignored with no answer; one out of range is answered and refused,
// and a minutes value out of range is not kept.
func TestEveryBoundOfAPlainControlHasItsPositiveNearMissAndBoundary(t *testing.T) {
	r := newBoundsRig(t)
	answers := func() int { return len(r.conn.answersOnly(t)) }
	press := func(load, key, payload string, want bool) {
		t.Helper()
		n := answers()
		r.press(load, key, payload)
		eventually(t, "an answer to "+key+" "+payload, func() bool { return answers() == n+1 })
		rs := r.conn.answersOnly(t)
		if a := rs[len(rs)-1]; a.Accepted != want {
			t.Errorf("%s %q was answered %+v, want accepted=%v", key, payload, a, want)
		}
	}
	for _, c := range []struct {
		payload string
		want    bool
	}{{"0.001", true}, {"0", false}, {"-1", false}, {"10079.5", true}, {"10080", true}, {"10080.001", false}, {" 30 ", true}} {
		press("open", "forced_run_minutes", c.payload, c.want)
	}
	for _, c := range []struct {
		payload string
		want    bool
	}{{"0.001", true}, {"0", false}, {"-1", false}, {"79.999", true}, {"80", true}, {"80.001", false}} {
		press("open", "session_target_kwh", c.payload, c.want)
	}
	press("open", "forced_run_minutes", "10080", true)
	press("open", "forced_run_minutes", "10081", false)
	if st := r.in.State("open"); !st.HaveMinutes || st.Minutes != 10080 {
		t.Errorf("the minutes kept are %+v, want the last accepted, 10080", st)
	}
	// Values the controls do not take are ignored: no answer, no change.
	n := answers()
	for _, p := range []struct{ key, payload string }{
		{"forced_run_minutes", "NaN"}, {"forced_run_minutes", "Inf"}, {"forced_run_minutes", "-Inf"}, {"forced_run_minutes", "soon"}, {"forced_run_minutes", ""},
		{"session_target_kwh", "NaN"}, {"session_target_kwh", "+Inf"}, {"session_target_kwh", "much"},
		{"stop", "on"}, {"stop", "1"}, {"stop", ""}, {"forced_run", "off"}, {"forced_run", "TRUE"},
	} {
		r.press("open", p.key, p.payload)
	}
	press("open", "stop", " ON ", true)
	if got := answers(); got != n+1 {
		t.Errorf("%d answers after payloads the controls do not take, want only the one to the valid press", got-n)
	}
}

// REQ-HA-REQUEST-ANSWER-001.C3: an unset or non-positive answer time takes the
// default of 5 seconds, and an unset or non-positive most for targets takes the
// default of 100 kWh, each at its boundary and one step past it.
func TestUnsetAnswerTimeAndMostTargetTakeTheirDefaults(t *testing.T) {
	for _, c := range []struct {
		name       string
		answerTime time.Duration
		maxKWh     float64
	}{{"unset", 0, 0}, {"negative", -time.Second, -5}} {
		for _, late := range []struct {
			held     time.Duration
			accepted bool
		}{{5 * time.Second, true}, {5*time.Second + time.Nanosecond, false}} {
			t.Run(fmt.Sprintf("%s held %v", c.name, late.held), func(t *testing.T) {
				clk := simsite.NewVirtual(t0)
				loop := newBookLoop(clk, "heater")
				conn := &pubs{clk: clk}
				in := ha.NewIntake(ha.RequestOptions{Clock: clk, Base: "solcharge", Loop: loop, AnswerTime: c.answerTime, MaxTargetKWh: c.maxKWh,
					Loads: []ha.RequestLoad{{Name: "heater", FloorW: 2000, CeilingW: 2000}}})
				in.Attach(conn)
				defer in.Close()
				if got := in.MaxTarget(); got != 100 {
					t.Errorf("the most for a target is %v kWh, want the default of 100", got)
				}
				loop.gate, loop.entered = make(chan struct{}), make(chan struct{}, 1)
				in.Receive(broker.Message{Topic: "solcharge/load/heater/command", Payload: []byte(`{"id":"first","command":"stop"}`)})
				<-loop.entered
				in.Receive(broker.Message{Topic: "solcharge/load/heater/command", Payload: []byte(`{"id":"second","command":"target","kwh":100}`)})
				clk.Advance(late.held)
				close(loop.gate)
				if a := conn.answerTo(t, "second"); a.Accepted != late.accepted {
					t.Errorf("answered %+v, want accepted=%v", a, late.accepted)
				}
			})
		}
		t.Run(c.name+" most target", func(t *testing.T) {
			clk := simsite.NewVirtual(t0)
			conn := &pubs{clk: clk}
			in := ha.NewIntake(ha.RequestOptions{Clock: clk, Base: "solcharge", Loop: newBookLoop(clk, "heater"), AnswerTime: c.answerTime, MaxTargetKWh: c.maxKWh,
				Loads: []ha.RequestLoad{{Name: "heater", FloorW: 2000, CeilingW: 2000}}})
			in.Attach(conn)
			defer in.Close()
			rig := &intakeRig{clk: clk, conn: conn, in: in}
			if a := rig.ask(t, "heater", `"command":"target","kwh":100`); !a.Accepted {
				t.Errorf("a target of 100 kWh was answered %+v", a)
			}
			if a := rig.ask(t, "heater", `"command":"target","kwh":100.001`); a.Accepted {
				t.Errorf("a target of 100.001 kWh was answered %+v", a)
			}
		})
	}
}

// OBL-SAFETY-001.C14: the memory of answered ids is bounded at 4096. The 4096
// most recent ids are ignored when resent; the one before them is forgotten, so
// a resend of it is acted on again.
func TestTheMemoryOfAnsweredIdsHoldsTheLast4096(t *testing.T) {
	r := newBoundsRig(t)
	send := func(from, to int) {
		for n := from; n < to; n += 32 {
			for k := n; k < min(n+32, to); k++ {
				r.send("open", fmt.Sprintf(`{"id":"s%d","command":"withdraw","request":"stop"}`, k))
			}
			want := min(n+32, to)
			eventually(t, "answers", func() bool { return r.conn.count() >= want })
		}
	}
	send(0, 4096)
	r.send("open", `{"id":"s0","command":"withdraw","request":"stop"}`) // still remembered: ignored
	send(4096, 4097)                                                    // the 4097th id pushes s0 out
	if n := r.conn.count(); n != 4097 {
		t.Fatalf("%d answers, want 4097: an id inside the memory was answered again", n)
	}
	r.send("open", `{"id":"s1","command":"withdraw","request":"stop"}`) // still remembered
	r.send("open", `{"id":"s0","command":"withdraw","request":"stop"}`) // forgotten: answered again
	eventually(t, "the forgotten id answered again", func() bool { return r.conn.count() == 4098 })
	r.send("open", `{"id":"s4096","command":"withdraw","request":"stop"}`) // the latest: still remembered
	time.Sleep(20 * time.Millisecond)
	if n := r.conn.count(); n != 4098 {
		t.Errorf("%d answers, want 4098", n)
	}
}

// REQ-HA-REQUEST-ANSWER-001.C1: a forced power of zero or less is refused as
// not above 0, while a power above 0 and under the floor is refused as below
// the lowest the load runs at; the reasons tell the two apart.
func TestAForcedPowerAtOrBelowZeroIsRefusedAsNotAboveZero(t *testing.T) {
	r := newBoundsRig(t)
	for _, c := range []struct{ w, reason string }{{"0", "is not above 0"}, {"-1", "is not above 0"}, {"0.1", "is below the lowest"}} {
		a := r.ask(t, "open", `"command":"forced_run","power_w":`+c.w+`,"minutes":5`)
		if a.Accepted || !strings.Contains(joined(a.Reasons), c.reason) {
			t.Errorf("power %s was answered %+v, want a refusal saying %q", c.w, a, c.reason)
		}
	}
}

// idAnswers is how many answers carry the id.
func idAnswers(t *testing.T, r *intakeRig, id string) int {
	t.Helper()
	rs, _ := r.conn.answers(t)
	n := 0
	for _, a := range rs {
		if a.ID == id {
			n++
		}
	}
	return n
}

// OBL-SAFETY-001.C14, SOL-HA-REQUEST-ENTRY.C1, .C4: a copy of a command whose id
// is still in flight, queued behind the worker or being judged, is ignored: one
// answer, one held request, the command acted on once. Near-miss: the same
// command under another id is its own request.
func TestACopyOfACommandStillInFlightIsIgnored(t *testing.T) {
	r := newIntakeRig(t)
	r.loop.gate, r.loop.entered = make(chan struct{}), make(chan struct{}, 1)
	r.send("heater", `{"id":"s","command":"forced_run","power_w":2000,"minutes":10}`)
	<-r.loop.entered // "s" is being judged
	r.send("heater", `{"id":"s","command":"forced_run","power_w":2000,"minutes":10}`)
	r.send("car", `{"id":"q","command":"target","kwh":5}`) // queued behind
	r.send("car", `{"id":"q","command":"target","kwh":5}`)
	r.send("car", `{"id":"q","command":"target","kwh":6}`) // a copy under the id with other fields
	close(r.loop.gate)
	r.conn.answerTo(t, "q")
	r.ask(t, "car", `"command":"stop"`) // the worker is serial: this answer comes after every queued copy
	for _, id := range []string{"s", "q"} {
		if n := idAnswers(t, r, id); n != 1 {
			t.Errorf("id %q was answered %d times, want once", id, n)
		}
	}
	if got := r.loop.held("heater"); len(got) != 1 || got[0].Kind != request.Forced {
		t.Errorf("the heater holds %+v, want the one forced run", got)
	}
	r.loop.mu.Lock()
	calls := r.loop.calls
	r.loop.mu.Unlock()
	if calls != 2 { // "s" and "q"; the stop of the barrier is refused by the car's policy before the loop
		t.Errorf("the loop was asked %d times, want 2: a copy in flight was acted on", calls)
	}
}

// OBL-SAFETY-001.C14, DEC-HA-CARD-AND-ANSWERED-COMMANDS: a copy in flight of a
// command that ends up refused is ignored too, the first is answered with its
// refusal, and the id is then free to be sent again and judged afresh.
func TestACopyInFlightOfACommandThatIsRefusedIsIgnoredAndTheIdIsThenFree(t *testing.T) {
	r := newIntakeRig(t)
	r.loop.gate, r.loop.entered = make(chan struct{}), make(chan struct{}, 1)
	const cmd = `{"id":"s","command":"forced_run","power_w":2000,"minutes":10}`
	r.send("heater", cmd)
	<-r.loop.entered
	r.loop.mu.Lock()
	r.loop.checked["heater"] = true // the load is under check by the time the request reaches it
	r.loop.mu.Unlock()
	r.send("heater", cmd) // a copy while "s" is being judged
	close(r.loop.gate)
	first := r.conn.answerTo(t, "s")
	if first.Accepted {
		t.Fatalf("the first copy was answered %+v, want a refusal", first)
	}
	r.ask(t, "car", `"command":"target","kwh":5`) // barrier: any queued copy would be answered before this
	if n := idAnswers(t, r, "s"); n != 1 {
		t.Fatalf("id s was answered %d times, want once", n)
	}
	r.loop.mu.Lock()
	r.loop.checked["heater"] = false
	r.loop.gate = nil
	r.loop.mu.Unlock()
	before := r.conn.count()
	r.send("heater", cmd)
	waitCount(t, r, before+1)
	if got := r.conn.lastFor(t, "s"); !got.Accepted {
		t.Errorf("the resend of the refused id was answered %+v, want accepted", got)
	}
}

// REQ-HA-REQUEST-ANSWER-001.C3: the broker is given what is left of the answer
// time, never less than a millisecond: a request judged only after the answer
// time has run out still has its answer published, with that floor, not with a
// negative bound.
func TestAnAnswerPublishedAfterTheAnswerTimeIsGivenTheFloorNotANegativeBound(t *testing.T) {
	r := newIntakeRig(t)
	r.loop.gate, r.loop.entered = make(chan struct{}), make(chan struct{}, 1)
	r.send("heater", `{"id":"s","command":"forced_run","power_w":2000,"minutes":10}`)
	<-r.loop.entered
	r.clk.Advance(answerTime + 3*time.Second)
	close(r.loop.gate)
	r.conn.answerTo(t, "s")
	r.conn.mu.Lock()
	defer r.conn.mu.Unlock()
	for _, m := range r.conn.log {
		if m.topic == "solcharge/answer" && m.wait != time.Millisecond {
			t.Errorf("the answer was published with a bound of %s, want the 1ms floor", m.wait)
		}
	}
}
