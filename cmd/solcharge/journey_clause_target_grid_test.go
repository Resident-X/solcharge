package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// JRN-SESSION-TARGET-001.C5, DEF-LATEST-START: a target that will be met is
// previewed with whether meeting it needs grid import, and once accepted the
// load's Grid import needed entity, which the card's progress line reads, says
// the same within the configured answer time. Judged on the virtual clock one
// rig step apart, the target judged at the time it is previewed or sent, as
// the program counts the time to the latest start. Near-miss: one step before
// the latest start the preview reads met with no grid needed now and grid from
// the latest start, and a target accepted then reads OFF. Boundary: at the
// latest start the preview reads met and needing grid import now, and a target
// accepted then reads ON. Positive: a step past it, still met, the preview
// reads needing grid import now.
func TestTargetPreviewSaysWhenGridIsNeeded(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: slow, a whole run of the program
		// over a test broker in virtual time; it runs on demand for its area and
		// in full once a day against main.
		t.Skip("slow: a whole run of the program over a test broker in virtual time")
	}
	w := newPolicyWalk(t, filePolicy)
	writeTuning(t, w.r.path, "  deadline_margin: 20m\n  answer_time: 3s\n")
	margin := configuredDuration(t, w.r.path, "deadline_margin")
	answerTime := configuredDuration(t, w.r.path, "answer_time")
	var failures []string
	fail := func(f string, a ...any) { failures = append(failures, fmt.Sprintf(f, a...)) }
	w.run(func() {
		w.r.pubOn = true
		c := newCard(w)
		now := func() time.Time { return w.r.vclk.Now() }
		step := w.r.step
		const command = "solcharge/load/charger/command"
		target := func(by time.Time) string {
			return fmt.Sprintf(`"command":"target","kwh":1.38,"by":%q`, by.Format(time.RFC3339))
		}
		// The time as the preview writes it: the clock, with the day when it is
		// not today's.
		clock := func(t time.Time) string {
			s := t.Format("15:04")
			if y, m, d := t.Date(); y != now().In(t.Location()).Year() || m != now().In(t.Location()).Month() || d != now().In(t.Location()).Day() {
				s += t.Format(" on Mon 2 Jan")
			}
			return s
		}
		const noGrid, gridNow = " No grid needed now. Grid from %s if still short.", " Needs grid import now."
		// A fresh session, on too little surplus to start the charger, so
		// nothing is delivered while the previews are read and the latest start
		// stays where it is.
		w.solarOf(1000)
		w.r.cp.Plug(false)
		w.r.advance(time.Minute)
		w.r.cp.Plug(true)
		w.r.advance(time.Minute)

		// The time to target, as the preview gives it at this decision.
		first := c.previewOnly(command, target(now().Add(6*time.Hour)))
		expected, err := time.Parse(time.RFC3339, fmt.Sprint(first.Expected["expected_at"]))
		if err != nil || !first.Accepted {
			fail("a target was previewed as %+v", first)
			return
		}
		ttt := expected.Sub(now())
		// latestStart is the latest start a deadline gives, read from its
		// preview: the time grid is needed from.
		latestStart := func(by time.Time) time.Time {
			a := c.previewOnly(command, target(by))
			ls, err := time.Parse(time.RFC3339, fmt.Sprint(a.Expected["grid_from"]))
			if err != nil {
				fail("a deadline a while off was previewed with no grid_from: %+v", a)
			}
			return ls
		}

		// Previews only: a deadline whose latest start is ten steps on.
		by := now().Add(10*step + ttt + margin)
		ls := latestStart(by)
		if ls.Sub(now())%step != 0 || !ls.After(now()) {
			fail("the latest start %s is not on a decision ahead of %s, one step being %v", ls, now(), step)
			return
		}
		w.r.advance(ls.Sub(now()) - step)
		near := c.previewOnly(command, target(by))
		if want := "Will meet "; !near.Accepted || !strings.HasPrefix(near.Words, want) || !strings.HasSuffix(near.Words, fmt.Sprintf(noGrid, clock(ls))) ||
			near.Expected["outcome"] != "met" || near.Expected["grid_needed_now"] != false || near.Expected["grid_from"] != ls.Format(time.RFC3339) {
			fail("one step before the latest start %s, at %s, the target was previewed as %+v, want met with no grid needed now and grid from %s", ls, now(), near, clock(ls))
		}
		w.r.advance(step)
		edge := c.previewOnly(command, target(by))
		if !edge.Accepted || !strings.HasPrefix(edge.Words, "Will meet ") || !strings.HasSuffix(edge.Words, gridNow) ||
			edge.Expected["outcome"] != "met" || edge.Expected["grid_needed_now"] != true || edge.Expected["grid_from"] != nil {
			fail("at the latest start %s, at %s, the target was previewed as %+v, want met and needing grid import now", ls, now(), edge)
		}
		w.r.advance(step)
		past := c.previewOnly(command, target(by))
		if !past.Accepted || !strings.HasPrefix(past.Words, "Will meet ") || !strings.HasSuffix(past.Words, gridNow) || past.Expected["grid_needed_now"] != true {
			fail("a step past the latest start the target was previewed as %+v, want met and needing grid import now", past)
		}

		// Sent for real: a target accepted one step before its latest start
		// reads OFF, and one accepted at its latest start reads ON, each within
		// the answer time of being sent.
		const grid = "solcharge/load/charger/grid_import_needed"
		gridAfter := func(by time.Time, want string) {
			sent := now()
			if pv, a := c.ask("charger", target(by)); !pv.Accepted || !a.Accepted || pv.Expected["outcome"] != "met" {
				fail("the target by %s sent at %s: preview %+v, answer %+v", by, sent, pv, a)
			}
			c.caughtUp()
			got := c.view.get(grid)
			// Read at the instant the target is accepted, before any further
			// advance: an entity that switched a step late does not pass.
			if got != want || now().Sub(sent) > answerTime {
				fail("%v after the target by %s was sent at %s the load's grid import needed reads %q, want %s at that instant, within the answer time of %v", now().Sub(sent), by, sent, got, want, answerTime)
			}
		}
		by = now().Add(10*step + ttt + margin)
		ls = latestStart(by)
		w.r.advance(ls.Sub(now()) - step)
		gridAfter(by, "OFF")
		// A second target, replacing it, whose latest start is now.
		by = now().Add(ttt + margin)
		if pv := c.previewOnly(command, target(by)); pv.Expected["outcome"] != "met" || !strings.HasSuffix(pv.Words, gridNow) {
			fail("a target whose latest start is now was previewed as %+v, want met and needing grid import now", pv)
		}
		gridAfter(by, "ON")
	})
	for _, f := range failures {
		t.Error(f)
	}
}
