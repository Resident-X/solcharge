package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// OBL-USABILITY-001.C3: a preview promises a start once something returns only
// where nothing else it knows of would still hold the load then. Each returning
// condition (a fault, unavailability, a loss, a stale measurement) is met with
// each hold that lasts beyond it: the previews say what lasts and promise no
// start. With no lasting hold, or one that has ended (near-miss), they promise
// the start as before.
func TestPreviewsPromiseNoStartThatALastingHoldWouldStop(t *testing.T) {
	spentTuning := []string{"\ntuning:\n", "\ntuning:\n  retry_count: 1\n  retry_interval: 1m\n  session_absence: 2h\n"}
	longer := []string{"\ntuning:\n", "\ntuning:\n  session_absence: 2h\n"}
	for _, c := range []struct {
		name            string
		profile, tuning []string
		uncommissioned  bool
		// arrange brings the lasting hold about.
		arrange func(l *limited)
		// lasts is what the previews say of it, empty for none.
		lasts string
		// onlyRows: a new request would end the hold, so only the policy
		// preview is held by it.
		onlyRows bool
		// ends lets the lasting hold pass, after which the start is promised.
		ends func(l *limited)
	}{
		{name: "nothing lasting", tuning: longer},
		{
			name: "a household stop", tuning: longer, onlyRows: true, lasts: stoppedByHouse + " It holds ",
			arrange: func(l *limited) { l.done("heater", `"command":"stop"`) },
			ends:    func(l *limited) { l.done("heater", `"command":"withdraw","request":"stop"`) },
		},
		{name: "no commissioning pass", tuning: longer, uncommissioned: true, lasts: noPassWords},
		{
			name: "restarts spent", tuning: spentTuning, lasts: "It is not restarted again.",
			arrange: func(l *limited) {
				l.done("heater", kindsRun)
				l.drawsAfter(2 * time.Minute)
				for range 2 {
					l.heater().ChangeByItself(false)
					l.heater().Report()
					l.drawsAfter(3 * time.Minute)
				}
				l.done("heater", `"command":"withdraw","request":"forced_run"`)
				l.drawsAfter(time.Minute)
			},
		},
		{
			name: "a protection time", profile: []string{"min_off: 1s", "min_off: 1h"}, tuning: longer, lasts: "It is not started before ",
			arrange: func(l *limited) {
				l.done("heater", kindsRun)
				l.drawsAfter(2 * time.Minute)
				l.done("heater", `"command":"withdraw","request":"forced_run"`)
				l.drawsAfter(time.Minute)
			},
			ends: func(l *limited) { l.drawsAfter(time.Hour) },
		},
	} {
		// One walk for each pair, and one for the lasting hold having ended.
		for n, returns := range []string{"the fault clears", "the load is available", "the measurement is current again", "the load reports again", "ended"} {
			if returns == "ended" && c.ends == nil {
				continue
			}
			t.Run(c.name+", until "+returns, func(t *testing.T) {
				l := heldWalkOf(t, c.profile, c.tuning)
				if c.uncommissioned {
					if err := os.Remove(filepath.Join(l.r.dir, "state.json")); err != nil {
						t.Fatal(err)
					}
				}
				fresh := l.gridFreshness()
				report := func() {
					l.heater().Report()
					l.r.settle()
				}
				set := []func(){
					func() { l.heater().SetFault(true); report() },
					func() { l.heater().SetUnavailable(true); report() },
					func() { l.siteSilentFor(fresh) },
					func() { l.heater().Silence(true); l.drawsAfter(10 * time.Minute) },
				}
				previews := func() map[string]string {
					out := map[string]string{"the policy change": l.rows(policyJSON(chargerFirst, ""))["hot"]}
					if !c.onlyRows {
						out["the target"] = l.previewOf("heater", `"command":"target","kwh":1`).Words
						out["the forced run"] = l.previewOf("heater", kindsShort).Words
					}
					return out
				}
				promises := func(words string) bool {
					for _, p := range []string{"It starts ", "It goes up ", "It is restarted no earlier"} {
						if strings.Contains(words, p) {
							return true
						}
					}
					return false
				}
				l.run(func() {
					l.start()
					l.drawsAfter(time.Minute)
					if c.arrange != nil {
						c.arrange(l)
					}
					if returns == "ended" {
						c.ends(l)
						set[0]()
						for what, words := range previews() {
							if !strings.Contains(words, "It starts once the fault clears") || strings.Contains(words, c.lasts) {
								t.Errorf("%s once the hold ended previews %q", what, words)
							}
						}
						return
					}
					set[n]()
					for what, words := range previews() {
						switch {
						case c.lasts == "":
							if !strings.Contains(words, "It starts once "+returns) {
								t.Errorf("%s previews %q, want the start once %s", what, words, returns)
							}
						case !strings.Contains(words, c.lasts) || promises(words):
							t.Errorf("%s previews %q, want %q and no start promised", what, words, c.lasts)
						}
					}
				})
			})
		}
	}
}
