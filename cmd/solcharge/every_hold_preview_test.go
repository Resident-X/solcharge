package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// DEC-PREVIEW-START-PROMISE-FROM-EVERY-HOLD, OBL-USABILITY-001.C3: a load the
// peak cap leaves no room for, whose minimum off time is still running, is
// promised no start on returning room: every preview gives the time it is not
// started before, naming the protection ahead of the cap
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME). With the time passed
// (near-miss) they promise the start when room returns.
func TestPreviewsOfNoRoomKeepAProtectionTime(t *testing.T) {
	for _, c := range []struct {
		name, minOff string
		held         bool
	}{{"inside the time", "min_off: 1h", true}, {"with no time left", "min_off: 1s", false}} {
		t.Run(c.name, func(t *testing.T) {
			l := heldWalkOf(t, []string{"min_off: 1s", c.minOff}, []string{"\ntuning:\n", "\ntuning:\n  session_absence: 2h\n"})
			l.limit = peakCap
			l.run(func() {
				l.start()
				l.done("heater", kindsRun)
				l.drawsAfter(2 * time.Minute)
				l.done("heater", `"command":"withdraw","request":"forced_run"`)
				l.drawsAfter(time.Minute)
				l.room(floorW - 1)
				l.drawsAfter(time.Minute)
				const none = "Does not run now. The policy's peak-import cap leaves no room for it. "
				says := func(what, words string) {
					t.Helper()
					want := none + "It starts "
					if c.held {
						want = "Does not run now. " + offTimeWords + " It is not started before "
					}
					if !strings.HasPrefix(words, want) {
						t.Errorf("%s previews %q, want %q", what, words, want)
					}
				}
				capped := policyJSON(chargerFirst, fmt.Sprintf(`"peak_import_cap_w":%g,`, importCapW))
				says("the policy change", l.rows(capped)["hot"])
				if a := l.change(capped); !a.Accepted {
					t.Fatalf("the change was answered %+v", a)
				}
				l.drawsAfter(time.Minute)
				says("the target", l.previewOf("heater", `"command":"target","kwh":1`).Words)
				says("the forced run", l.previewOf("heater", kindsShort).Words)
			})
		})
	}
}

// DEC-PREVIEW-START-PROMISE-FROM-EVERY-HOLD, OBL-USABILITY-001.C3,
// REQ-SELF-STOPPED-LOAD-001.C3: with a restart wait and a minimum off time
// both running, the previews give the later of the two, whichever it is. Under a
// peak cap with no room all three name the protection ahead of the self-stop and
// the cap (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
func TestPreviewsGiveTheLaterOfARestartAndAProtectionTime(t *testing.T) {
	for _, c := range []struct {
		name, minOff, interval string
		off                    time.Duration
		restartLater, capped   bool
	}{
		{"restart interval longer", "min_off: 5m", "45m", 5 * time.Minute, true, false},
		{"restart interval shorter", "min_off: 20m", "5m", 20 * time.Minute, false, false},
		{"restart interval longer, capped", "min_off: 5m", "45m", 5 * time.Minute, true, true},
		{"restart interval shorter, capped", "min_off: 20m", "5m", 20 * time.Minute, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := heldWalkOf(t, []string{"min_off: 1s", c.minOff},
				[]string{"\ntuning:\n", "\ntuning:\n  retry_count: 3\n  retry_interval: " + c.interval + "\n"})
			l.run(func() {
				l.start()
				l.done("heater", kindsRun)
				l.drawsAfter(2 * time.Minute)
				stop := func() {
					l.heater().ChangeByItself(false)
					l.heater().Report()
				}
				// Two stops: in this walk the first is not reported as the load
				// stopping by itself, so only the second starts the count.
				for range 2 {
					stop()
					l.drawsAfter(c.off + time.Minute)
					if _, h := l.drawsAfter(time.Second); h != 2000 {
						t.Fatalf("after a stop the heater draws %.0f W", h)
					}
				}
				stop()
				l.drawsAfter(time.Minute)
				if c.capped {
					l.limit = peakCap
					l.room(floorW - 1)
					capped := policyJSON(chargerFirst, fmt.Sprintf(`"peak_import_cap_w":%g,`, importCapW))
					if a := l.change(capped); !a.Accepted {
						t.Fatalf("the change was answered %+v", a)
					}
					l.drawsAfter(10 * time.Second)
				}
				// The load's reason gives the protection's end first, and the
				// restart's once that has passed.
				offEnds := l.timeInReason("heater")
				target := l.previewOf("heater", `"command":"target","kwh":1`).Words
				forced := l.previewOf("heater", kindsShort).Words
				var cap string
				if c.capped {
					cap = fmt.Sprintf(`"peak_import_cap_w":%g,`, importCapW)
				}
				row := l.rows(policyJSON(chargerFirst, cap))["hot"]
				want := offEnds
				if c.restartLater {
					l.drawsAfter(offEnds.Add(15 * time.Second).Sub(l.r.vclk.Now()))
					if want = l.timeInReason("heater"); !want.After(offEnds) {
						t.Fatalf("the restart time %v is not after %v", want, offEnds)
					}
				}
				for what, words := range map[string]string{"the target": target, "the forced run": forced, "the policy change": row} {
					if !strings.Contains(words, "no earlier than "+minuteFrom(want)) {
						t.Errorf("%s previews %q, want the time %s", what, words, minuteFrom(want))
					}
					if named := "Does not run now. " + offTimeWords; c.capped && !strings.HasPrefix(words, named) {
						t.Errorf("%s previews %q, want %q", what, words, named)
					}
				}
			})
		})
	}
}
