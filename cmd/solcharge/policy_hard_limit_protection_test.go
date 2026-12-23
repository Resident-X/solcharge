package main

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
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
	w.r.send("solcharge/load/"+name+"/command", []byte(fmt.Sprintf(`{"id":%q,"command":"forced_run","power_w":%v,"minutes":60}`, id, watts)))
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
	if inOwnProcess(t) {
		return
	}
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
	draws    []float64 // the heater's draw each reading reported, in watts
}

// heaterWalk is a run of the program in which the heater's protections are
// tightened on its installation entry, the heater first with ample surplus, in
// 500 ms steps of virtual time. each is called after every step with the
// virtual time since the heater was first commanded on (zero before it was); it
// returns true to end the walk.
func heaterWalk(t *testing.T, protections string, each func(w *policyWalk, l *heaterLog, since time.Duration) bool) (*policyWalk, *heaterLog) {
	t.Helper()
	return heaterWalkTuned(t, protections, "", each)
}

// heaterWalkTuned is [heaterWalk] with lines of the program's own tuning
// (DEF-DEVICE-PROTECTION: control holds are tuning, distinct from a
// protection) replacing those of the rig, for a walk that measures a
// protection with the program's own lag taken out of it.
func heaterWalkTuned(t *testing.T, protections, tuning string, each func(w *policyWalk, l *heaterLog, since time.Duration) bool) (*policyWalk, *heaterLog) {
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
	for _, line := range strings.Split(strings.TrimSpace(tuning), "\n") {
		if line == "" {
			continue
		}
		raw, err := os.ReadFile(w.r.path)
		if err != nil {
			t.Fatal(err)
		}
		key := line[:strings.Index(line, ":")+1]
		re := regexp.MustCompile(`(?m)^  ` + regexp.QuoteMeta(key) + `.*$`)
		switch text := string(raw); {
		case re.MatchString(text):
			raw = re.ReplaceAll(raw, []byte("  "+line))
		case strings.Contains(text, "\ntuning:\n"):
			raw = []byte(strings.Replace(text, "\ntuning:\n", "\ntuning:\n  "+line+"\n", 1))
		default:
			raw = []byte(text + "\ntuning:\n  " + line + "\n")
		}
		if err := os.WriteFile(w.r.path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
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
			if tok := c.Subscribe(topic, 1, func(_ mqtt.Client, m mqtt.Message) {
				if isPower {
					w, _ := strconv.ParseFloat(strings.TrimSpace(string(m.Payload())), 64)
					mu.Lock()
					l.readings = append(l.readings, r.vclk.Now())
					l.draws = append(l.draws, w)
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
		for i := 0; i < 4000; i++ {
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
func pairedDecisions(w *policyWalk, l *heaterLog) (surely, possibly, ticks []time.Time) {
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
	return surely, possibly, ticks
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

// permitted judges the change of command sends[i] against a protection that
// began at from and lasts hold, whatever the protection's kind: it is not made
// before the protection ends, and it is made at the first paired decision at or
// after the end (the permitted change is made at the configured protection
// time and not before, DEF-DEVICE-PROTECTION).
//
// permittedStart is the same for the start that follows a stop, which the
// program makes only on a reading of the heater's draw after the stop and on that
// reading's cadence, not at a decision: its own time to start a load, which
// is tuning (DEF-DEVICE-PROTECTION) and not a protection, is measured by a run
// with the protection out of the way (lag, the start's time after the stop took
// effect, see [heaterRun.startLag]) and the start is judged as not before the
// protection's end and no later than the first paired decision at or after the end
// and that lag, within a control step and a report period of the heater's
// readings, the precision the readings' cadence allows. The start is judged
// both ways against that lag: no earlier than the end plus the lag less the
// tolerance, no later than the first decision at or after the end plus the lag
// and the tolerance. A release earlier than about the tolerance (a report period
// and a control step) is not seen, because the device's own report cadence limits
// the start's phase: a recorded limit of the proof, not a production defect.
func (h heaterRun) permittedStart(t *testing.T, i int, from time.Time, hold, lag time.Duration) {
	t.Helper()
	end := from.Add(hold)
	lo, _ := h.stopWindow(end)
	if lo.IsZero() {
		t.Fatalf("no paired decision at or after the protection's end %v", hold)
	}
	var period time.Duration
	for j := 1; j < len(h.readings); j++ {
		period = max(period, h.readings[j].Sub(h.readings[j-1]))
	}
	const controlStep = 2500 * time.Millisecond
	at := h.sends[i].at
	if floor := end.Add(lag - period - controlStep); at.Before(floor) {
		t.Errorf("the start was made %v after the protection began, want it no earlier than %v after it (the protection's end %v and the program's own start time %v, less a report period %v and a control step)", at.Sub(from), floor.Sub(from), hold, lag, period)
	}
	if limit := lo.Add(lag + period + controlStep); at.After(limit) {
		t.Errorf("the start was made %v after the protection began, want it no later than %v after it (the first decision at or after the end and the program's own start time %v within a report period %v and a control step)", at.Sub(from), limit.Sub(from), lag, period)
	}
}

// startLag is the time the program takes of its own to start the load once
// the stop at sends[i] took effect, with no protection to hold it.
func (h heaterRun) startLag(i int) time.Duration {
	return h.sends[i+1].at.Sub(h.stopTookEffect(i))
}

func (h heaterRun) permitted(t *testing.T, i int, from time.Time, hold time.Duration) {
	t.Helper()
	end := from.Add(hold)
	lo, hi := h.stopWindow(end)
	if lo.IsZero() || hi.IsZero() {
		t.Fatalf("no paired decision at or after the protection's end %v", hold)
	}
	at := h.sends[i].at
	if at.Before(end) {
		t.Errorf("the change was made %v after the protection began, before it ended at %v", at.Sub(from), hold)
	}
	if at.Before(lo) || at.After(hi) {
		t.Errorf("the change was made %v after the protection began, want it at the first paired decision at or after its end at %v: %v after it (%v if a reading and the decision at one instant came in the other order)", at.Sub(from), hold, lo.Sub(from), hi.Sub(from))
	}
}

// planStep is one change of the owner's policy in a run of the heater: once
// the heater has been given n changes of command and after has passed since the
// last of them, the demand is dropped or given back.
type planStep struct {
	n     int
	after time.Duration
	drop  bool
}

// heaterRun is one run of the heater under a plan of policy changes and
// the protections tightened on it. sends are the changes of command it was
// passed, at the virtual instant each reached it; changes are the instants the
// plan's changes were accepted; surely and possibly are the instants the
// program was paired with a reading of the heater's draw ([pairedDecisions]).
type heaterRun struct {
	sends            []heaterSend
	changes          []time.Time
	surely, possibly []time.Time
	ticks            []time.Time
	readings         []time.Time
	draws            []float64
}

// stopTookEffect is the first decision at or after the first reading of the
// heater's draw at or under a watt after the stop it was passed at sends[i]:
// the protection counts a stop at the decision that sees it take effect
// (DEF-DEVICE-PROTECTION), not when it is commanded.
func (h heaterRun) stopTookEffect(i int) time.Time {
	for j, r := range h.readings {
		if r.Before(h.sends[i].at) || h.draws[j] > 1 {
			continue
		}
		for _, d := range h.ticks {
			if !d.Before(r) {
				return d
			}
		}
	}
	return time.Time{}
}

// runHeater runs the heater under the protections and the plan until it has
// been given end changes of command.
func runHeater(t *testing.T, protections string, plan []planStep, end int) heaterRun {
	t.Helper()
	return runHeaterTuned(t, protections, "", plan, end)
}

// runHeaterTuned is [runHeater] on the program's own tuning given (see
// [heaterWalkTuned]).
func runHeaterTuned(t *testing.T, protections, tuning string, plan []planStep, end int) heaterRun {
	t.Helper()
	const dropped = `{"demands":[{"name":"charge","load":"charger",` + allDays + `}],"priority":[{"load":"charger","demand":"charge"}]}`
	var h heaterRun
	w, l := heaterWalkTuned(t, protections, tuning, func(w *policyWalk, l *heaterLog, _ time.Duration) bool {
		n := len(l.sends)
		if n >= end {
			// Run on, for the decisions that follow the change to be seen.
			return w.r.vclk.Now().Sub(l.sends[n-1].at) >= 15*time.Second
		}
		if len(h.changes) < len(plan) {
			if s := plan[len(h.changes)]; s.n == n && n > 0 && w.r.vclk.Now().Sub(l.sends[n-1].at) >= s.after {
				doc := policyJSON(heaterFirst, "")
				if s.drop {
					doc = dropped
				}
				h.changes = append(h.changes, w.r.vclk.Now())
				if a := w.change(doc); !a.Accepted {
					t.Fatalf("the change was answered %+v", a)
				}
			}
		}
		return false
	})
	if len(l.sends) < end {
		t.Fatalf("the heater was given %d changes of command, want %d: %v %v", len(l.sends), end, l.sends, h.changes)
	}
	h.sends, h.readings, h.draws = l.sends, l.readings, l.draws
	h.surely, h.possibly, h.ticks = pairedDecisions(w, l)
	return h
}

// heaterRunOf is the run in which the heater's minimum on time is minOn and a
// policy that drops its demand is accepted dropAt after it started.
func heaterRunOf(t *testing.T, minOn, dropAt time.Duration) heaterRun {
	t.Helper()
	return runHeater(t, "      min_on: "+minOn.String()+"\n", []planStep{{1, dropAt, true}}, 2)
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
	if inOwnProcess(t) {
		return
	}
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
			h.permitted(t, 1, h.sends[0].at, c.minOn)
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
		if held.changes[0].Sub(held.sends[0].at) < minOn {
			t.Fatalf("the change was made at %v, inside the protection", held.changes[0].Sub(held.sends[0].at))
		}
		h, b := held.sends[1].at.Sub(held.changes[0]), bare.sends[1].at.Sub(bare.changes[0])
		if d := h - b; d < -controlStep || d > controlStep {
			t.Errorf("the heater was commanded off %v after the change, but %v after it with no protection to speak of: a protection that has ended held it", h, b)
		}
	})
}

// JRN-SET-POLICY-001.C3, OBL-SAFETY-001.C3, OBL-SAFETY-001.C6,
// DEF-DEVICE-PROTECTION: whichever protection the configuration declares for a
// load, the change it holds back is made at the first decision at or after the
// protection's end and at none before it. One judgement ([heaterRun.permitted])
// serves every kind: the minimum on time holds a stop, the minimum off time holds
// the start that follows a stop, and the limit on stops holds a second stop
// within its period; the protection counts from the stop's taking effect, the
// heater's draw seen to fall, not from the command
// ([heaterRun.stopTookEffect]). The protections are long enough, five minutes, to be what
// holds the change rather than the program's own hold on a start after a stop
// (the configured MinOffHold). Positive: the owner's change, accepted inside the
// protection, is held to its end. Boundary: the protection ends a control step
// under, a second under, at, a second after and a control step after a decision.
// The near-miss is the change made after the protection has ended
// (TestAPolicyChangeNeverLeadsACommandOutsideTheHeatersProtection).
func TestAPolicyChangeIsHeldToTheEndOfEveryKindOfProtection(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
	const five = 5 * time.Second
	// The program takes its own time to start a load once a hold on the start has
	// ended: the surplus has to have been sustained for the start time and
	// evidenced for the evidence time. Those are the program's own tuning,
	// distinct from a protection (DEF-DEVICE-PROTECTION), so the walk that
	// measures the minimum off time takes them to their smallest, and the start
	// is then made at the first paired decision at or after the end, judged as the
	// stop is.
	const quick = "start_time: 1s\nevidence_min: 1s\nevidence_full: 1s\nsmooth_window: 2s\nmin_off_hold: 1s\n"
	// The program's own time to start the heater, measured with no protection
	// to hold it: the same plan on a minimum off time of a second.
	var lag time.Duration
	t.Run("the program's own time to start the heater", func(t *testing.T) {
		bare := runHeaterTuned(t, "      min_on: 1s\n      min_off: 1s\n", quick, []planStep{{1, five, true}, {2, five, false}}, 3)
		lag = bare.startLag(1)
		t.Logf("the program's own start lag %v", lag)
	})
	for _, k := range []struct {
		kind        string
		protections func(hold time.Duration) string
		plan        func(hold time.Duration) []planStep
		end         int    // changes of command to run until; the last is the held one
		tuning      string // the program's own tuning the walk is run on
		start       bool   // the held change is a start, judged against the program's own start lag
	}{
		{"minimum off time", func(d time.Duration) string { return "      min_on: 1s\n      min_off: " + d.String() + "\n" },
			func(time.Duration) []planStep { return []planStep{{1, five, true}, {2, five, false}} }, 3, quick, true},
		{"limit on stops", func(d time.Duration) string {
			return "      min_on: 1s\n      max_stops: 1\n      stop_period: " + d.String() + "\n"
		}, func(time.Duration) []planStep { return []planStep{{1, five, true}, {2, five, false}, {3, five, true}} }, 4, "", false},
	} {
		for _, hold := range []struct {
			name string
			d    time.Duration
		}{
			{"a control step under", 297500 * time.Millisecond},
			{"a second under", 299 * time.Second},
			{"at the decision", 300 * time.Second},
			{"a second after", 301 * time.Second},
			{"a control step after", 302500 * time.Millisecond},
		} {
			t.Run(k.kind+" ending "+hold.name+" (boundary)", func(t *testing.T) {
				h := runHeaterTuned(t, k.protections(hold.d), k.tuning, k.plan(hold.d), k.end)
				if k.start {
					h.permittedStart(t, k.end-1, h.stopTookEffect(1), hold.d, lag)
					return
				}
				h.permitted(t, k.end-1, h.stopTookEffect(1), hold.d)
			})
		}
	}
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
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
	const dropped = `{"demands":[{"name":"charge","load":"charger",` + allDays + `}],"priority":[{"load":"charger","demand":"charge"}]}`
	// The walk steps the virtual clock 500 ms at a time and stamps a change of
	// command at the step it was seen in, so a gap measured here is within
	// 500 ms of the true one; the holds are 100 s and 300 s, far wider.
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

// JRN-SET-POLICY-001.C3, OBL-SAFETY-001.C3, OBL-SAFETY-001.C6,
// DEF-DEVICE-PROTECTION: a load whose power varies carries the protections too:
// the installation's own entry for the charger takes a minimum on time like the
// heater's (the configuration reads the protections of every load by the one
// rule, internal/config readProtections, and the charger's device type declares
// none of its own to loosen), and a policy change that drops its demand is held
// until the protection ends. Its stop is the command that takes it to no power,
// judged by a bracket: not before the end, and within three control steps (7.5 s)
// of it, the program's own time over a demand that has gone. Boundary: the protection
// ends a control step under, a second under, at, a second after and a control
// step after the change.
func TestAPolicyChangeNeverLeadsACommandOutsideTheChargersProtection(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		t.Skip("slow: a whole run of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
	// The charger's demand is moved to a day that is not the one the walk is on.
	const notToday = `{"demands":[{"name":"charge","load":"charger","days":["sat"],"from":"00:00","until":"00:00"},{"name":"hot","load":"heater",` + allDays + `}],"priority":[{"load":"charger","demand":"charge"},{"load":"heater","demand":"hot"}]}`
	const slack = 7500 * time.Millisecond
	for _, c := range []struct {
		name  string
		minOn time.Duration
	}{
		{"a control step under (boundary)", 57500 * time.Millisecond},
		{"a second under (boundary)", 59 * time.Second},
		{"at the change (boundary)", 60 * time.Second},
		{"a second after (boundary)", 61 * time.Second},
		{"a control step after (boundary)", 62500 * time.Millisecond},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newPolicyWalk(t, filePolicy)
			raw, err := os.ReadFile(w.r.path)
			if err != nil {
				t.Fatal(err)
			}
			const entry = "name: charger\n"
			if !strings.Contains(string(raw), entry) {
				t.Fatal("the charger's installation entry was not found")
			}
			if err := os.WriteFile(w.r.path, []byte(strings.Replace(string(raw), entry, entry+"    protections:\n      min_on: "+c.minOn.String()+"\n", 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			var started, stopped time.Time
			w.run(func() {
				w.r.pubOn = true
				w.solarOf(9000)
				sentAt := func() {
					started, stopped = time.Time{}, time.Time{}
					for _, e := range limitSends(w, "charger") {
						switch cw := e.p.Command().W; {
						case cw > 0 && started.IsZero():
							started = e.at
						case cw <= 0 && !started.IsZero() && stopped.IsZero():
							stopped = e.at
						}
					}
				}
				var changed bool
				for i := 0; i < 600 && stopped.IsZero(); i++ {
					w.r.advance(time.Second)
					sentAt()
					if !started.IsZero() && !changed && w.r.vclk.Now().Sub(started) >= 5*time.Second {
						changed = true
						if a := w.change(notToday); !a.Accepted {
							t.Fatalf("the change that drops the charger's demand was answered %+v", a)
						}
					}
				}
			})
			if started.IsZero() || stopped.IsZero() {
				t.Fatalf("the charger was started at %v and stopped at %v", started, stopped)
			}
			if got := stopped.Sub(started); got < c.minOn || got > c.minOn+slack {
				t.Errorf("the charger was commanded to stop %v after it started, want it after its minimum on time %v and within %v of it", got, c.minOn, slack)
			}
		})
	}
}
