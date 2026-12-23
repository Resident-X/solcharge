package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/simcp"
)

// What a forced run's preview says is judged against what the load then draws,
// through the whole program on the walk of the limited forced run
// (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY).

// forcedBody is a forced run of the power, for two hours.
func forcedBody(powerW float64) string {
	return fmt.Sprintf(`"command":"forced_run","power_w":%g,"minutes":120`, powerW)
}

// kw is a level as the card shows it.
func kw(w float64) string { return fmt.Sprintf("%g kW", w/1000) }

// previewIs checks a two-hour run's preview against the level and limit
// expected of it: no limit named for by "", and no "goes up" sentence under the
// load's own maximum (ownMax). runW is the power asked for at the load's step.
// The stated end is two hours from the preview.
func (l *limited) previewIs(pv walkAnswer, runW, wantW float64, by string, ownMax bool) {
	l.t.Helper()
	stated, _ := pv.Expected["until"].(string)
	until, err := time.Parse(time.RFC3339, stated)
	if err != nil {
		l.t.Fatalf("the preview %q states no end: %v", pv.Words, pv.Expected)
	}
	if d := until.Sub(l.r.vclk.Now().Add(2 * time.Hour)); d < -time.Second || d > time.Second {
		l.t.Errorf("the stated end %s is not two hours from now", stated)
	}
	end := until.Format("15:04")
	outcome := "runs"
	words := fmt.Sprintf("Runs at %s for 2 h, until %s.", kw(wantW), end)
	if by != "" {
		words += fmt.Sprintf(" %s holds it below %s.", strings.ToUpper(by[:1])+by[1:], kw(runW))
		if !ownMax {
			words += " It goes up as room returns."
		}
	}
	if wantW == 0 {
		outcome = "does not run"
		words = fmt.Sprintf("Does not run now. %s leaves no room for it. It starts if room returns before %s.", strings.ToUpper(by[:1])+by[1:], end)
	}
	if pv.Words != words {
		l.t.Errorf("the preview says %q, want %q", pv.Words, words)
	}
	power, present := pv.Expected["power_w"]
	if !present || power != wantW || pv.Expected["outcome"] != outcome {
		l.t.Errorf("the preview expects %v, want outcome %q and power_w %g", pv.Expected, outcome, wantW)
	}
	got, limited := pv.Expected["limited_by"]
	if (by != "") != limited || (limited && got != by) {
		l.t.Errorf("the preview names the limit %v, want %q", got, by)
	}
}

// previewThenDraw previews the run, sends it and holds the settled draw to the
// expected power.
func (l *limited) previewThenDraw(powerW, runW, wantW float64, by string, ownMax bool) {
	l.t.Helper()
	pv, a := l.c.ask("charger", forcedBody(powerW))
	if !pv.Accepted || !a.Accepted {
		l.t.Fatalf("the forced run was answered %+v, %+v", pv, a)
	}
	l.previewIs(pv, runW, wantW, by, ownMax)
	ch, why := l.charger()
	if !within(ch, wantW, 1) {
		l.t.Errorf("the previewed %g W is drawn as %.0f W (%q)", wantW, ch, why)
	}
}

// OBL-USABILITY-001.C3, DEC-LIMITED-FORCED-RUN-RUNS-AT-WHAT-FITS: under the
// site's hard limit and the site's import limit, a forced run's preview states
// what the load then draws, with room for it (boundary), one watt short
// (near-miss) and with room short of the floor, for a load off after a run, on
// its first run since its link came up and already running (with room short of
// the floor, that last one is
// [TestARunningLoadWithNoRoomForItsFloorIsPreviewedAsNotRunning]).
func TestAForcedRunPreviewStatesWhatTheLoadThenDraws(t *testing.T) {
	slowLimited(t)
	for _, limit := range []string{siteHard, siteImport} {
		for _, k := range []struct {
			room, wantW float64
			by          string
		}{{runPowerW, runPowerW, ""}, {runPowerW - 1, runPowerW - 115, limit}, {floorW - 1, 0, limit}} {
			for _, from := range []string{"off after a run", "first run since the link came up", "running"} {
				t.Run(fmt.Sprintf("%s/%g W/%s", limit, k.room, from), func(t *testing.T) {
					l := roomWalk(t, limit, k.room, heaterA, 230)
					l.run(func() {
						l.start()
						other := func() {
							if limit == siteHard {
								l.ask("heater", heaterOnW)
								l.drawsAfter(3 * time.Minute)
							}
						}
						if from == "off after a run" {
							l.plenty()
							l.ask("charger", askW)
							if ch, _ := l.charger(); !within(ch, runPowerW, 1) {
								t.Fatalf("with plenty of room the run draws %.0f W", ch)
							}
							l.withdraw("charger")
							l.drawsAfter(3 * time.Minute)
						}
						l.room(k.room)
						other()
						l.drawsAfter(time.Minute)
						if from == "running" {
							// Already running, at the floor or, where the room
							// is short of it, at a run that is off (the load
							// still drawing there is the test below).
							l.ask("charger", floorW)
							want := floorW
							if k.room < floorW {
								want = 0
							}
							if ch, _ := l.charger(); !within(ch, want, 1) {
								t.Fatalf("the lower run draws %.0f W", ch)
							}
						} else if ch, _ := l.charger(); ch != 0 {
							t.Fatalf("before the run the charger draws %.0f W", ch)
						}
						l.previewThenDraw(askW, runPowerW, k.wantW, k.by, false)
					})
				})
			}
		}
	}
}

// OBL-USABILITY-001.C3, DEC-LIMITED-FORCED-RUN-RUNS-AT-WHAT-FITS: a load still
// drawing its floor when the room falls short of it is previewed as not
// running, and then draws nothing. An import cap reaches this state until the
// reduction takes effect. The site's hard limit does not on this walk: its room
// falls only as the other load starts, and that load is not started beside the
// running charger.
func TestARunningLoadWithNoRoomForItsFloorIsPreviewedAsNotRunning(t *testing.T) {
	slowLimited(t)
	for _, limit := range []string{siteImport, peakCap} {
		t.Run(limit, func(t *testing.T) {
			l := roomWalk(t, limit, floorW-1, heaterA, 230)
			l.run(func() {
				l.start()
				l.plenty()
				l.ask("charger", floorW)
				if ch, why := l.charger(); !within(ch, floorW, 1) {
					t.Fatalf("with plenty of room the lower run draws %.0f W (%q)", ch, why)
				}
				l.room(floorW - 1)
				// Long enough for the site to be read again, short of the cut.
				if ch, _ := l.drawsAfter(5 * time.Second); !within(ch, floorW, 1) {
					t.Fatalf("at the preview the charger draws %.0f W, want it still running", ch)
				}
				l.previewThenDraw(askW, runPowerW, 0, limit, false)
			})
		})
	}
}

// OBL-USABILITY-001.C3: the policy's peak-import cap is previewed as the other
// limits are.
func TestAForcedRunPreviewNamesThePeakImportCap(t *testing.T) {
	slowLimited(t)
	l := roomWalk(t, peakCap, runPowerW-1, heaterA, 230)
	l.run(func() {
		l.start()
		l.room(runPowerW - 1)
		l.drawsAfter(time.Minute)
		l.previewThenDraw(askW, runPowerW, runPowerW-115, peakCap, false)
	})
}

// OBL-USABILITY-001.C3, DEF-HARD-LIMIT: under the load's own maximum the
// preview names what sets it and promises no rise: the charger's 32 A at 225 V
// gives 7200 W of the 7201 W asked.
func TestAForcedRunPreviewNamesTheLoadsOwnMaximumAndPromisesNoRise(t *testing.T) {
	slowLimited(t)
	w := newPolicyWalkSim(t, time.Time{}, filePolicy, "", func(cp *simcp.ChargePoint) { cp.SetVoltage(225) })
	l := &limited{policyWalk: w}
	l.run(func() {
		l.start()
		l.drawsAfter(time.Minute)
		// The charger's step at 225 V is 112.5 W, so 7312.5 W, said in whole watts.
		l.previewThenDraw(7201, 7313, 7200, "the load's hard limit", true)
	})
}

// OBL-USABILITY-001.C3, DEC-LIMITED-FORCED-RUN-RUNS-AT-WHAT-FITS: a run bounded
// by energy alone that does not fit says it starts when room returns, and does.
// The same run sent again says it changes nothing.
func TestAForcedRunPreviewForEnergyAloneAndForTheSameRun(t *testing.T) {
	slowLimited(t)
	l := roomWalk(t, siteImport, floorW-1, heaterA, 230)
	l.run(func() {
		l.start()
		l.room(floorW - 1)
		l.drawsAfter(time.Minute)
		body := fmt.Sprintf(`"command":"forced_run","power_w":%g,"energy_kwh":5`, askW)
		pv, a := l.c.ask("charger", body)
		if !a.Accepted {
			t.Fatalf("the run was answered %+v", a)
		}
		const want = "Does not run now. The site's import limit leaves no room for it. It starts when room returns."
		if pv.Words != want || pv.Expected["power_w"] != 0.0 || pv.Expected["energy_kwh"] != 5.0 {
			t.Errorf("the preview is %q %v, want %q", pv.Words, pv.Expected, want)
		}
		if again := l.c.previewOnly("solcharge/load/charger/command", body); again.Words != "No change. The same forced run is already in force." {
			t.Errorf("the same run again previews %q", again.Words)
		}
		l.plenty()
		if ch, why := l.charger(); !within(ch, runPowerW, 1) {
			t.Errorf("once room returns the run draws %.0f W (%q)", ch, why)
		}
	})
}

// OBL-USABILITY-001.C3, OBL-USABILITY-001.C2, JRN-OVERRIDE-001.C8: a withdrawal
// preview that leaves a forced run in force says it goes on and, where a limit
// holds it, to what and by which limit, with room equal to the run's power
// (boundary), one watt short (near-miss), equal to the floor (boundary) and one
// watt short of it.
func TestAWithdrawalPreviewSaysWhatHoldsTheForcedRunThatRemains(t *testing.T) {
	slowLimited(t)
	for _, limit := range []string{siteHard, siteImport} {
		for _, k := range []struct{ room, wantW float64 }{
			{runPowerW, runPowerW}, {runPowerW - 1, runPowerW - 115}, {floorW, floorW}, {floorW - 1, 0},
		} {
			t.Run(fmt.Sprintf("%s/%g W", limit, k.room), func(t *testing.T) {
				l := roomWalk(t, limit, k.room, heaterA, 230)
				l.run(func() {
					l.start()
					l.room(k.room)
					if limit == siteHard {
						l.ask("heater", heaterOnW)
						l.drawsAfter(3 * time.Minute)
					}
					if _, a := l.c.ask("charger", `"command":"target","kwh":2`); !a.Accepted {
						t.Fatalf("the target was answered %+v", a)
					}
					l.ask("charger", askW)
					if ch, why := l.charger(); !within(ch, k.wantW, 1) {
						t.Fatalf("the run draws %.0f W (%q), want %.0f W", ch, why, k.wantW)
					}
					pv := l.c.previewOnly("solcharge/load/charger/command", `"command":"withdraw","request":"target"`)
					added := ""
					switch {
					case k.wantW == 0:
						added = " It is not running. " + strings.ToUpper(limit[:1]) + limit[1:] + " leaves no room for it."
					case k.wantW < runPowerW:
						added = fmt.Sprintf(" It is limited to %s by %s.", kw(k.wantW), limit)
					}
					head, tail, ok := strings.Cut(pv.Words, " or the session ends.")
					if !ok || !strings.HasPrefix(head, "Withdraws the target. The forced run at 3 kW goes on until ") || tail != added {
						t.Errorf("the withdrawal previews %q, want the run that goes on and then %q", pv.Words, added)
					}
					if after, _ := pv.Expected["after"].(string); pv.Words != "Withdraws the target. "+after {
						t.Errorf("the detail's after is %q for %q", after, pv.Words)
					}
				})
			})
		}
	}
}

// OBL-USABILITY-001.C3, DEC-LIMITED-FORCED-RUN-RUNS-AT-WHAT-FITS: an on/off
// load's run is previewed at its on draw with room exactly that (boundary) and
// not running one watt short (near-miss), as the load then draws.
func TestAnOnOffLoadsForcedRunPreviewStatesWhatItThenDraws(t *testing.T) {
	slowLimited(t)
	for _, k := range []struct {
		room, wantW float64
		starts      string
	}{{heaterOnW, heaterOnW, "Runs at 2 kW for 2 h, until "}, {heaterOnW - 1, 0, "Does not run now. The site's import limit leaves no room for it. "}} {
		t.Run(fmt.Sprintf("%g W", k.room), func(t *testing.T) {
			l := roomWalk(t, siteImport, k.room, 0, 230)
			l.run(func() {
				l.start()
				l.room(k.room)
				l.drawsAfter(time.Minute)
				pv, a := l.c.ask("heater", forcedBody(heaterOnW))
				if !a.Accepted || !strings.HasPrefix(pv.Words, k.starts) || pv.Expected["power_w"] != k.wantW {
					t.Errorf("the preview is %q %v, want %q at %g W", pv.Words, pv.Expected, k.starts, k.wantW)
				}
				if _, h := l.drawsAfter(3 * time.Minute); !within(h, k.wantW, 1) {
					t.Errorf("the previewed %g W is drawn as %.0f W", k.wantW, h)
				}
			})
		})
	}
}
