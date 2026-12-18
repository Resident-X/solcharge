package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// The policy entry is proven through the whole program: the control mode on the
// release rig with the charger and the bridged profile heater, a real test
// broker, a virtual clock, and a simulated site whose solar the walk scripts.
// Every change is a message on the site's policy command topic; every reading
// is of the broker's topics, the loads' own draws or the state file.

const (
	policyTopic = "solcharge/site/policy/command"
	allDays     = `"days":["mon","tue","wed","thu","fri","sat","sun"],"from":"00:00","until":"00:00"`
)

// filePolicy is the standing policy the configuration file carries: a
// surplus-only demand for each load, the charger first.
const filePolicy = `
standing_policy:
  demands:
    - name: charge
      load: charger
      days: [mon, tue, wed, thu, fri, sat, sun]
      from: "00:00"
      until: "00:00"
    - name: hot
      load: heater
      days: [mon, tue, wed, thu, fri, sat, sun]
      from: "00:00"
      until: "00:00"
  priority:
    - {load: charger, demand: charge}
    - {load: heater, demand: hot}
`

// policyJSON is a policy document of the two surplus-only demands with the
// given priority list and extra top-level members.
func policyJSON(priority, extra string) string {
	return `{` + extra + `"demands":[{"name":"charge","load":"charger",` + allDays + `},{"name":"hot","load":"heater",` + allDays + `}],"priority":[` + priority + `]}`
}

const (
	chargerFirst = `{"load":"charger","demand":"charge"},{"load":"heater","demand":"hot"}`
	heaterFirst  = `{"load":"heater","demand":"hot"},{"load":"charger","demand":"charge"}`
)

// policyWalk is a run of the program a walk sends policy changes to.
type policyWalk struct {
	t       *testing.T
	r       *relRig
	answers *answerLog
	view    *view
	n       int
}

// newPolicyWalk is the two-load rig with the file's standing policy, the
// loads commissioned.
func newPolicyWalk(t *testing.T, file string) *policyWalk {
	t.Helper()
	r := twoLoads(t, nil, nil)
	b, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	// The rig's own import limit is lifted, as the unattended day lifts it.
	text := strings.Replace(string(b), "  import_limit_w: 500\n", "  import_limit_w: 0\n", 1)
	if err := os.WriteFile(r.path, []byte(text+file), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &policyWalk{t: t, r: r, answers: collectAnswers(t, r.b), view: watchBroker(t, r.b)}
	r.solar = func(time.Time) float64 { return 0 }
	if code, out := r.commission(); code != exitOK {
		t.Fatalf("the commissioning check did not pass: exit %d\n%s", code, out)
	}
	r.step = 2 * time.Second
	return w
}

// send publishes a command carrying id and the body, and waits for its answer.
func (w *policyWalk) send(id, body string) answerSeen {
	w.t.Helper()
	w.r.b.Publish(w.t, policyTopic, []byte(`{"id":"`+id+`",`+body+`}`), false)
	return w.wait(id)
}

// change sends a whole policy under a fresh id and waits for the answer.
func (w *policyWalk) change(doc string) answerSeen {
	w.t.Helper()
	w.n++
	return w.send(fmt.Sprintf("policy-%d", w.n), `"policy":`+doc)
}

func (w *policyWalk) wait(id string) answerSeen {
	w.t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if a, n := w.answers.to(id); n > 0 {
			w.r.settle()
			return a
		}
	}
	w.t.Fatalf("no answer to %s", id)
	return answerSeen{}
}

// run plays the script in a run of the program.
func (w *policyWalk) run(script func()) string {
	w.t.Helper()
	code, log, _ := w.r.control(script)
	if code != exitOK {
		w.t.Fatalf("the program exited %d:\n%s", code, log)
	}
	return log
}

// drawsOver are the charger's and the heater's draw at the end of a stretch of
// d, after it has settled.
func (w *policyWalk) drawsAfter(d time.Duration) (charger, heater float64) {
	w.r.advance(d)
	now := w.r.vclk.Now()
	return w.r.cp.DrawW(now), w.r.heaterDrawW(now)
}

func within(got, want, tol float64) bool { return got >= want-tol && got <= want+tol }

// JRN-SET-POLICY-001.C8, JRN-SET-POLICY-001.C1: a policy change that reorders
// the priority list governs the allocation from the next decision, without a
// restart. Positive: with the surplus covering one load, the load listed first
// takes it, and after the reorder the other does. Near-miss: with surplus for
// both, the reorder changes no command. The change is judged and answered on
// the answer topic.
func TestPolicyReorderReachesTheAllocator(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
	w := newPolicyWalk(t, filePolicy)
	var failures []string
	fail := func(f string, a ...any) { failures = append(failures, fmt.Sprintf(f, a...)) }
	w.run(func() {
		w.r.pubOn = true
		// 3500 W of solar less the house's 400 W covers the heater's 2000 W or
		// the charger, not both.
		w.r.solar = func(time.Time) float64 { return 3500 }
		c, h := w.drawsAfter(4 * time.Minute)
		if c < 2500 || h > 100 {
			fail("charger first: the charger draws %.0f W and the heater %.0f W, want the surplus on the charger", c, h)
		}
		a0 := w.change(policyJSON(heaterFirst, ""))
		t.Logf("answer %+v", a0)
		time.Sleep(500 * time.Millisecond)
		t.Logf("doc now %s", w.view.get("solcharge/site/policy")[:300])
		if !a0.Accepted {
			fail("a reorder was answered %+v", a0)
		}
		for k := 0; k < 8; k++ {
			c, h = w.drawsAfter(30 * time.Second)
			t.Logf("t+%d: charger %.0f heater %.0f", k, c, h)
		}
		t.Logf("doc %s", w.view.get("solcharge/site/policy"))
		if h < 1900 || c > 100 {
			fail("heater first: the charger draws %.0f W and the heater %.0f W, want the heater served first", c, h)
		}
		// Near-miss: with surplus for both the order changes no command.
		w.r.solar = func(time.Time) float64 { return 9000 }
		c, h = w.drawsAfter(4 * time.Minute)
		if h < 1900 || c < 3000 {
			fail("plenty: the charger draws %.0f W and the heater %.0f W, want both served", c, h)
		}
		if a := w.change(policyJSON(chargerFirst, "")); !a.Accepted {
			fail("a reorder was answered %+v", a)
		}
		c2, h2 := w.drawsAfter(2 * time.Minute)
		if !within(c2, c, 300) || !within(h2, h, 50) {
			fail("a reorder of two demands that never compete moved the draws from %.0f/%.0f W to %.0f/%.0f W", c, h, c2, h2)
		}
	})
	for _, f := range failures {
		t.Error(f)
	}
}
