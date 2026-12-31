package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/simprofile"
)

// What each kind of preview says of a load that will not do what is asked,
// through the whole program (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY).

const (
	offTimeWords   = "The device's protection holds the load as it is. Its minimum off time has to pass before it is started."
	onTimeWords    = "The device's protection holds the load as it is. Its minimum on time has to pass before it is stopped."
	noPassWords    = "The load has no passing commissioning check, so it is neither started nor raised."
	stoppedByHouse = "Stopped at the household's request."
)

// editFile replaces old, which the file at path holds, with new.
func editFile(t *testing.T, path, old, with string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), old) {
		t.Fatalf("%s has no %q", path, old)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), old, with, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// heldWalkOf is the two-load walk with the heater's profile and the tuning
// edited once the loads are commissioned.
func heldWalkOf(t *testing.T, profile, tuning []string) *limited {
	t.Helper()
	slowLimited(t)
	w := newPolicyWalk(t, filePolicy)
	for i := 0; i+1 < len(profile); i += 2 {
		editFile(t, filepath.Join(filepath.Dir(w.r.path), "heater.yaml"), profile[i], profile[i+1])
	}
	for i := 0; i+1 < len(tuning); i += 2 {
		editFile(t, w.r.path, tuning[i], tuning[i+1])
	}
	return &limited{policyWalk: w}
}

func (l *limited) heater() *simprofile.Device {
	return l.r.bridge.fleet.Device(l.r.bridge.fleet.Names()[0])
}

// previewOf is the preview of a command to the load.
func (l *limited) previewOf(load, body string) walkAnswer {
	l.t.Helper()
	return l.c.previewOnly("solcharge/load/"+load+"/command", body)
}

// done previews the command and sends it, which is accepted.
func (l *limited) done(load, body string) walkAnswer {
	l.t.Helper()
	pv, a := l.c.ask(load, body)
	if !pv.Accepted || !a.Accepted {
		l.t.Fatalf("%s: answered %+v, %+v", body, pv, a)
	}
	return pv
}

// says checks a preview's words, and that a held preview states no verdict and
// no time the target is expected by.
func (l *limited) says(what string, pv walkAnswer, want string) {
	l.t.Helper()
	if pv.Words != want {
		l.t.Errorf("%s: the preview says %q, want %q", what, pv.Words, want)
	}
	if _, held := pv.Expected["held_by"]; !held {
		return
	}
	for _, k := range []string{"met", "expected_at", "grid_needed_now", "grid_from"} {
		if v, ok := pv.Expected[k]; ok {
			l.t.Errorf("%s: a held preview states %s %v", what, k, v)
		}
	}
}

// rows are the words of each demand in the preview of the policy, by name.
func (l *limited) rows(doc string) map[string]string {
	l.t.Helper()
	pv := l.c.previewOnly(policyTopic, `"policy":`+doc)
	today, _ := pv.Expected["today"].(map[string]any)
	demands, _ := today["demands"].([]any)
	if !pv.Accepted || len(demands) == 0 {
		l.t.Fatalf("the policy preview was answered %+v", pv)
	}
	out := map[string]string{}
	for _, d := range demands {
		m, _ := d.(map[string]any)
		name, _ := m["demand"].(string)
		out[name], _ = m["today"].(string)
		if v, ok := m["verdict"]; ok && strings.Contains(out[name], "Does not run now.") {
			l.t.Errorf("the held demand %q has the verdict %v", name, v)
		}
	}
	return out
}

var reasonTime = regexp.MustCompile(`(?:lasts until|takes effect at|no earlier than) (\d\d:\d\d:\d\d)`)

// timeInReason is the time the load's published reason gives, today.
func (l *limited) timeInReason(load string) time.Time {
	l.t.Helper()
	l.c.caughtUp()
	why := l.c.view.get("solcharge/load/" + load + "/reason")
	m := reasonTime.FindStringSubmatch(why)
	if m == nil {
		l.t.Fatalf("the reason %q of %s gives no time", why, load)
	}
	zone, err := time.LoadLocation("Europe/London")
	if err != nil {
		l.t.Fatal(err)
	}
	now := l.r.vclk.Now().In(zone)
	c, err := time.Parse("15:04:05", m[1])
	if err != nil {
		l.t.Fatal(err)
	}
	return time.Date(now.Year(), now.Month(), now.Day(), c.Hour(), c.Minute(), c.Second(), 0, zone)
}

// minuteFrom is a time nothing happens before, as a preview writes it.
func minuteFrom(t time.Time) string {
	return t.Add(time.Minute - 1).Truncate(time.Minute).Format("15:04")
}

// endOf is the clock time of the preview's stated end.
func (l *limited) endOf(pv walkAnswer) string {
	l.t.Helper()
	stated, _ := pv.Expected["until"].(string)
	until, err := time.Parse(time.RFC3339, stated)
	if err != nil {
		l.t.Fatalf("the preview %q states no end: %v", pv.Words, pv.Expected)
	}
	return until.Format("15:04")
}

const (
	kindsRun   = `"command":"forced_run","power_w":2000,"minutes":120`
	kindsShort = `"command":"forced_run","power_w":2000,"minutes":60`
)

// OBL-USABILITY-001.C3, OBL-SAFETY-001.C6: with the heater's minimum off time
// still running, the previews of a forced run, a target and a policy change say
// it does not run, why and when it may start; a nanosecond before the time ends
// the run is still previewed as held (near-miss), and exactly at it
// (boundary) as running.
func TestPreviewsSayAMinimumOffTimeHoldsTheStart(t *testing.T) {
	l := heldWalkOf(t, []string{"min_off: 1s", "min_off: 10m"}, nil)
	l.run(func() {
		l.start()
		l.done("heater", kindsRun)
		l.drawsAfter(2 * time.Minute)
		l.done("heater", `"command":"withdraw","request":"forced_run"`)
		l.drawsAfter(time.Minute)

		target := l.previewOf("heater", `"command":"target","kwh":1`)
		row := l.rows(policyJSON(chargerFirst, ""))["hot"]
		l.done("heater", kindsRun) // held: its reason gives the time
		l.drawsAfter(10 * time.Second)
		end := l.timeInReason("heater")
		starts := "It starts no earlier than " + minuteFrom(end)

		l.says("the target", target, "Does not run now. "+offTimeWords+" "+starts+".")
		if want := "Does not run now. " + offTimeWords + " " + starts + ", if that is before "; !strings.HasPrefix(row, want) {
			t.Errorf("the policy preview reads %q, want %q", row, want)
		}
		held := func(what string) {
			pv := l.previewOf("heater", kindsShort)
			l.says(what, pv, "Does not run now. "+offTimeWords+" "+starts+", if that is before "+l.endOf(pv)+".")
			if pv.Expected["power_w"] != 0.0 || pv.Expected["held_by"] != offTimeWords {
				t.Errorf("%s: the preview expects %v", what, pv.Expected)
			}
		}
		held("the forced run")
		// Another hold is named ahead of the protection, whose time is added
		// while it runs.
		added := "It is not started before " + minuteFrom(end) + "."
		l.heater().SetFault(true)
		l.heater().Report()
		l.r.settle()
		if pv := l.previewOf("heater", kindsShort); !strings.HasPrefix(pv.Words, "Does not run now. The load reports a fault") || !strings.HasSuffix(pv.Words, added) {
			t.Errorf("faulted inside its minimum off time, the preview says %q, want %q last", pv.Words, added)
		}
		l.heater().SetFault(false)
		l.heater().Report()
		l.r.settle()
		l.r.advance(end.Add(-time.Nanosecond).Sub(l.r.vclk.Now()))
		held("a nanosecond before the time ends")
		l.r.advance(time.Nanosecond)
		pv := l.previewOf("heater", kindsShort)
		l.says("at the time", pv, "Runs at 2 kW for 1 h, until "+l.endOf(pv)+".")
		l.notHeld("at the time", offTimeWords)
	})
}

// OBL-USABILITY-001.C3, OBL-SAFETY-001.C6: with the heater's minimum on time
// still running, the previews of a stop and of a withdrawal that would switch
// the load off say it goes on running and when it stops;
// exactly at the time (boundary) a stop is previewed as stopping now.
func TestPreviewsSayAMinimumOnTimeDelaysTheStop(t *testing.T) {
	l := heldWalkOf(t, []string{"min_on: 1s", "min_on: 10m"}, nil)
	l.run(func() {
		l.start()
		l.done("heater", kindsRun)
		l.drawsAfter(2 * time.Minute)
		stop := l.previewOf("heater", `"command":"stop"`)
		l.done("heater", `"command":"stop"`)
		l.drawsAfter(10 * time.Second)
		end := l.timeInReason("heater")
		m := minuteFrom(end)

		stops := "Stops no earlier than " + m + ". Runs at 2 kW until then. " + onTimeWords
		l.says("the stop", stop, stops)
		if stop.Expected["outcome"] != "stops later" || stop.Expected["power_w"] != 2000.0 {
			t.Errorf("the stop expects %v", stop.Expected)
		}
		// Withdrawing the stop leaves the surplus demand governing, with the
		// load still running inside its minimum on time.
		l.done("heater", `"command":"withdraw","request":"stop"`)
		l.drawsAfter(10 * time.Second)
		l.r.advance(end.Add(-time.Nanosecond).Sub(l.r.vclk.Now()))
		if pv := l.previewOf("heater", `"command":"stop"`); !strings.HasPrefix(pv.Words, "Stops no earlier than "+m) {
			t.Errorf("a nanosecond before the time ends the stop previews %q", pv.Words)
		}
		l.r.advance(time.Nanosecond)
		l.says("at the time", l.previewOf("heater", `"command":"stop"`), "Stops now.")

		// Withdrawing a run with no demand covering now would switch the load
		// off, which its minimum on time delays.
		now := l.r.vclk.Now()
		later := `,"days":["mon","tue","wed","thu","fri","sat","sun"],"from":"` + now.Add(3*time.Hour).Format("15:04") + `","until":"` + now.Add(4*time.Hour).Format("15:04") + `"`
		verdictPolicy(t, l.c, clauseDoc("", rank("charger", "charge")+","+rank("heater", "hot"),
			clauseDemand("charge", "charger", everyDay), clauseDemand("hot", "heater", later)))
		l.r.advance(20 * time.Minute)
		l.done("heater", kindsRun)
		l.drawsAfter(2 * time.Minute)
		out := l.previewOf("heater", `"command":"withdraw","request":"forced_run"`)
		want := "No standing demand covers now. The load is off. The load stops no earlier than "
		if !strings.Contains(out.Words, want) || !strings.HasSuffix(out.Words, ". Runs at 2 kW until then. "+onTimeWords) || out.Expected["held_by"] != onTimeWords {
			t.Errorf("the withdrawal previews %q %v", out.Words, out.Expected)
		}
	})
}

// OBL-USABILITY-001.C3, REQ-SELF-STOPPED-LOAD-001.C1: a load that reports
// itself satisfied is previewed as not running and starting if it asks for
// more, with no power; once it asks again (near-miss) the previews are as
// before.
func TestPreviewsSayASatisfiedLoadDoesNotRun(t *testing.T) {
	const role = "  draw:\n    topic: power\n"
	l := heldWalkOf(t, []string{role, "  satisfied:\n    topic: need\n    states: {\"1\": satisfied, \"0\": in-need}\n" + role}, nil)
	// The profile's new role needs a check of its own.
	var out safeBuf
	var code int
	if ran, log, _ := l.r.control(func() { code = run([]string{"commission", l.r.path, "heater"}, &out, &out) }); ran != exitOK || code != exitOK {
		t.Fatalf("the commissioning check did not pass: exit %d, %d\n%s%s", ran, code, out.String(), log)
	}
	l.r.vclk.Advance(time.Second)
	l.run(func() {
		l.start()
		l.drawsAfter(time.Minute)
		// The rig's device was made from the profile before the role was added,
		// so its report is sent for it.
		need := func(payload string) {
			l.r.send("home/heater/need", []byte(payload))
			l.r.settle()
		}
		need("1")
		l.drawsAfter(time.Minute)
		const idle = "Does not run now. The load is idle. It starts if the load asks for more"
		pv := l.previewOf("heater", kindsShort)
		l.says("the forced run", pv, idle+" before "+l.endOf(pv)+".")
		if pv.Expected["power_w"] != 0.0 {
			t.Errorf("the forced run expects %v", pv.Expected)
		}
		l.says("the target", l.previewOf("heater", `"command":"target","kwh":1`), idle+".")
		if got := l.rows(policyJSON(chargerFirst, ""))["hot"]; !strings.HasPrefix(got, idle+" before ") {
			t.Errorf("the policy preview reads %q", got)
		}
		need("0")
		l.drawsAfter(time.Minute)
		pv = l.previewOf("heater", kindsShort)
		l.says("in need again", pv, "Runs at 2 kW for 1 h, until "+l.endOf(pv)+".")
		l.notHeld("in need again", "The load is idle.")
		// With a peak cap that leaves no room, the idle load is still named
		// ahead of it (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
		need("1")
		capped := policyJSON(chargerFirst, fmt.Sprintf(`"peak_import_cap_w":%g,`, importCapW))
		if a := l.change(capped); !a.Accepted {
			t.Fatalf("the change was answered %+v", a)
		}
		l.limit = peakCap
		l.room(floorW - 1)
		l.drawsAfter(time.Minute)
		for what, words := range map[string]string{
			"the forced run": l.previewOf("heater", kindsShort).Words,
			"the target":     l.previewOf("heater", `"command":"target","kwh":1`).Words,
			"the policy":     l.rows(capped)["hot"],
		} {
			if named := "Does not run now. The load is idle."; !strings.HasPrefix(words, named) {
				t.Errorf("%s under the cap previews %q, want %q", what, words, named)
			}
		}
	})
}

// OBL-USABILITY-001.C3, REQ-SELF-STOPPED-LOAD-001.C3: a load that stopped by
// itself and awaits its restart is previewed as not running until then; at the
// restart time (boundary) it no longer is.
func TestPreviewsSayASelfStoppedLoadAwaitsItsRestart(t *testing.T) {
	l := heldWalkOf(t, nil, []string{"\ntuning:\n", "\ntuning:\n  retry_count: 3\n  retry_interval: 20m\n"})
	l.run(func() {
		l.start()
		l.done("heater", kindsRun)
		l.drawsAfter(2 * time.Minute)
		// The first restart is made at once; the second waits the interval.
		l.heater().ChangeByItself(false)
		l.heater().Report()
		l.drawsAfter(2 * time.Minute)
		if _, h := l.drawsAfter(time.Second); h != 2000 {
			t.Fatalf("after its first self-stop the heater draws %.0f W", h)
		}
		l.heater().ChangeByItself(false)
		l.heater().Report()
		l.drawsAfter(time.Minute)
		end := l.timeInReason("heater")
		again := "It is restarted no earlier than " + minuteFrom(end)
		const stopped = "Does not run now. The load stopped by itself. "
		pv := l.previewOf("heater", kindsShort)
		l.says("the forced run", pv, stopped+again+", if that is before "+l.endOf(pv)+".")
		l.says("the target", l.previewOf("heater", `"command":"target","kwh":1`), stopped+again+".")
		if got := l.rows(policyJSON(chargerFirst, ""))["hot"]; !strings.HasPrefix(got, stopped+again) {
			t.Errorf("the policy preview reads %q", got)
		}
		l.r.advance(end.Add(-time.Nanosecond).Sub(l.r.vclk.Now()))
		if pv := l.previewOf("heater", kindsShort); !strings.HasPrefix(pv.Words, stopped) {
			t.Errorf("a nanosecond before the restart time the preview says %q", pv.Words)
		}
		l.r.advance(time.Nanosecond)
		if pv := l.previewOf("heater", kindsShort); strings.Contains(pv.Words, "stopped by itself") {
			t.Errorf("at the restart time the preview says %q", pv.Words)
		}
		l.notHeld("at the restart time", "stopped by itself")
	})
}

// OBL-USABILITY-001.C3, OBL-USABILITY-001.C2: the previews of a target and a
// policy change say a faulted, an unavailable and a stale-measurement load is
// held, as a stop's preview says a lost one is not reached; with the hold gone
// (near-miss) none of them says so.
func TestTargetAndPolicyPreviewsSayWhatHoldsTheCharger(t *testing.T) {
	slowLimited(t)
	w := newPolicyWalk(t, filePolicy)
	l := &limited{policyWalk: w}
	// The session, which a request applies to, outlasts the holds.
	editFile(t, l.r.path, "\ntuning:\n", "\ntuning:\n  session_absence: 1h\n")
	fresh := l.gridFreshness()
	const target = `"command":"target","kwh":2`
	l.run(func() {
		l.start()
		l.done("charger", `"command":"forced_run","power_w":3000,"minutes":120`)
		l.drawsAfter(time.Minute)
		free := func(what string) {
			t.Helper()
			if pv := l.previewOf("charger", target); strings.Contains(pv.Words, "Does not run") {
				t.Errorf("%s: the target previews %q", what, pv.Words)
			}
			if got := l.rows(policyJSON(chargerFirst, ""))["charge"]; strings.Contains(got, "Does not run") {
				t.Errorf("%s: the policy preview reads %q", what, got)
			}
		}
		held := func(what, reason, clears, session string) {
			t.Helper()
			want := "Does not run now. " + reason + " It starts once " + clears
			l.says(what, l.previewOf("charger", target), want+session+".")
			if got := l.rows(policyJSON(chargerFirst, ""))["charge"]; !strings.HasPrefix(got, want+", if that is before ") {
				t.Errorf("%s: the policy preview reads %q, want %q", what, got, want)
			}
		}
		free("nothing holding")
		l.r.cp.SetFault(true)
		l.drawsAfter(time.Minute)
		held("faulted", "The load reports a fault, so it is stopped.", "the fault clears", ", if that is before its session ends")
		l.r.cp.SetFault(false)
		l.drawsAfter(time.Minute)
		free("the fault cleared")
		l.r.cp.Plug(false)
		l.drawsAfter(time.Minute)
		held("unavailable", "The load is not available, so it stays off.", "the load is available", ", if that is before its session ends")
		l.r.cp.Plug(true)
		l.withdraw("charger")
		l.drawsAfter(5 * time.Minute)
		l.siteSilentFor(fresh - time.Nanosecond)
		free("a measurement just inside its limit")
		l.r.advance(time.Nanosecond)
		held("a measurement at its limit", staleWords, currentClears, "")
		l.r.pubOn = true
		l.drawsAfter(time.Minute)

		l.r.dial = false // the rig otherwise redials at its next step
		l.r.cp.DropLink()
		l.r.settle()
		l.drawsAfter(10 * time.Minute)
		l.says("a stop of a lost load", l.previewOf("charger", `"command":"stop"`),
			"The stop does not reach the load now. The load has not reported. It is left to its own fail-safe. It stops once the load reports again.")
		l.r.dial = true
		l.drawsAfter(3 * time.Minute)
		l.says("a stop once it reports", l.previewOf("charger", `"command":"stop"`), "Stops now.")
	})
}

// OBL-USABILITY-001.C3, DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR: a target
// previewed with the fail-safe unconfirmed says the running load is held at its
// lowest level, as does a withdrawal that leaves it running.
func TestATargetPreviewSaysAnUnconfirmedFailSafeHoldsTheLoad(t *testing.T) {
	slowLimited(t)
	w := newPolicyWalk(t, filePolicy)
	l := &limited{policyWalk: w}
	l.r.cp.SetClockSkew(time.Hour)
	l.run(func() {
		l.start()
		l.drawsAfter(time.Minute)
		const held = "Runs at 1.38 kW now. The load's fail-safe is not confirmed. It is held at its lowest running level. It goes up once the fail-safe is confirmed"
		l.says("the target", l.previewOf("charger", `"command":"target","kwh":2`), held+".")
		if got := l.rows(policyJSON(chargerFirst, ""))["charge"]; !strings.HasPrefix(got, held) {
			t.Errorf("the policy preview reads %q", got)
		}
		l.done("charger", `"command":"forced_run","power_w":3000,"minutes":120`)
		l.drawsAfter(time.Minute)
		out := l.previewOf("charger", `"command":"withdraw","request":"forced_run"`)
		if !strings.Contains(out.Words, "Runs at 1.38 kW now.") || out.Expected["power_w"] != floorW {
			t.Errorf("withdrawing from a running charger previews %q %v", out.Words, out.Expected)
		}
	})
}

// OBL-USABILITY-001.C3, REQ-COMMISSIONING-VALIDITY-001.C1: a load with no
// passing commissioning check is previewed as not started; the commissioned
// walks above are the near-miss.
func TestPreviewsSayAnUncommissionedLoadIsNotStarted(t *testing.T) {
	slowLimited(t)
	w := newPolicyWalk(t, filePolicy)
	if err := os.Remove(filepath.Join(w.r.dir, "state.json")); err != nil {
		t.Fatal(err)
	}
	l := &limited{policyWalk: w}
	l.run(func() {
		l.start()
		l.drawsAfter(time.Minute)
		// A missing pass has no end, so nothing is promised
		// (DEC-PREVIEW-START-PROMISE-FROM-EVERY-HOLD).
		const held = "Does not run now. " + noPassWords
		l.says("the forced run", l.previewOf("charger", forcedBody(askW)), held)
		l.says("the target", l.previewOf("charger", `"command":"target","kwh":2`), held)
		if got := l.rows(policyJSON(chargerFirst, ""))["charge"]; got != held {
			t.Errorf("the policy preview reads %q", got)
		}
	})
}

// OBL-USABILITY-001.C3, DEC-STOP-WITHOUT-END-HOLDS-UNTIL-WITHDRAWN: a policy
// change previewed under a household stop says the load it stops does not run
// and until when; the other load's demand is not marked. A target ends the stop
// (near-miss), so its preview is not held by it.
func TestPreviewsSayAHouseholdStopHoldsTheLoad(t *testing.T) {
	slowLimited(t)
	w := newPolicyWalk(t, filePolicy)
	l := &limited{policyWalk: w}
	l.run(func() {
		l.start()
		l.drawsAfter(time.Minute)
		l.done("charger", `"command":"stop"`)
		l.drawsAfter(time.Minute)
		held := "Does not run now. " + stoppedByHouse + " It holds "
		if pv := l.previewOf("charger", `"command":"target","kwh":2`); strings.Contains(pv.Words, stoppedByHouse) {
			t.Errorf("the target, which ends the stop, previews %q", pv.Words)
		}
		got := l.rows(policyJSON(chargerFirst, ""))
		if !strings.HasPrefix(got["charge"], held) || strings.Contains(got["hot"], stoppedByHouse) {
			t.Errorf("the policy preview reads %q", got)
		}
		// A scheduled forced run in its window is an affected demand too.
		now := l.r.vclk.Now()
		doc := clauseDoc(`"forced_runs":[`+clauseDemand("free", "charger", edgeAllDays+`,"from":"`+now.Format("15:04")+`","until":"`+now.Add(time.Hour).Format("15:04")+`","power_w":3000`)+`],`,
			rank("charger", "free")+","+rank("charger", "charge")+","+rank("heater", "hot"),
			clauseDemand("charge", "charger", everyDay), clauseDemand("hot", "heater", everyDay))
		if got := l.rows(doc); !strings.HasPrefix(got["free"], held) || !strings.HasPrefix(got["charge"], held) {
			t.Errorf("with a scheduled run the policy preview reads %q", got)
		}
	})
}

// OBL-USABILITY-001.C3, DEC-LIMITED-FORCED-RUN-RUNS-AT-WHAT-FITS: a policy
// change is judged with its own import cap. Where it leaves no room for the
// charger's lowest level the preview says the demand does not run and names the
// cap, as a target preview does under the cap in force; with room for exactly
// that level (boundary) neither does.
func TestAPolicyPreviewIsJudgedWithItsOwnImportCap(t *testing.T) {
	slowLimited(t)
	w := newPolicyWalk(t, filePolicy)
	l := &limited{policyWalk: w, limit: peakCap}
	l.run(func() {
		l.start()
		l.room(floorW - 1) // the house draws all but this of importCapW
		l.drawsAfter(time.Minute)
		const none = "Does not run now. The policy's peak-import cap leaves no room for it. It starts "
		capped := func(cap float64) string {
			return l.rows(policyJSON(chargerFirst, fmt.Sprintf(`"peak_import_cap_w":%g,`, cap)))["charge"]
		}
		if got := capped(importCapW); !strings.HasPrefix(got, none) {
			t.Errorf("under a candidate cap with no room the demand reads %q", got)
		}
		if got := capped(importCapW + 1); strings.HasPrefix(got, "Does not run") {
			t.Errorf("with room for exactly the floor the demand reads %q", got)
		}
		if got := l.rows(policyJSON(chargerFirst, ""))["charge"]; strings.HasPrefix(got, "Does not run") {
			t.Errorf("with no cap the demand reads %q", got)
		}
		if pv := l.previewOf("charger", `"command":"target","kwh":2`); strings.HasPrefix(pv.Words, "Does not run") {
			t.Errorf("with no cap in force the target previews %q", pv.Words)
		}
		if a := w.change(policyJSON(chargerFirst, fmt.Sprintf(`"peak_import_cap_w":%g,`, importCapW))); !a.Accepted {
			t.Fatalf("the change was answered %+v", a)
		}
		l.drawsAfter(time.Minute)
		l.says("the target under the cap", l.previewOf("charger", `"command":"target","kwh":2`), none+"when room returns.")
		if got := l.rows(policyJSON(chargerFirst, ""))["charge"]; strings.HasPrefix(got, "Does not run") {
			t.Errorf("a candidate without the cap in force reads %q", got)
		}
	})
}

// OBL-USABILITY-001.C3, REQ-SELF-STOPPED-LOAD-001.C3: a self-stopped load with
// its restarts spent is previewed as not restarted again.
func TestPreviewsSayASpentLoadIsNotRestarted(t *testing.T) {
	l := heldWalkOf(t, nil, []string{"\ntuning:\n", "\ntuning:\n  retry_count: 1\n  retry_interval: 1m\n"})
	l.run(func() {
		l.start()
		l.done("heater", kindsRun)
		l.drawsAfter(2 * time.Minute)
		l.notHeld("with a restart left", "It is not restarted again.")
		for range 2 {
			l.heater().ChangeByItself(false)
			l.heater().Report()
			l.drawsAfter(3 * time.Minute)
		}
		const spent = "Does not run now. The load stopped by itself. It is not restarted again."
		l.says("the forced run", l.previewOf("heater", kindsShort), spent)
		l.says("the target", l.previewOf("heater", `"command":"target","kwh":1`), spent)
		if got := l.rows(policyJSON(chargerFirst, ""))["hot"]; got != spent {
			t.Errorf("the policy preview reads %q", got)
		}
	})
}

// notHeld checks that neither a target preview nor the policy preview of the
// heater says the words of a hold.
func (l *limited) notHeld(what, words string) {
	l.t.Helper()
	if pv := l.previewOf("heater", `"command":"target","kwh":1`); strings.Contains(pv.Words, words) {
		l.t.Errorf("%s: the target previews %q", what, pv.Words)
	}
	if got := l.rows(policyJSON(chargerFirst, ""))["hot"]; strings.Contains(got, words) {
		l.t.Errorf("%s: the policy preview reads %q", what, got)
	}
}

// OBL-USABILITY-001.C3, DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR: with the
// fail-safe unconfirmed, a charger that is off with no surplus is previewed as
// not running by a target, a policy change and a withdrawal, none of which
// would start it; a demand entitled to the grid (near-miss) is previewed at the
// lowest level.
func TestPreviewsNeverSayAnOffLoadIsRaisedToItsFloor(t *testing.T) {
	slowLimited(t)
	w := newPolicyWalk(t, filePolicy)
	l := &limited{policyWalk: w}
	l.r.cp.RefuseProfiles(true)
	l.run(func() {
		l.start()
		if ch, _ := l.drawsAfter(3 * time.Minute); ch != 0 {
			t.Fatalf("with no surplus the charger draws %.0f W", ch)
		}
		const off = "Does not run now. The load's fail-safe is not confirmed. It is off. It starts if surplus or its demand calls for it"
		const stays = " It is raised no higher than its lowest level until the fail-safe is confirmed."
		const target = `"command":"target","kwh":2`
		pv := l.previewOf("charger", target)
		l.says("the target", pv, off+"."+stays)
		if pv.Expected["power_w"] != 0.0 || pv.Expected["outcome"] != "does not run" {
			t.Errorf("the target expects %v", pv.Expected)
		}
		if got := l.rows(policyJSON(chargerFirst, ""))["charge"]; !strings.HasPrefix(got, off) || !strings.HasSuffix(got, stays) {
			t.Errorf("the policy preview reads %q", got)
		}
		// A demand entitled to grid draw starts the charger, at its floor.
		entitled := clauseDoc("", rank("charger", "charge")+","+rank("heater", "hot"),
			clauseDemand("charge", "charger", everyDay+`,"minimum_power_w":2000`), clauseDemand("hot", "heater", everyDay))
		if got := l.rows(entitled)["charge"]; !strings.HasPrefix(got, "Runs at 1.38 kW now. The load's fail-safe is not confirmed.") {
			t.Errorf("with a grid entitlement the policy preview reads %q", got)
		}
		l.done("charger", target)
		l.drawsAfter(time.Minute)
		out := l.previewOf("charger", `"command":"withdraw","request":"target"`)
		if !strings.Contains(out.Words, off) || strings.Contains(out.Words, "1.38 kW") || out.Expected["power_w"] != 0.0 {
			t.Errorf("withdrawing from an off charger previews %q %v", out.Words, out.Expected)
		}
	})
}

// OBL-USABILITY-001.C3, REQ-LOST-LOAD-001.C1: a nanosecond inside the
// loss bound no preview says the heater has not reported; exactly at it a
// forced run, a target and a policy change are previewed as not going ahead,
// and a stop or a withdrawal that would leave it off says the off does not
// reach it, never that it starts.
func TestPreviewsAtTheLossBound(t *testing.T) {
	l := heldWalkOf(t, nil, []string{"\ntuning:\n", "\ntuning:\n  session_absence: 1h\n"})
	inst, code := read(l.r.path, io.Discard, io.Discard)
	if inst == nil {
		t.Fatalf("the file is refused: %d", code)
	}
	bound := inst.Tuning().LossBound
	const lost = "The load has not reported. It is left to its own fail-safe."
	const again = "It stops once the load reports again."
	l.run(func() {
		l.start()
		now := l.r.vclk.Now()
		later := `,"days":["mon","tue","wed","thu","fri","sat","sun"],"from":"` + now.Add(3*time.Hour).Format("15:04") + `","until":"` + now.Add(4*time.Hour).Format("15:04") + `"`
		verdictPolicy(t, l.c, clauseDoc("", rank("charger", "charge")+","+rank("heater", "hot"),
			clauseDemand("charge", "charger", everyDay), clauseDemand("hot", "heater", later)))
		l.done("heater", kindsRun)
		l.drawsAfter(2 * time.Minute)
		l.heater().Report()
		l.r.settle()
		l.r.bridge.fleet.Cut()
		l.r.advance(bound - time.Nanosecond)
		for _, body := range []string{kindsShort, `"command":"target","kwh":1`, `"command":"stop"`, `"command":"withdraw","request":"forced_run"`} {
			if pv := l.previewOf("heater", body); strings.Contains(pv.Words, lost) {
				t.Errorf("inside the loss bound %s previews %q", body, pv.Words)
			}
		}
		if got := l.rows(policyJSON(chargerFirst, ""))["hot"]; strings.Contains(got, lost) {
			t.Errorf("inside the loss bound the policy preview reads %q", got)
		}
		l.r.advance(time.Nanosecond)
		pv := l.previewOf("heater", kindsShort)
		l.says("the forced run", pv, "The run does not go ahead now. "+lost+" It starts once the load reports again, if that is before "+l.endOf(pv)+".")
		l.says("the target", l.previewOf("heater", `"command":"target","kwh":1`), "Does not go ahead now. "+lost+" It starts once the load reports again.")
		if got := l.rows(policyJSON(chargerFirst, ""))["hot"]; !strings.HasPrefix(got, "Does not go ahead now. "+lost) {
			t.Errorf("the policy preview reads %q", got)
		}
		l.says("the stop", l.previewOf("heater", `"command":"stop"`), "The stop does not reach the load now. "+lost+" "+again)
		out := l.previewOf("heater", `"command":"withdraw","request":"forced_run"`)
		l.says("the withdrawal", out, "Withdraws the forced run. No standing demand covers now. The load is to be off. The off command does not reach the load now. "+lost+" "+again)
		if out.Expected["outcome"] != "does not reach the load" || strings.Contains(out.Words, "starts") {
			t.Errorf("the withdrawal previews %q %v", out.Words, out.Expected)
		}
	})
}

// OBL-USABILITY-001.C3, DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM:
// while a commissioning check of the charger is under way a policy change is
// previewed as held by it, and before it (near-miss) it is not. A forced run or
// a target is refused outright while the check runs, so has no preview.
func TestPreviewsDuringACommissioningCheck(t *testing.T) {
	slowLimited(t)
	w := newPolicyWalk(t, filePolicy)
	l := &limited{policyWalk: w}
	started, release := make(chan struct{}), make(chan struct{})
	was := checkLoad
	t.Cleanup(func() { checkLoad = was })
	checkLoad = func(ctx context.Context, e commission.Env) commission.Record {
		close(started)
		<-release
		return was(ctx, e)
	}
	const checking = "The load is being checked for commissioning. The check alone commands it."
	l.run(func() {
		l.start()
		l.drawsAfter(time.Minute)
		if got := l.rows(policyJSON(chargerFirst, ""))["charge"]; strings.Contains(got, checking) {
			t.Errorf("before the check the policy preview reads %q", got)
		}
		done := make(chan struct{})
		go func() { defer close(done); l.r.client("commission", "charger") }()
		<-started
		const held = "Does not run now. "
		for _, body := range []string{forcedBody(askW), `"command":"target","kwh":2`} {
			if pv := l.previewOf("charger", body); pv.Accepted || len(pv.Reasons) != 1 || !strings.Contains(pv.Reasons[0], "is being checked for commissioning") {
				t.Errorf("during the check %s is answered %+v", body, pv)
			}
		}
		if got := l.rows(policyJSON(chargerFirst, ""))["charge"]; !strings.HasPrefix(got, held+checking) {
			t.Errorf("during the check the policy preview reads %q", got)
		}
		close(release)
		<-done
	})
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME, OBL-USABILITY-001.C3: in
// today's plan in force, a scheduled forced run of a load whose minimum off time
// is running, under a peak cap with no room, is not said to run and is not said
// to be kept off by the cap; past the time (near-miss) the cap is named.
func TestTodaysPlanOfAForcedRunUnderAnOffTimeAndNoRoom(t *testing.T) {
	l := heldWalkOf(t, []string{"min_off: 1s", "min_off: 10m"}, nil)
	l.limit = peakCap
	l.run(func() {
		l.start()
		l.done("heater", kindsRun)
		l.drawsAfter(2 * time.Minute)
		l.done("heater", `"command":"withdraw","request":"forced_run"`)
		l.drawsAfter(time.Minute)
		l.room(floorW - 1)
		l.drawsAfter(time.Minute)
		doc := clauseDoc(fmt.Sprintf(`"peak_import_cap_w":%g,"forced_runs":[`, importCapW)+
			clauseDemand("free", "heater", edgeAllDays+`,"from":"00:00","until":"23:59","power_w":2000`)+`],`,
			rank("charger", "charge")+","+rank("heater", "free"),
			clauseDemand("charge", "charger", everyDay))
		verdictPolicy(l.t, l.c, doc)
		l.drawsAfter(10 * time.Second)
		words, _ := edgeRead(t, l.c, "free", func(s string) bool { return s != "" })
		if !strings.Contains(words, offTimeWords) {
			t.Errorf("the plan reads %q, want the off time named", words)
		}
		l.drawsAfter(15 * time.Minute)
		words, _ = edgeRead(t, l.c, "free", func(s string) bool { return s != "" })
		if !strings.Contains(words, "leaves no room") {
			t.Errorf("past the off time the plan reads %q, want the cap named", words)
		}
	})
}
