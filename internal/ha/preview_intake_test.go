package ha_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/loop"
)

type previewReply struct {
	ID       string          `json:"id"`
	Accepted bool            `json:"accepted"`
	Preview  bool            `json:"preview"`
	Words    string          `json:"words"`
	Reasons  []string        `json:"reasons"`
	Expected json.RawMessage `json:"expected"`
}

// answersTo are all the answers published to the id so far, in order.
func (p *pubs) answersTo(t *testing.T, id string) []previewReply {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []previewReply
	for _, m := range p.log {
		var a previewReply
		if m.topic == "solcharge/answer" && json.Unmarshal([]byte(m.payload), &a) == nil && a.ID == id {
			out = append(out, a)
		}
	}
	return out
}

func (r *policyRig) waitAnswers(t *testing.T, id string, n int) []previewReply {
	t.Helper()
	eventually(t, fmt.Sprintf("%d answers to %s", n, id), func() bool { return len(r.conn.answersTo(t, id)) >= n })
	return r.conn.answersTo(t, id)
}

// OBL-USABILITY-001.C3, DEC-HA-CARD-AND-ANSWERED-COMMANDS: a preview never
// reaches what records, remembers or applies. Hostile caller: previews of every
// kind of command and of a policy, the same id sent again and again and from
// several senders at once, and the id then used for real, leave the loop with
// no request, no withdrawal and no policy applied, the plain controls with no
// remembered target and no latest answer, and every id still free: the real
// command under it is accepted exactly once.
func TestAPreviewNeverRecordsRemembersOrAppliesWhateverIsSentAndHowOften(t *testing.T) {
	r := newPolicyRig(t)
	cmds := []string{
		`"command":"target","kwh":3,"by":"2026-06-01T18:00:00+01:00","preview":true`,
		`"command":"target","kwh":3,"preview":true`,
		`"command":"forced_run","power_w":2000,"minutes":30,"preview":true`,
		`"command":"stop","preview":true`,
		`"command":"withdraw","request":"target","preview":true`,
	}
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := 0; k < 5; k++ {
				for n, c := range cmds {
					r.send("heater", fmt.Sprintf(`{"id":"pv-%d",%s}`, n, c))
				}
				r.sendPolicy(`{"id":"pv-policy","policy":{},"preview":true}`)
			}
		}()
	}
	wg.Wait()
	for n := range cmds {
		r.waitAnswers(t, fmt.Sprintf("pv-%d", n), 1)
	}
	r.waitAnswers(t, "pv-policy", 1)
	// Whatever has been answered by now, every answer is a preview.
	for _, a := range func() (all []previewReply) {
		for n := range cmds {
			all = append(all, r.conn.answersTo(t, fmt.Sprintf("pv-%d", n))...)
		}
		return append(all, r.conn.answersTo(t, "pv-policy")...)
	}() {
		if !a.Accepted || !a.Preview || a.Words == "" || len(a.Expected) == 0 {
			t.Errorf("a preview was answered %+v, want an accepted preview with a sentence and the expected detail", a)
		}
	}
	r.in.Close()
	r.loop.mu.Lock()
	reqs, withdrew, calls := len(r.loop.books["heater"].Requests()), r.loop.withdrew, r.loop.calls
	r.loop.mu.Unlock()
	if reqs != 0 || withdrew != 0 || calls != 0 || r.appliedN() != 0 {
		t.Errorf("previews left %d requests, %d withdrawals, %d request calls and %d policies applied", reqs, withdrew, calls, r.appliedN())
	}
	if st := r.in.State("heater"); st.HaveAnswer || st.HaveTarget || st.HaveMinutes || st.Answer != "" {
		t.Errorf("previews left the plain controls' state as %+v", st)
	}
}

// OBL-USABILITY-001.C3: a preview records no id, so the same command under the
// same id then sent for real is accepted, once; and a preview is not the load's
// latest answer, a real refusal is.
func TestAPreviewRecordsNoIdAndIsNotTheLoadsLatestAnswer(t *testing.T) {
	r := newIntakeRig(t)
	r.send("heater", `{"id":"x","command":"stop","preview":true}`)
	eventually(t, "an answer", func() bool { return len(r.conn.answersTo(t, "x")) == 1 })
	r.send("heater", `{"id":"x","command":"stop","preview":true}`) // answered again: its id was not recorded
	eventually(t, "two answers", func() bool { return len(r.conn.answersTo(t, "x")) == 2 })
	if st := r.in.State("heater"); st.HaveAnswer {
		t.Errorf("a preview is the load's latest answer: %+v", st)
	}
	r.send("heater", `{"id":"x","command":"stop"}`)
	eventually(t, "three answers", func() bool { return len(r.conn.answersTo(t, "x")) == 3 })
	if a := r.conn.answersTo(t, "x")[2]; !a.Accepted || a.Preview || len(a.Expected) != 0 {
		t.Errorf("the real command under the previewed id was answered %+v", a)
	}
	if st := r.in.State("heater"); !st.HaveAnswer || !strings.HasPrefix(st.AnswerFull, "Accepted") {
		t.Errorf("the real command is not the latest answer: %+v", st)
	}
	r.send("heater", `{"id":"x","command":"stop","preview":true}`) // the id is accepted now: ignored
	r.send("heater", `{"id":"y","command":"stop"}`)
	r.conn.answerTo(t, "y")
	if n := len(r.conn.answersTo(t, "x")); n != 3 {
		t.Errorf("%d answers to x, want the three", n)
	}
	if got := r.loop.held("heater"); len(got) != 1 {
		t.Errorf("%d requests held, want the one real stop", len(got))
	}
	// "preview": false is no preview, and a real refusal is the latest answer.
	r.send("car", `{"id":"z","command":"stop","preview":false}`)
	if a := r.conn.answerTo(t, "z"); a.Accepted {
		t.Errorf("a stop the policy forbids was accepted: %+v", a)
	}
	if st := r.in.State("car"); !st.HaveAnswer || !strings.HasPrefix(st.AnswerFull, "Refused") {
		t.Errorf("the real refusal is not the latest answer: %+v", st)
	}
}

// OBL-USABILITY-001.C3: the sentence and the expected detail say what each
// kind of outcome gives, and a refused preview is a real refusal.
func TestAPreviewSaysEachOutcomeInAPlainSentence(t *testing.T) {
	zone := time.FixedZone("local", 3600)
	at := func(h, m int) time.Time { return time.Date(2026, 6, 1, h, m, 0, 0, zone) }
	now := at(11, 0)
	for _, c := range []struct {
		name   string
		cmd    string
		canned loop.RequestPreview
		want   []string
	}{
		{"reached", `"command":"target","kwh":3`, loop.RequestPreview{Now: now, TargetWh: 3000, Reached: true},
			[]string{"Target of 3 kWh already reached."}},
		{"nothing can be delivered", `"command":"target","kwh":3`, loop.RequestPreview{Now: now, TargetWh: 3000, CannotDeliver: true},
			[]string{"Target of 3 kWh not expected. The load can deliver nothing."}},
		{"no deadline", `"command":"target","kwh":3`, loop.RequestPreview{Now: now, TargetWh: 3000, Expected: at(13, 0)},
			[]string{"3 kWh expected by 13:00."}},
		{"met, grid later", `"command":"target","kwh":8,"by":"2099-06-01T07:00:00+01:00"`, loop.RequestPreview{Now: now, TargetWh: 8000, Deadline: at(18, 0), Expected: at(16, 0), Met: true, GridFrom: at(12, 30)},
			[]string{"Will meet the 18:00 deadline. 8 kWh expected by 16:00. No grid needed now. Grid from 12:30 if still short."}},
		{"met, grid now", `"command":"target","kwh":8,"by":"2099-06-01T07:00:00+01:00"`, loop.RequestPreview{Now: now, TargetWh: 8000, Deadline: at(18, 0), Expected: at(16, 0), Met: true, NeedsGrid: true},
			[]string{"Will meet the 18:00 deadline. 8 kWh expected by 16:00. Needs grid import now."}},
		{"expected to miss, grid now", `"command":"target","kwh":8,"by":"2099-06-01T07:00:00+01:00"`, loop.RequestPreview{Now: now, TargetWh: 8000, Deadline: at(12, 0), Expected: at(16, 0), NeedsGrid: true},
			[]string{"Will miss the 12:00 deadline. 8 kWh expected by 16:00. Needs grid import now."}},
		{"expected to miss, grid later, another day", `"command":"target","kwh":40,"by":"2099-06-01T07:00:00+01:00"`, loop.RequestPreview{Now: now, TargetWh: 40000, Deadline: at(12, 0).Add(24 * time.Hour), Expected: at(19, 20).Add(24 * time.Hour), GridFrom: at(11, 0)},
			[]string{"Will miss the 12:00 deadline on Tue 2 Jun. 40 kWh expected by 19:20 on Tue 2 Jun. Grid import from 11:00 if still short."}},
		{"energy-bound forced run", `"command":"forced_run","power_w":2000,"energy_kwh":2`, loop.RequestPreview{Now: now, PowerW: 2000, EnergyWh: 2000},
			[]string{"Runs at 2 kW until 2 kWh is delivered."}},
		{"timed forced run", `"command":"forced_run","power_w":2000,"minutes":90`, loop.RequestPreview{Now: now, PowerW: 2000, Until: at(12, 30)},
			[]string{"Runs at 2 kW for 1 h 30 min, until 12:30."}},
		{"no change", `"command":"stop"`, loop.RequestPreview{Now: now, NoChange: true},
			[]string{"No change. The same stop is already in force."}},
	} {
		r := newIntakeRig(t)
		r.loop.canned = c.canned
		a := r.ask(t, "heater", c.cmd+`,"preview":true`)
		got := r.conn.answersTo(t, fmt.Sprint("c", r.asked))
		if len(got) != 1 || !got[0].Accepted || !got[0].Preview {
			t.Errorf("%s: answered %+v (%+v)", c.name, got, a)
			continue
		}
		// The whole sentence, and no rule of what a demand does after its
		// deadline: that is the detail's, not the person's choice.
		if want := strings.Join(c.want, " "); got[0].Words != want {
			t.Errorf("%s: sentence %q, want %q", c.name, got[0].Words, want)
		}
	}
	// A refused preview is a real refusal.
	r := newIntakeRig(t)
	a := r.ask(t, "car", `"command":"stop","preview":true`)
	b := r.ask(t, "car", `"command":"stop"`)
	if a.Accepted || joined(a.Reasons) != joined(b.Reasons) {
		t.Errorf("a refused preview answered %+v, the real refusal %+v", a, b)
	}
	if r.loop.previews != 0 {
		t.Errorf("a refused change was previewed")
	}
}

// REQ-HA-REQUEST-ANSWER-001.C3, OBL-USABILITY-001.C3: a preview, of a request
// and of a policy, is answered within the answer time of reaching the program
// as a real command is. Positive: handled at once. Boundary: handled exactly at
// the answer time is previewed and answered. Near-miss: a nanosecond later it
// is not previewed and is answered asking to send it again.
func TestAPreviewIsAnsweredWithinTheAnswerTime(t *testing.T) {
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
			r.send("heater", `{"id":"req","command":"forced_run","power_w":2000,"minutes":10,"preview":true}`)
			r.sendPolicy(`{"id":"pol","policy":{},"preview":true}`)
			r.clk.Advance(c.held)
			close(r.loop.gate)
			for _, id := range []string{"req", "pol"} {
				a := r.waitAnswers(t, id, 1)[0]
				if a.Accepted != c.accepted || a.Preview != c.accepted {
					t.Fatalf("held %v: %s answered %+v, want accepted=%v", c.held, id, a, c.accepted)
				}
				if !c.accepted && !strings.Contains(joined(a.Reasons), "Send it again") {
					t.Errorf("the late preview %s was answered %+v, want it to ask for a resend", id, a)
				}
			}
			r.mu.Lock()
			previewed := r.previewed
			r.mu.Unlock()
			if (previewed == 1) != c.accepted || (r.loop.previews == 1) != c.accepted {
				t.Errorf("held %v: policy previewed %d times, request %d, want previewed=%v", c.held, previewed, r.loop.previews, c.accepted)
			}
		})
	}
}

// OBL-USABILITY-001.C3, DEC-HA-CARD-AND-ANSWERED-COMMANDS: a malformed
// "preview" is a real refusal and is recorded as the load's latest answer; a
// valid preview that is refused is answered as a real refusal but, as a preview
// changes nothing, is not recorded as the latest answer.
func TestARefusedPreviewIsNotTheLatestAnswerButAMalformedOneIs(t *testing.T) {
	r := newIntakeRig(t)
	a := r.ask(t, "car", `"command":"stop","preview":true`)
	if a.Accepted {
		t.Fatalf("a stop the policy forbids was accepted: %+v", a)
	}
	if st := r.in.State("car"); st.HaveAnswer {
		t.Errorf("a refused preview is the load's latest answer: %+v", st)
	}
	b := r.ask(t, "car", `"command":"stop","preview":"yes"`)
	if b.Accepted || !strings.Contains(joined(b.Reasons), `"preview" must be true or false`) {
		t.Errorf("a malformed preview was answered %+v", b)
	}
	if st := r.in.State("car"); !st.HaveAnswer || !strings.HasPrefix(st.AnswerFull, "Refused") {
		t.Errorf("a malformed preview's refusal is not the latest answer: %+v", st)
	}
}

// OBL-USABILITY-001.C3: a command refused for its name still reports a
// malformed preview, so both are named in one answer. Positive: an unknown
// command with a malformed preview names both. Near-miss: an unknown command
// with a good preview names only the command, and a missing command with a
// malformed preview names the missing command and the preview.
func TestABogusCommandWithAMalformedPreviewNamesBothProblems(t *testing.T) {
	r := newIntakeRig(t)
	a := r.ask(t, "car", `"command":"bogus","preview":"yes"`)
	if got := joined(a.Reasons); a.Accepted || !strings.Contains(got, `"bogus" is not a command`) || !strings.Contains(got, `"preview" must be true or false`) {
		t.Errorf("an unknown command with a malformed preview was answered %+v, want both problems", a)
	}
	b := r.ask(t, "car", `"command":"bogus","preview":true`)
	if got := joined(b.Reasons); b.Accepted || !strings.Contains(got, `"bogus" is not a command`) || strings.Contains(got, `"preview"`) {
		t.Errorf("an unknown command with a good preview was answered %+v, want only the command named", b)
	}
	c := r.ask(t, "car", `"preview":1`)
	if got := joined(c.Reasons); c.Accepted || !strings.Contains(got, `"command" is missing`) || !strings.Contains(got, `"preview" must be true or false`) {
		t.Errorf("a missing command with a malformed preview was answered %+v, want both problems", c)
	}
}

// OBL-USABILITY-001.C3: a policy preview of an installation with no way to
// judge one is refused, saying so, and applies nothing; it is never answered as
// a plan with nothing to judge. Near-miss: the same change sent for real is
// still applied.
func TestAPolicyPreviewWithNoWayToJudgeItIsRefused(t *testing.T) {
	r := newPolicyRigWith(t, false)
	r.sendPolicy(`{"id":"np-1","policy":{},"preview":true}`)
	a := r.conn.answersTo(t, "np-1")
	eventually(t, "an answer", func() bool { a = r.conn.answersTo(t, "np-1"); return len(a) == 1 })
	if a[0].Accepted || a[0].Preview || !strings.Contains(joined(a[0].Reasons), "not available") || r.appliedN() != 0 {
		t.Errorf("a policy preview with no judge was answered %+v (applied %d), want a refusal", a[0], r.appliedN())
	}
	r.sendPolicy(`{"id":"np-2","policy":{}}`)
	if ans := r.conn.answerTo(t, "np-2"); !ans.Accepted || r.appliedN() != 1 {
		t.Errorf("the real change was answered %+v (applied %d), want accepted and applied", ans, r.appliedN())
	}
}
