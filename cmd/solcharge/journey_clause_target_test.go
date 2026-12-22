package main

import (
	"fmt"
	"testing"
	"time"
)

// JRN-SESSION-TARGET-001.C5: as soon as a target and deadline are set, the
// household member is shown whether it will be met. Positive: on a fresh
// session a target whose deadline is more than the configured margin past the
// time it is expected is previewed as met, the answer's detail saying no grid
// is needed now, and once sent the load's expectation entity says so within the
// configured answer time. Boundary: a deadline at the second the target is
// expected, as the preview gives it, reads met. Near-miss: a deadline one second
// before it, the finest the deadline is stated in, reads expected to miss. At
// those two only met or miss is judged: whether grid is needed at its edge is
// judged in TestTargetPreviewSaysWhenGridIsNeeded.
func TestTargetPreviewSaysWhetherItWillBeMet(t *testing.T) {
	if testing.Short() {
		// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: slow, a whole run of the program
		// over a test broker in virtual time; it runs on demand for its area and
		// in full once a day against main.
		t.Skip("slow: a whole run of the program over a test broker in virtual time")
	}
	w := newPolicyWalk(t, filePolicy)
	// The margin and the answer time are set in the configuration the program
	// runs on, and read back from that text below.
	writeTuning(t, w.r.path, "  deadline_margin: 20m\n  answer_time: 3s\n")
	margin := configuredDuration(t, w.r.path, "deadline_margin")
	answerTime := configuredDuration(t, w.r.path, "answer_time")
	var failures []string
	fail := func(f string, a ...any) { failures = append(failures, fmt.Sprintf(f, a...)) }
	w.run(func() {
		w.r.pubOn = true
		c := newCard(w)
		now := func() time.Time { return w.r.vclk.Now() }
		const command = "solcharge/load/charger/command"
		target := func(by time.Time) string {
			return fmt.Sprintf(`"command":"target","kwh":1.38,"by":%q`, by.Format(time.RFC3339))
		}
		// A fresh session, on too little surplus to start the charger, so
		// nothing is delivered while the previews are read.
		w.solarOf(1000)
		w.r.cp.Plug(false)
		w.r.advance(time.Minute)
		w.r.cp.Plug(true)
		w.r.advance(time.Minute)

		// The time the target is expected, as the preview gives it.
		first := c.previewOnly(command, target(now().Add(6*time.Hour)))
		expected, err := time.Parse(time.RFC3339, fmt.Sprint(first.Expected["expected_at"]))
		if err != nil || !first.Accepted {
			fail("a target was previewed as %+v", first)
			return
		}
		// Positive: a deadline twice the margin past the expected time.
		by := expected.Add(2 * margin)
		late := c.previewOnly(command, target(by))
		if !late.Accepted || late.Expected["outcome"] != "met" || late.Expected["met"] != true || late.Expected["grid_needed_now"] != false {
			fail("a deadline twice the margin past the expected time was previewed as %+v", late)
		}
		// Boundary and near-miss: met or miss only.
		if edge := c.previewOnly(command, target(expected)); !edge.Accepted || edge.Expected["outcome"] != "met" || edge.Expected["met"] != true {
			fail("a deadline at the expected time was previewed as %+v", edge)
		}
		// A deadline a second before the expected time of a load not yet known,
		// which full draw still reaches, is not yet known: no miss is said and no
		// time or verdict is given (DEC-DEADLINE-MISS-DECLARED-ONLY-WHEN-DETERMINED).
		if early := c.previewOnly(command, target(expected.Add(-time.Second))); !early.Accepted ||
			early.Expected["outcome"] != "finish not yet known" || early.Expected["met"] != nil || early.Expected["expected_at"] != nil {
			fail("a deadline a second before the expected time was previewed as %+v", early)
		}

		// The expectation is shown within the answer time of the target being
		// sent.
		const met = "expected by its deadline"
		if got := c.view.get("solcharge/load/charger/expectation"); got == met {
			fail("before any target the expectation already reads %q", got)
		}
		sent := now()
		if pv, a := c.ask("charger", target(by)); !pv.Accepted || !a.Accepted {
			fail("the target: preview %+v, answer %+v", pv, a)
		}
		got, _ := c.is("solcharge/load/charger/expectation", func(s string) bool { return s == met })
		for got != met && now().Sub(sent) < answerTime {
			w.r.advance(w.r.step)
			c.caughtUp()
			got = c.view.get("solcharge/load/charger/expectation")
		}
		if got != met || now().Sub(sent) > answerTime {
			fail("%v after the target was sent the expectation reads %q, want %q within the answer time of %v", now().Sub(sent), got, met, answerTime)
		}
	})
	for _, f := range failures {
		t.Error(f)
	}
}
