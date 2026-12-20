package main

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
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

// heaterSend is a change of command the heater was given, at the virtual
// instant of the step in which it reached the device; a step ends where the
// program's decision ends and the rig is quiet.
type heaterSend struct {
	at time.Time
	on bool
}

// heaterLog is what a walk saw of the heater.
//
// readings are the virtual instants the heater's draw was reported to the
// program. A decision about a load acts on the surplus only once the load's draw
// has been measured at or after the newest site measurement
// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY), so the
// decisions that can stop the heater fall on its readings, on the heater's own
// report cadence, whose phase against the control step differs from run to run.
// Each reading is stamped by the virtual clock as it is delivered: after every
// move of the clock the walk waits until the watcher has been delivered all that
// the devices sent, so a reading is stamped with the time it was taken.
type heaterLog struct {
	sends    []heaterSend
	readings []time.Time
}

// heaterWalk is a run of the program in which the heater's protections are
// tightened on its installation entry, the heater first with ample surplus, in
// 500 ms steps of virtual time. each is called after every step with the
// virtual time since the heater was first commanded on (zero before it was); it
// returns true to end the walk.
func heaterWalk(t *testing.T, protections string, each func(w *policyWalk, l *heaterLog, since time.Duration) bool) (*policyWalk, *heaterLog) {
	t.Helper()
	w := newPolicyWalk(t, filePolicy)
	raw, err := os.ReadFile(w.r.path)
	if err != nil {
		t.Fatal(err)
	}
	const entry = "    base_topic: home/heater/\n"
	if !strings.Contains(string(raw), entry) {
		t.Fatal("the heater's installation entry was not found")
	}
	if err := os.WriteFile(w.r.path, []byte(strings.Replace(string(raw), entry, entry+"    protections:\n"+protections, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	var l heaterLog
	w.run(func() {
		r := w.r
		var mu sync.Mutex
		c := mqtt.NewClient(mqtt.NewClientOptions().AddBroker(r.b.URL).SetClientID("heater-readings").SetCleanSession(true))
		if tok := c.Connect(); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
			t.Fatal("the readings watcher cannot connect")
		}
		t.Cleanup(func() { c.Disconnect(100) })
		var delivered atomic.Int64
		for topic := range r.bridge.fromDevice {
			isPower := topic == "home/heater/power"
			if tok := c.Subscribe(topic, 1, func(_ mqtt.Client, _ mqtt.Message) {
				if isPower {
					mu.Lock()
					l.readings = append(l.readings, r.vclk.Now())
					mu.Unlock()
				}
				delivered.Add(1)
			}); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
				t.Fatalf("the readings watcher cannot subscribe to %s", topic)
			}
		}
		r.settle()
		sentBefore := r.bridge.sent.Load()
		advance := func(d time.Duration) {
			r.advance(d)
			for end := time.Now().Add(10 * time.Second); delivered.Load() < r.bridge.sent.Load()-sentBefore; {
				if time.Now().After(end) {
					t.Fatalf("the readings watcher was delivered %d of the %d device messages", delivered.Load(), r.bridge.sent.Load()-sentBefore)
				}
				time.Sleep(100 * time.Microsecond)
			}
		}
		w.r.pubOn = true
		if a := w.change(policyJSON(heaterFirst, "")); !a.Accepted {
			t.Fatalf("heater first: %+v", a)
		}
		w.solarOf(3000)
		w.r.step = 500 * time.Millisecond
		dev := w.r.bridge.fleet.Device("heater")
		seen := len(dev.Commands())
		for i := 0; i < 1500; i++ {
			advance(500 * time.Millisecond)
			cmds := dev.Commands()
			for _, c := range cmds[seen:] {
				if on := c == "ON"; len(l.sends) > 0 && l.sends[len(l.sends)-1].on != on || len(l.sends) == 0 && on {
					l.sends = append(l.sends, heaterSend{w.r.vclk.Now(), on})
				}
			}
			seen = len(cmds)
			var since time.Duration
			if len(l.sends) > 0 {
				since = w.r.vclk.Now().Sub(l.sends[0].at)
			}
			if each(w, &l, since) {
				return
			}
		}
	})
	return w, &l
}

// pairedDecisions are the instants the program decided on the loads' draws
// as measured: its decisions, every control step, at which the heater's draw had
// been reported at or after the newest site measurement, so the decision may
// raise or lower what the heater is given
// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY). A decision
// before that holds the heater as it is. Which of a decision and a reading
// that fall at one virtual instant came first is not fixed by the clock, so
// surely are those decisions with a reading strictly before them, and possibly
// those with one at the same instant, which is all.
func pairedDecisions(w *policyWalk, l *heaterLog) (surely, possibly []time.Time) {
	var ticks []time.Time
	var newest time.Time
	for _, e := range w.r.tap.events() {
		switch {
		case e.kind == "msg" && e.msg.Topic == "site/grid":
			newest = e.at
		case e.kind == "report" && (len(ticks) == 0 || e.at.After(ticks[len(ticks)-1])):
			ticks = append(ticks, e.at)
			var sure, maybe bool
			for _, r := range l.readings {
				if r.Before(newest) || r.After(e.at) {
					continue
				}
				maybe = true
				sure = sure || r.Before(e.at)
			}
			if sure {
				surely = append(surely, e.at)
			}
			if maybe {
				possibly = append(possibly, e.at)
			}
		}
	}
	return surely, possibly
}

// stopWindow is the first paired decision at or after from, the earliest and
// the latest it may be where a reading and a decision at one virtual instant
// came in either order; the heater is commanded off within it.
func (h heaterRun) stopWindow(from time.Time) (lo, hi time.Time) {
	first := func(ds []time.Time) time.Time {
		for _, d := range ds {
			if !d.Before(from) {
				return d
			}
		}
		return time.Time{}
	}
	return first(h.possibly), first(h.surely)
}

// heaterRun is one run of the heater under the demand that starts it: its
// minimum on time tightened, a policy that drops the demand accepted dropAt
// after it started. started and off are the virtual instants the heater was
// passed its start and its stop; decisions are the instants the program was
// paired with a reading of the heater's draw ([pairedDecisions]).
type heaterRun struct {
	started, changed, off time.Time
	surely, possibly      []time.Time
}

func heaterRunOf(t *testing.T, minOn, dropAt time.Duration) heaterRun {
	t.Helper()
	const dropped = `{"demands":[{"name":"charge","load":"charger",` + allDays + `}],"priority":[{"load":"charger","demand":"charge"}]}`
	var h heaterRun
	w, l := heaterWalk(t, "      min_on: "+minOn.String()+"\n", func(w *policyWalk, l *heaterLog, since time.Duration) bool {
		if len(l.sends) > 1 {
			h.off = l.sends[1].at
			return true
		}
		if since >= dropAt && h.changed.IsZero() {
			h.changed = w.r.vclk.Now()
			if a := w.change(dropped); !a.Accepted {
				t.Fatalf("the change that drops the demand was answered %+v", a)
			}
		}
		return false
	})
	if len(l.sends) < 2 {
		t.Fatalf("the heater was given %d changes of command, want its start and its stop", len(l.sends))
	}
	h.surely, h.possibly = pairedDecisions(w, l)
	h.started = l.sends[0].at
	return h
}

// JRN-SET-POLICY-001.C3, OBL-SAFETY-001.C3, OBL-SAFETY-001.C6,
// DEF-DEVICE-PROTECTION: no standing policy, once accepted, leads a command that
// breaks a protection of the load. The heater's minimum on time is tightened on
// its installation entry, it starts on its demand, and a policy that drops the
// demand is accepted five seconds after it: the heater stays commanded on until
// the protection ends and is commanded off at the first decision at or after
// it. Positive: the change is held to the protection's end. Near-miss: the same
// change after the protection has ended is followed as it is with no protection
// to speak of, the protection adding nothing. Boundary: a protection ending a
// control step under, a second under, at, a second after and a control step
// after a decision is never broken, and the stop is commanded at the first
// decision at or after its end, and at none before it.
func TestAPolicyChangeNeverLeadsACommandOutsideTheHeatersProtection(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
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
			lo, hi := h.stopWindow(end)
			if lo.IsZero() || hi.IsZero() {
				t.Fatalf("no paired decision at or after the protection's end %v", c.minOn)
			}
			if h.off.Before(end) {
				t.Errorf("the heater was commanded off %v after it started, before its protection ended at %v", h.off.Sub(h.started), c.minOn)
			}
			if h.off.Before(lo) || h.off.After(hi) {
				t.Errorf("the heater was commanded off %v after it started, want it at the first paired decision at or after its protection's end at %v: %v after it (%v if a reading and the decision at one instant came in the other order)", h.off.Sub(h.started), c.minOn, lo.Sub(h.started), hi.Sub(h.started))
			}
		})
	}
	// Near-miss: the same change made after the protection has ended is followed
	// as it is with no protection to speak of. The program takes its own time
	// over a demand that has gone before it stops the load, and the heater's
	// report phase differs by up to a control step from one run to the next, so
	// the two stops are the same within one control step of the change.
	const minOn, dropAt, controlStep = 60 * time.Second, 65 * time.Second, 2500 * time.Millisecond
	var bare heaterRun
	t.Run("the same change with no protection to speak of", func(t *testing.T) { bare = heaterRunOf(t, time.Second, dropAt) })
	t.Run("after the protection has ended (near-miss)", func(t *testing.T) {
		held := heaterRunOf(t, minOn, dropAt)
		if held.changed.Sub(held.started) < minOn {
			t.Fatalf("the change was made at %v, inside the protection", held.changed.Sub(held.started))
		}
		h, b := held.off.Sub(held.changed), bare.off.Sub(bare.changed)
		if d := h - b; d < -controlStep || d > controlStep {
			t.Errorf("the heater was commanded off %v after the change, but %v after it with no protection to speak of: a protection that has ended held it", h, b)
		}
	})
}

// JRN-SET-POLICY-001.C3, OBL-SAFETY-001.C3, OBL-SAFETY-001.C6,
// DEF-DEVICE-PROTECTION: a policy that would have the load switched on and off
// faster than its protection allows is never followed that fast. The heater's
// minimum on and off times are tightened and the owner's policy is changed
// every 35 seconds, the heater's demand dropped and given back in turn, for
// twenty minutes of virtual time: the heater is never passed a stop before its
// minimum on time has passed since its start, nor a start before its minimum off
// time has passed since its stop, and it does start and stop more than once so
// that the holds were the thing that kept it. The limit on stops is the same,
// the heater never stopped twice within the period.
func TestAPolicyThatFlapsNeverLeadsACommandOutsideTheHeatersProtection(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
	const dropped = `{"demands":[{"name":"charge","load":"charger",` + allDays + `}],"priority":[{"load":"charger","demand":"charge"}]}`
	const flip, total = 35 * time.Second, 20 * time.Minute
	flap := func(t *testing.T, protections string) []heaterSend {
		var next time.Duration
		var on = true
		_, l := heaterWalk(t, protections, func(w *policyWalk, _ *heaterLog, since time.Duration) bool {
			if since == 0 {
				return false
			}
			if since >= next {
				next += flip
				on = !on
				doc := dropped
				if on {
					doc = policyJSON(heaterFirst, "")
				}
				if a := w.change(doc); !a.Accepted {
					t.Fatalf("the change was answered %+v", a)
				}
			}
			return since >= total
		})
		return l.sends
	}
	t.Run("minimum on and off times", func(t *testing.T) {
		const minOn, minOff = 100 * time.Second, 100 * time.Second
		s := flap(t, "      min_on: "+minOn.String()+"\n      min_off: "+minOff.String()+"\n")
		var stops int
		for i := 1; i < len(s); i++ {
			gap := s[i].at.Sub(s[i-1].at)
			switch {
			case !s[i].on && gap < minOn:
				t.Errorf("the heater was passed a stop %v after its start, inside its minimum on time %v", gap, minOn)
			case s[i].on && gap < minOff:
				t.Errorf("the heater was passed a start %v after its stop, inside its minimum off time %v", gap, minOff)
			}
			if !s[i].on {
				stops++
			}
		}
		if stops < 2 || len(s) < 4 {
			t.Errorf("the heater was passed %d changes of command with %d stops; the policy flapped for %v and should have been followed at the protection's pace", len(s), stops, total)
		}
	})
	t.Run("limit on stops", func(t *testing.T) {
		const period = 300 * time.Second
		s := flap(t, "      max_stops: 1\n      stop_period: "+period.String()+"\n")
		var last time.Time
		var stops int
		for _, c := range s {
			if c.on {
				continue
			}
			stops++
			if !last.IsZero() && c.at.Sub(last) < period {
				t.Errorf("the heater was passed a second stop %v after the one before it, inside the period %v of its limit of one", c.at.Sub(last), period)
			}
			last = c.at
		}
		if stops < 2 {
			t.Errorf("the heater was stopped %d times; the policy flapped for %v and should have stopped it more than once, one period apart", stops, total)
		}
	})
}
