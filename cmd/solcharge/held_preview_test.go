package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// What a preview says of a forced run that is held, judged against what the
// load then draws, through the whole program
// (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY).

const (
	currentClears   = "the measurement is current again"
	confirmedClears = "the fail-safe is confirmed"
	failSafeWords   = "The load's fail-safe is not confirmed. It is held at its lowest running level."
)

// heldIs checks a preview's words against want, with %s standing for the
// stated end, and its detail against the level and the reason the load is held
// by: none for heldBy "".
func (l *limited) heldIs(pv walkAnswer, want string, wantW float64, heldBy string) {
	l.t.Helper()
	stated, _ := pv.Expected["until"].(string)
	until, err := time.Parse(time.RFC3339, stated)
	if err != nil {
		l.t.Fatalf("the preview %q states no end: %v", pv.Words, pv.Expected)
	}
	want = strings.ReplaceAll(want, "%s", until.Format("15:04"))
	if pv.Words != want {
		l.t.Errorf("the preview says %q, want %q", pv.Words, want)
	}
	outcome := "runs"
	if wantW == 0 {
		outcome = "does not run"
	}
	held, present := pv.Expected["held_by"]
	if pv.Expected["power_w"] != wantW || pv.Expected["outcome"] != outcome || present != (heldBy != "") || (present && held != heldBy) {
		l.t.Errorf("the preview expects %v, want outcome %q, power_w %g and held_by %q", pv.Expected, outcome, wantW, heldBy)
	}
	if by, limited := pv.Expected["limited_by"]; limited {
		l.t.Errorf("the preview names the limit %v where none holds the run", by)
	}
}

// previewRun previews a two-hour run at the power asked, changing nothing.
func (l *limited) previewRun() walkAnswer {
	l.t.Helper()
	return l.c.previewOnly("solcharge/load/charger/command", forcedBody(askW))
}

// draws checks what the charger draws once it has had time to follow.
func (l *limited) draws(what string, wantW float64) {
	l.t.Helper()
	if ch, why := l.charger(); !within(ch, wantW, 1) {
		l.t.Errorf("%s: the charger draws %.0f W (%q), want %.0f W", what, ch, why, wantW)
	}
}

// siteSilentFor stops the site's measurements just after one and moves time on
// until that one is age old.
func (l *limited) siteSilentFor(age time.Duration) {
	l.r.step = time.Second
	l.r.last = l.r.vclk.Now()
	l.r.advance(l.r.every)
	l.r.pubOn = false
	l.r.advance(l.r.last.Add(age).Sub(l.r.vclk.Now()))
}

// gridFreshness is the configured age at which the site's measurement is stale.
func (l *limited) gridFreshness() time.Duration {
	l.t.Helper()
	inst, code := read(l.r.path, io.Discard, io.Discard)
	if inst == nil {
		l.t.Fatalf("the file is refused: %d", code)
	}
	return inst.Site().Grid.Freshness
}

func heldRun(clears string) string {
	return "Does not run now. " + staleWords + " It starts once " + clears + ", if that is before %s."
}

func heldAt(wantW float64, reason, clears string) string {
	return "Runs at " + kw(wantW) + " for 2 h, until %s. " + reason + " It goes up once " + clears + ", if that is before %s."
}

// OBL-USABILITY-001.C3, OBL-USABILITY-001.C2, DEF-STALE-MEASUREMENT,
// OBL-OBJECTIVE-001.C7: with the site's measurement just inside its freshness
// limit (near-miss) a forced run is previewed at the power asked; with it
// exactly at the limit (boundary) a load that is off is previewed as not
// running and draws nothing, until the measurement returns. A run already
// running below the power asked is previewed as held at its level, as is a
// withdrawal that leaves it in place, and goes on at it.
func TestAForcedRunPreviewSaysAStaleSiteMeasurementHoldsTheLoad(t *testing.T) {
	slowLimited(t)
	w := newPolicyWalk(t, filePolicy)
	l := &limited{policyWalk: w}
	fresh := l.gridFreshness()
	l.run(func() {
		l.start()
		l.drawsAfter(time.Minute)
		l.siteSilentFor(fresh - time.Nanosecond)
		asked := "Runs at " + kw(runPowerW) + " for 2 h, until %s."
		l.heldIs(l.previewRun(), asked, runPowerW, "")
		l.r.advance(time.Nanosecond)
		l.heldIs(l.previewRun(), heldRun(currentClears), 0, staleWords)

		// Off, sent: the load does what the preview said.
		pv, a := l.c.ask("charger", forcedBody(askW))
		if !pv.Accepted || !a.Accepted {
			t.Fatalf("the forced run was answered %+v, %+v", pv, a)
		}
		l.heldIs(pv, heldRun(currentClears), 0, staleWords)
		l.draws("off on a stale measurement", 0)
		l.r.pubOn = true
		l.draws("once the measurement returns", runPowerW)
		l.withdraw("charger")
		l.drawsAfter(3 * time.Minute)

		// Running below the power asked.
		l.ask("charger", floorW)
		l.draws("the lower run", floorW)
		l.siteSilentFor(fresh)
		pv = l.previewRun()
		l.heldIs(pv, heldAt(floorW, staleWords, currentClears), floorW, staleWords)
		if _, a := l.c.ask("charger", forcedBody(askW)); !a.Accepted {
			t.Fatalf("the higher run was answered %+v", a)
		}
		l.draws("running on a stale measurement", floorW)

		// Withdrawing something else leaves that run in place, held.
		if _, a := l.c.ask("charger", `"command":"target","kwh":2`); !a.Accepted {
			t.Fatalf("the target was answered %+v", a)
		}
		out := l.c.previewOnly("solcharge/load/charger/command", `"command":"withdraw","request":"target"`)
		tail := " It is held at " + kw(floorW) + ". " + staleWords + " It goes up once " + currentClears + ", if that is before "
		if !strings.HasPrefix(out.Words, "Withdraws the target. The forced run at 3 kW goes on until ") || !strings.Contains(out.Words, tail) {
			t.Errorf("the withdrawal previews %q, want %q in it", out.Words, tail)
		}
		if out.Expected["outcome"] != "runs" || out.Expected["power_w"] != floorW || out.Expected["held_by"] != staleWords {
			t.Errorf("the withdrawal expects %v", out.Expected)
		}
		l.r.pubOn = true
		l.draws("once the measurement returns", runPowerW)
		out = l.c.previewOnly("solcharge/load/charger/command", `"command":"withdraw","request":"target"`)
		if _, held := out.Expected["held_by"]; held || out.Expected["outcome"] != "withdrawn" || strings.Contains(out.Words, "held") {
			t.Errorf("with fresh readings the withdrawal previews %q %v", out.Words, out.Expected)
		}
	})
}

// OBL-USABILITY-001.C3, DEF-FORCED-RUN: a withdrawal that leaves the standing
// policy's scheduled run in place, on a load off on a stale measurement, says
// the run does not run, why, and what has to clear.
func TestAWithdrawalPreviewSaysAHeldScheduledRunDoesNotRun(t *testing.T) {
	slowLimited(t)
	w := newPolicyWalk(t, filePolicy)
	l := &limited{policyWalk: w}
	l.run(func() {
		l.start()
		open := l.r.vclk.Now().Truncate(time.Minute).Add(3 * time.Minute)
		end := open.Add(time.Hour).Format("15:04")
		verdictPolicy(l.t, l.c, clauseDoc(`"forced_runs":[`+
			clauseDemand("free", "charger", edgeAllDays+`,"from":"`+open.Format("15:04")+`","until":"`+end+`","power_w":3000`)+`],`,
			rank("charger", "free")+","+rank("charger", "charge")+","+rank("heater", "hot"),
			clauseDemand("charge", "charger", everyDay), clauseDemand("hot", "heater", everyDay)))
		l.r.pubOn = false
		l.r.advance(open.Add(time.Minute).Sub(l.r.vclk.Now()))
		l.draws("the scheduled run on a stale measurement", 0)
		if _, a := l.c.ask("charger", `"command":"target","kwh":2`); !a.Accepted {
			t.Fatalf("the target was answered %+v", a)
		}
		out := l.c.previewOnly("solcharge/load/charger/command", `"command":"withdraw","request":"target"`)
		want := fmt.Sprintf(`The standing demand "free" then governs the load. Its forced run does not run now. %s It starts once %s, if that is before %s.`, staleWords, currentClears, end)
		if out.Words != "Withdraws the target. "+want {
			t.Errorf("the withdrawal previews %q, want %q", out.Words, "Withdraws the target. "+want)
		}
		if out.Expected["outcome"] != "does not run" || out.Expected["power_w"] != 0.0 || out.Expected["held_by"] != staleWords {
			t.Errorf("the withdrawal expects %v", out.Expected)
		}
	})
}

// OBL-USABILITY-001.C3, DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR: with the
// charger's fail-safe unconfirmed a forced run is previewed at the floor, which
// the charger then draws, and it rises to the power asked once the fail-safe is
// confirmed.
func TestAForcedRunPreviewSaysAnUnconfirmedFailSafeHoldsTheLoad(t *testing.T) {
	slowLimited(t)
	w := newPolicyWalk(t, filePolicy)
	l := &limited{policyWalk: w}
	l.r.cp.SetClockSkew(time.Hour) // far beyond what is tolerated: the fail-safe is not confirmed
	l.run(func() {
		l.start()
		l.drawsAfter(time.Minute)
		pv, a := l.c.ask("charger", forcedBody(askW))
		if !pv.Accepted || !a.Accepted {
			t.Fatalf("the forced run was answered %+v, %+v", pv, a)
		}
		l.heldIs(pv, heldAt(floorW, failSafeWords, confirmedClears), floorW, failSafeWords)
		l.draws("the fail-safe unconfirmed", floorW)
		l.r.cp.SetClockSkew(0)
		l.r.cp.SampleNow()
		l.draws("once the fail-safe is confirmed", runPowerW)
	})
}

// OBL-USABILITY-001.C3, OBL-USABILITY-001.C2, REQ-LOST-LOAD-001.C1: with the
// charger lost a forced run is previewed as not going ahead, with its reason
// and what has to clear, as is a withdrawal that leaves the run in place; the
// run starts once the charger reports again.
func TestAForcedRunPreviewSaysALostLoadsRunDoesNotGoAhead(t *testing.T) {
	slowLimited(t)
	w := newPolicyWalk(t, filePolicy)
	l := &limited{policyWalk: w}
	const lostWords = "The load has not reported. It is left to its own fail-safe."
	// The session, which a request applies to, outlasts the silence.
	b, err := os.ReadFile(l.r.path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if !strings.Contains(text, "\ntuning:\n") {
		t.Fatal("the file has no tuning section")
	}
	text = strings.Replace(text, "\ntuning:\n", "\ntuning:\n  session_absence: 1h\n", 1)
	if err := os.WriteFile(l.r.path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	l.run(func() {
		l.start()
		l.drawsAfter(time.Minute)
		l.r.dial = false // the rig otherwise redials at its next step
		l.r.cp.DropLink()
		l.r.settle()
		l.drawsAfter(10 * time.Minute) // far beyond the loss bound
		pv, a := l.c.ask("charger", forcedBody(askW))
		if !pv.Accepted || !a.Accepted {
			t.Fatalf("the forced run was answered %+v, %+v", pv, a)
		}
		l.heldIs(pv, "The run does not go ahead now. "+lostWords+" It starts once the load reports again, if that is before %s.", 0, lostWords)
		if _, a := l.c.ask("charger", `"command":"target","kwh":2`); !a.Accepted {
			t.Fatalf("the target was answered %+v", a)
		}
		out := l.c.previewOnly("solcharge/load/charger/command", `"command":"withdraw","request":"target"`)
		tail := " It does not go ahead now. " + lostWords + " It starts once the load reports again, if that is before "
		if !strings.Contains(out.Words, tail) || out.Expected["outcome"] != "does not run" || out.Expected["power_w"] != 0.0 || out.Expected["held_by"] != lostWords {
			t.Errorf("the withdrawal previews %q %v, want %q in it", out.Words, out.Expected, tail)
		}
		l.r.dial = true
		l.draws("once the load reports again", runPowerW)
	})
}
