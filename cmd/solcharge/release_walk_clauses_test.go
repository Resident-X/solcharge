package main

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The release walk's journeys that need a site of their own for a clause's
// near-miss or boundary: each is a lane run beside the journeys, so the walk's
// wall time stays that of its longest journey (see TestReleaseWalkJourneys...).

// num is the latest number the observer saw on a topic.
func (w *rwSite) num(topic string) (float64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(w.val(topic)), 64)
	return f, err == nil
}

// refusedRun runs the released program's control mode on a file validate
// refuses, with the simulated devices up as they are when it runs: it exits
// refused, naming each problem, and neither device is ever commanded nor
// does the system come online.
func (w *rwSite) refusedRun(path string, named ...string) {
	w.t.Helper()
	w.bridge.on.Store(true)
	w.bridge.fleet.Connect()
	for _, n := range w.bridge.fleet.Names() {
		w.bridge.fleet.Device(n).Report()
	}
	w.dial.Store(true)
	w.pubOn.Store(true)
	p := startProc(w.t, w.rel.bin, "run", path)
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		w.t.Fatalf("the program kept running on a configuration that is refused\n%s", p.log())
	}
	out := p.out.String()
	if p.code != exitRefused {
		w.t.Fatalf("the program exited %d on a refused configuration, not %d\n%s", p.code, exitRefused, out)
	}
	for _, n := range named {
		if !strings.Contains(out, n) {
			w.t.Fatalf("the refusal does not name %s:\n%s", n, out)
		}
	}
	w.holds("neither device is commanded and the system is not online", 5*time.Second, func() bool {
		return len(w.cp.Calls()) == 0 && len(w.bridge.fleet.Device("heater").Commands()) == 0 && !w.cp.Connected() && w.val("solcharge/status") != "online"
	})
	w.dial.Store(false)
	w.pubOn.Store(false)
	w.bridge.on.Store(false)
}

// walkAvoidMidnight waits out UTC midnight when a stretch of the walk's day
// would cross it, so that its windows, written as times of day, do not wrap.
func walkAvoidMidnight(span time.Duration) {
	now := time.Now().UTC()
	if next := now.Truncate(24 * time.Hour).Add(24 * time.Hour); now.Add(span).After(next) {
		time.Sleep(time.Until(next) + time.Second)
	}
}

// ---- JRN-CONFIGURE-SITE-001: the check reports a load that does not respond as declared

// JRN-CONFIGURE-SITE-001.C2 (the failing side, and its boundary): the check,
// asked of a charger that follows a command more slowly than the response time
// its entry states, reports the difference and fails, though the charger is
// inside its device type's declared time; asked of the same charger slowed to
// just inside the stated time, it passes. The same holds of the resolution the
// entry states in place of the type's, and the check of one load is repeated
// without disturbing the other.
func walkCommissionFails(t *testing.T, rel walkedRelease, _ *walkSeed) {
	// The two sides are on a site of their own each, side by side, so the lane
	// is as long as the longer.
	var wg sync.WaitGroup
	for _, side := range []struct {
		name string
		walk func(*testing.T, walkedRelease)
	}{{"response-time", walkCommissionResponse}, {"resolution", walkCommissionResolution}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			t.Run(side.name, func(t *testing.T) { side.walk(t, rel) })
		}()
	}
	wg.Wait()
}

func walkCommissionResponse(t *testing.T, rel walkedRelease) {
	w := newWalkSite(t, rel, "")
	w.startControl()
	check := func() (int, string) { return runCmd(t, rel.bin, "commission", w.cfg, "charger") }
	// The entry states 5 s and the charger type declares 10 s: 7 s is past the
	// stated time and inside the type's.
	w.cp.SetSlowResponse(7 * time.Second)
	code, out := check()
	if code != exitRefused || !strings.Contains(out, "load charger: commissioning check FAILED") || !strings.Contains(out, "did not follow") {
		t.Fatalf("the check did not fail a charger slower than its stated response time but inside its type's, naming it (exit %d):\n%s", code, out)
	}
	if strings.Contains(out, "load heater") {
		t.Fatalf("the check of one load reported on the other:\n%s", out)
	}
	w.cp.SetSlowResponse(4 * time.Second)
	code, out = check()
	if code != exitOK || !strings.Contains(out, "load charger: commissioning check PASSED") {
		t.Fatalf("the check did not pass a charger slowed to just inside its stated response time (exit %d):\n%s", code, out)
	}
	w.stopControl()
}

// walkCommissionResolution: a charger that rounds a limit down to a multiple
// of 2 A is coarser than the 0.5 A its type declares; an entry that states 2 A
// is judged by that, and one that states nothing by the type's.
func walkCommissionResolution(t *testing.T, rel walkedRelease) {
	w := newWalkSite(t, rel, "")
	w.startControl()
	check := func() (int, string) { return runCmd(t, rel.bin, "commission", w.cfg, "charger") }
	w.cp.SetCoarserResolution(2)
	code, out := check()
	if code != exitRefused || !strings.Contains(out, "load charger: commissioning check FAILED") {
		t.Fatalf("the check did not fail a charger coarser than its type's resolution with none stated (exit %d):\n%s", code, out)
	}
	// The installer states the resolution and has the program run on it again.
	w.stopControl()
	text := readFile(t, w.cfg)
	stated := "    response_time: 5s\n"
	if !strings.Contains(text, stated) {
		t.Fatal("the configuration has no response time to state a resolution beside")
	}
	writeFile(t, w.cfg, strings.Replace(text, stated, stated+"    resolution_a: 2\n    step_a: 2\n", 1))
	w.startControl()
	code, out = check()
	if code != exitOK || !strings.Contains(out, "load charger: commissioning check PASSED") {
		t.Fatalf("the check did not pass a charger at the resolution its entry states (exit %d):\n%s", code, out)
	}
	w.cp.SetCoarserResolution(8)
	code, out = check()
	if code != exitRefused || !strings.Contains(out, "load charger: commissioning check FAILED") {
		t.Fatalf("the check did not fail a charger coarser than the resolution its entry states (exit %d):\n%s", code, out)
	}
	w.stopControl()
}

// ---- JRN-UNATTENDED-DAY-001: surplus moves on, and overdue ends

// JRN-UNATTENDED-DAY-001.C1: while a higher priority demand takes the surplus
// the next waits and draws nothing, and once the first has reached its target
// the surplus moves to it.
func walkHandoff(t *testing.T, rel walkedRelease, seed *walkSeed) {
	w := walkBegin(t, rel, seed, "")
	first := walkDayPolicy("first", "charger", "00:00", "00:00", 0.05, "")
	then := walkDayPolicy("then", "heater", "00:00", "00:00", 5, "")
	if a := w.askPolicy(`{"demands":[`+first+`,`+then+`],"priority":[{"load":"charger","demand":"first"},{"load":"heater","demand":"then"}]}`, false); !a.Accepted {
		t.Fatalf("the policy was refused: %s", a.raw)
	}
	w.setSolar(4400)
	stray := 0
	waits := func() {
		// The heater draws nothing while the charger's demand is running, apart
		// from the instants the surplus is being handed on.
		if w.val("solcharge/load/charger/state") == "running" && w.heaterW() >= 100 {
			if stray++; stray >= 8 {
				t.Fatalf("the heater drew %.0f W while the higher priority demand was still taking the surplus", w.heaterW())
			}
			return
		}
		stray = 0
	}
	w.until("the higher priority demand takes the surplus", 120*time.Second, func() bool { waits(); return w.chargerW() >= 1300 })
	w.until("it reaches its target while the heater waits", 240*time.Second, func() bool {
		waits()
		return w.val("solcharge/load/charger/state") == "reached" && w.chargerW() < 100
	})
	w.until("the surplus moves to the next demand", 150*time.Second, func() bool { return w.heaterW() >= 1900 })
	w.holds("the charger stays at its target while the heater has the surplus", 10*time.Second, func() bool {
		return w.chargerW() < 100 && w.heaterW() >= 1900
	})
}

// JRN-UNATTENDED-DAY-001.C4 (the end of the window): a load past an
// unmeetable deadline is overdue while its window has not ended, and no longer
// once it has.
func walkOverdueEndsWithWindow(t *testing.T, rel walkedRelease, seed *walkSeed) {
	walkAvoidMidnight(6 * time.Minute)
	w := newWalkSite(t, rel, "")
	w.rewriteZone("UTC")
	w.cp.Plug(false) // nothing else takes the surplus
	w.beginFrom(seed)
	deadline := time.Now().UTC().Add(90 * time.Second).Truncate(time.Minute).Add(time.Minute)
	ends := deadline.Add(time.Minute)
	pol := walkDayPolicy("late", "heater", "00:00", ends.Format("15:04"), 5, deadline.Format("15:04"))
	if a := w.askPolicy(`{"demands":[`+pol+`],"priority":[{"load":"heater","demand":"late"}]}`, false); !a.Accepted {
		t.Fatalf("the policy was refused: %s", a.raw)
	}
	w.setSolar(4400)
	overdue := func() string { return w.val("solcharge/load/heater/overdue") }
	w.until("the heater draws", 120*time.Second, func() bool {
		if overdue() == "ON" {
			t.Fatal("the load was shown overdue before its deadline")
		}
		return w.heaterW() >= 1900
	})
	w.until("the load is overdue past its deadline", time.Until(deadline)+30*time.Second, func() bool {
		if time.Now().Before(deadline.Add(-time.Second)) && overdue() == "ON" {
			t.Fatal("the load was shown overdue before its deadline")
		}
		return time.Now().After(deadline) && overdue() == "ON"
	})
	// It stays overdue for as long as the window lasts.
	w.holds("the load stays overdue until its window ends", time.Until(ends.Add(-3*time.Second)), func() bool { return overdue() == "ON" })
	w.until("the load is no longer overdue once its window has ended", 30*time.Second, func() bool {
		return time.Now().After(ends) && overdue() == "OFF"
	})
}

// JRN-UNATTENDED-DAY-001.C4 (the target reached late): a load past its
// deadline is overdue until it reaches its target, and not after.
func walkOverdueEndsAtTarget(t *testing.T, rel walkedRelease, seed *walkSeed) {
	walkAvoidMidnight(8 * time.Minute)
	w := newWalkSite(t, rel, "")
	w.rewriteZone("UTC")
	w.cp.Plug(false) // nothing else takes the surplus
	w.beginFrom(seed)
	// The target takes about three minutes of the heater's draw, so a deadline
	// within the next one and a half is missed, and the target reached after it.
	deadline := time.Now().UTC().Add(30 * time.Second).Truncate(time.Minute).Add(time.Minute)
	pol := walkDayPolicy("slow", "heater", "00:00", "00:00", 0.1, deadline.Format("15:04"))
	if a := w.askPolicy(`{"demands":[`+pol+`],"priority":[{"load":"heater","demand":"slow"}]}`, false); !a.Accepted {
		t.Fatalf("the policy was refused: %s", a.raw)
	}
	w.setSolar(4400)
	overdue := func() string { return w.val("solcharge/load/heater/overdue") }
	w.until("the load is overdue past its deadline, short of its target", 150*time.Second, func() bool {
		if time.Now().Before(deadline.Add(-time.Second)) && overdue() == "ON" {
			t.Fatal("the load was shown overdue before its deadline")
		}
		if w.val("solcharge/load/heater/state") == "reached" {
			t.Fatal("the target was reached before the deadline passed, so the near-miss is not made")
		}
		return time.Now().After(deadline) && overdue() == "ON"
	})
	w.until("the load reaches its target after the deadline and is no longer overdue", 240*time.Second, func() bool {
		return w.val("solcharge/load/heater/state") == "reached" && overdue() == "OFF"
	})
	w.holds("it stays not overdue", 10*time.Second, func() bool { return overdue() == "OFF" })
}

// ---- JRN-REVIEW-ENERGY-001: what binds a load

// JRN-REVIEW-ENERGY-001.C1: a load held by a device protection says so in its
// reason, in plain words naming the protection, where the surplus would have
// stopped it.
func walkProtectionHold(t *testing.T, rel walkedRelease, seed *walkSeed) {
	w := newWalkSite(t, rel, walkHeaterFirst)
	w.cp.Plug(false) // nothing else takes the surplus
	// The installer tightens the heater's protection: it is not to be stopped
	// for two minutes after it has started.
	text := readFile(t, w.cfg)
	anchor := "    fail_safe_confirm_time: 2m\n"
	at := strings.Index(text, "name: heater")
	if at < 0 || !strings.Contains(text[at:], anchor) {
		t.Fatal("the configuration has no heater entry to tighten")
	}
	i := at + strings.Index(text[at:], anchor) + len(anchor)
	writeFile(t, w.cfg, text[:i]+"    protections:\n      min_on: 120s\n"+text[i:])
	w.beginFrom(seed)
	w.setSolar(4400)
	w.until("the heater runs from surplus", 120*time.Second, func() bool { return w.heaterW() >= 1900 })
	started := time.Now()
	w.setSolar(0)
	w.until("the reason names the protection that holds the heater on", 90*time.Second, func() bool {
		return strings.Contains(w.val("solcharge/load/heater/reason"), "minimum on time")
	})
	if r := w.val("solcharge/load/heater/reason"); strings.ContainsAny(r, "{}") || w.heaterW() < 1900 {
		t.Fatalf("the protection hold is not shown in plain words on a load that is held on: %q at %.0f W", r, w.heaterW())
	}
	w.until("the heater stops once the protection has passed", 150*time.Second, func() bool {
		if w.heaterW() < 100 && time.Since(started) < 100*time.Second {
			t.Fatalf("the heater was stopped %.0f s after it started, inside its minimum on time", time.Since(started).Seconds())
		}
		return w.heaterW() < 100
	})
}

// ---- JRN-SESSION-TARGET-001: reaching the target, and the end of a stop

// reachedAt is a sampler of a session's draw against its target, for a
// target of whatever form: the load is never shown reached with less than the
// target delivered, and never stops drawing while more than a margin short.
type reachedAt struct {
	w     *rwSite
	drawn bool
}

func (r *reachedAt) sample(t *testing.T) {
	t.Helper()
	w := r.w
	d, okd := w.num("solcharge/load/charger/delivered_wh")
	tg, okt := w.num("solcharge/load/charger/target_wh")
	if w.chargerW() >= 1300 {
		r.drawn = true
	}
	if !okd || !okt {
		return
	}
	if w.val("solcharge/load/charger/state") == "reached" && d < tg-1.5 {
		// The state and the energy are published together; the energy is read
		// again once the next decision has been published.
		time.Sleep(3 * time.Second)
		if d2, _ := w.num("solcharge/load/charger/delivered_wh"); d2 < tg-1.5 {
			t.Fatalf("the load was shown reached with %.1f Wh delivered of a target of %.1f Wh", d2, tg)
		}
	}
	if r.drawn && d < tg-10 && w.val("solcharge/load/charger/state") != "reached" && w.chargerW() < 1100 {
		t.Fatalf("the load stopped drawing with %.1f Wh delivered, short of a target of %.1f Wh", d, tg)
	}
}

// settled is the load having reached its target and stopped drawing.
func (r *reachedAt) settled(t *testing.T) bool {
	r.sample(t)
	return r.w.val("solcharge/load/charger/state") == "reached" && r.w.chargerW() < 100
}

// target gives the open session a target and has it accepted.
func (w *rwSite) target(t *testing.T, fields map[string]any) {
	t.Helper()
	cmd := map[string]any{"command": "target"}
	for k, v := range fields {
		cmd[k] = v
	}
	w.until("a target is accepted for the session", 90*time.Second, func() bool { return w.ask("charger", cmd).Accepted })
}

// replug has the car unplugged until the system has ended its session, and
// plugged in again, as newSession does but waiting on the open session itself.
func (w *rwSite) replug() {
	w.t.Helper()
	w.cp.Plug(false)
	w.until("the session ends", 90*time.Second, func() bool {
		return !strings.Contains(w.val("solcharge/load/charger/recent_sessions/attributes"), `"current":true`) && w.chargerW() < 100
	})
	w.cp.Plug(true)
	w.until("a session opens", 60*time.Second, func() bool {
		return strings.Contains(w.val("solcharge/load/charger/recent_sessions/attributes"), `"current":true`)
	})
}

// JRN-SESSION-TARGET-001.C1: the load keeps drawing until the target is
// delivered, is shown reached only once it is, draws nothing after it, and
// draws again when a new target is set above what is delivered.
func walkTargetAndRaise(t *testing.T, rel walkedRelease, seed *walkSeed) {
	w := walkBegin(t, rel, seed, "")
	w.newSession()
	w.setSolar(4400)
	r := &reachedAt{w: w}
	w.target(t, map[string]any{"kwh": 0.03})
	w.until("the session ends at its target", 240*time.Second, func() bool { return r.settled(t) })
	if tg, ok := w.num("solcharge/load/charger/target_wh"); !ok || tg < 29 || tg > 31 {
		t.Fatalf("the target shown is not the 30 Wh asked for: %q", w.val("solcharge/load/charger/target_wh"))
	}
	w.holds("it draws nothing once the target is reached", 10*time.Second, func() bool { return w.chargerW() < 100 && w.val("solcharge/load/charger/state") == "reached" })
	// A new target above what is delivered, on the same session.
	w.target(t, map[string]any{"kwh": 0.05})
	r.drawn = false
	w.until("the load draws again toward the new target", 150*time.Second, func() bool { r.sample(t); return w.chargerW() >= 1300 })
	w.until("it reaches the new target and stops", 240*time.Second, func() bool { return r.settled(t) })
	if d, _ := w.num("solcharge/load/charger/delivered_wh"); d < 48 {
		t.Fatalf("the new target of 50 Wh was shown reached with %.1f Wh delivered", d)
	}
}

// JRN-SESSION-TARGET-001.C1 (a target as a level), JRN-SESSION-TARGET-001.C4:
// a target stated as a level the load does not report is reached when the
// energy it stands for is delivered; and a stop that is withdrawn ends, so the
// load draws again with surplus plentiful.
func walkLevelAndWithdraw(t *testing.T, rel walkedRelease, seed *walkSeed) {
	w := walkBegin(t, rel, seed, "")
	w.newSession()
	w.setSolar(4400)
	r := &reachedAt{w: w}
	// 50 % to 53 % of 1 kWh is 30 Wh.
	w.target(t, map[string]any{"level_percent": 53, "start_percent": 50, "capacity_kwh": 1})
	w.until("the session ends at the target its level stands for", 240*time.Second, func() bool { return r.settled(t) })
	if tg, ok := w.num("solcharge/load/charger/target_wh"); !ok || tg < 29 || tg > 31 {
		t.Fatalf("the level target is not shown as the 30 Wh it stands for: %q", w.val("solcharge/load/charger/target_wh"))
	}

	// A new session: a stop holds the load off, and withdrawn it holds no more.
	w.replug()
	w.target(t, map[string]any{"kwh": 1})
	w.until("the new session draws", 150*time.Second, func() bool { return w.chargerW() >= 1300 })
	if s := w.ask("charger", map[string]any{"command": "stop"}); !s.Accepted {
		t.Fatalf("a stop was refused: %s", s.raw)
	}
	w.until("the charger is held off", 60*time.Second, func() bool { return w.chargerW() < 100 })
	w.holds("the stop holds with surplus plentiful", 15*time.Second, func() bool { return w.chargerW() < 100 })
	if a := w.ask("charger", map[string]any{"command": "withdraw", "request": "stop"}); !a.Accepted {
		t.Fatalf("the stop was not withdrawn: %s", a.raw)
	}
	w.until("the load draws again once the stop is withdrawn", 150*time.Second, func() bool {
		return w.chargerW() >= 1300 && !strings.Contains(w.val("solcharge/load/charger/reason"), "Stopped at the household's request")
	})
}

// ---- JRN-OVERRIDE-001: a forced run's power and its ends

// walkKeepAndForced is a standing policy that serves the charger from surplus
// and allows forced runs of it up to 3000 W and stops.
const walkKeepAndForced = walkKeepDemandCharger +
	"  one_off_requests:\n    - load: charger\n      forced_runs_allowed: true\n      forced_run_max_w: 3000\n      stops_allowed: true\n"

// JRN-OVERRIDE-001.C1: a forced run holds the load at the power asked and no
// more while the surplus would give it more, returns the load to its demands
// when its energy is delivered, and ends with the session and does not return.
func walkForcedRunEndsAndSurplus(t *testing.T, rel walkedRelease, seed *walkSeed) {
	w := walkBegin(t, rel, seed, walkKeepAndForced)
	w.newSession()
	w.setSolar(4400)
	w.until("the standing demand takes the surplus, more than the request will ask", 150*time.Second, func() bool { return w.chargerW() >= 3300 })
	inRun := func() bool {
		d := w.chargerW()
		return d >= 2700 && d <= 3000+115 && strings.Contains(w.val("solcharge/load/charger/reason"), "one-off request")
	}
	t0 := time.Now()
	if a := w.ask("charger", map[string]any{"command": "forced_run", "power_w": 3000, "energy_kwh": 0.05}); !a.Accepted {
		t.Fatalf("a forced run bounded by its energy was refused: %s", a.raw)
	}
	// 50 Wh at 3000 W is a minute: it is held at its power, not the surplus's,
	// until well into it, and ends within a few seconds of it.
	w.until("the forced run holds the power asked, not the surplus", 40*time.Second, inRun)
	w.holds("it holds that power until its energy is nearly delivered", time.Until(t0.Add(55*time.Second)), inRun)
	w.until("the load returns to its demands once its energy is delivered", time.Until(t0.Add(100*time.Second)), func() bool {
		return !strings.Contains(w.val("solcharge/load/charger/reason"), "one-off request")
	})
	w.until("and takes the surplus again", 60*time.Second, func() bool { return w.chargerW() >= 3300 })

	// A forced run ends with the session: the car is unplugged during it and
	// plugged in again, and the run does not come back.
	if a := w.ask("charger", map[string]any{"command": "forced_run", "power_w": 3000, "minutes": 10}); !a.Accepted {
		t.Fatalf("a second forced run was refused: %s", a.raw)
	}
	w.until("the second forced run draws at its power", 60*time.Second, inRun)
	w.replug()
	w.holds("the run does not return with the session that follows", 25*time.Second, func() bool {
		return !strings.Contains(w.val("solcharge/load/charger/reason"), "one-off request")
	})
	w.until("the load is back on its demands", 120*time.Second, func() bool { return w.chargerW() >= 3300 })
}

// JRN-OVERRIDE-001.C1 (within the site limit): a forced run asked for more
// than the site's import limit leaves room for is held within it, the site
// limit binding over the request, and still runs.
func walkForcedRunSiteLimit(t *testing.T, rel walkedRelease, seed *walkSeed) {
	w := newWalkSite(t, rel, walkOverridePolicy)
	text := readFile(t, w.cfg)
	if !strings.Contains(text, "  import_limit_w: 0\n") {
		t.Fatal("the configuration has no import limit to state")
	}
	// The house draws relHouseW and there is no solar: the import limit leaves
	// the charger 2000 W, above its lowest running power and below the 3000 W
	// the forced run asks for.
	room := 2000.0
	limit := relHouseW + room
	writeFile(t, w.cfg, strings.Replace(text, "  import_limit_w: 0\n", fmt.Sprintf("  import_limit_w: %d\n", int(limit)), 1))
	w.beginFrom(seed)
	w.newSession()
	if a := w.ask("charger", map[string]any{"command": "forced_run", "power_w": 3000, "minutes": 5}); !a.Accepted {
		t.Fatalf("the forced run was refused: %s", a.raw)
	}
	w.until("the forced run runs within the site's import limit", 120*time.Second, func() bool {
		return w.chargerW() >= room-200 && w.chargerW() <= room+115
	})
	w.holds("the forced run stays within the limit, not at the 3000 W asked", 30*time.Second, func() bool {
		return w.chargerW() >= room-200 && w.chargerW() <= room+115 && w.site.GridW() <= limit+100
	})
}
