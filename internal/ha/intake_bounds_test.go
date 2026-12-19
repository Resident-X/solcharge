package ha_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// boundsRig is an intake over loads that probe the standing policy's bounds:
// 'locked' allows no forced run, 'atcap' has a policy maximum equal to its
// hard limit, 'overcap' one above it, and 'open' states no policy.
func newBoundsRig(t *testing.T) *intakeRig {
	t.Helper()
	clk := simsite.NewVirtual(t0)
	r := &intakeRig{clk: clk, loop: newBookLoop(clk, "locked", "atcap", "overcap", "open"), conn: &pubs{clk: clk}}
	r.in = ha.NewIntake(ha.RequestOptions{Clock: clk, Base: "solcharge", Loop: r.loop, AnswerTime: answerTime, MaxTargetKWh: 80,
		Loads: []ha.RequestLoad{
			{Name: "locked", FloorW: 1400, CeilingW: 7000, Policy: config.OneOffLimits{ForcedRunsSet: true, ForcedRuns: false}},
			{Name: "atcap", FloorW: 1400, CeilingW: 7000, Policy: config.OneOffLimits{MaxForcedRunW: 7000}},
			{Name: "overcap", FloorW: 1400, CeilingW: 7000, Policy: config.OneOffLimits{MaxForcedRunW: 9000}},
			{Name: "open", FloorW: 1400, CeilingW: 2000},
		}})
	r.in.Attach(r.conn)
	t.Cleanup(r.in.Close)
	return r
}

func (r *intakeRig) press(load, key, payload string) {
	r.in.Receive(broker.Message{Topic: "solcharge/load/" + load + "/" + key + "/set", Payload: []byte(payload)})
}

// JRN-OVERRIDE-001.C4, REQ-HA-REQUEST-ANSWER-001.C1: a load whose standing
// policy allows no forced run has a forced-run command refused saying so, no
// forced-run control announced or subscribed, and a press on those topics not
// taken; the other actions and loads are unaffected. Positive: a load with no
// bound on it takes the same command. Near-miss: a target on the locked load.
func TestAForcedRunIsRefusedAndNotOfferedWhereThePolicyAllowsNone(t *testing.T) {
	r := newBoundsRig(t)
	a := r.ask(t, "locked", `"command":"forced_run","power_w":2000,"minutes":30`)
	if a.Accepted || !strings.Contains(joined(a.Reasons), "forced runs are not allowed for locked") || len(r.loop.held("locked")) != 0 {
		t.Errorf("a forced run on a load that allows none was answered %+v and held %+v", a, r.loop.held("locked"))
	}
	if a := r.ask(t, "open", `"command":"forced_run","power_w":2000,"minutes":30`); !a.Accepted {
		t.Errorf("a forced run on a load with no bound was answered %+v", a)
	}
	if a := r.ask(t, "locked", `"command":"target","kwh":5`); !a.Accepted {
		t.Errorf("a target on the load that allows no forced run was answered %+v", a)
	}
	if of := r.in.Offers("locked"); of.ForcedRun || !of.Stop || !of.Target {
		t.Errorf("the locked load offers %+v, want a stop and a target but no forced run", of)
	}
	if of := r.in.Offers("open"); !of.ForcedRun {
		t.Errorf("a load with no bound offers %+v, want a forced run", of)
	}
	for _, key := range []string{"forced_run", "forced_run_minutes"} {
		topic := "solcharge/load/locked/" + key + "/set"
		if r.in.Handles(topic) {
			t.Errorf("%s is taken for a load that allows no forced run", topic)
		}
		for _, sub := range r.in.Topics() {
			if sub == topic {
				t.Errorf("%s is subscribed for a load that allows no forced run", topic)
			}
		}
		if !r.in.Handles("solcharge/load/open/" + key + "/set") {
			t.Errorf("the %s topic is not taken for a load that allows forced runs", key)
		}
	}
	before := len(r.conn.answersOnly(t))
	r.press("locked", "forced_run_minutes", "30")
	r.press("locked", "forced_run", "ON")
	if n := len(r.conn.answersOnly(t)); n != before || len(r.loop.held("locked")) != 1 {
		t.Errorf("a press on a forced-run control of a load that allows none was answered or held (%d answers, was %d; the book holds %+v)", n, before, r.loop.held("locked"))
	}
}

func (p *pubs) answersOnly(t *testing.T) []reply { rs, _ := p.answers(t); return rs }

// OBL-SAFETY-001.C3, JRN-OVERRIDE-001.C4: a forced run never draws more than
// the load's hard limit, whatever the policy's maximum says: a policy maximum
// equal to the hard limit, or above it, accepts exactly the hard limit and
// refuses a watt above it; an unset one is the hard limit.
func TestAForcedRunNeverExceedsTheHardLimitWhateverThePolicyMaximum(t *testing.T) {
	r := newBoundsRig(t)
	for _, c := range []struct {
		load  string
		limit float64
	}{{"atcap", 7000}, {"overcap", 7000}, {"open", 2000}} {
		if a := r.ask(t, c.load, fmt.Sprintf(`"command":"forced_run","power_w":%v,"minutes":30`, c.limit)); !a.Accepted {
			t.Errorf("%s: a forced run at the hard limit was answered %+v", c.load, a)
		}
		a := r.ask(t, c.load, fmt.Sprintf(`"command":"forced_run","power_w":%v,"minutes":30`, c.limit+1))
		if a.Accepted || !strings.Contains(joined(a.Reasons), fmt.Sprintf("above the most allowed for %s, %v kW", c.load, c.limit/1000)) {
			t.Errorf("%s: a forced run a watt above the hard limit was answered %+v", c.load, a)
		}
		if got := r.loop.held(c.load); len(got) != 1 || got[0].W != c.limit {
			t.Errorf("%s: the book holds %+v, want the one run at %v W", c.load, got, c.limit)
		}
	}
	if got := (ha.RequestLoad{CeilingW: 7000, Policy: config.OneOffLimits{MaxForcedRunW: 7000}}).MostForcedW(); got != 7000 {
		t.Errorf("the most at a policy maximum equal to the hard limit is %v W", got)
	}
}

// DEC-HA-CARD-AND-ANSWERED-COMMANDS: a plain forced-run press goes out at the
// greatest power the policy allows, never above the hard limit, and at the
// hard limit where the policy states none.
func TestAPlainForcedRunPressIsAtTheMostForcedPower(t *testing.T) {
	for _, c := range []struct {
		load string
		w    float64
	}{{"atcap", 7000}, {"overcap", 7000}, {"open", 2000}} {
		t.Run(c.load, func(t *testing.T) {
			r := newBoundsRig(t)
			r.press(c.load, "forced_run_minutes", "20")
			r.press(c.load, "forced_run", "ON")
			eventually(t, "the forced run is held", func() bool { return len(r.loop.held(c.load)) == 1 })
			got := r.loop.held(c.load)[0]
			if got.Kind != request.Forced || got.W != c.w || !got.Until.Equal(t0.Add(20*time.Minute)) {
				t.Errorf("the plain forced run is %+v, want %v W for 20 minutes", got, c.w)
			}
		})
	}
}

// REQ-HA-REQUEST-ANSWER-001.C3: a plain control's press is answered within the
// answer time as a command is. Boundary: handled exactly at the answer time is
// acted on and answered; near-miss: a nanosecond later it is not acted on and
// is answered asking to resend.
func TestAPlainPressIsAnsweredWithinTheAnswerTime(t *testing.T) {
	for _, c := range []struct {
		name     string
		held     time.Duration
		accepted bool
	}{
		{"positive: handled at once", 0, true},
		{"boundary: exactly the answer time", answerTime, true},
		{"near-miss: a nanosecond past it", answerTime + time.Nanosecond, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newBoundsRig(t)
			r.loop.gate, r.loop.entered = make(chan struct{}), make(chan struct{}, 1)
			r.send("open", `{"id":"first","command":"stop"}`)
			<-r.loop.entered
			r.press("atcap", "stop", "ON")
			r.clk.Advance(c.held)
			close(r.loop.gate)
			a := r.conn.answerTo(t, "press-1")
			if a.Accepted != c.accepted {
				t.Fatalf("held %v: the press was answered %+v, want accepted=%v", c.held, a, c.accepted)
			}
			held := r.loop.held("atcap")
			if c.accepted != (len(held) == 1) {
				t.Errorf("held %v: the book holds %+v", c.held, held)
			}
			if !c.accepted && !strings.Contains(joined(a.Reasons), "send it again") {
				t.Errorf("the late press's answer is %+v, want it to ask for a resend", a)
			}
		})
	}
}

// REQ-HA-REQUEST-ANSWER-001.C1: a command whose id starts with the plain
// controls' answer ids is readable with a bad field value, so it is refused and
// answered saying the id is reserved, carrying its load and command, changing
// nothing; a press is still answered under its own id. An id-less payload is
// still ignored.
func TestACommandCannotTakeAPlainControlsAnswerId(t *testing.T) {
	r := newBoundsRig(t)
	r.press("open", "stop", "ON")
	eventually(t, "the press is held", func() bool { return len(r.loop.held("open")) == 1 })
	r.send("atcap", `{"id":"press-9","command":"stop"}`)
	a := r.conn.answerTo(t, "press-9")
	if a.Accepted || a.Load != "atcap" || a.Command != "stop" || !strings.Contains(joined(a.Reasons), "reserved") {
		t.Fatalf("a command with a reserved id was answered %+v, want refused as reserved with its load and command", a)
	}
	r.send("atcap", `{"command":"stop"}`)
	if a := r.ask(t, "atcap", `"command":"target","kwh":1`); !a.Accepted {
		t.Fatalf("a command with an ordinary id was answered %+v", a)
	}
	rs := r.conn.answersOnly(t)
	if len(rs) != 3 {
		t.Errorf("answers %+v, want the press, the reserved refusal and the ordinary command only", rs)
	}
	press := r.conn.answerTo(t, "press-1")
	if !press.Accepted || press.Load != "open" {
		t.Errorf("the press was answered %+v", press)
	}
	if got := r.loop.held("atcap"); len(got) != 1 || got[0].Kind != request.Goal {
		t.Errorf("a command with a reserved id changed the book: %+v", got)
	}
}

// REQ-HA-REQUEST-ANSWER-001.C1: an accepted target is held as asked. Positive:
// a deadline is held as given, a level target with its start and capacity is
// held with the capacity in Wh, and kWh become Wh. Near-miss: start_percent or
// capacity_kwh without a level target is refused and nothing is held.
func TestAnAcceptedTargetIsHeldAsAskedAndALevelOnlyFieldNeedsALevel(t *testing.T) {
	r := newBoundsRig(t)
	by := t0.Add(6 * time.Hour).UTC().Format(time.RFC3339)
	if a := r.ask(t, "open", fmt.Sprintf(`"command":"target","kwh":12.5,"by":%q`, by)); !a.Accepted {
		t.Fatalf("a target with a deadline was answered %+v", a)
	}
	got := r.loop.held("open")
	if len(got) != 1 || got[0].WantWh != 12500 || !got[0].By.Equal(t0.Add(6*time.Hour)) {
		t.Fatalf("the held target is %+v, want 12500 Wh by %s", got, by)
	}
	if a := r.ask(t, "atcap", `"command":"target","level_percent":80,"start_percent":20,"capacity_kwh":40`); !a.Accepted {
		t.Fatalf("a level target was answered %+v", a)
	}
	got = r.loop.held("atcap")
	if len(got) != 1 || got[0].WantLevel == nil || *got[0].WantLevel != (request.Level{Start: 20, Goal: 80, CapacityWh: 40000}) {
		t.Fatalf("the held level target is %+v", got)
	}
	for _, f := range []string{`"start_percent":20`, `"capacity_kwh":40`} {
		a := r.ask(t, "overcap", `"command":"target","kwh":5,`+f)
		if a.Accepted || !strings.Contains(joined(a.Reasons), `are for a level target`) || len(r.loop.held("overcap")) != 0 {
			t.Errorf("%s without a level target was answered %+v, held %+v", f, a, r.loop.held("overcap"))
		}
	}
}

// REQ-HA-REQUEST-ANSWER-001.C1: a field of the wrong type is answered with its
// own problem and any problem the policy finds, but not with the request
// rules' problems, since the request is incomplete; a readable value out of
// range leaves the field empty, so the request rules add that it is missing.
func TestAMalformedFieldIsAnsweredWithTheTypeAndPolicyProblemsOnly(t *testing.T) {
	r := newIntakeRig(t)
	a := r.ask(t, "car", `"command":"forced_run","power_w":3001,"minutes":"x"`)
	got := joined(a.Reasons)
	if a.Accepted || !strings.Contains(got, `"minutes" must be a number`) || !strings.Contains(got, "above the most allowed") || strings.Contains(got, "needs an end") {
		t.Errorf("a forced run with a malformed minutes was answered %+v", a)
	}
	a = r.ask(t, "heater", `"command":"forced_run","power_w":2000,"minutes":0`)
	got = joined(a.Reasons)
	if a.Accepted || !strings.Contains(got, "needs an end") || len(a.Reasons) < 2 {
		t.Errorf("a forced run with minutes 0 was answered %+v, want the range reason and the missing end", a)
	}
	if len(r.loop.held("car"))+len(r.loop.held("heater")) != 0 {
		t.Error("a refused request changed a book")
	}
}
