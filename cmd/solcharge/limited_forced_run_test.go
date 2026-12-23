package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/simcp"
)

// A forced run a limit holds below its power is proven through the whole
// program: the control mode on the release rig, a real test broker, a virtual
// clock, the charger (amps in steps of 0.5 A, so 115 W at 230 V, floor
// 1380 W) and the on/off heater (2000 W, counted against the site's hard limit
// at its lowest 200 V, so 10 A). A run is asked for over the broker and judged
// by the loads' own draws and the published reason and plan
// (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY).

// The three limits that leave a load room.
const (
	siteHard   = "the site's hard limit"
	siteImport = "the site's import limit"
	peakCap    = "the policy's peak-import cap"
)

var roomLimits = []string{siteHard, siteImport, peakCap}

const (
	// The charger's run asks 3000 W, which its 115 W step makes 3105 W.
	askW, runPowerW, floorW = 3000.0, 3105.0, 1380.0
	heaterOnW               = 2000.0
	// importCapW is the import cap of either kind: the room it leaves is it
	// less the house's load, which the walk sets.
	importCapW = 8000.0
)

// limited is a walk with one of the limits set to leave room watts.
type limited struct {
	*policyWalk
	c     *card
	limit string
}

// roomWalk is a walk set up so that limit can leave the room given. For the
// site's hard limit the room is what the other load leaves of it, so it is
// fixed by the configuration: other is what that load takes, and room appears
// once it runs. The import caps' room follows the house load ([limited.room]).
func roomWalk(t *testing.T, limit string, roomW, otherA, volts float64, extra ...string) *limited {
	t.Helper()
	w := newPolicyWalk(t, filePolicy)
	edit := func(old, new string) {
		t.Helper()
		b, err := os.ReadFile(w.r.path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), old) {
			t.Fatalf("the configuration has no %q", old)
		}
		if err := os.WriteFile(w.r.path, []byte(strings.Replace(string(b), old, new, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	switch limit {
	case siteHard:
		siteLimitAmps(t, w.r.path, otherA+roomW/volts)
	case siteImport:
		edit("  import_limit_w: 0\n", fmt.Sprintf("  import_limit_w: %g\n", importCapW))
	case peakCap:
		edit("\nstanding_policy:\n", fmt.Sprintf("\nstanding_policy:\n  peak_import_cap_w: %g\n", importCapW))
	}
	for i := 0; i+1 < len(extra); i += 2 {
		edit(extra[i], extra[i+1])
	}
	return &limited{policyWalk: w, limit: limit}
}

// start reads the walk's card, inside its run.
func (l *limited) start() {
	l.r.pubOn = true
	l.c = newCard(l.policyWalk)
	l.solarOf(0)
}

// room has an import cap leave roomW beside the house; the site's hard limit's
// room is the configuration's.
func (l *limited) room(roomW float64) {
	if l.limit != siteHard {
		l.r.house = func(time.Time) float64 { return importCapW - roomW }
	}
}

// plenty has an import cap leave far more than any run takes.
func (l *limited) plenty() {
	if l.limit != siteHard {
		l.r.house = func(time.Time) float64 { return relHouseW }
	}
}

func (l *limited) ask(load string, powerW float64) {
	l.t.Helper()
	body := fmt.Sprintf(`"command":"forced_run","power_w":%g,"minutes":120`, powerW)
	if pv, a := l.c.ask(load, body); !pv.Accepted || !a.Accepted {
		l.t.Fatalf("the forced run of %s at %g W was answered %+v, %+v", load, powerW, pv, a)
	}
}

func (l *limited) withdraw(load string) {
	l.t.Helper()
	if _, a := l.c.ask(load, `"command":"withdraw","request":"forced_run"`); !a.Accepted {
		l.t.Fatalf("the withdrawal for %s was answered %+v", load, a)
	}
}

// charger is the charger's draw and published reason once the run has settled.
func (l *limited) charger() (float64, string) {
	l.t.Helper()
	ch, _ := l.drawsAfter(3 * time.Minute)
	l.c.caughtUp()
	return ch, l.c.view.get("solcharge/load/charger/reason")
}

func slowLimited(t *testing.T) {
	t.Helper()
	if testing.Short() {
		// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: slow, whole runs of the program
		// over a test broker in virtual time.
		t.Skip(slowWalk)
	}
}

// takes is what the other load takes of the site's hard limit in a case on the
// charger.
const heaterA = 10.0

// REQ-LIMITED-FORCED-RUN-001.C1, JRN-OVERRIDE-001.C7, JRN-OVERRIDE-001.C1:
// under each limit a forced run draws its power with room exactly equal to it
// (boundary), the next step down with room one watt short (near-miss) and the
// highest step that fits with room well between the floor and the power
// (positive): off after having run, on its first run since its link came up,
// and already running below what fits. No other load is lowered for it.
func TestAForcedRunDrawsTheHighestStepThatFitsUnderEachLimit(t *testing.T) {
	slowLimited(t)
	for _, limit := range roomLimits {
		for _, k := range []struct {
			what        string
			room, wantW float64
		}{
			{"room exactly its power", runPowerW, runPowerW},
			{"room one watt short", runPowerW - 1, runPowerW - 115},
			{"room well between", 2500, 2415},
		} {
			for _, from := range []string{"off after a run", "first run since the link came up", "running below"} {
				t.Run(limit+"/"+k.what+"/"+from, func(t *testing.T) {
					l := roomWalk(t, limit, k.room, heaterA, 230)
					l.run(func() {
						l.start()
						other := func() {
							if limit == siteHard {
								l.ask("heater", heaterOnW)
								if _, h := l.drawsAfter(3 * time.Minute); !within(h, heaterOnW, 1) {
									t.Fatalf("the heater draws %.0f W", h)
								}
							}
						}
						switch from {
						case "off after a run":
							l.plenty()
							l.ask("charger", askW)
							if ch, _ := l.charger(); !within(ch, runPowerW, 1) {
								t.Fatalf("with plenty of room the run draws %.0f W", ch)
							}
							l.withdraw("charger")
							if ch, _ := l.charger(); ch != 0 {
								t.Fatalf("after the run the charger draws %.0f W", ch)
							}
							other()
							l.room(k.room)
							l.drawsAfter(time.Minute)
							l.ask("charger", askW)
						case "first run since the link came up":
							l.room(k.room)
							other()
							l.ask("charger", askW)
						case "running below":
							l.room(k.room)
							other()
							l.ask("charger", floorW)
							if ch, _ := l.charger(); !within(ch, floorW, 1) {
								t.Fatalf("the lower run draws %.0f W", ch)
							}
							l.ask("charger", askW)
						}
						ch, why := l.charger()
						if !within(ch, k.wantW, 1) {
							t.Errorf("with %.0f W of room the run draws %.0f W, want %.0f W (%q)", k.room, ch, k.wantW, why)
						}
						if limit == siteHard {
							if h := l.r.heaterDrawW(l.r.vclk.Now()); !within(h, heaterOnW, 1) {
								t.Errorf("the other load was lowered to %.0f W for the run", h)
							}
						}
					})
				})
			}
		}
	}
}

// REQ-LIMITED-FORCED-RUN-001.C3: under each limit a forced run runs at its
// floor with room exactly equal to it (boundary), a step higher with room one
// step higher (positive), and is off one watt short (near-miss); an on/off load
// runs with room exactly its on draw and is off one watt short.
func TestAForcedRunIsOffOnlyWhenItsFloorDoesNotFit(t *testing.T) {
	slowLimited(t)
	for _, limit := range roomLimits {
		for _, k := range []struct{ room, wantW float64 }{{floorW, floorW}, {floorW + 115, floorW + 115}, {floorW - 1, 0}} {
			t.Run(fmt.Sprintf("%s/the charger with %g W", limit, k.room), func(t *testing.T) {
				l := roomWalk(t, limit, k.room, heaterA, 230)
				l.run(func() {
					l.start()
					l.room(k.room)
					if limit == siteHard {
						l.ask("heater", heaterOnW)
						l.drawsAfter(3 * time.Minute)
					}
					l.ask("charger", askW)
					if ch, why := l.charger(); !within(ch, k.wantW, 1) {
						t.Errorf("with %.0f W of room the run draws %.0f W, want %.0f W (%q)", k.room, ch, k.wantW, why)
					}
				})
			})
		}
		for _, k := range []struct{ room, wantW float64 }{{heaterOnW, heaterOnW}, {heaterOnW - 1, 0}} {
			t.Run(fmt.Sprintf("%s/the heater with %g W", limit, k.room), func(t *testing.T) {
				// The charger at its floor takes 6 A; the heater's room is
				// counted at its 200 V.
				l := roomWalk(t, limit, k.room, 6, 200)
				l.run(func() {
					l.start()
					if limit == siteHard {
						l.ask("charger", floorW)
						if ch, _ := l.charger(); !within(ch, floorW, 1) {
							t.Fatalf("the charger draws %.0f W", ch)
						}
					}
					l.room(k.room)
					l.ask("heater", heaterOnW)
					if _, h := l.drawsAfter(3 * time.Minute); !within(h, k.wantW, 1) {
						t.Errorf("with %.0f W of room the on/off run draws %.0f W, want %.0f W", k.room, h, k.wantW)
					}
					l.c.caughtUp()
					why := l.c.view.get("solcharge/load/heater/reason")
					if k.wantW == 0 && !strings.HasPrefix(why, offWords(limit)+" It holds ") {
						t.Errorf("the off run's reason is %q, want %q and until when it holds", why, offWords(limit))
					}
					if k.wantW > 0 && !strings.HasPrefix(why, "A one-off request sets the load.") {
						t.Errorf("with room exactly its on draw the reason is %q, want no limit named", why)
					}
				})
			})
		}
	}
}

// holds is the sentence that ends a one-off run's reason.
func holdsOf(why string) string {
	_, after, ok := strings.Cut(why, " It holds ")
	if !ok {
		return ""
	}
	return " It holds " + after
}

func limitedWords(levelW float64, by string) string {
	p := strconv.FormatFloat(levelW/1000, 'f', -1, 64) + " kW"
	return "The forced run is limited to " + p + " by " + by + "."
}

func offWords(by string) string {
	return "The forced run is not running. " + strings.ToUpper(by[:1]) + by[1:] + " leaves no room for it."
}

// REQ-LIMITED-FORCED-RUN-002.C1, .C2, JRN-OVERRIDE-001.C8, REQ-LIMITED-FORCED-RUN-001.C2:
// under each limit, on the load's first run since its link came up: with room
// exactly the run's power the reason names no limit (boundary), one watt short
// it says the run is limited, to what and by which limit, with room exactly the
// floor that it is limited to the floor, not that it does not run (boundary),
// and one watt under the floor that it does not run and why, never that it has
// not reported (near-miss). Each keeps the sentence saying until when the run holds. As room
// returns, the run is raised or started to its power with no further request
// and the limit is no longer named.
func TestAForcedRunSaysWhatLimitsItAndFollowsTheRoomBack(t *testing.T) {
	slowLimited(t)
	for _, limit := range roomLimits {
		for _, room := range []float64{runPowerW, runPowerW - 1, floorW, floorW - 1} {
			t.Run(fmt.Sprintf("%s/%g W", limit, room), func(t *testing.T) {
				l := roomWalk(t, limit, room, heaterA, 230)
				l.run(func() {
					l.start()
					l.room(room)
					if limit == siteHard {
						l.ask("heater", heaterOnW)
						l.drawsAfter(3 * time.Minute)
					}
					l.ask("charger", askW)
					_, why := l.charger()
					want := ""
					switch {
					case room < floorW:
						want = offWords(limit)
					case room == floorW:
						want = limitedWords(floorW, limit)
					case room < runPowerW:
						want = limitedWords(runPowerW-115, limit)
					}
					switch {
					case want == "":
						if strings.Contains(why, "forced run is") || !strings.HasPrefix(why, "A one-off request sets the load.") {
							t.Errorf("with room exactly its power the reason is %q, want no limit named", why)
						}
					case !strings.HasPrefix(why, want+" It holds "):
						t.Errorf("the reason is %q, want %q and until when it holds", why, want)
					}
					if strings.Contains(why, "has not reported") {
						t.Errorf("the reason %q says the load has not reported", why)
					}
					// Under an import cap room returns partway: the run is raised
					// to the higher step that fits, still limited, up to one watt
					// short of its power.
					if limit != siteHard && room < floorW {
						for _, k := range []struct{ room, wantW float64 }{{2500, 2415}, {runPowerW - 1, runPowerW - 115}} {
							l.room(k.room)
							if ch, why := l.charger(); !within(ch, k.wantW, 1) || !strings.HasPrefix(why, limitedWords(k.wantW, limit)+" It holds ") {
								t.Errorf("as room returns to %.0f W the run draws %.0f W, %q, want %.0f W", k.room, ch, why, k.wantW)
							}
						}
					}
					// The room returns.
					if limit == siteHard {
						l.withdraw("heater")
					} else {
						l.plenty()
					}
					ch, why := l.charger()
					if !within(ch, runPowerW, 1) || strings.Contains(why, "forced run is") || holdsOf(why) == "" {
						t.Errorf("once room returns the run draws %.0f W, %q, want %.0f W with no limit named", ch, why, runPowerW)
					}
					// And shrinks again: under an import cap the program shows it.
					if limit == siteHard {
						return
					}
					l.room(2500)
					if ch, why := l.charger(); !within(ch, 2415, 1) || !strings.HasPrefix(why, limitedWords(2415, limit)) {
						t.Errorf("as room shrinks to 2500 W the run draws %.0f W, %q", ch, why)
					}
				})
			})
		}
	}
}

// REQ-LIMITED-FORCED-RUN-001.C2, OBL-SAFETY-001.C1: room returning while the
// site's reading is stale neither starts nor raises a limited run, and the
// reason names no limit; with the reading back it does.
func TestAForcedRunIsNotRaisedOnStaleData(t *testing.T) {
	slowLimited(t)
	for _, limit := range roomLimits {
		for _, k := range []struct{ room, heldW float64 }{{2500, 2415}, {floorW - 1, 0}} {
			t.Run(fmt.Sprintf("%s/%g W", limit, k.room), func(t *testing.T) {
				l := roomWalk(t, limit, k.room, heaterA, 230)
				l.run(func() {
					l.start()
					l.room(k.room)
					if limit == siteHard {
						l.ask("heater", heaterOnW)
						l.drawsAfter(3 * time.Minute)
					}
					l.ask("charger", askW)
					if ch, why := l.charger(); !within(ch, k.heldW, 1) {
						t.Fatalf("the limited run draws %.0f W (%q), want %.0f W", ch, why, k.heldW)
					}
					l.r.pubOn = false
					l.drawsAfter(90 * time.Second)
					if limit == siteHard {
						l.withdraw("heater")
					} else {
						l.plenty()
					}
					ch, why := l.charger()
					if ch > k.heldW+1 || strings.Contains(why, "forced run is") {
						t.Errorf("on stale data the run draws %.0f W, %q, want no more than %.0f W and no limit named", ch, why, k.heldW)
					}
					l.r.pubOn = true
					if ch, why := l.charger(); !within(ch, runPowerW, 1) {
						t.Errorf("with the reading back the run draws %.0f W (%q), want %.0f W", ch, why, runPowerW)
					}
				})
			})
		}
	}
}

// REQ-LIMITED-FORCED-RUN-002.C1, DEF-HARD-LIMIT: the load's own maximum is
// named for what sets it, one watt over it (positive) and not at it
// (boundary): the charger's own 32 A at 225 V, below its nominal, gives
// 7200 W, and the site's hard limit at 20 A gives 4600 W. A one-off run above
// what the load can be given at its nominal voltage is refused, so the site's
// is reached by a scheduled run.
func TestAForcedRunHeldByTheLoadsOwnMaximumNamesWhatSetsIt(t *testing.T) {
	slowLimited(t)
	for _, k := range []struct {
		what               string
		siteA, volts       float64
		askW, wantW        float64
		by                 string
		limitedAtThisPower bool
	}{
		{"the load's hard limit, at it", 63, 225, 7200, 7200, "the load's hard limit", false},
		{"the load's hard limit, one watt over", 63, 225, 7201, 7200, "the load's hard limit", true},
		{"the site's hard limit, at it", 20, 230, 4600, 4600, "the site's hard limit", false},
	} {
		t.Run(k.what, func(t *testing.T) {
			w := newPolicyWalkSim(t, time.Time{}, filePolicy, "", func(cp *simcp.ChargePoint) { cp.SetVoltage(k.volts) })
			if k.siteA != 63 {
				siteLimitAmps(t, w.r.path, k.siteA)
			}
			l := &limited{policyWalk: w}
			l.run(func() {
				l.start()
				l.ask("charger", k.askW)
				ch, why := l.charger()
				if !within(ch, k.wantW, 1) {
					t.Errorf("the run of %.0f W draws %.0f W, want %.0f W", k.askW, ch, k.wantW)
				}
				if got := strings.HasPrefix(why, limitedWords(k.wantW, k.by)); got != k.limitedAtThisPower {
					t.Errorf("the reason is %q, limited %v, want %v", why, got, k.limitedAtThisPower)
				}
			})
		})
	}
}

// scheduledRun has the policy run the charger at powerW for an hour from the
// next minute, moves two minutes into the window and gives its end.
func (l *limited) scheduledRun(powerW float64) string {
	l.t.Helper()
	open := l.r.vclk.Now().Truncate(time.Minute).Add(time.Minute)
	end := open.Add(time.Hour).Format("15:04")
	verdictPolicy(l.t, l.c, clauseDoc(`"forced_runs":[`+
		clauseDemand("free", "charger", edgeAllDays+`,"from":"`+open.Format("15:04")+`","until":"`+end+`","power_w":`+strconv.FormatFloat(powerW, 'f', -1, 64))+`],`,
		rank("charger", "free")+","+rank("charger", "charge")+","+rank("heater", "hot"),
		clauseDemand("charge", "charger", everyDay), clauseDemand("hot", "heater", everyDay)))
	l.r.advance(open.Add(2 * time.Minute).Sub(l.r.vclk.Now()))
	return end
}

// REQ-LIMITED-FORCED-RUN-002.C1, DEF-HARD-LIMIT: a scheduled run is limited by
// the load's maximum as a one-off is, and the reason and today's plan name what
// sets it: not at the maximum (boundary), one watt over it (positive). A
// policy's power is checked at the nominal voltage, so the maximum is below it
// where the load reports 225 V.
func TestAScheduledForcedRunAboveTheLoadsMaximumNamesWhatSetsIt(t *testing.T) {
	slowLimited(t)
	for _, k := range []struct {
		what               string
		siteA, askW, wantW float64
		by                 string
		limited            bool
	}{
		{"the load's hard limit, at it", 63, 7200, 7200, "the load's hard limit", false},
		{"the load's hard limit, one watt over", 63, 7201, 7200, "the load's hard limit", true},
		{"the site's hard limit, at it", 20, 4500, 4500, "the site's hard limit", false},
		{"the site's hard limit, one watt over", 20, 4501, 4500, "the site's hard limit", true},
	} {
		t.Run(k.what, func(t *testing.T) {
			w := newPolicyWalkSim(t, time.Time{}, filePolicy, "", func(cp *simcp.ChargePoint) { cp.SetVoltage(225) })
			if k.siteA != 63 {
				siteLimitAmps(t, w.r.path, k.siteA)
			}
			l := &limited{policyWalk: w}
			l.run(func() {
				l.start()
				end := l.scheduledRun(k.askW)
				ch, _ := l.drawsAfter(time.Minute)
				words, why := l.planWords("free"), l.c.view.get("solcharge/load/charger/reason")
				if !within(ch, k.wantW, 1) {
					t.Errorf("the run of %.0f W draws %.0f W, want %.0f W", k.askW, ch, k.wantW)
				}
				want := limitedWords(k.wantW, k.by)
				if k.limited {
					if why != want || words != want+" It runs until "+end+"." {
						t.Errorf("the reason is %q and the plan reads %q, want %q", why, words, want)
					}
				} else if strings.Contains(why, "forced run is") || strings.Contains(words, "forced run is") {
					t.Errorf("at its maximum the reason is %q and the plan reads %q, want no limit named", why, words)
				}
			})
		})
	}
}

// REQ-LIMITED-FORCED-RUN-002.C1: of two limits the one giving the lower level
// is named, and on a tie a hard limit before an import limit and the site's
// import limit before the policy's peak-import cap.
func TestAForcedRunNamesTheLimitThatGivesTheLowestLevel(t *testing.T) {
	slowLimited(t)
	for _, k := range []struct {
		what              string
		importW, capW     float64
		hardRoomW, levelW float64
		by                string
	}{
		{"the two import limits alike", 2900, 2900, 0, 2415, siteImport},
		{"the peak cap lower", 2900, 2899, 0, 2415, peakCap},
		{"the import limit lower", 2899, 2900, 0, 2415, siteImport},
		{"the site's hard limit and the import limit alike", 4900, 0, 2500, 2415, siteHard},
		{"the import limit lower than the hard limit's room", 4285, 0, 2500, 1840, siteImport},
	} {
		t.Run(k.what, func(t *testing.T) {
			w := newPolicyWalk(t, filePolicy)
			b, err := os.ReadFile(w.r.path)
			if err != nil {
				t.Fatal(err)
			}
			// The house takes 400 W of each import limit, and a heater run 2000 W.
			text := strings.Replace(string(b), "  import_limit_w: 0\n", fmt.Sprintf("  import_limit_w: %g\n", k.importW), 1)
			if k.capW > 0 {
				text = strings.Replace(text, "\nstanding_policy:\n", fmt.Sprintf("\nstanding_policy:\n  peak_import_cap_w: %g\n", k.capW), 1)
			}
			if err := os.WriteFile(w.r.path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			if k.hardRoomW > 0 {
				siteLimitAmps(t, w.r.path, heaterA+k.hardRoomW/230)
			}
			l := &limited{policyWalk: w}
			l.run(func() {
				l.start()
				// Where the site's hard limit is set, the heater takes its
				// share of it, and of each import limit, first.
				if k.hardRoomW > 0 {
					l.ask("heater", heaterOnW)
					l.drawsAfter(3 * time.Minute)
				}
				l.ask("charger", askW)
				if ch, why := l.charger(); !within(ch, k.levelW, 1) || !strings.HasPrefix(why, limitedWords(k.levelW, k.by)) {
					t.Errorf("the run draws %.0f W, %q, want %.0f W named for %s", ch, why, k.levelW, k.by)
				}
			})
		})
	}
}

// planWords is the named demand's "today" words once they satisfy ok.
func (l *limited) planWords(name string) string {
	l.t.Helper()
	l.c.caughtUp()
	words, _ := edgeRead(l.t, l.c, name, func(s string) bool { return s != "" })
	return words
}

// REQ-LIMITED-FORCED-RUN-002.C1, JRN-OVERRIDE-001.C8, JRN-SET-POLICY-001.C6:
// today's plan says a scheduled forced run held below its power is limited or
// not running, with the level and limit the reason gives, and when it ends.
// Before it starts the plan states its requested power and no limit; a one-off
// run that overrides it, and a stale reading, give the plan no limit
// (near-misses). An energy bound's end is reckoned at the held level, and a run
// that is off reads by the energy and the window's end.
func TestTodaysPlanSaysALimitedScheduledForcedRunAsTheReasonDoes(t *testing.T) {
	slowLimited(t)
	// The learner's cautious rate, above the held level, so the level bounds it.
	const cautious = "    pause_method: zero-limit\n"
	for _, limit := range roomLimits {
		for _, k := range []struct {
			what, bound string
			room, level float64
		}{
			{"limited", "", 2500, 2415},
			{"off", "", floorW - 1, 0},
			{"limited, bounded by energy", `,"bound":"energy","energy_kwh":2`, 2500, 2415},
			{"off, bounded by energy", `,"bound":"energy","energy_kwh":2`, floorW - 1, 0},
			{"limited, bounded by duration", `,"bound":"duration","duration":"1h"`, 2500, 2415},
			{"off, bounded by duration", `,"bound":"duration","duration":"1h"`, floorW - 1, 0},
		} {
			t.Run(limit+"/"+k.what, func(t *testing.T) {
				l := roomWalk(t, limit, k.room, heaterA, 230, cautious, cautious+"    cautious_rate_w: 3000\n")
				l.run(func() {
					l.start()
					l.r.every = l.r.step
					l.room(k.room)
					if limit == siteHard {
						l.ask("heater", heaterOnW)
						l.drawsAfter(3 * time.Minute)
					}
					hhmm := func(x time.Time) string { return x.Format("15:04") }
					open := l.r.vclk.Now().Truncate(time.Minute).Add(2 * time.Minute)
					end := open.Add(2 * time.Hour)
					capMember := ""
					if limit == peakCap {
						capMember = fmt.Sprintf(`"peak_import_cap_w":%g,`, importCapW)
					}
					verdictPolicy(t, l.c, clauseDoc(capMember+`"forced_runs":[`+
						clauseDemand("free", "charger", edgeAllDays+`,"from":"`+hhmm(open)+`","until":"`+hhmm(end)+`","power_w":3000`+k.bound)+`],`,
						rank("charger", "free")+","+rank("charger", "charge")+","+rank("heater", "hot"),
						clauseDemand("charge", "charger", everyDay), clauseDemand("hot", "heater", everyDay)))
					if words := l.planWords("free"); !strings.HasPrefix(words, "Runs at 3 kW from "+hhmm(open)+" until ") {
						t.Errorf("before the run the plan reads %q, want its requested power and no limit", words)
					}
					l.r.advance(open.Add(3 * time.Minute).Sub(l.r.vclk.Now()))
					words := l.planWords("free")
					why := l.c.view.get("solcharge/load/charger/reason")
					want := offWords(limit)
					if k.level > 0 {
						want = limitedWords(k.level, limit)
					}
					if !strings.HasPrefix(why, want) {
						t.Errorf("the reason is %q, want %q", why, want)
					}
					var ends string
					switch {
					case k.level == 0 && strings.Contains(k.bound, "duration"):
						ends = "It is due to end when it has run for 1 h or at " + hhmm(end) + "."
					case k.level == 0 && k.bound != "":
						ends = "It is due to end when 2 kWh is drawn or at " + hhmm(end) + "."
					case k.level == 0:
						ends = "It is due to end at " + hhmm(end) + "."
					case strings.Contains(k.bound, "duration"):
						// It draws from when it opened, so its hour is up
						// before the window ends.
						m, ok := strings.CutPrefix(words, want+" It runs until ")
						at, err := time.Parse("15:04", strings.TrimSuffix(m, "."))
						if !ok || err != nil {
							t.Fatalf("the plan reads %q, want %q and when it runs until", words, want)
						}
						stop := time.Date(end.Year(), end.Month(), end.Day(), at.Hour(), at.Minute(), 0, 0, end.Location())
						if after := stop.Sub(open); after < 59*time.Minute || after > 63*time.Minute {
							t.Errorf("the plan reads the run until %s, %v after it opened, want about 1 h", m, after)
						}
					case k.bound != "":
						// 2 kWh at 2415 W is 49 min 41 s; at the cautious
						// 3000 W it would be 40 min. The stop is reckoned from
						// the latest decision.
						m, ok := strings.CutPrefix(words, want+" It runs until ")
						at, err := time.Parse("15:04", strings.TrimSuffix(m, "."))
						if !ok || err != nil {
							t.Fatalf("the plan reads %q, want %q and when it runs until", words, want)
						}
						stop := time.Date(end.Year(), end.Month(), end.Day(), at.Hour(), at.Minute(), 0, 0, end.Location())
						if after := stop.Sub(open); after < 48*time.Minute || after > 52*time.Minute {
							t.Errorf("the plan reads the run until %s, %v after it opened, want about 50 min at 2415 W", m, after)
						}
					default:
						ends = "It runs until " + hhmm(end) + "."
					}
					if ends != "" && words != want+" "+ends {
						t.Errorf("the plan reads %q, want %q", words, want+" "+ends)
					}
					// A one-off run overriding it: the limit is not the
					// scheduled run's.
					l.ask("charger", askW)
					l.drawsAfter(time.Minute)
					if words := l.planWords("free"); strings.Contains(words, "forced run is") {
						t.Errorf("with a one-off run in force the plan reads %q for the scheduled one", words)
					}
					l.withdraw("charger")
					l.drawsAfter(time.Minute)
					if words := l.planWords("free"); !strings.HasPrefix(words, want) {
						t.Errorf("with the one-off run withdrawn the plan reads %q, want %q", words, want)
					}
					l.r.pubOn = false
					l.drawsAfter(90 * time.Second)
					if words := l.planWords("free"); strings.Contains(words, "forced run is") {
						t.Errorf("on stale data the plan reads %q, want no limit", words)
					}
				})
			})
		}
	}
}
