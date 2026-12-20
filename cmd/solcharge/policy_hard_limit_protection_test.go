package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// The standing policy's hard-limit and device-protection cases are proven
// through the whole program on the two-load rig: a policy change in as the
// owner sends it, the commands the load interface passes to the charger and
// the commands the heater is given out, in virtual time
// (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY).

// limitSends are the commands the load interface passed to the load, in order.
func limitSends(w *policyWalk, name string) []relEvent {
	var out []relEvent
	for _, e := range w.r.tap.events() {
		if e.kind == "send" && e.p.Load() == name {
			out = append(out, e)
		}
	}
	return out
}

// limitDoc is a policy of the two surplus-only demands whose one-off requests
// of the load are bounded at watts.
func limitDoc(name string, watts float64) string {
	other := "heater"
	if name == "heater" {
		other = "charger"
	}
	return policyJSON(chargerFirst, fmt.Sprintf(`"one_off_requests":[{"load":%q,"forced_runs_allowed":true,"forced_run_max_w":%v},{"load":%q,"forced_runs_allowed":true}],`, name, watts, other))
}

// forcedRunOf asks the load for a forced run at watts for an hour.
func (w *policyWalk) forcedRunOf(name, id string, watts float64) answerSeen {
	w.t.Helper()
	_, was := w.answers.to(id)
	w.r.b.Publish(w.t, "solcharge/load/"+name+"/command", []byte(fmt.Sprintf(`{"id":%q,"command":"forced_run","power_w":%v,"minutes":60}`, id, watts)), false)
	return w.wait(id, was)
}

func said(a answerSeen, part string) bool {
	return strings.Contains(strings.Join(a.Reasons, "|"), part)
}

// ceilingOf is the most the load may be commanded to, in watts, as the
// installation gives it.
func ceilingOf(t *testing.T, w *policyWalk, name string) float64 {
	t.Helper()
	var sink safeBuf
	inst, code := read(w.r.path, &sink, &sink)
	if inst == nil {
		t.Fatalf("the file is refused: %d\n%s", code, sink.String())
	}
	for i, l := range inst.Loads() {
		if l.Name == name {
			_, c := inst.PowerLimits(i)
			return c
		}
	}
	t.Fatalf("the file has no load %s", name)
	return 0
}

// JRN-SET-POLICY-001.C3, OBL-SAFETY-001.C3: a standing policy whose forced-run
// limit is at the hard limit of a load is accepted and the commands that follow
// a one-off request of the load are never above the hard limit; a limit one
// watt over is refused and the commands stay as before. For the load whose
// power varies the hard limit is the most it may be commanded to; for the load
// that is only on or off it is its on draw, so a limit one watt under it
// withdraws the forced run altogether and no command ever turns the load on.
// Positive: one watt over the hard limit is refused and no command follows.
// Near-miss: one watt under is accepted and the commands stay at or below it.
// Boundary: exactly at the hard limit is accepted and a request at it is
// followed within it.
func TestAPolicyAtTheHardLimitNeverLeadsACommandBeyondIt(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
	t.Run("variable-power load", func(t *testing.T) {
		w := newPolicyWalk(t, filePolicy)
		ceil := ceilingOf(t, w, "charger")
		w.run(func() {
			w.r.pubOn = true
			w.solarOf(0)
			sent := func() int { return len(limitSends(w, "charger")) }
			// maxSince is the highest level the load was commanded to since the
			// n-th command.
			maxSince := func(n int) float64 {
				var m float64
				for _, e := range limitSends(w, "charger")[n:] {
					m = max(m, e.p.Command().W)
				}
				return m
			}
			mark := sent()
			if a := w.change(limitDoc("charger", ceil+1)); a.Accepted || !said(a, "hard limit") {
				t.Errorf("a limit one watt over the hard limit of %g W was answered %+v", ceil, a)
			}
			if a := w.forcedRunOf("charger", "run-over", ceil); !a.Accepted {
				t.Errorf("with the previous policy kept, a forced run at the hard limit was answered %+v", a)
			}
			if c, _ := w.drawsAfter(3 * time.Minute); !within(c, ceil, 30) || maxSince(mark) > ceil {
				t.Errorf("after the refused change the charger draws %.0f W and was commanded up to %g W, want a run at the hard limit %g W and no more", c, maxSince(mark), ceil)
			}
			if a := w.press("charger", "forced_run", "OFF"); !a.Accepted {
				t.Errorf("the cancel was answered %+v", a)
			}
			w.drawsAfter(3 * time.Minute)

			// Near-miss: one watt under.
			mark = sent()
			if a := w.change(limitDoc("charger", ceil-1)); !a.Accepted {
				t.Errorf("a limit one watt under the hard limit was answered %+v", a)
			}
			if a := w.forcedRunOf("charger", "run-above", ceil); a.Accepted {
				t.Errorf("a forced run above the limit one watt under was answered %+v", a)
			}
			if a := w.forcedRunOf("charger", "run-under", ceil-1); !a.Accepted {
				t.Errorf("a forced run at the limit one watt under was answered %+v", a)
			}
			if c, _ := w.drawsAfter(3 * time.Minute); c <= 0 || maxSince(mark) > ceil || maxSince(mark) <= 0 {
				t.Errorf("under the limit of %g W the charger draws %.0f W and was commanded up to %g W, want a run no higher than the hard limit %g W", ceil-1, c, maxSince(mark), ceil)
			}
			if a := w.press("charger", "forced_run", "OFF"); !a.Accepted {
				t.Errorf("the cancel was answered %+v", a)
			}
			w.drawsAfter(3 * time.Minute)

			// Boundary: exactly at the hard limit.
			mark = sent()
			if a := w.change(limitDoc("charger", ceil)); !a.Accepted {
				t.Errorf("a limit at the hard limit was answered %+v", a)
			}
			if a := w.forcedRunOf("charger", "run-at", ceil); !a.Accepted {
				t.Errorf("a forced run at the hard limit was answered %+v", a)
			}
			c, _ := w.drawsAfter(3 * time.Minute)
			if got := maxSince(mark); !within(c, ceil, 30) || got > ceil || got < ceil-300 {
				t.Errorf("at the limit of %g W the charger draws %.0f W and was commanded up to %g W", ceil, c, got)
			}
		})
	})
	t.Run("on or off load", func(t *testing.T) {
		w := newPolicyWalk(t, filePolicy)
		ceil := ceilingOf(t, w, "heater")
		w.run(func() {
			w.r.pubOn = true
			w.solarOf(0)
			dev := w.r.bridge.fleet.Device("heater")
			ons := func() int {
				n := 0
				for _, c := range dev.Commands() {
					if c == "ON" {
						n++
					}
				}
				return n
			}
			base := ons()
			// Positive: one watt over is refused and nothing turns the heater on.
			if a := w.change(limitDoc("heater", ceil+1)); a.Accepted || !said(a, "hard limit") {
				t.Errorf("a limit one watt over the on draw of %g W was answered %+v", ceil, a)
			}
			if _, h := w.drawsAfter(2 * time.Minute); h > 100 || ons() != base {
				t.Errorf("after the refused change the heater draws %.0f W and was turned on %d times", h, ons()-base)
			}
			// Near-miss: one watt under the on draw is accepted, and the load
			// cannot be forced at all.
			if a := w.change(limitDoc("heater", ceil-1)); !a.Accepted {
				t.Errorf("a limit one watt under the on draw was answered %+v", a)
			}
			if a := w.forcedRunOf("heater", "run-above", ceil); a.Accepted {
				t.Errorf("a forced run at the on draw under a limit one watt below it was answered %+v", a)
			}
			if _, h := w.drawsAfter(2 * time.Minute); h > 100 || ons() != base {
				t.Errorf("under a limit below its on draw the heater draws %.0f W and was turned on %d times", h, ons()-base)
			}
			// Boundary: exactly the on draw.
			if a := w.change(limitDoc("heater", ceil)); !a.Accepted {
				t.Errorf("a limit at the on draw was answered %+v", a)
			}
			if a := w.forcedRunOf("heater", "run-at", ceil); !a.Accepted {
				t.Errorf("a forced run at the on draw was answered %+v", a)
			}
			if _, h := w.drawsAfter(2 * time.Minute); !within(h, ceil, 30) || ons() == base {
				t.Errorf("at the limit of %g W the heater draws %.0f W after %d on commands", ceil, h, ons()-base)
			}
		})
	})
}

// heaterRun is one run of the heater under the demand that starts it: its
// minimum on time tightened on its installation entry, a policy that drops the
// demand accepted dropAt after it started, in 500 ms steps of virtual time.
type heaterRun struct {
	started, changed, off time.Time
	decisions             []time.Time // those that commanded it on, from its start
}

func heaterRunOf(t *testing.T, minOn, dropAt time.Duration) heaterRun {
	t.Helper()
	const dropped = `{"demands":[{"name":"charge","load":"charger",` + allDays + `}],"priority":[{"load":"charger","demand":"charge"}]}`
	w := newPolicyWalk(t, filePolicy)
	raw, err := os.ReadFile(w.r.path)
	if err != nil {
		t.Fatal(err)
	}
	const entry = "    base_topic: home/heater/\n"
	if !strings.Contains(string(raw), entry) {
		t.Fatal("the heater's installation entry was not found")
	}
	if err := os.WriteFile(w.r.path, []byte(strings.Replace(string(raw), entry, entry+"    protections:\n      min_on: "+minOn.String()+"\n", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	var h heaterRun
	w.run(func() {
		w.r.pubOn = true
		if a := w.change(policyJSON(heaterFirst, "")); !a.Accepted {
			t.Fatalf("heater first: %+v", a)
		}
		w.solarOf(3000)
		w.r.step = 500 * time.Millisecond
		dev := w.r.bridge.fleet.Device("heater")
		n := len(dev.Commands())
		for i := 0; i < 1200 && h.off.IsZero(); i++ {
			w.r.advance(500 * time.Millisecond)
			cmds := dev.Commands()
			if len(cmds) == n {
				continue
			}
			now, last := w.r.vclk.Now(), cmds[len(cmds)-1]
			n = len(cmds)
			switch {
			case last == "ON" && h.started.IsZero():
				h.started = now
			case last == "OFF" && !h.started.IsZero():
				h.off = now
			}
			if !h.started.IsZero() && h.off.IsZero() {
				h.decisions = append(h.decisions, now)
			}
			if !h.started.IsZero() && h.changed.IsZero() && now.Sub(h.started) >= dropAt {
				h.changed = now
				if a := w.change(dropped); !a.Accepted {
					t.Fatalf("the change that drops the demand was answered %+v", a)
				}
				n = len(dev.Commands())
			}
		}
	})
	if h.started.IsZero() || h.off.IsZero() {
		t.Fatalf("the heater started at %v and was commanded off at %v", h.started, h.off)
	}
	return h
}

// JRN-SET-POLICY-001.C3, OBL-SAFETY-001.C3, OBL-SAFETY-001.C6,
// DEF-DEVICE-PROTECTION: no standing policy, once accepted, leads a command that
// breaks a protection of the load. The heater's minimum on time is tightened on
// its installation entry, it starts on its demand, and a policy that drops the
// demand is accepted five seconds after it: the heater stays commanded on until
// the protection ends and is commanded off at the first decision at or after
// it, the program deciding every 2.5 s of virtual time. Positive: the change is
// held to the protection's end. Near-miss: the same change after the protection
// has ended is followed as it is with no protection to speak of, the
// protection adding nothing. Boundary: a protection ending a control step
// under, a second under, at, a second after and a control step after a decision
// is never broken and is followed within one decision of its end.
func TestAPolicyChangeNeverLeadsACommandOutsideTheHeatersProtection(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
	// The heater reports on its own cadence, so a stop that rests on its
	// measurement is judged at the decision that follows the report: within 10 s.
	const step = 10 * time.Second
	for _, c := range []struct {
		name  string
		minOn time.Duration
	}{
		{"a control step under (boundary)", 57500 * time.Millisecond},
		{"a second under (boundary)", 59 * time.Second},
		{"at the decision (boundary)", 60 * time.Second},
		{"a second after (boundary)", 61 * time.Second},
		{"a control step after (boundary)", 62500 * time.Millisecond},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := heaterRunOf(t, c.minOn, 5*time.Second)
			end := h.started.Add(c.minOn)
			if h.off.Before(end) {
				t.Errorf("the heater was commanded off at %v, before its protection ended at %v", h.off.Sub(h.started), c.minOn)
			}
			if h.off.Sub(end) > step {
				t.Errorf("the heater was commanded off at %v, more than one report cadence after its protection ended at %v", h.off.Sub(h.started), c.minOn)
			}
		})
	}
	const minOn, dropAt = 60 * time.Second, 65 * time.Second
	var bare heaterRun
	t.Run("the same change with no protection to speak of", func(t *testing.T) { bare = heaterRunOf(t, time.Second, dropAt) })
	t.Run("after the protection has ended (near-miss)", func(t *testing.T) {
		held := heaterRunOf(t, minOn, dropAt)
		if held.changed.Sub(held.started) < minOn {
			t.Fatalf("the change was made at %v, inside the protection", held.changed.Sub(held.started))
		}
		if h, b := held.off.Sub(held.started), bare.off.Sub(bare.started); h != b {
			t.Errorf("the heater was commanded off at %v, but at %v with no protection to speak of: a protection that has ended held it", h, b)
		}
	})
}
